package comments

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const maxLegacyLedgerLineBytes = 2 * 1024 * 1024

// migrateLegacyLedgers performs a one-time, backup-first forward migration from
// v0.8.0 reviews/ledger.jsonl and changes/ledger.jsonl into reviews/comments.json.
// Only pending (non-deleted, unconsumed) comments are migrated; historical
// changes/ directories and legacy ledger files are moved under backups/.
func migrateLegacyLedgers(stateRoot, targetFile string) error {
	if _, err := os.Stat(targetFile); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	legacyReviewsPath := filepath.Join(stateRoot, commentsRelDir, "ledger.jsonl")
	legacyChangesDir := filepath.Join(stateRoot, "changes")
	legacyChangesPath := filepath.Join(legacyChangesDir, "ledger.jsonl")

	hasReviews := pathExists(legacyReviewsPath)
	hasChangesDir := pathExists(legacyChangesDir)
	if !hasReviews && !hasChangesDir {
		return nil
	}

	var migrated []Comment
	if hasReviews {
		items, err := readLegacyDocumentReviewComments(legacyReviewsPath)
		if err != nil {
			return fmt.Errorf("read legacy document review ledger: %w", err)
		}
		migrated = append(migrated, items...)
	}
	if pathExists(legacyChangesPath) {
		items, err := readLegacyWorkspaceChangeComments(legacyChangesPath)
		if err != nil {
			return fmt.Errorf("read legacy workspace change ledger: %w", err)
		}
		migrated = append(migrated, items...)
	}
	sort.SliceStable(migrated, func(i, j int) bool {
		if migrated[i].CreatedAt.Equal(migrated[j].CreatedAt) {
			return migrated[i].ID < migrated[j].ID
		}
		return migrated[i].CreatedAt.Before(migrated[j].CreatedAt)
	})
	if len(migrated) > MaxPendingComments {
		migrated = migrated[len(migrated)-MaxPendingComments:]
	}

	backupDir := filepath.Join(stateRoot, "backups", "pre-snapshot-unify-"+time.Now().UTC().Format("20060102T150405Z"))
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return fmt.Errorf("create legacy review backup dir: %w", err)
	}
	if hasReviews {
		backupReviewDir := filepath.Join(backupDir, commentsRelDir)
		if err := os.MkdirAll(backupReviewDir, 0o700); err != nil {
			return err
		}
		data, err := os.ReadFile(legacyReviewsPath)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(backupReviewDir, "ledger.jsonl"), data, 0o600); err != nil {
			return err
		}
	}
	if err := writeCommentsFile(targetFile, migrated); err != nil {
		return err
	}
	if hasReviews {
		_ = os.Remove(legacyReviewsPath)
	}
	if hasChangesDir {
		if err := os.Rename(legacyChangesDir, filepath.Join(backupDir, "changes")); err != nil {
			slog.Warn("[workspace-comments] failed to move legacy changes dir to backup; leaving in place", "dir", legacyChangesDir, "error", err)
		}
	}
	slog.Info("[workspace-comments] migrated legacy v0.8.0 review ledgers", "state_root", stateRoot, "migrated_comments", len(migrated), "backup_dir", backupDir)
	return nil
}

func readLegacyDocumentReviewComments(path string) ([]Comment, error) {
	type legacyTarget struct {
		Kind  string `json:"kind"`
		ID    string `json:"id"`
		Field string `json:"field"`
	}
	type legacyAnchor struct {
		Kind         string `json:"kind"`
		Encoding     string `json:"encoding"`
		Revision     string `json:"revision"`
		Start        int    `json:"start"`
		End          int    `json:"end"`
		Quote        string `json:"quote"`
		Prefix       string `json:"prefix"`
		Suffix       string `json:"suffix"`
		DisplayQuote string `json:"display_quote"`
		EditorFrom   int    `json:"editor_from"`
		EditorTo     int    `json:"editor_to"`
	}
	type legacyComment struct {
		ID                 string       `json:"id"`
		Path               string       `json:"path"`
		Target             legacyTarget `json:"target"`
		Body               string       `json:"body"`
		Anchor             legacyAnchor `json:"anchor"`
		CreatedAt          time.Time    `json:"created_at"`
		UpdatedAt          time.Time    `json:"updated_at"`
		Deleted            bool         `json:"deleted"`
		AgentInputEffectID string       `json:"agent_input_effect_id"`
	}
	type legacyEvent struct {
		Type     string          `json:"type"`
		Comments []legacyComment `json:"comments"`
	}

	byID := map[string]legacyComment{}
	if err := scanJSONL(path, func(line []byte) {
		var ev legacyEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return
		}
		for _, c := range ev.Comments {
			if strings.TrimSpace(c.ID) != "" {
				byID[c.ID] = c
			}
		}
	}); err != nil {
		return nil, err
	}
	out := make([]Comment, 0, len(byID))
	for _, c := range byID {
		if c.Deleted || strings.TrimSpace(c.AgentInputEffectID) != "" || strings.TrimSpace(c.Body) == "" {
			continue
		}
		var target Target
		switch strings.TrimSpace(c.Target.Kind) {
		case "lore_item", TargetKindLore:
			target = Target{Kind: TargetKindLore, LoreID: c.Target.ID, Field: c.Target.Field}
		case "workspace_file", TargetKindFile, "":
			p := strings.TrimSpace(c.Target.ID)
			if p == "" {
				p = strings.TrimSpace(c.Path)
			}
			target = Target{Kind: TargetKindFile, Path: p}
		default:
			continue
		}
		norm, err := NormalizeTarget(target)
		if err != nil {
			continue
		}
		rev := strings.TrimSpace(c.Anchor.Revision)
		if !strings.HasPrefix(rev, "sha256:") {
			rev = "" // Legacy lore items used UpdatedAt timestamps; let ProjectAnchor relocate by quote.
		}
		out = append(out, Comment{
			ID:     c.ID,
			Target: norm,
			Anchor: Anchor{
				Kind:          c.Anchor.Kind,
				Encoding:      c.Anchor.Encoding,
				ContentSHA256: rev,
				Start:         c.Anchor.Start,
				End:           c.Anchor.End,
				Quote:         c.Anchor.Quote,
				Prefix:        c.Anchor.Prefix,
				Suffix:        c.Anchor.Suffix,
				DisplayQuote:  c.Anchor.DisplayQuote,
				EditorFrom:    c.Anchor.EditorFrom,
				EditorTo:      c.Anchor.EditorTo,
			},
			Body:      strings.TrimSpace(c.Body),
			CreatedAt: c.CreatedAt,
			UpdatedAt: c.UpdatedAt,
		})
	}
	return out, nil
}

func readLegacyWorkspaceChangeComments(path string) ([]Comment, error) {
	type legacyChangeSet struct {
		ID        string `json:"id"`
		Path      string `json:"path"`
		SessionID string `json:"session_id"`
	}
	type legacyAnchor struct {
		Side     string `json:"side"`
		Encoding string `json:"encoding"`
		Kind     string `json:"kind"`
		Revision string `json:"revision"`
		Start    int    `json:"start"`
		End      int    `json:"end"`
		Quote    string `json:"quote"`
		Prefix   string `json:"prefix"`
		Suffix   string `json:"suffix"`
	}
	type legacyComment struct {
		ID                 string       `json:"id"`
		GroupID            string       `json:"group_id"`
		ChangeSetID        string       `json:"change_set_id"`
		Body               string       `json:"body"`
		CreatedAt          time.Time    `json:"created_at"`
		UpdatedAt          time.Time    `json:"updated_at"`
		Deleted            bool         `json:"deleted"`
		AgentInputEffectID string       `json:"agent_input_effect_id"`
		Anchor             legacyAnchor `json:"anchor"`
	}
	type legacyEvent struct {
		Type      string           `json:"type"`
		ChangeSet *legacyChangeSet `json:"change_set"`
		Comment   *legacyComment   `json:"comment"`
		Comments  []legacyComment  `json:"comments"`
	}

	changePaths := map[string]legacyChangeSet{}
	byID := map[string]legacyComment{}
	if err := scanJSONL(path, func(line []byte) {
		var ev legacyEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return
		}
		if ev.ChangeSet != nil && strings.TrimSpace(ev.ChangeSet.ID) != "" {
			changePaths[ev.ChangeSet.ID] = *ev.ChangeSet
		}
		if ev.Comment != nil && strings.TrimSpace(ev.Comment.ID) != "" {
			byID[ev.Comment.ID] = *ev.Comment
		}
		for _, c := range ev.Comments {
			if strings.TrimSpace(c.ID) != "" {
				byID[c.ID] = c
			}
		}
	}); err != nil {
		return nil, err
	}
	out := make([]Comment, 0, len(byID))
	for _, c := range byID {
		if c.Deleted || strings.TrimSpace(c.AgentInputEffectID) != "" || strings.TrimSpace(c.Body) == "" {
			continue
		}
		cs := changePaths[c.ChangeSetID]
		if strings.TrimSpace(cs.Path) == "" {
			continue
		}
		norm, err := NormalizeTarget(Target{Kind: TargetKindFile, Path: cs.Path})
		if err != nil {
			continue
		}
		out = append(out, Comment{
			ID:        c.ID,
			SessionID: strings.TrimSpace(cs.SessionID),
			Target:    norm,
			Anchor: Anchor{
				Kind:          c.Anchor.Kind,
				Encoding:      c.Anchor.Encoding,
				ContentSHA256: strings.TrimSpace(c.Anchor.Revision),
				Start:         c.Anchor.Start,
				End:           c.Anchor.End,
				Quote:         c.Anchor.Quote,
				Prefix:        c.Anchor.Prefix,
				Suffix:        c.Anchor.Suffix,
				DisplayQuote:  c.Anchor.Quote,
			},
			Body:      strings.TrimSpace(c.Body),
			CreatedAt: c.CreatedAt,
			UpdatedAt: c.UpdatedAt,
		})
	}
	return out, nil
}

func scanJSONL(path string, handle func([]byte)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLegacyLedgerLineBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		handle([]byte(line))
	}
	return scanner.Err()
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
