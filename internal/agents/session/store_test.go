package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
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

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newTestStore(t *testing.T, dir string) *Store {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	store, err := NewStore(dir)
	mustOK(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func reopenTestSession(t *testing.T, dir, id string) (*Store, *Session) {
	t.Helper()
	store := newTestStore(t, dir)
	sess, err := store.Get(id)
	mustOK(t, err)
	return store, sess
}

func testRuntimeConfig(agentKind string) conversationconfig.Config {
	return conversationconfig.Config{
		AgentKind: agentKind, ProfileID: "default", ThinkingLevel: "medium", ApprovalMode: config.AgentApprovalWrite,
	}
}

func commitExternalRec(t *testing.T, sess *Session, rev uint64, kind externaljournal.Kind, opID string, data any, msg *agentschema.Message, meta MessageMetadata) {
	t.Helper()
	rec, err := externaljournal.NewRecord(kind, opID, rev, data)
	mustOK(t, err)
	mustOK(t, sess.UpdateExternal(context.Background(), rev, func(ExternalState) (ExternalTransaction, error) {
		return ExternalTransaction{Records: []externaljournal.Record{rec}, Message: msg, Metadata: meta}, nil
	}))
}

func mustMarshalJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	mustOK(t, err)
	return string(raw)
}

func testPNGDataURL() string {
	raw := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
		0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89, 0x00, 0x00, 0x00,
		0x0a, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00, 0x00, 0x00, 0x00, 0x49,
		0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw)
}

func appendReleasedClearMarker(sess *Session) error {
	ctx := context.Background()
	return sess.withSessionWriteTx(ctx, func(conn *sql.Conn, header sessionHeaderRow) (time.Time, error) {
		now, nextRev := time.Now().UTC(), header.ContextRevision+1
		clearSeq, err := insertClearEntryTx(ctx, conn, sess.ID, clearEntryPayload{CreatedAt: now, ContextRevision: nextRev}, now)
		if err != nil {
			return time.Time{}, err
		}
		_, err = conn.ExecContext(ctx, `UPDATE sessions SET context_revision = ?, clear_after_seq = ?, updated_at = ? WHERE id = ?`,
			int64(nextRev), clearSeq, now.UnixNano(), sess.ID)
		return now, err
	})
}

func TestStoreMessagesWireMetadataDisplayAndClear(t *testing.T) {
	t.Run("wire_roundtrip_and_display_content_isolation", func(t *testing.T) {
		dir := t.TempDir()
		store := newTestStore(t, dir)
		sess, err := store.GetOrCreate("message-wire")
		mustOK(t, err)
		callIndex := 2
		want := &agentschema.Message{
			Role:                     agentschema.Assistant,
			Content:                  "result",
			MultiContent:             []json.RawMessage{json.RawMessage(`{"type":"text","text":"multi"}`)},
			UserInputMultiContent:    []json.RawMessage{json.RawMessage(`{"type":"input_text","text":"input"}`)},
			AssistantGenMultiContent: []json.RawMessage{json.RawMessage(`{"type":"output_text","text":"output"}`)},
			Name:                     "writer",
			ToolCalls:                []agentschema.ToolCall{{Index: &callIndex, ID: "call-1", Type: "function", Function: agentschema.FunctionCall{Name: "read", Arguments: `{"path":"chapter.md"}`}, Extra: map[string]any{"provider": "test"}}},
			ToolCallID:               "parent-call",
			ToolName:                 "task",
			ReasoningContent:         "bounded reasoning",
			Extra:                    map[string]any{"request_id": "req-1", "cached": true},
			ResponseMeta: &agentschema.ResponseMeta{
				FinishReason: "tool_calls",
				Usage:        &agentschema.TokenUsage{PromptTokens: 10, PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 4}, CompletionTokens: 5, TotalTokens: 15, CompletionTokensDetails: agentschema.CompletionTokensDetails{ReasoningTokens: 2}},
				LogProbs:     &agentschema.LogProbs{Content: []agentschema.LogProb{{Token: "x", LogProb: -0.1, Bytes: []int64{120}, TopLogProbs: []agentschema.TopLogProb{{Token: "y", LogProb: -0.2}}}}},
			},
		}
		mustOK(t, sess.AppendWithMetadata(want, MessageMetadata{
			RunID: "run-1", AgentKind: "ide", AgentName: "DenovaAgent", RootAgentName: "DenovaAgent", RunPath: []string{"DenovaAgent"},
		}))
		mustOK(t, sess.AppendWithMetadata(agentschema.UserMessage("/cfg\n\nUpdate preset."), MessageMetadata{
			DisplayContent: "Update preset.",
			UserReferences: []agentcontext.UserReference{
				{Kind: "file", Label: "chapters/ch01.md"},
				{Kind: "review_comment", ID: "c-1", Label: "setting/progress.md", Detail: "add hook"},
			},
		}))
		_, reloaded := reopenTestSession(t, dir, "message-wire")
		got := reloaded.GetMessages()
		if len(got) != 2 || !reflect.DeepEqual(got[0], want) || got[1].Content != "/cfg\n\nUpdate preset." {
			t.Fatalf("wire roundtrip mismatch: got=%#v", got)
		}
		hist := reloaded.History()
		if len(hist) != 2 || hist[0].RunID != "run-1" || hist[0].AgentKind != "ide" || len(hist[0].RunPath) != 1 {
			t.Fatalf("assistant metadata mismatch: %#v", hist)
		}
		if hist[1].Content != "Update preset." || len(hist[1].UserReferences) != 2 || hist[1].UserReferences[1].Detail != "add hook" {
			t.Fatalf("display content or user references mismatch: %#v", hist[1])
		}
	})

	t.Run("display_events_context_messages_usage_cap_and_ask", func(t *testing.T) {
		dir := t.TempDir()
		store := newTestStore(t, dir)
		sess, err := store.GetOrCreate("default")
		mustOK(t, err)

		mustOK(t, sess.Append(agentschema.UserMessage("plan next chapter")))
		mustOK(t, sess.AppendDisplayEvent(DisplayEvent{Role: "thinking", Content: "analyze motivation"}))
		pres := agenttool.ToolPresentation{Call: agenttool.ToolPresentationSearch, Result: agenttool.ToolPresentationInteractiveMedia}
		largeArgs := `{"path":"chapters/ch01.md","content":"` + strings.Repeat("body", 16*1024) + `tail"}`
		mustOK(t, sess.AppendDisplayEvent(DisplayEvent{
			ID: "call-1", Role: "tool_call", Name: "read", Content: "read", Args: largeArgs,
			Status: "running", Result: "chapter text", RunID: "run-1", ToolPresentation: &pres,
		}))
		mustOK(t, sess.AppendDisplayEvent(DisplayEvent{
			ID: "call-2", Role: "tool_call", Name: "bash", Content: "bash", Status: "running", RunID: "run-2",
		}))
		mustOK(t, sess.AppendDisplayEvent(DisplayEvent{
			ID: "sub-1", Role: "assistant", Content: "subagent prose", RunID: "run-1",
			AgentName: "researcher", RootAgentName: "DenovaAgent", RunPath: []string{"DenovaAgent", "researcher"},
			SubAgent: true, SubAgentSessionID: "sub-1", SubAgentType: "researcher",
		}))
		mustOK(t, sess.AppendDisplayEvent(DisplayEvent{
			ID: "seg-1", Role: "assistant", Content: "Part 1.", RunID: "run-seg",
		}))
		mustOK(t, sess.AppendWithMetadata(agentschema.AssistantMessage("Part 1. Part 2.", nil), MessageMetadata{RunID: "run-seg"}))
		mustOK(t, sess.AppendContextMessages(
			agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "call-1", Type: "function", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}}}),
			agentschema.ToolMessage(agentschema.TextToolResult("hidden tool result"), "call-1", agentschema.WithToolName("read")),
		))
		mustOK(t, sess.AppendDisplayEvent(DisplayEvent{
			ID: "run-1", Role: "execution_summary", RunID: "run-1",
			RunStartedAt: "2026-07-08T12:00:00Z", RunFinishedAt: "2026-07-08T12:01:01Z", DurationMS: 61_000, RunStatus: "aborted",
		}))
		for i := 1; i <= 12; i++ {
			runID := fmt.Sprintf("ide-run-%02d", i)
			if i == 12 {
				runID = "run-1"
			}
			mustOK(t, sess.AppendDisplayEvent(DisplayEvent{
				ID: runID, Role: "token_usage", Content: "usage", RunID: runID, AgentKind: "ide",
				PromptTokens: 2000, CachedPromptTokens: 1000, UncachedPromptTokens: 1000, CacheHitRate: 0.5,
				CompletionTokens: 300, ReasoningTokens: 40, TotalTokens: 2300, ModelCalls: 2, GeneratedBytes: 128,
				UsageCalls: []TokenUsageCall{
					{Index: 1, PromptTokens: 800, CachedPromptTokens: 400, UncachedPromptTokens: 400, CacheHitRate: 0.5, TotalTokens: 920},
					{Index: 2, PromptTokens: 1200, CachedPromptTokens: 600, UncachedPromptTokens: 600, CacheHitRate: 0.5, TotalTokens: 1380},
				},
			}))
		}
		for i := 1; i <= 3; i++ {
			mustOK(t, sess.AppendDisplayEvent(DisplayEvent{
				ID: fmt.Sprintf("cfg-%02d", i), Role: "token_usage", RunID: fmt.Sprintf("cfg-%02d", i), AgentKind: "config_manager", TotalTokens: i,
			}))
		}
		mustOK(t, sess.RecordDisplayAsk(DisplayEvent{
			ID: "ask-1", Role: "ask", Status: AskPending, RunID: "run-1",
			Ask: &AskInteraction{Schema: "ask.pending.v1", ID: "ask-1", Status: AskPending, Questions: []AskQuestion{{ID: "q1", Question: "Tone?", Options: []AskOption{{ID: "dark", Label: "Dark"}}}}},
		}))
		resolvedAt := time.Now().UTC()
		mustOK(t, sess.RecordDisplayAsk(DisplayEvent{
			ID: "ask-1", Role: "ask", Status: AskAnswered, RunID: "run-1",
			Ask: &AskInteraction{
				Schema: "ask.result.v1", ID: "ask-1", Status: AskAnswered, ResolvedAt: &resolvedAt,
				Questions: []AskQuestion{{ID: "q1", Question: "Tone?", Options: []AskOption{{ID: "dark", Label: "Dark"}}}},
				Answers:   []AskAnswerResult{{QuestionID: "q1", Question: "Tone?", SelectedOptions: []AskSelectedOption{{ID: "dark", Label: "Dark"}}}},
			},
		}))

		_, reloaded := reopenTestSession(t, dir, "default")
		if eff := reloaded.GetEffectiveMessages(); len(eff) != 4 || eff[2].Role != agentschema.Assistant || eff[3].Content != "hidden tool result" {
			t.Fatalf("effective messages mismatch: %#v", eff)
		}
		if reloaded.MessageCount() != 2 {
			t.Fatalf("visible MessageCount = %d, want 2", reloaded.MessageCount())
		}
		byID := make(map[string]HistoryEntry)
		var ideUsage, cfgUsage int
		for _, e := range reloaded.History() {
			if e.ID != "" {
				byID[e.ID] = e
			}
			if e.Role == "token_usage" {
				if e.AgentKind == "ide" {
					ideUsage++
				} else if e.AgentKind == "config_manager" {
					cfgUsage++
				}
			}
		}
		if ideUsage != 10 || cfgUsage != 3 {
			t.Fatalf("usage cap mismatch: ide=%d cfg=%d", ideUsage, cfgUsage)
		}
		if e := byID["call-1"]; e.Status != "success" || e.Args != largeArgs || e.ToolPresentation == nil || e.ToolPresentation.Result != agenttool.ToolPresentationInteractiveMedia {
			t.Fatalf("tool display mismatch: status=%q argsLen=%d pres=%#v", e.Status, len(e.Args), e.ToolPresentation)
		}
		if byID["call-2"].Status != "running" {
			t.Fatalf("unfinished run-2 tool should remain running: %#v", byID["call-2"])
		}
		if e := byID["sub-1"]; !e.SubAgent || e.SubAgentType != "researcher" || e.Content != "subagent prose" {
			t.Fatalf("subagent display mismatch: %#v", e)
		}
		if byID["seg-1"].Content != "Part 1." {
			t.Fatalf("incomplete assistant segment lost: %#v", byID["seg-1"])
		}
		if e := byID["ask-1"]; e.Ask == nil || e.Ask.Status != AskAnswered || len(e.Ask.Answers) != 1 {
			t.Fatalf("ask resolution reload mismatch: %#v", e)
		}
		if e := byID["run-1"]; e.Role != "token_usage" || e.PromptTokens != 2000 || len(e.UsageCalls) != 2 || e.UsageCalls[1].UncachedPromptTokens != 600 {
			t.Fatalf("usage event mismatch: %#v", e)
		}
	})

	t.Run("released_clear_and_bare_legacy_jsonl", func(t *testing.T) {
		dir := t.TempDir()
		store := newTestStore(t, dir)
		sess, err := store.GetOrCreate("default")
		mustOK(t, err)
		mustOK(t, sess.Append(agentschema.UserMessage("before-u")))
		mustOK(t, sess.Append(agentschema.AssistantMessage("before-a", nil)))
		mustOK(t, appendReleasedClearMarker(sess))
		mustOK(t, sess.Append(agentschema.UserMessage("after-u")))
		mustOK(t, store.Close())

		_, reloaded := reopenTestSession(t, dir, "default")
		if len(reloaded.GetMessages()) != 3 {
			t.Fatalf("clear must keep all messages: %d", len(reloaded.GetMessages()))
		}
		if eff := reloaded.GetEffectiveMessages(); len(eff) != 1 || eff[0].Content != "after-u" {
			t.Fatalf("effective after clear = %#v", eff)
		}
		if hist := reloaded.History(); len(hist) != 4 || hist[2].Type != "clear" {
			t.Fatalf("clear boundary missing in history: %#v", hist)
		}

		legacyDir := t.TempDir()
		legacy := "{\"type\":\"session\",\"id\":\"legacy\",\"created_at\":\"2026-01-01T00:00:00Z\"}\n{\"role\":\"user\",\"content\":\"legacy question\"}\n{\"role\":\"assistant\",\"content\":\"legacy answer\"}\n"
		mustOK(t, os.WriteFile(filepath.Join(legacyDir, "legacy.jsonl"), []byte(legacy), 0o644))
		_, legacySess := reopenTestSession(t, legacyDir, "legacy")
		if len(legacySess.GetEffectiveMessages()) != 2 || legacySess.Title() != "legacy question" {
			t.Fatalf("legacy session mismatch: msgs=%d title=%q", len(legacySess.GetEffectiveMessages()), legacySess.Title())
		}
		if h := legacySess.History(); len(h) != 2 || h[0].CreatedAt.IsZero() || !h[1].CreatedAt.After(h[0].CreatedAt) {
			t.Fatalf("legacy timestamps should increase monotonically: %#v", h)
		}
	})
}

func TestStoreLifecycleCacheInterruptionRuntimeConfigAndPortability(t *testing.T) {
	t.Run("multi_session_active_list_delete_prefix_lru_and_deleted_handle", func(t *testing.T) {
		dir := t.TempDir()
		store := newTestStore(t, dir)
		first, err := store.GetOrCreate("default")
		mustOK(t, err)
		mustOK(t, first.Append(agentschema.UserMessage("session A")))
		if err := store.Delete("default"); err == nil {
			t.Fatal("deleting only session must fail")
		}
		second, err := store.Create("session B")
		mustOK(t, err)
		mustOK(t, second.Append(agentschema.UserMessage("session B")))
		mustOK(t, second.AppendContextMessage(agentschema.ToolMessage(agentschema.TextToolResult("hidden"), "t1")))
		mustOK(t, store.SetActiveID(second.ID))
		mustOK(t, store.Close())

		reloaded := newTestStore(t, dir)
		metas, err := reloaded.List(second.ID)
		mustOK(t, err)
		if len(metas) != 2 || !metas[0].Active || metas[0].MessageCount != 1 || len(reloaded.cache) != 0 {
			t.Fatalf("cold List materialized cache or wrong meta: metas=%#v cache=%d", metas, len(reloaded.cache))
		}
		if activeID, err := reloaded.ActiveID(); err != nil || activeID != second.ID {
			t.Fatalf("active ID = %q err=%v", activeID, err)
		}
		active, err := reloaded.GetOrCreate(second.ID)
		mustOK(t, err)
		if active.ID != second.ID || active.GetMessages()[0].Content != "session B" || len(reloaded.cache) != 1 {
			t.Fatalf("active session restore failed: id=%s cache=%d", active.ID, len(reloaded.cache))
		}

		// Prefix delete + deleted handle isolation.
		s1, err := reloaded.GetOrCreate("interactive-story-st_001-main")
		mustOK(t, err)
		_, err = reloaded.GetOrCreate("interactive-story-st_002-main")
		mustOK(t, err)
		mustOK(t, reloaded.DeleteByPrefix("interactive-story-st_001-"))
		if _, err := reloaded.Get("interactive-story-st_001-main"); err == nil {
			t.Fatal("prefix-deleted session still exists")
		}
		recreated, err := reloaded.GetOrCreate("interactive-story-st_001-main")
		mustOK(t, err)
		if err := s1.Append(agentschema.UserMessage("stale")); !errors.Is(err, ErrSessionClosed) {
			t.Fatalf("stale deleted handle write err = %v, want ErrSessionClosed", err)
		}
		if len(recreated.GetEffectiveMessages()) != 0 {
			t.Fatal("stale write leaked into recreated session")
		}

		// Background agent journal isolation.
		builtin, err := AgentInstanceSession(reloaded, config.AgentKindImage, "")
		mustOK(t, err)
		custom, err := AgentInstanceSession(reloaded, config.AgentKindImage, "concept-artist")
		mustOK(t, err)
		if builtin.ID != "image-agent" || custom.ID != "image-agent-concept-artist" {
			t.Fatalf("agent journal IDs: builtin=%q custom=%q", builtin.ID, custom.ID)
		}

		// LRU eviction keeps evicted handle usable.
		lruStore := newTestStore(t, "")
		evicted, err := lruStore.GetOrCreate("resident-000")
		mustOK(t, err)
		for i := 1; i <= maxResidentSessions; i++ {
			_, err := lruStore.GetOrCreate(fmt.Sprintf("resident-%03d", i))
			mustOK(t, err)
		}
		if len(lruStore.cache) != maxResidentSessions || lruStore.cache[evicted.ID] != nil {
			t.Fatalf("LRU eviction failed: cached=%d", len(lruStore.cache))
		}
		mustOK(t, evicted.Append(agentschema.UserMessage("still valid")))
		reopened, err := lruStore.Get(evicted.ID)
		mustOK(t, err)
		if msgs := reopened.GetMessages(); len(msgs) != 1 || msgs[0].Content != "still valid" {
			t.Fatalf("evicted handle write lost: %#v", msgs)
		}
		mustOK(t, evicted.Close())
	})

	t.Run("interruption_supersede_and_resolve", func(t *testing.T) {
		dir := t.TempDir()
		store := newTestStore(t, dir)
		sess, err := store.GetOrCreate("intr")
		mustOK(t, err)
		mustOK(t, sess.MarkInterrupted("first", "partial-1", "runner error"))
		first := sess.PendingInterruption()
		if first == nil || first.UserMessage != "first" || first.Reason != "runner error" {
			t.Fatalf("pending interruption = %#v", first)
		}
		mustOK(t, sess.MarkInterrupted("second", "partial-2", "user_requested"))
		latest := sess.PendingInterruption()
		if latest == nil || latest.ID == first.ID || latest.UserMessage != "second" {
			t.Fatalf("superseded interruption = %#v", latest)
		}
		mustOK(t, sess.ResolveInterruption(latest.ID))
		_, cold := reopenTestSession(t, dir, "intr")
		if got := cold.PendingInterruption(); got != nil {
			t.Fatalf("resolved interruption resurfaced: %#v", got)
		}
	})

	t.Run("runtime_config_cas_immutability_legacy_init_and_cross_handle", func(t *testing.T) {
		dir := t.TempDir()
		store := newTestStore(t, dir)
		seed := testRuntimeConfig(config.AgentKindIDE)
		sess, err := store.CreateWithRuntimeConfig("Configured", seed)
		mustOK(t, err)
		initial, ok := sess.RuntimeConfig()
		if !ok || initial.Revision != 1 || initial.Config != seed {
			t.Fatalf("initial config = %#v ok=%v", initial, ok)
		}
		next := seed
		next.ThinkingLevel, next.ApprovalMode = "high", config.AgentApprovalFullAccess
		saved, err := sess.SetRuntimeConfig(next, initial.Revision)
		mustOK(t, err)
		if saved.Revision != 2 || saved.Config != next {
			t.Fatalf("saved config = %#v", saved)
		}
		if _, err := sess.SetRuntimeConfig(seed, initial.Revision); !errors.Is(err, conversationconfig.ErrRevisionConflict) {
			t.Fatalf("stale CAS err = %v", err)
		}
		switched := next
		switched.CustomAgentID = "focused-editor"
		if _, err := sess.SetRuntimeConfig(switched, saved.Revision); err == nil {
			t.Fatal("custom Agent switch must be rejected")
		}
		wrongKind := next
		wrongKind.AgentKind = config.AgentKindGeneral
		if _, err := sess.SetRuntimeConfig(wrongKind, saved.Revision); err == nil {
			t.Fatal("Agent kind change must be rejected")
		}
		if _, err := sess.EnsureRuntimeConfig(wrongKind); err == nil {
			t.Fatal("EnsureRuntimeConfig must reject mismatched kind")
		}

		// Cross-handle refresh + legacy EnsureRuntimeConfig + metadata projection.
		otherStore := newTestStore(t, dir)
		other, err := otherStore.Get(sess.ID)
		mustOK(t, err)
		final := next
		final.ApprovalMode = config.AgentApprovalAsk
		refreshed, err := other.SetRuntimeConfig(final, saved.Revision)
		mustOK(t, err)
		if got, ok := sess.RuntimeConfig(); !ok || got != refreshed {
			t.Fatalf("first handle did not see cross-handle update: %#v", got)
		}
		legacy, err := store.Create("Legacy")
		mustOK(t, err)
		initSnap, err := legacy.EnsureRuntimeConfig(seed)
		mustOK(t, err)
		mustOK(t, store.Close())
		mustOK(t, otherStore.Close())

		_, restoredLegacy := reopenTestSession(t, dir, legacy.ID)
		if snap, ok := restoredLegacy.RuntimeConfig(); !ok || snap != initSnap {
			t.Fatalf("legacy runtime config lost: %#v", snap)
		}
	})

	t.Run("wal_checkpoint_single_file_portability", func(t *testing.T) {
		ctx := context.Background()
		dir := t.TempDir()
		store, err := NewStore(dir)
		mustOK(t, err)
		sess, err := store.Create("Portable")
		mustOK(t, err)
		mustOK(t, sess.Append(agentschema.UserMessage("Remember this after copy.")))
		key := agentsession.Key{Namespace: "denova.writing.writing", ID: "proj:" + sess.ID}
		mustOK(t, sess.UpdateCapabilities(ctx, key, "", func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error) {
			return map[string]json.RawMessage{"agent.goal": json.RawMessage(`{"objective":"Stay portable"}`)}, nil
		}))
		mustOK(t, store.Close())

		if info, err := os.Stat(filepath.Join(dir, "sessions.db-wal")); err == nil && info.Size() != 0 {
			t.Fatalf("sessions.db-wal not truncated: size=%d", info.Size())
		}
		rawDB, err := os.ReadFile(filepath.Join(dir, "sessions.db"))
		mustOK(t, err)
		copiedDir := t.TempDir()
		mustOK(t, os.WriteFile(filepath.Join(copiedDir, "sessions.db"), rawDB, 0o600))
		_, gotSess := reopenTestSession(t, copiedDir, sess.ID)
		if msgs := gotSess.GetEffectiveMessages(); len(msgs) != 1 || msgs[0].Content != "Remember this after copy." {
			t.Fatalf("copied db lost messages: %+v", msgs)
		}
		if goal, ok, err := gotSess.LoadCapability(ctx, key, "agent.goal"); err != nil || !ok || string(goal) != `{"objective":"Stay portable"}` {
			t.Fatalf("copied db lost capability: %s ok=%t err=%v", goal, ok, err)
		}
	})
}

func TestMigrateV090ToSQLiteBacksUpStripsSourceHashAndIsRetryable(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "sessions")
	mustOK(t, os.MkdirAll(dir, 0o700))
	mustOK(t, os.WriteFile(filepath.Join(dir, "sessions.db.migrating"), []byte("partial-sqlite"), 0o600))
	mustOK(t, os.WriteFile(filepath.Join(dir, "active.json"), []byte(`{"active_id":"sess-1"}`), 0o600))

	// Seed v0.9.0 child session manifest + JSONL.
	childKey := agentsession.Key{Namespace: "task.researcher", ID: "child-migrated", Attributes: map[string]string{"agent": "researcher"}}
	childDir := filepath.Join(dir, "children")
	mustOK(t, os.MkdirAll(childDir, 0o700))
	childCanonical, err := agentsession.CanonicalKey(childKey)
	mustOK(t, err)
	childSum := sha256.Sum256([]byte(childCanonical))
	childHex := hex.EncodeToString(childSum[:])
	mustOK(t, os.WriteFile(filepath.Join(childDir, childHex+".manifest.json"),
		[]byte(mustMarshalJSON(t, map[string]any{"version": 2, "key_sha256": childHex, "key": childKey})), 0o600))
	txLine := mustMarshalJSON(t, map[string]any{
		"version": 2, "start": 0, "end": 1,
		"records": []agentsession.Record{{Kind: "turn.started", Version: 1, Data: json.RawMessage(`{"run_id":"child-run","command_id":"child-cmd","at":"2026-09-02T00:00:00Z"}`)}},
	})
	mustOK(t, os.WriteFile(filepath.Join(childDir, childHex+".jsonl"), []byte(txLine+"\n"), 0o600))

	// Seed v0.9.0 sess-1.jsonl with clear, display_patch, platform KV, legacy elision source_hash, and truncated EOF tail.
	rootKey := agentsession.Key{Namespace: "denova.writing.writing", ID: "proj:sess-1"}
	legacyElisionData := json.RawMessage(`{"capability":"agent.elision","state":{"version":1,"revision":1,"replacements":[{"message_index":1,"source_hash":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}]}}`)
	toolRes := agentschema.TextToolResult("tool content")
	toolRes.ContextHints = &agentschema.ToolResultContextHints{
		Recovery: agentschema.ToolResultRecoveryHint{Kind: agentschema.ToolResultRecoveryArtifact, ArtifactPath: "sessions/sess-1.jsonl.artifacts/a.txt"},
	}
	toolRes.Artifacts = []agentschema.ToolArtifactRef{{ID: "art-1", Purpose: agentschema.ToolArtifactPurposeCompleteToolOutput, ReadablePath: "sessions/sess-1.jsonl.artifacts/a.txt", ContentType: "text/plain", Complete: true}}
	toolMsg := agentschema.ToolMessage(toolRes, "call-1", agentschema.WithToolName("read"))

	var lines bytes.Buffer
	enc := json.NewEncoder(&lines)
	for _, rec := range []any{
		map[string]any{"type": "session", "version": 3, "id": "sess-1", "title": "Migrated Session", "incarnation_id": "inc-v09", "created_at": "2026-09-01T10:00:00Z"},
		map[string]any{"type": "message", "message": agentschema.UserMessage("Before clear"), "created_at": "2026-09-01T10:00:01Z"},
		map[string]any{"type": "clear", "created_at": "2026-09-01T10:00:02Z"},
		map[string]any{"type": "message", "message": agentschema.UserMessage("After clear prompt"), "created_at": "2026-09-01T10:00:03Z"},
		map[string]any{"type": "context_message", "message": toolMsg, "created_at": "2026-09-01T10:00:04Z"},
		map[string]any{"type": "display", "record_id": "d-tool", "id": "d-tool", "role": "tool_call", "name": "read", "args": `{"p":`, "status": "running", "created_at": "2026-09-01T10:00:05Z"},
		map[string]any{"type": "display_patch", "target_record_id": "d-tool", "args_append": `"a.md"}`, "result": "patched-ok", "status": "success", "created_at": "2026-09-01T10:00:06Z"},
		map[string]any{"type": "platform_session", "key": "custom.kv", "value": json.RawMessage(`{"flag":true}`)},
		sessionjournal.Envelope{Type: sessionjournal.RecordType, Key: rootKey, Revision: 1, Kind: "session.capability_set", Version: 1, Data: legacyElisionData},
	} {
		mustOK(t, enc.Encode(rec))
	}
	lines.WriteString(`{"type":"message","message":{"role":"user","content":"trunc`)
	mustOK(t, os.WriteFile(filepath.Join(dir, "sess-1.jsonl"), lines.Bytes(), 0o600))
	mustOK(t, os.WriteFile(filepath.Join(dir, "sess-1.idx.json"), []byte(`{"stale":true}`), 0o600))

	store := newTestStore(t, dir)
	backupDir := filepath.Join(dir, "sessions.v0.9.0.bak")
	for _, backedUp := range []string{"sess-1.jsonl", "active.json", "children"} {
		if _, err := os.Stat(filepath.Join(backupDir, backedUp)); err != nil {
			t.Fatalf("missing backup %s: %v", backedUp, err)
		}
	}
	for _, removed := range []string{"sess-1.jsonl", "sess-1.idx.json", "active.json", "children", "sessions.db.migrating"} {
		if _, err := os.Stat(filepath.Join(dir, removed)); !os.IsNotExist(err) {
			t.Fatalf("legacy artifact not cleaned up %s: %v", removed, err)
		}
	}
	if activeID, err := store.ActiveID(); err != nil || activeID != "sess-1" {
		t.Fatalf("migrated active_id = %q err=%v", activeID, err)
	}
	sess, err := store.Get("sess-1")
	mustOK(t, err)
	effective := sess.GetEffectiveMessages()
	if sess.Title() != "Migrated Session" || len(effective) != 2 || effective[0].Content != "After clear prompt" || effective[1].Role != agentschema.ToolRole {
		t.Fatalf("migrated session mismatch: title=%q eff=%+v", sess.Title(), effective)
	}
	var patched *HistoryEntry
	for i := range sess.History() {
		if h := sess.History(); h[i].ID == "d-tool" {
			patched = &h[i]
		}
	}
	if patched == nil || patched.Args != `{"p":"a.md"}` || patched.Result != "patched-ok" || patched.Status != "success" {
		t.Fatalf("display_patch not folded: %+v", patched)
	}
	if kvVal, kvRev, err := sess.PlatformRecord(ctx, "custom.kv"); err != nil || kvRev == 0 || string(kvVal) != `{"flag":true}` {
		t.Fatalf("migrated KV = %s rev=%d err=%v", kvVal, kvRev, err)
	}
	elisionRaw, ok, err := sess.LoadCapability(ctx, rootKey, agenthistory.ElisionCapability)
	if err != nil || !ok || bytes.Contains(elisionRaw, []byte("source_hash")) {
		t.Fatalf("migrated elision invalid: ok=%t raw=%s err=%v", ok, elisionRaw, err)
	}
	var elision agenthistory.ElisionRecord
	mustOK(t, json.Unmarshal(elisionRaw, &elision))
	if _, err := elision.Project(effective); err != nil {
		t.Fatalf("migrated elision projection failed: %v", err)
	}
	childKeys, err := ListStoreAgentKeys(ctx, dir, "", true)
	if err != nil || len(childKeys) != 1 || childKeys[0].ID != "child-migrated" {
		t.Fatalf("migrated child keys = %#v err=%v", childKeys, err)
	}
	childReader, err := OpenStoreChildAgentReader(ctx, dir, childKeys[0])
	mustOK(t, err)
	defer childReader.Close()
	var childRecs []agentsession.Record
	_, err = childReader.Replay(ctx, func(rec agentsession.Record) error { childRecs = append(childRecs, rec); return nil })
	mustOK(t, err)
	if len(childRecs) != 1 || childRecs[0].Kind != "turn.started" {
		t.Fatalf("migrated child records = %#v", childRecs)
	}
}
