package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

const (
	sessionDBFilename    = "sessions.db"
	sessionSchemaVersion = "1"
)

const sessionSchemaSQL = `
CREATE TABLE IF NOT EXISTS schema_meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS store_state (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
	id                      TEXT PRIMARY KEY,
	incarnation             TEXT NOT NULL,
	title                   TEXT NOT NULL DEFAULT '',
	parent_session_id       TEXT NOT NULL DEFAULT '',
	branch_entry_id         TEXT NOT NULL DEFAULT '',
	runtime_config_json     TEXT NOT NULL DEFAULT '',
	runtime_config_revision INTEGER NOT NULL DEFAULT 0,
	context_revision        INTEGER NOT NULL DEFAULT 0,
	clear_after_seq         INTEGER NOT NULL DEFAULT 0,
	pending_interrupt_json  TEXT NOT NULL DEFAULT '',
	created_at              INTEGER NOT NULL,
	updated_at              INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_updated ON sessions(updated_at DESC);

CREATE TABLE IF NOT EXISTS session_entries (
	seq              INTEGER PRIMARY KEY AUTOINCREMENT,
	session_id       TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
	entry_id         TEXT NOT NULL DEFAULT '',
	kind             TEXT NOT NULL,
	role             TEXT NOT NULL DEFAULT '',
	run_id           TEXT NOT NULL DEFAULT '',
	command_id       TEXT NOT NULL DEFAULT '',
	operation_id     TEXT NOT NULL DEFAULT '',
	cycle            INTEGER NOT NULL DEFAULT 0,
	commit_hash      TEXT NOT NULL DEFAULT '',
	batch_seq        INTEGER NOT NULL DEFAULT -1,
	context_revision INTEGER NOT NULL DEFAULT 0,
	is_visible       INTEGER NOT NULL DEFAULT 0,
	is_canonical     INTEGER NOT NULL DEFAULT 0,
	search_text      TEXT NOT NULL DEFAULT '',
	payload_json     TEXT NOT NULL,
	overlay_json     TEXT NOT NULL DEFAULT '',
	created_at       INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_entries_session_seq       ON session_entries(session_id, seq);
CREATE INDEX IF NOT EXISTS idx_entries_session_visible   ON session_entries(session_id, is_visible, seq DESC);
CREATE INDEX IF NOT EXISTS idx_entries_session_canonical ON session_entries(session_id, is_canonical, seq ASC);
CREATE INDEX IF NOT EXISTS idx_entries_session_entry_id  ON session_entries(session_id, entry_id) WHERE entry_id != '';
CREATE INDEX IF NOT EXISTS idx_entries_session_cmd       ON session_entries(session_id, command_id) WHERE command_id != '';
CREATE INDEX IF NOT EXISTS idx_entries_session_ext       ON session_entries(session_id, kind, seq ASC) WHERE kind = 'external';

CREATE TABLE IF NOT EXISTS session_kv_records (
	session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
	key        TEXT NOT NULL,
	revision   INTEGER NOT NULL,
	value_json TEXT NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (session_id, key)
);

CREATE TABLE IF NOT EXISTS agent_sessions (
	canonical_key TEXT PRIMARY KEY,
	key_json      TEXT NOT NULL,
	session_id    TEXT NOT NULL DEFAULT '',
	is_child      INTEGER NOT NULL DEFAULT 0,
	revision      INTEGER NOT NULL DEFAULT 0,
	recovery_json TEXT NOT NULL DEFAULT '',
	updated_at    INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_agent_sessions_session ON agent_sessions(session_id) WHERE session_id != '';
CREATE INDEX IF NOT EXISTS idx_agent_sessions_child   ON agent_sessions(is_child);

CREATE TABLE IF NOT EXISTS agent_log_records (
	canonical_key   TEXT NOT NULL REFERENCES agent_sessions(canonical_key) ON DELETE CASCADE,
	revision        INTEGER NOT NULL,
	kind            TEXT NOT NULL,
	version         INTEGER NOT NULL,
	after_entry_seq INTEGER NOT NULL DEFAULT 0,
	data_json       TEXT NOT NULL,
	PRIMARY KEY (canonical_key, revision)
);

CREATE TABLE IF NOT EXISTS agent_capabilities (
	canonical_key TEXT NOT NULL REFERENCES agent_sessions(canonical_key) ON DELETE CASCADE,
	capability    TEXT NOT NULL,
	state_json    TEXT NOT NULL,
	revision      INTEGER NOT NULL,
	PRIMARY KEY (canonical_key, capability)
);
`

type sqlQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type sqlExecer interface {
	sqlQuerier
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type sessionDB struct {
	key     string
	dir     string
	path    string
	writer  *sql.DB
	reader  *sql.DB
	writeMu sync.Mutex

	leaseMu sync.Mutex
	leases  map[string]chan struct{}
}

type dbRegistryEntry struct {
	db   *sessionDB
	refs int
}

var (
	dbRegistryMu sync.Mutex
	dbRegistry   = make(map[string]*dbRegistryEntry)
)

func canonicalDBPath(dir string) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return "", errors.New("session store directory is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Clean(abs), sessionDBFilename), nil
}

func sqliteURI(absPath string, readOnly bool) string {
	slashed := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	u := &url.URL{Scheme: "file", Path: slashed}
	params := "_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)"
	if readOnly {
		params += "&_pragma=query_only(ON)"
	} else {
		params += "&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	}
	return u.String() + "?" + params
}

// openSessionDB opens or reuses the shared SQLite handle for one sessions dir.
// If create is false and neither sessions.db nor legacy v0.9.0 JSONL files
// exist, it returns os.ErrNotExist without creating any files.
func openSessionDB(dir string, create bool) (*sessionDB, error) {
	dbPath, err := canonicalDBPath(dir)
	if err != nil {
		return nil, err
	}
	cleanDir := filepath.Dir(dbPath)

	dbRegistryMu.Lock()
	defer dbRegistryMu.Unlock()

	if entry, ok := dbRegistry[dbPath]; ok {
		entry.refs++
		return entry.db, nil
	}

	if !create {
		_, dbErr := os.Stat(dbPath)
		if errors.Is(dbErr, os.ErrNotExist) && !hasLegacyV09Files(cleanDir) {
			return nil, os.ErrNotExist
		}
		if dbErr != nil && !errors.Is(dbErr, os.ErrNotExist) {
			return nil, dbErr
		}
	}

	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		return nil, fmt.Errorf("create session directory: %w", err)
	}

	// Run one-shot backed-up migration from v0.9.0 JSONL files before opening
	// the live pool when sessions.db does not yet exist.
	if err := maybeMigrateV09Dir(cleanDir, dbPath); err != nil {
		return nil, fmt.Errorf("migrate v0.9.0 sessions in %s: %w", cleanDir, err)
	}

	db, err := openRawSessionDB(cleanDir, dbPath)
	if err != nil {
		return nil, err
	}
	dbRegistry[dbPath] = &dbRegistryEntry{db: db, refs: 1}
	return db, nil
}

func openRawSessionDB(cleanDir, dbPath string) (*sessionDB, error) {
	writer, err := sql.Open("sqlite", sqliteURI(dbPath, false))
	if err != nil {
		return nil, fmt.Errorf("open session sqlite writer: %w", err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)

	if _, err := writer.Exec(sessionSchemaSQL); err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("initialize session sqlite schema: %w", err)
	}
	if _, err := writer.Exec(`INSERT OR IGNORE INTO schema_meta(key, value) VALUES ('schema_version', ?)`, sessionSchemaVersion); err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("record session schema version: %w", err)
	}

	reader, err := sql.Open("sqlite", sqliteURI(dbPath, true))
	if err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("open session sqlite reader: %w", err)
	}
	reader.SetMaxOpenConns(4)
	reader.SetMaxIdleConns(4)

	return &sessionDB{
		key:    dbPath,
		dir:    cleanDir,
		path:   dbPath,
		writer: writer,
		reader: reader,
		leases: make(map[string]chan struct{}),
	}, nil
}

func (db *sessionDB) release() error {
	if db == nil {
		return nil
	}
	dbRegistryMu.Lock()
	entry, ok := dbRegistry[db.key]
	if !ok || entry.db != db {
		dbRegistryMu.Unlock()
		return nil
	}
	entry.refs--
	if entry.refs > 0 {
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
		if _, err := db.writer.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			slog.Warn("[agents/session] sqlite wal checkpoint on close failed", "path", db.path, "error", err)
		}
		result = errors.Join(result, db.writer.Close())
	}
	return result
}

func (db *sessionDB) withWriteTx(ctx context.Context, fn func(conn *sql.Conn) error) error {
	if db == nil {
		return errors.New("session database is closed")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	db.writeMu.Lock()
	defer db.writeMu.Unlock()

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
	return nil
}

// acquireAgentLease serializes exclusive writer access per canonical Agent
// Session key within this process.
func (db *sessionDB) acquireAgentLease(ctx context.Context, canonicalKey string) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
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
