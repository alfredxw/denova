package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/conversationjournal"
	externaljournal "denova/internal/agents/runtime/external/journal"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

// ExternalState is an immutable projection captured under SQLite isolation.
type ExternalState struct {
	Incarnation   string
	Cursor        conversationjournal.Cursor
	ContextCursor conversationjournal.Cursor
	Config        conversationconfig.Snapshot
	Projection    externaljournal.Projection
	ContextSource ExternalContextSource
	Read          func(externaljournal.Locator) (externaljournal.Record, error)
	// ScanContext visits a captured source interval in chronological order.
	ScanContext func(ExternalContextSource, func(ExternalContextRecord) error) error
}

// ExternalTransaction contains one product message and its execution facts.
type ExternalTransaction struct {
	Records     []externaljournal.Record
	Message     *agentschema.Message
	Metadata    MessageMetadata
	PriorOutput *ExternalPriorOutput
}

type ExternalPriorOutput struct {
	Text     string
	Metadata MessageMetadata
}

// ExternalContextRecord is a canonical content source, not a UI row.
type ExternalContextRecord struct {
	Cursor  conversationjournal.Cursor
	Message *agentschema.Message
	Runtime *externaljournal.Record
}

// ExternalContextSource captures an immutable seq interval before admitting new input.
type ExternalContextSource struct {
	incarnation string
	after       conversationjournal.Cursor
	through     conversationjournal.Cursor
}

// UpdateExternal atomically commits external runtime facts and their paired
// canonical messages inside one SQLite transaction.
func (s *Session) UpdateExternal(ctx context.Context, expectedRevision uint64, prepare func(ExternalState) (ExternalTransaction, error)) error {
	if prepare == nil {
		return errors.New("external runtime mutation is required")
	}
	if ctx == nil {
		ctx = context.Background()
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
		if header.RuntimeConfig == nil || expectedRevision == 0 || header.RuntimeConfigRevision != expectedRevision {
			return conversationconfig.ErrRevisionConflict
		}
		state, err := buildExternalStateQuery(ctx, conn, db.reader, header)
		if err != nil {
			return err
		}
		change, err := prepare(state)
		if err != nil {
			return err
		}
		if len(change.Records) == 0 {
			if change.Message != nil || change.PriorOutput != nil {
				return errors.New("external message requires an execution fact")
			}
			return nil
		}

		// Validate all records against a cloned projection before writing anything.
		probe, err := cloneExternalProjection(state.Projection)
		if err != nil {
			return err
		}
		for index, record := range change.Records {
			if record.ConfigRevision != expectedRevision {
				return conversationconfig.ErrRevisionConflict
			}
			if record.Kind == externaljournal.OperationAccepted {
				var accepted externaljournal.Accepted
				if err := json.Unmarshal(record.Data, &accepted); err != nil {
					return err
				}
				if state.Config.Engine().Kind == config.RuntimeNative || !reflect.DeepEqual(accepted.Runtime, state.Config.Engine()) {
					return errors.New("external acceptance must match the active conversation runtime")
				}
			}
			if err := validateExternalMessagePair(change, record); err != nil {
				return err
			}
			body, err := json.Marshal(record)
			if err != nil {
				return err
			}
			probeLoc := conversationjournal.Location{
				Cursor:      state.Cursor + conversationjournal.Cursor(index) + 1,
				RecordIndex: 0,
			}
			if _, err := probe.Apply(conversationjournal.Record{Payload: body, Location: probeLoc}); err != nil {
				return err
			}
		}

		now := time.Now().UTC()
		ctxRev := header.ContextRevision
		nextTitle := header.Title

		if prior := change.PriorOutput; prior != nil {
			if len(change.Records) != 1 || change.Records[0].Kind != externaljournal.GuidanceDelivered || prior.Metadata.MessageID == "" || prior.Text == "" {
				return errors.New("preceding assistant output requires an accepted guidance message")
			}
			ctxRev++
			metadata := sanitizeMessageMetadata(prior.Metadata)
			metadata.ContextRevision = ctxRev
			msg := agentschema.AssistantMessage(prior.Text, nil)
			if err := insertMessageEntry(ctx, conn, s.ID, entryKindMessage, msg, metadata, "", now); err != nil {
				return err
			}
		}
		if change.Message != nil {
			if change.Metadata.MessageID == "" {
				return errors.New("external message requires a canonical ID")
			}
			ctxRev++
			metadata := sanitizeMessageMetadata(change.Metadata)
			metadata.ContextRevision = ctxRev
			if err := insertMessageEntry(ctx, conn, s.ID, entryKindMessage, change.Message, metadata, "", now); err != nil {
				return err
			}
			if (nextTitle == "" || nextTitle == defaultSessionTitle) && change.Message.Role == agentschema.User && strings.TrimSpace(change.Message.Content) != "" {
				titleContent := metadata.DisplayContent
				if titleContent == "" {
					titleContent = change.Message.Content
				}
				nextTitle = deriveTitle(titleContent)
			}
		}

		for _, record := range change.Records {
			if err := insertExternalRecordTx(ctx, conn, s.ID, record); err != nil {
				return err
			}
			if record.CreatedAt.After(now) {
				now = record.CreatedAt
			}
		}

		if now.Before(header.UpdatedAt) {
			now = header.UpdatedAt
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE sessions SET title = ?, context_revision = ?, updated_at = ? WHERE id = ?
		`, nextTitle, int64(ctxRev), now.UnixNano(), s.ID); err != nil {
			return err
		}
		updatedAt = now
		return nil
	})
	if err != nil {
		return err
	}
	if !updatedAt.IsZero() {
		s.syncTimestamps(time.Time{}, updatedAt)
	}
	return nil
}

func insertExternalRecordTx(ctx context.Context, exec sqlExecer, sessionID string, record externaljournal.Record) error {
	body, err := json.Marshal(record)
	if err != nil {
		return err
	}
	createdAt := record.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	entryID := ""
	isVisible := 0
	isCanonical := 0

	switch record.Kind {
	case externaljournal.ToolStarted:
		var started externaljournal.StartedTool
		if err := json.Unmarshal(record.Data, &started); err != nil {
			return err
		}
		entryID = started.ExecutionID
		isVisible = 1
	case externaljournal.ToolFinished:
		var finished externaljournal.FinishedTool
		if err := json.Unmarshal(record.Data, &finished); err != nil {
			return err
		}
		entryID = finished.ExecutionID
		isCanonical = 1
	case externaljournal.OperationClosed:
		usage, err := ExternalUsageDisplay(record)
		if err != nil {
			return err
		}
		if usage != nil {
			entryID = usage.ID
			isVisible = 1
		}
	}

	if _, err := exec.ExecContext(ctx, `
		INSERT INTO session_entries (
			session_id, entry_id, kind, role, run_id, command_id, operation_id, cycle,
			commit_hash, batch_seq, context_revision, is_visible, is_canonical,
			search_text, payload_json, overlay_json, created_at
		) VALUES (?, ?, ?, ?, ?, '', ?, 0, '', -1, 0, ?, ?, '', ?, '', ?)
	`, sessionID, entryID, entryKindExternal, string(record.Kind), record.OperationID, record.OperationID, isVisible, isCanonical, string(body), createdAt.UnixNano()); err != nil {
		return err
	}

	if record.Kind == externaljournal.ToolFinished && entryID != "" {
		if _, err := exec.ExecContext(ctx, `
			UPDATE session_entries
			SET overlay_json = ?
			WHERE session_id = ? AND kind = 'external' AND role = ? AND operation_id = ? AND entry_id = ?
		`, string(body), sessionID, string(externaljournal.ToolStarted), record.OperationID, entryID); err != nil {
			return err
		}
	}
	return nil
}

// ReadExternal captures current external runtime facts under a consistent SQLite snapshot.
func (s *Session) ReadExternal(ctx context.Context, read func(ExternalState) error) error {
	if read == nil {
		return errors.New("external runtime reader is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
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
	state, err := buildExternalStateQuery(ctx, tx, db.reader, header)
	if err != nil {
		return err
	}
	return read(state)
}

func buildExternalStateQuery(ctx context.Context, q sqlQuerier, latestReader *sql.DB, header sessionHeaderRow) (ExternalState, error) {
	proj, err := loadExternalProjection(ctx, q, header.ID, header.ClearAfterSeq)
	if err != nil {
		return ExternalState{}, err
	}
	var maxSeq, lastCtxSeq int64
	if err := q.QueryRowContext(ctx, `
		SELECT
			COALESCE(MAX(seq), 0),
			COALESCE(MAX(CASE
				WHEN is_canonical = 1
				  OR kind = 'clear'
				  OR (kind = 'external' AND role IN (?, ?))
				THEN seq ELSE 0 END), 0)
		FROM session_entries
		WHERE session_id = ?
	`, string(externaljournal.ToolFinished), string(externaljournal.ContextCheckpoint), header.ID).Scan(&maxSeq, &lastCtxSeq); err != nil {
		return ExternalState{}, err
	}
	var selection conversationconfig.Snapshot
	if header.RuntimeConfig != nil && header.RuntimeConfigRevision > 0 {
		selection = conversationconfig.Snapshot{
			Config:   header.RuntimeConfig.Clone(),
			Revision: header.RuntimeConfigRevision,
		}
	}
	source := ExternalContextSource{
		incarnation: header.Incarnation,
		after:       conversationjournal.Cursor(header.ClearAfterSeq),
		through:     conversationjournal.Cursor(maxSeq),
	}
	return ExternalState{
		Incarnation:   header.Incarnation,
		Cursor:        conversationjournal.Cursor(maxSeq),
		ContextCursor: conversationjournal.Cursor(lastCtxSeq),
		Config:        selection,
		Projection:    proj,
		ContextSource: source,
		Read: func(locator externaljournal.Locator) (externaljournal.Record, error) {
			return readExternalRecordQuery(ctx, q, header.ID, locator)
		},
		ScanContext: func(src ExternalContextSource, visit func(ExternalContextRecord) error) error {
			return scanExternalContextQuery(ctx, q, latestReader, header, maxSeq, src, visit)
		},
	}, nil
}

func loadExternalProjection(ctx context.Context, q sqlQuerier, sessionID string, afterSeq int64) (externaljournal.Projection, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT seq, payload_json
		FROM session_entries
		WHERE session_id = ? AND kind = 'external' AND seq > ?
		ORDER BY seq ASC
	`, sessionID, afterSeq)
	if err != nil {
		return externaljournal.Projection{}, err
	}
	defer rows.Close()

	var proj externaljournal.Projection
	for rows.Next() {
		var seq int64
		var payload string
		if err := rows.Scan(&seq, &payload); err != nil {
			return externaljournal.Projection{}, err
		}
		if _, err := proj.Apply(conversationjournal.Record{
			Location: conversationjournal.Location{Cursor: conversationjournal.Cursor(seq), RecordIndex: 0},
			Payload:  json.RawMessage(payload),
		}); err != nil {
			return externaljournal.Projection{}, err
		}
	}
	return proj, rows.Err()
}

func cloneExternalProjection(proj externaljournal.Projection) (externaljournal.Projection, error) {
	body, err := json.Marshal(proj)
	if err != nil {
		return externaljournal.Projection{}, err
	}
	var out externaljournal.Projection
	if err := json.Unmarshal(body, &out); err != nil {
		return externaljournal.Projection{}, err
	}
	return out, nil
}

func readExternalRecordQuery(ctx context.Context, q sqlQuerier, sessionID string, locator externaljournal.Locator) (externaljournal.Record, error) {
	if locator.Cursor == 0 || locator.Index < 0 {
		return externaljournal.Record{}, errors.New("invalid external journal locator")
	}
	var payload string
	err := q.QueryRowContext(ctx, `
		SELECT payload_json
		FROM session_entries
		WHERE session_id = ? AND seq = ? AND kind = 'external'
	`, sessionID, int64(locator.Cursor)).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return externaljournal.Record{}, errors.New("external journal record is missing")
	}
	if err != nil {
		return externaljournal.Record{}, err
	}
	var record externaljournal.Record
	if err := json.Unmarshal([]byte(payload), &record); err != nil {
		return externaljournal.Record{}, err
	}
	return record, record.Validate()
}

func scanExternalContextQuery(
	ctx context.Context,
	q sqlQuerier,
	latestReader *sql.DB,
	header sessionHeaderRow,
	currentMaxSeq int64,
	source ExternalContextSource,
	visit func(ExternalContextRecord) error,
) error {
	if visit == nil {
		return errors.New("external context visitor is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if source.incarnation != header.Incarnation ||
		int64(source.after) != header.ClearAfterSeq ||
		int64(source.through) > currentMaxSeq ||
		source.after > source.through {
		return ErrContextRevisionConflict
	}
	rows, err := q.QueryContext(ctx, `
		SELECT seq, kind, payload_json
		FROM session_entries
		WHERE session_id = ? AND seq > ? AND seq <= ?
		  AND kind IN ('message', 'context_message', 'context_batch', 'external')
		ORDER BY seq ASC
	`, header.ID, int64(source.after), int64(source.through))
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var (
			seq     int64
			kind    string
			payload string
		)
		if err := rows.Scan(&seq, &kind, &payload); err != nil {
			return err
		}
		item := ExternalContextRecord{Cursor: conversationjournal.Cursor(seq)}
		publicMessage := func(message agentschema.Message) error {
			if !isPublicExternalContextMessage(message) {
				return nil
			}
			item.Message = &agentschema.Message{
				Role:        message.Role,
				Content:     message.Content,
				Attachments: message.Attachments,
				ToolName:    message.ToolName,
			}
			return visit(item)
		}
		switch kind {
		case entryKindMessage, entryKindContextMessage:
			var rec messageEntryPayload
			if err := json.Unmarshal([]byte(payload), &rec); err != nil {
				return err
			}
			if !isExternalContextMessageRecord(rec) {
				continue
			}
			if err := publicMessage(rec.Message); err != nil {
				return err
			}
		case entryKindContextBatch:
			var batch contextBatchPayload
			if err := json.Unmarshal([]byte(payload), &batch); err != nil {
				return err
			}
			for _, message := range batch.Messages {
				if err := publicMessage(message); err != nil {
					return err
				}
			}
		case entryKindExternal:
			var record externaljournal.Record
			if err := json.Unmarshal([]byte(payload), &record); err != nil {
				return err
			}
			item.Runtime = &record
			if err := visit(item); err != nil {
				return err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if latestReader != nil {
		var latestIncarnation string
		var latestClear int64
		err := latestReader.QueryRowContext(ctx, `SELECT incarnation, clear_after_seq FROM sessions WHERE id = ?`, header.ID).Scan(&latestIncarnation, &latestClear)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrContextRevisionConflict
		}
		if err != nil {
			return err
		}
		if latestIncarnation != source.incarnation || latestClear != int64(source.after) {
			return ErrContextRevisionConflict
		}
	}
	return nil
}

func isPublicExternalContextMessage(message agentschema.Message) bool {
	if message.Role != agentschema.User && message.Role != agentschema.Assistant && message.Role != agentschema.ToolRole {
		return false
	}
	return message.Content != "" || len(message.Attachments) > 0
}

func isExternalContextMessageRecord(record messageEntryPayload) bool {
	if record.SubAgent {
		return false
	}
	if record.ContextOnly && record.Message.Role != agentschema.ToolRole {
		return false
	}
	return isPublicExternalContextMessage(record.Message)
}

func validateExternalMessagePair(change ExternalTransaction, record externaljournal.Record) error {
	switch record.Kind {
	case externaljournal.GuidanceDelivered:
		var delivered externaljournal.DeliveredGuidance
		if err := json.Unmarshal(record.Data, &delivered); err != nil {
			return err
		}
		if change.Message == nil || change.Message.Role != agentschema.User || delivered.MessageID != change.Metadata.MessageID {
			return errors.New("external guidance must atomically publish its exact user message")
		}
	case externaljournal.OperationAccepted:
		var accepted externaljournal.Accepted
		if err := json.Unmarshal(record.Data, &accepted); err != nil {
			return err
		}
		if change.Message == nil || change.Message.Role != agentschema.User || accepted.InputMessageID != change.Metadata.MessageID {
			return errors.New("external acceptance must atomically publish its exact user message")
		}
	case externaljournal.OperationClosed:
		var closed externaljournal.Closed
		if err := json.Unmarshal(record.Data, &closed); err != nil {
			return err
		}
		if (closed.Status == externaljournal.Completed || closed.MessageID != "") &&
			(change.Message == nil || change.Message.Role != agentschema.Assistant || closed.MessageID != change.Metadata.MessageID) {
			return errors.New("external completion must atomically publish its exact assistant message")
		}
	}
	return nil
}

// ExternalUsageDisplay derives live and restored usage from one OperationClosed record.
func ExternalUsageDisplay(record externaljournal.Record) (*DisplayEvent, error) {
	var closed externaljournal.Closed
	if err := json.Unmarshal(record.Data, &closed); err != nil {
		return nil, err
	}
	if closed.Usage == nil {
		return nil, nil
	}
	u := closed.Usage
	event := &DisplayEvent{
		ID:                     "external-usage:" + record.OperationID,
		Role:                   "token_usage",
		RunID:                  record.OperationID,
		AgentKind:              closed.AgentKind,
		CreatedAt:              record.CreatedAt,
		PromptTokens:           u.PromptTokens,
		CachedPromptTokens:     u.PromptTokenDetails.CachedTokens,
		CacheWritePromptTokens: u.PromptTokenDetails.CacheWriteTokens,
		UncachedPromptTokens:   max(0, u.PromptTokens-u.PromptTokenDetails.CachedTokens),
		CompletionTokens:       u.CompletionTokens,
		ReasoningTokens:        u.CompletionTokensDetails.ReasoningTokens,
		TotalTokens:            u.TotalTokens,
	}
	if u.PromptTokens > 0 {
		event.CacheHitRate = float64(event.CachedPromptTokens) / float64(u.PromptTokens)
	}
	return event, nil
}

func externalStartedDisplay(record externaljournal.Record) (DisplayEvent, error) {
	var started externaljournal.StartedTool
	if err := json.Unmarshal(record.Data, &started); err != nil {
		return DisplayEvent{}, err
	}
	event := DisplayEvent{
		ID:        started.ExecutionID,
		Role:      "tool_call",
		Content:   started.Tool,
		Name:      started.Tool,
		Args:      string(started.Arguments),
		Status:    "running",
		RunID:     record.OperationID,
		AgentKind: started.AgentKind,
		CreatedAt: record.CreatedAt,
	}
	if started.Tool == "ask" {
		request, err := externaljournal.QuestionRequest(started.ExecutionID, started.Arguments)
		if err != nil {
			return DisplayEvent{}, err
		}
		ask := ProjectInteractionRequest(request, record.CreatedAt)
		ask.ToolCallID, ask.AgentOperationID, ask.AgentKind = started.ExecutionID, record.OperationID, started.AgentKind
		event.ID, event.Role, event.Status, event.Ask = ask.ID, "ask", AskPending, ask
		event.Content, event.Args = "", ""
	}
	return event, nil
}

func applyExternalFinished(ask *AskInteraction, finished externaljournal.FinishedTool, record externaljournal.Record) (string, error) {
	status := "success"
	if !finished.Success {
		status = "error"
	}
	if ask == nil {
		return status, nil
	}
	var result struct {
		Schema       string            `json:"schema"`
		ID           string            `json:"id"`
		Status       string            `json:"status"`
		Answers      []AskAnswerResult `json:"answers,omitempty"`
		CancelReason string            `json:"cancel_reason,omitempty"`
	}
	if err := json.Unmarshal([]byte(finished.Result), &result); err != nil {
		return "", err
	}
	if result.Schema != "ask.result.v1" || result.ID != ask.ID || (result.Status != AskAnswered && result.Status != AskCancelled) {
		return "", errors.New("invalid canonical external question result")
	}
	ask.Status, ask.Answers, ask.CancelReason = result.Status, result.Answers, result.CancelReason
	ask.ResolvedAt = &record.CreatedAt
	return result.Status, nil
}

// PendingExternalAsks returns unresolved external Ask interactions in chronological order.
func (s *Session) PendingExternalAsks(ctx context.Context) ([]*AskInteraction, error) {
	var pending []*AskInteraction
	err := s.ReadExternal(ctx, func(state ExternalState) error {
		type item struct {
			cursor  externaljournal.Locator
			command string
		}
		var items []item
		for _, operation := range state.Projection.Operations {
			for _, tool := range operation.Tools {
				if tool.Name == "ask" && tool.Finished == nil {
					items = append(items, item{tool.Started, operation.CommandID})
				}
			}
		}
		sort.Slice(items, func(i, j int) bool {
			if items[i].cursor.Cursor == items[j].cursor.Cursor {
				return items[i].cursor.Index < items[j].cursor.Index
			}
			return items[i].cursor.Cursor < items[j].cursor.Cursor
		})
		for _, item := range items {
			record, err := state.Read(item.cursor)
			if err != nil {
				return err
			}
			event, err := externalStartedDisplay(record)
			if err != nil {
				return err
			}
			event.Ask.AgentCommandID = item.command
			pending = append(pending, event.Ask)
		}
		return nil
	})
	return pending, err
}
