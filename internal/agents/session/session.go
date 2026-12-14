package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	agentcontext "denova/internal/agents/context"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func (s *Session) getDB() (*sessionDB, error) {
	if s == nil {
		return nil, errors.New("session is nil")
	}
	s.mu.Lock()
	closed := s.closed
	owned := s.ownedDB
	store := s.store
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

// Close marks this Session handle unavailable for further mutations and releases
// any standalone DB reference it owns.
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
	if s == nil {
		return errors.New("session is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	db, err := s.getDB()
	if err != nil {
		return err
	}
	row, found, err := loadSessionHeader(ctx, db.reader, s.ID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: %s", ErrStoredSessionNotFound, s.ID)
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
	metadata := make([]MessageMetadata, len(messages))
	return s.appendMessages(context.Background(), messages, metadata, entryKindContextMessage)
}

func (s *Session) appendMessages(ctx context.Context, messages []*agentschema.Message, metadata []MessageMetadata, kind string) error {
	if len(messages) == 0 || len(messages) != len(metadata) {
		return fmt.Errorf("会话消息批次无效")
	}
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
		now := time.Now().UTC()
		nextTitle := header.Title
		ctxRev := header.ContextRevision
		for index, msg := range messages {
			if msg == nil {
				return fmt.Errorf("会话消息 %d 为空", index)
			}
			if msg.Role == "" && strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0 {
				return fmt.Errorf("会话消息 %d 缺少 role、content 和 tool_calls", index)
			}
			ctxRev++
			meta := sanitizeMessageMetadata(metadata[index])
			meta.ContextRevision = ctxRev
			if err := insertMessageEntry(ctx, conn, s.ID, kind, msg, meta, "", now); err != nil {
				return err
			}
			if (nextTitle == "" || nextTitle == defaultSessionTitle) && msg.Role == agentschema.User && strings.TrimSpace(msg.Content) != "" {
				titleContent := meta.DisplayContent
				if titleContent == "" {
					titleContent = msg.Content
				}
				nextTitle = deriveTitle(titleContent)
			}
		}
		if now.Before(header.UpdatedAt) {
			now = header.UpdatedAt
		}
		if _, err := conn.ExecContext(ctx,
			`UPDATE sessions SET title = ?, context_revision = ?, updated_at = ? WHERE id = ?`,
			nextTitle, int64(ctxRev), now.UnixNano(), s.ID,
		); err != nil {
			return err
		}
		updatedAt = now
		return nil
	})
	if err != nil {
		return err
	}
	s.syncTimestamps(time.Time{}, updatedAt)
	return nil
}

func insertMessageEntry(
	ctx context.Context,
	exec sqlExecer,
	sessionID, kind string,
	msg *agentschema.Message,
	meta MessageMetadata,
	commitHash string,
	createdAt time.Time,
) error {
	payload := messageEntryPayload{
		Type:            kind,
		CreatedAt:       createdAt,
		Message:         *msg,
		MessageMetadata: meta,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	isVisible := 0
	if kind == entryKindMessage {
		isVisible = 1
	}
	searchText := ""
	if isVisible == 1 && !meta.SubAgent && (msg.Role == agentschema.User || msg.Role == agentschema.Assistant) {
		content := msg.Content
		if meta.DisplayContent != "" {
			content = meta.DisplayContent
		}
		searchText = strings.Join(strings.Fields(content), " ")
	}
	_, err = exec.ExecContext(ctx, `
		INSERT INTO session_entries (
			session_id, entry_id, kind, role, run_id, command_id, operation_id, cycle,
			commit_hash, batch_seq, context_revision, is_visible, is_canonical,
			search_text, payload_json, overlay_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, -1, ?, ?, 1, ?, ?, '', ?)
	`,
		sessionID, meta.MessageID, kind, string(msg.Role), meta.RunID,
		meta.AgentCommandID, meta.AgentOperationID, meta.AgentCycle,
		commitHash, int64(meta.ContextRevision), isVisible,
		searchText, string(raw), createdAt.UnixNano(),
	)
	return err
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

// MessageWindow returns raw messages together with their starting index and total count.
func (s *Session) MessageWindow() ([]*agentschema.Message, int, int) {
	if s == nil {
		return nil, 0, 0
	}
	msgs := s.GetMessages()
	return msgs, 0, len(msgs)
}

// GetEffectiveMessages returns raw messages after any historical clear boundary.
func (s *Session) GetEffectiveMessages() []*agentschema.Message {
	db, err := s.getDB()
	if err != nil {
		return nil
	}
	header, found, err := loadSessionHeader(context.Background(), db.reader, s.ID)
	if err != nil || !found {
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
	rows, err := q.QueryContext(ctx, `
		SELECT kind, payload_json
		FROM session_entries
		WHERE session_id = ? AND seq > ? AND kind IN ('message', 'context_message', 'context_batch')
		ORDER BY seq ASC
	`, sessionID, afterSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]*agentschema.Message, 0)
	for rows.Next() {
		var kind, payloadJSON string
		if err := rows.Scan(&kind, &payloadJSON); err != nil {
			return nil, err
		}
		switch kind {
		case entryKindMessage, entryKindContextMessage:
			var rec messageEntryPayload
			if err := json.Unmarshal([]byte(payloadJSON), &rec); err != nil {
				return nil, err
			}
			msg := rec.Message
			result = append(result, msg.Clone())
		case entryKindContextBatch:
			var batch contextBatchPayload
			if err := json.Unmarshal([]byte(payloadJSON), &batch); err != nil {
				return nil, err
			}
			for i := range batch.Messages {
				result = append(result, batch.Messages[i].Clone())
			}
		}
	}
	return result, rows.Err()
}

func countRawMessages(ctx context.Context, q sqlQuerier, sessionID string, afterSeq int64) (int, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT kind, payload_json
		FROM session_entries
		WHERE session_id = ? AND seq > ? AND kind IN ('message', 'context_message', 'context_batch')
		ORDER BY seq ASC
	`, sessionID, afterSeq)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	total := 0
	for rows.Next() {
		var kind, payloadJSON string
		if err := rows.Scan(&kind, &payloadJSON); err != nil {
			return 0, err
		}
		if kind == entryKindContextBatch {
			var batch contextBatchPayload
			if err := json.Unmarshal([]byte(payloadJSON), &batch); err != nil {
				return 0, err
			}
			total += len(batch.Messages)
		} else {
			total++
		}
	}
	return total, rows.Err()
}

// MessageCountSinceClear returns the raw message count after any clear boundary.
func (s *Session) MessageCountSinceClear() int {
	db, err := s.getDB()
	if err != nil {
		return 0
	}
	header, found, err := loadSessionHeader(context.Background(), db.reader, s.ID)
	if err != nil || !found {
		return 0
	}
	count, err := countRawMessages(context.Background(), db.reader, s.ID, header.ClearAfterSeq)
	if err != nil {
		return 0
	}
	return count
}

// MessageCountTotal returns the total raw message count.
func (s *Session) MessageCountTotal() int {
	db, err := s.getDB()
	if err != nil {
		return 0
	}
	count, err := countRawMessages(context.Background(), db.reader, s.ID, 0)
	if err != nil {
		return 0
	}
	return count
}

// MessageCount returns the count of visible user/assistant message entries.
func (s *Session) MessageCount() int {
	db, err := s.getDB()
	if err != nil {
		return 0
	}
	var count int
	if err := db.reader.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM session_entries WHERE session_id = ? AND kind = 'message'`, s.ID,
	).Scan(&count); err != nil {
		return 0
	}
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
	title = strings.TrimSpace(title)
	if title == "" {
		return fmt.Errorf("会话标题不能为空")
	}
	db, err := s.getDB()
	if err != nil {
		return err
	}
	var updatedAt time.Time
	err = db.withWriteTx(context.Background(), func(conn *sql.Conn) error {
		header, found, err := loadSessionHeader(context.Background(), conn, s.ID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: %s", ErrStoredSessionNotFound, s.ID)
		}
		now := time.Now().UTC()
		if now.Before(header.UpdatedAt) {
			now = header.UpdatedAt
		}
		if _, err := conn.ExecContext(context.Background(),
			`UPDATE sessions SET title = ?, updated_at = ? WHERE id = ?`,
			title, now.UnixNano(), s.ID,
		); err != nil {
			return err
		}
		updatedAt = now
		return nil
	})
	if err != nil {
		return err
	}
	s.syncTimestamps(time.Time{}, updatedAt)
	return nil
}

// Title returns the persisted session title.
func (s *Session) Title() string {
	db, err := s.getDB()
	if err != nil {
		return defaultSessionTitle
	}
	var title string
	if err := db.reader.QueryRowContext(context.Background(), `SELECT title FROM sessions WHERE id = ?`, s.ID).Scan(&title); err != nil {
		return defaultSessionTitle
	}
	if strings.TrimSpace(title) == "" {
		return defaultSessionTitle
	}
	return title
}

func sanitizeMessageMetadata(metadata MessageMetadata) MessageMetadata {
	metadata.RunID = strings.TrimSpace(metadata.RunID)
	metadata.MessageID = strings.TrimSpace(metadata.MessageID)
	metadata.AgentCommandID = strings.TrimSpace(metadata.AgentCommandID)
	metadata.AgentOperationID = strings.TrimSpace(metadata.AgentOperationID)
	metadata.ResolveInterruptionID = strings.TrimSpace(metadata.ResolveInterruptionID)
	metadata.AgentKind = strings.TrimSpace(metadata.AgentKind)
	metadata.AgentName = strings.TrimSpace(metadata.AgentName)
	metadata.RootAgentName = strings.TrimSpace(metadata.RootAgentName)
	metadata.SubAgentSessionID = strings.TrimSpace(metadata.SubAgentSessionID)
	metadata.SubAgentType = strings.TrimSpace(metadata.SubAgentType)
	metadata.DisplayContent = truncateUTF8ByBytes(strings.TrimSpace(metadata.DisplayContent), maxDisplayContentBytes)
	metadata.DisplayPhase = strings.TrimSpace(metadata.DisplayPhase)
	if len(metadata.RunPath) > 0 {
		out := make([]string, 0, len(metadata.RunPath))
		for _, step := range metadata.RunPath {
			step = strings.TrimSpace(step)
			if step != "" {
				out = append(out, step)
			}
		}
		metadata.RunPath = out
	}
	metadata.UserReferences = sanitizeUserMessageReferences(metadata.UserReferences)
	return metadata
}

const (
	maxDisplayContentBytes        = 256 * 1024
	maxUserMessageReferences      = 256
	maxUserReferenceLabelBytes    = 1024
	maxUserReferenceDetailBytes   = 2048
	maxUserReferenceMetadataBytes = 128 * 1024
)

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
	if lastBoundary <= 0 {
		return ""
	}
	return value[:lastBoundary]
}

func sanitizeUserMessageReferences(values []agentcontext.UserReference) []agentcontext.UserReference {
	result := make([]agentcontext.UserReference, 0, min(len(values), maxUserMessageReferences))
	totalBytes := 0
	for _, value := range values {
		if len(result) >= maxUserMessageReferences {
			break
		}
		value.Kind = strings.TrimSpace(value.Kind)
		value.ID = truncateUTF8ByBytes(strings.TrimSpace(value.ID), maxUserReferenceLabelBytes)
		value.Label = truncateUTF8ByBytes(strings.TrimSpace(value.Label), maxUserReferenceLabelBytes)
		value.Detail = truncateUTF8ByBytes(strings.TrimSpace(value.Detail), maxUserReferenceDetailBytes)
		if value.Kind == "" || value.Label == "" {
			continue
		}
		if value.StartLine < 0 {
			value.StartLine = 0
		}
		if value.EndLine < value.StartLine {
			value.EndLine = value.StartLine
		}
		size := len(value.Kind) + len(value.ID) + len(value.Label) + len(value.Detail) + 32
		if totalBytes+size > maxUserReferenceMetadataBytes {
			break
		}
		totalBytes += size
		result = append(result, value)
	}
	return result
}

func cloneSessionToolPresentation(presentation *agenttool.ToolPresentation) *agenttool.ToolPresentation {
	if presentation == nil {
		return nil
	}
	cloned := *presentation
	return &cloned
}

func cloneAskInteraction(interaction *AskInteraction) *AskInteraction {
	if interaction == nil {
		return nil
	}
	cloned := *interaction
	cloned.Questions = append([]AskQuestion(nil), interaction.Questions...)
	for index := range cloned.Questions {
		cloned.Questions[index].Options = append([]AskOption(nil), interaction.Questions[index].Options...)
	}
	if interaction.Approval != nil {
		approval := *interaction.Approval
		cloned.Approval = &approval
	}
	cloned.Answers = append([]AskAnswerResult(nil), interaction.Answers...)
	for index := range cloned.Answers {
		cloned.Answers[index].SelectedOptions = append([]AskSelectedOption(nil), interaction.Answers[index].SelectedOptions...)
	}
	if interaction.ResolvedAt != nil {
		resolvedAt := *interaction.ResolvedAt
		cloned.ResolvedAt = &resolvedAt
	}
	return &cloned
}

func cloneTokenUsageCalls(calls []TokenUsageCall) []TokenUsageCall {
	if len(calls) == 0 {
		return nil
	}
	result := make([]TokenUsageCall, len(calls))
	copy(result, calls)
	for i := range result {
		result[i].RequestedTools = append([]string(nil), result[i].RequestedTools...)
		result[i].AfterTools = append([]string(nil), result[i].AfterTools...)
	}
	return result
}

func cloneChapterIllustration(value *ChapterIllustration) *ChapterIllustration {
	if value == nil {
		return nil
	}
	clone := *value
	return &clone
}

func normalizeCompletedToolDisplayEntries(entries []HistoryEntry) []HistoryEntry {
	pendingByRun := make(map[string][]int)
	for index := range entries {
		entry := entries[index]
		if entry.Role == "tool_call" && entry.Status == "running" && strings.TrimSpace(entry.RunID) != "" {
			pendingByRun[entry.RunID] = append(pendingByRun[entry.RunID], index)
			continue
		}
		if entry.Role != "token_usage" || strings.TrimSpace(entry.RunID) == "" {
			continue
		}
		for _, pendingIndex := range pendingByRun[entry.RunID] {
			if entries[pendingIndex].Status == "running" {
				entries[pendingIndex].Status = "success"
			}
		}
		delete(pendingByRun, entry.RunID)
	}
	return entries
}

func deriveTitle(content string) string {
	title := strings.TrimSpace(content)
	if len([]rune(title)) > 60 {
		title = string([]rune(title)[:60]) + "..."
	}
	if title == "" {
		return defaultSessionTitle
	}
	return title
}
