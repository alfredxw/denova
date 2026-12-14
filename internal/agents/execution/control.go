package execution

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	agentchat "denova/internal/agents/chat"
	agentconversation "denova/internal/agents/conversation"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"

	"github.com/alfredxw/denova/agent"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

type OperationProjection struct {
	Receipt    agentrun.CommandReceipt
	Phase      agentrun.RunPhase
	Queued     bool
	Outcome    *agentrun.Outcome
	Content    string
	FinishedAt time.Time
}

func projectOperation(s agent.RunSnapshot) OperationProjection {
	view := OperationProjection{
		Receipt: mapCommandReceipt(s.Receipt), Phase: agentrun.RunPhaseRunning,
		Queued: !s.Started, Content: s.Output, FinishedAt: s.FinishedAt,
	}
	if s.Suspended {
		view.Phase = agentrun.RunPhaseSuspended
	}
	if s.Result != nil {
		view.Phase = agentrun.RunPhaseIdle
		o := publicResultOutcome(*s.Result, nil, s.Output, "")
		view.Outcome = &o
	}
	return view
}

func resolveSessionKey(options agentrun.Options) (agentrun.RuntimeBinding, agentsession.Key, error) {
	binding, err := agentrun.RuntimeBindingForOptions(options.Normalize(options.Workspace))
	if err != nil {
		return agentrun.RuntimeBinding{}, agentsession.Key{}, err
	}
	key, err := binding.AgentSessionKey()
	return binding, key, err
}

func (rt *Runtime) openSession(ctx context.Context, options agentrun.Options) (*agent.Session, agentrun.RuntimeBinding, error) {
	if !rt.ready() {
		return nil, agentrun.RuntimeBinding{}, ErrRuntimeProjectionUnavailable
	}
	binding, key, err := resolveSessionKey(options)
	if err != nil {
		return nil, agentrun.RuntimeBinding{}, err
	}
	sess, err := rt.agent.Session(ctx, key)
	return sess, binding, err
}

func (rt *Runtime) taskSessions(ctx context.Context, root *agent.Session) ([]*agent.Session, error) {
	sessions, seen := []*agent.Session{root}, map[string]bool{}
	for i := 0; i < len(sessions); i++ {
		children, err := sessions[i].PendingChildTasks(ctx)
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
	snap, err := rt.agent.InspectSession(ctx, key)
	if err == nil && snap.ChildTasksInitialized {
		return snap, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, agentschema.ErrCapabilityUnsupported) {
		return snap, err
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
				"project_id", options.ProjectID, "session_id", options.SessionID, "agent_kind", options.AgentKind,
				"phase", status.Phase, "observed_sessions", observed, "duration_ms", time.Since(started).Milliseconds(), "error", err)
		}
	}()
	binding, key, err := resolveSessionKey(options)
	if err != nil {
		return agentrun.RuntimeStatus{}, err
	}
	snap, err := rt.inspectTaskSession(ctx, key)
	if err != nil {
		return agentrun.RuntimeStatus{}, err
	}
	observed++
	status = buildRuntimeStatus(binding, snap)
	queue := append([]agentevent.ChildTaskSnapshot(nil), snap.ChildTasks...)
	for i := 0; i < len(queue); i++ {
		child, err := rt.inspectTaskSession(ctx, queue[i].Key)
		if err != nil {
			return agentrun.RuntimeStatus{}, err
		}
		observed++
		for _, req := range child.PendingInteractions {
			if req.Verification != nil {
				status.PendingInteractions = append(status.PendingInteractions, req)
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

func (rt *Runtime) ResolveInteraction(ctx context.Context, options agentrun.Options, interactionID string, response agentinteraction.InteractionResponse) (agentinteraction.InteractionRequest, agentinteraction.InteractionResolution, error) {
	sess, _, err := rt.openSession(ctx, options)
	if err != nil {
		return agentinteraction.InteractionRequest{}, agentinteraction.InteractionResolution{}, err
	}
	sessions, err := rt.taskSessions(ctx, sess)
	if err != nil {
		return agentinteraction.InteractionRequest{}, agentinteraction.InteractionResolution{}, err
	}
	for _, candidate := range sessions {
		req, res, err := candidate.Respond(ctx, interactionID, response)
		if !errors.Is(err, agentschema.ErrInteractionStale) {
			return req, res, err
		}
	}
	return agentinteraction.InteractionRequest{}, agentinteraction.InteractionResolution{}, agentschema.ErrInteractionStale
}

var toolApprovalPermissions = map[string]agentinteraction.PermissionChoice{
	session.ToolApprovalAllowOnceOptionID:      agentinteraction.PermissionAllowOnce,
	session.ToolApprovalAllowWorkspaceOptionID: agentinteraction.PermissionRemember,
	session.ToolApprovalDenyOptionID:           agentinteraction.PermissionDeny,
}

func (rt *Runtime) ResolveAsk(ctx context.Context, options agentrun.Options, askID, status string, answers []agentconversation.HostAskAnswer, cancelReason string) (agentconversation.HostAskResolution, error) {
	response := agentinteraction.InteractionResponse{Cancelled: status == session.AskCancelled}
	if !response.Cancelled && len(answers) == 1 && answers[0].QuestionID == "tool-approval" {
		if len(answers[0].SelectedOptionIDs) != 1 {
			return agentconversation.HostAskResolution{}, agentschema.ErrInteractionStale
		}
		perm, ok := toolApprovalPermissions[strings.TrimSpace(answers[0].SelectedOptionIDs[0])]
		if !ok {
			return agentconversation.HostAskResolution{}, agentschema.ErrInteractionStale
		}
		response.Permission = perm
	} else if !response.Cancelled {
		response.Answers = agentconversation.InteractionAnswers(answers)
	}
	req, res, err := rt.ResolveInteraction(ctx, options, askID, response)
	if err != nil {
		return agentconversation.HostAskResolution{}, err
	}
	result := agentconversation.HostAskResolution{Schema: "ask.result.v1", ID: askID}
	if req.Verification != nil && res.Cancelled && cancelReason == "task_aborted" {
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
	if req.Verification != nil && (res.Cancelled || len(res.Answers) != 1 || len(res.Answers[0].Values) != 1 ||
		(res.Answers[0].Values[0] != "executed" && res.Answers[0].Values[0] != "not_executed")) {
		result.Status = session.AskPending
		return result, nil
	}
	return agentconversation.ProjectAskResolution(req, res, cancelReason), nil
}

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
		snap, err := current.Snapshot(ctx)
		if err != nil {
			return err
		}
		if snap.ActiveRunID != "" || len(snap.QueuedRuns) > 0 || len(snap.OpenTools) > 0 || len(snap.PendingInteractions) > 0 {
			return agentschema.ErrSessionBusy
		}
		if goal, found, err := current.Goal(ctx); err != nil {
			return err
		} else if found && goal.Status != agentgoal.GoalCompleted && goal.Status != agentgoal.GoalCleared {
			return agentschema.ErrSessionBusy
		}
	}
	key := root.Key()
	return rt.applyBindingSelector(ctx, agentsession.Selector{Namespace: key.Namespace, ID: key.ID}, nil, false)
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
		if run, found, err := candidate.RunSnapshot(ctx, operationID); err != nil || found {
			return projectOperation(run), found, err
		}
	}
	return OperationProjection{}, false, nil
}

func (rt *Runtime) applyBindingSelector(ctx context.Context, sel agentsession.Selector, err error, remove bool) error {
	if err != nil {
		return err
	}
	if !rt.ready() {
		return ErrRuntimeProjectionUnavailable
	}
	if remove {
		return rt.agent.DeleteSessions(ctx, sel)
	}
	return rt.agent.CloseSessions(ctx, sel)
}

func (rt *Runtime) CloseForegroundProjectBindings(ctx context.Context, projectID string) error {
	selectors, err := agentrun.ForegroundProjectBindingSelectors(projectID)
	if err != nil {
		return err
	}
	for _, sel := range selectors {
		if err := rt.applyBindingSelector(ctx, sel, nil, false); err != nil {
			return err
		}
	}
	return nil
}

func (rt *Runtime) CloseProjectSessionBindings(ctx context.Context, projectID, sessionID string) error {
	sel, err := agentrun.ProjectSessionBindingSelector(projectID, sessionID)
	return rt.applyBindingSelector(ctx, sel, err, false)
}

func (rt *Runtime) ProjectSessionBindings(ctx context.Context, projectID, sessionID string) ([]agentsession.Key, error) {
	if !rt.ready() {
		return nil, ErrRuntimeProjectionUnavailable
	}
	sel, err := agentrun.ProjectSessionBindingSelector(projectID, sessionID)
	if err != nil {
		return nil, err
	}
	return rt.agent.ListSessions(ctx, sel)
}

func (rt *Runtime) DeleteSessionChildren(ctx context.Context, root agentsession.Key) error {
	attrs, err := agent.ChildSessionAttributes(root)
	return rt.applyBindingSelector(ctx, agentsession.Selector{Attributes: attrs}, err, true)
}

func (rt *Runtime) CloseProjectBindings(ctx context.Context, projectID string) error {
	sel, err := agentrun.ProjectBindingSelector(projectID)
	return rt.applyBindingSelector(ctx, sel, err, false)
}

func (rt *Runtime) CloseStoryBindings(ctx context.Context, projectID, storyID, branchID string) error {
	return rt.applyStorySelector(ctx, projectID, storyID, branchID, false)
}

func (rt *Runtime) DeleteStoryBindings(ctx context.Context, projectID, storyID, branchID string) error {
	return rt.applyStorySelector(ctx, projectID, storyID, branchID, true)
}

func (rt *Runtime) applyStorySelector(ctx context.Context, projectID, storyID, branchID string, remove bool) error {
	sel, err := agentrun.StoryBindingSelector(projectID, storyID, branchID)
	if err != nil {
		return err
	}
	profile, err := agentrun.BindingSelector(agentrun.AgentKindInteractiveStory, "")
	if err != nil {
		return err
	}
	sel.Namespace = profile.Namespace
	return rt.applyBindingSelector(ctx, sel, nil, remove)
}

var deliveryKindMap = map[agentevent.InputDelivery]agentrun.DeliveryKind{
	agentevent.DeliverySteer: agentrun.DeliverySteer, agentevent.DeliveryFollowUp: agentrun.DeliveryFollowUp, agentevent.DeliveryNextTurn: agentrun.DeliveryNextTurn,
}

func buildRuntimeStatus(binding agentrun.RuntimeBinding, snap agentevent.SessionSnapshot) agentrun.RuntimeStatus {
	status := agentrun.RuntimeStatus{
		Binding: binding, Cursor: agentrun.Cursor(snap.Cursor), Phase: agentrun.RunPhaseIdle,
		ActiveCommandID: agentrun.CommandID(snap.ActiveCommandID), ActiveReceiptCursor: agentrun.Cursor(snap.ActiveReceiptCursor),
		ActiveOperation: agentrun.OperationID(snap.ActiveRunID), ActiveCycle: snap.ActiveCycle,
		ActiveOutput: agentrun.ActiveOutput{
			OperationID: agentrun.OperationID(snap.ActiveRunID), Cycle: snap.ActiveCycle,
			Content: snap.ActiveOutput.Content, Thinking: snap.ActiveOutput.Thinking,
			ContentTruncated: snap.ActiveOutput.ContentTruncated, ThinkingTruncated: snap.ActiveOutput.ThinkingTruncated,
			RehydrateRequired: snap.ActiveOutput.RehydrateRequired,
		},
		PendingInteractions: append([]agentinteraction.InteractionRequest(nil), snap.PendingInteractions...),
	}
	if snap.ActiveRunID != "" {
		status.Phase = agentrun.RunPhaseRunning
		if snap.ActiveStatus == agentschema.ResultSuspended {
			status.Phase = agentrun.RunPhaseSuspended
		}
	}
	for _, it := range snap.QueuedRuns {
		status.Queue = append(status.Queue, agentrun.QueuedCommand{
			CommandID: agentrun.CommandID(it.CommandID), OperationID: agentrun.OperationID(it.ID),
			Delivery: deliveryKindMap[it.Delivery], Message: it.Text, MessageTruncated: it.TextTruncated, SteerRequested: it.InterruptRequested,
		})
	}
	for _, t := range snap.OpenTools {
		status.OpenToolCalls = append(status.OpenToolCalls, agentrun.OpenToolCall{CallID: t.CallID, Name: t.Name, OperationID: agentrun.OperationID(t.RunID), Cycle: t.Cycle})
	}
	for _, r := range snap.RecentRuns {
		opStatus := agentrun.OperationFailed
		if r.Status == agentschema.ResultCompleted {
			opStatus = agentrun.OperationSucceeded
		} else if r.Status == agentschema.ResultAborted {
			opStatus = agentrun.OperationAborted
		}
		status.RecentOperations = append(status.RecentOperations, agentrun.OperationSummary{
			OperationID: agentrun.OperationID(r.ID), CommandID: agentrun.CommandID(r.CommandID),
			ReceiptCursor: agentrun.Cursor(r.ReceiptCursor), Status: opStatus, Reason: r.Reason, ReasonTruncated: r.ReasonTruncated,
		})
	}
	if n := len(status.RecentOperations); n > 0 {
		last := status.RecentOperations[n-1]
		status.LastOperation = &last
	}
	if c := snap.Compaction; c != nil {
		status.Compaction = &agentrun.AgentCompactionState{
			ID: c.ID, Revision: c.Revision, Summary: c.Summary,
			TokensBefore: c.TokensBefore, TokensAfter: c.TokensAfter, SourceMessageCount: c.SourceMessageCount,
		}
		if c.ContextData != nil {
			status.Compaction.ContextData = &agentrun.RestoreData{Type: c.ContextData.Type, Version: c.ContextData.Version, Data: append([]byte(nil), c.ContextData.Data...)}
		}
	}
	return status
}

// --- Cold recovery observation & resume ---

type RuntimeRecoveryActionKind string

const (
	RuntimeRecoveryAttach RuntimeRecoveryActionKind = "start_turn"
	RuntimeRecoveryResume RuntimeRecoveryActionKind = "resume"
	RuntimeRecoveryAbort  RuntimeRecoveryActionKind = "abort"
)

type RuntimeRecoveryAction struct {
	Kind        RuntimeRecoveryActionKind
	ActionID    string
	CommandID   agentrun.CommandID
	OperationID agentrun.OperationID
}

type RuntimeRecoveryDisplayMetadata struct {
	Message              string
	RegenerateFromTurnID string
	Attachments          []agentschema.Attachment
}

func RuntimeRecoveryActions(snapshot agentrun.RuntimeStatus) []RuntimeRecoveryAction {
	if snapshot.ActiveOperation == "" {
		return nil
	}
	if snapshot.Phase == agentrun.RunPhaseSuspended {
		id := strconv.FormatUint(uint64(snapshot.Cursor), 10)
		return []RuntimeRecoveryAction{
			{Kind: RuntimeRecoveryResume, ActionID: id, CommandID: snapshot.ActiveCommandID, OperationID: snapshot.ActiveOperation},
			{Kind: RuntimeRecoveryAbort, ActionID: id, CommandID: snapshot.ActiveCommandID, OperationID: snapshot.ActiveOperation},
		}
	}
	if snapshot.Phase == agentrun.RunPhaseRunning {
		return []RuntimeRecoveryAction{{Kind: RuntimeRecoveryAttach, CommandID: snapshot.ActiveCommandID, OperationID: snapshot.ActiveOperation}}
	}
	return nil
}

type RecoveryObservation struct {
	runtime           *Runtime
	session           *agent.Session
	observation       agentevent.Observation
	initial           agentevent.SessionSnapshot
	binding           agentrun.RuntimeBinding
	options           agentrun.Options
	handle            *runHandle
	cancel            context.CancelFunc
	mu                sync.Mutex
	terminalDelivered bool
	aborted           bool
}

func (rt *Runtime) OpenRecoveryObservation(ctx context.Context, options agentrun.Options) (*RecoveryObservation, error) {
	sess, binding, err := rt.openSession(ctx, options)
	if err != nil {
		return nil, err
	}
	observeCtx, cancel := context.WithCancel(rt.lifecycle)
	obs, err := sess.Observe(observeCtx, 0)
	if err != nil {
		cancel()
		return nil, err
	}
	return &RecoveryObservation{
		runtime: rt, session: sess, observation: obs, initial: obs.Snapshot,
		binding: binding, options: options.Normalize(options.Workspace), cancel: cancel,
	}, nil
}

func (r *RecoveryObservation) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	cancel := r.cancel
	r.cancel = nil
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (r *RecoveryObservation) InitialStatus() agentrun.RuntimeStatus {
	if r == nil {
		return agentrun.RuntimeStatus{}
	}
	return buildRuntimeStatus(r.binding, r.initial)
}

func (r *RecoveryObservation) CurrentStatus(ctx context.Context) (agentrun.RuntimeStatus, error) {
	if r == nil || r.session == nil {
		return agentrun.RuntimeStatus{}, ErrRuntimeProjectionUnavailable
	}
	snap, err := r.session.Snapshot(ctx)
	if err != nil {
		return agentrun.RuntimeStatus{}, err
	}
	return buildRuntimeStatus(r.binding, snap), nil
}

func (r *RecoveryObservation) DisplayMetadata(ctx context.Context, action RuntimeRecoveryAction) (RuntimeRecoveryDisplayMetadata, error) {
	if r == nil || r.session == nil {
		return RuntimeRecoveryDisplayMetadata{}, ErrRuntimeProjectionUnavailable
	}
	input, found, err := r.session.RunInput(ctx, string(action.OperationID))
	if err != nil || !found {
		return RuntimeRecoveryDisplayMetadata{}, err
	}
	attachments := append([]agentschema.Attachment(nil), input.Attachments...)
	for i := range attachments {
		attachments[i].Path, attachments[i].SHA256 = "", ""
	}
	data, err := agentlifecycle.DecodeTurnHostData(input)
	if err != nil {
		return RuntimeRecoveryDisplayMetadata{Message: input.Text, Attachments: attachments}, nil
	}
	msg := strings.TrimSpace(data.Caller.DisplayMessage)
	if msg == "" && data.InputVisibility != agentrun.InputModelOnly {
		msg = strings.TrimSpace(data.Caller.Message)
	}
	return RuntimeRecoveryDisplayMetadata{Message: msg, RegenerateFromTurnID: data.TurnID, Attachments: attachments}, nil
}

func (r *RecoveryObservation) Resume(ctx context.Context, action RuntimeRecoveryAction, taskID string, emit func(agentrun.Event)) (agentrun.CommandReceipt, error) {
	if r == nil || r.runtime == nil || r.session == nil {
		return agentrun.CommandReceipt{}, ErrRuntimeProjectionUnavailable
	}
	status, err := r.CurrentStatus(ctx)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	if !slices.Contains(RuntimeRecoveryActions(status), action) {
		return agentrun.CommandReceipt{}, fmt.Errorf("%w: kind=%q action_id=%q operation_id=%q", ErrRecoveryActionChanged, action.Kind, action.ActionID, action.OperationID)
	}
	options := r.options
	options.TaskID = strings.TrimSpace(taskID)
	r.mu.Lock()
	r.terminalDelivered = false
	r.mu.Unlock()
	routedEmit := func(event agentrun.Event) {
		if event.Type == "done" || event.Type == "aborted" || event.Type == "error" || event.Type == "suspended" {
			r.mu.Lock()
			r.terminalDelivered = true
			r.mu.Unlock()
		}
		if emit != nil {
			emit(event)
		}
	}
	switch action.Kind {
	case RuntimeRecoveryResume:
		handle, err := r.runtime.resumeRun(ctx, r.session, r.binding, action, options, routedEmit)
		if err != nil {
			return agentrun.CommandReceipt{}, err
		}
		r.mu.Lock()
		r.handle = handle
		r.mu.Unlock()
		return mapRunReceipt(handle.run), nil
	case RuntimeRecoveryAbort:
		receipt, err := r.runtime.agent.AbortTree(ctx, r.session.Key(), agentevent.AbortRequest{
			Reason: agentrun.AbortReasonUserRequested, IdempotencyKey: "abort:" + string(action.OperationID) + ":" + action.ActionID,
		})
		if err != nil {
			return agentrun.CommandReceipt{}, err
		}
		r.mu.Lock()
		r.aborted = true
		r.mu.Unlock()
		return mapCommandReceipt(receipt), nil
	default:
		reg := r.runtime.registration(r.session.Key(), string(action.CommandID))
		if reg == nil {
			reg = &cycleRegistration{options: options, emit: routedEmit}
			r.runtime.rememberRegistration(r.session.Key(), string(action.CommandID), reg)
		} else {
			reg.mu.Lock()
			reg.options, reg.emit = options, routedEmit
			p := reg.projector
			reg.mu.Unlock()
			if p != nil {
				p.SetEmit(routedEmit)
			}
		}
		attached, found, err := r.session.AttachRun(ctx, string(action.OperationID))
		if err != nil || !found {
			if err == nil {
				err = agentschema.ErrNoActiveRun
			}
			return agentrun.CommandReceipt{}, err
		}
		r.mu.Lock()
		r.handle = r.runtime.trackRun(r.session, attached, reg, "")
		r.mu.Unlock()
		return mapRunReceipt(attached), nil
	}
}

func (r *RecoveryObservation) Wait(ctx context.Context, emit func(agentrun.Event)) agentrun.Outcome {
	if r == nil || r.runtime == nil || r.session == nil {
		return agentrun.NewOutcome(agentrun.OutcomeFailed, ErrRuntimeProjectionUnavailable, ErrRuntimeProjectionUnavailable.Error(), "", "")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	handle, aborted, initial := r.handle, r.aborted, r.initial
	r.mu.Unlock()
	if aborted {
		outcome := agentrun.NewOutcome(agentrun.OutcomeAborted, nil, agentrun.AbortReasonUserRequested, "", "")
		emitRecoveryTerminal(emit, outcome)
		return outcome
	}
	if handle != nil {
		outcome := r.runtime.wait(ctx, handle)
		r.mu.Lock()
		delivered := r.terminalDelivered
		r.mu.Unlock()
		if !delivered && !r.runtime.runTerminalProjected(handle) {
			emitRecoveryTerminal(emit, outcome)
		}
		return outcome
	}
	if initial.ActiveRunID == "" && len(initial.QueuedRuns) == 0 && len(initial.RecentRuns) > 0 {
		settled := initial.RecentRuns[len(initial.RecentRuns)-1]
		outcome := publicResultOutcome(agent.Result{Status: settled.Status, Reason: settled.Reason}, nil, "", "")
		emitRecoveryTerminal(emit, outcome)
		return outcome
	}
	for {
		select {
		case event, ok := <-r.observation.Events:
			if !ok {
				err := errors.New("Agent recovery observation closed before settlement")
				emitExecutionError(emit, err)
				return agentrun.NewOutcome(agentrun.OutcomeFailed, err, err.Error(), "", "")
			}
			if event.Cursor <= initial.Cursor {
				continue
			}
			if settled, ok := event.Payload.(agentevent.RunSettled); ok {
				outcome := publicResultOutcome(agent.Result{Status: settled.Status, Reason: settled.Reason}, nil, "", "")
				emitRecoveryTerminal(emit, outcome)
				return outcome
			}
		case obsErr, ok := <-r.observation.Errors:
			if ok && obsErr != nil {
				emitExecutionError(emit, obsErr)
				return agentrun.NewOutcome(agentrun.OutcomeFailed, obsErr, obsErr.Error(), "", "")
			}
		case <-ctx.Done():
			return agentrun.NewOutcome(agentrun.OutcomeAborted, ctx.Err(), ctx.Err().Error(), "", "")
		}
	}
}

func (rt *Runtime) resumeRun(ctx context.Context, sess *agent.Session, binding agentrun.RuntimeBinding, action RuntimeRecoveryAction, options agentrun.Options, emit func(agentrun.Event)) (*runHandle, error) {
	input, found, err := sess.RunInput(ctx, string(action.OperationID))
	if err != nil || !found {
		if err == nil {
			err = agentschema.ErrNoActiveRun
		}
		return nil, err
	}
	data, err := agentlifecycle.DecodeTurnHostData(input)
	if err != nil {
		return nil, err
	}
	commandID := input.IdempotencyKey
	cycle, _, _ := rt.registration(sess.Key(), commandID).snapshotCycle()
	if cycle.Conversation == nil {
		if cycle, err = rt.restoreCycle(ctx, binding, agent.PrepareRequest{
			Run: agentschema.RunView{ID: string(action.OperationID)}, Reason: agent.TurnReasonFollowUp,
		}, data, commandID, options, emit); err != nil {
			return nil, err
		}
	}
	cycle.Options = mergeCycleRoute(cycle.Options, options)
	if err := loadCanonicalMessages(ctx, sess, cycle.Conversation); err != nil {
		return nil, fmt.Errorf("restore canonical conversation before continuing Agent Run: %w", err)
	}
	reg := &cycleRegistration{
		cycle: &cycle, request: cycle.Request, options: cycle.Options, emit: emit,
		commandKind: turnToCommand[data.Kind], projectorBound: true,
		projector: agentchat.NewPublicEventProjector(cycle.Conversation, cycle.Request, cycle.Options, emit),
	}
	rt.inputMu.Lock()
	defer rt.inputMu.Unlock()
	rt.rememberRegistration(sess.Key(), commandID, reg)
	run, err := rt.agent.ResumeTree(ctx, sess.Key(), agent.ResumeRequest{
		RunID: string(action.OperationID), IdempotencyKey: "resume:" + string(action.OperationID) + ":" + action.ActionID,
	})
	if err != nil {
		rt.forgetRegistration(sess.Key(), commandID, reg)
		return nil, err
	}
	return rt.trackRun(sess, run, reg, ""), nil
}

func (rt *Runtime) runTerminalProjected(handle *runHandle) bool {
	if rt == nil || handle == nil || handle.run == nil {
		return false
	}
	regs := rt.runCycleRegistrations(handle.run.ID(), handle.registration)
	select {
	case <-handle.done:
		regs = handle.completedRegistrations
	default:
	}
	for _, item := range regs {
		if p := projectorForRegistration(item.registration); p != nil && p.TerminalProjected() {
			return true
		}
	}
	return false
}

func emitRecoveryTerminal(emit func(agentrun.Event), outcome agentrun.Outcome) {
	if emit == nil {
		return
	}
	switch outcome.Status {
	case agentrun.OutcomeCompleted:
		emit(agentrun.Event{Type: "done", Data: map[string]string{}})
	case agentrun.OutcomeAborted:
		emit(agentrun.NewAbortedEvent(outcome.Reason))
	case agentrun.OutcomeSuspended:
		emit(agentrun.Event{Type: "suspended", Data: map[string]string{"reason": outcome.Reason}})
	default:
		msg := outcome.Reason
		if msg == "" && outcome.Error != nil {
			msg = outcome.Error.Error()
		}
		emit(agentrun.Event{Type: "error", Data: map[string]string{"message": msg}})
	}
}
