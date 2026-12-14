package task

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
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

	agentrun "denova/internal/agents/run"
	"denova/internal/observability"
)

type Status string
type SubscriptionEnd string

const (
	Running   Status = "running"
	Suspended Status = "suspended"
	Done      Status = "done"
	Aborted   Status = "aborted"
	Failed    Status = "error"

	SubscriptionActive       SubscriptionEnd = "active"
	SubscriptionTaskFinished SubscriptionEnd = "task_finished"
	SubscriptionLagged       SubscriptionEnd = "subscriber_lagged"
	SubscriptionDetached     SubscriptionEnd = "subscriber_detached"

	// Display retention only bounds the in-memory replay window for detached SSE clients.
	DefaultRetainedEventLimit  = 8192
	DefaultRetainedByteLimit   = 32 << 20
	maxTaskTerminalReasonBytes = 16 << 10
)

var (
	taskSeq          atomic.Uint64
	taskProcessNonce = newTaskProcessNonce()
	ErrCursorAhead   = errors.New("task event cursor is ahead of the stream")
	ErrCursorExpired = errors.New("task event cursor is older than the retained display window")
)

type Snapshot struct {
	ID                      string
	Status                  Status
	TerminalReason          string
	TerminalReasonTruncated bool
	Finished                bool
	CancelRequested         bool
	Cursor                  uint64
}

type Event struct {
	Cursor uint64
	Event  agentrun.Event
}

type DisplayCheckpoint struct {
	Version                 int
	TaskID                  string
	Cursor                  uint64
	Complete                bool
	Settled                 bool
	Status                  Status
	TerminalReason          string
	TerminalReasonTruncated bool
	PersistenceRequired     bool
	Events                  []agentrun.Event
}

type DisplayReplay struct {
	Checkpoint *DisplayCheckpoint
	Events     []Event
}

type Subscription struct {
	mu     sync.RWMutex
	events chan Event
	end    SubscriptionEnd
}

func (s *Subscription) Events() <-chan Event {
	if s == nil {
		return nil
	}
	return s.events
}

func (s *Subscription) EndReason() SubscriptionEnd {
	if s == nil {
		return SubscriptionDetached
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.end
}

func (s *Subscription) close(reason SubscriptionEnd) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.end != SubscriptionActive {
		return
	}
	s.end = reason
	close(s.events)
}

// Task represents a background Agent task independent of HTTP connection
// lifetime, buffering display events for reconnecting SSE subscribers.
type Task struct {
	id                          string
	startedAt                   time.Time
	mu                          sync.Mutex
	ctx                         context.Context
	status                      Status
	terminalReason              string
	terminalReasonTruncated     bool
	started                     bool
	finished                    bool
	cancelRequested             bool
	events                      []Event
	eventBytes                  []int
	retainedBytes               int
	eventBaseCursor             uint64
	nextCursor                  uint64
	retainedEventLimit          int
	retainedByteLimit           int
	checkpointEntries           []checkpointEntry
	checkpointToolIndex         map[string]int
	checkpointSize              int
	checkpointCursor            uint64
	checkpointComplete          bool
	gameTurnPersistenceRequired bool
	subs                        []*Subscription
	cancel                      context.CancelFunc
	done                        chan struct{}
}

func New(run func(ctx context.Context, task *Task, emit func(agentrun.Event))) *Task {
	t, err := NewRegistered(nil, run)
	if err != nil {
		panic(err)
	}
	return t
}

func NewRegistered(register func(*Task) error, run func(ctx context.Context, task *Task, emit func(agentrun.Event))) (*Task, error) {
	return NewRegisteredWithContext(context.Background(), register, run)
}

func NewRegisteredWithContext(ctx context.Context, register func(*Task) error, run func(ctx context.Context, task *Task, emit func(agentrun.Event))) (*Task, error) {
	t, err := NewDeferredWithContext(ctx, register)
	if err != nil {
		return nil, err
	}
	if err := t.Start(run); err != nil {
		t.RejectStart(err)
		return nil, err
	}
	return t, nil
}

func NewDeferred(register func(*Task) error) (*Task, error) {
	return NewDeferredWithContext(context.Background(), register)
}

// NewDeferredWithContext creates a detached task retaining request values while
// keeping cancellation Task-owned so accepted Agent work outlives HTTP requests.
func NewDeferredWithContext(ctx context.Context, register func(*Task) error) (*Task, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	t := &Task{
		id: newTaskID(), startedAt: time.Now(), ctx: ctx, status: Running,
		retainedEventLimit: DefaultRetainedEventLimit, retainedByteLimit: DefaultRetainedByteLimit,
		cancel: cancel, done: make(chan struct{}),
	}
	if register != nil {
		if err := register(t); err != nil {
			t.mu.Lock()
			t.status = Failed
			t.terminalReason, t.terminalReasonTruncated = boundedTaskTerminalReason(err.Error())
			t.settleLocked()
			t.mu.Unlock()
			return nil, err
		}
	}
	return t, nil
}

// Start launches the Task worker exactly once with a panic recovery boundary.
func (t *Task) Start(run func(ctx context.Context, task *Task, emit func(agentrun.Event))) error {
	if t == nil {
		return fmt.Errorf("task is nil")
	}
	t.mu.Lock()
	if t.started || t.finished {
		t.mu.Unlock()
		return fmt.Errorf("task %s is already started or finished", t.id)
	}
	t.started = true
	ctx := t.ctx
	t.mu.Unlock()
	slog.LogAttrs(ctx, slog.LevelInfo, "task_start", slog.String("component", "agent-task"), slog.String("task_id", t.id))
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.LogAttrs(ctx, slog.LevelError, "task_panic_recovered", slog.String("component", "agent-task"), slog.String("task_id", t.id), slog.Any("error", recovered))
				t.Emit(agentrun.Event{Type: "error", Data: map[string]any{
					"message": "Agent task panicked", "error_key": "agentRuntime.operationFailed",
					"code": "agent_runtime.panic", "details": map[string]any{"detail": fmt.Sprint(recovered)},
				}})
			}
			t.Finish()
		}()
		if run != nil {
			run(ctx, t, t.Emit)
		}
	}()
	return nil
}

func (t *Task) RejectStart(err error) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.started || t.finished {
		t.mu.Unlock()
		return
	}
	t.status = Failed
	msg := "task start rejected"
	if err != nil {
		msg = err.Error()
	}
	t.terminalReason, t.terminalReasonTruncated = boundedTaskTerminalReason(msg)
	t.settleLocked()
	t.mu.Unlock()
	slog.LogAttrs(t.ctx, slog.LevelError, "task_start_failed", slog.String("component", "agent-task"), slog.String("task_id", t.id), slog.Any("error", err))
}

func (t *Task) Emit(ev agentrun.Event) {
	ev = ev.WithErrorDiagnostics(observability.RequestID(t.ctx), t.id)
	t.mu.Lock()
	if t.finished {
		t.mu.Unlock()
		slog.LogAttrs(t.ctx, slog.LevelWarn, "task_event_ignored", slog.String("component", "agent-task"), slog.String("task_id", t.id), slog.String("event_type", ev.Type), slog.String("reason", "task_finished"))
		return
	}
	item := t.appendRetainedEventLocked(ev)
	t.projectDisplayCheckpointLocked(item)
	if t.status == Running {
		switch ev.Type {
		case "done":
			t.status = Done
		case "error":
			t.status = Failed
		case "aborted":
			t.status = Aborted
		case "suspended":
			t.status = Suspended
		}
		if t.status != Running {
			t.terminalReason, t.terminalReasonTruncated = taskTerminalReason(ev)
		}
	}
	eventCount := int(t.nextCursor)
	lagged := 0
	kept := t.subs[:0]
	for _, sub := range t.subs {
		select {
		case sub.events <- item:
			kept = append(kept, sub)
		default:
			sub.close(SubscriptionLagged)
			lagged++
		}
	}
	t.subs = kept
	subCount := len(kept)
	t.mu.Unlock()

	if shouldLogEvent(ev.Type, eventCount) {
		slog.LogAttrs(t.ctx, slog.LevelInfo, "task_event", slog.String("component", "agent-task"), slog.String("task_id", t.id), slog.String("event_type", ev.Type), slog.Int("events", eventCount), slog.Int("subscribers", subCount))
	}
	if lagged > 0 {
		slog.LogAttrs(t.ctx, slog.LevelWarn, "task_subscriber_disconnected", slog.String("component", "agent-task"), slog.String("task_id", t.id), slog.String("event_type", ev.Type), slog.String("reason", "subscriber_slow"), slog.Int("disconnected", lagged), slog.Int("subscribers", subCount))
	}
}

func (t *Task) Finish() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished {
		return
	}
	if t.status == Running {
		if t.cancelRequested {
			t.status = Aborted
		} else {
			t.status = Done
		}
	}
	t.settleLocked()
	slog.LogAttrs(t.ctx, slog.LevelInfo, "task_finish", slog.String("component", "agent-task"), slog.String("task_id", t.id), slog.String("status", string(t.status)), slog.Uint64("events", t.nextCursor), slog.Int("retained_events", len(t.events)), slog.Duration("duration", time.Since(t.startedAt).Round(time.Millisecond)))
}

// settleLocked marks the task finished, closes subscribers, cancels the task
// context, and closes done in one atomic lock window so observers of Done
// always see a canceled lifecycle context.
func (t *Task) settleLocked() {
	t.finished = true
	for _, sub := range t.subs {
		sub.close(SubscriptionTaskFinished)
	}
	t.subs = nil
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}
	close(t.done)
}

func (t *Task) Abort() {
	t.mu.Lock()
	if t.finished {
		t.mu.Unlock()
		return
	}
	t.cancelRequested = true
	cancel := t.cancel
	t.mu.Unlock()
	slog.LogAttrs(t.ctx, slog.LevelWarn, "task_abort_requested", slog.String("component", "agent-task"), slog.String("task_id", t.id))
	if cancel != nil {
		cancel()
	}
}

func (t *Task) Status() Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

func (t *Task) Finished() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.finished
}

func (t *Task) Done() <-chan struct{} { return t.done }
func (t *Task) ID() string            { return t.id }

func (t *Task) Context() context.Context {
	if t == nil || t.ctx == nil {
		return context.Background()
	}
	return t.ctx
}

func (t *Task) StartedAt() time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.startedAt
}

func (t *Task) Cursor() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.nextCursor
}

func (t *Task) EarliestCursor() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.eventBaseCursor + 1
}

func (t *Task) Snapshot() Snapshot {
	if t == nil {
		return Snapshot{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return Snapshot{
		ID: t.id, Status: t.status, TerminalReason: t.terminalReason,
		TerminalReasonTruncated: t.terminalReasonTruncated, Finished: t.finished,
		CancelRequested: t.cancelRequested, Cursor: t.nextCursor,
	}
}

func (t *Task) ConfigureRetention(eventLimit, byteLimit int) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if eventLimit > 0 {
		t.retainedEventLimit = eventLimit
	}
	if byteLimit > 0 {
		t.retainedByteLimit = byteLimit
	}
	t.boundDisplayCheckpointLocked()
}

func (t *Task) Subscribe() ([]Event, *Subscription) {
	snapshot, sub, _ := t.SubscribeAfter(0)
	return snapshot, sub
}

func (t *Task) SubscribeAfter(after uint64) ([]Event, *Subscription, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	snapshot, err := t.replayAfterLocked(after)
	if err != nil {
		return nil, nil, err
	}
	return snapshot, t.subscribeLocked(len(snapshot), false), nil
}

func (t *Task) SubscribeDisplayAfter(after uint64) (DisplayReplay, *Subscription, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	snapshot, err := t.replayAfterLocked(after)
	if err == nil {
		return DisplayReplay{Events: snapshot}, t.subscribeLocked(len(snapshot), false), nil
	}
	if !errors.Is(err, ErrCursorExpired) {
		return DisplayReplay{}, nil, err
	}
	cp := t.displayCheckpointLocked()
	return DisplayReplay{Checkpoint: &cp}, t.subscribeLocked(len(cp.Events), true), nil
}

func (t *Task) subscribeLocked(replayCount int, checkpoint bool) *Subscription {
	sub := &Subscription{events: make(chan Event, 256), end: SubscriptionActive}
	if t.finished {
		sub.close(SubscriptionTaskFinished)
		slog.LogAttrs(t.ctx, slog.LevelInfo, "task_subscribe", slog.String("component", "agent-task"), slog.String("task_id", t.id), slog.String("status", string(t.status)), slog.Int("replay", replayCount), slog.Bool("checkpoint", checkpoint), slog.Bool("live", false))
		return sub
	}
	t.subs = append(t.subs, sub)
	slog.LogAttrs(t.ctx, slog.LevelInfo, "task_subscribe", slog.String("component", "agent-task"), slog.String("task_id", t.id), slog.String("status", string(t.status)), slog.Int("replay", replayCount), slog.Bool("checkpoint", checkpoint), slog.Int("subscribers", len(t.subs)), slog.Bool("live", true))
	return sub
}

func (t *Task) Unsubscribe(subscription *Subscription) {
	if subscription == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if i := slices.Index(t.subs, subscription); i >= 0 {
		t.subs = slices.Delete(t.subs, i, i+1)
		subscription.close(SubscriptionDetached)
		slog.LogAttrs(t.ctx, slog.LevelInfo, "task_unsubscribe", slog.String("component", "agent-task"), slog.String("task_id", t.id), slog.Int("subscribers", len(t.subs)))
	}
}

func (t *Task) retentionLimitsLocked() (int, int) {
	return cmp.Or(t.retainedEventLimit, DefaultRetainedEventLimit), cmp.Or(t.retainedByteLimit, DefaultRetainedByteLimit)
}

func (t *Task) appendRetainedEventLocked(ev agentrun.Event) Event {
	t.nextCursor++
	item := Event{Cursor: t.nextCursor, Event: ev}
	size := taskEventSize(item)
	t.events = append(t.events, item)
	t.eventBytes = append(t.eventBytes, size)
	t.retainedBytes += size
	eventLimit, byteLimit := t.retentionLimitsLocked()
	for len(t.events) > 0 && (len(t.events) > eventLimit || t.retainedBytes > byteLimit) {
		t.eventBaseCursor = t.events[0].Cursor
		t.retainedBytes -= t.eventBytes[0]
		t.events[0], t.eventBytes[0] = Event{}, 0
		t.events, t.eventBytes = t.events[1:], t.eventBytes[1:]
	}
	return item
}

func (t *Task) replayAfterLocked(after uint64) ([]Event, error) {
	if after > t.nextCursor {
		return nil, fmt.Errorf("%w: after=%d latest=%d", ErrCursorAhead, after, t.nextCursor)
	}
	if after < t.eventBaseCursor {
		return nil, fmt.Errorf("%w: after=%d earliest=%d latest=%d", ErrCursorExpired, after, t.eventBaseCursor+1, t.nextCursor)
	}
	return slices.Clone(t.events[int(after-t.eventBaseCursor):]), nil
}

func AcceptanceContext(caller context.Context, task *Task) (context.Context, func()) {
	if caller == nil {
		caller = context.Background()
	}
	ctx, cancel := context.WithCancel(caller)
	if task == nil || task.ctx == nil {
		return ctx, cancel
	}
	stop := context.AfterFunc(task.ctx, cancel)
	return ctx, func() { stop(); cancel() }
}

func newTaskID() string {
	return "task-" + taskProcessNonce + "-" + strconv.FormatUint(taskSeq.Add(1), 36)
}

func newTaskProcessNonce() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err == nil {
		return hex.EncodeToString(raw[:])
	}
	return strconv.FormatInt(time.Now().UTC().UnixNano(), 36) + "-" + strconv.Itoa(os.Getpid())
}

func shouldLogEvent(eventType string, eventCount int) bool {
	switch eventType {
	case "chunk", "thinking", "tool_args_delta":
		return eventCount == 1 || eventCount%100 == 0
	default:
		return true
	}
}

func taskTerminalReason(event agentrun.Event) (string, bool) {
	data, ok := taskDisplayDataMap(event.Data)
	if !ok {
		return "", false
	}
	keys := []string{"message", "error", "reason"}
	if event.Type == "aborted" {
		keys = []string{"reason", "message", "error"}
	}
	for _, key := range keys {
		if value, ok := data[key].(string); ok && strings.TrimSpace(value) != "" {
			return boundedTaskTerminalReason(value)
		}
	}
	return "", false
}

func boundedTaskTerminalReason(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if len(value) <= maxTaskTerminalReasonBytes {
		return value, false
	}
	end := 0
	for index := range value {
		if index > maxTaskTerminalReasonBytes {
			break
		}
		end = index
	}
	return strings.TrimSpace(value[:end]), true
}

func taskEventSize(item Event) int {
	if size, ok := estimateEventDataSize(item.Event.Data); ok {
		return len(item.Event.Type) + size + 16
	}
	data, err := json.Marshal(item.Event.Data)
	if err != nil {
		return len(item.Event.Type) + 256
	}
	return len(item.Event.Type) + len(data) + 16
}

func estimateEventDataSize(value any) (int, bool) {
	switch typed := value.(type) {
	case nil:
		return 4, true
	case string:
		return len(typed) + 2, true
	case map[string]string:
		size := 2
		for k, v := range typed {
			size += len(k) + len(v) + 6
		}
		return size, true
	case map[string]any:
		size := 2
		for k, v := range typed {
			elemSize, ok := estimateScalarSize(v)
			if !ok {
				return 0, false
			}
			size += len(k) + elemSize + 4
		}
		return size, true
	default:
		return 0, false
	}
}

func estimateScalarSize(value any) (int, bool) {
	switch typed := value.(type) {
	case nil:
		return 4, true
	case string:
		return len(typed) + 2, true
	case bool:
		return 5, true
	case int, int32, int64, uint, uint32, uint64, float32, float64:
		return 16, true
	case []string:
		size := 2
		for _, item := range typed {
			size += len(item) + 3
		}
		return size, true
	default:
		return 0, false
	}
}
