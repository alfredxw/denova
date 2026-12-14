package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	agentengine "github.com/alfredxw/denova/agent/engine"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentasync "github.com/alfredxw/denova/agent/internal/async"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

const (
	sessionControlRecord         = "session.control"
	writerClosedBeforeActivation = "Agent Session writer closed before task activation"
)

type SuspendRequest struct{ RunID, Reason, IdempotencyKey string }
type ResumeRequest struct{ RunID, IdempotencyKey string }

type Suspension struct {
	Session agentsession.Key
	RunID   string
	Status  agentschema.ResultStatus
	Receipt agentevent.CommandReceipt
}

type persistedSessionControl struct {
	persistedControlReceipt
	Kind   string `json:"kind"`
	Reason string `json:"reason,omitempty"`
}

type persistedTreeControl struct {
	persistedSessionControl
	TreeID     string   `json:"tree_id"`
	RunIDs     []string `json:"run_ids,omitempty"`
	superseded bool
}

func (c persistedTreeControl) sealed() bool { return c.Kind == "suspend_tree" || c.Kind == "abort_tree" }
func isTreeControlKind(kind string) bool {
	return kind == "suspend_tree" || kind == "resume_tree" || kind == "abort_tree" || kind == "release_tree"
}

func (s *Session) checkControlIdempotencyLocked(id, hash string) (agentevent.CommandReceipt, bool, error) {
	if prev, found := s.controlReceipts[id]; found {
		if prev.Hash != hash {
			return agentevent.CommandReceipt{}, true, ErrIdempotencyConflict
		}
		return prev.Receipt, true, nil
	}
	if s.inputs[id] != nil {
		return agentevent.CommandReceipt{}, true, ErrIdempotencyConflict
	}
	return agentevent.CommandReceipt{}, false, nil
}

func (s *Session) acceptControlLocked(ctx context.Context, kind, runID, id, reason string) (agentevent.CommandReceipt, error) {
	id = normalizeCommandID(id, "command")
	if err := agentexecution.ValidateIdempotencyKey(id); err != nil {
		return agentevent.CommandReceipt{}, err
	}
	hash, err := agentschema.HashCanonical(struct{ Kind, RunID, Reason string }{kind, runID, reason})
	if err != nil {
		return agentevent.CommandReceipt{}, err
	}
	if prev, found, err := s.checkControlIdempotencyLocked(id, hash); found || err != nil {
		return prev, err
	}
	ctrl := persistedSessionControl{
		persistedControlReceipt: persistedControlReceipt{Receipt: agentevent.CommandReceipt{CommandID: id, RunID: runID, Cursor: s.cursor + 1}, Hash: hash},
		Kind:                    kind, Reason: reason,
	}
	if err := s.appendRecordLocked(ctx, sessionControlRecord, ctrl); err != nil {
		return agentevent.CommandReceipt{}, err
	}
	s.controlReceipts[id], s.cursor, s.lastControl = ctrl.persistedControlReceipt, ctrl.Receipt.Cursor, ctrl
	return ctrl.Receipt, nil
}

func (s *Session) replayControl(data json.RawMessage) error {
	var ctrl persistedSessionControl
	if err := json.Unmarshal(data, &ctrl); err != nil {
		return err
	}
	if ctrl.Receipt.CommandID == "" || ctrl.Hash == "" {
		return errors.New("invalid Agent control receipt")
	}
	switch {
	case ctrl.Kind == "suspend" || ctrl.Kind == "resume" || ctrl.Kind == "abort":
	case isTreeControlKind(ctrl.Kind):
		var tree persistedTreeControl
		if err := json.Unmarshal(data, &tree); err != nil {
			return err
		}
		if tree.TreeID == "" {
			return errors.New("Agent tree control has no command identity")
		}
		s.treeControl = tree
	default:
		return errors.New("unsupported persisted Agent control")
	}
	s.controlReceipts[ctrl.Receipt.CommandID], s.lastControl, s.cursor = ctrl.persistedControlReceipt, ctrl, max(s.cursor, ctrl.Receipt.Cursor)
	return nil
}

func (s *Session) SuspendAndClose(ctx context.Context, req SuspendRequest) (Suspension, error) {
	return s.suspendAndClose(ctx, req, nil)
}

func (s *Session) suspendAndClose(ctx context.Context, req SuspendRequest, stopDescendants func() error) (Suspension, error) {
	ctx, err := commandContext(ctx)
	if err != nil {
		return Suspension{}, err
	}
	if s == nil {
		return Suspension{}, agentschema.ErrSessionClosed
	}
	reason := defaultString(req.Reason, "Agent Session suspended")
	s.mu.Lock()
	if prev, found := s.controlReceipts[strings.TrimSpace(req.IdempotencyKey)]; found &&
		(s.lastControl.Receipt.Cursor > prev.Receipt.Cursor || s.active == nil || (req.RunID != "" && s.active.id != req.RunID)) {
		runID := defaultString(req.RunID, prev.Receipt.RunID)
		receipt, err := s.acceptControlLocked(ctx, "suspend", runID, req.IdempotencyKey, reason)
		s.mu.Unlock()
		return Suspension{Session: s.Key(), RunID: runID, Status: agentschema.ResultSuspended, Receipt: receipt}, err
	}
	run := s.active
	if req.RunID != "" && (run == nil || run.id != req.RunID) {
		s.mu.Unlock()
		return Suspension{}, agentschema.ErrNoActiveRun
	}
	runID := req.RunID
	if run != nil {
		runID = run.id
	}
	res := Suspension{Session: s.Key(), RunID: runID, Status: agentschema.ResultSuspended, Receipt: s.lastControl.Receipt}
	if s.closed || s.closing {
		if _, accepted := s.controlReceipts[req.IdempotencyKey]; !accepted {
			s.mu.Unlock()
			return Suspension{}, agentschema.ErrSessionClosed
		}
		if res.Receipt, err = s.acceptControlLocked(ctx, "suspend", runID, req.IdempotencyKey, reason); err != nil {
			s.mu.Unlock()
			return Suspension{}, err
		}
	}
	if s.closed {
		err = s.closeErr
		s.mu.Unlock()
		return res, err
	}
	if !s.closing {
		if res.Receipt, err = s.acceptControlLocked(ctx, "suspend", runID, req.IdempotencyKey, reason); err != nil {
			s.mu.Unlock()
			return Suspension{}, err
		}
		s.closing, s.closeDone = true, make(chan struct{})
		if run != nil {
			run.mu.Lock()
			run.suspendReason = reason
			run.mu.Unlock()
		}
		agentasync.SafeGo(func() { s.completeSuspension(run, stopDescendants) }, func(err error) {
			slog.Error("Agent Session suspension failed", "session_id", s.key.ID, "error", err)
			s.mu.Lock()
			s.closeErr = err
			close(s.closeDone)
			s.mu.Unlock()
		})
	}
	done := s.closeDone
	s.mu.Unlock()
	select {
	case <-done:
		s.mu.RLock()
		err := s.closeErr
		s.mu.RUnlock()
		return res, err
	case <-ctx.Done():
		return res, ctx.Err()
	}
}

func (s *Session) completeSuspension(run *Run, stopDescendants func() error) {
	if run != nil && !run.isSuspended() && !run.isSettled() {
		select {
		case run.controls <- agentengine.Control{Kind: agentengine.ControlSuspend}:
		case <-run.executionDone:
		}
	}
	var err error
	if stopDescendants != nil {
		err = stopDescendants()
	}
	if run != nil {
		<-run.executionDone
		run.mu.RLock()
		err = errors.Join(err, run.err)
		run.mu.RUnlock()
	}
	if err != nil && stopDescendants != nil {
		s.mu.Lock()
		s.closeErr, s.closing = err, false
		close(s.closeDone)
		s.mu.Unlock()
		if run != nil {
			run.endHandle()
		}
		return
	}
	err = errors.Join(err, s.closeWriterWithReason("Agent Session suspended before task activation"))
	if run != nil {
		run.mu.Lock()
		run.err = err
		run.mu.Unlock()
		run.endHandle()
	}
	s.mu.Lock()
	s.closeErr = err
	close(s.closeDone)
	s.mu.Unlock()
}

func (s *Session) closeWriterWithReason(pendingReason string) error {
	err := s.log.Close()
	s.mu.Lock()
	s.closed = true
	pending := append([]*Run(nil), s.pending...)
	for id, obs := range s.observers {
		delete(s.observers, id)
		close(obs.events)
		close(obs.errors)
	}
	s.mu.Unlock()
	for _, r := range pending {
		if r.isSettled() {
			continue
		}
		r.mu.Lock()
		r.result = agentschema.Result{Status: agentschema.ResultSuspended, Reason: pendingReason}
		r.mu.Unlock()
		r.cancel()
		r.endHandle()
	}
	canonical, _ := agentsession.CanonicalKey(s.key)
	s.agent.mu.Lock()
	if s.agent.sessions[canonical] == s {
		delete(s.agent.sessions, canonical)
	}
	s.agent.mu.Unlock()
	return err
}

func (run *Run) suspendExecution() {
	err := run.persistEngineTranscript()
	run.mu.Lock()
	run.result, run.err = agentschema.Result{Status: agentschema.ResultSuspended, Reason: run.suspendReason}, err
	run.mu.Unlock()
	run.cancel()
}

func (s *Session) ResumeRun(ctx context.Context, req ResumeRequest) (*Run, error) {
	run, _, err := s.resumeRunCommand(ctx, req, "")
	return run, err
}

func (s *Session) ResumeRunWithReceipt(ctx context.Context, req ResumeRequest) (*Run, agentevent.CommandReceipt, error) {
	return s.resumeRunCommand(ctx, req, "")
}

func (s *Session) resumeRunCommand(ctx context.Context, req ResumeRequest, treeID string) (*Run, agentevent.CommandReceipt, error) {
	ctx, err := commandContext(ctx)
	if err != nil {
		return nil, agentevent.CommandReceipt{}, err
	}
	if err := s.usable(); err != nil {
		return nil, agentevent.CommandReceipt{}, err
	}
	s.agent.admissionMu.Lock()
	defer s.agent.admissionMu.Unlock()
	if sealed, err := s.agent.treeSealed(ctx, s.key, treeID); err != nil {
		return nil, agentevent.CommandReceipt{}, err
	} else if sealed {
		return nil, agentevent.CommandReceipt{}, agentschema.ErrSessionBusy
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.closed {
		return nil, agentevent.CommandReceipt{}, agentschema.ErrSessionClosed
	}
	if _, found := s.controlReceipts[strings.TrimSpace(req.IdempotencyKey)]; found {
		receipt, err := s.acceptControlLocked(ctx, "resume", req.RunID, req.IdempotencyKey, "")
		return s.runs[req.RunID], receipt, err
	}
	prev := s.runs[strings.TrimSpace(req.RunID)]
	if prev == nil {
		return nil, agentevent.CommandReceipt{}, agentschema.ErrNoActiveRun
	}
	if prev.isSettled() {
		return nil, agentevent.CommandReceipt{}, agentschema.ErrRunSettled
	}
	if s.active != nil && s.active != prev {
		return nil, agentevent.CommandReceipt{}, agentschema.ErrSessionBusy
	}
	receipt, err := s.acceptControlLocked(ctx, "resume", prev.id, req.IdempotencyKey, "")
	if err != nil {
		return nil, agentevent.CommandReceipt{}, err
	}
	if s.lastControl.Receipt.Cursor > receipt.Cursor || (!prev.isSuspended() && s.active == prev) {
		return prev, receipt, nil
	}
	run := newPublicRun(s, prev.id, prev.commandID, prev.input, prev.delivery, runUsesSession)
	run.receipt, run.startedAt, run.cycle, run.snapshot = prev.receipt, prev.startedAt, prev.cycle, prev.snapshot
	run.resuming, run.treeResumeID = run.cycle > 0, treeID
	run.tools, run.responses, run.interactions = prev.tools, prev.responses, prev.interactions
	s.runs[run.id], s.active = run, run
	s.removePendingLocked(prev)
	for i, pending := range s.pending {
		if !pending.isSuspended() {
			pending.treeResumeID = treeID
			continue
		}
		fresh := newPublicRun(s, pending.id, pending.commandID, pending.input, pending.delivery, pending.ownership)
		fresh.receipt, fresh.treeResumeID = pending.receipt, treeID
		s.pending[i], s.runs[fresh.id] = fresh, fresh
	}
	run.startAsync()
	return run, receipt, nil
}

func (s *Session) acceptTreeControl(ctx context.Context, kind, treeID, commandID, reason string) (persistedTreeControl, error) {
	s.agent.admissionMu.Lock()
	defer s.agent.admissionMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return persistedTreeControl{}, agentschema.ErrSessionClosed
	}
	hash, err := agentschema.HashCanonical(struct{ Kind, TreeID, Reason string }{kind, treeID, reason})
	if err != nil {
		return persistedTreeControl{}, err
	}
	if prev, found, err := s.checkControlIdempotencyLocked(commandID, hash); err != nil {
		return persistedTreeControl{}, err
	} else if found {
		if s.treeControl.Receipt.CommandID == commandID {
			return s.treeControl, nil
		}
		return persistedTreeControl{TreeID: treeID, superseded: true, persistedSessionControl: persistedSessionControl{
			persistedControlReceipt: persistedControlReceipt{Receipt: prev, Hash: hash}, Kind: kind, Reason: reason,
		}}, nil
	}
	if err := agentexecution.ValidateIdempotencyKey(commandID); err != nil {
		return persistedTreeControl{}, err
	}
	ctrl := persistedTreeControl{TreeID: treeID, persistedSessionControl: persistedSessionControl{
		persistedControlReceipt: persistedControlReceipt{Receipt: agentevent.CommandReceipt{CommandID: commandID, Cursor: s.cursor + 1}, Hash: hash},
		Kind:                    kind, Reason: reason,
	}}
	if s.active != nil && !s.active.isSettled() {
		ctrl.Receipt.RunID, ctrl.RunIDs = s.active.id, append(ctrl.RunIDs, s.active.id)
	}
	for _, r := range s.pending {
		if !r.isSettled() {
			ctrl.RunIDs = append(ctrl.RunIDs, r.id)
		}
	}
	if err := s.appendRecordLocked(ctx, sessionControlRecord, ctrl); err != nil {
		return persistedTreeControl{}, err
	}
	var completedID string
	if kind == "resume_tree" && len(s.treeControl.RunIDs) > 0 {
		completedID = s.treeControl.RunIDs[0]
	}
	s.treeControl, s.controlReceipts[commandID], s.cursor = ctrl, ctrl.persistedControlReceipt, ctrl.Receipt.Cursor
	if completedID != "" {
		next, err := s.advancePendingLocked(completedID)
		if err != nil {
			return ctrl, err
		}
		if next != nil {
			next.startAsync()
		}
	}
	return ctrl, nil
}

func (owner *Agent) SuspendTree(ctx context.Context, key agentsession.Key, req SuspendRequest) (Suspension, error) {
	root, err := owner.Session(ctx, key)
	if err != nil {
		return Suspension{}, err
	}
	req.IdempotencyKey = normalizeCommandID(req.IdempotencyKey, "suspend-tree")
	req.Reason = defaultString(req.Reason, "Agent task tree suspended")
	if req.RunID != "" {
		root.mu.RLock()
		ok := root.active != nil && root.active.id == req.RunID
		root.mu.RUnlock()
		if !ok {
			return Suspension{}, agentschema.ErrNoActiveRun
		}
	}
	ctrl, err := root.acceptTreeControl(ctx, "suspend_tree", req.IdempotencyKey, req.IdempotencyKey, req.Reason)
	if err != nil || ctrl.superseded {
		return Suspension{Session: root.Key(), RunID: ctrl.Receipt.RunID, Status: agentschema.ResultSuspended, Receipt: ctrl.Receipt}, err
	}
	req.IdempotencyKey = ctrl.TreeID + ":session"
	res, err := root.suspendAndClose(ctx, req, func() error {
		return owner.forEachDescendant(context.Background(), key, func(child *Session) error {
			child.mu.RLock()
			independent := child.lastControl.Kind == "suspend" && child.treeControl.TreeID != ctrl.TreeID
			child.mu.RUnlock()
			if independent {
				return child.closeWriterWithReason(writerClosedBeforeActivation)
			}
			if _, err := child.acceptTreeControl(context.Background(), "suspend_tree", ctrl.TreeID, ctrl.TreeID, req.Reason); err != nil {
				return err
			}
			_, err := child.SuspendAndClose(context.Background(), SuspendRequest{Reason: req.Reason, IdempotencyKey: ctrl.TreeID + ":session"})
			return err
		})
	})
	res.Receipt = ctrl.Receipt
	return res, err
}

func (owner *Agent) ResumeTree(ctx context.Context, key agentsession.Key, req ResumeRequest) (*Run, error) {
	root, err := owner.Session(ctx, key)
	if err != nil {
		return nil, err
	}
	root.mu.RLock()
	ctrl := root.treeControl
	root.mu.RUnlock()
	if ctrl.Kind != "suspend_tree" && ctrl.Kind != "resume_tree" {
		return root.ResumeRun(ctx, req)
	}
	req.IdempotencyKey = normalizeCommandID(req.IdempotencyKey, "resume-tree")
	root.mu.RLock()
	prev, repeated := root.controlReceipts[req.IdempotencyKey]
	root.mu.RUnlock()
	if repeated {
		hash, err := agentschema.HashCanonical(struct{ Kind, TreeID, Reason string }{"resume_tree", ctrl.TreeID, ""})
		if err != nil {
			return nil, err
		}
		if prev.Hash != hash {
			return nil, ErrIdempotencyConflict
		}
	}
	keys, err := owner.descendantKeys(ctx, key)
	if err != nil {
		return nil, err
	}
	for _, ck := range keys {
		child, err := owner.Session(ctx, ck)
		if err != nil {
			return nil, err
		}
		child.mu.RLock()
		childCtrl, idle := child.treeControl, child.active == nil
		child.mu.RUnlock()
		if childCtrl.TreeID != ctrl.TreeID || childCtrl.Kind != "suspend_tree" {
			if idle {
				if err := child.closeWriterWithReason(writerClosedBeforeActivation); err != nil {
					return nil, err
				}
			}
			continue
		}
		if len(childCtrl.RunIDs) != 0 {
			if _, _, err := child.resumeRunCommand(ctx, ResumeRequest{RunID: childCtrl.RunIDs[0], IdempotencyKey: req.IdempotencyKey + ":run"}, ctrl.TreeID); err != nil && !errors.Is(err, agentschema.ErrRunSettled) {
				return nil, err
			}
		}
		if _, err := child.acceptTreeControl(ctx, "resume_tree", ctrl.TreeID, req.IdempotencyKey, ""); err != nil {
			return nil, err
		}
		if len(childCtrl.RunIDs) == 0 {
			if err := child.closeWriterWithReason(writerClosedBeforeActivation); err != nil {
				return nil, err
			}
		}
	}
	run, _, err := root.resumeRunCommand(ctx, ResumeRequest{RunID: defaultString(req.RunID, ctrl.Receipt.RunID), IdempotencyKey: req.IdempotencyKey + ":run"}, ctrl.TreeID)
	if err != nil {
		return nil, err
	}
	_, err = root.acceptTreeControl(ctx, "resume_tree", ctrl.TreeID, req.IdempotencyKey, "")
	return run, err
}

func (owner *Agent) AbortTree(ctx context.Context, key agentsession.Key, req agentevent.AbortRequest) (agentevent.CommandReceipt, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	root, err := owner.Session(ctx, key)
	if err != nil {
		return agentevent.CommandReceipt{}, err
	}
	req.IdempotencyKey = normalizeCommandID(req.IdempotencyKey, "abort-tree")
	req.Reason = defaultString(req.Reason, "Agent task tree aborted")
	ctrl, err := root.acceptTreeControl(ctx, "abort_tree", req.IdempotencyKey, req.IdempotencyKey, req.Reason)
	if err != nil || ctrl.superseded {
		return ctrl.Receipt, err
	}
	done := make(chan error, 1)
	agentasync.SafeGo(func() {
		failures := owner.forEachDescendant(context.Background(), key, func(child *Session) error {
			if _, err := child.acceptTreeControl(context.Background(), "abort_tree", ctrl.TreeID, ctrl.TreeID, req.Reason); err != nil {
				return err
			}
			return child.closeForTree(ctrl.TreeID)
		})
		if failures == nil {
			failures = root.closeForTree(ctrl.TreeID)
		}
		done <- failures
	}, func(err error) { slog.Error("Agent task tree cancellation failed", "error", err); done <- err })
	select {
	case err := <-done:
		return ctrl.Receipt, err
	case <-ctx.Done():
		return ctrl.Receipt, ctx.Err()
	}
}

func (owner *Agent) forEachDescendant(ctx context.Context, root agentsession.Key, fn func(*Session) error) error {
	keys, err := owner.descendantKeys(ctx, root)
	if err != nil {
		return err
	}
	var failures error
	for _, ck := range keys {
		child, openErr := owner.Session(ctx, ck)
		if openErr != nil {
			failures = errors.Join(failures, openErr)
			continue
		}
		failures = errors.Join(failures, fn(child))
	}
	return failures
}

func (owner *Agent) descendantKeys(ctx context.Context, root agentsession.Key) ([]agentsession.Key, error) {
	queue, seen := []agentsession.Key{root}, make(map[string]bool)
	for i := 0; i < len(queue); i++ {
		s, err := owner.Session(ctx, queue[i])
		if err != nil {
			return nil, err
		}
		tasks, err := s.PendingChildTasks(ctx)
		if err != nil {
			return nil, err
		}
		for _, task := range tasks {
			canonical, err := agentsession.CanonicalKey(task.Key)
			if err != nil {
				return nil, err
			}
			if !seen[canonical] {
				seen[canonical] = true
				queue = append(queue, task.Key)
			}
		}
	}
	keys := queue[1:]
	sort.Slice(keys, func(i, j int) bool { return sessionTreeDepth(keys[i]) > sessionTreeDepth(keys[j]) })
	return keys, nil
}

// treeSealed checks the session and its ancestor chain under admissionMu.
func (owner *Agent) treeSealed(ctx context.Context, key agentsession.Key, permit string) (bool, error) {
	for depth := 0; depth <= agentsession.MaxAttributes; depth++ {
		var s *Session
		if canonical, err := agentsession.CanonicalKey(key); err == nil {
			owner.mu.RLock()
			s = owner.sessions[canonical]
			owner.mu.RUnlock()
		}
		if s == nil {
			var err error
			if s, err = owner.Session(ctx, key); err != nil {
				return false, err
			}
		}
		s.mu.RLock()
		ctrl := s.treeControl
		s.mu.RUnlock()
		if ctrl.sealed() && (permit == "" || permit != ctrl.TreeID) {
			return true, nil
		}
		if strings.TrimSpace(key.Attributes[ParentSessionAttribute]) == "" {
			return false, nil
		}
		var err error
		if key, err = ParentSessionKey(key); err != nil {
			return false, err
		}
	}
	return false, errors.New("Agent task parent chain exceeds the identity limit")
}

type resumeTreePermitKey struct{}

func resumeTreePermit(ctx context.Context) string {
	permit, _ := ctx.Value(resumeTreePermitKey{}).(string)
	return permit
}

func (run *Run) admitWork(ctx context.Context) error {
	owner := run.session.agent
	owner.admissionMu.Lock()
	defer owner.admissionMu.Unlock()
	if sealed, err := owner.treeSealed(ctx, run.session.key, run.treeResumeID); err != nil || !sealed {
		return err
	}
	run.mu.Lock()
	run.suspendReason = fmt.Sprintf("Agent task tree admission is suspended for Run %s", run.id)
	run.mu.Unlock()
	return context.Canceled
}
