// Package comments stores one-shot review comments for a Project in one
// atomically rewritten JSON document (<store>/reviews/comments.json).
package comments

import (
	"cmp"
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"denova/internal/revisionfile"
	"denova/internal/workspace"
)

const (
	TargetKindFile         = "file"
	TargetKindLore         = "lore"
	TargetKindDiff         = "diff"
	TargetFieldLoreContent = "content"
	SideBefore             = "before"
	SideAfter              = "after"
	AnchorKindTextRange    = "text-range"
	anchorKindTextBlock    = "text-block"
	AnchorEncodingUTF8     = "utf8-bytes-v1"
	ErrorCodeNotFound      = "not_found"
	errorCodeConflict      = "conflict"
	ErrorCodeInvalid       = "invalid_edit"
	MaxPendingComments     = 256
	maxCommentBodyBytes    = 64 * 1024
	maxAnchorBytes         = 128 * 1024
	maxDisplayQuoteBytes   = 32 * 1024
	storeSchemaVersion     = 1
	maxRetainedConsumed    = 200
)

type Error struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func newError(code, msg string, details map[string]any) *Error {
	return &Error{Code: code, Message: msg, Details: details}
}

type Target struct {
	Kind       string `json:"kind"`
	Path       string `json:"path,omitempty"`
	LoreID     string `json:"lore_id,omitempty"`
	Field      string `json:"field,omitempty"`
	SnapshotID string `json:"snapshot_id,omitempty"`
	Side       string `json:"side,omitempty"`
}

type Anchor struct {
	Kind          string `json:"kind,omitempty"`
	Encoding      string `json:"encoding,omitempty"`
	ContentSHA256 string `json:"content_sha256,omitempty"`
	StartLine     int    `json:"start_line,omitempty"`
	EndLine       int    `json:"end_line,omitempty"`
	Start         int    `json:"start"`
	End           int    `json:"end"`
	Quote         string `json:"quote,omitempty"`
	Prefix        string `json:"prefix,omitempty"`
	Suffix        string `json:"suffix,omitempty"`
	DisplayQuote  string `json:"display_quote,omitempty"`
	EditorFrom    int    `json:"editor_from,omitempty"`
	EditorTo      int    `json:"editor_to,omitempty"`
}

type Comment struct {
	ID               string    `json:"id"`
	SessionID        string    `json:"session_id,omitempty"`
	Target           Target    `json:"target"`
	Anchor           Anchor    `json:"anchor"`
	Body             string    `json:"body"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
	ConsumedEffectID string    `json:"consumed_effect_id,omitempty"`
	ConsumedAt       time.Time `json:"consumed_at,omitempty"`
}

func (c Comment) consumed() bool { return strings.TrimSpace(c.ConsumedEffectID) != "" }

type Filter struct {
	Kind, Path, LoreID, SnapshotID, SessionID string
	IncludeConsumed                           bool
}

type AddRequest struct {
	SessionID string `json:"session_id,omitempty"`
	Target    Target `json:"target"`
	Anchor    Anchor `json:"anchor"`
	Body      string `json:"body"`
}

type Snapshot struct{ Content, Revision string }

type ResolvedTarget struct {
	Target          Target
	Name            string
	Snapshot        Snapshot
	ContextSnapshot *Snapshot
}

type SnapshotResolver interface {
	ResolveTarget(ctx context.Context, target Target) (ResolvedTarget, error)
}

type document struct {
	Version  int       `json:"version"`
	Comments []Comment `json:"comments"`
}

var storeRegistry = struct {
	sync.Mutex
	items map[string]*Service
}{items: map[string]*Service{}}

// Service owns one Project Store's unified review comment file.
type Service struct {
	filePath string
	mu       sync.RWMutex
	comments []Comment
}

func ForStore(stateRoot string) (*Service, error) {
	if stateRoot = strings.TrimSpace(stateRoot); stateRoot == "" {
		return nil, newError(errorCodeConflict, "Project Store root is empty", nil)
	}
	abs, err := workspace.CanonicalPath(stateRoot)
	if err != nil {
		return nil, err
	}
	storeRegistry.Lock()
	defer storeRegistry.Unlock()
	if existing := storeRegistry.items[abs]; existing != nil {
		return existing, nil
	}
	filePath := filepath.Join(abs, "reviews", "comments.json")
	items, err := readCommentsFile(filePath)
	if err != nil {
		return nil, err
	}
	svc := &Service{filePath: filePath, comments: items}
	storeRegistry.items[abs] = svc
	return svc, nil
}

func ForgetStore(stateRoot string) {
	abs, err := workspace.CanonicalPath(strings.TrimSpace(stateRoot))
	if strings.TrimSpace(stateRoot) == "" || err != nil {
		return
	}
	storeRegistry.Lock()
	svc := storeRegistry.items[abs]
	delete(storeRegistry.items, abs)
	storeRegistry.Unlock()
	if svc != nil {
		svc.mu.Lock()
		svc.mu.Unlock()
	}
}

func (s *Service) List(f Filter) []Comment {
	if s == nil {
		return []Comment{}
	}
	kind, path, loreID, snapID, sessID := strings.TrimSpace(f.Kind), strings.TrimSpace(f.Path), strings.TrimSpace(f.LoreID), strings.TrimSpace(f.SnapshotID), strings.TrimSpace(f.SessionID)
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Comment, 0, len(s.comments))
	for _, c := range s.comments {
		if (!f.IncludeConsumed && c.consumed()) || (kind != "" && c.Target.Kind != kind) || (path != "" && c.Target.Path != path) ||
			(loreID != "" && c.Target.LoreID != loreID) || (snapID != "" && c.Target.SnapshotID != snapID) || (sessID != "" && c.SessionID != "" && c.SessionID != sessID) {
			continue
		}
		out = append(out, c)
	}
	return out
}

func (s *Service) GetPendingByIDs(ids []string) ([]Comment, error) {
	if s == nil {
		return nil, newError(errorCodeConflict, "comments service is nil", nil)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	indices, err := resolveCommentIndices(s.comments, ids, "")
	if err != nil {
		return nil, err
	}
	out := make([]Comment, len(indices))
	for i, idx := range indices {
		out[i] = s.comments[idx]
	}
	return out, nil
}

func (s *Service) mutate(fn func([]Comment) ([]Comment, bool, error)) error {
	if s == nil {
		return newError(errorCodeConflict, "comments service is nil", nil)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next, changed, err := fn(slices.Clone(s.comments))
	if err != nil || !changed {
		return err
	}
	if err := writeCommentsFile(s.filePath, next); err != nil {
		return err
	}
	s.comments = next
	return nil
}

func (s *Service) Add(req AddRequest, snapshot *Snapshot) (Comment, error) {
	target, err := NormalizeTarget(req.Target)
	if err != nil {
		return Comment{}, err
	}
	body, err := validateBody(req.Body)
	if err != nil {
		return Comment{}, err
	}
	anchor := normalizeAnchor(req.Anchor)
	if snapshot != nil {
		if anchor, err = validateAnchor(*snapshot, anchor); err != nil {
			return Comment{}, err
		}
	}
	var created Comment
	err = s.mutate(func(items []Comment) ([]Comment, bool, error) {
		pending := 0
		for _, c := range items {
			if !c.consumed() {
				pending++
			}
		}
		if pending >= MaxPendingComments {
			return nil, false, newError(errorCodeConflict, "pending review comment limit reached", map[string]any{"maximum": MaxPendingComments})
		}
		now := time.Now().UTC()
		created = Comment{ID: "cmt_" + cryptorand.Text(), SessionID: strings.TrimSpace(req.SessionID), Target: target, Anchor: anchor, Body: body, CreatedAt: now, UpdatedAt: now}
		return append(items, created), true, nil
	})
	return created, err
}

func (s *Service) Update(id, body string) (Comment, error) {
	cleanBody, err := validateBody(body)
	if err != nil {
		return Comment{}, err
	}
	var updated Comment
	err = s.mutate(func(items []Comment) ([]Comment, bool, error) {
		idx, err := findCommentIndex(items, strings.TrimSpace(id))
		if err != nil {
			return nil, false, err
		}
		if items[idx].consumed() {
			return nil, false, newError(errorCodeConflict, "submitted review comments cannot be edited", map[string]any{"comment_id": items[idx].ID})
		}
		items[idx].Body, items[idx].UpdatedAt = cleanBody, time.Now().UTC()
		updated = items[idx]
		return items, true, nil
	})
	return updated, err
}

func (s *Service) Delete(id string) (Comment, error) {
	var deleted Comment
	err := s.mutate(func(items []Comment) ([]Comment, bool, error) {
		idx, err := findCommentIndex(items, strings.TrimSpace(id))
		if err != nil {
			return nil, false, err
		}
		deleted = items[idx]
		return slices.Delete(items, idx, idx+1), true, nil
	})
	return deleted, err
}

func (s *Service) Consume(ids []string, effectID string) error {
	if len(ids) == 0 {
		if s == nil {
			return newError(errorCodeConflict, "comments service is nil", nil)
		}
		return nil
	}
	effectID = cmp.Or(strings.TrimSpace(effectID), "cmt_"+cryptorand.Text())
	return s.mutate(func(items []Comment) ([]Comment, bool, error) {
		targets, err := resolveCommentIndices(items, ids, effectID)
		if err != nil || len(targets) == 0 {
			return nil, false, err
		}
		now := time.Now().UTC()
		for _, idx := range targets {
			items[idx].ConsumedEffectID, items[idx].ConsumedAt, items[idx].UpdatedAt = effectID, now, now
		}
		return pruneConsumed(items, effectID), true, nil
	})
}

func NormalizeTarget(t Target) (Target, error) {
	t.Kind, t.Path = strings.TrimSpace(t.Kind), strings.TrimSpace(strings.ReplaceAll(t.Path, `\`, "/"))
	t.LoreID, t.Field, t.SnapshotID, t.Side = strings.TrimSpace(t.LoreID), strings.TrimSpace(t.Field), strings.TrimSpace(t.SnapshotID), strings.TrimSpace(t.Side)
	switch t.Kind {
	case TargetKindFile:
		if t.Path == "" {
			return Target{}, newError(ErrorCodeInvalid, "file comment target requires path", nil)
		}
		return Target{Kind: TargetKindFile, Path: t.Path}, nil
	case TargetKindLore:
		if t.Field = cmp.Or(t.Field, TargetFieldLoreContent); t.LoreID == "" || t.Field != TargetFieldLoreContent {
			return Target{}, newError(ErrorCodeInvalid, "lore comment target is invalid", nil)
		}
		return Target{Kind: TargetKindLore, LoreID: t.LoreID, Field: t.Field}, nil
	case TargetKindDiff:
		if t.Side = cmp.Or(t.Side, SideAfter); t.Path == "" || t.SnapshotID == "" || (t.Side != SideBefore && t.Side != SideAfter) {
			return Target{}, newError(ErrorCodeInvalid, "diff comment target is invalid", nil)
		}
		return Target{Kind: TargetKindDiff, Path: t.Path, SnapshotID: t.SnapshotID, Side: t.Side}, nil
	default:
		return Target{}, newError(ErrorCodeInvalid, fmt.Sprintf("unsupported comment target kind %q", t.Kind), nil)
	}
}

func validateAnchor(snap Snapshot, a Anchor) (Anchor, error) {
	a = normalizeAnchor(a)
	expectedRev := strings.TrimSpace(snap.Revision)
	a.Kind, a.Encoding, a.ContentSHA256 = cmp.Or(a.Kind, AnchorKindTextRange), cmp.Or(a.Encoding, AnchorEncodingUTF8), cmp.Or(a.ContentSHA256, expectedRev)
	switch {
	case a.Kind != AnchorKindTextRange && a.Kind != anchorKindTextBlock:
		return Anchor{}, newError(ErrorCodeInvalid, "comment anchor kind is invalid", map[string]any{"kind": a.Kind})
	case a.Encoding != AnchorEncodingUTF8:
		return Anchor{}, newError(ErrorCodeInvalid, "comment anchor encoding is invalid", map[string]any{"encoding": a.Encoding})
	case expectedRev != "" && a.ContentSHA256 != expectedRev:
		return Anchor{}, newError(errorCodeConflict, "target content changed before the comment was created", map[string]any{"expected_revision": expectedRev, "actual_revision": a.ContentSHA256})
	case !utf8.ValidString(snap.Content) || a.Start < 0 || a.End < a.Start || a.End > len(snap.Content) || !utf8ByteBoundary(snap.Content, a.Start) || !utf8ByteBoundary(snap.Content, a.End):
		return Anchor{}, newError(ErrorCodeInvalid, "comment anchor range is invalid", map[string]any{"start": a.Start, "end": a.End, "content_bytes": len(snap.Content)})
	}
	if a.Quote != "" && snap.Content[a.Start:a.End] != a.Quote {
		return Anchor{}, newError(errorCodeConflict, "comment quote no longer matches target content", map[string]any{"start": a.Start, "end": a.End})
	}
	if a.Quote == "" && a.End > a.Start {
		a.Quote = snap.Content[a.Start:a.End]
	}
	switch {
	case !contextMatches(snap.Content, a.Start, a.End, a):
		return Anchor{}, newError(errorCodeConflict, "comment context no longer matches target content", nil)
	case len(a.Kind)+len(a.Encoding)+len(a.ContentSHA256)+len(a.Quote)+len(a.Prefix)+len(a.Suffix) > maxAnchorBytes || len(a.DisplayQuote) > maxDisplayQuoteBytes:
		return Anchor{}, newError(ErrorCodeInvalid, "comment anchor is too large", map[string]any{"max_anchor_bytes": maxAnchorBytes, "max_display_quote_bytes": maxDisplayQuoteBytes})
	case a.EditorFrom < 0 || a.EditorTo < a.EditorFrom:
		return Anchor{}, newError(ErrorCodeInvalid, "comment editor range is invalid", nil)
	}
	if a.StartLine <= 0 && len(snap.Content) > 0 {
		a.StartLine = 1 + strings.Count(snap.Content[:a.Start], "\n")
	}
	if a.EndLine < a.StartLine && a.StartLine > 0 {
		a.EndLine = 1 + strings.Count(snap.Content[:a.End], "\n")
	}
	return a, nil
}

// ProjectAnchor relocates a stored anchor onto current text when unambiguous.
func ProjectAnchor(content, revision string, anchor Anchor) (Anchor, bool) {
	anchor, revision = normalizeAnchor(anchor), strings.TrimSpace(revision)
	if anchor.ContentSHA256 == revision && anchor.Start >= 0 && anchor.End >= anchor.Start && anchor.End <= len(content) &&
		utf8ByteBoundary(content, anchor.Start) && utf8ByteBoundary(content, anchor.End) &&
		content[anchor.Start:anchor.End] == anchor.Quote && contextMatches(content, anchor.Start, anchor.End, anchor) {
		return anchor, false
	}
	start, ok := uniqueAnchorStart(content, anchor)
	if !ok {
		return anchor, true
	}
	projected := anchor
	projected.ContentSHA256, projected.Start, projected.End = revision, start, start+len(anchor.Quote)
	projected.StartLine, projected.EndLine = 1+strings.Count(content[:projected.Start], "\n"), 1+strings.Count(content[:projected.End], "\n")
	return projected, false
}

func uniqueAnchorStart(content string, a Anchor) (int, bool) {
	if a.Quote != "" {
		match := -1
		for offset := 0; offset <= len(content); {
			idx := strings.Index(content[offset:], a.Quote)
			if idx < 0 {
				break
			}
			if start := offset + idx; contextMatches(content, start, start+len(a.Quote), a) {
				if match >= 0 {
					return 0, false
				}
				match = start
			}
			offset += idx + 1
		}
		return match, match >= 0
	}
	if a.Prefix == "" && a.Suffix == "" {
		return 0, false
	}
	needle := a.Prefix + a.Suffix
	first := strings.Index(content, needle)
	if first < 0 || strings.LastIndex(content, needle) != first {
		return 0, false
	}
	return first + len(a.Prefix), true
}

func contextMatches(content string, start, end int, a Anchor) bool {
	return (a.Prefix == "" || (start >= len(a.Prefix) && content[start-len(a.Prefix):start] == a.Prefix)) &&
		(a.Suffix == "" || (end+len(a.Suffix) <= len(content) && content[end:end+len(a.Suffix)] == a.Suffix))
}

func normalizeAnchor(a Anchor) Anchor {
	a.Kind, a.Encoding, a.ContentSHA256 = strings.TrimSpace(a.Kind), strings.TrimSpace(a.Encoding), strings.TrimSpace(a.ContentSHA256)
	return a
}

func utf8ByteBoundary(s string, off int) bool {
	return off == 0 || off == len(s) || (off > 0 && off < len(s) && utf8.RuneStart(s[off]))
}

func findCommentIndex(items []Comment, id string) (int, error) {
	if idx := slices.IndexFunc(items, func(c Comment) bool { return c.ID == id }); idx >= 0 {
		return idx, nil
	}
	return -1, newError(ErrorCodeNotFound, "review comment not found", map[string]any{"comment_id": id})
}

func resolveCommentIndices(items []Comment, ids []string, allowEffectID string) ([]int, error) {
	byID := make(map[string]int, len(items))
	for i, c := range items {
		byID[c.ID] = i
	}
	targets := make([]int, 0, len(ids))
	for _, id := range ids {
		idx, ok := byID[id]
		if !ok {
			return nil, newError(ErrorCodeNotFound, "review comment not found", map[string]any{"comment_id": id})
		}
		if c := items[idx]; c.consumed() {
			if allowEffectID != "" && c.ConsumedEffectID == allowEffectID {
				continue
			}
			return nil, newError(errorCodeConflict, "review comment was already submitted", map[string]any{"comment_id": id})
		}
		targets = append(targets, idx)
	}
	return targets, nil
}

func pruneConsumed(items []Comment, keepEffectID string) []Comment {
	var idx []int
	for i, c := range items {
		if c.consumed() && c.ConsumedEffectID != keepEffectID {
			idx = append(idx, i)
		}
	}
	if len(idx) <= maxRetainedConsumed {
		return items
	}
	slices.SortFunc(idx, func(a, b int) int { return items[a].ConsumedAt.Compare(items[b].ConsumedAt) })
	drop := make(map[int]bool, len(idx)-maxRetainedConsumed)
	for _, i := range idx[:len(idx)-maxRetainedConsumed] {
		drop[i] = true
	}
	i := 0
	return slices.DeleteFunc(items, func(Comment) bool { dropped := drop[i]; i++; return dropped })
}

func validateBody(body string) (string, error) {
	if body = strings.TrimSpace(body); body == "" {
		return "", newError(ErrorCodeInvalid, "review comment body cannot be empty", nil)
	}
	if len(body) > maxCommentBodyBytes {
		return "", newError(ErrorCodeInvalid, "review comment body exceeds size limit", map[string]any{"max_bytes": maxCommentBodyBytes})
	}
	return body, nil
}

func readCommentsFile(filePath string) ([]Comment, error) {
	data, err := os.ReadFile(filePath)
	if errors.Is(err, os.ErrNotExist) {
		return []Comment{}, nil
	}
	if err != nil {
		return nil, err
	}
	var doc document
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode %s: %w", filePath, err)
	}
	if doc.Comments == nil {
		return []Comment{}, nil
	}
	return doc.Comments, nil
}

func writeCommentsFile(filePath string, items []Comment) error {
	if items == nil {
		items = []Comment{}
	}
	encoded, err := json.MarshalIndent(document{Version: storeSchemaVersion, Comments: items}, "", "  ")
	if err != nil {
		return err
	}
	_, err = revisionfile.Mutate(context.Background(), filePath, revisionfile.Options{FileMode: 0o600, DirectoryMode: 0o700}, func(revisionfile.Snapshot) ([]byte, error) {
		return append(encoded, '\n'), nil
	})
	return err
}
