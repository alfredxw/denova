package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"denova/config"
	agentcontext "denova/internal/agents/context"
	"denova/internal/agents/conversationconfig"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/sessionjournal"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const testPNGDataURL = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAACklEQVR4nGMAAQAABQABDQottAAAAABJRU5ErkJggg=="

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
func mustOK(t *testing.T, err error) { t.Helper(); check(t, err == nil, "%v", err) }
func must[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}
func mustErr(t *testing.T, err, target error, label string) {
	t.Helper()
	check(t, (target == nil && err != nil) || (target != nil && errors.Is(err, target)), "%s: err = %v, want %v", label, err, target)
}
func writeFile(t *testing.T, path, body string) {
	t.Helper()
	mustOK(t, os.WriteFile(path, []byte(body), 0o600))
}
func newTestStore(t *testing.T, dir string) *Store {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	store := must(NewStore(dir))(t)
	t.Cleanup(func() { _ = store.Close() })
	return store
}
func openTestSession(t *testing.T, dir, id string) (*Store, *Session) {
	t.Helper()
	s := newTestStore(t, dir)
	return s, must(s.GetOrCreate(id))(t)
}
func reopenTestSession(t *testing.T, dir, id string) (*Store, *Session) {
	t.Helper()
	s := newTestStore(t, dir)
	return s, must(s.Get(id))(t)
}
func closeReopen(t *testing.T, store *Store, dir, id string) (*Store, *Session) {
	t.Helper()
	mustOK(t, store.Close())
	return reopenTestSession(t, dir, id)
}
func appendMsgs(t *testing.T, sess *Session, msgs ...*agentschema.Message) {
	t.Helper()
	for _, m := range msgs {
		mustOK(t, sess.Append(m))
	}
}
func appendDisplays(t *testing.T, sess *Session, evs ...DisplayEvent) {
	t.Helper()
	for _, ev := range evs {
		mustOK(t, sess.AppendDisplayEvent(ev))
	}
}
func uMsg(s string) *agentschema.Message { return agentschema.UserMessage(s) }
func aMsg(s string) *agentschema.Message { return agentschema.AssistantMessage(s, nil) }
func tMsg(callID, name, text string) *agentschema.Message {
	return agentschema.ToolMessage(agentschema.TextToolResult(text), callID, agentschema.WithToolName(name))
}
func testToolCall(id, name, args string) agentschema.ToolCall {
	return agentschema.ToolCall{ID: id, Type: "function", Function: agentschema.FunctionCall{Name: name, Arguments: args}}
}
func testRuntimeConfig(kind string) conversationconfig.Config {
	return conversationconfig.Config{AgentKind: kind, ProfileID: "default", ThinkingLevel: "medium", ApprovalMode: config.AgentApprovalWrite}
}
func testCodexConfig(kind, model string) conversationconfig.Config {
	cfg := testRuntimeConfig(kind)
	cfg.Runtime = &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: model}}
	return cfg
}
func mustMarshalJSON(t *testing.T, v any) string { t.Helper(); return string(must(json.Marshal(v))(t)) }
func appendMeta(t *testing.T, sess *Session, msg *agentschema.Message, id, runID string) {
	t.Helper()
	mustOK(t, sess.AppendWithMetadata(msg, MessageMetadata{MessageID: id, RunID: runID}))
}
func readCanon(t *testing.T, sess *Session) []*agentschema.Message {
	t.Helper()
	return must(sess.ReadCanonicalMessages(context.Background()))(t)
}
func historyByID(t *testing.T, sess *Session) map[string]HistoryEntry {
	t.Helper()
	out := map[string]HistoryEntry{}
	for _, e := range sess.History() {
		if e.ID != "" {
			out[e.ID] = e
		}
	}
	return out
}
func withExt(t *testing.T, sess *Session, fn func(ExternalState)) {
	t.Helper()
	mustOK(t, sess.ReadExternal(context.Background(), func(st ExternalState) error { fn(st); return nil }))
}
func setCap(t *testing.T, sess *Session, key agentsession.Key, caps map[string]json.RawMessage) {
	t.Helper()
	mustOK(t, sess.UpdateCapabilities(context.Background(), key, "", func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error) {
		return caps, nil
	}))
}
func assertCap(t *testing.T, sess *Session, key agentsession.Key, name string, want json.RawMessage) {
	t.Helper()
	got, ok, err := sess.LoadCapability(context.Background(), key, name)
	check(t, err == nil && ok && bytes.Equal(got, want), "cap %s = %s ok=%t err=%v", name, got, ok, err)
}
func toolArtifactMsg(callID, toolName, content string, art agentschema.ToolArtifactRef, receiptOutcome string) *agentschema.Message {
	res := agentschema.TextToolResult(content)
	res.ContextHints = &agentschema.ToolResultContextHints{Recovery: agentschema.ToolResultRecoveryHint{Kind: agentschema.ToolResultRecoveryArtifact, ArtifactPath: art.ReadablePath}}
	res.Artifacts = []agentschema.ToolArtifactRef{art}
	if receiptOutcome != "" {
		res.ResultRetention, res.ProtectedReceipt = agentschema.ToolResultProtected, &agentschema.ToolResultProtectedReceipt{Outcome: receiptOutcome}
	}
	return agentschema.ToolMessage(res, callID, agentschema.WithToolName(toolName))
}
func recordAsk(t *testing.T, sess *Session, id, status, runID string, qs []AskQuestion, answers []AskAnswerResult) {
	t.Helper()
	schema, now := "ask.pending.v1", time.Now().UTC()
	var resolved *time.Time
	if status != AskPending {
		schema, resolved = "ask.result.v1", &now
	}
	mustOK(t, sess.RecordDisplayAsk(DisplayEvent{ID: id, Role: "ask", Status: status, RunID: runID, Ask: &AskInteraction{Schema: schema, ID: id, Status: status, Questions: qs, Answers: answers, ResolvedAt: resolved}}))
}
func commitExtErr(sess *Session, rev uint64, tx ExternalTransaction) error {
	return sess.UpdateExternal(context.Background(), rev, func(ExternalState) (ExternalTransaction, error) { return tx, nil })
}
func commitExt(t *testing.T, sess *Session, rev uint64, kind externaljournal.Kind, opID string, data any, msg *agentschema.Message, meta MessageMetadata) {
	t.Helper()
	rec := must(externaljournal.NewRecord(kind, opID, rev, data))(t)
	mustOK(t, commitExtErr(sess, rev, ExternalTransaction{Records: []externaljournal.Record{rec}, Message: msg, Metadata: meta}))
}
func extAccept(t *testing.T, sess *Session, rev uint64, eng config.RuntimeSelection, opID, cmdID, msgID, text string, extra ...func(*externaljournal.Accepted)) {
	t.Helper()
	a := externaljournal.Accepted{CommandID: cmdID, Fingerprint: "fp-" + opID, Runtime: eng, InputMessageID: msgID}
	for _, fn := range extra {
		fn(&a)
	}
	commitExt(t, sess, rev, externaljournal.OperationAccepted, opID, a, uMsg(text), MessageMetadata{MessageID: msgID, RunID: opID, AgentOperationID: opID, AgentCommandID: cmdID})
}
func extClose(t *testing.T, sess *Session, rev uint64, opID string, c externaljournal.Closed, text string) {
	t.Helper()
	var msg *agentschema.Message
	var meta MessageMetadata
	if c.MessageID != "" {
		msg, meta = aMsg(text), MessageMetadata{MessageID: c.MessageID, RunID: opID, AgentKind: c.AgentKind}
	}
	commitExt(t, sess, rev, externaljournal.OperationClosed, opID, c, msg, meta)
}
func writeTestJSONL(t *testing.T, path, rawTail string, records ...any) {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, r := range records {
		mustOK(t, enc.Encode(r))
	}
	buf.WriteString(rawTail)
	mustOK(t, os.WriteFile(path, buf.Bytes(), 0o600))
}
func appendReleasedClearMarker(sess *Session) error {
	ctx := context.Background()
	return sess.withSessionWriteTx(ctx, func(conn *sql.Conn, h *sessionHeaderRow) (bool, error) {
		now := time.Now().UTC()
		h.ContextRevision++
		clearSeq, err := insertClearEntryTx(ctx, conn, sess.ID, clearEntryPayload{CreatedAt: now, ContextRevision: h.ContextRevision}, now)
		if err != nil {
			return false, err
		}
		h.ClearAfterSeq, h.UpdatedAt = clearSeq, now
		return true, nil
	})
}
func appendSegmentedHistoryRun(t *testing.T, sess *Session, runID string, displaysPerRun int) {
	t.Helper()
	now := time.Now().UTC()
	appendMeta(t, sess, uMsg("user-"+runID), "", runID)
	for i := range max(0, displaysPerRun-1) {
		role, content, phase := "thinking", fmt.Sprintf("think-%02d-%s", i, runID), ""
		if i%2 == 1 {
			role, content, phase = "assistant", fmt.Sprintf("answer-%02d-%s", i, runID), DisplayPhaseProgress
		}
		appendDisplays(t, sess, DisplayEvent{ID: fmt.Sprintf("%s-d-%02d", runID, i), Role: role, DisplayPhase: phase, Content: content, RunID: runID, CreatedAt: now})
	}
	asst := aMsg("final-" + runID)
	asst.ReasoningContent = "final-think-" + runID
	mustOK(t, sess.AppendWithMetadata(asst, MessageMetadata{RunID: runID, DisplayPhase: DisplayPhaseFinal}))
}
func readAllHistoryPages(t *testing.T, sess *Session, limit int, fn func(HistoryPage)) (all []HistoryEntry, pages int) {
	t.Helper()
	for before := -1; ; {
		page := must(sess.ReadHistoryPage(t.Context(), before, limit))(t)
		pages++
		if fn != nil {
			fn(page)
		}
		all = append(append([]HistoryEntry(nil), page.Entries...), all...)
		if !page.HasMore {
			return all, pages
		}
		check(t, before < 0 || page.NextBefore < before, "pagination did not advance")
		before = page.NextBefore
	}
}

func TestStoreMessagesWireMetadataDisplayAndClear(t *testing.T) {
	t.Run("wire_roundtrip_and_display_content_isolation", func(t *testing.T) {
		dir := t.TempDir()
		_, sess := openTestSession(t, dir, "message-wire")
		callIndex, tc := 2, testToolCall("call-1", "read", `{"path":"chapter.md"}`)
		tc.Index, tc.Extra = &callIndex, map[string]any{"provider": "test"}
		want := &agentschema.Message{
			Role: agentschema.Assistant, Content: "result", Name: "writer", ToolCallID: "parent-call", ToolName: "task", ReasoningContent: "bounded reasoning",
			MultiContent: []json.RawMessage{json.RawMessage(`{"type":"text","text":"multi"}`)}, UserInputMultiContent: []json.RawMessage{json.RawMessage(`{"type":"input_text","text":"input"}`)},
			AssistantGenMultiContent: []json.RawMessage{json.RawMessage(`{"type":"output_text","text":"output"}`)},
			ToolCalls:                []agentschema.ToolCall{tc}, Extra: map[string]any{"request_id": "req-1", "cached": true},
			ResponseMeta: &agentschema.ResponseMeta{
				FinishReason: "tool_calls",
				Usage:        &agentschema.TokenUsage{PromptTokens: 10, PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 4}, CompletionTokens: 5, TotalTokens: 15, CompletionTokensDetails: agentschema.CompletionTokensDetails{ReasoningTokens: 2}},
				LogProbs:     &agentschema.LogProbs{Content: []agentschema.LogProb{{Token: "x", LogProb: -0.1, Bytes: []int64{120}, TopLogProbs: []agentschema.TopLogProb{{Token: "y", LogProb: -0.2}}}}},
			},
		}
		mustOK(t, sess.AppendWithMetadata(want, MessageMetadata{RunID: "run-1", AgentKind: "ide", AgentName: "DenovaAgent", RootAgentName: "DenovaAgent", RunPath: []string{"DenovaAgent"}}))
		mustOK(t, sess.AppendWithMetadata(uMsg("/cfg\n\nUpdate preset."), MessageMetadata{
			DisplayContent: "Update preset.",
			UserReferences: []agentcontext.UserReference{{Kind: "file", Label: "chapters/ch01.md"}, {Kind: "review_comment", ID: "c-1", Label: "setting/progress.md", Detail: "add hook"}},
		}))
		_, reloaded := reopenTestSession(t, dir, "message-wire")
		got, hist := reloaded.GetMessages(), reloaded.History()
		check(t, len(got) == 2 && reflect.DeepEqual(got[0], want) && got[1].Content == "/cfg\n\nUpdate preset." &&
			len(hist) == 2 && hist[0].RunID == "run-1" && hist[0].AgentKind == "ide" && len(hist[0].RunPath) == 1 &&
			hist[1].Content == "Update preset." && len(hist[1].UserReferences) == 2 && hist[1].UserReferences[1].Detail == "add hook", "wire/history mismatch")
	})

	t.Run("display_events_context_messages_usage_cap_and_ask", func(t *testing.T) {
		dir := t.TempDir()
		_, sess := openTestSession(t, dir, "default")
		pres := agenttool.ToolPresentation{Call: agenttool.ToolPresentationSearch, Result: agenttool.ToolPresentationInteractiveMedia}
		largeArgs := `{"path":"chapters/ch01.md","content":"` + strings.Repeat("body", 16*1024) + `tail"}`
		appendMsgs(t, sess, uMsg("plan next chapter"))
		appendDisplays(t, sess,
			DisplayEvent{Role: "thinking", Content: "analyze motivation"},
			DisplayEvent{ID: "call-1", Role: "tool_call", Name: "read", Content: "read", Args: largeArgs, Status: "running", Result: "chapter text", RunID: "run-1", ToolPresentation: &pres},
			DisplayEvent{ID: "call-2", Role: "tool_call", Name: "bash", Content: "bash", Status: "running", RunID: "run-2"},
			DisplayEvent{ID: "sub-1", Role: "assistant", Content: "subagent prose", RunID: "run-1", AgentName: "researcher", RootAgentName: "DenovaAgent", RunPath: []string{"DenovaAgent", "researcher"}, SubAgent: true, SubAgentSessionID: "sub-1", SubAgentType: "researcher"},
			DisplayEvent{ID: "seg-1", Role: "assistant", Content: "Part 1.", RunID: "run-seg"},
			DisplayEvent{ID: "run-1", Role: "execution_summary", RunID: "run-1", RunStartedAt: "2026-07-08T12:00:00Z", RunFinishedAt: "2026-07-08T12:01:01Z", DurationMS: 61_000, RunStatus: "aborted"},
		)
		appendMeta(t, sess, aMsg("Part 1. Part 2."), "", "run-seg")
		mustOK(t, sess.AppendContextMessages(agentschema.AssistantMessage("", []agentschema.ToolCall{testToolCall("call-1", "read", `{}`)}), tMsg("call-1", "read", "hidden tool result")))
		usageEv := DisplayEvent{
			Role: "token_usage", Content: "usage", AgentKind: "ide", PromptTokens: 2000, CachedPromptTokens: 1000, UncachedPromptTokens: 1000, CacheHitRate: 0.5, CompletionTokens: 300, ReasoningTokens: 40, TotalTokens: 2300, ModelCalls: 2, GeneratedBytes: 128,
			UsageCalls: []TokenUsageCall{{Index: 1, PromptTokens: 800, CachedPromptTokens: 400, UncachedPromptTokens: 400, CacheHitRate: 0.5, TotalTokens: 920}, {Index: 2, PromptTokens: 1200, CachedPromptTokens: 600, UncachedPromptTokens: 600, CacheHitRate: 0.5, TotalTokens: 1380}},
		}
		for i := 1; i <= 12; i++ {
			id := fmt.Sprintf("ide-run-%02d", i)
			if i == 12 {
				id = "run-1"
			}
			usageEv.ID, usageEv.RunID = id, id
			appendDisplays(t, sess, usageEv)
		}
		for i := 1; i <= 3; i++ {
			id := fmt.Sprintf("cfg-%02d", i)
			appendDisplays(t, sess, DisplayEvent{ID: id, Role: "token_usage", RunID: id, AgentKind: "config_manager", TotalTokens: i})
		}
		qs := []AskQuestion{{ID: "q1", Question: "Tone?", Options: []AskOption{{ID: "dark", Label: "Dark"}}}}
		recordAsk(t, sess, "ask-1", AskPending, "run-1", qs, nil)
		recordAsk(t, sess, "ask-1", AskAnswered, "run-1", qs, []AskAnswerResult{{QuestionID: "q1", Question: "Tone?", SelectedOptions: []AskSelectedOption{{ID: "dark", Label: "Dark"}}}})

		_, reloaded := reopenTestSession(t, dir, "default")
		eff := reloaded.GetEffectiveMessages()
		byID, usageByKind := historyByID(t, reloaded), map[string]int{}
		for _, e := range reloaded.History() {
			if e.Role == "token_usage" {
				usageByKind[e.AgentKind]++
			}
		}
		c1 := byID["call-1"]
		check(t, len(eff) == 4 && eff[2].Role == agentschema.Assistant && eff[3].Content == "hidden tool result" && reloaded.MessageCount() == 2 &&
			usageByKind["ide"] == 10 && usageByKind["config_manager"] == 3 &&
			c1.Status == "success" && c1.Args == largeArgs && c1.ToolPresentation != nil && c1.ToolPresentation.Result == agenttool.ToolPresentationInteractiveMedia &&
			byID["call-2"].Status == "running" && byID["sub-1"].SubAgent && byID["sub-1"].SubAgentType == "researcher" && byID["sub-1"].Content == "subagent prose" &&
			byID["seg-1"].Content == "Part 1." && byID["ask-1"].Ask != nil && byID["ask-1"].Ask.Status == AskAnswered && len(byID["ask-1"].Ask.Answers) == 1 &&
			byID["run-1"].Role == "token_usage" && byID["run-1"].PromptTokens == 2000 && len(byID["run-1"].UsageCalls) == 2 && byID["run-1"].UsageCalls[1].UncachedPromptTokens == 600, "restored display mismatch")
	})

	t.Run("released_clear_and_bare_legacy_jsonl", func(t *testing.T) {
		dir := t.TempDir()
		store, sess := openTestSession(t, dir, "default")
		appendMsgs(t, sess, uMsg("before-u"), aMsg("before-a"))
		mustOK(t, appendReleasedClearMarker(sess))
		appendMsgs(t, sess, uMsg("after-u"))
		_, reloaded := closeReopen(t, store, dir, "default")
		check(t, len(reloaded.GetMessages()) == 3 && len(reloaded.GetEffectiveMessages()) == 1 && reloaded.GetEffectiveMessages()[0].Content == "after-u" &&
			len(reloaded.History()) == 4 && reloaded.History()[2].Type == "clear", "clear mismatch")

		legacyDir := t.TempDir()
		writeTestJSONL(t, filepath.Join(legacyDir, "legacy.jsonl"), "", map[string]any{"type": "session", "id": "legacy", "created_at": "2026-01-01T00:00:00Z"}, uMsg("legacy question"), aMsg("legacy answer"))
		_, legacySess := reopenTestSession(t, legacyDir, "legacy")
		h := legacySess.History()
		check(t, len(legacySess.GetEffectiveMessages()) == 2 && legacySess.Title() == "legacy question" && len(h) == 2 && !h[0].CreatedAt.IsZero() && h[1].CreatedAt.After(h[0].CreatedAt), "legacy mismatch: %#v", h)
	})
}

func TestStoreLifecycleCacheInterruptionRuntimeConfigAndPortability(t *testing.T) {
	t.Run("multi_session_active_list_delete_prefix_lru_and_deleted_handle", func(t *testing.T) {
		dir := t.TempDir()
		store, first := openTestSession(t, dir, "default")
		appendMsgs(t, first, uMsg("session A"))
		mustErr(t, store.Delete("default"), ErrOnlySession, "delete only session")
		second := must(store.Create("session B"))(t)
		appendMsgs(t, second, uMsg("session B"))
		mustOK(t, second.AppendContextMessage(tMsg("t1", "", "hidden")))
		mustOK(t, store.SetActiveID(second.ID))
		mustOK(t, store.Close())

		reloaded := newTestStore(t, dir)
		metas := must(reloaded.List(second.ID))(t)
		check(t, len(metas) == 2 && metas[0].Active && metas[0].MessageCount == 1 && len(reloaded.cache) == 0 && must(reloaded.ActiveID())(t) == second.ID, "cold List/ActiveID: %#v", metas)
		active := must(reloaded.GetOrCreate(second.ID))(t)
		check(t, active.ID == second.ID && active.GetMessages()[0].Content == "session B" && len(reloaded.cache) == 1, "active restore failed")

		s1 := must(reloaded.GetOrCreate("interactive-story-st_001-main"))(t)
		_ = must(reloaded.GetOrCreate("interactive-story-st_002-main"))(t)
		mustOK(t, reloaded.DeleteByPrefix("interactive-story-st_001-"))
		_, getErr := reloaded.Get("interactive-story-st_001-main")
		mustErr(t, getErr, nil, "prefix-deleted get")
		recreated := must(reloaded.GetOrCreate("interactive-story-st_001-main"))(t)
		mustErr(t, s1.Append(uMsg("stale")), ErrSessionClosed, "stale handle append")
		b, c := must(AgentInstanceSession(reloaded, config.AgentKindImage, ""))(t), must(AgentInstanceSession(reloaded, config.AgentKindImage, "concept-artist"))(t)
		check(t, len(recreated.GetEffectiveMessages()) == 0 && b.ID == "image-agent" && c.ID == "image-agent-concept-artist", "prefix/agent journal mismatch")

		lruStore, evicted := openTestSession(t, "", "resident-000")
		for i := 1; i <= maxResidentSessions; i++ {
			_ = must(lruStore.GetOrCreate(fmt.Sprintf("resident-%03d", i)))(t)
		}
		check(t, len(lruStore.cache) == maxResidentSessions && lruStore.cache[evicted.ID] == nil, "LRU eviction failed")
		appendMsgs(t, evicted, uMsg("still valid"))
		msgs := must(lruStore.Get(evicted.ID))(t).GetMessages()
		check(t, len(msgs) == 1 && msgs[0].Content == "still valid", "evicted handle write lost: %#v", msgs)
		mustOK(t, evicted.Close())
	})

	t.Run("interruption_supersede_and_resolve", func(t *testing.T) {
		dir := t.TempDir()
		_, sess := openTestSession(t, dir, "intr")
		mustOK(t, sess.MarkInterrupted("first", "partial-1", "runner error"))
		first := sess.PendingInterruption()
		mustOK(t, sess.MarkInterrupted("second", "partial-2", "user_requested"))
		latest := sess.PendingInterruption()
		check(t, first != nil && first.UserMessage == "first" && first.Reason == "runner error" && latest != nil && latest.ID != first.ID && latest.UserMessage == "second", "interruption mismatch")
		mustOK(t, sess.ResolveInterruption(latest.ID))
		_, cold := reopenTestSession(t, dir, "intr")
		check(t, cold.PendingInterruption() == nil, "resolved interruption resurfaced")
	})

	t.Run("runtime_config_cas_immutability_legacy_init_and_cross_handle", func(t *testing.T) {
		dir := t.TempDir()
		store, seed := newTestStore(t, dir), testRuntimeConfig(config.AgentKindIDE)
		sess := must(store.CreateWithRuntimeConfig("Configured", seed))(t)
		initial, ok := sess.RuntimeConfig()
		next := seed
		next.ThinkingLevel, next.ApprovalMode = "high", config.AgentApprovalFullAccess
		saved := must(sess.SetRuntimeConfig(next, initial.Revision))(t)
		check(t, ok && initial.Revision == 1 && initial.Config == seed && saved.Revision == 2 && saved.Config == next, "config save mismatch")
		switched, wrongKind := next, next
		switched.CustomAgentID, wrongKind.AgentKind = "focused-editor", config.AgentKindGeneral
		for _, tc := range []struct {
			label string
			fn    func() error
			want  error
		}{
			{"stale CAS", func() error { _, err := sess.SetRuntimeConfig(seed, initial.Revision); return err }, conversationconfig.ErrRevisionConflict},
			{"custom agent switch", func() error { _, err := sess.SetRuntimeConfig(switched, saved.Revision); return err }, nil},
			{"agent kind change", func() error { _, err := sess.SetRuntimeConfig(wrongKind, saved.Revision); return err }, nil},
			{"ensure mismatched kind", func() error { _, err := sess.EnsureRuntimeConfig(wrongKind); return err }, nil},
		} {
			mustErr(t, tc.fn(), tc.want, tc.label)
		}
		otherStore, other := reopenTestSession(t, dir, sess.ID)
		final := next
		final.ApprovalMode = config.AgentApprovalAsk
		refreshed := must(other.SetRuntimeConfig(final, saved.Revision))(t)
		got, ok := sess.RuntimeConfig()
		legacy := must(store.Create("Legacy"))(t)
		initSnap := must(legacy.EnsureRuntimeConfig(seed))(t)
		mustOK(t, errors.Join(store.Close(), otherStore.Close()))
		_, restoredLegacy := reopenTestSession(t, dir, legacy.ID)
		snap, ok2 := restoredLegacy.RuntimeConfig()
		check(t, ok && got == refreshed && ok2 && snap == initSnap, "cross-handle/legacy config mismatch")
	})

	t.Run("wal_checkpoint_single_file_portability", func(t *testing.T) {
		dir := t.TempDir()
		store := must(NewStore(dir))(t)
		sess := must(store.Create("Portable"))(t)
		appendMsgs(t, sess, uMsg("Remember this after copy."))
		key, goalJSON := agentsession.Key{Namespace: "denova.writing.writing", ID: "proj:" + sess.ID}, json.RawMessage(`{"objective":"Stay portable"}`)
		setCap(t, sess, key, map[string]json.RawMessage{"agent.goal": goalJSON})
		mustOK(t, store.Close())

		info, err := os.Stat(filepath.Join(dir, "sessions.db-wal"))
		check(t, err != nil || info.Size() == 0, "sessions.db-wal not truncated")
		copiedDir := t.TempDir()
		mustOK(t, os.WriteFile(filepath.Join(copiedDir, "sessions.db"), must(os.ReadFile(filepath.Join(dir, "sessions.db")))(t), 0o600))
		_, gotSess := reopenTestSession(t, copiedDir, sess.ID)
		msgs := gotSess.GetEffectiveMessages()
		check(t, len(msgs) == 1 && msgs[0].Content == "Remember this after copy.", "copied db messages mismatch")
		assertCap(t, gotSess, key, "agent.goal", goalJSON)
	})
}

func TestMigrateV090ToSQLiteBacksUpStripsSourceHashAndIsRetryable(t *testing.T) {
	ctx, dir := context.Background(), filepath.Join(t.TempDir(), "sessions")
	childDir := filepath.Join(dir, "children")
	mustOK(t, os.MkdirAll(childDir, 0o700))
	writeFile(t, filepath.Join(dir, "sessions.db.migrating"), "partial-sqlite")
	writeFile(t, filepath.Join(dir, "active.json"), `{"active_id":"sess-1"}`)
	writeFile(t, filepath.Join(dir, "sess-1.idx.json"), `{"stale":true}`)

	childKey := agentsession.Key{Namespace: "task.researcher", ID: "child-migrated", Attributes: map[string]string{"agent": "researcher"}}
	childHex := fmt.Sprintf("%x", sha256.Sum256([]byte(must(agentsession.CanonicalKey(childKey))(t))))
	writeFile(t, filepath.Join(childDir, childHex+".manifest.json"), mustMarshalJSON(t, map[string]any{"version": 2, "key_sha256": childHex, "key": childKey}))
	writeTestJSONL(t, filepath.Join(childDir, childHex+".jsonl"), "", map[string]any{
		"version": 2, "start": 0, "end": 1,
		"records": []agentsession.Record{{Kind: "turn.started", Version: 1, Data: json.RawMessage(`{"run_id":"child-run","command_id":"child-cmd","at":"2026-09-02T00:00:00Z"}`)}},
	})

	rootKey := agentsession.Key{Namespace: "denova.writing.writing", ID: "proj:sess-1"}
	legacyElisionData := json.RawMessage(`{"capability":"agent.elision","state":{"version":1,"revision":1,"replacements":[{"message_index":1,"source_hash":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}]}}`)
	art := agentschema.ToolArtifactRef{ID: "art-1", Purpose: agentschema.ToolArtifactPurposeCompleteToolOutput, ReadablePath: "sessions/sess-1.jsonl.artifacts/a.txt", ContentType: "text/plain", Complete: true}
	writeTestJSONL(t, filepath.Join(dir, "sess-1.jsonl"), `{"type":"message","message":{"role":"user","content":"trunc`,
		map[string]any{"type": "session", "version": 3, "id": "sess-1", "title": "Migrated Session", "incarnation_id": "inc-v09", "created_at": "2026-09-01T10:00:00Z"},
		map[string]any{"type": "message", "message": uMsg("Before clear"), "created_at": "2026-09-01T10:00:01Z"},
		map[string]any{"type": "clear", "created_at": "2026-09-01T10:00:02Z"},
		map[string]any{"type": "message", "message": uMsg("After clear prompt"), "created_at": "2026-09-01T10:00:03Z"},
		map[string]any{"type": "context_message", "message": toolArtifactMsg("call-1", "read", "tool content", art, ""), "created_at": "2026-09-01T10:00:04Z"},
		map[string]any{"type": "display", "record_id": "d-tool", "id": "d-tool", "role": "tool_call", "name": "read", "args": `{"p":`, "status": "running", "created_at": "2026-09-01T10:00:05Z"},
		map[string]any{"type": "display_patch", "target_record_id": "d-tool", "args_append": `"a.md"}`, "result": "patched-ok", "status": "success", "created_at": "2026-09-01T10:00:06Z"},
		map[string]any{"type": "platform_session", "key": "custom.kv", "value": json.RawMessage(`{"flag":true}`)},
		sessionjournal.Envelope{Type: sessionjournal.RecordType, Key: rootKey, Revision: 1, Kind: "session.capability_set", Version: 1, Data: legacyElisionData},
	)

	store := newTestStore(t, dir)
	for _, f := range []string{"sess-1.jsonl", "active.json", "children"} {
		_ = must(os.Stat(filepath.Join(dir, "sessions.v0.9.0.bak", f)))(t)
	}
	for _, f := range []string{"sess-1.jsonl", "sess-1.idx.json", "active.json", "children", "sessions.db.migrating"} {
		_, err := os.Stat(filepath.Join(dir, f))
		check(t, os.IsNotExist(err), "legacy artifact not cleaned up %s: %v", f, err)
	}
	sess := must(store.Get("sess-1"))(t)
	effective, patched := sess.GetEffectiveMessages(), historyByID(t, sess)["d-tool"]
	kvVal, kvRev, err := sess.PlatformRecord(ctx, "custom.kv")
	elisionRaw, ok, elErr := sess.LoadCapability(ctx, rootKey, agenthistory.ElisionCapability)
	check(t, must(store.ActiveID())(t) == "sess-1" && sess.Title() == "Migrated Session" && len(effective) == 2 && effective[0].Content == "After clear prompt" && effective[1].Role == agentschema.ToolRole &&
		patched.Args == `{"p":"a.md"}` && patched.Result == "patched-ok" && patched.Status == "success" &&
		err == nil && kvRev > 0 && string(kvVal) == `{"flag":true}` && elErr == nil && ok && !bytes.Contains(elisionRaw, []byte("source_hash")), "migration state mismatch")
	var elision agenthistory.ElisionRecord
	mustOK(t, json.Unmarshal(elisionRaw, &elision))
	_, err = elision.Project(effective)
	mustOK(t, err)

	childKeys := must(ListStoreAgentKeys(ctx, dir, "", true))(t)
	check(t, len(childKeys) == 1 && childKeys[0].ID == "child-migrated", "migrated child keys = %#v", childKeys)
	childReader := must(OpenStoreChildAgentReader(ctx, dir, childKeys[0]))(t)
	defer childReader.Close()
	var childRecs []agentsession.Record
	_, err = childReader.Replay(ctx, func(rec agentsession.Record) error { childRecs = append(childRecs, rec); return nil })
	check(t, err == nil && len(childRecs) == 1 && childRecs[0].Kind == "turn.started", "migrated child records = %#v err=%v", childRecs, err)
}

func TestHistoryPagePaginationBoundsAndSearch(t *testing.T) {
	t.Run("migrated_1000_messages_paged_without_omission", func(t *testing.T) {
		dir, body := t.TempDir(), strings.Repeat("正文", 1024)
		recs := make([]any, 1000)
		for i := range recs {
			recs[i] = uMsg(fmt.Sprintf("msg-%04d-%s", i, body))
		}
		writeTestJSONL(t, filepath.Join(dir, "long-session.jsonl"), "", recs...)
		store, _ := reopenTestSession(t, dir, "long-session")
		_, reopened := closeReopen(t, store, dir, "long-session")
		entries, _ := readAllHistoryPages(t, reopened, 73, nil)
		seen := make(map[string]bool, 1000)
		for _, e := range entries {
			parts := strings.SplitN(e.Content, "-", 3)
			check(t, len(parts) >= 2 && !seen[parts[1]], "duplicate or malformed: %q", e.Content)
			seen[parts[1]] = true
		}
		appendMsgs(t, reopened, uMsg("msg-1000"))
		check(t, len(seen) == 1000 && reopened.MessageCount() == 1001, "paged=%d count=%d", len(seen), reopened.MessageCount())
	})

	t.Run("single_long_run_and_sparse_anchor_turns", func(t *testing.T) {
		dir := t.TempDir()
		store, single := openTestSession(t, dir, "single-long")
		appendSegmentedHistoryRun(t, single, "long", 138)
		page := must(single.ReadHistoryPage(t.Context(), -1, 100))(t)
		check(t, page.Total == 139 && len(page.Entries) == 139 && page.Entries[0].Role == "user" && !page.HasMore, "single long run split: %+v", page)

		seg := must(store.GetOrCreate("segmented"))(t)
		for i := range 13 {
			appendSegmentedHistoryRun(t, seg, fmt.Sprintf("run-%03d", i), 19)
		}
		appendSegmentedHistoryRun(t, must(store.GetOrCreate("segmented-long"))(t), "big", 700)
		reopened, segRe := closeReopen(t, store, dir, "segmented")
		all, _ := readAllHistoryPages(t, segRe, 37, func(p HistoryPage) {
			check(t, len(p.Entries) == 0 || p.Entries[0].Role == "user", "page split a turn")
		})
		longReopened := must(reopened.Get("segmented-long"))(t)
		got, _ := readAllHistoryPages(t, longReopened, 37, nil)
		full := must(longReopened.ReadHistoryPage(t.Context(), -1, 800))(t)
		check(t, len(all) == 260 && all[19].DisplayPhase == DisplayPhaseFinal && len(got) == 701 && reflect.DeepEqual(got, full.Entries), "segmented paging mismatch")
	})

	for _, tc := range []struct {
		name         string
		count, bytes int
		latePatch    bool
	}{
		{"late_patch_1024", 1024, 2048, true}, {"byte_budget_80x128k", 80, 128 << 10, false}, {"row_budget_600", 600, 20, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, body := t.TempDir(), strings.Repeat("x", tc.bytes)
			recs := make([]any, 0, tc.count+2)
			recs = append(recs, map[string]string{"role": "user", "content": "Read all"})
			for i := range tc.count {
				recs = append(recs, map[string]any{"type": entryKindDisplay, "record_id": fmt.Sprint(i), "id": fmt.Sprint(i), "role": "tool_call", "name": "read", "args": `{}`, "result": body, "status": "success", "run_id": "r1"})
			}
			if tc.latePatch {
				recs = append(recs, map[string]any{"type": "display_patch", "target_record_id": "0", "result": "late result", "args_append": " complete"})
			}
			writeTestJSONL(t, filepath.Join(dir, "tools.jsonl"), "", recs...)
			_, sess := reopenTestSession(t, dir, "tools")
			seen := make(map[string]bool, tc.count)
			_, pages := readAllHistoryPages(t, sess, 50, func(page HistoryPage) {
				pageBytes := 0
				for _, e := range page.Entries {
					if e.Role == "user" {
						continue
					}
					want := body
					if tc.latePatch && e.ID == "0" {
						want = "late result"
						check(t, e.Args == "{} complete", "late patch args = %q", e.Args)
					}
					check(t, !seen[e.ID] && e.Result == want, "duplicate or changed tool %q", e.ID)
					seen[e.ID] = true
					pageBytes += len(e.Result) + len(e.Args)
				}
				check(t, pageBytes <= historyPageMaxBytes && len(page.Entries) <= historyPageMaxRows, "unbounded page: bytes=%d rows=%d", pageBytes, len(page.Entries))
			})
			check(t, len(seen) == tc.count && pages >= 2, "results=%d pages=%d", len(seen), pages)
		})
	}

	t.Run("search_cjk_unicode_and_live_mutations", func(t *testing.T) {
		ctx, dir := context.Background(), t.TempDir()
		writer, sess := openTestSession(t, dir, "search")
		appendMsgs(t, sess, uMsg("主角手持长剑踏入古城，口中念着 ÜBER Dragon 咒语。"))
		appendSegmentedHistoryRun(t, sess, "old", 40)

		reader := newTestStore(t, dir)
		verify := func(query string, want bool) {
			t.Helper()
			excerpt := must(reader.SearchHistoryContent(ctx, "search", query))(t)
			check(t, (excerpt != "") == want && (!want || strings.Contains(strings.ToLower(excerpt), strings.ToLower(query))), "query=%q excerpt=%q want=%t", query, excerpt, want)
		}
		for _, tc := range []struct {
			q    string
			want bool
		}{{"剑", true}, {"长剑", true}, {"古城", true}, {"dragon", true}, {"über", true}, {"answer-01-old", true}, {"think-00-old", false}, {"new beacon", false}} {
			verify(tc.q, tc.want)
		}
		check(t, len(reader.cache) == 0, "search materialized execution Session")
		appendMsgs(t, sess, uMsg("new Beacon"))
		verify("new beacon", true)
		appendDisplays(t, sess, DisplayEvent{ID: "preview", Role: "assistant", Content: "progress preview", DisplayPhase: DisplayPhaseProgress})
		verify("progress preview", true)
		mustOK(t, writer.DeleteByPrefix("search"))
		_, err := reader.SearchHistoryContent(ctx, "search", "new beacon")
		check(t, os.IsNotExist(err), "deleted session search err = %v", err)
	})

	t.Run("write_tx_panic_rollback_and_closed_store_never_reopens", func(t *testing.T) {
		ctx, dir := context.Background(), t.TempDir()
		store, sess := openTestSession(t, dir, "panic-safe")
		db := must(store.ensureDB())(t)
		func() {
			defer func() { _ = recover() }()
			_ = db.withWriteTx(ctx, func(conn *sql.Conn) error {
				_, err := conn.ExecContext(ctx, `INSERT INTO store_state(key, value) VALUES ('transient', 'boom')`)
				mustOK(t, err)
				panic("simulated callback panic")
			})
		}()
		// Subsequent writes must succeed and the panicked write must have rolled back.
		appendMsgs(t, sess, uMsg("after panic"))
		_, found, err := queryScalar[string](ctx, db.reader, `SELECT value FROM store_state WHERE key = 'transient'`)
		mustOK(t, err)
		check(t, !found && len(sess.GetMessages()) == 1, "rolled back=%t msgs=%d", !found, len(sess.GetMessages()))

		dbKey := db.key
		mustOK(t, store.Close())
		_, listErr := store.List("")
		mustErr(t, listErr, ErrSessionClosed, "closed store List")
		mustErr(t, sess.Append(uMsg("post-close")), ErrSessionClosed, "closed store session Append")

		dbRegistryMu.Lock()
		_, leaked := dbRegistry[dbKey]
		dbRegistryMu.Unlock()
		check(t, !leaked, "closed store silently reopened dbRegistry entry %s", dbKey)
	})
}
