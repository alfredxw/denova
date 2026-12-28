// Package workspacefs provides single-workspace path confinement, lightweight
// locking, optimistic-concurrency saves, and atomic UTF-8 text edits.
package workspacefs

import (
	"cmp"
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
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
	ErrorCodeInvalidEdit                  = "invalid_edit"
	ErrorCodeNoChange                     = "no_change"
	ErrorCodeRevisionConflict             = "revision_conflict"
	ErrorCodeNotFound                     = "not_found"
	ErrorCodeConflict                     = "conflict"
	maxMutationFileBytes                  = 16 * 1024 * 1024
	maxMutationFragmentBytes              = 4 * 1024 * 1024
	maxMutationEdits                      = 256
	maxMutationReplacements               = 10_000
	maxMutationScanBytes                  = 64 * 1024 * 1024
	defaultVisibleFileMode    os.FileMode = 0o644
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
	workspace, stateRoot, nestedStateRel string
	workspaceIdentity                    os.FileInfo
	mu                                   sync.RWMutex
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
	canonicalState, err := workspacelayout.CanonicalPath(stateRoot)
	if err != nil {
		return nil, err
	}
	return forWorkspaceAt(workspace, canonicalState)
}

func forWorkspaceAt(workspace, canonicalState string) (*Service, error) {
	if workspace = strings.TrimSpace(workspace); workspace == "" {
		return nil, newError(ErrorCodeConflict, "workspace path is empty", nil)
	}
	abs, err := workspacelayout.CanonicalPath(workspace)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if errors.Is(err, os.ErrNotExist) {
		return nil, newError(ErrorCodeNotFound, "workspace directory not found", map[string]any{"workspace": abs})
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, newError(ErrorCodeConflict, "workspace path is not a directory", map[string]any{"workspace": abs})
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
	if workspace = strings.TrimSpace(workspace); workspace == "" {
		return newError(ErrorCodeConflict, "workspace path is empty", nil)
	}
	abs, err := workspacelayout.CanonicalPath(workspace)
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
	if s == nil || action == nil {
		return newError(ErrorCodeConflict, "workspace service or action is nil", nil)
	}
	if write {
		s.mu.Lock()
		defer s.mu.Unlock()
	} else {
		s.mu.RLock()
		defer s.mu.RUnlock()
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return action()
}

func (s *Service) withRootLock(ctx context.Context, inputPath string, write bool, action func(*os.Root, string) error) error {
	return s.withLock(ctx, write, func() error {
		rel, err := s.visibleRelPath(inputPath, write)
		if err != nil {
			return err
		}
		root, err := s.openWorkspaceRoot()
		if err != nil {
			return err
		}
		defer root.Close()
		return action(root, rel)
	})
}

// VisibleRelPath validates and normalizes a workspace-relative path.
func (s *Service) VisibleRelPath(input string) (string, error) {
	return s.visibleRelPath(input, true)
}

func (s *Service) visibleRelPath(input string, checkCollision bool) (string, error) {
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
		if strings.Contains(trimmed, `\`) || slices.Contains(strings.Split(trimmed, "/"), "..") {
			return "", newError(ErrorCodeConflict, "workspace path contains invalid separators or parent traversal", map[string]any{"path": input})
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
	if checkCollision {
		if err := portablepath.CheckNoCollision(s.workspace, portableRel); err != nil {
			return "", newError(ErrorCodeConflict, "workspace path has a cross-platform filename collision", map[string]any{"path": input, "cause": err.Error()})
		}
	}
	return portableRel, nil
}

func (s *Service) ReadFile(p string) (string, string, error) {
	var data []byte
	err := s.withRootLock(nil, p, false, func(root *os.Root, rel string) error {
		var readErr error
		data, _, readErr = readVisibleFileWithMode(root, rel)
		return readErr
	})
	if err != nil {
		return "", "", err
	}
	return string(data), Revision(data), nil
}

func (s *Service) SaveFile(ctx context.Context, p, content, baseRevision string) (SaveResult, error) {
	var res SaveResult
	err := s.withRootLock(ctx, p, true, func(root *os.Root, rel string) error {
		if strings.TrimSpace(baseRevision) == "" {
			return newError(ErrorCodeRevisionConflict, "base_revision is required", map[string]any{"path": rel, "workspace_mutated": false})
		}
		_, rev, _, changed, err := writeVisibleContent(ctx, root, rel, []byte(content), baseRevision)
		if err != nil {
			return err
		}
		res = SaveResult{Revision: rev, Changed: changed}
		return nil
	})
	return res, err
}

func (s *Service) ApplyEdits(ctx context.Context, req ApplyEditsRequest) (MutationResult, error) {
	var res MutationResult
	err := s.withRootLock(ctx, req.Path, true, func(root *os.Root, rel string) error {
		before, beforeMode, err := readVisibleFileWithMode(root, rel)
		if err != nil {
			return err
		}
		actual := Revision(before)
		if err := checkRevision(rel, req.BaseRevision, actual); err != nil {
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
		if err := atomicWriteVisibleFile(ctx, root, rel, after, &beforeMode); err != nil {
			return err
		}
		stats := measureFileStats(after)
		res = newMutationResult(rel, actual, Revision(after), true, true, applied, &stats, req.Metadata)
		return nil
	})
	return res, err
}

func (s *Service) ReplaceFile(ctx context.Context, req ReplaceFileRequest) (MutationResult, error) {
	var res MutationResult
	err := s.withRootLock(ctx, req.Path, true, func(root *os.Root, rel string) error {
		if !utf8.ValidString(req.Content) {
			return newError(ErrorCodeInvalidEdit, "file content is not valid UTF-8 text", map[string]any{"path": rel, "workspace_mutated": false})
		}
		after := []byte(req.Content)
		actual, rev, beforeExists, changed, err := writeVisibleContent(ctx, root, rel, after, req.BaseRevision)
		if err != nil {
			return err
		}
		if !changed {
			return newError(ErrorCodeNoChange, "file content is unchanged", map[string]any{"path": rel, "revision": rev, "workspace_mutated": false})
		}
		stats := measureFileStats(after)
		res = newMutationResult(rel, actual, rev, beforeExists, true, nil, &stats, req.Metadata)
		return nil
	})
	return res, err
}

func (s *Service) DeleteFile(ctx context.Context, req DeleteFileRequest) (MutationResult, error) {
	var res MutationResult
	err := s.withRootLock(ctx, req.Path, true, func(root *os.Root, rel string) error {
		before, _, err := readVisibleFileWithMode(root, rel)
		if err != nil {
			return err
		}
		actual := Revision(before)
		if err := checkRevision(rel, req.BaseRevision, actual); err != nil {
			return err
		}
		if err := root.Remove(filepath.FromSlash(rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := localfs.SyncRootDirectory(root, cmp.Or(path.Dir(rel), ".")); err != nil {
			return err
		}
		res = newMutationResult(rel, actual, "missing", true, false, nil, nil, req.Metadata)
		return nil
	})
	return res, err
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
	if err != nil || !os.SameFile(s.workspaceIdentity, info) {
		_ = root.Close()
		if err != nil {
			return nil, err
		}
		return nil, newError(ErrorCodeConflict, "workspace root identity changed; reopen the workspace", map[string]any{"workspace": s.workspace})
	}
	return root, nil
}

func writeVisibleContent(ctx context.Context, root *os.Root, rel string, after []byte, baseRev string) (actual, rev string, beforeExists, changed bool, err error) {
	if len(after) > maxMutationFileBytes {
		return "", "", false, false, newError(ErrorCodeInvalidEdit, "workspace file exceeds the mutation limit", map[string]any{"path": rel, "max_bytes": maxMutationFileBytes, "workspace_mutated": false})
	}
	actual, beforeExists, err = readVisibleRevision(root, rel)
	if err != nil {
		return "", "", false, false, err
	}
	if err := checkRevision(rel, baseRev, actual); err != nil {
		return "", "", false, false, err
	}
	rev = Revision(after)
	if beforeExists && actual == rev {
		return actual, rev, true, false, nil
	}
	if err := atomicWriteVisibleFile(ctx, root, rel, after, nil); err != nil {
		return "", "", false, false, err
	}
	return actual, rev, beforeExists, true, nil
}

func newMutationResult(rel, baseRev, rev string, beforeExists, afterExists bool, edits []AppliedEdit, stats *FileStats, meta Metadata) MutationResult {
	return MutationResult{
		ID: "chg_" + cryptorand.Text(), Path: rel, BaseRevision: baseRev, Revision: rev,
		BeforeExists: beforeExists, AfterExists: afterExists, Edits: edits, FileStats: stats,
		RunID: strings.TrimSpace(meta.RunID), SessionID: strings.TrimSpace(meta.SessionID), ToolCallID: strings.TrimSpace(meta.ToolCallID),
	}
}

func readVisibleRevision(root *os.Root, rel string) (string, bool, error) {
	data, _, err := readVisibleFileWithMode(root, rel)
	if err == nil {
		return Revision(data), true, nil
	}
	var typed *Error
	if errors.As(err, &typed) && typed.Code == ErrorCodeNotFound {
		return "missing", false, nil
	}
	return "", false, err
}

func readVisibleFileWithMode(root *os.Root, rel string) ([]byte, os.FileMode, error) {
	relOS := filepath.FromSlash(rel)
	notFound := func() *Error {
		return newError(ErrorCodeNotFound, "workspace file not found", map[string]any{"path": rel, "workspace_mutated": false})
	}
	entryInfo, err := root.Lstat(relOS)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, notFound()
	}
	if err != nil {
		return nil, 0, err
	}
	if entryInfo.Mode()&os.ModeSymlink != 0 || !entryInfo.Mode().IsRegular() {
		return nil, 0, newError(ErrorCodeConflict, "workspace mutation only supports regular non-symlink files", map[string]any{"path": rel, "workspace_mutated": false})
	}
	f, err := root.Open(relOS)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, notFound()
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
	data, err := io.ReadAll(io.LimitReader(f, maxMutationFileBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if len(data) > maxMutationFileBytes {
		return nil, 0, newError(ErrorCodeConflict, "workspace file exceeds the mutation limit", map[string]any{"path": rel, "max_bytes": maxMutationFileBytes, "workspace_mutated": false})
	}
	return data, info.Mode().Perm(), nil
}

func atomicWriteVisibleFile(ctx context.Context, root *os.Root, rel string, content []byte, requestedMode *os.FileMode) error {
	if err := ensureVisibleParent(root, cmp.Or(path.Dir(rel), ".")); err != nil {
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
	return workspacelayout.WriteRootFileAtomic(ctx, root, rel, content, workspacelayout.RootWriteOptions{
		Mode: mode, ForceMode: requestedMode != nil,
	})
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

func checkRevision(p, expected, actual string) error {
	if expected = strings.TrimSpace(expected); expected == "" || expected == actual {
		return nil
	}
	return newError(ErrorCodeRevisionConflict, "file changed on disk since it was read", map[string]any{
		"path": p, "expected_revision": expected, "actual_revision": actual, "workspace_mutated": false,
	})
}
