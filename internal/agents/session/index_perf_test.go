package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"denova/config"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/sessionjournal"

	"github.com/alfredxw/denova/agent"
	agentsession "github.com/alfredxw/denova/agent/session"
)

func marshalAgentRec(t *testing.T, kind string, data any) agentsession.Record {
	t.Helper()
	raw, err := json.Marshal(data)
	mustOK(t, err)
	return agentsession.Record{Kind: kind, Version: 1, Data: raw}
}

func TestNativeRecoveryCheckpointDeferredDuringActiveRunAndCrashRecovered(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	store, sess := openTestSession(t, dir, "native-deferred")
	key := agentsession.Key{Namespace: "denova.writing.writing", ID: sess.ID}
	ck := must(agentsession.CanonicalKey(key))(t)

	logHandle := must(OpenStoreAgentLog(ctx, dir, "", sess.ID, "", key))(t)
	defer logHandle.Close()

	var rev agentsession.Revision
	appendRec := func(kind string, data any) {
		t.Helper()
		var err error
		rev, err = logHandle.Append(ctx, rev, marshalAgentRec(t, kind, data))
		mustOK(t, err)
	}

	// Start a run with 12 tool steps carrying large payloads.
	appendRec("session.input", map[string]any{
		"receipt": map[string]any{"command_id": "cmd-1", "run_id": "run-1", "cursor": 1},
		"kind":    "run",
		"hash":    "h-cmd-1",
	})
	appendRec("turn.started", map[string]any{"run_id": "run-1", "command_id": "cmd-1", "at": time.Now().UTC()})
	bigBody := strings.Repeat("tool-body-payload-", 1024)
	for i := range 12 {
		callID := fmt.Sprintf("call-%02d", i)
		appendRec("turn.tool", map[string]any{
			"run_id": "run-1", "cycle": 1, "call_id": callID, "name": "read",
			"arguments": json.RawMessage(`{"path":"chapter.md"}`), "started": true,
		})
		appendRec("turn.tool", map[string]any{
			"run_id": "run-1", "cycle": 1, "call_id": callID, "name": "read",
			"arguments": json.RawMessage(`{"path":"chapter.md"}`), "started": true,
			"result":    map[string]any{"status": "success", "model_content": bigBody, "display_content": bigBody},
		})
	}

	// Verify mid-run appends never wrote recovery_json to SQLite.
	db := must(store.ensureDB())(t)
	var dbRev, dbRecRev int64
	var dbRecJSON string
	mustOK(t, db.reader.QueryRowContext(ctx, `SELECT revision, recovery_revision, recovery_json FROM agent_sessions WHERE canonical_key = ?`, ck).Scan(&dbRev, &dbRecRev, &dbRecJSON))
	check(t, dbRev == int64(rev) && dbRecRev == 0 && dbRecJSON == "", "mid-run wrote recovery_json: rev=%d recRev=%d jsonLen=%d", dbRev, dbRecRev, len(dbRecJSON))

	// Verify rollback safety: an invalid record must fail without poisoning recovery cache.
	_, err := logHandle.Append(ctx, rev, agentsession.Record{Kind: "unsupported.kind", Version: 1, Data: json.RawMessage(`{}`)})
	mustErr(t, err, nil, "invalid agent record kind")

	// Simulate crash / cold reopen mid-run: Recovery() must reconstruct all 12 tools from tail.
	mustOK(t, logHandle.Close())
	store, sess = closeReopen(t, store, dir, "native-deferred")
	logHandle = must(OpenStoreAgentLog(ctx, dir, "", sess.ID, "", key))(t)
	defer logHandle.Close()
	recovered := must(logHandle.(agent.RecoveryLog).Recovery(ctx))(t)
	check(t, recovered.Revision == rev && recovered.Inputs["cmd-1"].Hash == "h-cmd-1", "cold mid-run recovery mismatch: rev=%d want=%d", recovered.Revision, rev)
	check(t, recovered.Records["turn.tool:run-1:call-11"].Record.Kind == "turn.tool", "cold mid-run recovery lost tool record")

	// Settle the run: recovery_json should flush once now with retired tool bodies stripped.
	appendRec("turn.finished", map[string]any{
		"run_id": "run-1", "command_id": "cmd-1", "status": "completed", "output": "final-output-body", "at": time.Now().UTC(),
	})
	db = must(store.ensureDB())(t)
	mustOK(t, db.reader.QueryRowContext(ctx, `SELECT revision, recovery_revision, recovery_json FROM agent_sessions WHERE canonical_key = ?`, ck).Scan(&dbRev, &dbRecRev, &dbRecJSON))
	check(t, dbRev == int64(rev) && dbRecRev == int64(rev) && dbRecJSON != "", "settlement did not flush recovery_json: rev=%d recRev=%d", dbRev, dbRecRev)
	check(t, !strings.Contains(dbRecJSON, "tool-body-payload-"), "settled recovery_json leaked retired tool body")

	// Start turn 2, crash mid-turn, and verify recovery starts from turn 1's checkpoint + tail only.
	settledRev := int64(rev)
	appendRec("session.input", map[string]any{
		"receipt": map[string]any{"command_id": "cmd-2", "run_id": "run-2", "cursor": 2},
		"kind":    "run",
		"hash":    "h-cmd-2",
	})
	appendRec("turn.started", map[string]any{"run_id": "run-2", "command_id": "cmd-2", "at": time.Now().UTC()})
	appendRec("turn.tool", map[string]any{
		"run_id": "run-2", "cycle": 1, "call_id": "call-t2", "name": "write",
		"arguments": json.RawMessage(`{"path":"ch2.md"}`), "started": true,
	})
	mustOK(t, db.reader.QueryRowContext(ctx, `SELECT revision, recovery_revision FROM agent_sessions WHERE canonical_key = ?`, ck).Scan(&dbRev, &dbRecRev))
	check(t, dbRev == int64(rev) && dbRecRev == settledRev, "turn 2 mid-run overwrote settled recovery_revision: rev=%d recRev=%d want=%d", dbRev, dbRecRev, settledRev)
	recovered2 := must(logHandle.(agent.RecoveryLog).Recovery(ctx))(t)
	check(t, recovered2.Revision == rev && recovered2.Inputs["cmd-1"].Hash == "h-cmd-1" && recovered2.Records["turn.tool:run-2:call-t2"].Record.Kind == "turn.tool", "tail recovery mismatch")

	// Periodic idle capability checkpoints flush at recoveryCheckpointInterval without rewriting every step.
	idleKey := agentsession.Key{Namespace: "denova.external.control", ID: sess.ID}
	idleCK := must(agentsession.CanonicalKey(idleKey))(t)
	for i := range recoveryCheckpointInterval - 1 {
		setCap(t, sess, idleKey, map[string]json.RawMessage{
			fmt.Sprintf("denova.external.receipt.v1/c-%03d", i): json.RawMessage(`{"ok":true}`),
		})
	}
	mustOK(t, db.reader.QueryRowContext(ctx, `SELECT revision, recovery_revision FROM agent_sessions WHERE canonical_key = ?`, idleCK).Scan(&dbRev, &dbRecRev))
	check(t, dbRev == recoveryCheckpointInterval-1 && dbRecRev == 0, "idle stream flushed early: rev=%d recRev=%d", dbRev, dbRecRev)
	setCap(t, sess, idleKey, map[string]json.RawMessage{"denova.external.receipt.v1/trigger": json.RawMessage(`{"ok":true}`)})
	mustOK(t, db.reader.QueryRowContext(ctx, `SELECT revision, recovery_revision FROM agent_sessions WHERE canonical_key = ?`, idleCK).Scan(&dbRev, &dbRecRev))
	check(t, dbRev == recoveryCheckpointInterval && dbRecRev == recoveryCheckpointInterval, "idle stream missed periodic checkpoint: rev=%d recRev=%d", dbRev, dbRecRev)
}

func TestExternalIndexTablesNoOverlayDoubleWriteAndPagedHistoryAcrossClear(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	store, cfg := newTestStore(t, dir), testCodexConfig(config.AgentKindGeneral, "codex-model")
	sess := must(store.GetOrCreateWithRuntimeConfig("ext-indexed", cfg))(t)
	eng := cfg.Engine()

	// Run 6 operations with tools + asks + guidance before clear, then 6 operations after clear.
	for i := range 6 {
		opID, cmdID := fmt.Sprintf("op-pre-%02d", i), fmt.Sprintf("cmd-pre-%02d", i)
		extAccept(t, sess, 1, eng, opID, cmdID, "in-"+opID, "Pre prompt "+opID)
		extToolStart(t, sess, 1, opID, "tool-"+opID, "read", `{"path":"a.md"}`)
		extToolFinish(t, sess, 1, opID, "tool-"+opID, "result-"+opID, nil)
		if i == 2 {
			extToolStart(t, sess, 1, opID, "ask-pre", "ask", `{"questions":[{"id":"q1","prompt":"Style?"}]}`)
			extToolFinish(t, sess, 1, opID, "ask-pre", `{"schema":"ask.result.v1","id":"ask-ask-pre","status":"answered","answers":[{"question_id":"q1","custom_input":"Crisp"}]}`, nil)
		}
		extClose(t, sess, 1, opID, externaljournal.Closed{Status: externaljournal.Completed, MessageID: "out-" + opID, AgentKind: config.AgentKindGeneral}, "Done "+opID)
	}
	mustOK(t, appendReleasedClearMarker(sess))
	for i := range 6 {
		opID, cmdID := fmt.Sprintf("op-post-%02d", i), fmt.Sprintf("cmd-post-%02d", i)
		extAccept(t, sess, 1, eng, opID, cmdID, "in-"+opID, "Post prompt "+opID)
		extToolStart(t, sess, 1, opID, "tool-"+opID, "bash", `{"command":"ls"}`)
		extToolFinish(t, sess, 1, opID, "tool-"+opID, "post-result-"+opID, nil)
		extClose(t, sess, 1, opID, externaljournal.Closed{Status: externaljournal.Completed, MessageID: "out-" + opID, AgentKind: config.AgentKindGeneral}, "Done "+opID)
	}

	// Verify zero overlay_json double-write and exact index table counts.
	db := must(store.ensureDB())(t)
	var nonEmptyOverlays, opCount, toolCount int
	mustOK(t, db.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_entries WHERE session_id = ? AND kind = 'external' AND overlay_json != ''`, sess.ID).Scan(&nonEmptyOverlays))
	mustOK(t, db.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_operations WHERE session_id = ?`, sess.ID).Scan(&opCount))
	mustOK(t, db.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_operation_tools WHERE session_id = ? AND finished_seq > 0`, sess.ID).Scan(&toolCount))
	check(t, nonEmptyOverlays == 0, "expected zero overlay_json writes, got %d", nonEmptyOverlays)
	check(t, opCount == 12 && toolCount == 13, "index counts mismatch: ops=%d tools=%d", opCount, toolCount)

	// Verify ReadExternal sees only post-clear operations while ReadHistoryPage resolves both pre- and post-clear tools & asks.
	withExt(t, sess, func(st ExternalState) {
		check(t, len(st.Projection.Operations) == 6, "post-clear projection ops = %d, want 6", len(st.Projection.Operations))
		check(t, st.Projection.Operations["op-pre-00"] == nil && st.Projection.Operations["op-post-05"] != nil, "wrong clear boundary in external projection")
	})
	allEntries, _ := readAllHistoryPages(t, sess, 10, nil)
	byID := map[string]HistoryEntry{}
	for _, e := range allEntries {
		if e.ID != "" {
			byID[e.ID] = e
		}
	}
	check(t, byID["tool-op-pre-00"].Status == "success" && byID["tool-op-pre-00"].Result == "result-op-pre-00", "pre-clear tool result lost: %+v", byID["tool-op-pre-00"])
	check(t, byID["tool-op-post-05"].Status == "success" && byID["tool-op-post-05"].Result == "post-result-op-post-05", "post-clear tool result lost: %+v", byID["tool-op-post-05"])
	check(t, byID["ask-ask-pre"].Ask != nil && byID["ask-ask-pre"].Ask.Status == AskAnswered && byID["ask-ask-pre"].Ask.AgentCommandID == "cmd-pre-02", "pre-clear ask metadata lost: %+v", byID["ask-ask-pre"])

	// Verify idle check rejects runtime switch while an external tool is open, then succeeds once finished.
	extAccept(t, sess, 1, eng, "op-busy", "cmd-busy", "in-busy", "Busy")
	extToolStart(t, sess, 1, "op-busy", "tool-busy", "read", `{}`)
	_, err := sess.SetRuntimeConfig(testRuntimeConfig(config.AgentKindGeneral), 1)
	mustErr(t, err, externaljournal.ErrBusy, "runtime switch during running op")
	extClose(t, sess, 1, "op-busy", externaljournal.Closed{Status: externaljournal.Interrupted}, "")
	_, err = sess.SetRuntimeConfig(testRuntimeConfig(config.AgentKindGeneral), 1)
	mustErr(t, err, externaljournal.ErrBusy, "runtime switch during unsettled tool")
	extToolFinish(t, sess, 1, "op-busy", "tool-busy", "done", nil)
	_ = must(sess.SetRuntimeConfig(testRuntimeConfig(config.AgentKindGeneral), 1))(t)
}

func TestMigrateSessionDBV2ToV3BackupAndBackfill(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	dbPath := filepath.Join(dir, sessionDBFilename)

	// Build a genuine v2 sessions.db with the legacy schema (no external_* tables, no recovery_revision/last_context_seq).
	rawDB, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath)+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)")
	mustOK(t, err)
	const v2Schema = `
CREATE TABLE schema_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE store_state (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE sessions (id TEXT PRIMARY KEY, incarnation TEXT NOT NULL, title TEXT NOT NULL DEFAULT '', parent_session_id TEXT NOT NULL DEFAULT '', branch_entry_id TEXT NOT NULL DEFAULT '', runtime_config_json TEXT NOT NULL DEFAULT '', runtime_config_revision INTEGER NOT NULL DEFAULT 0, context_revision INTEGER NOT NULL DEFAULT 0, clear_after_seq INTEGER NOT NULL DEFAULT 0, pending_interrupt_json TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE TABLE session_entries (seq INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE, entry_id TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, role TEXT NOT NULL DEFAULT '', run_id TEXT NOT NULL DEFAULT '', command_id TEXT NOT NULL DEFAULT '', operation_id TEXT NOT NULL DEFAULT '', cycle INTEGER NOT NULL DEFAULT 0, commit_hash TEXT NOT NULL DEFAULT '', batch_seq INTEGER NOT NULL DEFAULT -1, context_revision INTEGER NOT NULL DEFAULT 0, is_visible INTEGER NOT NULL DEFAULT 0, is_canonical INTEGER NOT NULL DEFAULT 0, search_text TEXT NOT NULL DEFAULT '', payload_json TEXT NOT NULL, overlay_json TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL);
CREATE TABLE session_kv_records (session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE, key TEXT NOT NULL, revision INTEGER NOT NULL, value_json TEXT NOT NULL, updated_at INTEGER NOT NULL, PRIMARY KEY (session_id, key));
CREATE TABLE agent_sessions (canonical_key TEXT PRIMARY KEY, key_json TEXT NOT NULL, session_id TEXT NOT NULL DEFAULT '', is_child INTEGER NOT NULL DEFAULT 0, revision INTEGER NOT NULL DEFAULT 0, recovery_json TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL);
CREATE TABLE agent_log_records (canonical_key TEXT NOT NULL REFERENCES agent_sessions(canonical_key) ON DELETE CASCADE, revision INTEGER NOT NULL, kind TEXT NOT NULL, version INTEGER NOT NULL, after_entry_seq INTEGER NOT NULL DEFAULT 0, data_json TEXT NOT NULL, PRIMARY KEY (canonical_key, revision));
CREATE TABLE agent_capabilities (canonical_key TEXT NOT NULL REFERENCES agent_sessions(canonical_key) ON DELETE CASCADE, capability TEXT NOT NULL, state_json TEXT NOT NULL, revision INTEGER NOT NULL, PRIMARY KEY (canonical_key, capability));
PRAGMA user_version = 2;`
	_, err = rawDB.ExecContext(ctx, v2Schema)
	mustOK(t, err)

	now := time.Now().UTC()
	extCfg := testCodexConfig(config.AgentKindIDE, "legacy-codex")
	cfgJSON := mustMarshalJSON(t, extCfg)
	_, err = rawDB.ExecContext(ctx, `INSERT INTO sessions (id, incarnation, title, runtime_config_json, runtime_config_revision, context_revision, clear_after_seq, created_at, updated_at) VALUES ('s-v2', 'inc-v2', 'Legacy', ?, 1, 2, 0, ?, ?)`, cfgJSON, now.UnixNano(), now.UnixNano())
	mustOK(t, err)

	insEntry := func(entryID, kind, role, opID string, visible, canonical int, payload any) int64 {
		t.Helper()
		res, err := rawDB.ExecContext(ctx, `INSERT INTO session_entries (session_id, entry_id, kind, role, run_id, operation_id, is_visible, is_canonical, payload_json, overlay_json, created_at) VALUES ('s-v2', ?, ?, ?, ?, ?, ?, ?, ?, '', ?)`,
			entryID, kind, role, opID, opID, visible, canonical, mustMarshalJSON(t, payload), now.UnixNano())
		mustOK(t, err)
		seq, err := res.LastInsertId()
		mustOK(t, err)
		return seq
	}
	insEntry("in-1", entryKindMessage, "user", "op-1", 1, 1, messageEntryPayload{Type: entryKindMessage, CreatedAt: now, Message: *uMsg("hello"), MessageMetadata: MessageMetadata{MessageID: "in-1", RunID: "op-1", ContextRevision: 1}})
	accRec := must(externaljournal.NewRecord(externaljournal.OperationAccepted, "op-1", 1, externaljournal.Accepted{CommandID: "c-1", Fingerprint: "fp-1", Runtime: extCfg.Engine(), InputMessageID: "in-1"}))(t)
	insEntry("", entryKindExternal, string(externaljournal.OperationAccepted), "op-1", 0, 0, accRec)
	startRec := must(externaljournal.NewRecord(externaljournal.ToolStarted, "op-1", 1, externaljournal.StartedTool{ExecutionID: "t-1", Tool: "read", Recovery: externaljournal.ReadOnly, Arguments: json.RawMessage(`{"path":"ch1.md"}`)}))(t)
	insEntry("t-1", entryKindExternal, string(externaljournal.ToolStarted), "op-1", 1, 0, startRec)
	finRec := must(externaljournal.NewRecord(externaljournal.ToolFinished, "op-1", 1, externaljournal.FinishedTool{ExecutionID: "t-1", Success: true, Result: "legacy-tool-result"}))(t)
	insEntry("t-1", entryKindExternal, string(externaljournal.ToolFinished), "op-1", 0, 1, finRec)
	insEntry("out-1", entryKindMessage, "assistant", "op-1", 1, 1, messageEntryPayload{Type: entryKindMessage, CreatedAt: now, Message: *aMsg("world"), MessageMetadata: MessageMetadata{MessageID: "out-1", RunID: "op-1", ContextRevision: 2}})
	closeRec := must(externaljournal.NewRecord(externaljournal.OperationClosed, "op-1", 1, externaljournal.Closed{Status: externaljournal.Completed, MessageID: "out-1", AgentKind: config.AgentKindIDE}))(t)
	insEntry("", entryKindExternal, string(externaljournal.OperationClosed), "op-1", 0, 0, closeRec)
	ckptRec := must(externaljournal.NewRecord(externaljournal.ContextCheckpoint, "", 1, externaljournal.Checkpoint{Version: 2, Summary: "legacy summary", SourceStart: 1, SourceEnd: 5, SourceHash: "h1", Runtime: config.RuntimeCodex, EngineVersion: "v1"}))(t)
	ckptSeq := insEntry("", entryKindExternal, string(externaljournal.ContextCheckpoint), "", 0, 0, ckptRec)

	// Populate a legacy Native agent_sessions row with recovery_json at revision 1.
	nativeKey := agentsession.Key{Namespace: "denova.writing.writing", ID: "s-v2"}
	nativeCK := must(agentsession.CanonicalKey(nativeKey))(t)
	capRec := marshalAgentRec(t, "session.capability_set", capabilityPayload{Capability: "agent.todo", State: json.RawMessage(`{"items":[]}`)})
	capRec.Revision = 1
	var legacyIdx agent.RecoveryIndex
	mustOK(t, legacyIdx.Apply(capRec))
	_, err = rawDB.ExecContext(ctx, `INSERT INTO agent_sessions (canonical_key, key_json, session_id, is_child, revision, recovery_json, updated_at) VALUES (?, ?, 's-v2', 0, 1, ?, ?)`,
		nativeCK, mustMarshalJSON(t, nativeKey), mustMarshalJSON(t, legacyIdx), now.UnixNano())
	mustOK(t, err)
	_, err = rawDB.ExecContext(ctx, `INSERT INTO agent_log_records (canonical_key, revision, kind, version, after_entry_seq, data_json) VALUES (?, 1, ?, 1, 0, ?)`,
		nativeCK, capRec.Kind, string(capRec.Data))
	mustOK(t, err)
	mustOK(t, rawDB.Close())

	// Open with v3 Store and verify backup, user_version, backfill, and continued operations.
	store, sess := reopenTestSession(t, dir, "s-v2")
	_, err = os.Stat(dbPath + ".v2.bak")
	check(t, err == nil, "missing v2 migration backup: %v", err)

	db := must(store.ensureDB())(t)
	var userVer int
	mustOK(t, db.reader.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&userVer))
	check(t, userVer == sessionSchemaUserVer, "user_version = %d, want %d", userVer, sessionSchemaUserVer)

	var recRev int64
	mustOK(t, db.reader.QueryRowContext(ctx, `SELECT recovery_revision FROM agent_sessions WHERE canonical_key = ?`, nativeCK).Scan(&recRev))
	check(t, recRev == 1, "backfilled recovery_revision = %d, want 1", recRev)

	withExt(t, sess, func(st ExternalState) {
		op := st.Projection.Operations["op-1"]
		check(t, op != nil && op.Status == externaljournal.Completed && op.Tools["t-1"].Finished != nil, "migrated external projection invalid: %#v", op)
		check(t, st.Projection.Checkpoint != nil && int64(st.Projection.Checkpoint.Cursor) == ckptSeq, "migrated checkpoint mismatch: %#v", st.Projection.Checkpoint)
		check(t, int64(st.ContextCursor) == ckptSeq, "migrated ContextCursor = %d, want %d", st.ContextCursor, ckptSeq)
	})
	hist := historyByID(t, sess)
	check(t, hist["t-1"].Status == "success" && hist["t-1"].Result == "legacy-tool-result", "migrated history tool mismatch: %+v", hist["t-1"])

	// Continue writing new external operation after migration.
	extAccept(t, sess, 1, extCfg.Engine(), "op-2", "c-2", "in-2", "after migration")
	extClose(t, sess, 1, "op-2", externaljournal.Closed{Status: externaljournal.Completed, MessageID: "out-2"}, "ok")
	store, sess = closeReopen(t, store, dir, "s-v2")
	withExt(t, sess, func(st ExternalState) {
		check(t, len(st.Projection.Operations) == 2 && st.Projection.Operations["op-2"].Status == externaljournal.Completed, "post-migration op lost")
	})
}

func TestConcurrentSessionsWriteAndRecoveryRace(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	store := newTestStore(t, dir)
	nativeSess := must(store.GetOrCreate("conc-native"))(t)
	extCfg := testCodexConfig(config.AgentKindGeneral, "codex-conc")
	extSess := must(store.GetOrCreateWithRuntimeConfig("conc-ext", extCfg))(t)

	var wg sync.WaitGroup
	errs := make(chan error, 4)

	// Goroutine 1: Native session appends a multi-tool turn + settles.
	wg.Add(1)
	go func() {
		defer wg.Done()
		key := agentsession.Key{Namespace: "denova.writing.writing", ID: nativeSess.ID}
		logHandle, err := OpenStoreAgentLog(ctx, dir, "", nativeSess.ID, "", key)
		if err != nil {
			errs <- err
			return
		}
		defer logHandle.Close()
		var rev agentsession.Revision
		recs := []agentsession.Record{
			marshalAgentRec(t, "session.input", map[string]any{"receipt": map[string]any{"command_id": "c1", "run_id": "r1", "cursor": 1}, "kind": "run", "hash": "h1"}),
			marshalAgentRec(t, "turn.started", map[string]any{"run_id": "r1", "command_id": "c1", "at": time.Now().UTC()}),
		}
		for i := range 15 {
			recs = append(recs, marshalAgentRec(t, "turn.tool", map[string]any{
				"run_id": "r1", "cycle": 1, "call_id": fmt.Sprintf("c-%d", i), "name": "read", "arguments": json.RawMessage(`{}`), "started": true,
			}))
		}
		recs = append(recs, marshalAgentRec(t, "turn.finished", map[string]any{"run_id": "r1", "command_id": "c1", "status": "completed", "at": time.Now().UTC()}))
		for _, rec := range recs {
			if rev, err = logHandle.Append(ctx, rev, rec); err != nil {
				errs <- err
				return
			}
		}
		if _, err := logHandle.(agent.RecoveryLog).Recovery(ctx); err != nil {
			errs <- err
		}
	}()

	// Goroutine 2: Child subagent appends transcripts & tools concurrently on the same sessions.db.
	wg.Add(1)
	go func() {
		defer wg.Done()
		childKey := agentsession.Key{Namespace: "denova.child", ID: "child-1"}
		logHandle, err := OpenStoreChildAgentLog(ctx, dir, childKey)
		if err != nil {
			errs <- err
			return
		}
		defer logHandle.Close()
		var rev agentsession.Revision
		for i := range 15 {
			rec := marshalAgentRec(t, "session.transcript", map[string]any{"engine_state": json.RawMessage(fmt.Sprintf(`{"step":%d}`, i))})
			if rev, err = logHandle.Append(ctx, rev, rec); err != nil {
				errs <- err
				return
			}
		}
		if _, err := logHandle.(agent.RecoveryLog).Recovery(ctx); err != nil {
			errs <- err
		}
	}()

	// Goroutine 3: External session executes 10 tool pairs concurrently.
	wg.Add(1)
	go func() {
		defer wg.Done()
		acc, err := externaljournal.NewRecord(externaljournal.OperationAccepted, "op-c1", 1, externaljournal.Accepted{
			CommandID: "ext-c1", Fingerprint: "fp-c1", Runtime: extCfg.Engine(), InputMessageID: "ext-in-1",
		})
		if err != nil {
			errs <- err
			return
		}
		if err := commitExtErr(extSess, 1, ExternalTransaction{
			Records: []externaljournal.Record{acc}, Message: uMsg("go"), Metadata: MessageMetadata{MessageID: "ext-in-1", RunID: "op-c1"},
		}); err != nil {
			errs <- err
			return
		}
		for i := range 10 {
			execID := fmt.Sprintf("et-%d", i)
			st, _ := externaljournal.NewRecord(externaljournal.ToolStarted, "op-c1", 1, externaljournal.StartedTool{ExecutionID: execID, Tool: "read", Recovery: externaljournal.ReadOnly, Arguments: json.RawMessage(`{}`)})
			if err := commitExtErr(extSess, 1, ExternalTransaction{Records: []externaljournal.Record{st}}); err != nil {
				errs <- err
				return
			}
			fin, _ := externaljournal.NewRecord(externaljournal.ToolFinished, "op-c1", 1, externaljournal.FinishedTool{ExecutionID: execID, Success: true, Result: "ok"})
			if err := commitExtErr(extSess, 1, ExternalTransaction{Records: []externaljournal.Record{fin}}); err != nil {
				errs <- err
				return
			}
		}
		cl, _ := externaljournal.NewRecord(externaljournal.OperationClosed, "op-c1", 1, externaljournal.Closed{Status: externaljournal.Completed, MessageID: "ext-out-1"})
		if err := commitExtErr(extSess, 1, ExternalTransaction{
			Records: []externaljournal.Record{cl}, Message: aMsg("done"), Metadata: MessageMetadata{MessageID: "ext-out-1", RunID: "op-c1"},
		}); err != nil {
			errs <- err
		}
	}()

	// Goroutine 4: Concurrent reader paginating history & reading external state + updating capabilities.
	wg.Add(1)
	go func() {
		defer wg.Done()
		capKey := agentsession.Key{Namespace: "denova.external.control", ID: extSess.ID}
		for i := range 15 {
			if _, err := extSess.ReadHistoryPage(ctx, -1, 20); err != nil {
				errs <- err
				return
			}
			if err := extSess.ReadExternal(ctx, func(ExternalState) error { return nil }); err != nil {
				errs <- err
				return
			}
			if err := extSess.UpdateCapabilities(ctx, capKey, "", func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error) {
				return map[string]json.RawMessage{fmt.Sprintf("k-%d", i): json.RawMessage(`{"v":1}`)}, nil
			}); err != nil {
				errs <- err
				return
			}
		}
	}()

	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent sessions.db operation failed: %v", err)
	}
}
