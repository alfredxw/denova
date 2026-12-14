package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"denova/config"
	"denova/internal/agents"
	agentchat "denova/internal/agents/chat"
	agentcompaction "denova/internal/agents/context/compaction"
	agentstructural "denova/internal/agents/context/structural"
	"denova/internal/agents/conversationconfig"
	agentexecution "denova/internal/agents/execution"
	agentinteractive "denova/internal/agents/interactive"
	"denova/internal/agents/prompts"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/runtime/external"
	"denova/internal/agents/session"
	"denova/internal/analytics"
	appagentruntime "denova/internal/app/agentruntime"
	compactionapp "denova/internal/app/compaction"
	interactiveapp "denova/internal/app/interactive"
	appsettings "denova/internal/app/settings"
	apptask "denova/internal/app/task"
	"denova/internal/book"
	booklore "denova/internal/book/lore"
	"denova/internal/interactive"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

var (
	ErrNoActiveAgentOperation = appagentruntime.ErrNoActiveOperation
	ErrAgentCommandIDRequired = apptask.ErrCommandIDRequired
	ErrAgentCommandConflict   = apptask.ErrCommandConflict
)

type ChatAgentCommand = agentruntime.Command

// InteractiveAgentCommand targets one exact game operation. Workspace and
// durable binding identity are always derived from the active App runtime.
type InteractiveAgentCommand struct {
	Kind            agentexecution.CommandKind
	CommandID       string
	OperationID     agentrun.OperationID
	TargetCommandID agentrun.CommandID
	StoryID         string
	BranchID        string
	Reason          string
	Input           agentchat.ChatRequest
}

type interactiveAgentCommandTarget struct {
	task             *apptask.Task
	info             InteractiveTaskInfo
	executionRuntime *agentexecution.Runtime
}

// interactiveAgentCycle is the process-local adapter state for one game model cycle.
type interactiveAgentCycle struct {
	app              *App
	store            *interactive.Store
	state            *book.State
	bookService      *book.Service
	versionService   *book.VersionService
	executionRuntime *agentexecution.Runtime
	sessionStore     *session.Store
	runtimeCfg       config.Config
	workspace        string
	novaDir          string
	storyID          string
	branchID         string
	storyContext     interactive.StoryContext
	tellerInput      prompts.InteractiveStorySystemInstructionInput
	definition       agents.Definition
	externalAssembly *agents.ExternalAssembly
	systemPrompt     prompts.SystemPromptComposition
	conversation     *interactiveapp.Conversation
	request          agentchat.ChatRequest
}

type interactiveAgentCycleRequest struct {
	CommandID            string
	StoryID              string
	BranchID             string
	Message              string
	ResumeInterruptionID string
	StyleScenes          []string
	Locale               string
	InputVisibility      agentrun.InputVisibility
	RegenerateFromTurnID string
	AttachmentIDs        []string
	AttachedFiles        []agentschema.Attachment
}

func (a *App) StartInteractiveTask(ctx context.Context, request InteractiveAgentStartRequest) *apptask.Task {
	task, _ := a.StartInteractiveTaskWithError(ctx, request)
	return task
}

func (a *App) StartInteractiveTaskWithError(ctx context.Context, request InteractiveAgentStartRequest) (*apptask.Task, error) {
	// Root admission is exclusive to close the gap between process-local replay
	// lookup and durable StartTurn acceptance.
	a.interactiveAdmission.Lock()
	defer a.interactiveAdmission.Unlock()
	identity, err := a.resolveInteractiveStart(request)
	if err != nil {
		return nil, err
	}
	if replay, ok, err := a.interactiveStarts.Replay(identity.startIdentity()); err != nil {
		return nil, err
	} else if ok {
		return replay, nil
	}

	a.mu.RLock()
	if a.interactive == nil || a.bookState == nil || a.cfg == nil || a.executionRuntime == nil {
		a.mu.RUnlock()
		slog.InfoContext(ctx, "[interactive-agent-task] Cannot start task without a selected workspace")
		return nil, ErrNoWorkspace
	}
	workspace := a.workspace
	a.mu.RUnlock()
	if workspace != identity.workspace {
		return nil, ErrAgentContextChanged
	}
	operation, err := a.acquireWorkspaceOperation(ctx, identity.workspace, true)
	if err != nil {
		return nil, err
	}
	defer operation.Release()
	ctx = operation.Context()
	a.mu.RLock()
	transitioning := a.workspaceTransition
	contextChanged := a.workspace != identity.workspace
	operationActive := a.activeInteractiveRun != nil && a.activeInteractiveRun.task != nil && !a.activeInteractiveRun.task.Finished()
	a.mu.RUnlock()
	if transitioning {
		return nil, ErrWorkspaceTransition
	}
	if contextChanged {
		return nil, ErrAgentContextChanged
	}
	if operationActive {
		return nil, ErrAgentOperationActive
	}

	cycle, err := a.prepareInteractiveAgentCycle(ctx, interactiveAgentCycleRequest{
		CommandID: identity.request.CommandID, StoryID: identity.request.StoryID, BranchID: identity.request.BranchID,
		Message: identity.request.Message, ResumeInterruptionID: identity.request.ResumeInterruptionID,
		StyleScenes: identity.request.StyleScenes, Locale: identity.request.Locale,
		InputVisibility: identity.request.InputVisibility, RegenerateFromTurnID: identity.request.RegenerateFromTurnID,
		AttachmentIDs: identity.request.AttachmentIDs, AttachedFiles: identity.request.AttachedFiles,
	})
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[interactive-agent-task] prepare cycle failed command_id=%s story_id=%s branch_id=%s err=%v", identity.request.CommandID, identity.request.StoryID, identity.request.BranchID, err))
		return nil, err
	}
	if cycle.workspace != identity.workspace || cycle.storyID != identity.request.StoryID || cycle.branchID != identity.request.BranchID {
		return nil, ErrAgentContextChanged
	}
	resolvedRequest := cycle.request
	cycle.request = identity.chatRequest
	cycle.request.StyleRules = resolvedRequest.StyleRules

	var accepted interface {
		Wait(context.Context) agentrun.Outcome
	}
	runAccepted := func(ctx context.Context, task *apptask.Task, _ func(agentrun.Event)) {
		defer a.unregisterWorkspaceTask(task)
		usageRun := a.Analytics().BeginRun(analytics.Game, analyticsEngine(cycle.runtimeCfg), analytics.User)
		slog.InfoContext(ctx, fmt.Sprintf("[interactive-agent-task] run begin id=%s command_id=%s story_id=%s branch_id=%s rewind_turn_id=%s message_len=%d style_scenes=%d", task.ID(), identity.request.CommandID, cycle.storyID, cycle.branchID, identity.request.RegenerateFromTurnID, len(identity.request.Message), len(identity.request.StyleScenes)))
		outcome := accepted.Wait(ctx)
		finishAnalyticsRun(usageRun, outcome)
		slog.InfoContext(ctx, fmt.Sprintf("[interactive-agent-task] run end id=%s command_id=%s outcome=%s status=%s", task.ID(), identity.request.CommandID, outcome.Status, task.Status()))
	}
	task, err := apptask.NewDeferredWithContext(ctx, func(task *apptask.Task) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.workspaceTransition {
			return ErrWorkspaceTransition
		}
		if a.workspace != cycle.workspace || a.interactive != cycle.store || a.bookState != cycle.state || a.executionRuntime != cycle.executionRuntime {
			return ErrAgentContextChanged
		}
		if a.activeInteractiveRun != nil && a.activeInteractiveRun.task != nil && !a.activeInteractiveRun.task.Finished() {
			return ErrAgentOperationActive
		}
		if err := a.registerWorkspaceTaskLocked(task, cycle.workspace, true); err != nil {
			return err
		}
		a.activeInteractiveRun = &interactiveTaskRun{task: task, info: identity.taskInfo(task.ID())}
		return nil
	})
	if err != nil {
		return nil, err
	}
	cycle.bindCommit(task.Emit)
	options := cycle.options(task.ID())
	options.TurnID = identity.request.RegenerateFromTurnID
	acceptCtx, releaseAcceptance := apptask.AcceptanceContext(ctx, task)
	if cycle.externalAssembly != nil {
		state, stateErr := agentruntime.GameState(options, cycle.store)
		if stateErr == nil {
			var control *agentruntime.ExternalController
			if control, err = a.AgentEngines().ExternalControl(options, state); err == nil {
				var boundCommandID agentrun.CommandID
				_, receiptFound, receiptErr := control.Receipt(acceptCtx, cycle.request.CommandID)
				if receiptErr != nil {
					err = receiptErr
				} else if !receiptFound {
					boundCommandID, err = resolveGameResumeBinding(cycle.store, cycle.storyID, cycle.branchID, cycle.request.ResumeInterruptionID)
				}
				if err == nil {
					accepted, err = control.Start(acceptCtx, agentruntime.ExternalCycleInput{Request: cycle.request, RegenerateFromTurnID: identity.request.RegenerateFromTurnID, BoundCommandID: boundCommandID}, a.externalGameFactory(cycle, task.ID()), task.Emit)
				}
			}
		} else {
			err = stateErr
		}
	} else {
		accepted, err = cycle.executionRuntime.Start(acceptCtx, agentexecution.StartRequest{
			Cycle: agentexecution.Cycle{Definition: cycle.definition, Conversation: cycle.conversation, BookService: cycle.bookService, Request: cycle.request, Options: options},
			Emit:  task.Emit,
		})
	}
	releaseAcceptance()
	if err != nil {
		rollbackInteractiveAttachTask(a, task, err)
		return nil, err
	}
	if err := task.Start(runAccepted); err != nil {
		task.Abort()
		_ = accepted.Wait(task.Context())
		task.Finish()
		a.unregisterWorkspaceTask(task)
		a.mu.Lock()
		if a.activeInteractiveRun != nil && a.activeInteractiveRun.task == task {
			a.activeInteractiveRun = nil
		}
		a.mu.Unlock()
		return nil, err
	}
	if err := a.interactiveStarts.Remember(apptask.StartRecord{Identity: identity.startIdentity(), Task: task}); err != nil {
		// Durable acceptance already succeeded. Keep the original task alive and
		// surface the registry invariant rather than starting a second cycle.
		return nil, err
	}
	return task, nil
}

func (a *App) AnalyzeInteractiveContext(storyID, branchID, message string, styleScenes []string, locale string) (agentchat.ContextAnalysis, error) {
	a.mu.RLock()
	workspace := a.workspace
	a.mu.RUnlock()
	operation, err := a.acquireWorkspaceOperation(context.Background(), workspace, true)
	if err != nil {
		return agentchat.ContextAnalysis{}, err
	}
	defer operation.Release()
	ctx := operation.Context()
	cycle, err := a.prepareInteractiveAgentCycle(ctx, interactiveAgentCycleRequest{
		StoryID: storyID, BranchID: branchID, Message: message,
		StyleScenes: append([]string(nil), styleScenes...), Locale: locale,
	})
	if err != nil {
		return agentchat.ContextAnalysis{}, err
	}
	if cycle.externalAssembly != nil {
		return agentchat.ContextAnalysis{}, conversationconfig.ErrRuntimeCapabilityUnsupported
	}
	inspection, err := cycle.executionRuntime.Inspect(ctx, agentexecution.Cycle{
		Definition: cycle.definition, Conversation: cycle.conversation,
		BookService: cycle.bookService, Request: cycle.request, Options: cycle.options(""),
	})
	if err != nil {
		return agentchat.ContextAnalysis{}, err
	}
	return agentchat.BuildInteractiveInspectedContextAnalysis(&cycle.runtimeCfg, cycle.systemPrompt, inspection)
}

func (a *App) CompactInteractiveContext(ctx context.Context, storyID, branchID string) (agentcompaction.Result, error) {
	return a.CompactInteractiveContextCommand(ctx, storyID, branchID, "")
}

func (a *App) CompactInteractiveContextCommand(ctx context.Context, storyID, branchID, requestedCommandID string) (agentcompaction.Result, error) {
	fence, prepared, commandID, release, err := a.prepareInteractiveCompaction(ctx, storyID, branchID, "game-compact", requestedCommandID)
	if err != nil {
		return agentcompaction.Result{}, err
	}
	defer release()
	if prepared.externalAssembly != nil {
		state, err := agentruntime.GameState(prepared.options(""), prepared.store)
		if err != nil {
			return agentcompaction.Result{}, err
		}
		control, err := a.AgentEngines().ExternalControl(prepared.options(""), state)
		if err != nil {
			return agentcompaction.Result{}, err
		}
		return control.Maintain(ctx, commandID, func() (agentcompaction.Result, error) {
			return interactiveapp.CompactExternal(ctx, interactiveapp.ExternalTurnConfig{
				Conversation: prepared.conversation, Request: prepared.request, Config: prepared.runtimeCfg,
				Assembly: *prepared.externalAssembly, BookService: prepared.bookService,
				Runtime: a.AgentEngines().ExternalRuntime(prepared.runtimeCfg), PrepareHistory: state.PrepareExternalHistory,
			})
		})
	}
	cycle := agentexecution.Cycle{Definition: prepared.definition, Conversation: prepared.conversation, BookService: prepared.bookService, Request: prepared.request, Options: prepared.options("")}
	result, err := fence.chat.ExecuteStructuralOperation(ctx, cycle, agentstructural.Spec{
		CommandID: commandID, Action: agentstructural.Compact, Ref: agentrun.ContextCompactionRef{Force: true},
	})
	if err != nil {
		return result.Compaction, err
	}
	if !result.Compaction.Triggered {
		return result.Compaction, fmt.Errorf("没有可压缩的互动上下文 / No interactive context is available for compaction")
	}
	slog.InfoContext(ctx, "[interactive-agent] manual Agent Session compaction completed",
		"workspace", fence.workspace, "story_id", storyID, "branch_id", prepared.branchID,
		"revision", result.Compaction.Revision, "source_messages", result.Compaction.SourceMessageCount,
	)
	return result.Compaction, nil
}

func (a *App) RemoveInteractiveContextCompaction(storyID, branchID string) (bool, error) {
	return a.RemoveInteractiveContextCompactionCommand(context.Background(), storyID, branchID, "")
}

func (a *App) RemoveInteractiveContextCompactionCommand(ctx context.Context, storyID, branchID, requestedCommandID string) (bool, error) {
	fence, prepared, commandID, release, err := a.prepareInteractiveCompaction(ctx, storyID, branchID, "game-remove-compaction", requestedCommandID)
	if err != nil {
		return false, err
	}
	defer release()
	if prepared.runtimeCfg.ProjectID != fence.projectID || prepared.workspace != fence.workspace ||
		prepared.storyID != storyID || prepared.branchID != fence.branchID || prepared.executionRuntime != fence.chat {
		return false, ErrAgentContextChanged
	}
	cycle := agentexecution.Cycle{Definition: prepared.definition, Conversation: prepared.conversation, BookService: prepared.bookService, Request: prepared.request, Options: prepared.options("")}
	result, err := fence.chat.ExecuteStructuralOperation(ctx, cycle, agentstructural.Spec{CommandID: commandID, Action: agentstructural.Remove})
	return result.Removed, err
}

func (a *App) prepareInteractiveCompaction(
	ctx context.Context, storyID, branchID, actionPrefix, requestedCommandID string,
) (interactiveStructuralFence, *interactiveAgentCycle, string, func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	a.interactiveAdmission.Lock()
	release := a.interactiveAdmission.Unlock
	store := a.interactiveStore()
	if store == nil {
		release()
		return interactiveStructuralFence{}, nil, "", nil, ErrNoWorkspace
	}
	storyContext, err := store.StoryContext(storyID, branchID)
	if err != nil {
		release()
		return interactiveStructuralFence{}, nil, "", nil, err
	}
	branchID = storyContext.Snapshot.BranchID
	fence, err := a.drainInteractiveBinding(ctx, storyID, branchID)
	if err != nil {
		release()
		return interactiveStructuralFence{}, nil, "", nil, err
	}
	storyContext, err = store.StoryContext(storyID, branchID)
	if err != nil {
		release()
		return interactiveStructuralFence{}, nil, "", nil, err
	}
	commandID, err := compactionapp.ResolveCommandID(requestedCommandID, agentstructural.CommandID(actionPrefix, fence.workspace, storyID, branchID, storyContext.Meta.Branches[branchID].Head))
	if err != nil {
		release()
		return interactiveStructuralFence{}, nil, "", nil, err
	}
	prepared, err := a.prepareInteractiveAgentCycle(ctx, interactiveAgentCycleRequest{StoryID: storyID, BranchID: branchID})
	if err != nil {
		release()
		return interactiveStructuralFence{}, nil, "", nil, err
	}
	a.mu.RLock()
	err = fence.validateLocked(a)
	a.mu.RUnlock()
	if err != nil {
		release()
		return interactiveStructuralFence{}, nil, "", nil, err
	}
	return fence, prepared, commandID, release, nil
}

func (a *App) prepareInteractiveAgentCycle(ctx context.Context, request interactiveAgentCycleRequest) (*interactiveAgentCycle, error) {
	if a == nil {
		return nil, ErrNoWorkspace
	}
	a.mu.RLock()
	if a.interactive == nil || a.bookState == nil || a.cfg == nil || a.executionRuntime == nil {
		a.mu.RUnlock()
		return nil, ErrNoWorkspace
	}
	cycle := &interactiveAgentCycle{
		app: a, store: a.interactive, state: a.bookState, bookService: a.bookService,
		versionService: a.versionService, executionRuntime: a.executionRuntime, sessionStore: a.sessionStore,
		runtimeCfg: *a.cfg, workspace: strings.TrimSpace(a.workspace), storyID: strings.TrimSpace(request.StoryID),
	}
	a.mu.RUnlock()
	if cycle.workspace == "" || cycle.storyID == "" {
		return nil, ErrNoWorkspace
	}
	cycle.runtimeCfg.Workspace = cycle.workspace
	cycle.novaDir = cycle.runtimeCfg.DataDir()

	if layered, err := config.LoadLayeredWithStartupConfigAt(cycle.novaDir, cycle.workspace, config.ProjectConfigPath(cycle.runtimeCfg.ProjectStoreDir)); err == nil {
		appsettings.ApplyLayered(&cycle.runtimeCfg, layered)
		slog.InfoContext(ctx, fmt.Sprintf("[interactive-agent-cycle] loaded settings workspace=%s story_id=%s", cycle.workspace, cycle.storyID))
	} else {
		slog.ErrorContext(ctx, fmt.Sprintf("[interactive-agent-cycle] load settings failed workspace=%s story_id=%s err=%v", cycle.workspace, cycle.storyID, err))
	}
	appsettings.ApplyLocale(&cycle.runtimeCfg, request.Locale)

	canonicalContext, err := cycle.store.StoryContext(cycle.storyID, strings.TrimSpace(request.BranchID))
	if err != nil {
		return nil, err
	}
	cycle.branchID = strings.TrimSpace(canonicalContext.Snapshot.BranchID)
	branch, ok := canonicalContext.Meta.Branches[cycle.branchID]
	if !ok {
		return nil, fmt.Errorf("interactive branch metadata is missing: %s", cycle.branchID)
	}
	expectedHead, storyContext := branch.Head, canonicalContext
	regenerateTurnID := strings.TrimSpace(request.RegenerateFromTurnID)
	if request.ResumeInterruptionID != "" {
		if target, err := interactiveapp.ExternalTurnReplacement(cycle.store, cycle.storyID, cycle.branchID, request.ResumeInterruptionID); err != nil {
			return nil, err
		} else if target != "" {
			regenerateTurnID = target
		}
	}
	if regenerateTurnID != "" {
		if storyContext, err = cycle.store.StoryContextAtTurnParent(cycle.storyID, cycle.branchID, regenerateTurnID); err != nil {
			return nil, err
		}
	}
	cycle.storyContext = storyContext
	if _, err := interactiveapp.ApplyConversationConfig(cycle.store, &cycle.runtimeCfg, cycle.storyID, cycle.branchID); err != nil {
		return nil, err
	}
	if request.ResumeInterruptionID != "" && cycle.runtimeCfg.ActiveAgentRuntime != nil && cycle.runtimeCfg.ActiveAgentRuntime.Kind != config.RuntimeNative {
		pending, err := interactiveapp.ExternalTurnInterruption(cycle.store, cycle.storyID, cycle.branchID)
		if err != nil {
			return nil, err
		}
		if pending != nil {
			for _, input := range canonicalContext.Snapshot.PendingPlayerInputs {
				if input.ID == pending.PlayerInputID && input.ContextOnly {
					request.InputVisibility = agentrun.InputModelOnly
				}
			}
		}
	}

	teller := interactiveapp.LoadStoryTeller(cycle.novaDir, storyContext.Meta)
	cycle.runtimeCfg.InteractiveReplyTargetChars = storyContext.Meta.ReplyTargetChars
	styleRules := appagentruntime.StyleRules(cycle.novaDir, teller.StyleRefs, teller.StyleRules)
	cycle.tellerInput = interactiveapp.StoryTellerSystemInput(teller, styleRules)
	cycle.tellerInput.ChoiceCount = storyContext.Meta.ChoiceCount
	storyRuntime := interactiveapp.LoadStoryRuntimeForMeta(cycle.novaDir, storyContext.Meta)
	if storyContext.Meta.PlanningMode == interactive.StoryPlanningModeEnabled {
		planningTemplate := interactiveapp.LoadGamePlanningTemplateForMeta(cycle.novaDir, storyContext.Meta)
		cycle.tellerInput.PlanningGuide = interactive.GamePlanningGuideMarkdown(planningTemplate, storyRuntime.EventPackages, interactiveapp.StoryRuntimeContextMaxBytes)
	}
	ruleChecksEnabled := !storyRuntime.ModuleRefs.RuleSystemDisabled && len(storyRuntime.TRPGSystem.RuleTemplates) > 0
	cycle.request = agentchat.ChatRequest{
		CommandID: request.CommandID, Message: strings.TrimSpace(request.Message), ResumeInterruptionID: strings.TrimSpace(request.ResumeInterruptionID),
		StyleScenes: append([]string(nil), request.StyleScenes...), AttachmentIDs: append([]string(nil), request.AttachmentIDs...),
		AttachedFiles: append([]agentschema.Attachment(nil), request.AttachedFiles...),
		StyleRules: styleRules, Locale: strings.TrimSpace(request.Locale), InputVisibility: request.InputVisibility,
	}
	requireProtagonistSelection := request.InputVisibility == agentrun.InputModelOnly &&
		storyContext.Meta.Protagonist.Mode == interactive.StoryProtagonistModeDefault &&
		interactiveapp.SnapshotTurnCount(storyContext.Snapshot) == 0
	cycle.conversation = interactiveapp.NewConversation(
		cycle.store, cycle.novaDir, cycle.workspace, cycle.storyID, cycle.branchID,
		cycle.request.Message, cycle.runtimeCfg.InteractiveReplyTargetChars, &cycle.runtimeCfg,
	).WithCycleStoryConfig(storyContext.Meta).WithInputVisibility(cycle.request.InputVisibility).WithBaseParentID(expectedHead).WithRegenerateTarget(regenerateTurnID).WithExecutionParentPinning().WithOpeningStateSchema(storyContext).WithRequiredProtagonistSelection(requireProtagonistSelection)

	var submitOpeningStateSchema func(context.Context, interactive.ActorStateSchemaBatch) (interactive.ActorStateSchemaBatchResult, error)
	if interactive.StoryStateSchemaPolicyUsesOpeningGameAgent(storyContext.Meta.StateSchemaPolicy) &&
		storyContext.Meta.StateSchemaInitialization != nil &&
		storyContext.Meta.StateSchemaInitialization.Status == interactive.StateSchemaInitializationWaitingOpening &&
		interactiveapp.SnapshotTurnCount(storyContext.Snapshot) == 0 {
		submitOpeningStateSchema = cycle.conversation.SubmitOpeningStateSchemaBatch
	}
	var prepareTurn func(context.Context, interactive.TurnCheckRequest) (interactive.RuleResolution, error)
	if ruleChecksEnabled {
		prepareTurn = cycle.conversation.PrepareInteractiveTurn
	}
	var selectProtagonist func(context.Context, string) (interactive.StoryProtagonist, error)
	if requireProtagonistSelection {
		selectProtagonist = cycle.selectStoryProtagonist
	}
	agentHost, err := a.AgentHostCapabilities(ctx, &cycle.runtimeCfg, config.AgentKindInteractiveStory)
	if err != nil {
		return nil, err
	}
	toolContext := agentinteractive.InteractiveStoryToolContext{
		Store: cycle.store, PresentationSelectedByHost: cycle.conversation.PresentationSelectedByHost(),
		StoryID: cycle.storyID, BranchID: cycle.branchID, SubmitStateSchemaBatch: submitOpeningStateSchema,
		PrepareTurn: prepareTurn, SelectProtagonist: selectProtagonist, SubmitTurnResult: cycle.conversation.SubmitTurnResult,
		TurnResultReady: cycle.conversation.InteractiveNarrativeReady, LoadNarrativeCandidate: cycle.conversation.LoadAgentNarrativeCandidate,
	}
	if cycle.runtimeCfg.ActiveAgentRuntime != nil && cycle.runtimeCfg.ActiveAgentRuntime.Kind != config.RuntimeNative {
		assembly, err := agents.BuildExternalGameAssembly(ctx, &cycle.runtimeCfg, cycle.state, cycle.tellerInput, agentHost, toolContext)
		if err != nil {
			return nil, err
		}
		cycle.externalAssembly, cycle.systemPrompt = &assembly, assembly.Composition
	} else {
		builtAgent, err := appagentruntime.BuildInteractiveAgent(ctx, &cycle.runtimeCfg, cycle.state, cycle.tellerInput, agentHost, toolContext)
		if err != nil {
			return nil, fmt.Errorf("build interactive story runner: %w", err)
		}
		cycle.definition, cycle.systemPrompt = builtAgent.Definition, builtAgent.Composition
	}
	slog.InfoContext(ctx, fmt.Sprintf("[interactive-agent-cycle] prepared workspace=%s story_id=%s branch_id=%s message_bytes=%d style_rules=%d", cycle.workspace, cycle.storyID, cycle.branchID, len(cycle.request.Message), len(styleRules)))
	return cycle, nil
}

func (c *interactiveAgentCycle) options(taskID string) agentrun.Options {
	return agentrun.Options{
		AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: c.runtimeCfg.ProjectID, StateRoot: c.runtimeCfg.ProjectStoreDir,
		TaskID: strings.TrimSpace(taskID), StoryID: c.storyID, BranchID: c.branchID, Workspace: c.workspace, Mode: "interactive",
		IdleTimeout: appagentruntime.IdleTimeout(c.runtimeCfg), ToolResultMaxBytes: appagentruntime.ToolResultMaxBytes(c.runtimeCfg),
		SystemPromptLog:     c.systemPrompt,
		OnMutationsVerified: c.app.verifiedWorkspaceMutationCallback("interactive_agent_post_run", c.versionService, versionAutoSettingsForConfig(&c.runtimeCfg)),
	}
}

func (c *interactiveAgentCycle) bindCommit(emit func(agentrun.Event)) {
	if c == nil || c.conversation == nil {
		return
	}
	c.conversation.WithAgentCycleCommit(func(_ context.Context, outcome agentrun.Outcome) error {
		if outcome.MaintenanceOnly {
			return nil
		}
		if _, _, persisted := c.conversation.LastTurnForState(); !persisted {
			if outcome.Status == agentrun.OutcomeCompleted {
				return fmt.Errorf("interactive agent cycle completed without a persisted turn")
			}
			return nil
		}
		_, err := emitInteractiveTurnPersistedResult(c.store, c.storyID, c.conversation, emit)
		return err
	})
}

func (c *interactiveAgentCycle) selectStoryProtagonist(ctx context.Context, loreItemID string) (interactive.StoryProtagonist, error) {
	if c == nil || c.store == nil {
		return interactive.StoryProtagonist{}, fmt.Errorf("the interactive story runtime is unavailable")
	}
	loreItemID = strings.TrimSpace(loreItemID)
	storyContext, err := c.store.StoryContext(c.storyID, c.branchID)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[interactive-agent] load story before protagonist selection failed story_id=%s branch_id=%s err=%v", c.storyID, c.branchID, err))
		return interactive.StoryProtagonist{}, fmt.Errorf("the story context is unavailable; retry the same protagonist selection")
	}
	if storyContext.Snapshot.TurnCount > 0 {
		return interactive.StoryProtagonist{}, fmt.Errorf("the protagonist cannot be selected after the first turn")
	}
	if storyContext.Meta.Protagonist.Mode != interactive.StoryProtagonistModeDefault {
		if storyContext.Meta.Protagonist.Mode == interactive.StoryProtagonistModeLore && storyContext.Meta.Protagonist.SourceLoreItemID == loreItemID {
			if branch, ok := storyContext.Meta.Branches[storyContext.Snapshot.BranchID]; ok && c.conversation != nil {
				c.conversation.WithBaseParentID(branch.Head)
			}
			return storyContext.Meta.Protagonist, nil
		}
		return interactive.StoryProtagonist{}, fmt.Errorf("the story protagonist is already resolved")
	}
	if err := ctx.Err(); err != nil {
		return interactive.StoryProtagonist{}, err
	}
	item, err := booklore.NewStore(c.workspace).ReadAny(loreItemID)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[interactive-agent] read protagonist Lore item failed story_id=%s lore_item_id=%s err=%v", c.storyID, loreItemID, err))
		return interactive.StoryProtagonist{}, fmt.Errorf("the selected Lore character is unavailable; choose an exact ID from the provided catalog")
	}
	selected, err := storyProtagonistSnapshotFromLoreItem(item)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[interactive-agent] validate protagonist Lore item failed story_id=%s lore_item_id=%s err=%v", c.storyID, loreItemID, err))
		return interactive.StoryProtagonist{}, fmt.Errorf("the selected Lore item must be an enabled character with a non-empty name")
	}
	updated, err := c.store.UpdateStory(c.storyID, interactive.UpdateStoryRequest{Protagonist: &selected})
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[interactive-agent] freeze protagonist snapshot failed story_id=%s lore_item_id=%s err=%v", c.storyID, loreItemID, err))
		return interactive.StoryProtagonist{}, fmt.Errorf("the protagonist snapshot could not be frozen; retry the same lore_item_id")
	}
	refreshed, err := c.store.StoryContext(c.storyID, c.branchID)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[interactive-agent] refresh story after protagonist selection failed story_id=%s branch_id=%s err=%v", c.storyID, c.branchID, err))
		return interactive.StoryProtagonist{}, fmt.Errorf("the protagonist was selected but the story context could not refresh; retry the same lore_item_id")
	}
	if branch, ok := refreshed.Meta.Branches[refreshed.Snapshot.BranchID]; ok && c.conversation != nil {
		c.conversation.WithBaseParentID(branch.Head)
	}
	slog.InfoContext(ctx, fmt.Sprintf("[interactive-agent] selected opening protagonist story_id=%s branch_id=%s lore_item_id=%s", c.storyID, c.branchID, selected.SourceLoreItemID))
	return updated.Protagonist, nil
}

func emitInteractiveTurnPersisted(store *interactive.Store, storyID string, conversation *interactiveapp.Conversation, emit func(agentrun.Event)) *interactive.Snapshot {
	snapshot, err := emitInteractiveTurnPersistedResult(store, storyID, conversation, emit)
	if err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-agent-task] emit persisted turn failed story_id=%s err=%v", storyID, err))
	}
	return snapshot
}

func emitInteractiveTurnPersistedResult(store *interactive.Store, storyID string, conversation *interactiveapp.Conversation, emit func(agentrun.Event)) (*interactive.Snapshot, error) {
	if store == nil || conversation == nil || emit == nil {
		return nil, fmt.Errorf("interactive turn persistence projection is unavailable")
	}
	turn, _, ok := conversation.LastTurnForState()
	if !ok || strings.TrimSpace(turn.ID) == "" {
		return nil, fmt.Errorf("interactive turn was not persisted")
	}
	snapshot, err := store.Snapshot(storyID, turn.BranchID)
	if err != nil {
		return nil, fmt.Errorf("load persisted interactive turn snapshot: %w", err)
	}
	persistedTurn := turn
	for _, snapshotTurn := range snapshot.Turns {
		if snapshotTurn.ID == turn.ID {
			persistedTurn = snapshotTurn
			break
		}
	}
	event := InteractiveTurnPersistedEvent{
		StoryID: storyID, BranchID: snapshot.BranchID, TurnCount: snapshot.TurnCount, Turn: persistedTurn,
		BranchPlan: snapshot.BranchPlan, State: snapshot.State, Graph: snapshot.Graph,
		Branches: snapshot.Graph.Branches, ContextCompaction: conversation.AgentCompactionProjection(snapshot),
	}
	event.Turn.Attachments = attachmentDescriptors(event.Turn.Attachments)
	emit(agentrun.Event{Type: "interactive_turn_persisted", Data: event})
	slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-agent-task] emitted persisted turn story_id=%s branch_id=%s turn_id=%s", storyID, snapshot.BranchID, persistedTurn.ID))
	return &snapshot, nil
}

func (a *App) SubmitInteractiveAgentCommand(ctx context.Context, command InteractiveAgentCommand) (agentrun.CommandReceipt, error) {
	target, err := a.activeAgentCommandTarget(command.StoryID, command.BranchID)
	if errors.Is(err, ErrNoActiveAgentOperation) {
		view := a.InteractiveAgentActiveView(ctx, command.StoryID, command.BranchID)
		if view.RuntimeProjectionOK && (command.Kind == agentexecution.CommandCancelQueued || view.Runtime.Phase == agentrun.RunPhaseSuspended) {
			a.mu.RLock()
			target = interactiveAgentCommandTarget{executionRuntime: a.executionRuntime, info: InteractiveTaskInfo{
				ProjectID: view.Runtime.Binding.ProjectID, Workspace: a.workspace,
				StoryID: view.Runtime.Binding.StoryID, BranchID: view.Runtime.Binding.BranchID,
			}}
			a.mu.RUnlock()
			err = nil
		}
	}
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	taskID := ""
	var emit func(agentrun.Event)
	if target.task != nil {
		taskID, emit = target.task.ID(), target.task.Emit
	}
	options := agentrun.Options{
		AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: target.info.ProjectID, TaskID: taskID,
		StoryID: target.info.StoryID, BranchID: target.info.BranchID, Workspace: target.info.Workspace, Mode: "interactive",
	}
	bound, err := a.agentSession(options, target.executionRuntime)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	var control *agentruntime.ExternalController
	if command.Kind == agentexecution.CommandAbort {
		externalControl, selected, controlErr := a.externalController(options)
		if controlErr != nil {
			return agentrun.CommandReceipt{}, controlErr
		}
		if selected {
			control = externalControl
		}
	}
	receipt, err := bound.Submit(ctx, agentruntime.Command{Kind: command.Kind, CommandID: command.CommandID, OperationID: command.OperationID, TargetCommandID: command.TargetCommandID, Reason: command.Reason, Input: command.Input}, emit)
	if err != nil || control == nil {
		return receipt, err
	}
	return receipt, settleBoundAbortedGameInput(ctx, control, a.interactiveStore(), target.info.StoryID, target.info.BranchID, command.CommandID)
}

func (a *App) activeAgentCommandTarget(storyID, branchID string) (interactiveAgentCommandTarget, error) {
	if a == nil {
		return interactiveAgentCommandTarget{}, ErrNoWorkspace
	}
	storyID, branchID = strings.TrimSpace(storyID), strings.TrimSpace(branchID)
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.workspaceTransition {
		return interactiveAgentCommandTarget{}, ErrWorkspaceTransition
	}
	if a.workspace == "" || a.executionRuntime == nil || a.interactive == nil {
		return interactiveAgentCommandTarget{}, ErrNoWorkspace
	}
	run := a.activeInteractiveRun
	if run == nil || run.task == nil || run.task.Finished() || run.info.Workspace != a.workspace || storyID == "" || run.info.StoryID != storyID || (branchID != "" && run.info.BranchID != branchID) {
		return interactiveAgentCommandTarget{}, ErrNoActiveAgentOperation
	}
	return interactiveAgentCommandTarget{task: run.task, info: run.info, executionRuntime: a.executionRuntime}, nil
}

func (a *App) confirmActiveAgentCommandTarget(expected interactiveAgentCommandTarget) error {
	current, err := a.activeAgentCommandTarget(expected.info.StoryID, expected.info.BranchID)
	if err != nil {
		return err
	}
	if current.task != expected.task || current.executionRuntime != expected.executionRuntime || current.info.Workspace != expected.info.Workspace {
		return ErrAgentContextChanged
	}
	return nil
}

// ResolveInteractiveAsk uses the exact Story branch binding even while its
// display task is closed. Answering never resumes the underlying Agent Run.
func (a *App) ResolveInteractiveAsk(ctx context.Context, storyID, branchID, askID, status string, answers []AgentAskAnswer, cancelReason string) (AgentAskResolution, error) {
	if a == nil {
		return AgentAskResolution{}, ErrNoWorkspace
	}
	a.mu.RLock()
	workspace := a.workspace
	a.mu.RUnlock()
	operation, err := a.acquireWorkspaceOperation(ctx, workspace, true)
	if err != nil {
		return AgentAskResolution{}, err
	}
	defer operation.Release()
	a.mu.RLock()
	store, runtime, projectID := a.interactive, a.executionRuntime, ""
	if a.cfg != nil {
		projectID = a.cfg.ProjectID
	}
	a.mu.RUnlock()
	if store == nil || runtime == nil {
		return AgentAskResolution{}, ErrNoWorkspace
	}
	storyID = strings.TrimSpace(storyID)
	if branchID, err = resolveInteractiveProjectionBranch(store, storyID, strings.TrimSpace(branchID)); err != nil {
		return AgentAskResolution{}, err
	}
	return runtime.ResolveAsk(operation.Context(), agentrun.Options{
		AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: projectID,
		Workspace: workspace, StoryID: storyID, BranchID: branchID, Mode: "interactive",
	}, askID, status, answers, cancelReason)
}

// AbandonInteractiveInterruption is an explicit user operation for a detached CLI draft.
func (a *App) AbandonInteractiveInterruption(ctx context.Context, storyID, branchID, interruptionID string) error {
	if a == nil {
		return ErrNoWorkspace
	}
	storyID, branchID, interruptionID = strings.TrimSpace(storyID), strings.TrimSpace(branchID), strings.TrimSpace(interruptionID)
	if storyID == "" || interruptionID == "" {
		return ErrAgentContextChanged
	}
	a.interactiveAdmission.Lock()
	defer a.interactiveAdmission.Unlock()

	binding := ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: a.ProjectID(), StoryID: storyID, BranchID: branchID}
	store, runtimeCfg, err := a.interactiveConversationRuntime(binding)
	if err != nil {
		return err
	}
	_, options, err := a.interactiveSessionRuntime(binding)
	if err != nil {
		return err
	}
	a.mu.RLock()
	task := interactiveTaskForScopeLocked(a, runtimeCfg.Workspace, options.StoryID, options.BranchID)
	a.mu.RUnlock()
	if task != nil && !task.Finished() {
		return ErrAgentOperationActive
	}
	pending, err := interactiveapp.ExternalTurnInterruption(store, storyID, options.BranchID)
	if err != nil || pending == nil {
		return err
	}
	if pending.ID != interruptionID {
		return ErrAgentContextChanged
	}
	controller, selected, err := a.externalController(options)
	if err != nil {
		return err
	}
	if !selected {
		return agentruntime.ErrOperationActive
	}
	status, err := controller.Status(ctx)
	if err != nil {
		return err
	}
	if status.Phase != agentrun.RunPhaseIdle {
		return agentruntime.ErrOperationActive
	}
	return store.AbandonPendingTurn(storyID, options.BranchID, pending.PlayerInputID)
}

func resolveGameResumeBinding(store *interactive.Store, storyID, branchID, resumeInterruptionID string) (agentrun.CommandID, error) {
	resumeInterruptionID = strings.TrimSpace(resumeInterruptionID)
	if resumeInterruptionID == "" {
		return "", nil
	}
	pending, err := interactiveapp.ExternalTurnInterruption(store, storyID, branchID)
	if err != nil {
		return "", err
	}
	if pending == nil || pending.ID != resumeInterruptionID {
		return "", errors.New("Game interruption changed before resume")
	}
	snapshot, err := store.Snapshot(storyID, branchID)
	if err != nil {
		return "", err
	}
	for _, input := range snapshot.PendingPlayerInputs {
		if input.ID == pending.PlayerInputID {
			return agentrun.CommandID(input.AgentCommandID), nil
		}
	}
	return "", errors.New("interrupted Game input is unavailable")
}

func (a *App) externalGameFactory(initial *interactiveAgentCycle, taskID string) agentruntime.ExternalCycleFactory {
	return func(ctx context.Context, input agentruntime.ExternalCycleInput, emit func(agentrun.Event), _ func(context.Context, *external.RuntimeSession) error) (agentruntime.ExternalCycle, error) {
		request, cycle := input.Request, initial
		var err error
		if input.Resume {
			pending, err := interactiveapp.ExternalTurnInterruption(initial.store, initial.storyID, initial.branchID)
			if err != nil {
				return nil, err
			}
			if pending != nil {
				request.ResumeInterruptionID = pending.ID
			}
		}
		if input.Resume || request.CommandID != initial.request.CommandID {
			cycle, err = a.prepareInteractiveAgentCycle(ctx, interactiveAgentCycleRequest{
				CommandID: request.CommandID, StoryID: initial.storyID, BranchID: initial.branchID, Message: request.Message,
				ResumeInterruptionID: request.ResumeInterruptionID, StyleScenes: request.StyleScenes, Locale: request.Locale,
				InputVisibility: request.InputVisibility, AttachedFiles: request.AttachedFiles, AttachmentIDs: request.AttachmentIDs,
				RegenerateFromTurnID: input.RegenerateFromTurnID,
			})
			if err != nil {
				return nil, err
			}
		}
		if cycle.externalAssembly == nil {
			return nil, errors.New("external Game selection changed during execution")
		}
		cycle.bindCommit(emit)
		state, err := agentruntime.GameState(cycle.options(taskID), cycle.store)
		if err != nil {
			return nil, err
		}
		plan, err := state.Plan(ctx)
		if err != nil {
			return nil, err
		}
		return interactiveapp.StartExternalTurn(ctx, interactiveapp.ExternalTurnConfig{
			Conversation: cycle.conversation, Request: cycle.request, Config: cycle.runtimeCfg, Assembly: *cycle.externalAssembly,
			BookService: cycle.bookService, Runtime: a.AgentEngines().ExternalRuntime(cycle.runtimeCfg), Emit: emit,
			Plan: plan, ObservePlan: state.ObservePlan, Guidance: input.Guidance, PrepareHistory: state.PrepareExternalHistory,
		})
	}
}

func settleBoundAbortedGameInput(ctx context.Context, control *agentruntime.ExternalController, store *interactive.Store, storyID, branchID, commandID string) error {
	abortedInputCommandID, err := control.AbortedInputCommandID(ctx, commandID)
	if err != nil || abortedInputCommandID == "" {
		return err
	}
	return settleAbortedExternalGameInput(store, storyID, branchID, abortedInputCommandID)
}

func settleRecoveredAbortedGameInput(ctx context.Context, control *agentruntime.ExternalController, store *interactive.Store, storyID, branchID string, action agentexecution.RuntimeRecoveryAction) error {
	abortedInputCommandID, err := control.AbortedRecoveryInputCommandID(ctx, action)
	if err != nil || abortedInputCommandID == "" {
		return err
	}
	return settleAbortedExternalGameInput(store, storyID, branchID, abortedInputCommandID)
}

func settleAbortedExternalGameInput(store *interactive.Store, storyID, branchID, commandID string) error {
	commandID = strings.TrimSpace(commandID)
	if commandID == "" {
		return nil
	}
	snapshot, err := store.Snapshot(storyID, branchID)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(commandID))
	cyclePrefix := "external-game-" + hex.EncodeToString(sum[:16])
	for _, input := range snapshot.PendingPlayerInputs {
		if input.AgentCommandID != commandID || input.AgentCycle != 1 {
			continue
		}
		if input.AgentOperationID != cyclePrefix && !strings.HasPrefix(input.AgentOperationID, cyclePrefix+".replace.") {
			continue
		}
		if err := store.AbandonPendingTurn(storyID, branchID, input.ID); err != nil {
			return err
		}
	}
	return nil
}
