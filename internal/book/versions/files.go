package versions

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	workspacelayout "denova/internal/workspace"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
	gitstorer "github.com/go-git/go-git/v5/plumbing/storer"
)

// defaultIgnoredDirs prevents general/code workspaces from loading dependency
// trees or build output into the detached snapshot repository.
var defaultIgnoredDirs = map[string]bool{
	"node_modules": true,
	"dist":         true,
	"build":        true,
	"target":       true,
	".venv":        true,
	"__pycache__":  true,
	".next":        true,
	".nuxt":        true,
	".svelte-kit":  true,
}

// WorkspaceFileSet defines which workspace files are visible to versioning.
type WorkspaceFileSet struct {
	root string
}

func (s *Service) collectVisibleFiles() ([]versionFileData, error) {
	snapshot, err := s.collectWorkspaceSnapshot(nil)
	return snapshot.files, err
}

func (w WorkspaceFileSet) Collect() ([]versionFileData, error) {
	snapshot, err := collectVersionFilesWithCache(context.Background(), w.root, w.root, nil, nil, "")
	return snapshot.files, err
}

// collectWorkspaceSnapshot collects visible files using the rebuildable mtime
// stat cache and stores new/changed blobs into store when store is non-nil.
func (s *Service) collectWorkspaceSnapshot(store gitstorer.EncodedObjectStorer) (workspaceSnapshot, error) {
	return s.collectWorkspaceSnapshotCtx(context.Background(), store)
}

func (s *Service) collectWorkspaceSnapshotCtx(ctx context.Context, store gitstorer.EncodedObjectStorer) (workspaceSnapshot, error) {
	cache := loadStatCache(s.repository)
	snapshot, err := collectVersionFilesWithCache(ctx, s.workspace, s.workspace, store, cache, s.nestedExcludedRel())
	if err != nil {
		return workspaceSnapshot{}, err
	}
	cache.save()
	return snapshot, nil
}

func (s *Service) nestedExcludedRel() string {
	if s == nil || strings.TrimSpace(s.workspace) == "" || strings.TrimSpace(s.repository) == "" {
		return ""
	}
	ws := resolveExistingPath(s.workspace)
	target := resolveExistingPath(s.repository)
	if filepath.Base(filepath.Dir(target)) == "versions" {
		target = filepath.Dir(target)
	}
	rel, err := filepath.Rel(ws, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(rel)
}

func resolveExistingPath(input string) string {
	abs, err := filepath.Abs(input)
	if err != nil {
		return filepath.Clean(input)
	}
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	var suffix []string
	curr := abs
	for {
		parent := filepath.Dir(curr)
		if parent == curr {
			return abs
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

func collectVersionFiles(root, base string, store gitstorer.EncodedObjectStorer) (workspaceSnapshot, error) {
	return collectVersionFilesWithCache(context.Background(), root, base, store, nil, "")
}

func collectVersionFilesWithCache(ctx context.Context, root, base string, store gitstorer.EncodedObjectStorer, cache *statCache, extraExcludedRel string) (workspaceSnapshot, error) {
	files := []versionFileData{}
	byPath := map[string]versionFileData{}
	seen := map[string]bool{}
	var totalBytes int64
	err := walkVersionFiles(ctx, root, base, extraExcludedRel, func(path, rel string, info os.FileInfo) error {
		if info.Size() > MaxVersionFileBytes {
			slog.DebugContext(ctx, "[versions] skipping oversized file during snapshot", "path", rel, "size", info.Size(), "limit", MaxVersionFileBytes)
			return nil
		}
		mode, err := filemode.NewFromOSFileMode(info.Mode())
		if err != nil {
			return fmt.Errorf("map version file mode %q: %w", path, err)
		}
		slashRel := filepath.ToSlash(rel)
		seen[slashRel] = true

		if cachedHash, ok := cache.lookup(slashRel, info, mode); ok {
			blobReady := store == nil || store.HasEncodedObject(plumbing.NewHash(cachedHash)) == nil
			if blobReady {
				file := versionFileData{
					Path:       slashRel,
					Abs:        path,
					Hash:       cachedHash,
					Size:       info.Size(),
					Mode:       mode,
					ModifiedAt: info.ModTime(),
				}
				files = append(files, file)
				byPath[file.Path] = file
				totalBytes += file.Size
				return nil
			}
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read version file %q: %w", path, err)
		}
		var hash plumbing.Hash
		if store != nil {
			hash, err = storeGitBlob(store, data)
			if err != nil {
				return err
			}
		} else {
			hash = plumbing.ComputeHash(plumbing.BlobObject, data)
		}
		state := versionFileStateFromBytes(data, hash)
		cache.put(slashRel, info, mode, state.Hash)
		file := versionFileData{
			Path:       slashRel,
			Abs:        path,
			Hash:       state.Hash,
			Size:       info.Size(),
			Chars:      state.Chars,
			Text:       state.Text,
			Mode:       mode,
			ModifiedAt: info.ModTime(),
		}
		files = append(files, file)
		byPath[file.Path] = file
		totalBytes += file.Size
		return nil
	})
	if err != nil {
		return workspaceSnapshot{}, err
	}
	cache.pruneMissing(seen)
	sort.SliceStable(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return workspaceSnapshot{files: files, byPath: byPath, totalBytes: totalBytes}, nil
}

// walkVersionFiles keeps status, snapshots, and restoration on one visibility
// rule. It honors .gitignore patterns, skips common build/dependency dirs and
// Denova internals, and never follows symbolic links.
func walkVersionFiles(ctx context.Context, root, base, extraExcludedRel string, visit func(path, rel string, info os.FileInfo) error) error {
	var patterns []gitignore.Pattern
	readGitignoreInto(filepath.Join(root, ".gitignore"), nil, &patterns)
	matcher := gitignore.NewMatcher(patterns)

	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return fmt.Errorf("walk version path %q: %w", path, walkErr)
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(base, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		isDir := entry.IsDir()
		excluded := isVersionExcludedRelPath(rel) ||
			(extraExcludedRel != "" && (rel == extraExcludedRel || strings.HasPrefix(rel, extraExcludedRel+"/"))) ||
			(isDir && defaultIgnoredDirs[entry.Name()])
		if excluded {
			if isDir {
				return filepath.SkipDir
			}
			return nil
		}
		segments := strings.Split(rel, "/")
		if len(patterns) > 0 && !isManagedMetadataPath(rel) && matcher.Match(segments, isDir) {
			if isDir {
				return filepath.SkipDir
			}
			return nil
		}
		if isDir {
			if readGitignoreInto(filepath.Join(path, ".gitignore"), segments, &patterns) {
				matcher = gitignore.NewMatcher(patterns)
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("inspect version file %q: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		return visit(path, rel, info)
	})
}

func readGitignoreInto(filePath string, domain []string, patterns *[]gitignore.Pattern) bool {
	f, err := os.Open(filePath)
	if err != nil {
		return false
	}
	defer f.Close()
	added := false
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		*patterns = append(*patterns, gitignore.ParsePattern(line, domain))
		added = true
	}
	return added
}

func storeGitBlob(store gitstorer.EncodedObjectStorer, data []byte) (plumbing.Hash, error) {
	obj := store.NewEncodedObject()
	obj.SetType(plumbing.BlobObject)
	obj.SetSize(int64(len(data)))
	writer, err := obj.Writer()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	if _, err := writer.Write(data); err != nil {
		_ = writer.Close()
		return plumbing.ZeroHash, err
	}
	if err := writer.Close(); err != nil {
		return plumbing.ZeroHash, err
	}
	return store.SetEncodedObject(obj)
}

type versionFileState struct {
	Hash  string
	Size  int64
	Chars int
	Text  bool
}

func versionFileStateFromBytes(data []byte, hash plumbing.Hash) versionFileState {
	text := isTextBytes(data)
	chars := 0
	if text {
		chars = utf8.RuneCount(data)
	}
	return versionFileState{
		Hash:  hash.String(),
		Size:  int64(len(data)),
		Chars: chars,
		Text:  text,
	}
}

func isTextBytes(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	if !utf8.Valid(data) {
		return false
	}
	for _, b := range data {
		if b == 0 {
			return false
		}
	}
	return true
}

// Journal leases coordinate live processes and cannot be read while held on
// Windows. Exclude only Denova's lease names, preserving user files such as Cargo.lock.
var journalLeaseName = regexp.MustCompile(`\.jsonl\.(?:domain|mutation|agent-[0-9a-f]{32})\.lock$`)

func isManagedMetadataPath(rel string) bool {
	return rel == workspacelayout.DataDirName || strings.HasPrefix(rel, workspacelayout.DataDirName+"/") ||
		rel == workspacelayout.LegacyDataDirName || strings.HasPrefix(rel, workspacelayout.LegacyDataDirName+"/")
}

func isVersionExcludedRelPath(relPath string) bool {
	cleanRel := filepath.ToSlash(filepath.Clean(filepath.FromSlash(relPath)))
	return journalLeaseName.MatchString(filepath.Base(cleanRel)) ||
		cleanRel == ".git" || strings.HasPrefix(cleanRel, ".git/") ||
		cleanRel == workspacelayout.CurrentRel("runs") || strings.HasPrefix(cleanRel, workspacelayout.CurrentRel("runs")+"/") ||
		cleanRel == workspacelayout.LegacyRel("runs") || strings.HasPrefix(cleanRel, workspacelayout.LegacyRel("runs")+"/") ||
		cleanRel == workspacelayout.CurrentRel("changes") || strings.HasPrefix(cleanRel, workspacelayout.CurrentRel("changes")+"/") ||
		cleanRel == workspacelayout.LegacyRel("changes") || strings.HasPrefix(cleanRel, workspacelayout.LegacyRel("changes")+"/") ||
		cleanRel == workspacelayout.CurrentRel("reviews") || strings.HasPrefix(cleanRel, workspacelayout.CurrentRel("reviews")+"/") ||
		cleanRel == workspacelayout.LegacyRel("reviews") || strings.HasPrefix(cleanRel, workspacelayout.LegacyRel("reviews")+"/") ||
		cleanRel == workspacelayout.CurrentRel("interactive") || strings.HasPrefix(cleanRel, workspacelayout.CurrentRel("interactive")+"/") ||
		cleanRel == workspacelayout.LegacyRel("interactive") || strings.HasPrefix(cleanRel, workspacelayout.LegacyRel("interactive")+"/")
}

func versionProtectedExcludedDirs() []string {
	return []string{
		workspacelayout.CurrentRel("runs"),
		workspacelayout.LegacyRel("runs"),
		workspacelayout.CurrentRel("changes"),
		workspacelayout.LegacyRel("changes"),
		workspacelayout.CurrentRel("reviews"),
		workspacelayout.LegacyRel("reviews"),
		workspacelayout.CurrentRel("interactive"),
		workspacelayout.LegacyRel("interactive"),
	}
}

func safeVisiblePath(workspace, relPath string) (string, error) {
	if strings.TrimSpace(relPath) == "" {
		return "", errors.New("path cannot be empty")
	}
	if filepath.IsAbs(relPath) {
		return "", errors.New("absolute paths are not allowed")
	}
	cleanRel := filepath.Clean(filepath.FromSlash(relPath))
	if cleanRel == "." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) || cleanRel == ".." {
		return "", errors.New("path is outside the workspace")
	}
	if isVersionExcludedRelPath(filepath.ToSlash(cleanRel)) {
		return "", errors.New("path is excluded from version snapshots")
	}
	for _, part := range strings.Split(cleanRel, string(filepath.Separator)) {
		if part == "" {
			return "", errors.New("path cannot be empty")
		}
	}
	cleanWorkspace := filepath.Clean(workspace)
	absPath := filepath.Clean(filepath.Join(cleanWorkspace, cleanRel))
	if absPath != cleanWorkspace && !strings.HasPrefix(absPath, cleanWorkspace+string(filepath.Separator)) {
		return "", errors.New("path is outside the workspace")
	}
	return absPath, nil
}
