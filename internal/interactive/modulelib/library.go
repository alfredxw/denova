package modulelib

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"denova/internal/revisionfile"
	"denova/internal/revisionjson"
)

type Meta struct {
	ID, Path, Error, CreatedAt, UpdatedAt, Revision string
	Custom, BuiltinOverridden, Invalid              bool
}

type Spec[T any] struct {
	Dir, DefaultID, TypeLabel string
	RevisionConflictErr       error
	DisallowBuiltinCreate     bool
	Builtins                  func() []T
	NormalizeID               func(string) string
	ValidateID                func(string) error
	NewID                     func(T) string
	ValidateWrite             func(T) error
	Normalize                 func(T) T
	AfterDecode               func(T) T
	Validate                  func(T) error
	KeepBuiltin               func(current, builtin T, rawVersion int, differs func() bool) bool
	Less                      func(a, b T, builtinOrder map[string]int) bool
}

// Library provides uniform JSON CRUD, optimistic revision locking, ownership
// projection, and built-in seeding/restoration for preset libraries.
type Library[T any] struct{ spec Spec[T] }

func New[T any](spec Spec[T]) *Library[T] {
	t := reflect.TypeFor[T]()
	for _, name := range []string{"ID", "Path", "Error", "CreatedAt", "UpdatedAt", "Revision", "Custom", "BuiltinOverridden", "Invalid"} {
		if _, ok := t.FieldByName(name); !ok {
			panic("modulelib: missing field " + name + " on " + t.String())
		}
	}
	return &Library[T]{spec: spec}
}

func getMeta[T any](item T) Meta {
	v := reflect.ValueOf(item)
	return Meta{
		ID: v.FieldByName("ID").String(), Path: v.FieldByName("Path").String(), Error: v.FieldByName("Error").String(),
		CreatedAt: v.FieldByName("CreatedAt").String(), UpdatedAt: v.FieldByName("UpdatedAt").String(), Revision: v.FieldByName("Revision").String(),
		Custom: v.FieldByName("Custom").Bool(), BuiltinOverridden: v.FieldByName("BuiltinOverridden").Bool(), Invalid: v.FieldByName("Invalid").Bool(),
	}
}

func setMeta[T any](item *T, m Meta) {
	v := reflect.ValueOf(item).Elem()
	for _, kv := range [][2]string{{"ID", m.ID}, {"Path", m.Path}, {"Error", m.Error}, {"CreatedAt", m.CreatedAt}, {"UpdatedAt", m.UpdatedAt}, {"Revision", m.Revision}} {
		v.FieldByName(kv[0]).SetString(kv[1])
	}
	v.FieldByName("Custom").SetBool(m.Custom)
	v.FieldByName("BuiltinOverridden").SetBool(m.BuiltinOverridden)
	v.FieldByName("Invalid").SetBool(m.Invalid)
}

func (l *Library[T]) List() ([]T, error) {
	if err := l.ensureBuiltins(); err != nil {
		return nil, err
	}
	files, err := filepath.Glob(filepath.Join(l.spec.Dir, "*.json"))
	if err != nil {
		return nil, err
	}
	builtins, order := l.builtinIndex()
	items := make([]T, 0, len(files))
	for _, file := range files {
		if item, cachedDiff, hasCachedDiff, readErr := l.readFileCached(file); readErr != nil {
			id := strings.TrimSuffix(filepath.Base(file), ".json")
			_, isBuiltin := builtins[id]
			var invalid T
			setMeta(&invalid, Meta{ID: id, Path: file, Invalid: true, Error: readErr.Error(), Custom: !isBuiltin})
			items = append(items, invalid)
		} else {
			items = append(items, l.applyOwnershipCached(item, builtins, cachedDiff, hasCachedDiff))
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if l.spec.Less != nil {
			return l.spec.Less(items[i], items[j], order)
		}
		mi, mj := getMeta(items[i]), getMeta(items[j])
		if mi.Custom != mj.Custom {
			return !mi.Custom
		}
		if !mi.Custom && order[mi.ID] != order[mj.ID] {
			return order[mi.ID] < order[mj.ID]
		}
		return mi.ID < mj.ID
	})
	return items, nil
}

type cachedModuleFile struct {
	size               int64
	modTimeNano        int64
	revision           string
	raw                []byte
	keptBuiltin        bool
	hasDiffers         bool
	differsFromBuiltin bool
}

var moduleFileCache struct {
	mu      sync.RWMutex
	entries map[string]cachedModuleFile
}

func invalidateModuleFileCache(path string) {
	moduleFileCache.mu.Lock()
	delete(moduleFileCache.entries, filepath.Clean(path))
	moduleFileCache.mu.Unlock()
}

func (l *Library[T]) Get(id string) (T, error) {
	var zero T
	if id = l.normalizeID(id); id == "" {
		id = l.spec.DefaultID
	}
	if err := l.spec.ValidateID(id); err != nil {
		return zero, err
	}
	builtins, _ := l.builtinIndex()
	path := l.pathFor(id)
	cleanPath := filepath.Clean(path)
	if info, statErr := os.Stat(path); statErr == nil && !info.IsDir() {
		moduleFileCache.mu.RLock()
		cached, ok := moduleFileCache.entries[cleanPath]
		moduleFileCache.mu.RUnlock()
		if ok && cached.size == info.Size() && cached.modTimeNano == info.ModTime().UnixNano() {
			_, isBuiltin := builtins[id]
			if !isBuiltin || cached.keptBuiltin {
				if item, decErr := l.decode(cached.raw); decErr == nil {
					return l.applyOwnershipCached(withPathRev(item, path, cached.revision), builtins, cached.differsFromBuiltin, cached.hasDiffers), nil
				}
			}
		}
	}
	if builtin, ok := builtins[id]; ok {
		if err := os.MkdirAll(l.spec.Dir, 0o755); err != nil {
			return zero, err
		}
		cur, err := l.ensureOneBuiltin(id, builtin)
		if err != nil {
			return zero, err
		}
		return l.applyOwnership(cur, builtins), nil
	}
	item, cachedDiff, hasCachedDiff, err := l.readFileCached(path)
	if err != nil {
		return zero, err
	}
	return l.applyOwnershipCached(item, builtins, cachedDiff, hasCachedDiff), nil
}

func (l *Library[T]) Create(item T) (T, error) {
	var zero T
	if err := l.ensureBuiltins(); err != nil {
		return zero, err
	}
	if l.spec.ValidateWrite != nil {
		if err := l.spec.ValidateWrite(item); err != nil {
			return zero, err
		}
	}
	item = l.spec.Normalize(item)
	m := getMeta(item)
	if m.ID == "" {
		m.ID = l.spec.NewID(item)
	}
	if err := l.spec.ValidateID(m.ID); err != nil {
		return zero, err
	}
	builtins, _ := l.builtinIndex()
	if l.spec.DisallowBuiltinCreate {
		if _, ok := builtins[m.ID]; ok {
			return zero, fmt.Errorf("built-in %s must be updated in place: %s", l.label(), m.ID)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	m.BuiltinOverridden, m.UpdatedAt = false, now
	if m.CreatedAt == "" {
		m.CreatedAt = now
	}
	setMeta(&item, m)
	if err := l.spec.Validate(item); err != nil {
		return zero, err
	}
	path := l.pathFor(m.ID)
	doc, err := l.fileStore(path).Create(context.Background(), item)
	if errors.Is(err, revisionjson.ErrAlreadyExists) {
		return zero, fmt.Errorf("%s already exists: %s", l.label(), m.ID)
	}
	if err != nil {
		return zero, err
	}
	return l.applyOwnership(withPathRev(doc.Value, path, doc.Revision), builtins), nil
}

func (l *Library[T]) Update(id string, item T, baseRevision string) (T, error) {
	var zero T
	if err := l.ensureBuiltins(); err != nil {
		return zero, err
	}
	if id = l.normalizeID(id); l.spec.ValidateID(id) != nil {
		return zero, l.spec.ValidateID(id)
	}
	if l.spec.ValidateWrite != nil {
		if err := l.spec.ValidateWrite(item); err != nil {
			return zero, err
		}
	}
	setID := func(v *T) { m := getMeta(*v); m.ID = id; setMeta(v, m) }
	setID(&item)
	item = l.spec.Normalize(item)
	setID(&item)
	if err := l.spec.Validate(item); err != nil {
		return zero, err
	}
	builtins, _ := l.builtinIndex()
	_, isBuiltin := builtins[id]
	path := l.pathFor(id)
	doc, err := l.fileStore(path).Update(context.Background(), baseRevision, func(current T) (T, error) {
		now, cm, nm := time.Now().UTC().Format(time.RFC3339Nano), getMeta(current), getMeta(item)
		if cm.CreatedAt != "" {
			nm.CreatedAt = cm.CreatedAt
		} else if nm.CreatedAt == "" {
			nm.CreatedAt = now
		}
		nm.UpdatedAt, nm.BuiltinOverridden = now, isBuiltin
		setMeta(&item, nm)
		return item, l.spec.Validate(item)
	})
	if err != nil {
		if l.spec.RevisionConflictErr != nil && (errors.Is(err, revisionfile.ErrRevisionConflict) || errors.Is(err, revisionjson.ErrRevisionRequired)) {
			return zero, fmt.Errorf("%w: %v", l.spec.RevisionConflictErr, err)
		}
		return zero, err
	}
	invalidateModuleFileCache(path)
	return l.applyOwnership(withPathRev(doc.Value, path, doc.Revision), builtins), nil
}

func (l *Library[T]) Delete(id string) error {
	if id = l.normalizeID(id); l.spec.ValidateID(id) != nil {
		return l.spec.ValidateID(id)
	}
	defer invalidateModuleFileCache(l.pathFor(id))
	builtins, _ := l.builtinIndex()
	if builtin, ok := builtins[id]; ok {
		if err := os.MkdirAll(l.spec.Dir, 0o755); err != nil {
			return err
		}
		_, err := l.fileStore(l.pathFor(id)).Replace(context.Background(), builtin)
		return err
	}
	return os.Remove(l.pathFor(id))
}

func (l *Library[T]) DiffersFromBuiltin(item, builtin T) bool {
	comparable := func(v T) T {
		v = l.spec.Normalize(v)
		setMeta(&v, Meta{ID: getMeta(v).ID})
		return v
	}
	return !reflect.DeepEqual(comparable(item), comparable(builtin))
}

func (l *Library[T]) ensureBuiltins() error {
	if err := os.MkdirAll(l.spec.Dir, 0o755); err != nil {
		return err
	}
	for _, b := range l.spec.Builtins() {
		if _, err := l.ensureOneBuiltin(getMeta(b).ID, b); err != nil {
			return err
		}
	}
	return nil
}

func (l *Library[T]) ensureOneBuiltin(id string, builtin T) (T, error) {
	path := l.pathFor(id)
	cleanPath := filepath.Clean(path)
	if info, statErr := os.Stat(path); statErr == nil && !info.IsDir() {
		moduleFileCache.mu.RLock()
		cached, ok := moduleFileCache.entries[cleanPath]
		moduleFileCache.mu.RUnlock()
		if ok && cached.keptBuiltin && cached.size == info.Size() && cached.modTimeNano == info.ModTime().UnixNano() {
			if item, decErr := l.decode(cached.raw); decErr == nil {
				return withPathRev(item, path, cached.revision), nil
			}
		}
	}
	if snap, err := revisionfile.Read(context.Background(), path); err == nil && snap.Exists {
		var hdr struct {
			Version int `json:"version"`
		}
		_ = json.Unmarshal(snap.Content, &hdr)
		if cur, err := l.decode(snap.Content); err == nil {
			cur = withPathRev(cur, path, snap.Revision)
			var computedDiff bool
			var diffEvaluated bool
			differs := func() bool {
				if !diffEvaluated {
					computedDiff = l.DiffersFromBuiltin(cur, builtin)
					diffEvaluated = true
				}
				return computedDiff
			}
			if l.spec.KeepBuiltin(cur, builtin, hdr.Version, differs) {
				if !diffEvaluated {
					computedDiff = l.DiffersFromBuiltin(cur, builtin)
				}
				if info, statErr := os.Stat(path); statErr == nil && !info.IsDir() {
					moduleFileCache.mu.Lock()
					if moduleFileCache.entries == nil {
						moduleFileCache.entries = make(map[string]cachedModuleFile, 32)
					} else if len(moduleFileCache.entries) >= 256 {
						clear(moduleFileCache.entries)
					}
					moduleFileCache.entries[cleanPath] = cachedModuleFile{
						size: info.Size(), modTimeNano: info.ModTime().UnixNano(),
						revision: snap.Revision, raw: append([]byte(nil), snap.Content...),
						keptBuiltin: true, hasDiffers: true, differsFromBuiltin: computedDiff,
					}
					moduleFileCache.mu.Unlock()
				}
				return cur, nil
			}
		}
	}
	invalidateModuleFileCache(path)
	doc, err := l.fileStore(path).Replace(context.Background(), builtin)
	if err != nil {
		var zero T
		return zero, err
	}
	return withPathRev(doc.Value, path, doc.Revision), nil
}

func (l *Library[T]) readFileCached(path string) (T, bool, bool, error) {
	var zero T
	cleanPath := filepath.Clean(path)
	if info, statErr := os.Stat(path); statErr == nil && !info.IsDir() {
		moduleFileCache.mu.RLock()
		cached, ok := moduleFileCache.entries[cleanPath]
		moduleFileCache.mu.RUnlock()
		if ok && cached.size == info.Size() && cached.modTimeNano == info.ModTime().UnixNano() {
			if item, decErr := l.decode(cached.raw); decErr == nil {
				return withPathRev(item, path, cached.revision), cached.differsFromBuiltin, cached.hasDiffers, nil
			}
		}
	}
	snap, err := revisionfile.Read(context.Background(), path)
	if err != nil {
		return zero, false, false, err
	}
	if !snap.Exists {
		return zero, false, false, os.ErrNotExist
	}
	item, err := l.decode(snap.Content)
	if err != nil {
		return zero, false, false, err
	}
	if info, statErr := os.Stat(path); statErr == nil && !info.IsDir() {
		moduleFileCache.mu.Lock()
		if moduleFileCache.entries == nil {
			moduleFileCache.entries = make(map[string]cachedModuleFile, 32)
		} else if len(moduleFileCache.entries) >= 256 {
			clear(moduleFileCache.entries)
		}
		moduleFileCache.entries[cleanPath] = cachedModuleFile{
			size: info.Size(), modTimeNano: info.ModTime().UnixNano(),
			revision: snap.Revision, raw: append([]byte(nil), snap.Content...),
		}
		moduleFileCache.mu.Unlock()
	}
	return withPathRev(item, path, snap.Revision), false, false, nil
}

func (l *Library[T]) readFile(path string) (T, error) {
	item, _, _, err := l.readFileCached(path)
	return item, err
}

func (l *Library[T]) decode(data []byte) (T, error) {
	var item T
	if err := json.Unmarshal(data, &item); err != nil {
		return item, fmt.Errorf("parse %s JSON: %w", l.label(), err)
	}
	item = l.spec.Normalize(item)
	if l.spec.AfterDecode != nil {
		item = l.spec.AfterDecode(item)
	}
	return item, l.spec.Validate(item)
}

func (l *Library[T]) fileStore(path string) revisionjson.Store[T] {
	return revisionjson.NewStore(path, revisionjson.Codec[T]{
		Decode: l.decode,
		Encode: func(item T) ([]byte, error) {
			item = l.spec.Normalize(item)
			if err := l.spec.Validate(item); err != nil {
				return nil, err
			}
			m := getMeta(item)
			m.Path, m.Revision, m.Error, m.Invalid, m.Custom = "", "", "", false, false
			setMeta(&item, m)
			data, err := json.MarshalIndent(item, "", "  ")
			return append(data, '\n'), err
		},
	})
}

func withPathRev[T any](item T, path, rev string) T {
	m := getMeta(item)
	m.Path, m.Revision = path, rev
	setMeta(&item, m)
	return item
}

func (l *Library[T]) applyOwnership(item T, builtins map[string]T) T {
	return l.applyOwnershipCached(item, builtins, false, false)
}

func (l *Library[T]) applyOwnershipCached(item T, builtins map[string]T, cachedDiff, hasCachedDiff bool) T {
	m := getMeta(item)
	if b, ok := builtins[m.ID]; !ok {
		m.Custom, m.BuiltinOverridden = true, false
	} else {
		diff := cachedDiff
		if !hasCachedDiff {
			diff = l.DiffersFromBuiltin(item, b)
		}
		m.Custom, m.BuiltinOverridden = false, m.BuiltinOverridden || diff
	}
	setMeta(&item, m)
	return item
}

func (l *Library[T]) builtinIndex() (map[string]T, map[string]int) {
	list := l.spec.Builtins()
	byID, order := make(map[string]T, len(list)), make(map[string]int, len(list))
	for i, b := range list {
		id := getMeta(b).ID
		byID[id], order[id] = b, i
	}
	return byID, order
}

func (l *Library[T]) pathFor(id string) string { return filepath.Join(l.spec.Dir, id+".json") }
func (l *Library[T]) normalizeID(id string) string {
	if l.spec.NormalizeID != nil {
		return l.spec.NormalizeID(id)
	}
	return id
}
func (l *Library[T]) label() string {
	if l.spec.TypeLabel != "" {
		return l.spec.TypeLabel
	}
	return "module"
}
