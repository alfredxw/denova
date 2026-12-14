package session

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"

	externaljournal "denova/internal/agents/runtime/external/journal"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

// CanonicalHistoryHead identifies the append-only canonical lane for this session.
func (s *Session) CanonicalHistoryHead(ctx context.Context) (agentcanonical.CanonicalHistoryHead, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return agentcanonical.CanonicalHistoryHead{}, err
	}
	db, err := s.getDB()
	if err != nil {
		return agentcanonical.CanonicalHistoryHead{}, err
	}
	header, found, err := loadSessionHeader(ctx, db.reader, s.ID)
	if err != nil {
		return agentcanonical.CanonicalHistoryHead{}, err
	}
	if !found {
		return agentcanonical.CanonicalHistoryHead{}, fmt.Errorf("%w: %s", ErrStoredSessionNotFound, s.ID)
	}
	return agentcanonical.CanonicalHistoryHead{
		Identity: fmt.Sprintf("%s/%s/%d", header.ID, header.Incarnation, header.ClearAfterSeq),
		Revision: strconv.FormatUint(header.ContextRevision, 10),
	}, nil
}

// ReadCanonicalMessages returns all model-visible messages after any clear boundary.
func (s *Session) ReadCanonicalMessages(ctx context.Context) ([]*agentschema.Message, error) {
	messages := make([]*agentschema.Message, 0)
	err := s.VisitCanonicalMessages(ctx, func(message *agentschema.Message) error {
		messages = append(messages, message)
		return nil
	})
	return messages, err
}

// VisitCanonicalMessages streams model-visible messages after any clear boundary
// using the single unified canonical decoder shared by recovery and branching.
func (s *Session) VisitCanonicalMessages(ctx context.Context, visit func(*agentschema.Message) error) error {
	if s == nil {
		return fmt.Errorf("session is nil")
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
	header, found, err := loadSessionHeader(ctx, db.reader, s.ID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: %s", ErrStoredSessionNotFound, s.ID)
	}
	return visitCanonicalMessagesQuery(ctx, db.reader, s.ID, header.ClearAfterSeq, 0, visit)
}

// visitCanonicalMessagesQuery is the sole authoritative canonical transcript
// decoder for SQLite-backed sessions (used by Native recovery, ReadCanonicalWindow,
// and Store.Branch). When throughSeq > 0, scanning stops at throughSeq inclusive.
func visitCanonicalMessagesQuery(
	ctx context.Context,
	q sqlQuerier,
	sessionID string,
	afterSeq int64,
	throughSeq int64,
	visit func(*agentschema.Message) error,
) error {
	query := `
		SELECT kind, payload_json
		FROM session_entries
		WHERE session_id = ? AND seq > ? AND (is_canonical = 1 OR kind = 'external')
	`
	args := []any{sessionID, afterSeq}
	if throughSeq > 0 {
		query += ` AND seq <= ?`
		args = append(args, throughSeq)
	}
	query += ` ORDER BY seq ASC`

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	starts := make(map[string]externaljournal.StartedTool)
	for rows.Next() {
		var kind, payloadJSON string
		if err := rows.Scan(&kind, &payloadJSON); err != nil {
			return err
		}
		switch kind {
		case entryKindMessage, entryKindContextMessage:
			var rec messageEntryPayload
			if err := json.Unmarshal([]byte(payloadJSON), &rec); err != nil {
				return fmt.Errorf("decode canonical message: %w", err)
			}
			msg := rec.Message
			if err := visit(&msg); err != nil {
				return err
			}
		case entryKindContextBatch:
			var batch contextBatchPayload
			if err := json.Unmarshal([]byte(payloadJSON), &batch); err != nil {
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
			if err := json.Unmarshal([]byte(payloadJSON), &ext); err != nil {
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
					ID:   id,
					Type: "function",
					Function: agentschema.FunctionCall{
						Name:      started.Tool,
						Arguments: string(started.Arguments),
					},
				}})
				result := agentschema.TextToolResult(finished.Result)
				if !finished.Success {
					result = agenttool.ToolErrorResult(finished.Result, finished.Result)
				}
				if finished.Receipt != nil {
					result.Attachments = finished.Receipt.Attachments
					result.Artifacts = finished.Receipt.Artifacts
				}
				if err := visit(call); err != nil {
					return err
				}
				if err := visit(agentschema.ToolMessage(result, id, agentschema.WithToolName(started.Tool))); err != nil {
					return err
				}
			}
		}
	}
	return rows.Err()
}

// ReadCanonicalWindow returns selected spans from the canonical transcript in
// CanonicalContextStateOrder, validating total message count and archive bounds.
func (s *Session) ReadCanonicalWindow(ctx context.Context, count int, archive *agenthistory.HistoryArchive) ([]*agentschema.Message, error) {
	if s == nil {
		return nil, fmt.Errorf("session is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	all, err := s.ReadCanonicalMessages(ctx)
	if err != nil {
		return nil, err
	}
	ordered := agentcanonical.CanonicalContextStateOrder(all)
	if len(ordered) != count {
		return nil, fmt.Errorf("%w: canonical window count changed (%d != %d)", agentcanonical.ErrInvalidCanonicalMessages, len(ordered), count)
	}
	if count == 0 && archive == nil {
		return []*agentschema.Message{}, nil
	}
	if archive == nil {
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
