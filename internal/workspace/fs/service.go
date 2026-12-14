// Package workspacefs provides single-workspace path confinement, lightweight
// locking, optimistic-concurrency saves, and atomic UTF-8 text edits.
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
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"denova/internal/localfs"
	"denova/internal/portablepath"
	workspacelayout "denova/internal/workspace"
)

const (
	ErrorCodeInvalidEdit      = "invalid_edit"
	ErrorCodeNoChange         = "no_change"
	ErrorCodeRevisionConflict = "revision_conflict"
	ErrorCodeNotFound         = "not_found"
	ErrorCodeConflict         = "conflict"

	MaxMutationFileBytes     = 16 * 1024 * 1024
	maxMutationFragmentBytes = 4 * 1024 * 1024
	maxMutationEdits         = 256
	maxMutationReplacements  = 10_000
	maxMutationScanBytes     = 64 * 1024 * 1024

	defaultVisibleFileMode os.FileMode = 0o644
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

func newError(code, message string, details map[string]any) *Error {
	return &Error{Code: code, Message: message, Details: details}
}

type FileStats struct {
	Bytes                   int `json:"bytes"`
	Characters              int `json:"characters"`
	NonWhitespaceCharacters int `json:"non_whitespace_characters"`
	Lines                   int `json:"lines"`
}

type TextEdit struct {
	ID         string `json:"id,omitempty"`
	OldString  string `json:"old_string"`
	NewString  string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all,omitempty"`
}

type AppliedEdit struct {
	ID           string `json:"id"`
	Replacements int    `json:"replacements"`
}

type Metadata struct {
	RunID      string `json:"run_id,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
}

type ApplyEditsRequest struct {
	Path         string     `json:"path"`
	BaseRevision string     `json:"base_revision,omitempty"`
	Edits        []TextEdit `json:"edits"`
	Metadata     Metadata   `json:"metadata"`
}

type ReplaceFileRequest struct {
	Path         string   `json:"path"`
	Content      string   `json:"content"`
	BaseRevision string   `json:"base_revision,omitempty"`
	Metadata     Metadata `json:"metadata"`
}

type DeleteFileRequest struct {
	Path         string   `json:"path"`
	BaseRevision string   `json:"base_revision,omitempty"`
	Metadata     Metadata `json:"metadata"`
}

type SaveResult struct {
	Revision string `json:"revision"`
	Changed  bool   `json:"changed"`
}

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

func Revision(content []byte) string {
	sum := sha256.Sum256(content)
	return fmt.Sprintf("sha256:%x", sum[:])
}

func ForWorkspace(workspace string) (*Service, error) { return forWorkspaceAt(workspace, "") }

func ForWorkspaceAt(workspace, stateRoot string) (*Service, error) {
	if stateRoot = strings.TrimSpace(stateRoot); stateRoot == "" {
		return nil, newError(ErrorCodeConflict, "Project Store root is empty", nil)
	}
	absState, err := filepath.Abs(stateRoot)
	if err != nil {
		return nil, err
	}
	return forWorkspaceAt(workspace, filepath.Clean(absState))
}

func forWorkspaceAt(workspace, stateRoot string) (*Service, error) {
	abs, err := canonicalWorkspacePath(workspace)
	if err != nil {
		return nil, err
	}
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
	if existing := workspaceServices.items[abs]; existing != nil && os.SameFile(existing.workspaceIdentity, info) {
		if canonicalState != "" && existing.stateRoot != "" && existing.stateRoot != canonicalState {
			return nil, newError(ErrorCodeConflict, "workspace is already bound to a different Project Store", map[string]any{"workspace": abs})
		}
		if canonicalState != "" && existing.stateRoot == "" {
			existing.stateRoot, existing.nestedStateRel = canonicalState, computeNestedRel(abs, canonicalState)
		}
		return existing, nil
	}
	svc := &Service{workspace: abs, stateRoot: canonicalState, nestedStateRel: computeNestedRel(abs, canonicalState), workspaceIdentity: info}
	workspaceServices.items[abs] = svc
	return svc, nil
}

func ForgetWorkspace(workspace string) error {
	abs, err := canonicalWorkspacePath(workspace)
	if err != nil {
		return err
	}
	workspaceServices.Lock()
	svc := workspaceServices.items[abs]
	delete(workspaceServices.items, abs)
	workspaceServices.Unlock()
	if svc != nil {
		svc.mu.Lock()
		svc.mu.Unlock()
	}
	return nil
}

func (s *Service) Workspace() string {
	if s == nil {
		return ""
	}
	return s.workspace
}

func (s *Service) StateRoot() string {
	if s == nil {
		return ""
	}
	return s.stateRoot
}

func (s *Service) WithReadLock(ctx context.Context, action func() error) error {
	return s.withLock(ctx, false, action)
}

func (s *Service) WithWriteLock(ctx context.Context, action func() error) error {
	return s.withLock(ctx, true, action)
}

func (s *Service) withLock(ctx context.Context, write bool, action func() error) error {
	if s == nil {
		return newError(ErrorCodeConflict, "workspace service is nil", nil)
	}
	if action == nil {
		return newError(ErrorCodeConflict, "workspace action is nil", nil)
	}
	if write {
		s.mu.Lock()
		defer s.mu.Unlock()
	} else {
		s.mu.RLock()
		defer s.mu.RUnlock()
	}
	if err := contextErr(ctx); err != nil {
		return err
	}
	return action()
}

// VisibleRelPath validates and normalizes a workspace-relative path.
func (s *Service) VisibleRelPath(input string) (string, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return "", newError(ErrorCodeInvalidEdit, "workspace path is empty", nil)
	}
	var rel string
	if filepath.IsAbs(trimmed) {
		var err error
		if rel, err = filepath.Rel(s.workspace, filepath.Clean(trimmed)); err != nil {
			return "", newError(ErrorCodeConflict, "file path is outside the workspace", map[string]any{"path": input})
		}
	} else {
		if strings.Contains(trimmed, `\`) {
			return "", newError(ErrorCodeConflict, "workspace paths must use forward slashes", map[string]any{"path": input})
		}
		if slices.Contains(strings.Split(trimmed, "/"), "..") {
			return "", newError(ErrorCodeConflict, "workspace paths must not contain parent traversal segments", map[string]any{"path": input})
		}
		rel = filepath.Clean(filepath.FromSlash(trimmed))
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", newError(ErrorCodeConflict, "file path is outside the workspace", map[string]any{"path": input})
	}
	portableRel := filepath.ToSlash(rel)
	for comp := range strings.SplitSeq(portableRel, "/") {
		if comp == "" || comp == ".git" || comp == workspacelayout.DataDirName || comp == workspacelayout.LegacyDataDirName {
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

func (s *Service) ReadFile(p string) (string, string, error) {
	if s == nil {
		return "", "", newError(ErrorCodeConflict, "workspace service is nil", nil)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rel, err := s.VisibleRelPath(p)
	if err != nil {
		return "", "", err
	}
	data, _, err := s.readVisibleFileWithMode(rel)
	if err != nil {
		return "", "", err
	}
	return string(data), Revision(data), nil
}

func (s *Service) SaveFile(ctx context.Context, p, content, baseRevision string) (SaveResult, error) {
	var res SaveResult
	err := s.withLock(ctx, true, func() error {
		rel, err := s.VisibleRelPath(p)
		if err != nil {
			return err
		}
		expected := strings.TrimSpace(baseRevision)
		if expected == "" {
			return newError(ErrorCodeRevisionConflict, "base_revision is required", map[string]any{"path": rel, "workspace_mutated": false})
		}
		before, beforeExists, err := s.readVisibleState(rel)
		if err != nil {
			return err
		}
		actual := stateRevision(before, beforeExists)
		if err := checkRevision(rel, expected, actual); err != nil {
			return err
		}
		after := []byte(content)
		if len(after) > MaxMutationFileBytes {
			return newError(ErrorCodeInvalidEdit, "workspace file exceeds the mutation limit", map[string]any{"path": rel, "max_bytes": MaxMutationFileBytes, "workspace_mutated": false})
		}
		rev := Revision(after)
		if beforeExists && actual == rev {
			res = SaveResult{Revision: rev, Changed: false}
			return nil
		}
		if err := s.atomicWriteVisibleFile(rel, after, nil); err != nil {
			return err
		}
		res = SaveResult{Revision: rev, Changed: true}
		return nil
	})
	return res, err
}

func (s *Service) ApplyEdits(ctx context.Context, req ApplyEditsRequest) (MutationResult, error) {
	var res MutationResult
	err := s.withLock(ctx, true, func() error {
		rel, err := s.VisibleRelPath(req.Path)
		if err != nil {
			return err
		}
		before, beforeMode, err := s.readVisibleFileWithMode(rel)
		if err != nil {
			return err
		}
		actual := Revision(before)
		if err := checkOptionalRevision(rel, req.BaseRevision, actual); err != nil {
			return err
		}
		if !utf8.Valid(before) {
			return newError(ErrorCodeInvalidEdit, "workspace file is not valid UTF-8 text", map[string]any{"path": rel, "workspace_mutated": false})
		}
		updated, applied, err := planTextEdits(rel, string(before), req.Edits)
		if err != nil {
			return err
		}
		after := []byte(updated)
		if err := s.atomicWriteVisibleFile(rel, after, &beforeMode); err != nil {
			return err
		}
		stats := measureFileStats(after)
		res = buildMutationResult(rel, actual, Revision(after), true, true, applied, &stats, req.Metadata)
		return nil
	})
	return res, err
}

func (s *Service) ReplaceFile(ctx context.Context, req ReplaceFileRequest) (MutationResult, error) {
	var res MutationResult
	err := s.withLock(ctx, true, func() error {
		rel, err := s.VisibleRelPath(req.Path)
		if err != nil {
			return err
		}
		if !utf8.ValidString(req.Content) {
			return newError(ErrorCodeInvalidEdit, "file content is not valid UTF-8 text", map[string]any{"path": rel, "workspace_mutated": false})
		}
		after := []byte(req.Content)
		if len(after) > MaxMutationFileBytes {
			return newError(ErrorCodeInvalidEdit, "workspace file exceeds the mutation limit", map[string]any{"path": rel, "max_bytes": MaxMutationFileBytes, "workspace_mutated": false})
		}
		before, beforeExists, err := s.readVisibleState(rel)
		if err != nil {
			return err
		}
		actual := stateRevision(before, beforeExists)
		if err := checkOptionalRevision(rel, req.BaseRevision, actual); err != nil {
			return err
		}
		rev := Revision(after)
		if beforeExists && actual == rev {
			return newError(ErrorCodeNoChange, "file content is unchanged", map[string]any{"path": rel, "revision": rev, "workspace_mutated": false})
		}
		if err := s.atomicWriteVisibleFile(rel, after, nil); err != nil {
			return err
		}
		stats := measureFileStats(after)
		res = buildMutationResult(rel, actual, rev, beforeExists, true, nil, &stats, req.Metadata)
		return nil
	})
	return res, err
}

func (s *Service) DeleteFile(ctx context.Context, req DeleteFileRequest) (MutationResult, error) {
	var res MutationResult
	err := s.withLock(ctx, true, func() error {
		rel, err := s.VisibleRelPath(req.Path)
		if err != nil {
			return err
		}
		before, _, err := s.readVisibleFileWithMode(rel)
		if err != nil {
			return err
		}
		actual := Revision(before)
		if err := checkOptionalRevision(rel, req.BaseRevision, actual); err != nil {
			return err
		}
		if err := s.atomicRemoveVisibleFile(rel); err != nil {
			return err
		}
		res = buildMutationResult(rel, actual, "missing", true, false, nil, nil, req.Metadata)
		return nil
	})
	return res, err
}

func buildMutationResult(rel, baseRev, rev string, beforeExists, afterExists bool, edits []AppliedEdit, stats *FileStats, meta Metadata) MutationResult {
	return MutationResult{
		ID: newID("chg"), Path: rel, BaseRevision: baseRev, Revision: rev,
		BeforeExists: beforeExists, AfterExists: afterExists, Edits: edits, FileStats: stats,
		RunID: strings.TrimSpace(meta.RunID), SessionID: strings.TrimSpace(meta.SessionID), ToolCallID: strings.TrimSpace(meta.ToolCallID),
	}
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
	relOS := filepath.FromSlash(rel)
	entryInfo, err := root.Lstat(relOS)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, newError(ErrorCodeNotFound, "workspace file not found", map[string]any{"path": rel, "workspace_mutated": false})
	}
	if err != nil {
		return nil, 0, err
	}
	if entryInfo.Mode()&os.ModeSymlink != 0 || !entryInfo.Mode().IsRegular() {
		return nil, 0, newError(ErrorCodeConflict, "workspace mutation only supports regular non-symlink files", map[string]any{"path": rel, "workspace_mutated": false})
	}
	f, err := root.Open(relOS)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, newError(ErrorCodeNotFound, "workspace file not found", map[string]any{"path": rel, "workspace_mutated": false})
	}
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(entryInfo, info) {
		return nil, 0, newError(ErrorCodeConflict, "workspace file changed while it was being opened", map[string]any{"path": rel, "workspace_mutated": false})
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxMutationFileBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if len(data) > MaxMutationFileBytes {
		return nil, 0, newError(ErrorCodeConflict, "workspace file exceeds the mutation limit", map[string]any{"path": rel, "max_bytes": MaxMutationFileBytes, "workspace_mutated": false})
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
		return nil, newError(ErrorCodeConflict, "workspace root identity changed; reopen the workspace", map[string]any{"workspace": s.workspace})
	}
	return root, nil
}

func (s *Service) atomicWriteVisibleFile(rel string, content []byte, requestedMode *os.FileMode) error {
	root, err := s.openWorkspaceRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	parent := visibleParentRel(rel)
	if err := ensureVisibleParent(root, parent); err != nil {
		return err
	}
	mode := defaultVisibleFileMode
	if requestedMode != nil {
		mode = requestedMode.Perm()
	} else if info, err := root.Lstat(filepath.FromSlash(rel)); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return newError(ErrorCodeConflict, "workspace path is not a regular file", map[string]any{"path": rel, "workspace_mutated": false})
		}
		mode = info.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var rnd [8]byte
	if _, err := cryptorand.Read(rnd[:]); err != nil {
		return err
	}
	tmpPath := filepath.FromSlash(path.Join(parent, fmt.Sprintf(".%s.denova-%x.tmp", path.Base(rel), rnd[:])))
	f, err := root.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	removeTmp := true
	defer func() {
		_ = f.Close()
		if removeTmp {
			_ = root.Remove(tmpPath)
		}
	}()
	if requestedMode != nil {
		if err := f.Chmod(mode); err != nil {
			return err
		}
	}
	if _, err := f.Write(content); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmpPath, filepath.FromSlash(rel)); err != nil {
		return err
	}
	removeTmp = false
	return localfs.SyncRootDirectory(root, parent)
}

func (s *Service) atomicRemoveVisibleFile(rel string) error {
	root, err := s.openWorkspaceRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Remove(filepath.FromSlash(rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return localfs.SyncRootDirectory(root, visibleParentRel(rel))
}

func visibleParentRel(rel string) string {
	if parent := path.Dir(filepath.ToSlash(rel)); parent != "" {
		return parent
	}
	return "."
}

func ensureVisibleParent(root *os.Root, parent string) error {
	if parent == "." || parent == "" {
		return nil
	}
	current := "."
	for comp := range strings.SplitSeq(parent, "/") {
		if comp == "" || comp == "." {
			continue
		}
		next := path.Join(current, comp)
		nextOS := filepath.FromSlash(next)
		info, err := root.Lstat(nextOS)
		if errors.Is(err, os.ErrNotExist) {
			if mkErr := root.Mkdir(nextOS, 0o755); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
				return mkErr
			}
			_ = localfs.SyncRootDirectory(root, current)
			info, err = root.Lstat(nextOS)
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return newError(ErrorCodeConflict, "workspace parent path is not a regular directory", map[string]any{"path": next, "workspace_mutated": false})
		}
		current = next
	}
	return nil
}

func measureFileStats(content []byte) FileStats {
	stats := FileStats{Bytes: len(content)}
	if len(content) > 0 {
		stats.Lines = 1
	}
	for len(content) > 0 {
		r, size := utf8.DecodeRune(content)
		content = content[size:]
		stats.Characters++
		if r == '\n' {
			stats.Lines++
		}
		if !unicode.IsSpace(r) {
			stats.NonWhitespaceCharacters++
		}
	}
	return stats
}

func canonicalWorkspacePath(workspace string) (string, error) {
	if workspace = strings.TrimSpace(workspace); workspace == "" {
		return "", newError(ErrorCodeConflict, "workspace path is empty", nil)
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	if canonical, err := filepath.EvalSymlinks(abs); err == nil {
		abs = canonical
	}
	return filepath.Clean(abs), nil
}

func resolveAncestorSymlinks(input string) string {
	clean := filepath.Clean(input)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved)
	}
	var suffix []string
	for curr := clean; ; {
		parent := filepath.Dir(curr)
		if parent == curr {
			return clean
		}
		suffix, curr = append(suffix, filepath.Base(curr)), parent
		if resolved, err := filepath.EvalSymlinks(curr); err == nil {
			slices.Reverse(suffix)
			return filepath.Clean(filepath.Join(append([]string{resolved}, suffix...)...))
		}
	}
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

func stateRevision(content []byte, exists bool) string {
	if !exists {
		return "missing"
	}
	return Revision(content)
}

func checkOptionalRevision(p, expected, actual string) error {
	if expected = strings.TrimSpace(expected); expected != "" {
		return checkRevision(p, expected, actual)
	}
	return nil
}

func checkRevision(p, expected, actual string) error {
	if expected == actual {
		return nil
	}
	return newError(ErrorCodeRevisionConflict, "file changed on disk since it was read", map[string]any{
		"path": p, "expected_revision": expected, "actual_revision": actual, "workspace_mutated": false,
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
