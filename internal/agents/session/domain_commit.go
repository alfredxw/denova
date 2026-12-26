package session

import (
	"cmp"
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

type (
	DomainCommitIdentity struct {
		CommandID   string `json:"command_id"`
		OperationID string `json:"operation_id"`
		Cycle       int    `json:"cycle"`
	}
	ContextCursor struct {
		Revision        uint64 `json:"revision"`
		MessageCount    int    `json:"message_count"`
		ClearAfterIndex int    `json:"clear_after_index"`
	}
	ContextSnapshot struct {
		EffectiveMessages []*agentschema.Message
		Cursor            ContextCursor
	}
	DomainCommitIntent struct {
		Identity       DomainCommitIdentity
		Message        agentschema.Message
		Metadata       MessageMetadata
		Hash           string
		ExpectedCursor *ContextCursor
		Checkpoint     agentcanonical.CanonicalCheckpoint
	}
	DomainCommitReceipt struct {
		Identity        DomainCommitIdentity `json:"identity"`
		MessageID       string               `json:"message_id"`
		Hash            string               `json:"hash"`
		ContextRevision uint64               `json:"context_revision"`
	}
	ContextBatchReceipt struct {
		ContextRevision uint64
		Cursor          ContextCursor
	}
)

func normalizeAndValidateIdentity(id DomainCommitIdentity) (DomainCommitIdentity, error) {
	id.CommandID, id.OperationID = strings.TrimSpace(id.CommandID), strings.TrimSpace(id.OperationID)
	if id.CommandID == "" || id.OperationID == "" || id.Cycle <= 0 {
		return id, fmt.Errorf("%w: command_id, operation_id, and positive cycle are required", ErrDomainCommitIdentityConflict)
	}
	return id, nil
}

func NewDomainCommitIntent(identity DomainCommitIdentity, message *agentschema.Message, metadata MessageMetadata) (DomainCommitIntent, error) {
	identity, err := normalizeAndValidateIdentity(identity)
	if err != nil {
		return DomainCommitIntent{}, err
	}
	if validateRawMessage(0, message) != nil {
		return DomainCommitIntent{}, fmt.Errorf("domain commit message is empty")
	}
	msgCopy, metadata := *message, sanitizeMessageMetadata(metadata)
	hash, err := domainMessageHash(msgCopy, metadata)
	if err != nil {
		return DomainCommitIntent{}, err
	}
	metadata.MessageID, metadata.AgentCommandID, metadata.AgentOperationID, metadata.AgentCycle = deterministicDomainMessageID(identity, msgCopy.Role), identity.CommandID, identity.OperationID, identity.Cycle
	return DomainCommitIntent{Identity: identity, Message: msgCopy, Metadata: metadata, Hash: hash}, nil
}

func (i DomainCommitIntent) WithExpectedContextCursor(cursor ContextCursor) DomainCommitIntent {
	i.ExpectedCursor = &cursor
	return i
}

func CommitStoredDomainMessage(ctx context.Context, dir, sessionID string, intent DomainCommitIntent) (DomainCommitReceipt, error) {
	ctx = cmp.Or(ctx, context.Background())
	if err := validateSessionID(sessionID); err != nil {
		return DomainCommitReceipt{}, err
	}
	db, err := openSessionDB(dir, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DomainCommitReceipt{}, fmt.Errorf("%w: %s", ErrStoredSessionNotFound, sessionID)
		}
		return DomainCommitReceipt{}, err
	}
	sess := &Session{ID: sessionID, dir: db.dir, ownedDB: db}
	defer sess.Close()
	return sess.CommitDomainMessageContext(ctx, intent)
}

func (s *Session) CommitDomainMessage(intent DomainCommitIntent) (DomainCommitReceipt, error) {
	return s.CommitDomainMessageContext(context.Background(), intent)
}

func (s *Session) CommitDomainMessageContext(ctx context.Context, intent DomainCommitIntent) (receipt DomainCommitReceipt, err error) {
	ctx = cmp.Or(ctx, context.Background())
	identity, err := normalizeAndValidateIdentity(intent.Identity)
	if err != nil {
		return
	}
	intent.Metadata = sanitizeMessageMetadata(intent.Metadata)
	actualHash, err := domainMessageHash(intent.Message, intent.Metadata)
	if err != nil {
		return
	}
	if strings.TrimSpace(intent.Hash) == "" || actualHash != strings.TrimSpace(intent.Hash) {
		return receipt, fmt.Errorf("%w: intent hash does not match message", ErrDomainCommitIdentityConflict)
	}
	db, err := s.getDB()
	if err != nil {
		return receipt, err
	}
	return receipt, s.withSessionWriteTx(ctx, func(conn *sql.Conn, h *sessionHeaderRow) (bool, error) {
		if existing, _, hit, err := findDomainCommitQuery(ctx, conn, s.ID, identity, intent.Message.Role, actualHash); err != nil || hit {
			receipt = existing
			return false, err
		}
		if intent.ExpectedCursor != nil && h.ContextRevision != intent.ExpectedCursor.Revision {
			return false, revisionConflictErr(intent.ExpectedCursor.Revision, h.ContextRevision)
		}
		now, meta := time.Now().UTC(), intent.Metadata
		meta.MessageID, meta.AgentCommandID, meta.AgentOperationID, meta.AgentCycle = deterministicDomainMessageID(identity, intent.Message.Role), identity.CommandID, identity.OperationID, identity.Cycle
		if meta.ResolveInterruptionID != "" {
			if h.PendingInterrupt == nil || h.PendingInterrupt.ID != meta.ResolveInterruptionID || h.PendingInterrupt.Status != InterruptionPending {
				return false, fmt.Errorf("canonical output interruption %q is not pending", meta.ResolveInterruptionID)
			}
			h.PendingInterrupt = nil
		}
		kind, msg := entryKindMessage, intent.Message
		if meta.ContextOnly {
			kind = entryKindContextMessage
		}
		if err := h.appendMessageTx(ctx, conn, kind, &msg, meta, actualHash, now, true); err != nil {
			return false, err
		}
		if err := applyCanonicalCheckpointTx(ctx, db, conn, s.ID, intent.Checkpoint, strconv.FormatUint(h.ContextRevision, 10)); err != nil {
			return false, err
		}
		h.UpdatedAt = now
		receipt = DomainCommitReceipt{Identity: identity, MessageID: meta.MessageID, Hash: actualHash, ContextRevision: h.ContextRevision}
		return true, nil
	})
}

func (s *Session) ContextCursor() ContextCursor {
	ctx := context.Background()
	if db, h, err := s.withReadHeader(ctx); err == nil {
		cursor, _ := readContextCursorForHeader(ctx, db.reader, h)
		return cursor
	}
	return ContextCursor{}
}

func countClearBoundary(ctx context.Context, q sqlQuerier, sessionID string, clearAfterSeq int64) (int, error) {
	if clearAfterSeq <= 0 {
		return 0, nil
	}
	return countRawMessagesRange(ctx, q, sessionID, 0, clearAfterSeq, true)
}

func readContextCursorForHeader(ctx context.Context, q sqlQuerier, h sessionHeaderRow) (ContextCursor, error) {
	total, err := countRawMessagesRange(ctx, q, h.ID, 0, 0, false)
	if err != nil {
		return ContextCursor{}, err
	}
	clearAfter, err := countClearBoundary(ctx, q, h.ID, h.ClearAfterSeq)
	return ContextCursor{Revision: h.ContextRevision, MessageCount: total, ClearAfterIndex: clearAfter}, err
}

func (s *Session) SnapshotContext() (snap ContextSnapshot, err error) {
	if s == nil {
		return
	}
	return snap, s.withReadTx(context.Background(), func(_ *sessionDB, tx *sql.Tx, h sessionHeaderRow) error {
		snap, err = readContextSnapshot(context.Background(), tx, h)
		return err
	})
}

func readContextSnapshot(ctx context.Context, q sqlQuerier, h sessionHeaderRow) (ContextSnapshot, error) {
	effective, err := readSessionMessages(ctx, q, h.ID, h.ClearAfterSeq, false)
	if err != nil {
		return ContextSnapshot{}, err
	}
	clearAfter, err := countClearBoundary(ctx, q, h.ID, h.ClearAfterSeq)
	return ContextSnapshot{EffectiveMessages: effective, Cursor: ContextCursor{Revision: h.ContextRevision, MessageCount: clearAfter + len(effective), ClearAfterIndex: clearAfter}}, err
}

func (s *Session) SnapshotContextForDomainCommit(identity DomainCommitIdentity, role agentschema.RoleType, hash string) (snapshot ContextSnapshot, effectiveIndex int, foundCommit bool, err error) {
	if identity, err = normalizeAndValidateIdentity(identity); err != nil {
		return
	}
	return snapshot, effectiveIndex, foundCommit, s.withReadTx(context.Background(), func(_ *sessionDB, tx *sql.Tx, h sessionHeaderRow) error {
		ctx, targetHash := context.Background(), strings.TrimSpace(hash)
		if snapshot, err = readContextSnapshot(ctx, tx, h); err != nil {
			return err
		}
		receipt, commitSeq, hit, err := findDomainCommitQuery(ctx, tx, s.ID, identity, role, targetHash)
		if err != nil || !hit || receipt.Hash != targetHash || commitSeq <= h.ClearAfterSeq {
			return err
		}
		if effectiveIndex, err = countRawMessagesRange(ctx, tx, s.ID, h.ClearAfterSeq, commitSeq, false); err != nil {
			return err
		}
		if effectiveIndex >= len(snapshot.EffectiveMessages) {
			return fmt.Errorf("domain commit context index is inconsistent with session history")
		}
		foundCommit = true
		return nil
	})
}

func (s *Session) AppendContextMessagesAt(expected ContextCursor, messages ...*agentschema.Message) error {
	if len(messages) == 0 {
		return nil
	}
	rev := expected.Revision
	return s.appendMessages(context.Background(), messages, make([]MessageMetadata, len(messages)), entryKindContextMessage, &rev)
}

func (s *Session) CommitContextBatch(ctx context.Context, expected ContextCursor, identity DomainCommitIdentity, sequence int, messages []*agentschema.Message, checkpoint agentcanonical.CanonicalCheckpoint) (receipt ContextBatchReceipt, err error) {
	ctx = cmp.Or(ctx, context.Background())
	if identity, err = normalizeAndValidateIdentity(identity); err != nil {
		return
	}
	if sequence < 0 || len(messages) == 0 {
		return receipt, fmt.Errorf("invalid Agent context batch")
	}
	values, clones := make([]agentschema.Message, len(messages)), make([]*agentschema.Message, len(messages))
	for i, msg := range messages {
		if msg == nil || msg.Role == "" || msg.Role == agentschema.System {
			return receipt, fmt.Errorf("context batch message %d is invalid", i)
		}
		clones[i] = msg.Clone()
		values[i] = *clones[i]
	}
	if err = agentcanonical.ValidateContextCommitMessages(clones); err != nil {
		return receipt, fmt.Errorf("invalid Agent context batch messages: %w", err)
	}
	db, err := s.getDB()
	if err != nil {
		return receipt, err
	}
	return receipt, s.withSessionWriteTx(ctx, func(conn *sql.Conn, h *sessionHeaderRow) (bool, error) {
		if existing, hit, err := findContextBatchTx(ctx, conn, s.ID, h.ClearAfterSeq, identity, sequence, values); err != nil || hit {
			receipt = existing
			return false, err
		}
		maxSeq, _, err := queryScalar[int](ctx, conn, `SELECT COALESCE(MAX(batch_seq), -1) FROM session_entries WHERE session_id = ? AND kind = 'context_batch' AND command_id = ? AND operation_id = ? AND cycle = ?`,
			s.ID, identity.CommandID, identity.OperationID, identity.Cycle)
		if err != nil {
			return false, err
		}
		if sequence != maxSeq+1 {
			return false, fmt.Errorf("%w: context batch sequence %d is not the next sequence %d", ErrDomainCommitIdentityConflict, sequence, maxSeq+1)
		}
		if h.ContextRevision != expected.Revision {
			return false, revisionConflictErr(expected.Revision, h.ContextRevision)
		}
		now, nextRev := time.Now().UTC(), h.ContextRevision+uint64(len(values))
		seq, err := insertContextBatchEntryTx(ctx, conn, s.ID, contextBatchPayload{Identity: identity, Sequence: sequence, Messages: values, ContextRevision: nextRev, CreatedAt: now}, now)
		if err != nil {
			return false, err
		}
		if seq > h.LastContextSeq {
			h.LastContextSeq = seq
		}
		if err := applyCanonicalCheckpointTx(ctx, db, conn, s.ID, checkpoint, strconv.FormatUint(nextRev, 10)); err != nil {
			return false, err
		}
		h.ContextRevision, h.UpdatedAt = nextRev, now
		cursor, err := readContextCursorForHeader(ctx, conn, *h)
		receipt = ContextBatchReceipt{ContextRevision: nextRev, Cursor: cursor}
		return true, err
	})
}

func findContextBatchTx(ctx context.Context, q sqlQuerier, sessionID string, clearAfterSeq int64, identity DomainCommitIdentity, sequence int, messages []agentschema.Message) (ContextBatchReceipt, bool, error) {
	var seq, ctxRev int64
	var payloadJSON string
	if err := q.QueryRowContext(ctx, `SELECT seq, context_revision, payload_json FROM session_entries WHERE session_id = ? AND kind = 'context_batch' AND command_id = ? AND operation_id = ? AND cycle = ? AND batch_seq = ? ORDER BY seq DESC LIMIT 1`,
		sessionID, identity.CommandID, identity.OperationID, identity.Cycle, sequence).Scan(&seq, &ctxRev, &payloadJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ContextBatchReceipt{}, false, nil
		}
		return ContextBatchReceipt{}, false, err
	}
	stored, err := decodeJSONString[contextBatchPayload](payloadJSON)
	if err != nil {
		return ContextBatchReceipt{}, false, fmt.Errorf("decode context batch sequence %d: %w", sequence, err)
	}
	left, err1 := encodeJSONString(stored.Messages)
	right, err2 := encodeJSONString(messages)
	if err := errors.Join(err1, err2); err != nil {
		return ContextBatchReceipt{}, false, err
	}
	if left != right {
		return ContextBatchReceipt{}, false, fmt.Errorf("%w: context batch identity was reused with different content", ErrDomainCommitIdentityConflict)
	}
	total, err := countRawMessagesRange(ctx, q, sessionID, 0, seq, true)
	if err != nil {
		return ContextBatchReceipt{}, false, err
	}
	clearAfter, err := countClearBoundary(ctx, q, sessionID, min(seq, clearAfterSeq))
	return ContextBatchReceipt{ContextRevision: uint64(ctxRev), Cursor: ContextCursor{Revision: uint64(ctxRev), MessageCount: total, ClearAfterIndex: clearAfter}}, err == nil, err
}

func findDomainCommitQuery(ctx context.Context, q sqlQuerier, sessionID string, identity DomainCommitIdentity, role agentschema.RoleType, hash string) (out DomainCommitReceipt, outSeq int64, hit bool, err error) {
	wantedID := deterministicDomainMessageID(identity, role)
	conflict := func() error {
		return fmt.Errorf("%w: command_id=%q operation_id=%q cycle=%d", ErrDomainCommitIdentityConflict, identity.CommandID, identity.OperationID, identity.Cycle)
	}
	return out, outSeq, hit, eachRow(ctx, q, `SELECT seq, entry_id, role, operation_id, cycle, commit_hash, context_revision, payload_json FROM session_entries WHERE session_id = ? AND command_id = ? AND kind IN ('message', 'context_message') ORDER BY seq DESC`,
		[]any{sessionID, identity.CommandID}, func(rows *sql.Rows) error {
			var seq, ctxRev int64
			var entryID, rowRole, opID, cHash, payload string
			var cycle int
			if err := rows.Scan(&seq, &entryID, &rowRole, &opID, &cycle, &cHash, &ctxRev, &payload); err != nil {
				return err
			}
			if opID != identity.OperationID || cycle != identity.Cycle {
				return conflict()
			}
			if agentschema.RoleType(rowRole) != role || entryID != wantedID {
				return nil
			}
			if cHash == "" {
				rec, err := decodeJSONString[messageEntryPayload](payload)
				if err != nil {
					return err
				}
				if cHash, err = domainMessageHash(rec.Message, rec.MessageMetadata); err != nil {
					return err
				}
			}
			if cHash != hash {
				return conflict()
			}
			out, outSeq, hit = DomainCommitReceipt{Identity: identity, MessageID: entryID, Hash: cHash, ContextRevision: uint64(ctxRev)}, seq, true
			return errStopScan
		})
}

// hashedMessageMetadata preserves the exact canonical JSON field order for commit_hash stability.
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
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data)), nil
}

func deterministicDomainMessageID(id DomainCommitIdentity, role agentschema.RoleType) string {
	sum := sha256.Sum256([]byte(id.CommandID + "\x00" + id.OperationID + "\x00" + fmt.Sprint(id.Cycle) + "\x00" + string(role)))
	return "agent-message-" + hex.EncodeToString(sum[:16])
}
