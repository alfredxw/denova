package interactiveapp

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"denova/config"
	"denova/internal/agents"
	"denova/internal/agents/attachment"
	"denova/internal/agents/canonicalstore"
	agentchat "denova/internal/agents/chat"
	agentcontext "denova/internal/agents/context"
	agentexecution "denova/internal/agents/execution"
	agentinteractive "denova/internal/agents/interactive"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"
	agenttoolruntime "denova/internal/agents/toolruntime"
	producttools "denova/internal/agents/tools"
	"denova/internal/book"
	"denova/internal/book/lore"
	"denova/internal/interactive"
	"denova/internal/project"

	"github.com/alfredxw/denova/agent"
	publiccontext "github.com/alfredxw/denova/agent/context"
	sdkexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
)

func TestInteractiveConversationBuildsHistoryAndPersistsAssistantToStory(t *testing.T) {
	workspace := t.TempDir()
	loreStore := lore.NewStore(workspace)
	if _, err := loreStore.Create(lore.ItemInput{ID: "hero", Type: "character", Name: "林川", Importance: "major", LoadMode: lore.LoadModeResident, Content: "林川：谨慎的幸存者"}); err != nil {
		t.Fatal(err)
	}
	if _, err := loreStore.Create(lore.ItemInput{ID: "world", Type: "world", Name: "黄昏末日", Importance: "major", LoadMode: lore.LoadModeResident, Content: "世界已进入黄昏末日。"}); err != nil {
		t.Fatal(err)
	}
	if _, err := loreStore.Create(lore.ItemInput{ID: "base", Type: "location", Name: "黄泉酒馆", Importance: "important", LoadMode: lore.LoadModeAuto, BriefDescription: "黄泉酒馆据点索引", Content: "黄泉酒馆完整设定"}); err != nil {
		t.Fatal(err)
	}
	store := interactive.NewStore(workspace)
	t.Cleanup(func() { _ = store.Close() })
	story, err := store.CreateStory(interactive.CreateStoryRequest{
		Title: "末日开端", Origin: "主角醒来发现世界已末日", StoryTellerID: "classic", ReplyTargetChars: 800,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendTurn(story.ID, interactive.AppendTurnRequest{User: "我推开酒馆的门", Narrative: "门后传来低沉的风声。"}); err != nil {
		t.Fatal(err)
	}

	c := NewConversation(store, t.TempDir(), workspace, story.ID, "", "我在黄泉酒馆点燃火把", story.ReplyTargetChars, nil)
	assembled, err := c.AssembleModelContext(context.Background(), "我在黄泉酒馆点燃火把", agentcontext.ModelContextInput{
		UserMessage: "我在黄泉酒馆点燃火把", Budget: c.ModelContextBudget(),
	})
	if err != nil {
		t.Fatal(err)
	}
	fragments, err := publiccontext.ExportLifecycleFragments(assembled.Context)
	if err != nil {
		t.Fatal(err)
	}
	residentStable := false
	for _, f := range fragments {
		if f.Source == "interactive.resident_lore" && f.Stability == agentschema.ContextStablePrefix && f.Placement == agentschema.ContextLeadingMessage {
			residentStable = true
		}
	}
	if !residentStable {
		t.Fatalf("resident lore must be a stable-prefix leading fragment: %#v", fragments)
	}
	if err := c.CommitModelInput(context.Background(), "我在黄泉酒馆点燃火把", assembled); err != nil {
		t.Fatal(err)
	}
	history := assembled.Messages
	if len(history) != 4 || history[0].Role != agents.RoleUser || !strings.Contains(history[0].Content, "林川：谨慎的幸存者") {
		t.Fatalf("unexpected assembled history: len=%d", len(history))
	}
	for _, want := range []string{"Storyteller Rules for This Turn", "[Current Turn Runtime Context]", "800 Chinese characters", "# Actor State Handbook", "submit_interactive_turn", `"state_changes"`} {
		if !strings.Contains(history[3].Content, want) {
			t.Fatalf("turn prompt missing %q", want)
		}
	}
	for _, forbidden := range []string{`"create_templates"`, `"state_system"`, "林川：谨慎的幸存者", "末日开端"} {
		if strings.Contains(history[3].Content, forbidden) {
			t.Fatalf("turn prompt leaked %q", forbidden)
		}
	}

	submitTestTurnResult(t, c, "点燃火把", "火把照亮酒馆")
	if err := commitInteractiveAssistantForTest(t, c, "火光照亮了酒馆角落。", "reasoning"); err != nil {
		t.Fatal(err)
	}
	snap, err := store.Snapshot(story.ID, "main")
	if err != nil || snap.TurnCount != 2 || snap.CurrentTurn.Narrative != "火光照亮了酒馆角落。" {
		t.Fatalf("committed turn mismatch: %+v %v", snap.CurrentTurn, err)
	}
}

func TestConversationCycleConfigIsolationAndDisabledRuleSystem(t *testing.T) {
	store := interactive.NewStore(t.TempDir())
	t.Cleanup(func() { _ = store.Close() })
	story, err := store.CreateStory(interactive.CreateStoryRequest{
		Title: "Original", StoryTellerID: "classic", PlanningMode: interactive.StoryPlanningModeDisabled,
		ChoiceCount: 5, ReplyTargetChars: 800, CheckSettings: interactive.StoryCheckSettings{RollModifier: 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	cycleCtx, err := store.StoryContext(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	c := NewConversation(store, t.TempDir(), store.Root(), story.ID, "main", "Continue", 800, nil).WithCycleStoryConfig(cycleCtx.Meta)

	choiceCount, planning := 3, interactive.StoryPlanningModeEnabled
	checkSettings := interactive.StoryCheckSettings{RollModifier: 10}
	protag := interactive.StoryProtagonist{Mode: interactive.StoryProtagonistModeCustom, Name: "Mira", Profile: "Cartographer"}
	if _, err := store.UpdateStory(story.ID, interactive.UpdateStoryRequest{
		Title: "Updated", StoryTellerID: "grimdark", PlanningMode: &planning, ChoiceCount: &choiceCount,
		CheckSettings: &checkSettings, Protagonist: &protag,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendTurn(story.ID, interactive.AppendTurnRequest{BranchID: "main", User: "Open", Narrative: "The door opens."}); err != nil {
		t.Fatal(err)
	}
	liveCtx, _ := store.StoryContext(story.ID, "main")
	got, err := c.storyContextForCycle()
	if err != nil {
		t.Fatal(err)
	}
	if got.Meta.Title != "Original" || got.Meta.StoryTellerID != "classic" || got.Meta.ChoiceCount != 5 || got.Meta.CheckSettings.RollModifier != 0 {
		t.Fatalf("cycle config mutated after story update: %+v", got.Meta)
	}
	if got.Meta.Branches["main"].Head != liveCtx.Meta.Branches["main"].Head || !reflect.DeepEqual(got.Meta.Protagonist, protag) {
		t.Fatalf("cycle context missed live branch head or structural state")
	}

	// Disabled rule system must not be restored from frozen snapshot.
	effective := storyDirectorForSnapshot(
		interactive.StoryDirector{ModuleRefs: interactive.StoryDirectorModuleRefs{RuleSystemDisabled: true}},
		&interactive.ActorStateSchemaSnapshot{TRPGSystem: interactive.StoryDirectorTRPGSystem{RuleTemplates: []interactive.RuleCheck{{ID: "frozen"}}}},
	)
	if len(effective.TRPGSystem.RuleTemplates) != 0 {
		t.Fatalf("disabled rule system restored from frozen snapshot: %+v", effective.TRPGSystem)
	}
}

type draftStepModel struct {
	mu        sync.Mutex
	responses []*agentschema.Message
	next      int
	pauseAt   int
	blocked   chan struct{}
}

func (m *draftStepModel) Generate(ctx context.Context, _ []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
	m.mu.Lock()
	idx := m.next
	if m.pauseAt > 0 && idx == m.pauseAt {
		m.pauseAt = 0
		ch := m.blocked
		m.mu.Unlock()
		close(ch)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if idx >= len(m.responses) {
		m.mu.Unlock()
		return nil, fmt.Errorf("draftStepModel exhausted at %d", idx)
	}
	resp := agentschema.CloneMessage(m.responses[idx])
	m.next++
	m.mu.Unlock()
	return resp, nil
}

func (m *draftStepModel) Stream(ctx context.Context, msgs []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	resp, err := m.Generate(ctx, msgs, opts...)
	if err != nil {
		return nil, err
	}
	return agentstream.StreamReaderFromArray([]*agentschema.Message{resp}), nil
}

func TestGameCanonicalRuntimeDraftPauseAndColdResume(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	workspace, dataDir := t.TempDir(), t.TempDir()
	registry := project.NewRegistry(dataDir)
	record, err := registry.Add(workspace, project.TypeGeneral, "Draft recovery")
	if err != nil {
		t.Fatal(err)
	}
	store := interactive.NewStore(workspace)
	story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "Draft", StoryTellerID: "classic", PlanningMode: interactive.StoryPlanningModeDisabled})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Workspace: workspace, ProjectID: record.ID}
	submitMsg := func(id, args string) *agentschema.Message {
		return agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: id, Type: "function", Function: agentschema.FunctionCall{Name: "submit_interactive_turn", Arguments: args}}})
	}
	narrative := "The ancient gate swings open into the courtyard."
	model := &draftStepModel{
		pauseAt: 3,
		blocked: make(chan struct{}),
		responses: []*agentschema.Message{
			agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "rule-1", Type: "function", Function: agentschema.FunctionCall{Name: "prepare_interactive_turn", Arguments: gameRuleArgs}}}),
			agentschema.AssistantMessage(narrative, nil),
			submitMsg("partial", gameStateArgs),
			submitMsg("finish", `{"choices":["Enter","Observe","Listen","Inspect","Wait"]}`),
		},
	}
	var rulings, submissions atomic.Int32
	newCycle := func(st *interactive.Store, req agentchat.ChatRequest) agentexecution.Cycle {
		c := NewConversation(st, "", workspace, story.ID, "main", req.Message, 800, cfg)
		ctxSrc, err := agentlifecycle.NewProjectInstructionsContextSource(cfg, agentrun.AgentKindInteractiveStory, book.NewState(workspace))
		if err != nil {
			t.Fatal(err)
		}
		defs, err := producttools.NewInteractiveTurn(producttools.InteractiveContext{
			Store: st, StoryID: story.ID, BranchID: "main", RequestTurnCompletion: agentinteractive.RequestTurnCompletion,
			PrepareTurn:      func(ctx context.Context, r interactive.TurnCheckRequest) (interactive.RuleResolution, error) { rulings.Add(1); return c.PrepareInteractiveTurn(ctx, r) },
			SubmitTurnResult: func(ctx context.Context, in interactive.TurnSubmissionInput) (interactive.TurnSubmissionReceipt, error) { submissions.Add(1); return c.SubmitTurnResult(ctx, in) },
		})
		if err != nil {
			t.Fatal(err)
		}
		toolset, _ := agenttool.StaticToolsIdentified(agentschema.CapabilityIdentity{Kind: "tools.test", Version: 1}, defs...)
		protocol := agentinteractive.NewTurnProtocolMiddleware(agentinteractive.InteractiveStoryToolContext{
			TurnResultReady: c.InteractiveNarrativeReady, LoadNarrativeCandidate: c.LoadAgentNarrativeCandidate,
		})
		return agentexecution.Cycle{
			Definition: agent.Definition{
				Key: "test.game-draft", Name: "game", Model: model, Tools: toolset, Context: ctxSrc, Permission: agentpermission.FullAccess(),
				ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.test", Version: 1},
				Execution:     sdkexecution.ExecutionPolicy{ModelMaxAttempts: 1},
				Middlewares:   []agentmiddleware.Middleware{protocol},
			},
			Conversation: c, Request: req,
			Options: agentrun.Options{AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: record.ID, StoryID: story.ID, BranchID: "main", Workspace: workspace, Mode: "interactive"},
		}
	}
	newRT := func(st *interactive.Store) *agentexecution.Runtime {
		js, err := canonicalstore.New(dataDir, registry)
		if err != nil {
			t.Fatal(err)
		}
		rt, err := agentexecution.NewAgentRuntime(ctx, dataDir, agentexecution.WithSessionStore(js),
			agentexecution.WithProfiles(publicGameTestProfile{prepare: func(_ context.Context, r agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error) {
				return newCycle(st, r.Request), nil
			}}), agentexecution.WithToolMutationApplier(func(context.Context, agenttoolruntime.CommittedToolMutation) error { return nil }))
		if err != nil {
			t.Fatal(err)
		}
		return rt
	}

	rt1 := newRT(store)
	t.Cleanup(func() { _ = rt1.Close(context.Background()); _ = store.Close() })
	op1, err := rt1.Start(ctx, agentexecution.StartRequest{Cycle: newCycle(store, agentchat.ChatRequest{CommandID: "draft-cmd", Message: "Open the gate"})})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-model.blocked:
	case <-ctx.Done():
		t.Fatal("model did not reach pause boundary")
	}
	opts := agentrun.Options{AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: record.ID, StoryID: story.ID, BranchID: "main", Workspace: workspace, Mode: "interactive"}
	status, err := rt1.RuntimeStatusProjection(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	runID := status.ActiveOperation
	if _, err := rt1.SubmitCommand(ctx, agentexecution.CommandRequest{CommandID: "pause-draft", Kind: agentexecution.CommandSuspend, OperationID: runID, Options: opts}); err != nil {
		t.Fatal(err)
	}
	if out := op1.Wait(ctx); out.Status != agentrun.OutcomeSuspended {
		t.Fatalf("expected suspended pause, got %+v", out)
	}
	_ = rt1.Close(ctx)
	_ = store.Close()

	// Delete sidecar index, reopen cold, and resume via recovery observation without re-rolling dice or replacing narrative.
	if idx, err := filepath.Glob(filepath.Join(workspace, "interactive", "story", "*.idx.json")); err == nil {
		for _, p := range idx {
			_ = os.Remove(p)
		}
	}
	coldStore := interactive.NewStore(workspace)
	defer coldStore.Close()
	rt2 := newRT(coldStore)
	defer rt2.Close(ctx)
	obs, err := rt2.OpenRecoveryObservation(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer obs.Close()
	actions := agentexecution.RuntimeRecoveryActions(obs.InitialStatus())
	if len(actions) == 0 {
		t.Fatalf("expected recovery actions, got %+v", obs.InitialStatus())
	}
	if _, err := obs.Resume(ctx, actions[0], "resume-display", nil); err != nil {
		t.Fatal(err)
	}
	if out := obs.Wait(ctx, nil); out.Status != agentrun.OutcomeCompleted {
		t.Fatalf("cold resume failed: %+v", out)
	}
	snap, err := coldStore.Snapshot(story.ID, "main")
	if err != nil || snap.TurnCount != 1 || snap.CurrentTurn.Narrative != narrative || rulings.Load() != 1 || submissions.Load() != 2 {
		t.Fatalf("cold resume state mismatch: count=%d rulings=%d submissions=%d err=%v", snap.TurnCount, rulings.Load(), submissions.Load(), err)
	}
}

func TestGameNativeImageInputSurvivesColdReopen(t *testing.T) {
	workspace := t.TempDir()
	store := interactive.NewStore(workspace)
	story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "Image Game", StoryTellerID: "classic", PlanningMode: interactive.StoryPlanningModeDisabled})
	if err != nil {
		t.Fatal(err)
	}
	var imgBuf bytes.Buffer
	_ = png.Encode(&imgBuf, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	b64 := base64.StdEncoding.EncodeToString(imgBuf.Bytes())
	files, err := attachment.Materialize(store.Root(), attachment.StoryScope(story.ID), "uploads", []attachment.Upload{{Name: "clue.png", DataURL: "data:image/png;base64," + b64}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Workspace: workspace, ProjectID: "proj-img", ProjectStoreDir: store.Root()}
	rt := agentexecution.NewEphemeralRuntime()
	defer rt.Close(context.Background())

	runTurn := func(st *interactive.Store, cmd, msg string, atts []agentschema.Attachment) []*agentschema.Message {
		c := NewConversation(st, "", workspace, story.ID, "main", msg, 800, cfg)
		model := &publicGameHistoryModel{narrative: "The clue image is clear."}
		op, err := rt.Start(t.Context(), agentexecution.StartRequest{Cycle: agentexecution.Cycle{
			Definition: agent.Definition{
				Key: "test.img", Name: "game", Model: model, AttachmentRoot: st.Root(),
				ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.test", Version: 1},
				Middlewares:   []agentmiddleware.Middleware{gameSubmissionForTest(t, c, cmd, msg)},
			},
			Conversation: c, Request: agentchat.ChatRequest{CommandID: cmd, Message: msg, AttachedFiles: atts},
			Options: agentrun.Options{AgentKind: config.AgentKindInteractiveStory, ProjectID: cfg.ProjectID, StateRoot: st.Root(), Workspace: workspace, StoryID: story.ID, BranchID: "main", Mode: "interactive"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if out := op.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted {
			t.Fatalf("turn %s outcome = %+v", cmd, out)
		}
		return model.lastInput(t)
	}

	runTurn(store, "turn-1", "Examine this map", files)
	_ = store.Close()
	cold := interactive.NewStore(workspace)
	defer cold.Close()
	msgs := runTurn(cold, "turn-2", "What did the map show?", nil)
	found := false
	for _, msg := range msgs {
		for _, att := range msg.Attachments {
			if got, err := agentschema.AttachmentBase64(att); err == nil && got == b64 {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("cold reopen lost native image attachment pixels in model input")
	}
}
