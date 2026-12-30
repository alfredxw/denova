package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	externaljournal "denova/internal/agents/runtime/external/journal"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

var errStopBackupInspect = errors.New("stop v0.9.0 backup inspection")

type (
	v09BackupInspection struct {
		ID                      string
		Path                    string
		HasTx                   bool
		HasExtendedDisplayPatch bool
		IsPreV3WithDisplays     bool
		DerivedTitle            string
		ScanErr                 error
	}
	v09PostEntry struct {
		oldSeq          int64
		entryID         string
		kind            string
		role            string
		runID           string
		commandID       string
		operationID     string
		cycle           int
		commitHash      string
		batchSeq        int
		contextRevision uint64
		isVisible       bool
		isCanonical     bool
		searchText      string
		payloadJSON     string
		overlayJSON     string
		createdAtNS     int64
	}
	v09PostKV struct {
		key         string
		valueJSON   string
		updatedAtNS int64
	}
	v09PostAgentRecord struct {
		kind          string
		version       uint16
		afterEntrySeq int64
		dataJSON      string
	}
	v09PostAgentStream struct {
		canonicalKey string
		key          agentsession.Key
		records      []v09PostAgentRecord
	}
)

// maybeRepairV09Migration performs a one-shot, backed-up, atomic repair for
// databases created by v0.10.0 before denova.conversation.append transactions,
// extended display_patch fields, and auto-derived titles were migrated properly.
// It is a fast no-op for fresh v0.10+ stores and already-repaired databases.
func maybeRepairV09Migration(dir, dbPath string, db *sessionDB) error {
	ctx := context.Background()
	migratedAtStr, hasMigrated, err := queryScalar[string](ctx, db.writer, `SELECT value FROM schema_meta WHERE key = ?`, v09MigrationMetaKey)
	if err != nil || !hasMigrated {
		return err
	}
	if verStr, hasVer, err := queryScalar[string](ctx, db.writer, `SELECT value FROM schema_meta WHERE key = ?`, v09MigrationVersionMetaKey); err != nil {
		return err
	} else if hasVer {
		if v, parseErr := strconv.Atoi(strings.TrimSpace(verStr)); parseErr == nil && v >= 2 {
			return nil
		}
	}
	migratedAt, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(migratedAtStr))
	if err != nil {
		slog.Warn("[agents/session] skipped v0.9.0 migration repair due to invalid migrated_from_v0_9 timestamp", "dir", dir, "value", migratedAtStr, "error", err)
		return nil
	}
	backupDir, ok := findV09BackupDir(dir)
	if !ok {
		slog.Warn("[agents/session] skipped v0.9.0 migration repair because backup directory is missing", "dir", dir, "expected", filepath.Join(dir, v09BackupDirName))
		return nil
	}

	backupDBPath := dbPath + ".pre-v0.9-repair.bak"
	if err := backupSessionDBToPath(ctx, db.writer, backupDBPath); err != nil {
		return fmt.Errorf("backup sessions.db before v0.9.0 migration repair: %w", err)
	}

	jsonlFiles, err := filepath.Glob(filepath.Join(backupDir, "*.jsonl"))
	if err != nil {
		return err
	}
	sort.Strings(jsonlFiles)
	inspections := make([]v09BackupInspection, 0, len(jsonlFiles))
	for _, path := range jsonlFiles {
		id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		if validateSessionID(id) != nil {
			continue
		}
		inspections = append(inspections, inspectV09BackupFile(id, path))
	}

	var (
		migratedAtNS         = migratedAt.UnixNano()
		repairedInPlace      int
		repairedSpliced      int
		titlesBackfilled     int
		childrenRestored     int
		skippedDeleted       int
		skippedClean         int
		failedSessions       int
		totalEntriesRestored int
	)
	err = db.withWriteTx(ctx, func(conn *sql.Conn) error {
		if activeID, found, _ := queryScalar[string](ctx, conn, `SELECT value FROM store_state WHERE key = 'active_id'`); !found || strings.TrimSpace(activeID) == "" {
			if raw, readErr := os.ReadFile(filepath.Join(backupDir, "active.json")); readErr == nil {
				if st, decErr := decodeJSON[v09RecordEnvelope](raw); decErr == nil && strings.TrimSpace(st.ActiveID) != "" {
					if _, execErr := conn.ExecContext(ctx, `INSERT OR REPLACE INTO store_state(key, value) VALUES ('active_id', ?)`, strings.TrimSpace(st.ActiveID)); execErr != nil {
						return execErr
					}
				}
			}
		}

		for _, info := range inspections {
			existingHeader, found, loadErr := loadSessionHeader(ctx, conn, info.ID)
			if loadErr != nil {
				return loadErr
			}
			if !found {
				skippedDeleted++
				slog.Info("[agents/session] skipping deleted session during v0.9.0 migration repair", "session_id", info.ID)
				continue
			}
			if info.ScanErr != nil {
				if errors.Is(info.ScanErr, errV09SystemicMigrationFailure) {
					return info.ScanErr
				}
				failedSessions++
				slog.Error("[agents/session] skipped unreadable backup session during v0.9.0 migration repair", "session_id", info.ID, "path", info.Path, "error", info.ScanErr)
				continue
			}

			needsReimport := info.HasTx || info.HasExtendedDisplayPatch || info.IsPreV3WithDisplays
			if !needsReimport {
				if (existingHeader.Title == "" || existingHeader.Title == defaultSessionTitle) &&
					info.DerivedTitle != "" && info.DerivedTitle != defaultSessionTitle {
					if _, err := conn.ExecContext(ctx, `UPDATE sessions SET title = ? WHERE id = ?`, info.DerivedTitle, info.ID); err != nil {
						return err
					}
					titlesBackfilled++
				} else {
					skippedClean++
				}
				continue
			}

			postEntries, err := snapshotPostMigrationEntriesTx(ctx, conn, info.ID, migratedAtNS)
			if err != nil {
				return err
			}
			postKV, err := snapshotPostMigrationKVTx(ctx, conn, info.ID, migratedAtNS)
			if err != nil {
				return err
			}
			postAgents, err := snapshotPostMigrationAgentsTx(ctx, conn, info.ID, migratedAtNS)
			if err != nil {
				return err
			}
			hasPostWrites := len(postEntries) > 0 || len(postKV) > 0 || len(postAgents) > 0

			if _, err := conn.ExecContext(ctx, `SAVEPOINT v09_repair_session`); err != nil {
				return err
			}
			rollbackSession := func() {
				_, _ = conn.ExecContext(ctx, `ROLLBACK TO SAVEPOINT v09_repair_session`)
				_, _ = conn.ExecContext(ctx, `RELEASE SAVEPOINT v09_repair_session`)
			}

			if err := clearSessionDataForRepairTx(ctx, conn, info.ID); err != nil {
				rollbackSession()
				return err
			}
			stats, importErr := importV09SessionFileTx(ctx, conn, info.ID, info.Path)
			if importErr != nil {
				rollbackSession()
				if errors.Is(importErr, errV09SystemicMigrationFailure) {
					return importErr
				}
				failedSessions++
				slog.Error("[agents/session] failed to repair v0.9.0 session from backup", "session_id", info.ID, "path", info.Path, "error", importErr)
				continue
			}

			restoredHeader, _, err := loadSessionHeader(ctx, conn, info.ID)
			if err != nil {
				rollbackSession()
				return err
			}
			restoredHeader.ParentSessionID = existingHeader.ParentSessionID
			restoredHeader.BranchEntryID = existingHeader.BranchEntryID

			if !hasPostWrites {
				if existingHeader.UpdatedAt.After(migratedAt) {
					if existingHeader.Title != "" && existingHeader.Title != defaultSessionTitle {
						restoredHeader.Title = existingHeader.Title
					}
					if existingHeader.RuntimeConfig != nil && existingHeader.RuntimeConfigRevision > restoredHeader.RuntimeConfigRevision {
						restoredHeader.RuntimeConfig = cloneConfigPtr(existingHeader.RuntimeConfig)
						restoredHeader.RuntimeConfigRevision = existingHeader.RuntimeConfigRevision
					}
					if existingHeader.UpdatedAt.After(restoredHeader.UpdatedAt) {
						restoredHeader.UpdatedAt = existingHeader.UpdatedAt
					}
					if err := upsertSessionHeaderTx(ctx, conn, restoredHeader); err != nil {
						rollbackSession()
						return err
					}
				}
				repairedInPlace++
			} else {
				if err := splicePostMigrationDeltaTx(ctx, conn, existingHeader, restoredHeader, migratedAt, postEntries, postKV, postAgents); err != nil {
					rollbackSession()
					return err
				}
				repairedSpliced++
			}

			if _, err := conn.ExecContext(ctx, `RELEASE SAVEPOINT v09_repair_session`); err != nil {
				return err
			}
			totalEntriesRestored += stats.EntriesWritten
		}

		childrenDir := filepath.Join(backupDir, "children")
		if info, statErr := os.Stat(childrenDir); statErr == nil && info.IsDir() {
			var childErr error
			if childrenRestored, childErr = importV09ChildrenDirTx(ctx, conn, childrenDir, true); childErr != nil {
				return childErr
			}
		}

		if _, err := conn.ExecContext(ctx, `INSERT OR REPLACE INTO schema_meta(key, value) VALUES (?, ?)`, v09MigrationVersionMetaKey, v09MigrationVersionCurrent); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `INSERT OR REPLACE INTO schema_meta(key, value) VALUES (?, ?)`, v09RepairMetaKey, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
		db.deferAfterCommit(db.clearRecoveryCache)
		return nil
	})
	if err != nil {
		return err
	}

	slog.Info("[agents/session] repaired v0.9.0 session migration from backup",
		"dir", dir, "backup_dir", backupDir, "backup_db", backupDBPath,
		"repaired_in_place", repairedInPlace, "repaired_spliced", repairedSpliced,
		"titles_backfilled", titlesBackfilled, "children_restored", childrenRestored,
		"entries_restored", totalEntriesRestored, "skipped_deleted", skippedDeleted,
		"skipped_clean", skippedClean, "failed_sessions", failedSessions)
	return nil
}

func findV09BackupDir(dir string) (string, bool) {
	primary := filepath.Join(dir, v09BackupDirName)
	if info, err := os.Stat(primary); err == nil && info.IsDir() {
		return primary, true
	}
	matches, err := filepath.Glob(filepath.Join(dir, v09BackupDirName+"-*"))
	if err != nil || len(matches) == 0 {
		return "", false
	}
	sort.Strings(matches)
	for i := len(matches) - 1; i >= 0; i-- {
		if info, err := os.Stat(matches[i]); err == nil && info.IsDir() {
			return matches[i], true
		}
	}
	return "", false
}

func backupSessionDBToPath(ctx context.Context, writer *sql.DB, backupPath string) error {
	if _, err := os.Stat(backupPath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// An active reader can prevent a full checkpoint. Snapshot through SQLite
	// so committed WAL frames are included even while that reader is open.
	tmp, err := os.CreateTemp(filepath.Dir(backupPath), ".session-backup-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Close(); err != nil {
		return err
	}
	if _, err := writer.ExecContext(ctx, `VACUUM INTO ?`, tmp.Name()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), backupPath)
}

// inspectV09BackupFile streams a backup JSONL to determine whether it needs full
// re-import or only flat-session title backfill. It short-circuits immediately
// upon encountering any transaction envelope to avoid double-scanning large files.
func inspectV09BackupFile(id, filePath string) v09BackupInspection {
	info := v09BackupInspection{ID: id, Path: filePath, DerivedTitle: defaultSessionTitle}
	var (
		recordIndex   int
		headerVersion int
	)
	_, err := visitV09JournalPayloads(filePath, func(raw json.RawMessage, meta v09LineMeta) error {
		if meta.FromTx {
			info.HasTx = true
			return errStopBackupInspect
		}
		index := recordIndex
		recordIndex++
		env, decErr := decodeJSON[v09RecordEnvelope](raw)
		if decErr != nil {
			return nil
		}
		switch {
		case index == 0 && env.Type == "session":
			if hdr, err := decodeJSON[v09SessionHeader](raw); err == nil {
				headerVersion = hdr.Version
				if hdr.Title != nil {
					info.DerivedTitle = firstNonEmpty(*hdr.Title, info.DerivedTitle)
				}
			}
		case env.Type == "session_patch" || env.Type == "session_patch_v2":
			if hdr, err := decodeJSON[v09SessionHeader](raw); err == nil && hdr.Title != nil {
				info.DerivedTitle = firstNonEmpty(*hdr.Title, info.DerivedTitle)
			}
		case env.Type == "":
			if msg, err := decodeJSON[agentschema.Message](raw); err == nil && validateRawMessage(0, &msg) == nil {
				info.DerivedTitle = maybeDeriveTitle(info.DerivedTitle, &msg, "")
			}
		case env.Type == entryKindMessage:
			if rec, err := decodeJSON[messageEntryPayload](raw); err == nil && !rec.ContextOnly {
				info.DerivedTitle = maybeDeriveTitle(info.DerivedTitle, &rec.Message, rec.DisplayContent)
			}
		case env.Type == entryKindDisplay:
			if headerVersion < 3 {
				info.IsPreV3WithDisplays = true
				return errStopBackupInspect
			}
			if ev, err := decodeJSON[DisplayEvent](raw); err == nil && ev.Status == "discarded" {
				info.HasExtendedDisplayPatch = true
				return errStopBackupInspect
			}
		case env.Type == "display_patch":
			if patch, err := decodeJSON[v09DisplayPatch](raw); err == nil {
				if patch.DisplayPhase != nil || patch.ToolPresentation != nil || patch.Illustration != nil ||
					(patch.Status != nil && *patch.Status == "discarded") {
					info.HasExtendedDisplayPatch = true
					return errStopBackupInspect
				}
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopBackupInspect) {
		info.ScanErr = err
	}
	return info
}

func clearSessionDataForRepairTx(ctx context.Context, conn *sql.Conn, sessionID string) error {
	for _, query := range []string{
		`DELETE FROM session_entries WHERE session_id = ?`,
		`DELETE FROM external_operations WHERE session_id = ?`,
		`DELETE FROM external_operation_tools WHERE session_id = ?`,
		`DELETE FROM session_kv_records WHERE session_id = ?`,
		`DELETE FROM agent_sessions WHERE session_id = ? AND is_child = 0`,
	} {
		if _, err := conn.ExecContext(ctx, query, sessionID); err != nil {
			return err
		}
	}
	return nil
}

func snapshotPostMigrationEntriesTx(ctx context.Context, conn *sql.Conn, sessionID string, migratedAtNS int64) ([]v09PostEntry, error) {
	var out []v09PostEntry
	err := eachRow(ctx, conn, `SELECT seq, entry_id, kind, role, run_id, command_id, operation_id, cycle, commit_hash, batch_seq, context_revision, is_visible, is_canonical, search_text, payload_json, overlay_json, created_at FROM session_entries WHERE session_id = ? AND created_at > ? ORDER BY seq ASC`,
		[]any{sessionID, migratedAtNS}, func(rows *sql.Rows) error {
			var e v09PostEntry
			var ctxRev int64
			var vis, can int
			if err := rows.Scan(&e.oldSeq, &e.entryID, &e.kind, &e.role, &e.runID, &e.commandID, &e.operationID, &e.cycle, &e.commitHash, &e.batchSeq, &ctxRev, &vis, &can, &e.searchText, &e.payloadJSON, &e.overlayJSON, &e.createdAtNS); err != nil {
				return err
			}
			e.contextRevision, e.isVisible, e.isCanonical = uint64(ctxRev), vis != 0, can != 0
			out = append(out, e)
			return nil
		})
	return out, err
}

func snapshotPostMigrationKVTx(ctx context.Context, conn *sql.Conn, sessionID string, migratedAtNS int64) ([]v09PostKV, error) {
	var out []v09PostKV
	err := eachRow(ctx, conn, `SELECT key, value_json, updated_at FROM session_kv_records WHERE session_id = ? AND updated_at > ? ORDER BY key ASC`,
		[]any{sessionID, migratedAtNS}, func(rows *sql.Rows) error {
			var kv v09PostKV
			if err := rows.Scan(&kv.key, &kv.valueJSON, &kv.updatedAtNS); err != nil {
				return err
			}
			out = append(out, kv)
			return nil
		})
	return out, err
}

func snapshotPostMigrationAgentsTx(ctx context.Context, conn *sql.Conn, sessionID string, migratedAtNS int64) ([]v09PostAgentStream, error) {
	var streams []v09PostAgentStream
	if err := eachRow(ctx, conn, `SELECT canonical_key, key_json FROM agent_sessions WHERE session_id = ? AND is_child = 0 AND updated_at > ? ORDER BY canonical_key ASC`,
		[]any{sessionID, migratedAtNS}, func(rows *sql.Rows) error {
			var ck, keyJSON string
			if err := rows.Scan(&ck, &keyJSON); err != nil {
				return err
			}
			key, err := decodeJSONString[agentsession.Key](keyJSON)
			if err != nil {
				return nil
			}
			streams = append(streams, v09PostAgentStream{canonicalKey: ck, key: key})
			return nil
		}); err != nil {
		return nil, err
	}
	for i := range streams {
		if err := eachRow(ctx, conn, `SELECT kind, version, after_entry_seq, data_json FROM agent_log_records WHERE canonical_key = ? ORDER BY revision ASC`,
			[]any{streams[i].canonicalKey}, func(rows *sql.Rows) error {
				var r v09PostAgentRecord
				var ver int
				if err := rows.Scan(&r.kind, &ver, &r.afterEntrySeq, &r.dataJSON); err != nil {
					return err
				}
				r.version = uint16(ver)
				streams[i].records = append(streams[i].records, r)
				return nil
			}); err != nil {
			return nil, err
		}
	}
	return streams, nil
}

// splicePostMigrationDeltaTx replays entries, KV records, header updates, and
// agent log deltas written after the buggy v0.10.0 migration on top of the
// freshly restored v0.9.0 history inside the same session ID.
func splicePostMigrationDeltaTx(
	ctx context.Context,
	conn *sql.Conn,
	existingHeader sessionHeaderRow,
	restoredHeader sessionHeaderRow,
	migratedAt time.Time,
	postEntries []v09PostEntry,
	postKV []v09PostKV,
	postAgents []v09PostAgentStream,
) error {
	sessionID := restoredHeader.ID
	lastSeq, _, err := queryScalar[int64](ctx, conn, `SELECT COALESCE(MAX(seq), 0) FROM session_entries WHERE session_id = ?`, sessionID)
	if err != nil {
		return err
	}
	seqMap := make(map[int64]int64, len(postEntries))
	postDerivedTitle := defaultSessionTitle
	hasPostExternal := false

	for _, e := range postEntries {
		payloadJSON := e.payloadJSON
		switch e.kind {
		case entryKindMessage, entryKindContextMessage:
			if rec, err := decodeJSONString[messageEntryPayload](payloadJSON); err == nil {
				if e.kind == entryKindMessage && !rec.ContextOnly && postDerivedTitle == defaultSessionTitle {
					postDerivedTitle = maybeDeriveTitle(postDerivedTitle, &rec.Message, rec.DisplayContent)
				}
				restoredHeader.ContextRevision++
				e.contextRevision = restoredHeader.ContextRevision
				rec.ContextRevision = restoredHeader.ContextRevision
				if encoded, encErr := encodeJSONString(rec); encErr == nil {
					payloadJSON = encoded
				}
			} else {
				restoredHeader.ContextRevision++
				e.contextRevision = restoredHeader.ContextRevision
			}
		case entryKindContextBatch:
			if batch, err := decodeJSONString[contextBatchPayload](payloadJSON); err == nil {
				restoredHeader.ContextRevision += uint64(len(batch.Messages))
				e.contextRevision = restoredHeader.ContextRevision
				batch.ContextRevision = restoredHeader.ContextRevision
				if encoded, encErr := encodeJSONString(batch); encErr == nil {
					payloadJSON = encoded
				}
			}
		case entryKindClear:
			restoredHeader.ContextRevision++
			e.contextRevision = restoredHeader.ContextRevision
			if marker, err := decodeJSONString[clearEntryPayload](payloadJSON); err == nil {
				marker.ContextRevision = restoredHeader.ContextRevision
				if encoded, encErr := encodeJSONString(marker); encErr == nil {
					payloadJSON = encoded
				}
			}
		}

		res, err := conn.ExecContext(ctx, `INSERT INTO session_entries (session_id, entry_id, kind, role, run_id, command_id, operation_id, cycle, commit_hash, batch_seq, context_revision, is_visible, is_canonical, search_text, payload_json, overlay_json, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			sessionID, e.entryID, e.kind, e.role, e.runID, e.commandID, e.operationID, e.cycle,
			e.commitHash, e.batchSeq, int64(e.contextRevision), boolInt(e.isVisible), boolInt(e.isCanonical),
			e.searchText, payloadJSON, e.overlayJSON, e.createdAtNS)
		if err != nil {
			return err
		}
		newSeq, _ := res.LastInsertId()
		seqMap[e.oldSeq] = newSeq
		if newSeq > lastSeq {
			lastSeq = newSeq
		}
		if e.kind == entryKindClear {
			restoredHeader.ClearAfterSeq = newSeq
			if newSeq > restoredHeader.LastContextSeq {
				restoredHeader.LastContextSeq = newSeq
			}
		} else if e.isCanonical && newSeq > restoredHeader.LastContextSeq {
			restoredHeader.LastContextSeq = newSeq
		}
		if e.kind == entryKindExternal {
			hasPostExternal = true
			if extRec, decErr := decodeJSONString[externaljournal.Record](payloadJSON); decErr == nil {
				ckptSeq, idxErr := applyExternalIndexTx(ctx, conn, sessionID, newSeq, extRec)
				if idxErr != nil {
					return idxErr
				}
				if ckptSeq > restoredHeader.ExternalCheckpointSeq {
					restoredHeader.ExternalCheckpointSeq = ckptSeq
				}
				if (extRec.Kind == externaljournal.ToolFinished || extRec.Kind == externaljournal.ContextCheckpoint) && newSeq > restoredHeader.LastContextSeq {
					restoredHeader.LastContextSeq = newSeq
				}
			}
		}
		if ts := time.Unix(0, e.createdAtNS).UTC(); ts.After(restoredHeader.UpdatedAt) {
			restoredHeader.UpdatedAt = ts
		}
	}

	for _, kv := range postKV {
		if _, err := conn.ExecContext(ctx, `INSERT INTO session_kv_records (session_id, key, revision, value_json, updated_at) VALUES (?, ?, 1, ?, ?) ON CONFLICT(session_id, key) DO UPDATE SET revision = revision + 1, value_json = excluded.value_json, updated_at = excluded.updated_at`,
			sessionID, kv.key, kv.valueJSON, kv.updatedAtNS); err != nil {
			return err
		}
	}

	// Reconcile session header metadata: preserve explicit post-upgrade renames,
	// post-upgrade runtime config selection, pending interruption, and bump
	// incarnation so canonical history checkpoints cleanly re-align on next turn.
	if existingHeader.Title != "" && existingHeader.Title != defaultSessionTitle && existingHeader.Title != postDerivedTitle {
		restoredHeader.Title = existingHeader.Title
	} else if restoredHeader.Title == "" || restoredHeader.Title == defaultSessionTitle {
		restoredHeader.Title = firstNonEmpty(existingHeader.Title, defaultSessionTitle)
	}
	if existingHeader.RuntimeConfig != nil && (restoredHeader.RuntimeConfig == nil || existingHeader.RuntimeConfigRevision > restoredHeader.RuntimeConfigRevision || hasPostExternal) {
		rev := max(restoredHeader.RuntimeConfigRevision, existingHeader.RuntimeConfigRevision)
		if restoredHeader.RuntimeConfig != nil && rev == restoredHeader.RuntimeConfigRevision && existingHeader.RuntimeConfigRevision <= restoredHeader.RuntimeConfigRevision {
			rev++
		}
		restoredHeader.RuntimeConfig = cloneConfigPtr(existingHeader.RuntimeConfig)
		restoredHeader.RuntimeConfigRevision = max(uint64(1), rev)
	}
	if existingHeader.PendingInterrupt != nil && existingHeader.PendingInterrupt.Status == InterruptionPending {
		cp := *existingHeader.PendingInterrupt
		restoredHeader.PendingInterrupt = &cp
	}
	if existingHeader.UpdatedAt.After(restoredHeader.UpdatedAt) {
		restoredHeader.UpdatedAt = existingHeader.UpdatedAt
	}
	if len(postEntries) > 0 || len(postAgents) > 0 {
		restoredHeader.Incarnation = newID("journal-")
	}
	if err := upsertSessionHeaderTx(ctx, conn, restoredHeader); err != nil {
		return err
	}

	for _, pa := range postAgents {
		if err := reconcilePostAgentStreamTx(ctx, conn, sessionID, pa, seqMap, lastSeq); err != nil {
			return err
		}
	}
	return nil
}

func isIndexBoundHistoryCapability(name string) bool {
	switch strings.TrimSpace(name) {
	case agenthistory.ClearCapability, "agent.cleanup", agenthistory.ElisionCapability,
		agenthistory.CompactionCapability, agenthistory.CompactionHealthCapability:
		return true
	default:
		return false
	}
}

func reconcilePostAgentStreamTx(ctx context.Context, conn *sql.Conn, sessionID string, pa v09PostAgentStream, seqMap map[int64]int64, fallbackAfterSeq int64) error {
	if len(pa.records) == 0 {
		return nil
	}
	type existingRec struct {
		kind     string
		version  uint16
		dataJSON string
	}
	var restored []existingRec
	if err := eachRow(ctx, conn, `SELECT kind, version, data_json FROM agent_log_records WHERE canonical_key = ? ORDER BY revision ASC`,
		[]any{pa.canonicalKey}, func(rows *sql.Rows) error {
			var r existingRec
			var ver int
			if err := rows.Scan(&r.kind, &ver, &r.dataJSON); err != nil {
				return err
			}
			r.version = uint16(ver)
			restored = append(restored, r)
			return nil
		}); err != nil {
		return err
	}

	// Skip any flat-migrated prefix that already matches the restored v0.9.0 stream.
	prefixLen := 0
	for prefixLen < len(restored) && prefixLen < len(pa.records) {
		if restored[prefixLen].kind != pa.records[prefixLen].kind ||
			restored[prefixLen].version != pa.records[prefixLen].version ||
			restored[prefixLen].dataJSON != pa.records[prefixLen].dataJSON {
			break
		}
		prefixLen++
	}
	delta := pa.records[prefixLen:]
	if len(delta) == 0 {
		return nil
	}

	var (
		filteredRecs []agentsession.Record
		afterSeqs    []int64
	)
	for _, r := range delta {
		if r.kind == "session.message_checkpoint" {
			continue
		}
		if r.kind == "session.capability_set" || r.kind == "session.capability_delete" {
			if p, err := decodeJSONString[capabilityPayload](r.dataJSON); err == nil && isIndexBoundHistoryCapability(p.Capability) {
				continue
			}
		}
		afterSeq := fallbackAfterSeq
		if mapped, ok := seqMap[r.afterEntrySeq]; ok {
			afterSeq = mapped
		}
		filteredRecs = append(filteredRecs, agentsession.Record{
			Kind:    r.kind,
			Version: r.version,
			Data:    json.RawMessage(r.dataJSON),
		})
		afterSeqs = append(afterSeqs, afterSeq)
	}
	if len(filteredRecs) == 0 {
		return nil
	}

	if _, err := conn.ExecContext(ctx, `SAVEPOINT v09_repair_post_agent`); err != nil {
		return err
	}
	if _, err := appendAgentRecordsWithSeqTx(ctx, nil, conn, pa.key, pa.canonicalKey, sessionID, false, agentsession.Revision(len(restored)), filteredRecs, afterSeqs); err != nil {
		_, _ = conn.ExecContext(ctx, `ROLLBACK TO SAVEPOINT v09_repair_post_agent`)
		_, _ = conn.ExecContext(ctx, `RELEASE SAVEPOINT v09_repair_post_agent`)
		slog.Warn("[agents/session] skipped incompatible post-migration agent delta during v0.9.0 repair", "session_id", sessionID, "key", pa.canonicalKey, "error", err)
		return nil
	}
	_, err := conn.ExecContext(ctx, `RELEASE SAVEPOINT v09_repair_post_agent`)
	return err
}
