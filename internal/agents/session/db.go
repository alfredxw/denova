package session

import (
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

	"denova/internal/agents/conversationconfig"

	agentschema "github.com/alfredxw/denova/agent/schema"
	_ "modernc.org/sqlite"
)

const (
	sessionDBFilename    = "sessions.db"
	sessionSchemaVersion = "1"
)

const sessionSchemaSQL = `
CREATE TABLE IF NOT EXISTS schema_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS store_state (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sessions (
	id TEXT PRIMARY KEY, incarnation TEXT NOT NULL, title TEXT NOT NULL DEFAULT '',
	parent_session_id TEXT NOT NULL DEFAULT '', branch_entry_id TEXT NOT NULL DEFAULT '',
	runtime_config_json TEXT NOT NULL DEFAULT '', runtime_config_revision INTEGER NOT NULL DEFAULT 0,
	context_revision INTEGER NOT NULL DEFAULT 0, clear_after_seq INTEGER NOT NULL DEFAULT 0,
	pending_interrupt_json TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_updated ON sessions(updated_at DESC);
CREATE TABLE IF NOT EXISTS session_entries (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
	entry_id TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, role TEXT NOT NULL DEFAULT '',
	run_id TEXT NOT NULL DEFAULT '', command_id TEXT NOT NULL DEFAULT '',
	operation_id TEXT NOT NULL DEFAULT '', cycle INTEGER NOT NULL DEFAULT 0,
	commit_hash TEXT NOT NULL DEFAULT '', batch_seq INTEGER NOT NULL DEFAULT -1,
	context_revision INTEGER NOT NULL DEFAULT 0, is_visible INTEGER NOT NULL DEFAULT 0,
	is_canonical INTEGER NOT NULL DEFAULT 0, search_text TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL, overlay_json TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_entries_session_seq       ON session_entries(session_id, seq);
CREATE INDEX IF NOT EXISTS idx_entries_session_visible   ON session_entries(session_id, is_visible, seq DESC);
CREATE INDEX IF NOT EXISTS idx_entries_session_canonical ON session_entries(session_id, is_canonical, seq ASC);
CREATE INDEX IF NOT EXISTS idx_entries_session_entry_id  ON session_entries(session_id, entry_id) WHERE entry_id != '';
CREATE INDEX IF NOT EXISTS idx_entries_session_cmd       ON session_entries(session_id, command_id) WHERE command_id != '';
CREATE INDEX IF NOT EXISTS idx_entries_session_ext       ON session_entries(session_id, kind, seq ASC) WHERE kind = 'external';
CREATE TABLE IF NOT EXISTS session_kv_records (
	session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
	key TEXT NOT NULL, revision INTEGER NOT NULL, value_json TEXT NOT NULL, updated_at INTEGER NOT NULL,
	PRIMARY KEY (session_id, key)
);
CREATE TABLE IF NOT EXISTS agent_sessions (
	canonical_key TEXT PRIMARY KEY, key_json TEXT NOT NULL, session_id TEXT NOT NULL DEFAULT '',
	is_child INTEGER NOT NULL DEFAULT 0, revision INTEGER NOT NULL DEFAULT 0,
	recovery_json TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_agent_sessions_session ON agent_sessions(session_id) WHERE session_id != '';
CREATE INDEX IF NOT EXISTS idx_agent_sessions_child   ON agent_sessions(is_child);
CREATE TABLE IF NOT EXISTS agent_log_records (
	canonical_key TEXT NOT NULL REFERENCES agent_sessions(canonical_key) ON DELETE CASCADE,
	revision INTEGER NOT NULL, kind TEXT NOT NULL, version INTEGER NOT NULL,
	after_entry_seq INTEGER NOT NULL DEFAULT 0, data_json TEXT NOT NULL,
	PRIMARY KEY (canonical_key, revision)
);
CREATE TABLE IF NOT EXISTS agent_capabilities (
	canonical_key TEXT NOT NULL REFERENCES agent_sessions(canonical_key) ON DELETE CASCADE,
	capability TEXT NOT NULL, state_json TEXT NOT NULL, revision INTEGER NOT NULL,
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
	key, dir, path string
	writer, reader *sql.DB
	writeMu        sync.Mutex
	leaseMu        sync.Mutex
	leases         map[string]chan struct{}
}

type dbRegistryEntry struct {
	db   *sessionDB
	refs int
}

var (
	dbRegistryMu sync.Mutex
	dbRegistry   = make(map[string]*dbRegistryEntry)
	errStopScan  = errors.New("stop scan")
)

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

func canonicalDBPath(dir string) (string, error) {
	if dir = strings.TrimSpace(dir); dir == "" {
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
	params := "_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	if readOnly {
		params = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=query_only(ON)"
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String() + "?" + params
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
		if _, dbErr := os.Stat(dbPath); errors.Is(dbErr, os.ErrNotExist) {
			if !hasLegacyV09Files(cleanDir) {
				return nil, os.ErrNotExist
			}
		} else if dbErr != nil {
			return nil, dbErr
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
	return &sessionDB{key: dbPath, dir: cleanDir, path: dbPath, writer: writer, reader: reader, leases: make(map[string]chan struct{})}, nil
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
	ctx = defaultContext(ctx)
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

// acquireAgentLease serializes exclusive writer access per canonical Agent Session key.
func (db *sessionDB) acquireAgentLease(ctx context.Context, canonicalKey string) (func(), error) {
	ctx = defaultContext(ctx)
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

type entryInsert struct {
	SessionID, EntryID, Kind, Role, RunID, CommandID, OperationID, CommitHash string
	Cycle, BatchSeq                                                           int
	ContextRevision                                                           uint64
	IsVisible, IsCanonical                                                    bool
	SearchText, PayloadJSON                                                   string
	CreatedAt                                                                 time.Time
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func insertSessionEntry(ctx context.Context, exec sqlExecer, e entryInsert) (int64, error) {
	res, err := exec.ExecContext(ctx, `
		INSERT INTO session_entries (
			session_id, entry_id, kind, role, run_id, command_id, operation_id, cycle,
			commit_hash, batch_seq, context_revision, is_visible, is_canonical,
			search_text, payload_json, overlay_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?)
	`, e.SessionID, e.EntryID, e.Kind, e.Role, e.RunID, e.CommandID, e.OperationID, e.Cycle,
		e.CommitHash, e.BatchSeq, int64(e.ContextRevision), boolInt(e.IsVisible), boolInt(e.IsCanonical),
		e.SearchText, e.PayloadJSON, e.CreatedAt.UnixNano())
	if err != nil {
		return 0, err
	}
	seq, _ := res.LastInsertId()
	return seq, nil
}

func insertMessageEntry(ctx context.Context, exec sqlExecer, sessionID, kind string, msg *agentschema.Message, meta MessageMetadata, commitHash string, createdAt time.Time) error {
	raw, err := json.Marshal(messageEntryPayload{Type: kind, CreatedAt: createdAt, Message: *msg, MessageMetadata: meta})
	if err != nil {
		return err
	}
	visible, searchText := kind == entryKindMessage, ""
	if visible && !meta.SubAgent && (msg.Role == agentschema.User || msg.Role == agentschema.Assistant) {
		content := msg.Content
		if meta.DisplayContent != "" {
			content = meta.DisplayContent
		}
		searchText = strings.Join(strings.Fields(content), " ")
	}
	_, err = insertSessionEntry(ctx, exec, entryInsert{
		SessionID: sessionID, EntryID: meta.MessageID, Kind: kind, Role: string(msg.Role), RunID: meta.RunID,
		CommandID: meta.AgentCommandID, OperationID: meta.AgentOperationID, Cycle: meta.AgentCycle,
		CommitHash: commitHash, BatchSeq: -1, ContextRevision: meta.ContextRevision,
		IsVisible: visible, IsCanonical: true, SearchText: searchText, PayloadJSON: string(raw), CreatedAt: createdAt,
	})
	return err
}

func insertContextBatchEntryTx(ctx context.Context, exec sqlExecer, sessionID string, batch contextBatchPayload, createdAt time.Time) error {
	batch.Type = entryKindContextBatch
	raw, err := json.Marshal(batch)
	if err != nil {
		return err
	}
	_, err = insertSessionEntry(ctx, exec, entryInsert{
		SessionID: sessionID, Kind: entryKindContextBatch,
		CommandID: batch.Identity.CommandID, OperationID: batch.Identity.OperationID, Cycle: batch.Identity.Cycle,
		BatchSeq: batch.Sequence, ContextRevision: batch.ContextRevision,
		IsCanonical: true, PayloadJSON: string(raw), CreatedAt: createdAt,
	})
	return err
}

func insertClearEntryTx(ctx context.Context, exec sqlExecer, sessionID string, marker clearEntryPayload, createdAt time.Time) (int64, error) {
	marker.Type = entryKindClear
	raw, err := json.Marshal(marker)
	if err != nil {
		return 0, err
	}
	return insertSessionEntry(ctx, exec, entryInsert{
		SessionID: sessionID, Kind: entryKindClear, BatchSeq: -1,
		ContextRevision: marker.ContextRevision, IsVisible: true, PayloadJSON: string(raw), CreatedAt: createdAt,
	})
}

func insertSessionRow(ctx context.Context, db *sessionDB, id, title string, seed *conversationconfig.Config) (bool, sessionHeaderRow, error) {
	now, incarnation := time.Now().UTC(), newSessionJournalIncarnationID()
	cfgJSON, cfgRev, err := marshalSeedConfig(seed)
	if err != nil {
		return false, sessionHeaderRow{}, err
	}
	var created bool
	var out sessionHeaderRow
	err = db.withWriteTx(ctx, func(conn *sql.Conn) error {
		if existing, found, err := loadSessionHeader(ctx, conn, id); err != nil || found {
			out = existing
			return err
		}
		if _, err := conn.ExecContext(ctx, `
			INSERT INTO sessions (
				id, incarnation, title, parent_session_id, branch_entry_id,
				runtime_config_json, runtime_config_revision, context_revision,
				clear_after_seq, pending_interrupt_json, created_at, updated_at
			) VALUES (?, ?, ?, '', '', ?, ?, 0, 0, '', ?, ?)
		`, id, incarnation, title, cfgJSON, cfgRev, now.UnixNano(), now.UnixNano()); err != nil {
			return err
		}
		created = true
		out = sessionHeaderRow{
			ID: id, Incarnation: incarnation, Title: title,
			RuntimeConfig: cloneConfigPtr(seed), RuntimeConfigRevision: uint64(cfgRev),
			CreatedAt: now, UpdatedAt: now,
		}
		return nil
	})
	return created, out, err
}

func marshalSeedConfig(seed *conversationconfig.Config) (string, int64, error) {
	if seed == nil {
		return "", 0, nil
	}
	raw, err := json.Marshal(seed.Clone())
	return string(raw), 1, err
}

func loadSessionHeader(ctx context.Context, q sqlQuerier, id string) (sessionHeaderRow, bool, error) {
	var row sessionHeaderRow
	var cfgJSON, intrJSON string
	var cfgRev, ctxRev, clearSeq, createdNS, updatedNS int64
	err := q.QueryRowContext(ctx, `
		SELECT id, incarnation, title, parent_session_id, branch_entry_id,
		       runtime_config_json, runtime_config_revision, context_revision,
		       clear_after_seq, pending_interrupt_json, created_at, updated_at
		FROM sessions WHERE id = ?
	`, id).Scan(
		&row.ID, &row.Incarnation, &row.Title, &row.ParentSessionID, &row.BranchEntryID,
		&cfgJSON, &cfgRev, &ctxRev, &clearSeq, &intrJSON, &createdNS, &updatedNS,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return sessionHeaderRow{}, false, nil
	}
	if err != nil {
		return sessionHeaderRow{}, false, err
	}
	row.RuntimeConfigRevision, row.ContextRevision, row.ClearAfterSeq = uint64(cfgRev), uint64(ctxRev), clearSeq
	row.CreatedAt, row.UpdatedAt = time.Unix(0, createdNS).UTC(), time.Unix(0, updatedNS).UTC()
	if cfgJSON != "" {
		var cfg conversationconfig.Config
		if err := json.Unmarshal([]byte(cfgJSON), &cfg); err != nil {
			return sessionHeaderRow{}, false, fmt.Errorf("decode session runtime config: %w", err)
		}
		row.RuntimeConfig = &cfg
	}
	if intrJSON != "" {
		var intr Interruption
		if err := json.Unmarshal([]byte(intrJSON), &intr); err != nil {
			return sessionHeaderRow{}, false, fmt.Errorf("decode session interruption: %w", err)
		}
		row.PendingInterrupt = &intr
	}
	return row, true, nil
}

func defaultContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func clampUpdatedAt(ts, floor time.Time) time.Time {
	if ts.Before(floor) {
		return floor
	}
	return ts
}

func maybeDeriveTitle(currentTitle string, msg *agentschema.Message, displayContent string) string {
	if (currentTitle == "" || currentTitle == defaultSessionTitle) && msg != nil && msg.Role == agentschema.User && strings.TrimSpace(msg.Content) != "" {
		if displayContent != "" {
			return deriveTitle(displayContent)
		}
		return deriveTitle(msg.Content)
	}
	return currentTitle
}

func validateRawMessage(index int, msg *agentschema.Message) error {
	if msg == nil {
		return fmt.Errorf("session message %d is nil", index)
	}
	if msg.Role == "" && strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0 {
		return fmt.Errorf("session message %d requires role, content, or tool_calls", index)
	}
	return nil
}

func cloneConfigPtr(cfg *conversationconfig.Config) *conversationconfig.Config {
	if cfg == nil {
		return nil
	}
	cloned := cfg.Clone()
	return &cloned
}

func escapeSQLLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
