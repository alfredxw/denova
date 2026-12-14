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
	GetMeta                   func(T) Meta
	SetMeta                   func(*T, Meta)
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

func New[T any](spec Spec[T]) *Library[T] { return &Library[T]{spec: spec} }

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
		item, readErr := l.readFile(file)
		if readErr != nil {
			id := strings.TrimSuffix(filepath.Base(file), ".json")
			_, isBuiltin := builtins[id]
			var invalid T
			l.spec.SetMeta(&invalid, Meta{ID: id, Path: file, Invalid: true, Error: readErr.Error(), Custom: !isBuiltin})
			items = append(items, invalid)
			continue
		}
		items = append(items, l.applyOwnership(item, builtins))
	}
	sort.Slice(items, func(i, j int) bool {
		if l.spec.Less != nil {
			return l.spec.Less(items[i], items[j], order)
		}
		mi, mj := l.spec.GetMeta(items[i]), l.spec.GetMeta(items[j])
		if mi.Custom != mj.Custom {
			return !mi.Custom
		}
		if !mi.Custom {
			if oi, oj := order[mi.ID], order[mj.ID]; oi != oj {
				return oi < oj
			}
		}
		return mi.ID < mj.ID
	})
	return items, nil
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
	item, err := l.readFile(l.pathFor(id))
	if err != nil {
		return zero, err
	}
	return l.applyOwnership(item, builtins), nil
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
	m := l.spec.GetMeta(item)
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
	l.spec.SetMeta(&item, m)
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
	return l.applyOwnership(l.withPathRev(doc.Value, path, doc.Revision), builtins), nil
}

func (l *Library[T]) Update(id string, item T, baseRevision string) (T, error) {
	var zero T
	if err := l.ensureBuiltins(); err != nil {
		return zero, err
	}
	id = l.normalizeID(id)
	if err := l.spec.ValidateID(id); err != nil {
		return zero, err
	}
	if l.spec.ValidateWrite != nil {
		if err := l.spec.ValidateWrite(item); err != nil {
			return zero, err
		}
	}
	m := l.spec.GetMeta(item)
	m.ID = id
	l.spec.SetMeta(&item, m)
	item = l.spec.Normalize(item)
	m = l.spec.GetMeta(item)
	m.ID = id
	l.spec.SetMeta(&item, m)
	if err := l.spec.Validate(item); err != nil {
		return zero, err
	}
	builtins, _ := l.builtinIndex()
	_, isBuiltin := builtins[id]
	path := l.pathFor(id)
	doc, err := l.fileStore(path).Update(context.Background(), baseRevision, func(current T) (T, error) {
		now, cm, nm := time.Now().UTC().Format(time.RFC3339Nano), l.spec.GetMeta(current), l.spec.GetMeta(item)
		if cm.CreatedAt != "" {
			nm.CreatedAt = cm.CreatedAt
		} else if nm.CreatedAt == "" {
			nm.CreatedAt = now
		}
		nm.UpdatedAt, nm.BuiltinOverridden = now, isBuiltin
		l.spec.SetMeta(&item, nm)
		return item, l.spec.Validate(item)
	})
	if err != nil {
		if l.spec.RevisionConflictErr != nil && (errors.Is(err, revisionfile.ErrRevisionConflict) || errors.Is(err, revisionjson.ErrRevisionRequired)) {
			return zero, fmt.Errorf("%w: %v", l.spec.RevisionConflictErr, err)
		}
		return zero, err
	}
	return l.applyOwnership(l.withPathRev(doc.Value, path, doc.Revision), builtins), nil
}

func (l *Library[T]) Delete(id string) error {
	id = l.normalizeID(id)
	if err := l.spec.ValidateID(id); err != nil {
		return err
	}
	if builtin, ok := l.builtinIndexMap()[id]; ok {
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
		l.spec.SetMeta(&v, Meta{ID: l.spec.GetMeta(v).ID})
		return v
	}
	return !reflect.DeepEqual(comparable(item), comparable(builtin))
}

func (l *Library[T]) ensureBuiltins() error {
	if err := os.MkdirAll(l.spec.Dir, 0o755); err != nil {
		return err
	}
	for _, b := range l.spec.Builtins() {
		if _, err := l.ensureOneBuiltin(l.spec.GetMeta(b).ID, b); err != nil {
			return err
		}
	}
	return nil
}

func (l *Library[T]) ensureOneBuiltin(id string, builtin T) (T, error) {
	path := l.pathFor(id)
	if snap, err := revisionfile.Read(context.Background(), path); err == nil && snap.Exists {
		var hdr struct{ Version int `json:"version"` }
		_ = json.Unmarshal(snap.Content, &hdr)
		if cur, err := l.decode(snap.Content); err == nil {
			cur = l.withPathRev(cur, path, snap.Revision)
			if l.spec.KeepBuiltin(cur, builtin, hdr.Version, func() bool { return l.DiffersFromBuiltin(cur, builtin) }) {
				return cur, nil
			}
		}
	}
	doc, err := l.fileStore(path).Replace(context.Background(), builtin)
	if err != nil {
		var zero T
		return zero, err
	}
	return l.withPathRev(doc.Value, path, doc.Revision), nil
}

func (l *Library[T]) readFile(path string) (T, error) {
	var zero T
	doc, err := l.fileStore(path).Read(context.Background())
	if err != nil {
		return zero, err
	}
	return l.withPathRev(doc.Value, path, doc.Revision), nil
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
			m := l.spec.GetMeta(item)
			m.Path, m.Revision, m.Error, m.Invalid, m.Custom = "", "", "", false, false
			l.spec.SetMeta(&item, m)
			data, err := json.MarshalIndent(item, "", "  ")
			return append(data, '\n'), err
		},
	})
}

func (l *Library[T]) withPathRev(item T, path, rev string) T {
	m := l.spec.GetMeta(item)
	m.Path, m.Revision = path, rev
	l.spec.SetMeta(&item, m)
	return item
}

func (l *Library[T]) applyOwnership(item T, builtins map[string]T) T {
	m := l.spec.GetMeta(item)
	if b, ok := builtins[m.ID]; !ok {
		m.Custom, m.BuiltinOverridden = true, false
	} else {
		m.Custom, m.BuiltinOverridden = false, m.BuiltinOverridden || l.DiffersFromBuiltin(item, b)
	}
	l.spec.SetMeta(&item, m)
	return item
}

func (l *Library[T]) builtinIndex() (map[string]T, map[string]int) {
	list := l.spec.Builtins()
	byID, order := make(map[string]T, len(list)), make(map[string]int, len(list))
	for i, b := range list {
		id := l.spec.GetMeta(b).ID
		byID[id], order[id] = b, i
	}
	return byID, order
}

func (l *Library[T]) builtinIndexMap() map[string]T { m, _ := l.builtinIndex(); return m }
func (l *Library[T]) pathFor(id string) string      { return filepath.Join(l.spec.Dir, id+".json") }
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
