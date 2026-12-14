// Package projectfiles owns explicit Project-scoped file browsing and editing.
// It never changes the foreground Writing workspace: every operation resolves
// one stable Project ID to its current content directory and Project Store.
package projectfiles

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"denova/internal/book"
	"denova/internal/book/lore"
	"denova/internal/portablepath"
	projectdomain "denova/internal/project"
	"denova/internal/revisionfile"
	workspacefs "denova/internal/workspace/fs"
)

type EntryType string
type DirectoryChildrenState string
type DocumentKind string
type OperationKind string

const (
	EntryFile                 EntryType              = "file"
	EntryDirectory            EntryType              = "dir"
	DirectoryChildrenComplete DirectoryChildrenState = "complete"
	DirectoryChildrenPartial  DirectoryChildrenState = "partial"
	DocumentText              DocumentKind           = "text"
	DocumentImage             DocumentKind           = "image"
	DocumentBinary            DocumentKind           = "binary"
	OperationCreate           OperationKind          = "create"
	OperationDelete           OperationKind          = "delete"
	OperationRename           OperationKind          = "rename"
	OperationCopy             OperationKind          = "copy"
	OperationMove             OperationKind          = "move"

	maxAssetBytes = lore.MaxMaterialUploadBytes
	// DefaultTreeEntryLimit sits above ordinary creator projects to bound
	// response size without forcing repeated round trips for normal trees.
	DefaultTreeEntryLimit    = 100_000
	MaximumTreeEntryLimit    = 1_000_000
	maximumTreeResolveTarget = 256
	maximumResolvedDirChain  = 64
)

type Entry struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	Type    EntryType `json:"type"`
	Ignored bool      `json:"ignored,omitempty"`
	Symlink bool      `json:"symlink,omitempty"`
}

type DirectoryPage struct {
	Path          string                 `json:"path"`
	Revision      string                 `json:"revision"`
	Entries       []Entry                `json:"entries"`
	ChildrenState DirectoryChildrenState `json:"children_state"`
	Continuation  string                 `json:"continuation,omitempty"`
}

type TreeResolveTarget struct {
	ID     string `json:"id,omitempty"`
	Path   string `json:"path"`
	Cursor string `json:"cursor,omitempty"`
}

type TreeResolveRequest struct {
	Targets                      []TreeResolveTarget `json:"targets"`
	IncludeIgnored               bool                `json:"include_ignored,omitempty"`
	FollowSingleChildDirectories bool                `json:"follow_single_child_directories,omitempty"`
	Recursive                    bool                `json:"recursive,omitempty"`
	EntryBudget                  int                 `json:"entry_budget,omitempty"`
}

type TreeResolveResult struct {
	ID          string          `json:"id,omitempty"`
	Path        string          `json:"path"`
	OK          bool            `json:"ok"`
	Directories []DirectoryPage `json:"directories,omitempty"`
	Code        string          `json:"code,omitempty"`
	Error       string          `json:"error,omitempty"`
}

type TreeResolveResponse struct {
	ProjectID string              `json:"project_id"`
	Results   []TreeResolveResult `json:"results"`
}

type Document struct {
	ProjectID string       `json:"project_id"`
	Path      string       `json:"path"`
	Content   string       `json:"content,omitempty"`
	Revision  string       `json:"revision"`
	Kind      DocumentKind `json:"kind"`
	MIMEType  string       `json:"mime_type"`
	Size      int          `json:"size"`
	Editable  bool         `json:"editable"`
}

type SaveRequest struct {
	Path         string `json:"path"`
	Content      string `json:"content"`
	BaseRevision string `json:"base_revision"`
}

type SaveResult struct {
	ProjectID string `json:"project_id"`
	Path      string `json:"path"`
	Revision  string `json:"revision"`
	Changed   bool   `json:"changed"`
}

type Operation struct {
	ID      string        `json:"id,omitempty"`
	Kind    OperationKind `json:"kind"`
	Path    string        `json:"path"`
	Type    string        `json:"type,omitempty"`
	Content string        `json:"content,omitempty"`
	NewName string        `json:"new_name,omitempty"`
	To      string        `json:"to,omitempty"`
}

type OperationResult struct {
	ID    string        `json:"id,omitempty"`
	Kind  OperationKind `json:"kind"`
	OK    bool          `json:"ok"`
	Path  string        `json:"path,omitempty"`
	Code  string        `json:"code,omitempty"`
	Error string        `json:"error,omitempty"`
}

type ReplaceRequest struct {
	Query       string
	Replacement string
	Regex       bool
}

type ReplaceResult struct {
	ProjectID         string                   `json:"project_id"`
	Workspace         string                   `json:"workspace"`
	Files             []book.ReplaceFileResult `json:"files"`
	TotalReplacements int                      `json:"total_replacements"`
	Skipped           []string                 `json:"skipped"`
}

type Service struct {
	registry           *projectdomain.Registry
	versioningProvider MutationVersioningProvider
	treeEntryLimit     int
	versions           bookVersioningCache
}

type ServiceOption func(*Service)

func WithTreeEntryLimit(limit int) ServiceOption {
	return func(s *Service) { s.treeEntryLimit = normalizeTreeEntryLimit(limit) }
}

type MutationVersioning struct {
	Service  *book.VersionService
	Settings book.VersionAutoSettings
}

type MutationVersioningProvider interface {
	ProjectFileMutationVersioning(projectID, workspace, stateRoot string) MutationVersioning
}

type projectRuntime struct {
	record projectdomain.Record
	layout projectdomain.Layout
	files  *book.Service
	fs     *workspacefs.Service
}

var errSymlinkMutation = errors.New("project file operations do not follow symbolic links")

type symlinkPathBoundary uint8

const (
	symlinkPathIncludesLeaf symlinkPathBoundary = iota
	symlinkPathParentsOnly
)

func NewService(registry *projectdomain.Registry, options ...ServiceOption) *Service {
	return NewServiceWithVersioning(registry, nil, options...)
}

// NewServiceWithVersioning reuses a foreground Writing scheduler when the host
// has one and owns a scoped scheduler for every other version-capable Project.
func NewServiceWithVersioning(registry *projectdomain.Registry, provider MutationVersioningProvider, options ...ServiceOption) *Service {
	s := &Service{registry: registry, versioningProvider: provider, treeEntryLimit: DefaultTreeEntryLimit}
	for _, option := range options {
		if option != nil {
			option(s)
		}
	}
	return s
}

func (s *Service) ReadFile(_ context.Context, projectID, path string) (Document, error) {
	rt, rel, err := s.resolveFile(projectID, path)
	if err != nil {
		return Document{}, err
	}
	content, revision, err := rt.fs.ReadFile(rel)
	if err != nil {
		return Document{}, err
	}
	data := []byte(content)
	mimeType := detectMIMEType(rel, data)
	kind, editable := DocumentText, true
	if isPreviewableImageMIME(mimeType) {
		kind, editable, content = DocumentImage, false, ""
	} else if !utf8.Valid(data) || strings.IndexByte(content, 0) >= 0 {
		kind, editable, content = DocumentBinary, false, ""
	}
	return Document{
		ProjectID: rt.record.ID, Path: rel, Content: content, Revision: revision,
		Kind: kind, MIMEType: mimeType, Size: len(data), Editable: editable,
	}, nil
}

func (s *Service) ReadAsset(_ context.Context, projectID, path string) ([]byte, string, error) {
	rt, rel, err := s.resolveFile(projectID, path)
	if err != nil {
		return nil, "", err
	}
	if err := portablepath.CheckPath(rt.layout.ContentRoot, rel); err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(rt.layout.ContentRoot)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	file, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		return nil, "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("project path %q is not a regular file", rel)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxAssetBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxAssetBytes {
		return nil, "", fmt.Errorf("project asset %q exceeds %d bytes", rel, maxAssetBytes)
	}
	contentType := detectMIMEType(rel, data)
	if !isPreviewableImageMIME(contentType) {
		mimeType, _, err := lore.MaterialFormat(data)
		if err != nil || !strings.HasPrefix(mimeType, "audio/") {
			return nil, "", fmt.Errorf("project asset %q is not a previewable image or supported audio file", rel)
		}
		contentType = mimeType
	}
	return data, contentType, nil
}

// ResolveHostPath converts a project-relative tree item into an existing host
// path for an explicitly user-triggered native UI effect.
func (s *Service) ResolveHostPath(projectID, path string) (string, error) {
	rt, rel, err := s.resolveFile(projectID, path)
	if err != nil {
		return "", err
	}
	if err := rejectSymlinkPath(rt.layout.ContentRoot, rel, symlinkPathParentsOnly); err != nil {
		return "", err
	}
	hostPath := filepath.Join(rt.layout.ContentRoot, filepath.FromSlash(rel))
	if _, err := os.Lstat(hostPath); err != nil {
		return "", err
	}
	return hostPath, nil
}

func (s *Service) SaveFile(ctx context.Context, projectID string, request SaveRequest) (SaveResult, error) {
	rt, rel, err := s.resolveFile(projectID, request.Path)
	if err != nil {
		return SaveResult{}, err
	}
	saved, err := rt.fs.SaveFile(ctx, rel, request.Content, request.BaseRevision)
	if err != nil {
		return SaveResult{}, err
	}
	if saved.Changed {
		s.scheduleAutoVersion(rt)
	}
	return SaveResult{ProjectID: rt.record.ID, Path: rel, Revision: saved.Revision, Changed: saved.Changed}, nil
}

// CreateAsset adopts an immutable media result under the same workspace lock
// and portable path boundary as editor changes. It never replaces user content.
func (s *Service) CreateAsset(ctx context.Context, projectID, path string, data []byte) (SaveResult, error) {
	rt, rel, err := s.resolveFile(projectID, path)
	if err != nil {
		return SaveResult{}, err
	}
	var revision string
	fullPath := filepath.Join(rt.layout.ContentRoot, filepath.FromSlash(rel))
	err = rt.fs.WithWriteLock(ctx, func() error {
		if err := portablepath.CheckNoCollision(rt.layout.ContentRoot, rel); err != nil {
			return err
		}
		if err := rejectSymlinkPath(rt.layout.ContentRoot, rel, symlinkPathIncludesLeaf); err != nil {
			return err
		}
		saved, err := revisionfile.ReplaceIfRevision(ctx, fullPath, revisionfile.MissingRevision, data, revisionfile.Options{FileMode: 0600, DirectoryMode: 0700})
		revision = saved.Revision
		if errors.Is(err, revisionfile.ErrRevisionConflict) {
			if existing, readErr := revisionfile.Read(ctx, fullPath); readErr == nil && existing.Exists && bytes.Equal(existing.Content, data) {
				revision = existing.Revision
				return nil
			}
		}
		return err
	})
	if err != nil {
		return SaveResult{}, err
	}
	s.scheduleAutoVersion(rt)
	return SaveResult{ProjectID: projectID, Path: rel, Revision: revision, Changed: true}, nil
}

// ApplyOperations executes every item independently and keeps successful
// results even when neighbours are malformed or fail on disk.
func (s *Service) ApplyOperations(ctx context.Context, projectID string, operations []Operation) ([]OperationResult, error) {
	rt, err := s.resolve(projectID)
	if err != nil {
		return nil, err
	}
	versioning := s.mutationVersioning(rt)
	changed := false
	results := make([]OperationResult, 0, len(operations))
	for _, op := range operations {
		res := OperationResult{ID: op.ID, Kind: op.Kind}
		res.Path, err = s.applyOperation(ctx, rt, versioning, op)
		if err == nil {
			res.OK, changed = true, true
		} else {
			res.Code, res.Error = operationErrorCode(err), err.Error()
		}
		results = append(results, res)
	}
	if changed && versioning.Service != nil {
		versioning.Service.ScheduleAutoVersion(versioning.Settings)
	}
	return results, nil
}

func (s *Service) applyOperation(ctx context.Context, rt projectRuntime, versioning MutationVersioning, op Operation) (string, error) {
	path, err := normalizeRelativePath(op.Path, false)
	if err != nil {
		return "", err
	}
	resultPath := path
	err = rt.fs.WithWriteLock(ctx, func() error {
		root := rt.layout.ContentRoot
		switch op.Kind {
		case OperationCreate:
			if err := rejectSymlinkPath(root, path, symlinkPathIncludesLeaf); err != nil {
				return err
			}
			if op.Type != "file" && op.Type != "dir" {
				return fmt.Errorf("create operation type must be file or dir")
			}
			return rt.files.Create(path, op.Type, op.Content)
		case OperationDelete:
			if err := rejectSymlinkPath(root, path, symlinkPathParentsOnly); err != nil {
				return err
			}
			if versioning.Service != nil {
				if _, err := versioning.Service.Create("删除前自动备份", book.VersionSourceManual, versioning.Settings); err != nil && !errors.Is(err, book.ErrVersionClean) {
					return err
				}
			}
			return rt.files.Delete(path)
		case OperationRename:
			if err := rejectSymlinkPath(root, path, symlinkPathParentsOnly); err != nil {
				return err
			}
			if err := book.ValidateNewName(op.NewName); err != nil {
				return err
			}
			target := filepath.ToSlash(filepath.Join(filepath.Dir(filepath.FromSlash(path)), op.NewName))
			if err := rejectSymlinkPath(root, target, symlinkPathIncludesLeaf); err != nil {
				return err
			}
			var renameErr error
			resultPath, renameErr = rt.files.Rename(path, op.NewName)
			return renameErr
		case OperationCopy, OperationMove:
			boundary := symlinkPathParentsOnly
			if op.Kind == OperationCopy {
				boundary = symlinkPathIncludesLeaf
			}
			if err := rejectSymlinkPath(root, path, boundary); err != nil {
				return err
			}
			to, err := normalizeRelativePath(op.To, false)
			if err != nil {
				return err
			}
			if err := rejectSymlinkPath(root, to, symlinkPathIncludesLeaf); err != nil {
				return err
			}
			if op.Kind == OperationCopy {
				if err := rejectSymlinksBelow(root, path); err != nil {
					return err
				}
				resultPath = to
				return rt.files.Copy(path, to)
			}
			resultPath = to
			return rt.files.Move(path, to)
		default:
			return fmt.Errorf("unsupported project file operation %q", op.Kind)
		}
	})
	return resultPath, err
}

func (s *Service) Search(ctx context.Context, projectID, query string, limit int, options book.SearchOptions) ([]book.SearchResult, error) {
	rt, err := s.resolve(projectID)
	if err != nil {
		return nil, err
	}
	var results []book.SearchResult
	err = rt.fs.WithReadLock(ctx, func() error {
		var searchErr error
		results, searchErr = book.SearchWorkspace(rt.layout.ContentRoot, query, limit, options)
		return searchErr
	})
	return results, err
}

// Replace performs one Project-wide CAS replacement and creates a recoverable
// Book version before the first visible write.
func (s *Service) Replace(ctx context.Context, projectID string, request ReplaceRequest) (ReplaceResult, error) {
	rt, err := s.resolve(projectID)
	if err != nil {
		return ReplaceResult{}, err
	}
	query := strings.TrimSpace(request.Query)
	if query == "" {
		return ReplaceResult{}, fmt.Errorf("replacement query is required")
	}
	replacer, err := book.NewReplacer(query, request.Replacement, book.SearchOptions{Regex: request.Regex})
	if err != nil {
		return ReplaceResult{}, err
	}
	result := ReplaceResult{
		ProjectID: rt.record.ID, Workspace: rt.layout.ContentRoot,
		Files: []book.ReplaceFileResult{}, Skipped: []string{},
	}
	var hasMatch bool
	err = rt.fs.WithReadLock(ctx, func() error {
		var matchErr error
		hasMatch, matchErr = projectHasReplacement(rt, replacer)
		return matchErr
	})
	if err != nil || !hasMatch {
		return result, err
	}
	if supportsVersions(rt.record.Type) {
		if v := s.mutationVersioning(rt); v.Service != nil {
			err = rt.fs.WithReadLock(ctx, func() error {
				if _, createErr := v.Service.Create("Backup before replace all / 全局替换前自动备份", book.VersionSourceManual, v.Settings); createErr != nil && !errors.Is(createErr, book.ErrVersionClean) {
					return createErr
				}
				return nil
			})
			if err != nil {
				return ReplaceResult{}, fmt.Errorf("create replacement backup: %w", err)
			}
		}
	}
	candidates, err := book.ListReplaceCandidateFiles(rt.layout.ContentRoot, rt.layout.StoreRoot)
	if err != nil {
		return ReplaceResult{}, err
	}
	for _, path := range candidates {
		if err := ctx.Err(); err != nil {
			return ReplaceResult{}, err
		}
		content, revision, readErr := rt.fs.ReadFile(path)
		if readErr != nil || !book.IsSearchableContent([]byte(content)) {
			continue
		}
		next, count := replacer.ReplaceAll(content)
		if count == 0 || next == content {
			continue
		}
		saved, saveErr := rt.fs.SaveFile(ctx, path, next, revision)
		if saveErr != nil {
			var fsErr *workspacefs.Error
			if errors.As(saveErr, &fsErr) && fsErr.Code == workspacefs.ErrorCodeRevisionConflict {
				slog.WarnContext(ctx, "skipped concurrently modified replacement target", "project_id", rt.record.ID, "path", path)
				result.Skipped = append(result.Skipped, path)
				continue
			}
			return ReplaceResult{}, saveErr
		}
		if saved.Changed {
			result.Files = append(result.Files, book.ReplaceFileResult{Path: path, Replacements: count})
			result.TotalReplacements += count
		}
	}
	if len(result.Files) > 0 {
		s.scheduleAutoVersion(rt)
	}
	return result, nil
}

func projectHasReplacement(rt projectRuntime, replacer *book.Replacer) (bool, error) {
	candidates, err := book.ListReplaceCandidateFiles(rt.layout.ContentRoot, rt.layout.StoreRoot)
	if err != nil {
		return false, err
	}
	for _, path := range candidates {
		data, readErr := os.ReadFile(filepath.Join(rt.layout.ContentRoot, filepath.FromSlash(path)))
		if readErr != nil || !book.IsSearchableContent(data) {
			continue
		}
		if next, count := replacer.ReplaceAll(string(data)); count > 0 && next != string(data) {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) resolve(projectID string) (projectRuntime, error) {
	if s == nil || s.registry == nil {
		return projectRuntime{}, fmt.Errorf("project registry is unavailable")
	}
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return projectRuntime{}, fmt.Errorf("project ID is required")
	}
	record, layout, err := s.registry.Resolve(projectID, true)
	if err != nil {
		return projectRuntime{}, err
	}
	fsSvc, err := workspacefs.ForWorkspaceAt(layout.ContentRoot, layout.StoreRoot)
	if err != nil {
		return projectRuntime{}, err
	}
	return projectRuntime{record: record, layout: layout, files: book.NewService(layout.ContentRoot), fs: fsSvc}, nil
}

func (s *Service) resolveFile(projectID, path string) (projectRuntime, string, error) {
	rt, err := s.resolve(projectID)
	if err != nil {
		return projectRuntime{}, "", err
	}
	rel, err := normalizeRelativePath(path, false)
	if err != nil {
		return projectRuntime{}, "", err
	}
	return rt, rel, nil
}

func normalizeRelativePath(path string, allowRoot bool) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		if allowRoot {
			return "", nil
		}
		return "", fmt.Errorf("project file path is required")
	}
	if filepath.IsAbs(path) {
		return "", fmt.Errorf("absolute project file paths are not allowed")
	}
	if strings.Contains(path, `\`) {
		return "", fmt.Errorf("project file paths must use forward slashes")
	}
	raw := filepath.FromSlash(path)
	sep := string(filepath.Separator)
	for _, component := range strings.Split(raw, sep) {
		if component == ".." {
			return "", fmt.Errorf("project file path cannot contain parent directory segments")
		}
	}
	rel := filepath.Clean(raw)
	if rel == "." && allowRoot {
		return "", nil
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+sep) {
		return "", fmt.Errorf("project file path is outside the project")
	}
	for _, component := range strings.Split(rel, sep) {
		if component == "" || strings.HasPrefix(component, ".") {
			return "", fmt.Errorf("hidden project paths are not available")
		}
	}
	portable := filepath.ToSlash(rel)
	if err := portablepath.Validate(portable); err != nil {
		return "", fmt.Errorf("project file path is not portable: %w", err)
	}
	return portable, nil
}

func detectMIMEType(path string, content []byte) string {
	if fromExt := mime.TypeByExtension(strings.ToLower(filepath.Ext(path))); fromExt != "" {
		return fromExt
	}
	return http.DetectContentType(content)
}

func isPreviewableImageMIME(mimeType string) bool {
	base, _, _ := strings.Cut(mimeType, ";")
	switch strings.ToLower(strings.TrimSpace(base)) {
	case "image/avif", "image/gif", "image/jpeg", "image/png", "image/webp":
		return true
	default:
		return false
	}
}

func rejectSymlinkPath(contentRoot, rel string, boundary symlinkPathBoundary) error {
	root, err := os.OpenRoot(contentRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	components := strings.Split(filepath.FromSlash(rel), string(filepath.Separator))
	switch boundary {
	case symlinkPathIncludesLeaf:
	case symlinkPathParentsOnly:
		components = components[:len(components)-1]
	default:
		return fmt.Errorf("invalid symbolic-link path boundary %d", boundary)
	}
	for i := range components {
		candidate := filepath.Join(components[:i+1]...)
		info, err := root.Lstat(candidate)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", errSymlinkMutation, filepath.ToSlash(candidate))
		}
	}
	return nil
}

func rejectSymlinksBelow(contentRoot, rel string) error {
	root, err := os.OpenRoot(contentRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), rel, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", errSymlinkMutation, path)
		}
		return nil
	})
}

func operationErrorCode(err error) string {
	switch {
	case errors.Is(err, errSymlinkMutation):
		return "symlink_path"
	case errors.Is(err, os.ErrExist):
		return "target_exists"
	case errors.Is(err, os.ErrNotExist):
		return "not_found"
	}
	var changeErr *workspacefs.Error
	if errors.As(err, &changeErr) {
		return changeErr.Code
	}
	return "operation_failed"
}
