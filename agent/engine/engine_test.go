package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentcontext "github.com/alfredxw/denova/agent/context"
	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	"github.com/alfredxw/denova/agent/internal/testkit"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
	agenttoolresult "github.com/alfredxw/denova/agent/tool/result"
)

type testPermissionPolicy struct {
	decision agentpermission.PermissionResolvedDecision
	resolve  atomic.Int32
}

func (*testPermissionPolicy) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "permission.test", Version: 1}
}
func (*testPermissionPolicy) Evaluate(context.Context, agentpermission.PermissionRequest) (agentpermission.PermissionDecision, error) {
	return agentpermission.PermissionDecision{
		Kind: agentpermission.PermissionAsk, Reason: agentinteraction.LocalizedText{Chinese: "需要确认测试权限。", English: "Confirm the test permission."},
		Details: agentpermission.PermissionDetails{CanRemember: true},
	}, nil
}
func (p *testPermissionPolicy) Resolve(context.Context, agentpermission.PermissionResolveRequest) (agentpermission.PermissionResolvedDecision, error) {
	p.resolve.Add(1)
	return p.decision, nil
}

type testMutableToolset struct{ definitions []agenttool.ToolDefinition }

func (*testMutableToolset) Identity() agentschema.CapabilityIdentity { return agentschema.CapabilityIdentity{Kind: "tools.test", Version: 1} }
func (s *testMutableToolset) PrepareTools(context.Context, agenttool.ToolRequest) ([]agenttool.ToolDefinition, error) {
	return append([]agenttool.ToolDefinition(nil), s.definitions...), nil
}

type testMutableContext struct {
	body        string
	unavailable bool
	calls       int
}

func (*testMutableContext) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.prepared-context", Version: 1}
}
func (s *testMutableContext) Materialize(context.Context, agentcontext.ContextRequest) ([]agentschema.ContextFragment, error) {
	s.calls++
	if s.unavailable {
		return nil, errors.New("source unavailable")
	}
	return []agentschema.ContextFragment{{
		Source: "project", Purpose: "accepted project instruction", Resource: "AGENTS.md",
		Stability: agentschema.ContextStablePrefix, Placement: agentschema.ContextLeadingMessage, Content: s.body, HardLimit: 4096,
	}}, nil
}

type artifactStorageProbe struct{ calls int }

func (*artifactStorageProbe) Identity() agentschema.CapabilityIdentity { return agentschema.CapabilityIdentity{Kind: "test.artifact_storage", Version: 1} }
func (*artifactStorageProbe) BeginToolArtifact(context.Context, agenttool.ToolArtifactRequest) (agenttool.ToolArtifactWriter, error) { return nil, errors.New("unused") }
func (*artifactStorageProbe) VerifyToolArtifact(context.Context, agentschema.ToolArtifactRef, agenttool.ToolArtifactRequest) error { return nil }
func (s *artifactStorageProbe) ResolveToolArtifactPath(context.Context, string) (string, error) {
	s.calls++
	return fmt.Sprintf("/runtime/artifacts/projection-%d.txt", s.calls), nil
}

type funcResultProcessor struct {
	id      agentschema.CapabilityIdentity
	process func(context.Context, agenttoolresult.ToolResultProcessRequest) (agentschema.ToolResult, error)
}

func (p funcResultProcessor) Identity() agentschema.CapabilityIdentity {
	if p.id.Kind == "" {
		return agentschema.CapabilityIdentity{Kind: "test.result_processor", Version: 1}
	}
	return p.id
}
func (p funcResultProcessor) Process(ctx context.Context, req agenttoolresult.ToolResultProcessRequest) (agentschema.ToolResult, error) {
	return p.process(ctx, req)
}

type testHookMW struct {
	agentmiddleware.BaseMiddleware
	beforeAgent func(context.Context, *agentmiddleware.RunContext) (context.Context, *agentmiddleware.RunContext, error)
	beforeModel func(context.Context, *agentmodel.ModelCall, *agentmiddleware.ModelContext) (context.Context, *agentmodel.ModelCall, error)
	afterAgent  func(context.Context, *agentmiddleware.RunState) (context.Context, error)
	wrapTool    func(agentmiddleware.ToolCallEndpoint, *agentmiddleware.ToolContext) agentmiddleware.ToolCallEndpoint
}

func (m *testHookMW) BeforeAgent(ctx context.Context, rc *agentmiddleware.RunContext) (context.Context, *agentmiddleware.RunContext, error) {
	if m.beforeAgent != nil {
		return m.beforeAgent(ctx, rc)
	}
	return ctx, rc, nil
}
func (m *testHookMW) BeforeModelCall(ctx context.Context, call *agentmodel.ModelCall, mc *agentmiddleware.ModelContext) (context.Context, *agentmodel.ModelCall, error) {
	if m.beforeModel != nil {
		return m.beforeModel(ctx, call, mc)
	}
	return ctx, call, nil
}
func (m *testHookMW) AfterAgent(ctx context.Context, state *agentmiddleware.RunState) (context.Context, error) {
	if m.afterAgent != nil {
		return m.afterAgent(ctx, state)
	}
	return ctx, nil
}
func (m *testHookMW) WrapToolCall(_ context.Context, ep agentmiddleware.ToolCallEndpoint, tc *agentmiddleware.ToolContext) (agentmiddleware.ToolCallEndpoint, error) {
	if m.wrapTool != nil {
		return m.wrapTool(ep, tc), nil
	}
	return ep, nil
}

type recoveryHistory struct {
	head     agentcanonical.CanonicalHistoryHead
	messages []*agentschema.Message
}

func (s recoveryHistory) CanonicalHistoryHead(context.Context) (agentcanonical.CanonicalHistoryHead, error) { return s.head, nil }
func (s recoveryHistory) CanonicalMessages(context.Context) ([]*agentschema.Message, error) { panic("recovery must use the streaming visitor") }
func (s recoveryHistory) VisitCanonicalMessages(_ context.Context, visit func(*agentschema.Message) error) error {
	for _, m := range s.messages {
		if err := visit(m.Clone()); err != nil {
			return err
		}
	}
	return nil
}

type refusedWindowHistory struct{ recoveryHistory }

func (refusedWindowHistory) ReadCanonicalWindow(context.Context, int, *agenthistory.HistoryArchive) ([]*agentschema.Message, error) {
	return nil, fmt.Errorf("%w: aligned message count changed (1 != 2)", agentcanonical.ErrInvalidCanonicalMessages)
}

func compactionValidationSnapshot(messages []*agentschema.Message, stable int) *agentmodel.ModelRequestSnapshot {
	return (&modelCall{Model: testkit.NewScriptedModel(), Messages: messages, stablePrefixMessages: stable}).Snapshot()
}

func materializeTestPrep(t *testing.T, ctx context.Context, def Definition, key agentsession.Key, text string, reason TurnReason) preparedDefinition {
	t.Helper()
	prep := testkit.Must(prepareDefinition(ctx, def, PrepareRequest{
		Session: agentschema.SessionView{Key: key}, Run: agentschema.RunView{ID: "run", CommandID: "command", Cycle: 1},
		Input: agentschema.Text(text), Reason: reason,
	}))(t)
	prep.state.DefinitionOperationID, prep.state.DefinitionCommandID, prep.state.DefinitionCycle = "run", "command", 1
	prep.state.PreparationStage = enginePreparationMaterialized
	prep.state.MaterializedFingerprint, _ = materializedDefinitionFingerprint(prep)
	return prep
}

func TestResolveInteractionFences(t *testing.T) {
	t.Run("persisted_ask_bypasses_materialized_check_while_permission_keeps_fence", func(t *testing.T) {
		ctx, key := t.Context(), agentsession.Named("persisted-interaction")
		def := Definition{Key: "persisted-def", Name: "persisted", Model: testkit.NewScriptedModel(), ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.model", Version: 1}}
		prep := testkit.Must(prepareDefinitionBase(ctx, def, PrepareRequest{
			Session: agentschema.SessionView{Key: key}, Run: agentschema.RunView{ID: "op-1", CommandID: "cmd-1", Cycle: 1},
			Input: agentschema.Text("continue"), Reason: TurnReasonInteraction,
		}))(t)
		state, _ := json.Marshal(engineTranscript{
			Version: engineTranscriptVersion, DefinitionKey: prep.state.DefinitionKey, BehaviorKey: prep.state.BehaviorKey,
			PreparationStage: enginePreparationMaterialized, MaterializedFingerprint: "previous-materialized-definition",
		})
		eng := &Engine{source: def, key: key}
		snap := TurnSnapshot{CommandID: "cmd-1", OperationID: "op-1", Cycle: 1, Input: UserInput{Text: "continue"}, State: state}

		askReq := json.RawMessage(`{"id":"ask-1","kind":"ask","allow_other":true,"questions":[{"id":"scope","prompt":{"zh":"选择范围","en":"Choose scope"},"options":[{"value":"small","label":{"zh":"小","en":"Small"},"recommended":true},{"value":"large","label":{"zh":"大","en":"Large"}}]}]}`)
		res, err := eng.ResolveInteraction(ctx, snap, InteractionSnapshot{ID: "ask-1", OperationID: "op-1", Cycle: 1, Request: askReq},
			agentinteraction.InteractionResponse{Answers: []agentinteraction.InteractionAnswer{{QuestionID: "scope", Values: []string{"small"}}}})
		if err != nil || len(res.Answers) != 1 || res.Answers[0].QuestionID != "scope" || res.Answers[0].Values[0] != "small" {
			t.Fatalf("ask resolution=%#v err=%v", res, err)
		}
		_, err = eng.ResolveInteraction(ctx, snap, InteractionSnapshot{ID: "perm-1", OperationID: "op-1", Cycle: 1, Request: json.RawMessage(`{"id":"perm-1","kind":"permission"}`)},
			agentinteraction.InteractionResponse{Permission: agentinteraction.PermissionDeny})
		if !errors.Is(err, agentschema.ErrDefinitionMismatch) || !strings.Contains(err.Error(), "materialized Definition changed") {
			t.Fatalf("permission err=%v, want materialized mismatch", err)
		}
	})

	t.Run("permission_authorization_fences", func(t *testing.T) {
		for _, scenario := range []string{"context_unavailable", "schema_changed", "descriptor_changed", "tool_removed", "policy_changed", "legacy_context_changed", "legacy_unchanged"} {
			t.Run(scenario, func(t *testing.T) {
				ctx := t.Context()
				tool, _ := agenttool.InferTool("inspect", "Inspect a chapter", func(context.Context, struct{}) (string, error) { return "inspected", nil })
				tools := &testMutableToolset{definitions: []agenttool.ToolDefinition{testToolDefinition(tool)}}
				ctxSrc := &testMutableContext{body: "Original chapter"}
				policy := &testPermissionPolicy{decision: agentpermission.PermissionResolvedDecision{Allowed: true}}
				def := Definition{Key: "permission-contract", Name: "test", Model: testkit.NewScriptedModel(), Tools: tools, Context: ctxSrc, Permission: policy}
				key := agentsession.Named("permission-contract")
				prep := materializeTestPrep(t, ctx, def, key, "inspect", TurnReasonInteraction)
				state, _ := prep.encode(nil, nil, 0)
				pres := agentpermission.PermissionPresentation(agentpermission.PermissionRequest{Tool: "inspect", CallID: "call", Arguments: json.RawMessage(`{}`)},
					agentpermission.PermissionDecision{Reason: agentinteraction.LocalizedText{Chinese: "需要确认", English: "Approval required"}})
				pres.ToolDefinitionHash, _ = agentschema.HashCanonical(prep.toolSnapshots[0])

				wantErr := true
				switch scenario {
				case "context_unavailable":
					ctxSrc.unavailable, wantErr = true, false
				case "schema_changed":
					changed, _ := agenttool.InferTool("inspect", "Inspect a chapter", func(context.Context, struct {
						Path string `json:"path"`
					}) (string, error) {
						return "changed", nil
					})
					tools.definitions[0].Tool = changed
				case "descriptor_changed":
					tools.definitions[0].Descriptor.MaxResultBytes++
				case "tool_removed":
					tools.definitions = nil
				case "policy_changed":
					def.Permission = agentpermission.SafeDefaultPermissionPolicy{}
				case "legacy_context_changed":
					pres.ToolDefinitionHash, ctxSrc.unavailable = "", true
				case "legacy_unchanged":
					pres.ToolDefinitionHash, wantErr = "", false
				}
				if strings.HasPrefix(scenario, "legacy_") {
					var leg engineTranscript
					_ = json.Unmarshal(state, &leg)
					leg.PreparedContext = nil
					state, _ = json.Marshal(leg)
				}
				encReq, _ := json.Marshal(agentinteraction.InteractionRequest{ID: "permission-call", Kind: agentinteraction.InteractionPermission, Permission: &pres})
				res, err := (&Engine{source: def, key: key}).ResolveInteraction(ctx,
					TurnSnapshot{CommandID: "command", OperationID: "run", Cycle: 1, Input: UserInput{Text: "inspect"}, State: state},
					InteractionSnapshot{ID: "permission-call", OperationID: "run", Cycle: 1, ToolCallID: "call", Request: encReq},
					agentinteraction.InteractionResponse{Permission: agentinteraction.PermissionAllowOnce})
				if wantErr {
					if err == nil || (scenario != "legacy_context_changed" && !errors.Is(err, agentschema.ErrDefinitionMismatch)) || policy.resolve.Load() != 0 {
						t.Fatalf("want rejection: err=%v calls=%d", err, policy.resolve.Load())
					}
					return
				}
				if err != nil || res.Permission != agentinteraction.PermissionAllowOnce || policy.resolve.Load() != 1 {
					t.Fatalf("res=%#v err=%v calls=%d", res, err, policy.resolve.Load())
				}
			})
		}
	})
}

func TestPreparedContextAndFinalUserAssembly(t *testing.T) {
	t.Run("final_user_prefixes_compose_around_body", func(t *testing.T) {
		first := agentschema.ContextFragment{Source: "profile", Purpose: "style", Resource: "style", HardLimit: 128,
			Stability: agentschema.ContextTurn, Placement: agentschema.ContextFinalUserPrefix, Rendering: agentschema.ContextRenderVerbatim, Content: "First prefix"}
		second, body := first, first
		second.Content, body.Placement, body.Content = "Second prefix", agentschema.ContextFinalUserMessage, "Rendered user request\n"
		frags := []agentschema.ContextFragment{first, body, second}
		testkit.MustOK(t, validateContextFragments(frags))
		const sep = "\n\n---\n\n"
		for _, tc := range []struct {
			frags []agentschema.ContextFragment
			want  string
		}{{frags, first.Content + sep + second.Content + sep + body.Content}, {[]agentschema.ContextFragment{first}, first.Content + sep + "# User request\n\nRaw request"}} {
			if _, user, err := assembleCycleMessages(nil, "Raw request", nil, tc.frags, ""); err != nil || user.Content != tc.want {
				t.Fatalf("user=%+v want=%q err=%v", user, tc.want, err)
			}
		}
		if err := validateContextFragments(append(frags, body)); err == nil {
			t.Fatal("accepted two rendered user bodies")
		}
	})

	t.Run("rematerialization_updates_recovery_identity", func(t *testing.T) {
		src := &testMutableContext{body: "Original instruction"}
		req := PrepareRequest{Session: agentschema.SessionView{Key: agentsession.Named("refresh")}, Input: agentschema.Text("work"), Reason: TurnReasonStart}
		prep := testkit.Must(prepareDefinition(t.Context(), Definition{Name: "test", Model: testkit.NewScriptedModel(), Context: src}, req))(t)
		prep.state.PreparationStage = enginePreparationMaterialized
		prep.state.MaterializedFingerprint, _ = materializedDefinitionFingerprint(prep)
		prev := prep.state.MaterializedFingerprint
		src.body = "Accepted post-compaction instruction"
		testkit.MustOK(t, rematerializeDefinitionContext(t.Context(), req, &prep))
		raw, _ := prep.encode(nil, nil, 0)
		st, err := decodeEngineTranscript(raw)
		if err != nil || prev == st.MaterializedFingerprint || st.PreparedContext == nil || !strings.Contains(st.PreparedContext.Fragments[0].Content, "post-compaction") {
			t.Fatalf("refresh failed: %+v err=%v", st, err)
		}
		restored := prep
		src.unavailable = true
		testkit.MustOK(t, (&Engine{}).materializeCycleCapabilities(t.Context(), req, TurnSnapshot{}, st.PreparedContext, &restored))
		if fp, err := materializedDefinitionFingerprint(restored); err != nil || fp != st.MaterializedFingerprint {
			t.Fatalf("restored fp=%s want=%s err=%v", fp, st.MaterializedFingerprint, err)
		}
	})

	t.Run("repeated_suspend_preserves_active_input", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		model := testkit.NewScriptedModel(testkit.TextStep("done"))
		src := &testMutableContext{body: "Accepted project instruction"}
		def, key := Definition{Name: "test", Model: model, Context: src}, agentsession.Named("repeated-preparation-suspend")
		prep := materializeTestPrep(t, ctx, def, key, "original input", TurnReasonStart)
		orig := agentschema.UserMessage("original input")
		raw, _ := prep.encodeActive([]*agentschema.Message{orig}, orig, 0)
		src.unavailable = true
		var prepCtx context.Context
		eng := &Engine{key: key, cacheKeys: agentsession.CanonicalKey, source: SourceFunc(func(ctx context.Context, _ PrepareRequest) (Definition, error) {
			prepCtx = ctx
			return def, nil
		})}
		snap := TurnSnapshot{OperationID: "run", CommandID: "command", Cycle: 1, Delivery: agentschema.TurnDeliveryStart, Input: UserInput{Text: "original input"}, State: raw}
		for attempt := range 2 {
			controls, interrupted := make(chan Control, 1), false
			res, err := eng.Run(ctx, Request{Snapshot: snap, Controls: controls}, func(ev Event) error {
				if u, ok := ev.(TranscriptUpdated); ok {
					snap.State = append(json.RawMessage(nil), u.State...)
					if !interrupted {
						interrupted = true
						controls <- Control{Kind: ControlSuspend}
						<-prepCtx.Done()
						return prepCtx.Err()
					}
				}
				return nil
			})
			if err != nil || res.Status != Suspended {
				t.Fatalf("suspend %d: res=%+v err=%v", attempt, res, err)
			}
			if st, err := decodeEngineTranscript(snap.State); err != nil || st.ActiveModelUser == nil || st.ActiveUserIndex != 0 || !reflect.DeepEqual(st.Messages, []*agentschema.Message{orig}) {
				t.Fatalf("suspend %d lost active input: %+v err=%v", attempt, st, err)
			}
		}
		if res, err := eng.Run(ctx, Request{Snapshot: snap}, func(Event) error { return nil }); err != nil || res.Status != Completed {
			t.Fatalf("resume: res=%+v err=%v", res, err)
		}
		if calls := model.Calls(); len(calls) != 1 || !reflect.DeepEqual(calls[0].Messages, append(leadingContextMessages(prep.fragments), orig)) {
			t.Fatalf("repeated suspend changed model input: %#v", calls)
		}
	})

	t.Run("resume_preserves_context_and_execution_fences", func(t *testing.T) {
		for _, sc := range []string{"changed_context", "unavailable_context", "tool_schema", "tool_descriptor", "tool_removed", "behavior", "legacy_unchanged", "legacy_changed", "invalid_version", "invalid_bound", "tampered_context"} {
			t.Run(sc, func(t *testing.T) {
				ctx := t.Context()
				src := &testMutableContext{body: "Original project instruction"}
				model := testkit.NewScriptedModel(testkit.TextStep("done"))
				tool, _ := agenttool.InferTool("inspect", "Inspect a chapter", func(context.Context, struct{}) (string, error) { t.Error("unexpected tool execution"); return "", nil })
				tools := &testMutableToolset{definitions: []agenttool.ToolDefinition{testToolDefinition(tool)}}
				def, key := Definition{Name: "test", Model: model, Context: src, Tools: tools}, agentsession.Named("restore-context")
				prep := materializeTestPrep(t, ctx, def, key, "original input", TurnReasonStart)
				orig := agentschema.UserMessage("original input")
				raw, _ := prep.encodeActive([]*agentschema.Message{orig}, orig, 0)
				st, _ := decodeEngineTranscript(raw)
				wantErr := true
				switch sc {
				case "changed_context":
					src.body, wantErr = "Changed project instruction", false
				case "unavailable_context":
					src.unavailable, wantErr = true, false
				case "tool_schema":
					ch, _ := agenttool.InferTool("inspect", "Inspect a chapter", func(context.Context, struct {
						Path string `json:"path"`
					}) (string, error) {
						return "", nil
					})
					tools.definitions[0].Tool = ch
				case "tool_descriptor":
					tools.definitions[0].Descriptor.MaxResultBytes++
				case "tool_removed":
					tools.definitions = nil
				case "behavior":
					def.Instructions = "Changed executable behavior"
				case "legacy_unchanged":
					st.PreparedContext, wantErr = nil, false
				case "legacy_changed":
					st.PreparedContext, src.body = nil, "Changed project instruction"
				case "invalid_version":
					st.PreparedContext.Version++
				case "invalid_bound":
					st.PreparedContext.Fragments[0].HardLimit = 1
				case "tampered_context":
					st.PreparedContext.Fragments[0].Content = "Unaccepted context"
				}
				raw, _ = json.Marshal(st)
				src.calls = 0
				var cps []engineTranscript
				res, err := (&Engine{source: def, key: key, cacheKeys: agentsession.CanonicalKey}).Run(ctx, Request{Snapshot: TurnSnapshot{
					OperationID: "run", CommandID: "command", Cycle: 1, Delivery: agentschema.TurnDeliveryStart, Input: UserInput{Text: "original input"}, State: raw,
				}}, func(ev Event) error {
					if u, ok := ev.(TranscriptUpdated); ok {
						d, decErr := decodeEngineTranscript(u.State)
						if decErr != nil {
							return decErr
						}
						cps = append(cps, d)
					}
					return nil
				})
				if wantErr {
					if err == nil || len(model.Calls()) != 0 || len(cps) != 0 {
						t.Fatalf("want rejection: res=%+v err=%v calls=%d cps=%d", res, err, len(model.Calls()), len(cps))
					}
					return
				}
				if err != nil || res.Status != Completed || len(model.Calls()) != 1 || !reflect.DeepEqual(model.Calls()[0].Messages, append(leadingContextMessages(prep.fragments), orig)) {
					t.Fatalf("resume failed: res=%+v err=%v calls=%#v", res, err, model.Calls())
				}
				wantReads := 0
				if sc == "legacy_unchanged" {
					wantReads = 1
				}
				if src.calls != wantReads || len(cps) == 0 || cps[0].PreparedContext == nil {
					t.Fatalf("reads=%d want=%d cps=%d", src.calls, wantReads, len(cps))
				}
			})
		}
	})
}

func TestResultProcessorAndModelPreparation(t *testing.T) {
	t.Run("runs fixed processor before events and next model call", func(t *testing.T) {
		var mu sync.Mutex
		var reqs []agenttoolresult.ToolResultProcessRequest
		model := testkit.NewScriptedModel(
			testkit.ToolCallStep(testkit.MakeToolCall("c1", "read", `{"path":"a.md"}`), testkit.MakeToolCall("c2", "read", `{"path":"a.md"}`)),
			testkit.TextStep("done"),
		)
		proc := funcResultProcessor{process: func(_ context.Context, req agenttoolresult.ToolResultProcessRequest) (agentschema.ToolResult, error) {
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()
			req.Result.ModelContent, req.Result.DisplayContent = "processed", "processed display"
			return req.Result, nil
		}}
		rec := runTestLoop(t, t.Context(), loopConfig{
			Model: model, ResultProcessor: proc,
			Tools: []agenttool.ToolDefinition{testkit.ReadOnlyTool("read", func(context.Context, string) (string, error) { return "raw", nil })},
		}, nil, nil, nil)
		last := model.Calls()[1].Messages[len(model.Calls()[1].Messages)-1]
		if rec.err != nil || len(reqs) != 2 || reqs[0].BatchSize != 2 || rec.toolMessages[0].msg.Content != "processed" || last.Content != "processed" {
			t.Fatalf("err=%v reqs=%d msgs=%#v last=%#v", rec.err, len(reqs), rec.toolMessages, last)
		}
	})

	t.Run("Definition artifact storage cannot be overridden by middleware", func(t *testing.T) {
		defStorage, mwStorage := &artifactStorageProbe{}, &artifactStorageProbe{}
		toolOK, procOK := false, false
		rec := runTestLoop(t, t.Context(), loopConfig{
			Model: testkit.NewScriptedModel(testkit.ToolCallStep(testkit.MakeToolCall("c", "probe", "{}")), testkit.TextStep("done")), Artifacts: defStorage,
			ResultProcessor: funcResultProcessor{process: func(ctx context.Context, req agenttoolresult.ToolResultProcessRequest) (agentschema.ToolResult, error) {
				procOK = agenttool.ToolArtifactStoreFromContext(ctx) == defStorage && agenttool.ToolArtifactVerifierFromContext(ctx) == defStorage
				return req.Result, nil
			}},
			Tools: []agenttool.ToolDefinition{testkit.ReadOnlyTool("probe", func(ctx context.Context, _ string) (string, error) {
				toolOK = agenttool.ToolArtifactStoreFromContext(ctx) == defStorage && agenttool.ToolArtifactVerifierFromContext(ctx) == defStorage
				return "ok", nil
			})},
			Middlewares: []agentmiddleware.Middleware{&testHookMW{
				beforeAgent: func(ctx context.Context, rc *agentmiddleware.RunContext) (context.Context, *agentmiddleware.RunContext, error) {
					return agenttool.ContextWithToolArtifactBackend(ctx, mwStorage), rc, nil
				},
				wrapTool: func(ep agentmiddleware.ToolCallEndpoint, _ *agentmiddleware.ToolContext) agentmiddleware.ToolCallEndpoint {
					return func(ctx context.Context, args string, opts ...agenttool.ToolOption) (agentschema.ToolResult, error) {
						return ep(agenttool.ContextWithToolArtifactBackend(ctx, mwStorage), args, opts...)
					}
				},
			}},
		}, nil, nil, nil)
		if rec.err != nil || !toolOK || !procOK {
			t.Fatalf("err=%v toolOK=%v procOK=%v", rec.err, toolOK, procOK)
		}
	})

	t.Run("retains partial tool result on processor failure", func(t *testing.T) {
		proc := funcResultProcessor{process: func(_ context.Context, req agenttoolresult.ToolResultProcessRequest) (agentschema.ToolResult, error) {
			req.Result.ModelContent, req.Result.DisplayContent, req.Result.Details = "partial model", "partial display", []byte(`{"partial":true}`)
			req.Result.Artifacts = []agentschema.ToolArtifactRef{{ID: "art-1", Purpose: agentschema.ToolArtifactPurposeAttachment, ReadablePath: ".agent/a.log", ContentType: "text/plain", Complete: true}}
			req.Result.Effects = []agentschema.Effect{{Kind: "test.eff", Data: []byte(`{}`)}}
			return req.Result, errors.New("backend unavailable")
		}}
		rec := runTestLoop(t, t.Context(), loopConfig{
			Model: testkit.NewScriptedModel(testkit.ToolCallStep(testkit.MakeToolCall("c", "probe", "{}")), testkit.TextStep("done")), ResultProcessor: proc,
			Tools: []agenttool.ToolDefinition{testkit.ReadOnlyTool("probe", func(context.Context, string) (string, error) { return "raw", nil })},
		}, nil, nil, nil)
		var fin *agentschema.ToolResult
		for _, ev := range rec.toolEvents {
			if ev.Phase == toolExecutionFinished {
				fin = ev.Result
			}
		}
		if rec.err != nil || fin == nil || fin.Status != agentschema.ToolResultError || !strings.Contains(fin.ModelContent, "partial model") ||
			!strings.Contains(fin.ModelContent, "backend unavailable") || len(fin.Artifacts) != 1 || len(fin.Effects) != 1 {
			t.Fatalf("err=%v retained=%#v", rec.err, fin)
		}
	})

	t.Run("processor and artifact identities affect behaviorKey but not prefixFingerprint", func(t *testing.T) {
		prep := func(procHash, storeHash, runID string) preparedDefinition {
			store, _ := agenttool.IdentifyToolArtifactStorage(&artifactStorageProbe{}, agentschema.CapabilityIdentity{Kind: "test.store", Version: 1, ConfigHash: storeHash})
			return testkit.Must(prepareDefinition(t.Context(), Definition{
				Key: "id", Model: testkit.NewScriptedModel(), ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.id", Version: 1},
				ResultProcessor: funcResultProcessor{id: agentschema.CapabilityIdentity{Kind: "test.proc", Version: 1, ConfigHash: procHash}}, Artifacts: store,
			}, PrepareRequest{Session: agentschema.SessionView{Key: agentsession.Named("s"), Revision: 1}, Run: agentschema.RunView{ID: runID, CommandID: "cmd-" + runID, Cycle: 1}, Reason: TurnReasonStart}))(t)
		}
		a, same, pDiff, sDiff := prep("p1", "s1", "r1"), prep("p1", "s1", "r2"), prep("p2", "s1", "r3"), prep("p1", "s2", "r4")
		if a.state.BehaviorKey != same.state.BehaviorKey || a.state.BehaviorKey == pDiff.state.BehaviorKey || a.state.BehaviorKey == sDiff.state.BehaviorKey ||
			a.state.PrefixFingerprint != pDiff.state.PrefixFingerprint || a.state.PrefixFingerprint != sDiff.state.PrefixFingerprint {
			t.Fatal("identity invariant violated")
		}
	})

	t.Run("freezes artifact paths, preserves middleware error, and updates cache prefix", func(t *testing.T) {
		resolver := &artifactStorageProbe{}
		var afterMsgs, validated []*agentschema.Message
		answer := agentschema.AssistantMessage("done", nil)
		answer.ResponseMeta = &agentschema.ResponseMeta{Usage: &agentschema.TokenUsage{PromptTokens: 200}}
		model := testkit.NewScriptedModel(testkit.ModelStep{Message: answer})
		msgs := []*agentschema.Message{
			agentschema.UserMessage("continue"),
			agentschema.AssistantMessage("", []agentschema.ToolCall{testkit.MakeToolCall("saved", "read", "{}")}),
			agentschema.ToolMessage(agentschema.TextToolResult("Read saved.txt"), "saved", agentschema.WithToolName("read")),
		}
		msgs[2].ToolResult.Artifacts = []agentschema.ToolArtifactRef{{ID: "saved", ReadablePath: "saved.txt"}}
		rec := runTestLoop(t, t.Context(), loopConfig{
			Model: model, Artifacts: resolver, ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.art", Version: 1},
			Middlewares: []agentmiddleware.Middleware{&testHookMW{afterAgent: func(ctx context.Context, st *agentmiddleware.RunState) (context.Context, error) {
				afterMsgs = agentschema.CloneMessages(st.Messages)
				return ctx, nil
			}}},
			modelCallGate: func(_ context.Context, _ *modelCall, mc *modelStepContext) (*preparedModelCall, error) {
				rep, err := mc.prepareCompaction(msgs, 0)
				if err == nil {
					validated = rep.call.Snapshot().Messages()
				}
				return rep, err
			},
		}, &loopInput{Messages: msgs}, nil, nil)
		if rec.err != nil || resolver.calls != 1 || !reflect.DeepEqual(model.Calls()[0].Messages, validated) ||
			validated[2].ToolResult.Artifacts[0].ReadablePath != "/runtime/artifacts/projection-1.txt" || afterMsgs[2].ToolResult.Artifacts[0].ReadablePath != "saved.txt" {
			t.Fatalf("artifact projection violated: err=%v calls=%d", rec.err, resolver.calls)
		}

		rejected := errors.New("rejected by middleware")
		m2 := testkit.NewScriptedModel()
		rec2 := runTestLoop(t, t.Context(), loopConfig{
			Model: m2, Middlewares: []agentmiddleware.Middleware{&testHookMW{beforeModel: func(ctx context.Context, _ *agentmodel.ModelCall, _ *agentmiddleware.ModelContext) (context.Context, *agentmodel.ModelCall, error) {
				return ctx, nil, rejected
			}}},
		}, nil, nil, nil)
		if !errors.Is(rec2.err, rejected) || m2.CallCount() != 0 {
			t.Fatalf("err=%v calls=%d", rec2.err, m2.CallCount())
		}

		m3 := testkit.NewScriptedModel(testkit.TextStep("ok"))
		activeUser := agentschema.UserMessage("turn 2")
		stripMsgs := []*agentschema.Message{
			agentschema.UserMessage("lore"), agentschema.UserMessage("turn 1"),
			agentschema.AssistantMessage("call", []agentschema.ToolCall{testkit.MakeToolCall("t1", "read", "{}")}),
			agentschema.ToolMessage(agentschema.TextToolResult("old"), "t1"), agentschema.AssistantMessage("t1 final", nil), activeUser,
		}
		rec3 := runTestLoop(t, t.Context(), loopConfig{
			Model: m3, Instruction: "system",
			Middlewares: []agentmiddleware.Middleware{&testHookMW{beforeModel: func(ctx context.Context, call *agentmodel.ModelCall, _ *agentmiddleware.ModelContext) (context.Context, *agentmodel.ModelCall, error) {
				next := *call
				next.Messages = nil
				for _, m := range call.Messages {
					if m != nil && m.Role != agentschema.ToolRole {
						next.Messages = append(next.Messages, m)
					}
				}
				return ctx, &next, nil
			}}},
		}, &loopInput{Messages: stripMsgs, stablePrefixMessages: 1, activeUserMessage: activeUser}, nil, nil)
		if rec3.err != nil || m3.Calls()[0].Options.CachePrefixMessages != 5 {
			t.Fatalf("err=%v prefix=%d want 5", rec3.err, m3.Calls()[0].Options.CachePrefixMessages)
		}
	})
}

func TestCanonicalCheckpointsAndRecovery(t *testing.T) {
	head := agentcanonical.CanonicalHistoryHead{Identity: "lane", Revision: "1"}

	t.Run("checkpoint_bounds_tool_batch_and_state_ids", func(t *testing.T) {
		state := engineTranscript{Version: 2, Archive: &agenthistory.HistoryArchive{From: 0, To: 2}}
		for range 40 {
			state.Messages = append(state.Messages, agentschema.UserMessage("read"), agentschema.AssistantMessage(strings.Repeat("chapter", 4096), nil))
		}
		state.Messages = append(state.Messages, agentschema.AssistantMessage("", []agentschema.ToolCall{
			{ID: "pending-a", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}},
			{ID: "pending-b", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}},
		}), agentschema.ToolMessage(agentschema.TextToolResult("accepted result"), "pending-a"))
		encoded, _ := json.Marshal(state)
		cp, err := CanonicalMessageCheckpoint(encoded)
		if err != nil || len(cp.Metadata) > 1024 || strings.Contains(string(cp.Metadata), "chapter") || cp.MessageCount != 82 || len(cp.Pending) != 2 || cp.Pending[1].Content != "accepted result" {
			t.Fatalf("checkpoint=%+v err=%v", cp, err)
		}

		current := agentschema.AssistantMessage("checking", []agentschema.ToolCall{{ID: "call-1", Type: "function", Function: agentschema.FunctionCall{Name: "write", Arguments: `{path: 'draft.md'}`}}})
		current.AgentMeta = &agentschema.AgentMessageMeta{ModelResponseOrdinal: 2}
		cand := current.Clone()
		cand.AgentMeta, cand.ToolCalls[0].Function.Name, cand.ToolCalls[0].Function.Arguments = nil, "write_file", `{"path":"draft.md"}`
		if got, err := canonicalToolBatchAssistant(current, cand); err != nil || got.ToolCalls[0].Function.Name != "write_file" || got.AgentMeta.ModelResponseOrdinal != 2 {
			t.Fatalf("canonical=%#v err=%v", got, err)
		}
		cand.AgentMeta = &agentschema.AgentMessageMeta{ModelResponseOrdinal: 3}
		if _, err := canonicalToolBatchAssistant(current, cand); err == nil {
			t.Fatal("accepted mismatched model response ordinal")
		}
		raw, _ := (preparedDefinition{state: engineTranscript{ContextSequence: 4}}).encode(nil, nil, 0)
		if st, err := decodeEngineTranscript(raw); err != nil || st.ContextSequence != 4 {
			t.Fatalf("context sequence=%d err=%v", st.ContextSequence, err)
		}

		f := agentschema.ContextFragment{
			Source: "test.workspace", Purpose: "workspace state", Resource: "workspace", Revision: "revision-1", StateID: "workspace",
			Stability: agentschema.ContextSessionState, Placement: agentschema.ContextStateMessage, Rendering: agentschema.ContextRenderVerbatim, Content: "state", HardLimit: 64 << 10,
		}
		dup := f
		dup.Resource = "other"
		if err := validateContextFragments([]agentschema.ContextFragment{f, dup}); err == nil || !strings.Contains(err.Error(), "reuse StateID") {
			t.Fatalf("dup StateID err=%v", err)
		}
		f.StateID = ""
		if err := validateContextFragments([]agentschema.ContextFragment{f}); err == nil || !strings.Contains(err.Error(), "requires state_message placement and StateID") {
			t.Fatalf("missing StateID err=%v", err)
		}
	})

	t.Run("continuation_order_and_telemetry_stripping", func(t *testing.T) {
		fb := agentschema.UserMessage("Continue the accepted work")
		fb.Extra = map[string]any{agentschema.ExtraKeyAgentContinuation: true}
		sm := agenthistory.NewContextStateMessage(agentschema.ContextFragment{
			Source: "workspace", Purpose: "current workspace", Resource: "workspace", StateID: "workspace", Revision: "1",
			Stability: agentschema.ContextSessionState, Placement: agentschema.ContextStateMessage, Content: "restored context", HardLimit: 1024,
		}, strings.Repeat("a", 64), "initialize", "")
		src := recoveryHistory{head: head, messages: []*agentschema.Message{agentschema.UserMessage("original input"), agentschema.AssistantMessage("accepted prose", nil), fb, sm}}
		cs, _ := agenthistory.RebuildContextStateSnapshot(src.messages)
		cp, _ := canonicalMessageCheckpoint(engineTranscript{Version: 1, HistoryHead: head, Messages: src.messages, ContextState: cs})
		if raw, m, err := RestoreCanonicalCheckpoint(t.Context(), cp, head, src); err != nil || !m {
			t.Fatalf("restore m=%t err=%v", m, err)
		} else if st, err := decodeEngineTranscript(raw); err != nil || !reflect.DeepEqual(st.Messages, src.messages) {
			t.Fatalf("restored=%v err=%v", st.Messages, err)
		}
		if imp, err := PrepareCanonicalImport(t.Context(), CanonicalImportRequest{Messages: src.messages, Head: head, Checkpoint: cp, Active: true, Canonical: true}); err != nil {
			t.Fatal(err)
		} else if st, err := decodeEngineTranscript(imp.State); err != nil || !reflect.DeepEqual(st.Messages, src.messages) {
			t.Fatalf("imported=%v err=%v", st.Messages, err)
		}

		cont := map[string]any{"payload": []any{map[string]any{"encrypted_content": "token"}}}
		withTel, recon := agentschema.AssistantMessage("narrative", nil), agentschema.AssistantMessage("narrative", nil)
		withTel.Extra = map[string]any{"provider": "openai", "response_id": "resp-1", "anthropic-request-id": "req_1", "provider-continuation": cont}
		recon.Extra = map[string]any{"provider-continuation": cont}
		tcp, _ := canonicalMessageCheckpoint(engineTranscript{Version: 2, HistoryHead: head, Messages: []*agentschema.Message{agentschema.UserMessage("u"), withTel}})
		want := []*agentschema.Message{agentschema.UserMessage("u"), recon}
		if raw, m, err := RestoreCanonicalCheckpoint(t.Context(), tcp, head, recoveryHistory{head: head, messages: want}); err != nil || !m {
			t.Fatalf("telemetry restore m=%t err=%v", m, err)
		} else if st, err := decodeEngineTranscript(raw); err != nil || !reflect.DeepEqual(st.Messages, want) {
			t.Fatalf("restored=%#v err=%v", st.Messages, err)
		}
	})

	t.Run("inline_metadata_drift_and_legacy_migration", func(t *testing.T) {
		cs := agentschema.UserMessage("current workspace context")
		cs.Extra = map[string]any{"agent.context_state": "v1"}
		src := recoveryHistory{head: head, messages: []*agentschema.Message{
			agentschema.UserMessage("archived u"), agentschema.AssistantMessage("archived a", nil),
			agentschema.UserMessage("current u"), cs, agentschema.AssistantMessage("current a", nil),
		}}
		st := engineTranscript{Version: 2, HistoryHead: head, Archive: &agenthistory.HistoryArchive{From: 0, To: 2}, Messages: agentcanonical.CanonicalContextStateOrder(src.messages)[2:]}
		cp, _ := canonicalMessageCheckpoint(st)
		for _, inline := range []bool{false, true} {
			if inline {
				cp.Metadata, _ = json.Marshal(st)
			}
			raw, m, err := RestoreCanonicalCheckpoint(t.Context(), cp, head, src)
			if err != nil || !m {
				t.Fatalf("inline=%t m=%t err=%v", inline, m, err)
			}
			if got, err := decodeEngineTranscript(raw); err != nil || !reflect.DeepEqual(got, st) {
				t.Fatalf("inline=%t mismatch: %v", inline, err)
			}
			fresh, _ := CanonicalMessageCheckpoint(raw)
			var meta engineTranscript
			_ = json.Unmarshal(fresh.Metadata, &meta)
			if len(meta.Messages) != 0 {
				t.Fatal("fresh checkpoint repeated message bodies")
			}
		}
		base := engineTranscript{Version: 2, HistoryHead: head, Messages: []*agentschema.Message{agentschema.UserMessage("u"), agentschema.AssistantMessage("a", nil)}}
		bcp, _ := canonicalMessageCheckpoint(base)
		if raw, m, err := RestoreCanonicalCheckpoint(t.Context(), bcp, head, recoveryHistory{head: head, messages: []*agentschema.Message{agentschema.UserMessage("u"), agentschema.AssistantMessage("b", nil)}}); err != nil || m || raw != nil {
			t.Fatalf("changed content not declined: m=%t err=%v", m, err)
		}
		if raw, m, err := RestoreCanonicalCheckpoint(t.Context(), bcp, head, refusedWindowHistory{recoveryHistory{head: head, messages: base.Messages}}); err != nil || m || raw != nil {
			t.Fatalf("refused window not declined: m=%t err=%v", m, err)
		}

		ans := agentschema.AssistantMessage("recent prose", nil)
		ans.Extra = map[string]any{"provider": "openai", "response_id": "resp-1", "provider-continuation": map[string]any{"payload": []any{map[string]any{"encrypted_content": "tok"}}}}
		full := []*agentschema.Message{agentschema.UserMessage("a1"), agentschema.AssistantMessage("a2", nil), agentschema.UserMessage("r1"), ans}
		arch := &agenthistory.HistoryArchive{From: 0, To: 2}
		legHash, _ := agentschema.HashCanonical(full[2:])
		metaBytes, _ := json.Marshal(engineTranscript{Version: 2, HistoryHead: head, Archive: arch})
		legCP := PersistedMessageCheckpoint{Version: messageCheckpointLegacyHashVersion, Archive: arch, Hash: legHash, MessageCount: len(full), Metadata: metaBytes}
		lsrc := recoveryHistory{head: head, messages: full}
		if raw, m, err := RestoreCanonicalCheckpoint(t.Context(), legCP, head, lsrc); err != nil || !m {
			t.Fatalf("legacy restore m=%t err=%v", m, err)
		} else if got, err := decodeEngineTranscript(raw); err != nil || !reflect.DeepEqual(got.Archive, arch) || len(got.Messages) != 2 {
			t.Fatalf("legacy restored=%#v err=%v", got, err)
		}
		compRaw, _ := json.Marshal(agenthistory.CompactionRecord{Version: 2, ID: "compact-legacy", Revision: 1, Summary: "Legacy summary", ReplacementFrom: 0, ReplacementTo: 2})
		imp, err := PrepareCanonicalImport(t.Context(), CanonicalImportRequest{
			Messages: append(agentschema.CloneMessages(full), agentschema.UserMessage("continue")),
			Head:     agentcanonical.CanonicalHistoryHead{Identity: head.Identity, Revision: "5"}, Checkpoint: legCP,
			Capabilities: map[string]json.RawMessage{agenthistory.CompactionCapability: compRaw}, Canonical: true,
		})
		if err != nil || len(imp.Invalidated) != 0 || imp.Checkpoint.Version != messageCheckpointCanonicalHashVersion {
			t.Fatalf("migrate imp=%+v err=%v", imp, err)
		}
		legCP.Version = 99
		if r, m, err := RestoreCanonicalCheckpoint(t.Context(), legCP, head, lsrc); err != nil || m || r != nil {
			t.Fatalf("future version not declined: m=%t err=%v", m, err)
		}
	})
}

func TestCompactionPostValidationAndElision(t *testing.T) {
	t.Run("compaction_bands_calibration_and_progress", func(t *testing.T) {
		before := compactionValidationSnapshot([]*agentschema.Message{
			agentschema.SystemMessage(strings.Repeat("stable ", 100)), agentschema.UserMessage(strings.Repeat("old context ", 500)),
			agentschema.AssistantMessage(strings.Repeat("old answer ", 500), nil), agentschema.UserMessage("continue"),
		}, 1)
		degraded := compactionValidationSnapshot([]*agentschema.Message{
			agentschema.SystemMessage(strings.Repeat("stable ", 100)), agentschema.SystemMessage(strings.Repeat("checkpoint ", 210)), agentschema.UserMessage("continue"),
		}, 2)
		afterTok := agentmodel.EstimateRequestTextTokens(degraded.Messages(), nil)
		window := max(afterTok+1, int(float64(afterTok)/.80))
		plan := agenthistory.CompactionPlan{GroupCount: 1, Validation: agenthistory.CompactionValidationPolicy{
			ContextWindowTokens: window, Threshold: .90, RecoveryBand: .80, HardLimitBytes: 8 << 20,
		}}
		if m, err := validateCompactionProjection(before, degraded, agenthistory.CompactionExecutionPlan{CompactionPlan: plan, SourceTo: 2}); err != nil || !m.Degraded || m.RecoveryBandMet {
			t.Fatalf("degraded=%#v err=%v", m, err)
		}
		healthy := compactionValidationSnapshot([]*agentschema.Message{agentschema.SystemMessage(strings.Repeat("stable ", 100)), agentschema.SystemMessage("short checkpoint"), agentschema.UserMessage("continue")}, 2)
		if h, err := validateCompactionProjection(before, healthy, agenthistory.CompactionExecutionPlan{CompactionPlan: plan, SourceTo: 2}); err != nil || h.Degraded || !h.RecoveryBandMet {
			t.Fatalf("healthy=%#v err=%v", h, err)
		}
		hard := plan
		hard.Validation.ContextWindowTokens = max(1, afterTok)
		if _, err := validateCompactionProjection(before, degraded, agenthistory.CompactionExecutionPlan{CompactionPlan: hard, SourceTo: 2}); !errors.Is(err, agentschema.ErrContextLimit) {
			t.Fatalf("hard-band err=%v", err)
		}

		cb := compactionValidationSnapshot([]*agentschema.Message{agentschema.UserMessage(strings.Repeat("original history ", 300)), agentschema.AssistantMessage("prev", nil), agentschema.UserMessage("continue")}, 0)
		ca := compactionValidationSnapshot([]*agentschema.Message{agentschema.UserMessage(strings.Repeat("resident lore remains exact ", 80)), agentschema.SystemMessage("bounded checkpoint"), agentschema.UserMessage("continue")}, 2)
		lb, la := agentmodel.EstimateRequestTextTokens(cb.Messages(), nil), agentmodel.EstimateRequestTextTokens(ca.Messages(), nil)
		calAfter := la*2 + 78
		calPlan := agenthistory.CompactionPlan{
			GroupCount: 1, Metrics: agenthistory.CompactionMetrics{ObservedPromptTokens: lb * 2, ObservedEstimateTokens: lb},
			Validation: agenthistory.CompactionValidationPolicy{ContextWindowTokens: (calAfter*100 + 83) / 84, ReservedTokens: 78, Threshold: .90, RecoveryBand: .80, HardLimitBytes: 8 << 20},
		}
		if cm, err := validateCompactionProjection(cb, ca, agenthistory.CompactionExecutionPlan{CompactionPlan: calPlan, SourceTo: 2}); err != nil || cm.ProjectedTokensAfter != calAfter || !cm.Degraded {
			t.Fatalf("calibrated=%#v err=%v", cm, err)
		}

		np := agenthistory.CompactionPlan{GroupCount: 1, Validation: agenthistory.CompactionValidationPolicy{HardLimitBytes: 8 << 20}}
		if _, err := validateCompactionProjection(
			compactionValidationSnapshot([]*agentschema.Message{agentschema.UserMessage("small history")}, 0),
			compactionValidationSnapshot([]*agentschema.Message{agentschema.SystemMessage(strings.Repeat("larger checkpoint ", 20))}, 1),
			agenthistory.CompactionExecutionPlan{CompactionPlan: np, SourceTo: 1},
		); err == nil || !strings.Contains(err.Error(), "no progress") {
			t.Fatalf("no-progress err=%v", err)
		}
		smallBefore := compactionValidationSnapshot([]*agentschema.Message{agentschema.UserMessage(strings.Repeat("history ", 100))}, 0)
		smallAfter := compactionValidationSnapshot([]*agentschema.Message{agentschema.SystemMessage(strings.Repeat("checkpoint ", 50))}, 1)
		np.Validation.MinimumChangeTokens = agentmodel.EstimateRequestTextTokens(smallBefore.Messages(), nil) - agentmodel.EstimateRequestTextTokens(smallAfter.Messages(), nil) + 1
		if _, err := validateCompactionProjection(smallBefore, smallAfter, agenthistory.CompactionExecutionPlan{CompactionPlan: np, SourceTo: 1}); err == nil || !strings.Contains(err.Error(), "required minimum") {
			t.Fatalf("min-progress err=%v", err)
		}
	})

	elisionFixture := func(t *testing.T) (preparedDefinition, []*agentschema.Message) {
		t.Helper()
		policy, _ := agenthistory.NormalizeElisionPolicy(&agenthistory.ElisionPolicy{ContextWindowTokens: 9000})
		prepared := preparedDefinition{definition: Definition{Elision: policy}, toolSnapshots: []agenttool.ToolDefinitionSnapshot{{
			Info: &agentschema.ToolInfo{Name: "read"}, Descriptor: agenttool.ToolDescriptor{Recovery: agenttool.ToolRecoveryReadOnly, MutationScope: agenttool.ToolMutationNone, ResultRecoveryKind: agentschema.ToolResultRecoveryRead},
		}}}
		raw := []*agentschema.Message{agentschema.SystemMessage("Stable instructions"), agentschema.UserMessage("Keep the exact budget 72519")}
		for range 6 {
			raw = append(raw, agentschema.AssistantMessage("Read the evidence", []agentschema.ToolCall{{ID: "reused", Function: agentschema.FunctionCall{Name: "read", Arguments: `{"path":"evidence.txt"}`}}}),
				agentschema.ToolMessage(agentschema.ToolResult{ModelContent: strings.Repeat("evidence", 512), Status: agentschema.ToolResultSuccess, ResultRetention: agentschema.ToolResultDeferred,
					ContextHints: &agentschema.ToolResultContextHints{Recovery: agentschema.ToolResultRecoveryHint{Kind: agentschema.ToolResultRecoveryRead, Reference: map[string]any{"path": "evidence.txt"}}}}, "reused"))
		}
		return prepared, raw
	}
	runElision := func(ctx context.Context, prepared preparedDefinition, raw []*agentschema.Message, build func(agenthistory.ElisionRecord) (*preparedModelCall, error)) (agenthistory.ElisionRecord, *preparedModelCall, error) {
		if build == nil {
			build = func(next agenthistory.ElisionRecord) (*preparedModelCall, error) {
				msgs, err := next.Project(raw)
				return &preparedModelCall{call: &modelCall{Model: testkit.NewScriptedModel(), Messages: msgs, stablePrefixMessages: 1}}, err
			}
		}
		return prepareElision(ctx, prepared, raw, agenthistory.CompactionRecord{}, false, compactionValidationSnapshot(raw, 1), build)
	}

	t.Run("elision_protects_recent_persists_coordinates_and_guards_invariants", func(t *testing.T) {
		prepared, raw := elisionFixture(t)
		orig := agentschema.CloneMessages(raw)
		st, call, err := runElision(t.Context(), prepared, raw, nil)
		if err != nil || call == nil || st.Metrics.ResultsElided == 0 || st.Metrics.TokensBefore <= st.Metrics.TokensAfter || !reflect.DeepEqual(raw, orig) {
			t.Fatalf("elision=%+v call=%v err=%v", st, call, err)
		}
		proj := call.call.Messages
		if !reflect.DeepEqual(proj[:2], raw[:2]) || !reflect.DeepEqual(proj[len(raw)-6:], raw[len(raw)-6:]) {
			t.Fatal("changed instructions or recent tail")
		}
		enc, _ := json.Marshal(st)
		if strings.Contains(string(enc), "evidence.txt") {
			t.Fatalf("record copied runtime content: %s", enc)
		}
		restored, _ := agenthistory.ElisionStateFrom(map[string]json.RawMessage{agenthistory.ElisionCapability: enc})
		if replayed, err := restored.Project(raw); err != nil || !reflect.DeepEqual(replayed, proj) {
			t.Fatalf("cold projection differs: %v", err)
		}
		rew := agentschema.CloneMessages(raw)
		idx := st.Replacements[0].MessageIndex
		rew[idx].ToolResult.ContextHints.Recovery = agentschema.ToolResultRecoveryHint{Kind: agentschema.ToolResultRecoveryArtifact, ArtifactPath: "branched.jsonl.artifacts/out.log"}
		rew[idx].ToolResult.Artifacts = []agentschema.ToolArtifactRef{{ReadablePath: "branched.jsonl.artifacts/out.log", Complete: true, ContentType: "text/plain", Purpose: agentschema.ToolArtifactPurposeCompleteToolOutput}}
		if bp, err := restored.Project(rew); err != nil || !strings.Contains(bp[idx].Content, "branched.jsonl.artifacts/out.log") {
			t.Fatalf("branched projection=%v err=%v", bp, err)
		}
		rew[idx].ToolResult.ContextHints = nil
		if _, err := restored.Project(rew); err == nil {
			t.Fatal("accepted unrecoverable target")
		}
		prepared.elision = restored
		if _, second, err := runElision(t.Context(), prepared, proj, nil); err == nil && second != nil {
			t.Fatal("re-elided already elided source")
		}

		clr, _ := json.Marshal(agenthistory.ClearState{Revision: 1, ClearedAt: time.Now().UTC()})
		if res, err := agenthistory.ElisionStateFrom(map[string]json.RawMessage{agenthistory.ElisionCapability: enc, agenthistory.ClearCapability: clr}); err != nil || len(res.Replacements) != 0 {
			t.Fatalf("pre-clear elision active: %+v %v", res, err)
		}
		covered, _ := agenthistory.EffectiveHistoryMessages(raw, st, agenthistory.CompactionRecord{ReplacementTo: len(raw) - 6, Removed: true}, true, 4096)
		for _, cm := range covered[:len(raw)-6] {
			if strings.HasPrefix(cm.Content, "[Earlier tool output elided;") {
				t.Fatal("removed compaction resurrected absorbed elision placeholder")
			}
		}
		m := raw[3]
		m.ToolResult.ContextHints.Recovery = agentschema.ToolResultRecoveryHint{Kind: agentschema.ToolResultRecoveryArtifact, ArtifactPath: "artifacts/output.log"}
		m.ToolResult.Artifacts = []agentschema.ToolArtifactRef{{ReadablePath: "artifacts/output.log", Complete: true, ContentType: "text/plain", Purpose: agentschema.ToolArtifactPurposeCompleteToolOutput}}
		m.ToolResult.ProtectedReceipt = &agentschema.ToolResultProtectedReceipt{Outcome: "Created chapter 7 exactly once", SanitizedArguments: `{"chapter":7}`}
		if stub := agenthistory.ElisionPlaceholder(m); !strings.Contains(stub, "artifacts/output.log") || !strings.Contains(stub, "Do not repeat") {
			t.Fatalf("artifact receipt lost: %s", stub)
		}
		m.ToolResult.Artifacts[0].Purpose = agentschema.ToolArtifactPurposeAttachment
		if agenthistory.ElisionPlaceholder(m) != "" {
			t.Fatal("auxiliary attachment authorized elision")
		}

		prepared, raw = elisionFixture(t)
		prepared.definition.Elision.ContextWindowTokens = 100_000
		if _, call, err := runElision(t.Context(), prepared, raw, nil); err != nil || call != nil {
			t.Fatalf("below-threshold elision: call=%v err=%v", call, err)
		}
		prepared.definition.Elision.ContextWindowTokens = 9000
		if _, call, err := runElision(t.Context(), prepared, raw, func(agenthistory.ElisionRecord) (*preparedModelCall, error) {
			return &preparedModelCall{call: &modelCall{Model: testkit.NewScriptedModel(), Messages: agentschema.CloneMessages(raw), stablePrefixMessages: 1}}, nil
		}); err != nil || call != nil {
			t.Fatalf("no-benefit projection committed: call=%v err=%v", call, err)
		}
		if _, call, err := runElision(t.Context(), prepared, raw, func(next agenthistory.ElisionRecord) (*preparedModelCall, error) {
			msgs, err := next.Project(raw)
			msgs[0] = agentschema.SystemMessage("Changed stable instructions")
			return &preparedModelCall{call: &modelCall{Model: testkit.NewScriptedModel(), Messages: msgs, stablePrefixMessages: 1}}, err
		}); err == nil || call != nil || !strings.Contains(err.Error(), "stable context prefix") {
			t.Fatalf("prefix mutation allowed: call=%v err=%v", call, err)
		}
		cctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, call, err := runElision(cctx, prepared, raw, func(agenthistory.ElisionRecord) (*preparedModelCall, error) {
			t.Fatal("cancelled elision rebuilt request")
			return nil, nil
		}); err != context.Canceled || call != nil {
			t.Fatalf("cancelled elision: call=%v err=%v", call, err)
		}
	})

	t.Run("elision_keeps_unrecoverable_and_unsettled_groups", func(t *testing.T) {
		for _, kind := range []string{"error", "unknown_effect", "protected", "failed_spill", "redacted_reference", "truncated_reference", "image", "missing_recovery_tool", "write_replay", "no_hint", "incomplete"} {
			t.Run(kind, func(t *testing.T) {
				prepared, raw := elisionFixture(t)
				for _, m := range raw {
					if m.Role != agentschema.ToolRole {
						continue
					}
					switch kind {
					case "error":
						m.ToolResult.Status = agentschema.ToolResultError
					case "unknown_effect":
						m.ToolResult.SyntheticReason = agentschema.ToolSyntheticEffectUnknown
					case "protected":
						m.ToolResult.ResultRetention = agentschema.ToolResultProtected
					case "failed_spill":
						m.ToolResult.ArtifactPersistence = &agentschema.ToolArtifactPersistence{Attempted: true}
					case "redacted_reference":
						m.ToolResult.ContextHints.Recovery.Reference["nested"] = map[string]any{"secret": "[REDACTED]"}
					case "truncated_reference":
						m.ToolResult.ContextHints.Recovery.Reference["path"] = "...[truncated]"
					case "image":
						m.Attachments = []agentschema.Attachment{{Path: "images/evidence.png"}}
					case "no_hint":
						m.ToolResult.ContextHints = nil
					}
				}
				switch kind {
				case "missing_recovery_tool":
					prepared.toolSnapshots = nil
				case "write_replay":
					prepared.toolSnapshots[0].Descriptor.Recovery = agenttool.ToolRecoveryNonIdempotent
				case "incomplete":
					raw[3].ToolCallID = "missing"
				}
				if _, call, err := runElision(t.Context(), prepared, raw, nil); err != nil || call != nil {
					t.Fatalf("protected group modified: call=%v err=%v", call, err)
				}
			})
		}
	})
}

func TestEngineControlsDrainBufferedOnStop(t *testing.T) {
	for i := range 100 {
		ch := make(chan Control, 2)
		ch <- Control{Kind: ControlPreempt, TargetCycle: 1}
		_, w := startEngineControls(t.Context(), ch, 1)
		w.stop()
		if got := w.kind(); got != ControlPreempt {
			t.Fatalf("iter %d: buffered preempt lost on stop: got %q, want %q", i, got, ControlPreempt)
		}
	}

	staleCh := make(chan Control, 1)
	staleCh <- Control{Kind: ControlPreempt, TargetCycle: 1}
	_, stale := startEngineControls(t.Context(), staleCh, 2)
	stale.stop()
	if got := stale.kind(); got != "" {
		t.Fatalf("stale preempt for previous cycle was not ignored: got %q", got)
	}

	prioCh := make(chan Control, 2)
	prioCh <- Control{Kind: ControlPreempt, TargetCycle: 1}
	prioCh <- Control{Kind: ControlAbort}
	_, prio := startEngineControls(t.Context(), prioCh, 1)
	prio.stop()
	if got := prio.kind(); got != ControlAbort {
		t.Fatalf("abort did not supersede buffered preempt on stop: got %q, want %q", got, ControlAbort)
	}
}

func TestAutomaticCompactionHealthPerOperationAndLegacyFallback(t *testing.T) {
	failure := errors.New("Compaction model returned an invalid checkpoint: unexpected tool calls (1)")
	var health compactionHealthState
	present := false
	for i := 1; i <= 3; i++ {
		health = nextCompactionHealth(health, present, "run-1", fmt.Sprintf("fp-%d", i), failure)
		present = true
		if health.OperationID != "run-1" || health.ConsecutiveFailures != i {
			t.Fatalf("iter %d: health=%#v", i, health)
		}
		if open := health.matchesAttempt("run-1", "other-fp") && health.ConsecutiveFailures >= 3; open != (i >= 3) {
			t.Fatalf("iter %d: fuse open=%v want %v", i, open, i >= 3)
		}
	}
	fresh := nextCompactionHealth(health, true, "run-2", "fp-3", failure)
	if fresh.OperationID != "run-2" || fresh.ConsecutiveFailures != 1 {
		t.Fatalf("new run inherited fuse: %#v", fresh)
	}
	if trunc := nextCompactionHealth(compactionHealthState{}, false, "run-1", "fp", errors.New(strings.Repeat("x", 700))); len(trunc.FailureCode) != 512 {
		t.Fatalf("failure code length=%d want 512", len(trunc.FailureCode))
	}
	legacy, ok, err := compactionHealthStateFrom(map[string]json.RawMessage{
		agenthistory.CompactionHealthCapability: json.RawMessage(`{"fingerprint":"legacy-fp","consecutive_failures":2,"failure_code":"old"}`),
	})
	if err != nil || !ok || !legacy.matchesAttempt("run-1", "legacy-fp") || legacy.matchesAttempt("run-1", "other-fp") {
		t.Fatalf("legacy decode/match failed: health=%#v ok=%v err=%v", legacy, ok, err)
	}
	if upgraded := nextCompactionHealth(legacy, true, "run-1", "legacy-fp", errors.New("still failing")); upgraded.OperationID != "run-1" || upgraded.ConsecutiveFailures != 3 {
		t.Fatalf("legacy upgrade=%#v", upgraded)
	}
}
