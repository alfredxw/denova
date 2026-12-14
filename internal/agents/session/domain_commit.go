package session

import (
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
	// ErrDomainCommitIdentityConflict means one coordinator cycle attempted to
	// publish different canonical content under an already-used identity.
	ErrDomainCommitIdentityConflict = errors.New("session domain commit identity conflict")
	// ErrContextRevisionConflict protects structural context changes from a
	// stale UI or Agent snapshot.
	ErrContextRevisionConflict = errors.New("session context revision conflict")
)

// DomainCommitIdentity is the stable coordinator identity shared by runtime
// and canonical storage. All fields are required together.
type DomainCommitIdentity struct {
	CommandID   string `json:"command_id"`
	OperationID string `json:"operation_id"`
	Cycle       int    `json:"cycle"`
}

// ContextCursor is an immutable revision barrier for model-visible session state.
type ContextCursor struct {
	Revision        uint64 `json:"revision"`
	MessageCount    int    `json:"message_count"`
	ClearAfterIndex int    `json:"clear_after_index"`
}

// ContextSnapshot atomically captures every session component used to build
// one model input. Cursor is the CAS barrier for publishing that input.
type ContextSnapshot struct {
	EffectiveMessages []*agentschema.Message
	Cursor            ContextCursor
}

// DomainCommitIntent is staged by a conversation and authorized by the
// durable Agent actor before it reaches canonical storage.
type DomainCommitIntent struct {
	Identity       DomainCommitIdentity
	Message        agentschema.Message
	Metadata       MessageMetadata
	Hash           string
	ExpectedCursor *ContextCursor
	Checkpoint     agentcanonical.CanonicalCheckpoint
}

// DomainCommitReceipt proves the exact canonical message and context revision
// written for an authorized Agent cycle.
type DomainCommitReceipt struct {
	Identity        DomainCommitIdentity `json:"identity"`
	MessageID       string               `json:"message_id"`
	Hash            string               `json:"hash"`
	ContextRevision uint64               `json:"context_revision"`
}

func NewDomainCommitIntent(identity DomainCommitIdentity, message *agentschema.Message, metadata MessageMetadata) (DomainCommitIntent, error) {
	identity = normalizeDomainCommitIdentity(identity)
	if err := validateDomainCommitIdentity(identity); err != nil {
		return DomainCommitIntent{}, err
	}
	if message == nil || (message.Role == "" && strings.TrimSpace(message.Content) == "" && len(message.ToolCalls) == 0) {
		return DomainCommitIntent{}, fmt.Errorf("domain commit message is empty")
	}
	messageCopy := *message
	metadata = sanitizeMessageMetadata(metadata)
	hash, err := domainMessageHash(messageCopy, metadata)
	if err != nil {
		return DomainCommitIntent{}, err
	}
	metadata.MessageID = deterministicDomainMessageID(identity, messageCopy.Role)
	metadata.AgentCommandID = identity.CommandID
	metadata.AgentOperationID = identity.OperationID
	metadata.AgentCycle = identity.Cycle
	return DomainCommitIntent{Identity: identity, Message: messageCopy, Metadata: metadata, Hash: hash}, nil
}

// WithExpectedContextCursor adds an optional CAS barrier.
func (i DomainCommitIntent) WithExpectedContextCursor(cursor ContextCursor) DomainCommitIntent {
	i.ExpectedCursor = &cursor
	return i
}

// CommitStoredDomainMessage opens an existing Session without mutating an
// active Session object's UI state and publishes one idempotent message.
func CommitStoredDomainMessage(
	ctx context.Context,
	dir string,
	sessionID string,
	intent DomainCommitIntent,
) (DomainCommitReceipt, error) {
	if ctx == nil {
		ctx = context.Background()
	}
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
	if err != nil {
		_ = db.release()
		return DomainCommitReceipt{}, err
	}
	if !found {
		_ = db.release()
		return DomainCommitReceipt{}, fmt.Errorf("%w: %s", ErrStoredSessionNotFound, sessionID)
	}
	sess := &Session{
		ID:        row.ID,
		CreatedAt: row.CreatedAt,
		UpdatedAt: row.UpdatedAt,
		dir:       db.dir,
		ownedDB:   db,
	}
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
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := s.getDB()
	if err != nil {
		return DomainCommitReceipt{}, err
	}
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

	var (
		receipt   DomainCommitReceipt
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
		existing, _, hit, err := findDomainCommitQuery(ctx, conn, s.ID, identity, intent.Message.Role, actualHash)
		if err != nil || hit {
			receipt = existing
			return err
		}
		if intent.ExpectedCursor != nil && header.ContextRevision != intent.ExpectedCursor.Revision {
			return fmt.Errorf("%w: expected=%d current=%d", ErrContextRevisionConflict, intent.ExpectedCursor.Revision, header.ContextRevision)
		}
		now := time.Now().UTC()
		nextRev := header.ContextRevision + 1
		metadata := sanitizeMessageMetadata(intent.Metadata)
		metadata.MessageID = deterministicDomainMessageID(identity, intent.Message.Role)
		metadata.AgentCommandID = identity.CommandID
		metadata.AgentOperationID = identity.OperationID
		metadata.AgentCycle = identity.Cycle
		metadata.ContextRevision = nextRev

		nextIntrJSON := ""
		if header.PendingInterrupt != nil {
			raw, _ := json.Marshal(header.PendingInterrupt)
			nextIntrJSON = string(raw)
		}
		if id := metadata.ResolveInterruptionID; id != "" {
			if header.PendingInterrupt == nil || header.PendingInterrupt.ID != id || header.PendingInterrupt.Status != InterruptionPending {
				return fmt.Errorf("canonical output interruption %q is not pending", id)
			}
			nextIntrJSON = ""
		}

		kind := entryKindMessage
		if metadata.ContextOnly {
			kind = entryKindContextMessage
		}
		msg := intent.Message
		if err := insertMessageEntry(ctx, conn, s.ID, kind, &msg, metadata, actualHash, now); err != nil {
			return err
		}
		if err := applyCanonicalCheckpointTx(ctx, conn, s.ID, intent.Checkpoint, strconv.FormatUint(nextRev, 10)); err != nil {
			return err
		}

		nextTitle := header.Title
		if (nextTitle == "" || nextTitle == defaultSessionTitle) && msg.Role == agentschema.User && strings.TrimSpace(msg.Content) != "" {
			titleContent := metadata.DisplayContent
			if titleContent == "" {
				titleContent = msg.Content
			}
			nextTitle = deriveTitle(titleContent)
		}
		if now.Before(header.UpdatedAt) {
			now = header.UpdatedAt
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE sessions
			SET title = ?, context_revision = ?, pending_interrupt_json = ?, updated_at = ?
			WHERE id = ?
		`, nextTitle, int64(nextRev), nextIntrJSON, now.UnixNano(), s.ID); err != nil {
			return err
		}
		updatedAt = now
		receipt = domainCommitReceipt(identity, metadata, actualHash)
		return nil
	})
	if err != nil {
		return DomainCommitReceipt{}, err
	}
	if !updatedAt.IsZero() {
		s.syncTimestamps(time.Time{}, updatedAt)
	}
	return receipt, nil
}

// FindDomainCommit performs a read-only exact receipt lookup for crash recovery.
func (s *Session) FindDomainCommit(identity DomainCommitIdentity, role agentschema.RoleType, hash string) (DomainCommitReceipt, bool, error) {
	if s == nil {
		return DomainCommitReceipt{}, false, fmt.Errorf("session is nil")
	}
	identity = normalizeDomainCommitIdentity(identity)
	if err := validateDomainCommitIdentity(identity); err != nil {
		return DomainCommitReceipt{}, false, err
	}
	if role != agentschema.User && role != agentschema.Assistant {
		return DomainCommitReceipt{}, false, fmt.Errorf("%w: unsupported message role %q", ErrDomainCommitIdentityConflict, role)
	}
	hash = strings.TrimSpace(hash)
	if hash == "" {
		return DomainCommitReceipt{}, false, fmt.Errorf("%w: commit hash is required", ErrDomainCommitIdentityConflict)
	}
	db, err := s.getDB()
	if err != nil {
		return DomainCommitReceipt{}, false, err
	}
	receipt, _, found, err := findDomainCommitQuery(context.Background(), db.reader, s.ID, identity, role, hash)
	return receipt, found, err
}

func (s *Session) ContextCursor() ContextCursor {
	if s == nil {
		return ContextCursor{}
	}
	db, err := s.getDB()
	if err != nil {
		return ContextCursor{}
	}
	cursor, err := readContextCursor(context.Background(), db.reader, s.ID)
	if err != nil {
		return ContextCursor{}
	}
	return cursor
}

func readContextCursor(ctx context.Context, q sqlQuerier, sessionID string) (ContextCursor, error) {
	header, found, err := loadSessionHeader(ctx, q, sessionID)
	if err != nil || !found {
		return ContextCursor{}, err
	}
	total, err := countRawMessages(ctx, q, sessionID, 0)
	if err != nil {
		return ContextCursor{}, err
	}
	clearAfter := 0
	if header.ClearAfterSeq > 0 {
		effective, err := countRawMessages(ctx, q, sessionID, header.ClearAfterSeq)
		if err != nil {
			return ContextCursor{}, err
		}
		clearAfter = total - effective
	}
	return ContextCursor{
		Revision:        header.ContextRevision,
		MessageCount:    total,
		ClearAfterIndex: clearAfter,
	}, nil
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
	total := len(effective)
	clearAfter := 0
	if header.ClearAfterSeq > 0 {
		total, err = countRawMessages(ctx, q, sessionID, 0)
		if err != nil {
			return ContextSnapshot{}, err
		}
		clearAfter = total - len(effective)
	}
	return ContextSnapshot{
		EffectiveMessages: effective,
		Cursor: ContextCursor{
			Revision:        header.ContextRevision,
			MessageCount:    total,
			ClearAfterIndex: clearAfter,
		},
	}, nil
}

// SnapshotContextForDomainCommit returns effective model-visible context and
// the effective message index of one exact canonical commit.
func (s *Session) SnapshotContextForDomainCommit(
	identity DomainCommitIdentity,
	role agentschema.RoleType,
	hash string,
) (ContextSnapshot, int, bool, error) {
	if s == nil {
		return ContextSnapshot{}, 0, false, fmt.Errorf("session is nil")
	}
	identity = normalizeDomainCommitIdentity(identity)
	if err := validateDomainCommitIdentity(identity); err != nil {
		return ContextSnapshot{}, 0, false, err
	}
	db, err := s.getDB()
	if err != nil {
		return ContextSnapshot{}, 0, false, err
	}
	ctx := context.Background()
	tx, err := db.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ContextSnapshot{}, 0, false, err
	}
	defer tx.Rollback()

	header, found, err := loadSessionHeader(ctx, tx, s.ID)
	if err != nil {
		return ContextSnapshot{}, 0, false, err
	}
	if !found {
		return ContextSnapshot{}, 0, false, fmt.Errorf("%w: %s", ErrStoredSessionNotFound, s.ID)
	}
	snapshot, err := readContextSnapshot(ctx, tx, s.ID)
	if err != nil {
		return ContextSnapshot{}, 0, false, err
	}
	receipt, commitSeq, hit, err := findDomainCommitQuery(ctx, tx, s.ID, identity, role, strings.TrimSpace(hash))
	if err != nil || !hit {
		return snapshot, 0, false, err
	}
	if receipt.Hash != strings.TrimSpace(hash) || commitSeq <= header.ClearAfterSeq {
		return snapshot, 0, false, nil
	}
	// Count effective raw messages strictly before commitSeq after ClearAfterSeq.
	rows, err := tx.QueryContext(ctx, `
		SELECT kind, payload_json
		FROM session_entries
		WHERE session_id = ? AND seq > ? AND seq < ? AND kind IN ('message', 'context_message', 'context_batch')
		ORDER BY seq ASC
	`, s.ID, header.ClearAfterSeq, commitSeq)
	if err != nil {
		return ContextSnapshot{}, 0, false, err
	}
	defer rows.Close()
	effectiveIndex := 0
	for rows.Next() {
		var kind, payloadJSON string
		if err := rows.Scan(&kind, &payloadJSON); err != nil {
			return ContextSnapshot{}, 0, false, err
		}
		if kind == entryKindContextBatch {
			var batch contextBatchPayload
			if err := json.Unmarshal([]byte(payloadJSON), &batch); err != nil {
				return ContextSnapshot{}, 0, false, err
			}
			effectiveIndex += len(batch.Messages)
		} else {
			effectiveIndex++
		}
	}
	if err := rows.Err(); err != nil {
		return ContextSnapshot{}, 0, false, err
	}
	if effectiveIndex >= len(snapshot.EffectiveMessages) {
		return ContextSnapshot{}, 0, false, fmt.Errorf("domain commit context index is inconsistent with session history")
	}
	return snapshot, effectiveIndex, true, nil
}

func (s *Session) AppendContextMessageAt(expected ContextCursor, msg *agentschema.Message) error {
	return s.AppendContextMessagesAt(expected, msg)
}

// AppendContextMessagesAt atomically publishes a context-only message batch
// against expected.Revision.
func (s *Session) AppendContextMessagesAt(expected ContextCursor, messages ...*agentschema.Message) error {
	if len(messages) == 0 {
		return nil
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
		if header.ContextRevision != expected.Revision {
			return fmt.Errorf("%w: expected=%d current=%d", ErrContextRevisionConflict, expected.Revision, header.ContextRevision)
		}
		now := time.Now().UTC()
		ctxRev := header.ContextRevision
		for index, msg := range messages {
			if msg == nil {
				return fmt.Errorf("会话消息 %d 为空", index)
			}
			if msg.Role == "" && strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0 {
				return fmt.Errorf("会话消息 %d 缺少 role、content 和 tool_calls", index)
			}
			ctxRev++
			meta := MessageMetadata{ContextRevision: ctxRev}
			if err := insertMessageEntry(context.Background(), conn, s.ID, entryKindContextMessage, msg, meta, "", now); err != nil {
				return err
			}
		}
		if now.Before(header.UpdatedAt) {
			now = header.UpdatedAt
		}
		if _, err := conn.ExecContext(context.Background(),
			`UPDATE sessions SET context_revision = ?, updated_at = ? WHERE id = ?`,
			int64(ctxRev), now.UnixNano(), s.ID,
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

func findDomainCommitQuery(
	ctx context.Context,
	q sqlQuerier,
	sessionID string,
	identity DomainCommitIdentity,
	role agentschema.RoleType,
	hash string,
) (DomainCommitReceipt, int64, bool, error) {
	wantedMessageID := deterministicDomainMessageID(identity, role)
	rows, err := q.QueryContext(ctx, `
		SELECT seq, entry_id, role, operation_id, cycle, commit_hash, context_revision, payload_json
		FROM session_entries
		WHERE session_id = ? AND command_id = ? AND kind IN ('message', 'context_message')
		ORDER BY seq DESC
	`, sessionID, identity.CommandID)
	if err != nil {
		return DomainCommitReceipt{}, 0, false, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			seq                           int64
			entryID, rowRole, opID, cHash string
			cycle                         int
			ctxRev                        int64
			payloadJSON                   string
		)
		if err := rows.Scan(&seq, &entryID, &rowRole, &opID, &cycle, &cHash, &ctxRev, &payloadJSON); err != nil {
			return DomainCommitReceipt{}, 0, false, err
		}
		if opID != identity.OperationID || cycle != identity.Cycle {
			return DomainCommitReceipt{}, 0, false, fmt.Errorf("%w: command_id=%q operation_id=%q cycle=%d",
				ErrDomainCommitIdentityConflict, identity.CommandID, identity.OperationID, identity.Cycle)
		}
		if agentschema.RoleType(rowRole) != role || entryID != wantedMessageID {
			continue
		}
		existingHash := cHash
		if existingHash == "" {
			var rec messageEntryPayload
			if err := json.Unmarshal([]byte(payloadJSON), &rec); err != nil {
				return DomainCommitReceipt{}, 0, false, err
			}
			existingHash, err = domainMessageHash(rec.Message, rec.MessageMetadata)
			if err != nil {
				return DomainCommitReceipt{}, 0, false, err
			}
		}
		if existingHash != hash {
			return DomainCommitReceipt{}, 0, false, fmt.Errorf("%w: command_id=%q operation_id=%q cycle=%d",
				ErrDomainCommitIdentityConflict, identity.CommandID, identity.OperationID, identity.Cycle)
		}
		return DomainCommitReceipt{
			Identity:        identity,
			MessageID:       entryID,
			Hash:            existingHash,
			ContextRevision: uint64(ctxRev),
		}, seq, true, nil
	}
	return DomainCommitReceipt{}, 0, false, rows.Err()
}

func normalizeDomainCommitIdentity(identity DomainCommitIdentity) DomainCommitIdentity {
	identity.CommandID = strings.TrimSpace(identity.CommandID)
	identity.OperationID = strings.TrimSpace(identity.OperationID)
	return identity
}

func validateDomainCommitIdentity(identity DomainCommitIdentity) error {
	if identity.CommandID == "" || identity.OperationID == "" || identity.Cycle <= 0 {
		return fmt.Errorf("%w: command_id, operation_id, and positive cycle are required", ErrDomainCommitIdentityConflict)
	}
	return nil
}

func domainMessageHash(message agentschema.Message, metadata MessageMetadata) (string, error) {
	metadata = sanitizeMessageMetadata(metadata)
	payload := struct {
		Message  agentschema.Message `json:"message"`
		Metadata struct {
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
		} `json:"metadata"`
	}{Message: message}
	payload.Metadata.RunID = metadata.RunID
	payload.Metadata.AgentKind = metadata.AgentKind
	payload.Metadata.AgentName = metadata.AgentName
	payload.Metadata.RootAgentName = metadata.RootAgentName
	payload.Metadata.RunPath = append([]string(nil), metadata.RunPath...)
	payload.Metadata.SubAgent = metadata.SubAgent
	payload.Metadata.SubAgentSessionID = metadata.SubAgentSessionID
	payload.Metadata.SubAgentType = metadata.SubAgentType
	payload.Metadata.UserReferences = append([]agentcontext.UserReference(nil), metadata.UserReferences...)
	payload.Metadata.DisplayContent = metadata.DisplayContent
	payload.Metadata.ContextOnly = metadata.ContextOnly
	payload.Metadata.ResolveInterruptionID = metadata.ResolveInterruptionID
	data, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("hash domain message: %w", err)
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func deterministicDomainMessageID(identity DomainCommitIdentity, role agentschema.RoleType) string {
	sum := sha256.Sum256([]byte(identity.CommandID + "\x00" + identity.OperationID + "\x00" + fmt.Sprint(identity.Cycle) + "\x00" + string(role)))
	return "agent-message-" + hex.EncodeToString(sum[:16])
}

func domainCommitReceipt(identity DomainCommitIdentity, metadata MessageMetadata, hash string) DomainCommitReceipt {
	return DomainCommitReceipt{
		Identity:        identity,
		MessageID:       metadata.MessageID,
		Hash:            hash,
		ContextRevision: metadata.ContextRevision,
	}
}
