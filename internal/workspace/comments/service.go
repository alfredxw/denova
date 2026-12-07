package comments

import (
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"denova/internal/localfs"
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

// ForStore returns the cached comments Service for a Project Store root,
// running the one-time backup-first v0.8.0 ledger migration if needed.
func ForStore(stateRoot string) (*Service, error) {
	stateRoot = strings.TrimSpace(stateRoot)
	if stateRoot == "" {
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
	if err := migrateLegacyLedgers(abs, filePath); err != nil {
		return nil, fmt.Errorf("migrate legacy review ledgers: %w", err)
	}
	items, err := readCommentsFile(filePath)
	if err != nil {
		return nil, err
	}
	svc := &Service{
		stateRoot: abs,
		filePath:  filePath,
		comments:  items,
	}
	storeRegistry.items[abs] = svc
	return svc, nil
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
	// Resolve symlinks on the nearest existing ancestor so paths share one
	// registry key before and after the store directory is first created (e.g.
	// /var -> /private/var on macOS).
	var suffix []string
	curr := abs
	for {
		parent := filepath.Dir(curr)
		if parent == curr {
			return abs, nil
		}
		suffix = append(suffix, filepath.Base(curr))
		curr = parent
		if resolved, err := filepath.EvalSymlinks(curr); err == nil {
			parts := make([]string, 0, len(suffix)+1)
			parts = append(parts, resolved)
			for i := len(suffix) - 1; i >= 0; i-- {
				parts = append(parts, suffix[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}

// ForgetStore removes a cached Service when a Project is relinked or archived.
func ForgetStore(stateRoot string) {
	stateRoot = strings.TrimSpace(stateRoot)
	if stateRoot == "" {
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

// List returns comments matching filter ordered by creation time.
func (s *Service) List(filter Filter) []Comment {
	if s == nil {
		return []Comment{}
	}
	kind := strings.TrimSpace(filter.Kind)
	path := strings.TrimSpace(filter.Path)
	loreID := strings.TrimSpace(filter.LoreID)
	snapshotID := strings.TrimSpace(filter.SnapshotID)
	sessionID := strings.TrimSpace(filter.SessionID)

	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Comment, 0, len(s.comments))
	for _, c := range s.comments {
		if !filter.IncludeConsumed && c.Consumed() {
			continue
		}
		if kind != "" && c.Target.Kind != kind {
			continue
		}
		if path != "" && c.Target.Path != path {
			continue
		}
		if loreID != "" && c.Target.LoreID != loreID {
			continue
		}
		if snapshotID != "" && c.Target.SnapshotID != snapshotID {
			continue
		}
		if sessionID != "" && c.SessionID != "" && c.SessionID != sessionID {
			continue
		}
		out = append(out, c)
	}
	return out
}

// GetPendingByIDs resolves the requested IDs in order, rejecting missing or
// already-consumed comments.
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

// Add creates and persists a new review comment. When snapshot is provided,
// the anchor is verified against it.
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
		anchor, err = ValidateAnchor(*snapshot, anchor)
		if err != nil {
			return Comment{}, err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	pending := 0
	for _, existing := range s.comments {
		if !existing.Consumed() {
			pending++
		}
	}
	if pending >= MaxPendingComments {
		return Comment{}, newError(ErrorCodeConflict, "pending review comment limit reached", map[string]any{"maximum": MaxPendingComments})
	}
	now := time.Now().UTC()
	created := Comment{
		ID:        newCommentID(),
		SessionID: strings.TrimSpace(req.SessionID),
		Target:    target,
		Anchor:    anchor,
		Body:      body,
		CreatedAt: now,
		UpdatedAt: now,
	}
	next := append(append([]Comment(nil), s.comments...), created)
	if err := writeCommentsFile(s.filePath, next); err != nil {
		return Comment{}, err
	}
	s.comments = next
	return created, nil
}

// Update edits the body of an unconsumed comment.
func (s *Service) Update(id, body string) (Comment, error) {
	if s == nil {
		return Comment{}, newError(ErrorCodeConflict, "comments service is nil", nil)
	}
	id = strings.TrimSpace(id)
	cleanBody, err := validateBody(body)
	if err != nil {
		return Comment{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := append([]Comment(nil), s.comments...)
	for i := range next {
		if next[i].ID != id {
			continue
		}
		if next[i].Consumed() {
			return Comment{}, newError(ErrorCodeConflict, "submitted review comments cannot be edited", map[string]any{"comment_id": id})
		}
		next[i].Body = cleanBody
		next[i].UpdatedAt = time.Now().UTC()
		if err := writeCommentsFile(s.filePath, next); err != nil {
			return Comment{}, err
		}
		s.comments = next
		return next[i], nil
	}
	return Comment{}, newError(ErrorCodeNotFound, "review comment not found", map[string]any{"comment_id": id})
}

// Delete permanently removes a comment from the store.
func (s *Service) Delete(id string) (Comment, error) {
	if s == nil {
		return Comment{}, newError(ErrorCodeConflict, "comments service is nil", nil)
	}
	id = strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, existing := range s.comments {
		if existing.ID != id {
			continue
		}
		next := make([]Comment, 0, len(s.comments)-1)
		next = append(next, s.comments[:i]...)
		next = append(next, s.comments[i+1:]...)
		if err := writeCommentsFile(s.filePath, next); err != nil {
			return Comment{}, err
		}
		s.comments = next
		return existing, nil
	}
	return Comment{}, newError(ErrorCodeNotFound, "review comment not found", map[string]any{"comment_id": id})
}

// Consume atomically marks every comment in ids as consumed by effectID.
// Replaying the same ids and non-empty effectID is idempotent.
func (s *Service) Consume(ids []string, effectID string) error {
	if s == nil {
		return newError(ErrorCodeConflict, "comments service is nil", nil)
	}
	if len(ids) == 0 {
		return nil
	}
	effectID = strings.TrimSpace(effectID)
	if effectID == "" {
		effectID = newCommentID()
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	indexByID := make(map[string]int, len(s.comments))
	for i, c := range s.comments {
		indexByID[c.ID] = i
	}
	allAlreadyConsumed := true
	targets := make([]int, 0, len(ids))
	for _, id := range ids {
		idx, ok := indexByID[id]
		if !ok {
			return newError(ErrorCodeNotFound, "review comment not found", map[string]any{"comment_id": id})
		}
		c := s.comments[idx]
		if c.Consumed() {
			if c.ConsumedEffectID != effectID {
				return newError(ErrorCodeConflict, "review comment was already submitted", map[string]any{"comment_id": id})
			}
			continue
		}
		allAlreadyConsumed = false
		targets = append(targets, idx)
	}
	if allAlreadyConsumed {
		return nil
	}
	now := time.Now().UTC()
	next := append([]Comment(nil), s.comments...)
	for _, idx := range targets {
		next[idx].ConsumedEffectID = effectID
		next[idx].ConsumedAt = now
		next[idx].UpdatedAt = now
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
	sort.Slice(consumedIdx, func(i, j int) bool {
		return items[consumedIdx[i]].ConsumedAt.Before(items[consumedIdx[j]].ConsumedAt)
	})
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
	dir := filepath.Dir(filePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if items == nil {
		items = []Comment{}
	}
	encoded, err := json.MarshalIndent(document{
		Version:  storeSchemaVersion,
		Comments: items,
	}, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var randBytes [8]byte
	_, _ = cryptorand.Read(randBytes[:])
	tmpName := fmt.Sprintf(".%s.%x.tmp", filepath.Base(filePath), randBytes[:])
	f, err := root.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	removeTmp := true
	defer func() {
		_ = f.Close()
		if removeTmp {
			_ = root.Remove(tmpName)
		}
	}()
	if _, err := f.Write(encoded); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmpName, filepath.Base(filePath)); err != nil {
		return err
	}
	removeTmp = false
	return localfs.SyncRootDirectory(root, ".")
}

func newCommentID() string {
	var raw [8]byte
	_, _ = cryptorand.Read(raw[:])
	return "cmt_" + hex.EncodeToString(raw[:])
}
