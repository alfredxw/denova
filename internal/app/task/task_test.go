package task

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	agentrun "denova/internal/agents/run"
	"denova/internal/observability"
)

func newDeferredTask(t *testing.T, eventLimit, byteLimit int) *Task {
	t.Helper()
	tsk, err := NewDeferred(nil)
	if err != nil {
		t.Fatal(err)
	}
	if eventLimit > 0 || byteLimit > 0 {
		tsk.ConfigureRetention(eventLimit, byteLimit)
	}
	return tsk
}

func drainSub(sub *Subscription) int {
	n := 0
	for range sub.Events() {
		n++
	}
	return n
}

func TestTaskLifecycleSubscriptionsAndPanicRecovery(t *testing.T) {
	t.Run("slow_subscriber_disconnects", func(t *testing.T) {
		started, emitAll, emitted, finish := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
		tsk := New(func(_ context.Context, _ *Task, emit func(agentrun.Event)) {
			close(started)
			<-emitAll
			for range 257 {
				emit(agentrun.Event{Type: "chunk"})
			}
			close(emitted)
			<-finish
		})
		<-started
		initial, slow := tsk.Subscribe()
		if len(initial) != 0 {
			t.Fatalf("initial = %d, want 0", len(initial))
		}
		close(emitAll)
		<-emitted
		if got := drainSub(slow); got != 256 || slow.EndReason() != SubscriptionLagged {
			t.Fatalf("slow got=%d reason=%q", got, slow.EndReason())
		}
		replay, live := tsk.Subscribe()
		if len(replay) != 257 {
			t.Fatalf("replay = %d, want 257", len(replay))
		}
		close(finish)
		drainSub(live)
	})

	t.Run("ignores_events_after_finish", func(t *testing.T) {
		tsk := New(func(_ context.Context, _ *Task, emit func(agentrun.Event)) { emit(agentrun.Event{Type: "done"}) })
		_, live := tsk.Subscribe()
		drainSub(live)
		tsk.Emit(agentrun.Event{Type: "error"})
		tsk.Abort()
		replay, closed := tsk.Subscribe()
		if len(replay) != 1 || replay[0].Cursor != 1 || replay[0].Event.Type != "done" || tsk.Status() != Done {
			t.Fatalf("post-finish replay=%#v status=%q", replay, tsk.Status())
		}
		if _, open := <-closed.Events(); open || closed.EndReason() != SubscriptionTaskFinished {
			t.Fatalf("closed sub open=%v reason=%q", open, closed.EndReason())
		}
	})

	t.Run("done_and_reject_publish_canceled_context", func(t *testing.T) {
		started := make(chan context.Context, 1)
		tsk := New(func(ctx context.Context, _ *Task, _ func(agentrun.Event)) { started <- ctx })
		ctx := <-started
		<-tsk.Done()
		if ctx.Err() == nil {
			t.Fatal("Done closed before ctx canceled")
		}
		def := newDeferredTask(t, 0, 0)
		dctx := def.ctx
		def.RejectStart(errors.New("rejected"))
		<-def.Done()
		if dctx.Err() == nil {
			t.Fatal("RejectStart published Done before canceling ctx")
		}
	})

	t.Run("detached_context_retains_request_id", func(t *testing.T) {
		caller, cancel := context.WithCancel(observability.WithRequestID(context.Background(), "request-123"))
		tsk, err := NewDeferredWithContext(caller, nil)
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		observed, release := make(chan context.Context, 1), make(chan struct{})
		if err := tsk.Start(func(ctx context.Context, _ *Task, _ func(agentrun.Event)) { observed <- ctx; <-release }); err != nil {
			t.Fatal(err)
		}
		tctx := <-observed
		if observability.RequestID(tctx) != "request-123" || tctx.Err() != nil {
			t.Fatalf("detached ctx id=%q err=%v", observability.RequestID(tctx), tctx.Err())
		}
		close(release)
		<-tsk.Done()
	})

	t.Run("abort_vs_terminal_events", func(t *testing.T) {
		settle := make(chan struct{})
		tsk := New(func(ctx context.Context, _ *Task, emit func(agentrun.Event)) {
			<-ctx.Done()
			<-settle
			emit(agentrun.Event{Type: "done"})
		})
		tsk.Abort()
		if snap := tsk.Snapshot(); !snap.CancelRequested || snap.Finished || snap.Status != Running {
			t.Fatalf("early abort snap = %#v", snap)
		}
		close(settle)
		<-tsk.Done()
		if snap := tsk.Snapshot(); !snap.CancelRequested || !snap.Finished || snap.Status != Done {
			t.Fatalf("durable completion lost: %#v", snap)
		}

		aborted := New(func(ctx context.Context, _ *Task, emit func(agentrun.Event)) {
			<-ctx.Done()
			emit(agentrun.Event{Type: "aborted"})
		})
		aborted.Abort()
		<-aborted.Done()
		if snap := aborted.Snapshot(); !snap.CancelRequested || !snap.Finished || snap.Status != Aborted {
			t.Fatalf("aborted snap = %#v", snap)
		}
	})

	t.Run("panic_recovery_and_registered_publish", func(t *testing.T) {
		tsk := New(func(context.Context, *Task, func(agentrun.Event)) { panic("worker exploded") })
		<-tsk.Done()
		snap := tsk.Snapshot()
		if !snap.Finished || snap.Status != Failed || snap.TerminalReason != "Agent task panicked" {
			t.Fatalf("panic snap = %#v", snap)
		}
		replay, sub, err := tsk.SubscribeAfter(0)
		if err != nil || len(replay) != 1 || replay[0].Event.Type != "error" {
			t.Fatalf("panic replay=%#v err=%v", replay, err)
		}
		data, ok := taskDisplayDataMap(replay[0].Event.Data)
		details, _ := data["details"].(map[string]any)
		if !ok || data["code"] != "agent_runtime.panic" || details["detail"] != "worker exploded" {
			t.Fatalf("panic payload = %#v", data)
		}
		if _, open := <-sub.Events(); open || sub.EndReason() != SubscriptionTaskFinished {
			t.Fatalf("panic sub open=%v reason=%q", open, sub.EndReason())
		}

		var registered *Task
		ran := make(chan struct{})
		reg, err := NewRegistered(func(x *Task) error { registered = x; return nil }, func(_ context.Context, x *Task, _ func(agentrun.Event)) {
			if registered != x {
				t.Error("task ran before registration")
			}
			close(ran)
		})
		if err != nil {
			t.Fatal(err)
		}
		<-ran
		<-reg.Done()
		if registered != reg {
			t.Fatal("registered a different task")
		}
	})

	t.Run("opaque_restart_scoped_ids", func(t *testing.T) {
		first, second := newTaskID(), newTaskID()
		if first == second || !strings.HasPrefix(first, "task-"+taskProcessNonce+"-") || !strings.HasPrefix(second, "task-"+taskProcessNonce+"-") {
			t.Fatalf("invalid task IDs: %q %q", first, second)
		}
		other := "00000000000000000000000000000000"
		if other == taskProcessNonce {
			other = "ffffffffffffffffffffffffffffffff"
		}
		if stale := strings.Replace(first, taskProcessNonce, other, 1); stale == first || strings.HasPrefix(stale, "task-"+taskProcessNonce+"-") {
			t.Fatalf("stale ID aliased current process: %q", stale)
		}
	})
}

func TestTaskRetentionAndCursorReplay(t *testing.T) {
	release, emitted := make(chan struct{}), make(chan struct{})
	tsk := New(func(_ context.Context, _ *Task, emit func(agentrun.Event)) {
		emit(agentrun.Event{Type: "chunk", Data: "one"})
		emit(agentrun.Event{Type: "chunk", Data: "two"})
		close(emitted)
		<-release
	})
	<-emitted
	replay, sub, err := tsk.SubscribeAfter(1)
	if err != nil || len(replay) != 1 || replay[0].Cursor != 2 || replay[0].Event.Data != "two" {
		t.Fatalf("resume replay=%#v err=%v", replay, err)
	}
	if _, _, err := tsk.SubscribeAfter(3); !errors.Is(err, ErrCursorAhead) {
		t.Fatalf("ahead cursor err = %v", err)
	}
	close(release)
	drainSub(sub)

	bounded := newDeferredTask(t, 3, 1<<20)
	for i := 1; i <= 5; i++ {
		bounded.Emit(agentrun.Event{Type: "chunk", Data: fmt.Sprintf("chunk-%d", i)})
	}
	if bounded.Cursor() != 5 || len(bounded.events) != 3 {
		t.Fatalf("cursor=%d retained=%d", bounded.Cursor(), len(bounded.events))
	}
	if _, _, err := bounded.SubscribeAfter(1); !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("expired err = %v", err)
	}
	replay, sub, err = bounded.SubscribeAfter(2)
	if err != nil || len(replay) != 3 || replay[0].Cursor != 3 || replay[2].Cursor != 5 {
		t.Fatalf("retained replay = %#v err=%v", replay, err)
	}
	bounded.RejectStart(errors.New("done"))
	drainSub(sub)

	oversized := newDeferredTask(t, 3, 32)
	oversized.Emit(agentrun.Event{Type: "chunk", Data: strings.Repeat("x", 128)})
	if len(oversized.events) != 0 || oversized.retainedBytes != 0 {
		t.Fatalf("oversized retained=%d bytes=%d", len(oversized.events), oversized.retainedBytes)
	}
	if _, _, err := oversized.SubscribeAfter(0); !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("oversized cursor 0 err = %v", err)
	}
	if replay, sub, err := oversized.SubscribeAfter(1); err != nil || len(replay) != 0 {
		t.Fatalf("cursor 1 replay=%#v err=%v", replay, err)
	} else {
		oversized.RejectStart(errors.New("done"))
		drainSub(sub)
	}
}

func TestTaskDisplayCheckpoints(t *testing.T) {
	t.Run("active_overflow_and_live_follow", func(t *testing.T) {
		tsk := newDeferredTask(t, 3, 1<<20)
		tsk.Emit(agentrun.Event{Type: "agent_cycle_started", Data: map[string]any{"command_id": "command-1", "delivery": "start_turn", "message": "继续写", "operation_id": "operation-1", "cycle": 1}})
		for _, frag := range []string{"一", "段", "完整", "思考", "。"} {
			tsk.Emit(agentrun.Event{Type: "thinking", Data: map[string]any{"content": frag, "run_id": "run-1"}})
		}
		replay, sub, err := tsk.SubscribeDisplayAfter(0)
		if err != nil || len(replay.Events) != 0 || replay.Checkpoint == nil || replay.Checkpoint.Cursor != 6 || !replay.Checkpoint.Complete || replay.Checkpoint.Settled || len(replay.Checkpoint.Events) != 2 {
			t.Fatalf("overflow checkpoint = %#v err=%v", replay, err)
		}
		if data, _ := taskDisplayDataMap(replay.Checkpoint.Events[1].Data); data["content"] != "一段完整思考。" {
			t.Fatalf("thinking = %#v", data)
		}
		tsk.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "正文", "run_id": "run-1"}})
		if live := <-sub.Events(); live.Cursor != 7 || live.Event.Type != "chunk" {
			t.Fatalf("live = %#v", live)
		}
		tsk.RejectStart(errors.New("done"))
		drainSub(sub)
	})

	t.Run("finished_tool_args_assembly", func(t *testing.T) {
		tsk := newDeferredTask(t, 4, 1<<20)
		if err := tsk.Start(func(_ context.Context, _ *Task, emit func(agentrun.Event)) {
			emit(agentrun.Event{Type: "agent_cycle_started", Data: map[string]any{"command_id": "command-1", "cycle": 1}})
			emit(agentrun.Event{Type: "tool_call", Data: map[string]any{"id": "call-1", "name": "read", "args": "", "run_id": "run-1"}})
			for _, d := range []string{`{"path"`, `:"chapter.md"`, `}`} {
				emit(agentrun.Event{Type: "tool_args_delta", Data: map[string]any{"id": "call-1", "delta": d, "run_id": "run-1"}})
			}
			emit(agentrun.Event{Type: "done", Data: map[string]any{}})
		}); err != nil {
			t.Fatal(err)
		}
		<-tsk.Done()
		replay, sub, err := tsk.SubscribeDisplayAfter(0)
		if err != nil || replay.Checkpoint == nil || !replay.Checkpoint.Complete || !replay.Checkpoint.Settled || replay.Checkpoint.Cursor != 6 || len(replay.Checkpoint.Events) != 3 {
			t.Fatalf("finished checkpoint = %#v err=%v", replay, err)
		}
		if tool, _ := taskDisplayDataMap(replay.Checkpoint.Events[1].Data); tool["args"] != `{"path":"chapter.md"}` || replay.Checkpoint.Events[2].Type != "done" {
			t.Fatalf("tool/done = %#v", replay.Checkpoint.Events)
		}
		if _, open := <-sub.Events(); open || sub.EndReason() != SubscriptionTaskFinished {
			t.Fatalf("finished sub open=%v reason=%q", open, sub.EndReason())
		}
	})

	t.Run("incomplete_omission_and_persistence_barrier", func(t *testing.T) {
		tsk := newDeferredTask(t, 1, 1<<20)
		tsk.Emit(agentrun.Event{Type: "agent_cycle_started", Data: map[string]any{"command_id": "c1", "cycle": 1}})
		tsk.Emit(agentrun.Event{Type: "thinking", Data: map[string]any{"content": "omitted"}})
		replay, sub, err := tsk.SubscribeDisplayAfter(0)
		if err != nil || replay.Checkpoint == nil || replay.Checkpoint.Complete || replay.Checkpoint.Cursor != 2 || len(replay.Checkpoint.Events) != 1 || replay.Checkpoint.Events[0].Type != "agent_cycle_started" {
			t.Fatalf("incomplete checkpoint = %#v err=%v", replay, err)
		}
		tsk.RejectStart(errors.New("done"))
		drainSub(sub)

		barrier := newDeferredTask(t, 1, 64)
		barrier.Emit(agentrun.Event{Type: "agent_cycle_started", Data: map[string]any{"command_id": "c1", "message": strings.Repeat("x", 256), "cycle": 1}})
		replay, sub, err = barrier.SubscribeDisplayAfter(0)
		if err != nil || replay.Checkpoint == nil || replay.Checkpoint.Complete || !replay.Checkpoint.PersistenceRequired || len(replay.Checkpoint.Events) != 0 {
			t.Fatalf("barrier checkpoint = %#v err=%v", replay, err)
		}
		barrier.Unsubscribe(sub)
		barrier.Emit(agentrun.Event{Type: "interactive_turn_persisted", Data: map[string]any{"turn_id": "turn-1"}})
		replay, sub, err = barrier.SubscribeDisplayAfter(0)
		if err != nil || replay.Checkpoint == nil || replay.Checkpoint.PersistenceRequired {
			t.Fatalf("persisted barrier = %#v err=%v", replay, err)
		}
		barrier.RejectStart(errors.New("done"))
		drainSub(sub)
	})

	t.Run("terminal_outcome_after_eviction", func(t *testing.T) {
		for _, tc := range []struct {
			event      agentrun.Event
			wantStatus Status
			wantReason string
		}{
			{agentrun.Event{Type: "error", Data: map[string]string{"message": "provider failed after acceptance"}}, Failed, "provider failed after acceptance"},
			{agentrun.Event{Type: "aborted", Data: map[string]string{"reason": "user_requested"}}, Aborted, "user_requested"},
		} {
			tsk := New(func(_ context.Context, _ *Task, emit func(agentrun.Event)) { emit(tc.event) })
			<-tsk.Done()
			if tsk.ReleaseDisplayReplay() == 0 {
				t.Fatal("nothing released")
			}
			replay, sub, err := tsk.SubscribeDisplayAfter(0)
			if err != nil || replay.Checkpoint == nil || replay.Checkpoint.Complete || !replay.Checkpoint.Settled || replay.Checkpoint.Status != tc.wantStatus || replay.Checkpoint.TerminalReason != tc.wantReason {
				t.Fatalf("evicted checkpoint = %#v err=%v", replay, err)
			}
			if _, open := <-sub.Events(); open || sub.EndReason() != SubscriptionTaskFinished {
				t.Fatalf("evicted sub open=%v reason=%q", open, sub.EndReason())
			}
		}
	})

	t.Run("retry_retraction_and_linear_streaming", func(t *testing.T) {
		tsk := newDeferredTask(t, 5, 1<<20)
		tsk.Emit(agentrun.Event{Type: "agent_cycle_started", Data: map[string]any{"command_id": "c1", "cycle": 1}})
		tsk.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "accepted", "run_id": "r1", "display_segment_id": "seg-ok"}})
		tsk.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "broken ", "run_id": "r1", "display_segment_id": "seg-bad"}})
		tsk.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "draft", "run_id": "r1", "display_segment_id": "seg-bad"}})
		tsk.Emit(agentrun.Event{Type: "tool_call", Data: map[string]any{"id": "tool-bad", "name": "write", "args": `{`, "run_id": "r1"}})
		tsk.Emit(agentrun.Event{Type: "model_retry", Data: map[string]any{"run_id": "r1", "attempt": 1, "max_attempts": 3, "discard_ids": []string{"seg-bad", "tool-bad"}}})
		tsk.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "recovered", "run_id": "r1", "display_segment_id": "seg-rec"}})
		replay, sub, err := tsk.SubscribeDisplayAfter(0)
		if err != nil || replay.Checkpoint == nil || !replay.Checkpoint.Complete || len(replay.Checkpoint.Events) != 4 {
			t.Fatalf("retry checkpoint = %#v err=%v", replay, err)
		}
		for _, ev := range replay.Checkpoint.Events {
			if data, _ := taskDisplayDataMap(ev.Data); data["display_segment_id"] == "seg-bad" || data["id"] == "tool-bad" {
				t.Fatalf("retracted item remained: %#v", ev)
			}
		}
		tsk.RejectStart(errors.New("done"))
		drainSub(sub)

		scale := newDeferredTask(t, 4, 4<<20)
		scale.Emit(agentrun.Event{Type: "agent_cycle_started", Data: map[string]any{"command_id": "c1", "cycle": 1}})
		for range 4000 {
			scale.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "ab", "run_id": "r1", "display_segment_id": "seg-1"}})
		}
		scale.Emit(agentrun.Event{Type: "tool_call", Data: map[string]any{"id": "call-1", "name": "write", "args": "", "run_id": "r1"}})
		for range 2000 {
			scale.Emit(agentrun.Event{Type: "tool_args_delta", Data: map[string]any{"id": "call-1", "delta": "cd", "run_id": "r1"}})
		}
		replay, sub, err = scale.SubscribeDisplayAfter(0)
		if err != nil || replay.Checkpoint == nil || len(replay.Checkpoint.Events) != 3 {
			t.Fatalf("scale checkpoint = %#v err=%v", replay, err)
		}
		chunkData, _ := taskDisplayDataMap(replay.Checkpoint.Events[1].Data)
		toolData, _ := taskDisplayDataMap(replay.Checkpoint.Events[2].Data)
		if len(chunkData["content"].(string)) != 8000 || len(toolData["args"].(string)) != 4000 {
			t.Fatalf("scale lens mismatch: chunk=%d tool=%d", len(chunkData["content"].(string)), len(toolData["args"].(string)))
		}
		scale.RejectStart(errors.New("done"))
		drainSub(sub)
	})
}

func TestReplayAdmissionBudgetsAndLimits(t *testing.T) {
	var admission ReplayAdmission
	t1, t2 := newDeferredTask(t, 0, 0), newDeferredTask(t, 0, 0)
	t.Cleanup(func() { t1.RejectStart(errors.New("cleanup")); t2.RejectStart(errors.New("cleanup")) })
	r1, err := admission.Reserve(t1)
	if err != nil {
		t.Fatal(err)
	}
	defer r1.Release()
	r2, err := admission.Reserve(t2)
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Release()
	if stats := admission.Stats(); stats.ActiveTasks != 2 || stats.ActiveBytes != 2*t1.DisplayReplayCharge() {
		t.Fatalf("stats = %#v", stats)
	}

	var bounded ReplayAdmission
	tasks := make([]*Task, 0, DefaultMaxActiveReplayTasks+1)
	reservations := make([]*ReplayReservation, 0, DefaultMaxActiveReplayTasks)
	defer func() {
		for _, r := range reservations {
			r.Release()
		}
		for _, x := range tasks {
			x.RejectStart(errors.New("cleanup"))
		}
	}()
	for range DefaultMaxActiveReplayTasks {
		x := newDeferredTask(t, 0, 0)
		tasks = append(tasks, x)
		r, err := bounded.Reserve(x)
		if err != nil {
			t.Fatal(err)
		}
		reservations = append(reservations, r)
	}
	overflow := newDeferredTask(t, 0, 0)
	tasks = append(tasks, overflow)
	if r, err := bounded.Reserve(overflow); r != nil || !errors.Is(err, ErrReplayCapacity) {
		t.Fatalf("overflow = %#v err=%v", r, err)
	}
	if bounded.Stats().ActiveBytes > DefaultActiveReplayByteLimit {
		t.Fatalf("active bytes exceeded limit: %d", bounded.Stats().ActiveBytes)
	}
	reservations[0].Release()
	if repl, err := bounded.Reserve(overflow); err != nil {
		t.Fatal(err)
	} else {
		repl.Release()
	}

	var configured ReplayAdmission
	configured.Configure(ReplayAdmissionLimits{MaxActive: 1, MaxBytes: 1 << 30})
	a, b := newDeferredTask(t, 0, 0), newDeferredTask(t, 0, 0)
	t.Cleanup(func() { a.RejectStart(errors.New("cleanup")); b.RejectStart(errors.New("cleanup")) })
	ra, err := configured.Reserve(a)
	if err != nil {
		t.Fatal(err)
	}
	defer ra.Release()
	if _, err := configured.Reserve(b); !errors.Is(err, ErrReplayCapacity) {
		t.Fatalf("configured limit err = %v", err)
	}
}
