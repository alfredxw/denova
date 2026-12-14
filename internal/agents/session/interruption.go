package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// MarkInterrupted persists a pending abnormal interruption for explicit user recovery.
func (s *Session) MarkInterrupted(userMessage, assistantContent, reason string) error {
	db, err := s.getDB()
	if err != nil {
		return err
	}
	ctx := context.Background()
	var updatedAt time.Time
	err = db.withWriteTx(ctx, func(conn *sql.Conn) error {
		header, found, err := loadSessionHeader(ctx, conn, s.ID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: %s", ErrStoredSessionNotFound, s.ID)
		}
		now := time.Now().UTC()
		record := Interruption{
			ID:               newInterruptionID(),
			Status:           InterruptionPending,
			UserMessage:      strings.TrimSpace(userMessage),
			AssistantContent: assistantContent,
			Reason:           strings.TrimSpace(reason),
			CreatedAt:        now,
		}
		raw, err := json.Marshal(record)
		if err != nil {
			return err
		}
		if now.Before(header.UpdatedAt) {
			now = header.UpdatedAt
		}
		if _, err := conn.ExecContext(ctx,
			`UPDATE sessions SET pending_interrupt_json = ?, updated_at = ? WHERE id = ?`,
			string(raw), now.UnixNano(), s.ID,
		); err != nil {
			return err
		}
		updatedAt = now
		return nil
	})
	if err != nil {
		return err
	}
	s.syncTimestamps(time.Time{}, updatedAt)
	return nil
}

// PendingInterruption returns the current pending interruption, if any.
func (s *Session) PendingInterruption() *Interruption {
	if s == nil {
		return nil
	}
	db, err := s.getDB()
	if err != nil {
		return nil
	}
	header, found, err := loadSessionHeader(context.Background(), db.reader, s.ID)
	if err != nil || !found || header.PendingInterrupt == nil || header.PendingInterrupt.Status != InterruptionPending {
		return nil
	}
	copied := *header.PendingInterrupt
	return &copied
}

// ResolveInterruption marks the pending interruption as resolved.
func (s *Session) ResolveInterruption(id string) error {
	db, err := s.getDB()
	if err != nil {
		return err
	}
	ctx := context.Background()
	var updatedAt time.Time
	err = db.withWriteTx(ctx, func(conn *sql.Conn) error {
		header, found, err := loadSessionHeader(ctx, conn, s.ID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: %s", ErrStoredSessionNotFound, s.ID)
		}
		if header.PendingInterrupt == nil || header.PendingInterrupt.ID != id {
			return fmt.Errorf("异常中断记录不存在: %s", id)
		}
		now := time.Now().UTC()
		if now.Before(header.UpdatedAt) {
			now = header.UpdatedAt
		}
		if _, err := conn.ExecContext(ctx,
			`UPDATE sessions SET pending_interrupt_json = '', updated_at = ? WHERE id = ?`,
			now.UnixNano(), s.ID,
		); err != nil {
			return err
		}
		updatedAt = now
		return nil
	})
	if err != nil {
		return err
	}
	s.syncTimestamps(time.Time{}, updatedAt)
	return nil
}
