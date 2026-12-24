package app

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"denova/config"
	"denova/internal/agents"
	agentattachment "denova/internal/agents/attachment"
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

const maxRememberedInteractiveStarts = 128

var (
	ErrNoActiveAgentOperation = appagentruntime.ErrNoActiveOperation
	ErrAgentCommandIDRequired = apptask.ErrCommandIDRequired
	ErrAgentCommandConflict   = apptask.ErrCommandConflict
)

// InteractiveAgentStartRequest is the caller-owned identity and bounded game
// payload for one root operation or cycle preparation.
type InteractiveAgentStartRequest struct {
	CommandID            string
	StoryID              string
	BranchID             string
	Message              string
	ResumeInterruptionID string
	StyleScenes          []string
	RegenerateFromTurnID string
	Locale               string
	InputVisibility      agentrun.InputVisibility
	AttachmentIDs        []string
	AttachedFiles        []agentschema.Attachment
}

type interactiveStartIdentity struct {
	request     InteractiveAgentStartRequest
	projectID   string
	workspace   string
	fingerprint string
	chatRequest agentchat.ChatRequest
}

// InteractiveTaskInfo identifies the game-mode turn owned by a background task.
type InteractiveTaskInfo struct {
	TaskID               string
	CommandID            string
	ProjectID            string
	Workspace            string
	StoryID              string
	BranchID             string
	Message              string
	RegenerateFromTurnID string
	Attachments          []agentschema.Attachment
}

type interactiveTaskRun struct {
	task            *apptask.Task
	info            InteractiveTaskInfo
	recovery        *agentexecution.RecoveryObservation
	recoveryActions map[string]agentrun.CommandReceipt
}

// InteractiveAgentCommand targets one exact game operation.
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

type interactiveStructuralFence struct {
	projectID           string
	workspace           string
	workspaceGeneration uint64
	store               *interactive.Store
	chat                *agentexecution.Runtime
	storyID             string
	branchID            string
	task                *apptask.Task
}

func (id interactiveStartIdentity) startIdentity() apptask.StartIdentity {
	return apptask.StartIdentity{
		CommandID: id.request.CommandID, Scope: id.projectID,
		SessionID: id.request.StoryID + "/" + id.request.BranchID, Fingerprint: id.fingerprint,
	}
}

func (id interactiveStartIdentity) taskInfo(taskID string) InteractiveTaskInfo {
	msg := id.request.Message
	if id.request.InputVisibility == agentrun.InputModelOnly {
		msg = ""
	}
	return InteractiveTaskInfo{
		TaskID: strings.TrimSpace(taskID), CommandID: id.request.CommandID,
		ProjectID: id.projectID, Workspace: id.workspace, StoryID: id.request.StoryID,
		BranchID: id.request.BranchID, Message: msg,
		RegenerateFromTurnID: id.request.RegenerateFromTurnID,
		Attachments:          attachmentDescriptors(id.request.AttachedFiles),
	}
}

func (a *App) resolveInteractiveStart(req InteractiveAgentStartRequest) (interactiveStartIdentity, error) {
	req.CommandID, req.StoryID, req.BranchID = strings.TrimSpace(req.CommandID), strings.TrimSpace(req.StoryID), strings.TrimSpace(req.BranchID)
	req.Message, req.ResumeInterruptionID = strings.TrimSpace(req.Message), strings.TrimSpace(req.ResumeInterruptionID)
	req.RegenerateFromTurnID, req.Locale = strings.TrimSpace(req.RegenerateFromTurnID), strings.TrimSpace(req.Locale)
	if req.InputVisibility != agentrun.InputModelOnly {
		req.InputVisibility = agentrun.InputVisible
	}
	scenes := make([]string, 0, len(req.StyleScenes))
	for _, s := range req.StyleScenes {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(scenes, s) {
			scenes = append(scenes, s)
		}
	}
	req.StyleScenes = scenes
	if req.CommandID == "" {
		return interactiveStartIdentity{}, ErrAgentCommandIDRequired
	}
	if err := agentrun.ValidateCommandID(req.CommandID); err != nil {
		return interactiveStartIdentity{}, err
	}
	if req.StoryID == "" || req.Message == "" && len(req.AttachedFiles) == 0 {
		return interactiveStartIdentity{}, fmt.Errorf("interactive story and message are required")
	}
	if a == nil {
		return interactiveStartIdentity{}, ErrNoWorkspace
	}
	ws, projectID, store, _ := a.workspaceRuntimeSnapshot()
	if projectID == "" || ws == "" || store == nil {
		return interactiveStartIdentity{}, ErrNoWorkspace
	}
	branchID, err := resolveInteractiveProjectionBranch(store, req.StoryID, req.BranchID)
	if err != nil {
		return interactiveStartIdentity{}, err
	}
	req.BranchID = branchID
	chatReq := agentchat.CaptureChatRequestCallerInput(agentchat.ChatRequest{
		CommandID: req.CommandID, Message: req.Message, ResumeInterruptionID: req.ResumeInterruptionID,
		AttachmentIDs: slices.Clone(req.AttachmentIDs), AttachedFiles: slices.Clone(req.AttachedFiles),
		StyleScenes: slices.Clone(req.StyleScenes), Locale: req.Locale, InputVisibility: req.InputVisibility,
	})
	if req.ResumeInterruptionID != "" {
		var pendingInt *session.Interruption
		if pending, err := interactiveapp.ExternalTurnInterruption(store, req.StoryID, branchID); err != nil {
			return interactiveStartIdentity{}, err
		} else if pending != nil {
			pendingInt = &session.Interruption{
				ID: pending.ID, Status: session.InterruptionPending,
				UserMessage: pending.UserMessage, AssistantContent: pending.AssistantContent, Reason: pending.Reason,
			}
		}
		if _, err := agentchat.ResolveRequestedInterruption(chatReq, pendingInt); err != nil {
			return interactiveStartIdentity{}, err
		}
	}
	encoded, _ := json.Marshal(struct {
		ProjectID            string `json:"project_id"`
		StoryID              string `json:"story_id"`
		BranchID             string `json:"branch_id"`
		RegenerateFromTurnID string `json:"regenerate_from_turn_id"`
		Request              string `json:"request"`
	}{projectID, req.StoryID, req.BranchID, req.RegenerateFromTurnID, agentexecution.RequestSemanticFingerprint(chatReq)})
	sum := sha256.Sum256(encoded)
	return interactiveStartIdentity{request: req, projectID: projectID, workspace: ws, fingerprint: hex.EncodeToString(sum[:]), chatRequest: chatReq}, nil
}

// ActiveInteractiveTaskFor returns the reconnectable task only when the
// current workspace, story, and branch all match the request.
func (a *App) ActiveInteractiveTaskFor(storyID, branchID string) (*apptask.Task, InteractiveTaskInfo) {
	if a == nil {
		return nil, InteractiveTaskInfo{}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return activeInteractiveTaskLocked(a, strings.TrimSpace(storyID), strings.TrimSpace(branchID))
}

func (a *App) MaterializeInteractiveAttachments(storyID, commandID string, req *agentchat.ChatRequest) error {
	if req == nil || len(req.AttachmentUploads) == 0 {
		return nil
	}
	ws, _, store, _ := a.workspaceRuntimeSnapshot()
	if ws == "" || strings.TrimSpace(storyID) == "" || store == nil {
		return ErrNoWorkspace
	}
	if _, err := store.Snapshot(storyID, ""); err != nil {
		return err
	}
	_, layout, err := a.resolveProjectByWorkspace(ws)
	if err != nil {
		return err
	}
	files, err := agentattachment.Materialize(layout.StoreRoot, agentattachment.StoryScope(storyID), commandID, req.AttachmentUploads)
	if err != nil {
		return fmt.Errorf("materialize chat attachments: %w", err)
	}
	req.AttachmentUploads, req.AttachedFiles, req.AttachmentIDs = nil, slices.Clone(files), make([]string, len(files))
	for i, f := range files {
		req.AttachmentIDs[i] = f.ID
	}
	return nil
}

func attachmentDescriptors(files []agentschema.Attachment) []agentschema.Attachment {
	out := slices.Clone(files)
	for i := range out {
		out[i].Path, out[i].SHA256 = "", ""
	}
	return out
}

func redactInteractiveSnapshotAttachmentPaths(snap *interactive.Snapshot) {
	if snap == nil {
		return
	}
	for i := range snap.Turns {
		snap.Turns[i].Attachments = attachmentDescriptors(snap.Turns[i].Attachments)
	}
	for i := range snap.PendingPlayerInputs {
		snap.PendingPlayerInputs[i].Attachments = attachmentDescriptors(snap.PendingPlayerInputs[i].Attachments)
	}
	if snap.CurrentTurn != nil {
		snap.CurrentTurn = new(*snap.CurrentTurn)
		snap.CurrentTurn.Attachments = attachmentDescriptors(snap.CurrentTurn.Attachments)
	}
}

func (a *App) drainInteractiveBinding(ctx context.Context, storyID, branchID string) (interactiveStructuralFence, error) {
	if a == nil {
		return interactiveStructuralFence{}, ErrNoWorkspace
	}
	if ctx == nil {
		ctx = context.Background()
	}
	storyID, branchID = strings.TrimSpace(storyID), strings.TrimSpace(branchID)
	if storyID == "" {
		return interactiveStructuralFence{}, fmt.Errorf("story id is required")
	}
	a.mu.RLock()
	if a.interactive == nil {
		a.mu.RUnlock()
		return interactiveStructuralFence{}, ErrNoWorkspace
	}
	fence := interactiveStructuralFence{
		workspace: a.workspace, workspaceGeneration: a.workspaceGeneration,
		store: a.interactive, chat: a.executionRuntime, storyID: storyID, branchID: branchID,
		task: interactiveTaskForScopeLocked(a, a.workspace, storyID, branchID),
	}
	if a.cfg != nil {
		fence.projectID = strings.TrimSpace(a.cfg.ProjectID)
	}
	a.mu.RUnlock()
	if err := appagentruntime.AbortAndWait(ctx, fence.task); err != nil {
		return interactiveStructuralFence{}, err
	}
	if err := appagentruntime.CloseBindings(fence.chat, func(chat *agentexecution.Runtime) error {
		return chat.CloseStoryBindings(ctx, fence.projectID, storyID, branchID)
	}); err != nil {
		return interactiveStructuralFence{}, err
	}
	return fence, nil
}

func interactiveTaskForScopeLocked(a *App, ws, storyID, branchID string) *apptask.Task {
	task, info := activeInteractiveTaskLocked(a, storyID, branchID)
	if task == nil || task.Finished() || info.Workspace != ws || storyID == "" {
		return nil
	}
	return task
}

func (a *App) interactiveRunActiveLocked() bool {
	return a.activeInteractiveRun != nil && a.activeInteractiveRun.task != nil && !a.activeInteractiveRun.task.Finished()
}

func (f interactiveStructuralFence) validateLocked(a *App) error {
	if a == nil || a.workspace != f.workspace || a.workspaceGeneration != f.workspaceGeneration || a.interactive != f.store || a.executionRuntime != f.chat {
		return ErrAgentContextChanged
	}
	if interactiveTaskForScopeLocked(a, f.workspace, f.storyID, f.branchID) != nil {
		return ErrAgentOperationActive
	}
	return nil
}

func (a *App) admitInteractiveTask(ctx context.Context, ws string, checkLocked func() error, buildRun func(*apptask.Task) *interactiveTaskRun) (*apptask.Task, *interactiveTaskRun, error) {
	var run *interactiveTaskRun
	task, err := apptask.NewDeferredWithContext(ctx, func(task *apptask.Task) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if err := checkLocked(); err != nil {
			return err
		}
		if err := a.registerWorkspaceTaskLocked(task, ws, true); err != nil {
			return err
		}
		run = buildRun(task)
		a.activeInteractiveRun = run
		return nil
	})
	return task, run, err
}

func (a *App) checkInteractiveStartLocked(ws string, cycle *interactiveAgentCycle) error {
	if a.workspaceTransition {
		return ErrWorkspaceTransition
	}
	if a.workspace != ws || (cycle != nil && (a.interactive != cycle.store || a.bookState != cycle.state || a.executionRuntime != cycle.executionRuntime)) {
		return ErrAgentContextChanged
	}
	if a.interactiveRunActiveLocked() {
		return ErrAgentOperationActive
	}
	return nil
}

func (a *App) StartInteractiveTaskWithError(ctx context.Context, request InteractiveAgentStartRequest) (*apptask.Task, error) {
	a.interactiveAdmission.Lock()
	defer a.interactiveAdmission.Unlock()
	id, err := a.resolveInteractiveStart(request)
	if err != nil {
		return nil, err
	}
	if replay, ok, err := a.interactiveStarts.Replay(id.startIdentity()); err != nil || ok {
		return replay, err
	}
	a.mu.RLock()
	ready, ws := a.interactive != nil && a.bookState != nil && a.cfg != nil && a.executionRuntime != nil, a.workspace
	a.mu.RUnlock()
	if !ready {
		slog.InfoContext(ctx, "[interactive-agent-task] Cannot start task without a selected workspace")
		return nil, ErrNoWorkspace
	}
	if ws != id.workspace {
		return nil, ErrAgentContextChanged
	}
	op, err := a.acquireWorkspaceOperation(ctx, id.workspace, true)
	if err != nil {
		return nil, err
	}
	defer op.Release()
	ctx = op.Context()

	a.mu.RLock()
	err = a.checkInteractiveStartLocked(id.workspace, nil)
	a.mu.RUnlock()
	if err != nil {
		return nil, err
	}

	cycle, err := a.prepareInteractiveAgentCycle(ctx, id.request)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[interactive-agent-task] prepare cycle failed command_id=%s story_id=%s branch_id=%s err=%v", id.request.CommandID, id.request.StoryID, id.request.BranchID, err))
		return nil, err
	}
	if cycle.workspace != id.workspace || cycle.storyID != id.request.StoryID || cycle.branchID != id.request.BranchID {
		return nil, ErrAgentContextChanged
	}
	rules := cycle.request.StyleRules
	cycle.request = id.chatRequest
	cycle.request.StyleRules = rules

	task, _, err := a.admitInteractiveTask(ctx, cycle.workspace, func() error {
		return a.checkInteractiveStartLocked(cycle.workspace, cycle)
	}, func(task *apptask.Task) *interactiveTaskRun {
		return &interactiveTaskRun{task: task, info: id.taskInfo(task.ID())}
	})
	if err != nil {
		return nil, err
	}
	cycle.bindCommit(task.Emit)
	options := cycle.options(task.ID())
	options.TurnID = id.request.RegenerateFromTurnID
	acceptCtx, releaseAcceptance := apptask.AcceptanceContext(ctx, task)
	var accepted interface {
		Wait(context.Context) agentrun.Outcome
	}
	if cycle.externalAssembly != nil {
		accepted, err = a.startExternalGameCycle(acceptCtx, cycle, options, task, id.request.RegenerateFromTurnID)
	} else {
		execCycle := cycle.executionCycle(task.ID())
		execCycle.Options = options
		accepted, err = cycle.executionRuntime.Start(acceptCtx, agentexecution.StartRequest{Cycle: execCycle, Emit: task.Emit})
	}
	releaseAcceptance()
	if err != nil {
		rollbackInteractiveAttachTask(a, task, err)
		return nil, err
	}
	if err := task.Start(func(ctx context.Context, task *apptask.Task, _ func(agentrun.Event)) {
		defer a.unregisterWorkspaceTask(task)
		usageRun := a.Analytics().BeginRun(analytics.Game, analyticsEngine(cycle.runtimeCfg), analytics.User)
		slog.InfoContext(ctx, fmt.Sprintf("[interactive-agent-task] run begin id=%s command_id=%s story_id=%s branch_id=%s rewind_turn_id=%s message_len=%d style_scenes=%d", task.ID(), id.request.CommandID, cycle.storyID, cycle.branchID, id.request.RegenerateFromTurnID, len(id.request.Message), len(id.request.StyleScenes)))
		outcome := accepted.Wait(ctx)
		finishAnalyticsRun(usageRun, outcome)
		slog.InfoContext(ctx, fmt.Sprintf("[interactive-agent-task] run end id=%s command_id=%s outcome=%s status=%s", task.ID(), id.request.CommandID, outcome.Status, task.Status()))
	}); err != nil {
		task.Abort()
		_ = accepted.Wait(task.Context())
		task.Finish()
		clearActiveInteractiveTask(a, task)
		return nil, err
	}
	if err := a.interactiveStarts.Remember(apptask.StartRecord{Identity: id.startIdentity(), Task: task}); err != nil {
		return nil, err
	}
	return task, nil
}

func (a *App) externalGameController(options agentrun.Options, store *interactive.Store) (agentruntime.ProductState, *agentruntime.ExternalController, error) {
	state, err := agentruntime.GameState(options, store)
	if err != nil {
		return agentruntime.ProductState{}, nil, err
	}
	control, err := a.AgentEngines().ExternalControl(options, state)
	return state, control, err
}

func (a *App) startExternalGameCycle(ctx context.Context, cycle *interactiveAgentCycle, options agentrun.Options, task *apptask.Task, regenTurnID string) (*agentruntime.ExternalRun, error) {
	_, control, err := a.externalGameController(options, cycle.store)
	if err != nil {
		return nil, err
	}
	var boundCommandID agentrun.CommandID
	if _, found, err := control.Receipt(ctx, cycle.request.CommandID); err != nil {
		return nil, err
	} else if !found {
		if boundCommandID, err = resolveGameResumeBinding(cycle.store, cycle.storyID, cycle.branchID, cycle.request.ResumeInterruptionID); err != nil {
			return nil, err
		}
	}
	return control.Start(ctx, agentruntime.ExternalCycleInput{
		Request: cycle.request, RegenerateFromTurnID: regenTurnID, BoundCommandID: boundCommandID,
	}, a.externalGameFactory(cycle, task.ID()), task.Emit)
}

func (a *App) AnalyzeInteractiveContext(storyID, branchID, message string, styleScenes []string, locale string) (agentchat.ContextAnalysis, error) {
	op, err := a.acquireWorkspaceOperation(context.Background(), a.Workspace(), true)
	if err != nil {
		return agentchat.ContextAnalysis{}, err
	}
	defer op.Release()
	ctx := op.Context()
	cycle, err := a.prepareInteractiveAgentCycle(ctx, InteractiveAgentStartRequest{
		StoryID: storyID, BranchID: branchID, Message: message, StyleScenes: slices.Clone(styleScenes), Locale: locale,
	})
	if err != nil {
		return agentchat.ContextAnalysis{}, err
	}
	if cycle.externalAssembly != nil {
		return agentchat.ContextAnalysis{}, conversationconfig.ErrRuntimeCapabilityUnsupported
	}
	inspection, err := cycle.executionRuntime.Inspect(ctx, cycle.executionCycle(""))
	if err != nil {
		return agentchat.ContextAnalysis{}, err
	}
	return agentchat.BuildInteractiveInspectedContextAnalysis(&cycle.runtimeCfg, cycle.systemPrompt, inspection)
}

func (a *App) CompactInteractiveContextCommand(ctx context.Context, storyID, branchID, requestedCommandID string) (agentcompaction.Result, error) {
	fence, prepared, cmdID, release, err := a.prepareInteractiveCompaction(ctx, storyID, branchID, "game-compact", requestedCommandID)
	if err != nil {
		return agentcompaction.Result{}, err
	}
	defer release()
	if prepared.externalAssembly != nil {
		state, control, err := a.externalGameController(prepared.options(""), prepared.store)
		if err != nil {
			return agentcompaction.Result{}, err
		}
		return control.Maintain(ctx, cmdID, func() (agentcompaction.Result, error) {
			return interactiveapp.CompactExternal(ctx, interactiveapp.ExternalTurnConfig{
				Conversation: prepared.conversation, Request: prepared.request, Config: prepared.runtimeCfg,
				Assembly: *prepared.externalAssembly, BookService: prepared.bookService,
				Runtime: a.AgentEngines().ExternalRuntime(prepared.runtimeCfg), PrepareHistory: state.PrepareExternalHistory,
			})
		})
	}
	result, err := fence.chat.ExecuteStructuralOperation(ctx, prepared.executionCycle(""), agentstructural.Spec{
		CommandID: cmdID, Action: agentstructural.Compact, Ref: agentrun.ContextCompactionRef{Force: true},
	})
	if err != nil {
		return result.Compaction, err
	}
	if !result.Compaction.Triggered {
		return result.Compaction, fmt.Errorf("没有可压缩的互动上下文 / No interactive context is available for compaction")
	}
	slog.InfoContext(ctx, "[interactive-agent] manual Agent Session compaction completed",
		"workspace", fence.workspace, "story_id", storyID, "branch_id", prepared.branchID,
		"revision", result.Compaction.Revision, "source_messages", result.Compaction.SourceMessageCount)
	return result.Compaction, nil
}

func (a *App) RemoveInteractiveContextCompactionCommand(ctx context.Context, storyID, branchID, requestedCommandID string) (bool, error) {
	fence, prepared, cmdID, release, err := a.prepareInteractiveCompaction(ctx, storyID, branchID, "game-remove-compaction", requestedCommandID)
	if err != nil {
		return false, err
	}
	defer release()
	if prepared.runtimeCfg.ProjectID != fence.projectID || prepared.workspace != fence.workspace ||
		prepared.storyID != storyID || prepared.branchID != fence.branchID || prepared.executionRuntime != fence.chat {
		return false, ErrAgentContextChanged
	}
	result, err := fence.chat.ExecuteStructuralOperation(ctx, prepared.executionCycle(""), agentstructural.Spec{CommandID: cmdID, Action: agentstructural.Remove})
	return result.Removed, err
}

func (a *App) prepareInteractiveCompaction(ctx context.Context, storyID, branchID, actionPrefix, requestedCommandID string) (interactiveStructuralFence, *interactiveAgentCycle, string, func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	a.interactiveAdmission.Lock()
	fail := func(err error) (interactiveStructuralFence, *interactiveAgentCycle, string, func(), error) {
		a.interactiveAdmission.Unlock()
		return interactiveStructuralFence{}, nil, "", nil, err
	}
	store, err := a.requireInteractiveStore()
	if err != nil {
		return fail(err)
	}
	storyCtx, err := store.StoryContext(storyID, branchID)
	if err != nil {
		return fail(err)
	}
	branchID = storyCtx.Snapshot.BranchID
	fence, err := a.drainInteractiveBinding(ctx, storyID, branchID)
	if err != nil {
		return fail(err)
	}
	if storyCtx, err = store.StoryContext(storyID, branchID); err != nil {
		return fail(err)
	}
	cmdID, err := compactionapp.ResolveCommandID(requestedCommandID, agentstructural.CommandID(actionPrefix, fence.workspace, storyID, branchID, storyCtx.Meta.Branches[branchID].Head))
	if err != nil {
		return fail(err)
	}
	prepared, err := a.prepareInteractiveAgentCycle(ctx, InteractiveAgentStartRequest{StoryID: storyID, BranchID: branchID})
	if err != nil {
		return fail(err)
	}
	a.mu.RLock()
	err = fence.validateLocked(a)
	a.mu.RUnlock()
	if err != nil {
		return fail(err)
	}
	return fence, prepared, cmdID, a.interactiveAdmission.Unlock, nil
}

func (a *App) prepareInteractiveAgentCycle(ctx context.Context, req InteractiveAgentStartRequest) (*interactiveAgentCycle, error) {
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
		runtimeCfg: *a.cfg, workspace: strings.TrimSpace(a.workspace), storyID: strings.TrimSpace(req.StoryID),
	}
	a.mu.RUnlock()
	if cycle.workspace == "" || cycle.storyID == "" {
		return nil, ErrNoWorkspace
	}
	cycle.runtimeCfg.Workspace, cycle.novaDir = cycle.workspace, cycle.runtimeCfg.DataDir()

	if layered, err := config.LoadLayeredWithStartupConfigAt(cycle.novaDir, cycle.workspace, config.ProjectConfigPath(cycle.runtimeCfg.ProjectStoreDir)); err == nil {
		appsettings.ApplyLayered(&cycle.runtimeCfg, layered)
		slog.InfoContext(ctx, fmt.Sprintf("[interactive-agent-cycle] loaded settings workspace=%s story_id=%s", cycle.workspace, cycle.storyID))
	} else {
		slog.ErrorContext(ctx, fmt.Sprintf("[interactive-agent-cycle] load settings failed workspace=%s story_id=%s err=%v", cycle.workspace, cycle.storyID, err))
	}
	appsettings.ApplyLocale(&cycle.runtimeCfg, req.Locale)

	canonicalCtx, err := cycle.store.StoryContext(cycle.storyID, strings.TrimSpace(req.BranchID))
	if err != nil {
		return nil, err
	}
	cycle.branchID = strings.TrimSpace(canonicalCtx.Snapshot.BranchID)
	branch, ok := canonicalCtx.Meta.Branches[cycle.branchID]
	if !ok {
		return nil, fmt.Errorf("interactive branch metadata is missing: %s", cycle.branchID)
	}
	expectedHead, storyCtx := branch.Head, canonicalCtx
	regenTurnID := strings.TrimSpace(req.RegenerateFromTurnID)
	if req.ResumeInterruptionID != "" {
		if target, err := interactiveapp.ExternalTurnReplacement(cycle.store, cycle.storyID, cycle.branchID, req.ResumeInterruptionID); err != nil {
			return nil, err
		} else if target != "" {
			regenTurnID = target
		}
	}
	if regenTurnID != "" {
		if storyCtx, err = cycle.store.StoryContextAtTurnParent(cycle.storyID, cycle.branchID, regenTurnID); err != nil {
			return nil, err
		}
	}
	cycle.storyContext = storyCtx
	if _, err := interactiveapp.ApplyConversationConfig(cycle.store, &cycle.runtimeCfg, cycle.storyID, cycle.branchID); err != nil {
		return nil, err
	}
	if req.ResumeInterruptionID != "" && cycle.runtimeCfg.ActiveAgentRuntime != nil && cycle.runtimeCfg.ActiveAgentRuntime.Kind != config.RuntimeNative {
		pending, err := interactiveapp.ExternalTurnInterruption(cycle.store, cycle.storyID, cycle.branchID)
		if err != nil {
			return nil, err
		}
		if pending != nil && slices.ContainsFunc(canonicalCtx.Snapshot.PendingPlayerInputs, func(in interactive.PlayerInputAcceptedEvent) bool {
			return in.ID == pending.PlayerInputID && in.ContextOnly
		}) {
			req.InputVisibility = agentrun.InputModelOnly
		}
	}

	teller := interactiveapp.LoadStoryTeller(cycle.novaDir, storyCtx.Meta)
	cycle.runtimeCfg.InteractiveReplyTargetChars = storyCtx.Meta.ReplyTargetChars
	styleRules := appagentruntime.StyleRules(cycle.novaDir, teller.StyleRefs, teller.StyleRules)
	cycle.tellerInput = interactiveapp.StoryTellerSystemInput(teller, styleRules)
	cycle.tellerInput.ChoiceCount = storyCtx.Meta.ChoiceCount
	storyRuntime := interactiveapp.LoadStoryRuntimeForMeta(cycle.novaDir, storyCtx.Meta)
	if storyCtx.Meta.PlanningMode == interactive.StoryPlanningModeEnabled {
		tpl := interactiveapp.LoadGamePlanningTemplateForMeta(cycle.novaDir, storyCtx.Meta)
		cycle.tellerInput.PlanningGuide = interactive.GamePlanningGuideMarkdown(tpl, storyRuntime.EventPackages, interactiveapp.StoryRuntimeContextMaxBytes)
	}
	cycle.request = agentchat.ChatRequest{
		CommandID: req.CommandID, Message: strings.TrimSpace(req.Message), ResumeInterruptionID: strings.TrimSpace(req.ResumeInterruptionID),
		StyleScenes: slices.Clone(req.StyleScenes), AttachmentIDs: slices.Clone(req.AttachmentIDs),
		AttachedFiles: slices.Clone(req.AttachedFiles), StyleRules: styleRules, Locale: strings.TrimSpace(req.Locale),
		InputVisibility: req.InputVisibility,
	}
	isFirstTurn := interactiveapp.SnapshotTurnCount(storyCtx.Snapshot) == 0
	requireProtag := req.InputVisibility == agentrun.InputModelOnly && storyCtx.Meta.Protagonist.Mode == interactive.StoryProtagonistModeDefault && isFirstTurn
	cycle.conversation = interactiveapp.NewConversation(
		cycle.store, cycle.novaDir, cycle.workspace, cycle.storyID, cycle.branchID,
		cycle.request.Message, cycle.runtimeCfg.InteractiveReplyTargetChars, &cycle.runtimeCfg,
	).WithCycleStoryConfig(storyCtx.Meta).WithInputVisibility(cycle.request.InputVisibility).WithBaseParentID(expectedHead).WithRegenerateTarget(regenTurnID).WithExecutionParentPinning().WithOpeningStateSchema(storyCtx).WithRequiredProtagonistSelection(requireProtag)

	toolCtx := agentinteractive.InteractiveStoryToolContext{
		Store: cycle.store, PresentationSelectedByHost: cycle.conversation.PresentationSelectedByHost(),
		StoryID: cycle.storyID, BranchID: cycle.branchID, SubmitTurnResult: cycle.conversation.SubmitTurnResult,
		TurnResultReady: cycle.conversation.InteractiveNarrativeReady, LoadNarrativeCandidate: cycle.conversation.LoadAgentNarrativeCandidate,
	}
	if interactive.StoryStateSchemaPolicyUsesOpeningGameAgent(storyCtx.Meta.StateSchemaPolicy) &&
		storyCtx.Meta.StateSchemaInitialization != nil &&
		storyCtx.Meta.StateSchemaInitialization.Status == interactive.StateSchemaInitializationWaitingOpening && isFirstTurn {
		toolCtx.SubmitStateSchemaBatch = cycle.conversation.SubmitOpeningStateSchemaBatch
	}
	if !storyRuntime.ModuleRefs.RuleSystemDisabled && len(storyRuntime.TRPGSystem.RuleTemplates) > 0 {
		toolCtx.PrepareTurn = cycle.conversation.PrepareInteractiveTurn
	}
	if requireProtag {
		toolCtx.SelectProtagonist = cycle.selectStoryProtagonist
	}
	agentHost, err := a.AgentHostCapabilities(ctx, &cycle.runtimeCfg, config.AgentKindInteractiveStory)
	if err != nil {
		return nil, err
	}
	if cycle.runtimeCfg.ActiveAgentRuntime != nil && cycle.runtimeCfg.ActiveAgentRuntime.Kind != config.RuntimeNative {
		assembly, err := agents.BuildExternalGameAssembly(ctx, &cycle.runtimeCfg, cycle.state, cycle.tellerInput, agentHost, toolCtx)
		if err != nil {
			return nil, err
		}
		cycle.externalAssembly, cycle.systemPrompt = &assembly, assembly.Composition
	} else {
		built, err := appagentruntime.BuildInteractiveAgent(ctx, &cycle.runtimeCfg, cycle.state, cycle.tellerInput, agentHost, toolCtx)
		if err != nil {
			return nil, fmt.Errorf("build interactive story runner: %w", err)
		}
		cycle.definition, cycle.systemPrompt = built.Definition, built.Composition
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

func (c *interactiveAgentCycle) executionCycle(taskID string) agentexecution.Cycle {
	return agentexecution.Cycle{
		Definition: c.definition, Conversation: c.conversation, BookService: c.bookService,
		Request: c.request, Options: c.options(taskID),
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
	fail := func(step, userMsg string, err error) (interactive.StoryProtagonist, error) {
		slog.ErrorContext(ctx, fmt.Sprintf("[interactive-agent] %s failed story_id=%s branch_id=%s lore_item_id=%s err=%v", step, c.storyID, c.branchID, loreItemID, err))
		return interactive.StoryProtagonist{}, errors.New(userMsg)
	}
	pinHead := func(sc interactive.StoryContext) {
		if b, ok := sc.Meta.Branches[sc.Snapshot.BranchID]; ok && c.conversation != nil {
			c.conversation.WithBaseParentID(b.Head)
		}
	}
	storyCtx, err := c.store.StoryContext(c.storyID, c.branchID)
	if err != nil {
		return fail("load story before protagonist selection", "the story context is unavailable; retry the same protagonist selection", err)
	}
	if storyCtx.Snapshot.TurnCount > 0 {
		return interactive.StoryProtagonist{}, errors.New("the protagonist cannot be selected after the first turn")
	}
	if storyCtx.Meta.Protagonist.Mode != interactive.StoryProtagonistModeDefault {
		if storyCtx.Meta.Protagonist.Mode == interactive.StoryProtagonistModeLore && storyCtx.Meta.Protagonist.SourceLoreItemID == loreItemID {
			pinHead(storyCtx)
			return storyCtx.Meta.Protagonist, nil
		}
		return interactive.StoryProtagonist{}, errors.New("the story protagonist is already resolved")
	}
	if err := ctx.Err(); err != nil {
		return interactive.StoryProtagonist{}, err
	}
	item, err := booklore.NewStore(c.workspace).ReadAny(loreItemID)
	if err != nil {
		return fail("read protagonist Lore item", "the selected Lore character is unavailable; choose an exact ID from the provided catalog", err)
	}
	selected, err := storyProtagonistSnapshotFromLoreItem(item)
	if err != nil {
		return fail("validate protagonist Lore item", "the selected Lore item must be an enabled character with a non-empty name", err)
	}
	updated, err := c.store.UpdateStory(c.storyID, interactive.UpdateStoryRequest{Protagonist: &selected})
	if err != nil {
		return fail("freeze protagonist snapshot", "the protagonist snapshot could not be frozen; retry the same lore_item_id", err)
	}
	refreshed, err := c.store.StoryContext(c.storyID, c.branchID)
	if err != nil {
		return fail("refresh story after protagonist selection", "the protagonist was selected but the story context could not refresh; retry the same lore_item_id", err)
	}
	pinHead(refreshed)
	slog.InfoContext(ctx, fmt.Sprintf("[interactive-agent] selected opening protagonist story_id=%s branch_id=%s lore_item_id=%s", c.storyID, c.branchID, selected.SourceLoreItemID))
	return updated.Protagonist, nil
}

func emitInteractiveTurnPersistedResult(store *interactive.Store, storyID string, conv *interactiveapp.Conversation, emit func(agentrun.Event)) (*interactive.Snapshot, error) {
	if store == nil || conv == nil || emit == nil {
		return nil, fmt.Errorf("interactive turn persistence projection is unavailable")
	}
	turn, _, ok := conv.LastTurnForState()
	if !ok || strings.TrimSpace(turn.ID) == "" {
		return nil, fmt.Errorf("interactive turn was not persisted")
	}
	snap, err := store.Snapshot(storyID, turn.BranchID)
	if err != nil {
		return nil, fmt.Errorf("load persisted interactive turn snapshot: %w", err)
	}
	persisted := turn
	if i := slices.IndexFunc(snap.Turns, func(st interactive.TurnEvent) bool { return st.ID == turn.ID }); i >= 0 {
		persisted = snap.Turns[i]
	}
	ev := InteractiveTurnPersistedEvent{
		StoryID: storyID, BranchID: snap.BranchID, TurnCount: snap.TurnCount, Turn: persisted,
		BranchPlan: snap.BranchPlan, State: snap.State, Graph: snap.Graph,
		Branches: snap.Graph.Branches, ContextCompaction: conv.AgentCompactionProjection(snap),
	}
	ev.Turn.Attachments = attachmentDescriptors(ev.Turn.Attachments)
	emit(agentrun.Event{Type: "interactive_turn_persisted", Data: ev})
	slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-agent-task] emitted persisted turn story_id=%s branch_id=%s turn_id=%s", storyID, snap.BranchID, persisted.ID))
	return &snap, nil
}

func (a *App) SubmitInteractiveAgentCommand(ctx context.Context, cmd InteractiveAgentCommand) (agentrun.CommandReceipt, error) {
	target, err := a.activeAgentCommandTarget(cmd.StoryID, cmd.BranchID)
	if errors.Is(err, ErrNoActiveAgentOperation) {
		view := a.InteractiveAgentActiveView(ctx, cmd.StoryID, cmd.BranchID)
		if view.RuntimeProjectionOK && (cmd.Kind == agentexecution.CommandCancelQueued || view.Runtime.Phase == agentrun.RunPhaseSuspended) {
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
	if cmd.Kind == agentexecution.CommandAbort {
		extControl, selected, controlErr := a.externalController(options)
		if controlErr != nil {
			return agentrun.CommandReceipt{}, controlErr
		}
		if selected {
			control = extControl
		}
	}
	receipt, err := bound.Submit(ctx, agentruntime.Command{
		Kind: cmd.Kind, CommandID: cmd.CommandID, OperationID: cmd.OperationID,
		TargetCommandID: cmd.TargetCommandID, Reason: cmd.Reason, Input: cmd.Input,
	}, emit)
	if err != nil || control == nil {
		return receipt, err
	}
	return receipt, settleBoundAbortedGameInput(ctx, control, a.interactiveStore(), target.info.StoryID, target.info.BranchID, cmd.CommandID)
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

func (a *App) ResolveInteractiveAsk(ctx context.Context, storyID, branchID, askID, status string, answers []AgentAskAnswer, cancelReason string) (AgentAskResolution, error) {
	if a == nil {
		return AgentAskResolution{}, ErrNoWorkspace
	}
	ws := a.Workspace()
	op, err := a.acquireWorkspaceOperation(ctx, ws, true)
	if err != nil {
		return AgentAskResolution{}, err
	}
	defer op.Release()
	_, projectID, store, rt := a.workspaceRuntimeSnapshot()
	if store == nil || rt == nil {
		return AgentAskResolution{}, ErrNoWorkspace
	}
	storyID = strings.TrimSpace(storyID)
	if branchID, err = resolveInteractiveProjectionBranch(store, storyID, strings.TrimSpace(branchID)); err != nil {
		return AgentAskResolution{}, err
	}
	return rt.ResolveAsk(op.Context(), agentrun.Options{
		AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: projectID,
		Workspace: ws, StoryID: storyID, BranchID: branchID, Mode: "interactive",
	}, askID, status, answers, cancelReason)
}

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
	_, options, err := a.interactiveSessionRuntime(ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: a.ProjectID(), StoryID: storyID, BranchID: branchID})
	if err != nil {
		return err
	}
	store, err := a.requireInteractiveStore()
	if err != nil {
		return err
	}
	a.mu.RLock()
	task := interactiveTaskForScopeLocked(a, options.Workspace, options.StoryID, options.BranchID)
	a.mu.RUnlock()
	if task != nil {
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
	if err != nil || !selected {
		return cmp.Or(err, agentruntime.ErrOperationActive)
	}
	if status, err := controller.Status(ctx); err != nil {
		return err
	} else if status.Phase != agentrun.RunPhaseIdle {
		return agentruntime.ErrOperationActive
	}
	return store.AbandonPendingTurn(storyID, options.BranchID, pending.PlayerInputID)
}

func resolveGameResumeBinding(store *interactive.Store, storyID, branchID, resumeID string) (agentrun.CommandID, error) {
	if resumeID = strings.TrimSpace(resumeID); resumeID == "" {
		return "", nil
	}
	pending, err := interactiveapp.ExternalTurnInterruption(store, storyID, branchID)
	if err != nil {
		return "", err
	}
	if pending == nil || pending.ID != resumeID {
		return "", errors.New("Game interruption changed before resume")
	}
	cmdID, err := pendingPlayerInputCommandID(store, storyID, branchID, pending.PlayerInputID)
	if err != nil {
		return "", err
	}
	if cmdID == "" {
		return "", errors.New("interrupted Game input is unavailable")
	}
	return agentrun.CommandID(cmdID), nil
}

func pendingPlayerInputCommandID(store *interactive.Store, storyID, branchID, inputID string) (string, error) {
	snap, err := store.Snapshot(storyID, branchID)
	if err != nil {
		return "", err
	}
	idx := slices.IndexFunc(snap.PendingPlayerInputs, func(in interactive.PlayerInputAcceptedEvent) bool { return in.ID == inputID })
	if idx < 0 {
		return "", nil
	}
	return snap.PendingPlayerInputs[idx].AgentCommandID, nil
}

func (a *App) externalGameFactory(initial *interactiveAgentCycle, taskID string) agentruntime.ExternalCycleFactory {
	return func(ctx context.Context, input agentruntime.ExternalCycleInput, emit func(agentrun.Event), _ func(context.Context, *external.RuntimeSession) error) (agentruntime.ExternalCycle, error) {
		req, cycle := input.Request, initial
		var err error
		if input.Resume {
			if pending, err := interactiveapp.ExternalTurnInterruption(initial.store, initial.storyID, initial.branchID); err != nil {
				return nil, err
			} else if pending != nil {
				req.ResumeInterruptionID = pending.ID
			}
		}
		if input.Resume || req.CommandID != initial.request.CommandID {
			cycle, err = a.prepareInteractiveAgentCycle(ctx, InteractiveAgentStartRequest{
				CommandID: req.CommandID, StoryID: initial.storyID, BranchID: initial.branchID, Message: req.Message,
				ResumeInterruptionID: req.ResumeInterruptionID, StyleScenes: req.StyleScenes, Locale: req.Locale,
				InputVisibility: req.InputVisibility, AttachedFiles: req.AttachedFiles, AttachmentIDs: req.AttachmentIDs,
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

func settleBoundAbortedGameInput(ctx context.Context, control *agentruntime.ExternalController, store *interactive.Store, storyID, branchID, cmdID string) error {
	abortedID, err := control.AbortedInputCommandID(ctx, cmdID)
	if err != nil || abortedID == "" {
		return err
	}
	return settleAbortedExternalGameInput(store, storyID, branchID, abortedID)
}

func settleRecoveredAbortedGameInput(ctx context.Context, control *agentruntime.ExternalController, store *interactive.Store, storyID, branchID string, action agentexecution.RuntimeRecoveryAction) error {
	abortedID, err := control.AbortedRecoveryInputCommandID(ctx, action)
	if err != nil || abortedID == "" {
		return err
	}
	return settleAbortedExternalGameInput(store, storyID, branchID, abortedID)
}

func settleAbortedExternalGameInput(store *interactive.Store, storyID, branchID, cmdID string) error {
	if cmdID = strings.TrimSpace(cmdID); cmdID == "" {
		return nil
	}
	snap, err := store.Snapshot(storyID, branchID)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(cmdID))
	prefix := "external-game-" + hex.EncodeToString(sum[:16])
	for _, in := range snap.PendingPlayerInputs {
		if in.AgentCommandID == cmdID && in.AgentCycle == 1 && (in.AgentOperationID == prefix || strings.HasPrefix(in.AgentOperationID, prefix+".replace.")) {
			if err := store.AbandonPendingTurn(storyID, branchID, in.ID); err != nil {
				return err
			}
		}
	}
	return nil
}
