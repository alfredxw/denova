package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"denova/config"
	"denova/internal/agents/canonicalstore"
	agentchat "denova/internal/agents/chat"
	agentstructural "denova/internal/agents/context/structural"
	agentconversation "denova/internal/agents/conversation"
	agentdelegation "denova/internal/agents/delegation"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	"denova/internal/book"

	"github.com/alfredxw/denova/agent"
	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentcontext "github.com/alfredxw/denova/agent/context"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
)

func TestAgentRuntimeResolvesConsecutiveToolApprovals(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	sess, _ := newTestSession(t, "consecutive-permissions")
	var executions atomic.Int32
	tool, err := agenttool.InferTool("approved_tool", "Exercise approvals", func(context.Context, struct{}) (string, error) {
		executions.Add(1)
		return "complete", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	toolset, err := agenttool.StaticToolsIdentified(agentschema.CapabilityIdentity{Kind: "tools.consecutive-permissions", Version: 1}, agenttool.ToolDefinition{Tool: tool, Descriptor: testReadDescriptor(agenttool.ToolSourceShell)})
	if err != nil {
		t.Fatal(err)
	}
	model := &scriptedModel{}
	for i := range 3 {
		model.responses = append(model.responses, agentschema.AssistantMessage("", []agentschema.ToolCall{{
			ID: fmt.Sprintf("provider-call-%d", i), Type: "function", Function: agentschema.FunctionCall{Name: "approved_tool", Arguments: `{}`},
		}}))
	}
	model.responses = append(model.responses, agentschema.AssistantMessage("finished", nil))
	rt := newTestRuntime(t, "")
	options := agentrun.Options{AgentKind: agentrun.AgentKindIDE, Mode: agentrun.ModeAgentChat, ProjectID: "permission-project", SessionID: sess.ID, Workspace: t.TempDir(), TaskID: "permission-task", RootAgentName: "root"}
	pending := make(chan string, 3)
	op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition:   agent.Definition{Key: "consecutive-permissions", Name: "root", Model: model, ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.consecutive-permissions", Version: 1}, Tools: toolset},
		Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE),
		Request:      agentchatRequest("permission-command", "perform three approved actions"), Options: options,
	}, Emit: func(ev agentrun.Event) {
		if ev.Type == "ask_pending" {
			if m, ok := ev.Data.(map[string]any); ok {
				id, _ := m["id"].(string)
				pending <- id
			}
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	outcomes := waitOutcomeAsync(ctx, op)
	for i := range 3 {
		select {
		case id := <-pending:
			if executions.Load() != int32(i) {
				t.Fatalf("executions before approval %d=%d", i+1, executions.Load())
			}
			if _, err := rt.ResolveAsk(ctx, options, id, session.AskAnswered, []agentconversation.HostAskAnswer{{QuestionID: "tool-approval", SelectedOptionIDs: []string{session.ToolApprovalAllowOnceOptionID}}}, ""); err != nil {
				cancel()
				t.Fatalf("approval %d: %v", i+1, err)
			}
		case outcome := <-outcomes:
			t.Fatalf("ended before approval %d: %#v", i+1, outcome)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	select {
	case outcome := <-outcomes:
		if outcome.Status != agentrun.OutcomeCompleted || executions.Load() != 3 {
			t.Fatalf("outcome=%#v executions=%d", outcome, executions.Load())
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestWritingApprovalSurvivesContextFileChanges(t *testing.T) {
	for _, file := range []string{"chapter.md", "AGENTS.md"} {
		for _, choice := range []string{session.ToolApprovalAllowOnceOptionID, session.ToolApprovalDenyOptionID} {
			t.Run(file+"/"+choice, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				workspace := t.TempDir()
				path := filepath.Join(workspace, file)
				if err := os.WriteFile(path, []byte("Original content"), 0o600); err != nil {
					t.Fatal(err)
				}
				sess, _ := newTestSession(t, "writing-approval")
				req := agentchatRequest("approval-command", "Revise the referenced chapter")
				var contextSource agentcontext.ContextSource
				var err error
				if file == "AGENTS.md" {
					if contextSource, err = agentlifecycle.NewProjectInstructionsContextSource(nil, agentrun.AgentKindIDE, book.NewState(workspace)); err != nil {
						t.Fatal(err)
					}
				} else {
					req.References = []string{file}
				}
				var executions atomic.Int32
				tool, err := agenttool.InferTool("pwsh", "Inspect chapter quotes", func(context.Context, struct{ Command string `json:"command"` }) (string, error) {
					executions.Add(1)
					return "inspected", nil
				})
				if err != nil {
					t.Fatal(err)
				}
				toolset, err := agenttool.StaticTools(agenttool.ToolDefinition{Tool: tool, Descriptor: testReadDescriptor(agenttool.ToolSourceShell)})
				if err != nil {
					t.Fatal(err)
				}
				policy, err := agentlifecycle.NewPermissionPolicy(agentlifecycle.PermissionConfig{Mode: config.AgentApprovalWrite, AgentKind: agentrun.AgentKindIDE, ProjectID: "project", Workspace: workspace, GOOS: "windows"})
				if err != nil {
					t.Fatal(err)
				}
				model := &scriptedModel{}
				for i := range 2 {
					model.responses = append(model.responses, agentschema.AssistantMessage("", []agentschema.ToolCall{{
						ID: fmt.Sprintf("call-%d", i), Type: "function", Function: agentschema.FunctionCall{Name: "pwsh", Arguments: `{"command":"$f='chapter.md'; $t=Get-Content -Raw -Encoding UTF8 $f; ([regex]::Matches($t,[string][char]0x201C)).Count"}`},
					}}))
				}
				model.responses = append(model.responses, agentschema.AssistantMessage("finished", nil))
				rt := newTestRuntime(t, "")
				options := agentrun.Options{AgentKind: agentrun.AgentKindIDE, Mode: "ide", ProjectID: "project", SessionID: sess.ID, Workspace: workspace}
				pending := make(chan string, 2)
				op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
					Definition:   agent.Definition{Key: "writing-approval", Name: "writer", Model: model, ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.approval", Version: 1}, Tools: toolset, Context: contextSource, Permission: policy},
					Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE),
					Request:      req, BookService: book.NewService(workspace), Options: options,
				}, Emit: func(ev agentrun.Event) {
					if ev.Type == "ask_pending" {
						data := ev.Data.(map[string]any)
						if data["approval"].(map[string]any)["rule_id"] != "pwsh_dynamic_syntax" {
							t.Errorf("unexpected approval: %#v", data)
						}
						pending <- data["id"].(string)
					}
				}})
				if err != nil {
					t.Fatal(err)
				}
				outcomes := waitOutcomeAsync(ctx, op)
				for i := range 2 {
					var id string
					select {
					case id = <-pending:
					case outcome := <-outcomes:
						t.Fatalf("ended before approval %d: %#v", i, outcome)
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
					option := session.ToolApprovalAllowOnceOptionID
					if i == 1 {
						if err := os.WriteFile(path, []byte("Revised content"), 0o600); err != nil {
							t.Fatal(err)
						}
						option = choice
					}
					if executions.Load() != int32(i) {
						t.Fatalf("executions=%d want=%d", executions.Load(), i)
					}
					for range 2 {
						res, err := rt.ResolveAsk(ctx, options, id, session.AskAnswered, []agentconversation.HostAskAnswer{{QuestionID: "tool-approval", SelectedOptionIDs: []string{option}}}, "")
						if err != nil || res.Status != session.AskAnswered {
							t.Fatalf("approval %d: res=%#v err=%v", i, res, err)
						}
					}
				}
				want := int32(2)
				if choice == session.ToolApprovalDenyOptionID {
					want = 1
				}
				if outcome := <-outcomes; outcome.Status != agentrun.OutcomeCompleted || executions.Load() != want {
					t.Fatalf("outcome=%#v executions=%d want=%d", outcome, executions.Load(), want)
				}
			})
		}
	}
}

func TestWritingCanonicalPauseAnswerAndColdResume(t *testing.T) {
	for _, kind := range []string{agentrun.AgentKindIDE, agentrun.AgentKindGeneral} {
		for _, file := range []string{"", "AGENTS.md", "CREATOR.md", "chapter.md"} {
			name := file
			if name == "" {
				name = "unchanged"
			}
			t.Run(kind+"/"+name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				defer cancel()
				env := newProjectTestEnv(t, "Writing recovery", "writing-pause")
				const originalContext, updatedContext = "Original accepted context for this cycle", "Updated context for the next cycle"
				if file != "" {
					if err := os.WriteFile(filepath.Join(env.workspace, file), []byte(originalContext), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				contextSource, err := agentlifecycle.NewProjectInstructionsContextSource(nil, kind, book.NewState(env.workspace))
				if err != nil {
					t.Fatal(err)
				}
				sess := env.sess
				model := &scriptedModel{responses: []*agentschema.Message{
					agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "ask-original", Type: "function", Function: agentschema.FunctionCall{
						Name: "ask", Arguments: `{"questions":[{"id":"scope","prompt":"Choose scope","options":[{"value":"minimal","label":"Minimal","recommended":true},{"value":"full","label":"Full"}]}]}`,
					}}}),
				}}
				options := agentrun.Options{ProjectID: env.record.ID, AgentKind: kind, Workspace: env.workspace, StateRoot: env.layout.StoreRoot, SessionID: sess.ID}
				profileID := ProfileWriting
				if kind == agentrun.AgentKindGeneral {
					options.Mode, profileID = agentrun.ModeAgentChat, ProfileAgentChat
				}
				newCycle := func(req agentchat.ChatRequest) Cycle {
					return Cycle{
						Definition:   agent.Definition{Key: "writing-pause", Name: "writer", Model: model, Tools: publictools.Ask(), Context: contextSource, ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.writing-pause", Version: 1}},
						Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, kind), BookService: book.NewService(env.workspace), Request: req, Options: options,
					}
				}
				openRuntime := func() *Runtime {
					js, err := canonicalstore.New(env.dataDir, env.registry)
					if err != nil {
						t.Fatal(err)
					}
					return newTestRuntime(t, env.dataDir, WithSessionStore(js), WithProfiles(testProfile{id: profileID, prepare: func(_ context.Context, req CycleRestoreRequest) (Cycle, error) {
						return newCycle(req.Request), nil
					}, canonical: sessionCanonicalAdapter(sess)}))
				}
				rt := openRuntime()
				pending := make(chan string, 1)
				req := agentchatRequest("original-command", "Keep this original input")
				if file == "chapter.md" {
					req.References = []string{file}
				}
				op, err := rt.Start(ctx, StartRequest{Cycle: newCycle(req), Emit: func(ev agentrun.Event) {
					if ev.Type == "ask_pending" {
						pending <- ev.Data.(map[string]any)["id"].(string)
					}
				}})
				if err != nil {
					t.Fatal(err)
				}
				outcomes := waitOutcomeAsync(ctx, op)
				var askID string
				select {
				case askID = <-pending:
				case outcome := <-outcomes:
					t.Fatalf("ended before Ask: %+v", outcome)
				case <-ctx.Done():
					t.Fatal("Ask did not become durable")
				}
				runID := op.Receipt().OperationID
				if _, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandSuspend, CommandID: "pause", OperationID: runID, Options: options}); err != nil {
					t.Fatal(err)
				}
				if outcome := <-outcomes; outcome.Status != agentrun.OutcomeSuspended {
					t.Fatalf("pause=%+v", outcome)
				}
				if err := rt.Close(ctx); err != nil {
					t.Fatal(err)
				}
				if err := env.productStore.Close(); err != nil {
					t.Fatal(err)
				}
				_ = filepath.WalkDir(env.dataDir, func(path string, entry os.DirEntry, err error) error {
					if err == nil && !entry.IsDir() && strings.HasSuffix(entry.Name(), ".idx.json") {
						return os.Remove(path)
					}
					return err
				})
				productStore, err := session.NewStore(env.layout.SessionsDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = productStore.Close() })
				if sess, err = productStore.Get("writing-pause"); err != nil {
					t.Fatal(err)
				}
				if file != "" {
					if err := os.WriteFile(filepath.Join(env.workspace, file), []byte(updatedContext), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				model = &scriptedModel{responses: []*agentschema.Message{agentschema.AssistantMessage("Finished once", nil), agentschema.AssistantMessage("Next cycle finished", nil)}}
				rt = openRuntime()
				answers := []agentconversation.HostAskAnswer{{QuestionID: "scope", SelectedOptionIDs: []string{"minimal"}}}
				for range 2 {
					if res, err := rt.ResolveAsk(ctx, options, askID, session.AskAnswered, answers, ""); err != nil || res.Status != session.AskAnswered {
						t.Fatalf("answer=%+v err=%v", res, err)
					}
				}
				page, err := sess.ReadHistoryPage(ctx, -1, 100)
				if err != nil {
					t.Fatal(err)
				}
				foundAnswer := false
				for _, e := range page.Entries {
					if e.Ask != nil && e.Ask.ID == askID {
						foundAnswer = e.Ask.Status == session.AskAnswered && len(e.Ask.Answers) == 1
					}
				}
				if !foundAnswer {
					t.Fatalf("cold history missed answer: %+v", page.Entries)
				}
				obs, err := rt.OpenRecoveryObservation(ctx, options)
				if err != nil {
					t.Fatal(err)
				}
				defer obs.Close()
				status := obs.InitialStatus()
				if status.Phase != agentrun.RunPhaseSuspended || status.ActiveOperation != runID || model.callCount() != 0 {
					t.Fatalf("cold status=%+v", status)
				}
				if _, err := obs.Resume(ctx, RuntimeRecoveryActions(status)[0], "new-display", nil); err != nil {
					t.Fatal(err)
				}
				if outcome := obs.Wait(ctx, nil); outcome.Status != agentrun.OutcomeCompleted {
					t.Fatalf("resume=%+v", outcome)
				}
				msgs, err := sess.ReadCanonicalMessages(ctx)
				if err != nil {
					t.Fatal(err)
				}
				inCount, outCount := 0, 0
				for _, m := range msgs {
					if m.Role == agentschema.User && m.Content == "Keep this original input" {
						inCount++
					}
					if m.Role == agentschema.Assistant && m.Content == "Finished once" {
						outCount++
					}
				}
				if inCount != 1 || outCount != 1 || model.callCount() != 1 {
					t.Fatalf("inputs=%d outputs=%d calls=%d", inCount, outCount, model.callCount())
				}
				if file != "" {
					joinContent := func(list []*agentschema.Message) string {
						var sb strings.Builder
						for _, m := range list {
							sb.WriteString(m.Content + "\n")
						}
						return sb.String()
					}
					if resumed := joinContent(model.snapshotInputs()[0]); !strings.Contains(resumed, originalContext) || strings.Contains(resumed, updatedContext) {
						t.Fatalf("resumed input did not retain accepted context: %s", resumed)
					}
					next := agentchatRequest("next-command", "Read the latest context")
					next.References = req.References
					op, err := rt.Start(ctx, StartRequest{Cycle: newCycle(next)})
					if err != nil || op.Wait(ctx).Status != agentrun.OutcomeCompleted || model.callCount() != 2 || !strings.Contains(joinContent(model.snapshotInputs()[1]), updatedContext) {
						t.Fatalf("next cycle failed err=%v calls=%d", err, model.callCount())
					}
				}
			})
		}
	}
}

type unconfirmedEffectStore struct{ agentsession.Store }
type unconfirmedEffectLog struct{ agentsession.Log }

func (s unconfirmedEffectStore) Open(ctx context.Context, key agentsession.Key) (agentsession.Log, error) {
	log, err := s.Store.Open(ctx, key)
	return unconfirmedEffectLog{log}, err
}

func (l unconfirmedEffectLog) Append(ctx context.Context, rev agentsession.Revision, records ...agentsession.Record) (agentsession.Revision, error) {
	for _, rec := range records {
		if rec.Kind != "turn.tool" {
			continue
		}
		var fact struct{ Result *agentschema.ToolResult `json:"result"` }
		if err := json.Unmarshal(rec.Data, &fact); err != nil {
			return rev, err
		}
		if fact.Result != nil {
			return rev, agentsession.ErrCommitUnknown
		}
	}
	return l.Log.Append(ctx, rev, records...)
}

func TestChildEffectVerificationRoutesAfterRootCompletionWithoutExecution(t *testing.T) {
	for _, kind := range []string{agentrun.AgentKindIDE, agentrun.AgentKindInteractiveStory} {
		for _, action := range []string{"executed", "task_aborted"} {
			t.Run(kind+"/"+action, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				store := agentsession.Memory()
				var effects atomic.Int32
				tool, err := agenttool.InferTool("external_write", "External op", func(context.Context, struct{}) (agentschema.ToolResult, error) {
					effects.Add(1)
					return agentschema.ToolResult{Status: agentschema.ToolResultSuccess, ModelContent: "applied"}, nil
				})
				if err != nil {
					t.Fatal(err)
				}
				tools, err := agenttool.StaticTools(agenttool.ToolDefinition{Tool: tool, Descriptor: agenttool.ToolDescriptor{
					Source: agenttool.ToolSourceWrite, Execution: agenttool.ToolExecutionSessionExclusive,
					MutationScope: agenttool.ToolMutationExternal, PostCheck: agenttool.ToolPostCheckExternalReceipt,
					Recovery: agenttool.ToolRecoveryNonIdempotent, ResultProjection: agentschema.ToolResultBoundedModelContext,
					ResultRetention: agentschema.ToolResultDeferred, Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: 1 << 20,
				}})
				if err != nil {
					t.Fatal(err)
				}
				model := &scriptedModel{responses: []*agentschema.Message{
					agentschema.AssistantMessage("root finished", nil),
					agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "original-call", Type: "function", Function: agentschema.FunctionCall{Name: "external_write", Arguments: `{}`}}}),
				}}
				def := agent.Definition{Name: "test", Model: model, Tools: tools, Permission: agentpermission.FullAccess()}
				owner, err := agent.New(ctx, def, agent.WithSessionStore(unconfirmedEffectStore{store}))
				if err != nil {
					t.Fatal(err)
				}
				options := agentrun.Options{AgentKind: kind, ProjectID: "project", Workspace: t.TempDir(), SessionID: "session", StoryID: "story", BranchID: "main"}
				rt := &Runtime{agent: owner}
				root, _, err := rt.openSession(ctx, options)
				if err != nil {
					t.Fatal(err)
				}
				rootRun, err := root.Run(ctx, agent.Text("delegate work"))
				if err != nil {
					t.Fatal(err)
				}
				if res, err := rootRun.Wait(ctx); err != nil || res.Status != agentschema.ResultCompleted {
					t.Fatalf("root=%#v err=%v", res, err)
				}
				childKey := agentsession.Named("child")
				if childKey.Attributes, err = agent.ChildSessionAttributes(root.Key()); err != nil {
					t.Fatal(err)
				}
				child, err := owner.Session(ctx, childKey)
				if err != nil {
					t.Fatal(err)
				}
				childRun, err := child.Run(ctx, agent.Text("apply operation"))
				if err != nil {
					t.Fatal(err)
				}
				if res, err := childRun.Wait(ctx); !errors.Is(err, agentsession.ErrCommitUnknown) || res.Status != agentschema.ResultSuspended {
					t.Fatalf("child=%#v err=%v", res, err)
				}
				_ = owner.Close(ctx)
				coldModel := &scriptedModel{responses: []*agentschema.Message{agentschema.AssistantMessage("continued", nil)}}
				def.Model = coldModel
				if owner, err = agent.New(ctx, def, agent.WithSessionStore(store)); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = owner.Close(context.Background()) })
				rt = &Runtime{agent: owner}
				if err := rt.ReleaseIdleForEngineSwitch(ctx, options); !errors.Is(err, agentschema.ErrSessionBusy) {
					t.Fatalf("engine switch err=%v, want ErrSessionBusy", err)
				}
				status, err := rt.RuntimeStatusProjection(ctx, options)
				if err != nil || status.Phase != agentrun.RunPhaseIdle || len(status.PendingInteractions) != 1 || status.PendingInteractions[0].Verification == nil {
					t.Fatalf("status=%#v err=%v", status, err)
				}
				id := status.PendingInteractions[0].ID
				if res, err := rt.ResolveAsk(ctx, options, id, session.AskAnswered, []agentconversation.HostAskAnswer{{QuestionID: "effect", SelectedOptionIDs: []string{"unknown"}}}, ""); err != nil || res.Status != session.AskPending {
					t.Fatalf("unknown=%#v err=%v", res, err)
				}
				if res, err := rt.ResolveAsk(ctx, options, id, session.AskCancelled, nil, "user_cancelled"); err != nil || res.Status != session.AskPending {
					t.Fatalf("cancel=%#v err=%v", res, err)
				}
				answerStatus, answerReason, answers := session.AskAnswered, "", []agentconversation.HostAskAnswer{{QuestionID: "effect", SelectedOptionIDs: []string{"executed"}}}
				if action == "task_aborted" {
					answerStatus, answerReason, answers = session.AskCancelled, action, nil
				}
				for range 2 {
					if res, err := rt.ResolveAsk(ctx, options, id, answerStatus, answers, answerReason); err != nil || res.Status != answerStatus {
						t.Fatalf("answer=%#v err=%v", res, err)
					}
				}
				if status, err = rt.RuntimeStatusProjection(ctx, options); err != nil || len(status.PendingInteractions) != 0 || effects.Load() != 1 || coldModel.callCount() != 0 {
					t.Fatalf("post-resolve pending=%#v effects=%d calls=%d err=%v", status.PendingInteractions, effects.Load(), coldModel.callCount(), err)
				}
			})
		}
	}
}

type statusCountingStore struct {
	agentsession.Store
	lists, readers, writers int
}

func (s *statusCountingStore) List(ctx context.Context, sel agentsession.Selector) ([]agentsession.Key, error) {
	s.lists++
	return s.Store.List(ctx, sel)
}
func (s *statusCountingStore) Open(ctx context.Context, key agentsession.Key) (agentsession.Log, error) {
	s.writers++
	return s.Store.Open(ctx, key)
}
func (s *statusCountingStore) OpenReader(ctx context.Context, key agentsession.Key) (agentsession.Log, error) {
	s.readers++
	return s.Store.(agentsession.ReaderStore).OpenReader(ctx, key)
}

func TestStatusReadsOnlyPendingChildren(t *testing.T) {
	for _, historical := range []int{20, 300} {
		t.Run(fmt.Sprint(historical), func(t *testing.T) {
			ctx := t.Context()
			env := newProjectTestEnv(t, "Status recovery", "status-root")
			if err := env.productStore.Close(); err != nil {
				t.Fatal(err)
			}
			binding := agentrun.RuntimeBinding{AgentKind: agentrun.AgentKindIDE, ProjectID: env.record.ID, SessionID: env.sess.ID}
			key, err := binding.AgentSessionKey()
			if err != nil {
				t.Fatal(err)
			}
			attrs, err := agent.ChildSessionAttributes(key)
			if err != nil {
				t.Fatal(err)
			}
			pending := map[string]agent.ChildTask{}
			for i := range historical + 2 {
				child := agentsession.Key{Namespace: "task.status", ID: fmt.Sprintf("child-%d", i), Attributes: attrs}
				log, err := env.journalStore.Open(ctx, child)
				if err != nil {
					t.Fatal(err)
				}
				_ = log.Close()
				if i < 2 {
					canonical, _ := agentsession.CanonicalKey(child)
					pending[canonical] = agent.ChildTask{Key: child}
				}
			}
			log, err := env.journalStore.Open(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			checkpoint, _ := json.Marshal(map[string]any{"initialized": true, "pending": pending})
			if _, err := log.Append(ctx, 0, agentsession.Record{Kind: "session.child_tasks", Version: 1, Data: checkpoint}); err != nil {
				t.Fatal(err)
			}
			_ = log.Close()
			counted := &statusCountingStore{Store: env.journalStore}
			owner, err := agent.New(ctx, agent.SourceFunc(func(context.Context, agent.PrepareRequest) (agent.Definition, error) {
				t.Error("status inspection prepared execution")
				return agent.Definition{}, fmt.Errorf("unexpected execution")
			}), agent.WithSessionStore(counted))
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close(context.Background())
			rt := &Runtime{agent: owner}
			options := agentrun.Options{AgentKind: binding.AgentKind, ProjectID: binding.ProjectID, SessionID: env.sess.ID, Workspace: env.workspace}
			for range 4 {
				counted.lists, counted.readers, counted.writers = 0, 0, 0
				status, err := rt.RuntimeStatusProjection(ctx, options)
				if err != nil || status.Phase != agentrun.RunPhaseIdle || counted.lists != 0 || counted.writers != 0 || counted.readers != 3 {
					t.Fatalf("phase=%s lists=%d readers=%d writers=%d err=%v", status.Phase, counted.lists, counted.readers, counted.writers, err)
				}
			}
		})
	}
}

type structuralTestCompaction struct{ t *testing.T }

func (structuralTestCompaction) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.structural-compaction", Version: 1}
}
func (structuralTestCompaction) SummaryLimitBytes() int { return 64 << 10 }
func (structuralTestCompaction) Plan(_ context.Context, req agentcompaction.CompactionPlanRequest) (agentcompaction.CompactionPlan, error) {
	if !req.Force || len(req.Groups) == 0 {
		return agentcompaction.CompactionPlan{Action: agentcompaction.CompactionNone}, nil
	}
	return agentcompaction.CompactionPlan{Action: agentcompaction.CompactionCreate, GroupCount: len(req.Groups), Validation: agentcompaction.CompactionValidationPolicy{HardLimitBytes: 4 << 20}}, nil
}
func (m structuralTestCompaction) Compact(_ context.Context, req agentcompaction.CompactionCompactRequest) (agentcompaction.CompactionCheckpoint, error) {
	m.t.Helper()
	found := false
	for _, tool := range req.ModelSnapshot.ResolvedOptions().Tools {
		found = found || tool.Name == "send"
	}
	if !found {
		m.t.Fatal("structural preparation omitted delegated tool schemas")
	}
	return agentcompaction.CompactionCheckpoint{Summary: "Preserved writing history."}, nil
}

func TestWritingStructuralOperationsRebuildCanonicalSession(t *testing.T) {
	for _, scenario := range []string{"inspection", "restart", "existing_history"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			env := newProjectTestEnv(t, "Writing maintenance", "writing-maintenance")
			rich := strings.Repeat("Earlier chapter details. ", 200)
			for _, msg := range []*agentschema.Message{
				agentschema.UserMessage(rich), agentschema.AssistantMessage("Earlier chapter.", nil),
				agentschema.UserMessage("Recent request."), agentschema.AssistantMessage("Recent chapter.", nil),
			} {
				if err := env.sess.Append(msg); err != nil {
					t.Fatal(err)
				}
			}
			model := &scriptedModel{}
			catalog, err := agentdelegation.NewCatalog(nil, agentdelegation.Config{
				Capability: "test.maintenance-delegation", MaxResultBytes: 64 << 10, Parallelism: 1,
				ValidationIdentity: agentschema.CapabilityIdentity{Kind: "test.maintenance-tools", Version: 1},
				Validate:           func(context.Context, []agenttool.ToolDefinition) error { return nil },
			}, agentdelegation.Child{Name: "writer", Definition: agent.Definition{Model: model}, Identity: agentschema.CapabilityIdentity{Kind: "test.maintenance-writer", Version: 1}})
			if err != nil {
				t.Fatal(err)
			}
			newCycle := func() Cycle {
				return Cycle{
					Definition: agent.Definition{Key: "writing-maintenance", Name: "writer", Model: model,
						ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.writing-maintenance-model", Version: 1}, Compaction: structuralTestCompaction{t: t}, Tools: catalog},
					Conversation: agentconversation.NewSessionConversationForAgent(env.sess, &config.Config{Workspace: env.workspace}, agentrun.AgentKindIDE),
					Options:      agentrun.Options{ProjectID: env.record.ID, AgentKind: agentrun.AgentKindIDE, Workspace: env.workspace, StateRoot: env.layout.StoreRoot, SessionID: env.sess.ID, RootAgentName: "writer"},
				}
			}
			rt := newTestRuntime(t, env.dataDir, WithSessionStore(env.journalStore))
			if scenario != "existing_history" {
				c := newCycle()
				c.Request = agentchatRequest("writing-before-maintenance", "Continue the draft")
				if op, err := rt.Start(ctx, StartRequest{Cycle: c}); err != nil || op.Wait(ctx).Status != agentrun.OutcomeCompleted {
					t.Fatalf("initial turn err=%v", err)
				}
			}
			if scenario == "inspection" {
				c := newCycle()
				c.Request = agentchatRequest("writing-inspection", "Inspect context")
				if _, err := rt.Inspect(ctx, c); err != nil {
					t.Fatal(err)
				}
			} else if scenario == "restart" {
				_ = rt.Close(ctx)
				rt = newTestRuntime(t, env.dataDir, WithSessionStore(env.journalStore))
			}
			before, err := env.sess.ReadCanonicalMessages(ctx)
			if err != nil {
				t.Fatal(err)
			}
			res, err := rt.ExecuteStructuralOperation(ctx, newCycle(), agentstructural.Spec{Action: agentstructural.Compact, CommandID: "writing-compact", Ref: agentrun.ContextCompactionRef{Force: true}})
			if err != nil || !res.Compaction.Triggered {
				t.Fatalf("compaction failed: %v", err)
			}
			if after, err := env.sess.ReadCanonicalMessages(ctx); err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("manual compaction changed canonical messages")
			}
			cards := 0
			for _, e := range env.sess.History() {
				if e.Role == "context_compaction" && e.Phase == "agent" && e.Status == "success" && e.Content == res.Compaction.Summary {
					cards++
				}
			}
			if cards != 1 {
				t.Fatalf("compaction cards=%d, want 1", cards)
			}
			_ = rt.Close(ctx)
			rt = newTestRuntime(t, env.dataDir, WithSessionStore(env.journalStore))
			if res, err := rt.ExecuteStructuralOperation(ctx, newCycle(), agentstructural.Spec{Action: agentstructural.Remove, CommandID: "writing-remove-after-restart"}); err != nil || !res.Removed {
				t.Fatalf("remove failed: removed=%t err=%v", res.Removed, err)
			}
			c := newCycle()
			c.Request = agentchatRequest("writing-after-maintenance", "Continue after maintenance")
			if op, err := rt.Start(ctx, StartRequest{Cycle: c}); err != nil || op.Wait(ctx).Status != agentrun.OutcomeCompleted {
				t.Fatalf("post-maintenance run err=%v", err)
			}
			restored := false
			inputs := model.snapshotInputs()
			for _, m := range inputs[len(inputs)-1] {
				restored = restored || strings.Contains(m.Content, rich)
			}
			if !restored {
				t.Fatal("checkpoint removal did not restore complete history")
			}
		})
	}
}

func TestStructuralOperationRejectsInvalidPublicRequestBeforeOpeningSession(t *testing.T) {
	t.Parallel()
	rt := NewEphemeralRuntime()
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	for _, spec := range []agentstructural.Spec{
		{Action: agentstructural.Compact},
		{Action: agentstructural.Compact, CommandID: strings.Repeat("x", 4<<10+1)},
		{Action: agentstructural.Action("future-action"), CommandID: "unsupported-structural-action"},
	} {
		if _, err := rt.ExecuteStructuralOperation(context.Background(), Cycle{}, spec); !errors.Is(err, agentschema.ErrInvalidInput) {
			t.Fatalf("ExecuteStructuralOperation(%#v) err=%v, want ErrInvalidInput", spec, err)
		}
	}
}
