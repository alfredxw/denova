package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"denova/internal/agents/conversationconfig"
)

// RuntimeConfig returns the complete per-conversation Agent selection.
func (s *Session) RuntimeConfig() (conversationconfig.Snapshot, bool) {
	if s == nil {
		return conversationconfig.Snapshot{}, false
	}
	db, err := s.getDB()
	if err != nil {
		return conversationconfig.Snapshot{}, false
	}
	header, found, err := loadSessionHeader(context.Background(), db.reader, s.ID)
	if err != nil || !found || header.RuntimeConfig == nil || header.RuntimeConfigRevision == 0 {
		return conversationconfig.Snapshot{}, false
	}
	return conversationconfig.Snapshot{
		Config:   header.RuntimeConfig.Clone(),
		Revision: header.RuntimeConfigRevision,
	}, true
}

// EnsureRuntimeConfig initializes a session's runtime config exactly once.
func (s *Session) EnsureRuntimeConfig(seed conversationconfig.Config) (conversationconfig.Snapshot, error) {
	if err := conversationconfig.ValidateShape(seed, seed.AgentKind); err != nil {
		return conversationconfig.Snapshot{}, err
	}
	db, err := s.getDB()
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	ctx := context.Background()
	var (
		snapshot  conversationconfig.Snapshot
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
		if header.RuntimeConfig != nil && header.RuntimeConfigRevision > 0 {
			if header.RuntimeConfig.AgentKind != seed.AgentKind {
				return fmt.Errorf("conversation Agent kind is immutable: have=%q want=%q", header.RuntimeConfig.AgentKind, seed.AgentKind)
			}
			snapshot = conversationconfig.Snapshot{
				Config:   header.RuntimeConfig.Clone(),
				Revision: header.RuntimeConfigRevision,
			}
			return nil
		}
		cloned := seed.Clone()
		raw, err := json.Marshal(cloned)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		if now.Before(header.UpdatedAt) {
			now = header.UpdatedAt
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE sessions
			SET runtime_config_json = ?, runtime_config_revision = 1, updated_at = ?
			WHERE id = ?
		`, string(raw), now.UnixNano(), s.ID); err != nil {
			return err
		}
		updatedAt = now
		snapshot = conversationconfig.Snapshot{Config: cloned, Revision: 1}
		return nil
	})
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	if !updatedAt.IsZero() {
		s.syncTimestamps(time.Time{}, updatedAt)
	}
	return snapshot, nil
}

// SetRuntimeConfig replaces the conversation runtime config using optimistic CAS.
func (s *Session) SetRuntimeConfig(next conversationconfig.Config, expectedRevision uint64) (conversationconfig.Snapshot, error) {
	if err := conversationconfig.ValidateShape(next, next.AgentKind); err != nil {
		return conversationconfig.Snapshot{}, err
	}
	db, err := s.getDB()
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	ctx := context.Background()
	var (
		snapshot  conversationconfig.Snapshot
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
		if header.RuntimeConfig == nil {
			return conversationconfig.ErrNotInitialized
		}
		if next.AgentKind != header.RuntimeConfig.AgentKind {
			return fmt.Errorf("conversation Agent kind is immutable: have=%q want=%q", header.RuntimeConfig.AgentKind, next.AgentKind)
		}
		if next.CustomAgentID != header.RuntimeConfig.CustomAgentID {
			return fmt.Errorf("conversation custom Agent is immutable; create a new conversation to switch Agents")
		}
		if expectedRevision == 0 || header.RuntimeConfigRevision != expectedRevision {
			return fmt.Errorf("%w: have=%d want=%d", conversationconfig.ErrRevisionConflict, header.RuntimeConfigRevision, expectedRevision)
		}
		extProj, err := loadExternalProjection(ctx, conn, s.ID, header.ClearAfterSeq)
		if err != nil {
			return err
		}
		if err := extProj.RequireIdle(); err != nil {
			return err
		}
		cloned := next.Clone()
		raw, err := json.Marshal(cloned)
		if err != nil {
			return err
		}
		revision := header.RuntimeConfigRevision + 1
		now := time.Now().UTC()
		if now.Before(header.UpdatedAt) {
			now = header.UpdatedAt
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE sessions
			SET runtime_config_json = ?, runtime_config_revision = ?, updated_at = ?
			WHERE id = ?
		`, string(raw), int64(revision), now.UnixNano(), s.ID); err != nil {
			return err
		}
		updatedAt = now
		snapshot = conversationconfig.Snapshot{Config: cloned, Revision: revision}
		return nil
	})
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	if !updatedAt.IsZero() {
		s.syncTimestamps(time.Time{}, updatedAt)
	}
	return snapshot, nil
}
