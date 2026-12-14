package sse

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/app"

	agentrun "denova/internal/agents/run"
	"denova/internal/api/timeline"
	novaApp "denova/internal/app"
	apptask "denova/internal/app/task"
	"denova/internal/observability"
)

func newTestTimelineSink(ctx context.Context, w *bytes.Buffer, replay bool) timelineSSESink {
	enc := timeline.NewStreamEncoder(w, observability.RequestID(ctx))
	enc.SetReplayAttachment(replay)
	return timelineSSESink{encoder: enc}
}

func TestSubscriptionStreamShutdownAndTransportClose(t *testing.T) {
	for _, phase := range []string{"idle", "blocked writer", "already shutting down"} {
		t.Run(phase, func(t *testing.T) {
			shutdown, cancel := context.WithCancel(context.Background())
			defer cancel()
			if phase == "already shutting down" {
				cancel()
			}
			var released atomic.Int32
			c := app.NewContext(0)
			writer := NewSubscriptionStream(context.WithValue(context.Background(), shutdownContextKey{}, shutdown), c, func() { released.Add(1) })
			t.Cleanup(func() { _ = c.Response.CloseBodyStream() })
			writeDone := make(chan error, 1)
			if phase == "blocked writer" {
				go func() {
					defer func() {
						if r := recover(); r != nil {
							writeDone <- fmt.Errorf("writer panic: %v", r)
						}
					}()
					_, err := writer.Write([]byte("pending event"))
					writeDone <- err
				}()
			}
			cancel()
			if phase == "blocked writer" {
				select {
				case err := <-writeDone:
					if !errors.Is(err, io.ErrClosedPipe) {
						t.Fatalf("shutdown write: %v", err)
					}
				case <-time.After(time.Second):
					t.Fatal("shutdown did not unblock writer")
				}
			}
			if _, err := c.Response.BodyStream().Read(make([]byte, 1)); err != io.EOF {
				t.Fatalf("shutdown read: %v", err)
			}
			if err := c.Response.CloseBodyStream(); err != nil || released.Load() != 1 {
				t.Fatalf("close err=%v released=%d", err, released.Load())
			}
		})
	}
	shutdown, cancel := context.WithCancel(context.Background())
	defer cancel()
	var released atomic.Int32
	c := app.NewContext(0)
	writer := NewSubscriptionStream(context.WithValue(context.Background(), shutdownContextKey{}, shutdown), c, func() { released.Add(1) })
	if got := string(c.Response.Header.Peek("X-Accel-Buffering")); got != "no" {
		t.Fatalf("X-Accel-Buffering = %q, want no", got)
	}
	if err := c.Response.CloseBodyStream(); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := writer.Write([]byte("event after disconnect")); !errors.Is(err, io.ErrClosedPipe) || released.Load() != 1 {
		t.Fatalf("disconnected write released=%d", released.Load())
	}
}

func TestCoalesceAndStreamHeartbeats(t *testing.T) {
	coalesced := coalesceTaskEvents([]apptask.Event{
		{Cursor: 1, Event: novaApp.AgentEvent{Type: "thinking", Data: map[string]any{"content": "逐", "run_id": "run-1"}}},
		{Cursor: 2, Event: novaApp.AgentEvent{Type: "thinking", Data: map[string]any{"content": "字", "run_id": "run-1"}}},
		{Cursor: 3, Event: novaApp.AgentEvent{Type: "chunk", Data: map[string]any{"content": "正", "run_id": "run-1"}}},
		{Cursor: 4, Event: novaApp.AgentEvent{Type: "chunk", Data: map[string]any{"content": "文", "run_id": "run-1"}}},
	})
	if len(coalesced) != 2 || coalesced[0].Cursor != 2 || coalesced[0].Event.DataString("content") != "逐字" ||
		coalesced[1].Cursor != 4 || coalesced[1].Event.DataString("content") != "正文" {
		t.Fatalf("coalesced = %#v", coalesced)
	}
	if separated := coalesceTaskEvents([]apptask.Event{
		{Cursor: 1, Event: novaApp.AgentEvent{Type: "thinking", Data: map[string]any{"content": "root", "run_id": "run-1", "agent_name": "root"}}},
		{Cursor: 2, Event: novaApp.AgentEvent{Type: "thinking", Data: map[string]any{"content": "sub", "run_id": "run-1", "agent_name": "sub"}}},
	}); len(separated) != 2 {
		t.Fatalf("different display sources were merged: %#v", separated)
	}

	events := make(chan apptask.Event, 4)
	events <- apptask.Event{Cursor: 1, Event: novaApp.AgentEvent{Type: "thinking", Data: map[string]any{"content": "保", "run_id": "run-1"}}}
	events <- apptask.Event{Cursor: 2, Event: novaApp.AgentEvent{Type: "thinking", Data: map[string]any{"content": "留", "run_id": "run-1"}}}
	events <- apptask.Event{Cursor: 3, Event: novaApp.AgentEvent{Type: "done", Data: map[string]any{"status": "completed"}}}
	close(events)
	var written []apptask.Event
	if last, err := writeCoalescedTaskEventStream(events, func(ev apptask.Event) error { written = append(written, ev); return nil }, 0, nil); err != nil || last.Cursor != 0 || len(written) != 2 || written[0].Cursor != 2 || written[0].Event.DataString("content") != "保留" || written[1].Event.Type != "done" {
		t.Fatalf("written=%#v last=%#v err=%v", written, last, err)
	}

	idle, done := make(chan apptask.Event), make(chan error, 1)
	var beats atomic.Int32
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- errors.New("panic")
			}
		}()
		_, err := writeCoalescedTaskEventStream(idle, func(apptask.Event) error { return nil }, 10*time.Millisecond, func() error {
			if beats.Add(1) >= 2 {
				return io.ErrClosedPipe
			}
			return nil
		})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, io.ErrClosedPipe) || beats.Load() != 2 {
			t.Fatalf("heartbeat err=%v count=%d", err, beats.Load())
		}
	case <-time.After(time.Second):
		t.Fatal("idle stream did not emit heartbeats or exit on write failure")
	}
}

func TestSSESinksCheckpointsAndDiagnostics(t *testing.T) {
	for _, data := range []any{novaApp.InteractiveTurnPersistedEvent{StoryID: "story"}, map[string]any{"story_id": "story"}} {
		ev := novaApp.AgentEvent{Type: "interactive_turn_persisted", Data: data}
		var replayBuf, liveBuf bytes.Buffer
		if err := newTestTimelineSink(context.Background(), &replayBuf, true).handle(apptask.Event{Cursor: 1, Event: ev}); err != nil {
			t.Fatal(err)
		}
		if err := newTestTimelineSink(context.Background(), &liveBuf, false).handle(apptask.Event{Cursor: 2, Event: ev}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(replayBuf.String(), `"replayed":true`) || strings.Contains(liveBuf.String(), `"replayed"`) {
			t.Fatalf("replay marker leaked: replay=%s live=%s", replayBuf.String(), liveBuf.String())
		}
	}

	var rawBuf bytes.Buffer
	rawSink := rawSSESink{w: &rawBuf, requestID: observability.RequestID(observability.WithRequestID(context.Background(), "0198-sse-request"))}
	for i, ev := range []agentrun.Event{
		{Type: "tool_call", Data: map[string]any{"agent_kind": agentrun.AgentKindIDE, "id": "call-1", "name": "write", "args": ""}},
		{Type: "tool_args_delta", Data: map[string]any{"agent_kind": agentrun.AgentKindIDE, "id": "call-1", "name": "write", "delta": `{"path":"chapters/ch02.md","content":"第一行`}},
		{Type: "tool_args_delta", Data: map[string]any{"agent_kind": agentrun.AgentKindIDE, "id": "call-1", "name": "write", "delta": `\n第二行"}`}},
		{Type: "tool_result", Data: map[string]any{"id": "call-1", "name": "write", "content": "Updated file chapters/ch02.md"}},
		{Type: "error", Data: map[string]any{"message": "生成失败"}},
	} {
		if err := rawSink.handle(apptask.Event{Cursor: uint64(i + 1), Event: ev}); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"第一行", "第二行", "id: 1\n", "id: 5\n", `"request_id":"0198-sse-request"`, `"message":"生成失败"`, `"backend_version"`} {
		if !strings.Contains(rawBuf.String(), want) {
			t.Fatalf("raw SSE missing %q in %q", want, rawBuf.String())
		}
	}
	if strings.Contains(rawBuf.String(), `"sse_hidden_fields"`) {
		t.Fatalf("unexpected sse_hidden_fields: %q", rawBuf.String())
	}

	var tlBuf bytes.Buffer
	tlSink := newTestTimelineSink(context.Background(), &tlBuf, false)
	for _, ev := range []apptask.Event{
		{Cursor: 9, Event: agentrun.Event{Type: "chunk", Data: map[string]any{"content": "继续", "display_segment_id": "seg-1"}}},
		{Cursor: 10, Event: agentrun.Event{Type: "tool_call", Data: map[string]any{"id": "call-1", "name": "read", "args": `{}`}}},
	} {
		if err := tlSink.handle(ev); err != nil {
			t.Fatal(err)
		}
	}
	got := tlBuf.String()
	if cIdx, uIdx := strings.Index(got, "event: item.complete\n"), strings.Index(got, "id: 10\nevent: item.upsert\n"); !strings.Contains(got, "id: 9\nevent: item.delta\n") || cIdx < 0 || uIdx <= cIdx || strings.Contains(got[cIdx:uIdx], "id: 10") {
		t.Fatalf("unexpected monotonic cursor placement: %q", got)
	}

	completeCP := apptask.DisplayCheckpoint{
		Version: 1, Cursor: 19, Complete: true,
		Events: []agentrun.Event{{Type: "thinking", Data: map[string]any{"content": "完整思考"}}, {Type: "chunk", Data: map[string]any{"content": "完整正文"}}},
	}
	for _, tc := range []struct {
		name         string
		timeline     bool
		cp           apptask.DisplayCheckpoint
		wantCommit   bool
		want, forbid []string
	}{
		{"legacy_complete", false, completeCP, true, []string{"event: task_checkpoint", "event: thinking", "event: chunk", "id: 19\nevent: task_checkpoint_committed"}, []string{"id: 0"}},
		{"legacy_incomplete", false, apptask.DisplayCheckpoint{
			Version: 1, Cursor: 41, Complete: false, Settled: true, Status: apptask.Failed,
			TerminalReason: "provider failed after acceptance", TerminalReasonTruncated: true, PersistenceRequired: true,
			Events: []agentrun.Event{{Type: "agent_cycle_started", Data: map[string]any{"operation_id": "operation-1"}}, {Type: "thinking", Data: map[string]any{"content": "must-not-look-complete"}}},
		}, false, []string{"event: task_rehydrate_required", "agent_stream.rehydrate_required", `"persistence_required":true`, `"terminal_reason":"provider failed after acceptance"`, `"terminal_reason_truncated":true`, `"status":"` + string(apptask.Failed) + `"`},
			[]string{"task_checkpoint_committed", "id: 0", "id: 41", "must-not-look-complete"}},
		{"timeline_complete", true, completeCP, true, []string{"event: checkpoint.start\n", "完整思考", "完整正文", "id: 19\nevent: checkpoint.commit\n"}, nil},
		{"timeline_incomplete", true, apptask.DisplayCheckpoint{
			Version: 1, TaskID: "writing-task-8", Cursor: 8, Complete: false,
			Events: []agentrun.Event{{Type: "thinking", Data: map[string]any{"content": "partial-thinking"}}},
		}, false, []string{"Display history exceeded the recovery budget", "event: turn.event\n", `"event":"rehydrate_required"`, `"code":"agent_stream.rehydrate_required"`, `"task_id":"writing-task-8"`},
			[]string{"partial-thinking", "id: 8"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			var sink taskStreamSink = rawSSESink{w: &buf}
			if tc.timeline {
				sink = newTestTimelineSink(context.Background(), &buf, false)
			}
			if committed, err := writeCheckpoint(sink, tc.cp); err != nil || committed != tc.wantCommit {
				t.Fatalf("committed=%t err=%v", committed, err)
			}
			out := buf.String()
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Fatalf("missing %q in %q", w, out)
				}
			}
			for _, f := range tc.forbid {
				if strings.Contains(out, f) {
					t.Fatalf("unexpected %q in %q", f, out)
				}
			}
		})
	}
}
