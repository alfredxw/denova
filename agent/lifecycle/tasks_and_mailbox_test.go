package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	agentengine "github.com/alfredxw/denova/agent/engine"
	agentasync "github.com/alfredxw/denova/agent/internal/async"
	"github.com/alfredxw/denova/agent/internal/testkit"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

type childCatalogProbe struct {
	agentsession.Store
	lists int
}

func (s *childCatalogProbe) List(ctx context.Context, sel agentsession.Selector) ([]agentsession.Key, error) {
	s.lists++
	return s.Store.List(ctx, sel)
}

func settledChildForRetirement(t *testing.T) (*Session, *Session) {
	t.Helper()
	o := newTestAgent(t, agentengine.Definition{Model: textModel("done")})
	parent := openSession(t, o, agentsession.Named("retirement-parent"))
	attrs, _ := ChildSessionAttributes(parent.Key())
	attrs["agent"] = "child"
	child := openSession(t, o, agentsession.Key{Namespace: "task.child", ID: "retirement-child", Attributes: attrs})
	run, _ := runAndWait(t, child, agentschema.Text("work"))
	id := agentschema.TaskCompletionID("child", child.Key().ID, run.ID())
	parent.mu.Lock()
	_ = parent.appendRecordLocked(t.Context(), sessionTaskCompletionDeliveryRecord, persistedTaskCompletionDelivery{IDs: []string{id}})
	parent.taskCompletions.delivered[id] = struct{}{}
	parent.mu.Unlock()
	return parent, child
}

func TestChildTasksIntentAdoptionRetirementAndExactIdentity(t *testing.T) {
	ctx := t.Context()

	// 1. Child intent survives crash before admission & idle Queue restores obligation.
	store := &childCatalogProbe{Store: agentsession.Memory()}
	def := agentengine.Definition{Model: textModel("done", "done again")}
	o, _ := New(ctx, def, WithSessionStore(store))
	rk := agentsession.Named("intent-parent")
	root := openSession(t, o, rk)
	attrs, _ := ChildSessionAttributes(rk)
	child := ChildTask{Key: agentsession.Key{Namespace: "task.researcher", ID: "accepted-intent", Attributes: attrs}}
	_ = root.RegisterChildTask(ctx, child)
	snap, _ := root.Snapshot(ctx)
	snap.ChildTasks[0].Key.Attributes[ParentSessionAttribute] = "mutated"
	if pending, _ := root.PendingChildTasks(ctx); !reflect.DeepEqual(pending, []ChildTask{child}) {
		t.Fatalf("snapshot mutated child identity: %+v", pending)
	}
	o, root = reopenSession(t, o, def, store, rk)
	store.lists = 0
	if pending, err := root.PendingChildTasks(ctx); err != nil || !reflect.DeepEqual(pending, []ChildTask{child}) || store.lists != 0 {
		t.Fatalf("reopened pending=%+v scans=%d err=%v", pending, store.lists, err)
	}
	opened := openSession(t, o, child.Key)
	for i := range 2 {
		runAndWait(t, opened, agentschema.Input{Text: "work", IdempotencyKey: fmt.Sprint("in-", i)})
	}
	if pending, _ := root.PendingChildTasks(ctx); len(pending) != 1 {
		t.Fatalf("duplicated child: %+v", pending)
	}
	_ = root.releaseChildTask(ctx, child.Key)
	_, _ = opened.Queue(ctx, agentschema.Input{Text: "next", IdempotencyKey: "idle-queue"})
	if pending, _ := root.PendingChildTasks(ctx); len(pending) != 1 || pending[0].Key.ID != child.Key.ID {
		t.Fatalf("idle queue lost obligation: %+v", pending)
	}

	// 2. SessionExists uses exact identity even with catalog-only store.
	sStore := &childCatalogProbe{Store: agentsession.Memory()}
	exact := agentsession.Key{ID: "same-id", Attributes: map[string]string{"agent": "child"}}
	for _, k := range []agentsession.Key{{Namespace: "other", ID: "same-id", Attributes: exact.Attributes}, {ID: "same-id", Attributes: map[string]string{"agent": "child", "extra": "x"}}} {
		l, _ := sStore.Open(ctx, k)
		_ = l.Close()
	}
	os1 := newTestAgent(t, agentengine.Definition{Model: textModel()}, WithSessionStore(sStore))
	if found, err := os1.SessionExists(ctx, exact); err != nil || found {
		t.Fatalf("subset matched: %v %v", found, err)
	}
	l, _ := sStore.Open(ctx, exact)
	_ = l.Close()
	if found, err := os1.SessionExists(ctx, exact); err != nil || !found {
		t.Fatalf("exact not found: %v %v", found, err)
	}

	// 3. Released child tree adopted once; new session persists empty set without adoption scan.
	lStore := &childCatalogProbe{Store: agentsession.Memory()}
	lrk := agentsession.Named("legacy-parent")
	la, _ := ChildSessionAttributes(lrk)
	lck := agentsession.Key{Namespace: "task.child", ID: "legacy-child", Attributes: la}
	lga, _ := ChildSessionAttributes(lck)
	lgk := agentsession.Key{Namespace: "task.grandchild", ID: "legacy-grandchild", Attributes: lga}
	for _, k := range []agentsession.Key{lrk, lck, lgk} {
		lg, _ := lStore.Open(ctx, k)
		r1, _ := sessionRecord(sessionInputRecord, persistedInput{Kind: inputRun, Receipt: agentevent.CommandReceipt{RunID: k.ID, CommandID: k.ID, Cursor: 1}, Hash: "h"})
		r2, _ := sessionRecord(turnStartedRecord, persistedTurn{RunID: k.ID, CommandID: k.ID, At: time.Now()})
		_, _ = lg.Append(ctx, 0, r1, r2)
		_ = lg.Close()
	}
	for reopen := range 2 {
		ol, _ := New(ctx, agentengine.Definition{Model: textModel()}, WithSessionStore(lStore))
		lStore.lists = 0
		ch, err := openSession(t, ol, lrk).PendingChildTasks(ctx)
		wantScans := 0
		if reopen == 0 {
			wantScans = 1
		}
		if err != nil || len(ch) != 1 || lStore.lists != wantScans {
			t.Fatalf("reopen=%d ch=%+v scans=%d want=%d", reopen, ch, lStore.lists, wantScans)
		}
		_ = ol.Close(ctx)
	}
	nStore := &childCatalogProbe{Store: agentsession.Memory()}
	on, ns := reopenSession(t, nil, agentengine.Definition{Model: textModel("done")}, nStore, agentsession.Named("new-no-children"))
	runAndWait(t, ns, agentschema.Text("work"))
	_, ns = reopenSession(t, on, agentengine.Definition{Model: textModel()}, nStore, agentsession.Named("new-no-children"))
	nStore.lists = 0
	if ch, err := ns.PendingChildTasks(ctx); err != nil || len(ch) != 0 || nStore.lists != 0 {
		t.Fatalf("new session scanned: %+v scans=%d err=%v", ch, nStore.lists, err)
	}

	// 4. Child results outside RecentRuns window (33 runs) remain pending until delivered.
	mStore := agentsession.Memory()
	mrk := agentsession.Named("old-result-parent")
	ma, _ := ChildSessionAttributes(mrk)
	ma["agent"] = "researcher"
	mck := agentsession.Key{Namespace: "task.researcher", ID: "many-results", Attributes: ma}
	ml, _ := mStore.Open(ctx, mck)
	var mRecs []agentsession.Record
	var delivered []string
	for i := range 33 {
		id := fmt.Sprintf("run-%02d", i)
		r1, _ := sessionRecord(sessionInputRecord, persistedInput{Kind: inputRun, Receipt: agentevent.CommandReceipt{RunID: id, CommandID: id, Cursor: agentevent.Cursor(i + 1)}, Hash: id})
		r2, _ := sessionRecord(turnFinishedRecord, persistedTurn{RunID: id, CommandID: id, At: time.Now(), Status: agentschema.ResultCompleted, Output: id})
		mRecs = append(mRecs, r1, r2)
		if i != 0 {
			delivered = append(delivered, agentschema.TaskCompletionID("researcher", mck.ID, id))
		}
	}
	_, _ = ml.Append(ctx, 0, mRecs...)
	_ = ml.Close()
	rl, _ := mStore.Open(ctx, mrk)
	dRec, _ := sessionRecord(sessionTaskCompletionDeliveryRecord, persistedTaskCompletionDelivery{IDs: delivered})
	_, _ = rl.Append(ctx, 0, dRec)
	_ = rl.Close()
	om := newTestAgent(t, agentengine.Definition{Model: textModel()}, WithSessionStore(mStore))
	mr := openSession(t, om, mrk)
	if pend, err := mr.PendingChildTasks(ctx); err != nil || len(pend) != 1 {
		t.Fatalf("old result lost: %+v %v", pend, err)
	}
	if res, err := mr.PendingChildTaskResults(ctx, openSession(t, om, mck)); err != nil || len(res) != 1 || res[0].ID != "run-00" {
		t.Fatalf("pending results=%+v err=%v", res, err)
	}

	// 5. Retirement rechecks idle Queue and shares Native admissionMu fence.
	rp, rc := settledChildForRetirement(t)
	qIdle, _ := rc.Queue(ctx, agentschema.Input{Text: "next", IdempotencyKey: "idle-queue"})
	if ret, _ := rp.RetireChildTask(ctx, rc); ret {
		t.Fatal("retired child with queued input")
	}
	if disc, _ := rp.DiscardRejectedChildTask(ctx, rc); disc {
		t.Fatal("discarded child with queued input")
	}
	_, _ = qIdle.Cancel(ctx, agentevent.QueueControlRequest{IdempotencyKey: "cancel-q"})
	if ret, err := rp.RetireChildTask(ctx, rc); err != nil || !ret {
		t.Fatalf("failed to retire idle child: %v %v", ret, err)
	}

	rp2, rc2 := settledChildForRetirement(t)
	rc2.agent.admissionMu.Lock()
	var unlockOnce sync.Once
	t.Cleanup(func() { unlockOnce.Do(rc2.agent.admissionMu.Unlock) })
	done := make(chan error, 1)
	agentasync.SafeGo(func() {
		ret, err := rp2.RetireChildTask(ctx, rc2)
		if err == nil && !ret {
			err = errors.New("not retired")
		}
		done <- err
	}, func(err error) { done <- err })
	select {
	case err := <-done:
		t.Fatalf("retirement bypassed admission fence: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	unlockOnce.Do(rc2.agent.admissionMu.Unlock)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := rc2.Queue(ctx, agentschema.Text("late")); !errors.Is(err, agentschema.ErrSessionClosed) {
		t.Fatalf("retired child accepted queue: %v", err)
	}
}

type taskCompletionFailingStore struct {
	agentsession.Store
	mu     sync.Mutex
	failed bool
}
type taskCompletionFailingLog struct {
	agentsession.Log
	store *taskCompletionFailingStore
}

func (s *taskCompletionFailingStore) Open(ctx context.Context, k agentsession.Key) (agentsession.Log, error) {
	l, err := s.Store.Open(ctx, k)
	return &taskCompletionFailingLog{Log: l, store: s}, err
}
func (l *taskCompletionFailingLog) Append(ctx context.Context, exp agentsession.Revision, recs ...agentsession.Record) (agentsession.Revision, error) {
	for _, r := range recs {
		if r.Kind == sessionTaskCompletionDeliveryRecord {
			l.store.mu.Lock()
			if !l.store.failed {
				l.store.failed = true
				l.store.mu.Unlock()
				return exp, errors.New("injected delivery failure")
			}
			l.store.mu.Unlock()
		}
	}
	return l.Log.Append(ctx, exp, recs...)
}

func countTaskCompletions(msgs []*agentschema.Message) int {
	n := 0
	for _, m := range msgs {
		if m != nil && m.TaskCompletion != nil {
			n++
		}
	}
	return n
}

func TestTaskCompletionMailboxDeliveryTrackingWatchAndFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// 1. Injects completion after tool boundary without waiting.
	obs := newObservingSessionStore()
	m1 := testkit.NewScriptedModel(
		testkit.ToolCallStep(testkit.MakeToolCall("inspect", "inspect", `{}`)),
		testkit.TextStep("parent final"),
	)
	var parent *Session
	tools := mustStaticTools(t, testkit.ReadOnlyTool("inspect", func(context.Context, string) (string, error) {
		_, err := parent.EnqueueTaskCompletion(ctx, testTaskCompletion("comp-after-tool", "child answer"))
		return "inspection complete", err
	}))
	parent = openSession(t, newTestAgent(t, agentengine.Definition{Name: "p", Model: m1, Tools: tools}, WithSessionStore(obs)), agentsession.Named("mb-tool"))
	runAndWait(t, parent, agentschema.Text("use tool"))
	in2 := m1.Calls()[1].Messages
	toolIdx, compIdx := -1, -1
	for i, m := range in2 {
		if m.Role == agentschema.ToolRole {
			toolIdx = i
		}
		if m.TaskCompletion != nil && m.TaskCompletion.CompletionID == "comp-after-tool" {
			compIdx = i
		}
	}
	if toolIdx < 0 || compIdx <= toolIdx || obs.count(sessionTaskCompletionDeliveryRecord) != 1 {
		t.Fatalf("ordering/delivery mismatch: tool=%d comp=%d records=%d", toolIdx, compIdx, obs.count(sessionTaskCompletionDeliveryRecord))
	}

	// 2. Tracked completions allow parent work while blocking provisional final until all tracked arrive.
	started, release := make(chan struct{}), make(chan struct{})
	m2 := testkit.NewScriptedModel(
		testkit.ModelStep{StreamFn: func(ctx context.Context, _ []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
			close(started)
			<-release
			return agentstream.StreamReaderFromArray([]*agentschema.Message{agentschema.AssistantMessage("done", nil)}), nil
		}},
		testkit.TextStep("done"),
	)
	s2 := openSession(t, newTestAgent(t, agentengine.Definition{Name: "p", Model: m2}), agentsession.Named("final-boundary"))
	_, _ = s2.TrackTaskCompletion(ctx, "c1")
	_, _ = s2.TrackTaskCompletion(ctx, "c2")
	r2, _ := s2.Run(ctx, agentschema.Text("first turn"))
	<-started
	close(release)
	_, _ = s2.EnqueueTaskCompletion(ctx, testTaskCompletion("c1", "first ans"))
	time.Sleep(20 * time.Millisecond)
	if snap, _ := s2.Snapshot(ctx); snap.ActiveRunID != r2.ID() || snap.ActiveOutput.Content != "" {
		t.Fatalf("provisional final escaped: %+v", snap)
	}
	_, _ = s2.EnqueueTaskCompletion(ctx, testTaskCompletion("c2", "second ans"))
	if res, err := r2.Wait(ctx); err != nil || res.Status != agentschema.ResultCompleted || len(m2.Calls()) != 2 || countTaskCompletions(m2.Calls()[1].Messages) != 2 {
		t.Fatalf("tracked completion final=%+v err=%v calls=%d", res, err, len(m2.Calls()))
	}

	// 3. Delivery receipt survives session reopen and deduplicates redelivery.
	dStore := agentsession.Memory()
	m3 := textModel("first", "second")
	o3, s3 := reopenSession(t, nil, agentengine.Definition{Name: "p", Model: m3}, dStore, agentsession.Named("durable-mb"))
	_, _ = s3.EnqueueTaskCompletion(ctx, testTaskCompletion("durable-c", "ans"))
	runAndWait(t, s3, agentschema.Text("turn 1"))
	_, s3 = reopenSession(t, o3, agentengine.Definition{Name: "p", Model: m3}, dStore, agentsession.Named("durable-mb"))
	if acc, err := s3.EnqueueTaskCompletion(ctx, testTaskCompletion("durable-c", "dup")); err != nil || acc {
		t.Fatalf("duplicate accepted=%v err=%v", acc, err)
	}
	runAndWait(t, s3, agentschema.Text("turn 2"))
	if countTaskCompletions(m3.Calls()[1].Messages) != 1 {
		t.Fatal("reopened transcript duplicated completion")
	}

	// 4. Watch covers before and after subscription.
	sw := openSession(t, newTestAgent(t, agentengine.Definition{Name: "p", Model: textModel()}), agentsession.Named("watch"))
	_, _ = sw.EnqueueTaskCompletion(ctx, testTaskCompletion("pre", "a"))
	if w, err := sw.WatchTaskCompletions(ctx, []string{"pre"}); err != nil || len(w.PendingIDs) != 1 {
		t.Fatalf("before watch=%+v err=%v", w, err)
	}
	wAfter, _ := sw.WatchTaskCompletions(ctx, []string{"post"})
	_, _ = sw.EnqueueTaskCompletion(ctx, testTaskCompletion("post", "b"))
	select {
	case <-wAfter.Activity:
	default:
		t.Fatal("activity did not wake watch")
	}
	if w2, _ := sw.WatchTaskCompletions(ctx, []string{"post"}); len(w2.PendingIDs) != 1 {
		t.Fatalf("after watch=%+v", w2)
	}

	// 5. Checkpoint failure keeps completion pending, skips provider, and closes writer.
	fModel := textModel("must not run")
	sf := openSession(t, newTestAgent(t, agentengine.Definition{Name: "p", Model: fModel}, WithSessionStore(&taskCompletionFailingStore{Store: agentsession.Memory()})), agentsession.Named("fail-mb"))
	_, _ = sf.EnqueueTaskCompletion(ctx, testTaskCompletion("retry-c", "ans"))
	rf, _ := sf.Run(ctx, agentschema.Text("turn"))
	if _, err := rf.Wait(ctx); err == nil || len(fModel.Calls()) != 0 {
		t.Fatalf("expected failure before provider, err=%v calls=%d", err, len(fModel.Calls()))
	}
	sf.mu.RLock()
	_, pend := sf.taskCompletions.pending["retry-c"]
	_, deliv := sf.taskCompletions.delivered["retry-c"]
	closed := sf.closed
	sf.mu.RUnlock()
	if !pend || deliv || !closed {
		t.Fatalf("failed checkpoint state: pend=%v deliv=%v closed=%v", pend, deliv, closed)
	}
}
