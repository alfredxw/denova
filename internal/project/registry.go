package project

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/hex"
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
	denovaDir = strings.TrimSpace(denovaDir)
	if canonical, err := canonicalDirectory(denovaDir, false); err == nil {
		denovaDir = canonical
	} else if abs, err := filepath.Abs(denovaDir); err == nil {
		denovaDir = filepath.Clean(abs)
	}
	return &Registry{path: filepath.Join(denovaDir, "projects.json"), denovaDir: denovaDir}
}

func (r *Registry) List(includeArchived bool) ([]Record, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	data, err := r.loadAndPersistLocked(true)
	if err != nil {
		return nil, err
	}
	return orderedRecords(data, includeArchived), nil
}

func (r *Registry) Books() ([]Record, error) {
	records, err := r.List(false)
	if err != nil {
		return nil, err
	}
	books := make([]Record, 0, len(records))
	for _, rec := range records {
		if rec.Type == TypeBook && rec.Status == StatusAvailable {
			books = append(books, rec)
		}
	}
	return books, nil
}

func (r *Registry) Get(id string) (Record, error) {
	if err := ValidateID(id); err != nil {
		return Record{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	data, err := r.loadAndPersistLocked(false)
	if err != nil {
		return Record{}, err
	}
	for _, rec := range data.Projects {
		if rec.ID == id {
			return projectStatus(cloneRecord(rec)), nil
		}
	}
	return Record{}, fmt.Errorf("%w: %s", ErrNotFound, id)
}

func (r *Registry) Resolve(id string, requireAvailable bool) (Record, Layout, error) {
	if r == nil {
		return Record{}, Layout{}, fmt.Errorf("project registry is unavailable")
	}
	id = strings.TrimSpace(id)
	record, err := r.Get(id)
	if err != nil {
		return Record{}, Layout{}, err
	}
	if record.Status == StatusArchived {
		return Record{}, Layout{}, fmt.Errorf("%w: %s", ErrArchived, id)
	}
	if record.Status != StatusAvailable {
		if requireAvailable {
			return Record{}, Layout{}, fmt.Errorf("%w: %s", ErrUnavailable, record.WorkspacePath)
		}
		layout, err := r.Layout(record)
		return record, layout, err
	}
	layout, err := r.EnsureStore(record)
	if err != nil {
		return Record{}, Layout{}, err
	}
	return record, layout, nil
}

func (r *Registry) ResolveByPath(dir string, requireAvailable bool) (Record, Layout, error) {
	if r == nil {
		return Record{}, Layout{}, fmt.Errorf("project registry is unavailable")
	}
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
	r.mu.Lock()
	defer r.mu.Unlock()
	data, err := r.loadAndPersistLocked(false)
	if err != nil {
		return Record{}, false, err
	}
	for _, rec := range data.Projects {
		if samePath(rec.WorkspacePath, canonical) && (includeArchived || rec.ArchivedAt == nil) {
			return projectStatus(cloneRecord(rec)), true, nil
		}
	}
	return Record{}, false, nil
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
	canonical, err := canonicalDirectory(dir, true)
	if err != nil {
		return Record{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	data, _, err := r.loadOrMigrateLocked()
	if err != nil {
		return Record{}, err
	}
	now := time.Now().UTC()
	for i := range data.Projects {
		if !samePath(data.Projects[i].WorkspacePath, canonical) {
			continue
		}
		rec := &data.Projects[i]
		if rec.Type != kind {
			return Record{}, fmt.Errorf("directory is already registered as project type %s", rec.Type)
		}
		if alias := strings.TrimSpace(name); alias != "" {
			rec.Name = alias
		}
		rec.ArchivedAt, rec.UpdatedAt = nil, now
		if err := r.saveLocked(data); err != nil {
			return Record{}, err
		}
		return projectStatus(*rec), nil
	}
	rec, err := r.newRecord(&data, canonical, kind, name, now)
	if err != nil {
		return Record{}, err
	}
	data.Projects = append(data.Projects, rec)
	data.Order = append(data.Order, rec.ID)
	if data.SortMode == "" {
		data.SortMode = SortManual
	}
	if err := r.saveLocked(data); err != nil {
		return Record{}, err
	}
	return projectStatus(rec), nil
}

func (r *Registry) EnsureBook(dir string) (Record, error) {
	canonical, err := canonicalDirectory(dir, true)
	if err != nil {
		return Record{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	data, changed, err := r.loadOrMigrateLocked()
	if err != nil {
		return Record{}, err
	}
	for _, rec := range data.Projects {
		if !samePath(rec.WorkspacePath, canonical) {
			continue
		}
		if rec.ArchivedAt != nil {
			return Record{}, fmt.Errorf("%w: %s", ErrArchived, rec.ID)
		}
		if rec.Type != TypeBook {
			return Record{}, fmt.Errorf("project %s is not a book", rec.ID)
		}
		if changed {
			if err := r.saveLocked(data); err != nil {
				return Record{}, err
			}
		}
		return projectStatus(rec), nil
	}
	rec, err := r.newRecord(&data, canonical, TypeBook, "", time.Now().UTC())
	if err != nil {
		return Record{}, err
	}
	data.Projects = append(data.Projects, rec)
	data.Order = append(data.Order, rec.ID)
	if err := r.saveLocked(data); err != nil {
		return Record{}, err
	}
	return projectStatus(rec), nil
}

func (r *Registry) EnsureAgents(dir string) (Record, error) {
	canonical, err := canonicalDirectory(dir, true)
	if err != nil {
		return Record{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	data, _, err := r.loadOrMigrateLocked()
	if err != nil {
		return Record{}, err
	}
	now := time.Now().UTC()
	for i := range data.Projects {
		rec := &data.Projects[i]
		if rec.ID != AgentsProjectID && rec.Type != TypeAgents && !samePath(rec.WorkspacePath, canonical) {
			continue
		}
		if rec.ID != AgentsProjectID || rec.Type != TypeAgents {
			return Record{}, fmt.Errorf("Agents project identity or directory is already registered")
		}
		if samePath(rec.WorkspacePath, canonical) && rec.Name == "Agents" && rec.ArchivedAt == nil {
			return projectStatus(*rec), nil
		}
		loc, err := r.locationForWorkspace(canonical)
		if err != nil {
			return Record{}, err
		}
		rec.Location, rec.WorkspacePath, rec.Name, rec.ArchivedAt, rec.UpdatedAt = loc, canonical, "Agents", nil, now
		if err := r.saveLocked(data); err != nil {
			return Record{}, err
		}
		return projectStatus(*rec), nil
	}
	loc, err := r.locationForWorkspace(canonical)
	if err != nil {
		return Record{}, err
	}
	rec := Record{
		ID: AgentsProjectID, Type: TypeAgents, Name: "Agents", StoreDirName: agentsStoreDirName,
		Location: loc, WorkspacePath: canonical, Status: StatusAvailable, CreatedAt: now, UpdatedAt: now,
	}
	data.Projects = append(data.Projects, rec)
	data.Order = append(data.Order, rec.ID)
	if err := r.saveLocked(data); err != nil {
		return Record{}, err
	}
	return projectStatus(rec), nil
}

func (r *Registry) TouchBook(dir string) (Record, error) {
	record, err := r.EnsureBook(dir)
	if err != nil {
		return Record{}, err
	}
	return r.updateRecord(record.ID, func(data *registryData, rec *Record, now time.Time) error {
		rec.LastOpenedAt, rec.UpdatedAt = now, now
		data.CurrentBookID = rec.ID
		return nil
	})
}

func (r *Registry) CurrentBookPath() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	data, err := r.loadAndPersistLocked(false)
	if err != nil {
		return ""
	}
	for _, rec := range data.Projects {
		if rec.ID == data.CurrentBookID && rec.Type == TypeBook && rec.ArchivedAt == nil && projectStatus(rec).Status == StatusAvailable {
			return rec.WorkspacePath
		}
	}
	return ""
}

func (r *Registry) Rename(id, name string) (Record, error) {
	name = strings.TrimSpace(name)
	if err := ValidateID(id); err != nil || name == "" {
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

func (r *Registry) Reorder(ids []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	data, _, err := r.loadOrMigrateLocked()
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(data.Projects))
	for _, rec := range data.Projects {
		if rec.ArchivedAt == nil {
			known[rec.ID] = true
		}
	}
	seen, order := make(map[string]bool, len(ids)), make([]string, 0, len(known))
	for _, id := range ids {
		if id = strings.TrimSpace(id); known[id] && !seen[id] {
			seen[id] = true
			order = append(order, id)
		}
	}
	for _, rec := range orderedRecords(data, false) {
		if !seen[rec.ID] {
			order = append(order, rec.ID)
		}
	}
	data.Order, data.SortMode = order, SortManual
	return r.saveLocked(data)
}

func (r *Registry) ReorderBooks(paths []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	data, _, err := r.loadOrMigrateLocked()
	if err != nil {
		return err
	}
	records := orderedRecords(data, false)
	bookByPath := make(map[string]string, len(records))
	for _, rec := range records {
		if rec.Type == TypeBook {
			bookByPath[filepath.Clean(rec.WorkspacePath)] = rec.ID
		}
	}
	bookIDs, seen := make([]string, 0, len(bookByPath)), make(map[string]bool, len(bookByPath))
	for _, p := range paths {
		if canonical, err := canonicalDirectory(p, false); err == nil {
			if id := bookByPath[canonical]; id != "" && !seen[id] {
				seen[id] = true
				bookIDs = append(bookIDs, id)
			}
		}
	}
	for _, rec := range records {
		if rec.Type == TypeBook && !seen[rec.ID] {
			seen[rec.ID] = true
			bookIDs = append(bookIDs, rec.ID)
		}
	}
	order, nextBook := make([]string, 0, len(records)), 0
	for _, rec := range records {
		if rec.Type != TypeBook {
			order = append(order, rec.ID)
		} else {
			order = append(order, bookIDs[nextBook])
			nextBook++
		}
	}
	data.Order, data.SortMode = order, SortManual
	return r.saveLocked(data)
}

func (r *Registry) SortMode() SortMode {
	r.mu.Lock()
	defer r.mu.Unlock()
	data, err := r.loadAndPersistLocked(false)
	if err != nil {
		return SortRecent
	}
	return normalizedSortMode(data.SortMode, len(data.Order) > 0)
}

func (r *Registry) SetSortMode(mode SortMode) error {
	if mode != SortRecent && mode != SortManual {
		return fmt.Errorf("invalid project sort mode %q", mode)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	data, _, err := r.loadOrMigrateLocked()
	if err != nil {
		return err
	}
	if mode == SortManual && len(data.Order) == 0 {
		for _, rec := range orderedRecords(data, false) {
			data.Order = append(data.Order, rec.ID)
		}
	}
	data.SortMode = mode
	return r.saveLocked(data)
}

func (r *Registry) DiscoverBooks() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	data, migrated, err := r.loadOrMigrateLocked()
	if err != nil {
		return err
	}
	discovered, err := r.discoverBooksLocked(&data)
	if err != nil {
		return err
	}
	if migrated || discovered {
		return r.saveLocked(data)
	}
	return nil
}

func (r *Registry) updateRecord(id string, mutate func(*registryData, *Record, time.Time) error) (Record, error) {
	if err := ValidateID(id); err != nil {
		return Record{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	data, _, err := r.loadOrMigrateLocked()
	if err != nil {
		return Record{}, err
	}
	now := time.Now().UTC()
	for i := range data.Projects {
		if data.Projects[i].ID != id {
			continue
		}
		if err := mutate(&data, &data.Projects[i], now); err != nil {
			return Record{}, err
		}
		if data.CurrentBookID == id && data.Projects[i].ArchivedAt != nil {
			data.CurrentBookID = ""
		}
		if err := r.saveLocked(data); err != nil {
			return Record{}, err
		}
		return projectStatus(data.Projects[i]), nil
	}
	return Record{}, fmt.Errorf("%w: %s", ErrNotFound, id)
}

func (r *Registry) loadAndPersistLocked(owned bool) (registryData, error) {
	data, changed, cached, err := r.loadOrMigrateInternalLocked()
	if err != nil {
		return registryData{}, err
	}
	if changed {
		if err := r.saveLocked(data); err != nil {
			return registryData{}, err
		}
	}
	if owned && cached {
		return cloneRegistryData(data), nil
	}
	return data, nil
}

func (r *Registry) loadOrMigrateLocked() (registryData, bool, error) {
	data, changed, cached, err := r.loadOrMigrateInternalLocked()
	if err != nil {
		return registryData{}, false, err
	}
	if cached {
		return cloneRegistryData(data), false, nil
	}
	return data, changed, nil
}

func (r *Registry) loadOrMigrateInternalLocked() (registryData, bool, bool, error) {
	if err := portablepath.CheckPath(r.denovaDir, "projects.json"); err != nil {
		return registryData{}, false, false, fmt.Errorf("inspect Project Registry path: %w", err)
	}
	raw, err := os.ReadFile(r.path)
	if errors.Is(err, os.ErrNotExist) {
		return registryData{Version: registryVersion, SortMode: SortRecent, Projects: []Record{}}, false, false, nil
	}
	if err != nil {
		return registryData{}, false, false, err
	}
	if cached := r.readCache; cached != nil && bytes.Equal(raw, cached.raw) {
		return cached.data, false, true, nil
	}
	var data registryData
	if err := json.Unmarshal(raw, &data); err != nil {
		return registryData{}, false, false, fmt.Errorf("decode project registry: %w", err)
	}
	if data.Version != registryVersion {
		return registryData{}, false, false, fmt.Errorf("project registry version %d does not match supported version %d", data.Version, registryVersion)
	}
	if err := r.normalizeRegistryData(&data); err != nil {
		return registryData{}, false, false, err
	}
	changed, err := r.repairIncompleteBookRegistrations(&data, raw)
	if err != nil {
		return registryData{}, false, false, err
	}
	if !changed {
		r.readCache = &registryReadCache{raw: raw, data: cloneRegistryData(data)}
	}
	return data, changed, false, nil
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
	projects := make([]Record, 0, len(data.Projects))
	for _, rec := range data.Projects {
		if !rec.Type.Valid() {
			return fmt.Errorf("project %s has invalid type %q", rec.ID, rec.Type)
		}
		if err := ValidateID(rec.ID); err != nil || seenIDs[rec.ID] {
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
		if rec.Name = strings.TrimSpace(rec.Name); rec.Name == "" {
			rec.Name = projectLocationBase(rec.Location)
		}
		if rec.CreatedAt.IsZero() {
			rec.CreatedAt = time.Now().UTC()
		}
		if rec.UpdatedAt.IsZero() {
			rec.UpdatedAt = rec.CreatedAt
		}
		seenIDs[rec.ID], seenLocations[key] = true, rec.ID
		projects = append(projects, rec)
	}
	data.Projects = projects
	return validateStoreDirNames(data.Projects)
}

func (r *Registry) discoverBooksLocked(data *registryData) (bool, error) {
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
			rec, err := r.newRecord(data, workspace, TypeBook, entry.Name(), time.Now().UTC())
			if err != nil {
				return false, err
			}
			data.Projects = append(data.Projects, rec)
			data.Order = append(data.Order, rec.ID)
			known[key], changed = true, true
		}
	}
	return changed, nil
}

func (r *Registry) newRecord(data *registryData, dir string, kind Type, name string, now time.Time) (Record, error) {
	loc, err := r.locationForWorkspace(dir)
	if err != nil {
		return Record{}, fmt.Errorf("resolve project location: %w", err)
	}
	if name = strings.TrimSpace(name); name == "" {
		name = projectLocationBase(loc)
	}
	var rawID [16]byte
	if _, err := rand.Read(rawID[:]); err != nil {
		return Record{}, fmt.Errorf("generate project ID: %w", err)
	}
	used, err := r.usedStoreDirNames(data.Projects)
	if err != nil {
		return Record{}, fmt.Errorf("allocate Project Store directory: %w", err)
	}
	workspace, err := r.resolveLocation(loc)
	if err != nil {
		return Record{}, fmt.Errorf("resolve Project content directory: %w", err)
	}
	return Record{
		ID: "project-" + hex.EncodeToString(rawID[:]), Type: kind, Name: name,
		StoreDirName: availableStoreDirName(name, used), Location: loc, WorkspacePath: workspace,
		CreatedAt: now, UpdatedAt: now,
	}, nil
}

func (r *Registry) usedStoreDirNames(projects []Record) (map[string]bool, error) {
	used := map[string]bool{storeDirNameKey(agentsStoreDirName): true}
	for _, rec := range projects {
		if rec.StoreDirName != "" {
			used[storeDirNameKey(rec.StoreDirName)] = true
		}
	}
	if r != nil && strings.TrimSpace(r.denovaDir) != "" {
		entries, err := os.ReadDir(filepath.Join(r.denovaDir, storeDirectoryName))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, entry := range entries {
			used[storeDirNameKey(entry.Name())] = true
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
	data.Projects = slices.Clone(data.Projects)
	for i := range data.Projects {
		data.Projects[i] = cloneRecord(data.Projects[i])
	}
	data.Order = slices.Clone(data.Order)
	return data
}

func orderedRecords(data registryData, includeArchived bool) []Record {
	records := make([]Record, 0, len(data.Projects))
	for _, rec := range data.Projects {
		if includeArchived || rec.ArchivedAt == nil {
			records = append(records, projectStatus(rec))
		}
	}
	rank := map[string]int(nil)
	if normalizedSortMode(data.SortMode, len(data.Order) > 0) == SortManual {
		rank = make(map[string]int, len(data.Order))
		for i, id := range data.Order {
			if _, ok := rank[id]; !ok {
				rank[id] = i
			}
		}
	}
	slices.SortStableFunc(records, func(a, b Record) int {
		if rank != nil {
			la, okA := rank[a.ID]
			lb, okB := rank[b.ID]
			if okA != okB {
				if okA {
					return -1
				}
				return 1
			}
			if okA && la != lb {
				return cmp.Compare(la, lb)
			}
		}
		if !a.LastOpenedAt.Equal(b.LastOpenedAt) {
			return b.LastOpenedAt.Compare(a.LastOpenedAt)
		}
		if c := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return records
}

func projectStatus(rec Record) Record {
	if rec.ArchivedAt != nil {
		rec.Status = StatusArchived
		return rec
	}
	if rec.Location.Kind == LocationExternal && !filepath.IsAbs(rec.WorkspacePath) {
		rec.Status = StatusMissing
		return rec
	}
	if info, err := os.Stat(rec.WorkspacePath); err == nil && info.IsDir() {
		rec.Status = StatusAvailable
	} else {
		rec.Status = StatusMissing
	}
	return rec
}

func canonicalDirectory(dir string, requireExists bool) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return "", fmt.Errorf("project directory is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	if info, err := os.Stat(abs); err == nil {
		if !info.IsDir() {
			return "", fmt.Errorf("project path is not a directory: %s", abs)
		}
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			abs = filepath.Clean(resolved)
		}
	} else if requireExists {
		return "", fmt.Errorf("project directory does not exist: %s", abs)
	}
	return abs, nil
}

func samePath(left, right string) bool {
	left, right = filepath.Clean(left), filepath.Clean(right)
	if left == right {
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
