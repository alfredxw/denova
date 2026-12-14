package session

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"denova/internal/agents/conversationconfig"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/sessionjournal"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

const (
	v09BackupDirName = "sessions.v0.9.0.bak"
	v09MaxLineBytes  = 64 << 20
)

func hasLegacyV09Files(dir string) bool {
	if matches, err := filepath.Glob(filepath.Join(dir, "*.jsonl")); err == nil && len(matches) > 0 {
		return true
	}
	if matches, err := filepath.Glob(filepath.Join(dir, "children", "*.manifest.json")); err == nil && len(matches) > 0 {
		return true
	}
	if _, err := os.Stat(filepath.Join(dir, "active.json")); err == nil {
		return true
	}
	return false
}

// maybeMigrateV09Dir performs a one-shot, backed-up, retryable migration from
// v0.9.0 JSONL session files (and children/*.jsonl) into sessions.db.
func maybeMigrateV09Dir(dir, dbPath string) error {
	if _, err := os.Stat(dbPath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !hasLegacyV09Files(dir) {
		return nil
	}

	migratingPath := dbPath + ".migrating"
	cleanupTemp := func() {
		_ = os.Remove(migratingPath)
		_ = os.Remove(migratingPath + "-wal")
		_ = os.Remove(migratingPath + "-shm")
	}
	cleanupTemp()

	tempDB, err := openRawSessionDB(dir, migratingPath)
	if err != nil {
		cleanupTemp()
		return fmt.Errorf("create migrating sessions.db: %w", err)
	}

	ctx := context.Background()
	migratedSessions := 0
	migratedChildren := 0

	err = tempDB.withWriteTx(ctx, func(conn *sql.Conn) error {
		// 1. Migrate active.json if present.
		if raw, readErr := os.ReadFile(filepath.Join(dir, "active.json")); readErr == nil {
			var state struct {
				ActiveID string `json:"active_id"`
			}
			if json.Unmarshal(raw, &state) == nil && strings.TrimSpace(state.ActiveID) != "" {
				if _, err := conn.ExecContext(ctx,
					`INSERT OR REPLACE INTO store_state(key, value) VALUES ('active_id', ?)`,
					strings.TrimSpace(state.ActiveID),
				); err != nil {
					return err
				}
			}
		}

		// 2. Migrate product session *.jsonl files.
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
			if err := importV09SessionFileTx(ctx, conn, id, path); err != nil {
				slog.Warn("[agents/session] skipped unreadable v0.9.0 session during migration", "session_id", id, "path", path, "error", err)
				continue
			}
			migratedSessions++
		}

		// 3. Migrate child subagent sessions under children/ if present.
		childrenDir := filepath.Join(dir, "children")
		if info, statErr := os.Stat(childrenDir); statErr == nil && info.IsDir() {
			count, err := importV09ChildrenDirTx(ctx, conn, childrenDir)
			if err != nil {
				return err
			}
			migratedChildren = count
		}

		if _, err := conn.ExecContext(ctx,
			`INSERT OR REPLACE INTO schema_meta(key, value) VALUES ('migrated_from_v0_9', ?)`,
			time.Now().UTC().Format(time.RFC3339Nano),
		); err != nil {
			return err
		}
		return nil
	})
	closeErr := tempDB.closeNow()
	if err != nil {
		cleanupTemp()
		return err
	}
	if closeErr != nil {
		cleanupTemp()
		return closeErr
	}
	_ = os.Remove(migratingPath + "-wal")
	_ = os.Remove(migratingPath + "-shm")

	// 4. Back up original v0.9.0 files before swapping sessions.db into place.
	backupDir, err := backupLegacyV09Files(dir)
	if err != nil {
		cleanupTemp()
		return fmt.Errorf("backup v0.9.0 sessions before swap: %w", err)
	}

	// 5. Atomically publish sessions.db.
	if err := os.Rename(migratingPath, dbPath); err != nil {
		cleanupTemp()
		return fmt.Errorf("publish migrated sessions.db: %w", err)
	}

	// 6. Clean up migrated legacy files from sessions/ (originals remain in backupDir).
	removeMigratedV09Files(dir)

	slog.Info("[agents/session] migrated v0.9.0 sessions to SQLite",
		"dir", dir, "sessions", migratedSessions, "children", migratedChildren, "backup_dir", backupDir)
	return nil
}

func importV09SessionFileTx(ctx context.Context, conn *sql.Conn, id, filePath string) error {
	payloads, err := readV09JournalPayloads(filePath)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	var (
		title          = defaultSessionTitle
		incarnation    = newSessionJournalIncarnationID()
		createdAt      = now
		updatedAt      = now
		runtimeCfg     *conversationconfig.Config
		runtimeCfgRev  uint64
		ctxRev         uint64
		clearAfterSeq  int64
		pendingIntr    *Interruption
		displaySeqByID = make(map[string]int64)
		agentStreams   = make(map[string]*v09AgentStream)
		agentKeyOrder  []string
		kvRecords      = make(map[string]v09KVRecord)
		kvOrder        []string
	)

	// Insert placeholder session header first so foreign keys on session_entries succeed.
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO sessions (
			id, incarnation, title, parent_session_id, branch_entry_id,
			runtime_config_json, runtime_config_revision, context_revision,
			clear_after_seq, pending_interrupt_json, created_at, updated_at
		) VALUES (?, ?, ?, '', '', '', 0, 0, 0, '', ?, ?)
	`, id, incarnation, title, createdAt.UnixNano(), updatedAt.UnixNano()); err != nil {
		return err
	}

	advanceTime := func(ts time.Time) {
		if ts.IsZero() {
			return
		}
		if createdAt.Equal(now) || ts.Before(createdAt) {
			createdAt = ts
		}
		if ts.After(updatedAt) {
			updatedAt = ts
		}
	}

	for index, raw := range payloads {
		var typed struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &typed); err != nil {
			continue
		}
		if index == 0 && typed.Type == "session" {
			var hdr struct {
				ID                    string                     `json:"id"`
				IncarnationID         string                     `json:"incarnation_id"`
				Title                 string                     `json:"title"`
				CreatedAt             time.Time                  `json:"created_at"`
				UpdatedAt             time.Time                  `json:"updated_at"`
				RuntimeConfig         *conversationconfig.Config `json:"runtime_config"`
				RuntimeConfigRevision uint64                     `json:"runtime_config_revision"`
			}
			if json.Unmarshal(raw, &hdr) == nil {
				if strings.TrimSpace(hdr.IncarnationID) != "" {
					incarnation = strings.TrimSpace(hdr.IncarnationID)
				}
				if strings.TrimSpace(hdr.Title) != "" {
					title = strings.TrimSpace(hdr.Title)
				}
				if !hdr.CreatedAt.IsZero() {
					createdAt = hdr.CreatedAt.UTC()
					updatedAt = createdAt
				}
				if hdr.UpdatedAt.After(updatedAt) {
					updatedAt = hdr.UpdatedAt.UTC()
				}
				if hdr.RuntimeConfig != nil && hdr.RuntimeConfigRevision > 0 {
					cfg := hdr.RuntimeConfig.Clone()
					runtimeCfg = &cfg
					runtimeCfgRev = hdr.RuntimeConfigRevision
				}
			}
			continue
		}

		switch typed.Type {
		case "":
			var msg agentschema.Message
			if err := json.Unmarshal(raw, &msg); err != nil {
				continue
			}
			if msg.Role == "" && strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0 {
				continue
			}
			ctxRev++
			ts := updatedAt.Add(time.Millisecond)
			advanceTime(ts)
			if (title == "" || title == defaultSessionTitle) && msg.Role == agentschema.User && strings.TrimSpace(msg.Content) != "" {
				title = deriveTitle(msg.Content)
			}
			meta := MessageMetadata{ContextRevision: ctxRev}
			if err := insertMessageEntry(ctx, conn, id, entryKindMessage, &msg, meta, "", ts); err != nil {
				return err
			}

		case entryKindMessage, entryKindContextMessage:
			var rec messageEntryPayload
			if err := json.Unmarshal(raw, &rec); err != nil {
				continue
			}
			if rec.ContextRevision > ctxRev {
				ctxRev = rec.ContextRevision
			} else {
				ctxRev++
				rec.ContextRevision = ctxRev
			}
			ts := rec.CreatedAt
			if ts.IsZero() {
				ts = updatedAt
			}
			advanceTime(ts)
			commitHash := ""
			if rec.AgentCommandID != "" && rec.AgentOperationID != "" && rec.AgentCycle > 0 {
				if h, err := domainMessageHash(rec.Message, rec.MessageMetadata); err == nil {
					commitHash = h
				}
			}
			if err := insertMessageEntry(ctx, conn, id, typed.Type, &rec.Message, rec.MessageMetadata, commitHash, ts); err != nil {
				return err
			}

		case entryKindContextBatch:
			var batch contextBatchPayload
			if err := json.Unmarshal(raw, &batch); err != nil {
				continue
			}
			if batch.ContextRevision > ctxRev {
				ctxRev = batch.ContextRevision
			} else {
				ctxRev += uint64(len(batch.Messages))
				batch.ContextRevision = ctxRev
			}
			ts := batch.CreatedAt
			if ts.IsZero() {
				ts = updatedAt
			}
			advanceTime(ts)
			encoded, err := json.Marshal(batch)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				INSERT INTO session_entries (
					session_id, entry_id, kind, role, run_id, command_id, operation_id, cycle,
					commit_hash, batch_seq, context_revision, is_visible, is_canonical,
					search_text, payload_json, overlay_json, created_at
				) VALUES (?, '', 'context_batch', '', '', ?, ?, ?, '', ?, ?, 0, 1, '', ?, '', ?)
			`, id, batch.Identity.CommandID, batch.Identity.OperationID, batch.Identity.Cycle,
				batch.Sequence, int64(batch.ContextRevision), string(encoded), ts.UnixNano()); err != nil {
				return err
			}

		case entryKindClear:
			var marker clearEntryPayload
			if err := json.Unmarshal(raw, &marker); err != nil {
				continue
			}
			if marker.ContextRevision > ctxRev {
				ctxRev = marker.ContextRevision
			} else {
				ctxRev++
				marker.ContextRevision = ctxRev
			}
			ts := marker.CreatedAt
			if ts.IsZero() {
				ts = updatedAt
			}
			advanceTime(ts)
			encoded, err := json.Marshal(marker)
			if err != nil {
				return err
			}
			res, err := conn.ExecContext(ctx, `
				INSERT INTO session_entries (
					session_id, entry_id, kind, role, run_id, command_id, operation_id, cycle,
					commit_hash, batch_seq, context_revision, is_visible, is_canonical,
					search_text, payload_json, overlay_json, created_at
				) VALUES (?, '', 'clear', '', '', '', '', 0, '', -1, ?, 1, 0, '', ?, '', ?)
			`, id, int64(marker.ContextRevision), string(encoded), ts.UnixNano())
			if err != nil {
				return err
			}
			clearAfterSeq, _ = res.LastInsertId()

		case entryKindDisplay:
			var rec struct {
				RecordID string `json:"record_id"`
				DisplayEvent
			}
			if err := json.Unmarshal(raw, &rec); err != nil || strings.TrimSpace(rec.Role) == "" {
				continue
			}
			ts := rec.CreatedAt
			if ts.IsZero() {
				ts = updatedAt
			}
			advanceTime(ts)
			rec.DisplayEvent.CreatedAt = ts
			encoded, err := json.Marshal(rec.DisplayEvent)
			if err != nil {
				return err
			}
			entryID := strings.TrimSpace(rec.ID)
			if entryID == "" {
				entryID = strings.TrimSpace(rec.RecordID)
			}
			if entryID == "" {
				entryID = newDisplayRecordID()
			}
			res, err := conn.ExecContext(ctx, `
				INSERT INTO session_entries (
					session_id, entry_id, kind, role, run_id, command_id, operation_id, cycle,
					commit_hash, batch_seq, context_revision, is_visible, is_canonical,
					search_text, payload_json, overlay_json, created_at
				) VALUES (?, ?, 'display', ?, ?, '', '', ?, '', -1, 0, 1, 0, ?, ?, '', ?)
			`, id, entryID, rec.Role, rec.RunID, rec.AgentCycle, displaySearchText(rec.DisplayEvent), string(encoded), ts.UnixNano())
			if err != nil {
				return err
			}
			if rec.RecordID != "" {
				seq, _ := res.LastInsertId()
				displaySeqByID[rec.RecordID] = seq
			}

		case "display_patch":
			var patch struct {
				TargetRecordID string          `json:"target_record_id"`
				Status         *string         `json:"status,omitempty"`
				Ask            *AskInteraction `json:"ask,omitempty"`
				Result         *string         `json:"result,omitempty"`
				ContentAppend  string          `json:"content_append,omitempty"`
				ArgsAppend     string          `json:"args_append,omitempty"`
				CreatedAt      time.Time       `json:"created_at,omitempty"`
			}
			if err := json.Unmarshal(raw, &patch); err != nil || patch.TargetRecordID == "" {
				continue
			}
			advanceTime(patch.CreatedAt)
			targetSeq, ok := displaySeqByID[patch.TargetRecordID]
			if !ok {
				continue
			}
			var curJSON string
			if err := conn.QueryRowContext(ctx, `SELECT payload_json FROM session_entries WHERE seq = ?`, targetSeq).Scan(&curJSON); err != nil {
				continue
			}
			var display DisplayEvent
			if err := json.Unmarshal([]byte(curJSON), &display); err != nil {
				continue
			}
			if patch.Status != nil {
				display.Status = *patch.Status
			}
			if patch.Ask != nil {
				display.Ask = cloneAskInteraction(patch.Ask)
			}
			if patch.Result != nil {
				display.Result = *patch.Result
			}
			if patch.ContentAppend != "" {
				display.Content += patch.ContentAppend
			}
			if patch.ArgsAppend != "" {
				display.Args += patch.ArgsAppend
			}
			updated, err := json.Marshal(display)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `UPDATE session_entries SET payload_json = ?, search_text = ? WHERE seq = ?`, string(updated), displaySearchText(display), targetSeq); err != nil {
				return err
			}

		case "session_patch", "session_patch_v2":
			var patch struct {
				Title                 *string                    `json:"title,omitempty"`
				RuntimeConfig         *conversationconfig.Config `json:"runtime_config,omitempty"`
				RuntimeConfigRevision uint64                     `json:"runtime_config_revision,omitempty"`
				UpdatedAt             time.Time                  `json:"updated_at,omitempty"`
			}
			if err := json.Unmarshal(raw, &patch); err != nil {
				continue
			}
			if patch.Title != nil && strings.TrimSpace(*patch.Title) != "" {
				title = strings.TrimSpace(*patch.Title)
			}
			if patch.RuntimeConfig != nil && patch.RuntimeConfigRevision > runtimeCfgRev {
				cfg := patch.RuntimeConfig.Clone()
				runtimeCfg = &cfg
				runtimeCfgRev = patch.RuntimeConfigRevision
			}
			advanceTime(patch.UpdatedAt)

		case "interrupt":
			var intr struct {
				Interruption
			}
			if err := json.Unmarshal(raw, &intr); err == nil && intr.ID != "" {
				copied := intr.Interruption
				if copied.Status == InterruptionPending {
					pendingIntr = &copied
				}
				advanceTime(copied.CreatedAt)
			}

		case "interruption_patch":
			var patch struct {
				TargetID  string    `json:"target_id"`
				Status    string    `json:"status"`
				UpdatedAt time.Time `json:"updated_at"`
			}
			if err := json.Unmarshal(raw, &patch); err == nil {
				if pendingIntr != nil && pendingIntr.ID == patch.TargetID && patch.Status == InterruptionResolved {
					pendingIntr = nil
				}
				advanceTime(patch.UpdatedAt)
			}

		case "platform_session":
			var rec struct {
				Key   string          `json:"key"`
				Value json.RawMessage `json:"value"`
			}
			if err := json.Unmarshal(raw, &rec); err == nil && rec.Key != "" && json.Valid(rec.Value) {
				existing, ok := kvRecords[rec.Key]
				if !ok {
					kvOrder = append(kvOrder, rec.Key)
				}
				kvRecords[rec.Key] = v09KVRecord{
					revision: existing.revision + 1,
					value:    append(json.RawMessage(nil), rec.Value...),
				}
			}

		case externaljournal.RecordType:
			var ext externaljournal.Record
			if err := json.Unmarshal(raw, &ext); err != nil {
				continue
			}
			advanceTime(ext.CreatedAt)
			if err := insertExternalRecordTx(ctx, conn, id, ext); err != nil {
				return err
			}

		case sessionjournal.RecordType:
			var env sessionjournal.Envelope
			if err := json.Unmarshal(raw, &env); err != nil {
				continue
			}
			ck, err := agentsession.CanonicalKey(env.Key)
			if err != nil {
				continue
			}
			if env.Deleted {
				delete(agentStreams, ck)
				continue
			}
			stream := agentStreams[ck]
			if stream == nil {
				stream = &v09AgentStream{key: env.Key}
				agentStreams[ck] = stream
				agentKeyOrder = append(agentKeyOrder, ck)
			}
			rec := agentsession.Record{
				Kind:    env.Kind,
				Version: env.Version,
				Data:    sanitizeMigratedAgentRecordData(env.Kind, env.Data),
			}
			var afterSeq int64
			_ = conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM session_entries WHERE session_id = ?`, id).Scan(&afterSeq)
			stream.records = append(stream.records, rec)
			stream.afterSeqs = append(stream.afterSeqs, afterSeq)
		}
	}

	// Finalize session header row.
	cfgJSON := ""
	if runtimeCfg != nil && runtimeCfgRev > 0 {
		raw, err := json.Marshal(runtimeCfg)
		if err != nil {
			return err
		}
		cfgJSON = string(raw)
	}
	intrJSON := ""
	if pendingIntr != nil && pendingIntr.Status == InterruptionPending {
		raw, err := json.Marshal(pendingIntr)
		if err != nil {
			return err
		}
		intrJSON = string(raw)
	}
	if _, err := conn.ExecContext(ctx, `
		UPDATE sessions
		SET incarnation = ?, title = ?, runtime_config_json = ?, runtime_config_revision = ?,
		    context_revision = ?, clear_after_seq = ?, pending_interrupt_json = ?,
		    created_at = ?, updated_at = ?
		WHERE id = ?
	`, incarnation, title, cfgJSON, int64(runtimeCfgRev), int64(ctxRev), clearAfterSeq, intrJSON,
		createdAt.UnixNano(), updatedAt.UnixNano(), id); err != nil {
		return err
	}

	// Persist platform KV records.
	for _, k := range kvOrder {
		rec := kvRecords[k]
		if _, err := conn.ExecContext(ctx, `
			INSERT INTO session_kv_records (session_id, key, revision, value_json, updated_at)
			VALUES (?, ?, ?, ?, ?)
		`, id, k, int64(rec.revision), string(rec.value), updatedAt.UnixNano()); err != nil {
			return err
		}
	}

	// Persist embedded Agent session streams.
	for _, ck := range agentKeyOrder {
		stream := agentStreams[ck]
		if stream == nil || len(stream.records) == 0 {
			continue
		}
		if _, err := appendAgentRecordsWithSeqTx(ctx, conn, stream.key, ck, id, false, true, 0, stream.records, stream.afterSeqs); err != nil {
			slog.Warn("[agents/session] skipped incompatible v0.9.0 embedded agent stream", "session_id", id, "key", ck, "error", err)
		}
	}

	return nil
}

type v09AgentStream struct {
	key       agentsession.Key
	records   []agentsession.Record
	afterSeqs []int64
}

type v09KVRecord struct {
	revision uint64
	value    json.RawMessage
}

// sanitizeMigratedAgentRecordData strips legacy Elision SourceHash fields cleanly
// during v0.9.0 -> SQLite migration so migrated elision records never carry stale hashes.
func sanitizeMigratedAgentRecordData(kind string, data json.RawMessage) json.RawMessage {
	if kind != "session.capability_set" {
		return append(json.RawMessage(nil), data...)
	}
	var payload struct {
		Capability string          `json:"capability"`
		State      json.RawMessage `json:"state"`
	}
	if err := json.Unmarshal(data, &payload); err != nil || payload.Capability != agenthistory.ElisionCapability {
		return append(json.RawMessage(nil), data...)
	}
	var elision agenthistory.ElisionRecord
	if err := json.Unmarshal(payload.State, &elision); err != nil {
		return append(json.RawMessage(nil), data...)
	}
	cleanState, err := json.Marshal(elision)
	if err != nil {
		return append(json.RawMessage(nil), data...)
	}
	payload.State = cleanState
	reencoded, err := json.Marshal(payload)
	if err != nil {
		return append(json.RawMessage(nil), data...)
	}
	return reencoded
}

func importV09ChildrenDirTx(ctx context.Context, conn *sql.Conn, childrenDir string) (int, error) {
	manifests, err := filepath.Glob(filepath.Join(childrenDir, "*.manifest.json"))
	if err != nil {
		return 0, err
	}
	sort.Strings(manifests)
	imported := 0
	for _, manifestPath := range manifests {
		if ctx != nil && ctx.Err() != nil {
			return imported, ctx.Err()
		}
		raw, err := os.ReadFile(manifestPath)
		if err != nil {
			continue
		}
		var manifest struct {
			Version   int              `json:"version"`
			KeySHA256 string           `json:"key_sha256"`
			Key       agentsession.Key `json:"key"`
		}
		if err := json.Unmarshal(raw, &manifest); err != nil || manifest.Version != 2 {
			continue
		}
		key, err := agentsession.NormalizeKey(manifest.Key)
		if err != nil {
			continue
		}
		ck, err := agentsession.CanonicalKey(key)
		if err != nil {
			continue
		}
		digest := sha256.Sum256([]byte(ck))
		hexDigest := hex.EncodeToString(digest[:])
		if manifest.KeySHA256 != hexDigest || filepath.Base(manifestPath) != hexDigest+".manifest.json" {
			continue
		}
		jsonlPath := filepath.Join(childrenDir, hexDigest+".jsonl")
		lines, err := readV09JournalPayloads(jsonlPath)
		if err != nil || len(lines) == 0 {
			continue
		}
		var records []agentsession.Record
		for _, line := range lines {
			var tx struct {
				Version int                   `json:"version"`
				Records []agentsession.Record `json:"records"`
			}
			if err := json.Unmarshal(line, &tx); err != nil || tx.Version != 2 {
				continue
			}
			for _, rec := range tx.Records {
				rec.Data = sanitizeMigratedAgentRecordData(rec.Kind, rec.Data)
				records = append(records, rec)
			}
		}
		if len(records) == 0 {
			continue
		}
		if _, err := appendAgentRecordsTx(ctx, conn, key, ck, "", true, false, 0, records); err != nil {
			slog.Warn("[agents/session] skipped unreadable v0.9.0 child session during migration", "key", ck, "error", err)
			continue
		}
		imported++
	}
	return imported, nil
}

// readV09JournalPayloads reads all logical domain records from a v0.9.0 JSONL
// file (unwrapping conversationjournal envelopes and ignoring incomplete EOF tails).
func readV09JournalPayloads(filePath string) ([]json.RawMessage, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	reader := bufio.NewReaderSize(file, 64<<10)
	var payloads []json.RawMessage
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > v09MaxLineBytes {
			return nil, fmt.Errorf("v0.9.0 journal line exceeds %d bytes", v09MaxLineBytes)
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, readErr
		}
		newlineTerminated := len(line) > 0 && line[len(line)-1] == '\n'
		trimmed := bytes.TrimRight(line, "\r\n")
		if len(bytes.TrimSpace(trimmed)) == 0 {
			if errors.Is(readErr, io.EOF) {
				break
			}
			continue
		}
		if !json.Valid(trimmed) {
			if errors.Is(readErr, io.EOF) && !newlineTerminated {
				// Truncated EOF tail from an interrupted v0.9.0 write: skip safely.
				break
			}
			return nil, fmt.Errorf("invalid JSON in v0.9.0 journal %s", filePath)
		}
		var envelope struct {
			Journal string            `json:"journal"`
			Records []json.RawMessage `json:"records"`
		}
		if json.Unmarshal(trimmed, &envelope) == nil && envelope.Journal == "denova.conversation.journal" && len(envelope.Records) > 0 {
			for _, rec := range envelope.Records {
				payloads = append(payloads, append(json.RawMessage(nil), rec...))
			}
		} else {
			payloads = append(payloads, append(json.RawMessage(nil), trimmed...))
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	return payloads, nil
}

func backupLegacyV09Files(dir string) (string, error) {
	backupDir := filepath.Join(dir, v09BackupDirName)
	if _, err := os.Stat(backupDir); err == nil {
		backupDir = filepath.Join(dir, fmt.Sprintf("%s-%d", v09BackupDirName, time.Now().UTC().UnixNano()))
	}
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return "", err
	}
	copyFile := func(src, dst string) error {
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o600)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			if name == "children" {
				if err := copyDirRecursive(filepath.Join(dir, name), filepath.Join(backupDir, name)); err != nil {
					return "", err
				}
			}
			continue
		}
		if strings.HasSuffix(name, ".jsonl") || name == "active.json" {
			if err := copyFile(filepath.Join(dir, name), filepath.Join(backupDir, name)); err != nil {
				return "", err
			}
		}
	}
	return backupDir, nil
}

func copyDirRecursive(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
}

func removeMigratedV09Files(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			if name == "children" {
				_ = os.RemoveAll(filepath.Join(dir, name))
			}
			continue
		}
		if strings.HasSuffix(name, ".jsonl") ||
			strings.HasSuffix(name, ".idx.json") ||
			strings.HasSuffix(name, ".idx.json.current") ||
			strings.HasSuffix(name, ".lock") ||
			name == "active.json" {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}
