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

type (
	v09SessionHeader struct {
		IncarnationID         string                     `json:"incarnation_id"`
		Title                 *string                    `json:"title,omitempty"`
		CreatedAt             time.Time                  `json:"created_at,omitempty"`
		UpdatedAt             time.Time                  `json:"updated_at,omitempty"`
		RuntimeConfig         *conversationconfig.Config `json:"runtime_config,omitempty"`
		RuntimeConfigRevision uint64                     `json:"runtime_config_revision,omitempty"`
	}
	v09DisplayPatch struct {
		TargetRecordID string          `json:"target_record_id"`
		Status         *string         `json:"status,omitempty"`
		Result         *string         `json:"result,omitempty"`
		Ask            *AskInteraction `json:"ask,omitempty"`
		ContentAppend  string          `json:"content_append,omitempty"`
		ArgsAppend     string          `json:"args_append,omitempty"`
		CreatedAt      time.Time       `json:"created_at,omitempty"`
	}
	v09RecordEnvelope struct {
		Type      string            `json:"type"`
		RecordID  string            `json:"record_id"`
		TargetID  string            `json:"target_id"`
		Status    string            `json:"status"`
		UpdatedAt time.Time         `json:"updated_at"`
		ActiveID  string            `json:"active_id"`
		Journal   string            `json:"journal"`
		Records   []json.RawMessage `json:"records"`
	}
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
	ctx, migratedSessions, migratedChildren := context.Background(), 0, 0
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
			} else if err := importV09SessionFileTx(ctx, conn, id, path); err != nil {
				slog.Warn("[agents/session] skipped unreadable v0.9.0 session during migration", "session_id", id, "path", path, "error", err)
			} else {
				migratedSessions++
			}
		}
		if migratedChildren, err = importV09ChildrenDirTx(ctx, conn, filepath.Join(dir, "children")); err != nil {
			return err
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
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() && name == "children" {
			_ = os.RemoveAll(filepath.Join(dir, name))
		} else if !entry.IsDir() && (name == "active.json" || slices.ContainsFunc([]string{".jsonl", ".idx.json", ".idx.json.current", ".lock"}, func(sfx string) bool { return strings.HasSuffix(name, sfx) })) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
	slog.Info("[agents/session] migrated v0.9.0 sessions to SQLite", "dir", dir, "sessions", migratedSessions, "children", migratedChildren, "backup_dir", backupDir)
	return nil
}

func importV09SessionFileTx(ctx context.Context, conn *sql.Conn, id, filePath string) error {
	payloads, err := readV09JournalPayloads(filePath)
	if err != nil {
		return err
	}
	type v09AgentStream struct {
		ck        string
		key       agentsession.Key
		records   []agentsession.Record
		afterSeqs []int64
	}
	now := time.Now().UTC()
	header := sessionHeaderRow{ID: id, Incarnation: newID("journal-"), Title: defaultSessionTitle, CreatedAt: now, UpdatedAt: now}
	if err := upsertSessionHeaderTx(ctx, conn, header); err != nil {
		return err
	}
	displaySeqByID, agentStreams := map[string]int64{}, []*v09AgentStream(nil)
	advanceTime := func(ts time.Time) time.Time {
		if ts.IsZero() {
			return header.UpdatedAt
		}
		if header.CreatedAt.Equal(now) || ts.Before(header.CreatedAt) {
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
	for index, raw := range payloads {
		env, decErr := decodeJSON[v09RecordEnvelope](raw)
		if decErr != nil {
			continue
		}
		var writeErr error
		switch {
		case (index == 0 && env.Type == "session") || env.Type == "session_patch" || env.Type == "session_patch_v2":
			if hdr, err := decodeJSON[v09SessionHeader](raw); err == nil {
				if hdr.Title != nil {
					header.Title = firstNonEmpty(*hdr.Title, header.Title)
				}
				if index == 0 && env.Type == "session" {
					header.Incarnation = firstNonEmpty(hdr.IncarnationID, header.Incarnation)
					if !hdr.CreatedAt.IsZero() {
						header.CreatedAt, header.UpdatedAt = hdr.CreatedAt.UTC(), hdr.CreatedAt.UTC()
					}
				}
				advanceTime(hdr.UpdatedAt.UTC())
				if hdr.RuntimeConfig != nil && hdr.RuntimeConfigRevision > header.RuntimeConfigRevision {
					header.RuntimeConfig, header.RuntimeConfigRevision = cloneConfigPtr(hdr.RuntimeConfig), hdr.RuntimeConfigRevision
				}
			}
		case env.Type == "":
			if msg, err := decodeJSON[agentschema.Message](raw); err == nil && validateRawMessage(0, &msg) == nil {
				header.ContextRevision++
				ts := advanceTime(header.UpdatedAt.Add(time.Millisecond))
				header.Title = maybeDeriveTitle(header.Title, &msg, "")
				var seq int64
				seq, writeErr = insertMessageEntry(ctx, conn, id, entryKindMessage, &msg, MessageMetadata{ContextRevision: header.ContextRevision}, "", ts)
				if writeErr == nil && seq > header.LastContextSeq {
					header.LastContextSeq = seq
				}
			}
		case env.Type == entryKindMessage || env.Type == entryKindContextMessage:
			if rec, err := decodeJSON[messageEntryPayload](raw); err == nil {
				rec.ContextRevision = bumpRev(rec.ContextRevision, 1)
				commitHash := ""
				if rec.AgentCommandID != "" && rec.AgentOperationID != "" && rec.AgentCycle > 0 {
					commitHash, _ = domainMessageHash(rec.Message, rec.MessageMetadata)
				}
				var seq int64
				seq, writeErr = insertMessageEntry(ctx, conn, id, env.Type, &rec.Message, rec.MessageMetadata, commitHash, advanceTime(rec.CreatedAt))
				if writeErr == nil && seq > header.LastContextSeq {
					header.LastContextSeq = seq
				}
			}
		case env.Type == entryKindContextBatch:
			if batch, err := decodeJSON[contextBatchPayload](raw); err == nil {
				batch.ContextRevision = bumpRev(batch.ContextRevision, uint64(len(batch.Messages)))
				var seq int64
				seq, writeErr = insertContextBatchEntryTx(ctx, conn, id, batch, advanceTime(batch.CreatedAt))
				if writeErr == nil && seq > header.LastContextSeq {
					header.LastContextSeq = seq
				}
			}
		case env.Type == entryKindClear:
			if marker, err := decodeJSON[clearEntryPayload](raw); err == nil {
				marker.ContextRevision = bumpRev(marker.ContextRevision, 1)
				header.ClearAfterSeq, writeErr = insertClearEntryTx(ctx, conn, id, marker, advanceTime(marker.CreatedAt))
				if writeErr == nil && header.ClearAfterSeq > header.LastContextSeq {
					header.LastContextSeq = header.ClearAfterSeq
				}
			}
		case env.Type == entryKindDisplay:
			if ev, err := decodeJSON[DisplayEvent](raw); err == nil && strings.TrimSpace(ev.Role) != "" {
				ev.CreatedAt = advanceTime(ev.CreatedAt)
				if seq, err := insertDisplayEntryTx(ctx, conn, id, ev, env.RecordID); err != nil {
					writeErr = err
				} else if env.RecordID != "" {
					displaySeqByID[env.RecordID] = seq
				}
			}
		case env.Type == "display_patch":
			writeErr = applyV09DisplayPatchTx(ctx, conn, raw, displaySeqByID, advanceTime)
		case env.Type == "interrupt":
			if intr, err := decodeJSON[Interruption](raw); err == nil && intr.ID != "" {
				if intr.Status == InterruptionPending {
					header.PendingInterrupt = &intr
				}
				advanceTime(intr.CreatedAt)
			}
		case env.Type == "interruption_patch":
			if header.PendingInterrupt != nil && header.PendingInterrupt.ID == env.TargetID && env.Status == InterruptionResolved {
				header.PendingInterrupt = nil
			}
			advanceTime(env.UpdatedAt)
		case env.Type == "platform_session":
			if kv, err := decodeJSON[struct {
				Key   string          `json:"key"`
				Value json.RawMessage `json:"value"`
			}](raw); err == nil && kv.Key != "" && json.Valid(kv.Value) {
				_, writeErr = conn.ExecContext(ctx, `INSERT INTO session_kv_records (session_id, key, revision, value_json, updated_at) VALUES (?, ?, 1, ?, ?) ON CONFLICT(session_id, key) DO UPDATE SET revision = revision + 1, value_json = excluded.value_json, updated_at = excluded.updated_at`,
					id, kv.Key, string(kv.Value), header.UpdatedAt.UnixNano())
			}
		case env.Type == externaljournal.RecordType:
			if ext, err := decodeJSON[externaljournal.Record](raw); err == nil {
				advanceTime(ext.CreatedAt)
				var lastCtxSeq, ckptSeq int64
				lastCtxSeq, ckptSeq, writeErr = insertExternalRecordTx(ctx, conn, id, ext, "")
				if writeErr == nil {
					if lastCtxSeq > header.LastContextSeq {
						header.LastContextSeq = lastCtxSeq
					}
					if ckptSeq > header.ExternalCheckpointSeq {
						header.ExternalCheckpointSeq = ckptSeq
					}
				}
			}
		case env.Type == sessionjournal.RecordType:
			if je, err := decodeJSON[sessionjournal.Envelope](raw); err == nil {
				if ck, err := agentsession.CanonicalKey(je.Key); err == nil {
					if je.Deleted {
						agentStreams = slices.DeleteFunc(agentStreams, func(s *v09AgentStream) bool { return s.ck == ck })
						continue
					}
					idx := slices.IndexFunc(agentStreams, func(s *v09AgentStream) bool { return s.ck == ck })
					if idx < 0 {
						agentStreams, idx = append(agentStreams, &v09AgentStream{ck: ck, key: je.Key}), len(agentStreams)
					}
					afterSeq, _, _ := queryScalar[int64](ctx, conn, `SELECT COALESCE(MAX(seq), 0) FROM session_entries WHERE session_id = ?`, id)
					st := agentStreams[idx]
					st.records, st.afterSeqs = append(st.records, agentsession.Record{Kind: je.Kind, Version: je.Version, Data: sanitizeMigratedAgentRecordData(je.Kind, je.Data)}), append(st.afterSeqs, afterSeq)
				}
			}
		}
		if writeErr != nil {
			return writeErr
		}
	}
	if err := upsertSessionHeaderTx(ctx, conn, header); err != nil {
		return err
	}
	for _, stream := range agentStreams {
		if len(stream.records) > 0 {
			if _, err := appendAgentRecordsWithSeqTx(ctx, nil, conn, stream.key, stream.ck, id, false, 0, stream.records, stream.afterSeqs); err != nil {
				slog.Warn("[agents/session] skipped incompatible v0.9.0 embedded agent stream", "session_id", id, "key", stream.ck, "error", err)
			}
		}
	}
	return nil
}

func applyV09DisplayPatchTx(ctx context.Context, conn *sql.Conn, raw json.RawMessage, displaySeqByID map[string]int64, advanceTime func(time.Time) time.Time) error {
	patch, err := decodeJSON[v09DisplayPatch](raw)
	if err != nil || patch.TargetRecordID == "" {
		return nil
	}
	advanceTime(patch.CreatedAt)
	targetSeq, ok := displaySeqByID[patch.TargetRecordID]
	if !ok {
		return nil
	}
	curJSON, found, err := queryScalar[string](ctx, conn, `SELECT payload_json FROM session_entries WHERE seq = ?`, targetSeq)
	display, decErr := decodeJSONString[DisplayEvent](curJSON)
	if err != nil || !found || decErr != nil {
		return nil
	}
	if patch.Status != nil {
		display.Status = *patch.Status
	}
	if patch.Ask != nil {
		display.Ask = patch.Ask
	}
	if patch.Result != nil {
		display.Result = *patch.Result
	}
	display.Content, display.Args = display.Content+patch.ContentAppend, display.Args+patch.ArgsAppend
	updated, err := encodeJSONString(display)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, `UPDATE session_entries SET payload_json = ?, search_text = ? WHERE seq = ?`, updated, displaySearchText(display), targetSeq)
	return err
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

func importV09ChildrenDirTx(ctx context.Context, conn *sql.Conn, childrenDir string) (int, error) {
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
			continue
		}
		key, ck, err := normalizeAgentKey(m.Key)
		hexDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(ck)))
		lines, lineErr := readV09JournalPayloads(filepath.Join(childrenDir, hexDigest+".jsonl"))
		if err != nil || lineErr != nil || m.KeySHA256 != hexDigest || filepath.Base(manifestPath) != hexDigest+".manifest.json" {
			continue
		}
		var records []agentsession.Record
		for _, line := range lines {
			if tx, err := decodeJSON[struct {
				Version int                   `json:"version"`
				Records []agentsession.Record `json:"records"`
			}](line); err == nil && tx.Version == 2 {
				for _, rec := range tx.Records {
					rec.Data = sanitizeMigratedAgentRecordData(rec.Kind, rec.Data)
					records = append(records, rec)
				}
			}
		}
		if len(records) == 0 {
			continue
		}
		if _, err := appendAgentRecordsWithSeqTx(ctx, nil, conn, key, ck, "", true, 0, records, nil); err != nil {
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
		if trimmed := bytes.TrimRight(line, "\r\n"); len(bytes.TrimSpace(trimmed)) != 0 {
			if !json.Valid(trimmed) {
				if errors.Is(readErr, io.EOF) && (len(line) == 0 || line[len(line)-1] != '\n') {
					break
				}
				return nil, fmt.Errorf("invalid JSON in v0.9.0 journal %s", filePath)
			}
			if env, err := decodeJSON[v09RecordEnvelope](trimmed); err == nil && env.Journal == "denova.conversation.journal" && len(env.Records) > 0 {
				payloads = append(payloads, env.Records...)
			} else {
				payloads = append(payloads, trimmed)
			}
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
			if data, err := os.ReadFile(src); err != nil {
				return "", err
			} else if err := os.WriteFile(dst, data, 0o600); err != nil {
				return "", err
			}
		}
	}
	return backupDir, nil
}
