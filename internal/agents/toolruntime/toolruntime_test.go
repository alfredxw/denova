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
	"slices"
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
func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T { t.Helper(); noErr(t, err); return v }
}

type (
	textEndpoint   func(context.Context, string, ...sdktool.ToolOption) (string, error)
	stubPolicyTool struct {
		name  string
		res   agentschema.ToolResult
		calls *atomic.Int32
	}
	observerMW struct {
		*agentmiddleware.BaseMiddleware
		obs *agentrun.Observer
	}
	scriptedModel struct {
		calls  atomic.Int32
		first  []agentschema.ToolCall
		repeat bool
	}
)

func wrapText(t *testing.T, mw agentmiddleware.Middleware, tc *agentmiddleware.ToolContext, fn textEndpoint) textEndpoint {
	t.Helper()
	w := must(mw.WrapToolCall(context.Background(), func(ctx context.Context, args string, opts ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		s, err := fn(ctx, args, opts...)
		return agentschema.TextToolResult(s), err
	}, tc))(t)
	return func(ctx context.Context, args string, opts ...sdktool.ToolOption) (string, error) {
		res, err := w(ctx, args, opts...)
		return res.ModelContent, err
	}
}
func okEp(called *bool, out string) textEndpoint {
	return func(context.Context, string, ...sdktool.ToolOption) (string, error) { *called = true; return out, nil }
}
func fnCall(id, name, args string) agentschema.ToolCall {
	return agentschema.ToolCall{ID: id, Type: "function", Function: agentschema.FunctionCall{Name: name, Arguments: args}}
}
func defNames(ctx context.Context, defs []sdktool.ToolDefinition) []string {
	out := make([]string, len(defs))
	for i, d := range defs {
		info, _ := d.Tool.Info(ctx)
		out[i] = info.Name
	}
	return out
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
		d = policyDesc(sdktool.ToolExecutionWorkspaceExclusive, sdktool.ToolMutationExternal, config.AgentToolShell)
		d.Source, d.ResultRetention, d.MaxResultBytes = sdktool.ToolSourceShell, agentschema.ToolResultDeferred, toolresult.DefaultMaxBytes
	default:
		return &agentmiddleware.ToolContext{Name: name, ProviderCallID: callID}
	}
	return &agentmiddleware.ToolContext{Name: name, ProviderCallID: callID, Definition: sdktool.ToolDefinitionSnapshot{Info: &agentschema.ToolInfo{Name: name}, Descriptor: d}}
}

func (s stubPolicyTool) Info(context.Context) (*agentschema.ToolInfo, error) {
	return &agentschema.ToolInfo{Name: s.name}, nil
}
func (s stubPolicyTool) Run(context.Context, string, ...sdktool.ToolOption) (agentschema.ToolResult, error) {
	if s.calls != nil {
		s.calls.Add(1)
	}
	if s.res.ModelContent == "" && len(s.res.Details) == 0 {
		return agentschema.TextToolResult("executed"), nil
	}
	return s.res, nil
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

func (m *observerMW) WrapToolCall(_ context.Context, ep agentmiddleware.ToolCallEndpoint, _ *agentmiddleware.ToolContext) (agentmiddleware.ToolCallEndpoint, error) {
	return func(ctx context.Context, args string, opts ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		return ep(agentrun.ContextWithObserver(ctx, m.obs), args, opts...)
	}, nil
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

func runPublicLifecycle(t *testing.T, name string, model agentmodel.BaseChatModel, defs []sdktool.ToolDefinition, limit int, cfg OrchestratorConfig, mutate func(*agent.Definition), obs *agentrun.Observer) (agent.Result, error, map[string]agentschema.ToolResult) {
	t.Helper()
	if obs == nil {
		obs = agentrun.NewObserver(nil, "")
	}
	def := agent.Definition{
		Name: name, Model: model, Tools: must(sdktool.StaticTools(defs...))(t), Permission: agentpermission.FullAccess(),
		ResultProcessor: publicresult.Standard(publicresult.Policy{MaxBytes: limit}),
		Middlewares:     []agentmiddleware.Middleware{&observerMW{&agentmiddleware.BaseMiddleware{}, obs}, NewOrchestratorMiddleware(cfg)},
	}
	if mutate != nil {
		mutate(&def)
	}
	owner := must(agent.New(context.Background(), def))(t)
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	run := must(owner.Run(context.Background(), agent.Input{Text: "run", IdempotencyKey: "lifecycle-test"}))(t)
	results := map[string]agentschema.ToolResult{}
	for ev := range run.Events() {
		if fin, ok := ev.Payload.(agentevent.ToolFinished); ok && fin.Projection != nil {
			results[fin.Name] = *fin.Projection
		}
	}
	res, err := run.Wait(context.Background())
	return res, err, results
}

func TestAccessModesInteractiveAndCapabilityPolicies(t *testing.T) {
	ctx := context.Background()
	readDesc, writeDesc := testToolContext("read", "").Definition.Descriptor, testToolContext("write", "").Definition.Descriptor
	askDesc := policyDesc(sdktool.ToolExecutionInteractiveWait, sdktool.ToolMutationSession, config.AgentToolAsk)
	domDesc := policyDesc(sdktool.ToolExecutionSessionExclusive, sdktool.ToolMutationSession, "domain_commit")
	var defs []sdktool.ToolDefinition
	for _, spec := range []struct {
		name string
		desc sdktool.ToolDescriptor
	}{
		{"read", readDesc}, {"send", policyDesc(sdktool.ToolExecutionChild, sdktool.ToolMutationNone, config.AgentToolDelegation)},
		{"await", policyDesc(sdktool.ToolExecutionInteractiveWait, sdktool.ToolMutationNone, config.AgentToolDelegation)},
		{"ask", askDesc}, {"todo", policyDesc(sdktool.ToolExecutionSessionExclusive, sdktool.ToolMutationSession, config.AgentToolTodo)},
		{"submit_domain_state", domDesc}, {"write", writeDesc},
		{"apply_config", policyDesc(sdktool.ToolExecutionConfigExclusive, sdktool.ToolMutationConfig, config.AgentToolConfigApply)},
		{"browser", policyDesc(sdktool.ToolExecutionSessionExclusive, sdktool.ToolMutationExternal, config.AgentToolBrowser)},
	} {
		defs = append(defs, must(producttools.Define(stubPolicyTool{name: spec.name}, spec.desc))(t))
	}
	orig, mw, planCtx := &agentmiddleware.RunContext{Instruction: "keep", Tools: defs}, NewOrchestratorMiddleware(OrchestratorConfig{}), ContextWithToolAccessMode(ctx, ToolAccessModePlanReadOnly)
	_, filtered, err := mw.BeforeAgent(planCtx, orig)
	noErr(t, err)
	if names := defNames(ctx, filtered.Tools); filtered == orig || len(orig.Tools) != len(defs) || strings.Join(names, ",") != "read,send,await,ask,todo" {
		t.Fatalf("filtered=%v", names)
	}
	for _, tc := range []struct {
		name    string
		desc    sdktool.ToolDescriptor
		allowed bool
	}{{"read", readDesc, true}, {"ask", askDesc, true}, {"submit_domain_state", domDesc, false}, {"write", writeDesc, false}} {
		called := false
		ep := wrapText(t, mw, &agentmiddleware.ToolContext{Name: tc.name, Definition: sdktool.ToolDefinitionSnapshot{Info: &agentschema.ToolInfo{Name: tc.name}, Descriptor: tc.desc}}, okEp(&called, "executed"))
		if res, err := ep(planCtx, `{}`); err != nil || tc.allowed != called || (!tc.allowed && !strings.Contains(res, "Plan Mode is read-only")) {
			t.Fatalf("%s allowed=%t called=%t res=%q err=%v", tc.name, tc.allowed, called, res, err)
		}
	}
	for _, tc := range []struct {
		mw    agentmiddleware.Middleware
		tools []string
	}{
		{NewInteractiveStoryMiddleware(), strings.Fields("write edit bash pwsh")},
		{&OrchestratorMiddleware{cfg: OrchestratorConfig{AgentKind: agentrun.AgentKindInteractiveStory}}, []string{"write"}},
		{&OrchestratorMiddleware{cfg: OrchestratorConfig{AgentKind: "researcher", PolicyKind: agentrun.AgentKindInteractiveStory}}, []string{"write"}},
	} {
		for _, name := range tc.tools {
			called := false
			if res, err := wrapText(t, tc.mw, testToolContext(name, "c1"), okEp(&called, "ok"))(ctx, `{"path":"ch.md"}`); err != nil || called || !strings.Contains(res, "may mutate the workspace or host") {
				t.Fatalf("interactive block %s: %q %v", name, res, err)
			}
		}
	}
	iDefs := must(NewCatalog(nil).InteractiveStory(ProjectInteractiveContext(agentinteractive.InteractiveStoryToolContext{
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
	}))(config.ResolvedAgentToolSettings{}))(t)
	iMW, gotNames := &OrchestratorMiddleware{cfg: OrchestratorConfig{PolicyKind: config.AgentKindInteractiveStory, EnforceToolSettings: true}}, defNames(ctx, iDefs)
	for _, name := range strings.Fields("prepare_interactive_turn submit_interactive_turn initialize_story_state_schema select_story_protagonist") {
		idx := slices.Index(gotNames, name)
		if idx < 0 {
			t.Fatalf("missing interactive tool %s", name)
		}
		info, _ := iDefs[idx].Tool.Info(ctx)
		if iMW.buildToolDecision(ctx, &agentmiddleware.ToolContext{Name: name, Definition: sdktool.ToolDefinitionSnapshot{Info: info, Descriptor: iDefs[idx].Descriptor}}, `{}`).Action != "allowed" {
			t.Fatalf("%s blocked", name)
		}
	}
	capMW := &OrchestratorMiddleware{cfg: OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, EnforceToolSettings: true, ToolSettings: config.ResolvedAgentToolSettings{config.AgentToolFilesystemRead: true}}}
	for _, tc := range []struct{ tool, action, want string }{
		{"write", "blocked", "workspace_write"}, {"dynamic_unknown", "blocked", "ToolDescriptor"}, {"search_story_history", "allowed", ""},
	} {
		if d := capMW.buildToolDecision(ctx, testToolContext(tc.tool, "c1"), `{}`); d.Action != tc.action || !strings.Contains(d.Reason, tc.want) {
			t.Fatalf("%s decision: %+v", tc.tool, d)
		}
	}
	wsNames := defNames(ctx, must(NewCatalog(&config.Config{Workspace: t.TempDir()}).Workspace(config.ResolvedAgentToolSettings{config.AgentToolFilesystemRead: true}))(t))
	slices.Sort(wsNames)
	if !slices.Equal(wsNames, []string{"glob", "grep", "read"}) {
		t.Fatalf("workspace catalog mismatch: %v", wsNames)
	}
}

func TestArgumentSafetyReceiptsVerificationErrorsAndGate(t *testing.T) {
	ctx := context.Background()
	mw, called := &OrchestratorMiddleware{cfg: OrchestratorConfig{AgentKind: agentrun.AgentKindIDE}}, false
	w := wrapText(t, mw, testToolContext("write", "c1"), okEp(&called, "ok"))
	if res, err := w(ctx, `{"path":"chapters/ch01.md","content":"a\\nb\n\t\""}`); err != nil || !called || res != "ok" {
		t.Fatalf("escaped JSON rejected: %q %v", res, err)
	}
	called = false
	if res, err := w(ctx, "{\"path\":\"chapters/ch01.md\",\"content\":\"unterminated\\"); err != nil || called || !strings.Contains(res, "not a complete JSON object") {
		t.Fatalf("malformed JSON not blocked: %q %v", res, err)
	}
	if got := toolresult.TargetFromArguments(`{"path":"chapters/ch01.md","content":"unterminated`); got != "chapters/ch01.md" {
		t.Fatalf("partial path=%q", got)
	}
	for _, tc := range []struct {
		finish, reason string
		retryable      bool
	}{
		{"length", "model_output_token_limit", true}, {"max_tokens", "model_output_token_limit", true},
		{"model_context_window_exceeded", "model_context_window_exceeded", true}, {"incomplete", "model_output_incomplete", true},
		{"content_filter", "model_output_interrupted_by_content_filter", false},
	} {
		ws := t.TempDir()
		ledger := must(agentrun.NewLedger(ws, agentrun.LedgerPolicy{Enabled: tc.finish == "content_filter"}))(t)
		obs := agentrun.NewObserver(ledger, "root-span")
		obs.RecordLLMOutcome(agentrun.LLMOutcome{FinishReason: tc.finish, RequestedTools: []string{"write"}})
		called, args := false, `{"path":"chapters/ch01.md","content":"valid"}`
		if tc.finish == "content_filter" {
			args = `{"path":"chapters/ch01.md","content":"truncated`
		}
		res, err := w(agentrun.ContextWithObserver(ctx, obs), args)
		ledger.Close()
		if err != nil || called || !strings.Contains(res, "reason: "+tc.reason) || !strings.Contains(res, fmt.Sprintf("retryable: %t", tc.retryable)) {
			t.Fatalf("%s unexpected: called=%t err=%v res=%s", tc.finish, called, err, res)
		}
		if tc.finish == "content_filter" {
			tr := must(agentrun.ReadRunTrace(agentrun.TraceLocation{Workspace: ws}, ledger.ID()))(t)
			dec, attrs := map[string]any(nil), map[string]any(nil)
			for _, r := range tr.Records {
				if r.Type == "tool_decision" {
					dec, _ = r.Data["decision"].(map[string]any)
				} else if r.Type == "tool_call" {
					attrs, _ = r.Data["attrs"].(map[string]any)
				}
			}
			if dec["model_finish_reason"] != "content_filter" || attrs["args_complete"] != false {
				t.Fatal("trace missing metadata")
			}
		}
	}
	rootCtx := agentexecution.ContextWithToolCall(ctx, "call-1", "task")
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
	oCtx := agentrun.ContextWithObserver(ctx, obs)
	ep := must(errMW.WrapToolCall(ctx, func(context.Context, string, ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		return agentschema.ToolResult{}, errors.New(strings.Repeat("巨大错误", 5000) + "TAIL\xff")
	}, testToolContext("read", "e1")))(t)
	if res := must(ep(oCtx, `{"path":"large.txt"}`))(t); !strings.Contains(res.ModelContent, "TAIL") || len(res.DisplayContent) > maxToolErrorDiagnosticBytes || !utf8.ValidString(res.DisplayContent) || !utf8.ValidString(res.ModelContent) {
		t.Fatalf("error projection=%+v", res)
	}
	if rec := obs.ToolExecutions()[0]; !rec.Truncated || len(rec.Result) > 64 || len(rec.Error) > maxToolErrorDiagnosticBytes {
		t.Fatalf("audit record not bounded: %+v", rec)
	}
	epErrRec := must(errMW.WrapToolCall(ctx, func(context.Context, string, ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		r := sdktool.ToolErrorResult("fail", "fail")
		r.Details = []byte(`{"schema":"workspace_change.tool_result.v1","status":"applied","workspace":"/ws","change_group_id":"g1","change_set_id":"c1","path":"chapters/committed.md"}`)
		return r, errors.New("post-commit error")
	}, testToolContext("write", "e3")))(t)
	_, _ = epErrRec(oCtx, `{"path":"chapters/committed.md"}`)
	if m, ok := agenttool.MutationFromExecutionRecord(obs.ToolExecutions()[1]); !ok || m.Target != "chapters/committed.md" {
		t.Fatal("committed receipt lost on error")
	}

	gMW := &OrchestratorMiddleware{cfg: OrchestratorConfig{ToolSettings: config.ResolvedAgentToolSettings{config.AgentToolFilesystemRead: true, config.AgentToolWorkspaceWrite: true, config.AgentToolShell: true}, EnforceToolSettings: true}, executionGate: &toolExecutionGate{}}
	entered, release, relBash, relEdit := make(chan string, 2), make(chan struct{}), make(chan struct{}), make(chan struct{})
	launch := func(tool, args, label string, rel chan struct{}) <-chan error {
		ch := make(chan error, 1)
		go func() {
			_, err := wrapText(t, gMW, testToolContext(tool, ""), func(context.Context, string, ...sdktool.ToolOption) (string, error) {
				entered <- label
				<-rel
				return "ok", nil
			})(ctx, args)
			ch <- err
		}()
		return ch
	}
	r1, r2 := launch("read", `{}`, "r1", release), launch("grep", `{}`, "r2", release)
	for range 2 {
		select {
		case <-entered:
		case <-time.After(250 * time.Millisecond):
			t.Fatal("parallel reads deadlocked")
		}
	}
	close(release)
	noErr(t, errors.Join(<-r1, <-r2))
	if gA := sharedToolExecutionGate(ws); gA != sharedToolExecutionGate(ws) {
		t.Fatal("distinct gates")
	} else if link := filepath.Join(t.TempDir(), "ws-link"); runtime.GOOS != "windows" && os.Symlink(ws, link) == nil && sharedToolExecutionGate(link) != gA {
		t.Fatal("symlink distinct gate")
	}
	bErr := launch("bash", `{"command":"x"}`, "bash", relBash)
	<-entered
	eErr := launch("edit", `{"path":"a"}`, "edit", relEdit)
	select {
	case v := <-entered:
		t.Fatalf("edit overlapped bash: %s", v)
	case <-time.After(25 * time.Millisecond):
	}
	close(relBash)
	noErr(t, <-bErr)
	if <-entered != "edit" {
		t.Fatal("expected edit second")
	}
	close(relEdit)
	noErr(t, <-eErr)
	g := &toolExecutionGate{}
	rel, _ := g.acquireForDescriptor(ctx, sdktool.ToolExecutionWorkspaceExclusive)
	cCtx, cancel := context.WithCancel(ctx)
	doneCh := make(chan error, 1)
	go func() { _, err := g.acquireForDescriptor(cCtx, sdktool.ToolExecutionParallelRead); doneCh <- err }()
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
	must(teller.NewLibrary(cfg.NovaDir).Create(teller.Definition{ID: "large", Name: "Large", Slots: []teller.PromptSlot{{ID: "a", Target: "system", Enabled: true, Content: strings.Repeat("叙述🌌\"\\\n", 12000)}}}))(t)
	defs := must(configresource.NewTools(cfg, limit))(t)
	for _, available := range []bool{true, false} {
		model := &scriptedModel{first: []agentschema.ToolCall{fnCall("c1", "config_read", args)}}
		store, _ := toolartifact.NewStateStore(t.TempDir(), "config-read")
		outcome, runErr, results := runPublicLifecycle(t, "large-config-read", model, defs, limit,
			OrchestratorConfig{AgentKind: config.AgentKindGeneral, Workspace: cfg.Workspace, ToolResultMaxBytes: limit},
			func(d *agent.Definition) {
				if available {
					d.Artifacts, _ = sdktool.IdentifyToolArtifactStorage(store, agentschema.CapabilityIdentity{Kind: "test.cfg", Version: 1})
				}
			}, nil)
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
		path := must(store.ResolveToolArtifactPath(t.Context(), res.Artifacts[0].ReadablePath))(t)
		complete, _ := os.ReadFile(path)
		if orig, _ := defs[0].Tool.Run(t.Context(), args); string(complete) != orig.ModelContent {
			t.Fatal("artifact altered output")
		}
		wsObj, _ := publictools.OpenWorkspaceWithOptions(publictools.WorkspaceOptions{Root: cfg.Workspace, Limits: publictools.WorkspaceLimits{MaxResultBytes: 32 << 10}})
		adapter, _ := publictools.LocalFileAdapter(wsObj)
		readTool, _ := publictools.Read([]publictools.ReadAdapter{adapter}, publictools.WithMaxResultBytes(32<<10))
		var recovered strings.Builder
		for off := 0; ; {
			a, _ := json.Marshal(map[string]any{"path": path, "offset": 1, "byte_offset": off, "limit": 1})
			page := must(readTool.Tool.Run(t.Context(), string(a)))(t)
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
			off = env.Limits.NextByteOffset
		}
		if recovered.String() != string(complete) {
			t.Fatal("continuation mismatch")
		}
	}
	ws := t.TempDir()
	path, original := filepath.Join(ws, "state.md"), "## First\n\nsame\n## Second\n\nsame\nexisting"
	_ = os.WriteFile(path, []byte(original), 0o644)
	wsDefs, _ := NewCatalog(&config.Config{Workspace: ws}).Workspace(config.ResolvedAgentToolSettings{config.AgentToolWorkspaceWrite: true})
	res, err, projs := runPublicLifecycle(t, agentrun.AgentKindIDE,
		&scriptedModel{first: []agentschema.ToolCall{fnCall("e1", "edit", `{"path":"state.md","edits":[{"old_string":"existing","new_string":"updated"},{"old_string":"same","new_string":"unique"},{"old_string":"missing","new_string":"found"}]}`)}},
		wsDefs, 4096, OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, PolicyKind: agentrun.AgentKindIDE, Workspace: ws}, nil, nil)
	if b, _ := os.ReadFile(path); err != nil || res.Status != agentschema.ResultCompleted || !strings.Contains(projs["edit"].DisplayContent, "expand old_string") || string(b) != original {
		t.Fatalf("edit diagnostics: %+v %v", res, err)
	}
	var shellCalls, laterCalls atomic.Int32
	lossy := agentschema.ToolResult{ModelContent: `{"schema":"process.result.v1","output_truncated":true}`, Details: []byte(`{"schema":"process.result.v1","output_truncated":true}`), Status: agentschema.ToolResultSuccess, Metadata: agentschema.ToolResultMetadata{OriginalModelBytes: 64 * 1024, ModelTruncated: true, ArtifactPersistence: &agentschema.ToolArtifactPersistence{Attempted: true, Complete: false, FailureReason: agentschema.ToolArtifactFailureCommit}}}
	shDesc := testToolContext("bash", "").Definition.Descriptor
	shDesc.ResultRetention, shDesc.MaxResultBytes = agentschema.ToolResultProtected, 256
	if shRes, shErr, shOut := runPublicLifecycle(t, "lossy",
		&scriptedModel{repeat: true, first: []agentschema.ToolCall{fnCall("c1", "bash", `{"command":"x"}`), fnCall("c2", "later_shell", `{"command":"y"}`)}},
		[]sdktool.ToolDefinition{
			{Tool: stubPolicyTool{"bash", lossy, &shellCalls}, Descriptor: shDesc},
			{Tool: stubPolicyTool{"later_shell", agentschema.TextToolResult("nope"), &laterCalls}, Descriptor: shDesc},
		}, 256, OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, ToolResultMaxBytes: 256},
		func(d *agent.Definition) { d.Execution = agentexecution.ExecutionPolicy{MaxIterations: 3} }, nil); shErr == nil || shRes.Status != agentschema.ResultFailed || shellCalls.Load() != 1 || laterCalls.Load() != 0 || shOut["later_shell"].SyntheticReason != agentschema.ToolSyntheticPolicyBlocked {
		t.Fatalf("lossy shell failed to halt: %+v %v", shRes, shErr)
	}
	bigBody := "HEAD-SENTINEL\n" + strings.Repeat("complete output ", 100) + "\nTAIL-SENTINEL"
	bigRes := agentschema.TextToolResult(bigBody)
	bigRes.Details = []byte(`{"schema":"workspace_change.tool_result.v1","status":"applied","workspace":"/ws","change_group_id":"g","change_set_id":"change-large","path":"chapters/large.md","apply_state":"applied"}`)
	wDesc := testToolContext("write", "c").Definition.Descriptor
	wDesc.MaxResultBytes = 256
	artStore, _ := toolartifact.NewStateStore(t.TempDir(), "lossless")
	wObs := agentrun.NewObserver(nil, "")
	wRes, wErr, wOut := runPublicLifecycle(t, "lossless",
		&scriptedModel{first: []agentschema.ToolCall{fnCall("cw", "write", `{"path":"chapters/large.md"}`)}},
		[]sdktool.ToolDefinition{{Tool: stubPolicyTool{name: "write", res: bigRes}, Descriptor: wDesc}}, 256,
		OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, ToolResultMaxBytes: 256},
		func(d *agent.Definition) {
			d.Artifacts, _ = sdktool.IdentifyToolArtifactStorage(artStore, agentschema.CapabilityIdentity{Kind: "test.arts", Version: 1})
			d.Effects = agentcanonical.EffectApplierFuncs{
				CapabilityIdentity: agentschema.CapabilityIdentity{Kind: "test.eff", Version: 1},
				ApplyEffectsFn: func(_ context.Context, reqs []agentcanonical.EffectRequest) ([]agentcanonical.EffectResult, error) {
					out := make([]agentcanonical.EffectResult, len(reqs))
					for i, r := range reqs {
						out[i] = agentcanonical.EffectResult{ID: r.ID, Revision: "effect"}
					}
					return out, nil
				},
			}
		}, wObs)
	if wErr != nil || wRes.Status != agentschema.ResultCompleted || len(wOut["write"].Artifacts) != 1 ||
		!strings.Contains(wOut["write"].ModelContent, "HEAD-SENTINEL") || !strings.Contains(wOut["write"].ModelContent, "TAIL-SENTINEL") ||
		wObs.ToolExecutions()[0].ChangeSetID != "change-large" || len(wObs.ToolExecutions()[0].Result) > 256 {
		t.Fatalf("lossless pipeline: %+v %v", wRes, wErr)
	}
	if raw, _ := os.ReadFile(must(artStore.ResolveToolArtifactPath(t.Context(), wOut["write"].Artifacts[0].ReadablePath))(t)); string(raw) != bigBody {
		t.Fatal("artifact content mismatch")
	}
}
