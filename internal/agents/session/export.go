package session

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
)

const sessionExportBatchSize = 256

// ExportHistoryJSONL streams every durable session entry in chronological order
// as newline-delimited JSON without buffering the full conversation in memory.
func (s *Session) ExportHistoryJSONL(ctx context.Context, destination io.Writer) error {
	if s == nil {
		return fmt.Errorf("session is nil")
	}
	if destination == nil {
		return fmt.Errorf("session export destination is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := s.getDB()
	if err != nil {
		return err
	}
	header, found, err := loadSessionHeader(ctx, db.reader, s.ID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: %s", ErrStoredSessionNotFound, s.ID)
	}

	headerLine, err := json.Marshal(struct {
		Type                  string `json:"type"`
		Version               int    `json:"version"`
		ID                    string `json:"id"`
		Title                 string `json:"title,omitempty"`
		ParentSessionID       string `json:"parent_session_id,omitempty"`
		BranchEntryID         string `json:"branch_entry_id,omitempty"`
		CreatedAt             string `json:"created_at"`
		UpdatedAt             string `json:"updated_at"`
		RuntimeConfigRevision uint64 `json:"runtime_config_revision,omitempty"`
	}{
		Type:                  "session",
		Version:               4,
		ID:                    header.ID,
		Title:                 header.Title,
		ParentSessionID:       header.ParentSessionID,
		BranchEntryID:         header.BranchEntryID,
		CreatedAt:             header.CreatedAt.Format("2006-01-02T15:04:05.999999999Z07:00"),
		UpdatedAt:             header.UpdatedAt.Format("2006-01-02T15:04:05.999999999Z07:00"),
		RuntimeConfigRevision: header.RuntimeConfigRevision,
	})
	if err != nil {
		return err
	}
	if err := writeExportLine(destination, headerLine); err != nil {
		return err
	}

	var afterSeq int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		rows, err := db.reader.QueryContext(ctx, `
			SELECT seq, payload_json
			FROM session_entries
			WHERE session_id = ? AND seq > ?
			ORDER BY seq ASC
			LIMIT ?
		`, s.ID, afterSeq, sessionExportBatchSize)
		if err != nil {
			return fmt.Errorf("read session export after seq %d: %w", afterSeq, err)
		}
		count := 0
		for rows.Next() {
			var seq int64
			var payload string
			if err := rows.Scan(&seq, &payload); err != nil {
				rows.Close()
				return err
			}
			if err := writeExportLine(destination, []byte(payload)); err != nil {
				rows.Close()
				return err
			}
			afterSeq = seq
			count++
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if count < sessionExportBatchSize {
			break
		}
	}
	return nil
}

func writeExportLine(destination io.Writer, data []byte) error {
	if err := writeExportBytes(destination, data); err != nil {
		return err
	}
	return writeExportBytes(destination, []byte{'\n'})
}

func writeExportBytes(destination io.Writer, data []byte) error {
	for len(data) > 0 {
		written, err := destination.Write(data)
		if err != nil {
			return err
		}
		if written <= 0 {
			return io.ErrShortWrite
		}
		data = data[written:]
	}
	return nil
}
