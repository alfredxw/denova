package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"denova/internal/agents/conversationjournal"
)

func validatePlatformKeyValue(key string, value json.RawMessage) error {
	if (key != "configuration" && !strings.HasPrefix(key, "request/")) || len(key) > 256 || len(value) > 1<<20 || !json.Valid(value) {
		return fmt.Errorf("invalid platform Session record")
	}
	return nil
}

// PlatformRecord reads a plugin-owned KV record and its CAS revision.
func (s *Session) PlatformRecord(ctx context.Context, key string) (json.RawMessage, uint64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := s.getDB()
	if err != nil {
		return nil, 0, err
	}
	var (
		rev int64
		val string
	)
	err = db.reader.QueryRowContext(ctx,
		`SELECT revision, value_json FROM session_kv_records WHERE session_id = ? AND key = ?`,
		s.ID, key,
	).Scan(&rev, &val)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	return json.RawMessage(val), uint64(rev), nil
}

// SetPlatformRecord durably writes one plugin KV record with CAS revision protection.
// expected=0 creates only; subsequent replacements require the exact prior revision.
func (s *Session) SetPlatformRecord(ctx context.Context, key string, expected uint64, value json.RawMessage) (uint64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validatePlatformKeyValue(key, value); err != nil {
		return 0, err
	}
	db, err := s.getDB()
	if err != nil {
		return 0, err
	}
	var nextRev uint64
	err = db.withWriteTx(ctx, func(conn *sql.Conn) error {
		if _, found, err := loadSessionHeader(ctx, conn, s.ID); err != nil {
			return err
		} else if !found {
			return fmt.Errorf("%w: %s", ErrStoredSessionNotFound, s.ID)
		}
		var currentRev int64
		err := conn.QueryRowContext(ctx,
			`SELECT revision FROM session_kv_records WHERE session_id = ? AND key = ?`,
			s.ID, key,
		).Scan(&currentRev)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if uint64(currentRev) != expected {
			return fmt.Errorf("%w: platform Session record changed", conversationjournal.ErrConflict)
		}
		nextRev = uint64(currentRev) + 1
		now := time.Now().UTC().UnixNano()
		_, err = conn.ExecContext(ctx, `
			INSERT INTO session_kv_records (session_id, key, revision, value_json, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(session_id, key) DO UPDATE
			SET revision = excluded.revision, value_json = excluded.value_json, updated_at = excluded.updated_at
		`, s.ID, key, int64(nextRev), string(value), now)
		return err
	})
	return nextRev, err
}
