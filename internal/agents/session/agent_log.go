package session

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"denova/internal/agents/sessionjournal"

	"github.com/alfredxw/denova/agent"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

type sqliteAgentLog struct {
	db                *sessionDB
	canonicalKey      string
	key               agentsession.Key
	sessionID         string
	isChild           bool
	canonicalMessages bool
	readOnly          bool
	releaseLease      func()

	mu        sync.Mutex
	closed    bool
	closeOnce sync.Once
}

var (
	_ agentsession.Log                 = (*sqliteAgentLog)(nil)
	_ agentsession.CanonicalMessageLog = (*sqliteAgentLog)(nil)
	_ agent.RecoveryLog                = (*sqliteAgentLog)(nil)
)

// OpenStoreAgentLog opens an exclusive writable Agent log bound to a product
// session inside sessionsDir/sessions.db.
func OpenStoreAgentLog(
	ctx context.Context,
	sessionsDir string,
	_ string,
	sessionID string,
	_ string,
	key agentsession.Key,
) (agentsession.Log, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	return openSQLiteAgentLog(ctx, sessionsDir, sessionID, key, false, true, false)
}

// OpenStoreAgentReader opens a read-only Agent log bound to an existing product
// session without acquiring an execution lease or creating missing files.
func OpenStoreAgentReader(
	ctx context.Context,
	sessionsDir string,
	sessionID string,
	key agentsession.Key,
) (agentsession.Log, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	return openSQLiteAgentLog(ctx, sessionsDir, sessionID, key, false, true, true)
}

// OpenStoreChildAgentLog opens an exclusive writable self-contained child
// subagent log inside sessionsDir/sessions.db.
func OpenStoreChildAgentLog(
	ctx context.Context,
	sessionsDir string,
	key agentsession.Key,
) (agentsession.Log, error) {
	return openSQLiteAgentLog(ctx, sessionsDir, "", key, true, false, false)
}

// OpenStoreChildAgentReader opens a read-only child subagent log without
// acquiring an execution lease or creating missing files.
func OpenStoreChildAgentReader(
	ctx context.Context,
	sessionsDir string,
	key agentsession.Key,
) (agentsession.Log, error) {
	return openSQLiteAgentLog(ctx, sessionsDir, "", key, true, false, true)
}

// ListStoreAgentKeys discovers persisted Agent session keys stored in
// sessionsDir/sessions.db filtered by sessionID (optional) and child flag.
func ListStoreAgentKeys(
	ctx context.Context,
	sessionsDir string,
	sessionID string,
	childrenOnly bool,
) ([]agentsession.Key, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := openSessionDB(sessionsDir, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer db.release()

	var (
		query string
		args  []any
	)
	switch {
	case childrenOnly:
		query = `SELECT key_json FROM agent_sessions WHERE is_child = 1 ORDER BY canonical_key ASC`
	case sessionID != "":
		query = `SELECT key_json FROM agent_sessions WHERE is_child = 0 AND session_id = ? ORDER BY canonical_key ASC`
		args = append(args, sessionID)
	default:
		query = `SELECT key_json FROM agent_sessions WHERE is_child = 0 ORDER BY canonical_key ASC`
	}

	rows, err := db.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var keys []agentsession.Key
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var key agentsession.Key
		if err := json.Unmarshal([]byte(raw), &key); err != nil {
			continue
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// DeleteStoreAgentKey removes one persisted Agent session stream (root or child)
// from sessionsDir/sessions.db under its per-key lease.
func DeleteStoreAgentKey(ctx context.Context, sessionsDir string, key agentsession.Key) error {
	if ctx == nil {
		ctx = context.Background()
	}
	canonicalKey, err := agentsession.CanonicalKey(key)
	if err != nil {
		return err
	}
	db, err := openSessionDB(sessionsDir, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer db.release()

	releaseLease, err := db.acquireAgentLease(ctx, canonicalKey)
	if err != nil {
		return err
	}
	defer releaseLease()

	return db.withWriteTx(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, `DELETE FROM agent_sessions WHERE canonical_key = ?`, canonicalKey)
		return err
	})
}

func openSQLiteAgentLog(
	ctx context.Context,
	sessionsDir string,
	sessionID string,
	key agentsession.Key,
	isChild bool,
	canonicalMessages bool,
	readOnly bool,
) (agentsession.Log, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normalized, err := agentsession.NormalizeKey(key)
	if err != nil {
		return nil, err
	}
	canonicalKey, err := agentsession.CanonicalKey(normalized)
	if err != nil {
		return nil, err
	}

	createDB := isChild && !readOnly
	db, err := openSessionDB(sessionsDir, createDB)
	if err != nil {
		return nil, err
	}

	if !isChild {
		var one int
		err := db.reader.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id = ?`, sessionID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			_ = db.release()
			return nil, os.ErrNotExist
		}
		if err != nil {
			_ = db.release()
			return nil, err
		}
	} else if readOnly {
		var one int
		err := db.reader.QueryRowContext(ctx, `SELECT 1 FROM agent_sessions WHERE canonical_key = ? AND is_child = 1`, canonicalKey).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			_ = db.release()
			return nil, os.ErrNotExist
		}
		if err != nil {
			_ = db.release()
			return nil, err
		}
	}

	var releaseLease func()
	if !readOnly {
		releaseLease, err = db.acquireAgentLease(ctx, canonicalKey)
		if err != nil {
			_ = db.release()
			return nil, fmt.Errorf("acquire Agent Session lease: %w", err)
		}
		if isChild {
			keyJSON, marshalErr := json.Marshal(normalized)
			if marshalErr != nil {
				releaseLease()
				_ = db.release()
				return nil, marshalErr
			}
			now := time.Now().UTC().UnixNano()
			if txErr := db.withWriteTx(ctx, func(conn *sql.Conn) error {
				_, execErr := conn.ExecContext(ctx, `
					INSERT OR IGNORE INTO agent_sessions (
						canonical_key, key_json, session_id, is_child, revision, recovery_json, updated_at
					) VALUES (?, ?, '', 1, 0, '', ?)
				`, canonicalKey, string(keyJSON), now)
				return execErr
			}); txErr != nil {
				releaseLease()
				_ = db.release()
				return nil, txErr
			}
		}
	}

	return &sqliteAgentLog{
		db:                db,
		canonicalKey:      canonicalKey,
		key:               normalized,
		sessionID:         sessionID,
		isChild:           isChild,
		canonicalMessages: canonicalMessages,
		readOnly:          readOnly,
		releaseLease:      releaseLease,
	}, nil
}

func (l *sqliteAgentLog) CanonicalMessages() bool {
	return l != nil && l.canonicalMessages
}

func (l *sqliteAgentLog) Replay(ctx context.Context, apply func(agentsession.Record) error) (agentsession.ReplayStats, error) {
	if apply == nil {
		return agentsession.ReplayStats{}, errors.New("replay agent session: reducer is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return agentsession.ReplayStats{}, agentsession.ErrLogClosed
	}

	rows, err := l.db.reader.QueryContext(ctx, `
		SELECT revision, kind, version, data_json
		FROM agent_log_records
		WHERE canonical_key = ?
		ORDER BY revision ASC
	`, l.canonicalKey)
	if err != nil {
		return agentsession.ReplayStats{}, err
	}
	defer rows.Close()

	var stats agentsession.ReplayStats
	for rows.Next() {
		var (
			rev     int64
			kind    string
			version int
			data    string
		)
		if err := rows.Scan(&rev, &kind, &version, &data); err != nil {
			return stats, err
		}
		rec := agentsession.Record{
			Revision: agentsession.Revision(rev),
			Kind:     kind,
			Version:  uint16(version),
			Data:     json.RawMessage(data),
		}
		stats.RecordsRead++
		stats.BytesRead += int64(len(kind) + len(data))
		if err := apply(rec); err != nil {
			return stats, err
		}
	}
	return stats, rows.Err()
}

func (l *sqliteAgentLog) Append(ctx context.Context, expected agentsession.Revision, records ...agentsession.Record) (agentsession.Revision, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return 0, agentsession.ErrLogClosed
	}
	if l.readOnly {
		return 0, errors.New("read-only Agent Session")
	}
	for _, record := range records {
		if err := agentsession.ValidateRecord(record); err != nil {
			return 0, err
		}
		if l.canonicalMessages && record.Kind == "session.transcript" {
			return 0, fmt.Errorf("%w: embedded root Agent session cannot persist session.transcript", agentsession.ErrInvalidRecord)
		}
	}

	var nextRev agentsession.Revision
	err := l.db.withWriteTx(ctx, func(conn *sql.Conn) error {
		rev, err := appendAgentRecordsTx(ctx, conn, l.key, l.canonicalKey, l.sessionID, l.isChild, l.canonicalMessages, expected, records)
		nextRev = rev
		return err
	})
	return nextRev, err
}

func (l *sqliteAgentLog) Delete(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return agentsession.ErrLogClosed
	}
	if l.readOnly {
		return errors.New("read-only Agent Session")
	}
	return l.db.withWriteTx(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, `DELETE FROM agent_sessions WHERE canonical_key = ?`, l.canonicalKey)
		return err
	})
}

func (l *sqliteAgentLog) Recovery(ctx context.Context) (*agent.RecoveryIndex, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, agentsession.ErrLogClosed
	}
	idx, err := loadOrRebuildRecoveryIndex(ctx, l.db.reader, l.canonicalKey)
	if err != nil {
		return nil, err
	}
	if l.readOnly {
		return idx.Current(), nil
	}
	return idx, nil
}

func (l *sqliteAgentLog) ReadRecord(ctx context.Context, revision agentsession.Revision) (agentsession.Record, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return agentsession.Record{}, agentsession.ErrLogClosed
	}
	var (
		rev     int64
		kind    string
		version int
		data    string
	)
	err := l.db.reader.QueryRowContext(ctx, `
		SELECT revision, kind, version, data_json
		FROM agent_log_records
		WHERE canonical_key = ? AND revision = ?
	`, l.canonicalKey, int64(revision)).Scan(&rev, &kind, &version, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return agentsession.Record{}, fmt.Errorf("agent session record revision %d not found", revision)
	}
	if err != nil {
		return agentsession.Record{}, err
	}
	return agentsession.Record{
		Revision: agentsession.Revision(rev),
		Kind:     kind,
		Version:  uint16(version),
		Data:     json.RawMessage(data),
	}, nil
}

func (l *sqliteAgentLog) Close() error {
	if l == nil {
		return nil
	}
	var result error
	l.closeOnce.Do(func() {
		l.mu.Lock()
		l.closed = true
		db := l.db
		releaseLease := l.releaseLease
		l.db = nil
		l.releaseLease = nil
		l.mu.Unlock()
		if releaseLease != nil {
			releaseLease()
		}
		if db != nil {
			result = db.release()
		}
	})
	return result
}

func loadOrRebuildRecoveryIndex(ctx context.Context, q sqlQuerier, canonicalKey string) (*agent.RecoveryIndex, error) {
	var (
		rev          int64
		recoveryJSON string
	)
	err := q.QueryRowContext(ctx, `SELECT revision, recovery_json FROM agent_sessions WHERE canonical_key = ?`, canonicalKey).Scan(&rev, &recoveryJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return &agent.RecoveryIndex{}, nil
	}
	if err != nil {
		return nil, err
	}
	if recoveryJSON != "" {
		var idx agent.RecoveryIndex
		if err := json.Unmarshal([]byte(recoveryJSON), &idx); err == nil && idx.Revision == agentsession.Revision(rev) {
			return &idx, nil
		}
	}
	// Rebuild directly from canonical agent_log_records if recovery_json is empty or schema evolved.
	rows, err := q.QueryContext(ctx, `
		SELECT revision, kind, version, data_json
		FROM agent_log_records
		WHERE canonical_key = ?
		ORDER BY revision ASC
	`, canonicalKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	idx := &agent.RecoveryIndex{}
	for rows.Next() {
		var (
			rRev     int64
			kind     string
			version  int
			dataJSON string
		)
		if err := rows.Scan(&rRev, &kind, &version, &dataJSON); err != nil {
			return nil, err
		}
		rec := agentsession.Record{
			Revision: agentsession.Revision(rRev),
			Kind:     kind,
			Version:  uint16(version),
			Data:     json.RawMessage(dataJSON),
		}
		if err := idx.Apply(rec); err != nil {
			return nil, err
		}
	}
	return idx, rows.Err()
}

func appendAgentRecordsTx(
	ctx context.Context,
	conn *sql.Conn,
	key agentsession.Key,
	canonicalKey string,
	sessionID string,
	isChild bool,
	canonicalMessages bool,
	expected agentsession.Revision,
	records []agentsession.Record,
) (agentsession.Revision, error) {
	return appendAgentRecordsWithSeqTx(ctx, conn, key, canonicalKey, sessionID, isChild, canonicalMessages, expected, records, nil)
}

func appendAgentRecordsWithSeqTx(
	ctx context.Context,
	conn *sql.Conn,
	key agentsession.Key,
	canonicalKey string,
	sessionID string,
	isChild bool,
	canonicalMessages bool,
	expected agentsession.Revision,
	records []agentsession.Record,
	explicitAfterSeqs []int64,
) (agentsession.Revision, error) {
	var (
		currentRev   int64
		recoveryJSON string
		exists       bool
	)
	err := conn.QueryRowContext(ctx, `SELECT revision, recovery_json FROM agent_sessions WHERE canonical_key = ?`, canonicalKey).Scan(&currentRev, &recoveryJSON)
	if err == nil {
		exists = true
	} else if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}

	if agentsession.Revision(currentRev) != expected {
		return agentsession.Revision(currentRev), &agentsession.RevisionConflictError{
			Expected: expected,
			Actual:   agentsession.Revision(currentRev),
		}
	}
	if len(records) == 0 {
		return agentsession.Revision(currentRev), nil
	}

	idx, err := loadOrRebuildRecoveryIndex(ctx, conn, canonicalKey)
	if err != nil {
		return agentsession.Revision(currentRev), err
	}

	var defaultAfterSeq int64
	if !isChild && sessionID != "" && len(explicitAfterSeqs) == 0 {
		_ = conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM session_entries WHERE session_id = ?`, sessionID).Scan(&defaultAfterSeq)
	}

	now := time.Now().UTC().UnixNano()
	if !exists {
		keyRaw, err := json.Marshal(key)
		if err != nil {
			return 0, err
		}
		childFlag := 0
		if isChild {
			childFlag = 1
		}
		if _, err := conn.ExecContext(ctx, `
			INSERT INTO agent_sessions (canonical_key, key_json, session_id, is_child, revision, recovery_json, updated_at)
			VALUES (?, ?, ?, ?, 0, '', ?)
		`, canonicalKey, string(keyRaw), sessionID, childFlag, now); err != nil {
			return 0, err
		}
	}

	next := agentsession.Revision(currentRev)
	for i, record := range records {
		if err := agentsession.ValidateRecord(record); err != nil {
			return agentsession.Revision(currentRev), err
		}
		if canonicalMessages && record.Kind == "session.transcript" {
			return agentsession.Revision(currentRev), fmt.Errorf("%w: embedded root Agent session cannot persist session.transcript", agentsession.ErrInvalidRecord)
		}
		next++
		record.Revision = next
		if err := idx.Apply(record); err != nil {
			return agentsession.Revision(currentRev), err
		}
		afterSeq := defaultAfterSeq
		if i < len(explicitAfterSeqs) {
			afterSeq = explicitAfterSeqs[i]
		}
		if _, err := conn.ExecContext(ctx, `
			INSERT INTO agent_log_records (canonical_key, revision, kind, version, after_entry_seq, data_json)
			VALUES (?, ?, ?, ?, ?, ?)
		`, canonicalKey, int64(next), record.Kind, int(record.Version), afterSeq, string(record.Data)); err != nil {
			return agentsession.Revision(currentRev), err
		}
		if err := applyCapabilityRowTx(ctx, conn, canonicalKey, record); err != nil {
			return agentsession.Revision(currentRev), err
		}
	}

	encodedIdx, err := json.Marshal(idx)
	if err != nil {
		return agentsession.Revision(currentRev), err
	}
	if _, err := conn.ExecContext(ctx, `
		UPDATE agent_sessions SET revision = ?, recovery_json = ?, updated_at = ? WHERE canonical_key = ?
	`, int64(next), string(encodedIdx), now, canonicalKey); err != nil {
		return agentsession.Revision(currentRev), err
	}
	return next, nil
}

func applyCapabilityRowTx(ctx context.Context, conn *sql.Conn, canonicalKey string, record agentsession.Record) error {
	switch record.Kind {
	case "session.capability_set":
		var payload struct {
			Capability string          `json:"capability"`
			State      json.RawMessage `json:"state"`
		}
		if err := json.Unmarshal(record.Data, &payload); err != nil {
			return err
		}
		name := strings.TrimSpace(payload.Capability)
		if name == "" {
			return errors.New("capability name is empty")
		}
		_, err := conn.ExecContext(ctx, `
			INSERT INTO agent_capabilities (canonical_key, capability, state_json, revision)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(canonical_key, capability) DO UPDATE
			SET state_json = excluded.state_json, revision = excluded.revision
		`, canonicalKey, name, string(payload.State), int64(record.Revision))
		return err
	case "session.capability_delete":
		var payload struct {
			Capability string `json:"capability"`
		}
		if err := json.Unmarshal(record.Data, &payload); err != nil {
			return err
		}
		name := strings.TrimSpace(payload.Capability)
		if name == "" {
			return errors.New("capability name is empty")
		}
		_, err := conn.ExecContext(ctx, `
			DELETE FROM agent_capabilities WHERE canonical_key = ? AND capability = ?
		`, canonicalKey, name)
		return err
	default:
		return nil
	}
}

func applyCanonicalCheckpointTx(
	ctx context.Context,
	conn *sql.Conn,
	sessionID string,
	checkpoint agentcanonical.CanonicalCheckpoint,
	contextRevision string,
) error {
	if checkpoint == nil {
		return nil
	}
	value, err := checkpoint(agentcanonical.CommitReceipt{Revision: contextRevision})
	if err != nil {
		return err
	}
	if len(value.Records) == 0 {
		return errors.New("canonical Agent checkpoint is empty")
	}
	normalized, err := agentsession.NormalizeKey(value.Session)
	if err != nil {
		return err
	}
	canonicalKey, err := agentsession.CanonicalKey(normalized)
	if err != nil {
		return err
	}
	_, err = appendAgentRecordsTx(ctx, conn, normalized, canonicalKey, sessionID, false, true, value.ExpectedRevision, value.Records)
	return err
}

// LoadCapability reads one materialized capability for key without constructing an Agent.
func (s *Session) LoadCapability(ctx context.Context, key agentsession.Key, capability string) (json.RawMessage, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	canonicalKey, err := agentsession.CanonicalKey(key)
	if err != nil {
		return nil, false, err
	}
	db, err := s.getDB()
	if err != nil {
		return nil, false, err
	}
	var stateJSON string
	err = db.reader.QueryRowContext(ctx, `
		SELECT state_json FROM agent_capabilities WHERE canonical_key = ? AND capability = ?
	`, canonicalKey, capability).Scan(&stateJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return json.RawMessage(stateJSON), true, nil
}

// UpdateCapabilities atomically updates capabilities for key inside sessions.db.
func (s *Session) UpdateCapabilities(
	ctx context.Context,
	key agentsession.Key,
	_ string,
	update func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error),
) error {
	if update == nil {
		return errors.New("capability update callback is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	normalized, err := agentsession.NormalizeKey(key)
	if err != nil {
		return err
	}
	canonicalKey, err := agentsession.CanonicalKey(normalized)
	if err != nil {
		return err
	}
	db, err := s.getDB()
	if err != nil {
		return err
	}
	return db.withWriteTx(ctx, func(conn *sql.Conn) error {
		if _, found, err := loadSessionHeader(ctx, conn, s.ID); err != nil {
			return err
		} else if !found {
			return fmt.Errorf("%w: %s", ErrStoredSessionNotFound, s.ID)
		}
		currentCaps, err := loadAllCapabilitiesTx(ctx, conn, canonicalKey)
		if err != nil {
			return err
		}
		changes, err := update(func(name string) (json.RawMessage, bool, error) {
			raw, ok := currentCaps[name]
			if !ok {
				return nil, false, nil
			}
			return append(json.RawMessage(nil), raw...), true, nil
		})
		if err != nil || len(changes) == 0 {
			return err
		}
		records, err := buildCapabilityChangeRecords(currentCaps, changes)
		if err != nil || len(records) == 0 {
			return err
		}
		var currentRev int64
		err = conn.QueryRowContext(ctx, `SELECT revision FROM agent_sessions WHERE canonical_key = ?`, canonicalKey).Scan(&currentRev)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = appendAgentRecordsTx(ctx, conn, normalized, canonicalKey, s.ID, false, true, agentsession.Revision(currentRev), records)
		return err
	})
}

func loadAllCapabilitiesTx(ctx context.Context, q sqlQuerier, canonicalKey string) (map[string]json.RawMessage, error) {
	rows, err := q.QueryContext(ctx, `SELECT capability, state_json FROM agent_capabilities WHERE canonical_key = ?`, canonicalKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]json.RawMessage)
	for rows.Next() {
		var name, state string
		if err := rows.Scan(&name, &state); err != nil {
			return nil, err
		}
		out[name] = json.RawMessage(state)
	}
	return out, rows.Err()
}

func buildCapabilityChangeRecords(currentCaps, changes map[string]json.RawMessage) ([]agentsession.Record, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(changes))
	for name := range changes {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" || trimmed != name {
			return nil, fmt.Errorf("invalid capability name %q", name)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	records := make([]agentsession.Record, 0, len(names))
	for _, name := range names {
		state := changes[name]
		if state == nil {
			continue
		}
		if prev, ok := currentCaps[name]; ok && bytes.Equal(state, prev) {
			continue
		}
		if !json.Valid(state) {
			return nil, fmt.Errorf("capability %q state is not valid JSON", name)
		}
		data, err := json.Marshal(struct {
			Capability string          `json:"capability"`
			State      json.RawMessage `json:"state"`
		}{Capability: name, State: state})
		if err != nil {
			return nil, err
		}
		records = append(records, agentsession.Record{Kind: "session.capability_set", Version: 1, Data: data})
	}
	return records, nil
}
