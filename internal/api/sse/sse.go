package sse

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cloudwego/hertz/pkg/app"

	"denova/internal/api/timeline"
	novaApp "denova/internal/app"
	apptask "denova/internal/app/task"
	"denova/internal/observability"
)

const (
	// HeartbeatInterval keeps idle SSE connections alive without advancing any cursor.
	HeartbeatInterval = 15 * time.Second
	// taskEventCoalesceWindow bounds display latency while coalescing provider token deltas.
	taskEventCoalesceWindow = 8 * time.Millisecond

	taskCheckpointEventType          = "task_checkpoint"
	taskCheckpointCommittedEventType = "task_checkpoint_committed"
	taskRehydrateRequiredEventType   = "task_rehydrate_required"
)

type shutdownContextKey struct{}

// WriteHeartbeat writes a standard RFC 8895 SSE comment frame.
func WriteHeartbeat(w io.Writer) error {
	_, err := io.WriteString(w, ": heartbeat\n\n")
	return err
}

// ShutdownMiddleware gives subscription streams a server shutdown signal without
// canceling ordinary requests or the detached tasks those requests may start.
func ShutdownMiddleware(shutdown context.Context) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		c.Next(context.WithValue(ctx, shutdownContextKey{}, shutdown))
	}
}

// NewSubscriptionStream installs a subscription response body. Shutdown sends EOF
// and releases the subscription without canceling the underlying Agent task.
func NewSubscriptionStream(ctx context.Context, c *app.RequestContext, unsubscribe func()) *io.PipeWriter {
	reader, writer := io.Pipe()
	body := &subscriptionBody{PipeReader: reader, writer: writer, unsubscribe: unsubscribe}
	shutdown, _ := ctx.Value(shutdownContextKey{}).(context.Context)
	shutdown = cmp.Or(shutdown, context.Background())
	body.stop = context.AfterFunc(shutdown, func() {
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(ctx, "sse_shutdown_failed", "error", r)
			}
		}()
		body.finish()
	})
	c.Response.Header.Set("Content-Type", "text/event-stream")
	c.Response.Header.Set("Cache-Control", "no-cache")
	c.Response.Header.Set("X-Accel-Buffering", "no")
	c.Response.Header.Set("Connection", "close")
	c.Response.ImmediateHeaderFlush = true
	c.Response.SetBodyStream(body, -1)
	return writer
}

type subscriptionBody struct {
	*io.PipeReader
	writer      *io.PipeWriter
	unsubscribe func()
	stop        func() bool
	once        sync.Once
}

func (b *subscriptionBody) finish() {
	b.once.Do(func() {
		_ = b.writer.Close()
		b.unsubscribe()
	})
}

func (b *subscriptionBody) Close() error {
	b.stop()
	b.finish()
	return b.PipeReader.Close()
}

type taskStreamSink interface {
	writeRehydrate(map[string]any) error
	writeCheckpointStart(map[string]any) error
	writeCheckpointEvent(novaApp.AgentEvent) error
	writeCheckpointCommit(uint64, map[string]any) error
	handle(apptask.Event) error
	afterReplay()
	finish(bool)
}

type rawSSESink struct {
	w         io.Writer
	requestID string
}

func (s rawSSESink) writeRehydrate(d map[string]any) error {
	return writeSSEEvent(s.w, 0, taskRehydrateRequiredEventType, d)
}
func (s rawSSESink) writeCheckpointStart(m map[string]any) error {
	return writeSSEEvent(s.w, 0, taskCheckpointEventType, m)
}
func (s rawSSESink) writeCheckpointEvent(ev novaApp.AgentEvent) error {
	return s.handle(apptask.Event{Event: ev})
}
func (s rawSSESink) writeCheckpointCommit(cur uint64, m map[string]any) error {
	return writeSSEEvent(s.w, cur, taskCheckpointCommittedEventType, m)
}
func (s rawSSESink) handle(item apptask.Event) error {
	ev := item.Event.WithErrorDiagnostics(s.requestID, "")
	return writeSSEEvent(s.w, item.Cursor, ev.Type, ev.Data)
}
func (rawSSESink) afterReplay() {}
func (rawSSESink) finish(bool)  {}

type timelineSSESink struct{ encoder *timeline.StreamEncoder }

func (s timelineSSESink) writeRehydrate(d map[string]any) error {
	return s.encoder.WriteRehydrateRequired(d)
}
func (s timelineSSESink) writeCheckpointStart(m map[string]any) error {
	return s.encoder.WriteCheckpointStart(m)
}
func (s timelineSSESink) writeCheckpointEvent(ev novaApp.AgentEvent) error {
	return s.encoder.WriteEvent(ev)
}
func (s timelineSSESink) writeCheckpointCommit(cur uint64, m map[string]any) error {
	return s.encoder.WriteCheckpointCommit(cur, m)
}
func (s timelineSSESink) handle(item apptask.Event) error {
	return s.encoder.WriteEventWithCursor(item.Cursor, item.Event)
}
func (s timelineSSESink) afterReplay() { s.encoder.SetReplayAttachment(false) }
func (s timelineSSESink) finish(done bool) {
	if done {
		_ = s.encoder.Finish("stop")
	}
}

// StreamTask writes a Task event snapshot and live updates as Server-Sent Events.
func StreamTask(ctx context.Context, c *app.RequestContext, task *apptask.Task) {
	streamTask(ctx, c, task, "[agent-sse]", func(w io.Writer) taskStreamSink {
		return rawSSESink{w: w, requestID: observability.RequestID(ctx)}
	})
}

// StreamTaskTimeline writes Task replay and live updates using the typed
// Timeline SSE protocol with monotonic `id: <cursor>` frames.
func StreamTaskTimeline(ctx context.Context, c *app.RequestContext, task *apptask.Task) {
	replay := string(c.Method()) == "GET"
	streamTask(ctx, c, task, "[agent-timeline-sse]", func(w io.Writer) taskStreamSink {
		enc := timeline.NewStreamEncoder(w, observability.RequestID(ctx))
		enc.SetReplayAttachment(replay)
		return timelineSSESink{encoder: enc}
	})
}

func streamTask(ctx context.Context, c *app.RequestContext, task *apptask.Task, tag string, newSink func(io.Writer) taskStreamSink) {
	after, ok := requestedTaskCursor(c)
	if !ok {
		return
	}
	replay, sub, err := task.SubscribeDisplayAfter(after)
	if err != nil {
		writeTaskCursorError(c, task, err)
		return
	}
	pw := NewSubscriptionStream(ctx, c, func() { task.Unsubscribe(sub) })
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(ctx, fmt.Sprintf("%s stream panic recovered task_id=%s err=%v", tag, task.ID(), r))
			}
			_ = pw.Close()
		}()
		slog.InfoContext(ctx, fmt.Sprintf("%s stream start task_id=%s after=%d replay=%d checkpoint=%t", tag, task.ID(), after, len(replay.Events), replay.Checkpoint != nil))
		sink := newSink(pw)
		if replay.Checkpoint != nil {
			if committed, err := writeCheckpoint(sink, *replay.Checkpoint); err != nil {
				slog.InfoContext(ctx, fmt.Sprintf("%s stream interrupted task_id=%s phase=checkpoint cursor=%d err=%v", tag, task.ID(), replay.Checkpoint.Cursor, err))
				return
			} else if !committed {
				slog.InfoContext(ctx, fmt.Sprintf("%s stream requires canonical rehydrate task_id=%s cursor=%d", tag, task.ID(), replay.Checkpoint.Cursor))
				return
			}
		}
		for _, item := range coalesceTaskEvents(replay.Events) {
			if err := sink.handle(item); err != nil {
				slog.InfoContext(ctx, fmt.Sprintf("%s stream interrupted task_id=%s phase=replay cursor=%d event=%s err=%v", tag, task.ID(), item.Cursor, item.Event.Type, err))
				return
			}
		}
		sink.afterReplay()
		if item, err := writeCoalescedTaskEventStream(sub.Events(), sink.handle, HeartbeatInterval, func() error { return WriteHeartbeat(pw) }); err != nil {
			phase := "live"
			if item.Event.Type == "" {
				phase = "heartbeat"
			}
			slog.InfoContext(ctx, fmt.Sprintf("%s stream interrupted task_id=%s phase=%s cursor=%d event=%s err=%v", tag, task.ID(), phase, item.Cursor, item.Event.Type, err))
			return
		}
		sink.finish(sub.EndReason() == apptask.SubscriptionTaskFinished)
		slog.InfoContext(ctx, fmt.Sprintf("%s stream end task_id=%s status=%s reason=%s", tag, task.ID(), task.Status(), sub.EndReason()))
	}()
}

func writeCheckpoint(sink taskStreamSink, cp apptask.DisplayCheckpoint) (bool, error) {
	meta := map[string]any{
		"version": cp.Version, "task_id": cp.TaskID, "cursor": cp.Cursor,
		"settled": cp.Settled, "status": cp.Status,
		"terminal_reason": cp.TerminalReason, "terminal_reason_truncated": cp.TerminalReasonTruncated,
	}
	if !cp.Complete {
		meta["code"] = "agent_stream.rehydrate_required"
		meta["message"] = "展示历史超过恢复预算，请重新加载以从持久化历史恢复 / Display history exceeded the recovery budget; reload from canonical history"
		meta["persistence_required"] = cp.PersistenceRequired
		return false, sink.writeRehydrate(meta)
	}
	meta["complete"], meta["event_count"] = true, len(cp.Events)
	if err := sink.writeCheckpointStart(meta); err != nil {
		return false, err
	}
	for _, ev := range cp.Events {
		if err := sink.writeCheckpointEvent(ev); err != nil {
			return false, err
		}
	}
	if err := sink.writeCheckpointCommit(cp.Cursor, map[string]any{"version": cp.Version, "cursor": cp.Cursor}); err != nil {
		return false, err
	}
	return true, nil
}

func writeTaskCursorError(c *app.RequestContext, task *apptask.Task, err error) {
	resp := map[string]any{
		"error": "事件流游标已失效 / Event stream cursor is invalid", "code": "agent_stream.invalid_cursor",
		"earliest_cursor": task.EarliestCursor(), "latest_cursor": task.Cursor(),
	}
	if errors.Is(err, apptask.ErrCursorExpired) {
		resp["error"] = "事件流游标已过期，请从规范历史恢复 / Event stream cursor expired; recover from canonical history"
		resp["code"] = "agent_stream.cursor_expired"
	}
	c.JSON(409, resp)
}

func writeSSEEvent(w io.Writer, cursor uint64, eventType string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if cursor > 0 {
		_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", cursor, eventType, raw)
	} else {
		_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventType, raw)
	}
	return err
}

func requestedTaskCursor(c *app.RequestContext) (uint64, bool) {
	raw := cmp.Or(strings.TrimSpace(c.Query("after")), strings.TrimSpace(string(c.Request.Header.Peek("Last-Event-ID"))))
	if raw == "" {
		return 0, true
	}
	cursor, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		c.JSON(400, map[string]any{"error": "事件流游标格式无效 / Invalid event stream cursor", "code": "agent_stream.invalid_cursor"})
		return 0, false
	}
	return cursor, true
}

func coalesceTaskEvents(events []apptask.Event) []apptask.Event {
	if len(events) < 2 {
		return slices.Clone(events)
	}
	out := make([]apptask.Event, 0, len(events))
	for i := 0; i < len(events); {
		first := events[i]
		field := coalescedTaskEventField(first.Event.Type)
		if field == "" || i+1 >= len(events) {
			out = append(out, first)
			i++
			continue
		}
		lm, lok := first.Event.Data.(map[string]any)
		lt, tok := "", false
		if lok {
			lt, tok = lm[field].(string)
		}
		if !lok || !tok {
			out = append(out, first)
			i++
			continue
		}
		j := i + 1
		lastCursor := first.Cursor
		var b strings.Builder
		for j < len(events) {
			next := events[j]
			if !taskEventMapsMergeable(first.Event.Type, field, lastCursor, lm, next) {
				break
			}
			if b.Len() == 0 {
				b.WriteString(lt)
			}
			b.WriteString(next.Event.Data.(map[string]any)[field].(string))
			lastCursor = next.Cursor
			j++
		}
		if j == i+1 {
			out = append(out, first)
		} else {
			merged := maps.Clone(lm)
			merged[field] = b.String()
			out = append(out, apptask.Event{Cursor: lastCursor, Event: novaApp.AgentEvent{Type: first.Event.Type, Data: merged}})
		}
		i = j
	}
	return out
}

func taskEventMapsMergeable(eventType, field string, prevCursor uint64, base map[string]any, next apptask.Event) bool {
	if eventType != next.Event.Type || next.Cursor < prevCursor {
		return false
	}
	rm, rok := next.Event.Data.(map[string]any)
	if !rok || len(base) != len(rm) {
		return false
	}
	if _, rok := rm[field].(string); !rok {
		return false
	}
	for k, lv := range base {
		if k == field {
			continue
		}
		rv, ok := rm[k]
		if !ok {
			return false
		}
		switch l := lv.(type) {
		case string, bool, int, int64, float64:
			if rv != lv {
				return false
			}
		case []string:
			if r, ok := rv.([]string); !ok || !slices.Equal(l, r) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func mergeTaskEvents(left, right apptask.Event) (apptask.Event, bool) {
	field := coalescedTaskEventField(left.Event.Type)
	if field == "" {
		return apptask.Event{}, false
	}
	lm, lok := left.Event.Data.(map[string]any)
	if !lok {
		return apptask.Event{}, false
	}
	lt, lok := lm[field].(string)
	if !lok || !taskEventMapsMergeable(left.Event.Type, field, left.Cursor, lm, right) {
		return apptask.Event{}, false
	}
	rt := right.Event.Data.(map[string]any)[field].(string)
	merged := maps.Clone(lm)
	merged[field] = lt + rt
	return apptask.Event{Cursor: right.Cursor, Event: novaApp.AgentEvent{Type: left.Event.Type, Data: merged}}, true
}

func coalescedTaskEventField(eventType string) string {
	switch eventType {
	case "chunk", "thinking":
		return "content"
	case "tool_args_delta":
		return "delta"
	default:
		return ""
	}
}

func writeCoalescedTaskEventStream(
	events <-chan apptask.Event, write func(apptask.Event) error,
	heartbeatInterval time.Duration, heartbeat func() error,
) (apptask.Event, error) {
	var (
		pending      *apptask.Event
		pendingField string
		pendingMap   map[string]any
		pendingBuf   strings.Builder
		pendingDirty bool
		flushTimer   *time.Timer
		flush        <-chan time.Time
		ticker       *time.Ticker
		heartbeatC   <-chan time.Time
	)
	if heartbeatInterval > 0 && heartbeat != nil {
		ticker = time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		heartbeatC = ticker.C
	}
	stopFlushTimer := func() {
		if flushTimer == nil {
			return
		}
		if !flushTimer.Stop() {
			select {
			case <-flushTimer.C:
			default:
			}
		}
		flush = nil
	}
	defer stopFlushTimer()
	startFlushTimer := func() {
		if flushTimer == nil {
			flushTimer = time.NewTimer(taskEventCoalesceWindow)
		} else {
			if !flushTimer.Stop() {
				select {
				case <-flushTimer.C:
				default:
				}
			}
			flushTimer.Reset(taskEventCoalesceWindow)
		}
		flush = flushTimer.C
	}
	materializePending := func() apptask.Event {
		ev := *pending
		if pendingDirty && pendingMap != nil {
			merged := maps.Clone(pendingMap)
			merged[pendingField] = pendingBuf.String()
			ev.Event.Data = merged
		}
		return ev
	}
	clearPending := func() {
		pending, pendingField, pendingMap, pendingDirty = nil, "", nil, false
		pendingBuf.Reset()
		stopFlushTimer()
	}
	emit := func(item apptask.Event) error {
		if err := write(item); err != nil {
			return err
		}
		if ticker != nil {
			ticker.Reset(heartbeatInterval)
		}
		return nil
	}
	for {
		var hb <-chan time.Time
		if pending == nil {
			hb = heartbeatC
		}
		select {
		case item, ok := <-events:
			if !ok {
				if pending != nil {
					ev := materializePending()
					clearPending()
					if err := write(ev); err != nil {
						return ev, err
					}
				}
				return apptask.Event{}, nil
			}
			if pending != nil {
				if pendingMap != nil && taskEventMapsMergeable(pending.Event.Type, pendingField, pending.Cursor, pendingMap, item) {
					if !pendingDirty {
						pendingBuf.Reset()
						pendingBuf.WriteString(pendingMap[pendingField].(string))
						pendingDirty = true
					}
					pendingBuf.WriteString(item.Event.Data.(map[string]any)[pendingField].(string))
					pending.Cursor = item.Cursor
					continue
				}
				ev := materializePending()
				clearPending()
				if err := emit(ev); err != nil {
					return ev, err
				}
			}
			field := coalescedTaskEventField(item.Event.Type)
			if field == "" {
				if err := emit(item); err != nil {
					return item, err
				}
				continue
			}
			if m, ok := item.Event.Data.(map[string]any); ok {
				if _, ok := m[field].(string); ok {
					cp := item
					pending, pendingField, pendingMap, pendingDirty = &cp, field, m, false
					startFlushTimer()
					continue
				}
			}
			if err := emit(item); err != nil {
				return item, err
			}
		case <-flush:
			ev := materializePending()
			clearPending()
			if err := emit(ev); err != nil {
				return ev, err
			}
		case <-hb:
			if err := heartbeat(); err != nil {
				return apptask.Event{}, err
			}
		}
	}
}
