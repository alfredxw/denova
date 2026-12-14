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
	ErrOnlySession           = errors.New("cannot delete the only conversation")
	ErrDeletionCleanup       = errors.New("conversation deleted with cleanup errors")
	ErrSessionClosed         = errors.New("session is closed")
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
	return &Store{dir: db.dir, db: db, cache: make(map[string]*Session), used: make(map[string]uint64)}, nil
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
	return s.openSession(id, true, nil)
}

// GetOrCreateWithRuntimeConfig creates a new session with an atomic initial
// runtime snapshot, or initializes an existing session that predates it.
func (s *Store) GetOrCreateWithRuntimeConfig(id string, seed conversationconfig.Config) (*Session, error) {
	if err := conversationconfig.ValidateShape(seed, seed.AgentKind); err != nil {
		return nil, err
	}
	sess, err := s.openSession(id, true, &seed)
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
	return s.openSession(id, false, nil)
}

func (s *Store) openSession(id string, create bool, seed *conversationconfig.Config) (*Session, error) {
	if err := validateSessionID(id); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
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
		if !create {
			return nil, fmt.Errorf("session not found: %s", id)
		}
		if _, row, err = insertSessionRow(context.Background(), db, id, defaultSessionTitle, seed); err != nil {
			return nil, err
		}
	}
	sess := s.wrapSession(row)
	s.cacheSessionLocked(id, sess)
	return sess, nil
}

// Exists reports whether a durable session with id is present.
func (s *Store) Exists(id string) bool {
	if validateSessionID(id) != nil {
		return false
	}
	db, err := s.ensureDB()
	if err != nil {
		return false
	}
	var one int
	return db.reader.QueryRowContext(context.Background(), `SELECT 1 FROM sessions WHERE id = ?`, id).Scan(&one) == nil
}

// Create creates a new conversation session.
func (s *Store) Create(title string) (*Session, error) { return s.create(title, nil) }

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
	if title = strings.TrimSpace(title); title == "" {
		title = defaultSessionTitle
	}
	for range 5 {
		id := newSessionID()
		created, row, err := insertSessionRow(context.Background(), db, id, title, seed)
		if err != nil {
			return nil, err
		}
		if created {
			sess := s.wrapSession(row)
			s.cacheSessionLocked(id, sess)
			return sess, nil
		}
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
		if meta.ID != excludeID && meta.RuntimeConfig != nil && meta.RuntimeConfig.AgentKind == agentKind {
			return *meta.RuntimeConfig, true, nil
		}
	}
	return conversationconfig.Config{}, false, nil
}

// List returns all conversation summaries ordered by updated_at descending.
func (s *Store) List(activeID string) ([]SessionMeta, error) {
	db, err := s.ensureDB()
	if err != nil {
		return nil, err
	}
	result := make([]SessionMeta, 0)
	err = eachRow(context.Background(), db.reader, `
		SELECT s.id, s.title, s.parent_session_id, s.branch_entry_id,
		       s.runtime_config_json, s.runtime_config_revision, s.created_at, s.updated_at,
		       (SELECT COUNT(*) FROM session_entries e WHERE e.session_id = s.id AND e.kind = 'message')
		FROM sessions s ORDER BY s.updated_at DESC, s.id ASC
	`, nil, func(rows *sql.Rows) error {
		var id, title, parentID, branchEntryID, cfgJSON string
		var cfgRev, createdNS, updatedNS int64
		var msgCount int
		if err := rows.Scan(&id, &title, &parentID, &branchEntryID, &cfgJSON, &cfgRev, &createdNS, &updatedNS, &msgCount); err != nil {
			return fmt.Errorf("scan session summary: %w", err)
		}
		if strings.TrimSpace(title) == "" {
			title = defaultSessionTitle
		}
		meta := SessionMeta{
			ID: id, Title: title, ParentSessionID: parentID, BranchEntryID: branchEntryID,
			CreatedAt: time.Unix(0, createdNS).UTC(), UpdatedAt: time.Unix(0, updatedNS).UTC(),
			Active: id == activeID, MessageCount: msgCount,
		}
		if cfgJSON != "" && cfgRev > 0 {
			var cfg conversationconfig.Config
			if json.Unmarshal([]byte(cfgJSON), &cfg) == nil {
				meta.RuntimeConfig = &cfg
			}
		}
		result = append(result, meta)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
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
	db, err := s.ensureDB()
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
	return s.deleteSessionsLocked([]string{id}, true)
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
	if err := eachRow(context.Background(), db.reader, `SELECT id FROM sessions WHERE id LIKE ? ESCAPE '\'`, []any{escapeSQLLike(prefix) + "%"}, func(rows *sql.Rows) error {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
		return nil
	}); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	return s.deleteSessionsLocked(ids, false)
}

func (s *Store) deleteSessionsLocked(ids []string, guardLast bool) error {
	db, err := s.ensureDBLocked()
	if err != nil {
		return err
	}
	ctx := context.Background()
	if guardLast {
		if err := checkDeleteDB(ctx, db.reader); err != nil {
			return err
		}
	}
	for _, id := range ids {
		if err := s.closeCachedLocked(id); err != nil {
			return fmt.Errorf("close conversation before deletion: %w", err)
		}
	}
	removed := false
	err = db.withWriteTx(ctx, func(conn *sql.Conn) error {
		if guardLast {
			if err := checkDeleteDB(ctx, conn); err != nil {
				return err
			}
		}
		for _, id := range ids {
			if _, err := conn.ExecContext(ctx, `DELETE FROM agent_sessions WHERE session_id = ?`, id); err != nil {
				return err
			}
			res, err := conn.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				removed = true
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("delete conversation: %w", err)
	}
	for _, id := range ids {
		if cleanupErr := cleanupSessionFiles(s.dir, id); cleanupErr != nil {
			if guardLast && removed {
				return fmt.Errorf("%w: %w", ErrDeletionCleanup, cleanupErr)
			}
			return cleanupErr
		}
	}
	return nil
}

func cleanupSessionFiles(sessionsDir, sessionID string) error {
	var resultErr error
	if err := os.RemoveAll(sessionToolArtifactDirectory(filepath.Join(sessionsDir, sessionID+".jsonl"))); err != nil {
		resultErr = errors.Join(resultErr, fmt.Errorf("delete conversation tool artifacts: %w", err))
	}
	if err := agentattachment.RemoveScope(filepath.Dir(sessionsDir), agentattachment.SessionScope(sessionID)); err != nil {
		resultErr = errors.Join(resultErr, fmt.Errorf("delete conversation attachments: %w", err))
	}
	return resultErr
}

// Close releases cached sessions and this Store's SQLite pool reference.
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
	ctx := context.Background()
	var previousID string
	_ = db.reader.QueryRowContext(ctx, `SELECT value FROM store_state WHERE key = 'active_id'`).Scan(&previousID)
	if err := db.withWriteTx(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx,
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

func (s *Store) wrapSession(row sessionHeaderRow) *Session {
	return &Session{ID: row.ID, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt, dir: s.dir, store: s}
}

func (s *Store) cacheSessionLocked(id string, sess *Session) {
	s.cache[id] = sess
	s.touchSessionLocked(id)
	if len(s.cache) <= maxResidentSessions {
		return
	}
	victim, oldest := "", uint64(0)
	for candidate := range s.cache {
		if candidate != id && (victim == "" || s.used[candidate] < oldest) {
			victim, oldest = candidate, s.used[candidate]
		}
	}
	delete(s.cache, victim)
	delete(s.used, victim)
}

func (s *Store) touchSessionLocked(id string) {
	s.sequence++
	s.used[id] = s.sequence
}
