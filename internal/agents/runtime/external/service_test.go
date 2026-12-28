package external

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/config"
	agentattachment "denova/internal/agents/attachment"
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

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustV[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		must(t, err)
		return v
	}
}

type adapterFunc func(context.Context, Input, Host) (Result, error)

func (adapterFunc) Version() string { return "test-engine-v1" }
func (fn adapterFunc) Run(ctx context.Context, in Input, host Host) (Result, error) {
	return fn(ctx, in, host)
}

type stubHost struct {
	onEmit func(agentrun.Event) error
	onCall func(context.Context, ToolCall) (ToolResult, error)
}

func (h *stubHost) Emit(e agentrun.Event) error { return h.onEmit(e) }
func (h *stubHost) CallTool(ctx context.Context, c ToolCall) (ToolResult, error) {
	return h.onCall(ctx, c)
}

func writeTestPNG(t *testing.T, dir, name string) agentschema.Attachment {
	t.Helper()
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
		0xde, 0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41, 0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
		0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d, 0xb0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e,
		0x44, 0xae, 0x42, 0x60, 0x82,
	}
	path := filepath.Join(dir, name)
	must(t, os.WriteFile(path, pngBytes, 0o600))
	sum := sha256.Sum256(pngBytes)
	return agentschema.Attachment{ID: "id-" + name, Name: name, Path: "attachments/" + name, RuntimePath: path, MediaType: "image/png", Size: int64(len(pngBytes)), SHA256: hex.EncodeToString(sum[:])}
}

func operationFixture(t *testing.T) (*Service, StartRequest, string) {
	t.Helper()
	workspace, dir := t.TempDir(), t.TempDir()
	store := mustV(session.NewStore(dir))(t)
	t.Cleanup(func() { _ = store.Close() })
	cfg := conversationconfig.Config{AgentKind: config.AgentKindGeneral, Runtime: &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "fixture-model", Sandbox: config.CodexWorkspaceWrite}}}
	sess := mustV(store.GetOrCreateWithRuntimeConfig("op-session", cfg))(t)
	settings := config.ResolvedAgentToolSettings{config.AgentToolFilesystemRead: true, config.AgentToolWorkspaceWrite: true, config.AgentToolAsk: true}
	defs := mustV(toolruntime.NewCatalog(&config.Config{Workspace: workspace, ProjectStoreDir: dir}).Workspace(settings))(t)
	asks := mustV(publictools.Ask().PrepareTools(t.Context(), agenttool.ToolRequest{}))(t)
	req := StartRequest{
		ProjectID: "proj-1", AttachmentRoot: dir, Session: sess, CommandID: "cmd-1", Fingerprint: "fp-1", Revision: 1,
		Input: Input{Selection: cfg.Engine(), Text: "Draft opening."}, Message: *agentschema.UserMessage("Draft opening."),
		Metadata: session.MessageMetadata{MessageID: "msg-1"}, Definitions: append(defs, asks...),
		ToolPolicy:     toolruntime.OrchestratorConfig{AgentKind: config.AgentKindGeneral, Workspace: workspace, ToolSettings: settings, EnforceToolSettings: true, ToolResultMaxBytes: 32768},
		ReviewThreadID: "rev-1",
	}
	must(t, sess.ReadExternal(t.Context(), func(st session.ExternalState) error { req.PreparedCursor = st.Cursor; return nil }))
	return &Service{}, req, workspace
}

func TestServiceOperationLifecycleAndIdempotency(t *testing.T) {
	svc, req, workspace := operationFixture(t)
	req.Adapter = adapterFunc(func(ctx context.Context, _ Input, host Host) (Result, error) {
		if res, err := host.CallTool(ctx, ToolCall{ID: "c1", Name: "write", Arguments: json.RawMessage(`{"path":"draft.md","content":"hello"}`)}); err != nil || !res.Success {
			t.Fatalf("write tool = %+v, %v", res, err)
		}
		mustV(host.CallTool(ctx, ToolCall{ID: "c1", Name: "write", Arguments: json.RawMessage(`{"path":"draft.md","content":"hello"}`)}))(t)
		if _, err := host.CallTool(ctx, ToolCall{ID: "c1", Name: "write", Arguments: json.RawMessage(`{"path":"other.md","content":"x"}`)}); err == nil {
			t.Fatal("reused call ID with different args should fail")
		}
		_ = host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "Done."}})
		return Result{Text: "Done.", Usage: &agentschema.TokenUsage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}}, nil
	})
	op := mustV(svc.Start(t.Context(), req))(t)
	if again := mustV(svc.Start(t.Context(), req))(t); again != op {
		t.Fatalf("live replay = %v", again)
	}
	badFP := req
	badFP.Fingerprint = "different"
	if _, err := svc.Start(t.Context(), badFP); !errors.Is(err, agentrun.ErrInvalidCommand) {
		t.Fatalf("conflicting fingerprint err = %v", err)
	}
	if outcome := op.Wait(t.Context()); outcome.Status != agentrun.OutcomeCompleted || outcome.Content != "Done." {
		t.Fatalf("Wait = %+v", outcome)
	}
	if body := mustV(os.ReadFile(filepath.Join(workspace, "draft.md")))(t); string(body) != "hello" {
		t.Fatalf("draft.md = %q", body)
	}
	if replayed := mustV(svc.Start(t.Context(), req))(t); !replayed.Replayed() || replayed.Wait(t.Context()).Status != agentrun.OutcomeCompleted {
		t.Fatal("settled replay failed")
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
				if data, ok := e.Data.(*session.AskInteraction); e.Type == "ask_pending" && ok {
					pending <- data.ID
				}
			}
			req.Adapter = adapterFunc(func(ctx context.Context, _ Input, host Host) (Result, error) {
				res, err := host.CallTool(ctx, ToolCall{ID: "ask-1", Name: "ask", Arguments: json.RawMessage(`{"questions":[{"id":"tone","prompt":"Tone?"}]}`)})
				return Result{Text: res.Text}, err
			})
			op := mustV(svc.Start(ctx, req))(t)
			done := make(chan agentrun.Outcome, 1)
			go func() { done <- op.Wait(ctx) }()
			var askID string
			select {
			case askID = <-pending:
			case <-time.After(2 * time.Second):
				t.Fatal("ask_pending not emitted")
			}
			if asks, open, err := svc.OpenInteractions(t.Context(), req.ProjectID, req.Session); err != nil || len(asks) != 1 || len(open) != 1 || asks[0].ID != askID {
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
					t.Fatalf("late resolve err = %v", err)
				}
			}
		}
	})

	t.Run("ColdRecoverSettleAbortedAndPrepareSteer", func(t *testing.T) {
		svc, req, workspace := operationFixture(t)
		recAcc, _ := externaljournal.NewRecord(externaljournal.OperationAccepted, "op-crash", 1, externaljournal.Accepted{CommandID: "c-crash", Fingerprint: "fp", Runtime: req.Input.Selection, InputMessageID: "m-crash"})
		recTool, _ := externaljournal.NewRecord(externaljournal.ToolStarted, "op-crash", 1, externaljournal.StartedTool{ExecutionID: "exec-write", Tool: "write", Arguments: json.RawMessage(`{}`), Recovery: externaljournal.NonReplayable})
		recAsk, _ := externaljournal.NewRecord(externaljournal.ToolStarted, "op-crash", 1, externaljournal.StartedTool{ExecutionID: "exec-ask", Tool: "ask", Arguments: json.RawMessage(`{"questions":[{"id":"q1","prompt":"Continue?"}]}`), Recovery: externaljournal.NonReplayable})
		must(t, req.Session.UpdateExternal(t.Context(), 1, func(session.ExternalState) (session.ExternalTransaction, error) {
			return session.ExternalTransaction{Records: []externaljournal.Record{recAcc, recTool, recAsk}, Message: agentschema.UserMessage("crash"), Metadata: session.MessageMetadata{MessageID: "m-crash"}}, nil
		}))
		must(t, svc.SettleAborted(t.Context(), req.ProjectID, req.Session, workspace, req.AttachmentRoot))
		hist := mustV(PrepareHistory(t.Context(), req.Session, "op-crash"))(t)
		if msgs := mustV(hist.Messages(t.Context()))(t); len(msgs) < 2 {
			t.Fatalf("Messages = %d", len(msgs))
		}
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
		op := mustV(svc.Start(t.Context(), req))(t)
		if out := op.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted || op.ConsumedGuidance() != 1 || out.Content != "Part2" {
			t.Fatalf("steered op = %+v consumed=%d", out, op.ConsumedGuidance())
		}
	})
}

func TestRuntimeBindingPermissionsNativeAndHistoryCompaction(t *testing.T) {
	sel := config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "gpt-5.4"}}
	t.Run("BindingLeaseRebuildAndStash", func(t *testing.T) {
		cacheRoot := t.TempDir()
		var seenResume []string
		rt := &Runtime{
			Selection: sel, CacheRoot: cacheRoot,
			Acquire: func(context.Context) (Adapter, func(), error) {
				return adapterFunc(func(_ context.Context, in Input, _ Host) (Result, error) {
					seenResume = append(seenResume, in.SessionID)
					if in.Text == "fail-turn" {
						return Result{}, errors.New("boom")
					}
					return Result{SessionID: "sid-1", Text: "ok", Settled: true}, nil
				}), func() {}, nil
			},
		}
		res := mustV(rt.Run(t.Context(), SessionRequest{Key: "k1", Boundary: "b1", Input: Input{Text: "first"}}, MaintenanceHost{}))(t)
		must(t, res.Session.Accept(t.Context(), "b2"))
		_ = res.Session.Close()

		resFail, err := rt.Run(t.Context(), SessionRequest{Key: "k1", Boundary: "b2", Input: Input{Text: "fail-turn"}}, MaintenanceHost{})
		if err == nil {
			t.Fatal("expected failure")
		}
		_ = resFail.Session.Close()

		res2 := mustV(rt.Run(t.Context(), SessionRequest{Key: "k1", Boundary: "b2", Input: Input{Text: "second"}}, MaintenanceHost{}))(t)
		if seenResume[len(seenResume)-1] != "sid-1" {
			t.Fatalf("expected restored sid-1, seen=%v", seenResume)
		}
		_ = res2.Session.Close()

		rebuilt := false
		rtRebuild := &Runtime{
			Selection: sel, CacheRoot: cacheRoot,
			Acquire: func(context.Context) (Adapter, func(), error) {
				return adapterFunc(func(_ context.Context, in Input, _ Host) (Result, error) {
					if in.SessionID != "" {
						return Result{}, ErrSessionUnavailable
					}
					rebuilt = len(in.History) == 1
					return Result{SessionID: "sid-new", Text: "rebuilt", Settled: true}, nil
				}), func() {}, nil
			},
		}
		res3 := mustV(rtRebuild.Run(t.Context(), SessionRequest{Key: "k1", Boundary: "b2", Input: Input{Text: "third", History: []Message{{Role: "user", Text: "past", Cursor: 1}}}}, MaintenanceHost{}))(t)
		if !rebuilt || res3.SessionID != "sid-new" {
			t.Fatalf("rebuild failed: rebuilt=%v res=%+v", rebuilt, res3)
		}
		_ = res3.Session.Close()
	})

	t.Run("PermissionsNativeObserverAndFailureKeys", func(t *testing.T) {
		roSel := config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "m1", Sandbox: config.CodexReadOnly}}
		ws := t.TempDir()
		extDir := t.TempDir()
		insideFile, attachedFile, secretFile := filepath.Join(ws, "in.md"), filepath.Join(extDir, "attached.md"), filepath.Join(extDir, "secret.md")
		must(t, os.WriteFile(insideFile, []byte("inside"), 0o600))
		must(t, os.WriteFile(attachedFile, []byte("attached"), 0o600))
		must(t, os.WriteFile(secretFile, []byte("top-secret"), 0o600))
		readDesc := agenttool.ToolDescriptor{Capability: config.AgentToolFilesystemRead, Source: agenttool.ToolSourceRead, MutationScope: agenttool.ToolMutationNone}
		if HostPermissionError(roSel, "p1", ws, ToolCall{Name: "write", Arguments: json.RawMessage(`{"path":"a.md"}`)}, agenttool.ToolDescriptor{Capability: "workspace", MutationScope: agenttool.ToolMutationWorkspace}, nil) == "" {
			t.Fatal("CodexReadOnly must block workspace mutation")
		}
		if reason := HostPermissionError(roSel, "p1", ws, ToolCall{Name: "todo", Arguments: json.RawMessage(`{}`)}, agenttool.ToolDescriptor{Capability: "todo", MutationScope: agenttool.ToolMutationSession}, nil); reason != "" {
			t.Fatalf("session todo blocked: %s", reason)
		}
		for _, sel := range []config.RuntimeSelection{
			roSel,
			{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "m1", Sandbox: config.CodexWorkspaceWrite}},
			{Kind: config.RuntimeCodex},
			{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "sonnet"}},
			{Kind: config.RuntimeGrok, Grok: &config.GrokRuntimeSettings{Model: "grok-4"}},
			{Kind: config.RuntimeAntigravity, Antigravity: &config.AntigravityRuntimeSettings{Model: "gemini"}},
		} {
			if reason := HostPermissionError(sel, "p1", ws, ToolCall{Name: "read", Arguments: json.RawMessage(`{"path":"in.md"}`)}, readDesc, nil); reason != "" {
				t.Fatalf("runtime %s blocked project read: %s", sel.Kind, reason)
			}
			if reason := HostPermissionError(sel, "p1", ws, ToolCall{Name: "read", Arguments: json.RawMessage(fmt.Sprintf(`{"path":%q}`, attachedFile))}, readDesc, []agentschema.Attachment{{RuntimePath: attachedFile}}); reason != "" {
				t.Fatalf("runtime %s blocked attached read: %s", sel.Kind, reason)
			}
			if reason := HostPermissionError(sel, "p1", ws, ToolCall{Name: "read", Arguments: json.RawMessage(`{"path":"skill://demo/SKILL.md"}`)}, readDesc, nil); reason != "" {
				t.Fatalf("runtime %s blocked resource URI read: %s", sel.Kind, reason)
			}
			if reason := HostPermissionError(sel, "p1", ws, ToolCall{Name: "read", Arguments: json.RawMessage(fmt.Sprintf(`{"path":%q}`, secretFile))}, readDesc, nil); reason == "" {
				t.Fatalf("runtime %s allowed unattached external read", sel.Kind)
			}
			if reason := HostPermissionError(sel, "p1", ws, ToolCall{Name: "read", Arguments: json.RawMessage(fmt.Sprintf(`{"path":%q,"Path":"."}`, secretFile))}, readDesc, nil); reason == "" {
				t.Fatalf("runtime %s allowed case-folded read bypass", sel.Kind)
			}
			if reason := HostPermissionError(sel, "p1", ws, ToolCall{Name: "read", Arguments: json.RawMessage(fmt.Sprintf(`{"path":%q,}`, secretFile))}, readDesc, nil); reason == "" {
				t.Fatalf("runtime %s allowed malformed JSON read bypass", sel.Kind)
			}
		}
		fullSel := config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "m1", Sandbox: config.CodexFullAccess}}
		if reason := HostPermissionError(fullSel, "p1", ws, ToolCall{Name: "read", Arguments: json.RawMessage(fmt.Sprintf(`{"path":%q}`, secretFile))}, readDesc, nil); reason != "" {
			t.Fatalf("CodexFullAccess blocked external read: %s", reason)
		}
		if reason := HostPermissionError(fullSel, "p1", ws, ToolCall{Name: "read", Arguments: json.RawMessage(fmt.Sprintf(`{"path":%q,"Path":"."}`, secretFile))}, readDesc, nil); reason == "" {
			t.Fatal("CodexFullAccess allowed case-folded read bypass")
		}
		var emitted []agentrun.Event
		host := &stubHost{
			onEmit: func(e agentrun.Event) error { emitted = append(emitted, e); return nil },
			onCall: func(_ context.Context, call ToolCall) (ToolResult, error) {
				if strings.HasPrefix(call.ID, "native-approval-") {
					return ToolResult{Success: true, Text: `{"schema":"ask.result.v1","id":"ask-1","status":"answered","answers":[{"question_id":"approval","selected_options":[{"id":"allow","label":"Allow"}]}]}`}, nil
				}
				return ToolResult{Success: true, Text: `{"schema":"ask.result.v1","id":"ask-1","status":"answered","answers":[{"question_id":"question_0","custom_input":"blue"}]}`}, nil
			},
		}
		in := Input{Workspace: "/secret/ws", StoreRoot: "/secret/store", Mode: OperationTurn, Tools: []Tool{{Name: "ask"}}}
		obs := NativeObserver{Input: in, Host: host}
		must(t, obs.Start("n1", "shell", json.RawMessage(`{"cmd":"cat /secret/ws/a.md"}`)))
		if err := obs.Close(); err != nil || len(emitted) != 2 || strings.Contains(string(emitted[0].Data.(NativeTool).Arguments), "/secret/ws") {
			t.Fatalf("NativeObserver err=%v emitted=%+v", err, emitted)
		}
		if strings.Contains(NativeResultText(json.RawMessage(`{"type":"image","data":"AAAA"}`)), "AAAA") {
			t.Fatal("NativeResultText leaked image bytes")
		}
		if ans := mustV(AskNative(t.Context(), host, in, "q1", []NativeQuestion{{ID: "color", Prompt: "Color?"}}))(t); len(ans["color"]) != 1 || ans["color"][0] != "blue" {
			t.Fatalf("AskNative = %+v", ans)
		}
		if !mustV(ApproveNative(t.Context(), host, in, "a1", "allow net"))(t) {
			t.Fatal("ApproveNative = false")
		}
		if raw := mustV(ElicitNative(t.Context(), host, in, "e1", NativeElicitation{Mode: "url", Message: "Open", URL: "https://example.com"}))(t); !strings.Contains(string(raw), "accept") {
			t.Fatalf("ElicitNative url = %s", raw)
		}
		if raw := mustV(ElicitNative(t.Context(), host, in, "e2", NativeElicitation{Mode: "form", Schema: json.RawMessage(`{"type":"object","properties":{"pw":{"type":"string","format":"password"}}}`)}))(t); !strings.Contains(string(raw), "decline") {
			t.Fatalf("ElicitNative secret = %s", raw)
		}
		if FailureKey(MarkContentPolicy(errors.New("x"))) != "agentRuntime.contentPolicyRejected" ||
			FailureKey(MarkMediaUnsupported(errors.New("x"))) != "agentRuntime.historyMediaUnsupported" ||
			FailureKey(ErrTurnNotConverged) != "agentRuntime.turnIncomplete" {
			t.Fatal("FailureKey mapping mismatch")
		}
	})

	t.Run("HistoryCompactionImagesAndDegrade", func(t *testing.T) {
		dir := t.TempDir()
		img := writeTestPNG(t, dir, "scene.png")
		var calls int
		var sawImage, leakedPath bool
		var saved externaljournal.Checkpoint
		adapter := adapterFunc(func(_ context.Context, in Input, _ Host) (Result, error) {
			if in.Mode != OperationSummarize {
				t.Fatalf("unexpected mode %q", in.Mode)
			}
			calls++
			for _, m := range in.History {
				leakedPath = leakedPath || strings.Contains(m.Text, dir)
				sawImage = sawImage || len(NativeImages(m.Attachments)) > 0
			}
			return Result{Text: "summary-xxxxxxxxxx", Usage: &agentschema.TokenUsage{TotalTokens: 15}}, nil
		})
		history := []Message{
			{Role: "user", Text: strings.Repeat("你", 20000), Cursor: 1, Attachments: []agentschema.Attachment{img}},
			{Role: "assistant", Text: strings.Repeat("好", 20000), Cursor: 2, ToolImages: []agentschema.Attachment{img}},
			{Role: "user", Text: "recent", Cursor: 3},
		}
		var usage *agentschema.TokenUsage
		out := mustV((HistoryPreparation{
			Adapter: adapter, Input: Input{Selection: sel, Text: "Next", History: history, HistoryBoundary: "b1"},
			AddUsage:       func(u *agentschema.TokenUsage) { usage = AddUsage(usage, u) },
			SaveCheckpoint: func(cp externaljournal.Checkpoint) error { saved = cp; return nil },
		}).Prepare(t.Context()))(t)
		if calls == 0 || !sawImage || leakedPath || saved.Summary == "" || saved.SourceStart != 1 || usage == nil || !strings.Contains(out.History[0].Text, "Canonical conversation checkpoint:") {
			t.Fatalf("calls=%d sawImage=%v leaked=%v saved=%+v usage=%+v", calls, sawImage, leakedPath, saved, usage)
		}
		calls = 0
		if out2 := mustV((HistoryPreparation{Adapter: adapter, Checkpoint: &saved, Input: Input{Selection: sel, Text: "Next", History: history, HistoryBoundary: "b2"}}).Prepare(t.Context()))(t); calls != 0 || !strings.Contains(out2.History[0].Text, saved.Summary) {
			t.Fatalf("checkpoint reuse failed: calls=%d", calls)
		}

		badImg := img
		badImg.RuntimePath = dir + "/missing.png"
		if _, err := (HistoryPreparation{Adapter: adapterFunc(func(context.Context, Input, Host) (Result, error) { return Result{Text: "sum"}, nil }), Force: true, Input: Input{Selection: sel, Text: "now", History: []Message{{Role: "user", Text: "a", Cursor: 1, Attachments: []agentschema.Attachment{badImg}}, {Role: "user", Text: "b", Cursor: 2}}}}).Prepare(t.Context()); err == nil || errors.Is(err, ErrSummaryUnavailable) {
			t.Fatalf("missing image must fail fatally, got %v", err)
		}
		savedFlag := false
		if out := mustV((HistoryPreparation{Adapter: adapterFunc(func(context.Context, Input, Host) (Result, error) { return Result{}, errors.New("policy refused") }), Force: true, SaveCheckpoint: func(externaljournal.Checkpoint) error { savedFlag = true; return nil }, Input: Input{Selection: sel, Text: "now", History: []Message{{Role: "user", Text: "a", Cursor: 1}, {Role: "user", Text: "b", Cursor: 2}}}}).Prepare(t.Context()))(t); savedFlag || len(out.History) != 2 {
			t.Fatalf("degrade failed: saved=%v len=%d", savedFlag, len(out.History))
		}
		if _, err := (HistoryPreparation{Adapter: adapterFunc(func(context.Context, Input, Host) (Result, error) { return Result{}, RetryableError(errors.New("eof")) }), Force: true, Input: Input{Selection: sel, Text: "now", History: []Message{{Role: "user", Text: "a", Cursor: 1}, {Role: "user", Text: "b", Cursor: 2}}}}).Prepare(t.Context()); !IsRetryable(err) {
			t.Fatalf("retryable error should propagate, got %v", err)
		}

		_, req, _ := operationFixture(t)
		rt := &Runtime{
			Selection: config.RuntimeSelection{Kind: config.RuntimeGrok, Grok: &config.GrokRuntimeSettings{Model: "grok-4"}}, CacheRoot: t.TempDir(),
			Acquire: func(context.Context) (Adapter, func(), error) {
				return adapterFunc(func(context.Context, Input, Host) (Result, error) {
					return Result{Text: "checkpointed", Settled: true}, nil
				}), func() {}, nil
			},
		}
		req.Runtime, req.Input.Selection = rt, rt.Selection
		req.LoadHistory = func(context.Context) ([]Message, error) {
			return []Message{{Role: "user", Text: "m1", Cursor: 1}, {Role: "assistant", Text: "m2", Cursor: 2}}, nil
		}
		res := mustV(CompactSession(t.Context(), req, func(ctx context.Context, p HistoryPreparation) (Input, error) {
			p.SaveCheckpoint = func(cp externaljournal.Checkpoint) error { return SaveStandaloneCheckpoint(ctx, req.Session, cp) }
			return p.Prepare(ctx)
		}))(t)
		if !res.Triggered || res.RuntimeManaged || !ProviderCompactionSupported(config.RuntimeCodex) || ProviderCompactionSupported(config.RuntimeAntigravity) || ProviderCompactionSupported(config.RuntimeGrok) {
			t.Fatalf("CompactSession = %+v", res)
		}
		obs := &MaintenanceObserver{Append: func(session.DisplayEvent) error { return nil }}
		_ = obs.Emit(agentrun.Event{Type: "context_compaction", Data: map[string]any{"id": "c1", "status": "completed", "phase": "agent"}})
		if _, err := obs.CallTool(t.Context(), ToolCall{ID: "1", Name: "x", Arguments: json.RawMessage(`{}`)}); !obs.Completed || err == nil {
			t.Fatalf("MaintenanceObserver completed=%v err=%v", obs.Completed, err)
		}
	})
}

func TestServiceExternalHostReadBoundary(t *testing.T) {
	const pngURL = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aKX0AAAAASUVORK5CYII="
	extDir := t.TempDir()
	secret := filepath.Join(extDir, "secret.md")
	must(t, os.WriteFile(secret, []byte("NEVER_LEAK_SECRET\n"), 0o600))

	cases := []struct {
		name      string
		selection config.RuntimeSelection
	}{
		{"claude", config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "sonnet"}}},
		{"antigravity", config.RuntimeSelection{Kind: config.RuntimeAntigravity, Antigravity: &config.AntigravityRuntimeSettings{Model: "gemini"}}},
		{"grok", config.RuntimeSelection{Kind: config.RuntimeGrok, Grok: &config.GrokRuntimeSettings{Model: "grok-4"}}},
		{"codex_readonly", config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "fixture-model", Sandbox: config.CodexReadOnly}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, req, workspace := operationFixture(t)
			must(t, os.WriteFile(filepath.Join(workspace, "in.md"), []byte("project-ok\n"), 0o600))
			files := mustV(agentattachment.Materialize(req.AttachmentRoot, agentattachment.SessionScope(req.Session.ID), req.CommandID, []agentattachment.Upload{{Name: "ref.png", DataURL: pngURL}}))(t)
			attached := files[0].RuntimePath
			sel := tc.selection
			saved := mustV(req.Session.SetRuntimeConfig(conversationconfig.Config{AgentKind: config.AgentKindGeneral, Runtime: &sel}, req.Revision))(t)
			req.Revision = saved.Revision
			req.Input.Selection = sel
			req.Input.Attachments = files
			req.Adapter = adapterFunc(func(ctx context.Context, _ Input, host Host) (Result, error) {
				if res, err := host.CallTool(ctx, ToolCall{ID: "r-in", Name: "read", Arguments: json.RawMessage(`{"path":"in.md"}`)}); err != nil || !res.Success || !strings.Contains(res.Text, "project-ok") {
					t.Fatalf("project read failed: %+v err=%v", res, err)
				}
				if res, err := host.CallTool(ctx, ToolCall{ID: "r-att", Name: "read", Arguments: json.RawMessage(fmt.Sprintf(`{"path":%q}`, attached))}); err != nil || !res.Success {
					t.Fatalf("attached read failed: %+v err=%v", res, err)
				}
				for idx, raw := range []string{
					fmt.Sprintf(`{"path":%q}`, secret),
					fmt.Sprintf(`{"path":%q,"Path":"."}`, secret),
					fmt.Sprintf(`{"path":%q,}`, secret),
				} {
					res, err := host.CallTool(ctx, ToolCall{ID: fmt.Sprintf("r-block-%d", idx), Name: "read", Arguments: json.RawMessage(raw)})
					if err != nil {
						t.Fatalf("blocked read returned transport err: %v", err)
					}
					if res.Success || strings.Contains(res.Text, "NEVER_LEAK_SECRET") {
						t.Fatalf("external read bypass succeeded for %s raw=%s res=%+v", tc.name, raw, res)
					}
				}
				return Result{Text: "done", Settled: true}, nil
			})
			op := mustV(svc.Start(t.Context(), req))(t)
			if out := op.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted {
				t.Fatalf("Wait = %+v", out)
			}
		})
	}
}
