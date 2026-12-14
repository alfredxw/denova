package external

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	"denova/internal/agents/conversation"
	"denova/internal/agents/conversationconfig"
	agentrun "denova/internal/agents/run"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"
	"denova/internal/agents/toolruntime"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
)

type adapterFunc func(context.Context, Input, Host) (Result, error)

func (adapterFunc) Version() string { return "test-engine-v1" }
func (fn adapterFunc) Run(ctx context.Context, in Input, host Host) (Result, error) {
	return fn(ctx, in, host)
}

func operationFixture(t *testing.T) (*Service, StartRequest, string) {
	t.Helper()
	workspace, dir := t.TempDir(), t.TempDir()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := conversationconfig.Config{AgentKind: config.AgentKindGeneral, Runtime: &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "fixture-model", Sandbox: config.CodexWorkspaceWrite}}}
	sess, err := store.GetOrCreateWithRuntimeConfig("op-session", cfg)
	if err != nil {
		t.Fatal(err)
	}
	settings := config.ResolvedAgentToolSettings{config.AgentToolFilesystemRead: true, config.AgentToolWorkspaceWrite: true, config.AgentToolAsk: true}
	defs, err := toolruntime.NewCatalog(&config.Config{Workspace: workspace, ProjectStoreDir: dir}).Workspace(settings)
	if err != nil {
		t.Fatal(err)
	}
	asks, err := publictools.Ask().PrepareTools(t.Context(), agenttool.ToolRequest{})
	if err != nil {
		t.Fatal(err)
	}
	req := StartRequest{
		ProjectID: "proj-1", AttachmentRoot: dir, Session: sess, CommandID: "cmd-1", Fingerprint: "fp-1", Revision: 1,
		Input:          Input{Selection: cfg.Engine(), Text: "Draft opening."},
		Message:        *agentschema.UserMessage("Draft opening."),
		Metadata:       session.MessageMetadata{MessageID: "msg-1"},
		Definitions:    append(defs, asks...),
		ToolPolicy:     toolruntime.OrchestratorConfig{AgentKind: config.AgentKindGeneral, Workspace: workspace, ToolSettings: settings, EnforceToolSettings: true, ToolResultMaxBytes: 32768},
		ReviewThreadID: "rev-1",
	}
	if err := sess.ReadExternal(t.Context(), func(st session.ExternalState) error { req.PreparedCursor = st.Cursor; return nil }); err != nil {
		t.Fatal(err)
	}
	return &Service{}, req, workspace
}

func TestServiceOperationLifecycleAndIdempotency(t *testing.T) {
	svc, req, workspace := operationFixture(t)
	var events []agentrun.Event
	req.Emit = func(e agentrun.Event) { events = append(events, e) }
	req.Adapter = adapterFunc(func(ctx context.Context, in Input, host Host) (Result, error) {
		res, err := host.CallTool(ctx, ToolCall{ID: "c1", Name: "write", Arguments: json.RawMessage(`{"path":"draft.md","content":"hello"}`)})
		if err != nil || !res.Success {
			t.Fatalf("write tool = %+v, %v", res, err)
		}
		// Duplicate call ID with same arguments replays without re-running; different args fails.
		if _, err := host.CallTool(ctx, ToolCall{ID: "c1", Name: "write", Arguments: json.RawMessage(`{"path":"draft.md","content":"hello"}`)}); err != nil {
			t.Fatalf("duplicate tool replay failed: %v", err)
		}
		if _, err := host.CallTool(ctx, ToolCall{ID: "c1", Name: "write", Arguments: json.RawMessage(`{"path":"other.md","content":"x"}`)}); err == nil {
			t.Fatal("reused call ID with different args should fail")
		}
		_ = host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "Done."}})
		return Result{Text: "Done.", Usage: &agentschema.TokenUsage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}}, nil
	})
	op, err := svc.Start(t.Context(), req)
	if err != nil {
		t.Fatalf("Start = %v", err)
	}
	// Live replay returns same active handle; conflicting fingerprint fails.
	if again, err := svc.Start(t.Context(), req); err != nil || again != op {
		t.Fatalf("live replay = %v, %v", again, err)
	}
	badFP := req
	badFP.Fingerprint = "different"
	if _, err := svc.Start(t.Context(), badFP); !errors.Is(err, agentrun.ErrInvalidCommand) {
		t.Fatalf("conflicting fingerprint err = %v", err)
	}
	outcome := op.Wait(t.Context())
	if outcome.Status != agentrun.OutcomeCompleted || outcome.Content != "Done." {
		t.Fatalf("Wait = %+v", outcome)
	}
	body, err := os.ReadFile(filepath.Join(workspace, "draft.md"))
	if err != nil || string(body) != "hello" {
		t.Fatalf("draft.md = %q, %v", body, err)
	}
	// Settled replay reads canonical outcome without re-running adapter.
	replayed, err := svc.Start(t.Context(), req)
	if err != nil || !replayed.Replayed() || replayed.Wait(t.Context()).Status != agentrun.OutcomeCompleted {
		t.Fatalf("settled replay failed: err=%v replayed=%v", err, replayed.Replayed())
	}
}

func TestServiceAskRecoverReconcileAndSteering(t *testing.T) {
	t.Run("AskResolveAndStopSettle", func(t *testing.T) {
		for _, action := range []string{"answer", "stop"} {
			svc, req, _ := operationFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			pending := make(chan string, 1)
			req.Emit = func(e agentrun.Event) {
				if e.Type == "ask_pending" {
					if data, ok := e.Data.(*session.AskInteraction); ok {
						pending <- data.ID
					}
				}
			}
			req.Adapter = adapterFunc(func(ctx context.Context, _ Input, host Host) (Result, error) {
				res, err := host.CallTool(ctx, ToolCall{ID: "ask-1", Name: "ask", Arguments: json.RawMessage(`{"questions":[{"id":"tone","prompt":"Tone?"}]}`)})
				if err != nil {
					return Result{}, err
				}
				return Result{Text: res.Text}, nil
			})
			op, err := svc.Start(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan agentrun.Outcome, 1)
			go func() { done <- op.Wait(ctx) }()
			var askID string
			select {
			case askID = <-pending:
			case <-time.After(2 * time.Second):
				t.Fatal("ask_pending not emitted")
			}
			// OpenInteractions reports pending ask & Recover preserves live handle.
			asks, open, err := svc.OpenInteractions(t.Context(), req.ProjectID, req.Session)
			if err != nil || len(asks) != 1 || len(open) != 1 || asks[0].ID != askID {
				t.Fatalf("OpenInteractions = asks=%+v open=%+v err=%v", asks, open, err)
			}
			if action == "answer" {
				if _, owned, err := svc.ResolveAsk(ctx, req.ProjectID, req.Session, askID, session.AskAnswered, []conversation.HostAskAnswer{{QuestionID: "tone", CustomInput: "Calm"}}, ""); err != nil || !owned {
					t.Fatalf("ResolveAsk = owned=%v err=%v", owned, err)
				}
				if out := <-done; out.Status != agentrun.OutcomeCompleted || !strings.Contains(out.Content, "Calm") {
					t.Fatalf("answer outcome = %+v", out)
				}
			} else {
				cancel()
				if out := <-done; out.Status != agentrun.OutcomeAborted {
					t.Fatalf("stop outcome = %+v", out)
				}
				if _, _, err := svc.ResolveAsk(t.Context(), req.ProjectID, req.Session, askID, session.AskAnswered, []conversation.HostAskAnswer{{QuestionID: "tone", CustomInput: "Late"}}, ""); !errors.Is(err, ErrAskConflict) {
					t.Fatalf("late resolve err = %v; want ErrAskConflict", err)
				}
			}
		}
	})

	t.Run("ColdRecoverSettleAbortedAndPrepareSteer", func(t *testing.T) {
		svc, req, workspace := operationFixture(t)
		// Simulate crashed operation + open ask + open non-ask tool in SQLite directly.
		recAcc, _ := externaljournal.NewRecord(externaljournal.OperationAccepted, "op-crash", 1, externaljournal.Accepted{
			CommandID: "c-crash", Fingerprint: "fp", Runtime: req.Input.Selection, InputMessageID: "m-crash",
		})
		recTool, _ := externaljournal.NewRecord(externaljournal.ToolStarted, "op-crash", 1, externaljournal.StartedTool{
			ExecutionID: "exec-write", Tool: "write", Arguments: json.RawMessage(`{}`), Recovery: externaljournal.NonReplayable,
		})
		recAsk, _ := externaljournal.NewRecord(externaljournal.ToolStarted, "op-crash", 1, externaljournal.StartedTool{
			ExecutionID: "exec-ask", Tool: "ask", Arguments: json.RawMessage(`{"questions":[{"id":"q1","prompt":"Continue?"}]}`), Recovery: externaljournal.NonReplayable,
		})
		if err := req.Session.UpdateExternal(t.Context(), 1, func(session.ExternalState) (session.ExternalTransaction, error) {
			return session.ExternalTransaction{
				Records:  []externaljournal.Record{recAcc, recTool, recAsk},
				Message:  agentschema.UserMessage("crash"),
				Metadata: session.MessageMetadata{MessageID: "m-crash"},
			}, nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := svc.SettleAborted(t.Context(), req.ProjectID, req.Session, workspace, req.AttachmentRoot); err != nil {
			t.Fatalf("SettleAborted = %v", err)
		}
		// Session is now idle and PrepareHistory succeeds with interrupted ancestor chain.
		hist, err := PrepareHistory(t.Context(), req.Session, "op-crash")
		if err != nil {
			t.Fatalf("PrepareHistory after SettleAborted = %v", err)
		}
		msgs, err := hist.Messages(t.Context())
		if err != nil || len(msgs) < 2 {
			t.Fatalf("Messages = %d, %v", len(msgs), err)
		}

		// PrepareSteer commits guidance & prior partial output canonically.
		req.CommandID, req.PreparedCursor = "cmd-steer", hist.Cursor
		req.PrepareGuidance = func(_ context.Context, g agentchat.ChatRequest) (StartRequest, error) {
			return StartRequest{Input: Input{Text: g.Message}, Message: *agentschema.UserMessage(g.Message), Metadata: session.MessageMetadata{MessageID: "msg-g1"}}, nil
		}
		req.Adapter = adapterFunc(func(ctx context.Context, _ Input, host Host) (Result, error) {
			_ = host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "Part1 "}})
			prep, err := host.(SteeringHost).PrepareSteer(ctx, Guidance{Request: agentchat.ChatRequest{CommandID: "g1", Message: "Pivot"}, Count: 1, StartsNewReply: true})
			if err != nil {
				return Result{}, err
			}
			if err := prep.Commit(ctx); err != nil {
				return Result{}, err
			}
			_ = host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "Part2"}})
			return Result{Text: "Part2"}, nil
		})
		op, err := svc.Start(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if out := op.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted || op.ConsumedGuidance() != 1 || out.Content != "Part2" {
			t.Fatalf("steered op = %+v consumed=%d", out, op.ConsumedGuidance())
		}
	})
}
