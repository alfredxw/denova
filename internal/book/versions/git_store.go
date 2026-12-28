package versions

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	workspacelayout "denova/internal/workspace"

	"github.com/go-git/go-billy/v5/osfs"
	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
	"github.com/go-git/go-git/v5/plumbing/object"
	gitstorer "github.com/go-git/go-git/v5/plumbing/storer"
	gitstorage "github.com/go-git/go-git/v5/storage"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

const (
	statCacheVersion = 1
	racyCleanWindow  = 2 * time.Second
)

var (
	defaultIgnoredDirs = map[string]bool{
		"node_modules": true, "dist": true, "build": true, "target": true,
		".venv": true, "__pycache__": true, ".next": true, ".nuxt": true, ".svelte-kit": true,
	}
	journalLeaseName          = regexp.MustCompile(`\.jsonl\.(?:domain|mutation|agent-[0-9a-f]{32})\.lock$`)
	excludedSubdirs           = []string{"runs", "changes", "reviews", "interactive"}
	protectedExcludedDirsList = func() []string {
		out := make([]string, 0, len(excludedSubdirs)*2)
		for _, sub := range excludedSubdirs {
			out = append(out, workspacelayout.CurrentRel(sub), workspacelayout.LegacyRel(sub))
		}
		return out
	}()
)

type detachedStorage struct{ gitstorage.Storer }

func detachedRepositoryStorage(repository string) gitstorage.Storer {
	return detachedStorage{Storer: filesystem.NewStorage(osfs.New(repository), cache.NewObjectLRUDefault())}
}

func encodeGitObject(repo *git.Repository, obj interface {
	Encode(plumbing.EncodedObject) error
}) (plumbing.Hash, error) {
	enc := repo.Storer.NewEncodedObject()
	if err := obj.Encode(enc); err != nil {
		return plumbing.ZeroHash, err
	}
	return repo.Storer.SetEncodedObject(enc)
}

func readCloser(rc io.ReadCloser, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func cleanSlashPath(p string) string {
	return filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(p))))
}

func (s *Service) openRepo(create bool) (*git.Repository, error) {
	if strings.TrimSpace(s.workspace) == "" || strings.TrimSpace(s.repository) == "" {
		return nil, fmt.Errorf("version workspace and repository are required")
	}
	if _, err := os.Stat(s.repository); err == nil {
		if s.cachedRepo != nil {
			return s.cachedRepo, nil
		}
		repo, err := git.Open(detachedRepositoryStorage(s.repository), osfs.New(s.workspace))
		if err == nil {
			s.cachedRepo = repo
		}
		return repo, err
	} else if !errors.Is(err, os.ErrNotExist) {
		s.cachedRepo = nil
		return nil, err
	} else if !create {
		s.cachedRepo = nil
		return nil, nil
	}
	s.cachedRepo = nil
	if err := os.MkdirAll(filepath.Dir(s.repository), 0o700); err != nil {
		return nil, err
	}
	temp, err := os.MkdirTemp(filepath.Dir(s.repository), ".version-repository-*")
	if err != nil {
		return nil, err
	}
	removeTemp := true
	defer func() {
		if removeTemp {
			_ = os.RemoveAll(temp)
		}
	}()
	if _, err := git.Init(detachedRepositoryStorage(temp), osfs.New(s.workspace)); err != nil {
		return nil, err
	}
	if err := os.Rename(temp, s.repository); err != nil {
		if existing, openErr := git.Open(detachedRepositoryStorage(s.repository), osfs.New(s.workspace)); openErr == nil {
			s.cachedRepo = existing
			return existing, nil
		}
		return nil, err
	}
	removeTemp = false
	repo, err := git.Open(detachedRepositoryStorage(s.repository), osfs.New(s.workspace))
	if err == nil {
		s.cachedRepo = repo
	}
	return repo, err
}

func (s *Service) commitWorkspaceSnapshot(repo *git.Repository, snapshot workspaceSnapshot, message, source string, metadata versionCommitMetadata, now time.Time) (plumbing.Hash, error) {
	if err := s.ensureLegacyHistoryPinnedLocked(repo); err != nil {
		return plumbing.ZeroHash, err
	}
	msg, err := formatCommitMessage(message, source, metadata)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	// History snapshots are parentless immutable commits pinned by independent refs
	// so retention can drop expired auto-saves without rewriting any commit SHA-1.
	hash, err := writeSnapshotCommit(repo, snapshot, nil, msg, now)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	orderKey := s.nextSnapshotOrderKeyLocked(repo, now)
	if err := repo.Storer.SetReference(plumbing.NewHashReference(snapshotRefName(orderKey, hash), hash)); err != nil {
		return plumbing.ZeroHash, err
	}
	for _, ref := range []plumbing.ReferenceName{versionHistoryReference, versionCurrentReference} {
		if err := repo.Storer.SetReference(plumbing.NewHashReference(ref, hash)); err != nil {
			return plumbing.ZeroHash, err
		}
	}
	if headRef, err := repo.Storer.Reference(plumbing.HEAD); err == nil && headRef.Type() == plumbing.SymbolicReference {
		_ = repo.Storer.SetReference(plumbing.NewHashReference(headRef.Target(), hash))
	} else {
		_ = repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, hash))
	}
	return hash, nil
}

func writeSnapshotCommit(repo *git.Repository, snapshot workspaceSnapshot, parents []plumbing.Hash, message string, now time.Time) (plumbing.Hash, error) {
	treeHash, err := writeSnapshotTree(repo, snapshot.files)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	sig := object.Signature{Name: "Denova", Email: "denova@local", When: now}
	return encodeGitObject(repo, &object.Commit{Author: sig, Committer: sig, Message: message, TreeHash: treeHash, ParentHashes: parents})
}

func writeSnapshotTree(repo *git.Repository, files []versionFileData) (plumbing.Hash, error) {
	type node struct {
		files   []object.TreeEntry
		subdirs map[string]*node
	}
	root := &node{subdirs: map[string]*node{}}
	for _, f := range files {
		parts := strings.Split(path.Clean(filepath.ToSlash(f.Path)), "/")
		curr := root
		for _, dir := range parts[:len(parts)-1] {
			if curr.subdirs[dir] == nil {
				curr.subdirs[dir] = &node{subdirs: map[string]*node{}}
			}
			curr = curr.subdirs[dir]
		}
		curr.files = append(curr.files, object.TreeEntry{Name: parts[len(parts)-1], Mode: f.Mode, Hash: plumbing.NewHash(f.Hash)})
	}
	var encode func(*node) (plumbing.Hash, error)
	encode = func(n *node) (plumbing.Hash, error) {
		entries := slices.Clone(n.files)
		for name, child := range n.subdirs {
			h, err := encode(child)
			if err != nil {
				return plumbing.ZeroHash, err
			}
			entries = append(entries, object.TreeEntry{Name: name, Mode: filemode.Dir, Hash: h})
		}
		slices.SortFunc(entries, func(a, b object.TreeEntry) int {
			l, r := a.Name, b.Name
			if a.Mode == filemode.Dir {
				l += "/"
			}
			if b.Mode == filemode.Dir {
				r += "/"
			}
			return strings.Compare(l, r)
		})
		return encodeGitObject(repo, &object.Tree{Entries: entries})
	}
	return encode(root)
}

var (
	commitFilesCacheMu    sync.Mutex
	commitFilesCache      = map[string]map[string]versionFileData{}
	commitFilesCacheOrder []string
)

const maxCachedCommitTrees = 16

func commitFilesFromRepo(repo *git.Repository, id string) (map[string]versionFileData, error) {
	trimmedID := strings.TrimSpace(id)
	if trimmedID != "" {
		commitFilesCacheMu.Lock()
		if cached, ok := commitFilesCache[trimmedID]; ok {
			out := maps.Clone(cached)
			commitFilesCacheMu.Unlock()
			return out, nil
		}
		commitFilesCacheMu.Unlock()
	}
	commit, err := repo.CommitObject(plumbing.NewHash(trimmedID))
	if err != nil {
		return nil, err
	}
	iter, err := commit.Files()
	if err != nil {
		return nil, err
	}
	files := map[string]versionFileData{}
	err = iter.ForEach(func(file *object.File) error {
		if !isVersionExcludedRelPath(file.Name) {
			files[file.Name] = versionFileData{Path: file.Name, Hash: file.Hash.String(), Size: file.Size, Mode: file.Mode}
		}
		return nil
	})
	if err == nil && trimmedID != "" {
		stored := maps.Clone(files)
		commitFilesCacheMu.Lock()
		if _, exists := commitFilesCache[trimmedID]; !exists {
			if len(commitFilesCacheOrder) >= maxCachedCommitTrees {
				evict := commitFilesCacheOrder[0]
				commitFilesCacheOrder = commitFilesCacheOrder[1:]
				delete(commitFilesCache, evict)
			}
			commitFilesCacheOrder = append(commitFilesCacheOrder, trimmedID)
		}
		commitFilesCache[trimmedID] = stored
		commitFilesCacheMu.Unlock()
	}
	return files, err
}

func (s *Service) commitFiles(id string) (map[string]versionFileData, error) {
	repo, err := s.openRepo(true)
	if err != nil {
		return nil, err
	}
	return commitFilesFromRepo(repo, id)
}

func readBlobBytes(repo *git.Repository, hash string) ([]byte, error) {
	blob, err := repo.BlobObject(plumbing.NewHash(hash))
	if err != nil {
		return nil, err
	}
	return readCloser(blob.Reader())
}

func readCommitFileFromRepo(repo *git.Repository, id, rel string) ([]byte, error) {
	commit, err := repo.CommitObject(plumbing.NewHash(strings.TrimSpace(id)))
	if err != nil {
		return nil, err
	}
	file, err := commit.File(rel)
	if err != nil {
		return nil, err
	}
	return readCloser(file.Reader())
}

// --- Workspace scanning, stat cache, and path safety ---

func workspaceSnapshotMatchesBaseline(snapshot workspaceSnapshot, baseline map[string]versionFileData) bool {
	if len(snapshot.byPath) != len(baseline) {
		return false
	}
	for path, cur := range snapshot.byPath {
		old, ok := baseline[path]
		if !ok || old.Hash != cur.Hash || old.Mode != cur.Mode {
			return false
		}
	}
	return true
}

func (s *Service) scanWorkspace(ctx context.Context, store gitstorer.EncodedObjectStorer) (workspaceSnapshot, error) {
	cache := s.loadStatCacheLocked()
	files, byPath, seen := []versionFileData{}, map[string]versionFileData{}, map[string]bool{}
	var totalBytes int64
	err := walkVersionFiles(ctx, s.workspace, s.nestedExcludedRel(), func(p, rel string, info os.FileInfo, mode filemode.FileMode) error {
		seen[rel] = true
		hash, ok := cache.lookup(rel, info, mode)
		if !ok || (store != nil && store.HasEncodedObject(plumbing.NewHash(hash)) != nil) {
			data, err := os.ReadFile(p)
			if err != nil {
				return fmt.Errorf("read version file %q: %w", p, err)
			}
			h := plumbing.ComputeHash(plumbing.BlobObject, data)
			if store != nil {
				if h, err = storeGitBlob(store, data); err != nil {
					return err
				}
			}
			hash = h.String()
			cache.put(rel, info, mode, hash)
		}
		f := versionFileData{Path: rel, Abs: p, Hash: hash, Size: info.Size(), Mode: mode}
		files, byPath[rel], totalBytes = append(files, f), f, totalBytes+f.Size
		return nil
	})
	if err != nil {
		return workspaceSnapshot{}, err
	}
	cache.pruneMissing(seen)
	s.saveStatCacheLocked(cache)
	slices.SortStableFunc(files, func(a, b versionFileData) int { return strings.Compare(a.Path, b.Path) })
	return workspaceSnapshot{files: files, byPath: byPath, totalBytes: totalBytes}, nil
}

func (s *Service) statusChanges(ctx context.Context, baseline map[string]versionFileData) ([]VersionChange, error) {
	cache := s.loadStatCacheLocked()
	current, seen, buf := make(map[string]versionFileData), make(map[string]bool), make([]byte, 64*1024)
	err := walkVersionFiles(ctx, s.workspace, s.nestedExcludedRel(), func(p, rel string, info os.FileInfo, mode filemode.FileMode) error {
		seen[rel] = true
		f := versionFileData{Path: rel, Size: info.Size(), Mode: mode}
		if old, exists := baseline[rel]; exists && old.Size == f.Size && old.Mode == mode {
			if cachedHash, ok := cache.lookup(rel, info, mode); ok {
				f.Hash = cachedHash
			} else {
				r, err := os.Open(p)
				if err != nil {
					return fmt.Errorf("open version status file %q: %w", p, err)
				}
				h, rerr := hashVersionContent(ctx, r, info.Size(), buf)
				cerr := r.Close()
				if rerr != nil {
					return fmt.Errorf("hash version status file %q: %w", p, rerr)
				}
				if cerr != nil {
					return cerr
				}
				f.Hash = h.String()
				cache.put(rel, info, mode, f.Hash)
			}
		}
		current[rel] = f
		return nil
	})
	if err != nil {
		return nil, err
	}
	cache.pruneMissing(seen)
	s.saveStatCacheLocked(cache)
	return diffFileStates(baseline, current), nil
}

func hashVersionContent(ctx context.Context, r io.Reader, size int64, buf []byte) (plumbing.Hash, error) {
	hasher := plumbing.NewHasher(plumbing.BlobObject, size)
	for {
		if err := ctx.Err(); err != nil {
			return plumbing.ZeroHash, err
		}
		n, err := r.Read(buf)
		if n > 0 {
			_, _ = hasher.Write(buf[:n])
		}
		if err == io.EOF {
			return hasher.Sum(), ctx.Err()
		}
		if err != nil {
			return plumbing.ZeroHash, err
		}
	}
}

func walkVersionFiles(ctx context.Context, root, extraExcludedRel string, visit func(p, rel string, info os.FileInfo, mode filemode.FileMode) error) error {
	var patterns []gitignore.Pattern
	readGitignoreInto(filepath.Join(root, ".gitignore"), nil, &patterns)
	matcher := gitignore.NewMatcher(patterns)
	return filepath.WalkDir(root, func(p string, entry os.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return fmt.Errorf("walk version path %q: %w", p, walkErr)
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		isDir := entry.IsDir()
		if isVersionExcludedRelPath(rel) || (extraExcludedRel != "" && (rel == extraExcludedRel || strings.HasPrefix(rel, extraExcludedRel+"/"))) || (isDir && defaultIgnoredDirs[entry.Name()]) {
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
			if readGitignoreInto(filepath.Join(p, ".gitignore"), segments, &patterns) {
				matcher = gitignore.NewMatcher(patterns)
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("inspect version file %q: %w", p, err)
		}
		if !info.Mode().IsRegular() || info.Size() > MaxVersionFileBytes {
			if info.Size() > MaxVersionFileBytes {
				slog.DebugContext(ctx, "[versions] skipping oversized file during snapshot", "path", rel, "size", info.Size())
			}
			return nil
		}
		mode, err := filemode.NewFromOSFileMode(info.Mode())
		if err != nil {
			return fmt.Errorf("map version file mode %q: %w", p, err)
		}
		return visit(p, rel, info, mode)
	})
}

func readGitignoreInto(filePath string, domain []string, patterns *[]gitignore.Pattern) bool {
	f, err := os.Open(filePath)
	if err != nil {
		return false
	}
	defer f.Close()
	added, scanner := false, bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if trim := strings.TrimSpace(line); trim != "" && !strings.HasPrefix(trim, "#") {
			*patterns = append(*patterns, gitignore.ParsePattern(line, domain))
			added = true
		}
	}
	return added
}

func (s *Service) nestedExcludedRel() string {
	if s == nil || strings.TrimSpace(s.workspace) == "" || strings.TrimSpace(s.repository) == "" {
		return ""
	}
	ws, target := resolveExistingPath(s.workspace), resolveExistingPath(s.repository)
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
	var suffix []string
	for curr := abs; ; {
		if resolved, err := filepath.EvalSymlinks(curr); err == nil {
			slices.Reverse(suffix)
			return filepath.Clean(filepath.Join(append([]string{resolved}, suffix...)...))
		}
		parent := filepath.Dir(curr)
		if parent == curr {
			return abs
		}
		suffix, curr = append(suffix, filepath.Base(curr)), parent
	}
}

func storeGitBlob(store gitstorer.EncodedObjectStorer, data []byte) (plumbing.Hash, error) {
	obj := store.NewEncodedObject()
	obj.SetType(plumbing.BlobObject)
	obj.SetSize(int64(len(data)))
	w, err := obj.Writer()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	if _, err := w.Write(data); err != nil {
		_ = w.Close()
		return plumbing.ZeroHash, err
	}
	if err := w.Close(); err != nil {
		return plumbing.ZeroHash, err
	}
	return store.SetEncodedObject(obj)
}

func isTextBytes(data []byte) bool {
	return len(data) == 0 || (utf8.Valid(data) && bytes.IndexByte(data, 0) < 0)
}

func isManagedMetadataPath(rel string) bool {
	return rel == workspacelayout.DataDirName || strings.HasPrefix(rel, workspacelayout.DataDirName+"/") ||
		rel == workspacelayout.LegacyDataDirName || strings.HasPrefix(rel, workspacelayout.LegacyDataDirName+"/")
}

func versionProtectedExcludedDirs() []string {
	return protectedExcludedDirsList
}

func isVersionExcludedRelPath(relPath string) bool {
	clean := cleanSlashPath(relPath)
	if journalLeaseName.MatchString(filepath.Base(clean)) || clean == ".git" || strings.HasPrefix(clean, ".git/") {
		return true
	}
	for _, dir := range versionProtectedExcludedDirs() {
		if clean == dir || strings.HasPrefix(clean, dir+"/") {
			return true
		}
	}
	return false
}

func safeVisiblePath(workspace, relPath string) (string, error) {
	if strings.TrimSpace(relPath) == "" {
		return "", errors.New("path cannot be empty")
	}
	if filepath.IsAbs(relPath) {
		return "", errors.New("absolute paths are not allowed")
	}
	cleanRel := filepath.Clean(filepath.FromSlash(relPath))
	if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return "", errors.New("path is outside the workspace")
	}
	if isVersionExcludedRelPath(filepath.ToSlash(cleanRel)) {
		return "", errors.New("path is excluded from version snapshots")
	}
	cleanWs := filepath.Clean(workspace)
	abs := filepath.Clean(filepath.Join(cleanWs, cleanRel))
	if abs != cleanWs && !strings.HasPrefix(abs, cleanWs+string(filepath.Separator)) {
		return "", errors.New("path is outside the workspace")
	}
	return abs, nil
}

func writeAtomicJSON(dst string, v any) (err error) {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(dst)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if err = f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err = f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// --- Stat cache (rebuildable index alongside repository) ---

type statCacheEntry struct {
	Size         int64             `json:"s"`
	ModTimeNano  int64             `json:"m"`
	CachedAtNano int64             `json:"c"`
	Mode         filemode.FileMode `json:"p"`
	Hash         string            `json:"h"`
}

type statCacheDoc struct {
	Version int                       `json:"version"`
	Entries map[string]statCacheEntry `json:"entries"`
}

type statCache struct {
	path    string
	entries map[string]statCacheEntry
	dirty   bool
}

func (s *Service) loadStatCacheLocked() *statCache {
	if s.cachedStat != nil && s.cachedStat.path != "" {
		if info, err := os.Stat(s.cachedStat.path); err == nil && !info.IsDir() &&
			info.Size() == s.cachedStatSize && info.ModTime().UnixNano() == s.cachedStatModTimeNano {
			return s.cachedStat
		}
	}
	c := loadStatCache(s.repository)
	s.cachedStat = c
	if c.path != "" {
		if info, err := os.Stat(c.path); err == nil && !info.IsDir() {
			s.cachedStatSize, s.cachedStatModTimeNano = info.Size(), info.ModTime().UnixNano()
		} else {
			s.cachedStatSize, s.cachedStatModTimeNano = 0, 0
		}
	}
	return c
}

func (s *Service) saveStatCacheLocked(c *statCache) {
	if c == nil {
		return
	}
	wasDirty := c.dirty
	c.save()
	if wasDirty && !c.dirty && c.path != "" {
		if info, err := os.Stat(c.path); err == nil && !info.IsDir() {
			s.cachedStatSize, s.cachedStatModTimeNano = info.Size(), info.ModTime().UnixNano()
		}
	}
}

func loadStatCache(repository string) *statCache {
	c := &statCache{entries: map[string]statCacheEntry{}}
	if strings.TrimSpace(repository) == "" {
		return c
	}
	c.path = filepath.Join(filepath.Dir(repository), "stat-cache.idx.json")
	var doc statCacheDoc
	if data, err := os.ReadFile(c.path); err == nil && json.Unmarshal(data, &doc) == nil && doc.Version == statCacheVersion && doc.Entries != nil {
		c.entries = doc.Entries
	}
	return c
}

func (c *statCache) lookup(rel string, info os.FileInfo, mode filemode.FileMode) (string, bool) {
	e, ok := c.entries[rel]
	if !ok || e.Hash == "" || e.Size != info.Size() || e.ModTimeNano != info.ModTime().UnixNano() || e.Mode != mode || e.CachedAtNano-e.ModTimeNano < int64(racyCleanWindow) {
		return "", false
	}
	return e.Hash, true
}

func (c *statCache) put(rel string, info os.FileInfo, mode filemode.FileMode, hash string) {
	if hash == "" {
		return
	}
	next := statCacheEntry{Size: info.Size(), ModTimeNano: info.ModTime().UnixNano(), CachedAtNano: time.Now().UnixNano(), Mode: mode, Hash: hash}
	if prev, ok := c.entries[rel]; ok && prev.Size == next.Size && prev.ModTimeNano == next.ModTimeNano && prev.Mode == next.Mode && prev.Hash == next.Hash && prev.CachedAtNano-prev.ModTimeNano >= int64(racyCleanWindow) {
		return
	}
	c.entries[rel], c.dirty = next, true
}

func (c *statCache) pruneMissing(seen map[string]bool) {
	for rel := range c.entries {
		if !seen[rel] {
			delete(c.entries, rel)
			c.dirty = true
		}
	}
}

func (c *statCache) save() {
	if c.dirty && c.path != "" && writeAtomicJSON(c.path, statCacheDoc{statCacheVersion, c.entries}) == nil {
		c.dirty = false
	}
}
