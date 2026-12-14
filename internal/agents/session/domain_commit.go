package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	agentcontext "denova/internal/agents/context"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

var (
	ErrDomainCommitIdentityConflict = errors.New("session domain commit identity conflict")
	ErrContextRevisionConflict      = errors.New("session context revision conflict")
)

type DomainCommitIdentity struct {
	CommandID   string `json:"command_id"`
	OperationID string `json:"operation_id"`
	Cycle       int    `json:"cycle"`
}

type ContextCursor struct {
	Revision        uint64 `json:"revision"`
	MessageCount    int    `json:"message_count"`
	ClearAfterIndex int    `json:"clear_after_index"`
}

type ContextSnapshot struct {
	EffectiveMessages []*agentschema.Message
	Cursor            ContextCursor
}

type DomainCommitIntent struct {
	Identity       DomainCommitIdentity
	Message        agentschema.Message
	Metadata       MessageMetadata
	Hash           string
	ExpectedCursor *ContextCursor
	Checkpoint     agentcanonical.CanonicalCheckpoint
}

type DomainCommitReceipt struct {
	Identity        DomainCommitIdentity `json:"identity"`
	MessageID       string               `json:"message_id"`
	Hash            string               `json:"hash"`
	ContextRevision uint64               `json:"context_revision"`
}

type ContextBatchReceipt struct {
	ContextRevision uint64
	Cursor          ContextCursor
}

func NewDomainCommitIntent(identity DomainCommitIdentity, message *agentschema.Message, metadata MessageMetadata) (DomainCommitIntent, error) {
	identity = normalizeDomainCommitIdentity(identity)
	if err := validateDomainCommitIdentity(identity); err != nil {
		return DomainCommitIntent{}, err
	}
	if validateRawMessage(0, message) != nil {
		return DomainCommitIntent{}, fmt.Errorf("domain commit message is empty")
	}
	msgCopy := *message
	metadata = sanitizeMessageMetadata(metadata)
	hash, err := domainMessageHash(msgCopy, metadata)
	if err != nil {
		return DomainCommitIntent{}, err
	}
	metadata.MessageID = deterministicDomainMessageID(identity, msgCopy.Role)
	metadata.AgentCommandID, metadata.AgentOperationID, metadata.AgentCycle = identity.CommandID, identity.OperationID, identity.Cycle
	return DomainCommitIntent{Identity: identity, Message: msgCopy, Metadata: metadata, Hash: hash}, nil
}

// WithExpectedContextCursor adds an optional CAS barrier.
func (i DomainCommitIntent) WithExpectedContextCursor(cursor ContextCursor) DomainCommitIntent {
	i.ExpectedCursor = &cursor
	return i
}

// CommitStoredDomainMessage opens an existing Session without mutating an
// active Session object's UI state and publishes one idempotent message.
func CommitStoredDomainMessage(ctx context.Context, dir, sessionID string, intent DomainCommitIntent) (DomainCommitReceipt, error) {
	ctx = defaultContext(ctx)
	if err := validateSessionID(sessionID); err != nil {
		return DomainCommitReceipt{}, err
	}
	db, err := openSessionDB(dir, false)
	if errors.Is(err, os.ErrNotExist) {
		return DomainCommitReceipt{}, fmt.Errorf("%w: %s", ErrStoredSessionNotFound, sessionID)
	}
	if err != nil {
		return DomainCommitReceipt{}, err
	}
	row, found, err := loadSessionHeader(ctx, db.reader, sessionID)
	if err != nil || !found {
		_ = db.release()
		if err != nil {
			return DomainCommitReceipt{}, err
		}
		return DomainCommitReceipt{}, fmt.Errorf("%w: %s", ErrStoredSessionNotFound, sessionID)
	}
	sess := &Session{ID: row.ID, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt, dir: db.dir, ownedDB: db}
	defer sess.Close()
	return sess.CommitDomainMessageContext(ctx, intent)
}

// CommitDomainMessage performs canonical idempotent publication.
func (s *Session) CommitDomainMessage(intent DomainCommitIntent) (DomainCommitReceipt, error) {
	return s.CommitDomainMessageContext(context.Background(), intent)
}

// CommitDomainMessageContext atomically commits one idempotent message, its
// optional interruption resolution, and any paired Agent checkpoint in one SQLite TX.
func (s *Session) CommitDomainMessageContext(ctx context.Context, intent DomainCommitIntent) (DomainCommitReceipt, error) {
	ctx = defaultContext(ctx)
	identity := normalizeDomainCommitIdentity(intent.Identity)
	if err := validateDomainCommitIdentity(identity); err != nil {
		return DomainCommitReceipt{}, err
	}
	intent.Metadata = sanitizeMessageMetadata(intent.Metadata)
	actualHash, err := domainMessageHash(intent.Message, intent.Metadata)
	if err != nil {
		return DomainCommitReceipt{}, err
	}
	if strings.TrimSpace(intent.Hash) == "" || actualHash != strings.TrimSpace(intent.Hash) {
		return DomainCommitReceipt{}, fmt.Errorf("%w: intent hash does not match message", ErrDomainCommitIdentityConflict)
	}
	var receipt DomainCommitReceipt
	err = s.withSessionWriteTx(ctx, func(conn *sql.Conn, header sessionHeaderRow) (time.Time, error) {
		if existing, _, hit, err := findDomainCommitQuery(ctx, conn, s.ID, identity, intent.Message.Role, actualHash); err != nil || hit {
			receipt = existing
			return time.Time{}, err
		}
		if intent.ExpectedCursor != nil && header.ContextRevision != intent.ExpectedCursor.Revision {
			return time.Time{}, fmt.Errorf("%w: expected=%d current=%d", ErrContextRevisionConflict, intent.ExpectedCursor.Revision, header.ContextRevision)
		}
		now, nextRev, metadata := time.Now().UTC(), header.ContextRevision+1, intent.Metadata
		metadata.MessageID = deterministicDomainMessageID(identity, intent.Message.Role)
		metadata.AgentCommandID, metadata.AgentOperationID, metadata.AgentCycle, metadata.ContextRevision =
			identity.CommandID, identity.OperationID, identity.Cycle, nextRev

		nextIntrJSON := ""
		if header.PendingInterrupt != nil {
			raw, _ := json.Marshal(header.PendingInterrupt)
			nextIntrJSON = string(raw)
		}
		if id := metadata.ResolveInterruptionID; id != "" {
			if header.PendingInterrupt == nil || header.PendingInterrupt.ID != id || header.PendingInterrupt.Status != InterruptionPending {
				return time.Time{}, fmt.Errorf("canonical output interruption %q is not pending", id)
			}
			nextIntrJSON = ""
		}

		kind := entryKindMessage
		if metadata.ContextOnly {
			kind = entryKindContextMessage
		}
		msg := intent.Message
		if err := insertMessageEntry(ctx, conn, s.ID, kind, &msg, metadata, actualHash, now); err != nil {
			return time.Time{}, err
		}
		if err := applyCanonicalCheckpointTx(ctx, conn, s.ID, intent.Checkpoint, strconv.FormatUint(nextRev, 10)); err != nil {
			return time.Time{}, err
		}
		now = clampUpdatedAt(now, header.UpdatedAt)
		if _, err := conn.ExecContext(ctx, `UPDATE sessions SET title = ?, context_revision = ?, pending_interrupt_json = ?, updated_at = ? WHERE id = ?`,
			maybeDeriveTitle(header.Title, &msg, metadata.DisplayContent), int64(nextRev), nextIntrJSON, now.UnixNano(), s.ID); err != nil {
			return time.Time{}, err
		}
		receipt = DomainCommitReceipt{Identity: identity, MessageID: metadata.MessageID, Hash: actualHash, ContextRevision: metadata.ContextRevision}
		return now, nil
	})
	return receipt, err
}

func (s *Session) ContextCursor() ContextCursor {
	db, err := s.getDB()
	if err != nil {
		return ContextCursor{}
	}
	cursor, _ := readContextCursor(context.Background(), db.reader, s.ID)
	return cursor
}

func countClearBoundary(ctx context.Context, q sqlQuerier, sessionID string, clearAfterSeq int64) (int, error) {
	if clearAfterSeq <= 0 {
		return 0, nil
	}
	return countRawMessagesRange(ctx, q, sessionID, 0, clearAfterSeq, true)
}

func readContextCursor(ctx context.Context, q sqlQuerier, sessionID string) (ContextCursor, error) {
	header, found, err := loadSessionHeader(ctx, q, sessionID)
	if err != nil || !found {
		return ContextCursor{}, err
	}
	total, err := countRawMessagesRange(ctx, q, sessionID, 0, 0, false)
	if err != nil {
		return ContextCursor{}, err
	}
	clearAfter, err := countClearBoundary(ctx, q, sessionID, header.ClearAfterSeq)
	return ContextCursor{Revision: header.ContextRevision, MessageCount: total, ClearAfterIndex: clearAfter}, err
}

// SnapshotContext captures effective messages and their shared revision consistently.
func (s *Session) SnapshotContext() (ContextSnapshot, error) {
	if s == nil {
		return ContextSnapshot{}, nil
	}
	db, err := s.getDB()
	if err != nil {
		return ContextSnapshot{}, err
	}
	return readContextSnapshot(context.Background(), db.reader, s.ID)
}

func readContextSnapshot(ctx context.Context, q sqlQuerier, sessionID string) (ContextSnapshot, error) {
	header, found, err := loadSessionHeader(ctx, q, sessionID)
	if err != nil {
		return ContextSnapshot{}, err
	}
	if !found {
		return ContextSnapshot{}, fmt.Errorf("%w: %s", ErrStoredSessionNotFound, sessionID)
	}
	effective, err := readRawMessages(ctx, q, sessionID, header.ClearAfterSeq)
	if err != nil {
		return ContextSnapshot{}, err
	}
	clearAfter, err := countClearBoundary(ctx, q, sessionID, header.ClearAfterSeq)
	if err != nil {
		return ContextSnapshot{}, err
	}
	return ContextSnapshot{
		EffectiveMessages: effective,
		Cursor:            ContextCursor{Revision: header.ContextRevision, MessageCount: clearAfter + len(effective), ClearAfterIndex: clearAfter},
	}, nil
}

// SnapshotContextForDomainCommit returns effective model-visible context and
// the effective message index of one exact canonical commit.
func (s *Session) SnapshotContextForDomainCommit(identity DomainCommitIdentity, role agentschema.RoleType, hash string) (ContextSnapshot, int, bool, error) {
	identity = normalizeDomainCommitIdentity(identity)
	if err := validateDomainCommitIdentity(identity); err != nil {
		return ContextSnapshot{}, 0, false, err
	}
	var snapshot ContextSnapshot
	var effectiveIndex int
	var foundCommit bool
	err := s.withReadTx(context.Background(), func(_ *sessionDB, tx *sql.Tx, header sessionHeaderRow) error {
		ctx := context.Background()
		var err error
		if snapshot, err = readContextSnapshot(ctx, tx, s.ID); err != nil {
			return err
		}
		h := strings.TrimSpace(hash)
		receipt, commitSeq, hit, err := findDomainCommitQuery(ctx, tx, s.ID, identity, role, h)
		if err != nil || !hit || receipt.Hash != h || commitSeq <= header.ClearAfterSeq {
			return err
		}
		if effectiveIndex, err = countRawMessagesRange(ctx, tx, s.ID, header.ClearAfterSeq, commitSeq, false); err != nil {
			return err
		}
		if effectiveIndex >= len(snapshot.EffectiveMessages) {
			return fmt.Errorf("domain commit context index is inconsistent with session history")
		}
		foundCommit = true
		return nil
	})
	return snapshot, effectiveIndex, foundCommit, err
}

// AppendContextMessagesAt atomically publishes a context-only message batch against expected.Revision.
func (s *Session) AppendContextMessagesAt(expected ContextCursor, messages ...*agentschema.Message) error {
	if len(messages) == 0 {
		return nil
	}
	return s.withSessionWriteTx(context.Background(), func(conn *sql.Conn, header sessionHeaderRow) (time.Time, error) {
		if header.ContextRevision != expected.Revision {
			return time.Time{}, fmt.Errorf("%w: expected=%d current=%d", ErrContextRevisionConflict, expected.Revision, header.ContextRevision)
		}
		ctx, now, ctxRev := context.Background(), time.Now().UTC(), header.ContextRevision
		for i, msg := range messages {
			if err := validateRawMessage(i, msg); err != nil {
				return time.Time{}, err
			}
			ctxRev++
			if err := insertMessageEntry(ctx, conn, s.ID, entryKindContextMessage, msg, MessageMetadata{ContextRevision: ctxRev}, "", now); err != nil {
				return time.Time{}, err
			}
		}
		now = clampUpdatedAt(now, header.UpdatedAt)
		_, err := conn.ExecContext(ctx, `UPDATE sessions SET context_revision = ?, updated_at = ? WHERE id = ?`, int64(ctxRev), now.UnixNano(), s.ID)
		return now, err
	})
}

// CommitContextBatch atomically publishes one UI-hidden Agent protocol batch.
func (s *Session) CommitContextBatch(
	ctx context.Context, expected ContextCursor, identity DomainCommitIdentity,
	sequence int, messages []*agentschema.Message, checkpoint agentcanonical.CanonicalCheckpoint,
) (ContextBatchReceipt, error) {
	ctx = defaultContext(ctx)
	identity = normalizeDomainCommitIdentity(identity)
	values := make([]agentschema.Message, len(messages))
	for i, msg := range messages {
		if msg == nil {
			return ContextBatchReceipt{}, fmt.Errorf("context batch message %d is nil", i)
		}
		values[i] = *msg.Clone()
	}
	candidate := contextBatchPayload{Type: entryKindContextBatch, Identity: identity, Sequence: sequence, Messages: values}
	if err := validateContextBatchPayload(candidate); err != nil {
		return ContextBatchReceipt{}, err
	}
	var receipt ContextBatchReceipt
	err := s.withSessionWriteTx(ctx, func(conn *sql.Conn, header sessionHeaderRow) (time.Time, error) {
		if existing, hit, err := findContextBatchTx(ctx, conn, s.ID, header.ClearAfterSeq, identity, sequence, values); err != nil || hit {
			receipt = existing
			return time.Time{}, err
		}
		var maxSeq sql.NullInt64
		if err := conn.QueryRowContext(ctx, `
			SELECT MAX(batch_seq) FROM session_entries
			WHERE session_id = ? AND kind = 'context_batch' AND command_id = ? AND operation_id = ? AND cycle = ?
		`, s.ID, identity.CommandID, identity.OperationID, identity.Cycle).Scan(&maxSeq); err != nil {
			return time.Time{}, err
		}
		nextSeq := 0
		if maxSeq.Valid {
			nextSeq = int(maxSeq.Int64) + 1
		}
		if sequence != nextSeq {
			return time.Time{}, fmt.Errorf("%w: context batch sequence %d is not the next sequence %d", ErrDomainCommitIdentityConflict, sequence, nextSeq)
		}
		if header.ContextRevision != expected.Revision {
			return time.Time{}, fmt.Errorf("%w: expected=%d current=%d", ErrContextRevisionConflict, expected.Revision, header.ContextRevision)
		}
		now, nextRev := time.Now().UTC(), header.ContextRevision+uint64(len(values))
		candidate.CreatedAt, candidate.ContextRevision = now, nextRev
		if err := insertContextBatchEntryTx(ctx, conn, s.ID, candidate, now); err != nil {
			return time.Time{}, err
		}
		if err := applyCanonicalCheckpointTx(ctx, conn, s.ID, checkpoint, strconv.FormatUint(nextRev, 10)); err != nil {
			return time.Time{}, err
		}
		now = clampUpdatedAt(now, header.UpdatedAt)
		if _, err := conn.ExecContext(ctx, `UPDATE sessions SET context_revision = ?, updated_at = ? WHERE id = ?`, int64(nextRev), now.UnixNano(), s.ID); err != nil {
			return time.Time{}, err
		}
		cursor, err := readContextCursor(ctx, conn, s.ID)
		if err != nil {
			return time.Time{}, err
		}
		receipt = ContextBatchReceipt{ContextRevision: nextRev, Cursor: cursor}
		return now, nil
	})
	return receipt, err
}

func findContextBatchTx(ctx context.Context, q sqlQuerier, sessionID string, clearAfterSeq int64, identity DomainCommitIdentity, sequence int, messages []agentschema.Message) (ContextBatchReceipt, bool, error) {
	var seq, ctxRev int64
	var payloadJSON string
	err := q.QueryRowContext(ctx, `
		SELECT seq, context_revision, payload_json FROM session_entries
		WHERE session_id = ? AND kind = 'context_batch' AND command_id = ? AND operation_id = ? AND cycle = ? AND batch_seq = ?
		ORDER BY seq DESC LIMIT 1
	`, sessionID, identity.CommandID, identity.OperationID, identity.Cycle, sequence).Scan(&seq, &ctxRev, &payloadJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return ContextBatchReceipt{}, false, nil
	}
	if err != nil {
		return ContextBatchReceipt{}, false, err
	}
	var stored contextBatchPayload
	if err := json.Unmarshal([]byte(payloadJSON), &stored); err != nil {
		return ContextBatchReceipt{}, false, fmt.Errorf("decode context batch sequence %d: %w", sequence, err)
	}
	leftJSON, err := json.Marshal(stored.Messages)
	if err != nil {
		return ContextBatchReceipt{}, false, err
	}
	rightJSON, err := json.Marshal(messages)
	if err != nil {
		return ContextBatchReceipt{}, false, err
	}
	if !bytes.Equal(leftJSON, rightJSON) {
		return ContextBatchReceipt{}, false, fmt.Errorf("%w: context batch identity was reused with different content", ErrDomainCommitIdentityConflict)
	}
	total, err := countRawMessagesRange(ctx, q, sessionID, 0, seq, true)
	if err != nil {
		return ContextBatchReceipt{}, false, err
	}
	clearAfter, err := countClearBoundary(ctx, q, sessionID, min(seq, clearAfterSeq))
	return ContextBatchReceipt{
		ContextRevision: uint64(ctxRev),
		Cursor:          ContextCursor{Revision: uint64(ctxRev), MessageCount: total, ClearAfterIndex: clearAfter},
	}, err == nil, err
}

func validateContextBatchPayload(batch contextBatchPayload) error {
	if err := validateDomainCommitIdentity(normalizeDomainCommitIdentity(batch.Identity)); err != nil {
		return err
	}
	if batch.Sequence < 0 || len(batch.Messages) == 0 {
		return fmt.Errorf("invalid Agent context batch")
	}
	messages := make([]*agentschema.Message, len(batch.Messages))
	for i := range batch.Messages {
		if m := &batch.Messages[i]; m.Role == "" || m.Role == agentschema.System {
			return fmt.Errorf("context batch message %d has invalid role %q", i, m.Role)
		} else {
			messages[i] = m.Clone()
		}
	}
	if err := agentcanonical.ValidateContextCommitMessages(messages); err != nil {
		return fmt.Errorf("invalid Agent context batch messages: %w", err)
	}
	return nil
}

func findDomainCommitQuery(ctx context.Context, q sqlQuerier, sessionID string, identity DomainCommitIdentity, role agentschema.RoleType, hash string) (DomainCommitReceipt, int64, bool, error) {
	wantedID := deterministicDomainMessageID(identity, role)
	var out DomainCommitReceipt
	var outSeq int64
	var hit bool
	err := eachRow(ctx, q, `
		SELECT seq, entry_id, role, operation_id, cycle, commit_hash, context_revision, payload_json
		FROM session_entries WHERE session_id = ? AND command_id = ? AND kind IN ('message', 'context_message') ORDER BY seq DESC
	`, []any{sessionID, identity.CommandID}, func(rows *sql.Rows) error {
		var seq, ctxRev int64
		var entryID, rowRole, opID, cHash, payload string
		var cycle int
		if err := rows.Scan(&seq, &entryID, &rowRole, &opID, &cycle, &cHash, &ctxRev, &payload); err != nil {
			return err
		}
		if opID != identity.OperationID || cycle != identity.Cycle {
			return fmt.Errorf("%w: command_id=%q operation_id=%q cycle=%d", ErrDomainCommitIdentityConflict, identity.CommandID, identity.OperationID, identity.Cycle)
		}
		if agentschema.RoleType(rowRole) != role || entryID != wantedID {
			return nil
		}
		if cHash == "" {
			var rec messageEntryPayload
			if err := json.Unmarshal([]byte(payload), &rec); err != nil {
				return err
			}
			var err error
			if cHash, err = domainMessageHash(rec.Message, rec.MessageMetadata); err != nil {
				return err
			}
		}
		if cHash != hash {
			return fmt.Errorf("%w: command_id=%q operation_id=%q cycle=%d", ErrDomainCommitIdentityConflict, identity.CommandID, identity.OperationID, identity.Cycle)
		}
		out, outSeq, hit = DomainCommitReceipt{Identity: identity, MessageID: entryID, Hash: cHash, ContextRevision: uint64(ctxRev)}, seq, true
		return errStopScan
	})
	return out, outSeq, hit, err
}

func normalizeDomainCommitIdentity(id DomainCommitIdentity) DomainCommitIdentity {
	id.CommandID, id.OperationID = strings.TrimSpace(id.CommandID), strings.TrimSpace(id.OperationID)
	return id
}

func validateDomainCommitIdentity(id DomainCommitIdentity) error {
	if id.CommandID == "" || id.OperationID == "" || id.Cycle <= 0 {
		return fmt.Errorf("%w: command_id, operation_id, and positive cycle are required", ErrDomainCommitIdentityConflict)
	}
	return nil
}

type hashedMessageMetadata struct {
	RunID                 string                       `json:"run_id,omitempty"`
	AgentKind             string                       `json:"agent_kind,omitempty"`
	AgentName             string                       `json:"agent_name,omitempty"`
	RootAgentName         string                       `json:"root_agent_name,omitempty"`
	RunPath               []string                     `json:"run_path,omitempty"`
	SubAgent              bool                         `json:"subagent,omitempty"`
	SubAgentSessionID     string                       `json:"subagent_session_id,omitempty"`
	SubAgentType          string                       `json:"subagent_type,omitempty"`
	UserReferences        []agentcontext.UserReference `json:"user_references,omitempty"`
	DisplayContent        string                       `json:"display_content,omitempty"`
	ContextOnly           bool                         `json:"context_only,omitempty"`
	ResolveInterruptionID string                       `json:"resolve_interruption_id,omitempty"`
}

func domainMessageHash(message agentschema.Message, metadata MessageMetadata) (string, error) {
	m := sanitizeMessageMetadata(metadata)
	data, err := json.Marshal(struct {
		Message  agentschema.Message   `json:"message"`
		Metadata hashedMessageMetadata `json:"metadata"`
	}{
		Message: message,
		Metadata: hashedMessageMetadata{
			RunID: m.RunID, AgentKind: m.AgentKind, AgentName: m.AgentName, RootAgentName: m.RootAgentName,
			RunPath: m.RunPath, SubAgent: m.SubAgent, SubAgentSessionID: m.SubAgentSessionID, SubAgentType: m.SubAgentType,
			UserReferences: m.UserReferences, DisplayContent: m.DisplayContent, ContextOnly: m.ContextOnly, ResolveInterruptionID: m.ResolveInterruptionID,
		},
	})
	if err != nil {
		return "", fmt.Errorf("hash domain message: %w", err)
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func deterministicDomainMessageID(id DomainCommitIdentity, role agentschema.RoleType) string {
	sum := sha256.Sum256([]byte(id.CommandID + "\x00" + id.OperationID + "\x00" + fmt.Sprint(id.Cycle) + "\x00" + string(role)))
	return "agent-message-" + hex.EncodeToString(sum[:16])
}
