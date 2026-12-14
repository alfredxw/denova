package execution

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/config"
	agentconversation "denova/internal/agents/conversation"
	agentdelegation "denova/internal/agents/delegation"
	agentrun "denova/internal/agents/run"
	agenttool "denova/internal/agents/tool"
	agenttoolruntime "denova/internal/agents/toolruntime"

	"github.com/alfredxw/denova/agent"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	sdktool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
)

func TestDelegatedWorkspaceMutationCompletesAndKeepsItsOwnJournal(t *testing.T) {
	agentrun.SetTraceContentCaptureEnabled(true)
	t.Cleanup(func() { agentrun.SetTraceContentCaptureEnabled(false) })
	ctx := context.Background()
	env := newProjectTestEnv(t, "Delegated writing", "delegated-writing")
	defs, err := agenttoolruntime.NewCatalog(&config.Config{Workspace: env.workspace}).Workspace(config.ResolvedAgentToolSettings{config.AgentToolWorkspaceWrite: true})
	if err != nil {
		t.Fatal(err)
	}
	toolset, err := sdktool.StaticTools(defs...)
	if err != nil {
		t.Fatal(err)
	}
	childModel := &scriptedModel{responses: []*agentschema.Message{
		agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "write-chapter", Type: "function", Function: agentschema.FunctionCall{Name: "write", Arguments: `{"path":"chapter.md","content":"Draft chapter.\n"}`}}}),
		agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "revise-chapter", Type: "function", Function: agentschema.FunctionCall{Name: "edit", Arguments: `{"path":"chapter.md","edits":[{"old_string":"Draft","new_string":"Finished"}]}`}}}),
		agentschema.AssistantMessage("Chapter saved and verified.", nil),
	}}
	child := agent.Definition{
		Key: "test.delegated-writer", Name: "writer", Model: childModel, AttachmentRoot: env.layout.StoreRoot,
		ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.child-model", Version: 1}, Tools: toolset, Permission: agentpermission.FullAccess(),
		Middlewares: []agentmiddleware.Middleware{
			agentmiddleware.IdentifyMiddleware(agenttoolruntime.NewOrchestratorMiddleware(agenttoolruntime.OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, Workspace: env.workspace}), agentschema.CapabilityIdentity{Kind: "test.child-orchestrator", Version: 1}),
			testTraceMiddleware("child-test", "test.child-model-trace"),
		},
	}
	catalog, err := agentdelegation.NewCatalog(nil, agentdelegation.Config{
		Capability: "test.delegation", MaxResultBytes: 64 << 10, Parallelism: 1,
		ValidationIdentity: agentschema.CapabilityIdentity{Kind: "test.delegation-validation", Version: 1},
		Validate:           func(context.Context, []sdktool.ToolDefinition) error { return nil },
	}, agentdelegation.Child{Name: "writer", Description: "Writes delegated chapter", Definition: child, Identity: agentschema.CapabilityIdentity{Kind: "test.writer", Version: 1}})
	if err != nil {
		t.Fatal(err)
	}
	parentModel := &scriptedModel{responses: []*agentschema.Message{
		agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "delegate-chapter", Type: "function", Function: agentschema.FunctionCall{
			Name: "send", Arguments: `{"items":[{"action":"delegate","message":"Write and revise the delegated chapter.","agent":"writer","idempotency_key":"chapter-once"}]}`,
		}}}),
		agentschema.AssistantMessage("Delegated chapter complete.", nil),
	}}
	var committed []agenttoolruntime.CommittedToolMutation
	rtOpts := []Option{
		WithSessionStore(env.journalStore),
		WithToolMutationApplier(func(_ context.Context, m agenttoolruntime.CommittedToolMutation) error { committed = append(committed, m); return nil }),
		WithChildDefinitionResolver(ChildDefinitionResolverFunc(func(_ context.Context, req ChildDefinitionRequest) (ChildDefinition, error) {
			def, err := agentdelegation.ChildDefinition(agent.Definition{Tools: catalog}, req.Child)
			return ChildDefinition{Definition: def, Workspace: env.workspace}, err
		})),
	}
	rt := newTestRuntime(t, env.dataDir, rtOpts...)
	var verified []agenttool.Mutation
	op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition:   agent.Definition{Key: "test.parent-writer", Name: "root", Model: parentModel, ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.parent-model", Version: 1}, Tools: catalog, Permission: agentpermission.FullAccess()},
		Conversation: agentconversation.NewSessionConversationForAgent(env.sess, nil, agentrun.AgentKindIDE),
		Request:      agentchatRequest("parent-command", "Delegate one chapter."),
		Options: agentrun.Options{
			AgentKind: agentrun.AgentKindIDE, ProjectID: env.record.ID, SessionID: env.sess.ID, Workspace: env.workspace, StateRoot: env.layout.StoreRoot, TaskID: "parent-task", RootAgentName: "root",
			OnMutationsVerified: func(_ context.Context, mutations []agenttool.Mutation, _ agenttool.Verification) { verified = mutations },
		},
	}})
	if err != nil || op.Wait(ctx).Status != agentrun.OutcomeCompleted {
		t.Fatalf("parent run failed: %v", err)
	}
	var completion string
	pInputs := parentModel.snapshotInputs()
	for _, m := range pInputs[len(pInputs)-1] {
		if m.TaskCompletion != nil {
			completion = m.Content
		}
	}
	content, err := os.ReadFile(filepath.Join(env.workspace, "chapter.md"))
	if err != nil || string(content) != "Finished chapter.\n" || !strings.Contains(completion, "Status: completed") || !strings.Contains(completion, "Chapter saved and verified.") || len(committed) != 2 || len(verified) != 2 {
		t.Fatalf("content=%q completion=%q committed=%d verified=%d err=%v", content, completion, len(committed), len(verified), err)
	}
	for _, m := range committed {
		if m.Binding.ProjectID != env.record.ID || m.Origin.SessionID != env.sess.ID || m.Origin.TaskID != "parent-task" || string(m.RuntimeOperation) == string(op.Receipt().OperationID) {
			t.Fatalf("bad delegated mutation scope: %#v", m)
		}
	}
	parentCtx, err := env.sess.SnapshotContext()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range parentCtx.EffectiveMessages {
		for _, c := range m.ToolCalls {
			if c.Function.Name == "write" || c.Function.Name == "edit" {
				t.Fatal("child tool protocol leaked into parent canonical journal")
			}
		}
	}
	keys, err := rt.agent.ListSessions(ctx, agentsession.Selector{All: true})
	if err != nil {
		t.Fatal(err)
	}
	var childKey agentsession.Key
	for _, k := range keys {
		if strings.HasPrefix(k.Namespace, "task.") {
			if childKey.ID != "" {
				t.Fatal("multiple child sessions created")
			}
			childKey = k
		}
	}
	if childKey.ID == "" {
		t.Fatal("delegated session missing")
	}
	childRunID := string(committed[0].RuntimeOperation)
	assertSettled := func(r *Runtime) {
		t.Helper()
		view, found, err := r.OperationProjection(ctx, agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: env.record.ID, SessionID: env.sess.ID, Workspace: env.workspace, StateRoot: env.layout.StoreRoot}, childRunID)
		if err != nil || !found || view.Outcome == nil || view.Outcome.Status != agentrun.OutcomeCompleted {
			t.Fatalf("settlement view=%#v found=%v err=%v", view, found, err)
		}
	}
	assertSettled(rt)
	waitForChildTrace(t, rt, childRunID)
	loc := agentrun.TraceLocation{Workspace: env.workspace, StateRoot: env.layout.StoreRoot}
	childTrace, err := agentrun.ReadRunTrace(loc, childRunID)
	if err != nil || childTrace.Summary.LLMCalls != 3 || childTrace.Summary.ToolCalls != 2 || childTrace.Summary.Status != "success" ||
		childTrace.Summary.SessionID != childKey.ID || childTrace.Summary.ParentRunID != string(op.Receipt().OperationID) || !childTrace.Summary.ContentCaptured {
		t.Fatalf("childTrace=%#v err=%v", childTrace, err)
	}
	counts := map[string]int{}
	for _, rec := range childTrace.Records {
		counts[rec.Type]++
	}
	if counts["llm_input"] != 3 || counts["llm_output"] != 3 || counts["tool_output"] != 2 {
		t.Fatalf("child content records=%v", counts)
	}
	parentTrace, err := agentrun.ReadRunTrace(loc, string(op.Receipt().OperationID))
	if err != nil || len(parentTrace.Children) != 1 || parentTrace.Children[0].ID != childRunID || parentTrace.Summary.LLMCalls != len(pInputs) || parentTrace.Summary.ToolCalls != 1 {
		t.Fatalf("parentTrace=%#v err=%v", parentTrace, err)
	}
	if err := rt.Close(ctx); err != nil {
		t.Fatal(err)
	}
	reopened := newTestRuntime(t, env.dataDir, rtOpts...)
	assertSettled(reopened)
	childSession, err := reopened.agent.Session(ctx, childKey)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := childSession.Snapshot(ctx)
	if err != nil || len(snap.RecentRuns) != 1 || snap.RecentRuns[0].Status != agentschema.ResultCompleted || snap.RecentRuns[0].Output != "Chapter saved and verified." {
		t.Fatalf("reopened child=%#v err=%v", snap, err)
	}
	accepted, _, err := childSession.RunInput(ctx, childRunID)
	if err != nil {
		t.Fatal(err)
	}
	inspection, err := childSession.Inspect(ctx, agent.Input{Text: "Inspect saved chapter.", HostData: accepted.HostData})
	if err != nil {
		t.Fatal(err)
	}
	toolResults := 0
	for _, m := range inspection.ModelRequest.Messages {
		if m.Role == agentschema.ToolRole {
			toolResults++
		}
	}
	if toolResults != 2 {
		t.Fatalf("toolResults=%d want 2", toolResults)
	}
	executor, err := publictools.NewLocalTasks(publictools.LocalTaskOptions{Parallelism: 1}, publictools.LocalTaskAgent{Name: "writer", Opener: reopened.agent, Identity: catalog.Children()[0].Identity, Attributes: childKey.Attributes})
	if err != nil {
		t.Fatal(err)
	}
	if replayed, err := executor.Start(ctx, publictools.TaskRequest{Agent: "writer", IdempotencyKey: "chapter-once", Prompt: "Write and revise the delegated chapter."}); err != nil || replayed.Ref.Run != snap.RecentRuns[0].ID || len(committed) != 2 {
		t.Fatalf("replayed=%#v err=%v", replayed, err)
	}
	childModel.responses = []*agentschema.Message{
		agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "cold-revision", Type: "function", Function: agentschema.FunctionCall{Name: "edit", Arguments: `{"path":"chapter.md","edits":[{"old_string":"Finished","new_string":"Final"}]}`}}}),
		agentschema.AssistantMessage("Cold revision saved.", nil),
	}
	if childSession, err = reopened.agent.Session(ctx, childKey); err != nil {
		t.Fatal(err)
	}
	coldRun, err := childSession.Run(ctx, agent.Input{Text: "Revise existing chapter.", IdempotencyKey: "cold-revision", HostData: accepted.HostData})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := coldRun.Wait(ctx); err != nil || res.Status != agentschema.ResultCompleted {
		t.Fatalf("cold child=%#v err=%v", res, err)
	}
	waitForChildTrace(t, reopened, coldRun.ID())
	coldTrace, err := agentrun.ReadRunTrace(loc, coldRun.ID())
	content, err2 := os.ReadFile(filepath.Join(env.workspace, "chapter.md"))
	if err != nil || err2 != nil || coldTrace.Summary.Status != "success" || coldTrace.Summary.LLMCalls != 2 || !coldTrace.Summary.ContentCaptured ||
		len(committed) != 3 || committed[2].Binding.ProjectID != env.record.ID || committed[2].Origin.SessionID != env.sess.ID || committed[2].Mutation.Workspace != env.workspace || string(content) != "Final chapter.\n" {
		t.Fatalf("cold child check failed: trace=%#v committed=%d content=%q", coldTrace, len(committed), content)
	}
}

func TestChildTracesRemainIndependentAfterParentStops(t *testing.T) {
	for _, kind := range []string{agentrun.AgentKindIDE, agentrun.AgentKindInteractiveStory} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			agentrun.SetTraceContentCaptureEnabled(true)
			t.Cleanup(func() { agentrun.SetTraceContentCaptureEnabled(false) })
			workspace, stateRoot := t.TempDir(), t.TempDir()
			conv, _ := newTestSession(t, "parent")
			startedCh := map[string]chan struct{}{}
			releaseCh := map[string]chan struct{}{}
			var children []agentdelegation.Child
			for _, name := range []string{"writer", "reviewer"} {
				m, s, r := newGatedModel("first answer", "second answer")
				startedCh[name], releaseCh[name] = s, r
				children = append(children, agentdelegation.Child{
					Name: name, Description: name, Identity: agentschema.CapabilityIdentity{Kind: "test." + name, Version: 1},
					Definition: agent.Definition{
						Name: name, Model: m, AttachmentRoot: stateRoot, ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.model." + name, Version: 1},
						Middlewares: []agentmiddleware.Middleware{testTraceMiddleware(name, "test.trace."+name)},
					},
				})
			}
			catalog, err := agentdelegation.NewCatalog(nil, agentdelegation.Config{
				Capability: "test.trace-delegation", Parallelism: 2, MaxResultBytes: 64 << 10,
				ValidationIdentity: agentschema.CapabilityIdentity{Kind: "test.trace-validation", Version: 1},
				Validate:           func(context.Context, []sdktool.ToolDefinition) error { return nil },
			}, children...)
			if err != nil {
				t.Fatal(err)
			}
			rt := newTestRuntime(t, "", WithChildDefinitionResolver(ChildDefinitionResolverFunc(func(_ context.Context, req ChildDefinitionRequest) (ChildDefinition, error) {
				def, err := agentdelegation.ChildDefinition(agent.Definition{Tools: catalog}, req.Child)
				return ChildDefinition{Definition: def, Workspace: workspace}, err
			})))
			parentModel := &scriptedModel{responses: []*agentschema.Message{
				agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "start-both", Type: "function", Function: agentschema.FunctionCall{
					Name: "send", Arguments: `{"items":[{"action":"delegate","message":"Write","agent":"writer"},{"action":"delegate","message":"Review","agent":"reviewer"}]}`,
				}}}), agentschema.AssistantMessage("Started both", nil),
			}}
			op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
				Definition:   agent.Definition{Name: "root", Model: parentModel, ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.trace-parent", Version: 1}, Tools: catalog, Permission: agentpermission.FullAccess()},
				Conversation: agentconversation.NewSessionConversationForAgent(conv, nil, kind),
				Request:      agentchatRequest("parallel-parent", "Delegate"),
				Options:      agentrun.Options{AgentKind: kind, ProjectID: "project-test", SessionID: conv.ID, StoryID: "story-test", BranchID: "main", Workspace: workspace, StateRoot: stateRoot},
			}})
			if err != nil {
				t.Fatal(err)
			}
			for _, ch := range startedCh {
				select {
				case <-ch:
				case <-time.After(2 * time.Second):
					t.Fatal("child did not start")
				}
			}
			if _, err := op.handle.run.Abort(ctx, agentevent.AbortRequest{Reason: "stop parent only"}); err != nil {
				t.Fatal(err)
			}
			if res := op.Wait(ctx); res.Status != agentrun.OutcomeAborted {
				t.Fatalf("parent=%#v", res)
			}
			handles := map[string]*runHandle{}
			rt.mu.RLock()
			for _, h := range rt.runs {
				if h != op.handle {
					handles[h.registration.options.RootAgentName] = h
				}
			}
			rt.mu.RUnlock()
			if len(handles) != 2 {
				t.Fatalf("child handles=%d", len(handles))
			}
			if _, err := handles["writer"].session.Queue(ctx, agent.Text("Continue writing")); err != nil {
				t.Fatal(err)
			}
			close(releaseCh["writer"])
			if _, err := handles["reviewer"].run.Abort(ctx, agentevent.AbortRequest{Reason: "cancel review"}); err != nil {
				t.Fatal(err)
			}
			loc := agentrun.TraceLocation{Workspace: workspace, StateRoot: stateRoot}
			for name, h := range handles {
				waitForChildTrace(t, rt, h.run.ID())
				trace, err := agentrun.ReadRunTrace(loc, h.run.ID())
				if err != nil || trace.Summary.ParentRunID != op.handle.run.ID() || trace.Summary.AgentName != name || !trace.Summary.ContentCaptured {
					t.Fatalf("child %s trace=%#v err=%v", name, trace, err)
				}
				if (name == "writer" && (trace.Summary.Status != "success" || trace.Summary.LLMCalls != 2)) || (name == "reviewer" && trace.Summary.Status != "aborted") {
					t.Fatalf("child %s summary=%#v", name, trace.Summary)
				}
				created := 0
				for _, rec := range trace.Records {
					if rec.Type == "run_created" {
						created++
					}
				}
				if created != 1 {
					t.Fatalf("child reused %d ledgers", created)
				}
			}
		})
	}
}

func waitForChildTrace(t *testing.T, rt *Runtime, runID string) {
	t.Helper()
	rt.mu.RLock()
	h := rt.runs[runID]
	rt.mu.RUnlock()
	if h == nil {
		return
	}
	select {
	case <-h.done:
	case <-time.After(2 * time.Second):
		t.Fatal("child trace did not settle")
	}
}
