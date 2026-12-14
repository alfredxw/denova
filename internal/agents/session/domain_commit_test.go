package session

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"denova/config"
	agentcontext "denova/internal/agents/context"
	externaljournal "denova/internal/agents/runtime/external/journal"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func domainToolPairs(start, pairs int) []*agentschema.Message {
	msgs := make([]*agentschema.Message, 0, pairs*2)
	for i := start; i < start+pairs; i++ {
		cid := fmt.Sprintf("call-%d", i)
		msgs = append(msgs,
			agentschema.AssistantMessage("checking", []agentschema.ToolCall{{ID: cid, Type: "function", Function: agentschema.FunctionCall{Name: "inspect", Arguments: `{}`}}}),
			agentschema.ToolMessage(agentschema.TextToolResult("evidence"), cid, agentschema.WithToolName("inspect")),
		)
	}
	return msgs
}

func assertLatestCommitContext(t *testing.T, sess *Session, intent DomainCommitIntent) {
	t.Helper()
	snap, idx, found, err := sess.SnapshotContextForDomainCommit(intent.Identity, intent.Message.Role, intent.Hash)
	mustOK(t, err)
	if !found || idx != len(snap.EffectiveMessages)-1 || !reflect.DeepEqual(snap.EffectiveMessages[idx], &intent.Message) {
		t.Fatalf("latest commit context mismatch: found=%t idx=%d len=%d", found, idx, len(snap.EffectiveMessages))
	}
}

func TestDomainCommitIdempotencyConflictsAndAtomicInterruption(t *testing.T) {
	dir := t.TempDir()
	store := newTestStore(t, dir)
	sess, err := store.GetOrCreate("domain-commit")
	mustOK(t, err)

	id := DomainCommitIdentity{CommandID: "cmd-1", OperationID: "op-1", Cycle: 1}
	intent, err := NewDomainCommitIntent(id, agentschema.AssistantMessage("canonical answer", nil), MessageMetadata{RunID: "run-1", AgentKind: "ide"})
	mustOK(t, err)
	first, err := sess.CommitDomainMessage(intent)
	mustOK(t, err)
	if second, err := sess.CommitDomainMessage(intent); err != nil || second != first || sess.MessageCountTotal() != 1 {
		t.Fatalf("idempotent retry mismatch: second=%+v count=%d err=%v", second, sess.MessageCountTotal(), err)
	}
	// Payload and semantic metadata conflicts must fail closed.
	diffPayload, _ := NewDomainCommitIntent(id, agentschema.AssistantMessage("different", nil), MessageMetadata{})
	if _, err := sess.CommitDomainMessage(diffPayload); !errors.Is(err, ErrDomainCommitIdentityConflict) {
		t.Fatalf("payload conflict err = %v", err)
	}
	id2 := DomainCommitIdentity{CommandID: "cmd-2", OperationID: "op-2", Cycle: 1}
	refA, _ := NewDomainCommitIntent(id2, agentschema.UserMessage("same"), MessageMetadata{UserReferences: []agentcontext.UserReference{{Kind: "file", Label: "a.md"}}})
	refB, _ := NewDomainCommitIntent(id2, agentschema.UserMessage("same"), MessageMetadata{UserReferences: []agentcontext.UserReference{{Kind: "file", Label: "b.md"}}})
	_, err = sess.CommitDomainMessage(refA)
	mustOK(t, err)
	if _, err := sess.CommitDomainMessage(refB); !errors.Is(err, ErrDomainCommitIdentityConflict) {
		t.Fatalf("metadata conflict err = %v", err)
	}

	// Atomic interruption resolution + cold reload recovery.
	mustOK(t, sess.MarkInterrupted("continue", "partial", "connection lost"))
	pending := sess.PendingInterruption()
	id3 := DomainCommitIdentity{CommandID: "cmd-3", OperationID: "op-3", Cycle: 1}
	resolveIntent, err := NewDomainCommitIntent(id3, agentschema.AssistantMessage("recovered", nil), MessageMetadata{ResolveInterruptionID: pending.ID})
	mustOK(t, err)
	_, err = sess.CommitDomainMessage(resolveIntent)
	mustOK(t, err)
	if sess.PendingInterruption() != nil {
		t.Fatal("interruption stayed pending after atomic commit")
	}

	_, reloaded := reopenTestSession(t, dir, "domain-commit")
	if third, err := reloaded.CommitDomainMessage(intent); err != nil || third != first || reloaded.PendingInterruption() != nil {
		t.Fatalf("reloaded retry or interruption mismatch: %+v err=%v", third, err)
	}
	if _, _, found, err := reloaded.SnapshotContextForDomainCommit(id3, agentschema.Assistant, resolveIntent.Hash); err != nil || !found {
		t.Fatalf("SnapshotContextForDomainCommit failed: found=%t err=%v", found, err)
	}
	if h := reloaded.History(); len(h) < 1 || h[0].ID != first.MessageID || h[0].AgentCommandID != "cmd-1" || h[0].AgentCycle != 1 {
		t.Fatalf("history identity not restored: %+v", h)
	}
}

func TestContextBatchAtomicityIdempotencyAndRebuild(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := newTestStore(t, dir)
	sess, err := store.GetOrCreate("context-batch")
	mustOK(t, err)

	id := DomainCommitIdentity{CommandID: "cmd-1", OperationID: "op-1", Cycle: 1}
	msgs := domainToolPairs(1, 1)
	msgs[0].ReasoningContent = "private reasoning"
	before := sess.ContextCursor()

	if _, err := sess.CommitContextBatch(ctx, before, id, 1, msgs, nil); !errors.Is(err, ErrDomainCommitIdentityConflict) {
		t.Fatalf("non-contiguous sequence err = %v", err)
	}
	first, err := sess.CommitContextBatch(ctx, before, id, 0, msgs, nil)
	mustOK(t, err)
	if first.ContextRevision != before.Revision+2 || first.Cursor != sess.ContextCursor() {
		t.Fatalf("first receipt = %#v cur=%#v", first, sess.ContextCursor())
	}
	if retry, err := sess.CommitContextBatch(ctx, before, id, 0, msgs, nil); err != nil || retry != first || sess.MessageCountTotal() != 2 {
		t.Fatalf("retry = %#v count=%d err=%v", retry, sess.MessageCountTotal(), err)
	}
	conflict := []*agentschema.Message{msgs[0].Clone(), agentschema.ToolMessage(agentschema.TextToolResult("other"), "call-1", agentschema.WithToolName("inspect"))}
	if _, err := sess.CommitContextBatch(ctx, sess.ContextCursor(), id, 0, conflict, nil); !errors.Is(err, ErrDomainCommitIdentityConflict) {
		t.Fatalf("conflicting batch err = %v", err)
	}
	mustOK(t, sess.Append(agentschema.UserMessage("external append")))
	retryAfter, err := sess.CommitContextBatch(ctx, sess.ContextCursor(), id, 0, msgs, nil)
	if err != nil || retryAfter.Cursor != first.Cursor {
		t.Fatalf("retry after append = %#v err=%v", retryAfter, err)
	}
	if _, err := sess.CommitContextBatch(ctx, retryAfter.Cursor, id, 1, domainToolPairs(2, 1), nil); !errors.Is(err, ErrContextRevisionConflict) {
		t.Fatalf("stale cursor after external append err = %v", err)
	}
	mustOK(t, store.Close())

	_, reopened := reopenTestSession(t, dir, "context-batch")
	want := append(append([]*agentschema.Message(nil), msgs...), agentschema.UserMessage("external append"))
	if !reflect.DeepEqual(reopened.GetEffectiveMessages(), want) {
		t.Fatalf("rebuilt effective messages mismatch")
	}
	if third, err := reopened.CommitContextBatch(ctx, before, id, 0, msgs, nil); err != nil || third != first || reopened.MessageCountTotal() != 3 {
		t.Fatalf("reopened retry = %#v count=%d err=%v", third, reopened.MessageCountTotal(), err)
	}
}

func TestDomainCommitContextWindowsDisplayOffsetAndClear(t *testing.T) {
	t.Run("batches_and_refresh_across_reload", func(t *testing.T) {
		for _, batches := range []int{99, 100, 199} {
			t.Run(fmt.Sprintf("batches_%d", batches), func(t *testing.T) {
				dir := t.TempDir()
				store := newTestStore(t, dir)
				sess, err := store.GetOrCreate("domain-context")
				mustOK(t, err)
				_, observer := reopenTestSession(t, dir, "domain-context")

				histID := DomainCommitIdentity{CommandID: "hist", OperationID: "hist-run", Cycle: 1}
				for seq := range batches {
					_, err := sess.CommitContextBatch(t.Context(), sess.ContextCursor(), histID, seq, domainToolPairs(seq, 1), nil)
					mustOK(t, err)
				}
				intent, err := NewDomainCommitIntent(DomainCommitIdentity{CommandID: "in-1", OperationID: "r-1", Cycle: 1}, agentschema.UserMessage("continue"), MessageMetadata{})
				mustOK(t, err)
				receipt, err := sess.CommitDomainMessage(intent)
				mustOK(t, err)
				assertLatestCommitContext(t, sess, intent)
				mustOK(t, observer.RefreshCanonical(t.Context()))
				assertLatestCommitContext(t, observer, intent)
				mustOK(t, store.Close())

				_, reloaded := reopenTestSession(t, dir, "domain-context")
				assertLatestCommitContext(t, reloaded, intent)
				if retry, err := reloaded.CommitDomainMessage(intent); err != nil || retry != receipt || reloaded.MessageCountTotal() != batches*2+1 {
					t.Fatalf("reloaded retry mismatch: %+v count=%d err=%v", retry, reloaded.MessageCountTotal(), err)
				}
			})
		}
	})

	t.Run("display_offset_and_cleared_idempotency", func(t *testing.T) {
		dir := t.TempDir()
		store := newTestStore(t, dir)
		sess, err := store.GetOrCreate("offset-clear")
		mustOK(t, err)
		intent, _ := NewDomainCommitIntent(DomainCommitIdentity{CommandID: "old", OperationID: "old-run", Cycle: 1}, agentschema.UserMessage("start"), MessageMetadata{})
		receipt, err := sess.CommitDomainMessage(intent)
		mustOK(t, err)
		mustOK(t, sess.AppendContextMessages(domainToolPairs(0, 100)...))
		for i := range 220 {
			mustOK(t, sess.AppendDisplayEvent(DisplayEvent{ID: fmt.Sprintf("d-%d", i), Role: "thinking", Content: "work"}))
		}
		latest, _ := NewDomainCommitIntent(DomainCommitIdentity{CommandID: "new", OperationID: "new-run", Cycle: 1}, agentschema.UserMessage("latest"), MessageMetadata{})
		_, err = sess.CommitDomainMessage(latest)
		mustOK(t, err)
		assertLatestCommitContext(t, sess, latest)

		mustOK(t, appendReleasedClearMarker(sess))
		if _, _, found, err := sess.SnapshotContextForDomainCommit(intent.Identity, agentschema.User, intent.Hash); err != nil || found {
			t.Fatalf("cleared input remained in effective snapshot: found=%t err=%v", found, err)
		}
		if retry, err := sess.CommitDomainMessage(intent); err != nil || retry != receipt {
			t.Fatalf("cleared input lost idempotency: %+v err=%v", retry, err)
		}
	})
}

func TestCanonicalMessagesAndWindow(t *testing.T) {
	t.Run("external_tool_across_seek_boundary", func(t *testing.T) {
		store := newTestStore(t, "")
		sess, err := store.GetOrCreate("ext-win")
		mustOK(t, err)
		native, err := sess.EnsureRuntimeConfig(testRuntimeConfig(config.AgentKindIDE))
		mustOK(t, err)
		cfg := native.Config
		cfg.Runtime = &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "fixture"}}
		ext, err := sess.SetRuntimeConfig(cfg, native.Revision)
		mustOK(t, err)

		commitExternalRec(t, sess, ext.Revision, externaljournal.OperationAccepted, "op", externaljournal.Accepted{CommandID: "in", Fingerprint: "fp", InputMessageID: "u", Runtime: ext.Engine()}, agentschema.UserMessage("inspect"), MessageMetadata{MessageID: "u"})
		commitExternalRec(t, sess, ext.Revision, externaljournal.ToolStarted, "op", externaljournal.StartedTool{ExecutionID: "ex", Tool: "read", Arguments: []byte(`{}`), Recovery: externaljournal.ReadOnly}, nil, MessageMetadata{})
		var pad []*agentschema.Message
		for i := range 260 {
			pad = append(pad, agentschema.AssistantMessage(fmt.Sprint(i), nil))
		}
		mustOK(t, sess.AppendContextMessages(pad...))
		commitExternalRec(t, sess, ext.Revision, externaljournal.ToolFinished, "op", externaljournal.FinishedTool{ExecutionID: "ex", Success: true, Result: "tool body"}, nil, MessageMetadata{})
		commitExternalRec(t, sess, ext.Revision, externaljournal.OperationClosed, "op", externaljournal.Closed{Status: externaljournal.Completed, MessageID: "a"}, agentschema.AssistantMessage("done", nil), MessageMetadata{MessageID: "a"})

		all, err := sess.ReadCanonicalMessages(t.Context())
		mustOK(t, err)
		win, err := sess.ReadCanonicalWindow(t.Context(), len(all), &agenthistory.HistoryArchive{From: 0, To: len(all) - 3})
		mustOK(t, err)
		if !reflect.DeepEqual(win, all[len(all)-3:]) {
			t.Fatal("seeking lost external tool call/result pair")
		}
	})

	t.Run("cold_semantic_coordinates_resident_window_and_clear", func(t *testing.T) {
		dir := t.TempDir()
		store := newTestStore(t, dir)
		sess, err := store.GetOrCreate("indexed-win")
		mustOK(t, err)
		var ordered []*agentschema.Message
		for turn := range 200 {
			u := agentschema.UserMessage(fmt.Sprintf("req-%d", turn))
			st := agenthistory.NewContextStateMessage(agentschema.ContextFragment{StateID: "ws", Revision: fmt.Sprint(turn), Content: "state"}, "fp", "set", "")
			a := agentschema.AssistantMessage(fmt.Sprintf("ans-%d", turn), nil)
			mustOK(t, sess.AppendContextMessages(u, st, a))
			ordered = append(ordered, st, u, a)
		}
		fb := agentschema.UserMessage("Continue")
		fb.Extra = map[string]any{agentschema.ExtraKeyAgentContinuation: true}
		rst := agenthistory.NewContextStateMessage(agentschema.ContextFragment{StateID: "ws", Revision: "restored", Content: "restored"}, "fp", "set", "")
		mustOK(t, sess.AppendContextMessages(fb, rst))
		ordered = append(ordered, fb, rst)
		mustOK(t, store.Close())

		_, reloaded := reopenTestSession(t, dir, "indexed-win")
		if got := reloaded.GetMessages(); len(got) != len(ordered) {
			t.Fatalf("GetMessages = %d, want %d", len(got), len(ordered))
		}
		archive := &agenthistory.HistoryArchive{From: 2, To: len(ordered) - 6, Retained: []int{4, 257, 512}}
		var want []*agentschema.Message
		for i, m := range ordered {
			if archive.Contains(i) {
				want = append(want, m)
			}
		}
		got, err := reloaded.ReadCanonicalWindow(t.Context(), len(ordered), archive)
		mustOK(t, err)
		if !reflect.DeepEqual(got, want) {
			t.Fatal("retained window changed context-state order or coordinates")
		}
		if _, err := reloaded.ReadCanonicalWindow(t.Context(), len(ordered)+1, archive); err == nil {
			t.Fatal("accepted wrong canonical count")
		}
		if _, err := reloaded.ReadCanonicalWindow(t.Context(), len(ordered), &agenthistory.HistoryArchive{From: 2, To: 10, Retained: []int{4, 4}}); err == nil {
			t.Fatal("accepted duplicate retained coordinates")
		}
		mustOK(t, appendReleasedClearMarker(reloaded))
		mustOK(t, reloaded.Append(agentschema.UserMessage("after clear")))
		if after, err := reloaded.ReadCanonicalMessages(t.Context()); err != nil || len(after) != 1 || after[0].Content != "after clear" {
			t.Fatalf("canonical after clear = %+v err=%v", after, err)
		}
	})
}
