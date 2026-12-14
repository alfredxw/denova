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
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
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
	journalLeaseName = regexp.MustCompile(`\.jsonl\.(?:domain|mutation|agent-[0-9a-f]{32})\.lock$`)
	excludedSubdirs  = []string{"runs", "changes", "reviews", "interactive"}
)

type GitStore struct {
	workspace, repository string
}

type detachedStorage struct{ gitstorage.Storer }

func (s *Service) gitStore() GitStore { return GitStore{s.workspace, s.repository} }

func (g GitStore) OpenExisting() (*git.Repository, error) {
	repo, err := openStateRepository(g.workspace, g.repository)
	if errors.Is(err, git.ErrRepositoryNotExists) {
		return nil, nil
	}
	return repo, err
}

func (g GitStore) Open() (*git.Repository, error) {
	if repo, err := g.OpenExisting(); repo != nil || err != nil {
		return repo, err
	}
	return initializeStateRepository(g.workspace, g.repository)
}

func (g GitStore) CheckoutWhole(repo *git.Repository, id string) error {
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}
	return wt.Checkout(&git.CheckoutOptions{Hash: plumbing.NewHash(strings.TrimSpace(id)), Force: true})
}

func detachedRepositoryStorage(repository string) gitstorage.Storer {
	return detachedStorage{Storer: filesystem.NewStorage(osfs.New(repository), cache.NewObjectLRUDefault())}
}

func openStateRepository(workspace, repository string) (*git.Repository, error) {
	if strings.TrimSpace(workspace) == "" || strings.TrimSpace(repository) == "" {
		return nil, fmt.Errorf("version workspace and repository are required")
	}
	if _, err := os.Stat(repository); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, git.ErrRepositoryNotExists
		}
		return nil, err
	}
	return git.Open(detachedRepositoryStorage(repository), osfs.New(workspace))
}

func initializeStateRepository(workspace, repository string) (*git.Repository, error) {
	if strings.TrimSpace(workspace) == "" || strings.TrimSpace(repository) == "" {
		return nil, fmt.Errorf("version workspace and repository are required")
	}
	if err := os.MkdirAll(filepath.Dir(repository), 0o700); err != nil {
		return nil, err
	}
	temp, err := os.MkdirTemp(filepath.Dir(repository), ".version-repository-*")
	if err != nil {
		return nil, err
	}
	removeTemp := true
	defer func() {
		if removeTemp {
			_ = os.RemoveAll(temp)
		}
	}()
	if _, err := git.Init(detachedRepositoryStorage(temp), osfs.New(workspace)); err != nil {
		return nil, err
	}
	if err := os.Rename(temp, repository); err != nil {
		if existing, openErr := openStateRepository(workspace, repository); openErr == nil {
			return existing, nil
		}
		return nil, err
	}
	removeTemp = false
	return openStateRepository(workspace, repository)
}

func (s *Service) openExistingVersionRepo() (*git.Repository, error) {
	return s.gitStore().OpenExisting()
}
func (s *Service) openVersionRepo() (*git.Repository, error) { return s.gitStore().Open() }

func (s *Service) commitWorkspaceSnapshot(repo *git.Repository, snapshot workspaceSnapshot, message, source string, metadata versionCommitMetadata, now time.Time) (plumbing.Hash, error) {
	var parents []plumbing.Hash
	if parent, err := versionHistoryHeadHash(repo); err == nil {
		parents = []plumbing.Hash{parent}
	} else if !errors.Is(err, plumbing.ErrReferenceNotFound) {
		return plumbing.ZeroHash, err
	}
	msg, err := formatCommitMessage(message, source, metadata)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	hash, err := writeSnapshotCommit(repo, snapshot, parents, msg, now)
	if err != nil {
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
	encoded := repo.Storer.NewEncodedObject()
	if err := (&object.Commit{Author: sig, Committer: sig, Message: message, TreeHash: treeHash, ParentHashes: parents}).Encode(encoded); err != nil {
		return plumbing.ZeroHash, err
	}
	return repo.Storer.SetEncodedObject(encoded)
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
		entries := append([]object.TreeEntry(nil), n.files...)
		for name, child := range n.subdirs {
			h, err := encode(child)
			if err != nil {
				return plumbing.ZeroHash, err
			}
			entries = append(entries, object.TreeEntry{Name: name, Mode: filemode.Dir, Hash: h})
		}
		sort.Slice(entries, func(i, j int) bool {
			l, r := entries[i].Name, entries[j].Name
			if entries[i].Mode == filemode.Dir {
				l += "/"
			}
			if entries[j].Mode == filemode.Dir {
				r += "/"
			}
			return l < r
		})
		enc := repo.Storer.NewEncodedObject()
		if err := (&object.Tree{Entries: entries}).Encode(enc); err != nil {
			return plumbing.ZeroHash, err
		}
		return repo.Storer.SetEncodedObject(enc)
	}
	return encode(root)
}

func removeVersionExcludedIndexEntries(repo *git.Repository) error {
	idx, err := repo.Storer.Index()
	if err != nil {
		return err
	}
	kept, changed := idx.Entries[:0], false
	for _, e := range idx.Entries {
		if isVersionExcludedRelPath(e.Name) {
			changed = true
			continue
		}
		kept = append(kept, e)
	}
	if !changed {
		return nil
	}
	idx.Entries = kept
	return repo.Storer.SetIndex(idx)
}

func (s *Service) commitFiles(id string) (map[string]versionFileData, error) {
	return s.loadCommitFiles(id, true)
}

func (s *Service) commitFileIndex(id string) (map[string]versionFileData, error) {
	return s.loadCommitFiles(id, false)
}

func (s *Service) loadCommitFiles(id string, readContent bool) (map[string]versionFileData, error) {
	repo, err := s.openVersionRepo()
	if err != nil {
		return nil, err
	}
	commit, err := repo.CommitObject(plumbing.NewHash(strings.TrimSpace(id)))
	if err != nil {
		return nil, err
	}
	iter, err := commit.Files()
	if err != nil {
		return nil, err
	}
	files := map[string]versionFileData{}
	err = iter.ForEach(func(file *object.File) error {
		if !readContent {
			if isVersionExcludedRelPath(file.Name) {
				return nil
			}
			files[file.Name] = versionFileData{Path: file.Name, Hash: file.Hash.String(), Size: file.Size, Mode: file.Mode}
			return nil
		}
		reader, err := file.Reader()
		if err != nil {
			return err
		}
		data, rerr := io.ReadAll(reader)
		cerr := reader.Close()
		if rerr != nil {
			return rerr
		}
		if cerr != nil {
			return cerr
		}
		text := isTextBytes(data)
		chars := 0
		if text {
			chars = utf8.RuneCount(data)
		}
		files[file.Name] = versionFileData{Path: file.Name, Hash: file.Hash.String(), Size: int64(len(data)), Chars: chars, Text: text}
		return nil
	})
	return files, err
}

func (s *Service) readCommitFile(id, rel string) ([]byte, error) {
	repo, err := s.openVersionRepo()
	if err != nil {
		return nil, err
	}
	commit, err := repo.CommitObject(plumbing.NewHash(strings.TrimSpace(id)))
	if err != nil {
		return nil, err
	}
	file, err := commit.File(rel)
	if err != nil {
		return nil, err
	}
	reader, err := file.Reader()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(reader)
}

// --- Workspace visibility, stat cache, and status scanning ---

type WorkspaceFileSet struct{ root string }

func (w WorkspaceFileSet) Collect() ([]versionFileData, error) {
	snap, err := collectVersionFilesWithCache(context.Background(), w.root, w.root, nil, nil, "")
	return snap.files, err
}

func (s *Service) collectVisibleFiles() ([]versionFileData, error) {
	snap, err := s.collectWorkspaceSnapshot(nil)
	return snap.files, err
}

func (s *Service) collectWorkspaceSnapshot(store gitstorer.EncodedObjectStorer) (workspaceSnapshot, error) {
	return s.collectWorkspaceSnapshotCtx(context.Background(), store)
}

func (s *Service) collectWorkspaceSnapshotCtx(ctx context.Context, store gitstorer.EncodedObjectStorer) (workspaceSnapshot, error) {
	cache := loadStatCache(s.repository)
	snap, err := collectVersionFilesWithCache(ctx, s.workspace, s.workspace, store, cache, s.nestedExcludedRel())
	if err == nil {
		cache.save()
	}
	return snap, err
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
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	var suffix []string
	for curr := abs; ; {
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

func collectVersionFilesWithCache(ctx context.Context, root, base string, store gitstorer.EncodedObjectStorer, cache *statCache, extraExcludedRel string) (workspaceSnapshot, error) {
	files, byPath, seen := []versionFileData{}, map[string]versionFileData{}, map[string]bool{}
	var totalBytes int64
	err := walkVersionFiles(ctx, root, base, extraExcludedRel, func(p, rel string, info os.FileInfo) error {
		if info.Size() > MaxVersionFileBytes {
			slog.DebugContext(ctx, "[versions] skipping oversized file during snapshot", "path", rel, "size", info.Size())
			return nil
		}
		mode, err := filemode.NewFromOSFileMode(info.Mode())
		if err != nil {
			return fmt.Errorf("map version file mode %q: %w", p, err)
		}
		slashRel := filepath.ToSlash(rel)
		seen[slashRel] = true
		if cachedHash, ok := cache.lookup(slashRel, info, mode); ok && (store == nil || store.HasEncodedObject(plumbing.NewHash(cachedHash)) == nil) {
			f := versionFileData{Path: slashRel, Abs: p, Hash: cachedHash, Size: info.Size(), Mode: mode, ModifiedAt: info.ModTime()}
			files, byPath[f.Path], totalBytes = append(files, f), f, totalBytes+f.Size
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("read version file %q: %w", p, err)
		}
		hash := plumbing.ComputeHash(plumbing.BlobObject, data)
		if store != nil {
			if hash, err = storeGitBlob(store, data); err != nil {
				return err
			}
		}
		text := isTextBytes(data)
		chars := 0
		if text {
			chars = utf8.RuneCount(data)
		}
		cache.put(slashRel, info, mode, hash.String())
		f := versionFileData{Path: slashRel, Abs: p, Hash: hash.String(), Size: info.Size(), Chars: chars, Text: text, Mode: mode, ModifiedAt: info.ModTime()}
		files, byPath[f.Path], totalBytes = append(files, f), f, totalBytes+f.Size
		return nil
	})
	if err != nil {
		return workspaceSnapshot{}, err
	}
	cache.pruneMissing(seen)
	sort.SliceStable(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return workspaceSnapshot{files: files, byPath: byPath, totalBytes: totalBytes}, nil
}

func (s *Service) statusChanges(ctx context.Context, baseline map[string]versionFileData) ([]VersionChange, error) {
	cache := loadStatCache(s.repository)
	current, seen, buf := make(map[string]versionFileData), make(map[string]bool), make([]byte, 64*1024)
	err := walkVersionFiles(ctx, s.workspace, s.workspace, s.nestedExcludedRel(), func(p, rel string, info os.FileInfo) error {
		if info.Size() > MaxVersionFileBytes {
			return nil
		}
		mode, err := filemode.NewFromOSFileMode(info.Mode())
		if err != nil {
			return fmt.Errorf("map version file mode %q: %w", p, err)
		}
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
	cache.save()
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

func walkVersionFiles(ctx context.Context, root, base, extraExcludedRel string, visit func(p, rel string, info os.FileInfo) error) error {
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
		rel, err := filepath.Rel(base, p)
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
		if !info.Mode().IsRegular() {
			return nil
		}
		return visit(p, rel, info)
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
		if trim := strings.TrimSpace(line); trim == "" || strings.HasPrefix(trim, "#") {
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
	out := make([]string, 0, len(excludedSubdirs)*2)
	for _, sub := range excludedSubdirs {
		out = append(out, workspacelayout.CurrentRel(sub), workspacelayout.LegacyRel(sub))
	}
	return out
}

func isVersionExcludedRelPath(relPath string) bool {
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(relPath)))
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
	for _, part := range strings.Split(cleanRel, string(filepath.Separator)) {
		if part == "" {
			return "", errors.New("path cannot be empty")
		}
	}
	cleanWs := filepath.Clean(workspace)
	abs := filepath.Clean(filepath.Join(cleanWs, cleanRel))
	if abs != cleanWs && !strings.HasPrefix(abs, cleanWs+string(filepath.Separator)) {
		return "", errors.New("path is outside the workspace")
	}
	return abs, nil
}

// --- Stat cache (rebuildable index alongside repository) ---

type statCacheEntry struct {
	Size         int64             `json:"s"`
	ModTimeNano  int64             `json:"m"`
	CachedAtNano int64             `json:"c"`
	Mode         filemode.FileMode `json:"p"`
	Hash         string            `json:"h"`
}

type statCache struct {
	path    string
	entries map[string]statCacheEntry
	dirty   bool
}

func loadStatCache(repository string) *statCache {
	c := &statCache{entries: map[string]statCacheEntry{}}
	if strings.TrimSpace(repository) == "" {
		return c
	}
	c.path = filepath.Join(filepath.Dir(repository), "stat-cache.idx.json")
	data, err := os.ReadFile(c.path)
	if err != nil {
		return c
	}
	var doc struct {
		Version int                       `json:"version"`
		Entries map[string]statCacheEntry `json:"entries"`
	}
	if json.Unmarshal(data, &doc) == nil && doc.Version == statCacheVersion && doc.Entries != nil {
		c.entries = doc.Entries
	}
	return c
}

func (c *statCache) lookup(rel string, info os.FileInfo, mode filemode.FileMode) (string, bool) {
	if c == nil {
		return "", false
	}
	e, ok := c.entries[rel]
	if !ok || e.Hash == "" || e.Size != info.Size() || e.ModTimeNano != info.ModTime().UnixNano() || e.Mode != mode || e.CachedAtNano-e.ModTimeNano < int64(racyCleanWindow) {
		return "", false
	}
	return e.Hash, true
}

func (c *statCache) put(rel string, info os.FileInfo, mode filemode.FileMode, hash string) {
	if c == nil || hash == "" {
		return
	}
	next := statCacheEntry{Size: info.Size(), ModTimeNano: info.ModTime().UnixNano(), CachedAtNano: time.Now().UnixNano(), Mode: mode, Hash: hash}
	if prev, ok := c.entries[rel]; ok && prev.Size == next.Size && prev.ModTimeNano == next.ModTimeNano && prev.Mode == next.Mode && prev.Hash == next.Hash && prev.CachedAtNano-prev.ModTimeNano >= int64(racyCleanWindow) {
		return
	}
	c.entries[rel], c.dirty = next, true
}

func (c *statCache) pruneMissing(seen map[string]bool) {
	if c == nil {
		return
	}
	for rel := range c.entries {
		if !seen[rel] {
			delete(c.entries, rel)
			c.dirty = true
		}
	}
}

func (c *statCache) save() {
	if c == nil || !c.dirty || c.path == "" {
		return
	}
	if os.MkdirAll(filepath.Dir(c.path), 0o700) != nil {
		return
	}
	data, err := json.Marshal(struct {
		Version int                       `json:"version"`
		Entries map[string]statCacheEntry `json:"entries"`
	}{statCacheVersion, c.entries})
	if err != nil {
		return
	}
	tmp := c.path + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		if os.Rename(tmp, c.path) == nil {
			c.dirty = false
		} else {
			_ = os.Remove(tmp)
		}
	}
}
