package session

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	agentcontext "denova/internal/agents/context"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/conversationjournal"
	externaljournal "denova/internal/agents/runtime/external/journal"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	maxDisplayContentBytes        = 256 * 1024
	maxUserMessageReferences      = 256
	maxUserReferenceLabelBytes    = 1024
	maxUserReferenceDetailBytes   = 2048
	maxUserReferenceMetadataBytes = 128 * 1024
)

func (s *Session) getDB() (*sessionDB, error) {
	if s == nil {
		return nil, errors.New("session is nil")
	}
	s.mu.Lock()
	closed, owned, store := s.closed, s.ownedDB, s.store
	s.mu.Unlock()
	if closed {
		return nil, ErrSessionClosed
	}
	if owned != nil {
		return owned, nil
	}
	if store != nil {
		return store.ensureDB()
	}
	return nil, ErrSessionClosed
}

func (s *Session) withSessionWriteTx(ctx context.Context, fn func(conn *sql.Conn, header sessionHeaderRow) (time.Time, error)) error {
	ctx = defaultContext(ctx)
	db, err := s.getDB()
	if err != nil {
		return err
	}
	var updatedAt time.Time
	err = db.withWriteTx(ctx, func(conn *sql.Conn) error {
		header, found, err := loadSessionHeader(ctx, conn, s.ID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: %s", ErrStoredSessionNotFound, s.ID)
		}
		ts, err := fn(conn, header)
		if err != nil {
			return err
		}
		updatedAt = ts
		return nil
	})
	if err == nil && !updatedAt.IsZero() {
		s.syncTimestamps(time.Time{}, updatedAt)
	}
	return err
}

func (s *Session) withReadHeader(ctx context.Context) (*sessionDB, sessionHeaderRow, error) {
	ctx = defaultContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, sessionHeaderRow{}, err
	}
	db, err := s.getDB()
	if err != nil {
		return nil, sessionHeaderRow{}, err
	}
	header, found, err := loadSessionHeader(ctx, db.reader, s.ID)
	if err != nil {
		return nil, sessionHeaderRow{}, err
	}
	if !found {
		return nil, sessionHeaderRow{}, fmt.Errorf("%w: %s", ErrStoredSessionNotFound, s.ID)
	}
	return db, header, nil
}

func (s *Session) withReadTx(ctx context.Context, fn func(db *sessionDB, tx *sql.Tx, header sessionHeaderRow) error) error {
	ctx = defaultContext(ctx)
	db, err := s.getDB()
	if err != nil {
		return err
	}
	tx, err := db.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	header, found, err := loadSessionHeader(ctx, tx, s.ID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: %s", ErrStoredSessionNotFound, s.ID)
	}
	return fn(db, tx, header)
}

// Close marks this Session handle unavailable and releases any standalone DB reference.
func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	owned := s.ownedDB
	s.ownedDB = nil
	s.mu.Unlock()
	if owned != nil {
		return owned.release()
	}
	return nil
}

// RefreshCanonical refreshes cached session timestamps from SQLite.
func (s *Session) RefreshCanonical(ctx context.Context) error {
	_, row, err := s.withReadHeader(ctx)
	if err != nil {
		return err
	}
	s.syncTimestamps(row.CreatedAt, row.UpdatedAt)
	return nil
}

func (s *Session) syncTimestamps(createdAt, updatedAt time.Time) {
	s.mu.Lock()
	if !createdAt.IsZero() && s.CreatedAt.IsZero() {
		s.CreatedAt = createdAt
	}
	if updatedAt.After(s.UpdatedAt) {
		s.UpdatedAt = updatedAt
	}
	s.mu.Unlock()
}

func (s *Session) artifactBasePath() string {
	if s == nil || strings.TrimSpace(s.dir) == "" || strings.TrimSpace(s.ID) == "" {
		return ""
	}
	return filepath.Join(s.dir, s.ID+".jsonl")
}

// Append persists one visible canonical message.
func (s *Session) Append(msg *agentschema.Message) error {
	return s.AppendWithMetadata(msg, MessageMetadata{})
}

// AppendWithMetadata persists one visible canonical message with metadata.
func (s *Session) AppendWithMetadata(msg *agentschema.Message, metadata MessageMetadata) error {
	return s.appendMessages(context.Background(), []*agentschema.Message{msg}, []MessageMetadata{metadata}, entryKindMessage)
}

// AppendContextMessage persists a model-visible message hidden from UI history.
func (s *Session) AppendContextMessage(msg *agentschema.Message) error {
	if msg == nil || (msg.Role == "" && strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0) {
		return nil
	}
	return s.appendMessages(context.Background(), []*agentschema.Message{msg}, []MessageMetadata{{}}, entryKindContextMessage)
}

// AppendContextMessages atomically persists a batch of model-visible, UI-hidden messages.
func (s *Session) AppendContextMessages(messages ...*agentschema.Message) error {
	if len(messages) == 0 {
		return nil
	}
	return s.appendMessages(context.Background(), messages, make([]MessageMetadata, len(messages)), entryKindContextMessage)
}

func (s *Session) appendMessages(ctx context.Context, messages []*agentschema.Message, metadata []MessageMetadata, kind string) error {
	if len(messages) == 0 || len(messages) != len(metadata) {
		return fmt.Errorf("invalid session message batch")
	}
	return s.withSessionWriteTx(ctx, func(conn *sql.Conn, header sessionHeaderRow) (time.Time, error) {
		now, nextTitle, ctxRev := time.Now().UTC(), header.Title, header.ContextRevision
		for i, msg := range messages {
			if err := validateRawMessage(i, msg); err != nil {
				return time.Time{}, err
			}
			ctxRev++
			meta := sanitizeMessageMetadata(metadata[i])
			meta.ContextRevision = ctxRev
			if err := insertMessageEntry(ctx, conn, s.ID, kind, msg, meta, "", now); err != nil {
				return time.Time{}, err
			}
			nextTitle = maybeDeriveTitle(nextTitle, msg, meta.DisplayContent)
		}
		now = clampUpdatedAt(now, header.UpdatedAt)
		_, err := conn.ExecContext(ctx, `UPDATE sessions SET title = ?, context_revision = ?, updated_at = ? WHERE id = ?`,
			nextTitle, int64(ctxRev), now.UnixNano(), s.ID)
		return now, err
	})
}

// GetMessages returns all persisted raw messages for this session.
func (s *Session) GetMessages() []*agentschema.Message {
	db, err := s.getDB()
	if err != nil {
		return nil
	}
	msgs, err := readRawMessages(context.Background(), db.reader, s.ID, 0)
	if err != nil {
		slog.Error("[agents/session] read raw messages failed", "session_id", s.ID, "error", err)
		return nil
	}
	return msgs
}

// GetEffectiveMessages returns raw messages after any historical clear boundary.
func (s *Session) GetEffectiveMessages() []*agentschema.Message {
	db, header, err := s.withReadHeader(context.Background())
	if err != nil {
		return nil
	}
	msgs, err := readRawMessages(context.Background(), db.reader, s.ID, header.ClearAfterSeq)
	if err != nil {
		slog.Error("[agents/session] read effective messages failed", "session_id", s.ID, "error", err)
		return nil
	}
	return msgs
}

func readRawMessages(ctx context.Context, q sqlQuerier, sessionID string, afterSeq int64) ([]*agentschema.Message, error) {
	result := make([]*agentschema.Message, 0)
	err := eachRow(ctx, q, `
		SELECT kind, payload_json FROM session_entries
		WHERE session_id = ? AND seq > ? AND kind IN ('message', 'context_message', 'context_batch')
		ORDER BY seq ASC
	`, []any{sessionID, afterSeq}, func(rows *sql.Rows) error {
		var kind, payload string
		if err := rows.Scan(&kind, &payload); err != nil {
			return err
		}
		if kind == entryKindContextBatch {
			var batch contextBatchPayload
			if err := json.Unmarshal([]byte(payload), &batch); err != nil {
				return err
			}
			for i := range batch.Messages {
				result = append(result, batch.Messages[i].Clone())
			}
			return nil
		}
		var rec messageEntryPayload
		if err := json.Unmarshal([]byte(payload), &rec); err != nil {
			return err
		}
		result = append(result, rec.Message.Clone())
		return nil
	})
	return result, err
}

func countRawMessagesRange(ctx context.Context, q sqlQuerier, sessionID string, afterSeq, throughSeq int64, inclusive bool) (int, error) {
	query, args := `SELECT kind, payload_json FROM session_entries WHERE session_id = ? AND seq > ?`, []any{sessionID, afterSeq}
	if throughSeq > 0 {
		op := `<`
		if inclusive {
			op = `<=`
		}
		query += ` AND seq ` + op + ` ?`
		args = append(args, throughSeq)
	}
	query += ` AND kind IN ('message', 'context_message', 'context_batch') ORDER BY seq ASC`
	total := 0
	err := eachRow(ctx, q, query, args, func(rows *sql.Rows) error {
		var kind, payload string
		if err := rows.Scan(&kind, &payload); err != nil {
			return err
		}
		if kind == entryKindContextBatch {
			var batch contextBatchPayload
			if err := json.Unmarshal([]byte(payload), &batch); err != nil {
				return err
			}
			total += len(batch.Messages)
		} else {
			total++
		}
		return nil
	})
	return total, err
}

// MessageCountTotal returns the total raw message count.
func (s *Session) MessageCountTotal() int {
	db, err := s.getDB()
	if err != nil {
		return 0
	}
	count, _ := countRawMessagesRange(context.Background(), db.reader, s.ID, 0, 0, false)
	return count
}

// MessageCount returns the count of visible user/assistant message entries.
func (s *Session) MessageCount() int {
	db, err := s.getDB()
	if err != nil {
		return 0
	}
	var count int
	_ = db.reader.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM session_entries WHERE session_id = ? AND kind = 'message'`, s.ID,
	).Scan(&count)
	return count
}

// History returns the recent visible UI history window.
func (s *Session) History() []HistoryEntry {
	page, err := s.ReadHistoryPage(context.Background(), -1, 500)
	if err != nil {
		slog.Error("[agents/session] read session history failed", "session_id", s.ID, "error", err)
		return nil
	}
	return page.Entries
}

// Rename updates the session title durably.
func (s *Session) Rename(title string) error {
	if title = strings.TrimSpace(title); title == "" {
		return fmt.Errorf("session title is required")
	}
	return s.withSessionWriteTx(context.Background(), func(conn *sql.Conn, header sessionHeaderRow) (time.Time, error) {
		now := clampUpdatedAt(time.Now().UTC(), header.UpdatedAt)
		_, err := conn.ExecContext(context.Background(), `UPDATE sessions SET title = ?, updated_at = ? WHERE id = ?`, title, now.UnixNano(), s.ID)
		return now, err
	})
}

// Title returns the persisted session title.
func (s *Session) Title() string {
	db, err := s.getDB()
	if err != nil {
		return defaultSessionTitle
	}
	var title string
	if db.reader.QueryRowContext(context.Background(), `SELECT title FROM sessions WHERE id = ?`, s.ID).Scan(&title) != nil || strings.TrimSpace(title) == "" {
		return defaultSessionTitle
	}
	return title
}

// MarkInterrupted persists a pending abnormal interruption for explicit user recovery.
func (s *Session) MarkInterrupted(userMessage, assistantContent, reason string) error {
	return s.withSessionWriteTx(context.Background(), func(conn *sql.Conn, header sessionHeaderRow) (time.Time, error) {
		now := time.Now().UTC()
		raw, err := json.Marshal(Interruption{
			ID: newInterruptionID(), Status: InterruptionPending,
			UserMessage: strings.TrimSpace(userMessage), AssistantContent: assistantContent,
			Reason: strings.TrimSpace(reason), CreatedAt: now,
		})
		if err != nil {
			return time.Time{}, err
		}
		now = clampUpdatedAt(now, header.UpdatedAt)
		_, err = conn.ExecContext(context.Background(),
			`UPDATE sessions SET pending_interrupt_json = ?, updated_at = ? WHERE id = ?`, string(raw), now.UnixNano(), s.ID)
		return now, err
	})
}

// PendingInterruption returns the current pending interruption, if any.
func (s *Session) PendingInterruption() *Interruption {
	_, header, err := s.withReadHeader(context.Background())
	if err != nil || header.PendingInterrupt == nil || header.PendingInterrupt.Status != InterruptionPending {
		return nil
	}
	return clonePtrVal(header.PendingInterrupt)
}

// ResolveInterruption marks the pending interruption as resolved.
func (s *Session) ResolveInterruption(id string) error {
	return s.withSessionWriteTx(context.Background(), func(conn *sql.Conn, header sessionHeaderRow) (time.Time, error) {
		if header.PendingInterrupt == nil || header.PendingInterrupt.ID != id {
			return time.Time{}, fmt.Errorf("interruption record not found: %s", id)
		}
		now := clampUpdatedAt(time.Now().UTC(), header.UpdatedAt)
		_, err := conn.ExecContext(context.Background(),
			`UPDATE sessions SET pending_interrupt_json = '', updated_at = ? WHERE id = ?`, now.UnixNano(), s.ID)
		return now, err
	})
}

// PlatformRecord reads a plugin-owned KV record and its CAS revision.
func (s *Session) PlatformRecord(ctx context.Context, key string) (json.RawMessage, uint64, error) {
	db, err := s.getDB()
	if err != nil {
		return nil, 0, err
	}
	var rev int64
	var val string
	err = db.reader.QueryRowContext(defaultContext(ctx),
		`SELECT revision, value_json FROM session_kv_records WHERE session_id = ? AND key = ?`, s.ID, key,
	).Scan(&rev, &val)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	return json.RawMessage(val), uint64(rev), err
}

// SetPlatformRecord durably writes one plugin KV record with CAS revision protection.
func (s *Session) SetPlatformRecord(ctx context.Context, key string, expected uint64, value json.RawMessage) (uint64, error) {
	ctx = defaultContext(ctx)
	if (key != "configuration" && !strings.HasPrefix(key, "request/")) || len(key) > 256 || len(value) > 1<<20 || !json.Valid(value) {
		return 0, fmt.Errorf("invalid platform Session record")
	}
	var nextRev uint64
	err := s.withSessionWriteTx(ctx, func(conn *sql.Conn, _ sessionHeaderRow) (time.Time, error) {
		var currentRev int64
		if err := conn.QueryRowContext(ctx, `SELECT revision FROM session_kv_records WHERE session_id = ? AND key = ?`, s.ID, key).Scan(&currentRev); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, err
		}
		if uint64(currentRev) != expected {
			return time.Time{}, fmt.Errorf("%w: platform Session record changed", conversationjournal.ErrConflict)
		}
		nextRev = uint64(currentRev) + 1
		_, err := conn.ExecContext(ctx, `
			INSERT INTO session_kv_records (session_id, key, revision, value_json, updated_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(session_id, key) DO UPDATE SET revision = excluded.revision, value_json = excluded.value_json, updated_at = excluded.updated_at
		`, s.ID, key, int64(nextRev), string(value), time.Now().UTC().UnixNano())
		return time.Time{}, err
	})
	return nextRev, err
}

// RuntimeConfig returns the complete per-conversation Agent selection.
func (s *Session) RuntimeConfig() (conversationconfig.Snapshot, bool) {
	_, header, err := s.withReadHeader(context.Background())
	if err != nil || header.RuntimeConfig == nil || header.RuntimeConfigRevision == 0 {
		return conversationconfig.Snapshot{}, false
	}
	return conversationconfig.Snapshot{Config: header.RuntimeConfig.Clone(), Revision: header.RuntimeConfigRevision}, true
}

// EnsureRuntimeConfig initializes a session's runtime config exactly once.
func (s *Session) EnsureRuntimeConfig(seed conversationconfig.Config) (conversationconfig.Snapshot, error) {
	if err := conversationconfig.ValidateShape(seed, seed.AgentKind); err != nil {
		return conversationconfig.Snapshot{}, err
	}
	var snapshot conversationconfig.Snapshot
	err := s.withSessionWriteTx(context.Background(), func(conn *sql.Conn, header sessionHeaderRow) (time.Time, error) {
		if header.RuntimeConfig != nil && header.RuntimeConfigRevision > 0 {
			if header.RuntimeConfig.AgentKind != seed.AgentKind {
				return time.Time{}, fmt.Errorf("conversation Agent kind is immutable: have=%q want=%q", header.RuntimeConfig.AgentKind, seed.AgentKind)
			}
			snapshot = conversationconfig.Snapshot{Config: header.RuntimeConfig.Clone(), Revision: header.RuntimeConfigRevision}
			return time.Time{}, nil
		}
		return s.writeRuntimeConfigTx(context.Background(), conn, header, seed, 1, &snapshot)
	})
	return snapshot, err
}

// SetRuntimeConfig replaces the conversation runtime config using optimistic CAS.
func (s *Session) SetRuntimeConfig(next conversationconfig.Config, expectedRevision uint64) (conversationconfig.Snapshot, error) {
	if err := conversationconfig.ValidateShape(next, next.AgentKind); err != nil {
		return conversationconfig.Snapshot{}, err
	}
	var snapshot conversationconfig.Snapshot
	err := s.withSessionWriteTx(context.Background(), func(conn *sql.Conn, header sessionHeaderRow) (time.Time, error) {
		if header.RuntimeConfig == nil {
			return time.Time{}, conversationconfig.ErrNotInitialized
		}
		if next.AgentKind != header.RuntimeConfig.AgentKind {
			return time.Time{}, fmt.Errorf("conversation Agent kind is immutable: have=%q want=%q", header.RuntimeConfig.AgentKind, next.AgentKind)
		}
		if next.CustomAgentID != header.RuntimeConfig.CustomAgentID {
			return time.Time{}, fmt.Errorf("conversation custom Agent is immutable; create a new conversation to switch Agents")
		}
		if expectedRevision == 0 || header.RuntimeConfigRevision != expectedRevision {
			return time.Time{}, fmt.Errorf("%w: have=%d want=%d", conversationconfig.ErrRevisionConflict, header.RuntimeConfigRevision, expectedRevision)
		}
		extProj, err := loadExternalProjection(context.Background(), conn, s.ID, header.ClearAfterSeq)
		if err != nil {
			return time.Time{}, err
		}
		if err := extProj.RequireIdle(); err != nil {
			return time.Time{}, err
		}
		return s.writeRuntimeConfigTx(context.Background(), conn, header, next, header.RuntimeConfigRevision+1, &snapshot)
	})
	return snapshot, err
}

func (s *Session) writeRuntimeConfigTx(ctx context.Context, conn *sql.Conn, header sessionHeaderRow, cfg conversationconfig.Config, rev uint64, out *conversationconfig.Snapshot) (time.Time, error) {
	cloned := cfg.Clone()
	raw, err := json.Marshal(cloned)
	if err != nil {
		return time.Time{}, err
	}
	now := clampUpdatedAt(time.Now().UTC(), header.UpdatedAt)
	if _, err := conn.ExecContext(ctx, `UPDATE sessions SET runtime_config_json = ?, runtime_config_revision = ?, updated_at = ? WHERE id = ?`,
		string(raw), int64(rev), now.UnixNano(), s.ID); err != nil {
		return time.Time{}, err
	}
	*out = conversationconfig.Snapshot{Config: cloned, Revision: rev}
	return now, nil
}

// AppendDisplayEvent persists one immutable display-only timeline event.
func (s *Session) AppendDisplayEvent(event DisplayEvent) error {
	if strings.TrimSpace(event.Role) == "" {
		return fmt.Errorf("display event role is required")
	}
	return s.withSessionWriteTx(context.Background(), func(conn *sql.Conn, header sessionHeaderRow) (time.Time, error) {
		ctx := context.Background()
		if event.CreatedAt.IsZero() {
			event.CreatedAt = time.Now().UTC()
		}
		event.Ask = cloneAskInteraction(event.Ask)
		if err := insertDisplayEntryTx(ctx, conn, s.ID, event); err != nil {
			return time.Time{}, err
		}
		if event.Role == "token_usage" {
			if err := trimTokenUsageEntriesTx(ctx, conn, s.ID, event.AgentKind); err != nil {
				return time.Time{}, err
			}
		}
		now := clampUpdatedAt(event.CreatedAt, header.UpdatedAt)
		_, err := conn.ExecContext(ctx, `UPDATE sessions SET updated_at = ? WHERE id = ?`, now.UnixNano(), s.ID)
		return now, err
	})
}

func displaySearchText(event DisplayEvent) string {
	if event.SubAgent || event.Status == "discarded" || (event.Role != "user" && event.Role != "assistant") || event.Content == "" {
		return ""
	}
	return strings.Join(strings.Fields(event.Content), " ")
}

func insertDisplayEntryTx(ctx context.Context, exec sqlExecer, sessionID string, event DisplayEvent) error {
	raw, err := json.Marshal(event)
	if err != nil {
		return err
	}
	entryID := strings.TrimSpace(event.ID)
	if entryID == "" {
		entryID = newDisplayRecordID()
	}
	_, err = insertSessionEntry(ctx, exec, entryInsert{
		SessionID: sessionID, EntryID: entryID, Kind: entryKindDisplay, Role: event.Role,
		RunID: event.RunID, Cycle: event.AgentCycle, BatchSeq: -1, IsVisible: true,
		SearchText: displaySearchText(event), PayloadJSON: string(raw), CreatedAt: event.CreatedAt,
	})
	return err
}

func trimTokenUsageEntriesTx(ctx context.Context, exec sqlExecer, sessionID, agentKind string) error {
	targetKey, seen := strings.TrimSpace(agentKind), 0
	var toDelete []int64
	if err := eachRow(ctx, exec, `
		SELECT seq, payload_json FROM session_entries WHERE session_id = ? AND kind = 'display' AND role = 'token_usage' ORDER BY seq DESC
	`, []any{sessionID}, func(rows *sql.Rows) error {
		var seq int64
		var payload string
		if err := rows.Scan(&seq, &payload); err != nil {
			return err
		}
		var ev struct {
			AgentKind string `json:"agent_kind"`
		}
		if json.Unmarshal([]byte(payload), &ev) == nil && strings.TrimSpace(ev.AgentKind) == targetKey {
			seen++
			if seen > maxTokenUsageDisplayEvents {
				toDelete = append(toDelete, seq)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, seq := range toDelete {
		if _, err := exec.ExecContext(ctx, `DELETE FROM session_entries WHERE seq = ?`, seq); err != nil {
			return err
		}
	}
	return nil
}

// RecordDisplayAsk inserts or atomically updates one Ask display card in place.
func (s *Session) RecordDisplayAsk(event DisplayEvent) error {
	if event.Ask == nil {
		return fmt.Errorf("display Ask interaction is required")
	}
	interactionID := strings.TrimSpace(event.Ask.ID)
	if interactionID == "" {
		return fmt.Errorf("display Ask interaction ID is required")
	}
	status := strings.TrimSpace(event.Ask.Status)
	if status != AskPending && status != AskAnswered && status != AskCancelled {
		return fmt.Errorf("invalid display Ask status: %s", status)
	}
	return s.withSessionWriteTx(context.Background(), func(conn *sql.Conn, header sessionHeaderRow) (time.Time, error) {
		ctx, now, interaction := context.Background(), time.Now().UTC(), cloneAskInteraction(event.Ask)
		var existingSeq int64
		var existingJSON string
		err := conn.QueryRowContext(ctx, `
			SELECT seq, payload_json FROM session_entries
			WHERE session_id = ? AND kind = 'display' AND role = 'ask' AND entry_id = ? ORDER BY seq DESC LIMIT 1
		`, s.ID, interactionID).Scan(&existingSeq, &existingJSON)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, err
		}
		if status != AskPending && interaction.ResolvedAt == nil {
			resolvedAt := now
			interaction.ResolvedAt = &resolvedAt
		}
		if err == nil {
			var existing DisplayEvent
			if err := json.Unmarshal([]byte(existingJSON), &existing); err != nil {
				return time.Time{}, err
			}
			interaction.CreatedAt = nonZeroTime(interaction.CreatedAt, nonZeroTime(existing.CreatedAt, now))
			existing.Status, existing.Ask = status, interaction
			raw, err := json.Marshal(existing)
			if err != nil {
				return time.Time{}, err
			}
			if _, err := conn.ExecContext(ctx, `UPDATE session_entries SET payload_json = ? WHERE seq = ?`, string(raw), existingSeq); err != nil {
				return time.Time{}, err
			}
		} else {
			interaction.CreatedAt = nonZeroTime(interaction.CreatedAt, now)
			event.ID, event.Role, event.Status, event.Ask = interactionID, "ask", status, interaction
			event.CreatedAt = nonZeroTime(event.CreatedAt, interaction.CreatedAt)
			if err := insertDisplayEntryTx(ctx, conn, s.ID, event); err != nil {
				return time.Time{}, err
			}
		}
		now = clampUpdatedAt(now, header.UpdatedAt)
		_, err = conn.ExecContext(ctx, `UPDATE sessions SET updated_at = ? WHERE id = ?`, now.UnixNano(), s.ID)
		return now, err
	})
}

// CanonicalHistoryHead identifies the append-only canonical lane for this session.
func (s *Session) CanonicalHistoryHead(ctx context.Context) (agentcanonical.CanonicalHistoryHead, error) {
	_, header, err := s.withReadHeader(ctx)
	if err != nil {
		return agentcanonical.CanonicalHistoryHead{}, err
	}
	return agentcanonical.CanonicalHistoryHead{
		Identity: fmt.Sprintf("%s/%s/%d", header.ID, header.Incarnation, header.ClearAfterSeq),
		Revision: strconv.FormatUint(header.ContextRevision, 10),
	}, nil
}

// ReadCanonicalMessages returns all model-visible messages after any clear boundary.
func (s *Session) ReadCanonicalMessages(ctx context.Context) ([]*agentschema.Message, error) {
	messages := make([]*agentschema.Message, 0)
	return messages, s.VisitCanonicalMessages(ctx, func(m *agentschema.Message) error {
		messages = append(messages, m)
		return nil
	})
}

// VisitCanonicalMessages streams model-visible messages after any clear boundary.
func (s *Session) VisitCanonicalMessages(ctx context.Context, visit func(*agentschema.Message) error) error {
	db, header, err := s.withReadHeader(ctx)
	if err != nil {
		return err
	}
	return visitCanonicalMessagesQuery(defaultContext(ctx), db.reader, s.ID, header.ClearAfterSeq, 0, visit)
}

func visitCanonicalMessagesQuery(ctx context.Context, q sqlQuerier, sessionID string, afterSeq, throughSeq int64, visit func(*agentschema.Message) error) error {
	query, args := `SELECT kind, payload_json FROM session_entries WHERE session_id = ? AND seq > ? AND (is_canonical = 1 OR kind = 'external')`, []any{sessionID, afterSeq}
	if throughSeq > 0 {
		query += ` AND seq <= ?`
		args = append(args, throughSeq)
	}
	starts := make(map[string]externaljournal.StartedTool)
	return eachRow(ctx, q, query+` ORDER BY seq ASC`, args, func(rows *sql.Rows) error {
		var kind, payload string
		if err := rows.Scan(&kind, &payload); err != nil {
			return err
		}
		switch kind {
		case entryKindMessage, entryKindContextMessage:
			var rec messageEntryPayload
			if err := json.Unmarshal([]byte(payload), &rec); err != nil {
				return fmt.Errorf("decode canonical message: %w", err)
			}
			msg := rec.Message
			return visit(&msg)
		case entryKindContextBatch:
			var batch contextBatchPayload
			if err := json.Unmarshal([]byte(payload), &batch); err != nil {
				return fmt.Errorf("decode canonical context batch: %w", err)
			}
			for i := range batch.Messages {
				msg := batch.Messages[i]
				if err := visit(&msg); err != nil {
					return err
				}
			}
		case entryKindExternal:
			var ext externaljournal.Record
			if err := json.Unmarshal([]byte(payload), &ext); err != nil {
				return err
			}
			switch ext.Kind {
			case externaljournal.ToolStarted:
				var started externaljournal.StartedTool
				if err := json.Unmarshal(ext.Data, &started); err != nil {
					return err
				}
				starts[ext.OperationID+"\x00"+started.ExecutionID] = started
			case externaljournal.ToolFinished:
				var finished externaljournal.FinishedTool
				if err := json.Unmarshal(ext.Data, &finished); err != nil {
					return err
				}
				key := ext.OperationID + "\x00" + finished.ExecutionID
				started, ok := starts[key]
				if !ok {
					return fmt.Errorf("external tool start is missing")
				}
				delete(starts, key)
				id := fmt.Sprintf("external-%x", sha256.Sum256([]byte(finished.ExecutionID)))[:41]
				call := agentschema.AssistantMessage("", []agentschema.ToolCall{{
					ID: id, Type: "function", Function: agentschema.FunctionCall{Name: started.Tool, Arguments: string(started.Arguments)},
				}})
				res := agentschema.TextToolResult(finished.Result)
				if !finished.Success {
					res = agenttool.ToolErrorResult(finished.Result, finished.Result)
				}
				if finished.Receipt != nil {
					res.Attachments, res.Artifacts = finished.Receipt.Attachments, finished.Receipt.Artifacts
				}
				if err := visit(call); err != nil {
					return err
				}
				return visit(agentschema.ToolMessage(res, id, agentschema.WithToolName(started.Tool)))
			}
		}
		return nil
	})
}

// ReadCanonicalWindow returns selected spans from the canonical transcript in CanonicalContextStateOrder.
func (s *Session) ReadCanonicalWindow(ctx context.Context, count int, archive *agenthistory.HistoryArchive) ([]*agentschema.Message, error) {
	all, err := s.ReadCanonicalMessages(ctx)
	if err != nil {
		return nil, err
	}
	ordered := agentcanonical.CanonicalContextStateOrder(all)
	if len(ordered) != count {
		return nil, fmt.Errorf("%w: canonical window count changed (%d != %d)", agentcanonical.ErrInvalidCanonicalMessages, len(ordered), count)
	}
	if archive == nil {
		if count == 0 {
			return []*agentschema.Message{}, nil
		}
		return ordered, nil
	}
	selected, err := archive.SelectMessages(ordered)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", agentcanonical.ErrInvalidCanonicalMessages, err)
	}
	if err := archive.Validate(selected); err != nil {
		return nil, fmt.Errorf("%w: %v", agentcanonical.ErrInvalidCanonicalMessages, err)
	}
	return selected, nil
}

func sanitizeMessageMetadata(m MessageMetadata) MessageMetadata {
	for _, p := range []*string{
		&m.RunID, &m.MessageID, &m.AgentCommandID, &m.AgentOperationID, &m.ResolveInterruptionID,
		&m.AgentKind, &m.AgentName, &m.RootAgentName, &m.SubAgentSessionID, &m.SubAgentType, &m.DisplayPhase,
	} {
		*p = strings.TrimSpace(*p)
	}
	m.DisplayContent = truncateUTF8ByBytes(strings.TrimSpace(m.DisplayContent), maxDisplayContentBytes)
	if len(m.RunPath) > 0 {
		out := make([]string, 0, len(m.RunPath))
		for _, step := range m.RunPath {
			if step = strings.TrimSpace(step); step != "" {
				out = append(out, step)
			}
		}
		m.RunPath = out
	}
	m.UserReferences = sanitizeUserMessageReferences(m.UserReferences)
	return m
}

func truncateUTF8ByBytes(value string, maxBytes int) string {
	if maxBytes <= 0 || value == "" {
		return ""
	}
	if len(value) <= maxBytes {
		return value
	}
	lastBoundary := 0
	for index := range value {
		if index > maxBytes {
			break
		}
		lastBoundary = index
	}
	return value[:lastBoundary]
}

func sanitizeUserMessageReferences(values []agentcontext.UserReference) []agentcontext.UserReference {
	result, totalBytes := make([]agentcontext.UserReference, 0, min(len(values), maxUserMessageReferences)), 0
	for _, v := range values {
		if len(result) >= maxUserMessageReferences {
			break
		}
		v.Kind = strings.TrimSpace(v.Kind)
		v.ID = truncateUTF8ByBytes(strings.TrimSpace(v.ID), maxUserReferenceLabelBytes)
		v.Label = truncateUTF8ByBytes(strings.TrimSpace(v.Label), maxUserReferenceLabelBytes)
		v.Detail = truncateUTF8ByBytes(strings.TrimSpace(v.Detail), maxUserReferenceDetailBytes)
		if v.Kind == "" || v.Label == "" {
			continue
		}
		v.StartLine = max(0, v.StartLine)
		v.EndLine = max(v.StartLine, v.EndLine)
		size := len(v.Kind) + len(v.ID) + len(v.Label) + len(v.Detail) + 32
		if totalBytes+size > maxUserReferenceMetadataBytes {
			break
		}
		totalBytes += size
		result = append(result, v)
	}
	return result
}

func clonePtrVal[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneAskInteraction(in *AskInteraction) *AskInteraction {
	if in == nil {
		return nil
	}
	out := *in
	out.Questions = append([]AskQuestion(nil), in.Questions...)
	for i := range out.Questions {
		out.Questions[i].Options = append([]AskOption(nil), in.Questions[i].Options...)
	}
	out.Approval = clonePtrVal(in.Approval)
	out.Answers = append([]AskAnswerResult(nil), in.Answers...)
	for i := range out.Answers {
		out.Answers[i].SelectedOptions = append([]AskSelectedOption(nil), in.Answers[i].SelectedOptions...)
	}
	out.ResolvedAt = clonePtrVal(in.ResolvedAt)
	return &out
}

func cloneTokenUsageCalls(calls []TokenUsageCall) []TokenUsageCall {
	if len(calls) == 0 {
		return nil
	}
	out := append([]TokenUsageCall(nil), calls...)
	for i := range out {
		out[i].RequestedTools = append([]string(nil), out[i].RequestedTools...)
		out[i].AfterTools = append([]string(nil), out[i].AfterTools...)
	}
	return out
}

func normalizeCompletedToolDisplayEntries(entries []HistoryEntry) []HistoryEntry {
	pendingByRun := make(map[string][]int)
	for i, e := range entries {
		if strings.TrimSpace(e.RunID) == "" {
			continue
		}
		if e.Role == "tool_call" && e.Status == "running" {
			pendingByRun[e.RunID] = append(pendingByRun[e.RunID], i)
		} else if e.Role == "token_usage" {
			for _, idx := range pendingByRun[e.RunID] {
				if entries[idx].Status == "running" {
					entries[idx].Status = "success"
				}
			}
			delete(pendingByRun, e.RunID)
		}
	}
	return entries
}

func deriveTitle(content string) string {
	title := strings.TrimSpace(content)
	if runes := []rune(title); len(runes) > 60 {
		title = string(runes[:60]) + "..."
	}
	if title == "" {
		return defaultSessionTitle
	}
	return title
}
