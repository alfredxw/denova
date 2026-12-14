package toolruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"denova/config"
	"denova/internal/agents/configresource"
	agentinteractive "denova/internal/agents/interactive"
	agentrun "denova/internal/agents/run"
	agenttool "denova/internal/agents/tool"
	"denova/internal/agents/toolartifact"
	"denova/internal/agents/toolresult"
	producttools "denova/internal/agents/tools"
	"denova/internal/book"
	"denova/internal/interactive"
	"denova/internal/interactive/teller"

	"github.com/alfredxw/denova/agent"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	sdktool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
	publicresult "github.com/alfredxw/denova/agent/tool/result"
)

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type textEndpoint func(context.Context, string, ...sdktool.ToolOption) (string, error)

func wrapText(t *testing.T, mw agentmiddleware.Middleware, tc *agentmiddleware.ToolContext, fn textEndpoint) textEndpoint {
	t.Helper()
	w, err := mw.WrapToolCall(context.Background(), func(ctx context.Context, args string, opts ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		s, err := fn(ctx, args, opts...)
		return agentschema.TextToolResult(s), err
	}, tc)
	noErr(t, err)
	return func(ctx context.Context, args string, opts ...sdktool.ToolOption) (string, error) {
		res, err := w(ctx, args, opts...)
		return res.ModelContent, err
	}
}

func testToolContext(name, callID string) *agentmiddleware.ToolContext {
	var d sdktool.ToolDescriptor
	switch name {
	case "read", "grep":
		d = producttools.BoundedReadDescriptor(sdktool.ToolSourceRead, config.AgentToolFilesystemRead)
	case "search_story_history":
		d = producttools.BoundedReadDescriptor(sdktool.ToolSourceHistory, "")
	case "write", "edit":
		d = producttools.WorkspaceWriteDescriptor(sdktool.ToolSourceWrite, config.AgentToolWorkspaceWrite, sdktool.ToolRecoveryReconcilable)
	case "bash", "pwsh":
		d = sdktool.ToolDescriptor{
			Source: sdktool.ToolSourceShell, Capability: config.AgentToolShell, Execution: sdktool.ToolExecutionWorkspaceExclusive,
			MutationScope: sdktool.ToolMutationExternal, PostCheck: sdktool.ToolPostCheckExternalReceipt, Recovery: sdktool.ToolRecoveryNonIdempotent,
			ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: agentschema.ToolResultDeferred,
			Steering: sdktool.SteeringFinishCurrent, MaxResultBytes: toolresult.DefaultMaxBytes,
		}
	default:
		return &agentmiddleware.ToolContext{Name: name, ProviderCallID: callID}
	}
	return &agentmiddleware.ToolContext{Name: name, ProviderCallID: callID, Definition: sdktool.ToolDefinitionSnapshot{Info: &agentschema.ToolInfo{Name: name}, Descriptor: d}}
}

type stubPolicyTool struct{ name string }

func (s stubPolicyTool) Info(context.Context) (*agentschema.ToolInfo, error) {
	return &agentschema.ToolInfo{Name: s.name}, nil
}
func (stubPolicyTool) Run(context.Context, string, ...sdktool.ToolOption) (agentschema.ToolResult, error) {
	return agentschema.TextToolResult("executed"), nil
}

func policyDesc(exec sdktool.ToolExecutionClass, mut sdktool.ToolMutationScope, cap string) sdktool.ToolDescriptor {
	d := sdktool.ToolDescriptor{Source: sdktool.ToolSourceOther, Capability: cap, Execution: exec, MutationScope: mut, ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: agentschema.ToolResultProtected, Steering: sdktool.SteeringFinishCurrent, MaxResultBytes: 1024}
	switch mut {
	case sdktool.ToolMutationNone:
		d.PostCheck, d.Recovery = sdktool.ToolPostCheckNone, sdktool.ToolRecoveryReadOnly
	case sdktool.ToolMutationSession:
		d.PostCheck, d.Recovery = sdktool.ToolPostCheckSessionState, sdktool.ToolRecoveryReconcilable
	case sdktool.ToolMutationConfig:
		d.PostCheck, d.Recovery = sdktool.ToolPostCheckConfigRevision, sdktool.ToolRecoveryReconcilable
	case sdktool.ToolMutationExternal:
		d.PostCheck, d.Recovery = sdktool.ToolPostCheckExternalReceipt, sdktool.ToolRecoveryNonIdempotent
	}
	return d
}

type observerMW struct {
	*agentmiddleware.BaseMiddleware
	obs *agentrun.Observer
}

func (m *observerMW) WrapToolCall(_ context.Context, ep agentmiddleware.ToolCallEndpoint, _ *agentmiddleware.ToolContext) (agentmiddleware.ToolCallEndpoint, error) {
	return func(ctx context.Context, args string, opts ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		return ep(agentrun.ContextWithObserver(ctx, m.obs), args, opts...)
	}, nil
}

type scriptedModel struct {
	calls  atomic.Int32
	first  []agentschema.ToolCall
	repeat bool
}

func (m *scriptedModel) Generate(_ context.Context, _ []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
	if m.calls.Add(1) == 1 || m.repeat {
		return agentschema.AssistantMessage("", m.first), nil
	}
	return agentschema.AssistantMessage("done", nil), nil
}
func (m *scriptedModel) Stream(ctx context.Context, msgs []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	msg, err := m.Generate(ctx, msgs, opts...)
	return agentstream.StreamReaderFromArray([]*agentschema.Message{msg}), err
}

func runPublicLifecycle(t *testing.T, def agent.Definition, obs *agentrun.Observer) (agent.Result, error, map[string]agentschema.ToolResult) {
	t.Helper()
	def.Middlewares = append([]agentmiddleware.Middleware{&observerMW{&agentmiddleware.BaseMiddleware{}, obs}}, def.Middlewares...)
	def.Permission = agentpermission.FullAccess()
	owner, err := agent.New(context.Background(), def)
	noErr(t, err)
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	run, err := owner.Run(context.Background(), agent.Input{Text: "run", IdempotencyKey: "lifecycle-test"})
	noErr(t, err)
	results := map[string]agentschema.ToolResult{}
	for ev := range run.Events() {
		if fin, ok := ev.Payload.(agentevent.ToolFinished); ok && fin.Projection != nil {
			results[fin.Name] = *fin.Projection
		}
	}
	res, err := run.Wait(context.Background())
	return res, err, results
}

type memArtifactStore struct {
	req     sdktool.ToolArtifactRequest
	content strings.Builder
}

func (s *memArtifactStore) BeginToolArtifact(_ context.Context, req sdktool.ToolArtifactRequest) (sdktool.ToolArtifactWriter, error) {
	s.req = req
	s.content.Reset()
	return &memArtifactWriter{s}, nil
}
func (*memArtifactStore) VerifyToolArtifact(context.Context, agentschema.ToolArtifactRef, sdktool.ToolArtifactRequest) error {
	return errors.New("not verified")
}

type memArtifactWriter struct{ s *memArtifactStore }

func (w *memArtifactWriter) Write(p []byte) (int, error) { return w.s.content.Write(p) }
func (*memArtifactWriter) Abort() error                  { return nil }
func (w *memArtifactWriter) Commit() (agentschema.ToolArtifactRef, error) {
	return agentschema.ToolArtifactRef{ID: "art-42", Purpose: w.s.req.Purpose, ReadablePath: ".denova/artifacts/session/call-42.log", ContentType: "text/plain; charset=utf-8", EstimatedBytes: int64(w.s.content.Len()), EstimatedTokens: (w.s.content.Len() + 3) / 4, Complete: true}, nil
}

func TestAccessModesInteractiveAndCapabilityPolicies(t *testing.T) {
	mustDef := func(name string, d sdktool.ToolDescriptor) sdktool.ToolDefinition {
		def, err := producttools.Define(stubPolicyTool{name}, d)
		noErr(t, err)
		return def
	}
	defs := []sdktool.ToolDefinition{
		mustDef("read", producttools.BoundedReadDescriptor(sdktool.ToolSourceRead, config.AgentToolFilesystemRead)),
		mustDef("send", policyDesc(sdktool.ToolExecutionChild, sdktool.ToolMutationNone, config.AgentToolDelegation)),
		mustDef("await", policyDesc(sdktool.ToolExecutionInteractiveWait, sdktool.ToolMutationNone, config.AgentToolDelegation)),
		mustDef("ask", policyDesc(sdktool.ToolExecutionInteractiveWait, sdktool.ToolMutationSession, config.AgentToolAsk)),
		mustDef("todo", policyDesc(sdktool.ToolExecutionSessionExclusive, sdktool.ToolMutationSession, config.AgentToolTodo)),
		mustDef("submit_domain_state", policyDesc(sdktool.ToolExecutionSessionExclusive, sdktool.ToolMutationSession, "domain_commit")),
		mustDef("write", producttools.WorkspaceWriteDescriptor(sdktool.ToolSourceWrite, config.AgentToolWorkspaceWrite, sdktool.ToolRecoveryReconcilable)),
		mustDef("apply_config", policyDesc(sdktool.ToolExecutionConfigExclusive, sdktool.ToolMutationConfig, config.AgentToolConfigApply)),
		mustDef("browser", policyDesc(sdktool.ToolExecutionSessionExclusive, sdktool.ToolMutationExternal, config.AgentToolBrowser)),
	}
	orig, mw, planCtx := &agentmiddleware.RunContext{Instruction: "keep", Tools: defs}, NewOrchestratorMiddleware(OrchestratorConfig{}), ContextWithToolAccessMode(context.Background(), ToolAccessModePlanReadOnly)
	_, filtered, err := mw.BeforeAgent(planCtx, orig)
	noErr(t, err)
	var names []string
	for _, d := range filtered.Tools {
		info, _ := d.Tool.Info(context.Background())
		names = append(names, info.Name)
	}
	if filtered == orig || len(orig.Tools) != len(defs) || strings.Join(names, ",") != "read,send,await,ask,todo" {
		t.Fatalf("filtered=%v", names)
	}
	for _, tc := range []struct {
		name    string
		desc    sdktool.ToolDescriptor
		allowed bool
	}{
		{"read", producttools.BoundedReadDescriptor(sdktool.ToolSourceRead, config.AgentToolFilesystemRead), true},
		{"ask", policyDesc(sdktool.ToolExecutionInteractiveWait, sdktool.ToolMutationSession, config.AgentToolAsk), true},
		{"submit_domain_state", policyDesc(sdktool.ToolExecutionSessionExclusive, sdktool.ToolMutationSession, "domain_commit"), false},
		{"write", producttools.WorkspaceWriteDescriptor(sdktool.ToolSourceWrite, config.AgentToolWorkspaceWrite, sdktool.ToolRecoveryReconcilable), false},
	} {
		called := false
		ep := wrapText(t, mw, &agentmiddleware.ToolContext{Name: tc.name, Definition: sdktool.ToolDefinitionSnapshot{Info: &agentschema.ToolInfo{Name: tc.name}, Descriptor: tc.desc}}, func(context.Context, string, ...sdktool.ToolOption) (string, error) {
			called = true
			return "executed", nil
		})
		if res, err := ep(planCtx, `{}`); err != nil || tc.allowed != called || (!tc.allowed && !strings.Contains(res, "Plan Mode is read-only")) {
			t.Fatalf("%s allowed=%t called=%t res=%q err=%v", tc.name, tc.allowed, called, res, err)
		}
	}

	for _, name := range []string{"write", "edit", "bash", "pwsh"} {
		called := false
		if res, err := wrapText(t, NewInteractiveStoryMiddleware(), testToolContext(name, ""), func(context.Context, string, ...sdktool.ToolOption) (string, error) { called = true; return "ok", nil })(context.Background(), `{}`); err != nil || called || !strings.Contains(res, "may mutate the workspace or host") {
			t.Fatalf("interactive block %s: %q %v", name, res, err)
		}
	}
	for _, omw := range []*OrchestratorMiddleware{{cfg: OrchestratorConfig{AgentKind: agentrun.AgentKindInteractiveStory}}, {cfg: OrchestratorConfig{AgentKind: "researcher", PolicyKind: agentrun.AgentKindInteractiveStory}}} {
		called := false
		if res, err := wrapText(t, omw, testToolContext("write", "c1"), func(context.Context, string, ...sdktool.ToolOption) (string, error) { called = true; return "ok", nil })(context.Background(), `{"path":"ch.md"}`); err != nil || called || !strings.Contains(res, "may mutate the workspace or host") {
			t.Fatalf("orchestrator interactive block: %q %v", res, err)
		}
	}

	iDefs, err := NewCatalog(nil).InteractiveStory(ProjectInteractiveContext(agentinteractive.InteractiveStoryToolContext{
		PrepareTurn: func(context.Context, interactive.TurnCheckRequest) (interactive.RuleResolution, error) {
			return interactive.RuleResolution{}, nil
		},
		SubmitTurnResult: func(context.Context, interactive.TurnSubmissionInput) (interactive.TurnSubmissionReceipt, error) {
			return interactive.TurnSubmissionReceipt{}, nil
		},
		SubmitStateSchemaBatch: func(context.Context, interactive.ActorStateSchemaBatch) (interactive.ActorStateSchemaBatchResult, error) {
			return interactive.ActorStateSchemaBatchResult{}, nil
		},
		SelectProtagonist: func(context.Context, string) (interactive.StoryProtagonist, error) {
			return interactive.StoryProtagonist{}, nil
		},
	}))(config.ResolvedAgentToolSettings{})
	noErr(t, err)
	wanted := map[string]bool{"prepare_interactive_turn": false, "submit_interactive_turn": false, "initialize_story_state_schema": false, "select_story_protagonist": false}
	for _, d := range iDefs {
		info, _ := d.Tool.Info(context.Background())
		if _, ok := wanted[info.Name]; ok {
			wanted[info.Name] = true
			if (&OrchestratorMiddleware{cfg: OrchestratorConfig{PolicyKind: config.AgentKindInteractiveStory, EnforceToolSettings: true}}).buildToolDecision(context.Background(), &agentmiddleware.ToolContext{Name: info.Name, Definition: sdktool.ToolDefinitionSnapshot{Info: info, Descriptor: d.Descriptor}}, `{}`).Action != "allowed" {
				t.Fatalf("%s blocked", info.Name)
			}
		}
	}
	for k, ok := range wanted {
		if !ok {
			t.Fatalf("missing interactive tool %s", k)
		}
	}

	capMW := &OrchestratorMiddleware{cfg: OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, EnforceToolSettings: true, ToolSettings: config.ResolvedAgentToolSettings{config.AgentToolFilesystemRead: true}}}
	if d := capMW.buildToolDecision(context.Background(), testToolContext("write", "c1"), `{}`); d.Action != "blocked" || !strings.Contains(d.Reason, "workspace_write") {
		t.Fatalf("disabled capability: %+v", d)
	}
	if d := capMW.buildToolDecision(context.Background(), testToolContext("dynamic_unknown", "u1"), `{}`); d.Action != "blocked" || !strings.Contains(d.Reason, "ToolDescriptor") {
		t.Fatalf("undeclared tool: %+v", d)
	}
	if d := capMW.buildToolDecision(context.Background(), testToolContext("search_story_history", ""), `{}`); d.Action != "allowed" {
		t.Fatalf("capability-free tool blocked: %+v", d)
	}

	wsDefs, err := NewCatalog(&config.Config{Workspace: t.TempDir()}).Workspace(config.ResolvedAgentToolSettings{config.AgentToolFilesystemRead: true})
	noErr(t, err)
	reg := map[string]bool{}
	for _, d := range wsDefs {
		info, _ := d.Tool.Info(context.Background())
		reg[info.Name] = true
	}
	if !reg["read"] || !reg["glob"] || !reg["grep"] || reg["write"] || reg["edit"] || reg["bash"] || reg["pwsh"] {
		t.Fatalf("workspace catalog mismatch: %v", reg)
	}
}

func TestArgumentSafetyReceiptsVerificationErrorsAndGate(t *testing.T) {
	mw, called := &OrchestratorMiddleware{cfg: OrchestratorConfig{AgentKind: agentrun.AgentKindIDE}}, false
	w := wrapText(t, mw, testToolContext("write", "c1"), func(context.Context, string, ...sdktool.ToolOption) (string, error) { called = true; return "ok", nil })
	if res, err := w(context.Background(), `{"path":"chapters/ch01.md","content":"a\\nb\n\t\""}`); err != nil || !called || res != "ok" {
		t.Fatalf("escaped JSON rejected: %q %v", res, err)
	}
	called = false
	if res, err := w(context.Background(), "{\"path\":\"chapters/ch01.md\",\"content\":\"unterminated\\"); err != nil || called || !strings.Contains(res, "not a complete JSON object") {
		t.Fatalf("malformed JSON not blocked: %q %v", res, err)
	}
	if got := toolresult.TargetFromArguments(`{"path":"chapters/ch01.md","content":"unterminated`); got != "chapters/ch01.md" {
		t.Fatalf("partial path=%q", got)
	}

	for _, tc := range []struct {
		finish, reason string
		retryable      bool
	}{
		{"length", "model_output_token_limit", true},
		{"max_tokens", "model_output_token_limit", true},
		{"model_context_window_exceeded", "model_context_window_exceeded", true},
		{"incomplete", "model_output_incomplete", true},
		{"content_filter", "model_output_interrupted_by_content_filter", false},
	} {
		ws := t.TempDir()
		ledger, err := agentrun.NewLedger(ws, agentrun.LedgerPolicy{Enabled: tc.finish == "content_filter"})
		noErr(t, err)
		obs := agentrun.NewObserver(ledger, "root-span")
		obs.RecordLLMOutcome(agentrun.LLMOutcome{FinishReason: tc.finish, RequestedTools: []string{"write"}})
		called = false
		args := `{"path":"chapters/ch01.md","content":"valid"}`
		if tc.finish == "content_filter" {
			args = `{"path":"chapters/ch01.md","content":"truncated`
		}
		res, err := w(agentrun.ContextWithObserver(context.Background(), obs), args)
		ledger.Close()
		if err != nil || called || !strings.Contains(res, "reason: "+tc.reason) || !strings.Contains(res, fmt.Sprintf("retryable: %t", tc.retryable)) {
			t.Fatalf("%s unexpected: called=%t err=%v res=%s", tc.finish, called, err, res)
		}
		if tc.finish == "content_filter" {
			tr, err := agentrun.ReadRunTrace(agentrun.TraceLocation{Workspace: ws}, ledger.ID())
			noErr(t, err)
			var dec, attrs map[string]any
			for _, r := range tr.Records {
				if r.Type == "tool_decision" {
					dec, _ = r.Data["decision"].(map[string]any)
				} else if r.Type == "tool_call" {
					attrs, _ = r.Data["attrs"].(map[string]any)
				}
			}
			if dec == nil || attrs == nil || dec["model_finish_reason"] != "content_filter" || attrs["args_complete"] != false {
				t.Fatalf("trace missing metadata")
			}
		}
	}

	rootCtx := agentexecution.ContextWithToolCall(context.Background(), "call-1", "task")
	childCtx, finishChild, err := agentexecution.BeginChildInvocation(rootCtx, "researcher")
	noErr(t, err)
	defer func() { _ = finishChild() }()
	if rootID, childID := mw.buildToolDecision(rootCtx, testToolContext("write", "call-1"), `{}`).ExecutionID, mw.buildToolDecision(childCtx, testToolContext("write", "call-1"), `{}`).ExecutionID; rootID != "call-1" || childID == rootID {
		t.Fatalf("nested IDs: root=%q child=%q", rootID, childID)
	}

	rec := agenttool.ExecutionRecord{ToolName: agentinteractive.TurnSubmissionToolName, Status: "success"}
	applyInteractiveTurnReceiptToExecutionRecord(&rec, agentschema.ToolResult{Details: []byte(`{"ready":false,"module_status":{"state_changes":"rejected"},"diagnostics":[{"code":"x"}],"retry_modules":["state_changes"]}`)})
	if rec.DomainStatus != "rejected" || rec.DomainDiagnosticCount != 1 || !reflect.DeepEqual(rec.RetryModules, []string{"state_changes"}) {
		t.Fatalf("interactive receipt=%+v", rec)
	}
	wsRec := agenttool.ExecutionRecord{ToolName: "write", ExecutionID: "w1", Status: "success", Descriptor: producttools.WorkspaceWriteDescriptor(sdktool.ToolSourceWrite, config.AgentToolWorkspaceWrite, sdktool.ToolRecoveryReconcilable)}
	applyToolMutationReceiptToExecutionRecord(&wsRec, agentschema.ToolResult{Details: []byte(`{"schema":"workspace_change.tool_result.v1","status":"applied","workspace":"/ws","change_group_id":"g1","change_set_id":"c1","path":"chapters/ch01.md","revision":"a","apply_state":"applied"}`)})
	if m, ok := agenttool.MutationFromExecutionRecord(wsRec); !ok || m.Target != "chapters/ch01.md" || m.ChangeSetID != "c1" {
		t.Fatalf("ws mutation=%+v ok=%t", m, ok)
	}
	loreRec := agenttool.ExecutionRecord{ToolName: "write_lore_items", ExecutionID: "l1", Status: "success", Descriptor: producttools.WorkspaceWriteDescriptor(agenttool.ToolSourceLore, config.AgentToolLoreWrite, sdktool.ToolRecoveryReconcilable)}
	applyToolMutationReceiptToExecutionRecord(&loreRec, agentschema.ToolResult{Details: []byte(`{"schema":"lore.write.v1","item_ids":["hero","hero","world"],"deleted_ids":["old"]}`)})
	if m, ok := agenttool.MutationFromExecutionRecord(loreRec); !ok || !reflect.DeepEqual(m.LoreItemIDs, []string{"hero", "world"}) || !reflect.DeepEqual(m.DeletedLoreItemIDs, []string{"old"}) {
		t.Fatalf("lore mutation=%+v", m)
	}

	ws := t.TempDir()
	bs := book.NewService(ws)
	_ = bs.WriteBinaryFile("assets/writing/ch01.png", []byte("img"))
	for _, tc := range []struct {
		mut    agenttool.Mutation
		status string
	}{
		{agenttool.Mutation{ToolName: producttools.GenerateImageToolName, Target: "assets/writing/ch01.png", Source: agenttool.ToolSourceImage, MutationScope: agenttool.ToolMutationWorkspace, PostCheck: agenttool.ToolPostCheckWorkspaceChange}, "ok"},
		{agenttool.Mutation{ToolName: "write", Target: filepath.Join(ws+"-outside", "x.md"), Source: agenttool.ToolSourceWrite, MutationScope: agenttool.ToolMutationWorkspace, PostCheck: agenttool.ToolPostCheckWorkspaceChange}, "warning"},
	} {
		if v := agenttool.VerifyPostRunMutations(bs, []agenttool.Mutation{tc.mut}); v.Status != tc.status {
			t.Fatalf("verify %s=%+v", tc.mut.Target, v)
		}
	}
	if v := ApplyMutationWarnings(agentrun.Options{WriteMode: agentrun.WriteModeReadOnly}, agenttool.Verification{Status: "ok", Mutations: 1}, nil); v.Status != "warning" || len(v.Warnings) != 1 {
		t.Fatalf("read-only warning=%+v", v)
	}

	obs, errMW := agentrun.NewObserver(nil, ""), &OrchestratorMiddleware{cfg: OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, ToolResultMaxBytes: 64}}
	oCtx := agentrun.ContextWithObserver(context.Background(), obs)
	ep, _ := errMW.WrapToolCall(context.Background(), func(context.Context, string, ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		return agentschema.ToolResult{}, errors.New(strings.Repeat("巨大错误", 5000) + "TAIL\xff")
	}, testToolContext("read", "e1"))
	if res, err := ep(oCtx, `{"path":"large.txt"}`); err != nil || !strings.Contains(res.ModelContent, "TAIL") || len(res.DisplayContent) > maxToolErrorDiagnosticBytes || !utf8.ValidString(res.DisplayContent) || !utf8.ValidString(res.ModelContent) {
		t.Fatalf("error projection=%+v err=%v", res, err)
	}
	if rec := obs.ToolExecutions()[0]; !rec.Truncated || len(rec.Result) > 64 || len(rec.Error) > maxToolErrorDiagnosticBytes {
		t.Fatalf("audit record not bounded: %+v", rec)
	}
	epErrRec, _ := errMW.WrapToolCall(context.Background(), func(context.Context, string, ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		r := sdktool.ToolErrorResult("fail", "fail")
		r.Details = []byte(`{"schema":"workspace_change.tool_result.v1","status":"applied","workspace":"/ws","change_group_id":"g1","change_set_id":"c1","path":"chapters/committed.md"}`)
		return r, errors.New("post-commit error")
	}, testToolContext("write", "e3"))
	_, _ = epErrRec(oCtx, `{"path":"chapters/committed.md"}`)
	if m, ok := agenttool.MutationFromExecutionRecord(obs.ToolExecutions()[1]); !ok || m.Target != "chapters/committed.md" {
		t.Fatal("committed receipt lost on error")
	}

	// Gate: parallel reads, exclusive serialization, symlink identity, cancellation.
	gMW := &OrchestratorMiddleware{cfg: OrchestratorConfig{ToolSettings: config.ResolvedAgentToolSettings{config.AgentToolFilesystemRead: true, config.AgentToolWorkspaceWrite: true, config.AgentToolShell: true}, EnforceToolSettings: true}, executionGate: &toolExecutionGate{}}
	entered, release, errs := make(chan string, 2), make(chan struct{}), make(chan error, 2)
	blockFn := func(ctx context.Context, args string, _ ...sdktool.ToolOption) (string, error) {
		entered <- args
		<-release
		return "ok", nil
	}
	go func() {
		_, e := wrapText(t, gMW, testToolContext("read", ""), blockFn)(context.Background(), `{}`)
		errs <- e
	}()
	go func() {
		_, e := wrapText(t, gMW, testToolContext("grep", ""), blockFn)(context.Background(), `{}`)
		errs <- e
	}()
	for range 2 {
		select {
		case <-entered:
		case <-time.After(250 * time.Millisecond):
			t.Fatal("parallel reads deadlocked")
		}
	}
	close(release)
	noErr(t, <-errs)
	noErr(t, <-errs)

	if gA := sharedToolExecutionGate(ws); gA != sharedToolExecutionGate(ws) {
		t.Fatal("distinct gates")
	} else if runtime.GOOS != "windows" {
		link := filepath.Join(t.TempDir(), "ws-link")
		if os.Symlink(ws, link) == nil && sharedToolExecutionGate(link) != gA {
			t.Fatal("symlink distinct gate")
		}
	}

	wEnt, relBash, relEdit := make(chan string, 2), make(chan struct{}), make(chan struct{})
	bErr, eErr := make(chan error, 1), make(chan error, 1)
	go func() {
		_, e := wrapText(t, gMW, testToolContext("bash", ""), func(context.Context, string, ...sdktool.ToolOption) (string, error) {
			wEnt <- "bash"
			<-relBash
			return "ok", nil
		})(context.Background(), `{"command":"x"}`)
		bErr <- e
	}()
	<-wEnt
	go func() {
		_, e := wrapText(t, gMW, testToolContext("edit", ""), func(context.Context, string, ...sdktool.ToolOption) (string, error) {
			wEnt <- "edit"
			<-relEdit
			return "ok", nil
		})(context.Background(), `{"path":"a"}`)
		eErr <- e
	}()
	select {
	case v := <-wEnt:
		t.Fatalf("edit overlapped bash: %s", v)
	case <-time.After(25 * time.Millisecond):
	}
	close(relBash)
	noErr(t, <-bErr)
	if <-wEnt != "edit" {
		t.Fatal("expected edit second")
	}
	close(relEdit)
	noErr(t, <-eErr)

	g := &toolExecutionGate{}
	rel, _ := g.acquire(context.Background(), toolExecutionExclusive)
	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan error, 1)
	go func() { _, err := g.acquire(ctx, toolExecutionParallelRead); doneCh <- err }()
	time.Sleep(15 * time.Millisecond)
	cancel()
	if err := <-doneCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter=%v", err)
	}
	rel()
}

func TestConfigReadEditDiagnosticsLossyShellAndLosslessPipeline(t *testing.T) {
	const limit, args = 128 << 10, `{"operation":"get","resource":"narrative_style","ids":["large"]}`
	cfg := &config.Config{NovaDir: t.TempDir(), Workspace: t.TempDir()}
	_, err := teller.NewLibrary(cfg.NovaDir).Create(teller.Definition{ID: "large", Name: "Large", Slots: []teller.PromptSlot{{ID: "a", Target: "system", Enabled: true, Content: strings.Repeat("叙述🌌\"\\\n", 12000)}}})
	noErr(t, err)
	defs, err := configresource.NewTools(cfg, limit)
	noErr(t, err)
	toolset, _ := sdktool.StaticTools(defs...)
	for _, available := range []bool{true, false} {
		model := &scriptedModel{first: []agentschema.ToolCall{{ID: "c1", Type: "function", Function: agentschema.FunctionCall{Name: "config_read", Arguments: args}}}}
		def := agent.Definition{Name: "large-config-read", Model: model, Tools: toolset, Middlewares: []agentmiddleware.Middleware{NewOrchestratorMiddleware(OrchestratorConfig{AgentKind: config.AgentKindGeneral, Workspace: cfg.Workspace, ToolResultMaxBytes: limit})}, ResultProcessor: publicresult.Standard(publicresult.Policy{MaxBytes: limit})}
		store, _ := toolartifact.NewStateStore(t.TempDir(), "config-read")
		if available {
			def.Artifacts, _ = sdktool.IdentifyToolArtifactStorage(store, agentschema.CapabilityIdentity{Kind: "test.cfg", Version: 1})
		}
		outcome, runErr, results := runPublicLifecycle(t, def, agentrun.NewObserver(nil, ""))
		if !available {
			if runErr == nil || outcome.Status != agentschema.ResultFailed || model.calls.Load() != 1 {
				t.Fatalf("missing store should fail: %+v %v", outcome, runErr)
			}
			continue
		}
		res := results["config_read"]
		if runErr != nil || outcome.Status != agentschema.ResultCompleted || !res.Metadata.ModelTruncated || len(res.Artifacts) != 1 {
			t.Fatalf("large config read: %+v %v", res, runErr)
		}
		path, err := store.ResolveToolArtifactPath(t.Context(), res.Artifacts[0].ReadablePath)
		noErr(t, err)
		complete, _ := os.ReadFile(path)
		if orig, _ := defs[0].Tool.Run(t.Context(), args); string(complete) != orig.ModelContent {
			t.Fatal("artifact altered output")
		}
		wsObj, _ := publictools.OpenWorkspaceWithOptions(publictools.WorkspaceOptions{Root: cfg.Workspace, Limits: publictools.WorkspaceLimits{MaxResultBytes: 32 << 10}})
		adapter, _ := publictools.LocalFileAdapter(wsObj)
		readTool, _ := publictools.Read([]publictools.ReadAdapter{adapter}, publictools.WithMaxResultBytes(32<<10))
		var recovered strings.Builder
		for byteOffset := 0; ; {
			a, _ := json.Marshal(map[string]any{"path": path, "offset": 1, "byte_offset": byteOffset, "limit": 1})
			page, err := readTool.Tool.Run(t.Context(), string(a))
			noErr(t, err)
			var env struct {
				Limits struct {
					Truncated      bool `json:"truncated"`
					NextByteOffset int  `json:"next_byte_offset"`
				} `json:"limits"`
			}
			_ = json.Unmarshal(page.Details, &env)
			_, content, found := strings.Cut(page.ModelContent, "\n1\t")
			if !found || !utf8.ValidString(content) || len(page.ModelContent) > 32<<10 {
				t.Fatal("invalid bounded UTF-8 read")
			}
			recovered.WriteString(content)
			if !env.Limits.Truncated {
				break
			}
			byteOffset = env.Limits.NextByteOffset
		}
		if recovered.String() != string(complete) {
			t.Fatal("continuation mismatch")
		}
	}

	ws := t.TempDir()
	path, original := filepath.Join(ws, "state.md"), "## First\n\nsame\n## Second\n\nsame\nexisting"
	_ = os.WriteFile(path, []byte(original), 0o644)
	wsDefs, _ := NewCatalog(&config.Config{Workspace: ws}).Workspace(config.ResolvedAgentToolSettings{config.AgentToolWorkspaceWrite: true})
	wsSet, _ := sdktool.StaticTools(wsDefs...)
	res, err, projs := runPublicLifecycle(t, agent.Definition{
		Name: agentrun.AgentKindIDE, Instructions: "edit", Tools: wsSet, ResultProcessor: publicresult.Standard(publicresult.Policy{MaxBytes: 4096}),
		Model:       &scriptedModel{first: []agentschema.ToolCall{{ID: "e1", Type: "function", Function: agentschema.FunctionCall{Name: "edit", Arguments: `{"path":"state.md","edits":[{"old_string":"existing","new_string":"updated"},{"old_string":"same","new_string":"unique"},{"old_string":"missing","new_string":"found"}]}`}}}},
		Middlewares: []agentmiddleware.Middleware{NewOrchestratorMiddleware(OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, PolicyKind: agentrun.AgentKindIDE, Workspace: ws})},
	}, agentrun.NewObserver(nil, ""))
	if b, _ := os.ReadFile(path); err != nil || res.Status != agentschema.ResultCompleted || !strings.Contains(projs["edit"].DisplayContent, "expand old_string") || string(b) != original {
		t.Fatalf("edit diagnostics: %+v %v", res, err)
	}

	var shellCalls, laterCalls atomic.Int32
	lossy := agentschema.ToolResult{ModelContent: `{"schema":"process.result.v1","output_truncated":true}`, Details: []byte(`{"schema":"process.result.v1","output_truncated":true}`), Status: agentschema.ToolResultSuccess, Metadata: agentschema.ToolResultMetadata{OriginalModelBytes: 64 * 1024, ModelTruncated: true, ArtifactPersistence: &agentschema.ToolArtifactPersistence{Attempted: true, Complete: false, FailureReason: agentschema.ToolArtifactFailureCommit}}}
	shTool, _ := sdktool.InferTool("bash", "lossy", func(context.Context, struct {
		Command string `json:"command"`
	}) (agentschema.ToolResult, error) { shellCalls.Add(1); return lossy, nil })
	laterTool, _ := sdktool.InferTool("later_shell", "later", func(context.Context, struct {
		Command string `json:"command"`
	}) (agentschema.ToolResult, error) { laterCalls.Add(1); return agentschema.TextToolResult("nope"), nil })
	shDesc := testToolContext("bash", "").Definition.Descriptor
	shDesc.ResultRetention, shDesc.MaxResultBytes = agentschema.ToolResultProtected, 256
	shSet, _ := sdktool.StaticTools(sdktool.ToolDefinition{Tool: shTool, Descriptor: shDesc}, sdktool.ToolDefinition{Tool: laterTool, Descriptor: shDesc})
	if shRes, shErr, shOut := runPublicLifecycle(t, agent.Definition{
		Name: "lossy", Instructions: "run", Tools: shSet, ResultProcessor: publicresult.Standard(publicresult.Policy{MaxBytes: 256}), Execution: agentexecution.ExecutionPolicy{MaxIterations: 3},
		Model:       &scriptedModel{repeat: true, first: []agentschema.ToolCall{{ID: "c1", Type: "function", Function: agentschema.FunctionCall{Name: "bash", Arguments: `{"command":"x"}`}}, {ID: "c2", Type: "function", Function: agentschema.FunctionCall{Name: "later_shell", Arguments: `{"command":"y"}`}}}},
		Middlewares: []agentmiddleware.Middleware{NewOrchestratorMiddleware(OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, ToolResultMaxBytes: 256})},
	}, agentrun.NewObserver(nil, "")); shErr == nil || shRes.Status != agentschema.ResultFailed || shellCalls.Load() != 1 || laterCalls.Load() != 0 || shOut["later_shell"].SyntheticReason != agentschema.ToolSyntheticPolicyBlocked {
		t.Fatalf("lossy shell failed to halt: %+v %v", shRes, shErr)
	}

	bigBody := "HEAD-SENTINEL\n" + strings.Repeat("complete output ", 100) + "\nTAIL-SENTINEL"
	writeTool, _ := sdktool.InferTool("write", "big", func(context.Context, struct {
		Path string `json:"path"`
	}) (agentschema.ToolResult, error) { r := agentschema.TextToolResult(bigBody); r.Details = []byte(`{"schema":"workspace_change.tool_result.v1","status":"applied","workspace":"/ws","change_group_id":"g","change_set_id":"change-large","path":"chapters/large.md","apply_state":"applied"}`); return r, nil })
	wDesc := testToolContext("write", "c").Definition.Descriptor
	wDesc.MaxResultBytes = 256
	wSet, _ := sdktool.StaticTools(sdktool.ToolDefinition{Tool: writeTool, Descriptor: wDesc})
	artStore := &memArtifactStore{}
	arts, _ := sdktool.IdentifyToolArtifactStorage(artStore, agentschema.CapabilityIdentity{Kind: "test.arts", Version: 1})
	wObs := agentrun.NewObserver(nil, "")
	if wRes, wErr, wOut := runPublicLifecycle(t, agent.Definition{
		Name: "lossless", Tools: wSet, Artifacts: arts, ResultProcessor: publicresult.Standard(publicresult.Policy{MaxBytes: 256}),
		Model:       &scriptedModel{first: []agentschema.ToolCall{{ID: "cw", Type: "function", Function: agentschema.FunctionCall{Name: "write", Arguments: `{"path":"chapters/large.md"}`}}}},
		Middlewares: []agentmiddleware.Middleware{NewOrchestratorMiddleware(OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, ToolResultMaxBytes: 256})},
		Effects: agentcanonical.EffectApplierFuncs{
			CapabilityIdentity: agentschema.CapabilityIdentity{Kind: "test.eff", Version: 1},
			ApplyEffectsFn: func(_ context.Context, reqs []agentcanonical.EffectRequest) ([]agentcanonical.EffectResult, error) {
				out := make([]agentcanonical.EffectResult, len(reqs))
				for i, r := range reqs {
					out[i] = agentcanonical.EffectResult{ID: r.ID, Revision: "effect"}
				}
				return out, nil
			},
		},
	}, wObs); wErr != nil || wRes.Status != agentschema.ResultCompleted || artStore.content.String() != bigBody ||
		!strings.Contains(wOut["write"].ModelContent, "HEAD-SENTINEL") || !strings.Contains(wOut["write"].ModelContent, "TAIL-SENTINEL") ||
		wObs.ToolExecutions()[0].ChangeSetID != "change-large" || len(wObs.ToolExecutions()[0].Result) > 256 {
		t.Fatalf("lossless pipeline: %+v %v", wRes, wErr)
	}
}
