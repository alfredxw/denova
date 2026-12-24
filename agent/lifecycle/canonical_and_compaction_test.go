package lifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentengine "github.com/alfredxw/denova/agent/engine"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	"github.com/alfredxw/denova/agent/internal/testkit"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

type testHistorySource struct {
	log      agentsession.Log
	messages []*agentschema.Message
	head     agentcanonical.CanonicalHistoryHead
	reads    int
}

func (s *testHistorySource) CanonicalHistoryHead(context.Context) (agentcanonical.CanonicalHistoryHead, error) {
	return s.head, nil
}
func (s *testHistorySource) CanonicalMessages(context.Context) ([]*agentschema.Message, error) {
	s.reads++
	return agentschema.CloneMessages(s.messages), nil
}
func (s *testHistorySource) VisitCanonicalMessages(_ context.Context, visit func(*agentschema.Message) error) error {
	s.reads++
	for _, m := range s.messages {
		if err := visit(m.Clone()); err != nil {
			return err
		}
	}
	return nil
}
func (s *testHistorySource) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.window.canonical", Version: 1}
}
func (s *testHistorySource) commit(ctx context.Context, msgs []*agentschema.Message, cp agentcanonical.CanonicalCheckpoint) (agentcanonical.CommitReceipt, error) {
	rev, _ := strconv.Atoi(s.head.Revision)
	receipt := agentcanonical.CommitReceipt{Revision: fmt.Sprint(rev + 1)}
	if cp != nil {
		val, err := cp(receipt)
		if err != nil {
			return agentcanonical.CommitReceipt{}, err
		}
		if _, err := s.log.Append(ctx, val.ExpectedRevision, val.Records...); err != nil {
			return agentcanonical.CommitReceipt{}, err
		}
	}
	s.messages = append(s.messages, agentschema.CloneMessages(msgs)...)
	s.head.Revision = receipt.Revision
	return receipt, nil
}
func (s *testHistorySource) MaterializeInput(ctx context.Context, r agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
	return s.commit(ctx, []*agentschema.Message{agentschema.UserMessageWithAttachments(r.Input.Text, r.Input.Attachments)}, r.Checkpoint)
}
func (s *testHistorySource) CommitContext(ctx context.Context, r agentcanonical.ContextCommitRequest) (agentcanonical.CommitReceipt, error) {
	msgs := make([]*agentschema.Message, len(r.Messages))
	for i := range r.Messages {
		msgs[i] = r.Messages[i].Clone()
	}
	return s.commit(ctx, msgs, r.Checkpoint)
}
func (s *testHistorySource) CommitOutput(ctx context.Context, r agentcanonical.OutputCommitRequest) (agentcanonical.OutputCommitReceipt, error) {
	rec, err := s.commit(ctx, []*agentschema.Message{r.Message.Clone()}, r.Checkpoint)
	return agentcanonical.OutputCommitReceipt{Revision: rec.Revision}, err
}

type windowCompactionManager struct {
	limit   int
	summary string
	always  bool
}

func (m windowCompactionManager) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.window.compaction", Version: 1}
}
func (m windowCompactionManager) SummaryLimitBytes() int { return m.limit }
func (m windowCompactionManager) Plan(_ context.Context, req agentcompaction.CompactionPlanRequest) (agenthistory.CompactionPlan, error) {
	if (!m.always && !req.Force) || len(req.Groups) == 0 {
		return agenthistory.CompactionPlan{Action: agenthistory.CompactionNone}, nil
	}
	count := len(req.Groups)
	if m.always {
		count = 1
	}
	return agenthistory.CompactionPlan{Action: agenthistory.CompactionCreate, GroupCount: count, Validation: agenthistory.CompactionValidationPolicy{HardLimitBytes: 8 << 20}}, nil
}
func (m windowCompactionManager) Compact(context.Context, agentcompaction.CompactionCompactRequest) (agentcompaction.CompactionCheckpoint, error) {
	return agentcompaction.CompactionCheckpoint{Summary: m.summary}, nil
}

type contextCheckpointLog struct {
	agentsession.Log
	reject, loseReceipt bool
	commits             int
}

func (l *contextCheckpointLog) Append(ctx context.Context, rev agentsession.Revision, recs ...agentsession.Record) (agentsession.Revision, error) {
	if l.reject {
		return rev, context.Canceled
	}
	l.commits++
	next, err := l.Log.Append(ctx, rev, recs...)
	if err == nil && l.loseReceipt {
		return rev, agentsession.ErrCommitUnknown
	}
	return next, err
}

func TestCanonicalCheckpointRetryReloadAndCapabilities(t *testing.T) {
	ctx := context.Background()
	// CAS retry on uncommitted product transaction.
	owner := newTestAgent(t, agentengine.Definition{Model: textModel()}, WithSessionStore(canonicalMessageTestStore{agentsession.Memory()}))
	sess := openSession(t, owner, agentsession.Named("canonical-retry"))
	in := agentschema.Input{Text: "queued follow-up", IdempotencyKey: "follow-up"}
	_, _ = sess.Queue(ctx, in)
	enc, runIn, _ := agentengine.EncodeInput(in)
	runIn.Envelope = enc
	run := &Run{id: "run-retry", session: sess}
	before := sess.revision
	testkit.MustOK(t, (runJournalPort{run: run}).CommitCanonical(ctx, agentengine.CanonicalUpdate{
		Stage: agentcanonical.CommitInput, Hash: "input-hash",
		Snapshot: agentengine.TurnSnapshot{CommandID: "follow-up", OperationID: "run-retry", Cycle: 2, Input: runIn, Delivery: agentschema.TurnDeliveryFollowUp},
	}, func(prepare agentcanonical.CanonicalCheckpoint) error {
		first, err := prepare(agentcanonical.CommitReceipt{Revision: "1"})
		if err != nil {
			return err
		}
		second, err := prepare(agentcanonical.CommitReceipt{Revision: "2"})
		if err != nil || first.ExpectedRevision != before || second.ExpectedRevision != before || len(second.Records) != 3 {
			t.Fatalf("retry mismatch: %+v err=%v", second, err)
		}
		var fc persistedCycle
		_ = json.Unmarshal(first.Records[1].Data, &fc)
		if fc.InputCommit.Revision != "1" {
			t.Fatal("retry mutated abandoned checkpoint")
		}
		_, err = sess.log.Append(ctx, second.ExpectedRevision, second.Records...)
		return err
	}))
	st, _ := decodeJournalTranscript(sess.engineState)
	if len(st.Messages) != 1 || st.Messages[0].Content != in.Text || sess.revision != before+3 || run.snapshot.InputCommit.Revision != "2" {
		t.Fatalf("retry state mismatch: %+v rev=%d", st, sess.revision)
	}

	// Host-canonical session persists only checkpoints + capability deltas, restores Context State order, and deduplicates task completions.
	base := agentsession.Memory()
	cStore := canonicalMessageTestStore{base}
	o2, _ := New(ctx, agentengine.Definition{Name: "canonical", Model: textModel()}, WithSessionStore(cStore))
	k2 := agentsession.Named("canonical-host")
	s2 := openSession(t, o2, k2)
	frag := agentschema.ContextFragment{Source: "test.workspace", Purpose: "workspace", Resource: "workspace", Revision: "revision-1", StateID: "workspace", Stability: agentschema.ContextSessionState, Placement: agentschema.ContextStateMessage, Rendering: agentschema.ContextRenderVerbatim, Content: "current workspace", HardLimit: 64 << 10}
	stateMsg := agenthistory.NewContextStateMessage(frag, strings.Repeat("a", 64), "initialize", "")
	tc := agentschema.AssistantMessage("", []agentschema.ToolCall{testkit.MakeToolCall("call-1", "inspect", `{}`)})
	tr := agentschema.ToolMessage(agentschema.TextToolResult("complete"), "call-1", agentschema.WithToolName("inspect"))
	comp := testTaskCompletion("completion-1", "child answer").Message
	testkit.MustOK(t, s2.LoadCanonicalMessages(ctx, []*agentschema.Message{agentschema.UserMessage("request"), stateMsg, tc, tr, comp}))
	s2.mu.Lock()
	parsed, _ := decodeJournalTranscript(s2.engineState)
	if len(parsed.Messages) != 5 || parsed.Messages[0].Content != stateMsg.Content || parsed.Messages[1].Content != "request" {
		t.Fatalf("context state order not restored: %#v", parsed.Messages)
	}
	_ = s2.persistTranscriptLocked(ctx)
	s2.capabilities["test.cap"] = json.RawMessage(`{"revision":1}`)
	_ = s2.persistCapabilitiesLocked(ctx)
	delete(s2.capabilities, "test.cap")
	_ = s2.persistCapabilitiesLocked(ctx)
	s2.mu.Unlock()
	if accepted, err := s2.EnqueueTaskCompletion(ctx, testTaskCompletion("completion-1", "dup")); err != nil || accepted {
		t.Fatalf("duplicate completion accepted=%v err=%v", accepted, err)
	}
	_ = o2.Close(ctx)
	log, _ := base.Open(ctx, k2)
	counts := map[string]int{}
	_, _ = log.Replay(ctx, func(r agentsession.Record) error { counts[r.Kind]++; return nil })
	_ = log.Close()
	if counts[sessionTranscriptRecord] != 0 || counts[sessionMessageCheckpointRecord] != 1 || counts[sessionCapabilitySetRecord] != 1 || counts[sessionCapabilityDeleteRecord] != 1 || counts[sessionTaskCompletionDeliveryRecord] != 0 {
		t.Fatalf("canonical records = %#v", counts)
	}

	// Reload/initial load/append preserve capabilities; rewrite invalidates only history-dependent capabilities; invalid import preserves loaded state.
	cStore2 := canonicalMessageTestStore{agentsession.Memory()}
	k3 := agentsession.Named("cap-lifecycle")
	o3, s3 := reopenSession(t, nil, agentengine.Definition{Model: textModel()}, cStore2, k3)
	s3.capabilities[agenthistory.CompactionCapability] = json.RawMessage(`{"id":"c1","revision":1}`)
	s3.capabilities[agentexecution.TodoCapability] = json.RawMessage(`{"revision":1,"items":[]}`)
	_ = s3.persistCapabilitiesLocked(ctx)
	m1 := agentschema.UserMessage("original")
	testkit.MustOK(t, s3.LoadCanonicalMessages(ctx, []*agentschema.Message{m1}))
	if _, ok := s3.capabilities[agenthistory.CompactionCapability]; !ok {
		t.Fatal("initial load dropped same-journal compaction")
	}
	_ = s3.persistTranscriptLocked(ctx)
	_, s3 = reopenSession(t, o3, agentengine.Definition{Model: textModel()}, cStore2, k3)
	testkit.MustOK(t, s3.LoadCanonicalMessages(ctx, []*agentschema.Message{m1, agentschema.AssistantMessage("appended", nil)}))
	if _, ok := s3.capabilities[agenthistory.CompactionCapability]; !ok {
		t.Fatal("append dropped compaction")
	}
	// Invalid imports preserve loaded state.
	beforeState := bytes.Clone(s3.engineState)
	orphanCall := agentschema.AssistantMessage("", []agentschema.ToolCall{testkit.MakeToolCall("c", "read", `{}`)})
	for _, bad := range [][]*agentschema.Message{{orphanCall, agentschema.UserMessage("x")}, {orphanCall}, {agentschema.ToolMessage(agentschema.TextToolResult("r"), "orphan")}, {nil}} {
		if err := s3.LoadCanonicalMessages(ctx, bad); !errors.Is(err, agentcanonical.ErrInvalidCanonicalMessages) || !bytes.Equal(beforeState, s3.engineState) {
			t.Fatalf("invalid import err=%v", err)
		}
	}
	// Atomic invalidation + checkpoint on rewrite (rejected commit rolls back cleanly).
	cpLog := &contextCheckpointLog{Log: s3.log, reject: true}
	s3.log = cpLog
	if err := s3.LoadCanonicalMessages(ctx, []*agentschema.Message{agentschema.UserMessage("rewritten")}); !errors.Is(err, context.Canceled) {
		t.Fatalf("rejected rewrite err=%v", err)
	}
	if _, ok := s3.capabilities[agenthistory.CompactionCapability]; !ok {
		t.Fatal("rejected rewrite cleared capability")
	}
	cpLog.reject = false
	testkit.MustOK(t, s3.LoadCanonicalMessages(ctx, []*agentschema.Message{agentschema.UserMessage("rewritten")}))
	if cpLog.commits != 1 {
		t.Fatalf("rewrite used %d commits", cpLog.commits)
	}
	if _, compOK := s3.capabilities[agenthistory.CompactionCapability]; compOK {
		t.Fatal("rewrite retained compaction")
	}
	if _, todoOK := s3.capabilities[agentexecution.TodoCapability]; !todoOK {
		t.Fatal("rewrite dropped message-independent Todo")
	}
}

func TestCanonicalArchiveWindowColdLoadAndCompactionValidation(t *testing.T) {
	ctx := t.Context()
	// Archived window retires compacted bodies, survives warm/cold reloads, restores on RemoveCompaction.
	store := canonicalMessageTestStore{agentsession.Memory()}
	src := &testHistorySource{head: agentcanonical.CanonicalHistoryHead{Identity: "lane", Revision: "1"}}
	for range 100 {
		src.messages = append(src.messages, agentschema.UserMessage("prev"), agentschema.AssistantMessage(strings.Repeat("archived evidence ", 256), nil))
	}
	src.messages = append(src.messages, agentschema.UserMessage("keep req"), agentschema.AssistantMessage("keep resp", nil))
	compMgr := windowCompactionManager{limit: 1024, summary: "Previous evidence summarized."}
	openWin := func(prev *Agent) (*Agent, *Session) {
		o, s := reopenSession(t, prev, agentengine.Definition{Model: textModel("a1", "a2"), Canonical: src, Compaction: compMgr}, store, agentsession.Named("compacted-window"))
		src.log = s.log
		return o, s
	}
	o, s := openWin(nil)
	compact := agenthistory.CompactionRecord{Version: 2, ID: "summary", Revision: 1, Summary: "Previous evidence summarized.", ReplacementTo: 200}
	s.capabilities[agenthistory.CompactionCapability], _ = json.Marshal(compact)
	_ = s.persistCapabilitiesLocked(ctx)
	testkit.MustOK(t, s.LoadCanonicalHistory(ctx, src))
	checkWin := func() {
		if len(s.engineState) > 16<<10 {
			t.Fatalf("active state kept archived bodies: %d bytes", len(s.engineState))
		}
		st, _ := decodeJournalTranscript(s.engineState)
		got, _ := st.Archive.EffectiveCompactionMessages(st.Messages, compact, true, 1024)
		want, _ := agenthistory.EffectiveCompactionMessages(agentcanonical.CanonicalContextStateOrder(src.messages), compact, true, 1024)
		if !reflect.DeepEqual(got, want) {
			t.Fatal("active window altered projection")
		}
	}
	checkWin()
	for range 2 {
		_ = s.LoadCanonicalHistory(ctx, src)
		runAndWait(t, s, agentschema.Text("Continue"))
		checkWin()
	}
	if src.reads != 1 {
		t.Fatalf("warm reads=%d want 1", src.reads)
	}
	_, s = openWin(o)
	_ = s.LoadCanonicalHistory(ctx, src)
	checkWin()
	if src.reads != 2 {
		t.Fatalf("cold reads=%d want 2", src.reads)
	}
	if removed, err := s.RemoveCompaction(ctx, agentcompaction.CompactionRemoveRequest{}); err != nil || !removed || src.reads != 3 {
		t.Fatalf("remove=%v reads=%d err=%v", removed, src.reads, err)
	}
	if st, _ := decodeJournalTranscript(s.engineState); st.Archive != nil || !reflect.DeepEqual(st.Messages, agentcanonical.CanonicalContextStateOrder(src.messages)) {
		t.Fatal("removal did not restore exact original messages")
	}

	// Edited archived lane invalidates compaction; clear resets; lowered summary limit rebuilds; unverifiable cold load rebuilds; incomplete batch survives cold load.
	src2 := &testHistorySource{head: agentcanonical.CanonicalHistoryHead{Identity: "lane", Revision: "1"}}
	for range 4 {
		src2.messages = append(src2.messages, agentschema.UserMessage("old"), agentschema.AssistantMessage(strings.Repeat("evidence ", 2000), nil))
	}
	s2 := openSession(t, newTestAgent(t, agentengine.Definition{Model: textModel(), Compaction: compMgr}, WithSessionStore(canonicalMessageTestStore{agentsession.Memory()})), agentsession.Named("edit-win"))
	s2.capabilities[agenthistory.CompactionCapability], _ = json.Marshal(agenthistory.CompactionRecord{Version: 2, ID: "s", Revision: 1, Summary: strings.Repeat("old summary ", 200), ReplacementTo: 4})
	_ = s2.LoadCanonicalHistory(ctx, src2)
	if res, err := s2.Compact(ctx, agentcompaction.CompactionRequest{Force: true}); err != nil || !res.Changed || src2.reads != 2 {
		t.Fatalf("lowered limit rebuild: %+v reads=%d err=%v", res, src2.reads, err)
	}
	src2.messages = append(src2.messages, agentschema.UserMessage("ext"), agentschema.AssistantMessage("ext ans", nil))
	src2.head.Revision = "2"
	_ = s2.LoadCanonicalHistory(ctx, src2)
	if _, ok := s2.capabilities[agenthistory.CompactionCapability]; !ok {
		t.Fatal("append invalidated summary")
	}
	src2.messages[0] = agentschema.UserMessage("edited")
	src2.head = agentcanonical.CanonicalHistoryHead{Identity: "lane/edited", Revision: "3"}
	_ = s2.LoadCanonicalHistory(ctx, src2)
	if _, ok := s2.capabilities[agenthistory.CompactionCapability]; ok {
		t.Fatal("edit retained stale summary")
	}
	src2.messages = nil
	src2.head = agentcanonical.CanonicalHistoryHead{Identity: "lane/clear", Revision: "4"}
	_ = s2.LoadCanonicalHistory(ctx, src2)
	if st, _ := decodeJournalTranscript(s2.engineState); len(st.Messages) != 0 {
		t.Fatalf("clear resurrected archive")
	}

	// Unverifiable cold checkpoint rebuilds & pending batch survives cold load.
	pStore := canonicalMessageTestStore{agentsession.Memory()}
	pSrc := &testHistorySource{head: agentcanonical.CanonicalHistoryHead{Identity: "lane", Revision: "1"}, messages: []*agentschema.Message{
		agentschema.UserMessage("old"), agentschema.AssistantMessage("old answer", nil), agentschema.UserMessage("current"),
	}}
	op, _ := New(ctx, agentengine.Definition{Model: textModel()}, WithSessionStore(pStore))
	sp := openSession(t, op, agentsession.Named("pending-win"))
	sp.capabilities[agenthistory.CompactionCapability], _ = json.Marshal(agenthistory.CompactionRecord{Version: 2, ID: "s", Revision: 1, Summary: "summary", ReplacementTo: 2})
	_ = sp.persistCapabilitiesLocked(ctx)
	_ = sp.LoadCanonicalHistory(ctx, pSrc)
	stP, _ := decodeJournalTranscript(sp.engineState)
	stP.ActiveModelUser, stP.ActiveUserIndex = agentschema.UserMessage("rendered"), 2
	stP.Messages = append(stP.Messages, agentschema.AssistantMessage("inspect", []agentschema.ToolCall{testkit.MakeToolCall("a", "read", `{}`), testkit.MakeToolCall("b", "read", `{}`)}), agentschema.ToolMessage(agentschema.TextToolResult("r1"), "a"))
	sp.engineState, _ = json.Marshal(stP)
	_ = sp.persistTranscriptLocked(ctx)
	beforeP := bytes.Clone(sp.engineState)
	_, sp = reopenSession(t, op, agentengine.Definition{Model: textModel()}, pStore, agentsession.Named("pending-win"))
	_ = sp.LoadCanonicalHistory(ctx, pSrc)
	if !bytes.Equal(beforeP, sp.engineState) {
		t.Fatal("cold load lost partial tool batch")
	}
	// Unverifiable cold checkpoint (body mutated under same head) rebuilds cleanly.
	uStore := canonicalMessageTestStore{agentsession.Memory()}
	uSrc := &testHistorySource{head: agentcanonical.CanonicalHistoryHead{Identity: "lane", Revision: "1"}, messages: []*agentschema.Message{agentschema.UserMessage("orig"), agentschema.AssistantMessage("orig ans", nil)}}
	ou, _ := New(ctx, agentengine.Definition{Model: textModel()}, WithSessionStore(uStore))
	_ = openSession(t, ou, agentsession.Named("unverifiable-win")).LoadCanonicalHistory(ctx, uSrc)
	_ = ou.Close(ctx)
	uSrc.messages[1] = agentschema.AssistantMessage("mutated", nil)
	su := openSession(t, newTestAgent(t, agentengine.Definition{Model: textModel()}, WithSessionStore(uStore)), agentsession.Named("unverifiable-win"))
	if err := su.LoadCanonicalHistory(ctx, uSrc); err != nil {
		t.Fatalf("unverifiable rebuild failed: %v", err)
	}
	if st2, _ := decodeJournalTranscript(su.engineState); len(st2.Messages) != 2 || st2.Messages[1].Content != "mutated" {
		t.Fatalf("did not rebuild mutated messages: %#v", st2.Messages)
	}

	// Automatic and manual compaction reject expanding post-projection.
	expModel := textModel("first answer", "second answer", "third answer")
	oExp := newTestAgent(t, agentengine.Definition{Model: expModel, Compaction: windowCompactionManager{limit: 64 << 10, summary: strings.Repeat("expanded checkpoint ", 500), always: true}})
	sExp := openSession(t, oExp, agentsession.Named("post-val"))
	runAndWait(t, sExp, agentschema.Input{Text: "first", IdempotencyKey: "k1"})
	runAndWait(t, sExp, agentschema.Input{Text: "second", IdempotencyKey: "k2"})
	r3, _ := runAndWait(t, sExp, agentschema.Input{Text: "third", IdempotencyKey: "k3"})
	var sawFailed bool
	for ev := range r3.Events() {
		if f, ok := ev.Payload.(agentevent.CompactionFailed); ok && f.Metrics.ProjectedTokensAfter > f.Metrics.ProjectedTokensBefore {
			sawFailed = true
		}
	}
	if !sawFailed || len(expModel.Calls()) != 3 {
		t.Fatalf("auto rejection failed: sawFailed=%v calls=%d", sawFailed, len(expModel.Calls()))
	}
	if snap, _ := sExp.Snapshot(ctx); snap.Compaction != nil {
		t.Fatal("rejected automatic compaction persisted")
	}
	if res, err := sExp.Compact(ctx, agentcompaction.CompactionRequest{Force: true, IdempotencyKey: "manual"}); err == nil || res.Changed || !strings.Contains(err.Error(), "no progress") {
		t.Fatalf("manual expanding compaction=%+v err=%v", res, err)
	}
}

func TestCanonicalOutputProjectionAndContextCheckpointAtomicity(t *testing.T) {
	ctx := t.Context()
	// Output projection preserves finish reason (stop and length).
	for _, finish := range []string{"stop", "length"} {
		resp := agentschema.AssistantMessage("approved answer", nil)
		resp.ReasoningContent = "provider thinking"
		resp.ResponseMeta = &agentschema.ResponseMeta{FinishReason: finish, Usage: &agentschema.TokenUsage{TotalTokens: 37}}
		canon := []*agentschema.Message{agentschema.UserMessage("question"), agentschema.AssistantMessage("approved answer", nil)}
		var committed agentschema.Message
		adapter := agentcanonical.CanonicalAdapterFuncs{
			CapabilityIdentity: agentschema.CapabilityIdentity{Kind: "canonical.test.projected", Version: 1},
			MaterializeInputFn: func(context.Context, agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
				return agentcanonical.CommitReceipt{Revision: "in-1"}, nil
			},
			CommitOutputFn: func(_ context.Context, r agentcanonical.OutputCommitRequest) (agentcanonical.OutputCommitReceipt, error) {
				committed = r.Message
				return agentcanonical.OutputCommitReceipt{Revision: "out-1", Transcript: &agentcanonical.OutputProjection{Content: "approved answer", Thinking: "approved thinking", ContextMessages: canon}}, nil
			},
		}
		o := newTestAgent(t, agentengine.Definition{Name: "proj", Model: testkit.NewScriptedModel(testkit.ModelStep{Message: resp}), Canonical: adapter})
		s := openSession(t, o, agentsession.Named("proj-"+finish))
		run, _ := s.Run(ctx, agentschema.Text("question"))
		res, waitErr := run.Wait(ctx)
		if (finish == "length" && (res.Status != agentschema.ResultIncomplete || res.Reason != agentschema.ModelOutputTruncatedReason || waitErr == nil)) ||
			(finish == "stop" && (res.Status != agentschema.ResultCompleted || waitErr != nil)) {
			t.Fatalf("%s: res=%+v err=%v", finish, res, waitErr)
		}
		if !reflect.DeepEqual(committed.ResponseMeta, resp.ResponseMeta) || committed.ReasoningContent != resp.ReasoningContent {
			t.Fatalf("metadata lost: %+v", committed)
		}
		if st, _ := decodeJournalTranscript(s.engineState); !reflect.DeepEqual(st.Messages, canon) {
			t.Fatalf("transcript mismatch")
		}
	}

	// Context checkpoint commits compaction + prepared context atomically across native/canonical/lost-receipt modes.
	for _, scenario := range []string{"native", "canonical_metadata", "canonical_product", "native_lost_receipt", "canonical_product_lost_receipt"} {
		t.Run(scenario, func(t *testing.T) {
			mode := strings.TrimSuffix(scenario, "_lost_receipt")
			lost := mode != scenario
			var store agentsession.Store = agentsession.Memory()
			if mode != "native" {
				store = canonicalMessageTestStore{store}
			}
			o, _ := New(ctx, agentengine.Definition{Model: textModel()}, WithSessionStore(store))
			s := openSession(t, o, agentsession.Named("ctx-tx"))
			if mode == "canonical_product" {
				env, in, _ := agentengine.EncodeInput(agentschema.Text("accepted"))
				in.Envelope = env
				_ = s.appendRecordLocked(ctx, sessionInputRecord, persistedInput{Receipt: agentevent.CommandReceipt{CommandID: "command", RunID: "run"}, Kind: inputRun, Hash: "h", Input: in})
				_ = s.appendRecordLocked(ctx, turnStartedRecord, persistedTurn{RunID: "run", CommandID: "command"})
			}
			before := bytes.Clone(s.engineState)
			state, _ := json.Marshal(journalTranscript{Version: 1, PreparationStage: "materialized", PreparedContext: &journalPreparedContext{Version: 1, Fragments: []agentschema.ContextFragment{{
				Source: "project", Purpose: "accepted context", Resource: "AGENTS.md", HardLimit: 1024, Placement: agentschema.ContextLeadingMessage, Stability: agentschema.ContextStablePrefix, Content: "Accepted after compaction",
			}}}})
			upd := agentengine.TranscriptUpdated{State: state, CapabilityStates: map[string]json.RawMessage{agenthistory.CompactionCapability: json.RawMessage(`{"id":"accepted-compaction","revision":1}`)}}
			cpLog := &contextCheckpointLog{Log: s.log, reject: true}
			s.log = cpLog
			run := &Run{id: "run", session: s, eventsEnd: true, snapshot: agentengine.TurnSnapshot{OperationID: "run", CommandID: "command", Cycle: 1}}
			commit := func() error {
				if mode != "canonical_product" {
					return run.commitContextCheckpoint(upd)
				}
				return (runJournalPort{run: run}).CommitCanonical(ctx, agentengine.CanonicalUpdate{Stage: agentcanonical.CommitContext, Snapshot: run.snapshot, State: state, CapabilityStates: upd.CapabilityStates}, func(prep agentcanonical.CanonicalCheckpoint) error {
					cp, err := prep(agentcanonical.CommitReceipt{Revision: "1"})
					if err != nil {
						return err
					}
					_, err = cpLog.Append(ctx, cp.ExpectedRevision, cp.Records...)
					return err
				})
			}
			if err := commit(); !errors.Is(err, context.Canceled) || !bytes.Equal(before, s.engineState) || len(s.capabilities) != 0 {
				t.Fatalf("rejected commit mutated state: %v", err)
			}
			cpLog.reject, cpLog.loseReceipt = false, lost
			if err := commit(); lost {
				if !errors.Is(err, agentsession.ErrCommitUnknown) || s.storageErr == nil {
					t.Fatalf("lost receipt err=%v", err)
				}
				if err := commit(); !errors.Is(err, agentsession.ErrCommitUnknown) {
					t.Fatalf("retried after unknown commit: %v", err)
				}
			} else if err != nil || run.commitContextCheckpoint(upd) != nil {
				t.Fatalf("commit/idempotent err=%v", err)
			}
			if cpLog.commits != 1 {
				t.Fatalf("commits=%d want 1", cpLog.commits)
			}
			if mode == "canonical_product" && !lost {
				stale := run.snapshot
				stale.Capabilities = nil
				if err := (runJournalPort{run: run}).CommitCanonical(ctx, agentengine.CanonicalUpdate{Stage: agentcanonical.CommitContext, Snapshot: stale, State: state}, func(prep agentcanonical.CanonicalCheckpoint) error {
					cp, err := prep(agentcanonical.CommitReceipt{Revision: "2"})
					if err != nil {
						return err
					}
					_, err = cpLog.Append(ctx, cp.ExpectedRevision, cp.Records...)
					return err
				}); err != nil || !bytes.Equal(run.snapshot.Capabilities[agenthistory.CompactionCapability], upd.CapabilityStates[agenthistory.CompactionCapability]) {
					t.Fatalf("stale canonical commit lost compaction: %v", err)
				}
			}
			_, s2 := reopenSession(t, o, agentengine.Definition{Model: textModel()}, store, agentsession.Named("ctx-tx"))
			restored := s2.engineState
			if mode != "native" {
				restored = s2.messageCheckpoint.Metadata
			}
			if cp, err := decodeJournalTranscript(restored); err != nil || cp.PreparedContext == nil || cp.PreparedContext.Fragments[0].Content != "Accepted after compaction" || !bytes.Equal(s2.capabilities[agenthistory.CompactionCapability], upd.CapabilityStates[agenthistory.CompactionCapability]) {
				t.Fatalf("cold reopen mismatch: %s err=%v", restored, err)
			}
		})
	}
}
