package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"denova/config"
	agentattachment "denova/internal/agents/attachment"
	agentcontext "denova/internal/agents/context"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/conversationjournal"
	externaljournal "denova/internal/agents/runtime/external/journal"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func writeBranchArtifact(t *testing.T, sess *Session, callID, body string) agentschema.ToolArtifactRef {
	t.Helper()
	w := must(sess.ToolArtifactStore().BeginToolArtifact(context.Background(), agenttool.ToolArtifactRequest{
		ToolCallID: callID, Purpose: agentschema.ToolArtifactPurposeCompleteToolOutput, MIMEType: "text/plain", Extension: ".txt",
	}))(t)
	_ = must(w.Write([]byte(body)))(t)
	return must(w.Commit())(t)
}
func appendAgentCapRecords(t *testing.T, sessionsDir, stateRoot, sessID string, key agentsession.Key, expected agentsession.Revision, caps map[string]json.RawMessage) agentsession.Revision {
	t.Helper()
	log := must(OpenStoreAgentLog(context.Background(), sessionsDir, stateRoot, sessID, "ide", key))(t)
	defer log.Close()
	return must(log.Append(context.Background(), expected, must(buildCapabilityChangeRecords(nil, caps))(t)...))(t)
}
func branchKey(id string) agentsession.Key {
	return agentsession.Key{Namespace: "denova.project.agent_chat", ID: "proj-1:" + id, Attributes: map[string]string{"project": "proj-1", "session": id, "agent_kind": "ide"}}
}
func branchSess(t *testing.T, store *Store, srcID, targetID, title string) *Session {
	t.Helper()
	return must(store.Branch(context.Background(), BranchRequest{SourceSessionID: srcID, TargetMessageID: targetID, Title: title}))(t)
}
func branchMsgs(t *testing.T, store *Store, srcID, targetID string) []*agentschema.Message {
	t.Helper()
	return readCanon(t, branchSess(t, store, srcID, targetID, ""))
}
func commitID(cmd, op string) DomainCommitIdentity {
	return DomainCommitIdentity{CommandID: cmd, OperationID: op, Cycle: 1}
}
func commitDomain(t *testing.T, sess *Session, intent DomainCommitIntent) DomainCommitReceipt {
	t.Helper()
	return must(sess.CommitDomainMessage(intent))(t)
}
func extToolStart(t *testing.T, sess *Session, rev uint64, opID, execID, tool, args string) {
	t.Helper()
	commitExt(t, sess, rev, externaljournal.ToolStarted, opID, externaljournal.StartedTool{ExecutionID: execID, Tool: tool, Arguments: json.RawMessage(args), Recovery: externaljournal.ReadOnly}, nil, MessageMetadata{})
}
func extToolFinish(t *testing.T, sess *Session, rev uint64, opID, execID, result string, receipt *externaljournal.ToolReceipt) {
	t.Helper()
	commitExt(t, sess, rev, externaljournal.ToolFinished, opID, externaljournal.FinishedTool{ExecutionID: execID, Success: true, Result: result, Receipt: receipt}, nil, MessageMetadata{})
}
func newIntent(t *testing.T, cmd, op string, msg *agentschema.Message, meta MessageMetadata) DomainCommitIntent {
	t.Helper()
	return must(NewDomainCommitIntent(commitID(cmd, op), msg, meta))(t)
}
func ctxStateMsg(rev, content string) *agentschema.Message {
	return agenthistory.NewContextStateMessage(agentschema.ContextFragment{StateID: "ws", Revision: rev, Content: content}, "fp", "set", "")
}
func domainToolPairs(start, pairs int) []*agentschema.Message {
	msgs := make([]*agentschema.Message, 0, pairs*2)
	for i := start; i < start+pairs; i++ {
		cid := fmt.Sprintf("call-%d", i)
		msgs = append(msgs, agentschema.AssistantMessage("checking", []agentschema.ToolCall{testToolCall(cid, "inspect", `{}`)}), tMsg(cid, "inspect", "evidence"))
	}
	return msgs
}
func assertLatestCommitContext(t *testing.T, sess *Session, intent DomainCommitIntent) {
	t.Helper()
	snap, idx, found, err := sess.SnapshotContextForDomainCommit(intent.Identity, intent.Message.Role, intent.Hash)
	mustOK(t, err)
	check(t, found && idx == len(snap.EffectiveMessages)-1 && reflect.DeepEqual(snap.EffectiveMessages[idx], &intent.Message), "latest commit context mismatch: found=%t idx=%d", found, idx)
}

func TestStoreBranchNativeAssetsAskCapabilitiesAndElision(t *testing.T) {
	ctx := context.Background()

	t.Run("multi_turn_assets_isolation_and_nested_branch", func(t *testing.T) {
		stateRoot := t.TempDir()
		store := newTestStore(t, filepath.Join(stateRoot, "sessions"))
		seed := conversationconfig.Config{AgentKind: config.AgentKindGeneral, CustomAgentID: "editor-agent", ProfileID: "profile-1", ThinkingLevel: "medium", ApprovalMode: config.AgentApprovalWrite}
		source := must(store.CreateWithRuntimeConfig("Character Discussion", seed))(t)

		atts := must(agentattachment.Materialize(stateRoot, agentattachment.SessionScope(source.ID), "cmd-1", []agentattachment.Upload{{Name: "ref.png", MediaType: "image/png", DataURL: testPNGDataURL}}))(t)
		mustOK(t, source.AppendWithMetadata(agentschema.UserMessageWithAttachments("Plan protagonist.", atts), MessageMetadata{MessageID: "u-1", RunID: "run-1", AgentCycle: 1}))
		artRef := writeBranchArtifact(t, source, "call-1", "full artifact content")
		appendDisplays(t, source, DisplayEvent{ID: "call-1", Role: "tool_call", Name: "read_file", Args: `{"path":"notes.md"}`, Status: "success", Result: "Saved to " + artRef.ReadablePath, RunID: "run-1", AgentCycle: 1})
		mustOK(t, source.AppendContextMessages(agentschema.AssistantMessage("", []agentschema.ToolCall{testToolCall("call-1", "read_file", `{"path":"notes.md"}`)}), toolArtifactMsg("call-1", "read_file", "Read: "+artRef.ReadablePath, artRef, "wrote "+artRef.ReadablePath)))
		mustOK(t, source.AppendWithMetadata(aMsg("Protagonist ready."), MessageMetadata{MessageID: "a-1", RunID: "run-1", AgentCycle: 1, AgentKind: config.AgentKindGeneral, DisplayPhase: DisplayPhaseFinal}))
		appendDisplays(t, source, DisplayEvent{ID: "usage-1", Role: "token_usage", RunID: "run-1", AgentCycle: 1, TotalTokens: 420}, DisplayEvent{ID: "summary-1", Role: "execution_summary", RunID: "run-1", RunStatus: "completed"})
		appendMeta(t, source, uMsg("Suspense."), "u-2", "run-2")
		mustOK(t, source.AppendWithMetadata(aMsg("Suspense outline."), MessageMetadata{MessageID: "a-2", RunID: "run-2", AgentCycle: 1, DisplayPhase: DisplayPhaseFinal}))
		appendDisplays(t, source, DisplayEvent{ID: "usage-2", Role: "token_usage", RunID: "run-2", AgentCycle: 1, TotalTokens: 999})

		branched := branchSess(t, store, source.ID, "a-1", "Branch 1")
		cfg, ok := branched.RuntimeConfig()
		canonical := readCanon(t, branched)
		bAtt, newArt := canonical[0].Attachments[0], canonical[2].ToolResult.Artifacts[0].ReadablePath
		resolver := branched.ToolArtifactStore().(agenttool.ToolArtifactPathResolver)
		_ = must(agentattachment.ProjectFiles(stateRoot, agentattachment.SessionScope(branched.ID), canonical[0].Attachments))(t)
		byID := historyByID(t, branched)
		check(t, branched.ID != source.ID && branched.Title() == "Branch 1" && ok && cfg.CustomAgentID == "editor-agent" && cfg.Revision == 1 && len(canonical) == 4 && canonical[3].Content == "Protagonist ready." &&
			strings.HasPrefix(bAtt.Path, agentattachment.ScopePrefix(agentattachment.SessionScope(branched.ID))) &&
			strings.HasPrefix(newArt, branched.ID+".jsonl.artifacts/") && strings.Contains(canonical[2].Content, newArt) &&
			canonical[2].ToolResult.ContextHints.Recovery.ArtifactPath == newArt && strings.Contains(canonical[2].ToolResult.ProtectedReceipt.Outcome, newArt) &&
			string(must(os.ReadFile(must(resolver.ResolveToolArtifactPath(ctx, newArt))(t)))(t)) == "full artifact content" &&
			byID["usage-1"].TotalTokens == 420 && byID["summary-1"].Role == "execution_summary" &&
			byID["u-2"].ID == "" && byID["a-2"].ID == "" && byID["usage-2"].ID == "" && strings.Contains(byID["call-1"].Result, newArt) && byID["a-1"].Canonical, "branch assets/history mismatch")

		appendMeta(t, branched, uMsg("Comedy."), "bu-2", "")
		appendMeta(t, branched, aMsg("Comedy outline."), "ba-2", "")
		for _, m := range readCanon(t, source) {
			check(t, !strings.Contains(m.Content, "Comedy"), "branch leaked into source: %q", m.Content)
		}
		nMsgs := branchMsgs(t, store, branched.ID, "ba-2")
		check(t, len(nMsgs) == 6 && nMsgs[5].Content == "Comedy outline.", "nested canonical = %d", len(nMsgs))
		mustOK(t, store.Delete(source.ID))
		_ = must(agentattachment.ReadImage(stateRoot, agentattachment.SessionScope(branched.ID), bAtt.ID))(t)
		_ = must(resolver.ResolveToolArtifactPath(ctx, newArt))(t)
	})

	t.Run("bakes_ask_answers_and_cancels_abandoned", func(t *testing.T) {
		store := newTestStore(t, filepath.Join(t.TempDir(), "sessions"))
		source := must(store.Create("Ask session"))(t)
		appendMeta(t, source, uMsg("Pick genre."), "u-1", "run-1")
		recordAsk(t, source, "ask-answered", AskPending, "run-1", []AskQuestion{{ID: "q1", Question: "Genre?", Options: []AskOption{{ID: "opt-comedy", Label: "Comedy"}}}}, nil)
		recordAsk(t, source, "ask-abandoned", AskPending, "run-0", []AskQuestion{{ID: "q0", Question: "Abandoned?"}}, nil)
		srcLog := must(OpenStoreAgentLog(ctx, store.dir, "", source.ID, "", agentsession.Key{Namespace: "test", ID: source.ID}))(t)
		ansData := mustMarshalJSON(t, map[string]any{"run_id": "run-1", "interaction_id": "ask-answered", "state": "answered", "resolution": agentinteraction.InteractionResolution{Answers: []agentinteraction.InteractionAnswer{{QuestionID: "q1", Values: []string{"opt-comedy"}}}}})
		_ = must(srcLog.Append(ctx, 0, agentsession.Record{Kind: "turn.interaction_response", Version: 1, Data: json.RawMessage(ansData)}))(t)
		mustOK(t, srcLog.Close())
		mustOK(t, source.AppendWithMetadata(aMsg("Comedy it is."), MessageMetadata{MessageID: "a-1", RunID: "run-1", DisplayPhase: DisplayPhaseFinal}))

		branched := branchSess(t, store, source.ID, "a-1", "")
		byID := historyByID(t, branched)
		ans, ab := byID["ask-answered"], byID["ask-abandoned"]
		check(t, len(must(ListStoreAgentKeys(ctx, store.dir, branched.ID, false))(t)) == 0 &&
			ans.Ask != nil && ans.Ask.Status == AskAnswered && len(ans.Ask.Answers) == 1 && ans.Ask.Answers[0].SelectedOptions[0].Label == "Comedy" &&
			ab.Ask != nil && ab.Ask.Status == AskCancelled && ab.Status == AskCancelled, "ask baking mismatch")
	})

	t.Run("preserves_capabilities_and_elision_after_artifact_rewrite", func(t *testing.T) {
		stateRoot := t.TempDir()
		sessionsDir := filepath.Join(stateRoot, "sessions")
		store := newTestStore(t, sessionsDir)
		src := must(store.Create("Caps + Elision"))(t)
		appendMeta(t, src, uMsg("Read ch1"), "u-1", "r-1")
		artRef := writeBranchArtifact(t, src, "call-1", "chapter 1 body")
		_ = must(src.CommitContextBatch(ctx, src.ContextCursor(), commitID("cmd-1", "r-1"), 0,
			[]*agentschema.Message{agentschema.AssistantMessage("", []agentschema.ToolCall{testToolCall("call-1", "read", `{"path":"ch1.md"}`)}), toolArtifactMsg("call-1", "read", "verbose tool output", artRef, "")}, nil))(t)

		compJSON, goalV1, todoJSON := json.RawMessage(`{"id":"cmp-1","revision":1,"summary":"Early","replacement_from":0,"replacement_to":2}`), json.RawMessage(`{"goal":"Chapter 1","status":"active"}`), json.RawMessage(`{"items":[{"content":"Outline","status":"completed"}]}`)
		elisionJSON := json.RawMessage(mustMarshalJSON(t, agenthistory.ElisionRecord{Version: 1, Revision: 1, Replacements: []agenthistory.ElisionReplacement{{MessageIndex: 2}}}))
		rev := appendAgentCapRecords(t, sessionsDir, stateRoot, src.ID, branchKey(src.ID), 0, map[string]json.RawMessage{
			agenthistory.CompactionCapability: compJSON, "agent.goal": goalV1, "agent.todo": todoJSON, agenthistory.ElisionCapability: elisionJSON,
		})
		mustOK(t, src.AppendWithMetadata(aMsg("Summary ch1."), MessageMetadata{MessageID: "a-1", RunID: "r-1", DisplayPhase: DisplayPhaseFinal}))
		appendAgentCapRecords(t, sessionsDir, stateRoot, src.ID, branchKey(src.ID), rev, map[string]json.RawMessage{"agent.goal": json.RawMessage(`{"goal":"Chapter 2"}`)})

		branched := branchSess(t, store, src.ID, "a-1", "")
		bKey := branchKey(branched.ID)
		for name, want := range map[string]json.RawMessage{agenthistory.CompactionCapability: compJSON, "agent.goal": goalV1, "agent.todo": todoJSON} {
			assertCap(t, branched, bKey, name, want)
		}
		rawElision, ok, err := branched.LoadCapability(ctx, bKey, agenthistory.ElisionCapability)
		check(t, err == nil && ok, "elision missing: %v", err)
		var restoredElision agenthistory.ElisionRecord
		mustOK(t, json.Unmarshal(rawElision, &restoredElision))
		projected := must(restoredElision.Project(agentcanonical.CanonicalContextStateOrder(readCanon(t, branched))))(t)
		check(t, strings.Contains(projected[2].Content, branched.ID+".jsonl.artifacts/"), "elided placeholder: %q", projected[2].Content)
	})
}

func TestStoreBranchExternalSteeredCancelledAndMixedCompaction(t *testing.T) {
	ctx, stateRoot := context.Background(), t.TempDir()
	sessionsDir := filepath.Join(stateRoot, "sessions")
	store, extCfg := newTestStore(t, sessionsDir), testCodexConfig(config.AgentKindGeneral, "codex-test")
	source := must(store.CreateWithRuntimeConfig("External chat", extCfg))(t)
	const rev = uint64(1)
	extArt := writeBranchArtifact(t, source, "ext-exec-1", "external tool body")

	extAccept(t, source, rev, extCfg.Engine(), "op-1", "cmd-1", "in-1", "First Q")
	extToolStart(t, source, rev, "op-1", "ext-exec-1", "read_file", `{}`)
	extToolFinish(t, source, rev, "op-1", "ext-exec-1", "art: "+extArt.ReadablePath, &externaljournal.ToolReceipt{Artifacts: []agentschema.ToolArtifactRef{extArt}})
	extClose(t, source, rev, "op-1", externaljournal.Closed{Status: externaljournal.Completed, MessageID: "op-1-output", AgentKind: config.AgentKindGeneral, Usage: &agentschema.TokenUsage{TotalTokens: 150}}, "First A")
	commitExt(t, source, rev, externaljournal.ContextCheckpoint, "", externaljournal.Checkpoint{Version: 1, Summary: "s", SourceStart: 2, SourceEnd: 5, SourceHash: "abc", Runtime: config.RuntimeCodex, EngineVersion: "1.0"}, nil, MessageMetadata{})

	extAccept(t, source, rev, extCfg.Engine(), "op-2", "cmd-2", "in-2", "Second Q")
	extToolStart(t, source, rev, "op-2", "ext-exec-2", "search", `{}`)
	steerRec := must(externaljournal.NewRecord(externaljournal.GuidanceDelivered, "op-2", rev, externaljournal.DeliveredGuidance{CommandID: "cmd-steer-1", MessageID: "in-steer-1", Count: 1}))(t)
	mustOK(t, commitExtErr(source, rev, ExternalTransaction{
		Records:     []externaljournal.Record{steerRec},
		PriorOutput: &ExternalPriorOutput{Text: "Part before steer", Metadata: MessageMetadata{MessageID: "op-2-before", RunID: "op-2", AgentCycle: 1, AgentKind: config.AgentKindGeneral}},
		Message:     uMsg("Change direction"), Metadata: MessageMetadata{MessageID: "in-steer-1", RunID: "op-2"},
	}))
	extToolFinish(t, source, rev, "op-2", "ext-exec-2", "late", nil)
	extClose(t, source, rev, "op-2", externaljournal.Closed{Status: externaljournal.Completed, MessageID: "op-2-output", AgentKind: config.AgentKindGeneral}, "Part after steer")
	extAccept(t, source, rev, extCfg.Engine(), "op-3", "cmd-3", "in-3", "Cancel")
	extClose(t, source, rev, "op-3", externaljournal.Closed{Status: externaljournal.Cancelled, MessageID: "op-3-output", AgentKind: config.AgentKindGeneral}, "Aborted partial")

	b1, b2 := branchSess(t, store, source.ID, "op-1-output", ""), branchSess(t, store, source.ID, "op-2-before", "")
	withExt(t, b1, func(st ExternalState) { check(t, st.Projection.Checkpoint == nil, "retained checkpoint") })
	withExt(t, b2, func(st ExternalState) { mustOK(t, st.Projection.RequireIdle()) })
	m1, m2 := readCanon(t, b1), readCanon(t, b2)
	_, cancelErr := store.Branch(ctx, BranchRequest{SourceSessionID: source.ID, TargetMessageID: "op-3-output"})
	check(t, len(m1) == 4 && strings.Contains(m1[2].Content, b1.ID+".jsonl.artifacts/") && len(m2) == 6 && m2[5].Content == "Part before steer", "b1/b2 canonical mismatch")
	mustErr(t, cancelErr, ErrBranchTargetNotFound, "cancelled branch")

	_ = must(b1.SetRuntimeConfig(testRuntimeConfig(config.AgentKindGeneral), 1))(t)
	appendMeta(t, b1, uMsg("Ch2"), "u-2", "r-2")
	compJSON := json.RawMessage(`{"id":"cmp-mixed","revision":1,"summary":"Mixed","replacement_from":0,"replacement_to":4}`)
	appendAgentCapRecords(t, sessionsDir, stateRoot, b1.ID, branchKey(b1.ID), 0, map[string]json.RawMessage{"agent.compaction": compJSON})
	mustOK(t, b1.AppendWithMetadata(aMsg("Ch2 done."), MessageMetadata{MessageID: "a-2", RunID: "r-2", DisplayPhase: DisplayPhaseFinal}))
	mixedBranch := branchSess(t, store, b1.ID, "a-2", "")
	assertCap(t, mixedBranch, branchKey(mixedBranch.ID), "agent.compaction", compJSON)
}

func TestStoreBranchWindowClearLegacyAndRollback(t *testing.T) {
	ctx, stateRoot := context.Background(), t.TempDir()
	store := newTestStore(t, filepath.Join(stateRoot, "sessions"))

	src := must(store.Create("Long"))(t)
	appendMeta(t, src, uMsg("Early Q"), "u-early", "")
	appendMeta(t, src, aMsg("Early A"), "a-early", "")
	for i := range 220 {
		appendDisplays(t, src, DisplayEvent{ID: fmt.Sprintf("ev-%d", i), Role: "thinking", Content: "step"})
	}
	mustOK(t, appendReleasedClearMarker(src))
	appendMeta(t, src, uMsg("Post Q"), "u-post", "")
	appendMeta(t, src, aMsg("Post A"), "a-post", "")
	mustOK(t, store.Close())
	store = newTestStore(t, filepath.Join(stateRoot, "sessions"))

	mEarly, mPost := branchMsgs(t, store, src.ID, "a-early"), branchMsgs(t, store, src.ID, "a-post")
	check(t, len(mEarly) == 2 && mEarly[1].Content == "Early A" && len(mPost) == 2 && mPost[0].Content == "Post Q", "window/clear branch mismatch")

	legacy := must(store.Create("Legacy"))(t)
	appendMsgs(t, legacy, uMsg("Old Q"), aMsg("Old A"))
	page := must(legacy.ReadHistoryPage(ctx, -1, 10))(t)
	mLeg := branchMsgs(t, store, legacy.ID, historyRowID(page.Entries[1].ID, page.Entries[1].CreatedAt, 1))
	check(t, len(mLeg) == 2 && mLeg[1].Content == "Old A", "legacy branch = %+v", mLeg)

	broken := must(store.Create("Broken"))(t)
	files := must(agentattachment.Materialize(stateRoot, agentattachment.SessionScope(broken.ID), "cmd-b", []agentattachment.Upload{{Name: "m.png", MediaType: "image/png", DataURL: testPNGDataURL}}))(t)
	appendMeta(t, broken, agentschema.UserMessageWithAttachments("Img", files), "u-b", "")
	appendMeta(t, broken, aMsg("Rep"), "a-b", "")
	mustOK(t, agentattachment.RemoveScope(stateRoot, agentattachment.SessionScope(broken.ID)))
	for _, tc := range []struct {
		name string
		req  BranchRequest
		want error
	}{
		{"missing attachment", BranchRequest{SourceSessionID: broken.ID, TargetMessageID: "a-b"}, nil},
		{"missing session", BranchRequest{SourceSessionID: "no-such-session", TargetMessageID: "a-1"}, ErrSessionNotFound},
		{"missing target", BranchRequest{SourceSessionID: legacy.ID, TargetMessageID: "missing"}, ErrBranchTargetNotFound},
	} {
		_, err := store.Branch(ctx, tc.req)
		mustErr(t, err, tc.want, tc.name)
	}

	bareDir, now := filepath.Join(t.TempDir(), "bare"), time.Date(2026, 5, 3, 10, 0, 0, 0, time.UTC)
	mustOK(t, os.MkdirAll(bareDir, 0o700))
	writeTestJSONL(t, filepath.Join(bareDir, "bare-legacy.jsonl"), "", map[string]any{"type": "session", "version": 3, "id": "bare-legacy", "incarnation_id": "inc-bare", "created_at": now, "updated_at": now}, uMsg("Bare Q"), aMsg("Bare A"))
	bareStore, bareSess := reopenTestSession(t, bareDir, "bare-legacy")
	barePage := must(bareSess.ReadHistoryPage(ctx, -1, 10))(t)
	mBare := branchMsgs(t, bareStore, "bare-legacy", historyRowID(barePage.Entries[1].ID, barePage.Entries[1].CreatedAt, 1))
	check(t, len(mBare) == 2 && mBare[1].Content == "Bare A", "bare legacy branch = %+v", mBare)
}

func TestDomainCommitIdempotencyConflictsAndAtomicInterruption(t *testing.T) {
	dir := t.TempDir()
	_, sess := openTestSession(t, dir, "domain-commit")
	intent := newIntent(t, "cmd-1", "op-1", aMsg("canonical answer"), MessageMetadata{RunID: "run-1", AgentKind: "ide"})
	first := commitDomain(t, sess, intent)
	check(t, commitDomain(t, sess, intent) == first && sess.MessageCountTotal() == 1, "idempotent retry mismatch")
	_, err := sess.CommitDomainMessage(newIntent(t, "cmd-1", "op-1", aMsg("different"), MessageMetadata{}))
	mustErr(t, err, ErrDomainCommitIdentityConflict, "payload conflict")
	_ = commitDomain(t, sess, newIntent(t, "cmd-2", "op-2", uMsg("same"), MessageMetadata{UserReferences: []agentcontext.UserReference{{Kind: "file", Label: "a.md"}}}))
	_, err = sess.CommitDomainMessage(newIntent(t, "cmd-2", "op-2", uMsg("same"), MessageMetadata{UserReferences: []agentcontext.UserReference{{Kind: "file", Label: "b.md"}}}))
	mustErr(t, err, ErrDomainCommitIdentityConflict, "metadata conflict")

	mustOK(t, sess.MarkInterrupted("continue", "partial", "connection lost"))
	resolveIntent := newIntent(t, "cmd-3", "op-3", aMsg("recovered"), MessageMetadata{ResolveInterruptionID: sess.PendingInterruption().ID})
	_ = commitDomain(t, sess, resolveIntent)
	check(t, sess.PendingInterruption() == nil, "interruption stayed pending")

	_, reloaded := reopenTestSession(t, dir, "domain-commit")
	_, _, found, err := reloaded.SnapshotContextForDomainCommit(resolveIntent.Identity, agentschema.Assistant, resolveIntent.Hash)
	h := reloaded.History()
	check(t, commitDomain(t, reloaded, intent) == first && reloaded.PendingInterruption() == nil &&
		err == nil && found && len(h) >= 1 && h[0].ID == first.MessageID && h[0].AgentCommandID == "cmd-1" && h[0].AgentCycle == 1, "reloaded domain commit mismatch")
}

func TestContextBatchAtomicityIdempotencyAndRebuild(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	store, sess := openTestSession(t, dir, "context-batch")
	id, msgs, before := commitID("cmd-1", "op-1"), domainToolPairs(1, 1), sess.ContextCursor()
	msgs[0].ReasoningContent = "private reasoning"

	_, err := sess.CommitContextBatch(ctx, before, id, 1, msgs, nil)
	mustErr(t, err, ErrDomainCommitIdentityConflict, "non-contiguous sequence")
	first := must(sess.CommitContextBatch(ctx, before, id, 0, msgs, nil))(t)
	check(t, first.ContextRevision == before.Revision+2 && first.Cursor == sess.ContextCursor() &&
		must(sess.CommitContextBatch(ctx, before, id, 0, msgs, nil))(t) == first && sess.MessageCountTotal() == 2, "first/retry batch mismatch")
	_, err = sess.CommitContextBatch(ctx, sess.ContextCursor(), id, 0, []*agentschema.Message{msgs[0].Clone(), tMsg("call-1", "inspect", "other")}, nil)
	mustErr(t, err, ErrDomainCommitIdentityConflict, "conflicting batch")

	appendMsgs(t, sess, uMsg("external append"))
	check(t, must(sess.CommitContextBatch(ctx, sess.ContextCursor(), id, 0, msgs, nil))(t).Cursor == first.Cursor, "retry after append mismatch")
	_, err = sess.CommitContextBatch(ctx, first.Cursor, id, 1, domainToolPairs(2, 1), nil)
	mustErr(t, err, ErrContextRevisionConflict, "stale cursor after external append")

	_, reopened := closeReopen(t, store, dir, "context-batch")
	check(t, reflect.DeepEqual(reopened.GetEffectiveMessages(), append(append([]*agentschema.Message(nil), msgs...), uMsg("external append"))) &&
		must(reopened.CommitContextBatch(ctx, before, id, 0, msgs, nil))(t) == first && reopened.MessageCountTotal() == 3, "reopened batch mismatch")
}

func TestDomainCommitContextWindowsDisplayOffsetAndClear(t *testing.T) {
	for _, batches := range []int{99, 100, 199} {
		t.Run(fmt.Sprintf("batches_%d", batches), func(t *testing.T) {
			dir := t.TempDir()
			store, sess := openTestSession(t, dir, "domain-context")
			_, observer := reopenTestSession(t, dir, "domain-context")
			histID := commitID("hist", "hist-run")
			for seq := range batches {
				_ = must(sess.CommitContextBatch(t.Context(), sess.ContextCursor(), histID, seq, domainToolPairs(seq, 1), nil))(t)
			}
			intent := newIntent(t, "in-1", "r-1", uMsg("continue"), MessageMetadata{})
			receipt := commitDomain(t, sess, intent)
			assertLatestCommitContext(t, sess, intent)
			mustOK(t, observer.RefreshCanonical(t.Context()))
			assertLatestCommitContext(t, observer, intent)
			_, reloaded := closeReopen(t, store, dir, "domain-context")
			assertLatestCommitContext(t, reloaded, intent)
			check(t, commitDomain(t, reloaded, intent) == receipt && reloaded.MessageCountTotal() == batches*2+1, "reloaded retry mismatch")
		})
	}

	t.Run("display_offset_and_cleared_idempotency", func(t *testing.T) {
		_, sess := openTestSession(t, "", "offset-clear")
		intent := newIntent(t, "old", "old-run", uMsg("start"), MessageMetadata{})
		receipt := commitDomain(t, sess, intent)
		mustOK(t, sess.AppendContextMessages(domainToolPairs(0, 100)...))
		for i := range 220 {
			appendDisplays(t, sess, DisplayEvent{ID: fmt.Sprintf("d-%d", i), Role: "thinking", Content: "work"})
		}
		latest := newIntent(t, "new", "new-run", uMsg("latest"), MessageMetadata{})
		_ = commitDomain(t, sess, latest)
		assertLatestCommitContext(t, sess, latest)
		mustOK(t, appendReleasedClearMarker(sess))
		_, _, found, err := sess.SnapshotContextForDomainCommit(intent.Identity, agentschema.User, intent.Hash)
		check(t, err == nil && !found && commitDomain(t, sess, intent) == receipt, "cleared input snapshot/idempotency mismatch: %v", err)
	})
}

func TestCanonicalMessagesAndWindow(t *testing.T) {
	t.Run("external_tool_across_seek_boundary", func(t *testing.T) {
		_, sess := openTestSession(t, "", "ext-win")
		native := must(sess.EnsureRuntimeConfig(testRuntimeConfig(config.AgentKindIDE)))(t)
		ext := must(sess.SetRuntimeConfig(testCodexConfig(config.AgentKindIDE, "fixture"), native.Revision))(t)
		extAccept(t, sess, ext.Revision, ext.Engine(), "op", "in", "u", "inspect")
		extToolStart(t, sess, ext.Revision, "op", "ex", "read", `{}`)
		pad := make([]*agentschema.Message, 260)
		for i := range pad {
			pad[i] = aMsg(fmt.Sprint(i))
		}
		mustOK(t, sess.AppendContextMessages(pad...))
		extToolFinish(t, sess, ext.Revision, "op", "ex", "tool body", nil)
		extClose(t, sess, ext.Revision, "op", externaljournal.Closed{Status: externaljournal.Completed, MessageID: "a"}, "done")

		all := readCanon(t, sess)
		win := must(sess.ReadCanonicalWindow(t.Context(), len(all), &agenthistory.HistoryArchive{From: 0, To: len(all) - 3}))(t)
		check(t, reflect.DeepEqual(win, all[len(all)-3:]), "seeking lost external tool pair")
	})

	t.Run("cold_semantic_coordinates_resident_window_and_clear", func(t *testing.T) {
		dir := t.TempDir()
		store, sess := openTestSession(t, dir, "indexed-win")
		var ordered []*agentschema.Message
		for turn := range 200 {
			u, st, a := uMsg(fmt.Sprintf("req-%d", turn)), ctxStateMsg(fmt.Sprint(turn), "state"), aMsg(fmt.Sprintf("ans-%d", turn))
			mustOK(t, sess.AppendContextMessages(u, st, a))
			ordered = append(ordered, st, u, a)
		}
		fb, rst := uMsg("Continue"), ctxStateMsg("restored", "restored")
		fb.Extra = map[string]any{agentschema.ExtraKeyAgentContinuation: true}
		mustOK(t, sess.AppendContextMessages(fb, rst))
		ordered = append(ordered, fb, rst)

		_, reloaded := closeReopen(t, store, dir, "indexed-win")
		archive := &agenthistory.HistoryArchive{From: 2, To: len(ordered) - 6, Retained: []int{4, 257, 512}}
		var want []*agentschema.Message
		for i, m := range ordered {
			if archive.Contains(i) {
				want = append(want, m)
			}
		}
		check(t, len(reloaded.GetMessages()) == len(ordered) && reflect.DeepEqual(must(reloaded.ReadCanonicalWindow(t.Context(), len(ordered), archive))(t), want), "retained window mismatch")
		_, err := reloaded.ReadCanonicalWindow(t.Context(), len(ordered)+1, archive)
		mustErr(t, err, nil, "wrong canonical count")
		_, err = reloaded.ReadCanonicalWindow(t.Context(), len(ordered), &agenthistory.HistoryArchive{From: 2, To: 10, Retained: []int{4, 4}})
		mustErr(t, err, nil, "duplicate retained coordinates")

		mustOK(t, appendReleasedClearMarker(reloaded))
		appendMsgs(t, reloaded, uMsg("after clear"))
		after := readCanon(t, reloaded)
		check(t, len(after) == 1 && after[0].Content == "after clear", "canonical after clear = %+v", after)
	})
}

func TestExternalJournalLifecycleRestartAndClear(t *testing.T) {
	dir := t.TempDir()
	store, extSeed := newTestStore(t, dir), testCodexConfig(config.AgentKindGeneral, "fixture-model")
	restored, ok := must(store.GetOrCreateWithRuntimeConfig("external-init", extSeed))(t).RuntimeConfig()
	check(t, ok && reflect.DeepEqual(restored.Config, extSeed), "external initial snapshot lost: %#v", restored)

	sess, native := must(store.GetOrCreate("external-writing"))(t), testRuntimeConfig(config.AgentKindIDE)
	initial := must(sess.EnsureRuntimeConfig(native))(t)
	selected := must(sess.SetRuntimeConfig(testCodexConfig(config.AgentKindIDE, "fixture-model"), initial.Revision))(t)
	selected.Runtime.Codex.Model = "mutated-draft"
	selected, _ = sess.RuntimeConfig()
	check(t, selected.Runtime.Codex.Model == "fixture-model", "snapshot draft mutated stored model")
	rev := selected.Revision
	makeRec := func(kind externaljournal.Kind, op string, data any) externaljournal.Record {
		return must(externaljournal.NewRecord(kind, op, rev, data))(t)
	}
	accept := makeRec(externaljournal.OperationAccepted, "op-1", externaljournal.Accepted{CommandID: "c-1", Fingerprint: "fp-1", Runtime: selected.Engine(), InputMessageID: "in-1"})
	mustErr(t, commitExtErr(sess, rev, ExternalTransaction{Records: []externaljournal.Record{accept}}), nil, "accept without input message")
	mustOK(t, commitExtErr(sess, rev, ExternalTransaction{Records: []externaljournal.Record{accept}, Message: uMsg("Revise opening."), Metadata: MessageMetadata{MessageID: "in-1", AgentOperationID: "op-1", AgentCommandID: "c-1"}}))
	extToolStart(t, sess, rev, "op-1", "tool-1", "ask", `{"questions":[{"id":"tone","prompt":"private-question-token"}]}`)
	_, err := sess.SetRuntimeConfig(native, rev)
	mustErr(t, err, externaljournal.ErrBusy, "switch runtime during pending ask")
	mustErr(t, commitExtErr(sess, rev, ExternalTransaction{Records: []externaljournal.Record{makeRec(externaljournal.OperationClosed, "op-1", externaljournal.Closed{Status: externaljournal.Completed, MessageID: "out-1"})}, Message: aMsg("Premature"), Metadata: MessageMetadata{MessageID: "out-1"}}), nil, "complete while tool unsettled")
	extClose(t, sess, rev, "op-1", externaljournal.Closed{Status: externaljournal.Interrupted}, "")

	store, sess = closeReopen(t, store, dir, "external-writing")
	withExt(t, sess, func(state ExternalState) {
		op := state.Projection.Operations["op-1"]
		check(t, op != nil && op.Status == externaljournal.Interrupted && op.Tools["tool-1"].Finished == nil &&
			bytes.Contains(must(state.Read(op.Tools["tool-1"].Started))(t).Data, []byte("private-question-token")), "pending ask lost: %#v", op)
	})

	answer := makeRec(externaljournal.ToolFinished, "op-1", externaljournal.FinishedTool{ExecutionID: "tool-1", Success: true, Result: `{"schema":"ask.result.v1","id":"ask-tool-1","status":"answered","answers":[{"question_id":"tone","custom_input":"Restrained"}]}`})
	mustOK(t, commitExtErr(sess, rev, ExternalTransaction{Records: []externaljournal.Record{answer}}))
	extAccept(t, sess, rev, selected.Engine(), "op-2", "c-2", "in-2", "Continue.", func(a *externaljournal.Accepted) { a.ContinuesOperationID = "op-1" })
	extClose(t, sess, rev, "op-2", externaljournal.Closed{Status: externaljournal.Completed, MessageID: "out-2", AgentKind: config.AgentKindIDE, Usage: &agentschema.TokenUsage{PromptTokens: 200, CompletionTokens: 50, TotalTokens: 250}}, "Final text.")
	_ = must(sess.SetRuntimeConfig(native, rev))(t)

	_, sess = closeReopen(t, store, dir, "external-writing")
	usageRows := 0
	for _, e := range sess.History() {
		if e.Role == "token_usage" {
			usageRows++
			check(t, e.TotalTokens == 250 && e.ModelCalls == 0, "invalid restored usage: %+v", e)
		}
	}
	check(t, usageRows == 1, "restored %d usage rows", usageRows)
	mustErr(t, commitExtErr(sess, rev, ExternalTransaction{Records: []externaljournal.Record{answer}}), conversationconfig.ErrRevisionConflict, "stale result across config boundary")
	mustOK(t, appendReleasedClearMarker(sess))
	withExt(t, sess, func(state ExternalState) {
		check(t, len(state.Projection.Operations) == 0, "clear left old operations active")
	})
	askEntry := historyByID(t, sess)["ask-tool-1"]
	check(t, askEntry.Ask != nil && askEntry.Ask.Status == AskAnswered && strings.Contains(askEntry.Result, "Restrained"), "paged history lost external ask answer after clear: %+v", askEntry)
}

func TestExternalContextCursorCheckpointAndScan(t *testing.T) {
	t.Run("cursor_checkpoint_and_rebuild", func(t *testing.T) {
		dir := t.TempDir()
		store, sel := newTestStore(t, dir), testCodexConfig(config.AgentKindIDE, "fixture")
		sess := must(store.GetOrCreateWithRuntimeConfig("cursor", sel))(t)
		readCursor := func(s *Session) (c conversationjournal.Cursor) {
			withExt(t, s, func(st ExternalState) { c = st.ContextCursor })
			return c
		}
		check(t, readCursor(sess) == 0, "initial ContextCursor must be 0")
		extAccept(t, sess, 1, sel.Engine(), "op-1", "c1", "in-1", "Hello")
		afterInput := readCursor(sess)

		startRec := must(externaljournal.NewRecord(externaljournal.ToolStarted, "op-1", 1, externaljournal.StartedTool{ExecutionID: "ask-1", Tool: "ask", Recovery: externaljournal.ReadOnly, Arguments: json.RawMessage(`{"questions":[{"id":"q1","prompt":"Tone?"}]}`)}))(t)
		intRec := must(externaljournal.NewRecord(externaljournal.OperationClosed, "op-1", 1, externaljournal.Closed{Status: externaljournal.Interrupted}))(t)
		mustOK(t, commitExtErr(sess, 1, ExternalTransaction{Records: []externaljournal.Record{startRec, intRec}}))
		appendDisplays(t, sess, DisplayEvent{ID: "u-1", Role: "token_usage", TotalTokens: 42})
		setCap(t, sess, agentsession.Key{Namespace: "denova.writing.writing", ID: "cursor"}, map[string]json.RawMessage{"denova.external.control.v1": json.RawMessage(`{"phase":"running"}`)})
		check(t, afterInput > 0 && readCursor(sess) == afterInput, "cursor moved unexpectedly")

		extToolFinish(t, sess, 1, "op-1", "ask-1", `{"schema":"ask.result.v1","id":"ask-ask-1","status":"answered","answers":[{"question_id":"q1","custom_input":"Calm"}]}`, nil)
		afterAsk := readCursor(sess)
		commitExt(t, sess, 1, externaljournal.ContextCheckpoint, "", externaljournal.Checkpoint{
			Version: 2, Summary: "Condensed", SourceStart: uint64(afterInput), SourceEnd: uint64(afterAsk), SourceHash: "hash-1", Runtime: config.RuntimeAntigravity, EngineVersion: "test-v1",
		}, nil, MessageMetadata{})
		afterCkpt := readCursor(sess)
		check(t, afterAsk > afterInput && afterCkpt > afterAsk, "cursor did not advance")

		_, reloaded := closeReopen(t, store, dir, "cursor")
		withExt(t, reloaded, func(st ExternalState) {
			check(t, st.ContextCursor == afterCkpt && st.Projection.Checkpoint != nil, "rebuilt checkpoint/cursor mismatch: %d", st.ContextCursor)
		})
	})

	t.Run("scan_isolation_and_clear_enforcement", func(t *testing.T) {
		dir := t.TempDir()
		store, sess := openTestSession(t, dir, "history")
		const total = 225
		for i := range total {
			m := uMsg(fmt.Sprintf("canonical-%03d", i))
			if i == 0 {
				m.ReasoningContent, m.ToolCallID = "private reasoning", "private-call"
			}
			appendMsgs(t, sess, m)
		}
		var captured ExternalContextSource
		withExt(t, sess, func(st ExternalState) { captured = st.ContextSource })

		appendMsgs(t, sess, uMsg("post-capture"))
		call := agentschema.AssistantMessage("Checking.", []agentschema.ToolCall{testToolCall("priv-id", "read", `{}`)})
		call.ReasoningContent = "private tool reasoning"
		_ = must(sess.CommitContextBatch(t.Context(), sess.ContextCursor(), commitID("b1", "bo1"), 0, []*agentschema.Message{call, tMsg("priv-id", "read", "Batch observation.")}, nil))(t)
		_, reloaded := closeReopen(t, store, dir, "history")
		scan := func(ctx context.Context, src *ExternalContextSource) (out []*agentschema.Message, err error) {
			return out, reloaded.ReadExternal(ctx, func(st ExternalState) error {
				use := st.ContextSource
				if src != nil {
					use = *src
				}
				return st.ScanContext(use, func(rec ExternalContextRecord) error {
					if rec.Message != nil {
						out = append(out, rec.Message)
					}
					return nil
				})
			})
		}

		got := must(scan(t.Context(), &captured))(t)
		full := must(scan(t.Context(), nil))(t)
		check(t, len(got) == total && got[0].ReasoningContent == "" && got[0].ToolCallID == "" &&
			len(full) == total+3 && full[len(full)-1].Content == "Batch observation." && len(full[len(full)-2].ToolCalls) == 0, "scan mismatch")
		cancelled, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := scan(cancelled, &captured)
		mustErr(t, err, context.Canceled, "cancelled scan")
		foreign := captured
		foreign.incarnation = "other"
		_, err = scan(t.Context(), &foreign)
		mustErr(t, err, ErrContextRevisionConflict, "foreign incarnation")

		for _, clearAt := range []int{1, 70} {
			d := t.TempDir()
			_, h1 := openTestSession(t, d, "h")
			for i := range 70 {
				appendMsgs(t, h1, uMsg(fmt.Sprintf("m-%d", i)))
			}
			_, h2 := reopenTestSession(t, d, "h")
			visited := 0
			mustErr(t, h1.ReadExternal(t.Context(), func(st ExternalState) error {
				return st.ScanContext(st.ContextSource, func(rec ExternalContextRecord) error {
					if rec.Message != nil {
						if visited++; visited == clearAt {
							return appendReleasedClearMarker(h2)
						}
					}
					return nil
				})
			}), ErrContextRevisionConflict, fmt.Sprintf("mid-scan clear at %d", clearAt))
		}

		mustOK(t, appendReleasedClearMarker(reloaded))
		cleared, err := scan(t.Context(), &captured)
		check(t, len(cleared) == 0, "cleared source revived: %d", len(cleared))
		mustErr(t, err, ErrContextRevisionConflict, "cleared source scan")
		appendMsgs(t, reloaded, uMsg("After clear."))
		got = must(scan(t.Context(), nil))(t)
		check(t, len(got) == 1 && got[0].Content == "After clear.", "post-clear scan = %+v", got)
	})
}
