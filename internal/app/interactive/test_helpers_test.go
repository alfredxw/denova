package interactiveapp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"denova/config"
	agents "denova/internal/agents"
	agentchat "denova/internal/agents/chat"
	agentcontext "denova/internal/agents/context"
	agentexecution "denova/internal/agents/execution"
	agentinteractive "denova/internal/agents/interactive"
	"denova/internal/agents/prompts"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"
	"denova/internal/book/lore"
	"denova/internal/interactive"
	interactivestate "denova/internal/interactive/state"

	"github.com/alfredxw/denova/agent"
	agentexecutionpkg "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

const (
	gameStateArgs    = `{"state_changes":[{"op":"replace","actor_id":"story","field_id":"当前事件","value":"The gate opens"},{"op":"replace","actor_id":"story","field_id":"当前详细地点","value":"By the gate"}]}`
	gameCompleteArgs = `{"state_changes":[{"op":"replace","actor_id":"story","field_id":"当前事件","value":"The gate opens"}],"choices":["Enter","Observe","Listen","Inspect","Wait"]}`
	gameRuleArgs     = `{"action":"Open the gate","intent":"Reach the path","challenge":"The gate is stuck","cost":"Making noise","state":"Standing by the gate","difficulty":"normal","outcomes":{"critical_success":{"result":"The gate opens"},"success":{"result":"The gate opens"},"failure":{"result":"The gate opens with noise"},"critical_failure":{"result":"The gate opens with loud noise"}}}`
)

var testCycleSequence atomic.Uint64

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func ok[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func testPNGBytes(t testing.TB) []byte {
	t.Helper()
	var buf bytes.Buffer
	must(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	return buf.Bytes()
}

func assembleAndCommitInteractiveContextForTest(c *Conversation, orig, user string) ([]*agents.Message, error) {
	res, err := c.AssembleModelContext(context.Background(), orig, agentcontext.ModelContextInput{UserMessage: user, Budget: c.ModelContextBudget()})
	if err == nil {
		err = c.CommitModelInput(context.Background(), orig, res)
	}
	return res.Messages, err
}

func commitInteractiveAssistantForTest(t testing.TB, c *Conversation, content, thinking string) error {
	t.Helper()
	bindInteractiveCycleForTest(t, c)
	if err := c.AppendAssistantWithThinking(content, thinking); err != nil {
		return err
	}
	return c.CommitAgentCycleStage(context.Background(), agentrun.DomainCommitOutput, agentrun.Outcome{Status: agentrun.OutcomeCompleted})
}

func bindInteractiveCycleForTest(t testing.TB, c *Conversation) {
	t.Helper()
	if c.AgentCycleIdentitySnapshot().CommandID != "" && c.turnProtocol.phase != interactiveTurnCommitted {
		return
	}
	id := fmt.Sprintf("test-cycle:%d", testCycleSequence.Add(1))
	c.BindAgentCycleIdentity(agentrun.CycleIdentity{CommandID: agentrun.CommandID(id), OperationID: agentrun.OperationID(id), Cycle: 1})
	sc := ok(c.store.StoryContext(c.storyID, c.branchID))(t)
	ident := c.AgentCycleIdentitySnapshot()
	intent := ok(interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{
		CommandID: string(ident.CommandID), OperationID: string(ident.OperationID), Cycle: ident.Cycle,
	}, sc.Snapshot.BranchID, c.user))(t)
	ok(c.store.CommitPlayerInput(c.storyID, intent))(t)
}

func submitTestTurnResult(t *testing.T, c *Conversation, intent, goal string) {
	t.Helper()
	bindInteractiveCycleForTest(t, c)
	var updates []interactivestate.Update
	sc := ok(c.store.StoryContext(c.storyID, c.branchID))(t)
	actors, _ := sc.Snapshot.State["actors"].(map[string]any)
	_, hasStory := actors[interactive.DefaultStoryContextActorID]
	actorState := c.StoryRuntimeForMeta(sc.Meta).ActorState
	if sc.Meta.ActorStateSchema != nil {
		actorState = sc.Meta.ActorStateSchema.System
	}
	if !hasStory {
		for _, a := range actorState.InitialActors {
			if a.ID == interactive.DefaultStoryContextActorID && a.TemplateID == interactive.ActorStateStoryContextTemplateID {
				hasStory = true
				break
			}
		}
	}
	if hasStory {
		event := strings.TrimSpace(goal)
		if event == "" {
			event = strings.TrimSpace(intent)
		}
		updates = append(updates,
			interactivestate.Update{Op: "replace", Path: "/story/当前详细地点", Value: "测试场景"},
			interactivestate.Update{Op: "replace", Path: "/story/当前事件", Value: event},
		)
	}
	choices := []string{"继续当前行动", "观察周围变化", "询问在场人物", "检查自身状态", "暂时等待"}
	input := interactive.TurnSubmissionInput{StateUpdates: &updates, Choices: &choices}
	if sc.Meta.PlanningMode == interactive.StoryPlanningModeEnabled && sc.Snapshot.BranchPlan == nil {
		input.PlanUpdate = &interactive.TurnPlanUpdateInput{Mode: interactive.TurnPlanUpdateModeReplaceDocument, Markdown: "Keep the current branch coherent while responding to the player's choices."}
	}
	if receipt, err := c.SubmitTurnResult(context.Background(), input); err != nil || !receipt.Ready {
		t.Fatalf("SubmitTurnResult failed: receipt=%#v err=%v", receipt, err)
	}
}

type gameSubmissionFixture struct {
	*agentmiddleware.BaseMiddleware
	t            *testing.T
	conversation *Conversation
	intent, goal string
}

func (f gameSubmissionFixture) BeforeAgent(ctx context.Context, run *agentmiddleware.RunContext) (context.Context, *agentmiddleware.RunContext, error) {
	if !agentexecutionpkg.IsInspection(ctx) {
		submitTestTurnResult(f.t, f.conversation, f.intent, f.goal)
	}
	return ctx, run, nil
}

func gameSubmissionForTest(t *testing.T, c *Conversation, intent, goal string) agentmiddleware.Middleware {
	return gameSubmissionFixture{BaseMiddleware: &agentmiddleware.BaseMiddleware{}, t: t, conversation: c, intent: intent, goal: goal}
}

func runNativeGameTurn(t *testing.T, rt *agentexecution.Runtime, st *interactive.Store, cfg *config.Config, storyID, cmd, msg, narrative string, atts []agentschema.Attachment) []*agentschema.Message {
	t.Helper()
	c := NewConversation(st, t.TempDir(), cfg.Workspace, storyID, "main", msg, 800, cfg)
	model := &publicGameHistoryModel{narrative: narrative}
	op := ok(rt.Start(t.Context(), agentexecution.StartRequest{Cycle: agentexecution.Cycle{
		Definition: agent.Definition{
			Key: "test.native", Name: "game", Model: model, AttachmentRoot: st.Root(),
			ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.test", Version: 1},
			Middlewares:   []agentmiddleware.Middleware{gameSubmissionForTest(t, c, cmd, narrative)},
		},
		Conversation: c, Request: agentchat.ChatRequest{CommandID: cmd, Message: msg, AttachedFiles: atts},
		Options: agentrun.Options{AgentKind: config.AgentKindInteractiveStory, ProjectID: cfg.ProjectID, StateRoot: st.Root(), Workspace: cfg.Workspace, StoryID: storyID, BranchID: "main", Mode: "interactive"},
	}}))(t)
	if out := op.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted {
		t.Fatalf("native turn %s outcome: %+v", cmd, out)
	}
	return model.lastInput(t)
}

type gameAdapterFunc func(context.Context, external.Input, external.Host) (external.Result, error)

func (gameAdapterFunc) Version() string { return "test" }
func (fn gameAdapterFunc) Run(ctx context.Context, input external.Input, host external.Host) (external.Result, error) {
	return fn(ctx, input, host)
}

type noopGameHost struct{}

func (noopGameHost) Emit(agentrun.Event) error { return nil }
func (noopGameHost) CallTool(context.Context, external.ToolCall) (external.ToolResult, error) {
	return external.ToolResult{}, nil
}

func externalGameFixture(t *testing.T) (*interactive.Store, string, config.Config) {
	t.Helper()
	workspace := t.TempDir()
	store := interactive.NewStore(workspace)
	t.Cleanup(func() { _ = store.Close() })
	story := ok(store.CreateStory(interactive.CreateStoryRequest{Title: "Runtime switching", StoryTellerID: "classic"}))(t)
	return store, story.ID, config.Config{Workspace: workspace, ProjectID: "project-test", ProjectStoreDir: store.Root(), Language: "en-US"}
}

func externalGameForTest(t *testing.T, store *interactive.Store, story string, cfg config.Config, req agentchat.ChatRequest, adapter external.Adapter, configure ...func(*Conversation)) *ExternalTurn {
	t.Helper()
	c := NewConversation(store, t.TempDir(), cfg.Workspace, story, "main", req.Message, 800, &cfg)
	for _, apply := range configure {
		apply(c)
	}
	assembly := ok(agents.BuildExternalGameAssembly(t.Context(), &cfg, nil, prompts.InteractiveStorySystemInstructionInput{}, agents.AgentHostCapabilities{Interactive: true}, agentinteractive.InteractiveStoryToolContext{
		Store: store, StoryID: story, BranchID: "main", PrepareTurn: c.PrepareInteractiveTurn, SubmitTurnResult: c.SubmitTurnResult,
		TurnResultReady: c.InteractiveNarrativeReady, LoadNarrativeCandidate: c.LoadAgentNarrativeCandidate,
	}))(t)
	return ok(StartExternalTurn(t.Context(), ExternalTurnConfig{Conversation: c, Request: req, Config: cfg, Assembly: assembly, Adapter: adapter}))(t)
}

func gameHostCall(t *testing.T, ctx context.Context, host external.Host, id, name, arguments string) external.ToolResult {
	t.Helper()
	res, err := host.CallTool(ctx, external.ToolCall{ID: id, Name: name, Arguments: []byte(arguments)})
	if err != nil || !res.Success {
		t.Fatalf("%s: result=%+v err=%v", name, res, err)
	}
	return res
}

type publicGameHistoryModel struct {
	mu           sync.Mutex
	narrative    string
	continuation map[string]any
	inputs       [][]*agentschema.Message
}

func (m *publicGameHistoryModel) Generate(_ context.Context, msgs []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
	return m.response(msgs), nil
}
func (m *publicGameHistoryModel) Stream(_ context.Context, msgs []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	return agentstream.StreamReaderFromArray([]*agentschema.Message{m.response(msgs)}), nil
}
func (m *publicGameHistoryModel) response(msgs []*agentschema.Message) *agentschema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	cloned := make([]*agentschema.Message, len(msgs))
	for i, msg := range msgs {
		cloned[i] = agentschema.CloneMessage(msg)
	}
	m.inputs = append(m.inputs, cloned)
	resp := agentschema.AssistantMessage(m.narrative, nil)
	resp.Extra = providers.ContinuationExtra(m.continuation)
	return resp
}
func (m *publicGameHistoryModel) lastInput(t *testing.T) []*agentschema.Message {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.inputs) == 0 {
		t.Fatal("Game model received no request")
	}
	last := m.inputs[len(m.inputs)-1]
	out := make([]*agentschema.Message, len(last))
	for i, msg := range last {
		out[i] = agentschema.CloneMessage(msg)
	}
	return out
}

type publicGameTestProfile struct {
	prepare   func(context.Context, agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error)
	canonical func(context.Context, agentexecution.CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error)
}

func (publicGameTestProfile) ID() agentexecution.ProfileID { return agentexecution.ProfileGame }
func (p publicGameTestProfile) PrepareCycle(ctx context.Context, req agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error) {
	if p.prepare == nil {
		return agentexecution.Cycle{}, fmt.Errorf("test Game profile cannot prepare a cycle")
	}
	return p.prepare(ctx, req)
}
func (p publicGameTestProfile) CanonicalInput(ctx context.Context, req agentexecution.CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error) {
	if p.canonical == nil {
		return nil, fmt.Errorf("test Game profile has no canonical input adapter")
	}
	return p.canonical(ctx, req)
}

func presentationLoreFixture(t *testing.T, workspace, id string) lore.Material {
	t.Helper()
	store := lore.NewStore(workspace)
	ok(store.Create(lore.ItemInput{ID: id, Name: id, Type: "character", BriefDescription: "An investigator", Content: "Full lore body must not enter the material catalog."}))(t)
	return ok(store.UploadMaterial(t.Context(), id, "happy.png", testPNGBytes(t)))(t).ResolvedMaterials[0]
}

func presentationPatch(t *testing.T, bg *interactive.PresentationMaterial) json.RawMessage {
	t.Helper()
	return ok(json.Marshal(map[string]any{"background": bg}))(t)
}
