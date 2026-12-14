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

func assembleAndCommitInteractiveContextForTest(conversation *Conversation, originalMessage, userMessage string) ([]*agents.Message, error) {
	result, err := conversation.AssembleModelContext(context.Background(), originalMessage, agentcontext.ModelContextInput{
		UserMessage: userMessage,
		Budget:      conversation.ModelContextBudget(),
	})
	if err == nil {
		err = conversation.CommitModelInput(context.Background(), originalMessage, result)
	}
	return result.Messages, err
}

func commitInteractiveAssistantForTest(t testing.TB, conversation *Conversation, content, thinking string) error {
	t.Helper()
	bindInteractiveCycleForTest(t, conversation)
	if err := conversation.AppendAssistantWithThinking(content, thinking); err != nil {
		return err
	}
	return conversation.CommitAgentCycleStage(
		context.Background(), agentrun.DomainCommitOutput, agentrun.Outcome{Status: agentrun.OutcomeCompleted},
	)
}

func bindInteractiveCycleForTest(t testing.TB, conversation *Conversation) {
	t.Helper()
	if conversation.AgentCycleIdentitySnapshot().CommandID != "" && conversation.turnProtocol.phase != interactiveTurnCommitted {
		return
	}
	cycle := testCycleSequence.Add(1)
	id := fmt.Sprintf("test-cycle:%d", cycle)
	conversation.BindAgentCycleIdentity(agentrun.CycleIdentity{
		CommandID: agentrun.CommandID(id), OperationID: agentrun.OperationID(id), Cycle: 1,
	})
	storyContext, err := conversation.store.StoryContext(conversation.storyID, conversation.branchID)
	if err != nil {
		t.Fatal(err)
	}
	ident := conversation.AgentCycleIdentitySnapshot()
	intent, err := interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{
		CommandID: string(ident.CommandID), OperationID: string(ident.OperationID), Cycle: ident.Cycle,
	}, storyContext.Snapshot.BranchID, conversation.user)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conversation.store.CommitPlayerInput(conversation.storyID, intent); err != nil {
		t.Fatal(err)
	}
}

func submitTestTurnResult(t *testing.T, conversation *Conversation, intent, goal string) {
	t.Helper()
	bindInteractiveCycleForTest(t, conversation)
	updates := []interactivestate.Update{}
	storyContext, err := conversation.store.StoryContext(conversation.storyID, conversation.branchID)
	if err != nil {
		t.Fatal(err)
	}
	actors, _ := storyContext.Snapshot.State["actors"].(map[string]any)
	_, hasStoryContext := actors[interactive.DefaultStoryContextActorID]
	actorState := conversation.StoryRuntimeForMeta(storyContext.Meta).ActorState
	if storyContext.Meta.ActorStateSchema != nil {
		actorState = storyContext.Meta.ActorStateSchema.System
	}
	if !hasStoryContext {
		for _, actor := range actorState.InitialActors {
			if actor.ID == interactive.DefaultStoryContextActorID && actor.TemplateID == interactive.ActorStateStoryContextTemplateID {
				hasStoryContext = true
				break
			}
		}
	}
	if hasStoryContext {
		event := strings.TrimSpace(goal)
		if event == "" {
			event = strings.TrimSpace(intent)
		}
		updates = append(updates,
			interactivestate.Update{Op: "replace", Path: "/story/当前详细地点", Value: "测试场景"},
			interactivestate.Update{Op: "replace", Path: "/story/当前事件", Value: event},
		)
	}
	input := testTurnSubmissionInput(updates, true)
	if storyContext.Meta.PlanningMode == interactive.StoryPlanningModeEnabled && storyContext.Snapshot.BranchPlan == nil {
		plan := "Keep the current branch coherent while responding to the player's choices."
		input.PlanUpdate = &interactive.TurnPlanUpdateInput{Mode: interactive.TurnPlanUpdateModeReplaceDocument, Markdown: plan}
	}
	receipt, err := conversation.SubmitTurnResult(context.Background(), input)
	if err != nil || !receipt.Ready {
		t.Fatalf("SubmitTurnResult failed: receipt=%#v err=%v", receipt, err)
	}
}

func testTurnSubmissionInput(updates []interactivestate.Update, includeChoices bool) interactive.TurnSubmissionInput {
	input := interactive.TurnSubmissionInput{StateUpdates: &updates}
	if includeChoices {
		choices := []string{"继续当前行动", "观察周围变化", "询问在场人物", "检查自身状态", "暂时等待"}
		input.Choices = &choices
	}
	return input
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

func gameSubmissionForTest(t *testing.T, conversation *Conversation, intent, goal string) agentmiddleware.Middleware {
	return gameSubmissionFixture{BaseMiddleware: &agentmiddleware.BaseMiddleware{}, t: t, conversation: conversation, intent: intent, goal: goal}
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
	story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "Runtime switching", StoryTellerID: "classic"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Workspace: workspace, ProjectID: "project-test", ProjectStoreDir: store.Root(), Language: "en-US"}
	return store, story.ID, cfg
}

func externalGameForTest(t *testing.T, store *interactive.Store, story string, cfg config.Config, request agentchat.ChatRequest, adapter external.Adapter, configure ...func(*Conversation)) *ExternalTurn {
	t.Helper()
	c := NewConversation(store, t.TempDir(), cfg.Workspace, story, "main", request.Message, 800, &cfg)
	for _, apply := range configure {
		apply(c)
	}
	assembly, err := agents.BuildExternalGameAssembly(t.Context(), &cfg, nil, prompts.InteractiveStorySystemInstructionInput{}, agents.AgentHostCapabilities{Interactive: true}, agentinteractive.InteractiveStoryToolContext{
		Store: store, StoryID: story, BranchID: "main", PrepareTurn: c.PrepareInteractiveTurn, SubmitTurnResult: c.SubmitTurnResult,
		TurnResultReady: c.InteractiveNarrativeReady, LoadNarrativeCandidate: c.LoadAgentNarrativeCandidate,
	})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := StartExternalTurn(t.Context(), ExternalTurnConfig{Conversation: c, Request: request, Config: cfg, Assembly: assembly, Adapter: adapter})
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

func gameHostCall(t *testing.T, ctx context.Context, host external.Host, id, name, arguments string) external.ToolResult {
	t.Helper()
	result, err := host.CallTool(ctx, external.ToolCall{ID: id, Name: name, Arguments: []byte(arguments)})
	if err != nil || !result.Success {
		t.Fatalf("%s: result=%+v err=%v", name, result, err)
	}
	return result
}

type publicGameHistoryModel struct {
	mu           sync.Mutex
	narrative    string
	continuation map[string]any
	inputs       [][]*agentschema.Message
}

func (m *publicGameHistoryModel) Generate(_ context.Context, messages []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
	return m.response(messages), nil
}

func (m *publicGameHistoryModel) Stream(_ context.Context, messages []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	return agentstream.StreamReaderFromArray([]*agentschema.Message{m.response(messages)}), nil
}

func (m *publicGameHistoryModel) response(messages []*agentschema.Message) *agentschema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	cloned := make([]*agentschema.Message, len(messages))
	for i, msg := range messages {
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
	if _, err := store.Create(lore.ItemInput{ID: id, Name: id, Type: "character", BriefDescription: "An investigator", Content: "Full lore body must not enter the material catalog."}); err != nil {
		t.Fatal(err)
	}
	var imageData bytes.Buffer
	if err := png.Encode(&imageData, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	item, err := store.UploadMaterial(t.Context(), id, "happy.png", imageData.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return item.ResolvedMaterials[0]
}

func presentationPatch(t *testing.T, background *interactive.PresentationMaterial) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"background": background})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
