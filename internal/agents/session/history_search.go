package session

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"
)

// IsTranscriptMessage identifies creator-visible messages consistently for
// full-text search and export, excluding tool traffic and discarded outcomes.
func IsTranscriptMessage(entry HistoryEntry) bool {
	return entry.Type == "message" && !entry.SubAgent && entry.Status != "discarded" &&
		(entry.Content != "" || len(entry.Attachments) > 0) &&
		(entry.Role == "user" || entry.Role == "assistant")
}

// SearchHistoryContent searches all durable visible user/assistant messages in
// one conversation from newest to oldest, preserving arbitrary 1-2 character
// CJK and Unicode case-insensitive substring matching.
func (s *Store) SearchHistoryContent(ctx context.Context, id, query string) (string, error) {
	if err := validateSessionID(id); err != nil {
		return "", err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	query = strings.ToLower(query)
	if query == "" {
		return "", nil
	}
	db, err := s.ensureDB()
	if err != nil {
		return "", err
	}
	var exists int
	if err := db.reader.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id = ?`, id).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", os.ErrNotExist
		}
		return "", err
	}

	// Fast SQL path for ASCII and CJK (where SQLite lower() matches Go strings.ToLower).
	// Fall back to streaming search_text in Go only when query contains non-ASCII cased letters
	// (e.g. accented Latin / Cyrillic / Greek) so Unicode case folding stays 100% exact.
	if !hasNonASCIICasedRune(query) {
		var matched string
		err := db.reader.QueryRowContext(ctx, `
			SELECT search_text
			FROM session_entries
			WHERE session_id = ? AND is_visible = 1 AND search_text != '' AND instr(lower(search_text), ?) > 0
			ORDER BY seq DESC
			LIMIT 1
		`, id, query).Scan(&matched)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return "", nil
			}
			return "", err
		}
		return transcriptExcerpt(matched, query), nil
	}

	rows, err := db.reader.QueryContext(ctx, `
		SELECT search_text
		FROM session_entries
		WHERE session_id = ? AND is_visible = 1 AND search_text != ''
		ORDER BY seq DESC
	`, id)
	if err != nil {
		return "", err
	}
	defer rows.Close()

	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var text string
		if err := rows.Scan(&text); err != nil {
			return "", err
		}
		if excerpt := transcriptExcerpt(text, query); excerpt != "" {
			return excerpt, nil
		}
	}
	return "", rows.Err()
}

func hasNonASCIICasedRune(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII && (unicode.IsLower(r) || unicode.IsUpper(r) || unicode.IsTitle(r)) {
			return true
		}
	}
	return false
}

func transcriptExcerpt(text, query string) string {
	lower := strings.ToLower(text)
	match := strings.Index(lower, query)
	if match < 0 {
		return ""
	}
	runes := []rune(text)
	position := utf8.RuneCountInString(lower[:match])
	start, end := max(0, position-8), min(len(runes), position+utf8.RuneCountInString(query)+80)
	excerpt := string(runes[start:end])
	if start > 0 {
		excerpt = "…" + excerpt
	}
	if end < len(runes) {
		excerpt += "…"
	}
	return excerpt
}
