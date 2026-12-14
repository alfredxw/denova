package conversationapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"denova/config"
	"denova/internal/agents"
	agentchat "denova/internal/agents/chat"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/runtime/external"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"
	"denova/internal/book"
	projectdomain "denova/internal/project"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

func must[T any](v T, err error) func(testing.TB) T {
	return func(tb testing.TB) T {
		tb.Helper()
		if err != nil {
			tb.Fatal(err)
		}
		return v
	}
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type recoveryAdapter func(context.Context, external.Input, external.Host) (external.Result, error)

func (recoveryAdapter) Version() string { return "fixture" }
func (a recoveryAdapter) Run(ctx context.Context, input external.Input, host external.Host) (external.Result, error) {
	return a(ctx, input, host)
}

type externalFixture struct {
	runtime   Runtime
	built     Execution
	engines   *agentruntime.Engines
	selection config.RuntimeSelection
	options   agentrun.Options
}

func (fx externalFixture) prepare(t *testing.T, req agentchat.ChatRequest, continuesID string) external.StartRequest {
	t.Helper()
	return must(prepareExternal(t.Context(), fx.runtime, req, ProjectConversation(fx.runtime, req), *fx.built.external, fx.options, continuesID, nil))(t)
}

func newExternalFixture(t *testing.T, kind string, engine config.RuntimeID, sessionCfg conversationconfig.Config, mutateCfg func(*config.Config)) externalFixture {
	t.Helper()
	root := t.TempDir()
	workspace := filepath.Join(root, "project")
	mustOK(t, os.MkdirAll(workspace, 0o700))
	sel := config.RuntimeSelection{Kind: engine}
	switch engine {
	case config.RuntimeCodex:
		sel.Codex = &config.CodexRuntimeSettings{Model: "fixture"}
	case config.RuntimeClaude:
		sel.Claude = &config.ClaudeRuntimeSettings{Model: "fixture"}
	case config.RuntimeAntigravity:
		sel.Antigravity = &config.AntigravityRuntimeSettings{Model: "fixture"}
	case config.RuntimeGrok:
		sel.Grok = &config.GrokRuntimeSettings{Model: "fixture", ContextWindow: 500000}
	}
	cfg := config.Config{Workspace: workspace, ProjectID: "project", ProjectStoreDir: filepath.Join(root, "store"), DenovaDir: root, ActiveAgentRuntime: &sel}
	if mutateCfg != nil {
		mutateCfg(&cfg)
	}
	store := must(session.NewStore(filepath.Join(cfg.ProjectStoreDir, "sessions")))(t)
	t.Cleanup(func() { _ = store.Close() })
	sessionCfg.AgentKind, sessionCfg.Runtime = kind, &sel
	sess := must(store.GetOrCreateWithRuntimeConfig("session", sessionCfg))(t)
	rt := Runtime{
		ProjectID: cfg.ProjectID, ProjectStore: cfg.ProjectStoreDir, ProjectType: projectdomain.TypeGeneral,
		AgentKind: kind, Session: sess, Config: cfg, Workspace: workspace, BookService: book.NewService(workspace),
	}
	if kind == config.AgentKindIDE {
		rt.ProjectType, rt.State = projectdomain.TypeBook, book.NewState(workspace)
		mustOK(t, rt.State.InitWorkspace())
	}
	engines := agentruntime.NewEngines()
	t.Cleanup(func() { _ = engines.Close() })
	built := must(BuildExecution(t.Context(), rt, agents.AgentHostCapabilities{}, engines, ""))(t)
	return externalFixture{
		runtime: rt, built: built, engines: engines, selection: sel,
		options: agentrun.Options{ProjectID: cfg.ProjectID, SessionID: sess.ID, AgentKind: kind, Mode: "agent_chat"},
	}
}

func TestExternalPreparationUsesProductContextWithoutNativeModel(t *testing.T) {
	for _, kind := range []string{config.AgentKindIDE, config.AgentKindGeneral} {
		t.Run(kind, func(t *testing.T) {
			fx := newExternalFixture(t, kind, config.RuntimeCodex, conversationconfig.Config{
				ProfileID: "deleted-native-model", ThinkingLevel: "medium", ApprovalMode: config.AgentApprovalMode("write"),
			}, nil)
			if fx.built.external == nil || fx.built.native.Definition.Model != nil {
				t.Fatal("external execution must be assembled independently of Native Agent")
			}
			foundAsk := false
			for _, def := range fx.built.external.Tools {
				if info := must(def.Tool.Info(t.Context()))(t); info.Name == "ask" {
					foundAsk = true
				}
			}
			if !foundAsk {
				t.Fatal("external product assembly omitted Ask")
			}
			if _, err := BuildExecution(t.Context(), fx.runtime, agents.AgentHostCapabilities{}, fx.engines, "automation"); err == nil {
				t.Fatal("automation used an external runtime")
			}
		})
	}
}

func TestExternalPreparationDefersCanonicalHistory(t *testing.T) {
	for _, kind := range []string{config.AgentKindIDE, config.AgentKindGeneral} {
		for _, engine := range []config.RuntimeID{config.RuntimeCodex, config.RuntimeClaude} {
			t.Run(fmt.Sprintf("%s/%s", kind, engine), func(t *testing.T) {
				fx := newExternalFixture(t, kind, engine, conversationconfig.Config{}, nil)
				mustOK(t, fx.runtime.Session.Append(agentschema.UserMessage("Keep the original ending.")))
				mustOK(t, os.WriteFile(filepath.Join(fx.runtime.Workspace, "reference.txt"), []byte("The ending stays at the harbor."), 0o600))
				cacheRoot := t.TempDir()
				for turn := range 3 {
					req := agentchat.ChatRequest{CommandID: fmt.Sprintf("continue-%d", turn), Message: fmt.Sprintf("Continue scene %d.", turn)}
					prep := fx.prepare(t, req, "")
					if len(prep.Input.History) != 0 {
						t.Fatalf("admission eagerly loaded %d historical messages", len(prep.Input.History))
					}
					loads, attempts := 0, 0
					load := prep.LoadHistory
					prep.LoadHistory = func(ctx context.Context) ([]external.Message, error) {
						loads++
						if turn == 1 {
							t.Fatal("aligned provider continuation read canonical history")
						}
						return load(ctx)
					}
					adapter := recoveryAdapter(func(ctx context.Context, input external.Input, host external.Host) (external.Result, error) {
						attempts++
						if input.SessionID != "" {
							if len(input.History) != 0 || loads != 0 {
								t.Fatal("resumed provider received reconstructed history")
							}
							if turn == 2 {
								return external.Result{}, external.ErrSessionUnavailable
							}
						} else {
							if loads != 1 || len(input.History) == 0 || input.History[0].Text != "Keep the original ending." {
								t.Fatalf("cold reconstruction lost original history: loads=%d messages=%+v", loads, input.History)
							}
							toolFound := false
							for _, m := range input.History {
								if strings.Contains(m.Text, req.Message) {
									t.Fatal("reconstruction duplicated the newly admitted input")
								}
								toolFound = toolFound || strings.Contains(m.Text, "The ending stays at the harbor.")
							}
							if turn == 2 && (!toolFound || len(input.History) != 6) {
								t.Fatalf("fallback lost canonical messages or tool observations: %+v", input.History)
							}
						}
						if turn == 0 {
							if res, err := host.CallTool(ctx, external.ToolCall{ID: "reference", Name: "read", Arguments: json.RawMessage(`{"path":"reference.txt"}`)}); err != nil || !res.Success {
								t.Fatalf("read reference: %+v, %v", res, err)
							}
						}
						return external.Result{SessionID: "provider-session", Text: fmt.Sprintf("Scene %d complete.", turn)}, nil
					})
					prep.Runtime = &external.Runtime{
						Selection: fx.selection, CacheRoot: cacheRoot,
						Acquire: func(context.Context) (external.Adapter, func(), error) { return adapter, func() {}, nil },
					}
					op := must(fx.engines.Operations.Start(t.Context(), prep))(t)
					if outcome := op.Wait(t.Context()); outcome.Status != agentrun.OutcomeCompleted {
						t.Fatalf("turn %d failed: %+v", turn, outcome)
					}
					wantAttempts, wantLoads := 1, 1
					if turn == 1 {
						wantLoads = 0
					} else if turn == 2 {
						wantAttempts = 2
					}
					if attempts != wantAttempts || loads != wantLoads {
						t.Fatalf("turn %d: attempts=%d loads=%d", turn, attempts, loads)
					}
				}
			})
		}
	}
}

func TestExternalRecoveryAndConfigRevisionBump(t *testing.T) {
	t.Run("committed_continuation", func(t *testing.T) {
		fx := newExternalFixture(t, config.AgentKindGeneral, config.RuntimeCodex, conversationconfig.Config{}, nil)
		initial := agentchat.ChatRequest{CommandID: "initial", Message: "Inspect the result"}
		continuesID := ""
		for idx, cmd := range []string{"initial", "resumed-attempt"} {
			prep := fx.prepare(t, agentchat.ChatRequest{CommandID: cmd, Message: "Inspect the result"}, continuesID)
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(context.Canceled)
			prep.InputCommandID, prep.GuidanceCount = initial.CommandID, idx
			prep.Adapter = recoveryAdapter(func(context.Context, external.Input, external.Host) (external.Result, error) {
				if idx == 0 {
					cancel(external.ErrSuspended)
					return external.Result{Text: "Partial evidence"}, ctx.Err()
				}
				return external.Result{Text: "Confirmed completion"}, nil
			})
			op := must(fx.engines.Operations.Start(ctx, prep))(t)
			outcome := op.Wait(ctx)
			if idx == 0 {
				continuesID = string(op.Receipt().OperationID)
			} else if outcome.Status != agentrun.OutcomeCompleted {
				t.Fatalf("continuation failed: %+v", outcome)
			}
		}
		before := must(fx.runtime.Session.ReadCanonicalMessages(t.Context()))(t)
		cycle := must(fx.built.ExternalFactory(initial, ProjectConversation(fx.runtime, initial), fx.options)(t.Context(), agentruntime.ExternalCycleInput{
			Request: initial, Resume: true,
			Guidance: []agentchat.ChatRequest{{CommandID: "first", Message: "Check it"}, {CommandID: "late", Message: "Check one more item"}},
		}, nil, nil))(t)
		if outcome := cycle.Wait(t.Context()); outcome.Status != agentrun.OutcomeCompleted {
			t.Fatalf("canonical continuation re-executed: %+v", outcome)
		}
		if receipt, ok := cycle.(interface{ ConsumedGuidance() int }); !ok || receipt.ConsumedGuidance() != 1 {
			t.Fatal("late guidance incorrectly acknowledged")
		}
		if after := must(fx.runtime.Session.ReadCanonicalMessages(t.Context()))(t); len(after) != len(before) {
			t.Fatalf("recovery wrote extra messages: %d -> %d", len(before), len(after))
		}
	})

	t.Run("config_revision_bump_after_interruption", func(t *testing.T) {
		fx := newExternalFixture(t, config.AgentKindGeneral, config.RuntimeCodex, conversationconfig.Config{}, nil)
		firstReq := agentchat.ChatRequest{CommandID: "cmd-1", Message: "Start task"}
		prep := fx.prepare(t, firstReq, "")
		pauseCtx, pause := context.WithCancelCause(t.Context())
		defer pause(context.Canceled)
		prep.InputCommandID = firstReq.CommandID
		prep.Adapter = recoveryAdapter(func(context.Context, external.Input, external.Host) (external.Result, error) {
			pause(external.ErrSuspended)
			return external.Result{Text: "Partial"}, pauseCtx.Err()
		})
		if outcome := must(fx.engines.Operations.Start(pauseCtx, prep))(t).Wait(pauseCtx); outcome.Status != agentrun.OutcomeSuspended {
			t.Fatalf("first outcome = %+v, want suspended", outcome)
		}
		snap, _ := fx.runtime.Session.RuntimeConfig()
		nextCfg := snap.Config.Clone()
		nextCfg.Runtime.Codex.Model = "model-2"
		_ = must(fx.runtime.Session.SetRuntimeConfig(nextCfg, snap.Revision))(t)
		fx.runtime.Config.ActiveAgentRuntime = nextCfg.Runtime
		prep2 := fx.prepare(t, agentchat.ChatRequest{CommandID: "cmd-2", Message: "New task after abort"}, "")
		if prep2.ContinuesOperationID != "" || prep2.Revision != 2 {
			t.Fatalf("prepare after bump: cont=%q rev=%d", prep2.ContinuesOperationID, prep2.Revision)
		}
		prep2.Adapter = recoveryAdapter(func(context.Context, external.Input, external.Host) (external.Result, error) {
			return external.Result{Text: "Completed"}, nil
		})
		if outcome := must(fx.engines.Operations.Start(t.Context(), prep2))(t).Wait(t.Context()); outcome.Status != agentrun.OutcomeCompleted {
			t.Fatalf("second outcome = %+v", outcome)
		}
	})
}

func TestExternalRetryRestartsProviderThroughRecoveryEntry(t *testing.T) {
	fx := newExternalFixture(t, config.AgentKindGeneral, config.RuntimeCodex, conversationconfig.Config{}, nil)
	initial := agentchat.ChatRequest{CommandID: "retry-input", Message: "Inspect the result"}
	var providerCalls atomic.Int32
	adapter := recoveryAdapter(func(context.Context, external.Input, external.Host) (external.Result, error) {
		if providerCalls.Add(1) == 1 {
			return external.Result{Text: "Partial evidence"}, external.RetryableError(errors.New("stream EOF"))
		}
		return external.Result{Text: "Confirmed completion"}, nil
	})
	prep := fx.prepare(t, initial, "")
	prep.InputCommandID, prep.Adapter = initial.CommandID, adapter
	first := must(fx.engines.Operations.Start(t.Context(), prep))(t)
	if outcome := first.Wait(t.Context()); outcome.Status != agentrun.OutcomeFailed {
		t.Fatalf("first outcome=%+v", outcome)
	}
	if replayed, err := fx.engines.Operations.Start(t.Context(), prep); err != nil || !replayed.Replayed() || replayed.Wait(t.Context()).Status != agentrun.OutcomeFailed || providerCalls.Load() != 1 {
		t.Fatalf("replayed failure mismatch: err=%v calls=%d", err, providerCalls.Load())
	}
	prep2 := fx.prepare(t, agentchat.ChatRequest{CommandID: "resume-retry", Message: "Continue the accepted task.", InputVisibility: agentrun.InputModelOnly}, "")
	prep2.InputCommandID, prep2.Adapter = initial.CommandID, adapter
	second := must(fx.engines.Operations.Start(t.Context(), prep2))(t)
	if second.Replayed() || second.Receipt().OperationID == first.Receipt().OperationID {
		t.Fatal("recovery did not start fresh op")
	}
	if outcome := second.Wait(t.Context()); outcome.Status != agentrun.OutcomeCompleted || providerCalls.Load() != 2 {
		t.Fatalf("recovery outcome=%+v calls=%d", outcome, providerCalls.Load())
	}
	userInputs := 0
	for _, m := range must(fx.runtime.Session.ReadCanonicalMessages(t.Context()))(t) {
		if m.Role == "user" && m.Content == initial.Message {
			userInputs++
		}
	}
	if userInputs != 1 {
		t.Fatalf("user inputs = %d, want 1", userInputs)
	}
	failed, completed := 0, 0
	mustOK(t, fx.runtime.Session.ReadExternal(t.Context(), func(state session.ExternalState) error {
		for _, op := range state.Projection.Operations {
			if op.CommandID != initial.CommandID && op.InputCommandID != initial.CommandID {
				continue
			}
			switch op.Status {
			case externaljournal.Failed:
				failed++
			case externaljournal.Completed:
				completed++
			}
		}
		return nil
	}))
	if failed != 1 || completed != 1 {
		t.Fatalf("projection failed=%d completed=%d", failed, completed)
	}
}

func TestExternalStandingInstructionsUseSystemChannel(t *testing.T) {
	const sentinel, turnNote = "NARRATE_IN_SECOND_PERSON_SENTINEL", "Use the requested character's voice."
	for _, engine := range []config.RuntimeID{config.RuntimeCodex, config.RuntimeClaude, config.RuntimeAntigravity, config.RuntimeGrok} {
		t.Run(string(engine), func(t *testing.T) {
			fx := newExternalFixture(t, config.AgentKindIDE, engine, conversationconfig.Config{}, func(cfg *config.Config) {
				cfg.ActiveCustomAgentID = "writer"
				cfg.CustomAgents = []config.CustomAgentConfig{{
					ID: "writer", Name: "Writer", Contract: config.AgentContractWritingPrimary,
					ContextBindings: []config.AgentContextBinding{{ID: "voice", Slot: config.AgentContextSlotTurn, Purpose: "Apply voice", Content: turnNote, HardLimitBytes: 1024}},
				}}
			})
			mustOK(t, os.WriteFile(filepath.Join(fx.runtime.Workspace, book.CreatorFileName), []byte(sentinel), 0o600))
			req := agentchat.ChatRequest{CommandID: "turn", Message: "Continue the scene."}
			prep := fx.prepare(t, req, "")
			inInstr, inText := strings.Contains(prep.Input.Instructions, sentinel), strings.Contains(prep.Input.Text, sentinel)
			if wantSystem := engine != config.RuntimeGrok; wantSystem && (!inInstr || inText) || !wantSystem && (inInstr || !inText) {
				t.Fatalf("%s channel mismatch: instructions=%v text=%v", engine, inInstr, inText)
			}
			if strings.Contains(prep.Input.Instructions, turnNote) || strings.Count(prep.Input.Text, turnNote) != 1 ||
				strings.Count(prep.Input.Text, req.Message) != 1 || !strings.HasSuffix(prep.Input.Text, req.Message) ||
				prep.Message.Content != req.Message {
				t.Fatalf("%s misplaced turn binding or altered message", engine)
			}
		})
	}
}

func TestPageContextSurvivesDurableInputAndUsesProjectPreparation(t *testing.T) {
	snapshot := json.RawMessage(`{"pageId":"page-one","selection":{"x":0.2},"references":["reference-one"]}`)
	req := agentchat.CaptureChatRequestCallerInput(agentchat.ChatRequest{
		CommandID: "command-one", Message: "Change this image", WritingSkill: "novel-lite",
		PageContext: &agentchat.PageContext{PluginID: "example.art", PageID: "studio", Data: snapshot},
	})
	copy(snapshot, []byte(`{"pageId":"page-two"}`))
	restored := agentchat.CallerView(req).Request()
	if !strings.Contains(string(restored.PageContext.Data), "page-one") {
		t.Fatal("page changed after admission")
	}
	input := must(lifecycle.TurnInput(lifecycle.TurnStart, restored, agentrun.Options{}))(t)
	if native, err := lifecycle.DecodeTurnHostData(input); err != nil || native.ChatRequest().PageContext == nil || string(native.ChatRequest().PageContext.Data) != string(restored.PageContext.Data) {
		t.Fatalf("Native recovery lost page snapshot: %v", err)
	}
	encoded := must(json.Marshal(agentruntime.ExternalCycleInput{Request: restored}))(t)
	var cold agentruntime.ExternalCycleInput
	if err := json.Unmarshal(encoded, &cold); err != nil || string(cold.Request.PageContext.Data) != string(restored.PageContext.Data) {
		t.Fatalf("cold recovery lost page snapshot: %v", err)
	}
	store := must(session.NewStore(t.TempDir()))(t)
	defer store.Close()
	sess := must(store.GetOrCreate("page-test"))(t)
	called := false
	adapter := Runtime{
		ProjectID: "project-one", ProjectType: projectdomain.TypeGeneral, AgentKind: config.AgentKindGeneral,
		Session: sess, Workspace: t.TempDir(), Config: config.Config{DenovaDir: t.TempDir()},
		PageInstructions: func(_ context.Context, projectID, pluginID, pageID string) (string, error) {
			if projectID != "project-one" || pluginID != "example.art" || pageID != "studio" {
				t.Fatal("wrong page scope")
			}
			called = true
			return "Use the page's image tools.", nil
		},
	}
	_, prepared, err := Prepare(t.Context(), adapter, cold.Request)
	if err != nil || !called || prepared.PageInstructions == "" || prepared.WritingSkill != "" {
		t.Fatalf("page prepare failed: called=%v err=%v", called, err)
	}
	prepared.PageContext.Data = json.RawMessage(`"` + strings.Repeat("x", 32<<10) + `"`)
	if _, _, err := Prepare(t.Context(), adapter, prepared); err == nil {
		t.Fatal("oversized page context accepted")
	}
}
