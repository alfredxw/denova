package book

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"denova/internal/portablepath"
)

type StoredMeta struct {
	Path string `json:"path"`
	BookMeta
}

type MetaStore struct {
	dataRoot  string
	legacyDir string
}

func NewMetaStore(denovaDir string) *MetaStore {
	return &MetaStore{dataRoot: denovaDir, legacyDir: filepath.Join(denovaDir, "book_meta")}
}

func (s *MetaStore) Read(contentRoot, stateRoot string) (BookMeta, error) {
	if err := s.MigrateLegacy(contentRoot, stateRoot); err != nil {
		return BookMeta{}, err
	}
	data, err := os.ReadFile(filepath.Join(stateRoot, "meta.json"))
	if err == nil {
		var meta BookMeta
		if err := json.Unmarshal(data, &meta); err != nil {
			return BookMeta{}, fmt.Errorf("decode Book metadata: %w", err)
		}
		return meta, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return BookMeta{}, fmt.Errorf("read Book metadata: %w", err)
	}
	return ReadBookMetaFromDir(contentRoot), nil
}

func (s *MetaStore) Write(contentRoot, stateRoot string, meta BookMeta) (BookMeta, error) {
	now := time.Now().Format(time.RFC3339)
	if meta.CreatedAt == "" {
		if existing, err := s.Read(contentRoot, stateRoot); err == nil && existing.CreatedAt != "" {
			meta.CreatedAt = existing.CreatedAt
		} else {
			meta.CreatedAt = now
		}
	}
	meta.UpdatedAt = now
	if meta.Title == "" {
		meta.Title = filepath.Base(contentRoot)
	}
	if err := s.write(stateRoot, meta); err != nil {
		return BookMeta{}, err
	}
	return meta, nil
}

func (s *MetaStore) MigrateLegacy(contentRoot, stateRoot string) error {
	if err := portablepath.CheckPath(stateRoot, "meta.json"); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(stateRoot, "meta.json")); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	meta, found, err := s.findLegacy(contentRoot)
	if err != nil {
		return err
	}
	if !found {
		if err := portablepath.CheckPath(contentRoot, "book.json"); err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(contentRoot, "book.json")); err == nil {
			meta, found = ReadBookMetaFromDir(contentRoot), true
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if !found {
		return nil
	}
	return s.write(stateRoot, meta)
}

func (s *MetaStore) findLegacy(contentRoot string) (BookMeta, bool, error) {
	abs, err := filepath.Abs(contentRoot)
	if err != nil {
		return BookMeta{}, false, err
	}
	digest := sha256.Sum256([]byte(abs))
	legacyPath := filepath.Join(s.legacyDir, hex.EncodeToString(digest[:])+".json")
	rel, err := filepath.Rel(s.dataRoot, legacyPath)
	if err != nil {
		return BookMeta{}, false, err
	}
	if err := portablepath.CheckPath(s.dataRoot, filepath.ToSlash(rel)); err != nil {
		return BookMeta{}, false, err
	}
	if data, err := os.ReadFile(legacyPath); err == nil {
		var stored StoredMeta
		if err := json.Unmarshal(data, &stored); err != nil {
			return BookMeta{}, false, fmt.Errorf("decode v0.3.3 Book metadata: %w", err)
		}
		return stored.BookMeta, true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return BookMeta{}, false, err
	}

	entries, err := os.ReadDir(s.legacyDir)
	if errors.Is(err, os.ErrNotExist) {
		return BookMeta{}, false, nil
	}
	if err != nil {
		return BookMeta{}, false, err
	}
	var matched *BookMeta
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
			continue
		}
		if err := portablepath.CheckPath(s.legacyDir, e.Name()); err != nil {
			return BookMeta{}, false, err
		}
		data, err := os.ReadFile(filepath.Join(s.legacyDir, e.Name()))
		if err != nil {
			return BookMeta{}, false, err
		}
		var stored StoredMeta
		if json.Unmarshal(data, &stored) != nil || !s.legacyOwnerMatches(stored.Path, abs) {
			continue
		}
		if matched != nil {
			return BookMeta{}, false, fmt.Errorf("multiple v0.3.3 metadata records match Book %s", contentRoot)
		}
		v := stored.BookMeta
		matched = &v
	}
	if matched == nil {
		return BookMeta{}, false, nil
	}
	return *matched, true, nil
}

func (s *MetaStore) legacyOwnerMatches(legacyPath, contentRoot string) bool {
	if legacyPath = strings.TrimSpace(legacyPath); legacyPath == "" {
		return false
	}
	if filepath.IsAbs(legacyPath) && strings.EqualFold(filepath.Clean(legacyPath), filepath.Clean(contentRoot)) {
		return true
	}
	rel, err := filepath.Rel(s.dataRoot, contentRoot)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return strings.HasSuffix(strings.ToLower(strings.ReplaceAll(legacyPath, `\`, "/")), strings.ToLower("/"+filepath.ToSlash(rel)))
}

func (s *MetaStore) write(stateRoot string, meta BookMeta) error {
	if err := portablepath.CheckPath(stateRoot, "meta.json"); err != nil {
		return err
	}
	metaPath := filepath.Join(stateRoot, "meta.json")
	if err := os.MkdirAll(filepath.Dir(metaPath), 0o700); err != nil {
		return fmt.Errorf("create Book metadata directory: %w", err)
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("encode Book metadata: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(metaPath), ".meta-*.tmp")
	if err != nil {
		return err
	}
	tmpPath, committed := tmp.Name(), false
	defer func() {
		_ = tmp.Close()
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, metaPath); err != nil {
		return err
	}
	committed = true
	return nil
}
