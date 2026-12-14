package session

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

type ContextBatchReceipt struct {
	ContextRevision uint64
	Cursor          ContextCursor
}

// CommitContextBatch atomically publishes one UI-hidden Agent protocol batch.
// Exact retries return the original receipt; reusing a cycle sequence with
// different content fails closed.
func (s *Session) CommitContextBatch(
	ctx context.Context,
	expected ContextCursor,
	identity DomainCommitIdentity,
	sequence int,
	messages []*agentschema.Message,
	checkpoint agentcanonical.CanonicalCheckpoint,
) (ContextBatchReceipt, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	identity = normalizeDomainCommitIdentity(identity)
	values := make([]agentschema.Message, len(messages))
	for index, message := range messages {
		if message == nil {
			return ContextBatchReceipt{}, fmt.Errorf("context batch message %d is nil", index)
		}
		values[index] = *message.Clone()
	}
	candidate := contextBatchPayload{
		Type:     entryKindContextBatch,
		Identity: identity,
		Sequence: sequence,
		Messages: values,
	}
	if err := validateContextBatchPayload(candidate); err != nil {
		return ContextBatchReceipt{}, err
	}
	db, err := s.getDB()
	if err != nil {
		return ContextBatchReceipt{}, err
	}

	var (
		receipt   ContextBatchReceipt
		updatedAt time.Time
	)
	err = db.withWriteTx(ctx, func(conn *sql.Conn) error {
		header, found, err := loadSessionHeader(ctx, conn, s.ID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: %s", ErrStoredSessionNotFound, s.ID)
		}
		existing, hit, err := findContextBatchTx(ctx, conn, s.ID, identity, sequence, values)
		if err != nil || hit {
			receipt = existing
			return err
		}
		nextSeq, err := nextContextBatchSequenceTx(ctx, conn, s.ID, identity)
		if err != nil {
			return err
		}
		if sequence != nextSeq {
			return fmt.Errorf("%w: context batch sequence %d is not the next sequence %d",
				ErrDomainCommitIdentityConflict, sequence, nextSeq)
		}
		if header.ContextRevision != expected.Revision {
			return fmt.Errorf("%w: expected=%d current=%d", ErrContextRevisionConflict, expected.Revision, header.ContextRevision)
		}
		now := time.Now().UTC()
		nextRev := header.ContextRevision + uint64(len(values))
		candidate.CreatedAt = now
		candidate.ContextRevision = nextRev
		raw, err := json.Marshal(candidate)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `
			INSERT INTO session_entries (
				session_id, entry_id, kind, role, run_id, command_id, operation_id, cycle,
				commit_hash, batch_seq, context_revision, is_visible, is_canonical,
				search_text, payload_json, overlay_json, created_at
			) VALUES (?, '', ?, '', '', ?, ?, ?, '', ?, ?, 0, 1, '', ?, '', ?)
		`,
			s.ID, entryKindContextBatch, identity.CommandID, identity.OperationID, identity.Cycle,
			sequence, int64(nextRev), string(raw), now.UnixNano(),
		); err != nil {
			return err
		}
		if err := applyCanonicalCheckpointTx(ctx, conn, s.ID, checkpoint, strconv.FormatUint(nextRev, 10)); err != nil {
			return err
		}
		if now.Before(header.UpdatedAt) {
			now = header.UpdatedAt
		}
		if _, err := conn.ExecContext(ctx,
			`UPDATE sessions SET context_revision = ?, updated_at = ? WHERE id = ?`,
			int64(nextRev), now.UnixNano(), s.ID,
		); err != nil {
			return err
		}
		cursor, err := readContextCursor(ctx, conn, s.ID)
		if err != nil {
			return err
		}
		updatedAt = now
		receipt = ContextBatchReceipt{ContextRevision: nextRev, Cursor: cursor}
		return nil
	})
	if err != nil {
		return ContextBatchReceipt{}, err
	}
	if !updatedAt.IsZero() {
		s.syncTimestamps(time.Time{}, updatedAt)
	}
	return receipt, nil
}

func nextContextBatchSequenceTx(ctx context.Context, q sqlQuerier, sessionID string, identity DomainCommitIdentity) (int, error) {
	var maxSeq sql.NullInt64
	err := q.QueryRowContext(ctx, `
		SELECT MAX(batch_seq)
		FROM session_entries
		WHERE session_id = ? AND kind = 'context_batch'
		  AND command_id = ? AND operation_id = ? AND cycle = ?
	`, sessionID, identity.CommandID, identity.OperationID, identity.Cycle).Scan(&maxSeq)
	if err != nil {
		return 0, err
	}
	if !maxSeq.Valid {
		return 0, nil
	}
	return int(maxSeq.Int64) + 1, nil
}

func findContextBatchTx(
	ctx context.Context,
	q sqlQuerier,
	sessionID string,
	identity DomainCommitIdentity,
	sequence int,
	messages []agentschema.Message,
) (ContextBatchReceipt, bool, error) {
	var (
		seq         int64
		ctxRev      int64
		payloadJSON string
	)
	err := q.QueryRowContext(ctx, `
		SELECT seq, context_revision, payload_json
		FROM session_entries
		WHERE session_id = ? AND kind = 'context_batch'
		  AND command_id = ? AND operation_id = ? AND cycle = ? AND batch_seq = ?
		ORDER BY seq DESC LIMIT 1
	`, sessionID, identity.CommandID, identity.OperationID, identity.Cycle, sequence).Scan(&seq, &ctxRev, &payloadJSON)
	if err == sql.ErrNoRows {
		return ContextBatchReceipt{}, false, nil
	}
	if err != nil {
		return ContextBatchReceipt{}, false, err
	}
	var stored contextBatchPayload
	if err := json.Unmarshal([]byte(payloadJSON), &stored); err != nil {
		return ContextBatchReceipt{}, false, fmt.Errorf("decode context batch sequence %d: %w", sequence, err)
	}
	equal, err := contextBatchMessagesEqual(stored.Messages, messages)
	if err != nil {
		return ContextBatchReceipt{}, false, err
	}
	if !equal {
		return ContextBatchReceipt{}, false, fmt.Errorf("%w: context batch identity was reused with different content", ErrDomainCommitIdentityConflict)
	}
	header, _, err := loadSessionHeader(ctx, q, sessionID)
	if err != nil {
		return ContextBatchReceipt{}, false, err
	}
	// Recompute result cursor at the time of that batch (entries <= seq).
	rows, err := q.QueryContext(ctx, `
		SELECT seq, kind, payload_json
		FROM session_entries
		WHERE session_id = ? AND seq <= ? AND kind IN ('message', 'context_message', 'context_batch')
		ORDER BY seq ASC
	`, sessionID, seq)
	if err != nil {
		return ContextBatchReceipt{}, false, err
	}
	defer rows.Close()
	total, clearAfter := 0, 0
	for rows.Next() {
		var rSeq int64
		var kind, raw string
		if err := rows.Scan(&rSeq, &kind, &raw); err != nil {
			return ContextBatchReceipt{}, false, err
		}
		n := 1
		if kind == entryKindContextBatch {
			var b contextBatchPayload
			if err := json.Unmarshal([]byte(raw), &b); err != nil {
				return ContextBatchReceipt{}, false, err
			}
			n = len(b.Messages)
		}
		total += n
		if header.ClearAfterSeq > 0 && rSeq <= header.ClearAfterSeq {
			clearAfter += n
		}
	}
	if err := rows.Err(); err != nil {
		return ContextBatchReceipt{}, false, err
	}
	return ContextBatchReceipt{
		ContextRevision: uint64(ctxRev),
		Cursor: ContextCursor{
			Revision:        uint64(ctxRev),
			MessageCount:    total,
			ClearAfterIndex: clearAfter,
		},
	}, true, nil
}

func validateContextBatchPayload(batch contextBatchPayload) error {
	if err := validateDomainCommitIdentity(normalizeDomainCommitIdentity(batch.Identity)); err != nil {
		return err
	}
	if batch.Sequence < 0 || len(batch.Messages) == 0 {
		return fmt.Errorf("invalid Agent context batch")
	}
	messages := make([]*agentschema.Message, len(batch.Messages))
	for index := range batch.Messages {
		message := &batch.Messages[index]
		if message.Role == "" || message.Role == agentschema.System {
			return fmt.Errorf("context batch message %d has invalid role %q", index, message.Role)
		}
		messages[index] = message.Clone()
	}
	if err := agentcanonical.ValidateContextCommitMessages(messages); err != nil {
		return fmt.Errorf("invalid Agent context batch messages: %w", err)
	}
	return nil
}

func contextBatchMessagesEqual(left, right []agentschema.Message) (bool, error) {
	leftJSON, err := json.Marshal(left)
	if err != nil {
		return false, fmt.Errorf("encode stored context batch messages: %w", err)
	}
	rightJSON, err := json.Marshal(right)
	if err != nil {
		return false, fmt.Errorf("encode candidate context batch messages: %w", err)
	}
	return bytes.Equal(leftJSON, rightJSON), nil
}
