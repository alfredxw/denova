package toolruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"denova/config"
	agentinteractive "denova/internal/agents/interactive"
	agentrun "denova/internal/agents/run"
	agenttool "denova/internal/agents/tool"
	"denova/internal/agents/toolresult"
	producttools "denova/internal/agents/tools"
	"denova/internal/book"
	"denova/internal/interactive"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentschema "github.com/alfredxw/denova/agent/schema"
	sdktool "github.com/alfredxw/denova/agent/tool"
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
			Source: sdktool.ToolSourceShell, Capability: config.AgentToolShell,
			Execution: sdktool.ToolExecutionWorkspaceExclusive, MutationScope: sdktool.ToolMutationExternal,
			PostCheck: sdktool.ToolPostCheckExternalReceipt, Recovery: sdktool.ToolRecoveryNonIdempotent,
			ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: agentschema.ToolResultDeferred,
			Steering: sdktool.SteeringFinishCurrent, MaxResultBytes: toolresult.DefaultMaxBytes,
		}
	default:
		return &agentmiddleware.ToolContext{Name: name, ProviderCallID: callID}
	}
	return &agentmiddleware.ToolContext{
		Name: name, ProviderCallID: callID,
		Definition: sdktool.ToolDefinitionSnapshot{Info: &agentschema.ToolInfo{Name: name}, Descriptor: d},
	}
}

type stubPolicyTool struct{ name string }

func (s stubPolicyTool) Info(context.Context) (*agentschema.ToolInfo, error) {
	return &agentschema.ToolInfo{Name: s.name}, nil
}
func (stubPolicyTool) Run(context.Context, string, ...sdktool.ToolOption) (agentschema.ToolResult, error) {
	return agentschema.TextToolResult("executed"), nil
}

func policyDesc(exec sdktool.ToolExecutionClass, mut sdktool.ToolMutationScope, cap string) sdktool.ToolDescriptor {
	d := sdktool.ToolDescriptor{
		Source: sdktool.ToolSourceOther, Capability: cap, Execution: exec, MutationScope: mut,
		ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: agentschema.ToolResultProtected,
		Steering: sdktool.SteeringFinishCurrent, MaxResultBytes: 1024,
	}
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

func TestPlanReadOnlyAccessFiltersAndBlocksExecution(t *testing.T) {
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
	orig := &agentmiddleware.RunContext{Instruction: "keep", Tools: defs}
	mw, planCtx := NewOrchestratorMiddleware(OrchestratorConfig{}), ContextWithToolAccessMode(context.Background(), ToolAccessModePlanReadOnly)
	_, filtered, err := mw.BeforeAgent(planCtx, orig)
	if err != nil || filtered == orig || len(orig.Tools) != len(defs) {
		t.Fatalf("BeforeAgent err=%v same=%t origLen=%d", err, filtered == orig, len(orig.Tools))
	}
	var names []string
	for _, d := range filtered.Tools {
		info, _ := d.Tool.Info(context.Background())
		names = append(names, info.Name)
	}
	if got := strings.Join(names, ","); got != "read,send,await,ask,todo" {
		t.Fatalf("filtered tools = %q", got)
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
		ep, _ := mw.WrapToolCall(context.Background(), func(context.Context, string, ...sdktool.ToolOption) (agentschema.ToolResult, error) {
			called = true
			return agentschema.TextToolResult("executed"), nil
		}, &agentmiddleware.ToolContext{Name: tc.name, Definition: sdktool.ToolDefinitionSnapshot{Info: &agentschema.ToolInfo{Name: tc.name}, Descriptor: tc.desc}})
		res, err := ep(planCtx, `{}`)
		noErr(t, err)
		if tc.allowed && (!called || res.ModelContent != "executed") {
			t.Fatalf("%s should execute", tc.name)
		}
		if !tc.allowed && (called || !strings.Contains(res.ModelContent, "Plan Mode is read-only")) {
			t.Fatalf("%s should be blocked by Plan Mode: called=%t res=%q", tc.name, called, res.ModelContent)
		}
	}
}

func TestInteractiveStoryAndPolicyBoundaries(t *testing.T) {
	imw := NewInteractiveStoryMiddleware()
	for _, name := range []string{"write", "edit", "bash", "pwsh"} {
		called := false
		ep := wrapText(t, imw, testToolContext(name, ""), func(context.Context, string, ...sdktool.ToolOption) (string, error) { called = true; return "ok", nil })
		if res, err := ep(context.Background(), `{}`); err != nil || called || !strings.Contains(res, "may mutate the workspace or host") {
			t.Fatalf("interactive block %s failed: called=%t res=%q err=%v", name, called, res, err)
		}
	}
	called := false
	ep := wrapText(t, imw, testToolContext("read", ""), func(context.Context, string, ...sdktool.ToolOption) (string, error) { called = true; return "ok", nil })
	if res, err := ep(context.Background(), `{}`); err != nil || !called || res != "ok" {
		t.Fatalf("read blocked in interactive mode: %q %v", res, err)
	}

	for _, mw := range []*OrchestratorMiddleware{
		{cfg: OrchestratorConfig{AgentKind: agentrun.AgentKindInteractiveStory}},
		{cfg: OrchestratorConfig{AgentKind: "researcher", PolicyKind: agentrun.AgentKindInteractiveStory}},
	} {
		called = false
		w := wrapText(t, mw, testToolContext("write", "c1"), func(context.Context, string, ...sdktool.ToolOption) (string, error) { called = true; return "ok", nil })
		if res, err := w(context.Background(), `{"path":"chapters/ch01.md"}`); err != nil || called || !strings.Contains(res, "may mutate the workspace or host") {
			t.Fatalf("orchestrator interactive block failed: called=%t res=%q err=%v", called, res, err)
		}
	}

	defs, err := NewCatalog(nil).InteractiveStory(ProjectInteractiveContext(agentinteractive.InteractiveStoryToolContext{
		PrepareTurn:            func(context.Context, interactive.TurnCheckRequest) (interactive.RuleResolution, error) { return interactive.RuleResolution{}, nil },
		SubmitTurnResult:       func(context.Context, interactive.TurnSubmissionInput) (interactive.TurnSubmissionReceipt, error) { return interactive.TurnSubmissionReceipt{}, nil },
		SubmitStateSchemaBatch: func(context.Context, interactive.ActorStateSchemaBatch) (interactive.ActorStateSchemaBatchResult, error) { return interactive.ActorStateSchemaBatchResult{}, nil },
		SelectProtagonist:      func(context.Context, string) (interactive.StoryProtagonist, error) { return interactive.StoryProtagonist{}, nil },
	}))(config.ResolvedAgentToolSettings{})
	noErr(t, err)
	wanted := map[string]bool{"prepare_interactive_turn": false, "submit_interactive_turn": false, "initialize_story_state_schema": false, "select_story_protagonist": false}
	for _, d := range defs {
		info, _ := d.Tool.Info(context.Background())
		if _, ok := wanted[info.Name]; !ok {
			continue
		}
		wanted[info.Name] = true
		if d.Descriptor.Execution != sdktool.ToolExecutionSessionExclusive || d.Descriptor.MutationScope != sdktool.ToolMutationSession {
			t.Fatalf("%s unexpected descriptor: %+v", info.Name, d.Descriptor)
		}
		tc := &agentmiddleware.ToolContext{Name: info.Name, Definition: sdktool.ToolDefinitionSnapshot{Info: info, Descriptor: d.Descriptor}}
		if (&OrchestratorMiddleware{cfg: OrchestratorConfig{PolicyKind: config.AgentKindInteractiveStory, EnforceToolSettings: true}}).buildToolDecision(context.Background(), tc, `{}`).Action != "allowed" {
			t.Fatalf("%s blocked by orchestrator policy", info.Name)
		}
	}
	for k, ok := range wanted {
		if !ok {
			t.Fatalf("missing interactive workflow tool %s", k)
		}
	}

	capMW := &OrchestratorMiddleware{cfg: OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, EnforceToolSettings: true, ToolSettings: config.ResolvedAgentToolSettings{config.AgentToolFilesystemRead: true}}}
	called = false
	w := wrapText(t, capMW, testToolContext("write", "c1"), func(context.Context, string, ...sdktool.ToolOption) (string, error) { called = true; return "ok", nil })
	if res, err := w(context.Background(), `{"path":"chapters/ch01.md"}`); err != nil || called || !strings.Contains(res, "workspace_write") {
		t.Fatalf("disabled capability not blocked: %q %v", res, err)
	}
	if d := capMW.buildToolDecision(context.Background(), testToolContext("dynamic_unknown", "u1"), `{}`); d.Action != "blocked" || !strings.Contains(d.Reason, "ToolDescriptor") {
		t.Fatalf("undeclared tool decision = %#v", d)
	}
	if d := capMW.buildToolDecision(context.Background(), testToolContext("search_story_history", ""), `{}`); d.Action != "allowed" {
		t.Fatalf("capability-free declared tool blocked: %#v", d)
	}

	wsDefs, err := NewCatalog(&config.Config{Workspace: t.TempDir()}).Workspace(config.ResolvedAgentToolSettings{config.AgentToolFilesystemRead: true})
	noErr(t, err)
	reg := map[string]bool{}
	for _, d := range wsDefs {
		info, _ := d.Tool.Info(context.Background())
		reg[info.Name] = true
	}
	for _, want := range []string{"read", "glob", "grep"} {
		if !reg[want] {
			t.Fatalf("missing read tool %s", want)
		}
	}
	for _, forbid := range []string{"write", "edit", "bash", "pwsh"} {
		if reg[forbid] {
			t.Fatalf("disabled tool %s registered", forbid)
		}
	}
}

func TestArgumentValidationIncompleteModelAndReceipts(t *testing.T) {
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
		t.Fatalf("partial path = %q", got)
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
		if err != nil || called {
			t.Fatalf("%s executed unexpectedly: called=%t err=%v", tc.finish, called, err)
		}
		for _, want := range []string{"reason: " + tc.reason, fmt.Sprintf("retryable: %t", tc.retryable), "workspace_mutated: false", "args_complete: false", "model_finish_reason: " + tc.finish} {
			if !strings.Contains(res, want) {
				t.Fatalf("%s missing %q:\n%s", tc.finish, want, res)
			}
		}
		if tc.finish == "content_filter" {
			trace, err := agentrun.ReadRunTrace(agentrun.TraceLocation{Workspace: ws}, ledger.ID())
			noErr(t, err)
			var dec, attrs map[string]any
			for _, r := range trace.Records {
				if r.Type == "tool_decision" {
					dec, _ = r.Data["decision"].(map[string]any)
				} else if r.Type == "tool_call" {
					attrs, _ = r.Data["attrs"].(map[string]any)
				}
			}
			if dec == nil || attrs == nil || dec["model_finish_reason"] != "content_filter" || attrs["args_complete"] != false {
				t.Fatalf("content filter trace missing metadata: dec=%#v attrs=%#v", dec, attrs)
			}
		}
	}

	rootCtx := agentexecution.ContextWithToolCall(context.Background(), "call-1", "task")
	rootDec := mw.buildToolDecision(rootCtx, testToolContext("write", "call-1"), `{}`)
	childCtx, finishChild, err := agentexecution.BeginChildInvocation(rootCtx, "researcher")
	noErr(t, err)
	defer func() { _ = finishChild() }()
	childDec := mw.buildToolDecision(childCtx, testToolContext("write", "call-1"), `{}`)
	if rootDec.ExecutionID != "call-1" || childDec.ExecutionID == rootDec.ExecutionID || childDec.ExecutionID != mw.buildToolDecision(childCtx, testToolContext("write", "call-1"), `{}`).ExecutionID {
		t.Fatalf("nested execution IDs invalid: root=%q child=%q", rootDec.ExecutionID, childDec.ExecutionID)
	}

	rec := agenttool.ExecutionRecord{ToolName: agentinteractive.TurnSubmissionToolName, Status: "success"}
	applyInteractiveTurnReceiptToExecutionRecord(&rec, agentschema.ToolResult{Details: []byte(`{"ready":false,"module_status":{"state_changes":"rejected"},"diagnostics":[{"code":"x"}],"retry_modules":["state_changes"]}`)})
	if rec.DomainStatus != "rejected" || rec.DomainDiagnosticCount != 1 || !reflect.DeepEqual(rec.RetryModules, []string{"state_changes"}) {
		t.Fatalf("interactive rejected receipt = %#v", rec)
	}
	acc := agenttool.ExecutionRecord{ToolName: agentinteractive.TurnSubmissionToolName, Status: "success"}
	applyInteractiveTurnReceiptToExecutionRecord(&acc, agentschema.ToolResult{Details: []byte(`{"ready":true,"module_status":{"choices":"accepted"}}`)})
	if acc.DomainStatus != "accepted" {
		t.Fatalf("interactive accepted receipt = %#v", acc)
	}

	wsDesc := producttools.WorkspaceWriteDescriptor(sdktool.ToolSourceWrite, config.AgentToolWorkspaceWrite, sdktool.ToolRecoveryReconcilable)
	wsRec := agenttool.ExecutionRecord{ToolName: "write", ExecutionID: "w1", Status: "success", Descriptor: wsDesc}
	applyToolMutationReceiptToExecutionRecord(&wsRec, agentschema.ToolResult{Details: []byte(`{"schema":"workspace_change.tool_result.v1","status":"applied","workspace":"/ws","change_group_id":"g1","review_thread_id":"r1","change_set_id":"c1","path":"chapters/ch01.md","base_revision":"b","revision":"a","review_status":"pending","apply_state":"applied"}`)})
	if m, ok := agenttool.MutationFromExecutionRecord(wsRec); !ok || m.Target != "chapters/ch01.md" || m.ChangeSetID != "c1" || m.Revision != "a" {
		t.Fatalf("workspace mutation = %#v ok=%t", m, ok)
	}
	loreRec := agenttool.ExecutionRecord{ToolName: "write_lore_items", ExecutionID: "l1", Status: "success", Descriptor: producttools.WorkspaceWriteDescriptor(agenttool.ToolSourceLore, config.AgentToolLoreWrite, sdktool.ToolRecoveryReconcilable)}
	applyToolMutationReceiptToExecutionRecord(&loreRec, agentschema.ToolResult{Details: []byte(`{"schema":"lore.write.v1","item_ids":["hero","hero","world"],"deleted_ids":["old"]}`)})
	if m, ok := agenttool.MutationFromExecutionRecord(loreRec); !ok || !reflect.DeepEqual(m.LoreItemIDs, []string{"hero", "world"}) || !reflect.DeepEqual(m.DeletedLoreItemIDs, []string{"old"}) {
		t.Fatalf("lore mutation = %#v ok=%t", m, ok)
	}

	obs, errRec := agentrun.NewObserver(nil, ""), wsRec
	errRec.Status = "error"
	obs.RecordToolExecution(errRec)
	obs.RecordToolExecution(errRec)
	obs.RecordToolExecution(agenttool.ExecutionRecord{ToolName: "write", ExecutionID: "missing", Status: "success", Descriptor: wsDesc})
	if muts, warns := obs.ResolvedMutations(); len(muts) != 1 || len(warns) != 1 || !strings.Contains(warns[0], "missing") {
		t.Fatalf("observer resolved muts=%#v warns=%#v", muts, warns)
	}

	ws := t.TempDir()
	bs := book.NewService(ws)
	_ = bs.WriteBinaryFile("assets/writing/ch01--asset_illustration.png", []byte("img"))
	_ = bs.WriteFile("interactive/stories/s1/director.md", "# Plan")
	for _, tc := range []struct {
		mut    agenttool.Mutation
		status string
	}{
		{agenttool.Mutation{ToolName: producttools.GenerateImageToolName, Target: "assets/writing/ch01--asset_illustration.png", Source: agenttool.ToolSourceImage, MutationScope: agenttool.ToolMutationWorkspace, PostCheck: agenttool.ToolPostCheckWorkspaceChange}, "ok"},
		{agenttool.Mutation{ToolName: "write", Target: filepath.Join(ws, "interactive/stories/s1/director.md"), Source: agenttool.ToolSourceWrite, MutationScope: agenttool.ToolMutationWorkspace, PostCheck: agenttool.ToolPostCheckWorkspaceChange}, "ok"},
		{agenttool.Mutation{ToolName: "write", Target: filepath.Join(ws+"-outside", "x.md"), Source: agenttool.ToolSourceWrite, MutationScope: agenttool.ToolMutationWorkspace, PostCheck: agenttool.ToolPostCheckWorkspaceChange}, "warning"},
		{agenttool.Mutation{ToolName: "edit", Target: "obsolete.md", Revision: "missing", Source: agenttool.ToolSourceWrite, MutationScope: agenttool.ToolMutationWorkspace, PostCheck: agenttool.ToolPostCheckWorkspaceChange}, "ok"},
	} {
		if v := agenttool.VerifyPostRunMutations(bs, []agenttool.Mutation{tc.mut}); v.Status != tc.status {
			t.Fatalf("verify %s = %#v, want %s", tc.mut.Target, v, tc.status)
		}
	}
	if v := ApplyMutationWarnings(agentrun.Options{WriteMode: agentrun.WriteModeReadOnly}, agenttool.Verification{Status: "ok", Mutations: 1}, nil); v.Status != "warning" || len(v.Warnings) != 1 {
		t.Fatalf("read-only warning = %#v", v)
	}
}

func TestToolExecutionGateConcurrencySerializationAndCancellation(t *testing.T) {
	mw := &OrchestratorMiddleware{cfg: OrchestratorConfig{ToolSettings: config.ResolvedAgentToolSettings{config.AgentToolFilesystemRead: true}, EnforceToolSettings: true}, executionGate: &toolExecutionGate{}}
	entered, release, errs := make(chan string, 2), make(chan struct{}), make(chan error, 2)
	blockFn := func(ctx context.Context, args string, _ ...sdktool.ToolOption) (string, error) {
		entered <- args
		select {
		case <-release:
			return "ok", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	go func() { _, e := wrapText(t, mw, testToolContext("read", ""), blockFn)(context.Background(), `{"path":"a"}`); errs <- e }()
	go func() { _, e := wrapText(t, mw, testToolContext("grep", ""), blockFn)(context.Background(), `{"pattern":"x"}`); errs <- e }()
	for range 2 {
		select {
		case <-entered:
		case <-time.After(250 * time.Millisecond):
			t.Fatal("parallel reads deadlocked")
		}
	}
	close(release)
	for range 2 {
		noErr(t, <-errs)
	}

	ws := t.TempDir()
	gA := sharedToolExecutionGate(ws)
	if gA != sharedToolExecutionGate(ws) {
		t.Fatal("same workspace got distinct gates")
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(t.TempDir(), "ws-link")
		if err := os.Symlink(ws, link); err == nil && sharedToolExecutionGate(link) != gA {
			t.Fatal("symlink workspace got distinct gate")
		}
	}

	wMW := &OrchestratorMiddleware{cfg: OrchestratorConfig{ToolSettings: config.ResolvedAgentToolSettings{config.AgentToolWorkspaceWrite: true, config.AgentToolShell: true}, EnforceToolSettings: true}, executionGate: &toolExecutionGate{}}
	wEntered, relBash, relEdit := make(chan string, 2), make(chan struct{}), make(chan struct{})
	bashEP := wrapText(t, wMW, testToolContext("bash", ""), func(context.Context, string, ...sdktool.ToolOption) (string, error) { wEntered <- "bash"; <-relBash; return "done", nil })
	editEP := wrapText(t, wMW, testToolContext("edit", ""), func(context.Context, string, ...sdktool.ToolOption) (string, error) { wEntered <- "edit"; <-relEdit; return "ok", nil })
	bashCtx, cancelBash := context.WithCancel(context.Background())
	defer cancelBash()
	bashErr, editErr := make(chan error, 1), make(chan error, 1)
	go func() { _, e := bashEP(bashCtx, `{"command":"long"}`); bashErr <- e }()
	if got := <-wEntered; got != "bash" {
		t.Fatalf("first = %q", got)
	}
	go func() { _, e := editEP(context.Background(), `{"path":"a.md"}`); editErr <- e }()
	for _, cancel := range []bool{false, true} {
		if cancel {
			cancelBash()
		}
		select {
		case v := <-wEntered:
			t.Fatalf("edit overlapped bash (canceled=%t): %s", cancel, v)
		case <-time.After(25 * time.Millisecond):
		}
	}
	close(relBash)
	noErr(t, <-bashErr)
	if got := <-wEntered; got != "edit" {
		t.Fatalf("second = %q", got)
	}
	close(relEdit)
	noErr(t, <-editErr)

	for _, mode := range []toolExecutionMode{toolExecutionParallelRead, toolExecutionExclusive} {
		g := &toolExecutionGate{}
		rel, _ := g.acquire(context.Background(), toolExecutionExclusive)
		ctx, cancel := context.WithCancel(context.Background())
		doneCh := make(chan error, 1)
		go func() {
			r, err := g.acquire(ctx, mode)
			if err == nil {
				r()
			}
			doneCh <- err
		}()
		time.Sleep(15 * time.Millisecond)
		cancel()
		if err := <-doneCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter err = %v", err)
		}
		rel()
	}
}

func TestMiddlewareErrorLosslessProjectionAndUTF8(t *testing.T) {
	obs := agentrun.NewObserver(nil, "")
	ctx := agentrun.ContextWithObserver(context.Background(), obs)
	mw := &OrchestratorMiddleware{cfg: OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, ToolResultMaxBytes: 64}}

	const tail = "END_OF_UNBOUNDED_ERROR"
	ep, _ := mw.WrapToolCall(context.Background(), func(context.Context, string, ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		return agentschema.ToolResult{}, errors.New(strings.Repeat("巨大错误", 5000) + tail)
	}, testToolContext("read", "e1"))
	if res, err := ep(ctx, `{"path":"large.txt"}`); err != nil || !strings.Contains(res.ModelContent, tail) || len(res.DisplayContent) > maxToolErrorDiagnosticBytes || !utf8.ValidString(res.DisplayContent) {
		t.Fatalf("huge error projection invalid: lenModel=%d lenDisp=%d err=%v", len(res.ModelContent), len(res.DisplayContent), err)
	}
	if rec := obs.ToolExecutions()[0]; !rec.Truncated || len(rec.Result) > 64 || len(rec.Error) > maxToolErrorDiagnosticBytes {
		t.Fatalf("audit record not bounded: %#v", rec)
	}

	epUTF8, _ := mw.WrapToolCall(context.Background(), func(context.Context, string, ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		return agentschema.ToolResult{}, errors.New("broken\xffdiag")
	}, testToolContext("read", "e2"))
	if res, _ := epUTF8(ctx, `{"path":"b.txt"}`); !utf8.ValidString(res.ModelContent) || !utf8.ValidString(res.DisplayContent) {
		t.Fatalf("invalid UTF-8 not normalized: %#v", res)
	}

	epErrRec, _ := mw.WrapToolCall(context.Background(), func(context.Context, string, ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		r := sdktool.ToolErrorResult("fail", "fail")
		r.Details = []byte(`{"schema":"workspace_change.tool_result.v1","status":"applied","workspace":"/ws","change_group_id":"g1","change_set_id":"c1","path":"chapters/committed.md"}`)
		return r, errors.New("post-commit error")
	}, testToolContext("write", "e3"))
	_, _ = epErrRec(ctx, `{"path":"chapters/committed.md"}`)
	if lastRec := obs.ToolExecutions()[len(obs.ToolExecutions())-1]; true {
		if m, ok := agenttool.MutationFromExecutionRecord(lastRec); !ok || m.Target != "chapters/committed.md" {
			t.Fatalf("committed receipt lost on error: %#v", lastRec)
		}
	}

	epBadDet, _ := mw.WrapToolCall(context.Background(), func(context.Context, string, ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		r := agentschema.TextToolResult("ok")
		r.Details = []byte(`{"broken"`)
		return r, nil
	}, testToolContext("read", "e4"))
	if badRes, _ := epBadDet(ctx, `{"path":"b.txt"}`); badRes.Status != agentschema.ToolResultSuccess || string(badRes.Details) != `{"broken"` || obs.ToolExecutions()[len(obs.ToolExecutions())-1].Status != string(agentschema.ToolResultError) {
		t.Fatalf("invalid details handling failed: res=%#v", badRes)
	}
}
