package execution

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"time"

	agentconversation "denova/internal/agents/conversation"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"

	"github.com/alfredxw/denova/agent"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

// OperationProjection reads one exact Agent Run without starting work.
type OperationProjection struct {
	Receipt    agentrun.CommandReceipt
	Phase      agentrun.RunPhase
	Queued     bool
	Outcome    *agentrun.Outcome
	Content    string
	FinishedAt time.Time
}

func projectOperation(snapshot agent.RunSnapshot) OperationProjection {
	view := OperationProjection{
		Receipt: mapCommandReceipt(snapshot.Receipt),
		Phase:   agentrun.RunPhaseRunning, Queued: !snapshot.Started,
		Content: snapshot.Output, FinishedAt: snapshot.FinishedAt,
	}
	if snapshot.Suspended {
		view.Phase = agentrun.RunPhaseSuspended
	}
	if snapshot.Result != nil {
		view.Phase = agentrun.RunPhaseIdle
		outcome := publicResultOutcome(*snapshot.Result, nil, snapshot.Output, "")
		view.Outcome = &outcome
	}
	return view
}

func (rt *Runtime) openSession(ctx context.Context, options agentrun.Options) (*agent.Session, agentrun.RuntimeBinding, error) {
	if !rt.ready() {
		return nil, agentrun.RuntimeBinding{}, ErrRuntimeProjectionUnavailable
	}
	options = options.Normalize(options.Workspace)
	binding, err := agentrun.RuntimeBindingForOptions(options)
	if err != nil {
		return nil, agentrun.RuntimeBinding{}, err
	}
	key, err := binding.AgentSessionKey()
	if err != nil {
		return nil, agentrun.RuntimeBinding{}, err
	}
	sess, err := rt.agent.Session(ctx, key)
	if err != nil {
		return nil, agentrun.RuntimeBinding{}, err
	}
	return sess, binding, nil
}

// taskSessions discovers exact descendants of this product Session without resuming runs.
func (rt *Runtime) taskSessions(ctx context.Context, root *agent.Session) ([]*agent.Session, error) {
	sessions := []*agent.Session{root}
	seen := make(map[string]bool)
	for index := 0; index < len(sessions); index++ {
		children, err := sessions[index].PendingChildTasks(ctx)
		if err != nil {
			return nil, err
		}
		for _, child := range children {
			canonical, err := agentsession.CanonicalKey(child.Key)
			if err != nil {
				return nil, err
			}
			if seen[canonical] {
				continue
			}
			seen[canonical] = true
			opened, err := rt.agent.Session(ctx, child.Key)
			if err != nil {
				return nil, err
			}
			sessions = append(sessions, opened)
		}
	}
	return sessions, nil
}

func (rt *Runtime) inspectTaskSession(ctx context.Context, key agentsession.Key) (agentevent.SessionSnapshot, error) {
	snapshot, err := rt.agent.InspectSession(ctx, key)
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, agentschema.ErrCapabilityUnsupported) {
		return snapshot, err
	}
	if err == nil && snapshot.ChildTasksInitialized {
		return snapshot, nil
	}
	sess, err := rt.agent.Session(ctx, key)
	if err != nil {
		return agentevent.SessionSnapshot{}, err
	}
	if _, err := sess.PendingChildTasks(ctx); err != nil {
		return agentevent.SessionSnapshot{}, err
	}
	return sess.Snapshot(ctx)
}

func (rt *Runtime) ActiveSessions(ctx context.Context) (int, error) {
	if !rt.ready() {
		return 0, nil
	}
	return rt.agent.CountActiveSessions(ctx, agentsession.Selector{All: true})
}

func (rt *Runtime) RuntimeStatusProjection(ctx context.Context, options agentrun.Options) (status agentrun.RuntimeStatus, err error) {
	if !rt.ready() {
		return status, ErrRuntimeProjectionUnavailable
	}
	started, observed := time.Now(), 0
	defer func() {
		if err != nil || time.Since(started) >= time.Second {
			slog.WarnContext(ctx, "[agent-recovery] status inspection",
				"project_id", options.ProjectID, "session_id", options.SessionID,
				"agent_kind", options.AgentKind, "phase", status.Phase,
				"observed_sessions", observed, "duration_ms", time.Since(started).Milliseconds(), "error", err)
		}
	}()
	options = options.Normalize(options.Workspace)
	binding, err := agentrun.RuntimeBindingForOptions(options)
	if err != nil {
		return agentrun.RuntimeStatus{}, err
	}
	key, err := binding.AgentSessionKey()
	if err != nil {
		return agentrun.RuntimeStatus{}, err
	}
	snapshot, err := rt.inspectTaskSession(ctx, key)
	if err != nil {
		return agentrun.RuntimeStatus{}, err
	}
	observed++
	status = buildRuntimeStatus(binding, snapshot)
	queue := append([]agentevent.ChildTaskSnapshot(nil), snapshot.ChildTasks...)
	for index := 0; index < len(queue); index++ {
		child, err := rt.inspectTaskSession(ctx, queue[index].Key)
		if err != nil {
			return agentrun.RuntimeStatus{}, err
		}
		observed++
		for _, request := range child.PendingInteractions {
			if request.Verification != nil {
				status.PendingInteractions = append(status.PendingInteractions, request)
			}
		}
		queue = append(queue, child.ChildTasks...)
	}
	return status, nil
}

func (rt *Runtime) Goal(ctx context.Context, options agentrun.Options) (agentgoal.GoalState, bool, error) {
	sess, _, err := rt.openSession(ctx, options)
	if err != nil {
		return agentgoal.GoalState{}, false, err
	}
	return sess.Goal(ctx)
}

func (rt *Runtime) UpdateGoal(ctx context.Context, options agentrun.Options, mutation agentschema.GoalMutation) (agentgoal.GoalState, error) {
	sess, _, err := rt.openSession(ctx, options)
	if err != nil {
		return agentgoal.GoalState{}, err
	}
	return sess.UpdateGoal(ctx, mutation)
}

func (rt *Runtime) ResolveInteraction(
	ctx context.Context,
	options agentrun.Options,
	interactionID string,
	response agentinteraction.InteractionResponse,
) (agentinteraction.InteractionRequest, agentinteraction.InteractionResolution, error) {
	sess, _, err := rt.openSession(ctx, options)
	if err != nil {
		return agentinteraction.InteractionRequest{}, agentinteraction.InteractionResolution{}, err
	}
	sessions, err := rt.taskSessions(ctx, sess)
	if err != nil {
		return agentinteraction.InteractionRequest{}, agentinteraction.InteractionResolution{}, err
	}
	for _, candidate := range sessions {
		request, resolution, err := candidate.Respond(ctx, interactionID, response)
		if errors.Is(err, agentschema.ErrInteractionStale) {
			continue
		}
		return request, resolution, err
	}
	return agentinteraction.InteractionRequest{}, agentinteraction.InteractionResolution{}, agentschema.ErrInteractionStale
}

// ResolveAsk adapts Denova's transport shape to the public Interaction vocabulary.
func (rt *Runtime) ResolveAsk(
	ctx context.Context,
	options agentrun.Options,
	askID, status string,
	answers []agentconversation.HostAskAnswer,
	cancelReason string,
) (agentconversation.HostAskResolution, error) {
	response := agentinteraction.InteractionResponse{Cancelled: status == session.AskCancelled}
	if !response.Cancelled && len(answers) == 1 && answers[0].QuestionID == "tool-approval" {
		if len(answers[0].SelectedOptionIDs) != 1 {
			return agentconversation.HostAskResolution{}, agentschema.ErrInteractionStale
		}
		switch strings.TrimSpace(answers[0].SelectedOptionIDs[0]) {
		case session.ToolApprovalAllowOnceOptionID:
			response.Permission = agentinteraction.PermissionAllowOnce
		case session.ToolApprovalAllowWorkspaceOptionID:
			response.Permission = agentinteraction.PermissionRemember
		case session.ToolApprovalDenyOptionID:
			response.Permission = agentinteraction.PermissionDeny
		default:
			return agentconversation.HostAskResolution{}, agentschema.ErrInteractionStale
		}
	} else if !response.Cancelled {
		response.Answers = agentconversation.InteractionAnswers(answers)
	}
	request, resolution, err := rt.ResolveInteraction(ctx, options, askID, response)
	if err != nil {
		return agentconversation.HostAskResolution{}, err
	}
	result := agentconversation.HostAskResolution{Schema: "ask.result.v1", ID: askID}
	if request.Verification != nil && resolution.Cancelled && cancelReason == "task_aborted" {
		root, _, err := rt.openSession(ctx, options)
		if err != nil {
			return agentconversation.HostAskResolution{}, err
		}
		if _, err := rt.agent.AbortTree(ctx, root.Key(), agentevent.AbortRequest{
			IdempotencyKey: "abort-verification:" + askID, Reason: "User cancelled the task during effect verification",
		}); err != nil {
			return agentconversation.HostAskResolution{}, err
		}
		result.Status, result.CancelReason = session.AskCancelled, cancelReason
		return result, nil
	}
	if request.Verification != nil && (resolution.Cancelled || len(resolution.Answers) != 1 || len(resolution.Answers[0].Values) != 1 ||
		(resolution.Answers[0].Values[0] != "executed" && resolution.Answers[0].Values[0] != "not_executed")) {
		result.Status = session.AskPending
		return result, nil
	}
	return agentconversation.ProjectAskResolution(request, resolution, cancelReason), nil
}

// ReleaseIdleForEngineSwitch verifies no active runs, queued items, or unfinished
// Goals remain in the session family and evicts idle actors.
func (rt *Runtime) ReleaseIdleForEngineSwitch(ctx context.Context, options agentrun.Options) error {
	root, _, err := rt.openSession(ctx, options)
	if err != nil {
		return err
	}
	family, err := rt.taskSessions(ctx, root)
	if err != nil {
		return err
	}
	for _, current := range family {
		snapshot, err := current.Snapshot(ctx)
		if err != nil {
			return err
		}
		if snapshot.ActiveRunID != "" || len(snapshot.QueuedRuns) > 0 || len(snapshot.OpenTools) > 0 || len(snapshot.PendingInteractions) > 0 {
			return agentschema.ErrSessionBusy
		}
		goal, found, err := current.Goal(ctx)
		if err != nil {
			return err
		}
		if found && goal.Status != agentgoal.GoalCompleted && goal.Status != agentgoal.GoalCleared {
			return agentschema.ErrSessionBusy
		}
	}
	key := root.Key()
	return rt.closeSessions(ctx, agentsession.Selector{Namespace: key.Namespace, ID: key.ID})
}

func (rt *Runtime) CommandProjection(ctx context.Context, options agentrun.Options, commandID string) (OperationProjection, bool, error) {
	sess, _, err := rt.openSession(ctx, options)
	if err != nil {
		return OperationProjection{}, false, err
	}
	run, found, err := sess.CommandSnapshot(ctx, commandID)
	if err != nil || !found {
		return OperationProjection{}, false, err
	}
	return projectOperation(run), true, nil
}

func (rt *Runtime) OperationProjection(ctx context.Context, options agentrun.Options, operationID string) (OperationProjection, bool, error) {
	sess, _, err := rt.openSession(ctx, options)
	if err != nil {
		return OperationProjection{}, false, err
	}
	sessions, err := rt.taskSessions(ctx, sess)
	if err != nil {
		return OperationProjection{}, false, err
	}
	for _, candidate := range sessions {
		run, found, err := candidate.RunSnapshot(ctx, operationID)
		if err != nil {
			return OperationProjection{}, false, err
		}
		if found {
			return projectOperation(run), true, nil
		}
	}
	return OperationProjection{}, false, nil
}

func (rt *Runtime) closeSessions(ctx context.Context, selector agentsession.Selector) error {
	if !rt.ready() {
		return ErrRuntimeProjectionUnavailable
	}
	return rt.agent.CloseSessions(ctx, selector)
}

func (rt *Runtime) deleteSessions(ctx context.Context, selector agentsession.Selector) error {
	if !rt.ready() {
		return ErrRuntimeProjectionUnavailable
	}
	return rt.agent.DeleteSessions(ctx, selector)
}

func (rt *Runtime) CloseForegroundProjectBindings(ctx context.Context, projectID string) error {
	selectors, err := agentrun.ForegroundProjectBindingSelectors(projectID)
	if err != nil {
		return err
	}
	for _, selector := range selectors {
		if err := rt.closeSessions(ctx, selector); err != nil {
			return err
		}
	}
	return nil
}

func (rt *Runtime) CloseProjectSessionBindings(ctx context.Context, projectID, sessionID string) error {
	selector, err := agentrun.ProjectSessionBindingSelector(projectID, sessionID)
	if err != nil {
		return err
	}
	return rt.closeSessions(ctx, selector)
}

func (rt *Runtime) ProjectSessionBindings(ctx context.Context, projectID, sessionID string) ([]agentsession.Key, error) {
	if !rt.ready() {
		return nil, ErrRuntimeProjectionUnavailable
	}
	selector, err := agentrun.ProjectSessionBindingSelector(projectID, sessionID)
	if err != nil {
		return nil, err
	}
	return rt.agent.ListSessions(ctx, selector)
}

func (rt *Runtime) DeleteSessionChildren(ctx context.Context, root agentsession.Key) error {
	attributes, err := agent.ChildSessionAttributes(root)
	if err != nil {
		return err
	}
	return rt.deleteSessions(ctx, agentsession.Selector{Attributes: attributes})
}

func (rt *Runtime) CloseProjectBindings(ctx context.Context, projectID string) error {
	selector, err := agentrun.ProjectBindingSelector(projectID)
	if err != nil {
		return err
	}
	return rt.closeSessions(ctx, selector)
}

func (rt *Runtime) DeleteProjectBindings(ctx context.Context, projectID string) error {
	selector, err := agentrun.ProjectBindingSelector(projectID)
	if err != nil {
		return err
	}
	return rt.deleteSessions(ctx, selector)
}

func (rt *Runtime) CloseSessionBindings(ctx context.Context, agentKind, projectID, sessionID string) error {
	selector, err := agentrun.SessionBindingSelector(agentKind, projectID, sessionID)
	if err != nil {
		return err
	}
	return rt.closeSessions(ctx, selector)
}

func (rt *Runtime) DeleteSessionBindings(ctx context.Context, agentKind, projectID, sessionID string) error {
	selector, err := agentrun.SessionBindingSelector(agentKind, projectID, sessionID)
	if err != nil {
		return err
	}
	return rt.deleteSessions(ctx, selector)
}

func (rt *Runtime) CloseStoryBindings(ctx context.Context, projectID, storyID, branchID string) error {
	return rt.forStorySelector(projectID, storyID, branchID, func(sel agentsession.Selector) error { return rt.closeSessions(ctx, sel) })
}

func (rt *Runtime) DeleteStoryBindings(ctx context.Context, projectID, storyID, branchID string) error {
	return rt.forStorySelector(projectID, storyID, branchID, func(sel agentsession.Selector) error { return rt.deleteSessions(ctx, sel) })
}

func (rt *Runtime) forStorySelector(projectID, storyID, branchID string, apply func(agentsession.Selector) error) error {
	selector, err := agentrun.StoryBindingSelector(projectID, storyID, branchID)
	if err != nil {
		return err
	}
	profile, err := agentrun.BindingSelector(agentrun.AgentKindInteractiveStory, "")
	if err != nil {
		return err
	}
	selector.Namespace = profile.Namespace
	return apply(selector)
}

func buildRuntimeStatus(binding agentrun.RuntimeBinding, snapshot agentevent.SessionSnapshot) agentrun.RuntimeStatus {
	status := agentrun.RuntimeStatus{
		Binding: binding, Cursor: agentrun.Cursor(snapshot.Cursor), Phase: agentrun.RunPhaseIdle,
		ActiveCommandID:     agentrun.CommandID(snapshot.ActiveCommandID),
		ActiveReceiptCursor: agentrun.Cursor(snapshot.ActiveReceiptCursor),
		ActiveOperation:     agentrun.OperationID(snapshot.ActiveRunID), ActiveCycle: snapshot.ActiveCycle,
		ActiveOutput: agentrun.ActiveOutput{
			OperationID: agentrun.OperationID(snapshot.ActiveRunID), Cycle: snapshot.ActiveCycle,
			Content: snapshot.ActiveOutput.Content, Thinking: snapshot.ActiveOutput.Thinking,
			ContentTruncated: snapshot.ActiveOutput.ContentTruncated, ThinkingTruncated: snapshot.ActiveOutput.ThinkingTruncated,
			RehydrateRequired: snapshot.ActiveOutput.RehydrateRequired,
		},
		PendingInteractions: append([]agentinteraction.InteractionRequest(nil), snapshot.PendingInteractions...),
	}
	if snapshot.ActiveRunID != "" {
		status.Phase = agentrun.RunPhaseRunning
		if snapshot.ActiveStatus == agentschema.ResultSuspended {
			status.Phase = agentrun.RunPhaseSuspended
		}
	}
	for _, item := range snapshot.QueuedRuns {
		status.Queue = append(status.Queue, agentrun.QueuedCommand{
			CommandID: agentrun.CommandID(item.CommandID), OperationID: agentrun.OperationID(item.ID),
			Delivery: deliveryKindFromEvent(item.Delivery), Message: item.Text,
			MessageTruncated: item.TextTruncated, SteerRequested: item.InterruptRequested,
		})
	}
	for _, tool := range snapshot.OpenTools {
		status.OpenToolCalls = append(status.OpenToolCalls, agentrun.OpenToolCall{
			CallID: tool.CallID, Name: tool.Name, OperationID: agentrun.OperationID(tool.RunID), Cycle: tool.Cycle,
		})
	}
	for _, run := range snapshot.RecentRuns {
		status.RecentOperations = append(status.RecentOperations, agentrun.OperationSummary{
			OperationID: agentrun.OperationID(run.ID), CommandID: agentrun.CommandID(run.CommandID),
			ReceiptCursor: agentrun.Cursor(run.ReceiptCursor),
			Status:        operationStatusFromResult(run.Status), Reason: run.Reason, ReasonTruncated: run.ReasonTruncated,
		})
	}
	if n := len(status.RecentOperations); n > 0 {
		last := status.RecentOperations[n-1]
		status.LastOperation = &last
	}
	if c := snapshot.Compaction; c != nil {
		projected := &agentrun.AgentCompactionState{
			ID: c.ID, Revision: c.Revision, Summary: c.Summary,
			TokensBefore: c.TokensBefore, TokensAfter: c.TokensAfter, SourceMessageCount: c.SourceMessageCount,
		}
		if c.ContextData != nil {
			projected.ContextData = &agentrun.RestoreData{
				Type: c.ContextData.Type, Version: c.ContextData.Version, Data: append([]byte(nil), c.ContextData.Data...),
			}
		}
		status.Compaction = projected
	}
	return status
}

func deliveryKindFromEvent(delivery agentevent.InputDelivery) agentrun.DeliveryKind {
	switch delivery {
	case agentevent.DeliverySteer:
		return agentrun.DeliverySteer
	case agentevent.DeliveryFollowUp:
		return agentrun.DeliveryFollowUp
	case agentevent.DeliveryNextTurn:
		return agentrun.DeliveryNextTurn
	default:
		return ""
	}
}

func operationStatusFromResult(status agent.ResultStatus) agentrun.OperationStatus {
	switch status {
	case agentschema.ResultCompleted:
		return agentrun.OperationSucceeded
	case agentschema.ResultAborted:
		return agentrun.OperationAborted
	default:
		return agentrun.OperationFailed
	}
}
