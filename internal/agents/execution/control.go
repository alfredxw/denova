package execution

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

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

type (
	OperationProjection struct {
		Receipt    agentrun.CommandReceipt
		Phase      agentrun.RunPhase
		Queued     bool
		Outcome    *agentrun.Outcome
		Content    string
		FinishedAt time.Time
	}
	RuntimeRecoveryActionKind string
	RuntimeRecoveryAction     struct {
		Kind        RuntimeRecoveryActionKind
		ActionID    string
		CommandID   agentrun.CommandID
		OperationID agentrun.OperationID
	}
	RuntimeRecoveryDisplayMetadata struct {
		Message, RegenerateFromTurnID string
		Attachments                   []agentschema.Attachment
	}
	RecoveryObservation struct {
		runtime                    *Runtime
		session                    *agent.Session
		observation                agentevent.Observation
		initial                    agentevent.SessionSnapshot
		binding                    agentrun.RuntimeBinding
		options                    agentrun.Options
		handle                     *runHandle
		cancel                     context.CancelFunc
		mu                         sync.Mutex
		terminalDelivered, aborted atomic.Bool
	}
)

const (
	RuntimeRecoveryAttach RuntimeRecoveryActionKind = "start_turn"
	RuntimeRecoveryResume RuntimeRecoveryActionKind = "resume"
	RuntimeRecoveryAbort  RuntimeRecoveryActionKind = "abort"
)

var (
	toolApprovalPermissions = map[string]agentinteraction.PermissionChoice{
		session.ToolApprovalAllowOnceOptionID:      agentinteraction.PermissionAllowOnce,
		session.ToolApprovalAllowWorkspaceOptionID: agentinteraction.PermissionRemember,
		session.ToolApprovalDenyOptionID:           agentinteraction.PermissionDeny,
	}
	deliveryKindMap = map[agentevent.InputDelivery]agentrun.DeliveryKind{
		agentevent.DeliverySteer: agentrun.DeliverySteer, agentevent.DeliveryFollowUp: agentrun.DeliveryFollowUp, agentevent.DeliveryNextTurn: agentrun.DeliveryNextTurn,
	}
	recentOpStatuses = map[agent.ResultStatus]agentrun.OperationStatus{
		agentschema.ResultCompleted: agentrun.OperationSucceeded, agentschema.ResultAborted: agentrun.OperationAborted,
	}
)

func resolveSessionKey(options agentrun.Options) (binding agentrun.RuntimeBinding, key agentsession.Key, err error) {
	if binding, err = agentrun.RuntimeBindingForOptions(options.Normalize(options.Workspace)); err == nil {
		key, err = binding.AgentSessionKey()
	}
	return
}
func (rt *Runtime) openSession(ctx context.Context, options agentrun.Options) (sess *agent.Session, binding agentrun.RuntimeBinding, err error) {
	if !rt.ready() {
		return nil, binding, ErrRuntimeProjectionUnavailable
	}
	binding, key, err := resolveSessionKey(options)
	if err != nil {
		return nil, binding, err
	}
	sess, err = rt.agent.Session(ctx, key)
	return
}
func (rt *Runtime) openTaskSessions(ctx context.Context, options agentrun.Options) ([]*agent.Session, error) {
	root, _, err := rt.openSession(ctx, options)
	if err != nil {
		return nil, err
	}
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
			if !seen[canonical] {
				seen[canonical] = true
				opened, err := rt.agent.Session(ctx, child.Key)
				if err != nil {
					return nil, err
				}
				sessions = append(sessions, opened)
			}
		}
	}
	return sessions, nil
}
func (rt *Runtime) inspectTaskSession(ctx context.Context, key agentsession.Key) (snap agentevent.SessionSnapshot, err error) {
	if snap, err = rt.agent.InspectSession(ctx, key); (err == nil && snap.ChildTasksInitialized) || (err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, agentschema.ErrCapabilityUnsupported)) {
		return snap, err
	}
	sess, err := rt.agent.Session(ctx, key)
	if err != nil {
		return agentevent.SessionSnapshot{}, err
	}
	if _, err = sess.PendingChildTasks(ctx); err != nil {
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
			slog.WarnContext(ctx, "[agent-recovery] status inspection", "project_id", options.ProjectID, "session_id", options.SessionID,
				"agent_kind", options.AgentKind, "phase", status.Phase, "observed_sessions", observed, "duration_ms", time.Since(started).Milliseconds(), "error", err)
		}
	}()
	binding, key, err := resolveSessionKey(options)
	if err != nil {
		return
	}
	snap, err := rt.inspectTaskSession(ctx, key)
	if err != nil {
		return
	}
	observed++
	status = buildRuntimeStatus(binding, snap)
	for queue := slices.Clone(snap.ChildTasks); len(queue) > 0; queue = queue[1:] {
		child, childErr := rt.inspectTaskSession(ctx, queue[0].Key)
		if childErr != nil {
			return agentrun.RuntimeStatus{}, childErr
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
func (rt *Runtime) Goal(ctx context.Context, options agentrun.Options) (g agentgoal.GoalState, ok bool, err error) {
	if sess, _, openErr := rt.openSession(ctx, options); openErr != nil {
		return g, false, openErr
	} else {
		return sess.Goal(ctx)
	}
}
func (rt *Runtime) UpdateGoal(ctx context.Context, options agentrun.Options, mutation agentschema.GoalMutation) (g agentgoal.GoalState, err error) {
	if sess, _, openErr := rt.openSession(ctx, options); openErr != nil {
		return g, openErr
	} else {
		return sess.UpdateGoal(ctx, mutation)
	}
}
func (rt *Runtime) ResolveAsk(ctx context.Context, options agentrun.Options, askID, status string, answers []agentconversation.HostAskAnswer, cancelReason string) (res agentconversation.HostAskResolution, err error) {
	response := agentinteraction.InteractionResponse{Cancelled: status == session.AskCancelled}
	if !response.Cancelled && len(answers) == 1 && answers[0].QuestionID == "tool-approval" {
		if len(answers[0].SelectedOptionIDs) != 1 {
			return res, agentschema.ErrInteractionStale
		}
		perm, ok := toolApprovalPermissions[strings.TrimSpace(answers[0].SelectedOptionIDs[0])]
		if !ok {
			return res, agentschema.ErrInteractionStale
		}
		response.Permission = perm
	} else if !response.Cancelled {
		response.Answers = agentconversation.InteractionAnswers(answers)
	}
	sessions, err := rt.openTaskSessions(ctx, options)
	if err != nil {
		return
	}
	var req agentinteraction.InteractionRequest
	var resolved agentinteraction.InteractionResolution
	err = agentschema.ErrInteractionStale
	for _, candidate := range sessions {
		if req, resolved, err = candidate.Respond(ctx, askID, response); !errors.Is(err, agentschema.ErrInteractionStale) {
			break
		}
	}
	if err != nil {
		return
	}
	if req.Verification != nil && resolved.Cancelled && cancelReason == "task_aborted" {
		if _, err := rt.agent.AbortTree(ctx, sessions[0].Key(), agentevent.AbortRequest{IdempotencyKey: "abort-verification:" + askID, Reason: "User cancelled the task during effect verification"}); err != nil {
			return res, err
		}
		return agentconversation.HostAskResolution{Schema: "ask.result.v1", ID: askID, Status: session.AskCancelled, CancelReason: cancelReason}, nil
	}
	if req.Verification != nil && (resolved.Cancelled || len(resolved.Answers) != 1 || len(resolved.Answers[0].Values) != 1 || (resolved.Answers[0].Values[0] != "executed" && resolved.Answers[0].Values[0] != "not_executed")) {
		return agentconversation.HostAskResolution{Schema: "ask.result.v1", ID: askID, Status: session.AskPending}, nil
	}
	return agentconversation.ProjectAskResolution(req, resolved, cancelReason), nil
}
func (rt *Runtime) ReleaseIdleForEngineSwitch(ctx context.Context, options agentrun.Options) error {
	family, err := rt.openTaskSessions(ctx, options)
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
	key := family[0].Key()
	return rt.agent.CloseSessions(ctx, agentsession.Selector{Namespace: key.Namespace, ID: key.ID})
}
func (rt *Runtime) CommandProjection(ctx context.Context, options agentrun.Options, commandID string) (out OperationProjection, found bool, err error) {
	sess, _, err := rt.openSession(ctx, options)
	if err != nil {
		return
	}
	s, ok, snapErr := sess.CommandSnapshot(ctx, commandID)
	if snapErr != nil || !ok {
		return out, false, snapErr
	}
	out = OperationProjection{mapCommandReceipt(s.Receipt), agentrun.RunPhaseRunning, !s.Started, nil, s.Output, s.FinishedAt}
	if s.Suspended {
		out.Phase = agentrun.RunPhaseSuspended
	}
	if s.Result != nil {
		o := publicResultOutcome(*s.Result, nil, s.Output, "")
		out.Phase, out.Outcome = agentrun.RunPhaseIdle, &o
	}
	return out, true, nil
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
	for _, sel := range selectors {
		if err = rt.applyBindingSelector(ctx, sel, err, false); err != nil {
			return err
		}
	}
	return err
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
	sel, err := agentrun.StoryBindingSelector(projectID, storyID, branchID)
	return rt.applyBindingSelector(ctx, sel, err, false)
}
func (rt *Runtime) DeleteStoryBindings(ctx context.Context, projectID, storyID, branchID string) error {
	sel, err := agentrun.StoryBindingSelector(projectID, storyID, branchID)
	return rt.applyBindingSelector(ctx, sel, err, true)
}
func buildRuntimeStatus(binding agentrun.RuntimeBinding, snap agentevent.SessionSnapshot) agentrun.RuntimeStatus {
	status := agentrun.RuntimeStatus{
		Binding: binding, Cursor: agentrun.Cursor(snap.Cursor), Phase: agentrun.RunPhaseIdle,
		ActiveCommandID: agentrun.CommandID(snap.ActiveCommandID), ActiveReceiptCursor: agentrun.Cursor(snap.ActiveReceiptCursor),
		ActiveOperation: agentrun.OperationID(snap.ActiveRunID), ActiveCycle: snap.ActiveCycle,
		ActiveOutput: agentrun.ActiveOutput{
			OperationID: agentrun.OperationID(snap.ActiveRunID), Cycle: snap.ActiveCycle, Content: snap.ActiveOutput.Content, Thinking: snap.ActiveOutput.Thinking,
			ContentTruncated: snap.ActiveOutput.ContentTruncated, ThinkingTruncated: snap.ActiveOutput.ThinkingTruncated, RehydrateRequired: snap.ActiveOutput.RehydrateRequired,
		},
		PendingInteractions: slices.Clone(snap.PendingInteractions),
	}
	if snap.ActiveRunID != "" {
		status.Phase = agentrun.RunPhaseRunning
		if snap.ActiveStatus == agentschema.ResultSuspended {
			status.Phase = agentrun.RunPhaseSuspended
		}
	}
	for _, it := range snap.QueuedRuns {
		status.Queue = append(status.Queue, agentrun.QueuedCommand{CommandID: agentrun.CommandID(it.CommandID), OperationID: agentrun.OperationID(it.ID), Delivery: deliveryKindMap[it.Delivery], Message: it.Text, MessageTruncated: it.TextTruncated, SteerRequested: it.InterruptRequested})
	}
	for _, t := range snap.OpenTools {
		status.OpenToolCalls = append(status.OpenToolCalls, agentrun.OpenToolCall{CallID: t.CallID, Name: t.Name, OperationID: agentrun.OperationID(t.RunID), Cycle: t.Cycle})
	}
	for _, r := range snap.RecentRuns {
		opStatus := cmp.Or(recentOpStatuses[r.Status], agentrun.OperationFailed)
		status.RecentOperations = append(status.RecentOperations, agentrun.OperationSummary{OperationID: agentrun.OperationID(r.ID), CommandID: agentrun.CommandID(r.CommandID), ReceiptCursor: agentrun.Cursor(r.ReceiptCursor), Status: opStatus, Reason: r.Reason, ReasonTruncated: r.ReasonTruncated})
	}
	if n := len(status.RecentOperations); n > 0 {
		last := status.RecentOperations[n-1]
		status.LastOperation = &last
	}
	if c := snap.Compaction; c != nil {
		status.Compaction = &agentrun.AgentCompactionState{ID: c.ID, Revision: c.Revision, Summary: c.Summary, TokensBefore: c.TokensBefore, TokensAfter: c.TokensAfter, SourceMessageCount: c.SourceMessageCount}
		if c.ContextData != nil {
			status.Compaction.ContextData = &agentrun.RestoreData{Type: c.ContextData.Type, Version: c.ContextData.Version, Data: slices.Clone(c.ContextData.Data)}
		}
	}
	return status
}
func RuntimeRecoveryActions(s agentrun.RuntimeStatus) []RuntimeRecoveryAction {
	if s.ActiveOperation != "" && s.Phase == agentrun.RunPhaseSuspended {
		id := strconv.FormatUint(uint64(s.Cursor), 10)
		return []RuntimeRecoveryAction{{RuntimeRecoveryResume, id, s.ActiveCommandID, s.ActiveOperation}, {RuntimeRecoveryAbort, id, s.ActiveCommandID, s.ActiveOperation}}
	}
	if s.ActiveOperation != "" && s.Phase == agentrun.RunPhaseRunning {
		return []RuntimeRecoveryAction{{Kind: RuntimeRecoveryAttach, CommandID: s.ActiveCommandID, OperationID: s.ActiveOperation}}
	}
	return nil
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
	return &RecoveryObservation{runtime: rt, session: sess, observation: obs, initial: obs.Snapshot, binding: binding, options: options.Normalize(options.Workspace), cancel: cancel}, nil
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
func (r *RecoveryObservation) DisplayMetadata(ctx context.Context, action RuntimeRecoveryAction) (meta RuntimeRecoveryDisplayMetadata, err error) {
	if r == nil || r.session == nil {
		return meta, ErrRuntimeProjectionUnavailable
	}
	input, found, err := r.session.RunInput(ctx, string(action.OperationID))
	if err != nil || !found {
		return meta, err
	}
	attachments := slices.Clone(input.Attachments)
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
	return RuntimeRecoveryDisplayMetadata{msg, data.TurnID, attachments}, nil
}
func (r *RecoveryObservation) Resume(ctx context.Context, action RuntimeRecoveryAction, taskID string, emit func(agentrun.Event)) (receipt agentrun.CommandReceipt, err error) {
	if r == nil || r.runtime == nil || r.session == nil {
		return receipt, ErrRuntimeProjectionUnavailable
	}
	status, err := r.CurrentStatus(ctx)
	if err != nil {
		return
	}
	if !slices.Contains(RuntimeRecoveryActions(status), action) {
		return receipt, fmt.Errorf("%w: kind=%q action_id=%q operation_id=%q", ErrRecoveryActionChanged, action.Kind, action.ActionID, action.OperationID)
	}
	options := r.options
	options.TaskID = strings.TrimSpace(taskID)
	r.terminalDelivered.Store(false)
	routedEmit := func(ev agentrun.Event) {
		if ev.Type == "done" || ev.Type == "aborted" || ev.Type == "error" || ev.Type == "suspended" {
			r.terminalDelivered.Store(true)
		}
		if emit != nil {
			emit(ev)
		}
	}
	var handle *runHandle
	switch action.Kind {
	case RuntimeRecoveryAbort:
		raw, err := r.runtime.agent.AbortTree(ctx, r.session.Key(), agentevent.AbortRequest{Reason: agentrun.AbortReasonUserRequested, IdempotencyKey: "abort:" + string(action.OperationID) + ":" + action.ActionID})
		if err != nil {
			return receipt, err
		}
		r.aborted.Store(true)
		return mapCommandReceipt(raw), nil
	case RuntimeRecoveryResume:
		handle, err = r.runtime.resumeRun(ctx, r.session, r.binding, action, options, routedEmit)
	default:
		reg := r.runtime.putRegistration(r.session.Key(), string(action.CommandID), &cycleRegistration{options: options, emit: routedEmit}, false)
		reg.mu.Lock()
		reg.options, reg.emit = options, routedEmit
		p := reg.projector
		reg.mu.Unlock()
		p.SetEmit(routedEmit)
		if attached, found, attachErr := r.session.AttachRun(ctx, string(action.OperationID)); attachErr != nil || !found {
			err = cmp.Or(attachErr, agentschema.ErrNoActiveRun)
		} else {
			handle = r.runtime.trackRun(r.session, attached, reg, "")
		}
	}
	if err != nil {
		return
	}
	r.mu.Lock()
	r.handle = handle
	r.mu.Unlock()
	return mapCommandReceipt(handle.run.Receipt()), nil
}
func (r *RecoveryObservation) Wait(ctx context.Context, emit func(agentrun.Event)) agentrun.Outcome {
	if r == nil || r.runtime == nil || r.session == nil {
		return failOutcome(ErrRuntimeProjectionUnavailable)
	}
	ctx = cmp.Or(ctx, context.Background())
	emitTerm := func(o agentrun.Outcome) agentrun.Outcome {
		if emit != nil {
			reason := o.Reason
			if reason == "" && o.Error != nil {
				reason = o.Error.Error()
			}
			emit(agentrun.TerminalEvent(o.Status, reason, ""))
		}
		return o
	}
	if r.aborted.Load() {
		return emitTerm(agentrun.NewOutcome(agentrun.OutcomeAborted, nil, agentrun.AbortReasonUserRequested, "", ""))
	}
	r.mu.Lock()
	handle, initial := r.handle, r.initial
	r.mu.Unlock()
	if handle != nil {
		outcome := r.runtime.wait(ctx, handle)
		if !r.terminalDelivered.Load() {
			var regs []*cycleRegistration
			select {
			case <-handle.done:
				regs = handle.completedRegistrations
			default:
				r.runtime.mu.RLock()
				regs = r.runtime.runCycleRegistrationsLocked(handle.run.ID(), handle.registration)
				r.runtime.mu.RUnlock()
			}
			if !slices.ContainsFunc(regs, func(reg *cycleRegistration) bool { return reg.getProjector().TerminalProjected() }) {
				emitTerm(outcome)
			}
		}
		return outcome
	}
	if initial.ActiveRunID == "" && len(initial.QueuedRuns) == 0 && len(initial.RecentRuns) > 0 {
		settled := initial.RecentRuns[len(initial.RecentRuns)-1]
		return emitTerm(publicResultOutcome(agent.Result{Status: settled.Status, Reason: settled.Reason}, nil, "", ""))
	}
	for {
		select {
		case event, ok := <-r.observation.Events:
			if !ok {
				return emitTerm(failOutcome(errors.New("Agent recovery observation closed before settlement")))
			}
			if settled, ok := event.Payload.(agentevent.RunSettled); ok && event.Cursor > initial.Cursor {
				return emitTerm(publicResultOutcome(agent.Result{Status: settled.Status, Reason: settled.Reason}, nil, "", ""))
			}
		case obsErr, ok := <-r.observation.Errors:
			if ok && obsErr != nil {
				return emitTerm(failOutcome(obsErr))
			}
		case <-ctx.Done():
			return agentrun.NewOutcome(agentrun.OutcomeAborted, ctx.Err(), ctx.Err().Error(), "", "")
		}
	}
}
func (rt *Runtime) resumeRun(ctx context.Context, sess *agent.Session, binding agentrun.RuntimeBinding, action RuntimeRecoveryAction, options agentrun.Options, emit func(agentrun.Event)) (*runHandle, error) {
	input, found, err := sess.RunInput(ctx, string(action.OperationID))
	if err != nil || !found {
		return nil, cmp.Or(err, agentschema.ErrNoActiveRun)
	}
	data, err := agentlifecycle.DecodeTurnHostData(input)
	if err != nil {
		return nil, err
	}
	commandID := input.IdempotencyKey
	cycle, _, _ := rt.registration(sess.Key(), commandID).snapshotCycle()
	if cycle.Conversation == nil {
		if cycle, err = rt.restoreCycle(ctx, binding, agent.PrepareRequest{Run: agentschema.RunView{ID: string(action.OperationID)}, Reason: agent.TurnReasonFollowUp}, data, commandID, options, emit); err != nil {
			return nil, err
		}
	}
	cycle.Options = mergeCycleRoute(cycle.Options, options)
	if err := loadCanonicalMessages(ctx, sess, cycle.Conversation); err != nil {
		return nil, fmt.Errorf("restore canonical conversation before continuing Agent Run: %w", err)
	}
	reg := newBoundRegistration(&cycle, turnToCommand[data.Kind], emit)
	rt.inputMu.Lock()
	defer rt.inputMu.Unlock()
	rt.putRegistration(sess.Key(), commandID, reg, true)
	run, err := rt.agent.ResumeTree(ctx, sess.Key(), agent.ResumeRequest{RunID: string(action.OperationID), IdempotencyKey: "resume:" + string(action.OperationID) + ":" + action.ActionID})
	if err != nil {
		rt.forgetRegistration(sess.Key(), commandID, reg)
		return nil, err
	}
	return rt.trackRun(sess, run, reg, ""), nil
}
