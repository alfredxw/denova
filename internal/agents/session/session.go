package session

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
func (s *Session) withSessionWriteTx(ctx context.Context, fn func(conn *sql.Conn, header *sessionHeaderRow) (bool, error)) error {
	db, err := s.getDB()
	if err != nil {
		return err
	}
	var updatedAt time.Time
	err = db.withWriteTx(ctx, func(conn *sql.Conn) error {
		header, err := requireSessionHeader(cmp.Or(ctx, context.Background()), conn, s.ID)
		if err != nil {
			return err
		}
		floor := header.UpdatedAt
		save, err := fn(conn, &header)
		if err != nil || !save {
			return err
		}
		if header.UpdatedAt = nonZeroTime(header.UpdatedAt, time.Now().UTC()); header.UpdatedAt.Before(floor) {
			header.UpdatedAt = floor
		}
		updatedAt = header.UpdatedAt
		return upsertSessionHeaderTx(cmp.Or(ctx, context.Background()), conn, header)
	})
	if err == nil && !updatedAt.IsZero() {
		s.syncTimestamps(time.Time{}, updatedAt)
	}
	return err
}
func (s *Session) withReadHeader(ctx context.Context) (*sessionDB, sessionHeaderRow, error) {
	db, err := s.getDB()
	if err == nil {
		ctx, err = db.prepareCtx(ctx)
	}
	if err != nil {
		return nil, sessionHeaderRow{}, err
	}
	header, err := requireSessionHeader(ctx, db.reader, s.ID)
	return db, header, err
}
func (s *Session) withReadTx(ctx context.Context, fn func(db *sessionDB, tx *sql.Tx, header sessionHeaderRow) error) error {
	db, err := s.getDB()
	if err != nil {
		return err
	}
	return db.withReadTx(ctx, func(tx *sql.Tx) error {
		header, err := requireSessionHeader(cmp.Or(ctx, context.Background()), tx, s.ID)
		if err != nil {
			return err
		}
		return fn(db, tx, header)
	})
}
func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	owned := s.ownedDB
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed, s.ownedDB = true, nil
	s.mu.Unlock()
	return owned.release()
}
func (s *Session) RefreshCanonical(ctx context.Context) error {
	_, row, err := s.withReadHeader(ctx)
	if err == nil {
		s.syncTimestamps(row.CreatedAt, row.UpdatedAt)
	}
	return err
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
func (s *Session) Append(msg *agentschema.Message) error {
	return s.AppendWithMetadata(msg, MessageMetadata{})
}
func (s *Session) AppendWithMetadata(msg *agentschema.Message, metadata MessageMetadata) error {
	return s.appendMessages(context.Background(), []*agentschema.Message{msg}, []MessageMetadata{metadata}, entryKindMessage, nil)
}
func (s *Session) AppendContextMessage(msg *agentschema.Message) error {
	if validateRawMessage(0, msg) != nil {
		return nil
	}
	return s.AppendContextMessages(msg)
}
func (s *Session) AppendContextMessages(messages ...*agentschema.Message) error {
	if len(messages) == 0 {
		return nil
	}
	return s.appendMessages(context.Background(), messages, make([]MessageMetadata, len(messages)), entryKindContextMessage, nil)
}
func (s *Session) appendMessages(ctx context.Context, messages []*agentschema.Message, metadata []MessageMetadata, kind string, expectedRev *uint64) error {
	if len(messages) == 0 || len(messages) != len(metadata) {
		return fmt.Errorf("invalid session message batch")
	}
	return s.withSessionWriteTx(ctx, func(conn *sql.Conn, h *sessionHeaderRow) (bool, error) {
		if expectedRev != nil && h.ContextRevision != *expectedRev {
			return false, revisionConflictErr(*expectedRev, h.ContextRevision)
		}
		now := time.Now().UTC()
		for i, msg := range messages {
			if err := validateRawMessage(i, msg); err != nil {
				return false, err
			}
			if err := h.appendMessageTx(ctx, conn, kind, msg, metadata[i], "", now, expectedRev == nil); err != nil {
				return false, err
			}
		}
		h.UpdatedAt = now
		return true, nil
	})
}
func (s *Session) GetMessages() []*agentschema.Message          { return s.readMessages(false) }
func (s *Session) GetEffectiveMessages() []*agentschema.Message { return s.readMessages(true) }
func (s *Session) readMessages(afterClear bool) []*agentschema.Message {
	db, h, err := s.withReadHeader(context.Background())
	if err == nil {
		afterSeq := int64(0)
		if afterClear {
			afterSeq = h.ClearAfterSeq
		}
		var msgs []*agentschema.Message
		if msgs, err = readSessionMessages(context.Background(), db.reader, s.ID, afterSeq, false); err == nil {
			return msgs
		}
	}
	slog.Error("[agents/session] read messages failed", "session_id", s.ID, "effective", afterClear, "error", err)
	return nil
}
func readSessionMessages(ctx context.Context, q sqlQuerier, sessionID string, afterSeq int64, includeExternal bool) ([]*agentschema.Message, error) {
	result := make([]*agentschema.Message, 0)
	return result, visitSessionMessages(ctx, q, sessionID, afterSeq, includeExternal, func(m *agentschema.Message) error {
		result = append(result, m)
		return nil
	})
}
func countRawMessagesRange(ctx context.Context, q sqlQuerier, sessionID string, afterSeq, throughSeq int64, inclusive bool) (int, error) {
	query, args := `SELECT COALESCE(SUM(CASE WHEN kind = 'context_batch' THEN COALESCE(json_array_length(payload_json, '$.messages'), 0) ELSE 1 END), 0) FROM session_entries WHERE session_id = ? AND seq > ? AND kind IN ('message', 'context_message', 'context_batch')`, []any{sessionID, afterSeq}
	if throughSeq > 0 {
		op := `<`
		if inclusive {
			op = `<=`
		}
		query, args = query+` AND seq `+op+` ?`, append(args, throughSeq)
	}
	count, _, err := queryScalar[int](ctx, q, query, args...)
	return count, err
}
func (s *Session) MessageCountTotal() int {
	if db, err := s.getDB(); err == nil {
		count, _ := countRawMessagesRange(context.Background(), db.reader, s.ID, 0, 0, false)
		return count
	}
	return 0
}
func (s *Session) MessageCount() int {
	if db, err := s.getDB(); err == nil {
		count, _, _ := queryScalar[int](context.Background(), db.reader, `SELECT COUNT(*) FROM session_entries WHERE session_id = ? AND kind = 'message'`, s.ID)
		return count
	}
	return 0
}
func (s *Session) History() []HistoryEntry {
	page, err := s.ReadHistoryPage(context.Background(), -1, 500)
	if err != nil {
		slog.Error("[agents/session] read session history failed", "session_id", s.ID, "error", err)
		return nil
	}
	return page.Entries
}
func (s *Session) Rename(title string) error {
	if title = strings.TrimSpace(title); title == "" {
		return fmt.Errorf("session title is required")
	}
	return s.withSessionWriteTx(context.Background(), func(_ *sql.Conn, h *sessionHeaderRow) (bool, error) {
		h.Title, h.UpdatedAt = title, time.Now().UTC()
		return true, nil
	})
}
func (s *Session) Title() string {
	if db, err := s.getDB(); err == nil {
		if title, ok, err := queryScalar[string](context.Background(), db.reader, `SELECT title FROM sessions WHERE id = ?`, s.ID); err == nil && ok {
			return firstNonEmpty(title, defaultSessionTitle)
		}
	}
	return defaultSessionTitle
}
func (s *Session) MarkInterrupted(userMessage, assistantContent, reason string) error {
	return s.withSessionWriteTx(context.Background(), func(_ *sql.Conn, h *sessionHeaderRow) (bool, error) {
		now := time.Now().UTC()
		h.PendingInterrupt, h.UpdatedAt = &Interruption{ID: newID(""), Status: InterruptionPending, UserMessage: strings.TrimSpace(userMessage), AssistantContent: assistantContent, Reason: strings.TrimSpace(reason), CreatedAt: now}, now
		return true, nil
	})
}
func (s *Session) PendingInterruption() *Interruption {
	if _, h, err := s.withReadHeader(context.Background()); err == nil && h.PendingInterrupt != nil && h.PendingInterrupt.Status == InterruptionPending {
		cp := *h.PendingInterrupt
		return &cp
	}
	return nil
}
func (s *Session) ResolveInterruption(id string) error {
	return s.withSessionWriteTx(context.Background(), func(_ *sql.Conn, h *sessionHeaderRow) (bool, error) {
		if h.PendingInterrupt == nil || h.PendingInterrupt.ID != id {
			return false, fmt.Errorf("interruption record not found: %s", id)
		}
		h.PendingInterrupt, h.UpdatedAt = nil, time.Now().UTC()
		return true, nil
	})
}
func (s *Session) PlatformRecord(ctx context.Context, key string) (json.RawMessage, uint64, error) {
	db, err := s.getDB()
	if err != nil {
		return nil, 0, err
	}
	var rev int64
	var val string
	if err := db.reader.QueryRowContext(cmp.Or(ctx, context.Background()), `SELECT revision, value_json FROM session_kv_records WHERE session_id = ? AND key = ?`, s.ID, key).Scan(&rev, &val); errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	} else if err != nil {
		return nil, 0, err
	}
	return json.RawMessage(val), uint64(rev), nil
}
func (s *Session) SetPlatformRecord(ctx context.Context, key string, expected uint64, value json.RawMessage) (uint64, error) {
	ctx = cmp.Or(ctx, context.Background())
	if (key != "configuration" && !strings.HasPrefix(key, "request/")) || len(key) > 256 || len(value) > 1<<20 || !json.Valid(value) {
		return 0, fmt.Errorf("invalid platform Session record")
	}
	var nextRev uint64
	return nextRev, s.withSessionWriteTx(ctx, func(conn *sql.Conn, _ *sessionHeaderRow) (bool, error) {
		currentRev, _, err := queryScalar[int64](ctx, conn, `SELECT revision FROM session_kv_records WHERE session_id = ? AND key = ?`, s.ID, key)
		if err != nil {
			return false, err
		}
		if uint64(currentRev) != expected {
			return false, fmt.Errorf("%w: platform Session record changed", conversationjournal.ErrConflict)
		}
		nextRev = uint64(currentRev) + 1
		_, err = conn.ExecContext(ctx, `INSERT INTO session_kv_records (session_id, key, revision, value_json, updated_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(session_id, key) DO UPDATE SET revision = excluded.revision, value_json = excluded.value_json, updated_at = excluded.updated_at`,
			s.ID, key, int64(nextRev), string(value), time.Now().UTC().UnixNano())
		return false, err
	})
}
func (s *Session) RuntimeConfig() (conversationconfig.Snapshot, bool) {
	if _, h, err := s.withReadHeader(context.Background()); err == nil {
		return h.runtimeConfigSnapshot()
	}
	return conversationconfig.Snapshot{}, false
}
func (s *Session) EnsureRuntimeConfig(seed conversationconfig.Config) (conversationconfig.Snapshot, error) {
	return s.updateRuntimeConfig(seed, 0, false)
}
func (s *Session) SetRuntimeConfig(next conversationconfig.Config, expectedRevision uint64) (conversationconfig.Snapshot, error) {
	return s.updateRuntimeConfig(next, expectedRevision, true)
}
func (s *Session) updateRuntimeConfig(cfg conversationconfig.Config, expectedRevision uint64, mustExist bool) (conversationconfig.Snapshot, error) {
	if err := conversationconfig.ValidateShape(cfg, cfg.AgentKind); err != nil {
		return conversationconfig.Snapshot{}, err
	}
	var snap conversationconfig.Snapshot
	return snap, s.withSessionWriteTx(context.Background(), func(conn *sql.Conn, h *sessionHeaderRow) (bool, error) {
		if h.RuntimeConfig != nil && h.RuntimeConfig.AgentKind != cfg.AgentKind {
			return false, fmt.Errorf("conversation Agent kind is immutable: have=%q want=%q", h.RuntimeConfig.AgentKind, cfg.AgentKind)
		}
		if existing, ok := h.runtimeConfigSnapshot(); !mustExist && ok {
			snap = existing
			return false, nil
		}
		if mustExist {
			switch {
			case h.RuntimeConfig == nil:
				return false, conversationconfig.ErrNotInitialized
			case cfg.CustomAgentID != h.RuntimeConfig.CustomAgentID:
				return false, fmt.Errorf("conversation custom Agent is immutable; create a new conversation to switch Agents")
			case expectedRevision == 0 || h.RuntimeConfigRevision != expectedRevision:
				return false, fmt.Errorf("%w: have=%d want=%d", conversationconfig.ErrRevisionConflict, h.RuntimeConfigRevision, expectedRevision)
			}
			if extProj, err := loadExternalProjection(context.Background(), conn, s.ID, h.ClearAfterSeq); err != nil {
				return false, err
			} else if err := extProj.RequireIdle(); err != nil {
				return false, err
			}
		}
		cloned := cfg.Clone()
		h.RuntimeConfig, h.RuntimeConfigRevision, h.UpdatedAt = &cloned, h.RuntimeConfigRevision+1, time.Now().UTC()
		snap = conversationconfig.Snapshot{Config: cloned, Revision: h.RuntimeConfigRevision}
		return true, nil
	})
}
func (s *Session) AppendDisplayEvent(event DisplayEvent) error {
	if strings.TrimSpace(event.Role) == "" {
		return fmt.Errorf("display event role is required")
	}
	return s.withSessionWriteTx(context.Background(), func(conn *sql.Conn, h *sessionHeaderRow) (bool, error) {
		ctx := context.Background()
		event.CreatedAt = nonZeroTime(event.CreatedAt, time.Now().UTC())
		if _, err := insertDisplayEntryTx(ctx, conn, s.ID, event, ""); err != nil {
			return false, err
		}
		if event.Role == "token_usage" {
			if _, err := conn.ExecContext(ctx, `DELETE FROM session_entries WHERE seq IN (SELECT seq FROM session_entries WHERE session_id = ? AND kind = 'display' AND role = 'token_usage' AND trim(COALESCE(json_extract(payload_json, '$.agent_kind'), ''), char(9,10,13,32)) = ? ORDER BY seq DESC LIMIT -1 OFFSET ?)`,
				s.ID, strings.TrimSpace(event.AgentKind), maxTokenUsageDisplayEvents); err != nil {
				return false, err
			}
		}
		h.UpdatedAt = event.CreatedAt
		return true, nil
	})
}
func displaySearchText(event DisplayEvent) string {
	if event.SubAgent || event.Status == "discarded" || (event.Role != "user" && event.Role != "assistant") || event.Content == "" {
		return ""
	}
	return strings.Join(strings.Fields(event.Content), " ")
}
func insertMessageEntry(ctx context.Context, exec sqlExecer, sessionID, kind string, msg *agentschema.Message, meta MessageMetadata, commitHash string, createdAt time.Time) error {
	visible, searchText := kind == entryKindMessage, ""
	if visible && !meta.SubAgent && (msg.Role == agentschema.User || msg.Role == agentschema.Assistant) {
		searchText = strings.Join(strings.Fields(firstNonEmpty(meta.DisplayContent, msg.Content)), " ")
	}
	_, err := insertJSONEntry(ctx, exec, entryInsert{
		SessionID: sessionID, EntryID: meta.MessageID, Kind: kind, Role: string(msg.Role), RunID: meta.RunID,
		CommandID: meta.AgentCommandID, OperationID: meta.AgentOperationID, Cycle: meta.AgentCycle,
		CommitHash: commitHash, ContextRevision: meta.ContextRevision,
		IsVisible: visible, IsCanonical: true, SearchText: searchText, CreatedAt: createdAt,
	}, messageEntryPayload{Type: kind, CreatedAt: createdAt, Message: *msg, MessageMetadata: meta})
	return err
}
func insertContextBatchEntryTx(ctx context.Context, exec sqlExecer, sessionID string, batch contextBatchPayload, createdAt time.Time) error {
	batch.Type = entryKindContextBatch
	_, err := insertJSONEntry(ctx, exec, entryInsert{
		SessionID: sessionID, Kind: entryKindContextBatch, CommandID: batch.Identity.CommandID,
		OperationID: batch.Identity.OperationID, Cycle: batch.Identity.Cycle, BatchSeq: batch.Sequence,
		ContextRevision: batch.ContextRevision, IsCanonical: true, CreatedAt: createdAt,
	}, batch)
	return err
}
func insertClearEntryTx(ctx context.Context, exec sqlExecer, sessionID string, marker clearEntryPayload, createdAt time.Time) (int64, error) {
	marker.Type = entryKindClear
	return insertJSONEntry(ctx, exec, entryInsert{
		SessionID: sessionID, Kind: entryKindClear, ContextRevision: marker.ContextRevision, IsVisible: true, CreatedAt: createdAt,
	}, marker)
}
func maybeDeriveTitle(currentTitle string, msg *agentschema.Message, displayContent string) string {
	if (currentTitle == "" || currentTitle == defaultSessionTitle) && msg != nil && msg.Role == agentschema.User && strings.TrimSpace(msg.Content) != "" {
		title := firstNonEmpty(displayContent, msg.Content)
		if runes := []rune(title); len(runes) > 60 {
			return string(runes[:60]) + "..."
		}
		return firstNonEmpty(title, defaultSessionTitle)
	}
	return currentTitle
}
func validateRawMessage(index int, msg *agentschema.Message) error {
	if msg == nil {
		return fmt.Errorf("session message %d is nil", index)
	}
	if msg.Role == "" && strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0 {
		return fmt.Errorf("session message %d requires role, content, or tool_calls", index)
	}
	return nil
}
func insertDisplayEntryTx(ctx context.Context, exec sqlExecer, sessionID string, event DisplayEvent, fallbackID string) (int64, error) {
	entryID := firstNonEmpty(event.ID, fallbackID)
	if entryID == "" {
		entryID = newID("display-")
	}
	return insertJSONEntry(ctx, exec, entryInsert{
		SessionID: sessionID, EntryID: entryID, Kind: entryKindDisplay, Role: event.Role,
		RunID: event.RunID, Cycle: event.AgentCycle, IsVisible: true, SearchText: displaySearchText(event), CreatedAt: event.CreatedAt,
	}, event)
}
func (s *Session) RecordDisplayAsk(event DisplayEvent) error {
	if event.Ask == nil || strings.TrimSpace(event.Ask.ID) == "" {
		return fmt.Errorf("display Ask interaction ID is required")
	}
	interactionID, status := strings.TrimSpace(event.Ask.ID), strings.TrimSpace(event.Ask.Status)
	if status != AskPending && status != AskAnswered && status != AskCancelled {
		return fmt.Errorf("invalid display Ask status: %s", status)
	}
	return s.withSessionWriteTx(context.Background(), func(conn *sql.Conn, h *sessionHeaderRow) (bool, error) {
		ctx, now, cp := context.Background(), time.Now().UTC(), *event.Ask
		if status != AskPending && cp.ResolvedAt == nil {
			cp.ResolvedAt = &now
		}
		var existingSeq int64
		var existingJSON string
		err := conn.QueryRowContext(ctx, `SELECT seq, payload_json FROM session_entries WHERE session_id = ? AND kind = 'display' AND role = 'ask' AND entry_id = ? ORDER BY seq DESC LIMIT 1`, s.ID, interactionID).Scan(&existingSeq, &existingJSON)
		if err == nil {
			if event, err = decodeJSONString[DisplayEvent](existingJSON); err == nil {
				cp.CreatedAt, event.Status, event.Ask = nonZeroTime(cp.CreatedAt, nonZeroTime(event.CreatedAt, now)), status, &cp
				if raw, encErr := encodeJSONString(event); encErr != nil {
					err = encErr
				} else {
					_, err = conn.ExecContext(ctx, `UPDATE session_entries SET payload_json = ? WHERE seq = ?`, raw, existingSeq)
				}
			}
		} else if errors.Is(err, sql.ErrNoRows) {
			cp.CreatedAt = nonZeroTime(cp.CreatedAt, now)
			event.ID, event.Role, event.Status, event.Ask, event.CreatedAt = interactionID, "ask", status, &cp, nonZeroTime(event.CreatedAt, cp.CreatedAt)
			_, err = insertDisplayEntryTx(ctx, conn, s.ID, event, "")
		}
		h.UpdatedAt = now
		return err == nil, err
	})
}
func (s *Session) CanonicalHistoryHead(ctx context.Context) (agentcanonical.CanonicalHistoryHead, error) {
	_, h, err := s.withReadHeader(ctx)
	if err != nil {
		return agentcanonical.CanonicalHistoryHead{}, err
	}
	return agentcanonical.CanonicalHistoryHead{Identity: fmt.Sprintf("%s/%s/%d", h.ID, h.Incarnation, h.ClearAfterSeq), Revision: strconv.FormatUint(h.ContextRevision, 10)}, nil
}
func (s *Session) ReadCanonicalMessages(ctx context.Context) ([]*agentschema.Message, error) {
	result := make([]*agentschema.Message, 0)
	return result, s.VisitCanonicalMessages(ctx, func(m *agentschema.Message) error {
		result = append(result, m)
		return nil
	})
}
func (s *Session) VisitCanonicalMessages(ctx context.Context, visit func(*agentschema.Message) error) error {
	db, h, err := s.withReadHeader(ctx)
	if err != nil {
		return err
	}
	return visitSessionMessages(cmp.Or(ctx, context.Background()), db.reader, s.ID, h.ClearAfterSeq, true, visit)
}
func visitSessionMessages(ctx context.Context, q sqlQuerier, sessionID string, afterSeq int64, includeExternal bool, visit func(*agentschema.Message) error) error {
	filter := `kind IN ('message', 'context_message', 'context_batch')`
	if includeExternal {
		filter = `(is_canonical = 1 OR kind = 'external')`
	}
	starts := map[string]externaljournal.StartedTool{}
	return eachRow(ctx, q, `SELECT kind, payload_json FROM session_entries WHERE session_id = ? AND seq > ? AND `+filter+` ORDER BY seq ASC`, []any{sessionID, afterSeq}, func(rows *sql.Rows) error {
		var kind, payload string
		if err := rows.Scan(&kind, &payload); err != nil {
			return err
		}
		switch kind {
		case entryKindMessage, entryKindContextMessage:
			rec, err := decodeJSONString[messageEntryPayload](payload)
			if err != nil {
				return fmt.Errorf("decode canonical %s: %w", kind, err)
			}
			return visit(&rec.Message)
		case entryKindContextBatch:
			batch, err := decodeJSONString[contextBatchPayload](payload)
			if err != nil {
				return fmt.Errorf("decode canonical %s: %w", kind, err)
			}
			for i := range batch.Messages {
				if err := visit(&batch.Messages[i]); err != nil {
					return err
				}
			}
		case entryKindExternal:
			ext, err := decodeJSONString[externaljournal.Record](payload)
			if err != nil {
				return err
			}
			switch ext.Kind {
			case externaljournal.ToolStarted:
				started, err := decodeJSON[externaljournal.StartedTool](ext.Data)
				if err == nil {
					starts[ext.OperationID+"\x00"+started.ExecutionID] = started
				}
				return err
			case externaljournal.ToolFinished:
				finished, err := decodeJSON[externaljournal.FinishedTool](ext.Data)
				if err != nil {
					return err
				}
				key := ext.OperationID + "\x00" + finished.ExecutionID
				started, ok := starts[key]
				if !ok {
					return fmt.Errorf("external tool start is missing")
				}
				delete(starts, key)
				id, res := fmt.Sprintf("external-%x", sha256.Sum256([]byte(finished.ExecutionID)))[:41], agentschema.TextToolResult(finished.Result)
				if !finished.Success {
					res = agenttool.ToolErrorResult(finished.Result, finished.Result)
				}
				if finished.Receipt != nil {
					res.Attachments, res.Artifacts = finished.Receipt.Attachments, finished.Receipt.Artifacts
				}
				if err := visit(agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: id, Type: "function", Function: agentschema.FunctionCall{Name: started.Tool, Arguments: string(started.Arguments)}}})); err != nil {
					return err
				}
				return visit(agentschema.ToolMessage(res, id, agentschema.WithToolName(started.Tool)))
			}
		}
		return nil
	})
}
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
		return ordered, nil
	}
	selected, err := archive.SelectMessages(ordered)
	if err == nil {
		err = archive.Validate(selected)
	}
	if err != nil {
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
	m.DisplayContent, _ = agentcontext.TrimUTF8Bytes(m.DisplayContent, maxDisplayContentBytes)
	var path []string
	for _, step := range m.RunPath {
		if step = strings.TrimSpace(step); step != "" {
			path = append(path, step)
		}
	}
	m.RunPath = path
	var refs []agentcontext.UserReference
	totalBytes := 0
	for _, v := range m.UserReferences {
		v.Kind = strings.TrimSpace(v.Kind)
		v.ID, _ = agentcontext.TrimUTF8Bytes(v.ID, maxUserReferenceLabelBytes)
		v.Label, _ = agentcontext.TrimUTF8Bytes(v.Label, maxUserReferenceLabelBytes)
		v.Detail, _ = agentcontext.TrimUTF8Bytes(v.Detail, maxUserReferenceDetailBytes)
		if len(refs) >= maxUserMessageReferences || v.Kind == "" || v.Label == "" {
			continue
		}
		v.StartLine, v.EndLine = max(0, v.StartLine), max(max(0, v.StartLine), v.EndLine)
		if size := len(v.Kind) + len(v.ID) + len(v.Label) + len(v.Detail) + 32; totalBytes+size > maxUserReferenceMetadataBytes {
			break
		} else {
			totalBytes, refs = totalBytes+size, append(refs, v)
		}
	}
	m.UserReferences = refs
	return m
}
