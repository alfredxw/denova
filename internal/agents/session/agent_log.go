package session

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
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

// OpenStoreAgentLog opens an exclusive writable Agent log bound to a product session.
func OpenStoreAgentLog(ctx context.Context, sessionsDir, _, sessionID, _ string, key agentsession.Key) (agentsession.Log, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	return openSQLiteAgentLog(ctx, sessionsDir, sessionID, key, false, true, false)
}

// OpenStoreAgentReader opens a read-only Agent log bound to an existing product session.
func OpenStoreAgentReader(ctx context.Context, sessionsDir, sessionID string, key agentsession.Key) (agentsession.Log, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	return openSQLiteAgentLog(ctx, sessionsDir, sessionID, key, false, true, true)
}

// OpenStoreChildAgentLog opens an exclusive writable self-contained child subagent log.
func OpenStoreChildAgentLog(ctx context.Context, sessionsDir string, key agentsession.Key) (agentsession.Log, error) {
	return openSQLiteAgentLog(ctx, sessionsDir, "", key, true, false, false)
}

// OpenStoreChildAgentReader opens a read-only child subagent log.
func OpenStoreChildAgentReader(ctx context.Context, sessionsDir string, key agentsession.Key) (agentsession.Log, error) {
	return openSQLiteAgentLog(ctx, sessionsDir, "", key, true, false, true)
}

// ListStoreAgentKeys discovers persisted Agent session keys stored in sessionsDir/sessions.db.
func ListStoreAgentKeys(ctx context.Context, sessionsDir, sessionID string, childrenOnly bool) ([]agentsession.Key, error) {
	ctx = defaultContext(ctx)
	db, err := openSessionDB(sessionsDir, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer db.release()

	query, args := `SELECT key_json FROM agent_sessions WHERE is_child = 0 ORDER BY canonical_key ASC`, []any(nil)
	if childrenOnly {
		query = `SELECT key_json FROM agent_sessions WHERE is_child = 1 ORDER BY canonical_key ASC`
	} else if sessionID != "" {
		query, args = `SELECT key_json FROM agent_sessions WHERE is_child = 0 AND session_id = ? ORDER BY canonical_key ASC`, []any{sessionID}
	}
	var keys []agentsession.Key
	err = eachRow(ctx, db.reader, query, args, func(rows *sql.Rows) error {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		var key agentsession.Key
		if json.Unmarshal([]byte(raw), &key) == nil {
			keys = append(keys, key)
		}
		return nil
	})
	return keys, err
}

// DeleteStoreAgentKey removes one persisted Agent session stream under its per-key lease.
func DeleteStoreAgentKey(ctx context.Context, sessionsDir string, key agentsession.Key) error {
	ctx = defaultContext(ctx)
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

func openSQLiteAgentLog(ctx context.Context, sessionsDir, sessionID string, key agentsession.Key, isChild, canonicalMessages, readOnly bool) (_ agentsession.Log, retErr error) {
	ctx = defaultContext(ctx)
	normalized, err := agentsession.NormalizeKey(key)
	if err != nil {
		return nil, err
	}
	canonicalKey, err := agentsession.CanonicalKey(normalized)
	if err != nil {
		return nil, err
	}
	db, err := openSessionDB(sessionsDir, isChild && !readOnly)
	if err != nil {
		return nil, err
	}
	var releaseLease func()
	defer func() {
		if retErr != nil {
			if releaseLease != nil {
				releaseLease()
			}
			_ = db.release()
		}
	}()

	var checkQuery, checkArg string
	if !isChild {
		checkQuery, checkArg = `SELECT 1 FROM sessions WHERE id = ?`, sessionID
	} else if readOnly {
		checkQuery, checkArg = `SELECT 1 FROM agent_sessions WHERE canonical_key = ? AND is_child = 1`, canonicalKey
	}
	if checkQuery != "" {
		var one int
		if err := db.reader.QueryRowContext(ctx, checkQuery, checkArg).Scan(&one); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, os.ErrNotExist
			}
			return nil, err
		}
	}
	if !readOnly {
		if releaseLease, err = db.acquireAgentLease(ctx, canonicalKey); err != nil {
			return nil, fmt.Errorf("acquire Agent Session lease: %w", err)
		}
		if isChild {
			keyJSON, err := json.Marshal(normalized)
			if err != nil {
				return nil, err
			}
			if err := db.withWriteTx(ctx, func(conn *sql.Conn) error {
				_, err := conn.ExecContext(ctx, `
					INSERT OR IGNORE INTO agent_sessions (canonical_key, key_json, session_id, is_child, revision, recovery_json, updated_at)
					VALUES (?, ?, '', 1, 0, '', ?)
				`, canonicalKey, string(keyJSON), time.Now().UTC().UnixNano())
				return err
			}); err != nil {
				return nil, err
			}
		}
	}
	return &sqliteAgentLog{
		db: db, canonicalKey: canonicalKey, key: normalized, sessionID: sessionID,
		isChild: isChild, canonicalMessages: canonicalMessages, readOnly: readOnly, releaseLease: releaseLease,
	}, nil
}

func (l *sqliteAgentLog) CanonicalMessages() bool { return l != nil && l.canonicalMessages }

func scanAgentRecord(scan func(...any) error) (agentsession.Record, error) {
	var rev int64
	var kind, data string
	var version int
	if err := scan(&rev, &kind, &version, &data); err != nil {
		return agentsession.Record{}, err
	}
	return agentsession.Record{Revision: agentsession.Revision(rev), Kind: kind, Version: uint16(version), Data: json.RawMessage(data)}, nil
}

func queryAgentRecords(ctx context.Context, q sqlQuerier, canonicalKey string, visit func(agentsession.Record) error) error {
	return eachRow(ctx, q, `SELECT revision, kind, version, data_json FROM agent_log_records WHERE canonical_key = ? ORDER BY revision ASC`, []any{canonicalKey}, func(rows *sql.Rows) error {
		rec, err := scanAgentRecord(rows.Scan)
		if err != nil {
			return err
		}
		return visit(rec)
	})
}

func (l *sqliteAgentLog) Replay(ctx context.Context, apply func(agentsession.Record) error) (agentsession.ReplayStats, error) {
	if apply == nil {
		return agentsession.ReplayStats{}, errors.New("replay agent session: reducer is required")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return agentsession.ReplayStats{}, agentsession.ErrLogClosed
	}
	var stats agentsession.ReplayStats
	err := queryAgentRecords(defaultContext(ctx), l.db.reader, l.canonicalKey, func(rec agentsession.Record) error {
		stats.RecordsRead++
		stats.BytesRead += int64(len(rec.Kind) + len(rec.Data))
		return apply(rec)
	})
	return stats, err
}

func (l *sqliteAgentLog) Append(ctx context.Context, expected agentsession.Revision, records ...agentsession.Record) (agentsession.Revision, error) {
	ctx = defaultContext(ctx)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return 0, agentsession.ErrLogClosed
	}
	if l.readOnly {
		return 0, errors.New("read-only Agent Session")
	}
	for _, r := range records {
		if err := validateAgentRecord(r, l.canonicalMessages); err != nil {
			return 0, err
		}
	}
	var nextRev agentsession.Revision
	err := l.db.withWriteTx(ctx, func(conn *sql.Conn) error {
		var err error
		nextRev, err = appendAgentRecordsWithSeqTx(ctx, conn, l.key, l.canonicalKey, l.sessionID, l.isChild, l.canonicalMessages, expected, records, nil)
		return err
	})
	return nextRev, err
}

func (l *sqliteAgentLog) Delete(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return agentsession.ErrLogClosed
	}
	if l.readOnly {
		return errors.New("read-only Agent Session")
	}
	ctx = defaultContext(ctx)
	return l.db.withWriteTx(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, `DELETE FROM agent_sessions WHERE canonical_key = ?`, l.canonicalKey)
		return err
	})
}

func (l *sqliteAgentLog) Recovery(ctx context.Context) (*agent.RecoveryIndex, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, agentsession.ErrLogClosed
	}
	idx, err := loadOrRebuildRecoveryIndex(defaultContext(ctx), l.db.reader, l.canonicalKey)
	if err != nil {
		return nil, err
	}
	if l.readOnly {
		return idx.Current(), nil
	}
	return idx, nil
}

func (l *sqliteAgentLog) ReadRecord(ctx context.Context, revision agentsession.Revision) (agentsession.Record, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return agentsession.Record{}, agentsession.ErrLogClosed
	}
	rec, err := scanAgentRecord(l.db.reader.QueryRowContext(defaultContext(ctx),
		`SELECT revision, kind, version, data_json FROM agent_log_records WHERE canonical_key = ? AND revision = ?`,
		l.canonicalKey, int64(revision)).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return agentsession.Record{}, fmt.Errorf("agent session record revision %d not found", revision)
	}
	return rec, err
}

func (l *sqliteAgentLog) Close() error {
	if l == nil {
		return nil
	}
	var result error
	l.closeOnce.Do(func() {
		l.mu.Lock()
		l.closed = true
		db, releaseLease := l.db, l.releaseLease
		l.db, l.releaseLease = nil, nil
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

func validateAgentRecord(r agentsession.Record, canonicalMessages bool) error {
	if err := agentsession.ValidateRecord(r); err != nil {
		return err
	}
	if canonicalMessages && r.Kind == "session.transcript" {
		return fmt.Errorf("%w: embedded root Agent session cannot persist session.transcript", agentsession.ErrInvalidRecord)
	}
	return nil
}

func loadOrRebuildRecoveryIndex(ctx context.Context, q sqlQuerier, canonicalKey string) (*agent.RecoveryIndex, error) {
	var rev int64
	var recoveryJSON string
	err := q.QueryRowContext(ctx, `SELECT revision, recovery_json FROM agent_sessions WHERE canonical_key = ?`, canonicalKey).Scan(&rev, &recoveryJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return &agent.RecoveryIndex{}, nil
	}
	if err != nil {
		return nil, err
	}
	if recoveryJSON != "" {
		var idx agent.RecoveryIndex
		if json.Unmarshal([]byte(recoveryJSON), &idx) == nil && idx.Revision == agentsession.Revision(rev) {
			return &idx, nil
		}
	}
	idx := &agent.RecoveryIndex{}
	return idx, queryAgentRecords(ctx, q, canonicalKey, idx.Apply)
}

func appendAgentRecordsWithSeqTx(ctx context.Context, conn *sql.Conn, key agentsession.Key, canonicalKey, sessionID string, isChild, canonicalMessages bool, expected agentsession.Revision, records []agentsession.Record, explicitAfterSeqs []int64) (agentsession.Revision, error) {
	var currentRev int64
	var recoveryJSON string
	exists := false
	err := conn.QueryRowContext(ctx, `SELECT revision, recovery_json FROM agent_sessions WHERE canonical_key = ?`, canonicalKey).Scan(&currentRev, &recoveryJSON)
	if err == nil {
		exists = true
	} else if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if agentsession.Revision(currentRev) != expected {
		return agentsession.Revision(currentRev), &agentsession.RevisionConflictError{Expected: expected, Actual: agentsession.Revision(currentRev)}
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
		if _, err := conn.ExecContext(ctx, `
			INSERT INTO agent_sessions (canonical_key, key_json, session_id, is_child, revision, recovery_json, updated_at)
			VALUES (?, ?, ?, ?, 0, '', ?)
		`, canonicalKey, string(keyRaw), sessionID, boolInt(isChild), now); err != nil {
			return 0, err
		}
	}
	next := agentsession.Revision(currentRev)
	for i, rec := range records {
		if err := validateAgentRecord(rec, canonicalMessages); err != nil {
			return agentsession.Revision(currentRev), err
		}
		next++
		rec.Revision = next
		if err := idx.Apply(rec); err != nil {
			return agentsession.Revision(currentRev), err
		}
		afterSeq := defaultAfterSeq
		if i < len(explicitAfterSeqs) {
			afterSeq = explicitAfterSeqs[i]
		}
		if _, err := conn.ExecContext(ctx, `
			INSERT INTO agent_log_records (canonical_key, revision, kind, version, after_entry_seq, data_json) VALUES (?, ?, ?, ?, ?, ?)
		`, canonicalKey, int64(next), rec.Kind, int(rec.Version), afterSeq, string(rec.Data)); err != nil {
			return agentsession.Revision(currentRev), err
		}
		if err := applyCapabilityRowTx(ctx, conn, canonicalKey, rec); err != nil {
			return agentsession.Revision(currentRev), err
		}
	}
	encodedIdx, err := json.Marshal(idx)
	if err != nil {
		return agentsession.Revision(currentRev), err
	}
	if _, err := conn.ExecContext(ctx, `UPDATE agent_sessions SET revision = ?, recovery_json = ?, updated_at = ? WHERE canonical_key = ?`,
		int64(next), string(encodedIdx), now, canonicalKey); err != nil {
		return agentsession.Revision(currentRev), err
	}
	return next, nil
}

func applyCapabilityRowTx(ctx context.Context, conn *sql.Conn, canonicalKey string, record agentsession.Record) error {
	if record.Kind != "session.capability_set" && record.Kind != "session.capability_delete" {
		return nil
	}
	var payload capabilityPayload
	if err := json.Unmarshal(record.Data, &payload); err != nil {
		return err
	}
	name := strings.TrimSpace(payload.Capability)
	if name == "" {
		return errors.New("capability name is empty")
	}
	if record.Kind == "session.capability_delete" {
		_, err := conn.ExecContext(ctx, `DELETE FROM agent_capabilities WHERE canonical_key = ? AND capability = ?`, canonicalKey, name)
		return err
	}
	_, err := conn.ExecContext(ctx, `
		INSERT INTO agent_capabilities (canonical_key, capability, state_json, revision) VALUES (?, ?, ?, ?)
		ON CONFLICT(canonical_key, capability) DO UPDATE SET state_json = excluded.state_json, revision = excluded.revision
	`, canonicalKey, name, string(payload.State), int64(record.Revision))
	return err
}

func applyCanonicalCheckpointTx(ctx context.Context, conn *sql.Conn, sessionID string, checkpoint agentcanonical.CanonicalCheckpoint, contextRevision string) error {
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
	_, err = appendAgentRecordsWithSeqTx(ctx, conn, normalized, canonicalKey, sessionID, false, true, value.ExpectedRevision, value.Records, nil)
	return err
}

// LoadCapability reads one materialized capability for key without constructing an Agent.
func (s *Session) LoadCapability(ctx context.Context, key agentsession.Key, capability string) (json.RawMessage, bool, error) {
	ctx = defaultContext(ctx)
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
	err = db.reader.QueryRowContext(ctx, `SELECT state_json FROM agent_capabilities WHERE canonical_key = ? AND capability = ?`, canonicalKey, capability).Scan(&stateJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return json.RawMessage(stateJSON), true, nil
}

// UpdateCapabilities atomically updates capabilities for key inside sessions.db.
func (s *Session) UpdateCapabilities(ctx context.Context, key agentsession.Key, _ string, update func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error)) error {
	if update == nil {
		return errors.New("capability update callback is required")
	}
	ctx = defaultContext(ctx)
	normalized, err := agentsession.NormalizeKey(key)
	if err != nil {
		return err
	}
	canonicalKey, err := agentsession.CanonicalKey(normalized)
	if err != nil {
		return err
	}
	return s.withSessionWriteTx(ctx, func(conn *sql.Conn, _ sessionHeaderRow) (time.Time, error) {
		currentCaps := make(map[string]json.RawMessage)
		if err := eachRow(ctx, conn, `SELECT capability, state_json FROM agent_capabilities WHERE canonical_key = ?`, []any{canonicalKey}, func(rows *sql.Rows) error {
			var name, state string
			if err := rows.Scan(&name, &state); err != nil {
				return err
			}
			currentCaps[name] = json.RawMessage(state)
			return nil
		}); err != nil {
			return time.Time{}, err
		}
		changes, err := update(func(name string) (json.RawMessage, bool, error) {
			raw, ok := currentCaps[name]
			if !ok {
				return nil, false, nil
			}
			return append(json.RawMessage(nil), raw...), true, nil
		})
		if err != nil || len(changes) == 0 {
			return time.Time{}, err
		}
		records, err := buildCapabilityChangeRecords(currentCaps, changes)
		if err != nil || len(records) == 0 {
			return time.Time{}, err
		}
		var currentRev int64
		if err := conn.QueryRowContext(ctx, `SELECT revision FROM agent_sessions WHERE canonical_key = ?`, canonicalKey).Scan(&currentRev); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, err
		}
		_, err = appendAgentRecordsWithSeqTx(ctx, conn, normalized, canonicalKey, s.ID, false, true, agentsession.Revision(currentRev), records, nil)
		return time.Time{}, err
	})
}

func buildCapabilityChangeRecords(currentCaps, changes map[string]json.RawMessage) ([]agentsession.Record, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	records := make([]agentsession.Record, 0, len(changes))
	for _, name := range slices.Sorted(maps.Keys(changes)) {
		if trimmed := strings.TrimSpace(name); trimmed == "" || trimmed != name {
			return nil, fmt.Errorf("invalid capability name %q", name)
		}
		state := changes[name]
		if state == nil || bytes.Equal(state, currentCaps[name]) {
			continue
		}
		if !json.Valid(state) {
			return nil, fmt.Errorf("capability %q state is not valid JSON", name)
		}
		data, err := json.Marshal(capabilityPayload{Capability: name, State: state})
		if err != nil {
			return nil, err
		}
		records = append(records, agentsession.Record{Kind: "session.capability_set", Version: 1, Data: data})
	}
	return records, nil
}
