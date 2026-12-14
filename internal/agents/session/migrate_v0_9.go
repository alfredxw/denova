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
	ctx := context.Background()
	migratedSessions, migratedChildren := 0, 0
	err = tempDB.withWriteTx(ctx, func(conn *sql.Conn) error {
		if raw, err := os.ReadFile(filepath.Join(dir, "active.json")); err == nil {
			var state struct {
				ActiveID string `json:"active_id"`
			}
			if json.Unmarshal(raw, &state) == nil && strings.TrimSpace(state.ActiveID) != "" {
				if _, err := conn.ExecContext(ctx, `INSERT OR REPLACE INTO store_state(key, value) VALUES ('active_id', ?)`, strings.TrimSpace(state.ActiveID)); err != nil {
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
			if err := importV09SessionFileTx(ctx, conn, id, path); err != nil {
				slog.Warn("[agents/session] skipped unreadable v0.9.0 session during migration", "session_id", id, "path", path, "error", err)
				continue
			}
			migratedSessions++
		}
		if childrenDir := filepath.Join(dir, "children"); func() bool { info, err := os.Stat(childrenDir); return err == nil && info.IsDir() }() {
			if migratedChildren, err = importV09ChildrenDirTx(ctx, conn, childrenDir); err != nil {
				return err
			}
		}
		_, err = conn.ExecContext(ctx, `INSERT OR REPLACE INTO schema_meta(key, value) VALUES ('migrated_from_v0_9', ?)`, time.Now().UTC().Format(time.RFC3339Nano))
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
	removeMigratedV09Files(dir)
	slog.Info("[agents/session] migrated v0.9.0 sessions to SQLite",
		"dir", dir, "sessions", migratedSessions, "children", migratedChildren, "backup_dir", backupDir)
	return nil
}

func bumpV09CtxRev(cur *uint64, recRev, delta uint64) uint64 {
	if recRev > *cur {
		*cur = recRev
	} else {
		*cur += delta
	}
	return *cur
}

func importV09SessionFileTx(ctx context.Context, conn *sql.Conn, id, filePath string) error {
	payloads, err := readV09JournalPayloads(filePath)
	if err != nil {
		return err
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
	now := time.Now().UTC()
	var (
		title, incarnation     = defaultSessionTitle, newSessionJournalIncarnationID()
		createdAt, updatedAt   = now, now
		runtimeCfg             *conversationconfig.Config
		runtimeCfgRev, ctxRev  uint64
		clearAfterSeq          int64
		pendingIntr            *Interruption
		displaySeqByID         = make(map[string]int64)
		agentStreams           = make(map[string]*v09AgentStream)
		agentKeyOrder, kvOrder []string
		kvRecords              = make(map[string]v09KVRecord)
	)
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
		if json.Unmarshal(raw, &typed) != nil {
			continue
		}
		if index == 0 && typed.Type == "session" {
			var hdr struct {
				IncarnationID         string                     `json:"incarnation_id"`
				Title                 string                     `json:"title"`
				CreatedAt             time.Time                  `json:"created_at"`
				UpdatedAt             time.Time                  `json:"updated_at"`
				RuntimeConfig         *conversationconfig.Config `json:"runtime_config"`
				RuntimeConfigRevision uint64                     `json:"runtime_config_revision"`
			}
			if json.Unmarshal(raw, &hdr) == nil {
				if v := strings.TrimSpace(hdr.IncarnationID); v != "" {
					incarnation = v
				}
				if v := strings.TrimSpace(hdr.Title); v != "" {
					title = v
				}
				if !hdr.CreatedAt.IsZero() {
					createdAt, updatedAt = hdr.CreatedAt.UTC(), hdr.CreatedAt.UTC()
				}
				if hdr.UpdatedAt.After(updatedAt) {
					updatedAt = hdr.UpdatedAt.UTC()
				}
				if hdr.RuntimeConfig != nil && hdr.RuntimeConfigRevision > 0 {
					runtimeCfg, runtimeCfgRev = cloneConfigPtr(hdr.RuntimeConfig), hdr.RuntimeConfigRevision
				}
			}
			continue
		}

		switch typed.Type {
		case "":
			var msg agentschema.Message
			if json.Unmarshal(raw, &msg) != nil || validateRawMessage(0, &msg) != nil {
				continue
			}
			ctxRev++
			ts := updatedAt.Add(time.Millisecond)
			advanceTime(ts)
			title = maybeDeriveTitle(title, &msg, "")
			if err := insertMessageEntry(ctx, conn, id, entryKindMessage, &msg, MessageMetadata{ContextRevision: ctxRev}, "", ts); err != nil {
				return err
			}

		case entryKindMessage, entryKindContextMessage:
			var rec messageEntryPayload
			if json.Unmarshal(raw, &rec) != nil {
				continue
			}
			rec.ContextRevision = bumpV09CtxRev(&ctxRev, rec.ContextRevision, 1)
			ts := nonZeroTime(rec.CreatedAt, updatedAt)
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
			if json.Unmarshal(raw, &batch) != nil {
				continue
			}
			batch.ContextRevision = bumpV09CtxRev(&ctxRev, batch.ContextRevision, uint64(len(batch.Messages)))
			ts := nonZeroTime(batch.CreatedAt, updatedAt)
			advanceTime(ts)
			if err := insertContextBatchEntryTx(ctx, conn, id, batch, ts); err != nil {
				return err
			}

		case entryKindClear:
			var marker clearEntryPayload
			if json.Unmarshal(raw, &marker) != nil {
				continue
			}
			marker.ContextRevision = bumpV09CtxRev(&ctxRev, marker.ContextRevision, 1)
			ts := nonZeroTime(marker.CreatedAt, updatedAt)
			advanceTime(ts)
			seq, err := insertClearEntryTx(ctx, conn, id, marker, ts)
			if err != nil {
				return err
			}
			clearAfterSeq = seq

		case entryKindDisplay:
			var rec struct {
				RecordID string `json:"record_id"`
				DisplayEvent
			}
			if json.Unmarshal(raw, &rec) != nil || strings.TrimSpace(rec.Role) == "" {
				continue
			}
			ts := nonZeroTime(rec.CreatedAt, updatedAt)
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
			seq, err := insertSessionEntry(ctx, conn, entryInsert{
				SessionID: id, EntryID: entryID, Kind: entryKindDisplay, Role: rec.Role, RunID: rec.RunID,
				Cycle: rec.AgentCycle, BatchSeq: -1, IsVisible: true, SearchText: displaySearchText(rec.DisplayEvent),
				PayloadJSON: string(encoded), CreatedAt: ts,
			})
			if err != nil {
				return err
			}
			if rec.RecordID != "" {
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
			if json.Unmarshal(raw, &patch) != nil || patch.TargetRecordID == "" {
				continue
			}
			advanceTime(patch.CreatedAt)
			targetSeq, ok := displaySeqByID[patch.TargetRecordID]
			if !ok {
				continue
			}
			var curJSON string
			var display DisplayEvent
			if conn.QueryRowContext(ctx, `SELECT payload_json FROM session_entries WHERE seq = ?`, targetSeq).Scan(&curJSON) != nil || json.Unmarshal([]byte(curJSON), &display) != nil {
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
			display.Content += patch.ContentAppend
			display.Args += patch.ArgsAppend
			updated, err := json.Marshal(display)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `UPDATE session_entries SET payload_json = ?, search_text = ? WHERE seq = ?`,
				string(updated), displaySearchText(display), targetSeq); err != nil {
				return err
			}

		case "session_patch", "session_patch_v2":
			var patch struct {
				Title                 *string                    `json:"title,omitempty"`
				RuntimeConfig         *conversationconfig.Config `json:"runtime_config,omitempty"`
				RuntimeConfigRevision uint64                     `json:"runtime_config_revision,omitempty"`
				UpdatedAt             time.Time                  `json:"updated_at,omitempty"`
			}
			if json.Unmarshal(raw, &patch) == nil {
				if patch.Title != nil && strings.TrimSpace(*patch.Title) != "" {
					title = strings.TrimSpace(*patch.Title)
				}
				if patch.RuntimeConfig != nil && patch.RuntimeConfigRevision > runtimeCfgRev {
					runtimeCfg, runtimeCfgRev = cloneConfigPtr(patch.RuntimeConfig), patch.RuntimeConfigRevision
				}
				advanceTime(patch.UpdatedAt)
			}

		case "interrupt":
			var intr struct{ Interruption }
			if json.Unmarshal(raw, &intr) == nil && intr.ID != "" {
				if intr.Status == InterruptionPending {
					pendingIntr = clonePtrVal(&intr.Interruption)
				}
				advanceTime(intr.CreatedAt)
			}

		case "interruption_patch":
			var patch struct {
				TargetID  string    `json:"target_id"`
				Status    string    `json:"status"`
				UpdatedAt time.Time `json:"updated_at"`
			}
			if json.Unmarshal(raw, &patch) == nil {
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
			if json.Unmarshal(raw, &rec) == nil && rec.Key != "" && json.Valid(rec.Value) {
				existing, ok := kvRecords[rec.Key]
				if !ok {
					kvOrder = append(kvOrder, rec.Key)
				}
				kvRecords[rec.Key] = v09KVRecord{revision: existing.revision + 1, value: append(json.RawMessage(nil), rec.Value...)}
			}

		case externaljournal.RecordType:
			var ext externaljournal.Record
			if json.Unmarshal(raw, &ext) != nil {
				continue
			}
			advanceTime(ext.CreatedAt)
			if err := insertExternalRecordTx(ctx, conn, id, ext); err != nil {
				return err
			}

		case sessionjournal.RecordType:
			var env sessionjournal.Envelope
			if json.Unmarshal(raw, &env) != nil {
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
			var afterSeq int64
			_ = conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM session_entries WHERE session_id = ?`, id).Scan(&afterSeq)
			stream.records = append(stream.records, agentsession.Record{
				Kind: env.Kind, Version: env.Version, Data: sanitizeMigratedAgentRecordData(env.Kind, env.Data),
			})
			stream.afterSeqs = append(stream.afterSeqs, afterSeq)
		}
	}

	cfgJSON, intrJSON := "", ""
	if runtimeCfg != nil && runtimeCfgRev > 0 {
		raw, err := json.Marshal(runtimeCfg)
		if err != nil {
			return err
		}
		cfgJSON = string(raw)
	}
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
		    context_revision = ?, clear_after_seq = ?, pending_interrupt_json = ?, created_at = ?, updated_at = ?
		WHERE id = ?
	`, incarnation, title, cfgJSON, int64(runtimeCfgRev), int64(ctxRev), clearAfterSeq, intrJSON,
		createdAt.UnixNano(), updatedAt.UnixNano(), id); err != nil {
		return err
	}
	for _, k := range kvOrder {
		rec := kvRecords[k]
		if _, err := conn.ExecContext(ctx, `INSERT INTO session_kv_records (session_id, key, revision, value_json, updated_at) VALUES (?, ?, ?, ?, ?)`,
			id, k, int64(rec.revision), string(rec.value), updatedAt.UnixNano()); err != nil {
			return err
		}
	}
	for _, ck := range agentKeyOrder {
		if stream := agentStreams[ck]; stream != nil && len(stream.records) > 0 {
			if _, err := appendAgentRecordsWithSeqTx(ctx, conn, stream.key, ck, id, false, true, 0, stream.records, stream.afterSeqs); err != nil {
				slog.Warn("[agents/session] skipped incompatible v0.9.0 embedded agent stream", "session_id", id, "key", ck, "error", err)
			}
		}
	}
	return nil
}

// sanitizeMigratedAgentRecordData strips legacy Elision SourceHash fields cleanly
// during v0.9.0 -> SQLite migration so migrated elision records never carry stale hashes.
func sanitizeMigratedAgentRecordData(kind string, data json.RawMessage) json.RawMessage {
	if kind == "session.capability_set" {
		var p capabilityPayload
		var elision agenthistory.ElisionRecord
		if json.Unmarshal(data, &p) == nil && p.Capability == agenthistory.ElisionCapability && json.Unmarshal(p.State, &elision) == nil {
			if cleanState, err := json.Marshal(elision); err == nil {
				p.State = cleanState
				if reencoded, err := json.Marshal(p); err == nil {
					return reencoded
				}
			}
		}
	}
	return append(json.RawMessage(nil), data...)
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
		if json.Unmarshal(raw, &manifest) != nil || manifest.Version != 2 {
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
		lines, err := readV09JournalPayloads(filepath.Join(childrenDir, hexDigest+".jsonl"))
		if err != nil || len(lines) == 0 {
			continue
		}
		var records []agentsession.Record
		for _, line := range lines {
			var tx struct {
				Version int                   `json:"version"`
				Records []agentsession.Record `json:"records"`
			}
			if json.Unmarshal(line, &tx) == nil && tx.Version == 2 {
				for _, rec := range tx.Records {
					rec.Data = sanitizeMigratedAgentRecordData(rec.Kind, rec.Data)
					records = append(records, rec)
				}
			}
		}
		if len(records) == 0 {
			continue
		}
		if _, err := appendAgentRecordsWithSeqTx(ctx, conn, key, ck, "", true, false, 0, records, nil); err != nil {
			slog.Warn("[agents/session] skipped unreadable v0.9.0 child session during migration", "key", ck, "error", err)
			continue
		}
		imported++
	}
	return imported, nil
}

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
				break
			}
			return nil, fmt.Errorf("invalid JSON in v0.9.0 journal %s", filePath)
		}
		var env struct {
			Journal string            `json:"journal"`
			Records []json.RawMessage `json:"records"`
		}
		if json.Unmarshal(trimmed, &env) == nil && env.Journal == "denova.conversation.journal" && len(env.Records) > 0 {
			for _, rec := range env.Records {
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

func copyRegularFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o600)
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
		if entry.IsDir() {
			if name == "children" {
				srcDir, dstDir := filepath.Join(dir, name), filepath.Join(backupDir, name)
				if err := filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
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
					return copyRegularFile(path, target)
				}); err != nil {
					return "", err
				}
			}
			continue
		}
		if strings.HasSuffix(name, ".jsonl") || name == "active.json" {
			if err := copyRegularFile(filepath.Join(dir, name), filepath.Join(backupDir, name)); err != nil {
				return "", err
			}
		}
	}
	return backupDir, nil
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
		if strings.HasSuffix(name, ".jsonl") || strings.HasSuffix(name, ".idx.json") ||
			strings.HasSuffix(name, ".idx.json.current") || strings.HasSuffix(name, ".lock") || name == "active.json" {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}
