package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	agentattachment "denova/internal/agents/attachment"
	"denova/internal/agents/conversationconfig"
)

const maxResidentSessions = 32

var (
	ErrOnlySession = errors.New("cannot delete the only conversation")
	// ErrDeletionCleanup means the canonical session row was removed, but
	// auxiliary artifact/attachment cleanup failed.
	ErrDeletionCleanup = errors.New("conversation deleted with cleanup errors")
	// ErrSessionClosed reports mutations attempted after Session.Close.
	ErrSessionClosed = errors.New("session is closed")
	// ErrStoredSessionNotFound reports that a standalone stored session does not exist.
	ErrStoredSessionNotFound = errors.New("stored session not found")
)

// Store manages durable conversation persistence backed by SQLite WAL.
type Store struct {
	dir      string
	mu       sync.Mutex
	db       *sessionDB
	cache    map[string]*Session
	used     map[string]uint64
	sequence uint64
}

// NewStore opens or creates the SQLite session store inside dir.
func NewStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create session directory: %w", err)
	}
	db, err := openSessionDB(dir, true)
	if err != nil {
		return nil, err
	}
	return &Store{
		dir:   db.dir,
		db:    db,
		cache: make(map[string]*Session),
		used:  make(map[string]uint64),
	}, nil
}

func (s *Store) ensureDBLocked() (*sessionDB, error) {
	if s.db != nil {
		return s.db, nil
	}
	db, err := openSessionDB(s.dir, true)
	if err != nil {
		return nil, err
	}
	s.db = db
	return db, nil
}

func (s *Store) ensureDB() (*sessionDB, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensureDBLocked()
}

// GetOrCreate returns the session with id, creating it if missing.
func (s *Store) GetOrCreate(id string) (*Session, error) {
	if err := validateSessionID(id); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getOrCreateLocked(id, nil)
}

// GetOrCreateWithRuntimeConfig creates a new session with an atomic initial
// runtime snapshot, or initializes an existing session that predates it.
func (s *Store) GetOrCreateWithRuntimeConfig(id string, seed conversationconfig.Config) (*Session, error) {
	if err := validateSessionID(id); err != nil {
		return nil, err
	}
	if err := conversationconfig.ValidateShape(seed, seed.AgentKind); err != nil {
		return nil, err
	}
	s.mu.Lock()
	sess, err := s.getOrCreateLocked(id, &seed)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if _, err := sess.EnsureRuntimeConfig(seed); err != nil {
		return nil, err
	}
	return sess, nil
}

// Get returns an existing session by id.
func (s *Store) Get(id string) (*Session, error) {
	if err := validateSessionID(id); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked(id)
}

// Exists reports whether a durable session with id is present.
func (s *Store) Exists(id string) bool {
	if err := validateSessionID(id); err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.existsLocked(id)
}

// Create creates a new conversation session.
func (s *Store) Create(title string) (*Session, error) {
	return s.create(title, nil)
}

// CreateWithRuntimeConfig creates a new conversation with an atomic initial runtime config.
func (s *Store) CreateWithRuntimeConfig(title string, seed conversationconfig.Config) (*Session, error) {
	if err := conversationconfig.ValidateShape(seed, seed.AgentKind); err != nil {
		return nil, err
	}
	return s.create(title, &seed)
}

func (s *Store) create(title string, seed *conversationconfig.Config) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	db, err := s.ensureDBLocked()
	if err != nil {
		return nil, err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = defaultSessionTitle
	}
	for i := 0; i < 5; i++ {
		id := newSessionID()
		created, row, err := insertSessionRow(context.Background(), db, id, title, seed)
		if err != nil {
			return nil, err
		}
		if !created {
			continue
		}
		sess := s.wrapSession(row)
		s.cacheSessionLocked(id, sess)
		return sess, nil
	}
	return nil, fmt.Errorf("failed to allocate unique session ID")
}

// RecentRuntimeConfig returns the most recently updated runtime config for one Agent kind.
func (s *Store) RecentRuntimeConfig(agentKind, excludeID string) (conversationconfig.Config, bool, error) {
	metas, err := s.List("")
	if err != nil {
		return conversationconfig.Config{}, false, err
	}
	for _, meta := range metas {
		if meta.ID == excludeID || meta.RuntimeConfig == nil {
			continue
		}
		if meta.RuntimeConfig.AgentKind == agentKind {
			return *meta.RuntimeConfig, true, nil
		}
	}
	return conversationconfig.Config{}, false, nil
}

// GetActiveOrCreate returns the last active session, falling back to default.
func (s *Store) GetActiveOrCreate() (*Session, error) {
	activeID, _ := s.ActiveID()
	if activeID == "" || !s.Exists(activeID) {
		activeID = defaultSessionID
	}
	sess, err := s.GetOrCreate(activeID)
	if err != nil {
		return nil, err
	}
	if err := s.SetActiveID(sess.ID); err != nil {
		return nil, err
	}
	return sess, nil
}

// List returns all conversation summaries ordered by updated_at descending.
func (s *Store) List(activeID string) ([]SessionMeta, error) {
	return s.listByFilter("", activeID)
}

// ListByPrefix returns conversation summaries whose IDs start with prefix.
func (s *Store) ListByPrefix(prefix string) ([]SessionMeta, error) {
	if err := validateSessionID(prefix); err != nil {
		return nil, err
	}
	activeID, _ := s.ActiveID()
	return s.listByFilter(prefix, activeID)
}

func (s *Store) listByFilter(prefix, activeID string) ([]SessionMeta, error) {
	db, err := s.ensureDB()
	if err != nil {
		return nil, err
	}
	query := `
		SELECT
			s.id,
			s.title,
			s.parent_session_id,
			s.branch_entry_id,
			s.runtime_config_json,
			s.runtime_config_revision,
			s.created_at,
			s.updated_at,
			(SELECT COUNT(*) FROM session_entries e WHERE e.session_id = s.id AND e.kind = 'message') AS message_count
		FROM sessions s
	`
	var args []any
	if prefix != "" {
		query += ` WHERE s.id LIKE ? ESCAPE '\'`
		args = append(args, escapeSQLLike(prefix)+"%")
	}
	query += ` ORDER BY s.updated_at DESC, s.id ASC`

	rows, err := db.reader.QueryContext(context.Background(), query, args...)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()

	result := make([]SessionMeta, 0)
	for rows.Next() {
		var (
			id, title, parentID, branchEntryID, cfgJSON string
			cfgRev                                      int64
			createdNS, updatedNS                        int64
			msgCount                                    int
		)
		if err := rows.Scan(&id, &title, &parentID, &branchEntryID, &cfgJSON, &cfgRev, &createdNS, &updatedNS, &msgCount); err != nil {
			return nil, fmt.Errorf("scan session summary: %w", err)
		}
		if strings.TrimSpace(title) == "" {
			title = defaultSessionTitle
		}
		meta := SessionMeta{
			ID:              id,
			Title:           title,
			ParentSessionID: parentID,
			BranchEntryID:   branchEntryID,
			CreatedAt:       time.Unix(0, createdNS).UTC(),
			UpdatedAt:       time.Unix(0, updatedNS).UTC(),
			Active:          id == activeID,
			MessageCount:    msgCount,
		}
		if cfgJSON != "" && cfgRev > 0 {
			var cfg conversationconfig.Config
			if err := json.Unmarshal([]byte(cfgJSON), &cfg); err == nil {
				meta.RuntimeConfig = &cfg
			}
		}
		result = append(result, meta)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// Rename updates a conversation's title.
func (s *Store) Rename(id, title string) error {
	sess, err := s.GetOrCreate(id)
	if err != nil {
		return err
	}
	return sess.Rename(title)
}

// CheckDelete verifies that at least two conversations exist before deleting one.
func (s *Store) CheckDelete(id string) error {
	if err := validateSessionID(id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.ensureDBLocked()
	if err != nil {
		return err
	}
	return checkDeleteDB(context.Background(), db.reader)
}

func checkDeleteDB(ctx context.Context, q sqlQuerier) error {
	var count int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions`).Scan(&count); err != nil {
		return err
	}
	if count <= 1 {
		return ErrOnlySession
	}
	return nil
}

// Delete removes one conversation row (cascading entries, KV records, and
// embedded agent streams) and cleans up its tool artifacts and attachments.
func (s *Store) Delete(id string) error {
	if err := validateSessionID(id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	db, err := s.ensureDBLocked()
	if err != nil {
		return err
	}
	if err := checkDeleteDB(context.Background(), db.reader); err != nil {
		return err
	}
	if err := s.closeCachedLocked(id); err != nil {
		return fmt.Errorf("close conversation before deletion: %w", err)
	}
	removed := false
	err = db.withWriteTx(context.Background(), func(conn *sql.Conn) error {
		if err := checkDeleteDB(context.Background(), conn); err != nil {
			return err
		}
		if _, err := conn.ExecContext(context.Background(), `DELETE FROM agent_sessions WHERE session_id = ?`, id); err != nil {
			return err
		}
		res, err := conn.ExecContext(context.Background(), `DELETE FROM sessions WHERE id = ?`, id)
		if err != nil {
			return err
		}
		affected, _ := res.RowsAffected()
		removed = affected > 0
		return nil
	})
	if err != nil {
		return fmt.Errorf("delete conversation: %w", err)
	}
	if cleanupErr := cleanupSessionFiles(s.dir, id); cleanupErr != nil {
		if removed {
			return fmt.Errorf("%w: %w", ErrDeletionCleanup, cleanupErr)
		}
		return cleanupErr
	}
	return nil
}

// DeleteByPrefix deletes all sessions whose IDs start with prefix.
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
	var ids []string
	rows, err := db.reader.QueryContext(context.Background(), `SELECT id FROM sessions WHERE id LIKE ? ESCAPE '\'`, escapeSQLLike(prefix)+"%")
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.closeCachedLocked(id); err != nil {
			return fmt.Errorf("close conversation before deletion: %w", err)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	err = db.withWriteTx(context.Background(), func(conn *sql.Conn) error {
		for _, id := range ids {
			if _, err := conn.ExecContext(context.Background(), `DELETE FROM agent_sessions WHERE session_id = ?`, id); err != nil {
				return err
			}
			if _, err := conn.ExecContext(context.Background(), `DELETE FROM sessions WHERE id = ?`, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("delete conversations by prefix: %w", err)
	}
	for _, id := range ids {
		if cleanupErr := cleanupSessionFiles(s.dir, id); cleanupErr != nil {
			return fmt.Errorf("cleanup conversation files: %w", cleanupErr)
		}
	}
	return nil
}

func cleanupSessionFiles(sessionsDir, sessionID string) error {
	var resultErr error
	artifactDir := sessionToolArtifactDirectory(filepath.Join(sessionsDir, sessionID+".jsonl"))
	if err := os.RemoveAll(artifactDir); err != nil {
		resultErr = errors.Join(resultErr, fmt.Errorf("delete conversation tool artifacts: %w", err))
	}
	stateRoot := filepath.Dir(sessionsDir)
	if err := agentattachment.RemoveScope(stateRoot, agentattachment.SessionScope(sessionID)); err != nil {
		resultErr = errors.Join(resultErr, fmt.Errorf("delete conversation attachments: %w", err))
	}
	return resultErr
}

// Close releases cached sessions and this Store's SQLite pool reference.
// Stores remain reopenable on subsequent calls.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var result error
	for id := range s.cache {
		result = errors.Join(result, s.closeCachedLocked(id))
	}
	if s.db != nil {
		result = errors.Join(result, s.db.release())
		s.db = nil
	}
	return result
}

func (s *Store) closeCachedLocked(id string) error {
	key := strings.TrimSpace(id)
	sess := s.cache[key]
	delete(s.cache, key)
	delete(s.used, key)
	if sess == nil {
		return nil
	}
	return sess.Close()
}

// ActiveID returns the last active conversation ID.
func (s *Store) ActiveID() (string, error) {
	db, err := s.ensureDB()
	if err != nil {
		return "", err
	}
	var value string
	err = db.reader.QueryRowContext(context.Background(), `SELECT value FROM store_state WHERE key = 'active_id'`).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", os.ErrNotExist
	}
	return value, err
}

// SetActiveID persists the active conversation ID.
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
	var previousID string
	_ = db.reader.QueryRowContext(context.Background(), `SELECT value FROM store_state WHERE key = 'active_id'`).Scan(&previousID)

	if err := db.withWriteTx(context.Background(), func(conn *sql.Conn) error {
		_, err := conn.ExecContext(context.Background(),
			`INSERT INTO store_state(key, value) VALUES ('active_id', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, id)
		return err
	}); err != nil {
		return err
	}
	if previousID != "" && previousID != id {
		return s.closeCachedLocked(previousID)
	}
	return nil
}

func (s *Store) getOrCreateLocked(id string, seed *conversationconfig.Config) (*Session, error) {
	if sess, ok := s.cache[id]; ok {
		s.touchSessionLocked(id)
		return sess, nil
	}
	db, err := s.ensureDBLocked()
	if err != nil {
		return nil, err
	}
	row, found, err := loadSessionHeader(context.Background(), db.reader, id)
	if err != nil {
		return nil, err
	}
	if !found {
		_, row, err = insertSessionRow(context.Background(), db, id, defaultSessionTitle, seed)
		if err != nil {
			return nil, err
		}
	}
	sess := s.wrapSession(row)
	s.cacheSessionLocked(id, sess)
	return sess, nil
}

func (s *Store) loadLocked(id string) (*Session, error) {
	if sess, ok := s.cache[id]; ok {
		s.touchSessionLocked(id)
		return sess, nil
	}
	db, err := s.ensureDBLocked()
	if err != nil {
		return nil, err
	}
	row, found, err := loadSessionHeader(context.Background(), db.reader, id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("会话不存在: %s", id)
	}
	sess := s.wrapSession(row)
	s.cacheSessionLocked(id, sess)
	return sess, nil
}

func (s *Store) existsLocked(id string) bool {
	db, err := s.ensureDBLocked()
	if err != nil {
		return false
	}
	var one int
	err = db.reader.QueryRowContext(context.Background(), `SELECT 1 FROM sessions WHERE id = ?`, id).Scan(&one)
	return err == nil
}

func (s *Store) wrapSession(row sessionHeaderRow) *Session {
	return &Session{
		ID:        row.ID,
		CreatedAt: row.CreatedAt,
		UpdatedAt: row.UpdatedAt,
		dir:       s.dir,
		store:     s,
	}
}

func (s *Store) cacheSessionLocked(id string, sess *Session) {
	s.cache[id] = sess
	s.touchSessionLocked(id)
	if len(s.cache) <= maxResidentSessions {
		return
	}
	victim := ""
	var oldest uint64
	for candidate := range s.cache {
		if candidate == id {
			continue
		}
		used := s.used[candidate]
		if victim == "" || used < oldest {
			victim, oldest = candidate, used
		}
	}
	delete(s.cache, victim)
	delete(s.used, victim)
}

func (s *Store) touchSessionLocked(id string) {
	s.sequence++
	s.used[id] = s.sequence
}

func insertSessionRow(ctx context.Context, db *sessionDB, id, title string, seed *conversationconfig.Config) (bool, sessionHeaderRow, error) {
	now := time.Now().UTC()
	incarnation := newSessionJournalIncarnationID()
	cfgJSON := ""
	var cfgRev int64
	if seed != nil {
		cloned := seed.Clone()
		raw, err := json.Marshal(cloned)
		if err != nil {
			return false, sessionHeaderRow{}, err
		}
		cfgJSON = string(raw)
		cfgRev = 1
	}
	var created bool
	var out sessionHeaderRow
	err := db.withWriteTx(ctx, func(conn *sql.Conn) error {
		existing, found, err := loadSessionHeader(ctx, conn, id)
		if err != nil {
			return err
		}
		if found {
			created = false
			out = existing
			return nil
		}
		_, err = conn.ExecContext(ctx, `
			INSERT INTO sessions (
				id, incarnation, title, parent_session_id, branch_entry_id,
				runtime_config_json, runtime_config_revision, context_revision,
				clear_after_seq, pending_interrupt_json, created_at, updated_at
			) VALUES (?, ?, ?, '', '', ?, ?, 0, 0, '', ?, ?)
		`, id, incarnation, title, cfgJSON, cfgRev, now.UnixNano(), now.UnixNano())
		if err != nil {
			return err
		}
		created = true
		out = sessionHeaderRow{
			ID:                    id,
			Incarnation:           incarnation,
			Title:                 title,
			RuntimeConfig:         cloneConfigPtr(seed),
			RuntimeConfigRevision: uint64(cfgRev),
			CreatedAt:             now,
			UpdatedAt:             now,
		}
		return nil
	})
	return created, out, err
}

func loadSessionHeader(ctx context.Context, q sqlQuerier, id string) (sessionHeaderRow, bool, error) {
	var (
		row        sessionHeaderRow
		cfgJSON    string
		cfgRev     int64
		ctxRev     int64
		clearSeq   int64
		intrJSON   string
		createdNS  int64
		updatedNS  int64
	)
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
	row.RuntimeConfigRevision = uint64(cfgRev)
	row.ContextRevision = uint64(ctxRev)
	row.ClearAfterSeq = clearSeq
	row.CreatedAt = time.Unix(0, createdNS).UTC()
	row.UpdatedAt = time.Unix(0, updatedNS).UTC()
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

func cloneConfigPtr(cfg *conversationconfig.Config) *conversationconfig.Config {
	if cfg == nil {
		return nil
	}
	cloned := cfg.Clone()
	return &cloned
}

func escapeSQLLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}
