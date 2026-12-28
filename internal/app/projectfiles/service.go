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
	"sync"
	"unicode/utf8"

	"denova/internal/assetstore"
	"denova/internal/book"
	"denova/internal/book/lore"
	"denova/internal/portablepath"
	projectdomain "denova/internal/project"
	"denova/internal/revisionfile"
	workspacefs "denova/internal/workspace/fs"
)

type (
	EntryType              string
	DirectoryChildrenState string
	DocumentKind           string
	OperationKind          string
)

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

	maxAssetBytes            = lore.MaxMaterialUploadBytes
	DefaultTreeEntryLimit    = 100_000
	MaximumTreeEntryLimit    = 1_000_000
	maximumTreeResolveTarget = 256
	maximumResolvedDirChain  = 64
)

var (
	ErrVersionsUnsupported = errors.New("project does not support versions")
	errSymlinkMutation     = errors.New("project file operations do not follow symbolic links")
)

type (
	Entry struct {
		Name    string    `json:"name"`
		Path    string    `json:"path"`
		Type    EntryType `json:"type"`
		Ignored bool      `json:"ignored,omitempty"`
		Symlink bool      `json:"symlink,omitempty"`
	}
	DirectoryPage struct {
		Path          string                 `json:"path"`
		Revision      string                 `json:"revision"`
		Entries       []Entry                `json:"entries"`
		ChildrenState DirectoryChildrenState `json:"children_state"`
		Continuation  string                 `json:"continuation,omitempty"`
	}
	TreeResolveTarget struct {
		ID     string `json:"id,omitempty"`
		Path   string `json:"path"`
		Cursor string `json:"cursor,omitempty"`
	}
	TreeResolveRequest struct {
		Targets                      []TreeResolveTarget `json:"targets"`
		IncludeIgnored               bool                `json:"include_ignored,omitempty"`
		FollowSingleChildDirectories bool                `json:"follow_single_child_directories,omitempty"`
		Recursive                    bool                `json:"recursive,omitempty"`
		EntryBudget                  int                 `json:"entry_budget,omitempty"`
	}
	TreeResolveResult struct {
		ID          string          `json:"id,omitempty"`
		Path        string          `json:"path"`
		OK          bool            `json:"ok"`
		Directories []DirectoryPage `json:"directories,omitempty"`
		Code        string          `json:"code,omitempty"`
		Error       string          `json:"error,omitempty"`
	}
	TreeResolveResponse struct {
		ProjectID string              `json:"project_id"`
		Results   []TreeResolveResult `json:"results"`
	}
	Document struct {
		ProjectID string       `json:"project_id"`
		Path      string       `json:"path"`
		Content   string       `json:"content,omitempty"`
		Revision  string       `json:"revision"`
		Kind      DocumentKind `json:"kind"`
		MIMEType  string       `json:"mime_type"`
		Size      int          `json:"size"`
		Editable  bool         `json:"editable"`
	}
	SaveRequest struct {
		Path         string `json:"path"`
		Content      string `json:"content"`
		BaseRevision string `json:"base_revision"`
	}
	SaveResult struct {
		ProjectID string `json:"project_id"`
		Path      string `json:"path"`
		Revision  string `json:"revision"`
		Changed   bool   `json:"changed"`
	}
	Operation struct {
		ID      string        `json:"id,omitempty"`
		Kind    OperationKind `json:"kind"`
		Path    string        `json:"path"`
		Type    string        `json:"type,omitempty"`
		Content string        `json:"content,omitempty"`
		NewName string        `json:"new_name,omitempty"`
		To      string        `json:"to,omitempty"`
	}
	OperationResult struct {
		ID    string        `json:"id,omitempty"`
		Kind  OperationKind `json:"kind"`
		OK    bool          `json:"ok"`
		Path  string        `json:"path,omitempty"`
		Code  string        `json:"code,omitempty"`
		Error string        `json:"error,omitempty"`
	}
	ReplaceRequest struct {
		Query       string
		Replacement string
		Regex       bool
	}
	ReplaceResult struct {
		ProjectID         string                   `json:"project_id"`
		Workspace         string                   `json:"workspace"`
		Files             []book.ReplaceFileResult `json:"files"`
		TotalReplacements int                      `json:"total_replacements"`
		Skipped           []string                 `json:"skipped"`
	}
	MutationVersioning struct {
		Service  *book.VersionService
		Settings book.VersionAutoSettings
	}
	VersionSettingsProvider interface {
		ProjectVersionAutoSettings(projectID, workspace, stateRoot string) book.VersionAutoSettings
	}
	VersionResources struct {
		ProjectID, Workspace, StateRoot string
		Files                           *book.Service
		VersionService                  *book.VersionService
		Settings                        book.VersionAutoSettings
	}
	cachedAssetMeta struct {
		size        int64
		modTimeNano int64
		contentType string
	}
	AssetResponse struct {
		Data        []byte
		ContentType string
		ETag        string
		TotalSize   int
		RangeStart  int
		RangeEnd    int
		Partial     bool
		NotModified bool
		InvalidRange bool
		Immutable   bool
	}
	ServiceOption func(*Service)
	Service       struct {
		registry         *projectdomain.Registry
		settingsProvider VersionSettingsProvider
		treeEntryLimit   int
		versions         bookVersioningCache
		assetMetaMu      sync.Mutex
		assetMeta        map[string]cachedAssetMeta
	}
	projectRuntime struct {
		record projectdomain.Record
		layout projectdomain.Layout
		files  *book.Service
		fs     *workspacefs.Service
	}
)

func WithTreeEntryLimit(limit int) ServiceOption {
	return func(s *Service) { s.treeEntryLimit = normalizeTreeEntryLimit(limit) }
}

func NewService(registry *projectdomain.Registry, options ...ServiceOption) *Service {
	return NewServiceWithVersioning(registry, nil, options...)
}

// NewServiceWithVersioning owns the canonical per-Project VersionService
// registry while resolving layered auto-version settings from the host.
func NewServiceWithVersioning(registry *projectdomain.Registry, provider VersionSettingsProvider, options ...ServiceOption) *Service {
	s := &Service{registry: registry, settingsProvider: provider, treeEntryLimit: DefaultTreeEntryLimit}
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
	mimeType, kind, editable := detectMIMEType(rel, data), DocumentText, true
	if isPreviewableImageMIME(mimeType) {
		kind, editable, content = DocumentImage, false, ""
	} else if !utf8.Valid(data) || strings.IndexByte(content, 0) >= 0 {
		kind, editable, content = DocumentBinary, false, ""
	}
	return Document{ProjectID: rt.record.ID, Path: rel, Content: content, Revision: revision, Kind: kind, MIMEType: mimeType, Size: len(data), Editable: editable}, nil
}

func (s *Service) ReadAsset(ctx context.Context, projectID, path string) ([]byte, string, error) {
	res, err := s.ReadAssetConditional(ctx, projectID, path, "", nil, nil)
	if err != nil {
		return nil, "", err
	}
	return res.Data, res.ContentType, nil
}

// ReadAssetConditional validates previewable media assets, supports ETag
// revalidation without reading the payload, and reads only requested byte
// ranges once an asset's media type has been verified for its current stamp.
func (s *Service) ReadAssetConditional(_ context.Context, projectID, path, ifNoneMatch string, rangeHeader []byte, parseRange func([]byte, int) (int, int, error)) (AssetResponse, error) {
	rt, rel, err := s.resolveFile(projectID, path)
	if err != nil {
		return AssetResponse{}, err
	}
	root, err := os.OpenRoot(rt.layout.ContentRoot)
	if err != nil {
		return AssetResponse{}, err
	}
	defer root.Close()
	file, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		return AssetResponse{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return AssetResponse{}, err
	}
	if !info.Mode().IsRegular() {
		return AssetResponse{}, fmt.Errorf("project path %q is not a regular file", rel)
	}
	if info.Size() > maxAssetBytes {
		return AssetResponse{}, fmt.Errorf("project asset %q exceeds %d bytes", rel, maxAssetBytes)
	}
	totalSize := int(info.Size())
	etag := fmt.Sprintf(`W/"%d-%d"`, info.Size(), info.ModTime().UnixNano())
	immutable := assetstore.IsManaged(rel)
	cacheKey := rt.layout.ContentRoot + "\x00" + rel

	s.assetMetaMu.Lock()
	cached, hit := s.assetMeta[cacheKey]
	s.assetMetaMu.Unlock()
	if !hit || cached.size != info.Size() || cached.modTimeNano != info.ModTime().UnixNano() {
		hit = false
	}

	serveFromFile := func(contentType string, head []byte) (AssetResponse, error) {
		if len(rangeHeader) == 0 && strings.TrimSpace(ifNoneMatch) != "" && strings.TrimSpace(ifNoneMatch) == etag {
			return AssetResponse{ContentType: contentType, ETag: etag, TotalSize: totalSize, NotModified: true, Immutable: immutable}, nil
		}
		if len(rangeHeader) > 0 && parseRange != nil {
			start, end, rangeErr := parseRange(rangeHeader, totalSize)
			if rangeErr != nil {
				return AssetResponse{ContentType: contentType, ETag: etag, TotalSize: totalSize, InvalidRange: true, Immutable: immutable}, nil
			}
			length := end - start + 1
			buf := make([]byte, length)
			if _, err := file.Seek(int64(start), io.SeekStart); err != nil {
				return AssetResponse{}, err
			}
			if _, err := io.ReadFull(file, buf); err != nil {
				return AssetResponse{}, err
			}
			return AssetResponse{
				Data: buf, ContentType: contentType, ETag: etag,
				TotalSize: totalSize, RangeStart: start, RangeEnd: end, Partial: true, Immutable: immutable,
			}, nil
		}
		buf := make([]byte, totalSize)
		offset := copy(buf, head)
		if offset < totalSize {
			if _, err := io.ReadFull(file, buf[offset:]); err != nil {
				return AssetResponse{}, err
			}
		}
		return AssetResponse{Data: buf, ContentType: contentType, ETag: etag, TotalSize: totalSize, Immutable: immutable}, nil
	}

	if hit {
		return serveFromFile(cached.contentType, nil)
	}

	// First access for this file stamp: validate portable path & media format.
	if err := portablepath.CheckPath(rt.layout.ContentRoot, rel); err != nil {
		return AssetResponse{}, err
	}
	// Sniff the header first so previewable images never read up to 64 MiB just
	// to answer a 304 Not Modified or small byte-range request.
	headLen := min(totalSize, 4096)
	head := make([]byte, headLen)
	if headLen > 0 {
		if _, err := io.ReadFull(file, head); err != nil {
			return AssetResponse{}, err
		}
	}
	contentType := detectMIMEType(rel, head)
	var fullData []byte
	if !isPreviewableImageMIME(contentType) {
		rest, err := io.ReadAll(io.LimitReader(file, int64(maxAssetBytes-len(head))+1))
		if err != nil {
			return AssetResponse{}, err
		}
		fullData = make([]byte, len(head)+len(rest))
		copy(fullData, head)
		copy(fullData[len(head):], rest)
		if len(fullData) > maxAssetBytes {
			return AssetResponse{}, fmt.Errorf("project asset %q exceeds %d bytes", rel, maxAssetBytes)
		}
		mimeType, _, err := lore.MaterialFormat(fullData)
		if err != nil || !strings.HasPrefix(mimeType, "audio/") {
			return AssetResponse{}, fmt.Errorf("project asset %q is not a previewable image or supported audio file", rel)
		}
		contentType = mimeType
	}
	s.assetMetaMu.Lock()
	if s.assetMeta == nil {
		s.assetMeta = make(map[string]cachedAssetMeta, 64)
	} else if len(s.assetMeta) >= 512 {
		clear(s.assetMeta)
	}
	s.assetMeta[cacheKey] = cachedAssetMeta{size: info.Size(), modTimeNano: info.ModTime().UnixNano(), contentType: contentType}
	s.assetMetaMu.Unlock()

	if fullData == nil {
		return serveFromFile(contentType, head)
	}
	if len(rangeHeader) == 0 && strings.TrimSpace(ifNoneMatch) != "" && strings.TrimSpace(ifNoneMatch) == etag {
		return AssetResponse{ContentType: contentType, ETag: etag, TotalSize: len(fullData), NotModified: true, Immutable: immutable}, nil
	}
	if len(rangeHeader) > 0 && parseRange != nil {
		start, end, rangeErr := parseRange(rangeHeader, len(fullData))
		if rangeErr != nil {
			return AssetResponse{ContentType: contentType, ETag: etag, TotalSize: len(fullData), InvalidRange: true, Immutable: immutable}, nil
		}
		return AssetResponse{
			Data: fullData[start : end+1], ContentType: contentType, ETag: etag,
			TotalSize: len(fullData), RangeStart: start, RangeEnd: end, Partial: true, Immutable: immutable,
		}, nil
	}
	return AssetResponse{Data: fullData, ContentType: contentType, ETag: etag, TotalSize: len(fullData), Immutable: immutable}, nil
}

// ResolveHostPath converts a project-relative tree item into an existing host path.
func (s *Service) ResolveHostPath(projectID, path string) (string, error) {
	rt, rel, err := s.resolveFile(projectID, path)
	if err != nil {
		return "", err
	}
	if err := rejectSymlinkPath(rt.layout.ContentRoot, rel, false); err != nil {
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

// CreateAsset adopts an immutable media result without replacing user content.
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
		if err := rejectSymlinkPath(rt.layout.ContentRoot, rel, true); err != nil {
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

// ApplyOperations executes each item independently so malformed neighbours do not fail valid work.
func (s *Service) ApplyOperations(ctx context.Context, projectID string, operations []Operation) ([]OperationResult, error) {
	rt, err := s.resolve(projectID)
	if err != nil {
		return nil, err
	}
	versioning, changed := s.mutationVersioning(rt), false
	results := make([]OperationResult, 0, len(operations))
	for _, op := range operations {
		res := OperationResult{ID: op.ID, Kind: op.Kind}
		if res.Path, err = s.applyOperation(ctx, rt, versioning, op); err == nil {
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
			if err := rejectSymlinkPath(root, path, true); err != nil {
				return err
			}
			if op.Type != "file" && op.Type != "dir" {
				return fmt.Errorf("create operation type must be file or dir")
			}
			return rt.files.Create(path, op.Type, op.Content)
		case OperationDelete:
			if err := rejectSymlinkPath(root, path, false); err != nil {
				return err
			}
			if versioning.Service != nil {
				if _, err := versioning.Service.Create("删除前自动备份", book.VersionSourceManual, versioning.Settings); err != nil && !errors.Is(err, book.ErrVersionClean) {
					return err
				}
			}
			return rt.files.Delete(path)
		case OperationRename:
			if err := rejectSymlinkPath(root, path, false); err != nil {
				return err
			}
			if err := book.ValidateNewName(op.NewName); err != nil {
				return err
			}
			target := filepath.ToSlash(filepath.Join(filepath.Dir(filepath.FromSlash(path)), op.NewName))
			if err := rejectSymlinkPath(root, target, true); err != nil {
				return err
			}
			var renameErr error
			resultPath, renameErr = rt.files.Rename(path, op.NewName)
			return renameErr
		case OperationCopy, OperationMove:
			if err := rejectSymlinkPath(root, path, op.Kind == OperationCopy); err != nil {
				return err
			}
			to, err := normalizeRelativePath(op.To, false)
			if err != nil {
				return err
			}
			if err := rejectSymlinkPath(root, to, true); err != nil {
				return err
			}
			resultPath = to
			if op.Kind == OperationCopy {
				if err := rejectSymlinksBelow(root, path); err != nil {
					return err
				}
				return rt.files.Copy(path, to)
			}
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
	if rt.record.Type == projectdomain.TypeBook {
		options.ExcludeManagedStructured = true
	}
	var results []book.SearchResult
	return results, rt.fs.WithReadLock(ctx, func() error {
		var searchErr error
		results, searchErr = book.SearchWorkspace(rt.layout.ContentRoot, query, limit, options)
		return searchErr
	})
}

// Replace performs one Project-wide CAS replacement and creates a recoverable version before the first write.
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
	result := ReplaceResult{ProjectID: rt.record.ID, Workspace: rt.layout.ContentRoot, Files: []book.ReplaceFileResult{}, Skipped: []string{}}
	candidates, err := book.ListReplaceCandidateFiles(rt.layout.ContentRoot, book.ReplaceCandidateOptions{
		ExcludedRoots:            []string{rt.layout.StoreRoot},
		ExcludeManagedStructured: rt.record.Type == projectdomain.TypeBook,
	})
	if err != nil {
		return ReplaceResult{}, err
	}
	backedUp := false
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
		if !backedUp {
			backedUp = true
			if v := s.mutationVersioning(rt); v.Service != nil {
				if err := rt.fs.WithReadLock(ctx, func() error {
					_, createErr := v.Service.Create("Backup before replace all / 全局替换前自动备份", book.VersionSourceManual, v.Settings)
					if errors.Is(createErr, book.ErrVersionClean) {
						return nil
					}
					return createErr
				}); err != nil {
					return ReplaceResult{}, fmt.Errorf("create replacement backup: %w", err)
				}
			}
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

func (s *Service) ProjectVersions(projectID string) (VersionResources, error) {
	if s == nil {
		return VersionResources{}, fmt.Errorf("project-file service is unavailable")
	}
	rt, err := s.resolve(projectID)
	if err != nil {
		return VersionResources{}, err
	}
	if !supportsVersions(rt.record.Type) {
		return VersionResources{}, ErrVersionsUnsupported
	}
	v := s.mutationVersioning(rt)
	if v.Service == nil {
		return VersionResources{}, fmt.Errorf("Project version service is unavailable")
	}
	return VersionResources{rt.record.ID, rt.layout.ContentRoot, rt.layout.StoreRoot, rt.files, v.Service, v.Settings}, nil
}

func withVersionOp[T any](s *Service, ctx context.Context, projectID string, mode int, fn func(VersionResources) (T, error)) (T, error) {
	var zero T
	res, err := s.ProjectVersions(projectID)
	if err != nil {
		return zero, err
	}
	if mode == 0 {
		return fn(res)
	}
	fsSvc, err := workspacefs.ForWorkspaceAt(res.Workspace, res.StateRoot)
	if err != nil {
		return zero, err
	}
	var out T
	lock := fsSvc.WithReadLock
	if mode > 0 {
		lock = fsSvc.WithWriteLock
	}
	err = lock(ctx, func() error { var callErr error; out, callErr = fn(res); return callErr })
	if err == nil && mode > 0 {
		res.VersionService.ScheduleAutoVersion(res.Settings)
	}
	return out, err
}

func (s *Service) VersionStatus(ctx context.Context, projectID string) (book.VersionStatus, error) {
	return withVersionOp(s, ctx, projectID, -1, func(r VersionResources) (book.VersionStatus, error) { return r.VersionService.Status(ctx, r.Settings) })
}
func (s *Service) ListSnapshots(projectID string, filter book.SnapshotFilter) ([]book.VersionEntry, error) {
	return withVersionOp(s, context.Background(), projectID, 0, func(r VersionResources) ([]book.VersionEntry, error) { return r.VersionService.ListSnapshots(filter) })
}
func (s *Service) DismissSnapshot(projectID, id string) (book.VersionEntry, error) {
	return withVersionOp(s, context.Background(), projectID, 0, func(r VersionResources) (book.VersionEntry, error) { return r.VersionService.DismissSnapshot(id) })
}
func (s *Service) VersionHistory(projectID string, limit int) ([]book.VersionEntry, error) {
	return withVersionOp(s, context.Background(), projectID, 0, func(r VersionResources) ([]book.VersionEntry, error) { return r.VersionService.History(limit) })
}
func (s *Service) UndoTurn(ctx context.Context, projectID, id string, paths []string) (book.VersionRestoreResult, error) {
	return withVersionOp(s, ctx, projectID, 1, func(r VersionResources) (book.VersionRestoreResult, error) {
		return r.VersionService.UndoTurn(id, paths, r.Settings)
	})
}
func (s *Service) CreateVersion(ctx context.Context, projectID, message, source string) (book.VersionCommandResult, error) {
	return withVersionOp(s, ctx, projectID, -1, func(r VersionResources) (book.VersionCommandResult, error) {
		return r.VersionService.Create(message, source, r.Settings)
	})
}
func (s *Service) VersionDiff(ctx context.Context, projectID, versionID string, options book.VersionDiffOptions) (book.VersionDiff, error) {
	return withVersionOp(s, ctx, projectID, -1, func(r VersionResources) (book.VersionDiff, error) { return r.VersionService.Diff(versionID, options) })
}
func (s *Service) VersionRestorePlan(ctx context.Context, projectID, versionID string, paths []string) (book.VersionRestorePlan, error) {
	return withVersionOp(s, ctx, projectID, -1, func(r VersionResources) (book.VersionRestorePlan, error) {
		return r.VersionService.RestorePlan(versionID, paths, r.Settings)
	})
}
func (s *Service) RestoreVersion(ctx context.Context, projectID, versionID string, paths []string) (book.VersionRestoreResult, error) {
	return withVersionOp(s, ctx, projectID, 1, func(r VersionResources) (book.VersionRestoreResult, error) {
		return r.VersionService.RestoreWithPaths(versionID, paths, r.Settings)
	})
}

func (s *Service) ScheduleAutoVersion(projectID string) error {
	rt, err := s.resolve(projectID)
	if err != nil {
		return err
	}
	s.scheduleAutoVersion(rt)
	return nil
}

// ConfigureAutoVersion refreshes auto-version settings on an already open
// Project VersionService without lazily opening unvisited Projects.
func (s *Service) ConfigureAutoVersion(projectID string) {
	if s == nil {
		return
	}
	entry, ok := s.versions.lookup(strings.TrimSpace(projectID))
	if !ok || entry.service == nil {
		return
	}
	entry.service.ConfigureAutoVersion(s.versionAutoSettings(entry.projectID, entry.workspace, entry.storeRoot))
}

// ConfigureAllAutoVersions refreshes auto-version settings across every
// currently open Project VersionService.
func (s *Service) ConfigureAllAutoVersions() {
	if s == nil {
		return
	}
	for _, entry := range s.versions.snapshot() {
		if entry.service == nil {
			continue
		}
		entry.service.ConfigureAutoVersion(s.versionAutoSettings(entry.projectID, entry.workspace, entry.storeRoot))
	}
}

func (s *Service) scheduleAutoVersion(rt projectRuntime) {
	if v := s.mutationVersioning(rt); v.Service != nil {
		v.Service.ScheduleAutoVersion(v.Settings)
	}
}

func (s *Service) Close() {
	if s != nil {
		s.versions.close()
	}
}

func (s *Service) CloseProject(projectID string) {
	if s != nil {
		s.versions.closeProject(projectID)
	}
}

func supportsVersions(t projectdomain.Type) bool {
	return t == projectdomain.TypeBook || t == projectdomain.TypeAgents || t == projectdomain.TypeGeneral
}

func (s *Service) versionAutoSettings(projectID, workspace, stateRoot string) book.VersionAutoSettings {
	if s != nil && s.settingsProvider != nil {
		return s.settingsProvider.ProjectVersionAutoSettings(projectID, workspace, stateRoot)
	}
	return book.DefaultVersionAutoSettings()
}

func (s *Service) mutationVersioning(rt projectRuntime) MutationVersioning {
	if !supportsVersions(rt.record.Type) {
		return MutationVersioning{}
	}
	return MutationVersioning{
		Service:  s.versions.resolve(rt.record.ID, rt.layout.ContentRoot, rt.layout.StoreRoot, rt.layout.VersionRepositoryDir()),
		Settings: s.versionAutoSettings(rt.record.ID, rt.layout.ContentRoot, rt.layout.StoreRoot),
	}
}

type bookVersioningCache struct {
	mu      sync.Mutex
	closed  bool
	entries map[string]cachedBookVersioning
}

type cachedBookVersioning struct {
	projectID, workspace, storeRoot, repository string
	service                                     *book.VersionService
}

func (c *bookVersioningCache) resolve(projectID, workspace, storeRoot, repository string) *book.VersionService {
	var replaced *book.VersionService
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	if c.entries == nil {
		c.entries = make(map[string]cachedBookVersioning)
	}
	cached := c.entries[projectID]
	if cached.service == nil ||
		filepath.Clean(cached.workspace) != filepath.Clean(workspace) ||
		filepath.Clean(cached.storeRoot) != filepath.Clean(storeRoot) ||
		filepath.Clean(cached.repository) != filepath.Clean(repository) {
		replaced = cached.service
		vs := book.NewVersionService(workspace, repository)
		if fsSvc, err := workspacefs.ForWorkspaceAt(workspace, storeRoot); err == nil {
			vs.SetSnapshotGuard(fsSvc.WithReadLock)
		}
		cached = cachedBookVersioning{projectID, workspace, storeRoot, repository, vs}
		c.entries[projectID] = cached
	}
	service := cached.service
	c.mu.Unlock()
	if replaced != nil {
		replaced.Close()
	}
	return service
}

func (c *bookVersioningCache) lookup(projectID string) (cachedBookVersioning, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || projectID == "" {
		return cachedBookVersioning{}, false
	}
	entry, ok := c.entries[projectID]
	return entry, ok
}

func (c *bookVersioningCache) snapshot() []cachedBookVersioning {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || len(c.entries) == 0 {
		return nil
	}
	out := make([]cachedBookVersioning, 0, len(c.entries))
	for _, entry := range c.entries {
		out = append(out, entry)
	}
	return out
}

func (c *bookVersioningCache) closeProject(projectID string) {
	c.mu.Lock()
	cached := c.entries[projectID]
	delete(c.entries, projectID)
	c.mu.Unlock()
	if cached.service != nil {
		cached.service.Close()
	}
}

func (c *bookVersioningCache) close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	entries := c.entries
	c.closed, c.entries = true, nil
	c.mu.Unlock()
	for _, cached := range entries {
		if cached.service != nil {
			cached.service.Close()
		}
	}
}

func (s *Service) resolve(projectID string) (projectRuntime, error) {
	if s == nil || s.registry == nil {
		return projectRuntime{}, fmt.Errorf("project registry is unavailable")
	}
	if projectID = strings.TrimSpace(projectID); projectID == "" {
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
	return projectRuntime{record, layout, book.NewService(layout.ContentRoot), fsSvc}, nil
}

func (s *Service) resolveFile(projectID, path string) (projectRuntime, string, error) {
	rt, err := s.resolve(projectID)
	if err != nil {
		return projectRuntime{}, "", err
	}
	rel, err := normalizeRelativePath(path, false)
	return rt, rel, err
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
	raw, sep := filepath.FromSlash(path), string(filepath.Separator)
	for c := range strings.SplitSeq(raw, sep) {
		if c == ".." {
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
	for c := range strings.SplitSeq(rel, sep) {
		if c == "" || strings.HasPrefix(c, ".") {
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
	}
	return false
}

func rejectSymlinkPath(contentRoot, rel string, includeLeaf bool) error {
	root, err := os.OpenRoot(contentRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	components := strings.Split(filepath.FromSlash(rel), string(filepath.Separator))
	if !includeLeaf {
		components = components[:len(components)-1]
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
