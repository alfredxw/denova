package session

import (
	"cmp"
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
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

const recoveryCheckpointInterval = 64

type sqliteAgentLog struct {
	db                        *sessionDB
	canonicalKey, sessionID   string
	key                       agentsession.Key
	isChild, readOnly, closed bool
	releaseLease              func()
	mu                        sync.Mutex
	closeOnce                 sync.Once
}

var (
	_ agentsession.Log                 = (*sqliteAgentLog)(nil)
	_ agentsession.CanonicalMessageLog = (*sqliteAgentLog)(nil)
	_ agent.RecoveryLog                = (*sqliteAgentLog)(nil)
)

func normalizeAgentKey(key agentsession.Key) (agentsession.Key, string, error) {
	norm, err := agentsession.NormalizeKey(key)
	if err != nil {
		return agentsession.Key{}, "", err
	}
	ck, err := agentsession.CanonicalKey(norm)
	return norm, ck, err
}

func OpenStoreAgentLog(ctx context.Context, sessionsDir, _, sessionID, _ string, key agentsession.Key) (agentsession.Log, error) {
	return openSQLiteAgentLog(ctx, sessionsDir, sessionID, key, false, false)
}
func OpenStoreAgentReader(ctx context.Context, sessionsDir, sessionID string, key agentsession.Key) (agentsession.Log, error) {
	return openSQLiteAgentLog(ctx, sessionsDir, sessionID, key, false, true)
}
func OpenStoreChildAgentLog(ctx context.Context, sessionsDir string, key agentsession.Key) (agentsession.Log, error) {
	return openSQLiteAgentLog(ctx, sessionsDir, "", key, true, false)
}
func OpenStoreChildAgentReader(ctx context.Context, sessionsDir string, key agentsession.Key) (agentsession.Log, error) {
	return openSQLiteAgentLog(ctx, sessionsDir, "", key, true, true)
}

func ListStoreAgentKeys(ctx context.Context, sessionsDir, sessionID string, childrenOnly bool) ([]agentsession.Key, error) {
	var keys []agentsession.Key
	return keys, withExistingDB(sessionsDir, func(db *sessionDB) error {
		where, args := `is_child = 0`, []any(nil)
		if childrenOnly {
			where = `is_child = 1`
		} else if sessionID != "" {
			where, args = `is_child = 0 AND session_id = ?`, []any{sessionID}
		}
		raws, err := queryStrings(cmp.Or(ctx, context.Background()), db.reader, `SELECT key_json FROM agent_sessions WHERE `+where+` ORDER BY canonical_key ASC`, args...)
		for _, raw := range raws {
			if key, decErr := decodeJSONString[agentsession.Key](raw); decErr == nil {
				keys = append(keys, key)
			}
		}
		return err
	})
}

func DeleteStoreAgentKey(ctx context.Context, sessionsDir string, key agentsession.Key) error {
	ctx = cmp.Or(ctx, context.Background())
	ck, err := agentsession.CanonicalKey(key)
	if err != nil {
		return err
	}
	return withExistingDB(sessionsDir, func(db *sessionDB) error {
		releaseLease, err := db.acquireAgentLease(ctx, ck)
		if err != nil {
			return err
		}
		defer releaseLease()
		return db.withWriteTx(ctx, func(conn *sql.Conn) error {
			if _, err := conn.ExecContext(ctx, `DELETE FROM agent_sessions WHERE canonical_key = ?`, ck); err != nil {
				return err
			}
			db.deferAfterCommit(func() { db.evictRecoveryCache(ck) })
			return nil
		})
	})
}

func openSQLiteAgentLog(ctx context.Context, sessionsDir, sessionID string, key agentsession.Key, isChild, readOnly bool) (_ agentsession.Log, retErr error) {
	ctx = cmp.Or(ctx, context.Background())
	if !isChild {
		if err := validateSessionID(sessionID); err != nil {
			return nil, err
		}
	}
	normalized, ck, err := normalizeAgentKey(key)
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
	if !isChild || readOnly {
		q, arg := `SELECT 1 FROM sessions WHERE id = ?`, sessionID
		if isChild {
			q, arg = `SELECT 1 FROM agent_sessions WHERE canonical_key = ? AND is_child = 1`, ck
		}
		if _, found, err := queryScalar[int](ctx, db.reader, q, arg); err != nil {
			return nil, err
		} else if !found {
			return nil, os.ErrNotExist
		}
	}
	if !readOnly {
		if releaseLease, err = db.acquireAgentLease(ctx, ck); err != nil {
			return nil, fmt.Errorf("acquire Agent Session lease: %w", err)
		}
		if isChild {
			keyJSON, err := encodeJSONString(normalized)
			if err != nil {
				return nil, err
			}
			if err := db.withWriteTx(ctx, func(conn *sql.Conn) error {
				_, err := conn.ExecContext(ctx, `INSERT OR IGNORE INTO agent_sessions (canonical_key, key_json, session_id, is_child, revision, recovery_revision, recovery_json, updated_at) VALUES (?, ?, '', 1, 0, 0, '', ?)`, ck, keyJSON, time.Now().UTC().UnixNano())
				return err
			}); err != nil {
				return nil, err
			}
		}
	}
	return &sqliteAgentLog{db: db, canonicalKey: ck, key: normalized, sessionID: sessionID, isChild: isChild, readOnly: readOnly, releaseLease: releaseLease}, nil
}

func (l *sqliteAgentLog) CanonicalMessages() bool { return l != nil && !l.isChild }

func (l *sqliteAgentLog) withLock(ctx context.Context, writable bool, fn func(context.Context) error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return agentsession.ErrLogClosed
	}
	if writable && l.readOnly {
		return errors.New("read-only Agent Session")
	}
	return fn(cmp.Or(ctx, context.Background()))
}

func scanAgentRecord(scan func(...any) error) (agentsession.Record, error) {
	var rev int64
	var kind, data string
	var version int
	err := scan(&rev, &kind, &version, &data)
	return agentsession.Record{Revision: agentsession.Revision(rev), Kind: kind, Version: uint16(version), Data: json.RawMessage(data)}, err
}

func queryAgentRecords(ctx context.Context, q sqlQuerier, canonicalKey string, visit func(agentsession.Record) error) error {
	return queryAgentRecordsAfter(ctx, q, canonicalKey, 0, visit)
}

func queryAgentRecordsAfter(ctx context.Context, q sqlQuerier, canonicalKey string, afterRev int64, visit func(agentsession.Record) error) error {
	return eachRow(ctx, q, `SELECT revision, kind, version, data_json FROM agent_log_records WHERE canonical_key = ? AND revision > ? ORDER BY revision ASC`, []any{canonicalKey, afterRev}, func(rows *sql.Rows) error {
		rec, err := scanAgentRecord(rows.Scan)
		if err != nil {
			return err
		}
		return visit(rec)
	})
}

func (l *sqliteAgentLog) Replay(ctx context.Context, apply func(agentsession.Record) error) (stats agentsession.ReplayStats, err error) {
	if apply == nil {
		return stats, errors.New("replay agent session: reducer is required")
	}
	return stats, l.withLock(ctx, false, func(ctx context.Context) error {
		return queryAgentRecords(ctx, l.db.reader, l.canonicalKey, func(rec agentsession.Record) error {
			stats.RecordsRead++
			stats.BytesRead += int64(len(rec.Kind) + len(rec.Data))
			return apply(rec)
		})
	})
}
func (l *sqliteAgentLog) Append(ctx context.Context, expected agentsession.Revision, records ...agentsession.Record) (nextRev agentsession.Revision, err error) {
	return nextRev, l.withLock(ctx, true, func(ctx context.Context) error {
		return l.db.withWriteTx(ctx, func(conn *sql.Conn) error {
			nextRev, err = appendAgentRecordsWithSeqTx(ctx, l.db, conn, l.key, l.canonicalKey, l.sessionID, l.isChild, expected, records, nil)
			return err
		})
	})
}
func (l *sqliteAgentLog) Delete(ctx context.Context) error {
	return l.withLock(ctx, true, func(ctx context.Context) error {
		return l.db.withWriteTx(ctx, func(conn *sql.Conn) error {
			if _, err := conn.ExecContext(ctx, `DELETE FROM agent_sessions WHERE canonical_key = ?`, l.canonicalKey); err != nil {
				return err
			}
			l.db.deferAfterCommit(func() { l.db.evictRecoveryCache(l.canonicalKey) })
			return nil
		})
	})
}
func (l *sqliteAgentLog) Recovery(ctx context.Context) (out *agent.RecoveryIndex, err error) {
	return out, l.withLock(ctx, false, func(ctx context.Context) error {
		idx, loadErr := loadOrRebuildRecoveryIndexCached(ctx, l.db, l.db.reader, l.canonicalKey)
		if loadErr == nil && l.readOnly {
			idx = idx.Current()
		}
		out = idx
		return loadErr
	})
}
func (l *sqliteAgentLog) ReadRecord(ctx context.Context, revision agentsession.Revision) (rec agentsession.Record, err error) {
	return rec, l.withLock(ctx, false, func(ctx context.Context) error {
		if rec, err = scanAgentRecord(l.db.reader.QueryRowContext(ctx, `SELECT revision, kind, version, data_json FROM agent_log_records WHERE canonical_key = ? AND revision = ?`, l.canonicalKey, int64(revision)).Scan); errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("agent session record revision %d not found", revision)
		}
		return err
	})
}
func (l *sqliteAgentLog) ReadRecords(ctx context.Context, revisions []agentsession.Revision) (out map[agentsession.Revision]agentsession.Record, err error) {
	if len(revisions) == 0 {
		return map[agentsession.Revision]agentsession.Record{}, nil
	}
	return out, l.withLock(ctx, false, func(ctx context.Context) error {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(revisions)), ",")
		args := make([]any, 0, len(revisions)+1)
		args = append(args, l.canonicalKey)
		for _, rev := range revisions {
			args = append(args, int64(rev))
		}
		out = make(map[agentsession.Revision]agentsession.Record, len(revisions))
		return eachRow(ctx, l.db.reader, `SELECT revision, kind, version, data_json FROM agent_log_records WHERE canonical_key = ? AND revision IN (`+placeholders+`)`, args, func(rows *sql.Rows) error {
			rec, scanErr := scanAgentRecord(rows.Scan)
			if scanErr != nil {
				return scanErr
			}
			out[rec.Revision] = rec
			return nil
		})
	})
}

func (l *sqliteAgentLog) Close() error {
	if l == nil {
		return nil
	}
	var result error
	l.closeOnce.Do(func() {
		l.mu.Lock()
		db, releaseLease := l.db, l.releaseLease
		l.closed, l.db, l.releaseLease = true, nil, nil
		l.mu.Unlock()
		if releaseLease != nil {
			releaseLease()
		}
		result = db.release()
	})
	return result
}

func loadAgentSessionRevisions(ctx context.Context, q sqlQuerier, canonicalKey string) (rev, recoveryRev int64, exists bool, err error) {
	if err = q.QueryRowContext(ctx, `SELECT revision, recovery_revision FROM agent_sessions WHERE canonical_key = ?`, canonicalKey).Scan(&rev, &recoveryRev); errors.Is(err, sql.ErrNoRows) {
		return 0, 0, false, nil
	}
	return rev, recoveryRev, err == nil, err
}

func (db *sessionDB) getRecoveryCache(canonicalKey string, expectedRev agentsession.Revision) *agent.RecoveryIndex {
	if db == nil {
		return nil
	}
	db.recoveryMu.Lock()
	defer db.recoveryMu.Unlock()
	idx := db.recoveryCache[canonicalKey]
	if idx == nil || idx.Revision != expectedRev {
		return nil
	}
	return idx.Clone()
}

func (db *sessionDB) takeRecoveryCache(canonicalKey string) *agent.RecoveryIndex {
	if db == nil {
		return nil
	}
	db.recoveryMu.Lock()
	defer db.recoveryMu.Unlock()
	idx := db.recoveryCache[canonicalKey]
	if idx != nil {
		delete(db.recoveryCache, canonicalKey)
		db.recoveryOrder = slices.DeleteFunc(db.recoveryOrder, func(k string) bool { return k == canonicalKey })
	}
	return idx
}

func (db *sessionDB) putRecoveryCache(canonicalKey string, idx *agent.RecoveryIndex) {
	if db == nil || idx == nil {
		return
	}
	db.recoveryMu.Lock()
	defer db.recoveryMu.Unlock()
	if db.recoveryCache == nil {
		db.recoveryCache = map[string]*agent.RecoveryIndex{}
	}
	if _, exists := db.recoveryCache[canonicalKey]; exists {
		db.recoveryOrder = slices.DeleteFunc(db.recoveryOrder, func(k string) bool { return k == canonicalKey })
	}
	db.recoveryCache[canonicalKey] = idx
	db.recoveryOrder = append(db.recoveryOrder, canonicalKey)
	for len(db.recoveryOrder) > maxCachedRecoveryIndexes {
		victim := db.recoveryOrder[0]
		db.recoveryOrder = db.recoveryOrder[1:]
		delete(db.recoveryCache, victim)
	}
}

func (db *sessionDB) evictRecoveryCache(canonicalKey string) {
	if db == nil {
		return
	}
	db.recoveryMu.Lock()
	delete(db.recoveryCache, canonicalKey)
	db.recoveryOrder = slices.DeleteFunc(db.recoveryOrder, func(k string) bool { return k == canonicalKey })
	db.recoveryMu.Unlock()
}

func (db *sessionDB) clearRecoveryCache() {
	if db == nil {
		return
	}
	db.recoveryMu.Lock()
	clear(db.recoveryCache)
	db.recoveryOrder = db.recoveryOrder[:0]
	db.recoveryMu.Unlock()
}

func loadAgentSessionState(ctx context.Context, q sqlQuerier, canonicalKey string) (rev, recoveryRev int64, recoveryJSON string, exists bool, err error) {
	if err = q.QueryRowContext(ctx, `SELECT revision, recovery_revision, recovery_json FROM agent_sessions WHERE canonical_key = ?`, canonicalKey).Scan(&rev, &recoveryRev, &recoveryJSON); errors.Is(err, sql.ErrNoRows) {
		return 0, 0, "", false, nil
	}
	return rev, recoveryRev, recoveryJSON, err == nil, err
}

func decodeOrRebuildRecoveryIndex(ctx context.Context, q sqlQuerier, canonicalKey string, rev, recoveryRev int64, recoveryJSON string) (*agent.RecoveryIndex, error) {
	if recoveryJSON != "" && recoveryRev > 0 && recoveryRev <= rev {
		if idx, err := decodeJSONString[agent.RecoveryIndex](recoveryJSON); err == nil && idx.Revision == agentsession.Revision(recoveryRev) {
			if recoveryRev == rev {
				return &idx, nil
			}
			if err := queryAgentRecordsAfter(ctx, q, canonicalKey, recoveryRev, idx.Apply); err == nil && idx.Revision == agentsession.Revision(rev) {
				return &idx, nil
			}
		}
	}
	idx := &agent.RecoveryIndex{}
	return idx, queryAgentRecords(ctx, q, canonicalKey, idx.Apply)
}

func loadOrRebuildRecoveryIndex(ctx context.Context, q sqlQuerier, canonicalKey string) (*agent.RecoveryIndex, error) {
	rev, recoveryRev, recoveryJSON, exists, err := loadAgentSessionState(ctx, q, canonicalKey)
	if err != nil || !exists {
		return &agent.RecoveryIndex{}, err
	}
	return decodeOrRebuildRecoveryIndex(ctx, q, canonicalKey, rev, recoveryRev, recoveryJSON)
}

func loadOrRebuildRecoveryIndexCached(ctx context.Context, db *sessionDB, q sqlQuerier, canonicalKey string) (*agent.RecoveryIndex, error) {
	rev, _, exists, err := loadAgentSessionRevisions(ctx, q, canonicalKey)
	if err != nil || !exists {
		return &agent.RecoveryIndex{}, err
	}
	if cached := db.getRecoveryCache(canonicalKey, agentsession.Revision(rev)); cached != nil {
		return cached, nil
	}
	idx, err := loadOrRebuildRecoveryIndex(ctx, q, canonicalKey)
	if err != nil {
		return nil, err
	}
	if db != nil && idx.Revision == agentsession.Revision(rev) {
		db.putRecoveryCache(canonicalKey, idx.Clone())
	}
	return idx, nil
}

func isSettlementAgentRecord(rec agentsession.Record) bool {
	if rec.Kind == "turn.finished" {
		return true
	}
	if rec.Kind != "turn.interrupted" {
		return false
	}
	var turn struct {
		Status agentschema.ResultStatus `json:"status"`
	}
	return json.Unmarshal(rec.Data, &turn) == nil && turn.Status != agentschema.ResultSuspended
}

func hasSettlementAgentRecord(records []agentsession.Record) bool {
	return slices.ContainsFunc(records, isSettlementAgentRecord)
}

func recoveryIndexHasActiveRun(idx *agent.RecoveryIndex) bool {
	if idx == nil {
		return false
	}
	for _, entry := range idx.Records {
		if entry.RunID != "" {
			return true
		}
	}
	return false
}

func appendAgentRecordsWithSeqTx(ctx context.Context, db *sessionDB, conn *sql.Conn, key agentsession.Key, canonicalKey, sessionID string, isChild bool, expected agentsession.Revision, records []agentsession.Record, explicitAfterSeqs []int64) (agentsession.Revision, error) {
	for _, rec := range records {
		if err := agentsession.ValidateRecord(rec); err != nil {
			return 0, err
		}
		if !isChild && rec.Kind == "session.transcript" {
			return 0, fmt.Errorf("%w: embedded root Agent session cannot persist session.transcript", agentsession.ErrInvalidRecord)
		}
	}
	currentRev, recoveryRev, exists, err := loadAgentSessionRevisions(ctx, conn, canonicalKey)
	if err != nil {
		return 0, err
	}
	cur := agentsession.Revision(currentRev)
	if cur != expected {
		return cur, &agentsession.RevisionConflictError{Expected: expected, Actual: cur}
	}
	if len(records) == 0 {
		return cur, nil
	}
	idx := db.takeRecoveryCache(canonicalKey)
	if idx == nil || idx.Revision != cur {
		if exists {
			if idx, err = loadOrRebuildRecoveryIndex(ctx, conn, canonicalKey); err != nil {
				return cur, err
			}
		} else {
			idx = &agent.RecoveryIndex{}
		}
	}
	var defaultAfterSeq int64
	if !isChild && sessionID != "" && len(explicitAfterSeqs) == 0 {
		defaultAfterSeq, _, _ = queryScalar[int64](ctx, conn, `SELECT COALESCE(MAX(seq), 0) FROM session_entries WHERE session_id = ?`, sessionID)
	}
	now := time.Now().UTC().UnixNano()
	if !exists {
		keyRaw, err := encodeJSONString(key)
		if err != nil {
			return 0, err
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO agent_sessions (canonical_key, key_json, session_id, is_child, revision, recovery_revision, recovery_json, updated_at) VALUES (?, ?, ?, ?, 0, 0, '', ?)`, canonicalKey, keyRaw, sessionID, boolInt(isChild), now); err != nil {
			return 0, err
		}
	}
	next := cur
	for i, rec := range records {
		next++
		rec.Revision = next
		if err := idx.Apply(rec); err != nil {
			return cur, err
		}
		afterSeq := defaultAfterSeq
		if i < len(explicitAfterSeqs) {
			afterSeq = explicitAfterSeqs[i]
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO agent_log_records (canonical_key, revision, kind, version, after_entry_seq, data_json) VALUES (?, ?, ?, ?, ?, ?)`, canonicalKey, int64(next), rec.Kind, int(rec.Version), afterSeq, string(rec.Data)); err != nil {
			return cur, err
		}
		if err := applyCapabilityRowTx(ctx, conn, canonicalKey, rec); err != nil {
			return cur, err
		}
	}
	// Persist recovery_json only when a Run settles (after retire strips active tool bodies)
	// or on periodic idle boundaries, keeping mid-run tool steps O(1) in SQLite WAL.
	flushCheckpoint := hasSettlementAgentRecord(records) || (int64(next)-recoveryRev >= recoveryCheckpointInterval && !recoveryIndexHasActiveRun(idx))
	if flushCheckpoint {
		encodedIdx, err := encodeJSONString(idx)
		if err != nil {
			return cur, err
		}
		if _, err = conn.ExecContext(ctx, `UPDATE agent_sessions SET revision = ?, recovery_revision = ?, recovery_json = ?, updated_at = ? WHERE canonical_key = ?`, int64(next), int64(next), encodedIdx, now, canonicalKey); err != nil {
			return cur, err
		}
	} else if _, err = conn.ExecContext(ctx, `UPDATE agent_sessions SET revision = ?, updated_at = ? WHERE canonical_key = ?`, int64(next), now, canonicalKey); err != nil {
		return cur, err
	}
	db.deferAfterCommit(func() { db.putRecoveryCache(canonicalKey, idx) })
	return next, nil
}

func applyCapabilityRowTx(ctx context.Context, conn *sql.Conn, canonicalKey string, record agentsession.Record) error {
	if record.Kind != "session.capability_set" && record.Kind != "session.capability_delete" {
		return nil
	}
	payload, err := decodeJSON[capabilityPayload](record.Data)
	if err != nil {
		return err
	}
	name := strings.TrimSpace(payload.Capability)
	if name == "" {
		return errors.New("capability name is empty")
	}
	if record.Kind == "session.capability_delete" {
		_, err = conn.ExecContext(ctx, `DELETE FROM agent_capabilities WHERE canonical_key = ? AND capability = ?`, canonicalKey, name)
		return err
	}
	_, err = conn.ExecContext(ctx, `INSERT INTO agent_capabilities (canonical_key, capability, state_json, revision) VALUES (?, ?, ?, ?) ON CONFLICT(canonical_key, capability) DO UPDATE SET state_json = excluded.state_json, revision = excluded.revision`, canonicalKey, name, string(payload.State), int64(record.Revision))
	return err
}

func applyCanonicalCheckpointTx(ctx context.Context, db *sessionDB, conn *sql.Conn, sessionID string, checkpoint agentcanonical.CanonicalCheckpoint, contextRevision string) error {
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
	normalized, ck, err := normalizeAgentKey(value.Session)
	if err != nil {
		return err
	}
	_, err = appendAgentRecordsWithSeqTx(ctx, db, conn, normalized, ck, sessionID, false, value.ExpectedRevision, value.Records, nil)
	return err
}

func (s *Session) LoadCapability(ctx context.Context, key agentsession.Key, capability string) (json.RawMessage, bool, error) {
	if ctx = cmp.Or(ctx, context.Background()); ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	ck, err := agentsession.CanonicalKey(key)
	if err != nil {
		return nil, false, err
	}
	db, err := s.getDB()
	if err != nil {
		return nil, false, err
	}
	stateJSON, found, err := queryScalar[string](ctx, db.reader, `SELECT state_json FROM agent_capabilities WHERE canonical_key = ? AND capability = ?`, ck, capability)
	if err != nil || !found {
		return nil, false, err
	}
	return json.RawMessage(stateJSON), true, nil
}
func (s *Session) UpdateCapabilities(ctx context.Context, key agentsession.Key, _ string, update func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error)) error {
	if update == nil {
		return errors.New("capability update callback is required")
	}
	ctx = cmp.Or(ctx, context.Background())
	normalized, ck, err := normalizeAgentKey(key)
	if err != nil {
		return err
	}
	db, err := s.getDB()
	if err != nil {
		return err
	}
	return s.withSessionWriteTx(ctx, func(conn *sql.Conn, _ *sessionHeaderRow) (bool, error) {
		currentCaps := make(map[string]json.RawMessage)
		if err := eachRow(ctx, conn, `SELECT capability, state_json FROM agent_capabilities WHERE canonical_key = ?`, []any{ck}, func(rows *sql.Rows) error {
			var name, state string
			err := rows.Scan(&name, &state)
			if err == nil {
				currentCaps[name] = json.RawMessage(state)
			}
			return err
		}); err != nil {
			return false, err
		}
		changes, err := update(func(name string) (json.RawMessage, bool, error) {
			raw, ok := currentCaps[name]
			if !ok {
				return nil, false, nil
			}
			return append(json.RawMessage(nil), raw...), true, nil
		})
		if err != nil || len(changes) == 0 {
			return false, err
		}
		records, err := buildCapabilityChangeRecords(currentCaps, changes)
		if err != nil || len(records) == 0 {
			return false, err
		}
		currentRev, _, err := queryScalar[int64](ctx, conn, `SELECT revision FROM agent_sessions WHERE canonical_key = ?`, ck)
		if err != nil {
			return false, err
		}
		_, err = appendAgentRecordsWithSeqTx(ctx, db, conn, normalized, ck, s.ID, false, agentsession.Revision(currentRev), records, nil)
		return false, err
	})
}

func buildCapabilityChangeRecords(currentCaps, changes map[string]json.RawMessage) ([]agentsession.Record, error) {
	records := make([]agentsession.Record, 0, len(changes))
	for _, name := range slices.Sorted(maps.Keys(changes)) {
		if strings.TrimSpace(name) == "" || strings.TrimSpace(name) != name {
			return nil, fmt.Errorf("invalid capability name %q", name)
		}
		state := changes[name]
		if state == nil || string(state) == string(currentCaps[name]) {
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
