package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	agentattachment "denova/internal/agents/attachment"
	agentchat "denova/internal/agents/chat"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	appagentruntime "denova/internal/app/agentruntime"
	interactiveapp "denova/internal/app/interactive"
	apptask "denova/internal/app/task"
	"denova/internal/interactive"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

const maxRememberedInteractiveStarts = 128

// InteractiveAgentStartRequest is the caller-owned identity and bounded game
// payload for one root operation. BranchID is resolved before fingerprinting.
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

func (id interactiveStartIdentity) startIdentity() apptask.StartIdentity {
	return apptask.StartIdentity{
		CommandID: id.request.CommandID, Scope: id.projectID,
		SessionID: id.request.StoryID + "/" + id.request.BranchID, Fingerprint: id.fingerprint,
	}
}

func (id interactiveStartIdentity) taskInfo(taskID string) InteractiveTaskInfo {
	displayMessage := id.request.Message
	if id.request.InputVisibility == agentrun.InputModelOnly {
		displayMessage = ""
	}
	return InteractiveTaskInfo{
		TaskID: strings.TrimSpace(taskID), CommandID: id.request.CommandID,
		ProjectID: id.projectID, Workspace: id.workspace, StoryID: id.request.StoryID,
		BranchID: id.request.BranchID, Message: displayMessage,
		RegenerateFromTurnID: id.request.RegenerateFromTurnID,
		Attachments:          attachmentDescriptors(id.request.AttachedFiles),
	}
}

func (a *App) resolveInteractiveStart(request InteractiveAgentStartRequest) (interactiveStartIdentity, error) {
	request.CommandID = strings.TrimSpace(request.CommandID)
	request.StoryID = strings.TrimSpace(request.StoryID)
	request.BranchID = strings.TrimSpace(request.BranchID)
	request.Message = strings.TrimSpace(request.Message)
	request.ResumeInterruptionID = strings.TrimSpace(request.ResumeInterruptionID)
	request.RegenerateFromTurnID = strings.TrimSpace(request.RegenerateFromTurnID)
	request.Locale = strings.TrimSpace(request.Locale)
	if request.InputVisibility != agentrun.InputModelOnly {
		request.InputVisibility = agentrun.InputVisible
	}
	request.StyleScenes = normalizeInteractiveStartStyleScenes(request.StyleScenes)
	if request.CommandID == "" {
		return interactiveStartIdentity{}, ErrAgentCommandIDRequired
	}
	if err := agentrun.ValidateCommandID(request.CommandID); err != nil {
		return interactiveStartIdentity{}, err
	}
	if request.StoryID == "" || request.Message == "" && len(request.AttachedFiles) == 0 {
		return interactiveStartIdentity{}, fmt.Errorf("interactive story and message are required")
	}
	if a == nil {
		return interactiveStartIdentity{}, ErrNoWorkspace
	}
	a.mu.RLock()
	workspace, projectID, store := strings.TrimSpace(a.workspace), "", a.interactive
	if a.cfg != nil {
		projectID = strings.TrimSpace(a.cfg.ProjectID)
	}
	a.mu.RUnlock()
	if projectID == "" || workspace == "" || store == nil {
		return interactiveStartIdentity{}, ErrNoWorkspace
	}
	branchID, err := resolveInteractiveProjectionBranch(store, request.StoryID, request.BranchID)
	if err != nil {
		return interactiveStartIdentity{}, err
	}
	request.BranchID = branchID
	chatRequest := agentchat.CaptureChatRequestCallerInput(agentchat.ChatRequest{
		CommandID: request.CommandID, Message: request.Message, ResumeInterruptionID: request.ResumeInterruptionID,
		AttachmentIDs: append([]string(nil), request.AttachmentIDs...),
		AttachedFiles: append([]agentschema.Attachment(nil), request.AttachedFiles...),
		StyleScenes:   append([]string(nil), request.StyleScenes...), Locale: request.Locale,
		InputVisibility: request.InputVisibility,
	})
	if request.ResumeInterruptionID != "" {
		var pendingInterruption *session.Interruption
		if pending, pendingErr := interactiveapp.ExternalTurnInterruption(store, request.StoryID, branchID); pendingErr != nil {
			return interactiveStartIdentity{}, pendingErr
		} else if pending != nil {
			pendingInterruption = &session.Interruption{
				ID: pending.ID, Status: session.InterruptionPending,
				UserMessage: pending.UserMessage, AssistantContent: pending.AssistantContent, Reason: pending.Reason,
			}
		}
		if _, err := agentchat.ResolveRequestedInterruption(chatRequest, pendingInterruption); err != nil {
			return interactiveStartIdentity{}, err
		}
	}
	descriptor := struct {
		ProjectID            string `json:"project_id"`
		StoryID              string `json:"story_id"`
		BranchID             string `json:"branch_id"`
		RegenerateFromTurnID string `json:"regenerate_from_turn_id"`
		Request              string `json:"request"`
	}{
		ProjectID: projectID, StoryID: request.StoryID, BranchID: request.BranchID,
		RegenerateFromTurnID: request.RegenerateFromTurnID, Request: agentexecution.RequestSemanticFingerprint(chatRequest),
	}
	encoded, _ := json.Marshal(descriptor)
	sum := sha256.Sum256(encoded)
	return interactiveStartIdentity{
		request: request, projectID: projectID, workspace: workspace,
		fingerprint: hex.EncodeToString(sum[:]), chatRequest: chatRequest,
	}, nil
}

func normalizeInteractiveStartStyleScenes(values []string) []string {
	result, seen := make([]string, 0, len(values)), make(map[string]struct{}, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			if _, ok := seen[value]; !ok {
				seen[value] = struct{}{}
				result = append(result, value)
			}
		}
	}
	return result
}

// ActiveInteractiveTask returns the current game-mode active task (may be nil).
func (a *App) ActiveInteractiveTask() *apptask.Task {
	task, _ := a.ActiveInteractiveTaskFor("", "")
	return task
}

// ActiveInteractiveTaskFor returns the reconnectable task only when the
// current workspace, story, and branch all match the request.
func (a *App) ActiveInteractiveTaskFor(storyID, branchID string) (*apptask.Task, InteractiveTaskInfo) {
	if a == nil {
		return nil, InteractiveTaskInfo{}
	}
	storyID, branchID = strings.TrimSpace(storyID), strings.TrimSpace(branchID)
	a.mu.RLock()
	defer a.mu.RUnlock()
	run := a.activeInteractiveRun
	if run == nil || run.task == nil || run.info.Workspace == "" || run.info.Workspace != a.workspace {
		return nil, InteractiveTaskInfo{}
	}
	if (storyID != "" && run.info.StoryID != storyID) || (branchID != "" && run.info.BranchID != branchID) {
		return nil, InteractiveTaskInfo{}
	}
	return run.task, run.info
}

// MaterializeInteractiveAttachments binds game copies to the Story so deleting
// the Story can remove every attachment in one scoped operation.
func (a *App) MaterializeInteractiveAttachments(storyID, commandID string, request *agentchat.ChatRequest) error {
	if request == nil || len(request.AttachmentUploads) == 0 {
		return nil
	}
	a.mu.RLock()
	workspace, store := strings.TrimSpace(a.workspace), a.interactive
	a.mu.RUnlock()
	if workspace == "" || strings.TrimSpace(storyID) == "" || store == nil {
		return ErrNoWorkspace
	}
	if _, err := store.Snapshot(storyID, ""); err != nil {
		return err
	}
	layout, err := a.projectLayoutForWorkspace(workspace)
	if err != nil {
		return err
	}
	return materializeChatAttachments(layout.StoreRoot, agentattachment.StoryScope(storyID), commandID, request)
}

func attachmentDescriptors(files []agentschema.Attachment) []agentschema.Attachment {
	result := append([]agentschema.Attachment(nil), files...)
	for index := range result {
		result[index].Path, result[index].SHA256 = "", ""
	}
	return result
}

func redactInteractiveSnapshotAttachmentPaths(snapshot *interactive.Snapshot) {
	if snapshot == nil {
		return
	}
	for index := range snapshot.Turns {
		snapshot.Turns[index].Attachments = attachmentDescriptors(snapshot.Turns[index].Attachments)
	}
	for index := range snapshot.PendingPlayerInputs {
		snapshot.PendingPlayerInputs[index].Attachments = attachmentDescriptors(snapshot.PendingPlayerInputs[index].Attachments)
	}
	if snapshot.CurrentTurn != nil {
		current := *snapshot.CurrentTurn
		current.Attachments = attachmentDescriptors(current.Attachments)
		snapshot.CurrentTurn = &current
	}
}

func materializeChatAttachments(stateRoot string, scope agentattachment.Scope, commandID string, request *agentchat.ChatRequest) error {
	files, err := agentattachment.Materialize(stateRoot, scope, commandID, request.AttachmentUploads)
	if err != nil {
		return fmt.Errorf("materialize chat attachments: %w", err)
	}
	request.AttachmentUploads = nil
	request.AttachedFiles = append([]agentschema.Attachment(nil), files...)
	request.AttachmentIDs = make([]string, 0, len(files))
	for _, file := range files {
		request.AttachmentIDs = append(request.AttachmentIDs, file.ID)
	}
	return nil
}

// interactiveStructuralFence applies the structural barrier to a whole story or
// one branch. A blank branchID intentionally means the exact story scope.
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
	}
	if a.cfg != nil {
		fence.projectID = strings.TrimSpace(a.cfg.ProjectID)
	}
	fence.task = interactiveTaskForScopeLocked(a, fence.workspace, storyID, branchID)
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

func interactiveTaskForScopeLocked(a *App, workspace, storyID, branchID string) *apptask.Task {
	if a == nil || a.activeInteractiveRun == nil || a.activeInteractiveRun.task == nil || a.activeInteractiveRun.task.Finished() {
		return nil
	}
	run := a.activeInteractiveRun
	if run.info.Workspace != workspace || run.info.StoryID != storyID || (branchID != "" && run.info.BranchID != branchID) {
		return nil
	}
	return run.task
}

func (f interactiveStructuralFence) validateLocked(a *App) error {
	if a == nil || a.workspace != f.workspace || a.workspaceGeneration != f.workspaceGeneration || a.interactive != f.store || a.executionRuntime != f.chat {
		return ErrAgentContextChanged
	}
	if task := interactiveTaskForScopeLocked(a, f.workspace, f.storyID, f.branchID); task != nil {
		return ErrAgentOperationActive
	}
	return nil
}
