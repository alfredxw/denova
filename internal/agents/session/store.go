package session

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	agentattachment "denova/internal/agents/attachment"
	"denova/internal/agents/conversationconfig"

	"github.com/alfredxw/denova/agent"
	agentschema "github.com/alfredxw/denova/agent/schema"
	_ "modernc.org/sqlite"
)

const (
	sessionDBFilename        = "sessions.db"
	maxResidentSessions      = 32
	maxCachedRecoveryIndexes = 64
	sessionSchemaUserVer     = 3
)

var (
	ErrOnlySession           = errors.New("cannot delete the only conversation")
	ErrDeletionCleanup       = errors.New("conversation deleted with cleanup errors")
	ErrSessionClosed         = errors.New("session is closed")
	ErrStoredSessionNotFound = errors.New("stored session not found")
	errStopScan              = errors.New("stop scan")

	dbRegistryMu sync.Mutex
	dbRegistry   = map[string]*sessionDB{}
)

const sessionSchemaSQL = `
CREATE TABLE IF NOT EXISTS schema_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS store_state (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sessions (id TEXT PRIMARY KEY, incarnation TEXT NOT NULL, title TEXT NOT NULL DEFAULT '', parent_session_id TEXT NOT NULL DEFAULT '', branch_entry_id TEXT NOT NULL DEFAULT '', runtime_config_json TEXT NOT NULL DEFAULT '', runtime_config_revision INTEGER NOT NULL DEFAULT 0, context_revision INTEGER NOT NULL DEFAULT 0, clear_after_seq INTEGER NOT NULL DEFAULT 0, last_context_seq INTEGER NOT NULL DEFAULT 0, external_checkpoint_seq INTEGER NOT NULL DEFAULT 0, pending_interrupt_json TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS idx_sessions_updated ON sessions(updated_at DESC);
CREATE TABLE IF NOT EXISTS session_entries (seq INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE, entry_id TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, role TEXT NOT NULL DEFAULT '', run_id TEXT NOT NULL DEFAULT '', command_id TEXT NOT NULL DEFAULT '', operation_id TEXT NOT NULL DEFAULT '', cycle INTEGER NOT NULL DEFAULT 0, commit_hash TEXT NOT NULL DEFAULT '', batch_seq INTEGER NOT NULL DEFAULT -1, context_revision INTEGER NOT NULL DEFAULT 0, is_visible INTEGER NOT NULL DEFAULT 0, is_canonical INTEGER NOT NULL DEFAULT 0, search_text TEXT NOT NULL DEFAULT '', payload_json TEXT NOT NULL, overlay_json TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS idx_entries_session_seq ON session_entries(session_id, seq);
CREATE INDEX IF NOT EXISTS idx_entries_session_kind_seq ON session_entries(session_id, kind, seq);
CREATE INDEX IF NOT EXISTS idx_entries_session_visible ON session_entries(session_id, is_visible, seq DESC);
CREATE INDEX IF NOT EXISTS idx_entries_session_canonical ON session_entries(session_id, is_canonical, seq ASC);
CREATE INDEX IF NOT EXISTS idx_entries_session_entry_id ON session_entries(session_id, entry_id) WHERE entry_id != '';
CREATE INDEX IF NOT EXISTS idx_entries_session_cmd ON session_entries(session_id, command_id) WHERE command_id != '';
CREATE INDEX IF NOT EXISTS idx_entries_session_ext ON session_entries(session_id, kind, seq ASC) WHERE kind = 'external';
CREATE INDEX IF NOT EXISTS idx_entries_session_token_usage ON session_entries(session_id) WHERE kind = 'display' AND role = 'token_usage';
CREATE TABLE IF NOT EXISTS external_operations (session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE, operation_id TEXT NOT NULL, command_id TEXT NOT NULL, input_command_id TEXT NOT NULL DEFAULT '', guidance_count INTEGER NOT NULL DEFAULT 0, fingerprint TEXT NOT NULL, config_revision INTEGER NOT NULL, status TEXT NOT NULL, accepted_seq INTEGER NOT NULL, closed_seq INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (session_id, operation_id));
CREATE INDEX IF NOT EXISTS idx_ext_ops_session_status ON external_operations(session_id, status);
CREATE INDEX IF NOT EXISTS idx_ext_ops_session_accepted ON external_operations(session_id, accepted_seq);
CREATE TABLE IF NOT EXISTS external_operation_tools (session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE, operation_id TEXT NOT NULL, execution_id TEXT NOT NULL, name TEXT NOT NULL, recovery TEXT NOT NULL, started_seq INTEGER NOT NULL, finished_seq INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (session_id, operation_id, execution_id));
CREATE INDEX IF NOT EXISTS idx_ext_tools_session_started ON external_operation_tools(session_id, started_seq);
CREATE INDEX IF NOT EXISTS idx_ext_tools_session_open ON external_operation_tools(session_id, finished_seq) WHERE finished_seq = 0;
CREATE TABLE IF NOT EXISTS session_kv_records (session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE, key TEXT NOT NULL, revision INTEGER NOT NULL, value_json TEXT NOT NULL, updated_at INTEGER NOT NULL, PRIMARY KEY (session_id, key));
CREATE TABLE IF NOT EXISTS agent_sessions (canonical_key TEXT PRIMARY KEY, key_json TEXT NOT NULL, session_id TEXT NOT NULL DEFAULT '', is_child INTEGER NOT NULL DEFAULT 0, revision INTEGER NOT NULL DEFAULT 0, recovery_revision INTEGER NOT NULL DEFAULT 0, recovery_json TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS idx_agent_sessions_session ON agent_sessions(session_id) WHERE session_id != '';
CREATE INDEX IF NOT EXISTS idx_agent_sessions_child ON agent_sessions(is_child);
CREATE TABLE IF NOT EXISTS agent_log_records (canonical_key TEXT NOT NULL REFERENCES agent_sessions(canonical_key) ON DELETE CASCADE, revision INTEGER NOT NULL, kind TEXT NOT NULL, version INTEGER NOT NULL, after_entry_seq INTEGER NOT NULL DEFAULT 0, data_json TEXT NOT NULL, PRIMARY KEY (canonical_key, revision));
CREATE TABLE IF NOT EXISTS agent_capabilities (canonical_key TEXT NOT NULL REFERENCES agent_sessions(canonical_key) ON DELETE CASCADE, capability TEXT NOT NULL, state_json TEXT NOT NULL, revision INTEGER NOT NULL, PRIMARY KEY (canonical_key, capability));
INSERT OR IGNORE INTO schema_meta(key, value) VALUES ('schema_version', '1');`

type (
	sqlQuerier interface {
		QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
		QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	}
	sqlExecer interface {
		sqlQuerier
		ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	}
	sessionDB struct {
		key, dir, path string
		refs           int
		writer, reader *sql.DB
		writeMu        sync.Mutex
		afterCommit    []func()
		recoveryMu     sync.Mutex
		recoveryCache  map[string]*agent.RecoveryIndex
		recoveryOrder  []string
		leaseMu        sync.Mutex
		leases         map[string]chan struct{}
	}
	// Store manages durable conversation persistence backed by SQLite WAL.
	Store struct {
		dir      string
		mu       sync.Mutex
		closed   bool
		db       *sessionDB
		cache    map[string]*Session
		used     map[string]uint64
		sequence uint64
	}
	entryInsert struct {
		SessionID, EntryID, Kind, Role, RunID, CommandID, OperationID, CommitHash string
		Cycle, BatchSeq                                                           int
		ContextRevision                                                           uint64
		IsVisible, IsCanonical                                                    bool
		SearchText, PayloadJSON                                                   string
		CreatedAt                                                                 time.Time
	}
)

func NewStore(dir string) (*Store, error) {
	db, err := openSessionDB(dir, true)
	if err != nil {
		return nil, err
	}
	return &Store{dir: db.dir, db: db, cache: map[string]*Session{}, used: map[string]uint64{}}, nil
}
func (s *Store) ensureDBLocked() (*sessionDB, error) {
	if s.closed {
		return nil, ErrSessionClosed
	}
	if s.db != nil {
		return s.db, nil
	}
	var err error
	s.db, err = openSessionDB(s.dir, true)
	return s.db, err
}
func (s *Store) ensureDB() (*sessionDB, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensureDBLocked()
}
func (s *Store) GetOrCreate(id string) (*Session, error) {
	return s.openSession(id, defaultSessionTitle, true, false, nil)
}
func (s *Store) Get(id string) (*Session, error) { return s.openSession(id, "", false, false, nil) }
func (s *Store) Create(title string) (*Session, error) {
	return s.openSession("", title, true, true, nil)
}
func (s *Store) CreateWithRuntimeConfig(title string, seed conversationconfig.Config) (*Session, error) {
	return s.openSession("", title, true, true, &seed)
}
func (s *Store) GetOrCreateWithRuntimeConfig(id string, seed conversationconfig.Config) (*Session, error) {
	sess, err := s.openSession(id, defaultSessionTitle, true, false, &seed)
	if err == nil {
		_, err = sess.EnsureRuntimeConfig(seed)
	}
	return sess, err
}
func (s *Store) openSession(id, title string, create, generateID bool, seed *conversationconfig.Config) (*Session, error) {
	if !generateID {
		if err := validateSessionID(id); err != nil {
			return nil, err
		}
	}
	if seed != nil {
		if err := conversationconfig.ValidateShape(*seed, seed.AgentKind); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !generateID {
		if sess, ok := s.cache[id]; ok {
			s.sequence++
			s.used[id] = s.sequence
			return sess, nil
		}
	}
	db, err := s.ensureDBLocked()
	if err != nil {
		return nil, err
	}
	ctx, title := context.Background(), firstNonEmpty(title, defaultSessionTitle)
	insert := func(rowID string) (bool, sessionHeaderRow, error) {
		now := time.Now().UTC()
		row := sessionHeaderRow{ID: rowID, Incarnation: newID("journal-"), Title: title, RuntimeConfig: cloneConfigPtr(seed), CreatedAt: now, UpdatedAt: now}
		var created bool
		return created, row, db.withWriteTx(ctx, func(conn *sql.Conn) error {
			if existing, found, err := loadSessionHeader(ctx, conn, rowID); err != nil || found {
				row = existing
				return err
			}
			err := upsertSessionHeaderTx(ctx, conn, row)
			created = err == nil
			return err
		})
	}
	if generateID {
		for range 5 {
			if created, row, err := insert(newID("s-")); err != nil {
				return nil, err
			} else if created {
				return s.cacheSessionLocked(row), nil
			}
		}
		return nil, fmt.Errorf("failed to allocate unique session ID")
	}
	row, found, err := loadSessionHeader(ctx, db.reader, id)
	if err != nil {
		return nil, err
	}
	if !found {
		if !create {
			return nil, fmt.Errorf("session not found: %s", id)
		}
		if _, row, err = insert(id); err != nil {
			return nil, err
		}
	}
	return s.cacheSessionLocked(row), nil
}
func (s *Store) Exists(id string) bool {
	if db, err := s.ensureDB(); validateSessionID(id) == nil && err == nil {
		_, ok, _ := queryScalar[int](context.Background(), db.reader, `SELECT 1 FROM sessions WHERE id = ?`, id)
		return ok
	}
	return false
}
func (s *Store) RecentRuntimeConfig(agentKind, excludeID string) (conversationconfig.Config, bool, error) {
	db, err := s.ensureDB()
	if err != nil {
		return conversationconfig.Config{}, false, err
	}
	rows, err := db.reader.QueryContext(context.Background(),
		`SELECT runtime_config_json FROM sessions WHERE id != ? AND runtime_config_revision > 0 AND runtime_config_json != '' ORDER BY updated_at DESC, id ASC`,
		excludeID)
	if err != nil {
		return conversationconfig.Config{}, false, wrapErr("recent runtime config", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cfgJSON string
		if scanErr := rows.Scan(&cfgJSON); scanErr != nil {
			return conversationconfig.Config{}, false, wrapErr("recent runtime config", scanErr)
		}
		if cfg, decErr := decodeJSONString[conversationconfig.Config](cfgJSON); decErr == nil && cfg.AgentKind == agentKind {
			return cfg, true, nil
		}
	}
	return conversationconfig.Config{}, false, wrapErr("recent runtime config", rows.Err())
}
func (s *Store) List(activeID string) ([]SessionMeta, error) {
	db, err := s.ensureDB()
	if err != nil {
		return nil, err
	}
	result := make([]SessionMeta, 0)
	err = eachRow(context.Background(), db.reader, `SELECT s.id, s.title, s.parent_session_id, s.branch_entry_id, s.runtime_config_json, s.runtime_config_revision, s.created_at, s.updated_at, (SELECT COUNT(*) FROM session_entries e WHERE e.session_id = s.id AND e.kind = 'message') FROM sessions s ORDER BY s.updated_at DESC, s.id ASC`,
		nil, func(rows *sql.Rows) error {
			var m SessionMeta
			var cfgJSON string
			var cfgRev, createdNS, updatedNS int64
			if err := rows.Scan(&m.ID, &m.Title, &m.ParentSessionID, &m.BranchEntryID, &cfgJSON, &cfgRev, &createdNS, &updatedNS, &m.MessageCount); err != nil {
				return fmt.Errorf("scan session summary: %w", err)
			}
			m.Title, m.CreatedAt, m.UpdatedAt, m.Active = firstNonEmpty(m.Title, defaultSessionTitle), time.Unix(0, createdNS).UTC(), time.Unix(0, updatedNS).UTC(), m.ID == activeID
			if cfgJSON != "" && cfgRev > 0 {
				if cfg, err := decodeJSONString[conversationconfig.Config](cfgJSON); err == nil {
					m.RuntimeConfig = &cfg
				}
			}
			result = append(result, m)
			return nil
		})
	return result, wrapErr("list sessions", err)
}
func (s *Store) Rename(id, title string) error {
	sess, err := s.GetOrCreate(id)
	if err != nil {
		return err
	}
	return sess.Rename(title)
}
func (s *Store) CheckDelete(id string) error {
	if err := validateSessionID(id); err != nil {
		return err
	}
	db, err := s.ensureDB()
	if err != nil {
		return err
	}
	return checkDeleteDB(context.Background(), db.reader)
}
func checkDeleteDB(ctx context.Context, q sqlQuerier) error {
	if count, _, err := queryScalar[int](ctx, q, `SELECT COUNT(*) FROM sessions`); err != nil {
		return err
	} else if count <= 1 {
		return ErrOnlySession
	}
	return nil
}
func (s *Store) Delete(id string) error {
	if err := validateSessionID(id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deleteSessionsLocked([]string{id}, true)
}
func (s *Store) DeleteByPrefix(prefix string) error {
	if err := validateSessionID(prefix); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.ensureDBLocked()
	if err != nil {
		return err
	}
	ids, err := queryStrings(context.Background(), db.reader, `SELECT id FROM sessions WHERE id LIKE ? ESCAPE '\'`, strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(prefix)+"%")
	if err != nil || len(ids) == 0 {
		return err
	}
	return s.deleteSessionsLocked(ids, false)
}
func (s *Store) deleteSessionsLocked(ids []string, guardLast bool) error {
	db, err := s.ensureDBLocked()
	if err != nil {
		return err
	}
	ctx, removed := context.Background(), false
	if err := db.withWriteTx(ctx, func(conn *sql.Conn) error {
		if guardLast {
			if err := checkDeleteDB(ctx, conn); err != nil {
				return err
			}
		}
		for _, id := range ids {
			if _, err := conn.ExecContext(ctx, `DELETE FROM agent_sessions WHERE session_id = ?`, id); err != nil {
				return err
			}
			if res, err := conn.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id); err != nil {
				return err
			} else if n, _ := res.RowsAffected(); n > 0 {
				removed = true
			}
		}
		db.deferAfterCommit(db.clearRecoveryCache)
		return nil
	}); err != nil {
		return fmt.Errorf("delete conversation: %w", err)
	}
	for _, id := range ids {
		if err := s.closeCachedLocked(id); err != nil {
			return fmt.Errorf("close conversation after deletion: %w", err)
		}
		if err := errors.Join(
			wrapErr("delete conversation tool artifacts", os.RemoveAll(sessionToolArtifactDirectory(filepath.Join(s.dir, id+".jsonl")))),
			wrapErr("delete conversation attachments", agentattachment.RemoveScope(filepath.Dir(s.dir), agentattachment.SessionScope(id))),
		); err != nil {
			if guardLast && removed {
				return fmt.Errorf("%w: %w", ErrDeletionCleanup, err)
			}
			return err
		}
	}
	return nil
}
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	var result error
	for id := range s.cache {
		result = errors.Join(result, s.closeCachedLocked(id))
	}
	if s.db != nil {
		result, s.db = errors.Join(result, s.db.release()), nil
	}
	return result
}
func (s *Store) closeCachedLocked(id string) error {
	key := strings.TrimSpace(id)
	sess := s.cache[key]
	delete(s.cache, key)
	delete(s.used, key)
	return sess.Close()
}
func (s *Store) ActiveID() (string, error) {
	db, err := s.ensureDB()
	if err != nil {
		return "", err
	}
	val, found, err := queryScalar[string](context.Background(), db.reader, `SELECT value FROM store_state WHERE key = 'active_id'`)
	if err == nil && !found {
		return "", os.ErrNotExist
	}
	return val, err
}
func (s *Store) SetActiveID(id string) error {
	if err := validateSessionID(id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.ensureDBLocked()
	if err != nil {
		return err
	}
	ctx, prev := context.Background(), ""
	if err := db.withWriteTx(ctx, func(conn *sql.Conn) error {
		prev, _, _ = queryScalar[string](ctx, conn, `SELECT value FROM store_state WHERE key = 'active_id'`)
		_, err := conn.ExecContext(ctx, `INSERT INTO store_state(key, value) VALUES ('active_id', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, id)
		return err
	}); err != nil {
		return err
	}
	if prev != "" && prev != id {
		return s.closeCachedLocked(prev)
	}
	return nil
}
func (s *Store) cacheSessionLocked(row sessionHeaderRow) *Session {
	sess := &Session{ID: row.ID, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt, dir: s.dir, store: s}
	s.sequence++
	s.cache[row.ID], s.used[row.ID] = sess, s.sequence
	if len(s.cache) > maxResidentSessions {
		victim, oldest := "", uint64(0)
		for c := range s.cache {
			if c != row.ID && (victim == "" || s.used[c] < oldest) {
				victim, oldest = c, s.used[c]
			}
		}
		delete(s.cache, victim)
		delete(s.used, victim)
	}
	return sess
}
func openSessionDB(dir string, create bool) (*sessionDB, error) {
	if dir = strings.TrimSpace(dir); dir == "" {
		return nil, errors.New("session store directory is required")
	}
	cleanDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	dbPath := filepath.Join(cleanDir, sessionDBFilename)
	dbRegistryMu.Lock()
	defer dbRegistryMu.Unlock()
	if db, ok := dbRegistry[dbPath]; ok {
		db.refs++
		return db, nil
	}
	if !create {
		if _, err := os.Stat(dbPath); err != nil && (!errors.Is(err, os.ErrNotExist) || !hasLegacyV09Files(cleanDir)) {
			return nil, err
		}
	}
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		return nil, fmt.Errorf("create session directory: %w", err)
	}
	if err := maybeMigrateV09Dir(cleanDir, dbPath); err != nil {
		return nil, fmt.Errorf("migrate v0.9.0 sessions in %s: %w", cleanDir, err)
	}
	db, err := openRawSessionDB(cleanDir, dbPath)
	if err != nil {
		return nil, err
	}
	if err := maybeRepairV09Migration(cleanDir, dbPath, db); err != nil {
		_ = db.closeNow()
		return nil, fmt.Errorf("repair v0.9.0 sessions in %s: %w", cleanDir, err)
	}
	db.refs, dbRegistry[dbPath] = 1, db
	return db, nil
}
func withExistingDB(dir string, fn func(*sessionDB) error) error {
	db, err := openSessionDB(dir, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer db.release()
	return fn(db)
}
func openRawSessionDB(cleanDir, dbPath string) (*sessionDB, error) {
	baseURI := (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(dbPath), "/")}).String() + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)&"
	openPool := func(params string, conns int) (*sql.DB, error) {
		pool, err := sql.Open("sqlite", baseURI+params)
		if err == nil {
			pool.SetMaxOpenConns(conns)
			pool.SetMaxIdleConns(conns)
		}
		return pool, err
	}
	writer, err := openPool("_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-16384)", 1)
	if err != nil {
		return nil, fmt.Errorf("open session sqlite writer: %w", err)
	}
	var userVer int
	_ = writer.QueryRow(`PRAGMA user_version`).Scan(&userVer)
	if userVer == 0 {
		if _, err := writer.Exec(sessionSchemaSQL); err != nil {
			_ = writer.Close()
			return nil, fmt.Errorf("initialize session sqlite schema: %w", err)
		}
		if _, err := writer.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, sessionSchemaUserVer)); err != nil {
			_ = writer.Close()
			return nil, fmt.Errorf("update session sqlite user_version: %w", err)
		}
	} else {
		if userVer < sessionSchemaUserVer {
			if err := migrateSessionDB(context.Background(), writer, dbPath, userVer); err != nil {
				_ = writer.Close()
				return nil, err
			}
		}
		if _, err := writer.Exec(`CREATE INDEX IF NOT EXISTS idx_entries_session_token_usage ON session_entries(session_id) WHERE kind = 'display' AND role = 'token_usage'`); err != nil {
			slog.Warn("[agents/session] ensure token_usage partial index failed", "path", dbPath, "error", err)
		}
	}
	reader, err := openPool("_pragma=query_only(ON)&_pragma=cache_size(-8192)", 2)
	if err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("open session sqlite reader: %w", err)
	}
	return &sessionDB{
		key: dbPath, dir: cleanDir, path: dbPath, writer: writer, reader: reader,
		recoveryCache: map[string]*agent.RecoveryIndex{}, leases: map[string]chan struct{}{},
	}, nil
}
func (db *sessionDB) release() error {
	if db == nil {
		return nil
	}
	dbRegistryMu.Lock()
	if cur := dbRegistry[db.key]; cur != db {
		dbRegistryMu.Unlock()
		return nil
	} else if cur.refs--; cur.refs > 0 {
		dbRegistryMu.Unlock()
		return nil
	}
	delete(dbRegistry, db.key)
	dbRegistryMu.Unlock()
	return db.closeNow()
}
func (db *sessionDB) closeNow() error {
	db.writeMu.Lock()
	defer db.writeMu.Unlock()
	var result error
	if db.reader != nil {
		result = errors.Join(result, db.reader.Close())
	}
	if db.writer != nil {
		if _, err := db.writer.Exec(`PRAGMA wal_checkpoint(PASSIVE)`); err != nil {
			slog.Warn("[agents/session] sqlite wal checkpoint on close failed", "path", db.path, "error", err)
		}
		result = errors.Join(result, db.writer.Close())
	}
	return result
}
func (db *sessionDB) prepareCtx(ctx context.Context) (context.Context, error) {
	if db == nil {
		return nil, errors.New("session database is closed")
	}
	ctx = cmp.Or(ctx, context.Background())
	return ctx, ctx.Err()
}
func (db *sessionDB) withReadTx(ctx context.Context, fn func(*sql.Tx) error) error {
	ctx, err := db.prepareCtx(ctx)
	if err != nil {
		return err
	}
	tx, err := db.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(tx)
}
func (db *sessionDB) withWriteTx(ctx context.Context, fn func(conn *sql.Conn) error) error {
	ctx, err := db.prepareCtx(ctx)
	if err != nil {
		return err
	}
	db.writeMu.Lock()
	defer db.writeMu.Unlock()
	db.afterCommit = db.afterCommit[:0]
	defer func() { db.afterCommit = db.afterCommit[:0] }()
	conn, err := db.writer.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire sqlite write connection: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("begin sqlite transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err := fn(conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit sqlite transaction: %w", err)
	}
	committed = true
	for _, hook := range db.afterCommit {
		hook()
	}
	return nil
}

// deferAfterCommit registers a callback executed only after the active withWriteTx commits.
// Caller must hold db.writeMu (i.e. be inside withWriteTx).
func (db *sessionDB) deferAfterCommit(fn func()) {
	if db != nil && fn != nil {
		db.afterCommit = append(db.afterCommit, fn)
	}
}
func (db *sessionDB) acquireAgentLease(ctx context.Context, canonicalKey string) (func(), error) {
	ctx = cmp.Or(ctx, context.Background())
	for {
		db.leaseMu.Lock()
		waitCh, busy := db.leases[canonicalKey]
		if !busy {
			done := make(chan struct{})
			db.leases[canonicalKey] = done
			db.leaseMu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					db.leaseMu.Lock()
					if db.leases[canonicalKey] == done {
						delete(db.leases, canonicalKey)
					}
					close(done)
					db.leaseMu.Unlock()
				})
			}, nil
		}
		db.leaseMu.Unlock()
		select {
		case <-waitCh:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
func eachRow(ctx context.Context, q sqlQuerier, query string, args []any, scan func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			if errors.Is(err, errStopScan) {
				return nil
			}
			return err
		}
	}
	return rows.Err()
}
func queryScalar[T any](ctx context.Context, q sqlQuerier, query string, args ...any) (T, bool, error) {
	var v T
	if err := q.QueryRowContext(ctx, query, args...).Scan(&v); errors.Is(err, sql.ErrNoRows) {
		return v, false, nil
	} else {
		return v, err == nil, err
	}
}
func queryStrings(ctx context.Context, q sqlQuerier, query string, args ...any) (out []string, err error) {
	return out, eachRow(ctx, q, query, args, func(rows *sql.Rows) error {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		out = append(out, s)
		return nil
	})
}
func decodeJSON[T any](raw []byte) (T, error)     { var v T; return v, json.Unmarshal(raw, &v) }
func decodeJSONString[T any](s string) (T, error) { return decodeJSON[T]([]byte(s)) }
func encodeJSONString(v any) (string, error)      { raw, err := json.Marshal(v); return string(raw), err }
func convertViaJSON[T any](v any) (T, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		var zero T
		return zero, err
	}
	return decodeJSON[T](raw)
}
func decodeOptJSON[T any](s, name string) (*T, error) {
	if s == "" {
		return nil, nil
	}
	v, err := decodeJSONString[T](s)
	if err != nil {
		return nil, fmt.Errorf("decode %s: %w", name, err)
	}
	return &v, nil
}
func (h sessionHeaderRow) runtimeConfigSnapshot() (conversationconfig.Snapshot, bool) {
	if h.RuntimeConfig == nil || h.RuntimeConfigRevision == 0 {
		return conversationconfig.Snapshot{}, false
	}
	return conversationconfig.Snapshot{Config: h.RuntimeConfig.Clone(), Revision: h.RuntimeConfigRevision}, true
}
func (h *sessionHeaderRow) appendMessageTx(ctx context.Context, exec sqlExecer, kind string, msg *agentschema.Message, meta MessageMetadata, commitHash string, createdAt time.Time, deriveTitle bool) error {
	h.ContextRevision++
	meta = sanitizeMessageMetadata(meta)
	meta.ContextRevision = h.ContextRevision
	if deriveTitle {
		h.Title = maybeDeriveTitle(h.Title, msg, meta.DisplayContent)
	}
	seq, err := insertMessageEntry(ctx, exec, h.ID, kind, msg, meta, commitHash, createdAt)
	if err == nil && seq > h.LastContextSeq {
		h.LastContextSeq = seq
	}
	return err
}
func insertJSONEntry(ctx context.Context, exec sqlExecer, e entryInsert, payload any) (int64, error) {
	if payload != nil {
		var err error
		if e.PayloadJSON, err = encodeJSONString(payload); err != nil {
			return 0, err
		}
	}
	if e.Kind != entryKindContextBatch {
		e.BatchSeq = -1
	}
	res, err := exec.ExecContext(ctx, `INSERT INTO session_entries (session_id, entry_id, kind, role, run_id, command_id, operation_id, cycle, commit_hash, batch_seq, context_revision, is_visible, is_canonical, search_text, payload_json, overlay_json, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?)`,
		e.SessionID, e.EntryID, e.Kind, e.Role, e.RunID, e.CommandID, e.OperationID, e.Cycle,
		e.CommitHash, e.BatchSeq, int64(e.ContextRevision), boolInt(e.IsVisible), boolInt(e.IsCanonical),
		e.SearchText, e.PayloadJSON, e.CreatedAt.UnixNano())
	if err != nil {
		return 0, err
	}
	seq, _ := res.LastInsertId()
	return seq, nil
}
func upsertSessionHeaderTx(ctx context.Context, exec sqlExecer, row sessionHeaderRow) error {
	var cfgJSON, intrJSON string
	var cfgRev int64
	var err error
	if row.RuntimeConfig != nil {
		if cfgJSON, err = encodeJSONString(row.RuntimeConfig.Clone()); err != nil {
			return err
		}
		cfgRev = max(1, int64(row.RuntimeConfigRevision))
	}
	if row.PendingInterrupt != nil && row.PendingInterrupt.Status == InterruptionPending {
		if intrJSON, err = encodeJSONString(row.PendingInterrupt); err != nil {
			return err
		}
	}
	row.LastContextSeq = max(row.LastContextSeq, row.ClearAfterSeq, row.ExternalCheckpointSeq)
	_, err = exec.ExecContext(ctx, `INSERT INTO sessions (id, incarnation, title, parent_session_id, branch_entry_id, runtime_config_json, runtime_config_revision, context_revision, clear_after_seq, last_context_seq, external_checkpoint_seq, pending_interrupt_json, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET incarnation = excluded.incarnation, title = excluded.title, runtime_config_json = excluded.runtime_config_json, runtime_config_revision = excluded.runtime_config_revision, context_revision = excluded.context_revision, clear_after_seq = excluded.clear_after_seq, last_context_seq = excluded.last_context_seq, external_checkpoint_seq = excluded.external_checkpoint_seq, pending_interrupt_json = excluded.pending_interrupt_json, created_at = excluded.created_at, updated_at = excluded.updated_at`,
		row.ID, row.Incarnation, row.Title, row.ParentSessionID, row.BranchEntryID,
		cfgJSON, cfgRev, int64(row.ContextRevision), row.ClearAfterSeq, row.LastContextSeq, row.ExternalCheckpointSeq, intrJSON, row.CreatedAt.UnixNano(), row.UpdatedAt.UnixNano())
	return err
}
func loadSessionHeader(ctx context.Context, q sqlQuerier, id string) (sessionHeaderRow, bool, error) {
	var row sessionHeaderRow
	var cfgJSON, intrJSON string
	var cfgRev, ctxRev, clearSeq, lastCtxSeq, extCkptSeq, createdNS, updatedNS int64
	if err := q.QueryRowContext(ctx, `SELECT id, incarnation, title, parent_session_id, branch_entry_id, runtime_config_json, runtime_config_revision, context_revision, clear_after_seq, last_context_seq, external_checkpoint_seq, pending_interrupt_json, created_at, updated_at FROM sessions WHERE id = ?`, id).
		Scan(&row.ID, &row.Incarnation, &row.Title, &row.ParentSessionID, &row.BranchEntryID, &cfgJSON, &cfgRev, &ctxRev, &clearSeq, &lastCtxSeq, &extCkptSeq, &intrJSON, &createdNS, &updatedNS); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sessionHeaderRow{}, false, nil
		}
		return sessionHeaderRow{}, false, err
	}
	row.RuntimeConfigRevision, row.ContextRevision, row.ClearAfterSeq, row.LastContextSeq, row.ExternalCheckpointSeq = uint64(cfgRev), uint64(ctxRev), clearSeq, lastCtxSeq, extCkptSeq
	row.CreatedAt, row.UpdatedAt = time.Unix(0, createdNS).UTC(), time.Unix(0, updatedNS).UTC()
	var err1, err2 error
	row.RuntimeConfig, err1 = decodeOptJSON[conversationconfig.Config](cfgJSON, "session runtime config")
	row.PendingInterrupt, err2 = decodeOptJSON[Interruption](intrJSON, "session interruption")
	return row, err1 == nil && err2 == nil, errors.Join(err1, err2)
}
func requireSessionHeader(ctx context.Context, q sqlQuerier, id string) (sessionHeaderRow, error) {
	header, found, err := loadSessionHeader(ctx, q, id)
	if err == nil && !found {
		return sessionHeaderRow{}, fmt.Errorf("%w: %s", ErrStoredSessionNotFound, id)
	}
	return header, err
}
func revisionConflictErr(expected, current uint64) error {
	return fmt.Errorf("%w: expected=%d current=%d", ErrContextRevisionConflict, expected, current)
}
func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
func wrapErr(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", op, err)
}
func nonZeroTime(ts, fallback time.Time) time.Time {
	if ts.IsZero() {
		return fallback
	}
	return ts
}
func cloneConfigPtr(cfg *conversationconfig.Config) *conversationconfig.Config {
	if cfg == nil {
		return nil
	}
	c := cfg.Clone()
	return &c
}
