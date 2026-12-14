package lifecycle

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	agentengine "github.com/alfredxw/denova/agent/engine"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

const (
	// ParentSessionAttribute is the reserved child Session identity edge used by lifecycle tree operations.
	ParentSessionAttribute  = "parent_session"
	sessionChildTasksRecord = "session.child_tasks"
	maxTaskCompletionIDBytes = 1024
)

// ChildSessionAttributes encodes the exact canonical parent Session identity.
func ChildSessionAttributes(parent agentsession.Key) (map[string]string, error) {
	parent, err := agentsession.NormalizeKey(parent)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(parent)
	if err != nil {
		return nil, fmt.Errorf("encode parent Agent Session: %w", err)
	}
	return map[string]string{ParentSessionAttribute: base64.RawURLEncoding.EncodeToString(encoded)}, nil
}

// ParentSessionKey decodes the exact parent identity of a child Session.
func ParentSessionKey(child agentsession.Key) (agentsession.Key, error) {
	encoded := strings.TrimSpace(child.Attributes[ParentSessionAttribute])
	if encoded == "" {
		return agentsession.Key{}, errors.New("Agent child Session has no parent identity")
	}
	data, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return agentsession.Key{}, fmt.Errorf("decode parent Agent Session: %w", err)
	}
	var parent agentsession.Key
	if err := json.Unmarshal(data, &parent); err != nil {
		return agentsession.Key{}, fmt.Errorf("decode parent Agent Session: %w", err)
	}
	if parent, err = agentsession.NormalizeKey(parent); err != nil {
		return agentsession.Key{}, fmt.Errorf("decode parent Agent Session: %w", err)
	}
	return parent, nil
}

// ChildTask is a parent's durable completion obligation.
type ChildTask struct {
	Key agentsession.Key `json:"key"`
}

type childAdoptionCatalogKey struct{}

type childTasks struct {
	Initialized bool                 `json:"initialized"`
	Pending     map[string]ChildTask `json:"pending,omitempty"`
}

func (s *Session) verifyChildOwnership(childKey agentsession.Key) error {
	parent, err := ParentSessionKey(childKey)
	if err != nil {
		return err
	}
	parentID, _ := agentsession.CanonicalKey(parent)
	selfID, _ := agentsession.CanonicalKey(s.key)
	if parentID != selfID {
		return fmt.Errorf("child task does not belong to this Session")
	}
	return nil
}

func (s *Session) RegisterChildTask(ctx context.Context, child ChildTask) error {
	if _, err := s.PendingChildTasks(ctx); err != nil {
		return err
	}
	key, err := agentsession.NormalizeKey(child.Key)
	if err != nil {
		return err
	}
	if err := s.verifyChildOwnership(key); err != nil {
		return err
	}
	child.Key = key
	id, _ := agentsession.CanonicalKey(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, found := s.recovery.Children.Pending[id]; found {
		return nil
	}
	next := s.recovery.Children.clone()
	next.Pending[id] = child
	return s.appendRecordLocked(ctx, sessionChildTasksRecord, next)
}

func (s *Session) PendingChildTasks(ctx context.Context) ([]ChildTask, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.childTasksMu.Lock()
	defer s.childTasksMu.Unlock()
	s.mu.RLock()
	state, rev := s.recovery.Children.clone(), s.revision
	s.mu.RUnlock()
	if state.Initialized {
		return state.values(), nil
	}
	state.Initialized = true
	if rev != 0 {
		catalog, inherited := ctx.Value(childAdoptionCatalogKey{}).(map[string][]agentsession.Key)
		if !inherited {
			keys, err := s.agent.ListSessions(ctx, agentsession.Selector{All: true})
			if err != nil {
				return nil, err
			}
			catalog = make(map[string][]agentsession.Key)
			for _, k := range keys {
				if k.Attributes[ParentSessionAttribute] == "" {
					continue
				}
				if parent, err := ParentSessionKey(k); err == nil {
					canonical, _ := agentsession.CanonicalKey(parent)
					catalog[canonical] = append(catalog[canonical], k)
				}
			}
			ctx = context.WithValue(ctx, childAdoptionCatalogKey{}, catalog)
		}
		self, _ := agentsession.CanonicalKey(s.key)
		for _, k := range catalog[self] {
			child, err := s.agent.Session(ctx, k)
			if err != nil {
				return nil, err
			}
			pending, err := child.PendingChildTasks(ctx)
			if err != nil {
				return nil, err
			}
			snap, err := child.Snapshot(ctx)
			if err != nil {
				return nil, err
			}
			results, err := s.PendingChildTaskResults(ctx, child)
			if err != nil {
				return nil, err
			}
			if snap.ActiveRunID != "" || len(snap.QueuedRuns) != 0 || len(snap.PendingInteractions) != 0 || len(pending) != 0 || len(results) != 0 {
				id, _ := agentsession.CanonicalKey(k)
				state.Pending[id] = ChildTask{Key: k}
			} else if err := child.Close(ctx); err != nil {
				return nil, err
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.appendRecordLocked(ctx, sessionChildTasksRecord, state); err != nil {
		return nil, err
	}
	return state.values(), nil
}

func (s *Session) releaseChildTask(ctx context.Context, key agentsession.Key) error {
	id, err := agentsession.CanonicalKey(key)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, found := s.recovery.Children.Pending[id]; !found {
		return nil
	}
	next := s.recovery.Children.clone()
	delete(next.Pending, id)
	return s.appendRecordLocked(ctx, sessionChildTasksRecord, next)
}

func (s *Session) RetireChildTask(ctx context.Context, child *Session) (bool, error) {
	if child == nil || child.agent == nil {
		return false, fmt.Errorf("child task Session is required")
	}
	child.agent.admissionMu.Lock()
	defer child.agent.admissionMu.Unlock()
	snap, err := child.Snapshot(ctx)
	if err != nil {
		return false, err
	}
	pending, err := child.PendingChildTasks(ctx)
	if err != nil {
		return false, err
	}
	results, err := s.PendingChildTaskResults(ctx, child)
	if err != nil {
		return false, err
	}
	if len(snap.RecentRuns) == 0 || snap.ActiveRunID != "" || len(snap.QueuedRuns) != 0 || len(snap.PendingInteractions) != 0 || len(pending) != 0 || len(results) != 0 {
		return false, nil
	}
	if err := s.releaseChildTask(ctx, child.key); err != nil {
		return false, err
	}
	return true, child.Close(ctx)
}

func (s *Session) DiscardRejectedChildTask(ctx context.Context, child *Session) (bool, error) {
	if child == nil || child.agent == nil {
		return false, fmt.Errorf("child task Session is required")
	}
	child.agent.admissionMu.Lock()
	defer child.agent.admissionMu.Unlock()
	if _, err := s.PendingChildTaskResults(ctx, child); err != nil {
		return false, err
	}
	pending, err := child.PendingChildTasks(ctx)
	if err != nil {
		return false, err
	}
	child.mu.RLock()
	empty := len(child.recovery.Inputs) == 0 && len(child.recovery.Runs) == 0 && child.storageErr == nil
	child.mu.RUnlock()
	if !empty || len(pending) != 0 {
		return false, nil
	}
	if err := s.releaseChildTask(ctx, child.key); err != nil {
		return false, err
	}
	return true, child.Delete(ctx)
}

func (s *Session) PendingChildTaskResults(ctx context.Context, child *Session) ([]agentevent.RunSummary, error) {
	if child == nil {
		return nil, fmt.Errorf("child task Session is required")
	}
	if err := s.verifyChildOwnership(child.key); err != nil {
		return nil, err
	}
	child.mu.RLock()
	var runs []RecoveryRun
	for _, r := range child.recovery.Runs {
		if r.Settlement != 0 && r.Status != agentschema.ResultSuspended {
			runs = append(runs, r)
		}
	}
	child.mu.RUnlock()
	sort.Slice(runs, func(i, j int) bool { return runs[i].Settlement < runs[j].Settlement })
	var results []agentevent.RunSummary
	for _, r := range runs {
		id := agentschema.TaskCompletionID(child.key.Attributes["agent"], child.key.ID, r.Receipt.RunID)
		s.mu.RLock()
		_, delivered := s.taskCompletions.delivered[id]
		s.mu.RUnlock()
		if delivered {
			continue
		}
		turn, err := child.readSettledTurn(ctx, r.Settlement)
		if err != nil {
			return nil, err
		}
		results = append(results, agentevent.RunSummary{ID: turn.RunID, CommandID: turn.CommandID, ReceiptCursor: r.Receipt.Cursor, Status: turn.Status, Reason: turn.Reason, Output: turn.Output})
	}
	return results, nil
}

func (st childTasks) clone() childTasks {
	res := childTasks{Initialized: st.Initialized, Pending: make(map[string]ChildTask, len(st.Pending))}
	for id, c := range st.Pending {
		c.Key.Attributes = agentschema.CloneStringMap(c.Key.Attributes)
		res.Pending[id] = c
	}
	return res
}

func (st childTasks) values() []ChildTask {
	out := make([]ChildTask, 0, len(st.Pending))
	for _, c := range st.Pending {
		c.Key.Attributes = agentschema.CloneStringMap(c.Key.Attributes)
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key.ID < out[j].Key.ID })
	return out
}

func decodeChildTasks(data json.RawMessage) (childTasks, error) {
	var st childTasks
	if err := json.Unmarshal(data, &st); err != nil {
		return st, err
	}
	if !st.Initialized {
		return st, fmt.Errorf("child task checkpoint is not initialized")
	}
	for id, c := range st.Pending {
		if canonical, err := agentsession.CanonicalKey(c.Key); err != nil || canonical != id {
			return st, fmt.Errorf("invalid child task checkpoint identity")
		}
	}
	return st, nil
}

type taskCompletionMailbox struct {
	pending     map[string]agentschema.TaskCompletion
	order       []string
	delivered   map[string]struct{}
	outstanding map[string]struct{}
	activity    chan struct{}
}

func newTaskCompletionMailbox() taskCompletionMailbox {
	return taskCompletionMailbox{
		pending: make(map[string]agentschema.TaskCompletion), delivered: make(map[string]struct{}),
		outstanding: make(map[string]struct{}), activity: make(chan struct{}),
	}
}

func (s *Session) checkCommandOpen(ctx context.Context) error {
	if _, err := commandContext(ctx); err != nil {
		return err
	}
	if s == nil {
		return agentschema.ErrSessionClosed
	}
	return nil
}

func (s *Session) TrackTaskCompletion(ctx context.Context, id string) (bool, error) {
	if err := s.checkCommandOpen(ctx); err != nil {
		return false, err
	}
	id = strings.TrimSpace(id)
	if id == "" || len(id) > maxTaskCompletionIDBytes {
		return false, fmt.Errorf("task completion ID must be 1..%d bytes", maxTaskCompletionIDBytes)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false, agentschema.ErrSessionClosed
	}
	if _, ok := s.taskCompletions.delivered[id]; ok {
		return false, nil
	}
	if _, ok := s.taskCompletions.pending[id]; ok {
		return false, nil
	}
	if _, ok := s.taskCompletions.outstanding[id]; ok {
		return false, nil
	}
	s.taskCompletions.outstanding[id] = struct{}{}
	s.signalTaskCompletionActivityLocked()
	return true, nil
}

func (s *Session) UntrackTaskCompletion(ctx context.Context, id string) error {
	if err := s.checkCommandOpen(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return agentschema.ErrSessionClosed
	}
	delete(s.taskCompletions.outstanding, id)
	s.signalTaskCompletionActivityLocked()
	return nil
}

func (s *Session) EnqueueTaskCompletion(ctx context.Context, c agentschema.TaskCompletion) (bool, error) {
	if err := s.checkCommandOpen(ctx); err != nil {
		return false, err
	}
	c.ID = strings.TrimSpace(c.ID)
	if err := validateTaskCompletion(c); err != nil {
		return false, err
	}
	c.Message = c.Message.Clone()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false, agentschema.ErrSessionClosed
	}
	delete(s.taskCompletions.outstanding, c.ID)
	if _, ok := s.taskCompletions.delivered[c.ID]; ok {
		return false, nil
	}
	if _, ok := s.taskCompletions.pending[c.ID]; ok {
		return false, nil
	}
	s.taskCompletions.pending[c.ID] = c
	s.taskCompletions.order = append(s.taskCompletions.order, c.ID)
	s.signalTaskCompletionActivityLocked()
	return true, nil
}

func (s *Session) signalTaskCompletionActivityLocked() {
	close(s.taskCompletions.activity)
	s.taskCompletions.activity = make(chan struct{})
}

func (s *Session) WatchTaskCompletions(ctx context.Context, ids []string) (agentschema.TaskCompletionWatch, error) {
	if err := s.checkCommandOpen(ctx); err != nil {
		return agentschema.TaskCompletionWatch{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return agentschema.TaskCompletionWatch{}, agentschema.ErrSessionClosed
	}
	pending := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if _, ok := s.taskCompletions.pending[id]; ok {
			pending = append(pending, id)
		}
	}
	return agentschema.TaskCompletionWatch{PendingIDs: pending, Activity: s.taskCompletions.activity}, nil
}

func validateTaskCompletion(c agentschema.TaskCompletion) error {
	if c.ID == "" {
		return errors.New("task completion requires an ID")
	}
	if len(c.ID) > maxTaskCompletionIDBytes {
		return fmt.Errorf("task completion ID exceeds %d bytes", maxTaskCompletionIDBytes)
	}
	m := c.Message
	if m == nil || m.Role != agentschema.User || m.TaskCompletion == nil {
		return errors.New("task completion requires a typed user message")
	}
	if strings.TrimSpace(m.TaskCompletion.CompletionID) != c.ID {
		return errors.New("task completion message ID does not match its envelope")
	}
	if strings.TrimSpace(m.TaskCompletion.Author) == "" || strings.TrimSpace(m.TaskCompletion.Recipient) == "" {
		return errors.New("task completion message requires author and recipient")
	}
	if len(m.ToolCalls) != 0 || m.ToolCallID != "" || m.ToolResult != nil {
		return errors.New("task completion cannot carry tool protocol fields")
	}
	return nil
}

func (s *Session) pendingTaskCompletions() []agentschema.TaskCompletion {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || len(s.taskCompletions.pending) == 0 {
		return nil
	}
	out := make([]agentschema.TaskCompletion, 0, len(s.taskCompletions.pending))
	for _, id := range s.taskCompletions.order {
		if c, ok := s.taskCompletions.pending[id]; ok {
			c.Message = c.Message.Clone()
			out = append(out, c)
		}
	}
	return out
}

func (s *Session) commitTaskCompletionCheckpoint(ctx context.Context, state json.RawMessage, ids []string) error {
	if len(state) == 0 || len(ids) == 0 {
		return errors.New("task completion checkpoint requires state and delivery IDs")
	}
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || len(id) > maxTaskCompletionIDBytes {
			return errors.New("task completion checkpoint contains an invalid delivery ID")
		}
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			unique = append(unique, id)
		}
	}
	if len(unique) == 0 {
		return errors.New("task completion checkpoint contains no delivery IDs")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	allDelivered := true
	for _, id := range unique {
		if _, ok := s.taskCompletions.delivered[id]; ok {
			continue
		}
		allDelivered = false
		if _, ok := s.taskCompletions.pending[id]; !ok {
			return fmt.Errorf("task completion %q is no longer pending", id)
		}
	}
	if allDelivered {
		return nil
	}
	if s.canonicalMessages {
		prev := s.engineState
		s.engineState = append(json.RawMessage(nil), state...)
		if err := s.persistTranscriptLocked(ctx); err != nil {
			s.engineState = prev
			return err
		}
	} else {
		tRec, err := sessionRecord(sessionTranscriptRecord, persistedSessionTranscript{EngineState: append(json.RawMessage(nil), state...)})
		if err != nil {
			return fmt.Errorf("encode Agent Session transcript: %w", err)
		}
		dRec, err := sessionRecord(sessionTaskCompletionDeliveryRecord, persistedTaskCompletionDelivery{IDs: unique})
		if err != nil {
			return fmt.Errorf("encode Agent task completion delivery: %w", err)
		}
		if err := s.appendRecordsLocked(ctx, tRec, dRec); err != nil {
			return err
		}
	}
	s.engineState = append(json.RawMessage(nil), state...)
	for _, id := range unique {
		s.taskCompletions.delivered[id] = struct{}{}
		delete(s.taskCompletions.pending, id)
	}
	retained := s.taskCompletions.order[:0]
	for _, id := range s.taskCompletions.order {
		if _, ok := seen[id]; !ok {
			retained = append(retained, id)
		}
	}
	s.taskCompletions.order = retained
	return nil
}

type sessionTaskCompletions struct{ session *Session }

func (r sessionTaskCompletions) PendingCompletions() []agentschema.TaskCompletion {
	return r.session.pendingTaskCompletions()
}

func (r sessionTaskCompletions) HasCompletions() bool {
	r.session.mu.RLock()
	defer r.session.mu.RUnlock()
	return len(r.session.taskCompletions.outstanding) != 0 || len(r.session.taskCompletions.pending) != 0
}

func (r sessionTaskCompletions) WaitCompletions(ctx context.Context, interrupt <-chan struct{}) (bool, error) {
	s := r.session
	for {
		s.mu.RLock()
		if s.closed {
			s.mu.RUnlock()
			return false, agentschema.ErrSessionClosed
		}
		if len(s.taskCompletions.outstanding) == 0 {
			ready := len(s.taskCompletions.pending) != 0
			s.mu.RUnlock()
			return ready, nil
		}
		activity := s.taskCompletions.activity
		s.mu.RUnlock()
		select {
		case <-activity:
		case <-interrupt:
			return false, agentengine.ErrTaskCompletionWaitInterrupted
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}
