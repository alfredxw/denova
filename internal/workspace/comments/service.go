package comments

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"denova/internal/revisionfile"
)

const (
	storeSchemaVersion  = 1
	commentsRelDir      = "reviews"
	commentsFileName    = "comments.json"
	maxRetainedConsumed = 200
)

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
	stateRoot string
	filePath  string
	mu        sync.RWMutex
	comments  []Comment
}

func ForStore(stateRoot string) (*Service, error) {
	if stateRoot = strings.TrimSpace(stateRoot); stateRoot == "" {
		return nil, newError(ErrorCodeConflict, "Project Store root is empty", nil)
	}
	abs, err := canonicalStorePath(stateRoot)
	if err != nil {
		return nil, err
	}
	storeRegistry.Lock()
	defer storeRegistry.Unlock()
	if existing := storeRegistry.items[abs]; existing != nil {
		return existing, nil
	}
	filePath := filepath.Join(abs, commentsRelDir, commentsFileName)
	items, err := readCommentsFile(filePath)
	if err != nil {
		return nil, err
	}
	svc := &Service{stateRoot: abs, filePath: filePath, comments: items}
	storeRegistry.items[abs] = svc
	return svc, nil
}

func ForgetStore(stateRoot string) {
	if stateRoot = strings.TrimSpace(stateRoot); stateRoot == "" {
		return
	}
	abs, err := canonicalStorePath(stateRoot)
	if err != nil {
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

func (s *Service) List(filter Filter) []Comment {
	if s == nil {
		return []Comment{}
	}
	kind, path := strings.TrimSpace(filter.Kind), strings.TrimSpace(filter.Path)
	loreID, snapID, sessID := strings.TrimSpace(filter.LoreID), strings.TrimSpace(filter.SnapshotID), strings.TrimSpace(filter.SessionID)
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Comment, 0, len(s.comments))
	for _, c := range s.comments {
		if (!filter.IncludeConsumed && c.Consumed()) ||
			(kind != "" && c.Target.Kind != kind) ||
			(path != "" && c.Target.Path != path) ||
			(loreID != "" && c.Target.LoreID != loreID) ||
			(snapID != "" && c.Target.SnapshotID != snapID) ||
			(sessID != "" && c.SessionID != "" && c.SessionID != sessID) {
			continue
		}
		out = append(out, c)
	}
	return out
}

func (s *Service) GetPendingByIDs(ids []string) ([]Comment, error) {
	if s == nil {
		return nil, newError(ErrorCodeConflict, "comments service is nil", nil)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	byID := make(map[string]Comment, len(s.comments))
	for _, c := range s.comments {
		byID[c.ID] = c
	}
	result := make([]Comment, 0, len(ids))
	for _, id := range ids {
		c, ok := byID[id]
		if !ok {
			return nil, newError(ErrorCodeNotFound, "review comment not found", map[string]any{"comment_id": id})
		}
		if c.Consumed() {
			return nil, newError(ErrorCodeConflict, "review comment was already submitted", map[string]any{"comment_id": id})
		}
		result = append(result, c)
	}
	return result, nil
}

func (s *Service) Add(req AddRequest, snapshot *Snapshot) (Comment, error) {
	if s == nil {
		return Comment{}, newError(ErrorCodeConflict, "comments service is nil", nil)
	}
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
		if anchor, err = ValidateAnchor(*snapshot, anchor); err != nil {
			return Comment{}, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	pending := 0
	for _, c := range s.comments {
		if !c.Consumed() {
			pending++
		}
	}
	if pending >= MaxPendingComments {
		return Comment{}, newError(ErrorCodeConflict, "pending review comment limit reached", map[string]any{"maximum": MaxPendingComments})
	}
	now := time.Now().UTC()
	created := Comment{ID: newCommentID(), SessionID: strings.TrimSpace(req.SessionID), Target: target, Anchor: anchor, Body: body, CreatedAt: now, UpdatedAt: now}
	next := append(slices.Clone(s.comments), created)
	if err := writeCommentsFile(s.filePath, next); err != nil {
		return Comment{}, err
	}
	s.comments = next
	return created, nil
}

func (s *Service) Update(id, body string) (Comment, error) {
	if s == nil {
		return Comment{}, newError(ErrorCodeConflict, "comments service is nil", nil)
	}
	cleanBody, err := validateBody(body)
	if err != nil {
		return Comment{}, err
	}
	id = strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := slices.IndexFunc(s.comments, func(c Comment) bool { return c.ID == id })
	if idx < 0 {
		return Comment{}, newError(ErrorCodeNotFound, "review comment not found", map[string]any{"comment_id": id})
	}
	if s.comments[idx].Consumed() {
		return Comment{}, newError(ErrorCodeConflict, "submitted review comments cannot be edited", map[string]any{"comment_id": id})
	}
	next := slices.Clone(s.comments)
	next[idx].Body, next[idx].UpdatedAt = cleanBody, time.Now().UTC()
	if err := writeCommentsFile(s.filePath, next); err != nil {
		return Comment{}, err
	}
	s.comments = next
	return next[idx], nil
}

func (s *Service) Delete(id string) (Comment, error) {
	if s == nil {
		return Comment{}, newError(ErrorCodeConflict, "comments service is nil", nil)
	}
	id = strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := slices.IndexFunc(s.comments, func(c Comment) bool { return c.ID == id })
	if idx < 0 {
		return Comment{}, newError(ErrorCodeNotFound, "review comment not found", map[string]any{"comment_id": id})
	}
	deleted := s.comments[idx]
	next := slices.Delete(slices.Clone(s.comments), idx, idx+1)
	if err := writeCommentsFile(s.filePath, next); err != nil {
		return Comment{}, err
	}
	s.comments = next
	return deleted, nil
}

func (s *Service) Consume(ids []string, effectID string) error {
	if s == nil {
		return newError(ErrorCodeConflict, "comments service is nil", nil)
	}
	if len(ids) == 0 {
		return nil
	}
	if effectID = strings.TrimSpace(effectID); effectID == "" {
		effectID = newCommentID()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	indexByID := make(map[string]int, len(s.comments))
	for i, c := range s.comments {
		indexByID[c.ID] = i
	}
	var targets []int
	for _, id := range ids {
		idx, ok := indexByID[id]
		if !ok {
			return newError(ErrorCodeNotFound, "review comment not found", map[string]any{"comment_id": id})
		}
		if c := s.comments[idx]; c.Consumed() {
			if c.ConsumedEffectID != effectID {
				return newError(ErrorCodeConflict, "review comment was already submitted", map[string]any{"comment_id": id})
			}
			continue
		}
		targets = append(targets, idx)
	}
	if len(targets) == 0 {
		return nil
	}
	now := time.Now().UTC()
	next := slices.Clone(s.comments)
	for _, idx := range targets {
		next[idx].ConsumedEffectID, next[idx].ConsumedAt, next[idx].UpdatedAt = effectID, now, now
	}
	next = pruneConsumed(next, effectID)
	if err := writeCommentsFile(s.filePath, next); err != nil {
		return err
	}
	s.comments = next
	return nil
}

func pruneConsumed(items []Comment, keepEffectID string) []Comment {
	var consumedIdx []int
	for i, c := range items {
		if c.Consumed() && c.ConsumedEffectID != keepEffectID {
			consumedIdx = append(consumedIdx, i)
		}
	}
	if len(consumedIdx) <= maxRetainedConsumed {
		return items
	}
	slices.SortFunc(consumedIdx, func(a, b int) int { return items[a].ConsumedAt.Compare(items[b].ConsumedAt) })
	drop := make(map[int]bool, len(consumedIdx)-maxRetainedConsumed)
	for _, idx := range consumedIdx[:len(consumedIdx)-maxRetainedConsumed] {
		drop[idx] = true
	}
	out := make([]Comment, 0, len(items)-len(drop))
	for i, c := range items {
		if !drop[i] {
			out = append(out, c)
		}
	}
	return out
}

func canonicalStorePath(input string) (string, error) {
	abs, err := filepath.Abs(input)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved), nil
	}
	var suffix []string
	for curr := abs; ; {
		parent := filepath.Dir(curr)
		if parent == curr {
			return abs, nil
		}
		suffix, curr = append(suffix, filepath.Base(curr)), parent
		if resolved, err := filepath.EvalSymlinks(curr); err == nil {
			slices.Reverse(suffix)
			return filepath.Clean(filepath.Join(append([]string{resolved}, suffix...)...)), nil
		}
	}
}

func validateBody(body string) (string, error) {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return "", newError(ErrorCodeInvalid, "review comment body cannot be empty", nil)
	}
	if len(trimmed) > MaxCommentBodyBytes {
		return "", newError(ErrorCodeInvalid, "review comment body exceeds size limit", map[string]any{"max_bytes": MaxCommentBodyBytes})
	}
	return trimmed, nil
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
	payload := append(encoded, '\n')
	_, err = revisionfile.Mutate(context.Background(), filePath, revisionfile.Options{FileMode: 0o600, DirectoryMode: 0o700}, func(revisionfile.Snapshot) ([]byte, error) {
		return payload, nil
	})
	return err
}

func newCommentID() string {
	var raw [8]byte
	_, _ = cryptorand.Read(raw[:])
	return "cmt_" + hex.EncodeToString(raw[:])
}
