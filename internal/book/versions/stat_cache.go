package versions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing/filemode"
)

const (
	statCacheVersion = 1
	// racyCleanWindow mirrors Git's racily-clean index guard: files modified
	// within 2s of caching are re-hashed to catch same-size, same-mtime writes.
	racyCleanWindow = 2 * time.Second
)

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

// statCache is a pure rebuildable index alongside versions/repository that lets
// status scans and turn checkpoints skip hashing unchanged files.
type statCache struct {
	path    string
	entries map[string]statCacheEntry
	dirty   bool
}

func loadStatCache(repository string) *statCache {
	cache := &statCache{entries: map[string]statCacheEntry{}}
	if strings.TrimSpace(repository) == "" {
		return cache
	}
	cache.path = filepath.Join(filepath.Dir(repository), "stat-cache.idx.json")
	data, err := os.ReadFile(cache.path)
	if err != nil {
		return cache
	}
	var doc statCacheDoc
	if err := json.Unmarshal(data, &doc); err != nil || doc.Version != statCacheVersion || doc.Entries == nil {
		return cache
	}
	cache.entries = doc.Entries
	return cache
}

func (c *statCache) lookup(rel string, info os.FileInfo, mode filemode.FileMode) (string, bool) {
	if c == nil {
		return "", false
	}
	entry, ok := c.entries[rel]
	if !ok || entry.Hash == "" {
		return "", false
	}
	if entry.Size != info.Size() || entry.ModTimeNano != info.ModTime().UnixNano() || entry.Mode != mode {
		return "", false
	}
	if entry.CachedAtNano-entry.ModTimeNano < int64(racyCleanWindow) {
		return "", false
	}
	return entry.Hash, true
}

func (c *statCache) put(rel string, info os.FileInfo, mode filemode.FileMode, hash string) {
	if c == nil || hash == "" {
		return
	}
	next := statCacheEntry{
		Size:         info.Size(),
		ModTimeNano:  info.ModTime().UnixNano(),
		CachedAtNano: time.Now().UnixNano(),
		Mode:         mode,
		Hash:         hash,
	}
	if prev, ok := c.entries[rel]; ok &&
		prev.Size == next.Size && prev.ModTimeNano == next.ModTimeNano && prev.Mode == next.Mode && prev.Hash == next.Hash &&
		prev.CachedAtNano-prev.ModTimeNano >= int64(racyCleanWindow) {
		return
	}
	c.entries[rel] = next
	c.dirty = true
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
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return
	}
	data, err := json.Marshal(statCacheDoc{Version: statCacheVersion, Entries: c.entries})
	if err != nil {
		return
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, c.path); err != nil {
		_ = os.Remove(tmp)
		return
	}
	c.dirty = false
}
