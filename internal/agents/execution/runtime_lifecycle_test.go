package execution

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"denova/config"
	"denova/internal/agents/agentprofile"
	agentchat "denova/internal/agents/chat"
	agentconversation "denova/internal/agents/conversation"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	agenttool "denova/internal/agents/tool"
	agenttoolruntime "denova/internal/agents/toolruntime"
	"denova/internal/book/versions"

	"github.com/alfredxw/denova/agent"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	sdktool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
)

func TestAgentRuntimeVerifiesCommittedMutationsBeforeTerminalDisplay(t *testing.T) {
	ctx, workspace := context.Background(), t.TempDir()
	sess, _ := newTestSession(t, "public-runtime-mutation")
	descriptor := sdktool.ToolDescriptor{
		Source: sdktool.ToolSourceWrite, Execution: sdktool.ToolExecutionWorkspaceExclusive,
		MutationScope: sdktool.ToolMutationWorkspace, PostCheck: sdktool.ToolPostCheckWorkspaceChange,
		Recovery: sdktool.ToolRecoveryReconcilable, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultProtected, Steering: sdktool.SteeringFinishCurrent, MaxResultBytes: 64 << 10,
	}
	effect, present, err := agenttoolruntime.AgentToolMutationEffect(agenttool.ExecutionRecord{
		ToolName: "write", ExecutionID: "write-call", Status: "success", Workspace: workspace,
		Target: "chapter.md", ChangeGroupID: "group", ChangeSetID: "change",
		MutationReceiptSchema: agenttool.MutationReceiptWorkspaceChange, Descriptor: descriptor,
	})
	if err != nil || !present {
		t.Fatalf("mutation effect present=%v err=%v", present, err)
	}
	tool, err := sdktool.InferTool("write", "write test", func(context.Context, struct{}) (agentschema.ToolResult, error) {
		return agentschema.ToolResult{ModelContent: "written", DisplayContent: "written", Status: agentschema.ToolResultSuccess, Effects: []agentschema.Effect{effect}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	model := &scriptedModel{responses: []*agentschema.Message{
		agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "provider-write", Type: "function", Function: agentschema.FunctionCall{Name: "write", Arguments: `{}`}}}),
		agentschema.AssistantMessage("finished", nil),
	}}
	hostEffects := 0
	rt := newTestRuntime(t, "", WithToolMutationApplier(func(context.Context, agenttoolruntime.CommittedToolMutation) error {
		hostEffects++
		return nil
	}))
	toolset, err := sdktool.StaticToolsIdentified(agentschema.CapabilityIdentity{Kind: "tools.public-backend-mutation", Version: 1}, sdktool.ToolDefinition{Tool: tool, Descriptor: descriptor})
	if err != nil {
		t.Fatal(err)
	}
	var verified []agenttool.Mutation
	var verification agenttool.Verification
	var collector eventCollector
	op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition: agent.Definition{
			Key: "public-backend-mutation", Name: "root", Model: model,
			ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.public-backend-mutation", Version: 1},
			Permission:    agentpermission.FullAccess(), Tools: toolset,
		},
		Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE),
		Request:      agentchatRequest("mutation-command", "change it"),
		Options: agentrun.Options{
			AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: workspace,
			TaskID: "mutation-task", RootAgentName: "root",
			OnMutationsVerified: func(_ context.Context, mutations []agenttool.Mutation, value agenttool.Verification) {
				verified, verification = append([]agenttool.Mutation(nil), mutations...), value
			},
		},
	}, Emit: collector.emit})
	if err != nil {
		t.Fatal(err)
	}
	if outcome := op.Wait(ctx); outcome.Status != agentrun.OutcomeCompleted {
		t.Fatalf("outcome = %#v", outcome)
	}
	if hostEffects != 1 || len(verified) != 1 || verification.Mutations != 1 {
		t.Fatalf("host_effects=%d verified=%#v verification=%#v", hostEffects, verified, verification)
	}
	trace, err := agentrun.ReadRunTrace(agentrun.TraceLocation{Workspace: workspace}, string(op.Receipt().OperationID))
	if err != nil {
		t.Fatal(err)
	}
	if trace.Summary.ToolCalls != 1 || trace.Summary.ToolSuccesses != 1 || trace.Summary.LLMCalls != 2 || trace.Summary.Status != "success" {
		t.Fatalf("trace summary = %#v", trace.Summary)
	}
	verificationIdx, doneIdx := -1, -1
	for i, ev := range collector.snapshot() {
		if ev.Type == "verification" {
			verificationIdx = i
		} else if ev.Type == "done" {
			doneIdx = i
		}
	}
	if verificationIdx < 0 || doneIdx < 0 || verificationIdx >= doneIdx {
		t.Fatalf("verification must precede done: %#v", collector.snapshot())
	}
}

func TestAgentRuntimeCommitsMalformedArgumentsAsRecoverableContext(t *testing.T) {
	ctx := context.Background()
	sess, _ := newTestSession(t, "public-runtime-invalid-arguments")
	executions := 0
	tool, err := sdktool.InferTool("typed_retry", "typed retry", func(_ context.Context, _ struct{ Value int `json:"value"` }) (string, error) {
		executions++
		return "accepted", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	model := &scriptedModel{responses: []*agentschema.Message{
		agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "invalid-json", Type: "function", Function: agentschema.FunctionCall{Name: "typed_retry", Arguments: `[`}}}),
		agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "corrected", Type: "function", Function: agentschema.FunctionCall{Name: "typed_retry", Arguments: `{"value":7}`}}}),
		agentschema.AssistantMessage("finished", nil),
	}}
	toolset, err := sdktool.StaticToolsIdentified(agentschema.CapabilityIdentity{Kind: "tools.invalid-args", Version: 1}, sdktool.ToolDefinition{Tool: tool, Descriptor: testReadDescriptor(sdktool.ToolSourceRead)})
	if err != nil {
		t.Fatal(err)
	}
	rt := newTestRuntime(t, "")
	op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition: agent.Definition{
			Key: "public-backend-invalid-arguments", Name: "root", Model: model,
			ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.invalid-args", Version: 1},
			Permission:    agentpermission.FullAccess(), Tools: toolset,
		},
		Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE),
		Request:      agentchatRequest("invalid-arguments-command", "continue"),
		Options:      agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: t.TempDir(), TaskID: "invalid-arguments-task", RootAgentName: "root"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if outcome := op.Wait(ctx); outcome.Status != agentrun.OutcomeCompleted || executions != 1 {
		t.Fatalf("outcome=%#v executions=%d", outcome, executions)
	}
	snapshot, err := sess.SnapshotContext()
	if err != nil {
		t.Fatal(err)
	}
	for i, msg := range snapshot.EffectiveMessages {
		if msg != nil && msg.Role == agentschema.Assistant && len(msg.ToolCalls) == 1 && msg.ToolCalls[0].ID == "invalid-json" {
			if msg.ToolCalls[0].Function.Arguments != `{}` || i+1 >= len(snapshot.EffectiveMessages) {
				t.Fatalf("canonical invalid call = %#v", msg)
			}
			res := snapshot.EffectiveMessages[i+1]
			if res.ToolResult == nil || res.ToolResult.SyntheticReason != agentschema.ToolSyntheticInvalidArguments || !strings.Contains(res.Content, `"received_arguments":"["`) {
				t.Fatalf("canonical invalid result = %#v", res)
			}
			return
		}
	}
	t.Fatalf("canonical invalid argument exchange missing: %#v", snapshot.EffectiveMessages)
}

func TestAgentRuntimeWorkspaceMutationsRetainConversationDiffReviewScope(t *testing.T) {
	ctx, workspace := context.Background(), t.TempDir()
	for name, body := range map[string]string{"edited.md": "before edit\n", "deleted.md": "before delete\n"} {
		if err := os.WriteFile(filepath.Join(workspace, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sess, _ := newTestSession(t, "public-runtime-diff-review")
	defs, err := agenttoolruntime.NewCatalog(&config.Config{Workspace: workspace}).Workspace(config.ResolvedAgentToolSettings{config.AgentToolWorkspaceWrite: true})
	if err != nil {
		t.Fatal(err)
	}
	toolset, err := sdktool.StaticToolsIdentified(agentschema.CapabilityIdentity{Kind: "tools.diff-review", Version: 1}, defs...)
	if err != nil {
		t.Fatal(err)
	}
	model := &scriptedModel{responses: []*agentschema.Message{
		agentschema.AssistantMessage("", []agentschema.ToolCall{
			{ID: "provider-write", Type: "function", Function: agentschema.FunctionCall{Name: "write", Arguments: `{"path":"created.md","content":"created\n"}`}},
			{ID: "provider-edit", Type: "function", Function: agentschema.FunctionCall{Name: "edit", Arguments: `{"path":"edited.md","edits":[{"old_string":"before edit","new_string":"after edit"}]}`}},
			{ID: "provider-delete", Type: "function", Function: agentschema.FunctionCall{Name: "edit", Arguments: `{"path":"deleted.md","operation":"delete"}`}},
		}),
		agentschema.AssistantMessage("finished", nil),
	}}
	rt := newTestRuntime(t, "")
	versionSvc := versions.NewService(workspace, filepath.Join(t.TempDir(), "repository"))
	handle, err := versionSvc.BeginTurnCheckpoint(ctx, "diff-review-run", sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition: agent.Definition{
			Key: "public-backend-diff-review", Name: "root", Model: model,
			ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.diff-review", Version: 1},
			Permission:    agentpermission.FullAccess(), Tools: toolset,
		},
		Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE),
		Request:      agentchatRequest("diff-review-command", "mutate three files"),
		Options:      agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: workspace, TaskID: "diff-review-task", RootAgentName: "root"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if outcome := op.Wait(ctx); outcome.Status != agentrun.OutcomeCompleted {
		t.Fatalf("outcome = %#v", outcome)
	}
	if entry, err := versionSvc.FinishTurnCheckpoint(ctx, handle, []string{"created.md", "edited.md", "deleted.md"}); err != nil || entry == nil {
		t.Fatalf("finish turn checkpoint: entry=%#v err=%v", entry, err)
	}
	snaps, err := versionSvc.ListSnapshots(versions.SnapshotFilter{Source: versions.VersionSourceTurn, SessionID: sess.ID})
	if err != nil || len(snaps) != 1 || snaps[0].RunID != handle.RunID || len(snaps[0].Files) != 3 {
		t.Fatalf("snapshots = %#v err=%v", snaps, err)
	}
	diff, err := versionSvc.Diff(handle.RunID, versions.VersionDiffOptions{Comparison: versions.VersionDiffComparisonParent})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]versions.VersionFileDiff{}
	for _, f := range diff.Files {
		files[f.Path] = f
	}
	if files["created.md"].Status != "added" || files["created.md"].Modified != "created\n" ||
		files["edited.md"].Status != "modified" || files["edited.md"].Original != "before edit\n" || files["edited.md"].Modified != "after edit\n" ||
		files["deleted.md"].Status != "deleted" || files["deleted.md"].Original != "before delete\n" || files["deleted.md"].Modified != "" {
		t.Fatalf("unexpected diff files = %#v", files)
	}
}

func TestAgentRuntimeCommitsARealDenovaSessionAndFinalizesDisplay(t *testing.T) {
	ctx, workspace := context.Background(), t.TempDir()
	sess, _ := newTestSession(t, "public-runtime-session")
	inputCallbacks := 0
	var collector eventCollector
	rt := newTestRuntime(t, "")
	op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition: agent.Definition{
			Key: "public-backend-test", Name: "root", Instructions: "answer",
			Model: &scriptedModel{}, ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.test", Version: 1},
		},
		Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE),
		Request:      agentchatRequest("public-command", "hello"),
		Options: agentrun.Options{
			AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: workspace, TaskID: "task", RootAgentName: "root",
			InputCommitEffect: agentrun.InputCommitEffectFuncs{ApplyFunc: func(context.Context, agentrun.InputCommitEffectRequest) error { inputCallbacks++; return nil }},
		},
	}, Emit: collector.emit})
	if err != nil {
		t.Fatal(err)
	}
	if outcome := op.Wait(ctx); outcome.Status != agentrun.OutcomeCompleted || outcome.Content != "public runtime answer" {
		t.Fatalf("outcome = %#v", outcome)
	}
	rt.mu.RLock()
	resident := len(rt.runs) + len(rt.cycles) + len(rt.registrations)
	rt.mu.RUnlock()
	if resident != 0 {
		t.Fatalf("completed display state remains resident: %d", resident)
	}
	runID := string(op.Receipt().OperationID)
	trace, err := agentrun.ReadRunTrace(agentrun.TraceLocation{Workspace: workspace}, runID)
	if err != nil || !strings.HasPrefix(runID, "run-") || trace.Summary.ID != runID || trace.Summary.Status != "success" ||
		trace.Summary.LLMCalls != 1 || trace.Summary.PromptTokens != 20 || trace.Summary.CachedPromptTokens != 12 || trace.Summary.UncachedPromptTokens != 8 {
		t.Fatalf("runID=%q trace=%#v err=%v", runID, trace, err)
	}
	messages := sess.GetMessages()
	if inputCallbacks != 1 || len(messages) != 2 || messages[0].Content != "hello" || messages[1].Content != "public runtime answer" ||
		collector.count("chunk") == 0 || collector.count("token_usage") == 0 || collector.count("done") == 0 {
		t.Fatalf("callbacks=%d messages=%#v events=%#v", inputCallbacks, messages, collector.snapshot())
	}
}

func TestAgentRuntimeBindsProviderTraceToDurablePublicRun(t *testing.T) {
	ctx, workspace := context.Background(), t.TempDir()
	sess, _ := newTestSession(t, "public-runtime-provider-trace")
	model := &scriptedModel{responses: []*agentschema.Message{{
		Role: agentschema.Assistant, Content: "traced answer",
		Extra: map[string]any{"openai-request-id": "provider-request-1"},
		ResponseMeta: &agentschema.ResponseMeta{FinishReason: "stop", Usage: &agentschema.TokenUsage{
			PromptTokens: 20, PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 12}, CompletionTokens: 4, TotalTokens: 24,
		}},
	}}}
	rt := newTestRuntime(t, "")
	op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition: agent.Definition{
			Key: "provider-trace", Name: "root", Model: model,
			ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.provider-trace", Version: 1},
			Middlewares:   []agentmiddleware.Middleware{testTraceMiddleware("test-model", "middleware.provider-trace")},
		},
		Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE),
		Request:      agentchatRequest("provider-trace-command", "trace it"),
		Options:      agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: workspace, TaskID: "provider-trace-task", RootAgentName: "root"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if outcome := op.Wait(ctx); outcome.Status != agentrun.OutcomeCompleted {
		t.Fatalf("outcome = %#v", outcome)
	}
	runID := string(op.Receipt().OperationID)
	trace, err := agentrun.ReadRunTrace(agentrun.TraceLocation{Workspace: workspace}, runID)
	if err != nil || trace.Summary.ID != runID || trace.Summary.LLMCalls != 1 || trace.Summary.PromptTokens != 20 || trace.Summary.CachedPromptTokens != 12 || trace.Summary.Status != "success" {
		t.Fatalf("trace=%#v err=%v", trace, err)
	}
	llmCalls := 0
	for _, rec := range trace.Records {
		if rec.Type != "llm_call" {
			continue
		}
		llmCalls++
		if attrs, _ := rec.Data["attrs"].(map[string]any); attrs["provider_request_id"] != "provider-request-1" || attrs["model"] != "test-model" {
			t.Fatalf("attrs = %#v", attrs)
		}
	}
	if llmCalls != 1 {
		t.Fatalf("llmCalls = %d, want 1", llmCalls)
	}
}

func TestAgentRuntimeLoadsExplicitSkillsBeforeFirstModelCallAndPersistsCards(t *testing.T) {
	ctx, skillsDir, workspace := context.Background(), t.TempDir(), t.TempDir()
	writeTestSkillFixture(t, skillsDir, "alpha", "ALPHA_BODY")
	writeTestSkillFixture(t, skillsDir, "beta", "BETA_BODY")
	cfg := &config.Config{SkillsDir: skillsDir, Workspace: workspace, DenovaDir: t.TempDir()}
	sess, _ := newTestSession(t, "public-runtime-explicit-skills")
	var collector eventCollector
	var firstCallEvents []agentrun.Event
	model := &scriptedModel{onCall: func(_ context.Context, call int, _ []*agentschema.Message) (*agentschema.Message, error) {
		if call == 1 {
			firstCallEvents = collector.snapshot()
		}
		return agentschema.AssistantMessage("done", nil), nil
	}}
	rt := newTestRuntime(t, "")
	message := "先处理背景，再用 /alpha，然后 /beta，最后按 /alpha 核对。"
	op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition:   agent.Definition{Key: "explicit-skills", Name: "root", Model: model, ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.skills", Version: 1}},
		Conversation: agentconversation.NewSessionConversationForAgent(sess, cfg, agentrun.AgentKindIDE),
		Request:      agentchatRequest("explicit-skills-command", message),
		Options:      agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: workspace, TaskID: "explicit-skills-task", RootAgentName: "root"},
	}, Emit: collector.emit})
	if err != nil {
		t.Fatal(err)
	}
	if outcome := op.Wait(ctx); outcome.Status != agentrun.OutcomeCompleted {
		t.Fatalf("outcome = %#v", outcome)
	}
	finalUser := lastTestUserContent(model.snapshotInputs()[0])
	for _, want := range []string{"# Skill: alpha", "ALPHA_BODY", "# Skill: beta", "BETA_BODY", message} {
		if !strings.Contains(finalUser, want) {
			t.Fatalf("missing %q in %s", want, finalUser)
		}
	}
	if strings.Count(finalUser, "# Skill: alpha") != 1 ||
		strings.Join(skillEventNames(firstCallEvents), ",") != "tool_call:alpha,tool_result:alpha,tool_call:beta,tool_result:beta" ||
		strings.Join(persistedSkillNames(sess.History()), ",") != "alpha,beta" {
		t.Fatalf("skills mismatch: events=%v persisted=%v", skillEventNames(firstCallEvents), persistedSkillNames(sess.History()))
	}
}

func TestAgentRuntimePlanAskPersistsAndResumesSamePublicRun(t *testing.T) {
	ctx, workspace := context.Background(), t.TempDir()
	sess, _ := newTestSession(t, "public-runtime-plan-ask")
	model := &scriptedModel{responses: []*agentschema.Message{
		agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "provider-plan-ask", Type: "function", Function: agentschema.FunctionCall{
			Name: "ask", Arguments: `{"questions":[{"id":"scope","prompt":"Choose scope","options":[{"value":"minimal","label":"Minimal","description":"Only the shared flow.","recommended":true},{"value":"full","label":"Full","description":"Include adjacent controls."}]}]}`,
		}}}),
		agentschema.AssistantMessage("<proposed_plan># Plan\n\n1. Apply the shared flow.</proposed_plan>", nil),
	}}
	orchestrator := agenttoolruntime.NewOrchestratorMiddleware(agenttoolruntime.OrchestratorConfig{
		AgentKind: agentrun.AgentKindIDE, ToolSettings: config.ResolvedAgentToolSettings{config.AgentToolAsk: true}, EnforceToolSettings: true, Workspace: workspace,
	})
	rt := newTestRuntime(t, "")
	options := agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: workspace, TaskID: "plan-ask-task", RootAgentName: "root"}
	pending := make(chan map[string]any, 1)
	var collector eventCollector
	op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition: agent.Definition{
			Key: "plan-ask", Name: "root", Model: model, ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.plan-ask", Version: 1},
			Tools: publictools.Ask(), Middlewares: []agentmiddleware.Middleware{agentmiddleware.IdentifyMiddleware(orchestrator, agentschema.CapabilityIdentity{Kind: "middleware.plan-ask", Version: 1})},
		},
		Conversation: agentconversation.NewSessionConversationForAgent(sess, &config.Config{Workspace: workspace}, agentrun.AgentKindIDE),
		Request:      agentchat.ChatRequest{CommandID: "plan-ask-command", Message: "Plan the refactor", PlanMode: true},
		Options:      options,
	}, Emit: func(ev agentrun.Event) {
		collector.emit(ev)
		if ev.Type == "ask_pending" {
			if m, ok := ev.Data.(map[string]any); ok {
				pending <- m
			}
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	outcomes := waitOutcomeAsync(ctx, op)
	var interaction map[string]any
	select {
	case interaction = <-pending:
	case <-time.After(2 * time.Second):
		t.Fatal("Ask did not become durable")
	}
	id, _ := interaction["id"].(string)
	if id == "" || interaction["status"] != "pending" || interaction["allow_other"] != true {
		t.Fatalf("unexpected ask_pending: %#v", interaction)
	}
	status, err := rt.RuntimeStatusProjection(ctx, options)
	if err != nil || len(status.PendingInteractions) == 0 || status.PendingInteractions[0].ID != id {
		t.Fatalf("status=%#v err=%v", status, err)
	}
	if _, err := rt.ResolveAsk(ctx, options, id, session.AskAnswered, []agentconversation.HostAskAnswer{{QuestionID: "scope", SelectedOptionIDs: []string{"minimal"}}}, ""); err != nil {
		t.Fatal(err)
	}
	select {
	case outcome := <-outcomes:
		if outcome.Status != agentrun.OutcomeCompleted {
			t.Fatalf("outcome = %#v", outcome)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("did not resume after Ask resolution")
	}
	inputs := model.snapshotInputs()
	secondInput := ""
	for _, m := range inputs[1] {
		if m != nil {
			secondInput += m.Content
		}
	}
	if len(inputs) != 2 || !strings.Contains(lastTestUserContent(inputs[1]), "Plan the refactor") ||
		!strings.Contains(secondInput, `"question_id":"scope"`) || !strings.Contains(secondInput, `"values":["minimal"]`) ||
		collector.count("ask_pending") != 1 || collector.count("ask_resolved") != 1 || collector.count("proposed_plan") == 0 || collector.count("done") != 1 {
		t.Fatalf("plan/ask verification failed: inputs=%d events=%#v", len(inputs), collector.snapshot())
	}
}

func TestAgentRuntimeSteerFollowUpCancelQueuedAndNextTurn(t *testing.T) {
	t.Run("steer", func(t *testing.T) {
		ctx, workspace := context.Background(), t.TempDir()
		sess, _ := newTestSession(t, "public-runtime-steer")
		model, started, release := newGatedModel("obsolete answer", "steered answer")
		def := agent.Definition{
			Key: "steer", Name: "root", Model: model, ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.steer", Version: 1},
			Middlewares: []agentmiddleware.Middleware{testTraceMiddleware("steer-model", "middleware.steer")},
		}
		options := agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: workspace, TaskID: "steer-task", RootAgentName: "root"}
		var mu sync.Mutex
		var prepared []CycleRestoreRequest
		profile := testProfile{prepare: func(_ context.Context, req CycleRestoreRequest) (Cycle, error) {
			mu.Lock()
			prepared = append(prepared, req)
			mu.Unlock()
			return Cycle{Definition: def, Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: req.Request, Options: req.Options}, nil
		}, canonical: sessionCanonicalAdapter(sess)}
		rt := newTestRuntime(t, "", WithProfiles(profile))
		var collector eventCollector
		op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{Definition: def, Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: agentchatRequest("start-command", "initial request"), Options: options}, Emit: collector.emit})
		if err != nil {
			t.Fatal(err)
		}
		<-started
		receipt, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandSteer, CommandID: "steer-command", OperationID: op.Receipt().OperationID, Request: agentchatRequest("steer-command", "new direction"), Options: options, Emit: collector.emit})
		if err != nil || receipt.OperationID != op.Receipt().OperationID {
			t.Fatalf("steer receipt=%#v err=%v", receipt, err)
		}
		close(release)
		if outcome := op.Wait(ctx); outcome.Status != agentrun.OutcomeCompleted || outcome.Content != "steered answer" || model.callCount() != 2 {
			t.Fatalf("outcome=%#v calls=%d", outcome, model.callCount())
		}
		if len(prepared) != 1 || prepared[0].Kind != CommandSteer || prepared[0].Request.Message != "new direction" {
			t.Fatalf("prepared=%#v", prepared)
		}
		msgs := sess.GetMessages()
		cycles := collector.cycles()
		if len(msgs) != 3 || msgs[0].Content != "initial request" || msgs[1].Content != "new direction" || msgs[2].Content != "steered answer" ||
			len(cycles) != 2 || cycles[0]["delivery"] != "start_turn" || cycles[1]["delivery"] != "steer" {
			t.Fatalf("msgs=%#v cycles=%#v", msgs, cycles)
		}
		trace, err := agentrun.ReadRunTrace(agentrun.TraceLocation{Workspace: workspace}, string(op.Receipt().OperationID))
		if err != nil || trace.Summary.LLMCalls != 2 || trace.Summary.Status != "success" {
			t.Fatalf("trace=%#v err=%v", trace, err)
		}
		runCreated, rootSpans := 0, 0
		for _, rec := range trace.Records {
			if rec.Type == "run_created" {
				runCreated++
			} else if rec.Type == "agent_run" {
				rootSpans++
			}
		}
		if runCreated != 1 || rootSpans != 1 {
			t.Fatalf("runCreated=%d rootSpans=%d", runCreated, rootSpans)
		}
	})

	t.Run("follow_up", func(t *testing.T) {
		ctx, workspace := context.Background(), t.TempDir()
		sess, _ := newTestSession(t, "public-runtime-follow-up")
		model, started, release := newGatedModel("first answer", "second answer")
		def := agent.Definition{
			Key: "follow-up", Name: "root", Model: model, ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.follow-up", Version: 1},
			Middlewares: []agentmiddleware.Middleware{testTraceMiddleware("follow-up-model", "middleware.follow-up")},
		}
		options := agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: workspace, TaskID: "follow-up-task", RootAgentName: "root"}
		var prepared []CycleRestoreRequest
		profile := testProfile{prepare: func(_ context.Context, req CycleRestoreRequest) (Cycle, error) {
			prepared = append(prepared, req)
			return Cycle{Definition: def, Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: req.Request, Options: req.Options}, nil
		}, canonical: sessionCanonicalAdapter(sess)}
		rt := newTestRuntime(t, "", WithProfiles(profile))
		var collector eventCollector
		op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{Definition: def, Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: agentchatRequest("follow-start", "first request"), Options: options}, Emit: collector.emit})
		if err != nil {
			t.Fatal(err)
		}
		<-started
		receipt, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandFollowUp, CommandID: "follow-command", OperationID: op.Receipt().OperationID, Request: agentchatRequest("", "second request"), Options: options, Emit: collector.emit})
		if err != nil || receipt.CommandID != "follow-command" || receipt.OperationID != op.Receipt().OperationID {
			t.Fatalf("receipt=%#v err=%v", receipt, err)
		}
		close(release)
		if outcome := op.Wait(ctx); outcome.Status != agentrun.OutcomeCompleted || outcome.Content != "second answer" {
			t.Fatalf("outcome=%#v", outcome)
		}
		if len(prepared) != 1 || prepared[0].Kind != CommandFollowUp || prepared[0].Emit == nil || prepared[0].Request.CommandID != "follow-command" {
			t.Fatalf("prepared=%#v", prepared)
		}
		msgs := sess.GetMessages()
		displayIDs := map[string]bool{}
		var displayCycles []int
		for _, e := range sess.History() {
			if e.Role == "assistant" {
				if e.ID == "" || displayIDs[e.ID] {
					t.Fatalf("duplicate or empty display id %q", e.ID)
				}
				displayIDs[e.ID] = true
				displayCycles = append(displayCycles, e.AgentCycle)
			}
		}
		cycles := collector.cycles()
		trace, err := agentrun.ReadRunTrace(agentrun.TraceLocation{Workspace: workspace}, string(op.Receipt().OperationID))
		if err != nil || len(msgs) != 4 || len(displayIDs) != 2 || displayCycles[0] != 1 || displayCycles[1] != 2 ||
			len(cycles) != 2 || cycles[1]["delivery"] != "follow_up" || collector.count("done") != 1 || trace.Summary.LLMCalls != 2 {
			t.Fatalf("follow-up mismatch: msgs=%d cycles=%#v trace=%#v", len(msgs), cycles, trace)
		}
	})

	t.Run("cancel_queued", func(t *testing.T) {
		ctx := context.Background()
		sess, _ := newTestSession(t, "public-runtime-cancel-queued")
		model, started, release := newGatedModel("first answer", "second answer")
		def := agent.Definition{Key: "cancel-queued", Name: "root", Model: model, ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.cancel-queued", Version: 1}}
		options := agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: t.TempDir(), TaskID: "cancel-queued-task", RootAgentName: "root"}
		profile := testProfile{prepare: func(_ context.Context, req CycleRestoreRequest) (Cycle, error) {
			return Cycle{Definition: def, Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: req.Request, Options: req.Options}, nil
		}, canonical: sessionCanonicalAdapter(sess)}
		rt := newTestRuntime(t, "", WithProfiles(profile))
		op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{Definition: def, Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: agentchatRequest("cancel-queued-start", "first request"), Options: options}})
		if err != nil {
			t.Fatal(err)
		}
		<-started
		queued, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandFollowUp, CommandID: "cancel-queued-target", OperationID: op.Receipt().OperationID, Request: agentchatRequest("cancel-queued-target", "should not run"), Options: options})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandCancelQueued, CommandID: "cancel-queued-control", OperationID: op.Receipt().OperationID, TargetCommandID: queued.CommandID, Reason: "changed mind", Options: options}); err != nil {
			t.Fatal(err)
		}
		if retried, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandFollowUp, CommandID: "cancel-queued-target", OperationID: op.Receipt().OperationID, Request: agentchatRequest("cancel-queued-target", "should not run"), Options: options}); err != nil || retried != queued {
			t.Fatalf("retry cancelled=%+v err=%v", retried, err)
		}
		if _, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandCancelQueued, CommandID: "cancel-queued-again", OperationID: op.Receipt().OperationID, TargetCommandID: queued.CommandID, Options: options}); !errors.Is(err, agentrun.ErrQueueConflict) {
			t.Fatalf("second cancel err=%v, want ErrQueueConflict", err)
		}
		close(release)
		if outcome := op.Wait(ctx); outcome.Status != agentrun.OutcomeCompleted || outcome.Content != "first answer" || model.callCount() != 1 || len(sess.GetMessages()) != 2 {
			t.Fatalf("outcome=%#v calls=%d msgs=%d", outcome, model.callCount(), len(sess.GetMessages()))
		}
		rt.mu.RLock()
		retained := len(rt.registrations)
		rt.mu.RUnlock()
		if retained != 0 {
			t.Fatalf("retained registrations=%d", retained)
		}
	})

	t.Run("next_turn", func(t *testing.T) {
		ctx, workspace := context.Background(), t.TempDir()
		sess, _ := newTestSession(t, "public-runtime-next-turn")
		model, started, release := newGatedModel("first answer", "second answer")
		def := agent.Definition{Key: "next-turn", Name: "root", Model: model, ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.next-turn", Version: 1}}
		options := agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: workspace, TaskID: "next-turn-task", RootAgentName: "root"}
		profile := testProfile{prepare: func(_ context.Context, req CycleRestoreRequest) (Cycle, error) {
			return Cycle{Definition: def, Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: req.Request, Options: req.Options}, nil
		}, canonical: sessionCanonicalAdapter(sess)}
		rt := newTestRuntime(t, "", WithProfiles(profile))
		var collector eventCollector
		op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{Definition: def, Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: agentchatRequest("next-start", "first request"), Options: options}, Emit: collector.emit})
		if err != nil {
			t.Fatal(err)
		}
		<-started
		receipt, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandNextTurn, CommandID: "next-command", AfterOperationID: op.Receipt().OperationID, Request: agentchatRequest("next-command", "second request"), Options: options, Emit: collector.emit})
		if err != nil || receipt.OperationID == "" || receipt.OperationID == op.Receipt().OperationID {
			t.Fatalf("next-turn receipt=%#v err=%v", receipt, err)
		}
		close(release)
		cycles := collector.cycles()
		if outcome := op.Wait(ctx); outcome.Status != agentrun.OutcomeCompleted || outcome.Content != "second answer" ||
			len(sess.GetMessages()) != 4 || collector.count("done") != 1 {
			t.Fatalf("outcome=%#v msgs=%d", outcome, len(sess.GetMessages()))
		}
		cycles = collector.cycles()
		if len(cycles) != 2 || cycles[0]["delivery"] != "start_turn" || cycles[1]["delivery"] != "next_turn" || cycles[0]["operation_id"] == cycles[1]["operation_id"] {
			t.Fatalf("cycles=%#v", cycles)
		}
	})
}

func TestAgentRuntimeRestartColdRecoveryAndCancellation(t *testing.T) {
	t.Run("restart_retains_transcript", func(t *testing.T) {
		ctx, workspace, dataDir := context.Background(), t.TempDir(), t.TempDir()
		sess, _ := newTestSession(t, "public-runtime-replay")
		model := &scriptedModel{}
		cycle := Cycle{
			Definition:   agent.Definition{Key: "replay", Name: "root", Model: model, ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.replay", Version: 1}},
			Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE),
			Request:      agentchatRequest("replay-command", "hello once"),
			Options:      agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: workspace, TaskID: "replay-task", RootAgentName: "root"},
		}
		first := newTestRuntime(t, dataDir)
		op1, err := first.Start(ctx, StartRequest{Cycle: cycle})
		if err != nil || op1.Wait(ctx).Status != agentrun.OutcomeCompleted {
			t.Fatalf("first run err=%v", err)
		}
		runID := string(op1.Receipt().OperationID)
		if err := first.Close(ctx); err != nil {
			t.Fatal(err)
		}
		cycle.Request = agentchatRequest("replay-command-2", "hello again")
		var collector eventCollector
		second := newTestRuntime(t, dataDir)
		op2, err := second.Start(ctx, StartRequest{Cycle: cycle, Emit: collector.emit})
		if err != nil || op2.Wait(ctx).Status != agentrun.OutcomeCompleted {
			t.Fatalf("replay run err=%v", err)
		}
		events := collector.snapshot()
		trace, err := agentrun.ReadRunTrace(agentrun.TraceLocation{Workspace: workspace}, runID)
		if err != nil || model.callCount() != 2 || len(events) == 0 || events[len(events)-1].Type != "done" || trace.Summary.LLMCalls != 1 || trace.Summary.Status != "success" {
			t.Fatalf("calls=%d trace=%#v err=%v", model.callCount(), trace, err)
		}
	})

	t.Run("cold_recovery_requires_explicit_resume", func(t *testing.T) {
		ctx, workspace := context.Background(), t.TempDir()
		sess, _ := newTestSession(t, "public-runtime-cold-recovery")
		blocking, started := newBlockingModel()
		modelID := agentschema.CapabilityIdentity{Kind: "model.cold-recovery", Version: 1}
		def := agent.Definition{Key: "cold-recovery", Name: "root", Model: blocking, ModelIdentity: modelID}
		options := agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: workspace, TaskID: "cold-recovery-task", RootAgentName: "root"}
		liveStore := agentsession.Memory()
		first := newTestRuntime(t, "", WithSessionStore(liveStore))
		op, err := first.Start(ctx, StartRequest{Cycle: Cycle{Definition: def, Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: agentchatRequest("recovery-start", "uncertain request"), Options: options}})
		if err != nil {
			t.Fatal(err)
		}
		<-started
		runID := op.Receipt().OperationID
		recoveredStore := copyMemoryStore(t, ctx, liveStore)
		recoveredModel := &scriptedModel{responses: []*agentschema.Message{agentschema.AssistantMessage("recovered answer", nil)}}
		recoveredDef := agent.Definition{Key: def.Key, Name: "root", Model: recoveredModel, ModelIdentity: modelID}
		profile := testProfile{prepare: func(_ context.Context, req CycleRestoreRequest) (Cycle, error) {
			return Cycle{Definition: recoveredDef, Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: req.Request, Options: req.Options}, nil
		}, canonical: sessionCanonicalAdapter(sess)}
		second := newTestRuntime(t, "", WithProfiles(profile), WithSessionStore(recoveredStore))
		obs, err := second.OpenRecoveryObservation(ctx, options)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(obs.Close)
		status := obs.InitialStatus()
		actions := RuntimeRecoveryActions(status)
		if status.Phase != agentrun.PhaseSuspended || len(actions) != 2 || actions[0].Kind != RuntimeRecoveryResume || actions[1].Kind != RuntimeRecoveryAbort ||
			status.LastOperation != nil || status.ActiveOperation != runID || recoveredModel.callCount() != 0 {
			t.Fatalf("status=%#v actions=%#v", status, actions)
		}
		if _, err := obs.Resume(ctx, actions[0], "recovered-display", nil); err != nil {
			t.Fatal(err)
		}
		waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if outcome := obs.Wait(waitCtx, nil); outcome.Status != agentrun.OutcomeCompleted {
			t.Fatalf("resumed outcome=%#v", outcome)
		}
		msgs := sess.GetMessages()
		if len(msgs) != 2 || msgs[0].Content != "uncertain request" || msgs[1].Content != "recovered answer" {
			t.Fatalf("msgs=%#v", msgs)
		}
	})

	t.Run("display_cancel_aborts_durable_run", func(t *testing.T) {
		ctx := context.Background()
		sess, _ := newTestSession(t, "public-runtime-cancel")
		model, started := newBlockingModel()
		rt := newTestRuntime(t, "")
		options := agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: t.TempDir(), TaskID: "cancel-task", RootAgentName: "root"}
		op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
			Definition:   agent.Definition{Key: "cancel", Name: "root", Model: model, ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.cancel", Version: 1}},
			Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE),
			Request:      agentchatRequest("cancel-command", "wait"), Options: options,
		}})
		if err != nil {
			t.Fatal(err)
		}
		<-started
		waitCtx, cancel := context.WithCancel(ctx)
		cancel()
		if outcome := op.Wait(waitCtx); outcome.Status != agentrun.OutcomeAborted {
			t.Fatalf("outcome=%#v", outcome)
		}
		status, err := rt.RuntimeStatusProjection(ctx, options)
		if err != nil || status.Phase != agentrun.RunPhaseIdle || status.LastOperation == nil || status.LastOperation.Status != agentrun.OperationAborted {
			t.Fatalf("status=%#v err=%v", status, err)
		}
	})
}

func TestRejectedCommandsPreserveAcceptedRoutesAndReleaseTheirOwn(t *testing.T) {
	ctx := t.Context()
	sess, _ := newTestSession(t, "registration-lifetime")
	model, started, release := newGatedModel("first answer", "second answer")
	rt := newTestRuntime(t, "")
	options := agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: t.TempDir()}
	start := StartRequest{Cycle: Cycle{
		Definition:   agent.Definition{Name: "registration", Model: model},
		Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE),
		Request:      agentchatRequest("accepted", "first request"), Options: options,
	}}
	invalid := start
	invalid.Cycle.Request = agentchatRequest("invalid", "")
	if _, err := rt.Start(ctx, invalid); err == nil || len(rt.registrations) != 0 {
		t.Fatalf("empty input rejected? err=%v regs=%d", err, len(rt.registrations))
	}
	op, err := rt.Start(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	key, err := agentrun.AgentSessionKeyForOptions(options)
	if err != nil {
		t.Fatal(err)
	}
	accepted := rt.registration(key, "accepted")
	if accepted == nil {
		t.Fatal("accepted input has no route")
	}
	if _, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandFollowUp, CommandID: "accepted", OperationID: op.Receipt().OperationID, Request: agentchatRequest("accepted", "conflicting"), Options: options}); !errors.Is(err, agent.ErrIdempotencyConflict) || rt.registration(key, "accepted") != accepted {
		t.Fatalf("conflicting command err=%v", err)
	}
	type admission struct {
		message string
		receipt agentrun.CommandReceipt
		err     error
	}
	results := make(chan admission, 8)
	t.Run("concurrent input retries", func(t *testing.T) {
		for i := range cap(results) {
			t.Run(fmt.Sprint(i), func(t *testing.T) {
				t.Parallel()
				msg := fmt.Sprintf("candidate %d", i%2)
				r, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandFollowUp, CommandID: "concurrent-input", OperationID: op.Receipt().OperationID, Request: agentchatRequest("concurrent-input", msg), Options: options})
				results <- admission{msg, r, err}
			})
		}
	})
	var admitted admission
	for range cap(results) {
		res := <-results
		if res.err != nil {
			if !errors.Is(res.err, agent.ErrIdempotencyConflict) {
				t.Fatalf("concurrent admission: %v", res.err)
			}
			continue
		}
		if admitted.message != "" && (res.message != admitted.message || res.receipt != admitted.receipt) {
			t.Fatal("one command accepted conflicting inputs")
		}
		admitted = res
	}
	if route := rt.registration(key, "concurrent-input"); admitted.message == "" || route == nil || route.request.Message != admitted.message {
		t.Fatal("routing does not match durably accepted input")
	}
	if _, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandCancelQueued, CommandID: "cancel-concurrent", OperationID: op.Receipt().OperationID, TargetCommandID: admitted.receipt.CommandID, Options: options}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if outcome := op.Wait(ctx); outcome.Status != agentrun.OutcomeCompleted || outcome.Content != "first answer" {
		t.Fatalf("outcome=%+v", outcome)
	}
	if _, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandSteer, CommandID: "too-late", OperationID: op.Receipt().OperationID, Request: agentchatRequest("too-late", "late"), Options: options}); !errors.Is(err, agentschema.ErrRunSettled) {
		t.Fatalf("late steering err=%v", err)
	}
	rt.mu.RLock()
	retained := len(rt.registrations)
	rt.mu.RUnlock()
	if retained != 0 {
		t.Fatalf("retained registrations=%d", retained)
	}
}

type invalidHistoryConversation struct {
	agentchat.Conversation
	messages []*agentschema.Message
}

func (c invalidHistoryConversation) CanonicalMessages(context.Context) ([]*agentschema.Message, error) {
	return c.messages, nil
}

func TestInvalidHistoryIsolatesAdmissionToSessionOrBranch(t *testing.T) {
	for _, kind := range []string{agentrun.AgentKindIDE, agentrun.AgentKindInteractiveStory} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			rt := NewEphemeralRuntime()
			t.Cleanup(func() { _ = rt.Close(context.Background()) })
			broken, store := newTestSession(t, "broken")
			healthy, err := store.GetOrCreate("healthy")
			if err != nil {
				t.Fatal(err)
			}
			model := &scriptedModel{}
			options := agentrun.Options{AgentKind: kind, ProjectID: "history-project", Workspace: t.TempDir(), SessionID: broken.ID, RootAgentName: "root"}
			if kind == agentrun.AgentKindInteractiveStory {
				options.SessionID, options.StoryID, options.BranchID = "", "same-story", "broken-branch"
			}
			messages := make([]*agentschema.Message, 0, 397)
			for range 394 {
				messages = append(messages, agentschema.UserMessage("earlier history"))
			}
			messages = append(messages,
				agentschema.AssistantMessage("", []agentschema.ToolCall{
					{ID: "read-a", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}},
					{ID: "read-b", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}},
				}),
				agentschema.ToolMessage(agentschema.TextToolResult("result a"), "read-a"),
				agentschema.UserMessage("continue"),
			)
			original := cloneTestMessages(messages)
			cycle := Cycle{
				Definition:   agent.Definition{Name: "root", Model: model, ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.history-isolation", Version: 1}},
				Conversation: invalidHistoryConversation{Conversation: agentconversation.NewSessionConversationForAgent(broken, nil, kind), messages: messages},
				Request:      agentchatRequest("rejected-command", "continue"), Options: options,
			}
			for range 2 {
				if op, err := rt.Start(ctx, StartRequest{Cycle: cycle}); op != nil || !errors.Is(err, agentcanonical.ErrInvalidCanonicalMessages) || !strings.Contains(err.Error(), "message 396 splits an incomplete tool-result batch") {
					t.Fatalf("invalid history admission op=%v err=%v", op, err)
				}
			}
			if _, err := rt.Inspect(ctx, cycle); !errors.Is(err, agentcanonical.ErrInvalidCanonicalMessages) {
				t.Fatalf("inspect err=%v", err)
			}
			if !reflect.DeepEqual(messages, original) || model.callCount() != 0 || len(rt.runs) != 0 || len(rt.registrations) != 0 {
				t.Fatal("rejection mutated state or called model")
			}
			runHealthy := func(sess *session.Session, branch, cmd string) {
				cycle.Conversation = agentconversation.NewSessionConversationForAgent(sess, nil, kind)
				cycle.Request = agentchatRequest(cmd, "continue valid history")
				if kind == agentrun.AgentKindInteractiveStory {
					cycle.Options.BranchID = branch
				} else {
					cycle.Options.SessionID = sess.ID
				}
				op, err := rt.Start(ctx, StartRequest{Cycle: cycle})
				if err != nil {
					t.Fatalf("start %s: %v", cmd, err)
				}
				waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				if outcome := op.Wait(waitCtx); outcome.Status != agentrun.OutcomeCompleted {
					t.Fatalf("%s outcome=%+v", cmd, outcome)
				}
			}
			runHealthy(healthy, "healthy-branch", "healthy-command")
			cycle.Options = options
			runHealthy(broken, "broken-branch", "recovered-command")
		})
	}
}

func TestNativeGoalAndCustomTurnContextReachInspectionAndRun(t *testing.T) {
	for _, kind := range []string{config.AgentKindIDE, config.AgentKindGeneral} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			sess, _ := newTestSession(t, "context")
			rt := NewEphemeralRuntime()
			defer rt.Close(context.Background())
			const style, objective, request = "Use short sentences.", "Verify the ending.", "Read the final scene."
			contract, _ := config.AgentContractForRuntimeKind(kind)
			profile := config.CustomAgentConfig{ID: "editor", Name: "Editor", Contract: contract.ID,
				ContextBindings: []config.AgentContextBinding{{ID: "style", Slot: config.AgentContextSlotTurn, Purpose: "Apply style", Content: style, HardLimitBytes: 1024}}}
			cfg := &config.Config{ActiveCustomAgentID: profile.ID, CustomAgents: []config.CustomAgentConfig{profile}}
			model := &scriptedModel{responses: []*agentschema.Message{
				agentschema.AssistantMessage("The ending is verified.", nil),
				agentschema.AssistantMessage(`{"verdict":"complete","reason":"Checked.","next_instruction":""}`, nil),
			}}
			cycle := Cycle{
				Definition: agent.Definition{Key: "editor", Name: "Editor", Model: model, ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.test", Version: 1},
					Goal: agentlifecycle.NewGoalManager(), Context: agentprofile.ContextSource(cfg, kind)},
				Conversation: agentconversation.NewSessionConversationForAgent(sess, cfg, kind),
				Request:      agentchatRequest("check-ending", request),
				Options:      agentrun.Options{ProjectID: "project", SessionID: sess.ID, AgentKind: kind, Workspace: t.TempDir(), Mode: "agent_chat"},
			}
			if _, err := rt.UpdateGoal(ctx, cycle.Options, agentschema.GoalMutation{Kind: agentschema.GoalSet, Objective: objective}); err != nil {
				t.Fatal(err)
			}
			inspection, err := rt.Inspect(ctx, cycle)
			if err != nil {
				t.Fatal(err)
			}
			op, err := rt.Start(ctx, StartRequest{Cycle: cycle})
			if err != nil || op.Wait(ctx).Status != agentrun.OutcomeCompleted || model.callCount() != 2 {
				t.Fatalf("run failed err=%v calls=%d", err, model.callCount())
			}
			for _, msgs := range [][]*agentschema.Message{inspection.ModelRequest.Messages, model.snapshotInputs()[0]} {
				text := lastTestUserContent(msgs)
				if strings.Count(text, style) != 1 || strings.Count(text, objective) != 1 || strings.Count(text, request) != 1 ||
					strings.Index(text, style) > strings.Index(text, objective) || !strings.HasSuffix(text, request) {
					t.Fatalf("unexpected model-visible turn: %q", text)
				}
			}
			if goal, _, err := rt.Goal(ctx, cycle.Options); err != nil || goal.Status != agentgoal.GoalCompleted {
				t.Fatalf("settled Goal=%+v err=%v", goal, err)
			}
			if msgs := sess.GetMessages(); len(msgs) != 2 || msgs[0].Content != request {
				t.Fatalf("canonical msgs=%+v", msgs)
			}
		})
	}
}
