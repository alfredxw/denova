package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentengine "github.com/alfredxw/denova/agent/engine"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentasync "github.com/alfredxw/denova/agent/internal/async"
	agentretry "github.com/alfredxw/denova/agent/internal/retry"
	"github.com/alfredxw/denova/agent/internal/testkit"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func TestSessionTranscriptRetentionIncompleteReasonsAndPartialGuard(t *testing.T) {
	store := agentsession.Memory()
	model := textModel("first answer", "second answer")
	owner, sess := reopenSession(t, nil, agentengine.Definition{Name: "test", Model: model}, store, agentsession.Named("main"))
	if _, res := runAndWait(t, sess, agentschema.Text("first question")); res.Status != agentschema.ResultCompleted {
		t.Fatalf("first = %+v", res)
	}
	_, sess = reopenSession(t, owner, agentengine.Definition{Name: "test", Model: model}, store, agentsession.Named("main"))
	if _, res := runAndWait(t, sess, agentschema.Text("second question")); res.Status != agentschema.ResultCompleted {
		t.Fatalf("second = %+v", res)
	}
	if calls := model.Calls(); len(calls) != 2 || len(calls[1].Messages) != 3 || calls[1].Messages[0].Content != "first question" || calls[1].Messages[1].Content != "first answer" {
		t.Fatalf("second model transcript = %#v", calls)
	}

	// Incomplete model finish reasons keep partial output.
	for _, tc := range []struct{ finish, want string }{
		{"length", agentschema.ModelOutputTruncatedReason},
		{"model_context_window_exceeded", agentschema.ModelContextWindowExceededReason},
		{"content_filter", agentschema.ModelOutputFilteredReason},
		{"incomplete", agentschema.ModelOutputIncompleteReason},
	} {
		t.Run(tc.finish, func(t *testing.T) {
			resp := agentschema.AssistantMessage("partial answer", nil)
			resp.ResponseMeta = &agentschema.ResponseMeta{FinishReason: tc.finish}
			o := newTestAgent(t, agentengine.Definition{Name: "test", Model: testkit.NewScriptedModel(testkit.ModelStep{Message: resp})})
			s := openSession(t, o, agentsession.Named(tc.finish))
			run := testkit.Must(s.Run(context.Background(), agentschema.Text("answer fully")))(t)
			res, waitErr := run.Wait(context.Background())
			snap, _ := s.Snapshot(context.Background())
			if res.Status != agentschema.ResultIncomplete || res.Reason != tc.want || waitErr == nil || len(snap.RecentRuns) != 1 || snap.RecentRuns[0].Output != "partial answer" {
				t.Fatalf("incomplete=%+v err=%v recent=%+v", res, waitErr, snap.RecentRuns)
			}
		})
	}

	// Active run does not persist partial model output.
	gm := newGatedModel()
	o2 := newTestAgent(t, agentengine.Definition{Name: "test", Model: gm}, WithSessionStore(newObservingSessionStore()))
	s2 := openSession(t, o2, agentsession.Named("partial-transcript"))
	run := testkit.Must(s2.Run(context.Background(), agentschema.Text("wait")))(t)
	<-gm.started
	var persisted journalTranscript
	_, _ = s2.log.Replay(context.Background(), func(rec agentsession.Record) error {
		if rec.Kind == sessionTranscriptRecord {
			var tr persistedSessionTranscript
			_ = json.Unmarshal(rec.Data, &tr)
			persisted, _ = decodeJournalTranscript(tr.EngineState)
		}
		return nil
	})
	if len(persisted.Messages) != 1 || persisted.Messages[0].Role != agentschema.User {
		t.Fatalf("checkpoint retained unaccepted output: %#v", persisted.Messages)
	}
	close(gm.release)
	_ = testkit.Must(run.Wait(context.Background()))(t)
}

func TestCloseSessionsSnapshotStartedAtInspectAndAborts(t *testing.T) {
	ctx := context.Background()
	// CloseSessions closes active child session tree.
	gm := newGatedModel()
	owner := newTestAgent(t, agentengine.Definition{Name: "test", Model: gm})
	parent := openSession(t, owner, agentsession.Named("parent"))
	attrs, _ := ChildSessionAttributes(parent.Key())
	attrs["agent"] = "researcher"
	child := openSession(t, owner, agentsession.Key{Namespace: "task.researcher", ID: "child", Attributes: attrs})
	childRun := testkit.Must(child.Run(ctx, agentschema.Text("wait")))(t)
	<-gm.started
	sel := agentsession.Selector{Namespace: "task.researcher", Attributes: map[string]string{"agent": "researcher"}}
	if c, err := owner.CountActiveSessions(ctx, sel); err != nil || c != 1 {
		t.Fatalf("active child count = %d err=%v", c, err)
	}
	testkit.MustOK(t, owner.CloseSessions(ctx, agentsession.Selector{Namespace: parent.Key().Namespace, ID: parent.Key().ID}))
	if res, err := childRun.Wait(ctx); err != nil || res.Status != agentschema.ResultAborted {
		t.Fatalf("closed child result = %+v err=%v", res, err)
	}
	if c, _ := owner.CountActiveSessions(ctx, sel); c != 0 {
		t.Fatalf("active child count after close = %d", c)
	}

	// Snapshot live coordination + queued StartedAt + aborting pending run does not start successor + cancelled control context.
	gm2 := newGatedModel()
	o2 := newTestAgent(t, agentengine.Definition{Name: "test", Model: gm2})
	s := openSession(t, o2, agentsession.Named("live"))
	active, _ := s.Run(ctx, agentschema.Text("active"))
	<-gm2.started
	if active.startedAtValue().IsZero() {
		t.Fatal("active Run has no StartedAt")
	}
	cancelled, cancelFn := context.WithCancel(ctx)
	cancelFn()
	if _, err := s.Queue(cancelled, agentschema.Text("q")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Queue cancelled err=%v", err)
	}
	if _, err := active.Steer(cancelled, agentschema.Text("st")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Steer cancelled err=%v", err)
	}
	if _, err := s.FollowUp(cancelled, agentschema.Text("fu")); !errors.Is(err, context.Canceled) {
		t.Fatalf("FollowUp cancelled err=%v", err)
	}
	if _, err := active.Abort(cancelled, agentevent.AbortRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Abort cancelled err=%v", err)
	}
	queued, _ := s.Queue(ctx, agentschema.Text("same run"))
	if _, err := queued.Cancel(cancelled, agentevent.QueueControlRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Cancel cancelled err=%v", err)
	}
	if _, err := queued.Interrupt(cancelled, agentevent.QueueControlRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Interrupt cancelled err=%v", err)
	}
	pending, _ := testFollowUpRun(s, agentschema.Text("pending"))
	successor, _ := testFollowUpRun(s, agentschema.Text("successor"))
	if !pending.startedAtValue().IsZero() {
		t.Fatal("queued Run started before activation")
	}
	_ = active.handleEngineEvent(agentengine.ToolStarted{Event: agentevent.ToolStarted{CallID: "tool-1", Name: "read"}, ExecutionAuthorized: true})
	snap, _ := s.Snapshot(ctx)
	if len(snap.QueuedRuns) != 3 || snap.QueuedRuns[0].CommandID != queued.ID() || len(snap.OpenTools) != 1 || snap.OpenTools[0].CallID != "tool-1" {
		t.Fatalf("unexpected live snapshot: %+v", snap)
	}
	_ = active.handleEngineEvent(agentengine.ToolFinished{Event: agentevent.ToolFinished{CallID: "tool-1", Name: "read"}})
	if snap, _ = s.Snapshot(ctx); len(snap.OpenTools) != 0 {
		t.Fatalf("finished tool remained open")
	}
	_ = testkit.Must(pending.Abort(ctx, agentevent.AbortRequest{Reason: "no longer needed"}))(t)
	if res, err := pending.Wait(ctx); err != nil || res.Status != agentschema.ResultAborted || res.Reason != "no longer needed" || gm2.callCount() != 1 {
		t.Fatalf("pending abort=%+v err=%v calls=%d", res, err, gm2.callCount())
	}
	_, _ = queued.Cancel(ctx, agentevent.QueueControlRequest{})
	close(gm2.release)
	_, _ = active.Wait(ctx)
	_, _ = successor.Wait(ctx)
	if successor.startedAtValue().IsZero() {
		t.Fatal("successor did not record StartedAt")
	}
	var sawRunStarted bool
	for ev := range successor.Events() {
		if st, ok := ev.Payload.(agentevent.RunStarted); ok {
			if !st.StartedAt.Equal(successor.startedAtValue()) {
				t.Fatalf("RunStarted timestamp mismatch")
			}
			sawRunStarted = true
		}
	}
	if !sawRunStarted {
		t.Fatal("missing RunStarted event")
	}

	// Inspect uses UTC StartedAt.
	insp, err := openSession(t, newTestAgent(t, agentengine.Definition{Name: "test", Model: textModel()}), agentsession.Named("insp")).Inspect(ctx, agentschema.Text("inspect"))
	if err != nil || insp.Run.StartedAt.Location() != time.UTC {
		t.Fatalf("inspect StartedAt = %v err=%v", insp.Run.StartedAt, err)
	}

	// Abort preserves caller reason during model call and mid-stream, and survives cold reopen.
	store := agentsession.Memory()
	gm3 := newGatedModel()
	key := agentsession.Named("abort-retry")
	o3, s3 := reopenSession(t, nil, agentengine.Definition{Name: "abort", Model: gm3}, store, key)
	r3, _ := s3.Run(ctx, agentschema.Text("wait"))
	<-gm3.started
	abortReq := agentevent.AbortRequest{IdempotencyKey: "cancel-once", Reason: "user requested"}
	receipt := testkit.Must(r3.Abort(ctx, abortReq))(t)
	if res, err := r3.Wait(ctx); err != nil || res.Status != agentschema.ResultAborted || res.Reason != "user requested" {
		t.Fatalf("abort=%+v err=%v", res, err)
	}
	checkRetry := func(h *Run) {
		rev := h.session.revision
		if got, err := h.Abort(ctx, abortReq); err != nil || got != receipt {
			t.Fatalf("abort retry=%+v err=%v", got, err)
		}
		if _, err := h.Abort(ctx, agentevent.AbortRequest{IdempotencyKey: "cancel-once", Reason: "other"}); !errors.Is(err, ErrIdempotencyConflict) {
			t.Fatalf("conflict err=%v", err)
		}
		if _, err := h.Abort(ctx, agentevent.AbortRequest{IdempotencyKey: "new-cancel"}); !errors.Is(err, agentschema.ErrRunSettled) {
			t.Fatalf("settled err=%v", err)
		}
		if h.session.revision != rev || len(h.session.runs) != 0 {
			t.Fatal("retry mutated journal or live registry")
		}
	}
	checkRetry(r3)
	_, s3 = reopenSession(t, o3, agentengine.Definition{Name: "abort", Model: gm3}, store, key)
	hist, found, err := s3.AttachRun(ctx, r3.ID())
	if err != nil || !found {
		t.Fatalf("attach historical err=%v found=%v", err, found)
	}
	checkRetry(hist)

	// Abort while streaming preserves caller reason.
	streamStarted := make(chan struct{})
	var streamOnce sync.Once
	streamModel := testkit.NewScriptedModel(testkit.ModelStep{
		StreamFn: func(ctx context.Context, _ []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
			first := true
			return agentstream.StreamReaderWithConvert(agentstream.StreamReaderFromArray([]bool{true, false}), func(bool) (*agentschema.Message, error) {
				if first {
					first = false
					streamOnce.Do(func() { close(streamStarted) })
					return agentschema.AssistantMessage("partial", nil), nil
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}), nil
		},
	})
	s4 := openSession(t, newTestAgent(t, agentengine.Definition{Name: "s", Model: streamModel}), agentsession.Named("abort-stream"))
	r4, _ := s4.Run(ctx, agentschema.Text("stream"))
	<-streamStarted
	_, _ = r4.Abort(ctx, agentevent.AbortRequest{Reason: "user_requested"})
	if res, err := r4.Wait(ctx); err != nil || res.Status != agentschema.ResultAborted || res.Reason != "user_requested" {
		t.Fatalf("stream abort=%+v err=%v", res, err)
	}
}

type blockedOpenStore struct {
	agentsession.Store
	entered, release chan struct{}
}

func (s *blockedOpenStore) Open(ctx context.Context, key agentsession.Key) (agentsession.Log, error) {
	if key.ID == "slow" {
		close(s.entered)
		select {
		case <-s.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return s.Store.Open(ctx, key)
}

type scopedDeleteStore struct {
	agentsession.Store
	mu      sync.Mutex
	deleted []agentsession.Key
}

func (s *scopedDeleteStore) List(ctx context.Context, sel agentsession.Selector) ([]agentsession.Key, error) {
	if sel.All {
		return nil, errors.New("unexpected global Agent Session catalog scan")
	}
	return s.Store.List(ctx, sel)
}

func (s *scopedDeleteStore) Delete(ctx context.Context, key agentsession.Key) error {
	if err := s.Store.Delete(ctx, key); err != nil {
		return err
	}
	s.mu.Lock()
	s.deleted = append(s.deleted, key)
	s.mu.Unlock()
	return nil
}

func TestInspectCommandLookupSlowOpenDeleteAndEventGap(t *testing.T) {
	ctx := t.Context()

	// RunInput before cycle checkpoint preserves accepted input.
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	o1 := newTestAgent(t, agentengine.SourceFunc(func(ctx context.Context, _ agentengine.PrepareRequest) (agentengine.Definition, error) {
		select {
		case <-entered:
		default:
			close(entered)
		}
		select {
		case <-release:
			return agentengine.Definition{Model: textModel("done")}, nil
		case <-ctx.Done():
			return agentengine.Definition{}, ctx.Err()
		}
	}))
	s1 := openSession(t, o1, agentsession.Named("input-admission"))
	in := agentschema.Input{Text: "accepted work", IdempotencyKey: "start", Goal: &agentschema.GoalMutation{Kind: agentschema.GoalSet, Objective: "finish"}}
	r1, _ := s1.Run(ctx, in)
	<-entered
	if got, found, err := s1.RunInput(ctx, r1.ID()); err != nil || !found || got.Text != in.Text || got.IdempotencyKey != in.IdempotencyKey {
		t.Fatalf("RunInput during admission=%+v found=%v err=%v", got, found, err)
	}

	// InspectSession does not materialize recovery interactions or append records; Session does.
	store := agentsession.Memory()
	key := agentsession.Named("unfinished-write")
	log, _ := store.Open(ctx, key)
	pi := persistedInput{Receipt: agentevent.CommandReceipt{CommandID: "start", RunID: "run", Cursor: 1}, Kind: inputRun, Hash: "accepted-input"}
	_, pi.Input, _ = agentengine.EncodeInput(agentschema.Text("write"))
	rA, _ := sessionRecord(sessionInputRecord, pi)
	rB, _ := sessionRecord(turnStartedRecord, persistedTurn{RunID: "run", CommandID: "start", At: time.Now()})
	rC, _ := sessionRecord(turnToolRecord, agentengine.PersistedTool{RunID: "run", CallID: "write", Name: "write", Started: true, Arguments: json.RawMessage(`{"path":"chapter.md"}`)})
	_, _ = log.Append(ctx, 0, rA, rB, rC)
	_ = log.Close()
	o2 := newTestAgent(t, agentengine.Definition{Name: "inspect", Model: textModel()}, WithSessionStore(store))
	snap, err := o2.InspectSession(ctx, key)
	if err != nil || snap.ActiveRunID != "run" || snap.ActiveStatus != agentschema.ResultSuspended || len(snap.PendingInteractions) != 0 || len(o2.sessions) != 0 {
		t.Fatalf("InspectSession=%+v err=%v", snap, err)
	}
	reader, _ := store.(agentsession.ReaderStore).OpenReader(ctx, key)
	recCount := 0
	_, _ = reader.Replay(ctx, func(agentsession.Record) error { recCount++; return nil })
	if recCount != 3 {
		t.Fatalf("InspectSession appended records: %d", recCount)
	}
	if snap, err = openSession(t, o2, key).Snapshot(ctx); err != nil || len(snap.PendingInteractions) != 1 || snap.PendingInteractions[0].Verification == nil {
		t.Fatalf("Session did not restore verification: %+v err=%v", snap, err)
	}

	// CommandRun survives 40-run eviction and cold reopen; cold inspection drops cancelled queue history and keeps cursor.
	store3 := newObservingSessionStore()
	replies := make([]string, 40)
	for i := range 40 {
		replies[i] = fmt.Sprintf("answer-%d", i)
	}
	m3 := textModel(replies...)
	o3, _ := New(ctx, agentengine.Definition{Name: "inspect", Model: m3}, WithSessionStore(store3))
	s3 := openSession(t, o3, agentsession.Named("exact-command"))
	var firstReceipt agentevent.CommandReceipt
	for i := range 40 {
		run, _ := runAndWait(t, s3, agentschema.Input{Text: fmt.Sprintf("message-%d", i), IdempotencyKey: fmt.Sprintf("command-%d", i)})
		if i == 0 {
			firstReceipt = run.Receipt()
		}
	}
	checkExact := func(s *Session) {
		if len(s.runs) != 0 {
			t.Fatalf("settled runs resident: %d", len(s.runs))
		}
		run, found, err := s.CommandRun(ctx, "command-0")
		if err != nil || !found || run.Snapshot().Receipt != firstReceipt || run.Snapshot().Output != "answer-0" {
			t.Fatalf("CommandRun=%v found=%v err=%v", run, found, err)
		}
		if _, found, err := s.CommandRun(ctx, "missing"); found || err != nil {
			t.Fatalf("missing=%v err=%v", found, err)
		}
		if retried, err := s.Run(ctx, agentschema.Input{Text: "message-0", IdempotencyKey: "command-0"}); err != nil || retried.Receipt() != firstReceipt {
			t.Fatalf("retry=%v err=%v", retried, err)
		}
		if _, err := s.Run(ctx, agentschema.Input{Text: "changed", IdempotencyKey: "command-0"}); !errors.Is(err, ErrIdempotencyConflict) {
			t.Fatalf("conflict err=%v", err)
		}
	}
	checkExact(s3)
	_, s3 = reopenSession(t, o3, agentengine.Definition{Name: "inspect", Model: m3}, store3, agentsession.Named("exact-command"))
	checkExact(s3)

	// Cancelled queue cold inspection keeps cursor and historical receipts.
	qStore := agentsession.Memory()
	oq, _ := New(ctx, agentengine.Definition{Model: textModel()}, WithSessionStore(qStore))
	qk := agentsession.Named("cancelled-queue")
	sq := openSession(t, oq, qk)
	var firstIn, firstCtrl agentevent.CommandReceipt
	for i := range 40 {
		q, _ := sq.Queue(ctx, agentschema.Input{Text: "queued evidence", IdempotencyKey: fmt.Sprintf("queue-%d", i)})
		c, _ := q.Cancel(ctx, agentevent.QueueControlRequest{IdempotencyKey: fmt.Sprintf("cancel-%d", i)})
		if i == 0 {
			firstIn, firstCtrl = q.Receipt(), c
		}
	}
	beforeQ, _ := sq.Snapshot(ctx)
	_ = oq.Close(ctx)
	oq = newTestAgent(t, agentengine.Definition{Model: textModel()}, WithSessionStore(qStore))
	afterQ, err := oq.InspectSession(ctx, qk)
	if err != nil || afterQ.Cursor != beforeQ.Cursor || len(afterQ.QueuedRuns) != 0 {
		t.Fatalf("cold cancelled queue inspection=%+v want cursor=%d err=%v", afterQ, beforeQ.Cursor, err)
	}
	sq = openSession(t, oq, qk)
	if q, err := sq.Queue(ctx, agentschema.Input{Text: "queued evidence", IdempotencyKey: "queue-0"}); err != nil || q.Receipt() != firstIn {
		t.Fatalf("queue retry=%v err=%v", q, err)
	} else if c, err := q.Cancel(ctx, agentevent.QueueControlRequest{IdempotencyKey: "cancel-0"}); err != nil || c != firstCtrl {
		t.Fatalf("cancel retry=%+v err=%v", c, err)
	}

	// Slow open does not block unrelated session.
	bStore := &blockedOpenStore{Store: agentsession.Memory(), entered: make(chan struct{}), release: make(chan struct{})}
	ob := newTestAgent(t, agentengine.Definition{Name: "slow", Model: textModel()}, WithSessionStore(bStore))
	agentasync.SafeGo(func() { _, _ = ob.Session(ctx, agentsession.Named("slow")) }, func(error) {})
	<-bStore.entered
	defer close(bStore.release)
	fastCtx, fastCancel := context.WithTimeout(ctx, time.Second)
	defer fastCancel()
	if _, err := ob.Session(fastCtx, agentsession.Named("fast")); err != nil {
		t.Fatalf("fast session blocked: %v", err)
	}

	// DeleteSessions discovers descendants bottom-up without global catalog scan.
	base := agentsession.Memory()
	delStore := &scopedDeleteStore{Store: base}
	rootK := agentsession.Named("root")
	ca, _ := ChildSessionAttributes(rootK)
	ca["agent"] = "researcher"
	childK := agentsession.Key{Namespace: "task.researcher", ID: "child", Attributes: ca}
	ga, _ := ChildSessionAttributes(childK)
	ga["agent"] = "critic"
	grandK := agentsession.Key{Namespace: "task.critic", ID: "grandchild", Attributes: ga}
	unrelatedK := agentsession.Named("unrelated")
	for _, k := range []agentsession.Key{rootK, childK, grandK, unrelatedK} {
		l, _ := base.Open(ctx, k)
		_ = l.Close()
	}
	od := newTestAgent(t, agentengine.Definition{Name: "del", Model: textModel()}, WithSessionStore(delStore))
	if err := od.DeleteSessions(ctx, agentsession.Selector{Namespace: rootK.Namespace, ID: rootK.ID}); err != nil {
		t.Fatal(err)
	}
	rem, _ := base.List(ctx, agentsession.Selector{All: true})
	if !reflect.DeepEqual(rem, []agentsession.Key{unrelatedK}) || !reflect.DeepEqual(delStore.deleted, []agentsession.Key{grandK, childK, rootK}) {
		t.Fatalf("delete mismatch: remaining=%#v deleted=%#v", rem, delStore.deleted)
	}

	// publishLatestEvent reports bounded loss.
	evCh := make(chan agentevent.Event, 2)
	var drops eventDropState
	publishLatestEvent(evCh, agentevent.Event{Cursor: 1, Payload: agentevent.AssistantDelta{Delta: "one"}}, &drops)
	publishLatestEvent(evCh, agentevent.Event{Cursor: 2, Payload: agentevent.AssistantDelta{Delta: "two"}}, &drops)
	publishLatestEvent(evCh, agentevent.Event{Cursor: 3, Payload: agentevent.AssistantDelta{Delta: "three"}}, &drops)
	gapEv, lastEv := <-evCh, <-evCh
	if gap, ok := gapEv.Payload.(agentevent.EventStreamGap); !ok || gap.Dropped != 2 || gap.ResumeAfter != 2 || lastEv.Cursor != 3 {
		t.Fatalf("gap=%#v last=%#v", gapEv, lastEv)
	}
}

func TestModelRetryNestedEventsAndToolPresentation(t *testing.T) {
	// Partial stream retry admits only the recovered response.
	var calls atomic.Int32
	retryModel := testkit.NewScriptedModel(
		testkit.ModelStep{StreamFn: func(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
			calls.Add(1)
			r, w := agentstream.Pipe[*agentschema.Message](-1)
			w.Send(agentschema.AssistantMessage("partial", []agentschema.ToolCall{testkit.MakeToolCall("unaccepted", "echo", `{}`)}), nil)
			w.Send(nil, errors.New("connection lost"))
			w.Close()
			return r, nil
		}},
		testkit.TextStep("complete"),
	)
	or := newTestAgent(t, agentengine.Definition{
		Name: "retry", Model: retryModel,
		Execution: agentexecution.ExecutionPolicy{ModelMaxAttempts: 2, Retry: &agentretry.RetryConfig{Decide: func(context.Context, agentretry.RetryContext) agentretry.RetryDecision {
			return agentretry.RetryDecision{Action: agentretry.RetryAgain, Reason: "test_transient"}
		}}},
	})
	sr := openSession(t, or, agentsession.Named("retry"))
	runAndWait(t, sr, agentschema.Text("go"))
	snap, _ := sr.Snapshot(context.Background())
	st, _ := decodeJournalTranscript(sr.engineState)
	if len(snap.RecentRuns) != 1 || snap.RecentRuns[0].Output != "complete" || len(st.Messages) != 2 || st.Messages[1].Content != "complete" || len(st.Messages[1].ToolCalls) != 0 {
		t.Fatalf("retry leak: recent=%+v msgs=%#v", snap.RecentRuns, st.Messages)
	}

	// NestedEvent preserves typed child lifecycle envelopes.
	childPayloads := []agentevent.EventPayload{
		agentevent.InteractionRequested{Request: agentinteraction.InteractionRequest{ID: "ask-child", Kind: agentinteraction.InteractionAsk}},
		agentevent.ArtifactProduced{CallID: "child-call", Artifact: agentschema.ToolArtifactRef{ID: "artifact-child", Complete: true}},
		agentevent.CompactionCommitted{State: agenthistory.CompactionState{ID: "compact-child", Revision: 1}},
		agentevent.RunSettled{Status: agentschema.ResultCompleted},
	}
	def := testkit.ReadOnlyTool("delegate", func(ctx context.Context, _ string) (string, error) {
		for i, p := range childPayloads {
			if err := agentevent.ForwardNestedEvent(ctx, agentevent.NestedEvent{
				Source:    agentevent.EventSource{Name: "researcher", Path: []string{"root", "researcher"}, InvocationID: "task-session/child-run", InvocationType: "task"},
				SessionID: "task-session", Child: agentevent.Event{Cursor: agentevent.Cursor(i + 1), RunID: "child-run", Payload: p},
			}); err != nil {
				return "", err
			}
		}
		return "child result", nil
	})
	def.Descriptor.Source, def.Descriptor.Execution = agenttool.ToolSourceOther, agenttool.ToolExecutionChild
	on := newTestAgent(t, agentengine.Definition{
		Name: "root",
		Model: testkit.NewScriptedModel(
			testkit.ToolCallStep(testkit.MakeToolCall("delegate-call", "delegate", `{}`)),
			testkit.TextStep("root final"),
		),
		Tools: mustStaticToolsIdentified(t, agentschema.CapabilityIdentity{Kind: "test.nested.typed", Version: 1}, def),
	})
	rn := testkit.Must(on.Run(context.Background(), agentschema.Text("delegate")))(t)
	if res, err := rn.Wait(context.Background()); err != nil || res.Status != agentschema.ResultCompleted {
		t.Fatalf("nested run=%+v err=%v", res, err)
	}
	var nested []agentevent.NestedEvent
	for ev := range rn.Events() {
		if p, ok := ev.Payload.(agentevent.NestedEvent); ok {
			if ev.RunID != rn.ID() {
				t.Fatalf("outer RunID changed")
			}
			nested = append(nested, p)
		}
	}
	if len(nested) != len(childPayloads) {
		t.Fatalf("nested=%#v", nested)
	}
	for i, ev := range nested {
		if ev.SessionID != "task-session" || ev.Source.InvocationID != "task-session/child-run" || ev.Child.Cursor != agentevent.Cursor(i+1) || reflect.TypeOf(ev.Child.Payload) != reflect.TypeOf(childPayloads[i]) {
			t.Fatalf("nested[%d]=%#v", i, ev)
		}
	}

	// ToolPresentation is display-only and excluded from descriptor identity JSON.
	desc := def.Descriptor
	desc.Presentation = agenttool.ToolPresentation{Call: agenttool.ToolPresentationSearch}
	if strings.Contains(testkit.MustJSON(desc), "presentation") {
		t.Fatal("presentation leaked into descriptor JSON")
	}
	if norm, err := desc.Presentation.Normalize(); err != nil || norm.Call != agenttool.ToolPresentationSearch || norm.Result != agenttool.ToolPresentationSearch {
		t.Fatalf("normalized presentation = %#v err=%v", norm, err)
	}
}

func TestSteerPreemptionDoesNotLeakAcrossCycleBoundary(t *testing.T) {
	ctx := t.Context()

	// Deterministic stale preemption: a ControlPreempt left in run.controls for cycle 1
	// must be ignored when cycle 2 starts executing the steered input.
	o := newTestAgent(t, agentengine.Definition{
		Name:  "steer-boundary",
		Model: textModel("second answer"),
	})
	s := openSession(t, o, agentsession.Named("steer-stale-preempt"))
	var seenCycles []int
	s.runHook = func(runCtx context.Context, req agentengine.Request, sink agentengine.EventSink) (agentengine.Result, error) {
		seenCycles = append(seenCycles, req.Snapshot.Cycle)
		if req.Snapshot.Cycle == 1 {
			if _, err := s.active.Steer(runCtx, agentschema.Input{Text: "second", IdempotencyKey: "steer-stale"}); err != nil {
				return agentengine.Result{}, err
			}
			// Simulate Cycle 1 completing before its control goroutine drained the channel,
			// plus an extra stale ControlPreempt targeted at Cycle 1.
			s.active.controls <- agentengine.Control{Kind: agentengine.ControlPreempt, TargetCycle: 1}
			return agentengine.Result{Status: agentengine.Completed}, nil
		}
		return s.engine.Run(runCtx, req, sink)
	}
	run, err := s.Run(ctx, agentschema.Input{Text: "first", IdempotencyKey: "start-stale"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := run.Wait(ctx)
	if err != nil || res.Status != agentschema.ResultCompleted {
		t.Fatalf("stale cycle-1 preempt leaked into cycle 2: res=%+v err=%v", res, err)
	}
	snap, err := s.Snapshot(ctx)
	if err != nil || len(snap.RecentRuns) != 1 || snap.RecentRuns[0].Output != "second answer" || !reflect.DeepEqual(seenCycles, []int{1, 2}) {
		t.Fatalf("unexpected steer boundary outcome: cycles=%v recent=%+v err=%v", seenCycles, snap.RecentRuns, err)
	}

	// Rapid steer vs cycle-1 completion race must always settle cycle 2 cleanly.
	for i := range 20 {
		gm := newGatedModel()
		om := newTestAgent(t, agentengine.Definition{Name: "steer-race", Model: gm})
		sm := openSession(t, om, agentsession.Named(fmt.Sprintf("steer-race-%d", i)))
		r, err := sm.Run(ctx, agentschema.Input{Text: "first", IdempotencyKey: fmt.Sprintf("start-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		<-gm.started
		if _, err := r.Steer(ctx, agentschema.Input{Text: "second", IdempotencyKey: fmt.Sprintf("steer-%d", i)}); err != nil {
			t.Fatalf("iter %d steer err=%v", i, err)
		}
		close(gm.release)
		got, err := r.Wait(ctx)
		if err != nil || got.Status != agentschema.ResultCompleted {
			t.Fatalf("iter %d steer race failed: res=%+v err=%v", i, got, err)
		}
	}
}
