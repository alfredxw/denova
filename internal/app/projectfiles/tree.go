package projectfiles

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"denova/internal/book"
	"denova/internal/portablepath"
)

var defaultIgnoredDirectories = map[string]bool{
	"build": true, "coverage": true, "dist": true, "node_modules": true, "target": true, "vendor": true,
}

type treeCursor struct {
	Path     string `json:"path"`
	Revision string `json:"revision"`
	Offset   int    `json:"offset"`
}

type treeResolveFailure struct {
	code string
	err  error
}

func (f *treeResolveFailure) Error() string { return f.err.Error() }
func (f *treeResolveFailure) Unwrap() error { return f.err }

// ResolveTree resolves several explorer branches in one bounded request.
func (s *Service) ResolveTree(ctx context.Context, projectID string, request TreeResolveRequest) (TreeResolveResponse, error) {
	rt, err := s.resolve(projectID)
	if err != nil {
		return TreeResolveResponse{}, err
	}
	if len(request.Targets) == 0 {
		return TreeResolveResponse{}, fmt.Errorf("at least one project tree target is required")
	}
	if len(request.Targets) > maximumTreeResolveTarget {
		return TreeResolveResponse{}, fmt.Errorf("project tree request exceeds %d targets", maximumTreeResolveTarget)
	}
	root, err := os.OpenRoot(rt.layout.ContentRoot)
	if err != nil {
		return TreeResolveResponse{}, fmt.Errorf("open project directory: %w", err)
	}
	defer root.Close()

	response := TreeResolveResponse{ProjectID: rt.record.ID, Results: make([]TreeResolveResult, 0, len(request.Targets))}
	remaining := resolveTreeEntryBudget(request.EntryBudget, s.treeEntryLimit)
	for i, target := range request.Targets {
		if err := ctx.Err(); err != nil {
			return TreeResolveResponse{}, err
		}
		if remaining == 0 {
			response.Results = append(response.Results, TreeResolveResult{ID: target.ID, Path: strings.TrimSpace(target.Path), Code: "budget_exhausted", Error: "project tree entry budget was exhausted"})
			continue
		}
		budget := max(remaining/(len(request.Targets)-i), 1)
		result, used := resolveTreeTarget(ctx, root, target, request.IncludeIgnored, request.FollowSingleChildDirectories, request.Recursive, budget)
		if err := ctx.Err(); err != nil {
			return TreeResolveResponse{}, err
		}
		remaining = max(remaining-used, 0)
		response.Results = append(response.Results, result)
		if request.Recursive {
			attrs := []any{"project_id", rt.record.ID, "target_path", result.Path, "resolved_entries", used, "resolved_directories", len(result.Directories), "entry_limit", budget}
			if recursiveTreeResultComplete(result) {
				slog.DebugContext(ctx, "recursively resolved project file tree", attrs...)
			} else if result.OK {
				slog.InfoContext(ctx, "recursive project file tree reached its boundary; leaving branches for on-demand loading", attrs...)
			}
		}
	}
	return response, nil
}

func resolveTreeTarget(ctx context.Context, root *os.Root, target TreeResolveTarget, includeIgnored, followSingle, recursive bool, budget int) (TreeResolveResult, int) {
	result := TreeResolveResult{ID: target.ID, Path: strings.TrimSpace(target.Path)}
	path, err := normalizeRelativePath(target.Path, true)
	if err != nil {
		result.Code, result.Error = "invalid_path", err.Error()
		return result, 0
	}
	result.Path = path
	cursor := strings.TrimSpace(target.Cursor)
	checker := portablepath.NewPathChecker(root.Name())
	if recursive {
		return resolveTreeTargetRecursive(ctx, root, checker, result, path, cursor, includeIgnored, budget)
	}
	currentPath, used := path, 0
	for resolved := 0; budget > 0 && resolved < maximumResolvedDirChain; resolved++ {
		page, err := readDirectoryPage(ctx, root, checker, currentPath, includeIgnored, cursor, budget)
		if err != nil {
			result.Code, result.Error = treeResolveErrorCode(err), err.Error()
			return result, used
		}
		result.Directories = append(result.Directories, page)
		used += len(page.Entries)
		budget -= len(page.Entries)
		if cursor != "" || !followSingle || page.ChildrenState == DirectoryChildrenPartial || len(page.Entries) != 1 ||
			page.Entries[0].Type != EntryDirectory || page.Entries[0].Symlink {
			break
		}
		currentPath = page.Entries[0].Path
	}
	result.OK = true
	return result, used
}

func resolveTreeTargetRecursive(ctx context.Context, root *os.Root, checker *portablepath.PathChecker, result TreeResolveResult, path, cursor string, includeIgnored bool, budget int) (TreeResolveResult, int) {
	type pending struct {
		path, cursor string
		root         bool
	}
	queue, queued, used := []pending{{path, cursor, true}}, map[string]bool{path: true}, 0
	for len(queue) > 0 && budget > 0 {
		cur := queue[0]
		queue = queue[1:]
		page, err := readDirectoryPage(ctx, root, checker, cur.path, includeIgnored, cur.cursor, budget)
		if err != nil {
			if cur.root {
				result.Code, result.Error = treeResolveErrorCode(err), err.Error()
				return result, used
			}
			slog.WarnContext(ctx, "recursive project file tree skipped unreadable descendant", "target_path", result.Path, "directory_path", cur.path, "error", err)
			continue
		}
		result.Directories = append(result.Directories, page)
		used += len(page.Entries)
		budget -= len(page.Entries)
		for _, e := range page.Entries {
			if e.Type == EntryDirectory && !e.Symlink && !queued[e.Path] {
				queued[e.Path] = true
				queue = append(queue, pending{path: e.Path})
			}
		}
	}
	result.OK = true
	return result, used
}

func readDirectoryPage(ctx context.Context, root *os.Root, checker *portablepath.PathChecker, path string, includeIgnored bool, encodedCursor string, budget int) (DirectoryPage, error) {
	dirName := "."
	if path != "" {
		if err := checker.CheckPath(path); err != nil {
			return DirectoryPage{}, classifyTreeReadError(path, err)
		}
		dirName = filepath.FromSlash(path)
	}
	dir, err := root.Open(dirName)
	if err != nil {
		return DirectoryPage{}, classifyTreeReadError(path, err)
	}
	defer dir.Close()
	if info, err := dir.Stat(); err != nil {
		return DirectoryPage{}, classifyTreeReadError(path, err)
	} else if !info.IsDir() {
		return DirectoryPage{}, &treeResolveFailure{"not_directory", fmt.Errorf("project path %q is not a directory", path)}
	}
	dirEntries, err := dir.ReadDir(-1)
	if err != nil {
		return DirectoryPage{}, classifyTreeReadError(path, err)
	}
	checker.SeedDir(path, dirEntries)
	entries := make([]Entry, 0, len(dirEntries))
	for i, de := range dirEntries {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return DirectoryPage{}, err
			}
		}
		name := de.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		ignored := de.IsDir() && defaultIgnoredDirectories[strings.ToLower(strings.TrimSpace(name))]
		if ignored && !includeIgnored {
			continue
		}
		entryType, entryPath := EntryFile, name
		if de.IsDir() {
			entryType = EntryDirectory
		}
		if path != "" {
			entryPath = path + "/" + name
		}
		entries = append(entries, Entry{Name: name, Path: entryPath, Type: entryType, Ignored: ignored, Symlink: de.Type()&os.ModeSymlink != 0})
	}
	slices.SortFunc(entries, func(a, b Entry) int {
		if a.Type != b.Type {
			if a.Type == EntryDirectory {
				return -1
			}
			return 1
		}
		return book.CompareFileNodeNames(a.Name, b.Name)
	})
	if err := ctx.Err(); err != nil {
		return DirectoryPage{}, err
	}
	revision, offset := directoryRevision(entries), 0
	if encodedCursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(encodedCursor)
		var cursor treeCursor
		if err != nil || json.Unmarshal(raw, &cursor) != nil || cursor.Path != path || cursor.Offset < 0 || cursor.Offset > len(entries) {
			return DirectoryPage{}, &treeResolveFailure{"invalid_cursor", fmt.Errorf("invalid project tree continuation for %q", path)}
		}
		if cursor.Revision != revision {
			return DirectoryPage{}, &treeResolveFailure{"cursor_stale", fmt.Errorf("project directory %q changed while loading", path)}
		}
		offset = cursor.Offset
	}
	end := min(offset+budget, len(entries))
	page := DirectoryPage{Path: path, Revision: revision, Entries: slices.Clone(entries[offset:end]), ChildrenState: DirectoryChildrenComplete}
	if end < len(entries) {
		page.ChildrenState = DirectoryChildrenPartial
		data, _ := json.Marshal(treeCursor{path, revision, end})
		page.Continuation = base64.RawURLEncoding.EncodeToString(data)
	}
	return page, nil
}

func directoryRevision(entries []Entry) string {
	hash := sha256.New()
	for _, e := range entries {
		fmt.Fprintf(hash, "%s\x00%s\x00%t\x00%t\n", e.Name, e.Type, e.Ignored, e.Symlink)
	}
	return fmt.Sprintf("sha256:%x", hash.Sum(nil))
}

func classifyTreeReadError(path string, err error) error {
	code := "read_failed"
	if errors.Is(err, os.ErrNotExist) {
		code = "not_found"
	}
	return &treeResolveFailure{code, fmt.Errorf("read project directory %q: %w", path, err)}
}

func treeResolveErrorCode(err error) string {
	var f *treeResolveFailure
	if errors.As(err, &f) {
		return f.code
	}
	return "read_failed"
}

func normalizeTreeEntryLimit(limit int) int {
	if limit <= 0 {
		return DefaultTreeEntryLimit
	}
	return min(limit, MaximumTreeEntryLimit)
}

func resolveTreeEntryBudget(requested, configuredLimit int) int {
	limit := normalizeTreeEntryLimit(configuredLimit)
	if requested <= 0 || requested > limit {
		return limit
	}
	return requested
}

func recursiveTreeResultComplete(result TreeResolveResult) bool {
	if !result.OK {
		return false
	}
	loaded := make(map[string]bool, len(result.Directories))
	for _, dir := range result.Directories {
		loaded[dir.Path] = true
		if dir.ChildrenState != DirectoryChildrenComplete {
			return false
		}
	}
	for _, dir := range result.Directories {
		for _, e := range dir.Entries {
			if e.Type == EntryDirectory && !e.Symlink && !loaded[e.Path] {
				return false
			}
		}
	}
	return true
}
