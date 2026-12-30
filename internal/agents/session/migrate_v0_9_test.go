package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/conversationjournal"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/sessionjournal"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

type noopJournalReducer struct{}

func (noopJournalReducer) Reset() error                           { return nil }
func (noopJournalReducer) Restore(json.RawMessage) error          { return nil }
func (noopJournalReducer) Apply(conversationjournal.Record) error { return nil }
func (noopJournalReducer) Checkpoint() (json.RawMessage, error)   { return json.RawMessage(`{}`), nil }

func appendV09JournalTx(t *testing.T, path, sessionID, generation string, txBatches ...[]any) {
	t.Helper()
	j, err := conversationjournal.Open(
		context.Background(),
		path,
		conversationjournal.Identity{ID: sessionID, Generation: generation},
		noopJournalReducer{},
		conversationjournal.Options{},
	)
	mustOK(t, err)
	defer func() {
		mustOK(t, j.Close())
		_ = os.Remove(conversationjournal.SidecarPath(path))
		_ = os.Remove(conversationjournal.SidecarPath(path) + ".current")
	}()
	for _, batch := range txBatches {
		payloads := make([]json.RawMessage, len(batch))
		for i, rec := range batch {
			payloads[i] = json.RawMessage(mustMarshalJSON(t, rec))
		}
		head := j.Head()
		_, err := j.Append(context.Background(), conversationjournal.Guard{Cursor: head.Cursor, RecordSHA256: head.RecordSHA256}, payloads...)
		mustOK(t, err)
	}
}

func TestMigrateV090ConversationTransactionsAndLegacyPatches(t *testing.T) {
	ctx, dir := context.Background(), filepath.Join(t.TempDir(), "sessions")
	mustOK(t, os.MkdirAll(dir, 0o700))
	writeFile(t, filepath.Join(dir, "active.json"), `{"active_id":"s-tx-only"}`)

	t0 := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	t1 := t0.Add(10 * time.Minute)
	t2 := t0.Add(20 * time.Minute)
	t3 := t0.Add(30 * time.Minute)

	// 1. Pure transaction-format v0.9.0 session (header + denova.conversation.append lines).
	txPath := filepath.Join(dir, "s-tx-only.jsonl")
	txGen := "journal-20261210-tx"
	cfgV2 := conversationconfig.Config{AgentKind: "writing", Runtime: &config.RuntimeSelection{Kind: config.RuntimeNative}}
	rootKey := agentsession.Key{Namespace: "denova.writing.writing", ID: "proj:s-tx-only"}
	writeTestJSONL(t, txPath, "",
		map[string]any{"type": "session", "version": 3, "id": "s-tx-only", "incarnation_id": txGen, "title": "新会话", "created_at": t0, "updated_at": t0},
	)
	appendV09JournalTx(t, txPath, "s-tx-only", txGen,
		[]any{
			sessionjournal.Envelope{Type: sessionjournal.RecordType, Key: rootKey, Revision: 1, Kind: "session.capability_set", Version: 1, Data: json.RawMessage(`{"capability":"agent.goal","state":{"objective":"Write chapter 1"}}`)},
			map[string]any{"type": "message", "message": uMsg("请帮我梳理第一章大纲"), "created_at": t1},
		},
		[]any{
			map[string]any{"type": "display", "record_id": "d-think", "id": "d-think", "role": "thinking", "content": "planning", "created_at": t1.Add(time.Second)},
			map[string]any{"type": "context_batch", "identity": DomainCommitIdentity{CommandID: "cmd-1", OperationID: "op-1", Cycle: 1}, "sequence": 0, "messages": []agentschema.Message{*aMsg("已整理完成")}, "context_revision": 2, "created_at": t1.Add(2 * time.Second)},
			map[string]any{"type": "message", "message": aMsg("第一章大纲如下"), "created_at": t1.Add(3 * time.Second)},
			map[string]any{"type": "goal_changed", "value": "retired-record"},
		},
		[]any{
			map[string]any{"type": "session_patch", "runtime_config": cfgV2, "runtime_config_revision": 2, "updated_at": t2},
			map[string]any{"type": "platform_session", "key": "configuration", "value": json.RawMessage(`{"ok":true}`)},
			map[string]any{"type": "interrupt", "id": "intr-1", "status": InterruptionPending, "user_message": "continue", "created_at": t2.Add(time.Second)},
			map[string]any{"type": "interruption_patch", "target_id": "intr-1", "status": InterruptionResolved, "updated_at": t3},
		},
	)

	// 2. Hybrid flat-prefix + transaction-tail session (s-UPu9 shape), including a
	// checksum-mismatched final transaction line that still carries valid JSON.
	hybridPath := filepath.Join(dir, "s-hybrid.jsonl")
	hybridGen := "journal-20261210-hybrid"
	writeTestJSONL(t, hybridPath, "",
		map[string]any{"type": "session", "version": 3, "id": "s-hybrid", "incarnation_id": hybridGen, "title": "新会话", "created_at": t0, "updated_at": t0},
		map[string]any{"type": "message", "message": uMsg("混合格式首条消息"), "created_at": t0.Add(time.Minute)},
		map[string]any{"type": "display", "record_id": "d-flat", "id": "d-flat", "role": "thinking", "content": "flat step", "created_at": t0.Add(2 * time.Minute)},
	)
	appendV09JournalTx(t, hybridPath, "s-hybrid", hybridGen,
		[]any{map[string]any{"type": "message", "message": aMsg("事务尾巴第一条"), "created_at": t1}},
		[]any{map[string]any{"type": "message", "message": uMsg("事务尾巴第二条"), "created_at": t2}},
	)
	// Tamper the last transaction line's checksum to reproduce s-UPu9 cursor 577.
	rawHybrid := must(os.ReadFile(hybridPath))(t)
	tamperedHybrid := bytes.Replace(rawHybrid, []byte("事务尾巴第二条"), []byte("事务尾巴第二条校验偏差"), 1)
	mustOK(t, os.WriteFile(hybridPath, tamperedHybrid, 0o600))

	// 3. Pre-v3 (version 2) transaction session with extended display_patch fields,
	// discarded previews, legacy display record_id fallback, and duplicate root assistant display.
	preV3Path := filepath.Join(dir, "s-pre-v3.jsonl")
	preV3Gen := "journal-20261210-v2"
	phaseFinal := DisplayPhaseFinal
	statusDiscarded := "discarded"
	statusSuccess := "success"
	resultOK := "done-result"
	writeTestJSONL(t, preV3Path, "",
		map[string]any{"type": "session", "version": 2, "id": "s-pre-v3", "incarnation_id": preV3Gen, "title": "旧版流式会话", "created_at": t0, "updated_at": t0},
		map[string]any{"type": "display", "id": "legacy-no-recid", "role": "tool_call", "name": "read", "args": `{"k":`, "status": "running", "created_at": t0.Add(time.Second)},
	)
	appendV09JournalTx(t, preV3Path, "s-pre-v3", preV3Gen,
		[]any{
			map[string]any{"type": "display_patch", "target_record_id": "legacy-display-line-2", "args_append": `"v"}`, "result": &resultOK, "status": &statusSuccess, "tool_presentation": &agenttool.ToolPresentation{Call: agenttool.ToolPresentationGeneric, Result: agenttool.ToolPresentationKind("markdown")}, "illustration": &ChapterIllustration{Schema: "ill.v1", ImagePath: "a.png"}, "created_at": t0.Add(2 * time.Second)},
			map[string]any{"type": "display", "record_id": "d-discard", "id": "d-discard", "role": "assistant", "content": "draft preview", "status": "streaming", "run_id": "run-1", "created_at": t0.Add(3 * time.Second)},
			map[string]any{"type": "display_patch", "target_record_id": "d-discard", "status": &statusDiscarded, "created_at": t0.Add(4 * time.Second)},
			map[string]any{"type": "display", "record_id": "d-dup-asst", "id": "d-dup-asst", "role": "assistant", "content": "完整", "run_id": "run-1", "created_at": t0.Add(5 * time.Second)},
			map[string]any{"type": "display_patch", "target_record_id": "d-dup-asst", "content_append": "回复内容", "display_phase": &phaseFinal, "created_at": t0.Add(6 * time.Second)},
			map[string]any{"type": "message", "message": aMsg("完整回复内容"), "run_id": "run-1", "created_at": t0.Add(7 * time.Second)},
		},
	)

	// 4. Legitimate empty v0.9.0 session (header only -> must NOT fail migration).
	writeTestJSONL(t, filepath.Join(dir, "s-empty.jsonl"), "",
		map[string]any{"type": "session", "version": 3, "id": "s-empty", "incarnation_id": "inc-empty", "title": "新会话", "created_at": t0, "updated_at": t0},
	)

	// 5. External runtime records inside transactions.
	extPath := filepath.Join(dir, "s-ext-tx.jsonl")
	extGen := "journal-20261210-ext"
	extCfg := testCodexConfig("writing", "codex-test")
	accRec, err := externaljournal.NewRecord(externaljournal.OperationAccepted, "op-ext-1", 1, externaljournal.Accepted{
		CommandID: "cmd-ext-1", InputMessageID: "msg-ext-in", Fingerprint: "fp-1", Runtime: extCfg.Engine(),
	})
	mustOK(t, err)
	startRec, err := externaljournal.NewRecord(externaljournal.ToolStarted, "op-ext-1", 1, externaljournal.StartedTool{
		ExecutionID: "exec-1", Tool: "read_file", Arguments: json.RawMessage(`{"path":"ch1.md"}`), Recovery: externaljournal.ReadOnly, AgentKind: "writing",
	})
	mustOK(t, err)
	finishRec, err := externaljournal.NewRecord(externaljournal.ToolFinished, "op-ext-1", 1, externaljournal.FinishedTool{
		ExecutionID: "exec-1", Success: true, Result: "chapter body",
	})
	mustOK(t, err)
	closeRec, err := externaljournal.NewRecord(externaljournal.OperationClosed, "op-ext-1", 1, externaljournal.Closed{
		Status: externaljournal.Completed, MessageID: "msg-ext-out", AgentKind: "writing",
	})
	mustOK(t, err)
	writeTestJSONL(t, extPath, "",
		map[string]any{"type": "session", "version": 3, "id": "s-ext-tx", "incarnation_id": extGen, "title": "新会话", "created_at": t0, "updated_at": t0, "runtime_config": extCfg, "runtime_config_revision": 1},
	)
	appendV09JournalTx(t, extPath, "s-ext-tx", extGen,
		[]any{
			map[string]any{"type": "message", "message": uMsg("外部引擎测试"), "message_id": "msg-ext-in", "created_at": t1},
			accRec,
		},
		[]any{startRec, finishRec},
		[]any{
			map[string]any{"type": "message", "message": aMsg("外部引擎回复"), "message_id": "msg-ext-out", "run_id": "op-ext-1", "created_at": t2},
			closeRec,
		},
	)

	store := newTestStore(t, dir)

	// Verify schema_meta migration version marker.
	db := must(store.ensureDB())(t)
	ver, ok, err := queryScalar[string](ctx, db.reader, `SELECT value FROM schema_meta WHERE key = ?`, v09MigrationVersionMetaKey)
	mustOK(t, err)
	check(t, ok && ver == v09MigrationVersionCurrent, "v0_9_migration_version = %q (ok=%v)", ver, ok)

	// Verify s-tx-only.
	txSess := must(store.Get("s-tx-only"))(t)
	check(t, txSess.Title() == "请帮我梳理第一章大纲", "s-tx-only derived title = %q", txSess.Title())
	check(t, len(txSess.GetEffectiveMessages()) == 3, "s-tx-only effective msgs = %d", len(txSess.GetEffectiveMessages()))
	check(t, txSess.PendingInterruption() == nil, "s-tx-only interruption should be resolved")
	snap, hasCfg := txSess.RuntimeConfig()
	check(t, hasCfg && snap.Revision == 2 && snap.Config.AgentKind == "writing", "s-tx-only runtime config = %+v (ok=%v)", snap, hasCfg)
	goalRaw, hasGoal, err := txSess.LoadCapability(ctx, rootKey, "agent.goal")
	mustOK(t, err)
	check(t, hasGoal && strings.Contains(string(goalRaw), "Write chapter 1"), "s-tx-only agent.goal = %s", string(goalRaw))
	kvRaw, kvRev, err := txSess.PlatformRecord(ctx, "configuration")
	mustOK(t, err)
	check(t, kvRev == 1 && string(kvRaw) == `{"ok":true}`, "s-tx-only platform kv = %s rev=%d", string(kvRaw), kvRev)

	metas := must(store.List("s-tx-only"))(t)
	metaByID := map[string]SessionMeta{}
	for _, m := range metas {
		metaByID[m.ID] = m
	}
	check(t, len(metas) == 5, "listed sessions = %d", len(metas))
	check(t, metaByID["s-tx-only"].UpdatedAt.Equal(t3), "s-tx-only updated_at = %v, want %v", metaByID["s-tx-only"].UpdatedAt, t3)
	check(t, metaByID["s-empty"].MessageCount == 0, "s-empty message count = %d", metaByID["s-empty"].MessageCount)

	// Verify s-hybrid (both flat prefix and tampered-checksum tail migrated).
	hybridSess := must(store.Get("s-hybrid"))(t)
	hybridMsgs := hybridSess.GetEffectiveMessages()
	check(t, len(hybridMsgs) == 3 && hybridMsgs[0].Content == "混合格式首条消息" && hybridMsgs[1].Content == "事务尾巴第一条" && hybridMsgs[2].Content == "事务尾巴第二条校验偏差",
		"s-hybrid messages = %#v", hybridMsgs)
	check(t, hybridSess.Title() == "混合格式首条消息", "s-hybrid derived title = %q", hybridSess.Title())
	check(t, metaByID["s-hybrid"].UpdatedAt.Equal(t2), "s-hybrid updated_at = %v, want %v", metaByID["s-hybrid"].UpdatedAt, t2)

	// Verify s-pre-v3 extended display_patch, discarded filtering, and duplicate root assistant display folding.
	preV3Sess := must(store.Get("s-pre-v3"))(t)
	preV3History := preV3Sess.History()
	assistantCount := 0
	var toolEntry HistoryEntry
	var finalAsst HistoryEntry
	for _, entry := range preV3History {
		check(t, entry.ID != "d-discard" && entry.Status != "discarded", "discarded display should not be visible: %+v", entry)
		if entry.ID == "legacy-no-recid" {
			toolEntry = entry
		}
		if entry.Role == "assistant" {
			assistantCount++
			finalAsst = entry
		}
	}
	check(t, toolEntry.Args == `{"k":"v"}` && toolEntry.Result == "done-result" && toolEntry.Status == "success" &&
		toolEntry.ToolPresentation != nil && toolEntry.ToolPresentation.Result == agenttool.ToolPresentationKind("markdown") &&
		toolEntry.Illustration != nil && toolEntry.Illustration.ImagePath == "a.png",
		"s-pre-v3 patched tool entry = %+v", toolEntry)
	check(t, assistantCount == 1 && finalAsst.Content == "完整回复内容" && finalAsst.DisplayPhase == DisplayPhaseFinal,
		"s-pre-v3 assistant folding mismatch: count=%d entry=%+v", assistantCount, finalAsst)

	// Verify s-ext-tx external runtime projection & history.
	extSess := must(store.Get("s-ext-tx"))(t)
	mustOK(t, extSess.ReadExternal(ctx, func(st ExternalState) error {
		op := st.Projection.Operations["op-ext-1"]
		check(t, op != nil && op.Status == externaljournal.Completed && op.Tools["exec-1"].Finished != nil, "external projection = %+v", st.Projection)
		return nil
	}))
	extCanon := must(extSess.ReadCanonicalMessages(ctx))(t)
	check(t, len(extCanon) == 4, "external canonical messages = %d (want user + tool_call + tool_result + assistant)", len(extCanon))
}

func TestMigrateV090AbortsOnUnrecognizedJournalOrZeroYield(t *testing.T) {
	t.Run("unrecognized_journal_envelope_aborts_without_swap", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "sessions")
		mustOK(t, os.MkdirAll(dir, 0o700))
		writeTestJSONL(t, filepath.Join(dir, "s-future.jsonl"), "",
			map[string]any{"type": "session", "version": 3, "id": "s-future", "created_at": "2026-12-01T00:00:00Z"},
			map[string]any{"journal": "denova.conversation.future", "version": 1, "records": []any{map[string]any{"type": "message", "message": uMsg("hi")}}},
		)
		_, err := NewStore(dir)
		mustErr(t, err, errV09SystemicMigrationFailure, "unrecognized journal envelope")
		_, dbErr := os.Stat(filepath.Join(dir, sessionDBFilename))
		check(t, os.IsNotExist(dbErr), "sessions.db must not be published on systemic migration failure")
		_, srcErr := os.Stat(filepath.Join(dir, "s-future.jsonl"))
		check(t, srcErr == nil, "original jsonl must stay untouched on abort")
	})

	t.Run("zero_yield_unknown_records_abort_without_swap", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "sessions")
		mustOK(t, os.MkdirAll(dir, 0o700))
		writeTestJSONL(t, filepath.Join(dir, "s-zero.jsonl"), "",
			map[string]any{"type": "session", "version": 3, "id": "s-zero", "created_at": "2026-12-01T00:00:00Z"},
			map[string]any{"type": "completely_unknown_future_record", "payload": "important"},
		)
		_, err := NewStore(dir)
		mustErr(t, err, errV09SystemicMigrationFailure, "zero-yield non-empty session")
		_, dbErr := os.Stat(filepath.Join(dir, sessionDBFilename))
		check(t, os.IsNotExist(dbErr), "sessions.db must not be published on zero-yield abort")
		_, bakErr := os.Stat(filepath.Join(dir, v09BackupDirName))
		check(t, os.IsNotExist(bakErr), "backup dir must not be created when migration aborts before swap")
	})
}

func TestRepairV0100BrokenMigrationFromV090Backup(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "sessions")
	backupDir := filepath.Join(dir, v09BackupDirName)
	backupChildDir := filepath.Join(backupDir, "children")
	mustOK(t, os.MkdirAll(backupChildDir, 0o700))

	tOld0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	tOld1 := tOld0.Add(5 * time.Minute)
	tOld2 := tOld0.Add(15 * time.Minute)
	tMig := time.Date(2026, 12, 29, 12, 29, 21, 0, time.UTC)
	tPost1 := tMig.Add(5 * time.Minute)
	tPost2 := tMig.Add(6 * time.Minute)

	// Build realistic v0.9.0 backup files inside sessions.v0.9.0.bak/.
	writeFile(t, filepath.Join(backupDir, "active.json"), `{"active_id":"s-active-post"}`)

	// 1. default.jsonl: flat-only v3 (header title "新会话").
	writeTestJSONL(t, filepath.Join(backupDir, "default.jsonl"), "",
		map[string]any{"type": "session", "version": 3, "id": "default", "incarnation_id": "inc-default", "title": "新会话", "created_at": tOld0, "updated_at": tOld0},
		map[string]any{"type": "message", "message": uMsg("默认会话的第一句提问"), "created_at": tOld1},
		map[string]any{"type": "message", "message": aMsg("默认会话的回复"), "created_at": tOld1.Add(time.Second)},
	)

	// 2. s-empty-tx.jsonl: transaction-only session completely dropped by buggy v0.10.0.
	emptyTxPath := filepath.Join(backupDir, "s-empty-tx.jsonl")
	emptyTxKey := agentsession.Key{Namespace: "denova.writing.writing", ID: "proj:s-empty-tx"}
	cfgRestored := conversationconfig.Config{AgentKind: "writing", Runtime: &config.RuntimeSelection{Kind: config.RuntimeNative}}
	writeTestJSONL(t, emptyTxPath, "",
		map[string]any{"type": "session", "version": 3, "id": "s-empty-tx", "incarnation_id": "inc-empty-tx", "title": "新会话", "created_at": tOld0, "updated_at": tOld0},
	)
	appendV09JournalTx(t, emptyTxPath, "s-empty-tx", "inc-empty-tx",
		[]any{
			sessionjournal.Envelope{Type: sessionjournal.RecordType, Key: emptyTxKey, Revision: 1, Kind: "session.capability_set", Version: 1, Data: json.RawMessage(`{"capability":"agent.goal","state":{"objective":"Restored goal"}}`)},
			map[string]any{"type": "message", "message": uMsg("被丢弃的事务会话首句"), "created_at": tOld1},
		},
		[]any{
			map[string]any{"type": "message", "message": aMsg("事务会话完整回复"), "created_at": tOld1.Add(time.Second)},
			map[string]any{"type": "session_patch", "runtime_config": cfgRestored, "runtime_config_revision": 3, "updated_at": tOld2},
		},
	)

	// 3. s-hybrid.jsonl: flat prefix + transaction tail (s-UPu9 shape).
	hybridPath := filepath.Join(backupDir, "s-hybrid.jsonl")
	writeTestJSONL(t, hybridPath, "",
		map[string]any{"type": "session", "version": 3, "id": "s-hybrid", "incarnation_id": "inc-hybrid", "title": "新会话", "created_at": tOld0, "updated_at": tOld0},
		map[string]any{"type": "message", "message": uMsg("扁平前半段问题"), "created_at": tOld1},
	)
	appendV09JournalTx(t, hybridPath, "s-hybrid", "inc-hybrid",
		[]any{map[string]any{"type": "message", "message": aMsg("事务后半段回答"), "created_at": tOld2}},
	)

	// 4. s-active-post.jsonl: transaction-only session that ALSO received new writes in v0.10.0 (s-PM5Z shape).
	activePath := filepath.Join(backupDir, "s-active-post.jsonl")
	activeKey := agentsession.Key{Namespace: "denova.writing.writing", ID: "proj:s-active-post"}
	writeTestJSONL(t, activePath, "",
		map[string]any{"type": "session", "version": 3, "id": "s-active-post", "incarnation_id": "inc-active-v09", "title": "新会话", "created_at": tOld0, "updated_at": tOld0},
	)
	appendV09JournalTx(t, activePath, "s-active-post", "inc-active-v09",
		[]any{
			sessionjournal.Envelope{Type: sessionjournal.RecordType, Key: activeKey, Revision: 1, Kind: "session.capability_set", Version: 1, Data: json.RawMessage(`{"capability":"agent.goal","state":{"objective":"V09 Active Goal"}}`)},
			sessionjournal.Envelope{Type: sessionjournal.RecordType, Key: activeKey, Revision: 2, Kind: "session.capability_set", Version: 1, Data: json.RawMessage(`{"capability":"agent.compaction","state":{"version":2,"id":"c-v09","revision":1,"summary":"v09 summary","replacement_to":2}}`)},
			map[string]any{"type": "message", "message": uMsg("升级前的历史提问"), "created_at": tOld1},
		},
		[]any{
			map[string]any{"type": "message", "message": aMsg("升级前的历史回答"), "created_at": tOld2},
		},
	)

	// 5. s-deleted.jsonl: in backup, but user deleted it in v0.10.0 -> must stay deleted.
	deletedPath := filepath.Join(backupDir, "s-deleted.jsonl")
	writeTestJSONL(t, deletedPath, "",
		map[string]any{"type": "session", "version": 3, "id": "s-deleted", "incarnation_id": "inc-del", "title": "已删除会话", "created_at": tOld0, "updated_at": tOld0},
	)
	appendV09JournalTx(t, deletedPath, "s-deleted", "inc-del",
		[]any{map[string]any{"type": "message", "message": uMsg("不要复活我"), "created_at": tOld1}},
	)

	// 6. Missing child session in backup children/.
	childKey := agentsession.Key{Namespace: "task.reviewer", ID: "child-repair-1"}
	childHex := fmt.Sprintf("%x", sha256.Sum256([]byte(must(agentsession.CanonicalKey(childKey))(t))))
	writeFile(t, filepath.Join(backupChildDir, childHex+".manifest.json"), mustMarshalJSON(t, map[string]any{"version": 2, "key_sha256": childHex, "key": childKey}))
	writeTestJSONL(t, filepath.Join(backupChildDir, childHex+".jsonl"), "", map[string]any{
		"version": 2, "start": 0, "end": 1,
		"records": []agentsession.Record{{Kind: "turn.started", Version: 1, Data: json.RawMessage(`{"run_id":"child-r1","command_id":"child-c1","at":"2026-12-10T10:00:00Z"}`)}},
	})

	// Construct the broken v0.10.0 sessions.db directly (WITHOUT v0_9_migration_version).
	dbPath := filepath.Join(dir, sessionDBFilename)
	rawDB := must(openRawSessionDB(dir, dbPath))(t)
	var defaultOrigSeq int64
	mustOK(t, rawDB.withWriteTx(ctx, func(conn *sql.Conn) error {
		// Buggy v0.10.0 wrote migrated_from_v0_9 only.
		_, err := conn.ExecContext(ctx, `INSERT OR REPLACE INTO schema_meta(key, value) VALUES (?, ?)`, v09MigrationMetaKey, tMig.Format(time.RFC3339Nano))
		mustOK(t, err)

		// default: migrated flat entries, title stuck at "新会话".
		mustOK(t, upsertSessionHeaderTx(ctx, conn, sessionHeaderRow{ID: "default", Incarnation: "inc-default", Title: defaultSessionTitle, ContextRevision: 2, CreatedAt: tOld0, UpdatedAt: tOld1.Add(time.Second)}))
		defaultOrigSeq = must(insertMessageEntry(ctx, conn, "default", entryKindMessage, uMsg("默认会话的第一句提问"), MessageMetadata{ContextRevision: 1}, "", tOld1))(t)
		_, err = insertMessageEntry(ctx, conn, "default", entryKindMessage, aMsg("默认会话的回复"), MessageMetadata{ContextRevision: 2}, "", tOld1.Add(time.Second))
		mustOK(t, err)

		// s-empty-tx: header only, 0 entries, updated_at == created_at.
		mustOK(t, upsertSessionHeaderTx(ctx, conn, sessionHeaderRow{ID: "s-empty-tx", Incarnation: "inc-empty-tx", Title: defaultSessionTitle, CreatedAt: tOld0, UpdatedAt: tOld0}))

		// s-hybrid: ONLY flat prefix migrated (created_at < tMig), tx tail missing.
		mustOK(t, upsertSessionHeaderTx(ctx, conn, sessionHeaderRow{ID: "s-hybrid", Incarnation: "inc-hybrid", Title: defaultSessionTitle, ContextRevision: 1, CreatedAt: tOld0, UpdatedAt: tOld1}))
		_, err = insertMessageEntry(ctx, conn, "s-hybrid", entryKindMessage, uMsg("扁平前半段问题"), MessageMetadata{ContextRevision: 1}, "", tOld1)
		mustOK(t, err)

		// s-active-post: 0 v0.9.0 entries + new post-0.10.0 entries, KV, and agent_session!
		mustOK(t, upsertSessionHeaderTx(ctx, conn, sessionHeaderRow{ID: "s-active-post", Incarnation: "inc-active-v09", Title: "升级后的新提问", ContextRevision: 2, CreatedAt: tOld0, UpdatedAt: tPost2}))
		postSeq1 := must(insertMessageEntry(ctx, conn, "s-active-post", entryKindMessage, uMsg("升级后的新提问"), MessageMetadata{ContextRevision: 1}, "", tPost1))(t)
		postSeq2 := must(insertMessageEntry(ctx, conn, "s-active-post", entryKindMessage, aMsg("升级后的新回答"), MessageMetadata{ContextRevision: 2}, "", tPost2))(t)
		_, err = conn.ExecContext(ctx, `INSERT INTO session_kv_records(session_id, key, revision, value_json, updated_at) VALUES ('s-active-post', 'configuration', 1, '{"post":true}', ?)`, tPost2.UnixNano())
		mustOK(t, err)
		normActive, ckActive, err := normalizeAgentKey(activeKey)
		mustOK(t, err)
		_, err = appendAgentRecordsWithSeqTx(ctx, nil, conn, normActive, ckActive, "s-active-post", false, 0, []agentsession.Record{
			{Kind: "session.capability_set", Version: 1, Data: json.RawMessage(`{"capability":"agent.todo","state":{"items":[{"id":"t1","content":"post todo"}]}}`)},
			{Kind: "session.capability_set", Version: 1, Data: json.RawMessage(`{"capability":"agent.elision","state":{"version":1,"revision":1,"replacements":[{"message_index":0}]}}`)},
			{Kind: "turn.started", Version: 1, Data: json.RawMessage(`{"run_id":"post-run","command_id":"post-cmd","at":"2026-12-29T12:34:21Z"}`)},
			{Kind: "turn.finished", Version: 1, Data: json.RawMessage(`{"run_id":"post-run","command_id":"post-cmd","status":"completed","at":"2026-12-29T12:35:21Z"}`)},
		}, []int64{postSeq1, postSeq1, postSeq1, postSeq2})
		mustOK(t, err)
		_, err = conn.ExecContext(ctx, `UPDATE agent_sessions SET updated_at = ? WHERE canonical_key = ?`, tPost2.UnixNano(), ckActive)
		mustOK(t, err)

		// s-new-v010: brand-new session created in v0.10.0 (not in backup).
		mustOK(t, upsertSessionHeaderTx(ctx, conn, sessionHeaderRow{ID: "s-new-v010", Incarnation: "inc-new-v010", Title: "全新0.10会话", ContextRevision: 1, CreatedAt: tPost1, UpdatedAt: tPost1}))
		_, err = insertMessageEntry(ctx, conn, "s-new-v010", entryKindMessage, uMsg("0.10新建内容"), MessageMetadata{ContextRevision: 1}, "", tPost1)
		return err
	}))
	mustOK(t, rawDB.closeNow())

	// Open with fixed NewStore -> triggers automatic one-shot repair!
	store := newTestStore(t, dir)

	// Verify pre-repair DB backup exists and v0.9.0 backup directory is untouched.
	_ = must(os.Stat(dbPath + ".pre-v0.9-repair.bak"))(t)
	_ = must(os.Stat(filepath.Join(backupDir, "s-empty-tx.jsonl")))(t)

	db := must(store.ensureDB())(t)
	ver, hasVer, err := queryScalar[string](ctx, db.reader, `SELECT value FROM schema_meta WHERE key = ?`, v09MigrationVersionMetaKey)
	mustOK(t, err)
	repairedAt1, hasRepaired, err := queryScalar[string](ctx, db.reader, `SELECT value FROM schema_meta WHERE key = ?`, v09RepairMetaKey)
	mustOK(t, err)
	check(t, hasVer && ver == v09MigrationVersionCurrent && hasRepaired && repairedAt1 != "", "repair meta missing: ver=%q repaired=%q", ver, repairedAt1)

	// 1. default: title backfilled, existing entry seq untouched (no unnecessary rewrite).
	defSess := must(store.Get("default"))(t)
	check(t, defSess.Title() == "默认会话的第一句提问", "default title = %q", defSess.Title())
	gotDefSeq, _, err := queryScalar[int64](ctx, db.reader, `SELECT MIN(seq) FROM session_entries WHERE session_id = 'default'`)
	mustOK(t, err)
	check(t, gotDefSeq == defaultOrigSeq, "default entries were rewritten unexpectedly: got=%d want=%d", gotDefSeq, defaultOrigSeq)

	// 2. s-empty-tx: fully restored from backup transactions.
	emptyTxSess := must(store.Get("s-empty-tx"))(t)
	emptyTxMsgs := emptyTxSess.GetEffectiveMessages()
	check(t, len(emptyTxMsgs) == 2 && emptyTxMsgs[0].Content == "被丢弃的事务会话首句" && emptyTxMsgs[1].Content == "事务会话完整回复", "s-empty-tx msgs = %#v", emptyTxMsgs)
	check(t, emptyTxSess.Title() == "被丢弃的事务会话首句", "s-empty-tx title = %q", emptyTxSess.Title())
	rcSnap, hasRC := emptyTxSess.RuntimeConfig()
	check(t, hasRC && rcSnap.Revision == 3, "s-empty-tx runtime config = %+v", rcSnap)
	goalRaw, hasGoal, err := emptyTxSess.LoadCapability(ctx, emptyTxKey, "agent.goal")
	mustOK(t, err)
	check(t, hasGoal && strings.Contains(string(goalRaw), "Restored goal"), "s-empty-tx goal = %s", string(goalRaw))

	// 3. s-hybrid: flat prefix + tx tail restored with exact 2 messages (no duplicates!).
	hybridSess := must(store.Get("s-hybrid"))(t)
	hybridMsgs := hybridSess.GetEffectiveMessages()
	check(t, len(hybridMsgs) == 2 && hybridMsgs[0].Content == "扁平前半段问题" && hybridMsgs[1].Content == "事务后半段回答", "s-hybrid msgs = %#v", hybridMsgs)
	check(t, hybridSess.Title() == "扁平前半段问题", "s-hybrid title = %q", hybridSess.Title())

	// 4. s-active-post: v0.9.0 history prepended BEFORE post-0.10.0 writes, both preserved!
	activeSess := must(store.Get("s-active-post"))(t)
	activeMsgs := activeSess.GetEffectiveMessages()
	check(t, len(activeMsgs) == 4 &&
		activeMsgs[0].Content == "升级前的历史提问" &&
		activeMsgs[1].Content == "升级前的历史回答" &&
		activeMsgs[2].Content == "升级后的新提问" &&
		activeMsgs[3].Content == "升级后的新回答",
		"s-active-post spliced msgs = %#v", activeMsgs)
	check(t, activeSess.Title() == "升级前的历史提问", "s-active-post title = %q (want original turn-1 v0.9 title)", activeSess.Title())
	kvVal, kvRev, err := activeSess.PlatformRecord(ctx, "configuration")
	mustOK(t, err)
	check(t, kvRev > 0 && string(kvVal) == `{"post":true}`, "s-active-post post KV = %s rev=%d", string(kvVal), kvRev)
	// Verify agent capabilities: v0.9 goal & compaction kept, post todo kept, stale 0-based post elision dropped.
	activeGoal, okGoal, err := activeSess.LoadCapability(ctx, activeKey, "agent.goal")
	mustOK(t, err)
	activeComp, okComp, err := activeSess.LoadCapability(ctx, activeKey, "agent.compaction")
	mustOK(t, err)
	activeTodo, okTodo, err := activeSess.LoadCapability(ctx, activeKey, "agent.todo")
	mustOK(t, err)
	_, okElision, err := activeSess.LoadCapability(ctx, activeKey, "agent.elision")
	mustOK(t, err)
	check(t, okGoal && strings.Contains(string(activeGoal), "V09 Active Goal") &&
		okComp && strings.Contains(string(activeComp), "v09 summary") &&
		okTodo && strings.Contains(string(activeTodo), "post todo") &&
		!okElision,
		"s-active-post capabilities mismatch: goal=%v comp=%v todo=%v elision=%v", okGoal, okComp, okTodo, okElision)
	// Continued writes after repair must work cleanly.
	mustOK(t, activeSess.Append(uMsg("修复后继续对话")))
	check(t, len(activeSess.GetEffectiveMessages()) == 5, "post-repair append count = %d", len(activeSess.GetEffectiveMessages()))

	// 5. s-new-v010 preserved, s-deleted stays deleted, active_id & child restored.
	check(t, store.Exists("s-new-v010") && !store.Exists("s-deleted"), "new=%v deleted=%v", store.Exists("s-new-v010"), store.Exists("s-deleted"))
	check(t, must(store.ActiveID())(t) == "s-active-post", "active_id = %q", must(store.ActiveID())(t))
	childKeys := must(ListStoreAgentKeys(ctx, dir, "", true))(t)
	check(t, len(childKeys) == 1 && childKeys[0].ID == "child-repair-1", "restored children = %#v", childKeys)

	// 6. Verify list ordering reflects restored UpdatedAt (s-active-post newest, s-empty-tx > default).
	metas := must(store.List("s-active-post"))(t)
	metaByID := map[string]SessionMeta{}
	for _, m := range metas {
		metaByID[m.ID] = m
	}
	check(t, metaByID["s-empty-tx"].UpdatedAt.Equal(tOld2), "s-empty-tx updated_at = %v, want %v", metaByID["s-empty-tx"].UpdatedAt, tOld2)
	check(t, metaByID["s-hybrid"].UpdatedAt.Equal(tOld2), "s-hybrid updated_at = %v, want %v", metaByID["s-hybrid"].UpdatedAt, tOld2)

	// 7. Idempotency: closing and reopening must NOT re-run repair.
	reopened, _ := closeReopen(t, store, dir, "s-active-post")
	reopenedDB := must(reopened.ensureDB())(t)
	repairedAt2, _, err := queryScalar[string](ctx, reopenedDB.reader, `SELECT value FROM schema_meta WHERE key = ?`, v09RepairMetaKey)
	mustOK(t, err)
	check(t, repairedAt2 == repairedAt1, "repair re-ran on second open: %q != %q", repairedAt2, repairedAt1)
}

func TestRepairV0100SkipsGracefullyWhenBackupMissing(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "sessions")
	mustOK(t, os.MkdirAll(dir, 0o700))
	dbPath := filepath.Join(dir, sessionDBFilename)

	rawDB := must(openRawSessionDB(dir, dbPath))(t)
	mustOK(t, rawDB.withWriteTx(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, `INSERT OR REPLACE INTO schema_meta(key, value) VALUES (?, ?)`, v09MigrationMetaKey, time.Now().UTC().Format(time.RFC3339Nano))
		return err
	}))
	mustOK(t, rawDB.closeNow())

	store := newTestStore(t, dir)
	db := must(store.ensureDB())(t)
	_, hasVer, err := queryScalar[string](ctx, db.reader, `SELECT value FROM schema_meta WHERE key = ?`, v09MigrationVersionMetaKey)
	mustOK(t, err)
	check(t, !hasVer, "must not mark v0_9_migration_version when backup dir was missing")
}

func TestRepairV0100BackupIncludesCommittedWAL(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, sessionDBFilename)
	db := must(openRawSessionDB(dir, path))(t)
	defer db.closeNow()
	backup := filepath.Join(dir, v09BackupDirName)
	mustOK(t, os.Mkdir(backup, 0700))
	_, err := db.writer.Exec("PRAGMA busy_timeout=0")
	mustOK(t, err)
	reader := must(db.reader.Begin())(t)
	defer reader.Rollback()
	var n int
	mustOK(t, reader.QueryRow("SELECT count(*) FROM schema_meta").Scan(&n))
	_, err = db.writer.Exec("INSERT INTO schema_meta(key,value) VALUES (?,?)", v09MigrationMetaKey, time.Now().UTC().Format(time.RFC3339Nano))
	mustOK(t, err)
	mustOK(t, maybeRepairV09Migration(dir, path, db))
	snapshot := must(sql.Open("sqlite", path+".pre-v0.9-repair.bak"))(t)
	defer snapshot.Close()
	mustOK(t, snapshot.QueryRow("SELECT count(*) FROM schema_meta WHERE key=?", v09MigrationMetaKey).Scan(&n))
	check(t, n == 1, "backup lost committed WAL data")
}
