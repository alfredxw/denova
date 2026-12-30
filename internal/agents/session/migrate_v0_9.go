package session

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/conversationjournal"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/sessionjournal"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	v09BackupDirName           = "sessions.v0.9.0.bak"
	v09MaxLineBytes            = 64 << 20
	v09MigrationMetaKey        = "migrated_from_v0_9"
	v09MigrationVersionMetaKey = "v0_9_migration_version"
	v09MigrationVersionCurrent = "2"
	v09RepairMetaKey           = "repaired_v0_9_migration"
)

var errV09SystemicMigrationFailure = errors.New("systemic v0.9.0 session migration failure")

type (
	v09SessionHeader struct {
		Version               int                        `json:"version,omitempty"`
		IncarnationID         string                     `json:"incarnation_id"`
		Title                 *string                    `json:"title,omitempty"`
		CreatedAt             time.Time                  `json:"created_at,omitempty"`
		UpdatedAt             time.Time                  `json:"updated_at,omitempty"`
		RuntimeConfig         *conversationconfig.Config `json:"runtime_config,omitempty"`
		RuntimeConfigRevision uint64                     `json:"runtime_config_revision,omitempty"`
	}
	v09DisplayPatch struct {
		TargetRecordID   string                      `json:"target_record_id"`
		DisplayPhase     *string                     `json:"display_phase,omitempty"`
		Status           *string                     `json:"status,omitempty"`
		Result           *string                     `json:"result,omitempty"`
		ToolPresentation *agenttool.ToolPresentation `json:"tool_presentation,omitempty"`
		Illustration     *ChapterIllustration        `json:"illustration,omitempty"`
		Ask              *AskInteraction             `json:"ask,omitempty"`
		ContentAppend    string                      `json:"content_append,omitempty"`
		ArgsAppend       string                      `json:"args_append,omitempty"`
		CreatedAt        time.Time                   `json:"created_at,omitempty"`
	}
	v09RecordEnvelope struct {
		Type      string    `json:"type"`
		RecordID  string    `json:"record_id"`
		TargetID  string    `json:"target_id"`
		Status    string    `json:"status"`
		UpdatedAt time.Time `json:"updated_at"`
		ActiveID  string    `json:"active_id"`
	}
	v09LineMeta struct {
		PhysicalLine int
		FromTx       bool
		TxIndex      int
		ChecksumBad  bool
	}
	v09ScanStats struct {
		PhysicalLines      int
		FlatLines          int
		TxLines            int
		ChecksumMismatches int
		TruncatedTails     int
	}
	v09SessionImportStats struct {
		v09ScanStats
		RecordsSeen           int
		EntriesWritten        int
		DisplayPatchesApplied int
		DisplayPatchesMissed  int
		SessionPatchesApplied int
		KVWritten             int
		AgentRecordsWritten   int
		AgentStreamsSkipped   int
		RetiredRecords        int
		UnknownRecords        int
		DecodeErrors          int
	}
)

func isRetiredV09RecordType(recordType string) bool {
	switch recordType {
	case "ask", "ask_patch", "context_compaction", "context_compaction_removed",
		"context_compaction_health", "tool_result_cleanup", "goal_changed":
		return true
	default:
		return false
	}
}

func hasLegacyV09Files(dir string) bool {
	for _, pat := range []string{"*.jsonl", filepath.Join("children", "*.manifest.json")} {
		if m, err := filepath.Glob(filepath.Join(dir, pat)); err == nil && len(m) > 0 {
			return true
		}
	}
	_, err := os.Stat(filepath.Join(dir, "active.json"))
	return err == nil
}

// maybeMigrateV09Dir performs a one-shot, backed-up, retryable migration from
// v0.9.0 JSONL session files (and children/*.jsonl) into sessions.db.
func maybeMigrateV09Dir(dir, dbPath string) error {
	if _, err := os.Stat(dbPath); err == nil || (errors.Is(err, os.ErrNotExist) && !hasLegacyV09Files(dir)) {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	migratingPath := dbPath + ".migrating"
	cleanupTemp := func() {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			_ = os.Remove(migratingPath + suffix)
		}
	}
	cleanupTemp()
	tempDB, err := openRawSessionDB(dir, migratingPath)
	if err != nil {
		cleanupTemp()
		return fmt.Errorf("create migrating sessions.db: %w", err)
	}
	var (
		ctx                                                = context.Background()
		migratedSessions, failedSessions, validSessionFile int
		totalEntries, totalDisplayPatches                  int
		totalAgentRecords, totalSkippedRecords             int
		migratedChildren                                   int
	)
	err = tempDB.withWriteTx(ctx, func(conn *sql.Conn) error {
		if raw, err := os.ReadFile(filepath.Join(dir, "active.json")); err == nil {
			if st, err := decodeJSON[v09RecordEnvelope](raw); err == nil && strings.TrimSpace(st.ActiveID) != "" {
				if _, err := conn.ExecContext(ctx, `INSERT OR REPLACE INTO store_state(key, value) VALUES ('active_id', ?)`, strings.TrimSpace(st.ActiveID)); err != nil {
					return err
				}
			}
		}
		jsonlFiles, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
		if err != nil {
			return err
		}
		sort.Strings(jsonlFiles)
		for _, path := range jsonlFiles {
			id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
			if err := validateSessionID(id); err != nil {
				slog.Warn("[agents/session] skipping non-session jsonl during v0.9.0 migration", "path", path, "error", err)
				continue
			}
			validSessionFile++
			stats, importErr := importV09SessionFileTx(ctx, conn, id, path)
			if importErr != nil {
				if errors.Is(importErr, errV09SystemicMigrationFailure) {
					return importErr
				}
				failedSessions++
				slog.Error("[agents/session] skipped unreadable v0.9.0 session during migration", "session_id", id, "path", path, "error", importErr)
				continue
			}
			migratedSessions++
			totalEntries += stats.EntriesWritten
			totalDisplayPatches += stats.DisplayPatchesApplied
			totalAgentRecords += stats.AgentRecordsWritten
			totalSkippedRecords += stats.UnknownRecords + stats.DecodeErrors + stats.DisplayPatchesMissed
		}
		if validSessionFile > 0 && migratedSessions == 0 && failedSessions > 0 {
			return fmt.Errorf("%w: all %d v0.9.0 sessions failed to migrate", errV09SystemicMigrationFailure, failedSessions)
		}
		if migratedChildren, err = importV09ChildrenDirTx(ctx, conn, filepath.Join(dir, "children"), false); err != nil {
			return err
		}
		if _, err = conn.ExecContext(ctx, `INSERT OR REPLACE INTO schema_meta(key, value) VALUES (?, ?)`, v09MigrationMetaKey, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, `INSERT OR REPLACE INTO schema_meta(key, value) VALUES (?, ?)`, v09MigrationVersionMetaKey, v09MigrationVersionCurrent)
		return err
	})
	if err = errors.Join(err, tempDB.closeNow()); err != nil {
		cleanupTemp()
		return err
	}
	_ = os.Remove(migratingPath + "-wal")
	_ = os.Remove(migratingPath + "-shm")
	backupDir, err := backupLegacyV09Files(dir)
	if err != nil {
		cleanupTemp()
		return fmt.Errorf("backup v0.9.0 sessions before swap: %w", err)
	}
	if err := os.Rename(migratingPath, dbPath); err != nil {
		cleanupTemp()
		return fmt.Errorf("publish migrated sessions.db: %w", err)
	}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() && name == "children" {
			_ = os.RemoveAll(filepath.Join(dir, name))
		} else if !entry.IsDir() && (name == "active.json" || slices.ContainsFunc([]string{".jsonl", ".idx.json", ".idx.json.current", ".lock"}, func(sfx string) bool { return strings.HasSuffix(name, sfx) })) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
	slog.Info("[agents/session] migrated v0.9.0 sessions to SQLite",
		"dir", dir, "sessions", migratedSessions, "failed_sessions", failedSessions,
		"entries", totalEntries, "display_patches", totalDisplayPatches,
		"agent_records", totalAgentRecords, "children", migratedChildren,
		"skipped_records", totalSkippedRecords, "backup_dir", backupDir)
	return nil
}

func importV09SessionFileTx(ctx context.Context, conn *sql.Conn, id, filePath string) (v09SessionImportStats, error) {
	type v09AgentStream struct {
		ck        string
		key       agentsession.Key
		records   []agentsession.Record
		afterSeqs []int64
	}
	var (
		stats                    v09SessionImportStats
		now                      = time.Now().UTC()
		header                   = sessionHeaderRow{ID: id, Incarnation: newID("journal-"), Title: defaultSessionTitle, CreatedAt: now, UpdatedAt: now}
		hasTimestamp             bool
		headerVersion            int
		headerRecords            int
		lastEntrySeq             int64
		displaySeqByID           = map[string]int64{}
		pendingAssistantDisplays = map[string][]int64{}
		agentStreams             []*v09AgentStream
		recordIndex              int
	)
	if err := upsertSessionHeaderTx(ctx, conn, header); err != nil {
		return stats, err
	}
	advanceTime := func(ts time.Time) time.Time {
		if ts.IsZero() {
			if hasTimestamp {
				return header.UpdatedAt
			}
			return now
		}
		ts = ts.UTC()
		if !hasTimestamp {
			header.CreatedAt, header.UpdatedAt, hasTimestamp = ts, ts, true
			return ts
		}
		if ts.Before(header.CreatedAt) {
			header.CreatedAt = ts
		}
		if ts.After(header.UpdatedAt) {
			header.UpdatedAt = ts
		}
		return ts
	}
	bumpRev := func(recRev, delta uint64) uint64 {
		header.ContextRevision = max(recRev, header.ContextRevision+delta)
		return header.ContextRevision
	}
	recordEntrySeq := func(seq int64) {
		if seq > lastEntrySeq {
			lastEntrySeq = seq
		}
	}

	scanStats, visitErr := visitV09JournalPayloads(filePath, func(raw json.RawMessage, meta v09LineMeta) error {
		index := recordIndex
		recordIndex++
		stats.RecordsSeen++

		env, decErr := decodeJSON[v09RecordEnvelope](raw)
		if decErr != nil {
			stats.DecodeErrors++
			if stats.DecodeErrors <= 5 {
				slog.Warn("[agents/session] skipped undecodable v0.9.0 record envelope", "session_id", id, "line", meta.PhysicalLine, "error", decErr)
			}
			return nil
		}
		var writeErr error
		switch {
		case index == 0 && env.Type == "session":
			hdr, err := decodeJSON[v09SessionHeader](raw)
			if err != nil {
				stats.DecodeErrors++
				slog.Warn("[agents/session] skipped malformed v0.9.0 session header", "session_id", id, "line", meta.PhysicalLine, "error", err)
				return nil
			}
			headerRecords++
			headerVersion = hdr.Version
			header.Incarnation = firstNonEmpty(hdr.IncarnationID, header.Incarnation)
			if hdr.Title != nil {
				header.Title = firstNonEmpty(*hdr.Title, header.Title)
			}
			advanceTime(hdr.CreatedAt)
			advanceTime(hdr.UpdatedAt)
			if hdr.RuntimeConfig != nil && hdr.RuntimeConfigRevision > header.RuntimeConfigRevision {
				header.RuntimeConfig, header.RuntimeConfigRevision = cloneConfigPtr(hdr.RuntimeConfig), hdr.RuntimeConfigRevision
			}
		case env.Type == "session_patch" || env.Type == "session_patch_v2":
			hdr, err := decodeJSON[v09SessionHeader](raw)
			if err != nil {
				stats.DecodeErrors++
				if stats.DecodeErrors <= 5 {
					slog.Warn("[agents/session] skipped malformed v0.9.0 session_patch", "session_id", id, "line", meta.PhysicalLine, "error", err)
				}
				return nil
			}
			if hdr.Title != nil {
				header.Title = firstNonEmpty(*hdr.Title, header.Title)
			}
			advanceTime(hdr.UpdatedAt)
			if hdr.RuntimeConfig != nil && hdr.RuntimeConfigRevision > header.RuntimeConfigRevision {
				header.RuntimeConfig, header.RuntimeConfigRevision = cloneConfigPtr(hdr.RuntimeConfig), hdr.RuntimeConfigRevision
			}
			stats.SessionPatchesApplied++
		case env.Type == "":
			msg, err := decodeJSON[agentschema.Message](raw)
			if err != nil || validateRawMessage(0, &msg) != nil {
				stats.DecodeErrors++
				if stats.DecodeErrors <= 5 {
					slog.Warn("[agents/session] skipped malformed legacy v0.9.0 message", "session_id", id, "line", meta.PhysicalLine)
				}
				return nil
			}
			header.ContextRevision++
			base := now
			if hasTimestamp {
				base = header.UpdatedAt
			}
			ts := advanceTime(base.Add(time.Millisecond))
			header.Title = maybeDeriveTitle(header.Title, &msg, "")
			if msg.Role == agentschema.User {
				clear(pendingAssistantDisplays)
			}
			var seq int64
			seq, writeErr = insertMessageEntry(ctx, conn, id, entryKindMessage, &msg, MessageMetadata{ContextRevision: header.ContextRevision}, "", ts)
			if writeErr == nil {
				recordEntrySeq(seq)
				if seq > header.LastContextSeq {
					header.LastContextSeq = seq
				}
				stats.EntriesWritten++
			}
		case env.Type == entryKindMessage || env.Type == entryKindContextMessage:
			rec, err := decodeJSON[messageEntryPayload](raw)
			if err != nil {
				stats.DecodeErrors++
				if stats.DecodeErrors <= 5 {
					slog.Warn("[agents/session] skipped malformed v0.9.0 message record", "session_id", id, "type", env.Type, "line", meta.PhysicalLine, "error", err)
				}
				return nil
			}
			rec.MessageMetadata = sanitizeMessageMetadata(rec.MessageMetadata)
			if env.Type == entryKindMessage {
				if rec.Message.Role == agentschema.User {
					clear(pendingAssistantDisplays)
					if !rec.ContextOnly {
						header.Title = maybeDeriveTitle(header.Title, &rec.Message, rec.DisplayContent)
					}
				} else if headerVersion < 3 && rec.Message.Role == agentschema.Assistant && !rec.SubAgent {
					if err := foldPreV3AssistantDisplaysTx(ctx, conn, pendingAssistantDisplays, &rec); err != nil {
						return err
					}
				}
			}
			rec.ContextRevision = bumpRev(rec.ContextRevision, 1)
			commitHash := ""
			if rec.AgentCommandID != "" && rec.AgentOperationID != "" && rec.AgentCycle > 0 {
				commitHash, _ = domainMessageHash(rec.Message, rec.MessageMetadata)
			}
			var seq int64
			seq, writeErr = insertMessageEntry(ctx, conn, id, env.Type, &rec.Message, rec.MessageMetadata, commitHash, advanceTime(rec.CreatedAt))
			if writeErr == nil {
				recordEntrySeq(seq)
				if seq > header.LastContextSeq {
					header.LastContextSeq = seq
				}
				stats.EntriesWritten++
			}
		case env.Type == entryKindContextBatch:
			batch, err := decodeJSON[contextBatchPayload](raw)
			if err != nil {
				stats.DecodeErrors++
				if stats.DecodeErrors <= 5 {
					slog.Warn("[agents/session] skipped malformed v0.9.0 context_batch", "session_id", id, "line", meta.PhysicalLine, "error", err)
				}
				return nil
			}
			batch.ContextRevision = bumpRev(batch.ContextRevision, uint64(len(batch.Messages)))
			var seq int64
			seq, writeErr = insertContextBatchEntryTx(ctx, conn, id, batch, advanceTime(batch.CreatedAt))
			if writeErr == nil {
				recordEntrySeq(seq)
				if seq > header.LastContextSeq {
					header.LastContextSeq = seq
				}
				stats.EntriesWritten++
			}
		case env.Type == entryKindClear:
			marker, err := decodeJSON[clearEntryPayload](raw)
			if err != nil {
				stats.DecodeErrors++
				return nil
			}
			marker.ContextRevision = bumpRev(marker.ContextRevision, 1)
			clear(pendingAssistantDisplays)
			header.ClearAfterSeq, writeErr = insertClearEntryTx(ctx, conn, id, marker, advanceTime(marker.CreatedAt))
			if writeErr == nil {
				recordEntrySeq(header.ClearAfterSeq)
				if header.ClearAfterSeq > header.LastContextSeq {
					header.LastContextSeq = header.ClearAfterSeq
				}
				stats.EntriesWritten++
			}
		case env.Type == entryKindDisplay:
			ev, err := decodeJSON[DisplayEvent](raw)
			if err != nil || strings.TrimSpace(ev.Role) == "" {
				stats.DecodeErrors++
				if stats.DecodeErrors <= 5 {
					slog.Warn("[agents/session] skipped malformed v0.9.0 display record", "session_id", id, "line", meta.PhysicalLine, "error", err)
				}
				return nil
			}
			ev.CreatedAt = advanceTime(ev.CreatedAt)
			entryID := firstNonEmpty(ev.ID, env.RecordID)
			if entryID == "" {
				entryID = newID("display-")
			}
			seq, err := insertJSONEntry(ctx, conn, entryInsert{
				SessionID: id, EntryID: entryID, Kind: entryKindDisplay, Role: ev.Role,
				RunID: ev.RunID, Cycle: ev.AgentCycle, IsVisible: ev.Status != "discarded",
				SearchText: displaySearchText(ev), CreatedAt: ev.CreatedAt,
			}, ev)
			if err != nil {
				writeErr = err
			} else {
				recordEntrySeq(seq)
				stats.EntriesWritten++
				recordID := firstNonEmpty(env.RecordID, fmt.Sprintf("legacy-display-line-%d", meta.PhysicalLine))
				displaySeqByID[recordID] = seq
				if headerVersion < 3 && ev.Role == "assistant" && !ev.SubAgent && ev.Status != "discarded" {
					if runID := strings.TrimSpace(ev.RunID); runID != "" {
						pendingAssistantDisplays[runID] = append(pendingAssistantDisplays[runID], seq)
					}
				}
			}
		case env.Type == "display_patch":
			applied, err := applyV09DisplayPatchTx(ctx, conn, raw, displaySeqByID, advanceTime)
			if err != nil {
				writeErr = err
			} else if applied {
				stats.DisplayPatchesApplied++
			} else {
				stats.DisplayPatchesMissed++
			}
		case env.Type == "interrupt":
			intr, err := decodeJSON[Interruption](raw)
			if err != nil {
				stats.DecodeErrors++
				return nil
			}
			intr.ID = firstNonEmpty(intr.ID, fmt.Sprintf("legacy-interrupt-line-%d", meta.PhysicalLine))
			if strings.TrimSpace(intr.Status) == "" {
				intr.Status = InterruptionPending
			}
			if intr.Status == InterruptionPending {
				header.PendingInterrupt = &intr
			}
			advanceTime(intr.CreatedAt)
			stats.SessionPatchesApplied++
		case env.Type == "interruption_patch":
			if header.PendingInterrupt != nil && header.PendingInterrupt.ID == env.TargetID && env.Status != InterruptionPending {
				header.PendingInterrupt = nil
			}
			advanceTime(env.UpdatedAt)
			stats.SessionPatchesApplied++
		case env.Type == "platform_session":
			kv, err := decodeJSON[struct {
				Key   string          `json:"key"`
				Value json.RawMessage `json:"value"`
			}](raw)
			if err != nil || kv.Key == "" || !json.Valid(kv.Value) {
				stats.DecodeErrors++
				return nil
			}
			_, writeErr = conn.ExecContext(ctx, `INSERT INTO session_kv_records (session_id, key, revision, value_json, updated_at) VALUES (?, ?, 1, ?, ?) ON CONFLICT(session_id, key) DO UPDATE SET revision = revision + 1, value_json = excluded.value_json, updated_at = excluded.updated_at`,
				id, kv.Key, string(kv.Value), header.UpdatedAt.UnixNano())
			if writeErr == nil {
				stats.KVWritten++
			}
		case env.Type == externaljournal.RecordType:
			ext, err := decodeJSON[externaljournal.Record](raw)
			if err != nil {
				stats.DecodeErrors++
				if stats.DecodeErrors <= 5 {
					slog.Warn("[agents/session] skipped malformed v0.9.0 external record", "session_id", id, "line", meta.PhysicalLine, "error", err)
				}
				return nil
			}
			advanceTime(ext.CreatedAt)
			var lastCtxSeq, ckptSeq int64
			lastCtxSeq, ckptSeq, writeErr = insertExternalRecordTx(ctx, conn, id, ext, "")
			if writeErr == nil {
				if maxSeq, ok, _ := queryScalar[int64](ctx, conn, `SELECT COALESCE(MAX(seq), 0) FROM session_entries WHERE session_id = ?`, id); ok {
					recordEntrySeq(maxSeq)
				}
				if lastCtxSeq > header.LastContextSeq {
					header.LastContextSeq = lastCtxSeq
				}
				if ckptSeq > header.ExternalCheckpointSeq {
					header.ExternalCheckpointSeq = ckptSeq
				}
				stats.EntriesWritten++
			}
		case env.Type == sessionjournal.RecordType:
			je, err := decodeJSON[sessionjournal.Envelope](raw)
			if err != nil {
				stats.DecodeErrors++
				return nil
			}
			normKey, ck, err := normalizeAgentKey(je.Key)
			if err != nil {
				stats.DecodeErrors++
				return nil
			}
			if je.Deleted {
				agentStreams = slices.DeleteFunc(agentStreams, func(s *v09AgentStream) bool { return s.ck == ck })
				stats.SessionPatchesApplied++
				return nil
			}
			idx := slices.IndexFunc(agentStreams, func(s *v09AgentStream) bool { return s.ck == ck })
			if idx < 0 {
				agentStreams, idx = append(agentStreams, &v09AgentStream{ck: ck, key: normKey}), len(agentStreams)
			}
			st := agentStreams[idx]
			st.records = append(st.records, agentsession.Record{Kind: je.Kind, Version: je.Version, Data: sanitizeMigratedAgentRecordData(je.Kind, je.Data)})
			st.afterSeqs = append(st.afterSeqs, lastEntrySeq)
		case isRetiredV09RecordType(env.Type):
			stats.RetiredRecords++
		default:
			stats.UnknownRecords++
			if stats.UnknownRecords <= 5 {
				slog.Warn("[agents/session] skipped unknown v0.9.0 record type", "session_id", id, "type", env.Type, "line", meta.PhysicalLine)
			}
		}
		return writeErr
	})
	stats.v09ScanStats = scanStats
	if visitErr != nil {
		return stats, visitErr
	}
	if !hasTimestamp {
		header.CreatedAt, header.UpdatedAt = now, now
	}
	if err := upsertSessionHeaderTx(ctx, conn, header); err != nil {
		return stats, err
	}
	for _, stream := range agentStreams {
		if len(stream.records) == 0 {
			continue
		}
		if _, err := conn.ExecContext(ctx, `SAVEPOINT v09_agent_stream`); err != nil {
			return stats, err
		}
		if _, err := appendAgentRecordsWithSeqTx(ctx, nil, conn, stream.key, stream.ck, id, false, 0, stream.records, stream.afterSeqs); err != nil {
			_, _ = conn.ExecContext(ctx, `ROLLBACK TO SAVEPOINT v09_agent_stream`)
			_, _ = conn.ExecContext(ctx, `RELEASE SAVEPOINT v09_agent_stream`)
			stats.AgentStreamsSkipped++
			slog.Warn("[agents/session] skipped incompatible v0.9.0 embedded agent stream", "session_id", id, "key", stream.ck, "error", err)
			continue
		}
		if _, err := conn.ExecContext(ctx, `RELEASE SAVEPOINT v09_agent_stream`); err != nil {
			return stats, err
		}
		stats.AgentRecordsWritten += len(stream.records)
	}

	nonTrivialRecords := stats.RecordsSeen - headerRecords - stats.RetiredRecords
	persistedArtifacts := stats.EntriesWritten + stats.DisplayPatchesApplied + stats.SessionPatchesApplied + stats.KVWritten + stats.AgentRecordsWritten
	if nonTrivialRecords > 0 && persistedArtifacts == 0 && stats.AgentStreamsSkipped == 0 {
		slog.Error("[agents/session] v0.9.0 session migration yielded zero persisted records",
			"session_id", id, "path", filePath, "physical_lines", stats.PhysicalLines,
			"flat_lines", stats.FlatLines, "tx_lines", stats.TxLines,
			"records_seen", stats.RecordsSeen, "unknown_records", stats.UnknownRecords, "decode_errors", stats.DecodeErrors)
		return stats, fmt.Errorf("%w: session %s had %d non-header records but persisted 0 records", errV09SystemicMigrationFailure, id, nonTrivialRecords)
	}
	if stats.ChecksumMismatches > 0 || stats.DecodeErrors > 0 || stats.UnknownRecords > 0 || stats.DisplayPatchesMissed > 0 || stats.TruncatedTails > 0 {
		slog.Warn("[agents/session] v0.9.0 session migrated with warnings",
			"session_id", id, "physical_lines", stats.PhysicalLines, "tx_lines", stats.TxLines,
			"entries", stats.EntriesWritten, "display_patches", stats.DisplayPatchesApplied,
			"display_patches_missed", stats.DisplayPatchesMissed, "checksum_mismatches", stats.ChecksumMismatches,
			"truncated_tails", stats.TruncatedTails, "unknown_records", stats.UnknownRecords, "decode_errors", stats.DecodeErrors)
	}
	return stats, nil
}

func foldPreV3AssistantDisplaysTx(ctx context.Context, conn *sql.Conn, pending map[string][]int64, rec *messageEntryPayload) error {
	runID := strings.TrimSpace(rec.RunID)
	if runID == "" {
		return nil
	}
	seqs := pending[runID]
	if len(seqs) == 0 {
		return nil
	}
	delete(pending, runID)

	type candidate struct {
		seq int64
		ev  DisplayEvent
	}
	active := make([]candidate, 0, len(seqs))
	var combined strings.Builder
	matchedSingle := -1
	for _, seq := range seqs {
		payload, found, err := queryScalar[string](ctx, conn, `SELECT payload_json FROM session_entries WHERE seq = ?`, seq)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		ev, err := decodeJSONString[DisplayEvent](payload)
		if err != nil || ev.Status == "discarded" {
			continue
		}
		idx := len(active)
		active = append(active, candidate{seq: seq, ev: ev})
		combined.WriteString(ev.Content)
		if ev.Content == rec.Message.Content {
			matchedSingle = idx
		}
	}
	if len(active) == 0 {
		return nil
	}
	hideSeq := func(seq int64) error {
		_, err := conn.ExecContext(ctx, `UPDATE session_entries SET is_visible = 0, search_text = '' WHERE seq = ?`, seq)
		return err
	}
	if matchedSingle >= 0 {
		if phase := active[matchedSingle].ev.DisplayPhase; phase != "" {
			rec.DisplayPhase = phase
		} else if rec.DisplayPhase == "" {
			rec.DisplayPhase = DisplayPhaseFinal
		}
		return hideSeq(active[matchedSingle].seq)
	}
	if combined.String() == rec.Message.Content {
		if phase := active[len(active)-1].ev.DisplayPhase; phase != "" {
			rec.DisplayPhase = phase
		} else if rec.DisplayPhase == "" {
			rec.DisplayPhase = DisplayPhaseFinal
		}
		for _, item := range active {
			if err := hideSeq(item.seq); err != nil {
				return err
			}
		}
	}
	return nil
}

func applyV09DisplayPatchTx(ctx context.Context, conn *sql.Conn, raw json.RawMessage, displaySeqByID map[string]int64, advanceTime func(time.Time) time.Time) (bool, error) {
	patch, err := decodeJSON[v09DisplayPatch](raw)
	if err != nil || strings.TrimSpace(patch.TargetRecordID) == "" {
		return false, nil
	}
	advanceTime(patch.CreatedAt)
	targetSeq, ok := displaySeqByID[strings.TrimSpace(patch.TargetRecordID)]
	if !ok {
		return false, nil
	}
	curJSON, found, err := queryScalar[string](ctx, conn, `SELECT payload_json FROM session_entries WHERE seq = ?`, targetSeq)
	if err != nil {
		return false, err
	}
	display, decErr := decodeJSONString[DisplayEvent](curJSON)
	if !found || decErr != nil {
		return false, nil
	}
	if patch.DisplayPhase != nil {
		display.DisplayPhase = *patch.DisplayPhase
	}
	if patch.Status != nil {
		display.Status = *patch.Status
	}
	if patch.Result != nil {
		display.Result = *patch.Result
	}
	if patch.ToolPresentation != nil {
		cp := *patch.ToolPresentation
		display.ToolPresentation = &cp
	}
	if patch.Illustration != nil {
		cp := *patch.Illustration
		display.Illustration = &cp
	}
	if patch.Ask != nil {
		display.Ask = patch.Ask
	}
	display.Content, display.Args = display.Content+patch.ContentAppend, display.Args+patch.ArgsAppend
	updated, err := encodeJSONString(display)
	if err != nil {
		return false, err
	}
	_, err = conn.ExecContext(ctx, `UPDATE session_entries SET payload_json = ?, search_text = ?, is_visible = ? WHERE seq = ?`,
		updated, displaySearchText(display), boolInt(display.Status != "discarded"), targetSeq)
	return err == nil, err
}

func sanitizeMigratedAgentRecordData(kind string, data json.RawMessage) json.RawMessage {
	if kind == "session.capability_set" {
		if p, err := decodeJSON[capabilityPayload](data); err == nil && p.Capability == agenthistory.ElisionCapability {
			if elision, err := decodeJSON[agenthistory.ElisionRecord](p.State); err == nil {
				if clean, err := json.Marshal(elision); err == nil {
					if reencoded, err := json.Marshal(capabilityPayload{Capability: p.Capability, State: clean}); err == nil {
						return reencoded
					}
				}
			}
		}
	}
	return data
}

func importV09ChildrenDirTx(ctx context.Context, conn *sql.Conn, childrenDir string, skipExisting bool) (int, error) {
	manifests, err := filepath.Glob(filepath.Join(childrenDir, "*.manifest.json"))
	if err != nil {
		return 0, err
	}
	sort.Strings(manifests)
	imported := 0
	for _, manifestPath := range manifests {
		raw, err := os.ReadFile(manifestPath)
		m, decErr := decodeJSON[struct {
			Version   int              `json:"version"`
			KeySHA256 string           `json:"key_sha256"`
			Key       agentsession.Key `json:"key"`
		}](raw)
		if err != nil || decErr != nil || m.Version != 2 {
			slog.Warn("[agents/session] skipped invalid v0.9.0 child manifest", "path", manifestPath, "error", errors.Join(err, decErr))
			continue
		}
		key, ck, err := normalizeAgentKey(m.Key)
		if err != nil {
			slog.Warn("[agents/session] skipped v0.9.0 child with invalid key", "path", manifestPath, "error", err)
			continue
		}
		hexDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(ck)))
		if m.KeySHA256 != hexDigest || filepath.Base(manifestPath) != hexDigest+".manifest.json" {
			slog.Warn("[agents/session] skipped mismatched v0.9.0 child manifest", "path", manifestPath)
			continue
		}
		if skipExisting {
			if _, exists, err := queryScalar[int](ctx, conn, `SELECT 1 FROM agent_sessions WHERE canonical_key = ?`, ck); err != nil {
				return imported, err
			} else if exists {
				continue
			}
		}
		var records []agentsession.Record
		_, scanErr := visitV09JournalPayloads(filepath.Join(childrenDir, hexDigest+".jsonl"), func(line json.RawMessage, _ v09LineMeta) error {
			if tx, err := decodeJSON[struct {
				Version int                   `json:"version"`
				Records []agentsession.Record `json:"records"`
			}](line); err == nil && tx.Version == 2 {
				for _, rec := range tx.Records {
					rec.Data = sanitizeMigratedAgentRecordData(rec.Kind, rec.Data)
					records = append(records, rec)
				}
			}
			return nil
		})
		if scanErr != nil {
			slog.Warn("[agents/session] skipped unreadable v0.9.0 child journal", "key", ck, "error", scanErr)
			continue
		}
		if len(records) == 0 {
			continue
		}
		if _, err := conn.ExecContext(ctx, `SAVEPOINT v09_child_session`); err != nil {
			return imported, err
		}
		if _, err := appendAgentRecordsWithSeqTx(ctx, nil, conn, key, ck, "", true, 0, records, nil); err != nil {
			_, _ = conn.ExecContext(ctx, `ROLLBACK TO SAVEPOINT v09_child_session`)
			_, _ = conn.ExecContext(ctx, `RELEASE SAVEPOINT v09_child_session`)
			slog.Warn("[agents/session] skipped unreadable v0.9.0 child session during migration", "key", ck, "error", err)
			continue
		}
		if _, err := conn.ExecContext(ctx, `RELEASE SAVEPOINT v09_child_session`); err != nil {
			return imported, err
		}
		imported++
	}
	return imported, nil
}

// visitV09JournalPayloads streams logical domain records from a v0.9.0 JSONL
// file line-by-line, unwrapping denova.conversation.append transaction envelopes
// while keeping memory bounded to a single line.
func visitV09JournalPayloads(filePath string, visit func(raw json.RawMessage, meta v09LineMeta) error) (v09ScanStats, error) {
	var stats v09ScanStats
	file, err := os.Open(filePath)
	if err != nil {
		return stats, err
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 64<<10)
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > v09MaxLineBytes {
			return stats, fmt.Errorf("v0.9.0 journal line exceeds %d bytes", v09MaxLineBytes)
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return stats, readErr
		}
		newlineTerminated := len(line) > 0 && line[len(line)-1] == '\n'
		if trimmed := bytes.TrimRight(line, "\r\n"); len(bytes.TrimSpace(trimmed)) != 0 {
			if !json.Valid(trimmed) {
				if errors.Is(readErr, io.EOF) && !newlineTerminated {
					stats.TruncatedTails++
					break
				}
				return stats, fmt.Errorf("invalid JSON at line %d in v0.9.0 journal %s", stats.PhysicalLines+1, filePath)
			}
			stats.PhysicalLines++
			txRecords, isTx, checksumOK, unwrapErr := conversationjournal.UnwrapTransactionLine(trimmed)
			if unwrapErr != nil {
				return stats, fmt.Errorf("%w: line %d in %s: %w", errV09SystemicMigrationFailure, stats.PhysicalLines, filePath, unwrapErr)
			}
			if isTx {
				stats.TxLines++
				if !checksumOK {
					stats.ChecksumMismatches++
				}
				for i, rec := range txRecords {
					if err := visit(rec, v09LineMeta{PhysicalLine: stats.PhysicalLines, FromTx: true, TxIndex: i, ChecksumBad: !checksumOK}); err != nil {
						return stats, err
					}
				}
			} else {
				stats.FlatLines++
				if err := visit(trimmed, v09LineMeta{PhysicalLine: stats.PhysicalLines}); err != nil {
					return stats, err
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	return stats, nil
}

func copyFileStreaming(src, dst string, mode os.FileMode) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()
	dstFile, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(dstFile, srcFile)
	syncErr := dstFile.Sync()
	closeErr := dstFile.Close()
	return errors.Join(copyErr, syncErr, closeErr)
}

func backupLegacyV09Files(dir string) (string, error) {
	backupDir := filepath.Join(dir, v09BackupDirName)
	if _, err := os.Stat(backupDir); err == nil {
		backupDir = filepath.Join(dir, fmt.Sprintf("%s-%d", v09BackupDirName, time.Now().UTC().UnixNano()))
	}
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		name := entry.Name()
		src, dst := filepath.Join(dir, name), filepath.Join(backupDir, name)
		if entry.IsDir() && name == "children" {
			if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
				return "", err
			}
		} else if !entry.IsDir() && (strings.HasSuffix(name, ".jsonl") || name == "active.json") {
			if err := copyFileStreaming(src, dst, 0o600); err != nil {
				return "", err
			}
		}
	}
	return backupDir, nil
}
