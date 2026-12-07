// Package workspacefs provides single-workspace path confinement, lightweight
// locking, optimistic-concurrency saves, and atomic UTF-8 text edits without a
// separate blob store or write-ahead journal. Turn-level diffing and rollback
// are owned by the unified Git snapshot repository.
package workspacefs

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"denova/internal/portablepath"
	workspacelayout "denova/internal/workspace"
)

const (
	ErrorCodeInvalidEdit      = "invalid_edit"
	ErrorCodeNoChange         = "no_change"
	ErrorCodeRevisionConflict = "revision_conflict"
	ErrorCodeNotFound         = "not_found"
	ErrorCodeConflict         = "conflict"

	// MaxMutationFileBytes caps regular files read or mutated through workspacefs.
	MaxMutationFileBytes     = 16 * 1024 * 1024
	maxMutationFragmentBytes = 4 * 1024 * 1024
	maxMutationEdits         = 256
	maxMutationReplacements  = 10_000
	maxMutationScanBytes     = 64 * 1024 * 1024
)

// Error is a stable, transport-neutral failure returned by workspacefs.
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

func newError(code, message string, details map[string]any) *Error {
	return &Error{Code: code, Message: message, Details: details}
}

// TextEdit describes one literal replacement inside ApplyEdits.
type TextEdit struct {
	ID         string `json:"id,omitempty"`
	OldString  string `json:"old_string"`
	NewString  string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all,omitempty"`
}

// AppliedEdit records the replacement count applied for one TextEdit.
type AppliedEdit struct {
	ID           string `json:"id"`
	Replacements int    `json:"replacements"`
}

// Metadata identifies the caller executing a workspace mutation.
type Metadata struct {
	RunID      string `json:"run_id,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
}

// ApplyEditsRequest applies literal replacements to an existing UTF-8 file.
type ApplyEditsRequest struct {
	Path         string     `json:"path"`
	BaseRevision string     `json:"base_revision,omitempty"`
	Edits        []TextEdit `json:"edits"`
	Metadata     Metadata   `json:"metadata"`
}

// ReplaceFileRequest creates or overwrites a regular UTF-8 file.
type ReplaceFileRequest struct {
	Path         string   `json:"path"`
	Content      string   `json:"content"`
	BaseRevision string   `json:"base_revision,omitempty"`
	Metadata     Metadata `json:"metadata"`
}

// DeleteFileRequest removes an existing regular file.
type DeleteFileRequest struct {
	Path         string   `json:"path"`
	BaseRevision string   `json:"base_revision,omitempty"`
	Metadata     Metadata `json:"metadata"`
}

// SaveResult reports whether an editor save modified bytes on disk.
type SaveResult struct {
	Revision string `json:"revision"`
	Changed  bool   `json:"changed"`
}

// MutationResult describes one completed atomic file mutation.
type MutationResult struct {
	ID           string        `json:"id"`
	Path         string        `json:"path"`
	BaseRevision string        `json:"base_revision"`
	Revision     string        `json:"revision"`
	BeforeExists bool          `json:"before_exists"`
	AfterExists  bool          `json:"after_exists"`
	Edits        []AppliedEdit `json:"edits,omitempty"`
	FileStats    *FileStats    `json:"file_stats,omitempty"`
	RunID        string        `json:"run_id,omitempty"`
	SessionID    string        `json:"session_id,omitempty"`
	ToolCallID   string        `json:"tool_call_id,omitempty"`
}

var workspaceServices = struct {
	sync.Mutex
	items map[string]*Service
}{items: map[string]*Service{}}

// Service coordinates atomic file mutations and snapshot read locks for one workspace.
type Service struct {
	workspace         string
	stateRoot         string
	nestedStateRel    string
	workspaceIdentity os.FileInfo
	mu                sync.RWMutex
}

// Revision returns the canonical SHA-256 content revision string.
func Revision(content []byte) string {
	sum := sha256.Sum256(content)
	return fmt.Sprintf("sha256:%x", sum[:])
}

func resolveAncestorSymlinks(input string) string {
	clean := filepath.Clean(input)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved)
	}
	var suffix []string
	curr := clean
	for {
		parent := filepath.Dir(curr)
		if parent == curr {
			return clean
		}
		suffix = append(suffix, filepath.Base(curr))
		curr = parent
		if resolved, err := filepath.EvalSymlinks(curr); err == nil {
			parts := make([]string, 0, len(suffix)+1)
			parts = append(parts, resolved)
			for i := len(suffix) - 1; i >= 0; i-- {
				parts = append(parts, suffix[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
	}
}

func stateRevision(content []byte, exists bool) string {
	if !exists {
		return "missing"
	}
	return Revision(content)
}

// ForWorkspace returns the shared Service for workspace with no separate stateRoot.
func ForWorkspace(workspace string) (*Service, error) {
	return forWorkspaceAt(workspace, "")
}

// ForWorkspaceAt returns the shared Service for workspace, recording stateRoot
// so internal Project Store files nested beneath workspace can never be mutated.
func ForWorkspaceAt(workspace, stateRoot string) (*Service, error) {
	stateRoot = strings.TrimSpace(stateRoot)
	if stateRoot == "" {
		return nil, newError(ErrorCodeConflict, "Project Store root is empty", nil)
	}
	absState, err := filepath.Abs(stateRoot)
	if err != nil {
		return nil, err
	}
	return forWorkspaceAt(workspace, filepath.Clean(absState))
}

func forWorkspaceAt(workspace, stateRoot string) (*Service, error) {
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return nil, newError(ErrorCodeConflict, "workspace path is empty", nil)
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return nil, err
	}
	if canonical, canonErr := filepath.EvalSymlinks(abs); canonErr == nil {
		abs = canonical
	}
	abs = filepath.Clean(abs)
	info, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, newError(ErrorCodeNotFound, "workspace directory not found", map[string]any{"workspace": abs})
		}
		return nil, err
	}
	if !info.IsDir() {
		return nil, newError(ErrorCodeConflict, "workspace path is not a directory", map[string]any{"workspace": abs})
	}
	canonicalState := stateRoot
	if canonicalState != "" {
		canonicalState = resolveAncestorSymlinks(canonicalState)
	}

	workspaceServices.Lock()
	defer workspaceServices.Unlock()
	if existing := workspaceServices.items[abs]; existing != nil {
		if os.SameFile(existing.workspaceIdentity, info) {
			if canonicalState != "" && existing.stateRoot != "" && existing.stateRoot != canonicalState {
				return nil, newError(ErrorCodeConflict, "workspace is already bound to a different Project Store", map[string]any{
					"workspace": abs,
				})
			}
			if canonicalState != "" && existing.stateRoot == "" {
				existing.stateRoot = canonicalState
				existing.nestedStateRel = computeNestedRel(abs, canonicalState)
			}
			return existing, nil
		}
	}
	svc := &Service{
		workspace:         abs,
		stateRoot:         canonicalState,
		nestedStateRel:    computeNestedRel(abs, canonicalState),
		workspaceIdentity: info,
	}
	workspaceServices.items[abs] = svc
	return svc, nil
}

func computeNestedRel(workspace, stateRoot string) string {
	if stateRoot == "" {
		return ""
	}
	rel, err := filepath.Rel(workspace, stateRoot)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(filepath.Clean(rel))
}

// ForgetWorkspace evicts the cached Service for workspace after draining active locks.
func ForgetWorkspace(workspace string) error {
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return newError(ErrorCodeConflict, "workspace path is empty", nil)
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return err
	}
	if canonical, canonErr := filepath.EvalSymlinks(abs); canonErr == nil {
		abs = canonical
	}
	abs = filepath.Clean(abs)
	workspaceServices.Lock()
	svc := workspaceServices.items[abs]
	delete(workspaceServices.items, abs)
	workspaceServices.Unlock()
	if svc == nil {
		return nil
	}
	svc.mu.Lock()
	svc.mu.Unlock()
	return nil
}

// Workspace returns the canonical absolute workspace directory.
func (s *Service) Workspace() string {
	if s == nil {
		return ""
	}
	return s.workspace
}

// StateRoot returns the associated Project Store root when configured.
func (s *Service) StateRoot() string {
	if s == nil {
		return ""
	}
	return s.stateRoot
}

// WithReadLock executes a read-only workspace operation (such as a snapshot or
// diff scan) concurrently with other readers while excluding overlapping atomic writes.
func (s *Service) WithReadLock(ctx context.Context, action func() error) error {
	if s == nil {
		return newError(ErrorCodeConflict, "workspace service is nil", nil)
	}
	if action == nil {
		return newError(ErrorCodeConflict, "workspace action is nil", nil)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := contextErr(ctx); err != nil {
		return err
	}
	return action()
}

// WithWriteLock serializes multi-file structural mutations (such as chapter
// renumbering, version restores, or resource pack installs). Never hold it
// across arbitrary long-running shell commands.
func (s *Service) WithWriteLock(ctx context.Context, action func() error) error {
	if s == nil {
		return newError(ErrorCodeConflict, "workspace service is nil", nil)
	}
	if action == nil {
		return newError(ErrorCodeConflict, "workspace action is nil", nil)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := contextErr(ctx); err != nil {
		return err
	}
	return action()
}

// VisibleRelPath validates and normalizes a workspace-relative path. Regular
// dotfiles (such as .gitignore or .github/workflows/ci.yml) are permitted; only
// .git, Denova metadata directories, nested Project Store paths, traversals,
// and non-portable names are rejected.
func (s *Service) VisibleRelPath(input string) (string, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return "", newError(ErrorCodeInvalidEdit, "workspace path is empty", nil)
	}
	var rel string
	if filepath.IsAbs(trimmed) {
		abs := filepath.Clean(trimmed)
		var err error
		rel, err = filepath.Rel(s.workspace, abs)
		if err != nil {
			return "", newError(ErrorCodeConflict, "file path is outside the workspace", map[string]any{"path": input})
		}
	} else {
		if strings.Contains(trimmed, `\`) {
			return "", newError(ErrorCodeConflict, "workspace paths must use forward slashes", map[string]any{"path": input})
		}
		for _, segment := range strings.Split(trimmed, "/") {
			if segment == ".." {
				return "", newError(ErrorCodeConflict, "workspace paths must not contain parent traversal segments", map[string]any{"path": input})
			}
		}
		rel = filepath.Clean(filepath.FromSlash(trimmed))
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", newError(ErrorCodeConflict, "file path is outside the workspace", map[string]any{"path": input})
	}
	portableRel := filepath.ToSlash(rel)
	for _, component := range strings.Split(portableRel, "/") {
		if component == "" || isReservedComponent(component) {
			return "", newError(ErrorCodeConflict, "reserved internal workspace paths cannot be changed", map[string]any{"path": input})
		}
	}
	if s.nestedStateRel != "" && (portableRel == s.nestedStateRel || strings.HasPrefix(portableRel, s.nestedStateRel+"/")) {
		return "", newError(ErrorCodeConflict, "Project Store paths cannot be changed directly", map[string]any{"path": input})
	}
	if err := portablepath.Validate(portableRel); err != nil {
		return "", newError(ErrorCodeConflict, "workspace path is not portable", map[string]any{"path": input, "cause": err.Error()})
	}
	if err := portablepath.CheckNoCollision(s.workspace, portableRel); err != nil {
		return "", newError(ErrorCodeConflict, "workspace path has a cross-platform filename collision", map[string]any{"path": input, "cause": err.Error()})
	}
	return portableRel, nil
}

func isReservedComponent(component string) bool {
	return component == ".git" ||
		component == workspacelayout.DataDirName ||
		component == workspacelayout.LegacyDataDirName
}

// ReadFile reads one regular visible file and returns its content and SHA-256 revision.
func (s *Service) ReadFile(path string) (string, string, error) {
	if s == nil {
		return "", "", newError(ErrorCodeConflict, "workspace service is nil", nil)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rel, err := s.VisibleRelPath(path)
	if err != nil {
		return "", "", err
	}
	data, _, err := s.readVisibleFileWithMode(rel)
	if err != nil {
		return "", "", err
	}
	return string(data), Revision(data), nil
}

// SaveFile persists an editor save after verifying optimistic baseRevision.
func (s *Service) SaveFile(ctx context.Context, path, content, baseRevision string) (SaveResult, error) {
	if s == nil {
		return SaveResult{}, newError(ErrorCodeConflict, "workspace service is nil", nil)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := contextErr(ctx); err != nil {
		return SaveResult{}, err
	}
	rel, err := s.VisibleRelPath(path)
	if err != nil {
		return SaveResult{}, err
	}
	expected, err := requireBaseRevision(rel, baseRevision)
	if err != nil {
		return SaveResult{}, err
	}
	before, beforeExists, err := s.readVisibleState(rel)
	if err != nil {
		return SaveResult{}, err
	}
	actual := stateRevision(before, beforeExists)
	if err := checkRevision(rel, expected, actual); err != nil {
		return SaveResult{}, err
	}
	after := []byte(content)
	if len(after) > MaxMutationFileBytes {
		return SaveResult{}, newError(ErrorCodeInvalidEdit, "workspace file exceeds the mutation limit", map[string]any{
			"path": rel, "max_bytes": MaxMutationFileBytes, "workspace_mutated": false,
		})
	}
	revision := Revision(after)
	if beforeExists && actual == revision {
		return SaveResult{Revision: revision, Changed: false}, nil
	}
	if err := s.atomicWriteVisibleFile(rel, after, nil); err != nil {
		return SaveResult{}, err
	}
	return SaveResult{Revision: revision, Changed: true}, nil
}

// ApplyEdits validates literal text replacements against the current file and writes atomically.
func (s *Service) ApplyEdits(ctx context.Context, req ApplyEditsRequest) (MutationResult, error) {
	if s == nil {
		return MutationResult{}, newError(ErrorCodeConflict, "workspace service is nil", nil)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := contextErr(ctx); err != nil {
		return MutationResult{}, err
	}
	rel, err := s.VisibleRelPath(req.Path)
	if err != nil {
		return MutationResult{}, err
	}
	before, beforeMode, err := s.readVisibleFileWithMode(rel)
	if err != nil {
		return MutationResult{}, err
	}
	actual := Revision(before)
	if expected := strings.TrimSpace(req.BaseRevision); expected != "" {
		if err := checkRevision(rel, expected, actual); err != nil {
			return MutationResult{}, err
		}
	}
	if !utf8.Valid(before) {
		return MutationResult{}, newError(ErrorCodeInvalidEdit, "workspace file is not valid UTF-8 text", map[string]any{
			"path": rel, "workspace_mutated": false,
		})
	}
	updated, applied, err := planTextEdits(rel, string(before), req.Edits)
	if err != nil {
		return MutationResult{}, err
	}
	after := []byte(updated)
	revision := Revision(after)
	if err := s.atomicWriteVisibleFile(rel, after, &beforeMode); err != nil {
		return MutationResult{}, err
	}
	stats := measureFileStats(after)
	return MutationResult{
		ID:           newID("chg"),
		Path:         rel,
		BaseRevision: actual,
		Revision:     revision,
		BeforeExists: true,
		AfterExists:  true,
		Edits:        applied,
		FileStats:    &stats,
		RunID:        strings.TrimSpace(req.Metadata.RunID),
		SessionID:    strings.TrimSpace(req.Metadata.SessionID),
		ToolCallID:   strings.TrimSpace(req.Metadata.ToolCallID),
	}, nil
}

// ReplaceFile creates or replaces a UTF-8 file atomically.
func (s *Service) ReplaceFile(ctx context.Context, req ReplaceFileRequest) (MutationResult, error) {
	if s == nil {
		return MutationResult{}, newError(ErrorCodeConflict, "workspace service is nil", nil)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := contextErr(ctx); err != nil {
		return MutationResult{}, err
	}
	rel, err := s.VisibleRelPath(req.Path)
	if err != nil {
		return MutationResult{}, err
	}
	if !utf8.ValidString(req.Content) {
		return MutationResult{}, newError(ErrorCodeInvalidEdit, "file content is not valid UTF-8 text", map[string]any{
			"path": rel, "workspace_mutated": false,
		})
	}
	after := []byte(req.Content)
	if len(after) > MaxMutationFileBytes {
		return MutationResult{}, newError(ErrorCodeInvalidEdit, "workspace file exceeds the mutation limit", map[string]any{
			"path": rel, "max_bytes": MaxMutationFileBytes, "workspace_mutated": false,
		})
	}
	before, beforeExists, err := s.readVisibleState(rel)
	if err != nil {
		return MutationResult{}, err
	}
	actual := stateRevision(before, beforeExists)
	if expected := strings.TrimSpace(req.BaseRevision); expected != "" {
		if err := checkRevision(rel, expected, actual); err != nil {
			return MutationResult{}, err
		}
	}
	revision := Revision(after)
	if beforeExists && actual == revision {
		return MutationResult{}, newError(ErrorCodeNoChange, "file content is unchanged", map[string]any{
			"path": rel, "revision": revision, "workspace_mutated": false,
		})
	}
	if err := s.atomicWriteVisibleFile(rel, after, nil); err != nil {
		return MutationResult{}, err
	}
	stats := measureFileStats(after)
	return MutationResult{
		ID:           newID("chg"),
		Path:         rel,
		BaseRevision: actual,
		Revision:     revision,
		BeforeExists: beforeExists,
		AfterExists:  true,
		FileStats:    &stats,
		RunID:        strings.TrimSpace(req.Metadata.RunID),
		SessionID:    strings.TrimSpace(req.Metadata.SessionID),
		ToolCallID:   strings.TrimSpace(req.Metadata.ToolCallID),
	}, nil
}

// DeleteFile removes an existing regular file atomically.
func (s *Service) DeleteFile(ctx context.Context, req DeleteFileRequest) (MutationResult, error) {
	if s == nil {
		return MutationResult{}, newError(ErrorCodeConflict, "workspace service is nil", nil)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := contextErr(ctx); err != nil {
		return MutationResult{}, err
	}
	rel, err := s.VisibleRelPath(req.Path)
	if err != nil {
		return MutationResult{}, err
	}
	before, _, err := s.readVisibleFileWithMode(rel)
	if err != nil {
		return MutationResult{}, err
	}
	actual := Revision(before)
	if expected := strings.TrimSpace(req.BaseRevision); expected != "" {
		if err := checkRevision(rel, expected, actual); err != nil {
			return MutationResult{}, err
		}
	}
	if err := s.atomicRemoveVisibleFile(rel); err != nil {
		return MutationResult{}, err
	}
	return MutationResult{
		ID:           newID("chg"),
		Path:         rel,
		BaseRevision: actual,
		Revision:     "missing",
		BeforeExists: true,
		AfterExists:  false,
		RunID:        strings.TrimSpace(req.Metadata.RunID),
		SessionID:    strings.TrimSpace(req.Metadata.SessionID),
		ToolCallID:   strings.TrimSpace(req.Metadata.ToolCallID),
	}, nil
}

func (s *Service) readVisibleState(rel string) ([]byte, bool, error) {
	data, _, err := s.readVisibleFileWithMode(rel)
	if err == nil {
		return data, true, nil
	}
	var typed *Error
	if errors.As(err, &typed) && typed.Code == ErrorCodeNotFound {
		return nil, false, nil
	}
	return nil, false, err
}

func (s *Service) readVisibleFileWithMode(rel string) ([]byte, os.FileMode, error) {
	root, err := s.openWorkspaceRoot()
	if err != nil {
		return nil, 0, err
	}
	defer root.Close()
	entryInfo, err := root.Lstat(filepath.FromSlash(rel))
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, newError(ErrorCodeNotFound, "workspace file not found", map[string]any{"path": rel, "workspace_mutated": false})
	}
	if err != nil {
		return nil, 0, err
	}
	if entryInfo.Mode()&os.ModeSymlink != 0 || !entryInfo.Mode().IsRegular() {
		return nil, 0, newError(ErrorCodeConflict, "workspace mutation only supports regular non-symlink files", map[string]any{"path": rel, "workspace_mutated": false})
	}
	file, err := root.Open(filepath.FromSlash(rel))
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, newError(ErrorCodeNotFound, "workspace file not found", map[string]any{"path": rel, "workspace_mutated": false})
	}
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(entryInfo, info) {
		return nil, 0, newError(ErrorCodeConflict, "workspace file changed while it was being opened", map[string]any{"path": rel, "workspace_mutated": false})
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxMutationFileBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if len(data) > MaxMutationFileBytes {
		return nil, 0, newError(ErrorCodeConflict, "workspace file exceeds the mutation limit", map[string]any{
			"path": rel, "max_bytes": MaxMutationFileBytes, "workspace_mutated": false,
		})
	}
	return data, info.Mode().Perm(), nil
}

func (s *Service) openWorkspaceRoot() (*os.Root, error) {
	if s == nil || s.workspaceIdentity == nil {
		return nil, newError(ErrorCodeConflict, "workspace service identity is unavailable", nil)
	}
	root, err := os.OpenRoot(s.workspace)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	if !os.SameFile(s.workspaceIdentity, info) {
		_ = root.Close()
		return nil, newError(ErrorCodeConflict, "workspace root identity changed; reopen the workspace", map[string]any{
			"workspace": s.workspace,
		})
	}
	return root, nil
}

func requireBaseRevision(path, baseRevision string) (string, error) {
	trimmed := strings.TrimSpace(baseRevision)
	if trimmed == "" {
		return "", newError(ErrorCodeRevisionConflict, "base_revision is required", map[string]any{
			"path": path, "workspace_mutated": false,
		})
	}
	return trimmed, nil
}

func checkRevision(path, expected, actual string) error {
	if expected == actual {
		return nil
	}
	return newError(ErrorCodeRevisionConflict, "file changed on disk since it was read", map[string]any{
		"path":              path,
		"expected_revision": expected,
		"actual_revision":   actual,
		"workspace_mutated": false,
	})
}

func contextErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

func newID(prefix string) string {
	var raw [8]byte
	_, _ = cryptorand.Read(raw[:])
	return prefix + "_" + hex.EncodeToString(raw[:])
}
