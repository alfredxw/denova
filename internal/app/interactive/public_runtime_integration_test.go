package interactiveapp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	agentstructural "denova/internal/agents/context/structural"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/toolresult"
	agenttoolruntime "denova/internal/agents/toolruntime"
	"denova/internal/interactive"

	"github.com/alfredxw/denova/agent"
	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
)

type publicGameCommitModel struct{ narrative string }

func (model publicGameCommitModel) Generate(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentschema.Message, error) {
	return agentschema.AssistantMessage(model.narrative, nil), nil
}

func (model publicGameCommitModel) Stream(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	return agentstream.StreamReaderFromArray([]*agentschema.Message{agentschema.AssistantMessage(model.narrative, nil)}), nil
}

type publicGameSequenceModel struct {
	mu        sync.Mutex
	responses []*agentschema.Message
	next      int
}

func (model *publicGameSequenceModel) Generate(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentschema.Message, error) {
	return model.response()
}

func (model *publicGameSequenceModel) Stream(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	message, err := model.response()
	if err != nil {
		return nil, err
	}
	return agentstream.StreamReaderFromArray([]*agentschema.Message{message}), nil
}

func (model *publicGameSequenceModel) response() (*agentschema.Message, error) {
	model.mu.Lock()
	defer model.mu.Unlock()
	if model.next >= len(model.responses) {
		return nil, fmt.Errorf("test Game model exhausted responses")
	}
	response := agentschema.CloneMessage(model.responses[model.next])
	model.next++
	return response, nil
}

type publicGameHistoryModel struct {
	mu           sync.Mutex
	narrative    string
	checkpoint   string
	continuation map[string]any
	inputs       [][]*agentschema.Message
}

func (model *publicGameHistoryModel) Generate(_ context.Context, messages []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
	return model.response(messages), nil
}

func (model *publicGameHistoryModel) Stream(_ context.Context, messages []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	return agentstream.StreamReaderFromArray([]*agentschema.Message{model.response(messages)}), nil
}

func (model *publicGameHistoryModel) response(messages []*agentschema.Message) *agentschema.Message {
	model.mu.Lock()
	defer model.mu.Unlock()
	cloned := make([]*agentschema.Message, len(messages))
	for index, message := range messages {
		cloned[index] = agentschema.CloneMessage(message)
	}
	model.inputs = append(model.inputs, cloned)
	if model.checkpoint != "" && len(messages) > 0 && strings.HasPrefix(messages[len(messages)-1].Content, "[Runtime context compaction request]") {
		return agentschema.AssistantMessage(model.checkpoint, nil)
	}
	response := agentschema.AssistantMessage(model.narrative, nil)
	response.Extra = providers.ContinuationExtra(model.continuation)
	return response
}

func (model *publicGameHistoryModel) lastInput(t *testing.T) []*agentschema.Message {
	t.Helper()
	model.mu.Lock()
	defer model.mu.Unlock()
	if len(model.inputs) == 0 {
		t.Fatal("Game model received no request")
	}
	result := make([]*agentschema.Message, len(model.inputs[len(model.inputs)-1]))
	for index, message := range model.inputs[len(model.inputs)-1] {
		result[index] = agentschema.CloneMessage(message)
	}
	return result
}

type publicGameTestProfile struct {
	prepare   func(context.Context, agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error)
	canonical func(context.Context, agentexecution.CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error)
}

func (publicGameTestProfile) ID() agentexecution.ProfileID { return agentexecution.ProfileGame }

func (profile publicGameTestProfile) PrepareCycle(ctx context.Context, request agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error) {
	if profile.prepare == nil {
		return agentexecution.Cycle{}, fmt.Errorf("test Game profile cannot prepare a cycle")
	}
	return profile.prepare(ctx, request)
}

func (profile publicGameTestProfile) CanonicalInput(ctx context.Context, request agentexecution.CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error) {
	if profile.canonical == nil {
		return nil, fmt.Errorf("test Game profile has no canonical input adapter")
	}
	return profile.canonical(ctx, request)
}

type publicGameCompactionManager struct{}

func (publicGameCompactionManager) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "compaction.test.game-public-history", Version: 1}
}

func (publicGameCompactionManager) SummaryLimitBytes() int { return 64 << 10 }

func (publicGameCompactionManager) Plan(_ context.Context, request agentcompaction.CompactionPlanRequest) (agentcompaction.CompactionPlan, error) {
	if !request.Force || len(request.Groups) == 0 {
		return agentcompaction.CompactionPlan{Action: agentcompaction.CompactionNone}, nil
	}
	return agentcompaction.CompactionPlan{
		Action: agentcompaction.CompactionCreate, GroupCount: len(request.Groups),
		Validation: agentcompaction.CompactionValidationPolicy{HardLimitBytes: 8 << 20},
	}, nil
}

func (publicGameCompactionManager) Compact(_ context.Context, request agentcompaction.CompactionCompactRequest) (agentcompaction.CompactionCheckpoint, error) {
	if len(request.Messages) == 0 {
		return agentcompaction.CompactionCheckpoint{}, fmt.Errorf("Game compaction received no canonical source")
	}
	return agentcompaction.CompactionCheckpoint{Summary: "public Game checkpoint"}, nil
}

func TestPublicAgentRuntimeCommitsCompleteGameTurnAndDisplay(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	store := interactive.NewStore(workspace)
	story, err := store.CreateStory(interactive.CreateStoryRequest{
		Title: "public Agent Game commit", StoryTellerID: "classic",
	})
	if err != nil {
		t.Fatal(err)
	}
	conversation := NewConversation(
		store, t.TempDir(), workspace, story.ID, "main", "推开石门", 800,
		&config.Config{Workspace: workspace},
	)
	submission := gameSubmissionForTest(t, conversation, "推开石门", "石门已经开启")

	runtime := agentexecution.NewEphemeralRuntime()
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	request := agentchat.ChatRequest{CommandID: "public-game-start", Message: "推开石门", Locale: "zh-CN"}
	options := agentrun.Options{
		AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: "project-test", StoryID: story.ID, BranchID: "main",
		Workspace: workspace, TaskID: "public-game-task", RootAgentName: "game",
	}
	var eventsMu sync.Mutex
	var events []agentrun.Event
	operation, err := runtime.Start(ctx, agentexecution.StartRequest{
		Cycle: agentexecution.Cycle{
			Definition: agent.Definition{
				Key: "denova.test.public-game", Name: "game", Model: publicGameCommitModel{narrative: "石门缓缓开启。"},
				Middlewares:   []agentmiddleware.Middleware{submission},
				ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.test.public-game", Version: 1},
			},
			Conversation: conversation, Request: request, Options: options,
		},
		Emit: func(event agentrun.Event) {
			eventsMu.Lock()
			events = append(events, event)
			eventsMu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	outcome := operation.Wait(ctx)
	if outcome.Status != agentrun.OutcomeCompleted || outcome.Content != "石门缓缓开启。" {
		t.Fatalf("public Game outcome = %#v", outcome)
	}
	snapshot, err := store.Snapshot(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.CurrentTurn == nil || snapshot.CurrentTurn.User != "推开石门" || snapshot.CurrentTurn.Narrative != "石门缓缓开启。" {
		t.Fatalf("canonical Game turn = %#v", snapshot.CurrentTurn)
	}
	eventsMu.Lock()
	projected := append([]agentrun.Event(nil), events...)
	eventsMu.Unlock()
	chunks, done := 0, 0
	for _, event := range projected {
		switch event.Type {
		case "chunk":
			chunks++
		case "done":
			done++
		}
	}
	if chunks != 1 || done != 1 {
		t.Fatalf("public Game display events = %#v", projected)
	}
}

func TestPublicAgentRuntimeCommitsAccumulatedGameNarrativeWhenFinalModelMessageIsEmpty(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	store := interactive.NewStore(workspace)
	story, err := store.CreateStory(interactive.CreateStoryRequest{
		Title: "public Agent projected Game commit", StoryTellerID: "classic",
	})
	if err != nil {
		t.Fatal(err)
	}
	conversation := NewConversation(
		store, t.TempDir(), workspace, story.ID, "main", "推开石门", 800,
		&config.Config{Workspace: workspace},
	)
	submission := gameSubmissionForTest(t, conversation, "推开石门", "石门已经开启")

	tool, err := agenttool.InferTool("submit_interactive_turn", "Submit the completed test turn", func(context.Context, struct{}) (string, error) {
		return `{"submitted":true}`, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	descriptor := agenttool.ToolDescriptor{
		Source: agenttool.ToolSourceRead, Execution: agenttool.ToolExecutionParallelRead,
		MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone,
		Recovery: agenttool.ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultDeferred, Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: 4 << 10,
	}
	toolset, err := agenttool.StaticToolsIdentified(
		agentschema.CapabilityIdentity{Kind: "tools.test.public-game-projected-commit", Version: 1},
		agenttool.ToolDefinition{Tool: tool, Descriptor: descriptor},
	)
	if err != nil {
		t.Fatal(err)
	}
	model := &publicGameSequenceModel{responses: []*agentschema.Message{
		agentschema.AssistantMessage("石门缓缓开启。", []agentschema.ToolCall{{
			ID: "submit-turn", Type: "function", Function: agentschema.FunctionCall{Name: "submit_interactive_turn", Arguments: `{}`},
		}}),
		agentschema.AssistantMessage("", nil),
	}}
	runtime := agentexecution.NewEphemeralRuntime()
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	request := agentchat.ChatRequest{CommandID: "public-game-projected-start", Message: "推开石门", Locale: "zh-CN"}
	options := agentrun.Options{
		AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: "project-test", StoryID: story.ID, BranchID: "main",
		Workspace: workspace, TaskID: "public-game-projected-task", RootAgentName: "game",
	}
	var events []agentrun.Event
	operation, err := runtime.Start(ctx, agentexecution.StartRequest{
		Cycle: agentexecution.Cycle{
			Definition: agent.Definition{
				Key: "denova.test.public-game-projected", Name: "game", Model: model,
				Middlewares:   []agentmiddleware.Middleware{submission},
				ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.test.public-game-projected", Version: 1},
				Permission:    agentpermission.FullAccess(), Tools: toolset,
			},
			Conversation: conversation, Request: request, Options: options,
		},
		Emit: func(event agentrun.Event) { events = append(events, event) },
	})
	if err != nil {
		t.Fatal(err)
	}
	outcome := operation.Wait(ctx)
	if outcome.Status != agentrun.OutcomeCompleted || outcome.Content != "石门缓缓开启。" {
		t.Fatalf("public Game projected outcome = %#v", outcome)
	}
	snapshot, err := store.Snapshot(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.CurrentTurn == nil || snapshot.CurrentTurn.Narrative != "石门缓缓开启。" {
		t.Fatalf("canonical projected Game turn = %#v", snapshot.CurrentTurn)
	}
	for _, event := range events {
		if event.Type == "error" {
			t.Fatalf("public Game projected commit emitted error = %#v", event)
		}
		if event.Type == "agent_cycle_started" && event.DataString("delivery") != "start_turn" {
			t.Fatalf("public Game cycle delivery = %#v", event.Data)
		}
	}
}

func TestPublicAgentRuntimeRecoversMalformedGameToolArguments(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	store := interactive.NewStore(workspace)
	story, err := store.CreateStory(interactive.CreateStoryRequest{
		Title: "public Agent malformed Game tool arguments", StoryTellerID: "classic",
	})
	if err != nil {
		t.Fatal(err)
	}
	conversation := NewConversation(
		store, t.TempDir(), workspace, story.ID, "main", "推开石门", 800,
		&config.Config{Workspace: workspace},
	)
	submission := gameSubmissionForTest(t, conversation, "推开石门", "石门已经开启")

	var executions atomic.Int32
	tool, err := agenttool.InferTool("submit_interactive_turn", "Submit the completed test turn", func(context.Context, struct{}) (string, error) {
		executions.Add(1)
		return `{"submitted":true}`, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	descriptor := agenttool.ToolDescriptor{
		Source: agenttool.ToolSourceRead, Execution: agenttool.ToolExecutionParallelRead,
		MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone,
		Recovery: agenttool.ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultDeferred, Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: 4 << 10,
	}
	toolset, err := agenttool.StaticToolsIdentified(
		agentschema.CapabilityIdentity{Kind: "tools.test.public-game-malformed-arguments", Version: 1},
		agenttool.ToolDefinition{Tool: tool, Descriptor: descriptor},
	)
	if err != nil {
		t.Fatal(err)
	}
	model := &publicGameSequenceModel{responses: []*agentschema.Message{
		agentschema.AssistantMessage("石门缓缓开启。", []agentschema.ToolCall{{
			ID: "invalid-submit", Type: "function",
			Function: agentschema.FunctionCall{Name: "submit_interactive_turn", Arguments: `[`},
		}}),
		agentschema.AssistantMessage("", []agentschema.ToolCall{{
			ID: "corrected-submit", Type: "function",
			Function: agentschema.FunctionCall{Name: "submit_interactive_turn", Arguments: `{}`},
		}}),
		agentschema.AssistantMessage("", nil),
	}}
	runtime := agentexecution.NewEphemeralRuntime()
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	request := agentchat.ChatRequest{CommandID: "public-game-malformed-start", Message: "推开石门", Locale: "zh-CN"}
	options := agentrun.Options{
		AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: "project-test", StoryID: story.ID, BranchID: "main",
		Workspace: workspace, TaskID: "public-game-malformed-task", RootAgentName: "game",
	}
	var events []agentrun.Event
	operation, err := runtime.Start(ctx, agentexecution.StartRequest{
		Cycle: agentexecution.Cycle{
			Definition: agent.Definition{
				Key: "denova.test.public-game-malformed", Name: "game", Model: model,
				Middlewares:   []agentmiddleware.Middleware{submission},
				ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.test.public-game-malformed", Version: 1},
				Permission:    agentpermission.FullAccess(), Tools: toolset,
			},
			Conversation: conversation, Request: request, Options: options,
		},
		Emit: func(event agentrun.Event) { events = append(events, event) },
	})
	if err != nil {
		t.Fatal(err)
	}
	outcome := operation.Wait(ctx)
	if outcome.Status != agentrun.OutcomeCompleted || outcome.Content != "石门缓缓开启。" {
		t.Fatalf("public Game malformed-arguments outcome = %#v", outcome)
	}
	if got := executions.Load(); got != 1 {
		t.Fatalf("submit tool executions = %d, want only the corrected call", got)
	}
	for _, event := range events {
		if event.Type == "error" {
			t.Fatalf("public Game malformed-arguments recovery emitted error = %#v", event)
		}
	}

	snapshot, err := store.Snapshot(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	var malformedCall *interactive.ModelContextToolCall
	var malformedResult *interactive.ModelContextMessage
	for turnIndex := range snapshot.Turns {
		for messageIndex := range snapshot.Turns[turnIndex].ModelContextMessages {
			message := &snapshot.Turns[turnIndex].ModelContextMessages[messageIndex]
			for callIndex := range message.ToolCalls {
				if message.ToolCalls[callIndex].ID == "invalid-submit" {
					malformedCall = &message.ToolCalls[callIndex]
				}
			}
			if message.ToolCallID == "invalid-submit" {
				malformedResult = message
			}
		}
	}
	if malformedCall == nil || malformedCall.Function.Arguments != `{}` {
		t.Fatalf("canonical malformed Game call = %#v", malformedCall)
	}
	if malformedResult == nil || malformedResult.ToolResult == nil ||
		malformedResult.ToolResult.SyntheticReason != agentschema.ToolSyntheticInvalidArguments ||
		!strings.Contains(malformedResult.Content, `"received_arguments":"["`) {
		t.Fatalf("canonical malformed Game result = %#v", malformedResult)
	}
}

func TestGameCanonicalTranscriptRetainsRichToolHistoryOutsideModelVisibilityPolicy(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	store := interactive.NewStore(workspace)
	story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "canonical raw Game history", StoryTellerID: "classic"})
	if err != nil {
		t.Fatal(err)
	}
	const rich = "RICH_GAME_TOOL_HISTORY_MUST_REMAIN_DURABLE"
	appendPublicGameToolTurn(t, store, story.ID, rich)

	dataDir := t.TempDir()
	profile := publicGameNoopProfile(workspace, story.ID)
	runtime, err := agentexecution.NewAgentRuntime(ctx, dataDir,
		agentexecution.WithProfiles(profile),
		agentexecution.WithToolMutationApplier(func(context.Context, agenttoolruntime.CommittedToolMutation) error { return nil }),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })

	disabled := false
	disabledConfig := &config.Config{Workspace: workspace, AgentContexts: config.AgentContextSettings{
		InteractiveStory: config.AgentContextOverride{ToolResultContextEnabled: &disabled},
	}}
	initialCanonical, err := NewConversation(store, "", workspace, story.ID, "main", "", 800, disabledConfig).CanonicalMessages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !containsMessageContent(initialCanonical, rich) {
		t.Fatal("canonical Game journal omitted rich tool history")
	}
	hiddenModel := &publicGameHistoryModel{narrative: "第一轮继续。"}
	runPublicGameTurn(t, runtime, store, story.ID, "main", workspace, disabledConfig, hiddenModel, nil, "game-hidden-tool-history", "继续但不展示旧工具")
	if containsMessageContent(hiddenModel.lastInput(t), rich) {
		t.Fatal("disabled Game tool-context policy leaked rich historical tool output to the provider")
	}
	enabled := true
	enabledConfig := &config.Config{Workspace: workspace, AgentContexts: config.AgentContextSettings{
		InteractiveStory: config.AgentContextOverride{ToolResultContextEnabled: &enabled},
	}}
	visibleModel := &publicGameHistoryModel{narrative: "第二轮继续。"}
	runPublicGameTurn(t, runtime, store, story.ID, "main", workspace, enabledConfig, visibleModel, nil, "game-visible-tool-history", "重新展示旧工具证据")
	if !containsMessageContent(visibleModel.lastInput(t), rich) {
		t.Fatal("re-enabled Game tool-context policy could not recover rich history from public Agent raw transcript")
	}
}

func TestGameCanonicalTranscriptRestoresProviderContinuationAfterColdRestart(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	store := interactive.NewStore(workspace)
	story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "cold provider continuation", StoryTellerID: "classic"})
	if err != nil {
		t.Fatal(err)
	}
	modelConfig := providers.ModelConfig{
		Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses,
		Model: "gpt-5.6", BaseURL: "https://api.openai.com/v1",
	}
	continuation, err := providers.NewContinuation(modelConfig, []json.RawMessage{
		json.RawMessage(`{"id":"reasoning_1","type":"reasoning","encrypted_content":"cold-encrypted-state","summary":[]}`),
		json.RawMessage(`{"id":"message_1","type":"message","status":"completed","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"第一轮。","annotations":[]}]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	profile := publicGameNoopProfile(workspace, story.ID)
	newRuntime := func(dataDir string) *agentexecution.Runtime {
		runtime, runtimeErr := agentexecution.NewAgentRuntime(ctx, dataDir,
			agentexecution.WithProfiles(profile),
			agentexecution.WithToolMutationApplier(func(context.Context, agenttoolruntime.CommittedToolMutation) error { return nil }),
		)
		if runtimeErr != nil {
			t.Fatal(runtimeErr)
		}
		return runtime
	}
	firstRuntime := newRuntime(t.TempDir())
	firstModel := &publicGameHistoryModel{
		narrative: "第一轮。", continuation: map[string]any{providers.ExtraKeyContinuation: continuation},
	}
	runPublicGameTurn(t, firstRuntime, store, story.ID, "main", workspace, nil, firstModel, nil, "game-provider-first", "开始")
	if err := firstRuntime.Close(ctx); err != nil {
		t.Fatal(err)
	}

	secondRuntime := newRuntime(t.TempDir())
	t.Cleanup(func() { _ = secondRuntime.Close(context.Background()) })
	secondModel := &publicGameHistoryModel{narrative: "第二轮。"}
	runPublicGameTurn(t, secondRuntime, store, story.ID, "main", workspace, nil, secondModel, nil, "game-provider-second", "继续")
	for _, message := range secondModel.lastInput(t) {
		if message == nil || message.Role != agentschema.Assistant || message.Content != firstModel.narrative {
			continue
		}
		var items []json.RawMessage
		matched, decodeErr := providers.DecodeContinuation(message.Extra, modelConfig, &items)
		if decodeErr != nil || !matched || len(items) != 2 || !strings.Contains(string(items[0]), "cold-encrypted-state") {
			t.Fatalf("cold Game continuation = %#v matched=%t err=%v", items, matched, decodeErr)
		}
		return
	}
	t.Fatal("cold Game model input omitted the prior assistant continuation")
}

func TestGamePublicCompactionRemovalAndColdReopenRestoreRichHistory(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	store := interactive.NewStore(workspace)
	story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "public Game maintenance", StoryTellerID: "classic"})
	if err != nil {
		t.Fatal(err)
	}
	const rich = "RICH_GAME_RESULT_SURVIVES_PUBLIC_MAINTENANCE"
	const placeholder = "[Older Game tool result removed; recover with read.]"
	appendPublicGameToolTurn(t, store, story.ID, rich)
	enabled := true
	cfg := &config.Config{Workspace: workspace, AgentContexts: config.AgentContextSettings{
		InteractiveStory: config.AgentContextOverride{ToolResultContextEnabled: &enabled},
	}}
	compaction := publicGameCompactionManager{}
	dataDir := t.TempDir()
	profile := publicGameNoopProfile(workspace, story.ID)
	newRuntime := func() *agentexecution.Runtime {
		runtime, runtimeErr := agentexecution.NewAgentRuntime(ctx, dataDir,
			agentexecution.WithProfiles(profile),
			agentexecution.WithToolMutationApplier(func(context.Context, agenttoolruntime.CommittedToolMutation) error { return nil }),
		)
		if runtimeErr != nil {
			t.Fatal(runtimeErr)
		}
		return runtime
	}
	runtime := newRuntime()
	historyModel := &publicGameHistoryModel{narrative: "清理后继续。"}
	runPublicGameTurn(t, runtime, store, story.ID, "main", workspace, cfg, historyModel, compaction, "game-cleanup", "整理旧证据")
	historyInput := historyModel.lastInput(t)
	if !containsMessageContent(historyInput, rich) {
		t.Fatalf("public Game history lost original evidence: %#v", historyInput)
	}
	status, err := runtime.RuntimeStatusProjection(ctx, publicGameOptions(workspace, story.ID, "main"))
	if err != nil {
		t.Fatal(err)
	}
	storySnapshot, err := store.Snapshot(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if !containsInteractiveToolResult(storySnapshot, rich) {
		t.Fatal("Story Store lost canonical rich tool history before checkpoint creation")
	}

	compacted, err := runtime.ExecuteStructuralOperation(ctx, publicGameMaintenanceCycle(store, workspace, story.ID, cfg), agentstructural.Spec{
		Action: agentstructural.Compact, CommandID: "game-public-compact",
		Ref: agentrun.ContextCompactionRef{Force: true},
	})
	if err != nil || !compacted.Compaction.Triggered {
		t.Fatalf("public Game Compaction = %#v err=%v", compacted, err)
	}
	status, err = runtime.RuntimeStatusProjection(ctx, publicGameOptions(workspace, story.ID, "main"))
	if err != nil || status.Compaction == nil {
		t.Fatalf("public Game Compaction status=%#v err=%v", status.Compaction, err)
	}
	removed, err := runtime.ExecuteStructuralOperation(ctx, publicGameMaintenanceCycle(store, workspace, story.ID, cfg), agentstructural.Spec{
		Action: agentstructural.Remove, CommandID: "game-public-remove",
		Ref: agentrun.ContextCompactionRef{CompactionID: status.Compaction.ID},
	})
	if err != nil || !removed.Removed {
		t.Fatalf("public Game Compaction removal = %#v err=%v", removed, err)
	}
	if err := runtime.Close(ctx); err != nil {
		t.Fatal(err)
	}

	runtime = newRuntime()
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	reopenedModel := &publicGameHistoryModel{narrative: "重开后继续。"}
	runPublicGameTurn(t, runtime, store, story.ID, "main", workspace, cfg, reopenedModel, compaction, "game-cold-reopen", "冷重开验证证据")
	reopenedInput := reopenedModel.lastInput(t)
	if !containsMessageContent(reopenedInput, rich) || containsMessageContent(reopenedInput, placeholder) || containsMessageContent(reopenedInput, "public Game checkpoint") {
		t.Fatalf("public Game raw history did not restore after remove/cold reopen: %#v", reopenedInput)
	}
	status, err = runtime.RuntimeStatusProjection(ctx, publicGameOptions(workspace, story.ID, "main"))
	if err != nil {
		t.Fatal(err)
	}
	if status.Compaction != nil {
		t.Fatalf("checkpoint removal was not preserved after reopen: compaction=%#v", status.Compaction)
	}
}

func TestGameCanonicalJournalRebuildsEditedAndRegeneratedBranchWithoutPollutingFork(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	store := interactive.NewStore(workspace)
	story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "Game transcript rebuild", StoryTellerID: "classic"})
	if err != nil {
		t.Fatal(err)
	}
	const rich = "FORKED_GAME_RICH_TOOL_HISTORY"
	first := appendPublicGameToolTurn(t, store, story.ID, rich)
	second, err := store.AppendTurn(story.ID, interactive.AppendTurnRequest{
		BranchID: "main", User: "沿主路前进", Narrative: "主路抵达旧钟楼。",
	})
	if err != nil {
		t.Fatal(err)
	}
	fork, err := store.CreateBranch(story.ID, interactive.CreateBranchRequest{ParentEventID: first.ID, Title: "返回岔路"})
	if err != nil {
		t.Fatal(err)
	}

	enabled := true
	cfg := &config.Config{Workspace: workspace, AgentContexts: config.AgentContextSettings{
		InteractiveStory: config.AgentContextOverride{ToolResultContextEnabled: &enabled},
	}}
	compaction := publicGameCompactionManager{}
	dataDir := t.TempDir()
	profile := publicGameNoopProfile(workspace, story.ID)
	newRuntime := func() *agentexecution.Runtime {
		runtime, runtimeErr := agentexecution.NewAgentRuntime(ctx, dataDir,
			agentexecution.WithProfiles(profile),
			agentexecution.WithToolMutationApplier(func(context.Context, agenttoolruntime.CommittedToolMutation) error { return nil }),
		)
		if runtimeErr != nil {
			t.Fatal(runtimeErr)
		}
		return runtime
	}
	runtime := newRuntime()

	mainModel := &publicGameHistoryModel{narrative: "主线同步后的新回合。"}
	runPublicGameTurn(t, runtime, store, story.ID, "main", workspace, cfg, mainModel, compaction, "game-main-bootstrap", "推进主线")
	if !containsMessageContent(mainModel.lastInput(t), second.Narrative) {
		t.Fatal("main branch bootstrap omitted its canonical second turn")
	}
	mainBeforeEdit, err := runtime.RuntimeStatusProjection(ctx, publicGameOptions(workspace, story.ID, "main"))
	if err != nil {
		t.Fatalf("main bootstrap status=%#v err=%v", mainBeforeEdit, err)
	}
	compacted, err := runtime.ExecuteStructuralOperation(ctx, publicGameMaintenanceCycle(store, workspace, story.ID, cfg), agentstructural.Spec{
		Action: agentstructural.Compact, CommandID: "game-edit-compact",
		Ref: agentrun.ContextCompactionRef{Force: true},
	})
	if err != nil || !compacted.Compaction.Triggered {
		t.Fatalf("pre-edit compaction=%#v err=%v", compacted, err)
	}

	forkModel := &publicGameHistoryModel{narrative: "分支独有的营地回合。"}
	runPublicGameTurn(t, runtime, store, story.ID, fork.ID, workspace, cfg, forkModel, nil, "game-fork-bootstrap", "折返回营地")
	forkInput := forkModel.lastInput(t)
	if !containsMessageContent(forkInput, rich) || containsMessageContent(forkInput, second.Narrative) || containsMessageContent(forkInput, mainModel.narrative) {
		t.Fatalf("fork imported a sibling suffix or lost its inherited prefix: %#v", forkInput)
	}
	mainSnapshot, err := store.Snapshot(story.ID, "main")
	if err != nil || mainSnapshot.CurrentTurn == nil {
		t.Fatalf("main snapshot=%#v err=%v", mainSnapshot.CurrentTurn, err)
	}
	editedTurn := *mainSnapshot.CurrentTurn
	expectedNarrative := editedTurn.Narrative
	const editedNarrative = "主线编辑后抵达修复后的钟楼。"
	if _, err := store.UpdateTurnNarrative(story.ID, interactive.UpdateTurnNarrativeRequest{
		BranchID: "main", TurnID: editedTurn.ID, Narrative: editedNarrative, ExpectedNarrative: &expectedNarrative,
	}); err != nil {
		t.Fatal(err)
	}
	editedModel := &publicGameHistoryModel{narrative: "编辑后的主线继续。"}
	runPublicGameTurn(t, runtime, store, story.ID, "main", workspace, cfg, editedModel, nil, "game-main-after-edit", "检查编辑后的历史")
	if !containsMessageContent(editedModel.lastInput(t), editedNarrative) {
		t.Fatal("edited canonical narrative did not rebuild the public raw transcript")
	}
	mainAfterEdit, err := runtime.RuntimeStatusProjection(ctx, publicGameOptions(workspace, story.ID, "main"))
	if err != nil {
		t.Fatalf("post-edit status=%#v err=%v", mainAfterEdit, err)
	}
	if mainAfterEdit.Compaction != nil {
		t.Fatalf("edit did not atomically rebuild maintenance generation: before=%#v after=%#v", mainBeforeEdit, mainAfterEdit)
	}

	mainSnapshot, err = store.Snapshot(story.ID, "main")
	if err != nil || mainSnapshot.CurrentTurn == nil {
		t.Fatalf("pre-regenerate snapshot=%#v err=%v", mainSnapshot.CurrentTurn, err)
	}
	regenerateTarget := *mainSnapshot.CurrentTurn
	regeneratedModel := &publicGameHistoryModel{narrative: "再生成后的主线结局。"}
	runPublicGameRegeneration(t, runtime, store, story.ID, "main", workspace, cfg, regeneratedModel, regenerateTarget.ID, "game-main-regenerate", "重新生成这个回合")
	regenerationInput := regeneratedModel.lastInput(t)
	if containsMessageContent(regenerationInput, regenerateTarget.Narrative) || !containsMessageContent(regenerationInput, editedNarrative) {
		t.Fatalf("regeneration did not import exactly the target parent: %#v", regenerationInput)
	}
	mainAfterRegenerate, err := runtime.RuntimeStatusProjection(ctx, publicGameOptions(workspace, story.ID, "main"))
	if err != nil || mainAfterRegenerate.Compaction != nil {
		t.Fatalf("regenerate did not invalidate historical maintenance: edit=%#v regenerate=%#v err=%v", mainAfterEdit, mainAfterRegenerate, err)
	}

	if err := runtime.Close(ctx); err != nil {
		t.Fatal(err)
	}
	runtime = newRuntime()
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	coldMainModel := &publicGameHistoryModel{narrative: "冷重开后的主线。"}
	runPublicGameTurn(t, runtime, store, story.ID, "main", workspace, cfg, coldMainModel, nil, "game-main-cold-after-regenerate", "冷重开主线")
	coldMainInput := coldMainModel.lastInput(t)
	if !containsMessageContent(coldMainInput, regeneratedModel.narrative) || containsMessageContent(coldMainInput, regenerateTarget.Narrative) {
		t.Fatalf("cold main transcript resurrected the replaced version: %#v", coldMainInput)
	}
	coldForkModel := &publicGameHistoryModel{narrative: "冷重开后的分支。"}
	runPublicGameTurn(t, runtime, store, story.ID, fork.ID, workspace, cfg, coldForkModel, nil, "game-fork-cold", "继续分支")
	coldForkInput := coldForkModel.lastInput(t)
	if !containsMessageContent(coldForkInput, forkModel.narrative) || containsMessageContent(coldForkInput, editedNarrative) || containsMessageContent(coldForkInput, regeneratedModel.narrative) {
		t.Fatalf("cold fork was polluted by main branch rebuild: %#v", coldForkInput)
	}
}

func publicGameNoopProfile(workspace, storyID string) publicGameTestProfile {
	return publicGameTestProfile{
		prepare: func(context.Context, agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error) {
			return agentexecution.Cycle{}, fmt.Errorf("unexpected cold Game cycle preparation for story %s in %s", storyID, workspace)
		},
		canonical: func(context.Context, agentexecution.CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error) {
			return nil, fmt.Errorf("unexpected provider-free Game canonical reconstruction for story %s", storyID)
		},
	}
}

func publicGameOptions(workspace, storyID, branchID string) agentrun.Options {
	return agentrun.Options{
		AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: "project-test", StoryID: storyID, BranchID: branchID,
		Workspace: workspace, TaskID: "public-game-history-task", RootAgentName: "game",
	}.Normalize(workspace)
}

func runPublicGameTurn(
	t *testing.T,
	runtime *agentexecution.Runtime,
	store *interactive.Store,
	storyID, branchID, workspace string,
	cfg *config.Config,
	model *publicGameHistoryModel,
	compaction agentcompaction.CompactionManager,
	commandID, input string,
) {
	t.Helper()
	conversation := NewConversation(store, "", workspace, storyID, branchID, input, 800, cfg)
	submission := gameSubmissionForTest(t, conversation, input, input)
	policy := toolresult.ResolveContextPolicy(cfg, config.AgentKindInteractiveStory)
	definition := agent.Definition{
		Key: "denova.test.public-game-history", Name: "game", Model: model,
		ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.test.public-game-history", Version: 1},
		Compaction:    compaction,
		Middlewares:   []agentmiddleware.Middleware{agentchat.NewModelHistoryProjectionMiddleware(policy), submission},
	}
	request := agentchat.ChatRequest{CommandID: commandID, Message: input, Locale: "zh-CN"}
	operation, err := runtime.Start(context.Background(), agentexecution.StartRequest{Cycle: agentexecution.Cycle{
		Definition: definition, Conversation: conversation, Request: request,
		Options: publicGameOptions(workspace, storyID, branchID),
	}})
	if err != nil {
		t.Fatal(err)
	}
	outcome := operation.Wait(context.Background())
	if outcome.Status != agentrun.OutcomeCompleted || outcome.Content != model.narrative {
		t.Fatalf("public Game turn outcome = %#v", outcome)
	}
}

func runPublicGameRegeneration(
	t *testing.T,
	runtime *agentexecution.Runtime,
	store *interactive.Store,
	storyID, branchID, workspace string,
	cfg *config.Config,
	model *publicGameHistoryModel,
	targetTurnID, commandID, input string,
) {
	t.Helper()
	storyContext, err := store.StoryContext(storyID, branchID)
	if err != nil {
		t.Fatal(err)
	}
	branch, ok := storyContext.Meta.Branches[storyContext.Snapshot.BranchID]
	if !ok {
		t.Fatalf("regeneration branch %q is unavailable", storyContext.Snapshot.BranchID)
	}
	conversation := NewConversation(store, "", workspace, storyID, branchID, input, 800, cfg).
		WithBaseParentID(branch.Head).
		WithRegenerateTarget(targetTurnID).
		WithExecutionParentPinning()
	submission := gameSubmissionForTest(t, conversation, input, input)
	definition := agent.Definition{
		Key: "denova.test.public-game-history", Name: "game", Model: model,
		ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.test.public-game-history", Version: 1},
		Middlewares: []agentmiddleware.Middleware{submission, agentchat.NewModelHistoryProjectionMiddleware(
			toolresult.ResolveContextPolicy(cfg, config.AgentKindInteractiveStory),
		)},
	}
	options := publicGameOptions(workspace, storyID, branchID)
	options.TurnID = targetTurnID
	operation, err := runtime.Start(context.Background(), agentexecution.StartRequest{Cycle: agentexecution.Cycle{
		Definition: definition, Conversation: conversation,
		Request: agentchat.ChatRequest{CommandID: commandID, Message: input, Locale: "zh-CN"}, Options: options,
	}})
	if err != nil {
		t.Fatal(err)
	}
	outcome := operation.Wait(context.Background())
	if outcome.Status != agentrun.OutcomeCompleted || outcome.Content != model.narrative {
		t.Fatalf("public Game regeneration outcome = %#v", outcome)
	}
}

func appendPublicGameToolTurn(t *testing.T, store *interactive.Store, storyID, rich string) interactive.TurnEvent {
	t.Helper()
	turn, err := store.AppendTurn(storyID, interactive.AppendTurnRequest{
		BranchID: "main", User: "读取旧档案", Narrative: "旧档案已经用于故事。",
		ModelContextMessages: []interactive.ModelContextMessage{
			{Role: "assistant", ToolCalls: []interactive.ModelContextToolCall{{
				ID: "call-game-history", Type: "function",
				Function: interactive.ModelContextFunctionCall{Name: "read", Arguments: `{"path":"lore/archive.md"}`},
			}}},
			{Role: "tool", ToolCallID: "call-game-history", ToolName: "read", Content: rich,
				ToolResult: &agentschema.ToolResultSummary{Status: agentschema.ToolResultSuccess, ResultRetention: agentschema.ToolResultDeferred}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

func containsMessageContent(messages []*agentschema.Message, value string) bool {
	for _, message := range messages {
		if message != nil && strings.Contains(message.Content, value) {
			return true
		}
	}
	return false
}

func containsInteractiveToolResult(snapshot interactive.Snapshot, value string) bool {
	for _, turn := range snapshot.Turns {
		for _, message := range turn.ModelContextMessages {
			if message.Role == "tool" && strings.Contains(message.Content, value) {
				return true
			}
		}
	}
	return false
}

func publicGameMaintenanceCycle(store *interactive.Store, workspace, storyID string, cfg *config.Config) agentexecution.Cycle {
	options := publicGameOptions(workspace, storyID, "main")
	options.TaskID = ""
	return agentexecution.Cycle{
		Definition: agent.Definition{
			Key: "denova.test.public-game-history", Name: "game", Model: &publicGameHistoryModel{narrative: "Unexpected model call."},
			ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.test.public-game-history", Version: 1},
			Compaction:    publicGameCompactionManager{},
		},
		Conversation: NewConversation(store, "", workspace, storyID, "main", "", 800, cfg),
		Options:      options,
	}
}
