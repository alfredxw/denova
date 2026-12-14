package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// AppendDisplayEvent persists one immutable display-only timeline event
// (thinking, settled tool card, progress prose, token usage, compaction card, plan).
func (s *Session) AppendDisplayEvent(event DisplayEvent) error {
	if strings.TrimSpace(event.Role) == "" {
		return fmt.Errorf("展示事件 role 不能为空")
	}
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
		if event.CreatedAt.IsZero() {
			event.CreatedAt = time.Now().UTC()
		}
		event.Ask = cloneAskInteraction(event.Ask)
		if err := insertDisplayEntryTx(ctx, conn, s.ID, event); err != nil {
			return err
		}
		if event.Role == "token_usage" {
			if err := trimTokenUsageEntriesTx(ctx, conn, s.ID, event.AgentKind); err != nil {
				return err
			}
		}
		now := event.CreatedAt
		if now.Before(header.UpdatedAt) {
			now = header.UpdatedAt
		}
		if _, err := conn.ExecContext(ctx, `UPDATE sessions SET updated_at = ? WHERE id = ?`, now.UnixNano(), s.ID); err != nil {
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

func displaySearchText(event DisplayEvent) string {
	if event.SubAgent || event.Status == "discarded" {
		return ""
	}
	if event.Role != "user" && event.Role != "assistant" {
		return ""
	}
	if event.Content == "" {
		return ""
	}
	return strings.Join(strings.Fields(event.Content), " ")
}

func insertDisplayEntryTx(ctx context.Context, exec sqlExecer, sessionID string, event DisplayEvent) error {
	raw, err := json.Marshal(event)
	if err != nil {
		return err
	}
	entryID := strings.TrimSpace(event.ID)
	if entryID == "" {
		entryID = newDisplayRecordID()
	}
	searchText := displaySearchText(event)
	_, err = exec.ExecContext(ctx, `
		INSERT INTO session_entries (
			session_id, entry_id, kind, role, run_id, command_id, operation_id, cycle,
			commit_hash, batch_seq, context_revision, is_visible, is_canonical,
			search_text, payload_json, overlay_json, created_at
		) VALUES (?, ?, ?, ?, ?, '', '', ?, '', -1, 0, 1, 0, ?, ?, '', ?)
	`, sessionID, entryID, entryKindDisplay, event.Role, event.RunID, event.AgentCycle, searchText, string(raw), event.CreatedAt.UnixNano())
	return err
}

func trimTokenUsageEntriesTx(ctx context.Context, exec sqlExecer, sessionID, agentKind string) error {
	targetKey := strings.TrimSpace(agentKind)
	rows, err := exec.QueryContext(ctx, `
		SELECT seq, payload_json
		FROM session_entries
		WHERE session_id = ? AND kind = 'display' AND role = 'token_usage'
		ORDER BY seq DESC
	`, sessionID)
	if err != nil {
		return err
	}
	var toDelete []int64
	seen := 0
	for rows.Next() {
		var seq int64
		var payload string
		if err := rows.Scan(&seq, &payload); err != nil {
			rows.Close()
			return err
		}
		var ev struct {
			AgentKind string `json:"agent_kind"`
		}
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			continue
		}
		if strings.TrimSpace(ev.AgentKind) != targetKey {
			continue
		}
		seen++
		if seen > maxTokenUsageDisplayEvents {
			toDelete = append(toDelete, seq)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, seq := range toDelete {
		if _, err := exec.ExecContext(ctx, `DELETE FROM session_entries WHERE seq = ?`, seq); err != nil {
			return err
		}
	}
	return nil
}

// RecordDisplayAsk inserts or atomically updates one Ask display card in place
// so pending and resolved states share a single timeline entry.
func (s *Session) RecordDisplayAsk(event DisplayEvent) error {
	if event.Ask == nil {
		return fmt.Errorf("display Ask interaction is required")
	}
	interactionID := strings.TrimSpace(event.Ask.ID)
	if interactionID == "" {
		return fmt.Errorf("display Ask interaction ID is required")
	}
	status := strings.TrimSpace(event.Ask.Status)
	if status != AskPending && status != AskAnswered && status != AskCancelled {
		return fmt.Errorf("invalid display Ask status: %s", status)
	}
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
		interaction := cloneAskInteraction(event.Ask)

		var existingSeq int64
		var existingJSON string
		err = conn.QueryRowContext(ctx, `
			SELECT seq, payload_json
			FROM session_entries
			WHERE session_id = ? AND kind = 'display' AND role = 'ask' AND entry_id = ?
			ORDER BY seq DESC LIMIT 1
		`, s.ID, interactionID).Scan(&existingSeq, &existingJSON)
		if err != nil && err != sql.ErrNoRows {
			return err
		}

		if err == nil {
			var existing DisplayEvent
			if err := json.Unmarshal([]byte(existingJSON), &existing); err != nil {
				return err
			}
			if interaction.CreatedAt.IsZero() {
				interaction.CreatedAt = existing.CreatedAt
			}
			if interaction.CreatedAt.IsZero() {
				interaction.CreatedAt = now
			}
			if status != AskPending && interaction.ResolvedAt == nil {
				resolvedAt := now
				interaction.ResolvedAt = &resolvedAt
			}
			existing.Status = status
			existing.Ask = interaction
			raw, err := json.Marshal(existing)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `UPDATE session_entries SET payload_json = ? WHERE seq = ?`, string(raw), existingSeq); err != nil {
				return err
			}
		} else {
			if interaction.CreatedAt.IsZero() {
				interaction.CreatedAt = now
			}
			if status != AskPending && interaction.ResolvedAt == nil {
				resolvedAt := now
				interaction.ResolvedAt = &resolvedAt
			}
			event.ID = interactionID
			event.Role = "ask"
			event.Status = status
			event.Ask = interaction
			if event.CreatedAt.IsZero() {
				event.CreatedAt = interaction.CreatedAt
			}
			if err := insertDisplayEntryTx(ctx, conn, s.ID, event); err != nil {
				return err
			}
		}

		if now.Before(header.UpdatedAt) {
			now = header.UpdatedAt
		}
		if _, err := conn.ExecContext(ctx, `UPDATE sessions SET updated_at = ? WHERE id = ?`, now.UnixNano(), s.ID); err != nil {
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

// LatestModelPromptUsage returns the final provider request usage from the
// newest completed run for one Agent after any historical clear boundary.
func (s *Session) LatestModelPromptUsage(agentKind string) (promptTokens, cachedTokens int, ok bool) {
	if s == nil {
		return 0, 0, false
	}
	db, err := s.getDB()
	if err != nil {
		return 0, 0, false
	}
	ctx := context.Background()
	header, found, err := loadSessionHeader(ctx, db.reader, s.ID)
	if err != nil || !found {
		return 0, 0, false
	}
	agentKind = strings.TrimSpace(agentKind)
	rows, err := db.reader.QueryContext(ctx, `
		SELECT payload_json
		FROM session_entries
		WHERE session_id = ? AND seq > ? AND kind = 'display' AND role = 'token_usage'
		ORDER BY seq DESC
		LIMIT 32
	`, s.ID, header.ClearAfterSeq)
	if err != nil {
		return 0, 0, false
	}
	defer rows.Close()

	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return 0, 0, false
		}
		var usage DisplayEvent
		if err := json.Unmarshal([]byte(raw), &usage); err != nil {
			continue
		}
		if agentKind != "" && strings.TrimSpace(usage.AgentKind) != agentKind {
			continue
		}
		for callIndex := len(usage.UsageCalls) - 1; callIndex >= 0; callIndex-- {
			call := usage.UsageCalls[callIndex]
			if call.PromptTokens > 0 {
				return call.PromptTokens, min(call.PromptTokens, max(0, call.CachedPromptTokens)), true
			}
		}
		if usage.PromptTokens > 0 && usage.ModelCalls == 1 {
			return usage.PromptTokens, min(usage.PromptTokens, max(0, usage.CachedPromptTokens)), true
		}
		return 0, 0, false
	}
	return 0, 0, false
}
