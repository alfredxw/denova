package project

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"denova/internal/portablepath"
	workspacelayout "denova/internal/workspace"
)

const registryVersion = 5

type registryData struct {
	Version       int      `json:"version"`
	CurrentBookID string   `json:"current_book_id,omitempty"`
	SortMode      SortMode `json:"sort_mode,omitempty"`
	Order         []string `json:"order,omitempty"`
	Projects      []Record `json:"projects"`
}

type registryReadCache struct {
	raw  []byte
	data registryData
}

// Registry is the sole authority for Project identity, aliases, and order.
type Registry struct {
	mu             sync.Mutex
	storeMu        sync.Mutex
	path           string
	denovaDir      string
	readCache      *registryReadCache
	preparedStores map[string]preparedProjectStore
}

func NewRegistry(denovaDir string) *Registry {
	if denovaDir = strings.TrimSpace(denovaDir); denovaDir != "" {
		if canonical, err := workspacelayout.CanonicalPath(denovaDir); err == nil {
			denovaDir = canonical
		}
	}
	return &Registry{path: filepath.Join(denovaDir, "projects.json"), denovaDir: denovaDir}
}

func (r *Registry) read(fn func(registryData) error) error {
	if r == nil {
		return fmt.Errorf("project registry is unavailable")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	data, changed, err := r.loadLocked(false)
	if err != nil {
		return err
	}
	if changed {
		if err := r.saveLocked(data); err != nil {
			return err
		}
	}
	return fn(data)
}

func (r *Registry) write(fn func(*registryData, time.Time) (bool, error)) error {
	if r == nil {
		return fmt.Errorf("project registry is unavailable")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	data, migrated, err := r.loadLocked(true)
	if err != nil {
		return err
	}
	save, err := fn(&data, time.Now().UTC())
	if err != nil {
		return err
	}
	if save || migrated {
		return r.saveLocked(data)
	}
	return nil
}

func (r *Registry) List(includeArchived bool) ([]Record, error) {
	var records []Record
	err := r.read(func(data registryData) error { records = orderedRecords(data, includeArchived); return nil })
	return records, err
}

func (r *Registry) Books() ([]Record, error) {
	records, err := r.List(false)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(records, func(rec Record) bool { return rec.Type != TypeBook || rec.Status != StatusAvailable }), nil
}

func (r *Registry) Get(id string) (Record, error) {
	if err := ValidateID(id); err != nil {
		return Record{}, err
	}
	var out Record
	err := r.read(func(data registryData) error {
		if i := slices.IndexFunc(data.Projects, func(rec Record) bool { return rec.ID == id }); i >= 0 {
			out = projectStatus(cloneRecord(data.Projects[i]))
			return nil
		}
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	})
	return out, err
}

func (r *Registry) Resolve(id string, requireAvailable bool) (Record, Layout, error) {
	record, err := r.Get(strings.TrimSpace(id))
	if err != nil {
		return Record{}, Layout{}, err
	}
	if record.Status == StatusArchived {
		return Record{}, Layout{}, fmt.Errorf("%w: %s", ErrArchived, record.ID)
	}
	if record.Status != StatusAvailable {
		if requireAvailable {
			return Record{}, Layout{}, fmt.Errorf("%w: %s", ErrUnavailable, record.WorkspacePath)
		}
		layout, err := r.Layout(record)
		return record, layout, err
	}
	layout, err := r.EnsureStore(record)
	return record, layout, err
}

func (r *Registry) ResolveByPath(dir string, requireAvailable bool) (Record, Layout, error) {
	record, found, err := r.FindByPath(dir, false)
	if err != nil {
		return Record{}, Layout{}, err
	}
	if !found {
		return Record{}, Layout{}, fmt.Errorf("directory is not a registered project")
	}
	return r.Resolve(record.ID, requireAvailable)
}

func (r *Registry) FindByPath(dir string, includeArchived bool) (Record, bool, error) {
	canonical, err := canonicalDirectory(dir, false)
	if err != nil {
		return Record{}, false, err
	}
	var out Record
	var found bool
	err = r.read(func(data registryData) error {
		for _, rec := range data.Projects {
			if samePath(rec.WorkspacePath, canonical) && (includeArchived || rec.ArchivedAt == nil) {
				out, found = projectStatus(cloneRecord(rec)), true
				return nil
			}
		}
		return nil
	})
	return out, found, err
}

func (r *Registry) CreateDirectory(request CreateDirectoryRequest) (Record, error) {
	name, err := portablepath.NormalizeComponent(request.Name)
	if err != nil {
		return Record{}, err
	}
	parent := request.ParentDirectory
	if parent == "" {
		parent = filepath.Join(r.denovaDir, ContentDirectoryName)
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return Record{}, err
		}
	} else if !filepath.IsAbs(parent) {
		return Record{}, fmt.Errorf("project parent must be an absolute directory")
	}
	if err := portablepath.CheckNoCollision(parent, name); err != nil {
		return Record{}, err
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return Record{}, err
	}
	defer root.Close()
	if err := root.Mkdir(name, 0o700); err != nil {
		return Record{}, err
	}
	dir := filepath.Join(parent, name)
	record, err := r.Add(dir, TypeGeneral, name)
	if err != nil {
		if cleanupErr := root.Remove(name); cleanupErr != nil {
			slog.Warn("project_directory_cleanup_failed", "path", dir, "error", cleanupErr)
		}
		return Record{}, err
	}
	if _, err := r.EnsureStore(record); err != nil {
		return record, err
	}
	slog.Info("project_directory_created", "project", record.ID, "location", record.Location.Path)
	return record, nil
}

func (r *Registry) Add(dir string, kind Type, name string) (Record, error) {
	if !kind.Valid() {
		return Record{}, fmt.Errorf("invalid project type %q", kind)
	}
	return r.registerDir(dir, kind, name, true)
}

func (r *Registry) EnsureBook(dir string) (Record, error) {
	return r.registerDir(dir, TypeBook, "", false)
}

func (r *Registry) registerDir(dir string, kind Type, name string, unarchive bool) (Record, error) {
	canonical, err := canonicalDirectory(dir, true)
	if err != nil {
		return Record{}, err
	}
	var out Record
	err = r.write(func(data *registryData, now time.Time) (bool, error) {
		for i := range data.Projects {
			rec := &data.Projects[i]
			if !samePath(rec.WorkspacePath, canonical) {
				continue
			}
			if !unarchive {
				if rec.ArchivedAt != nil {
					return false, fmt.Errorf("%w: %s", ErrArchived, rec.ID)
				}
				if rec.Type != kind {
					return false, fmt.Errorf("project %s is not a book", rec.ID)
				}
				out = projectStatus(*rec)
				return false, nil
			}
			if rec.Type != kind {
				return false, fmt.Errorf("directory is already registered as project type %s", rec.Type)
			}
			if alias := strings.TrimSpace(name); alias != "" {
				rec.Name = alias
			}
			rec.ArchivedAt, rec.UpdatedAt = nil, now
			out = projectStatus(*rec)
			return true, nil
		}
		loc, err := r.locationForWorkspace(canonical)
		if err != nil {
			return false, fmt.Errorf("resolve project location: %w", err)
		}
		rec, err := r.newRecord(data, loc, kind, name, now)
		if err != nil {
			return false, err
		}
		data.Projects, data.Order = append(data.Projects, rec), append(data.Order, rec.ID)
		if unarchive && data.SortMode == "" {
			data.SortMode = SortManual
		}
		out = projectStatus(rec)
		return true, nil
	})
	return out, err
}

func (r *Registry) EnsureAgents(dir string) (Record, error) {
	canonical, err := canonicalDirectory(dir, true)
	if err != nil {
		return Record{}, err
	}
	var out Record
	err = r.write(func(data *registryData, now time.Time) (bool, error) {
		for i := range data.Projects {
			rec := &data.Projects[i]
			if rec.ID != AgentsProjectID && rec.Type != TypeAgents && !samePath(rec.WorkspacePath, canonical) {
				continue
			}
			if rec.ID != AgentsProjectID || rec.Type != TypeAgents {
				return false, fmt.Errorf("Agents project identity or directory is already registered")
			}
			if samePath(rec.WorkspacePath, canonical) && rec.Name == "Agents" && rec.ArchivedAt == nil {
				out = projectStatus(*rec)
				return false, nil
			}
			loc, err := r.locationForWorkspace(canonical)
			if err != nil {
				return false, err
			}
			rec.Location, rec.WorkspacePath, rec.Name, rec.ArchivedAt, rec.UpdatedAt = loc, canonical, "Agents", nil, now
			out = projectStatus(*rec)
			return true, nil
		}
		loc, err := r.locationForWorkspace(canonical)
		if err != nil {
			return false, err
		}
		rec := Record{
			ID: AgentsProjectID, Type: TypeAgents, Name: "Agents", StoreDirName: agentsStoreDirName,
			Location: loc, WorkspacePath: canonical, Status: StatusAvailable, CreatedAt: now, UpdatedAt: now,
		}
		data.Projects, data.Order = append(data.Projects, rec), append(data.Order, rec.ID)
		out = projectStatus(rec)
		return true, nil
	})
	return out, err
}

func (r *Registry) TouchBook(dir string) (Record, error) {
	record, err := r.EnsureBook(dir)
	if err != nil {
		return Record{}, err
	}
	return r.updateRecord(record.ID, func(data *registryData, rec *Record, now time.Time) error {
		rec.LastOpenedAt, rec.UpdatedAt, data.CurrentBookID = now, now, rec.ID
		return nil
	})
}

func (r *Registry) CurrentBookPath() string {
	var out string
	_ = r.read(func(data registryData) error {
		for _, rec := range data.Projects {
			if rec.ID == data.CurrentBookID && rec.Type == TypeBook && rec.ArchivedAt == nil && projectStatus(rec).Status == StatusAvailable {
				out = rec.WorkspacePath
				return nil
			}
		}
		return nil
	})
	return out
}

func (r *Registry) Rename(id, name string) (Record, error) {
	if name = strings.TrimSpace(name); ValidateID(id) != nil || name == "" {
		return Record{}, fmt.Errorf("project ID and name are required")
	}
	return r.updateRecord(id, func(_ *registryData, rec *Record, now time.Time) error {
		if rec.Type == TypeAgents {
			return errors.New("the Agents project name is managed by Denova")
		}
		rec.Name, rec.UpdatedAt = name, now
		return nil
	})
}

func (r *Registry) Archive(id string) (Record, error) {
	return r.updateRecord(id, func(_ *registryData, rec *Record, now time.Time) error {
		if rec.Type == TypeAgents {
			return errors.New("the Agents project cannot be archived")
		}
		if rec.ArchivedAt == nil {
			rec.ArchivedAt, rec.UpdatedAt = &now, now
		}
		return nil
	})
}

func (r *Registry) Relink(id, dir string) (Record, error) {
	canonical, err := canonicalDirectory(dir, true)
	if err != nil {
		return Record{}, err
	}
	loc, err := r.locationForWorkspace(canonical)
	if err != nil {
		return Record{}, err
	}
	return r.updateRecord(id, func(data *registryData, rec *Record, now time.Time) error {
		for _, other := range data.Projects {
			if other.ID != id && samePath(other.WorkspacePath, canonical) {
				return fmt.Errorf("directory is already registered by project %s", other.ID)
			}
		}
		if rec.Type == TypeAgents {
			return errors.New("the Agents project directory is managed by Denova")
		}
		rec.Location, rec.WorkspacePath, rec.ArchivedAt, rec.UpdatedAt = loc, canonical, nil, now
		return nil
	})
}

func dedupOrder(preferred, fallback []string) []string {
	allowed := make(map[string]bool, len(fallback))
	for _, id := range fallback {
		allowed[id] = true
	}
	seen, order := make(map[string]bool, len(fallback)), make([]string, 0, len(fallback))
	for _, id := range preferred {
		if id = strings.TrimSpace(id); allowed[id] && !seen[id] {
			seen[id], order = true, append(order, id)
		}
	}
	for _, id := range fallback {
		if !seen[id] {
			order = append(order, id)
		}
	}
	return order
}

func (r *Registry) Reorder(ids []string) error {
	return r.write(func(data *registryData, _ time.Time) (bool, error) {
		records := orderedRecords(*data, false)
		fallback := make([]string, len(records))
		for i, rec := range records {
			fallback[i] = rec.ID
		}
		data.Order, data.SortMode = dedupOrder(ids, fallback), SortManual
		return true, nil
	})
}

func (r *Registry) ReorderBooks(paths []string) error {
	return r.write(func(data *registryData, _ time.Time) (bool, error) {
		records := orderedRecords(*data, false)
		bookByPath, fallbackBooks := make(map[string]string, len(records)), make([]string, 0, len(records))
		for _, rec := range records {
			if rec.Type == TypeBook {
				bookByPath[filepath.Clean(rec.WorkspacePath)], fallbackBooks = rec.ID, append(fallbackBooks, rec.ID)
			}
		}
		preferred := make([]string, 0, len(paths))
		for _, p := range paths {
			if canonical, err := canonicalDirectory(p, false); err == nil && bookByPath[canonical] != "" {
				preferred = append(preferred, bookByPath[canonical])
			}
		}
		bookIDs := dedupOrder(preferred, fallbackBooks)
		order, nextBook := make([]string, 0, len(records)), 0
		for _, rec := range records {
			if rec.Type == TypeBook {
				order, nextBook = append(order, bookIDs[nextBook]), nextBook+1
			} else {
				order = append(order, rec.ID)
			}
		}
		data.Order, data.SortMode = order, SortManual
		return true, nil
	})
}

func (r *Registry) SortMode() SortMode {
	mode := SortRecent
	_ = r.read(func(data registryData) error {
		mode = normalizedSortMode(data.SortMode, len(data.Order) > 0)
		return nil
	})
	return mode
}

func (r *Registry) SetSortMode(mode SortMode) error {
	if mode != SortRecent && mode != SortManual {
		return fmt.Errorf("invalid project sort mode %q", mode)
	}
	return r.write(func(data *registryData, _ time.Time) (bool, error) {
		if mode == SortManual && len(data.Order) == 0 {
			for _, rec := range orderedRecords(*data, false) {
				data.Order = append(data.Order, rec.ID)
			}
		}
		data.SortMode = mode
		return true, nil
	})
}

func (r *Registry) DiscoverBooks() error {
	return r.write(func(data *registryData, now time.Time) (bool, error) {
		if strings.TrimSpace(r.denovaDir) == "" {
			return false, nil
		}
		root, err := filepath.Abs(r.denovaDir)
		if err != nil {
			return false, err
		}
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		known := make(map[string]bool, len(data.Projects))
		for _, rec := range data.Projects {
			key, err := projectLocationKey(rec.Location)
			if err != nil {
				return false, err
			}
			known[key] = true
		}
		changed := false
		for idx, parent := range []string{filepath.Join(root, ContentDirectoryName), root} {
			entries, err := os.ReadDir(parent)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return false, err
			}
			for _, entry := range entries {
				if !entry.IsDir() || (idx == 1 && isUserDataDirectory(entry.Name())) {
					continue
				}
				workspace, err := canonicalDirectory(filepath.Join(parent, entry.Name()), true)
				if err != nil || !isBookWorkspace(workspace) {
					continue
				}
				loc, err := r.locationForWorkspace(workspace)
				if err != nil {
					return false, err
				}
				key, err := projectLocationKey(loc)
				if err != nil {
					return false, err
				}
				if known[key] {
					continue
				}
				rec, err := r.newRecord(data, loc, TypeBook, entry.Name(), now)
				if err != nil {
					return false, err
				}
				data.Projects, data.Order, known[key], changed = append(data.Projects, rec), append(data.Order, rec.ID), true, true
			}
		}
		return changed, nil
	})
}

func (r *Registry) updateRecord(id string, mutate func(*registryData, *Record, time.Time) error) (Record, error) {
	if err := ValidateID(id); err != nil {
		return Record{}, err
	}
	var out Record
	err := r.write(func(data *registryData, now time.Time) (bool, error) {
		i := slices.IndexFunc(data.Projects, func(rec Record) bool { return rec.ID == id })
		if i < 0 {
			return false, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		if err := mutate(data, &data.Projects[i], now); err != nil {
			return false, err
		}
		if data.CurrentBookID == id && data.Projects[i].ArchivedAt != nil {
			data.CurrentBookID = ""
		}
		out = projectStatus(data.Projects[i])
		return true, nil
	})
	return out, err
}

func (r *Registry) loadLocked(owned bool) (registryData, bool, error) {
	if cached := r.readCache; cached != nil {
		if raw, err := os.ReadFile(r.path); err == nil && bytes.Equal(raw, cached.raw) {
			if owned {
				return cloneRegistryData(cached.data), false, nil
			}
			return cached.data, false, nil
		}
	}
	if err := portablepath.CheckPath(r.denovaDir, "projects.json"); err != nil {
		return registryData{}, false, fmt.Errorf("inspect Project Registry path: %w", err)
	}
	raw, err := os.ReadFile(r.path)
	if errors.Is(err, os.ErrNotExist) {
		r.readCache = nil
		return registryData{Version: registryVersion, SortMode: SortRecent, Projects: []Record{}}, false, nil
	}
	if err != nil {
		return registryData{}, false, err
	}
	if cached := r.readCache; cached != nil && bytes.Equal(raw, cached.raw) {
		if owned {
			return cloneRegistryData(cached.data), false, nil
		}
		return cached.data, false, nil
	}
	var data registryData
	if err := json.Unmarshal(raw, &data); err != nil {
		return registryData{}, false, fmt.Errorf("decode project registry: %w", err)
	}
	if data.Version != registryVersion {
		return registryData{}, false, fmt.Errorf("project registry version %d does not match supported version %d", data.Version, registryVersion)
	}
	if err := r.normalizeRegistryData(&data); err != nil {
		return registryData{}, false, err
	}
	changed, err := r.repairIncompleteBookRegistrations(&data, raw)
	if err != nil {
		return registryData{}, false, err
	}
	if !changed {
		r.readCache = &registryReadCache{raw: raw, data: cloneRegistryData(data)}
	}
	return data, changed, nil
}

func (r *Registry) saveLocked(data registryData) error {
	if err := r.normalizeRegistryData(&data); err != nil {
		return err
	}
	persisted := data
	persisted.Projects = slices.Clone(data.Projects)
	for i := range persisted.Projects {
		persisted.Projects[i].WorkspacePath, persisted.Projects[i].Status = "", ""
	}
	raw, err := json.MarshalIndent(persisted, "", "  ")
	if err != nil {
		return err
	}
	payload := append(raw, '\n')
	if err := writeFileAtomic(r.path, payload, 0o600); err != nil {
		return err
	}
	r.readCache = &registryReadCache{raw: payload, data: cloneRegistryData(data)}
	return nil
}

func (r *Registry) normalizeRegistryData(data *registryData) error {
	data.Version = registryVersion
	data.SortMode = normalizedSortMode(data.SortMode, len(data.Order) > 0)
	seenIDs, seenLocations := make(map[string]bool, len(data.Projects)), make(map[string]string, len(data.Projects))
	for i := range data.Projects {
		rec := &data.Projects[i]
		if !rec.Type.Valid() {
			return fmt.Errorf("project %s has invalid type %q", rec.ID, rec.Type)
		}
		if ValidateID(rec.ID) != nil || seenIDs[rec.ID] {
			return fmt.Errorf("invalid or duplicate project ID %q", rec.ID)
		}
		key, err := projectLocationKey(rec.Location)
		if err != nil {
			return fmt.Errorf("project %s: %w", rec.ID, err)
		}
		if existing := seenLocations[key]; existing != "" {
			return fmt.Errorf("projects %s and %s share one content location", existing, rec.ID)
		}
		workspace, err := r.resolveLocation(rec.Location)
		if err != nil {
			return fmt.Errorf("project %s: %w", rec.ID, err)
		}
		rec.WorkspacePath, rec.Status = workspace, ""
		rec.Name = cmp.Or(strings.TrimSpace(rec.Name), projectLocationBase(rec.Location))
		if rec.CreatedAt.IsZero() {
			rec.CreatedAt = time.Now().UTC()
		}
		if rec.UpdatedAt.IsZero() {
			rec.UpdatedAt = rec.CreatedAt
		}
		seenIDs[rec.ID], seenLocations[key] = true, rec.ID
	}
	return validateStoreDirNames(data.Projects)
}

func (r *Registry) newRecord(data *registryData, loc ProjectLocation, kind Type, name string, now time.Time) (Record, error) {
	name = cmp.Or(strings.TrimSpace(name), projectLocationBase(loc))
	used, err := r.usedStoreDirNames(data.Projects)
	if err != nil {
		return Record{}, fmt.Errorf("allocate Project Store directory: %w", err)
	}
	workspace, err := r.resolveLocation(loc)
	if err != nil {
		return Record{}, fmt.Errorf("resolve Project content directory: %w", err)
	}
	return Record{
		ID: "project-" + rand.Text(), Type: kind, Name: name,
		StoreDirName: availableStoreDirName(name, used), Location: loc, WorkspacePath: workspace,
		CreatedAt: now, UpdatedAt: now,
	}, nil
}

func (r *Registry) usedStoreDirNames(projects []Record) (map[string]bool, error) {
	used := map[string]bool{portablepath.FoldKey(agentsStoreDirName): true}
	for _, rec := range projects {
		if rec.StoreDirName != "" {
			used[portablepath.FoldKey(rec.StoreDirName)] = true
		}
	}
	if r != nil && strings.TrimSpace(r.denovaDir) != "" {
		entries, err := os.ReadDir(filepath.Join(r.denovaDir, storeDirectoryName))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, entry := range entries {
			used[portablepath.FoldKey(entry.Name())] = true
		}
	}
	return used, nil
}

func (r *Registry) locationForWorkspace(workspace string) (ProjectLocation, error) {
	workspace, err := canonicalDirectory(workspace, false)
	if err != nil {
		return ProjectLocation{}, err
	}
	root, err := canonicalDirectory(r.denovaDir, false)
	if err != nil {
		return ProjectLocation{}, err
	}
	if rel, err := filepath.Rel(root, workspace); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		managed, err := normalizeManagedLocationPath(filepath.ToSlash(rel))
		if err != nil {
			return ProjectLocation{}, err
		}
		return ProjectLocation{Kind: LocationManaged, Path: managed}, nil
	}
	return ProjectLocation{Kind: LocationExternal, Path: workspace}, nil
}

func (r *Registry) resolveLocation(loc ProjectLocation) (string, error) {
	switch loc.Kind {
	case LocationManaged:
		rel, err := normalizeManagedLocationPath(loc.Path)
		if err != nil {
			return "", err
		}
		root, err := filepath.Abs(r.denovaDir)
		if err != nil {
			return "", err
		}
		return filepath.Clean(filepath.Join(root, filepath.FromSlash(rel))), nil
	case LocationExternal:
		ext := strings.TrimSpace(loc.Path)
		if ext == "" {
			return "", fmt.Errorf("external Project location is required")
		}
		if !filepath.IsAbs(ext) {
			return ext, nil
		}
		return filepath.Clean(ext), nil
	default:
		return "", fmt.Errorf("invalid Project location kind %q", loc.Kind)
	}
}

func cloneRecord(rec Record) Record {
	if rec.ArchivedAt != nil {
		v := *rec.ArchivedAt
		rec.ArchivedAt = &v
	}
	return rec
}

func cloneRegistryData(data registryData) registryData {
	data.Projects, data.Order = slices.Clone(data.Projects), slices.Clone(data.Order)
	for i := range data.Projects {
		data.Projects[i] = cloneRecord(data.Projects[i])
	}
	return data
}

func orderedRecords(data registryData, includeArchived bool) []Record {
	records := make([]Record, 0, len(data.Projects))
	for _, rec := range data.Projects {
		if includeArchived || rec.ArchivedAt == nil {
			records = append(records, projectStatus(cloneRecord(rec)))
		}
	}
	var rank map[string]int
	if normalizedSortMode(data.SortMode, len(data.Order) > 0) == SortManual {
		rank = make(map[string]int, len(data.Order))
		for i, id := range data.Order {
			if _, ok := rank[id]; !ok {
				rank[id] = i
			}
		}
	}
	rankOf := func(id string) int {
		if i, ok := rank[id]; ok {
			return i
		}
		return len(rank)
	}
	slices.SortStableFunc(records, func(a, b Record) int {
		if rank != nil {
			if c := cmp.Compare(rankOf(a.ID), rankOf(b.ID)); c != 0 {
				return c
			}
		}
		return cmp.Or(b.LastOpenedAt.Compare(a.LastOpenedAt), cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ID, b.ID))
	})
	return records
}

func projectStatus(rec Record) Record {
	if rec.ArchivedAt != nil {
		rec.Status = StatusArchived
	} else if rec.Location.Kind == LocationExternal && !filepath.IsAbs(rec.WorkspacePath) {
		rec.Status = StatusMissing
	} else if info, err := os.Stat(rec.WorkspacePath); err == nil && info.IsDir() {
		rec.Status = StatusAvailable
	} else {
		rec.Status = StatusMissing
	}
	return rec
}

func canonicalDirectory(dir string, requireExists bool) (string, error) {
	if dir = strings.TrimSpace(dir); dir == "" {
		return "", fmt.Errorf("project directory is required")
	}
	abs, err := workspacelayout.CanonicalPath(dir)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(abs); err == nil {
		if !info.IsDir() {
			return "", fmt.Errorf("project path is not a directory: %s", abs)
		}
	} else if requireExists {
		return "", fmt.Errorf("project directory does not exist: %s", abs)
	}
	return abs, nil
}

func samePath(left, right string) bool {
	if left, right = filepath.Clean(left), filepath.Clean(right); left == right {
		return true
	}
	cl, lErr := filepath.EvalSymlinks(left)
	cr, rErr := filepath.EvalSymlinks(right)
	return lErr == nil && rErr == nil && filepath.Clean(cl) == filepath.Clean(cr)
}

func normalizedSortMode(mode SortMode, hasOrder bool) SortMode {
	if mode == SortRecent || mode == SortManual {
		return mode
	}
	if hasOrder {
		return SortManual
	}
	return SortRecent
}

func isUserDataDirectory(name string) bool {
	switch name {
	case "book_meta", "styles", ContentDirectoryName, storeDirectoryName, legacyProjectStateDirName, "automations":
		return true
	default:
		return strings.HasPrefix(name, ".")
	}
}
