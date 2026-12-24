package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agentcontext "github.com/alfredxw/denova/agent/context"
	agentengine "github.com/alfredxw/denova/agent/engine"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentasync "github.com/alfredxw/denova/agent/internal/async"
	"github.com/alfredxw/denova/agent/internal/testkit"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
)

func TestInputQueueFollowUpAndRecoveryIndex(t *testing.T) {
	ctx := t.Context()
	// Queue survives close without calling model, idempotency conflict, consumed cancellation.
	store := agentsession.Memory()
	model := textModel("first", "supplement")
	o, s := reopenSession(t, nil, agentengine.Definition{Name: "test", Model: model}, store, agentsession.Named("inbox"))
	in := agentschema.Input{Text: "remember this", IdempotencyKey: "msg-1"}
	rec := testkit.Must(s.Queue(ctx, in))(t).Receipt()
	o, s = reopenSession(t, o, agentengine.Definition{Name: "test", Model: model}, store, agentsession.Named("inbox"))
	if len(model.Calls()) != 0 {
		t.Fatal("open called model")
	}
	dup, err := s.Queue(ctx, in)
	if err != nil || dup.Receipt() != rec {
		t.Fatalf("dup=%v err=%v", dup, err)
	}
	in.Text = "changed"
	if _, err := s.Queue(ctx, in); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("conflict err=%v", err)
	}
	runAndWait(t, s, agentschema.Input{Text: "start", IdempotencyKey: "start-1"})
	if calls := model.Calls(); len(calls) != 2 || calls[1].Messages[len(calls[1].Messages)-1].Content != "remember this" {
		t.Fatalf("calls=%#v", calls)
	}
	if _, err := dup.Cancel(ctx, agentevent.QueueControlRequest{IdempotencyKey: "cancel-consumed"}); !errors.Is(err, ErrInputConsumed) {
		t.Fatalf("cancel consumed err=%v", err)
	}

	// FollowUp returns durable idempotent receipt.
	fm := textModel("done")
	fs := openSession(t, newTestAgent(t, agentengine.Definition{Name: "fu", Model: fm}), agentsession.Named("fu"))
	fuIn := agentschema.Input{Text: "new task", IdempotencyKey: "task-1"}
	fuRec, err := fs.FollowUp(ctx, fuIn)
	if err != nil || fuRec.RunID == "" {
		t.Fatalf("FollowUp=%+v err=%v", fuRec, err)
	}
	run, found, _ := fs.AttachRun(ctx, fuRec.RunID)
	if !found {
		t.Fatal("missing FollowUp run")
	}
	_, _ = run.Wait(ctx)
	if again, err := fs.FollowUp(ctx, fuIn); err != nil || again != fuRec || len(fm.Calls()) != 1 {
		t.Fatalf("FollowUp repeat=%+v err=%v calls=%d", again, err, len(fm.Calls()))
	}

	// Queued controls stay scoped to their Run after AbortTree.
	gm := newGatedModel()
	defer close(gm.release)
	oq := newTestAgent(t, agentengine.Definition{Name: "qc", Model: gm})
	qk := agentsession.Named("old-queue")
	sq := openSession(t, oq, qk)
	rA, _ := sq.Run(ctx, agentschema.Input{Text: "task A", IdempotencyKey: "start-a"})
	<-gm.started
	_, _ = sq.Queue(ctx, agentschema.Input{Text: "old instruction", IdempotencyKey: "queued-a"})
	_, _ = oq.SuspendTree(ctx, qk, SuspendRequest{RunID: rA.ID(), IdempotencyKey: "pause-a"})
	sq = openSession(t, oq, qk)
	qa, found, _ := sq.Queued(ctx, "queued-a")
	if !found {
		t.Fatal("queued-a lost after pause")
	}
	steerReq := agentevent.QueueControlRequest{IdempotencyKey: "steer-a"}
	steerRec := testkit.Must(qa.Interrupt(ctx, steerReq))(t)
	_, _ = oq.AbortTree(ctx, qk, agentevent.AbortRequest{IdempotencyKey: "abort-a"})
	sq = openSession(t, oq, qk)
	qa, _, _ = sq.Queued(ctx, "queued-a")
	if retried, err := qa.Interrupt(ctx, steerReq); err != nil || retried != steerRec {
		t.Fatalf("steer retry=%+v err=%v", retried, err)
	}
	if _, err := qa.Interrupt(ctx, agentevent.QueueControlRequest{IdempotencyKey: "stale-idle"}); !errors.Is(err, agentschema.ErrRunSettled) {
		t.Fatalf("stale idle err=%v", err)
	}
	_, _ = sq.Run(ctx, agentschema.Input{Text: "task B", IdempotencyKey: "start-b"})
	if _, err := qa.Interrupt(ctx, agentevent.QueueControlRequest{IdempotencyKey: "stale-running"}); !errors.Is(err, agentschema.ErrRunSettled) {
		t.Fatalf("stale running err=%v", err)
	}
	if cancelled, err := qa.Cancel(ctx, agentevent.QueueControlRequest{IdempotencyKey: "cancel-a"}); err != nil || cancelled.RunID != rA.ID() {
		t.Fatalf("cancel old=%+v err=%v", cancelled, err)
	}

	// RecoveryIndex: distinct recent runs across suspensions, strips settled bodies, cancelled input releases body.
	var idx RecoveryIndex
	apply := func(target *RecoveryIndex, kind string, val any) {
		rec := testkit.Must(sessionRecord(kind, val))(t)
		rec.Revision = target.Revision + 1
		testkit.MustOK(t, target.Apply(rec))
	}
	for i := range 31 {
		apply(&idx, turnInterruptedRecord, persistedTurn{RunID: fmt.Sprintf("c-%02d", i), CommandID: fmt.Sprintf("c-%02d", i), Status: agentschema.ResultCompleted})
	}
	for range 40 {
		apply(&idx, turnInterruptedRecord, persistedTurn{RunID: "resumable", CommandID: "resumable", Status: agentschema.ResultSuspended})
	}
	if cur := idx.Current(); len(cur.Recent) != 32 || cur.Recent[0].Receipt.RunID != "c-00" {
		t.Fatalf("suspensions evicted recent runs: %d", len(cur.Recent))
	}
	apply(&idx, turnInterruptedRecord, persistedTurn{RunID: "resumable", CommandID: "resumable", Status: agentschema.ResultCompleted})
	apply(&idx, turnInterruptedRecord, persistedTurn{RunID: "newest", CommandID: "newest", Status: agentschema.ResultCompleted})
	if cur := idx.Current(); len(cur.Recent) != 32 || cur.Recent[0].Receipt.RunID != "c-01" || cur.Recent[31].Receipt.RunID != "newest" {
		t.Fatalf("unexpected recent window: %+v", cur.Recent)
	}

	var idx2 RecoveryIndex
	pi := persistedInput{Receipt: agentevent.CommandReceipt{CommandID: "pending", Cursor: 1}, Kind: inputQueue, Hash: "h-orig"}
	_, pi.Input, _ = agentengine.EncodeInput(agentschema.Input{Text: "queued body"})
	apply(&idx2, sessionInputRecord, pi)
	apply(&idx2, sessionInputUpdateRecord, persistedInputUpdate{CommandID: "pending", RunID: "active", Status: inputPending, HostData: &agentschema.HostData{Type: "product", Version: 1, Data: json.RawMessage(`{"scope":"original"}`)}})
	apply(&idx2, sessionInputUpdateRecord, persistedInputUpdate{CommandID: "pending", RunID: "active", Status: inputConsumed})
	tool := agentengine.PersistedTool{RunID: "active", CallID: "write", Name: "write", Arguments: json.RawMessage(`{"path":"target"}`), Started: true}
	apply(&idx2, turnToolRecord, tool)
	tool.Result = &agentschema.ToolResult{Status: agentschema.ToolResultSuccess, ModelContent: "large tool body", DisplayContent: "large tool body"}
	apply(&idx2, turnToolRecord, tool)
	apply(&idx2, turnFinishedRecord, persistedTurn{RunID: "active", CommandID: "root", Status: agentschema.ResultCompleted, Output: "completed output"})
	encoded := testkit.MustJSON(idx2)
	if len(idx2.ReplayRecords()) != 0 || idx2.Inputs["pending"].Hash != "h-orig" {
		t.Fatalf("replay not retired or receipt lost")
	}
	for _, body := range []string{"queued body", "large tool body", "completed output"} {
		if strings.Contains(encoded, body) {
			t.Fatalf("historical body leaked: %s", body)
		}
	}

	// Cancelled input releases body while keeping idempotency across reopen.
	cStore := agentsession.Memory()
	oc, sc := reopenSession(t, nil, agentengine.Definition{Name: "q", Model: textModel()}, cStore, agentsession.Named("cancelled"))
	bigIn := agentschema.Input{Text: strings.Repeat("large queued body", 50), IdempotencyKey: "queue"}
	qc, _ := sc.Queue(ctx, bigIn)
	cCtrl := agentevent.QueueControlRequest{IdempotencyKey: "cancel"}
	cRec, _ := qc.Cancel(ctx, cCtrl)
	if sc.inputs["queue"].input.Text != "" || sc.inputs["queue"].Input.Text != "" {
		t.Fatal("cancelled body kept resident")
	}
	_, sc = reopenSession(t, oc, agentengine.Definition{Name: "q", Model: textModel()}, cStore, agentsession.Named("cancelled"))
	if q2, err := sc.Queue(ctx, bigIn); err != nil || q2.Receipt() != qc.Receipt() {
		t.Fatalf("queue retry err=%v", err)
	} else if r2, err := q2.Cancel(ctx, cCtrl); err != nil || r2 != cRec {
		t.Fatalf("cancel retry err=%v", err)
	}
}

func TestSuspendReopenResumeAndRetriedPause(t *testing.T) {
	for _, phase := range []string{"model", "preparation"} {
		t.Run(phase, func(t *testing.T) {
			store := newObservingSessionStore()
			first := newGatedModel()
			var src agentengine.Source = agentengine.Definition{Name: "test", Model: first}
			if phase == "preparation" {
				src = agentengine.SourceFunc(func(ctx context.Context, _ agentengine.PrepareRequest) (agentengine.Definition, error) {
					close(first.started)
					<-ctx.Done()
					return agentengine.Definition{}, ctx.Err()
				})
			}
			owner, _ := New(context.Background(), src, WithSessionStore(store))
			sess := openSession(t, owner, agentsession.Named("suspended"))
			run, _ := sess.Run(context.Background(), agentschema.Input{Text: "original task", IdempotencyKey: "start"})
			<-first.started
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			susp, err := sess.SuspendAndClose(ctx, SuspendRequest{RunID: run.ID(), IdempotencyKey: "pause"})
			if err != nil || susp.Status != agentschema.ResultSuspended {
				t.Fatalf("susp=%+v err=%v", susp, err)
			}
			if res, err := run.Wait(ctx); err != nil || res.Status != agentschema.ResultSuspended {
				t.Fatalf("wait=%+v err=%v", res, err)
			}
			if rep, err := sess.SuspendAndClose(ctx, SuspendRequest{RunID: run.ID(), IdempotencyKey: "pause"}); err != nil || rep.Receipt != susp.Receipt {
				t.Fatalf("repeated pause=%+v err=%v", rep, err)
			}
			if _, err := sess.SuspendAndClose(ctx, SuspendRequest{RunID: run.ID(), IdempotencyKey: "new"}); !errors.Is(err, agentschema.ErrSessionClosed) {
				t.Fatalf("closed accepted new pause: %v", err)
			}
			if store.count(turnFinishedRecord) != 0 || store.count(turnInterruptedRecord) != 0 {
				t.Fatal("pause settled task")
			}
			close(first.release)
			m2 := textModel("done", "added")
			owner, sess = reopenSession(t, owner, agentengine.Definition{Name: "test", Model: m2}, store, agentsession.Named("suspended"))
			if len(m2.Calls()) != 0 {
				t.Fatal("open executed run")
			}
			if _, err := sess.Run(ctx, agentschema.Text("new")); !errors.Is(err, agentschema.ErrSessionBusy) {
				t.Fatalf("new run while suspended: %v", err)
			}
			_, _ = sess.Queue(ctx, agentschema.Input{Text: "added input", IdempotencyKey: "msg"})
			if len(m2.Calls()) != 0 {
				t.Fatal("Queue resumed run")
			}
			resumed, err := sess.ResumeRun(ctx, ResumeRequest{RunID: run.ID(), IdempotencyKey: "resume"})
			if err != nil || resumed.ID() != run.ID() {
				t.Fatalf("resume=%v err=%v", resumed, err)
			}
			if res, err := resumed.Wait(ctx); err != nil || res.Status != agentschema.ResultCompleted || len(m2.Calls()) != 2 || len(m2.Calls()[0].Messages) != 1 || m2.Calls()[0].Messages[0].Content != "original task" || store.count(turnFinishedRecord) != 1 {
				t.Fatalf("resumed=%+v err=%v calls=%d", res, err, len(m2.Calls()))
			}
		})
	}

	// Retried pause does not stop an already resumed Run (both session and tree).
	for _, tree := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		gm := newGatedModel()
		owner := newTestAgent(t, agentengine.Definition{Name: "test", Model: gm}, WithSessionStore(newObservingSessionStore()))
		key := agentsession.Named(fmt.Sprintf("replayed-%t", tree))
		sess := openSession(t, owner, key)
		run, _ := sess.Run(ctx, agentschema.Text("original task"))
		<-gm.started
		pause := func() (Suspension, error) {
			req := SuspendRequest{RunID: run.ID(), IdempotencyKey: "pause-once"}
			if tree {
				return owner.SuspendTree(ctx, key, req)
			}
			return sess.SuspendAndClose(ctx, req)
		}
		stopped := testkit.Must(pause())(t)
		sess = openSession(t, owner, key)
		resReq := ResumeRequest{RunID: run.ID(), IdempotencyKey: "resume-once"}
		if tree {
			run = testkit.Must(owner.ResumeTree(ctx, key, resReq))(t)
		} else {
			run = testkit.Must(sess.ResumeRun(ctx, resReq))(t)
		}
		for gm.callCount() != 2 {
			time.Sleep(time.Millisecond)
		}
		if rep, err := pause(); err != nil || rep.Receipt != stopped.Receipt {
			t.Fatalf("pause retry=%+v err=%v", rep, err)
		}
		if cur, _ := sess.Snapshot(ctx); cur.ActiveRunID != run.ID() || cur.ActiveStatus == agentschema.ResultSuspended {
			t.Fatalf("old pause stopped active run: %+v", cur)
		}
		close(gm.release)
		if res, err := run.Wait(ctx); err != nil || res.Status != agentschema.ResultCompleted {
			t.Fatalf("resumed=%+v err=%v", res, err)
		}
	}
}

type lostToolResultStore struct{ agentsession.Store }
type lostToolResultLog struct{ agentsession.Log }

func (s lostToolResultStore) Open(ctx context.Context, k agentsession.Key) (agentsession.Log, error) {
	l, err := s.Store.Open(ctx, k)
	return lostToolResultLog{l}, err
}
func (l lostToolResultLog) Append(ctx context.Context, exp agentsession.Revision, recs ...agentsession.Record) (agentsession.Revision, error) {
	for _, r := range recs {
		if r.Kind == turnToolRecord {
			var f agentengine.PersistedTool
			if json.Unmarshal(r.Data, &f) == nil && f.Result != nil {
				return exp, agentsession.ErrCommitUnknown
			}
		}
	}
	return l.Log.Append(ctx, exp, recs...)
}

func TestToolResilienceVerificationLeaseAndAskSurvival(t *testing.T) {
	ctx := context.Background()
	// 1. Unconfirmed write requires verification before any new model call.
	store := agentsession.Memory()
	var writes atomic.Int32
	wt := testkit.WriteTool("write", func(context.Context, string) (string, error) { writes.Add(1); return "effect applied", nil })
	wt.Descriptor.Execution, wt.Descriptor.MutationScope, wt.Descriptor.PostCheck, wt.Descriptor.Recovery = agenttool.ToolExecutionSessionExclusive, agenttool.ToolMutationExternal, agenttool.ToolPostCheckExternalReceipt, agenttool.ToolRecoveryNonIdempotent
	def := agentengine.Definition{
		Name: "test", Permission: &permissionResolutionInvariantPolicy{decision: agentpermission.PermissionResolvedDecision{Allowed: true}},
		Tools: mustStaticTools(t, wt),
		Model: testkit.NewScriptedModel(testkit.ToolCallStep(testkit.MakeToolCall("p1", "write", `{"target":"remote"}`))),
	}
	o, s := reopenSession(t, nil, def, lostToolResultStore{store}, agentsession.Named("unknown-write"))
	run, _ := s.Run(ctx, agentschema.Text("apply"))
	_ = run.Respond(ctx, waitPermissionInteractionID(t, run), agentinteraction.InteractionResponse{Permission: agentinteraction.PermissionAllowOnce})
	if res, err := run.Wait(ctx); !errors.Is(err, agentsession.ErrCommitUnknown) || res.Status != agentschema.ResultSuspended {
		t.Fatalf("uncertain=%+v err=%v", res, err)
	}
	m2 := textModel("verified", "steered")
	def.Model = m2
	_, s = reopenSession(t, o, def, store, agentsession.Named("unknown-write"))
	att, _, _ := s.AttachRun(ctx, run.ID())
	qs := att.pendingInteractionRequests()
	if len(qs) != 1 || qs[0].Verification == nil || qs[0].Verification.Tool != "write" {
		t.Fatalf("missing verification: %#v", qs)
	}
	resumed, _ := s.ResumeRun(ctx, ResumeRequest{RunID: run.ID(), IdempotencyKey: "resume"})
	for ev := range resumed.Events() {
		if _, ok := ev.Payload.(agentevent.InteractionRequested); ok {
			break
		}
	}
	_, _ = resumed.Steer(ctx, agentschema.Text("continue now"))
	_ = resumed.Respond(ctx, qs[0].ID, agentinteraction.InteractionResponse{Answers: []agentinteraction.InteractionAnswer{{QuestionID: "effect", Values: []string{"unknown"}}}})
	if len(m2.Calls()) != 0 || writes.Load() != 1 || len(resumed.pendingInteractionRequests()) != 1 {
		t.Fatal("unknown effect gate bypassed")
	}
	_ = resumed.Respond(ctx, qs[0].ID, agentinteraction.InteractionResponse{Answers: []agentinteraction.InteractionAnswer{{QuestionID: "effect", Values: []string{"executed"}}}})
	if res, err := resumed.Wait(ctx); err != nil || res.Status != agentschema.ResultCompleted || writes.Load() != 1 || !strings.Contains(m2.Calls()[0].Messages[2].Content, "Original result details are unavailable") {
		t.Fatalf("verification resume failed: %+v err=%v writes=%d", res, err, writes.Load())
	}

	// 2. Suspend waits for in-flight tool and holds writer lease until done.
	store2 := agentsession.Memory()
	started, stopping, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var tRuns atomic.Int32
	slowTool := testkit.ReadOnlyTool("write", func(ctx context.Context, _ string) (string, error) {
		tRuns.Add(1)
		close(started)
		<-agenttool.ToolSteeringDone(ctx)
		close(stopping)
		<-release
		return "confirmed effect", nil
	})
	def2 := agentengine.Definition{Name: "t", Tools: mustStaticTools(t, slowTool), Model: testkit.NewScriptedModel(testkit.ToolCallStep(testkit.MakeToolCall("call", "write", `{}`)))}
	o2, s2 := reopenSession(t, nil, def2, store2, agentsession.Named("file-pause"))
	r2, _ := s2.Run(ctx, agentschema.Text("work"))
	<-started
	paused := make(chan error, 1)
	agentasync.SafeGo(func() { _, err := s2.SuspendAndClose(ctx, SuspendRequest{RunID: r2.ID(), IdempotencyKey: "pause"}); paused <- err }, func(err error) { paused <- err })
	<-stopping
	lCtx, lCancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer lCancel()
	if _, err := store2.Open(lCtx, s2.Key()); err == nil {
		t.Fatal("lease released before tool finished")
	}
	close(release)
	testkit.MustOK(t, <-paused)
	m3 := textModel("done")
	def2.Model = m3
	_, s2 = reopenSession(t, o2, def2, store2, agentsession.Named("file-pause"))
	r2Res, _ := s2.ResumeRun(ctx, ResumeRequest{RunID: r2.ID(), IdempotencyKey: "resume"})
	if _, err := r2Res.Wait(ctx); err != nil || tRuns.Load() != 1 || m3.Calls()[0].Messages[2].Content != "confirmed effect" {
		t.Fatalf("tool suspend resume failed: err=%v runs=%d", err, tRuns.Load())
	}

	// 3. Ask answer survives suspension and reopen, stays idempotent after settlement, and rejects other Runs.
	store3 := newObservingSessionStore()
	var askRuns atomic.Int32
	askTool := testkit.ReadOnlyTool("ask", func(ctx context.Context, _ string) (string, error) {
		askRuns.Add(1)
		ans, err := agentinteraction.RequestInteraction(ctx, agentinteraction.InteractionRequest{
			ID: "ask-" + agentexecution.CurrentToolExecutionID(ctx), Kind: agentinteraction.InteractionAsk,
			Questions: []agentinteraction.InteractionQuestion{{ID: "name", Prompt: "Name?", AllowFreeText: true}},
		})
		if err != nil {
			return "", err
		}
		return testkit.MustJSON(ans), nil
	})
	askTool.Descriptor.Capability, askTool.Descriptor.Execution, askTool.Descriptor.Steering = "ask", agenttool.ToolExecutionInteractiveWait, agenttool.SteeringInterruptibleWait
	def3 := agentengine.Definition{Name: "t", Tools: mustStaticTools(t, askTool), Model: testkit.NewScriptedModel(testkit.ToolCallStep(testkit.MakeToolCall("call", "ask", `{}`)))}
	askKey := agentsession.Named("ask-pause")
	o3, s3 := reopenSession(t, nil, def3, store3, askKey)
	r3, _ := s3.Run(ctx, agentschema.Text("choose"))
	qID := waitPermissionInteractionID(t, r3)
	_, _ = s3.SuspendAndClose(ctx, SuspendRequest{RunID: r3.ID(), IdempotencyKey: "pause"})
	m4 := textModel("done")
	def3.Model = m4
	o3, s3 = reopenSession(t, o3, def3, store3, askKey)
	att3, _, _ := s3.AttachRun(ctx, r3.ID())
	ans := agentinteraction.InteractionResponse{Answers: []agentinteraction.InteractionAnswer{{QuestionID: "name", Text: "Ada"}}}
	testkit.MustOK(t, att3.Respond(ctx, qID, ans))
	if err := att3.Respond(ctx, qID, ans); err != nil || len(m4.Calls()) != 0 {
		t.Fatalf("repeat answer err=%v calls=%d", err, len(m4.Calls()))
	}
	_, _ = s3.SuspendAndClose(ctx, SuspendRequest{RunID: r3.ID(), IdempotencyKey: "close-answered"})
	o3, s3 = reopenSession(t, o3, def3, store3, askKey)
	res3, _ := s3.ResumeRun(ctx, ResumeRequest{RunID: r3.ID(), IdempotencyKey: "resume"})
	if _, err := res3.Wait(ctx); err != nil || askRuns.Load() != 1 || !strings.Contains(m4.Calls()[0].Messages[2].Content, "Ada") {
		t.Fatalf("ask resume failed: err=%v runs=%d", err, askRuns.Load())
	}
	if err := res3.Respond(ctx, qID, agentinteraction.InteractionResponse{Cancelled: true}); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("rewrite err=%v", err)
	}
	if req, reso, err := s3.Respond(ctx, qID, ans); err != nil || req.ID != qID || reso.Answers[0].Text != "Ada" {
		t.Fatalf("session respond after settle: %+v %+v %v", req, reso, err)
	}
	def3.Model = textModel("another answer")
	_, s3 = reopenSession(t, o3, def3, store3, askKey)
	arch, _, _ := s3.AttachRun(ctx, r3.ID())
	if err := arch.Respond(ctx, qID, ans); err != nil {
		t.Fatalf("archived respond err=%v", err)
	}
	other, _ := runAndWait(t, s3, agentschema.Text("other"))
	if err := other.Respond(ctx, qID, ans); !errors.Is(err, agentschema.ErrInteractionStale) {
		t.Fatalf("other run respond err=%v", err)
	}
}

type interruptedTreeStore struct {
	agentsession.Store
	probe            atomic.Bool
	entered, release chan struct{}
}
type interruptedTreeLog struct {
	agentsession.Log
	store *interruptedTreeStore
	key   agentsession.Key
}

func (s *interruptedTreeStore) Open(ctx context.Context, k agentsession.Key) (agentsession.Log, error) {
	l, err := s.Store.Open(ctx, k)
	return &interruptedTreeLog{Log: l, store: s, key: k}, err
}
func (l *interruptedTreeLog) Append(ctx context.Context, rev agentsession.Revision, recs ...agentsession.Record) (agentsession.Revision, error) {
	if l.key.ID == "partial-child" {
		for _, r := range recs {
			if r.Kind == sessionControlRecord && l.store.probe.CompareAndSwap(true, false) {
				close(l.store.entered)
				<-l.store.release
				return rev, context.Canceled
			}
		}
	}
	return l.Log.Append(ctx, rev, recs...)
}

func TestTreeSuspendResumeAbortAndQueueHandoff(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Partial tree pause keeps admission closed after commit failure, retries cleanly, resumes pending work.
	pStore := &interruptedTreeStore{Store: agentsession.Memory(), entered: make(chan struct{}), release: make(chan struct{})}
	rootK, childK := agentsession.Named("partial-root"), agentsession.Named("partial-child")
	childK.Attributes, _ = ChildSessionAttributes(rootK)
	rm := newGatedModel()
	o1 := newTestAgent(t, agentengine.Definition{Name: "t", Model: rm}, WithSessionStore(pStore))
	root := openSession(t, o1, rootK)
	rRun, _ := root.Run(ctx, agentschema.Text("root"))
	<-rm.started
	child := openSession(t, o1, childK)
	_ = root.RegisterChildTask(ctx, ChildTask{Key: childK})
	pStore.probe.Store(true)
	stopped := make(chan error, 1)
	agentasync.SafeGo(func() { _, err := o1.SuspendTree(ctx, rootK, SuspendRequest{RunID: rRun.ID(), IdempotencyKey: "stop-tree"}); stopped <- err }, func(err error) { stopped <- err })
	<-pStore.entered
	close(pStore.release)
	if err := <-stopped; err == nil {
		t.Fatal("partial pause reported success")
	}
	queued, _ := child.FollowUp(ctx, agentschema.Input{Text: "while stopping", IdempotencyKey: "pending-child"})
	if _, err := child.Run(ctx, agentschema.Text("start")); !errors.Is(err, agentschema.ErrSessionBusy) {
		t.Fatalf("admission leaked: %v", err)
	}
	_ = testkit.Must(o1.SuspendTree(ctx, rootK, SuspendRequest{RunID: rRun.ID(), IdempotencyKey: "stop-tree"}))(t)
	close(rm.release)
	resRoot := testkit.Must(o1.ResumeTree(ctx, rootK, ResumeRequest{RunID: rRun.ID(), IdempotencyKey: "resume-tree"}))(t)
	_, _ = resRoot.Wait(ctx)
	child = openSession(t, o1, childK)
	attQ, _, _ := child.AttachRun(ctx, queued.RunID)
	if res, err := attQ.Wait(ctx); err != nil || res.Status != agentschema.ResultCompleted || rm.callCount() != 3 {
		t.Fatalf("partial tree resume=%+v err=%v calls=%d", res, err, rm.callCount())
	}

	// 2. Tree pause/reopen resumes only tree participants (skips independently paused child) and blocks child bypass.
	tStore := agentsession.Memory()
	rk := agentsession.Named("tree")
	attrs, _ := ChildSessionAttributes(rk)
	ck, ik := agentsession.Named("child"), agentsession.Named("independent")
	ck.Attributes, ik.Attributes = attrs, attrs
	gms := map[string]*gatedModel{"tree": newGatedModel(), "child": newGatedModel(), "independent": newGatedModel()}
	o2, _ := New(ctx, agentengine.SourceFunc(func(_ context.Context, r agentengine.PrepareRequest) (agentengine.Definition, error) {
		return agentengine.Definition{Name: "t", Model: gms[r.Session.Key.ID]}, nil
	}), WithSessionStore(tStore))
	runs := map[string]*Run{}
	for _, k := range []agentsession.Key{rk, ck, ik} {
		s := openSession(t, o2, k)
		runs[k.ID], _ = s.Run(ctx, agentschema.Input{Text: k.ID, IdempotencyKey: "start"})
		<-gms[k.ID].started
	}
	_, _ = openSession(t, o2, ik).SuspendAndClose(ctx, SuspendRequest{IdempotencyKey: "own-pause"})
	pendRec, _ := openSession(t, o2, ck).FollowUp(ctx, agentschema.Input{Text: "next", IdempotencyKey: "next"})
	_, _ = o2.SuspendTree(ctx, rk, SuspendRequest{RunID: runs["tree"].ID(), IdempotencyKey: "pause-tree"})
	_ = o2.Close(ctx)
	for _, m := range gms {
		close(m.release)
	}
	rms := map[string]*testkit.ScriptedModel{"tree": textModel("f", "s"), "child": textModel("f", "s"), "independent": textModel("f", "s")}
	o2 = newTestAgent(t, agentengine.SourceFunc(func(_ context.Context, r agentengine.PrepareRequest) (agentengine.Definition, error) {
		return agentengine.Definition{Name: "t", Model: rms[r.Session.Key.ID]}, nil
	}), WithSessionStore(tStore))
	if _, err := openSession(t, o2, ck).ResumeRun(ctx, ResumeRequest{RunID: runs["child"].ID(), IdempotencyKey: "bypass"}); !errors.Is(err, agentschema.ErrSessionBusy) {
		t.Fatalf("child bypass err=%v", err)
	}
	resR, err := o2.ResumeTree(ctx, rk, ResumeRequest{RunID: runs["tree"].ID(), IdempotencyKey: "resume-tree"})
	if err != nil || resR.ID() != runs["tree"].ID() {
		t.Fatalf("ResumeTree=%v err=%v", resR, err)
	}
	_, _ = resR.Wait(ctx)
	nextC, _, _ := openSession(t, o2, ck).AttachRun(ctx, pendRec.RunID)
	if res, err := nextC.Wait(ctx); err != nil || res.Status != agentschema.ResultCompleted || len(rms["child"].Calls()) != 2 || len(rms["independent"].Calls()) != 0 {
		t.Fatalf("tree resume mismatch: res=%+v child=%d indep=%d", res, len(rms["child"].Calls()), len(rms["independent"].Calls()))
	}

	// 3. AbortTree releases admission and settles runs that suspend while closing.
	gmA := newGatedModel()
	oA := newTestAgent(t, agentengine.Definition{Name: "t", Model: gmA})
	ak := agentsession.Named("abort-tree")
	rA, _ := openSession(t, oA, ak).Run(ctx, agentschema.Text("first"))
	<-gmA.started
	_, _ = oA.AbortTree(ctx, ak, agentevent.AbortRequest{IdempotencyKey: "abort-tree"})
	if res, _ := rA.Wait(ctx); res.Status != agentschema.ResultAborted {
		t.Fatalf("abort=%+v", res)
	}
	close(gmA.release)
	if _, res := runAndWait(t, openSession(t, oA, ak), agentschema.Text("new")); res.Status != agentschema.ResultCompleted {
		t.Fatalf("post-abort run=%+v", res)
	}

	oS := newTestAgent(t, agentengine.Definition{Name: "t", Model: textModel("done")})
	sk := agentsession.Named("abort-during-susp")
	ss := openSession(t, oS, sk)
	hookStarted := make(chan struct{})
	ss.runHook = func(ctx context.Context, req agentengine.Request, _ agentengine.EventSink) (agentengine.Result, error) {
		close(hookStarted)
		select {
		case <-req.Controls:
			return agentengine.Result{Status: agentengine.Suspended}, nil
		case <-ctx.Done():
			return agentengine.Result{}, ctx.Err()
		}
	}
	rS, _ := ss.Run(ctx, agentschema.Text("first"))
	<-hookStarted
	_, _ = oS.AbortTree(ctx, sk, agentevent.AbortRequest{IdempotencyKey: "abort-tree"})
	if res, _ := rS.Wait(ctx); res.Status != agentschema.ResultAborted {
		t.Fatalf("suspend-during-abort=%+v", res)
	}
	restored, found, _ := openSession(t, oS, sk).AttachRun(ctx, rS.ID())
	if !found {
		t.Fatal("missing restored aborted run")
	}
	if res, _ := restored.Wait(ctx); res.Status != agentschema.ResultAborted {
		t.Fatalf("restored=%+v", res)
	}

	// 4. ResumeTree reconciles fast-settled run with pending queue (completed advances, failed holds).
	for _, participant := range []string{"root", "child"} {
		for _, status := range []agentschema.ResultStatus{agentschema.ResultCompleted, agentschema.ResultFailed} {
			qStore := agentsession.Memory()
			rk2, k2 := agentsession.Named("root"), agentsession.Named(participant)
			if participant == "child" {
				k2.Attributes, _ = ChildSessionAttributes(rk2)
			}
			gmQ := newGatedModel()
			oQ, _ := New(ctx, agentengine.Definition{Name: "t", Model: gmQ}, WithSessionStore(qStore))
			sQ := openSession(t, oQ, k2)
			actQ, _ := sQ.Run(ctx, agentschema.Text("first"))
			<-gmQ.started
			pendQ, _ := sQ.FollowUp(ctx, agentschema.Input{Text: "queued", IdempotencyKey: "next"})
			_, _ = oQ.SuspendTree(ctx, rk2, SuspendRequest{IdempotencyKey: "pause-tree"})
			_ = oQ.Close(ctx)
			close(gmQ.release)
			rmQ := textModel()
			if status == agentschema.ResultCompleted {
				rmQ = textModel("first", "second")
			}
			oQ = newTestAgent(t, agentengine.Definition{Name: "t", Model: rmQ}, WithSessionStore(qStore))
			sQ = openSession(t, oQ, k2)
			resQ, _, _ := sQ.resumeRunCommand(ctx, ResumeRequest{RunID: actQ.ID(), IdempotencyKey: "resume-tree:run"}, "pause-tree")
			if res, err := resQ.Wait(ctx); res.Status != status || (err == nil) != (status == agentschema.ResultCompleted) {
				t.Fatalf("%s/%s res=%+v err=%v", participant, status, res, err)
			}
			for range 2 {
				_, _ = sQ.acceptTreeControl(ctx, "resume_tree", "pause-tree", "resume-tree", "")
			}
			if status == agentschema.ResultFailed {
				if snap, _ := sQ.Snapshot(ctx); snap.ActiveRunID != "" || len(snap.QueuedRuns) != 1 || len(rmQ.Calls()) != 1 {
					t.Fatalf("failed task advanced queue: %+v", snap)
				}
			} else {
				nx, _, _ := sQ.AttachRun(ctx, pendQ.RunID)
				if res, err := nx.Wait(ctx); err != nil || res.Status != agentschema.ResultCompleted || len(rmQ.Calls()) != 2 {
					t.Fatalf("pending handoff=%+v err=%v calls=%d", res, err, len(rmQ.Calls()))
				}
			}
		}
	}
}

type permissionResolutionInvariantPolicy struct {
	decision agentpermission.PermissionResolvedDecision
	resolve  atomic.Int32
}

func (*permissionResolutionInvariantPolicy) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "permission.resolution-invariant-test", Version: 1}
}
func (*permissionResolutionInvariantPolicy) Evaluate(context.Context, agentpermission.PermissionRequest) (agentpermission.PermissionDecision, error) {
	return agentpermission.PermissionDecision{
		Kind: agentpermission.PermissionAsk, Reason: agentinteraction.LocalizedText{Chinese: "需要确认测试权限。", English: "Confirm the test permission."},
		Details: agentpermission.PermissionDetails{CanRemember: true},
	}, nil
}
func (p *permissionResolutionInvariantPolicy) Resolve(context.Context, agentpermission.PermissionResolveRequest) (agentpermission.PermissionResolvedDecision, error) {
	p.resolve.Add(1)
	return p.decision, nil
}

type permissionContractContext struct{ unavailable bool }

func (*permissionContractContext) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.permission-contract-context", Version: 1}
}
func (c *permissionContractContext) Materialize(context.Context, agentcontext.ContextRequest) ([]agentschema.ContextFragment, error) {
	if c.unavailable {
		return nil, errors.New("referenced context is no longer readable")
	}
	return []agentschema.ContextFragment{{
		Source: "test", Purpose: "doc", Resource: "chapter.md", Revision: "1",
		Stability: agentschema.ContextTurn, Placement: agentschema.ContextFinalUserPrefix, Content: "Original chapter", HardLimit: 1024,
	}}, nil
}

type permissionArgumentRewrite struct{ agentmiddleware.BaseMiddleware }

func (*permissionArgumentRewrite) WrapToolCall(_ context.Context, next agentmiddleware.ToolCallEndpoint, _ *agentmiddleware.ToolContext) (agentmiddleware.ToolCallEndpoint, error) {
	return func(ctx context.Context, _ string, opts ...agenttool.ToolOption) (agentschema.ToolResult, error) {
		return next(ctx, `{"value":"changed"}`, opts...)
	}, nil
}

func waitPermissionInteractionID(t *testing.T, run *Run) string {
	t.Helper()
	for ev := range run.Events() {
		if req, ok := ev.Payload.(agentevent.InteractionRequested); ok {
			return req.Request.ID
		}
	}
	t.Fatal("interaction was not requested")
	return ""
}

func TestPermissionContractAndResolutionInvariants(t *testing.T) {
	ctx := t.Context()
	startPerm := func(policy agentpermission.PermissionPolicy, mws ...agentmiddleware.Middleware) (*Run, *atomic.Int32) {
		var runs atomic.Int32
		tool, _ := agenttool.InferTool("permission_invariant", "test", func(context.Context, struct {
			Value string `json:"value,omitempty"`
		}) (string, error) {
			runs.Add(1)
			return "ran", nil
		})
		def := agenttool.ToolDefinition{Tool: tool, Descriptor: agenttool.ToolDescriptor{
			Source: agenttool.ToolSourceWrite, Execution: agenttool.ToolExecutionWorkspaceExclusive, MutationScope: agenttool.ToolMutationWorkspace,
			PostCheck: agenttool.ToolPostCheckWorkspaceChange, Recovery: agenttool.ToolRecoveryIdempotent, ResultProjection: agentschema.ToolResultBoundedModelContext,
			ResultRetention: agentschema.ToolResultProtected, Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: 64 << 10,
		}}
		o := newTestAgent(t, agentengine.Definition{
			Model:       testkit.NewScriptedModel(testkit.ToolCallStep(testkit.MakeToolCall("perm-call", "permission_invariant", `{}`)), testkit.TextStep("done")),
			Tools:       mustStaticToolsIdentified(t, agentschema.CapabilityIdentity{Kind: "tools.permission-invariant", Version: 1}, def),
			Permission:  policy,
			Middlewares: mws,
		})
		return testkit.Must(openSession(t, o, agentsession.Named("perm-"+newPublicID("test"))).Run(ctx, agentschema.Text("test")))(t), &runs
	}

	// 1. Permission contract survives reopen even when referenced context becomes unavailable.
	store := agentsession.Memory()
	tool := testkit.ReadOnlyTool("inspect", func(context.Context, string) (string, error) { t.Error("tool ran on answer"); return "", nil })
	tool.Descriptor.Source = agenttool.ToolSourceShell
	ctxSrc := &permissionContractContext{}
	model := testkit.NewScriptedModel(testkit.ToolCallStep(testkit.MakeToolCall("call", "inspect", `{}`)))
	def := agentengine.Definition{Name: "test", Model: model, Tools: mustStaticTools(t, tool), Context: ctxSrc}
	o, _ := New(ctx, def, WithSessionStore(store))
	key := agentsession.Named("permission-reopen")
	s := openSession(t, o, key)
	run, _ := s.Run(ctx, agentschema.Text("inspect"))
	id := waitPermissionInteractionID(t, run)
	_, _ = s.SuspendAndClose(ctx, SuspendRequest{RunID: run.ID(), IdempotencyKey: "pause"})
	_ = o.Close(ctx)
	ctxSrc.unavailable = true
	s = openSession(t, newTestAgent(t, def, WithSessionStore(store)), key)
	for range 2 {
		if req, res, err := s.Respond(ctx, id, agentinteraction.InteractionResponse{Permission: agentinteraction.PermissionAllowOnce}); err != nil || res.Permission != agentinteraction.PermissionAllowOnce || req.Permission == nil || len(req.Permission.ToolDefinitionHash) != 64 {
			t.Fatalf("req=%#v res=%#v err=%v", req, res, err)
		}
	}
	if len(model.Calls()) != 1 {
		t.Fatal("approval recovery invoked model")
	}

	// 2. Rewritten tool arguments are rejected by permission contract.
	pol := &permissionResolutionInvariantPolicy{decision: agentpermission.PermissionResolvedDecision{Allowed: true}}
	r2, exec2 := startPerm(pol, &permissionArgumentRewrite{})
	_ = r2.Respond(ctx, waitPermissionInteractionID(t, r2), agentinteraction.InteractionResponse{Permission: agentinteraction.PermissionAllowOnce})
	_, _ = r2.Wait(ctx)
	var sawDenied bool
	for ev := range r2.Events() {
		if fin, ok := ev.Payload.(agentevent.ToolFinished); ok && strings.Contains(fin.Result, agentschema.ErrPermissionArgumentsChanged.Error()) {
			sawDenied = true
		}
	}
	if exec2.Load() != 0 || pol.resolve.Load() != 1 || !sawDenied {
		t.Fatalf("rewritten args: exec=%d resolve=%d denied=%v", exec2.Load(), pol.resolve.Load(), sawDenied)
	}

	// 3. Resolution requires exact Allowed/Remembered semantics; cancelled does not invoke Resolve.
	for _, tc := range []struct {
		choice   agentinteraction.PermissionChoice
		decision agentpermission.PermissionResolvedDecision
		want     string
	}{
		{agentinteraction.PermissionAllowOnce, agentpermission.PermissionResolvedDecision{Allowed: true, Remembered: true}, "allow-once"},
		{agentinteraction.PermissionRemember, agentpermission.PermissionResolvedDecision{Allowed: true}, "remembered rule was durable"},
		{agentinteraction.PermissionDeny, agentpermission.PermissionResolvedDecision{Allowed: true}, "deny decision"},
	} {
		p := &permissionResolutionInvariantPolicy{decision: tc.decision}
		r, runs := startPerm(p)
		if err := r.Respond(ctx, waitPermissionInteractionID(t, r), agentinteraction.InteractionResponse{Permission: tc.choice}); err == nil || !strings.Contains(err.Error(), tc.want) || p.resolve.Load() != 1 || runs.Load() != 0 {
			t.Fatalf("%s: err=%v resolve=%d runs=%d", tc.choice, err, p.resolve.Load(), runs.Load())
		}
		_, _ = r.Abort(ctx, agentevent.AbortRequest{Reason: "done"})
		_, _ = r.Wait(ctx)
	}
	pCancel := &permissionResolutionInvariantPolicy{decision: agentpermission.PermissionResolvedDecision{Allowed: true, Remembered: true}}
	rC, runsC := startPerm(pCancel)
	_ = rC.Respond(ctx, waitPermissionInteractionID(t, rC), agentinteraction.InteractionResponse{Cancelled: true})
	if res, err := rC.Wait(ctx); err != nil || res.Status != agentschema.ResultCompleted || pCancel.resolve.Load() != 0 || runsC.Load() != 0 {
		t.Fatalf("cancelled perm=%+v err=%v resolve=%d runs=%d", res, err, pCancel.resolve.Load(), runsC.Load())
	}
}
