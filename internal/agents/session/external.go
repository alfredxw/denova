package session

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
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
	ScanContext   func(ExternalContextSource, func(ExternalContextRecord) error) error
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
	incarnation    string
	after, through conversationjournal.Cursor
}

// UpdateExternal atomically commits external runtime facts and their paired canonical messages.
func (s *Session) UpdateExternal(ctx context.Context, expectedRevision uint64, prepare func(ExternalState) (ExternalTransaction, error)) error {
	if prepare == nil {
		return errors.New("external runtime mutation is required")
	}
	ctx = defaultContext(ctx)
	db, err := s.getDB()
	if err != nil {
		return err
	}
	return s.withSessionWriteTx(ctx, func(conn *sql.Conn, header sessionHeaderRow) (time.Time, error) {
		if header.RuntimeConfig == nil || expectedRevision == 0 || header.RuntimeConfigRevision != expectedRevision {
			return time.Time{}, conversationconfig.ErrRevisionConflict
		}
		state, err := buildExternalStateQuery(ctx, conn, db.reader, header)
		if err != nil {
			return time.Time{}, err
		}
		change, err := prepare(state)
		if err != nil {
			return time.Time{}, err
		}
		if len(change.Records) == 0 {
			if change.Message != nil || change.PriorOutput != nil {
				return time.Time{}, errors.New("external message requires an execution fact")
			}
			return time.Time{}, nil
		}
		probe, err := cloneExternalProjection(state.Projection)
		if err != nil {
			return time.Time{}, err
		}
		for i, record := range change.Records {
			if record.ConfigRevision != expectedRevision {
				return time.Time{}, conversationconfig.ErrRevisionConflict
			}
			if record.Kind == externaljournal.OperationAccepted {
				var accepted externaljournal.Accepted
				if err := json.Unmarshal(record.Data, &accepted); err != nil {
					return time.Time{}, err
				}
				if state.Config.Engine().Kind == config.RuntimeNative || !reflect.DeepEqual(accepted.Runtime, state.Config.Engine()) {
					return time.Time{}, errors.New("external acceptance must match the active conversation runtime")
				}
			}
			if err := validateExternalMessagePair(change, record); err != nil {
				return time.Time{}, err
			}
			body, err := json.Marshal(record)
			if err != nil {
				return time.Time{}, err
			}
			if _, err := probe.Apply(conversationjournal.Record{
				Payload: body, Location: conversationjournal.Location{Cursor: state.Cursor + conversationjournal.Cursor(i) + 1},
			}); err != nil {
				return time.Time{}, err
			}
		}

		now, ctxRev, nextTitle := time.Now().UTC(), header.ContextRevision, header.Title
		if prior := change.PriorOutput; prior != nil {
			if len(change.Records) != 1 || change.Records[0].Kind != externaljournal.GuidanceDelivered || prior.Metadata.MessageID == "" || prior.Text == "" {
				return time.Time{}, errors.New("preceding assistant output requires an accepted guidance message")
			}
			ctxRev++
			meta := sanitizeMessageMetadata(prior.Metadata)
			meta.ContextRevision = ctxRev
			if err := insertMessageEntry(ctx, conn, s.ID, entryKindMessage, agentschema.AssistantMessage(prior.Text, nil), meta, "", now); err != nil {
				return time.Time{}, err
			}
		}
		if change.Message != nil {
			if change.Metadata.MessageID == "" {
				return time.Time{}, errors.New("external message requires a canonical ID")
			}
			ctxRev++
			meta := sanitizeMessageMetadata(change.Metadata)
			meta.ContextRevision = ctxRev
			if err := insertMessageEntry(ctx, conn, s.ID, entryKindMessage, change.Message, meta, "", now); err != nil {
				return time.Time{}, err
			}
			nextTitle = maybeDeriveTitle(nextTitle, change.Message, meta.DisplayContent)
		}
		for _, record := range change.Records {
			if err := insertExternalRecordTx(ctx, conn, s.ID, record); err != nil {
				return time.Time{}, err
			}
			if record.CreatedAt.After(now) {
				now = record.CreatedAt
			}
		}
		now = clampUpdatedAt(now, header.UpdatedAt)
		_, err = conn.ExecContext(ctx, `UPDATE sessions SET title = ?, context_revision = ?, updated_at = ? WHERE id = ?`,
			nextTitle, int64(ctxRev), now.UnixNano(), s.ID)
		return now, err
	})
}

func insertExternalRecordTx(ctx context.Context, exec sqlExecer, sessionID string, record externaljournal.Record) error {
	body, err := json.Marshal(record)
	if err != nil {
		return err
	}
	createdAt := nonZeroTime(record.CreatedAt, time.Now().UTC())
	var entryID string
	var isVisible, isCanonical bool
	switch record.Kind {
	case externaljournal.ToolStarted:
		var started externaljournal.StartedTool
		if err := json.Unmarshal(record.Data, &started); err != nil {
			return err
		}
		entryID, isVisible = started.ExecutionID, true
	case externaljournal.ToolFinished:
		var finished externaljournal.FinishedTool
		if err := json.Unmarshal(record.Data, &finished); err != nil {
			return err
		}
		entryID, isCanonical = finished.ExecutionID, true
	case externaljournal.OperationClosed:
		usage, err := ExternalUsageDisplay(record)
		if err != nil {
			return err
		}
		if usage != nil {
			entryID, isVisible = usage.ID, true
		}
	}
	if _, err := insertSessionEntry(ctx, exec, entryInsert{
		SessionID: sessionID, EntryID: entryID, Kind: entryKindExternal, Role: string(record.Kind),
		RunID: record.OperationID, OperationID: record.OperationID, BatchSeq: -1,
		IsVisible: isVisible, IsCanonical: isCanonical, PayloadJSON: string(body), CreatedAt: createdAt,
	}); err != nil {
		return err
	}
	if record.Kind == externaljournal.ToolFinished && entryID != "" {
		_, err = exec.ExecContext(ctx, `
			UPDATE session_entries SET overlay_json = ?
			WHERE session_id = ? AND kind = 'external' AND role = ? AND operation_id = ? AND entry_id = ?
		`, string(body), sessionID, string(externaljournal.ToolStarted), record.OperationID, entryID)
	}
	return err
}

// ReadExternal captures current external runtime facts under a consistent SQLite snapshot.
func (s *Session) ReadExternal(ctx context.Context, read func(ExternalState) error) error {
	if read == nil {
		return errors.New("external runtime reader is required")
	}
	ctx = defaultContext(ctx)
	return s.withReadTx(ctx, func(db *sessionDB, tx *sql.Tx, header sessionHeaderRow) error {
		state, err := buildExternalStateQuery(ctx, tx, db.reader, header)
		if err != nil {
			return err
		}
		return read(state)
	})
}

func buildExternalStateQuery(ctx context.Context, q sqlQuerier, latestReader *sql.DB, header sessionHeaderRow) (ExternalState, error) {
	proj, err := loadExternalProjection(ctx, q, header.ID, header.ClearAfterSeq)
	if err != nil {
		return ExternalState{}, err
	}
	var maxSeq, lastCtxSeq int64
	if err := q.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(seq), 0),
		       COALESCE(MAX(CASE WHEN is_canonical = 1 OR kind = 'clear' OR (kind = 'external' AND role IN (?, ?)) THEN seq ELSE 0 END), 0)
		FROM session_entries WHERE session_id = ?
	`, string(externaljournal.ToolFinished), string(externaljournal.ContextCheckpoint), header.ID).Scan(&maxSeq, &lastCtxSeq); err != nil {
		return ExternalState{}, err
	}
	var selection conversationconfig.Snapshot
	if header.RuntimeConfig != nil && header.RuntimeConfigRevision > 0 {
		selection = conversationconfig.Snapshot{Config: header.RuntimeConfig.Clone(), Revision: header.RuntimeConfigRevision}
	}
	return ExternalState{
		Incarnation: header.Incarnation, Cursor: conversationjournal.Cursor(maxSeq),
		ContextCursor: conversationjournal.Cursor(lastCtxSeq), Config: selection, Projection: proj,
		ContextSource: ExternalContextSource{incarnation: header.Incarnation, after: conversationjournal.Cursor(header.ClearAfterSeq), through: conversationjournal.Cursor(maxSeq)},
		Read: func(loc externaljournal.Locator) (externaljournal.Record, error) {
			return readExternalRecordQuery(ctx, q, header.ID, loc)
		},
		ScanContext: func(src ExternalContextSource, visit func(ExternalContextRecord) error) error {
			return scanExternalContextQuery(ctx, q, latestReader, header, maxSeq, src, visit)
		},
	}, nil
}

func loadExternalProjection(ctx context.Context, q sqlQuerier, sessionID string, afterSeq int64) (externaljournal.Projection, error) {
	var proj externaljournal.Projection
	err := eachRow(ctx, q, `
		SELECT seq, payload_json FROM session_entries WHERE session_id = ? AND kind = 'external' AND seq > ? ORDER BY seq ASC
	`, []any{sessionID, afterSeq}, func(rows *sql.Rows) error {
		var seq int64
		var payload string
		if err := rows.Scan(&seq, &payload); err != nil {
			return err
		}
		_, err := proj.Apply(conversationjournal.Record{
			Location: conversationjournal.Location{Cursor: conversationjournal.Cursor(seq)}, Payload: json.RawMessage(payload),
		})
		return err
	})
	return proj, err
}

func cloneExternalProjection(proj externaljournal.Projection) (externaljournal.Projection, error) {
	body, err := json.Marshal(proj)
	if err != nil {
		return externaljournal.Projection{}, err
	}
	var out externaljournal.Projection
	return out, json.Unmarshal(body, &out)
}

func readExternalRecordQuery(ctx context.Context, q sqlQuerier, sessionID string, locator externaljournal.Locator) (externaljournal.Record, error) {
	if locator.Cursor == 0 || locator.Index < 0 {
		return externaljournal.Record{}, errors.New("invalid external journal locator")
	}
	var payload string
	err := q.QueryRowContext(ctx, `SELECT payload_json FROM session_entries WHERE session_id = ? AND seq = ? AND kind = 'external'`,
		sessionID, int64(locator.Cursor)).Scan(&payload)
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

func scanExternalContextQuery(ctx context.Context, q sqlQuerier, latestReader *sql.DB, header sessionHeaderRow, currentMaxSeq int64, source ExternalContextSource, visit func(ExternalContextRecord) error) error {
	if visit == nil {
		return errors.New("external context visitor is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if source.incarnation != header.Incarnation || int64(source.after) != header.ClearAfterSeq || int64(source.through) > currentMaxSeq || source.after > source.through {
		return ErrContextRevisionConflict
	}
	if err := eachRow(ctx, q, `
		SELECT seq, kind, payload_json FROM session_entries
		WHERE session_id = ? AND seq > ? AND seq <= ? AND kind IN ('message', 'context_message', 'context_batch', 'external')
		ORDER BY seq ASC
	`, []any{header.ID, int64(source.after), int64(source.through)}, func(rows *sql.Rows) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var seq int64
		var kind, payload string
		if err := rows.Scan(&seq, &kind, &payload); err != nil {
			return err
		}
		item := ExternalContextRecord{Cursor: conversationjournal.Cursor(seq)}
		publicMessage := func(m agentschema.Message) error {
			if (m.Role != agentschema.User && m.Role != agentschema.Assistant && m.Role != agentschema.ToolRole) || (m.Content == "" && len(m.Attachments) == 0) {
				return nil
			}
			item.Message = &agentschema.Message{Role: m.Role, Content: m.Content, Attachments: m.Attachments, ToolName: m.ToolName}
			return visit(item)
		}
		switch kind {
		case entryKindMessage, entryKindContextMessage:
			var rec messageEntryPayload
			if err := json.Unmarshal([]byte(payload), &rec); err != nil {
				return err
			}
			if !rec.SubAgent && (!rec.ContextOnly || rec.Message.Role == agentschema.ToolRole) {
				return publicMessage(rec.Message)
			}
		case entryKindContextBatch:
			var batch contextBatchPayload
			if err := json.Unmarshal([]byte(payload), &batch); err != nil {
				return err
			}
			for _, m := range batch.Messages {
				if err := publicMessage(m); err != nil {
					return err
				}
			}
		case entryKindExternal:
			var record externaljournal.Record
			if err := json.Unmarshal([]byte(payload), &record); err != nil {
				return err
			}
			item.Runtime = &record
			return visit(item)
		}
		return nil
	}); err != nil {
		return err
	}
	if latestReader != nil {
		var latestInc string
		var latestClear int64
		err := latestReader.QueryRowContext(ctx, `SELECT incarnation, clear_after_seq FROM sessions WHERE id = ?`, header.ID).Scan(&latestInc, &latestClear)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrContextRevisionConflict
		}
		if err != nil {
			return err
		}
		if latestInc != source.incarnation || latestClear != int64(source.after) {
			return ErrContextRevisionConflict
		}
	}
	return nil
}

func validateExternalMessagePair(change ExternalTransaction, record externaljournal.Record) error {
	switch record.Kind {
	case externaljournal.GuidanceDelivered:
		var d externaljournal.DeliveredGuidance
		if err := json.Unmarshal(record.Data, &d); err != nil {
			return err
		}
		if change.Message == nil || change.Message.Role != agentschema.User || d.MessageID != change.Metadata.MessageID {
			return errors.New("external guidance must atomically publish its exact user message")
		}
	case externaljournal.OperationAccepted:
		var a externaljournal.Accepted
		if err := json.Unmarshal(record.Data, &a); err != nil {
			return err
		}
		if change.Message == nil || change.Message.Role != agentschema.User || a.InputMessageID != change.Metadata.MessageID {
			return errors.New("external acceptance must atomically publish its exact user message")
		}
	case externaljournal.OperationClosed:
		var c externaljournal.Closed
		if err := json.Unmarshal(record.Data, &c); err != nil {
			return err
		}
		if (c.Status == externaljournal.Completed || c.MessageID != "") &&
			(change.Message == nil || change.Message.Role != agentschema.Assistant || c.MessageID != change.Metadata.MessageID) {
			return errors.New("external completion must atomically publish its exact assistant message")
		}
	}
	return nil
}

// ExternalUsageDisplay derives live and restored usage from one OperationClosed record.
func ExternalUsageDisplay(record externaljournal.Record) (*DisplayEvent, error) {
	var closed externaljournal.Closed
	if err := json.Unmarshal(record.Data, &closed); err != nil || closed.Usage == nil {
		return nil, err
	}
	u := closed.Usage
	event := &DisplayEvent{
		ID: "external-usage:" + record.OperationID, Role: "token_usage", RunID: record.OperationID,
		AgentKind: closed.AgentKind, CreatedAt: record.CreatedAt,
		PromptTokens: u.PromptTokens, CachedPromptTokens: u.PromptTokenDetails.CachedTokens,
		CacheWritePromptTokens: u.PromptTokenDetails.CacheWriteTokens,
		UncachedPromptTokens:   max(0, u.PromptTokens-u.PromptTokenDetails.CachedTokens),
		CompletionTokens:       u.CompletionTokens, ReasoningTokens: u.CompletionTokensDetails.ReasoningTokens, TotalTokens: u.TotalTokens,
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
		ID: started.ExecutionID, Role: "tool_call", Content: started.Tool, Name: started.Tool,
		Args: string(started.Arguments), Status: "running", RunID: record.OperationID,
		AgentKind: started.AgentKind, CreatedAt: record.CreatedAt,
	}
	if started.Tool == "ask" {
		request, err := externaljournal.QuestionRequest(started.ExecutionID, started.Arguments)
		if err != nil {
			return DisplayEvent{}, err
		}
		ask := ProjectInteractionRequest(request, record.CreatedAt)
		ask.ToolCallID, ask.AgentOperationID, ask.AgentKind = started.ExecutionID, record.OperationID, started.AgentKind
		event.ID, event.Role, event.Status, event.Ask, event.Content, event.Args = ask.ID, "ask", AskPending, ask, "", ""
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
	var res struct {
		Schema       string            `json:"schema"`
		ID           string            `json:"id"`
		Status       string            `json:"status"`
		Answers      []AskAnswerResult `json:"answers,omitempty"`
		CancelReason string            `json:"cancel_reason,omitempty"`
	}
	if err := json.Unmarshal([]byte(finished.Result), &res); err != nil {
		return "", err
	}
	if res.Schema != "ask.result.v1" || res.ID != ask.ID || (res.Status != AskAnswered && res.Status != AskCancelled) {
		return "", errors.New("invalid canonical external question result")
	}
	ask.Status, ask.Answers, ask.CancelReason, ask.ResolvedAt = res.Status, res.Answers, res.CancelReason, &record.CreatedAt
	return res.Status, nil
}

// PendingExternalAsks returns unresolved external Ask interactions in chronological order.
func (s *Session) PendingExternalAsks(ctx context.Context) ([]*AskInteraction, error) {
	var pending []*AskInteraction
	err := s.ReadExternal(ctx, func(state ExternalState) error {
		type item struct {
			loc     externaljournal.Locator
			command string
		}
		var items []item
		for _, op := range state.Projection.Operations {
			for _, tool := range op.Tools {
				if tool.Name == "ask" && tool.Finished == nil {
					items = append(items, item{tool.Started, op.CommandID})
				}
			}
		}
		slices.SortFunc(items, func(a, b item) int {
			return cmp.Or(cmp.Compare(a.loc.Cursor, b.loc.Cursor), cmp.Compare(a.loc.Index, b.loc.Index))
		})
		for _, it := range items {
			rec, err := state.Read(it.loc)
			if err != nil {
				return err
			}
			ev, err := externalStartedDisplay(rec)
			if err != nil {
				return err
			}
			ev.Ask.AgentCommandID = it.command
			pending = append(pending, ev.Ask)
		}
		return nil
	})
	return pending, err
}
