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

type (
	ExternalState struct {
		Incarnation   string
		Cursor        conversationjournal.Cursor
		ContextCursor conversationjournal.Cursor
		Config        conversationconfig.Snapshot
		Projection    externaljournal.Projection
		ContextSource ExternalContextSource
		Read          func(externaljournal.Locator) (externaljournal.Record, error)
		ScanContext   func(ExternalContextSource, func(ExternalContextRecord) error) error
	}
	ExternalTransaction struct {
		Records     []externaljournal.Record
		Message     *agentschema.Message
		Metadata    MessageMetadata
		PriorOutput *ExternalPriorOutput
	}
	ExternalPriorOutput struct {
		Text     string
		Metadata MessageMetadata
	}
	ExternalContextRecord struct {
		Cursor  conversationjournal.Cursor
		Message *agentschema.Message
		Runtime *externaljournal.Record
	}
	ExternalContextSource struct {
		incarnation    string
		after, through conversationjournal.Cursor
	}
)

func (s *Session) UpdateExternal(ctx context.Context, expectedRevision uint64, prepare func(ExternalState) (ExternalTransaction, error)) error {
	if prepare == nil {
		return errors.New("external runtime mutation is required")
	}
	ctx = cmp.Or(ctx, context.Background())
	return s.withSessionWriteTx(ctx, func(conn *sql.Conn, h *sessionHeaderRow) (bool, error) {
		if h.RuntimeConfig == nil || expectedRevision == 0 || h.RuntimeConfigRevision != expectedRevision {
			return false, conversationconfig.ErrRevisionConflict
		}
		state, err := buildExternalStateQuery(ctx, conn, nil, *h)
		if err != nil {
			return false, err
		}
		change, err := prepare(state)
		if err != nil || len(change.Records) == 0 {
			if err == nil && (change.Message != nil || change.PriorOutput != nil) {
				return false, errors.New("external message requires an execution fact")
			}
			return false, err
		}
		probe, err := convertViaJSON[externaljournal.Projection](state.Projection)
		if err != nil {
			return false, err
		}
		bodies := make([]string, len(change.Records))
		for i, record := range change.Records {
			if record.ConfigRevision != expectedRevision {
				return false, conversationconfig.ErrRevisionConflict
			}
			if err := validateExternalRecordForState(state, change, record); err != nil {
				return false, err
			}
			body, err := json.Marshal(record)
			if err != nil {
				return false, err
			}
			if _, err := probe.Apply(conversationjournal.Record{Payload: body, Location: conversationjournal.Location{Cursor: state.Cursor + conversationjournal.Cursor(i) + 1}}); err != nil {
				return false, err
			}
			bodies[i] = string(body)
		}

		now := time.Now().UTC()
		if prior := change.PriorOutput; prior != nil {
			if len(change.Records) != 1 || change.Records[0].Kind != externaljournal.GuidanceDelivered || prior.Metadata.MessageID == "" || prior.Text == "" {
				return false, errors.New("preceding assistant output requires an accepted guidance message")
			}
			if err := h.appendMessageTx(ctx, conn, entryKindMessage, agentschema.AssistantMessage(prior.Text, nil), prior.Metadata, "", now, false); err != nil {
				return false, err
			}
		}
		if change.Message != nil {
			if change.Metadata.MessageID == "" {
				return false, errors.New("external message requires a canonical ID")
			}
			if err := h.appendMessageTx(ctx, conn, entryKindMessage, change.Message, change.Metadata, "", now, true); err != nil {
				return false, err
			}
		}
		for i, record := range change.Records {
			if err := insertExternalRecordTx(ctx, conn, s.ID, record, bodies[i]); err != nil {
				return false, err
			}
			if record.CreatedAt.After(now) {
				now = record.CreatedAt
			}
		}
		h.UpdatedAt = now
		return true, nil
	})
}

func validateExternalRecordForState(state ExternalState, change ExternalTransaction, record externaljournal.Record) error {
	switch record.Kind {
	case externaljournal.GuidanceDelivered:
		if d, err := decodeJSON[externaljournal.DeliveredGuidance](record.Data); err != nil {
			return err
		} else if change.Message == nil || change.Message.Role != agentschema.User || d.MessageID != change.Metadata.MessageID {
			return errors.New("external guidance must atomically publish its exact user message")
		}
	case externaljournal.OperationAccepted:
		if a, err := decodeJSON[externaljournal.Accepted](record.Data); err != nil {
			return err
		} else if state.Config.Engine().Kind == config.RuntimeNative || !reflect.DeepEqual(a.Runtime, state.Config.Engine()) {
			return errors.New("external acceptance must match the active conversation runtime")
		} else if change.Message == nil || change.Message.Role != agentschema.User || a.InputMessageID != change.Metadata.MessageID {
			return errors.New("external acceptance must atomically publish its exact user message")
		}
	case externaljournal.OperationClosed:
		if c, err := decodeJSON[externaljournal.Closed](record.Data); err != nil {
			return err
		} else if (c.Status == externaljournal.Completed || c.MessageID != "") && (change.Message == nil || change.Message.Role != agentschema.Assistant || c.MessageID != change.Metadata.MessageID) {
			return errors.New("external completion must atomically publish its exact assistant message")
		}
	}
	return nil
}

func insertExternalRecordTx(ctx context.Context, exec sqlExecer, sessionID string, record externaljournal.Record, body string) error {
	var err error
	if body == "" {
		if body, err = encodeJSONString(record); err != nil {
			return err
		}
	}
	var entryID string
	var isVisible, isCanonical bool
	switch record.Kind {
	case externaljournal.ToolStarted:
		if started, err := decodeJSON[externaljournal.StartedTool](record.Data); err != nil {
			return err
		} else {
			entryID, isVisible = started.ExecutionID, true
		}
	case externaljournal.ToolFinished:
		if finished, err := decodeJSON[externaljournal.FinishedTool](record.Data); err != nil {
			return err
		} else {
			entryID, isCanonical = finished.ExecutionID, true
		}
	case externaljournal.OperationClosed:
		if usage, err := ExternalUsageDisplay(record); err != nil {
			return err
		} else if usage != nil {
			entryID, isVisible = usage.ID, true
		}
	}
	if _, err := insertJSONEntry(ctx, exec, entryInsert{
		SessionID: sessionID, EntryID: entryID, Kind: entryKindExternal, Role: string(record.Kind),
		RunID: record.OperationID, OperationID: record.OperationID,
		IsVisible: isVisible, IsCanonical: isCanonical, PayloadJSON: body, CreatedAt: nonZeroTime(record.CreatedAt, time.Now().UTC()),
	}, nil); err != nil {
		return err
	}
	if record.Kind == externaljournal.ToolFinished && entryID != "" {
		_, err = exec.ExecContext(ctx, `UPDATE session_entries SET overlay_json = ? WHERE session_id = ? AND kind = 'external' AND role = ? AND operation_id = ? AND entry_id = ?`,
			body, sessionID, string(externaljournal.ToolStarted), record.OperationID, entryID)
	}
	return err
}

func (s *Session) ReadExternal(ctx context.Context, read func(ExternalState) error) error {
	if read == nil {
		return errors.New("external runtime reader is required")
	}
	ctx = cmp.Or(ctx, context.Background())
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
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0), COALESCE(MAX(CASE WHEN is_canonical = 1 OR kind = 'clear' OR (kind = 'external' AND role IN (?, ?)) THEN seq ELSE 0 END), 0) FROM session_entries WHERE session_id = ?`,
		string(externaljournal.ToolFinished), string(externaljournal.ContextCheckpoint), header.ID).Scan(&maxSeq, &lastCtxSeq); err != nil {
		return ExternalState{}, err
	}
	selection, _ := header.runtimeConfigSnapshot()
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
	return proj, eachRow(ctx, q, `SELECT seq, payload_json FROM session_entries WHERE session_id = ? AND kind = 'external' AND seq > ? ORDER BY seq ASC`,
		[]any{sessionID, afterSeq}, func(rows *sql.Rows) error {
			var seq int64
			var payload string
			if err := rows.Scan(&seq, &payload); err != nil {
				return err
			}
			_, err := proj.Apply(conversationjournal.Record{Location: conversationjournal.Location{Cursor: conversationjournal.Cursor(seq)}, Payload: json.RawMessage(payload)})
			return err
		})
}

func readExternalRecordQuery(ctx context.Context, q sqlQuerier, sessionID string, locator externaljournal.Locator) (externaljournal.Record, error) {
	if locator.Cursor == 0 || locator.Index < 0 {
		return externaljournal.Record{}, errors.New("invalid external journal locator")
	}
	payload, found, err := queryScalar[string](ctx, q, `SELECT payload_json FROM session_entries WHERE session_id = ? AND seq = ? AND kind = 'external'`, sessionID, int64(locator.Cursor))
	if err != nil || !found {
		return externaljournal.Record{}, cmp.Or(err, errors.New("external journal record is missing"))
	}
	record, err := decodeJSONString[externaljournal.Record](payload)
	if err != nil {
		return externaljournal.Record{}, err
	}
	return record, record.Validate()
}

func scanExternalContextQuery(ctx context.Context, q sqlQuerier, latestReader *sql.DB, header sessionHeaderRow, currentMaxSeq int64, source ExternalContextSource, visit func(ExternalContextRecord) error) error {
	if visit == nil {
		return errors.New("external context visitor is required")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if source.incarnation != header.Incarnation || int64(source.after) != header.ClearAfterSeq || int64(source.through) > currentMaxSeq || source.after > source.through {
		return ErrContextRevisionConflict
	}
	if err := eachRow(ctx, q, `SELECT seq, kind, payload_json FROM session_entries WHERE session_id = ? AND seq > ? AND seq <= ? AND kind IN ('message', 'context_message', 'context_batch', 'external') ORDER BY seq ASC`,
		[]any{header.ID, int64(source.after), int64(source.through)}, func(rows *sql.Rows) error {
			var seq int64
			var kind, payload string
			if err := cmp.Or(ctx.Err(), rows.Scan(&seq, &kind, &payload)); err != nil {
				return err
			}
			item := ExternalContextRecord{Cursor: conversationjournal.Cursor(seq)}
			emitPublic := func(m agentschema.Message) error {
				if (m.Role != agentschema.User && m.Role != agentschema.Assistant && m.Role != agentschema.ToolRole) || (m.Content == "" && len(m.Attachments) == 0) {
					return nil
				}
				item.Message = &agentschema.Message{Role: m.Role, Content: m.Content, Attachments: m.Attachments, ToolName: m.ToolName}
				return visit(item)
			}
			switch kind {
			case entryKindMessage, entryKindContextMessage:
				if rec, err := decodeJSONString[messageEntryPayload](payload); err != nil {
					return err
				} else if !rec.SubAgent && (!rec.ContextOnly || rec.Message.Role == agentschema.ToolRole) {
					return emitPublic(rec.Message)
				}
			case entryKindContextBatch:
				batch, err := decodeJSONString[contextBatchPayload](payload)
				if err != nil {
					return err
				}
				for _, m := range batch.Messages {
					if err := emitPublic(m); err != nil {
						return err
					}
				}
			case entryKindExternal:
				record, err := decodeJSONString[externaljournal.Record](payload)
				if err != nil {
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
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (latestInc != source.incarnation || latestClear != int64(source.after))) {
			return ErrContextRevisionConflict
		}
		return err
	}
	return nil
}

func ExternalUsageDisplay(record externaljournal.Record) (*DisplayEvent, error) {
	closed, err := decodeJSON[externaljournal.Closed](record.Data)
	if err != nil || closed.Usage == nil {
		return nil, err
	}
	u := closed.Usage
	event := &DisplayEvent{
		ID: "external-usage:" + record.OperationID, Role: "token_usage", RunID: record.OperationID, AgentKind: closed.AgentKind, CreatedAt: record.CreatedAt,
		PromptTokens: u.PromptTokens, CachedPromptTokens: u.PromptTokenDetails.CachedTokens, CacheWritePromptTokens: u.PromptTokenDetails.CacheWriteTokens,
		UncachedPromptTokens: max(0, u.PromptTokens-u.PromptTokenDetails.CachedTokens), CompletionTokens: u.CompletionTokens, ReasoningTokens: u.CompletionTokensDetails.ReasoningTokens, TotalTokens: u.TotalTokens,
	}
	if u.PromptTokens > 0 {
		event.CacheHitRate = float64(event.CachedPromptTokens) / float64(u.PromptTokens)
	}
	return event, nil
}

func externalStartedDisplay(record externaljournal.Record) (DisplayEvent, error) {
	started, err := decodeJSON[externaljournal.StartedTool](record.Data)
	if err != nil {
		return DisplayEvent{}, err
	}
	event := DisplayEvent{
		ID: started.ExecutionID, Role: "tool_call", Content: started.Tool, Name: started.Tool,
		Args: string(started.Arguments), Status: "running", RunID: record.OperationID, AgentKind: started.AgentKind, CreatedAt: record.CreatedAt,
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
	res, err := decodeJSONString[struct {
		Schema       string            `json:"schema"`
		ID           string            `json:"id"`
		Status       string            `json:"status"`
		Answers      []AskAnswerResult `json:"answers,omitempty"`
		CancelReason string            `json:"cancel_reason,omitempty"`
	}](finished.Result)
	if err != nil {
		return "", err
	}
	if res.Schema != "ask.result.v1" || res.ID != ask.ID || (res.Status != AskAnswered && res.Status != AskCancelled) {
		return "", errors.New("invalid canonical external question result")
	}
	ask.Status, ask.Answers, ask.CancelReason, ask.ResolvedAt = res.Status, res.Answers, res.CancelReason, &record.CreatedAt
	return res.Status, nil
}

func (s *Session) PendingExternalAsks(ctx context.Context) ([]*AskInteraction, error) {
	var pending []*AskInteraction
	return pending, s.ReadExternal(ctx, func(state ExternalState) error {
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
}
