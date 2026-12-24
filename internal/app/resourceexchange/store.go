package resourceexchange

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"denova/config"
	"denova/internal/assetstore"
	"denova/internal/book/lore"
	"denova/internal/hostruntime"
	"denova/internal/localfs"
	"denova/internal/platform"
	"denova/internal/portablepath"
	"denova/internal/project"
	"denova/internal/revisionfile"
	"github.com/google/uuid"
)

type FileTarget struct {
	ProjectID string `json:"project_id,omitempty"`
	Path      string `json:"path"`
}

type fileChange struct {
	Target   FileTarget `json:"target"`
	Expected string     `json:"expected"`
	After    []byte     `json:"after"`
	Delete   bool       `json:"delete,omitempty"`
}

type backupManifest struct {
	Backup
	InstallationID string            `json:"installation_id,omitempty"`
	Entries        []backupFileEntry `json:"entries"`
}

type backupFileEntry struct {
	Target      FileTarget `json:"target"`
	Expected    string     `json:"expected"`
	AfterRev    string     `json:"after_rev"`
	Existed     bool       `json:"existed"`
	ArchivePath string     `json:"archive_path,omitempty"`
}

var (
	resourceID     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	repositoryPath = regexp.MustCompile(`^/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
)

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func sameRemoteSource(a, b Source) bool {
	return a.Kind == b.Kind && a.URL == b.URL && a.Ref == b.Ref && a.Path == b.Path
}

func extKind(kind string) platform.Kind { return platform.Kind(strings.TrimPrefix(kind, "extension.")) }

func toGitHubSource(s Source) platform.GitHubSource {
	return platform.GitHubSource{URL: s.URL, Ref: s.Ref, Path: s.Path, Commit: s.Commit}
}

func previewFile(dir, rel string) string {
	return filepath.Join(dir, "files", filepath.FromSlash(rel))
}

func findBy[T any](items []T, pred func(T) bool) (T, bool) {
	if i := slices.IndexFunc(items, pred); i >= 0 {
		return items[i], true
	}
	var zero T
	return zero, false
}

func fromJSON[T any](raw []byte) (T, error) {
	var v T
	return v, json.Unmarshal(raw, &v)
}

func readJSONFile[T any](file string) (T, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		var zero T
		return zero, err
	}
	return fromJSON[T](raw)
}

func editJSONObject(raw []byte, edit func(map[string]json.RawMessage) error) ([]byte, error) {
	body, err := fromJSON[map[string]json.RawMessage](raw)
	if err != nil {
		return nil, err
	}
	if err := edit(body); err != nil {
		return nil, err
	}
	return json.MarshalIndent(body, "", "  ")
}

func decode(raw []byte, value any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("expected one JSON value")
	}
	return nil
}

func writeJSONFile(ctx context.Context, file, expected string, v any) (revisionfile.Result, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return revisionfile.Result{}, err
	}
	return revisionfile.ReplaceIfRevision(ctx, file, expected, raw, revisionfile.Options{})
}

func readDirSuffix(dir, suffix string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), suffix) {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

func resolveTarget(root string, registry *project.Registry, target FileTarget) (string, error) {
	if err := portablepath.Validate(target.Path); err != nil {
		return "", err
	}
	base := root
	if target.ProjectID != "" {
		if registry == nil {
			return "", fmt.Errorf("project registry is unavailable")
		}
		_, layout, err := registry.Resolve(target.ProjectID, true)
		if err != nil {
			return "", err
		}
		base = layout.ContentRoot
	}
	if err := portablepath.CheckPath(base, target.Path); err != nil {
		return "", err
	}
	return filepath.Join(base, filepath.FromSlash(target.Path)), nil
}

func (s *Service) loreStore(projectID string) (*lore.Store, error) {
	_, layout, err := s.registry.Resolve(projectID, true)
	if err != nil {
		return nil, err
	}
	return lore.NewStore(layout.ContentRoot), nil
}

func (s *Service) findExtension(kind platform.Kind, id string) (platform.Installed, bool, error) {
	items, err := s.platform.List(kind)
	if err != nil {
		return platform.Installed{}, false, err
	}
	ext, ok := findBy(items, func(e platform.Installed) bool { return e.ID == id && !e.Removed })
	return ext, ok, nil
}

func (s *Service) snapshot(ctx context.Context, target FileTarget) (revisionfile.Snapshot, error) {
	file, err := resolveTarget(s.root, s.registry, target)
	if err != nil {
		return revisionfile.Snapshot{}, err
	}
	return revisionfile.Read(ctx, file)
}

func installationTarget(id string) FileTarget {
	return FileTarget{Path: "resource-exchange/installations/" + id + ".json"}
}

func uuidSubPath(root, subDir, id, ext string) (string, error) {
	if _, err := uuid.Parse(id); err != nil {
		return "", err
	}
	return resolveTarget(root, nil, FileTarget{Path: "resource-exchange/" + subDir + "/" + id + ext})
}

func archiveBytes(files map[string][]byte) ([]byte, error) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		entry, err := w.Create(name)
		if err != nil {
			return nil, err
		}
		if _, err := entry.Write(files[name]); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func readFiles(directory string) (map[string][]byte, error) {
	if err := portablepath.PreflightTree(directory); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	files, total := map[string][]byte{}, 0
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		if len(files) >= platform.MaxPackageFiles {
			return fmt.Errorf("too many package files")
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		raw, err := io.ReadAll(io.LimitReader(f, platform.MaxFileBytes+1))
		_ = f.Close()
		if err != nil {
			return err
		}
		if total += len(raw); len(raw) > platform.MaxFileBytes || total > platform.MaxPackageBytes {
			return fmt.Errorf("package exceeds byte limit")
		}
		files[name] = raw
		return nil
	})
	return files, err
}

func writeFiles(directory string, files map[string][]byte) error {
	for name, data := range files {
		if err := portablepath.Validate(name); err != nil {
			return err
		}
		file := filepath.Join(directory, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(file, data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func subtree(files map[string][]byte, prefix string) map[string][]byte {
	if prefix == "" || prefix == "." {
		return files
	}
	out := map[string][]byte{}
	for name, raw := range files {
		if rest, ok := strings.CutPrefix(name, prefix+"/"); ok {
			out[rest] = raw
		}
	}
	return out
}

func unwrapArchive(files map[string][]byte) map[string][]byte {
	root := ""
	for name := range files {
		head, _, ok := strings.Cut(name, "/")
		if !ok || (root != "" && head != root) {
			return files
		}
		root = head
	}
	return subtree(files, root)
}

func pruneExpiredUUIDDirs(base string, ttl time.Duration) (int, error) {
	if err := os.MkdirAll(base, 0o700); err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return 0, err
	}
	active := 0
	for _, entry := range entries {
		if _, err := uuid.Parse(entry.Name()); err != nil || !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return 0, err
		}
		if time.Since(info.ModTime()) > ttl {
			if err := os.RemoveAll(filepath.Join(base, entry.Name())); err != nil {
				return 0, err
			}
		} else {
			active++
		}
	}
	return active, nil
}

func (s *Service) loadInstallation(ctx context.Context, id string) (Installation, revisionfile.Snapshot, error) {
	if _, err := uuid.Parse(id); err != nil {
		return Installation{}, revisionfile.Snapshot{}, err
	}
	snap, err := s.snapshot(ctx, installationTarget(id))
	if err != nil {
		return Installation{}, snap, err
	}
	value, err := fromJSON[Installation](snap.Content)
	return value, snap, err
}

func (s *Service) installations(ctx context.Context) ([]Installation, error) {
	names, err := readDirSuffix(filepath.Join(s.root, "resource-exchange", "installations"), ".json")
	if err != nil {
		return nil, err
	}
	result := make([]Installation, 0, len(names))
	for _, name := range names {
		item, _, err := s.loadInstallation(ctx, strings.TrimSuffix(name, ".json"))
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	slices.SortFunc(result, func(a, b Installation) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return result, nil
}

func backupArchivePath(target FileTarget) string {
	if target.ProjectID != "" {
		return "projects/" + target.ProjectID + "/" + target.Path
	}
	return "global/" + target.Path
}

// commitFiles validates CAS preconditions under sorted file locks, writes a
// pre-apply backup ZIP and staging marker, applies changes, and rolls back on failure.
func commitFiles(ctx context.Context, root string, registry *project.Registry, id, installationID string, changes []fileChange) error {
	paths, seen := make([]string, len(changes)), make(map[string]bool, len(changes))
	for i, c := range changes {
		p, err := resolveTarget(root, registry, c.Target)
		if err != nil {
			return err
		}
		if seen[p] {
			return fmt.Errorf("duplicate target path")
		}
		seen[p], paths[i] = true, p
	}
	zipFile, err := uuidSubPath(root, "backups", id, ".zip")
	if err != nil {
		return err
	}
	markerFile, err := uuidSubPath(root, "staging", id, ".json")
	if err != nil {
		return err
	}
	return revisionfile.WithFiles(ctx, paths, func(files *revisionfile.LockedFiles) error {
		type captured struct {
			before  []byte
			existed bool
		}
		before, zipEntries := make([]captured, len(changes)), map[string][]byte{}
		manifest := backupManifest{
			Backup:         Backup{ID: id, State: "committed", CreatedAt: time.Now().UTC(), Files: len(changes)},
			InstallationID: installationID, Entries: make([]backupFileEntry, len(changes)),
		}
		for i, c := range changes {
			snap, err := files.Snapshot(paths[i])
			if err != nil {
				return err
			}
			if snap.Revision != c.Expected {
				return &revisionfile.ConflictError{Path: paths[i], Expected: c.Expected, Actual: snap.Revision}
			}
			before[i] = captured{snap.Content, snap.Exists}
			afterRev := revisionfile.Revision(c.After)
			if c.Delete {
				afterRev = revisionfile.MissingRevision
			}
			entry := backupFileEntry{Target: c.Target, Expected: c.Expected, AfterRev: afterRev, Existed: snap.Exists}
			if snap.Exists {
				entry.ArchivePath = backupArchivePath(c.Target)
				zipEntries[entry.ArchivePath] = snap.Content
			}
			manifest.Entries[i] = entry
		}
		var err error
		if zipEntries["backup.json"], err = json.MarshalIndent(manifest.Backup, "", "  "); err != nil {
			return err
		}
		if zipEntries["restore.json"], err = json.Marshal(manifest); err != nil {
			return err
		}
		zipRaw, err := archiveBytes(zipEntries)
		if err != nil {
			return err
		}
		if _, err := revisionfile.ReplaceIfRevision(ctx, zipFile, revisionfile.MissingRevision, zipRaw, revisionfile.Options{}); err != nil {
			return err
		}
		if _, err := revisionfile.ReplaceIfRevision(ctx, markerFile, "", []byte(`{"id":"`+id+`"}`), revisionfile.Options{}); err != nil {
			_ = os.Remove(zipFile)
			return err
		}
		for i, c := range changes {
			if err := files.Replace(paths[i], c.After, !c.Delete); err != nil {
				errs := []error{err}
				for j := len(changes) - 1; j >= 0; j-- {
					if rbErr := files.Replace(paths[j], before[j].before, before[j].existed); rbErr != nil {
						errs = append(errs, rbErr)
					}
				}
				_ = os.Remove(markerFile)
				_ = os.Remove(zipFile)
				return errors.Join(errs...)
			}
		}
		if err := os.Remove(markerFile); err != nil && !os.IsNotExist(err) {
			slog.WarnContext(ctx, "resource_exchange_staging_cleanup_deferred", "operation", id, "error", err)
		} else {
			_ = localfs.SyncDirectory(filepath.Dir(markerFile))
		}
		slog.InfoContext(ctx, "resource_exchange_committed", "operation", id, "files", len(changes))
		return nil
	})
}

func isCommitted(root, id string) (bool, error) {
	zipFile, err := uuidSubPath(root, "backups", id, ".zip")
	if err != nil {
		return false, err
	}
	markerFile, err := uuidSubPath(root, "staging", id, ".json")
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(markerFile); err == nil {
		return false, fmt.Errorf("installation operation interrupted and needs recovery")
	} else if !os.IsNotExist(err) {
		return false, err
	}
	_, err = os.Stat(zipFile)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

func readBackupArchive(zipFile string) (backupManifest, map[string][]byte, error) {
	raw, err := os.ReadFile(zipFile)
	if err != nil {
		return backupManifest{}, nil, err
	}
	files, err := platform.ArchiveFiles(raw)
	if err != nil {
		return backupManifest{}, nil, err
	}
	manifest, err := fromJSON[backupManifest](files["restore.json"])
	return manifest, files, err
}

// Recover rolls back any interrupted apply recorded under resource-exchange/staging.
func Recover(root string, registry *project.Registry) error {
	if err := portablepath.CheckPath(root, "resource-exchange/staging"); err != nil {
		return err
	}
	dir := filepath.Join(root, "resource-exchange", "staging")
	names, err := readDirSuffix(dir, ".json")
	if err != nil {
		return err
	}
	for _, name := range names {
		id := strings.TrimSuffix(name, ".json")
		zipFile, err := uuidSubPath(root, "backups", id, ".zip")
		if err != nil {
			return fmt.Errorf("invalid staging marker %q", name)
		}
		manifest, files, err := readBackupArchive(zipFile)
		if err != nil {
			return err
		}
		paths := make([]string, len(manifest.Entries))
		for i, item := range manifest.Entries {
			if paths[i], err = resolveTarget(root, registry, item.Target); err != nil {
				return err
			}
		}
		if err := revisionfile.WithFiles(context.Background(), paths, func(locked *revisionfile.LockedFiles) error {
			for i, item := range manifest.Entries {
				cur, err := locked.Snapshot(paths[i])
				if err != nil {
					return err
				}
				if cur.Revision != item.Expected && cur.Revision != item.AfterRev {
					return fmt.Errorf("recovery target changed outside interrupted apply: %s", item.Target.Path)
				}
			}
			for i := len(manifest.Entries) - 1; i >= 0; i-- {
				item := manifest.Entries[i]
				if err := locked.Replace(paths[i], files[item.ArchivePath], item.Existed); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		_ = os.Remove(filepath.Join(dir, name))
		_ = os.Remove(zipFile)
		_ = localfs.SyncDirectory(dir)
		slog.Info("resource_exchange_recovered", "operation", id)
	}
	return nil
}

func (s *Service) Backups(ctx context.Context, installationID string) ([]Backup, error) {
	if _, err := uuid.Parse(installationID); err != nil {
		return nil, err
	}
	if err := portablepath.CheckPath(s.root, "resource-exchange/backups"); err != nil {
		return nil, err
	}
	dir := filepath.Join(s.root, "resource-exchange", "backups")
	names, err := readDirSuffix(dir, ".zip")
	if err != nil {
		return nil, err
	}
	result := []Backup{}
	for _, name := range names {
		if _, err := s.ReadPlan(ctx, strings.TrimSuffix(name, ".zip")); err != nil {
			continue
		}
		if manifest, _, err := readBackupArchive(filepath.Join(dir, name)); err == nil && manifest.InstallationID == installationID {
			result = append(result, manifest.Backup)
		}
	}
	slices.SortFunc(result, func(a, b Backup) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return result, nil
}

func (s *Service) DownloadBackup(ctx context.Context, id string) ([]byte, error) {
	if _, err := s.ReadPlan(ctx, id); err != nil {
		return nil, err
	}
	zipFile, err := uuidSubPath(s.root, "backups", id, ".zip")
	if err != nil {
		return nil, err
	}
	return os.ReadFile(zipFile)
}

func (s *Service) PlanRestore(ctx context.Context, id string) (Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	original, err := s.ReadPlan(ctx, id)
	if err != nil {
		return Plan{}, err
	}
	zipFile, err := uuidSubPath(s.root, "backups", id, ".zip")
	if err != nil {
		return Plan{}, err
	}
	manifest, files, err := readBackupArchive(zipFile)
	if err != nil {
		return Plan{}, err
	}
	if manifest.State != "committed" {
		return Plan{}, fmt.Errorf("backup is not a committed installation")
	}
	plan := Plan{ID: uuid.NewString(), BackupID: id, ExpiresAt: time.Now().UTC().Add(time.Hour), Installation: original.Installation, Items: slices.Clone(original.Items)}
	for i := range plan.Items {
		plan.Items[i].Action = "restore"
	}
	for _, entry := range manifest.Entries {
		if entry.Target.ProjectID != "" && !entry.Existed && assetstore.IsRetained(entry.Target.Path) {
			continue
		}
		cur, err := s.snapshot(ctx, entry.Target)
		if err != nil {
			return Plan{}, err
		}
		if cur.Revision != entry.AfterRev {
			return Plan{}, ErrLocalModified
		}
		plan.Changes = append(plan.Changes, fileChange{Target: entry.Target, Expected: entry.AfterRev, After: files[entry.ArchivePath], Delete: !entry.Existed})
	}
	if original.PlatformState != "" {
		if plan.PlatformState, err = s.platform.InstallState(); err != nil {
			return Plan{}, err
		}
	}
	return s.savePlan(ctx, plan)
}

func NewMarket(root string) *Market {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = hostruntime.NewHTTPProxy()
	return &Market{
		path: filepath.Join(root, "resource-exchange", "cache", "market.json"),
		client: &http.Client{
			Transport: transport, Timeout: 20 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) > 3 || req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Host != via[0].URL.Host {
					return fmt.Errorf("unexpected catalog redirect")
				}
				return nil
			},
		},
	}
}

func (m *Market) Catalog(ctx context.Context, registryURL string, refresh bool) (MarketSnapshot, error) {
	registryURL = firstNonEmpty(strings.TrimSpace(registryURL), CatalogURL)
	if err := (config.MarketSettings{RegistryURL: registryURL}).Validate(); err != nil {
		return MarketSnapshot{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var cached MarketSnapshot
	if snap, err := revisionfile.Read(ctx, m.path); err == nil && snap.Exists && len(snap.Content) <= maxCatalogBytes+4096 {
		if json.Unmarshal(snap.Content, &cached) != nil || cached.RegistryURL != registryURL || validateCatalog(cached.Catalog) != nil {
			cached = MarketSnapshot{}
		}
	}
	if !refresh && !cached.FetchedAt.IsZero() && time.Since(cached.FetchedAt) < time.Hour {
		return cached, nil
	}
	catalog, err := m.fetch(ctx, registryURL)
	if err != nil {
		slog.WarnContext(ctx, "resource_market_refresh_failed", "registry", registryURL, "reason", err)
		if cached.FetchedAt.IsZero() {
			return MarketSnapshot{}, err
		}
		cached.Stale, cached.ErrorKey = true, "market.errors.catalogUnavailable"
		return cached, nil
	}
	result := MarketSnapshot{Catalog: catalog, RegistryURL: registryURL, FetchedAt: time.Now().UTC()}
	if _, err := writeJSONFile(ctx, m.path, "", result); err != nil {
		return MarketSnapshot{}, err
	}
	slog.InfoContext(ctx, "resource_market_refreshed", "registry", registryURL, "entries", len(catalog.Entries))
	return result, nil
}

func (m *Market) fetch(ctx context.Context, registryURL string) (Catalog, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, registryURL, nil)
	if err != nil {
		return Catalog{}, err
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return Catalog{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Catalog{}, fmt.Errorf("catalog HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogBytes+1))
	if err != nil {
		return Catalog{}, err
	}
	if len(raw) > maxCatalogBytes {
		return Catalog{}, fmt.Errorf("catalog exceeds byte limit")
	}
	catalog, err := fromJSON[Catalog](raw)
	if err != nil {
		return Catalog{}, err
	}
	return catalog, validateCatalog(catalog)
}

func parseHTTPSURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return nil, fmt.Errorf("invalid HTTPS URL")
	}
	return u, nil
}

func validateSource(source Source) error {
	u, err := parseHTTPSURL(source.URL)
	if err != nil || u.Fragment != "" {
		return fmt.Errorf("invalid HTTPS source")
	}
	if source.Path != "" {
		if err := portablepath.Validate(source.Path); err != nil {
			return err
		}
	}
	switch source.Kind {
	case "github":
		if u.Host != "github.com" || u.RawQuery != "" || !repositoryPath.MatchString(u.Path) || len(source.Ref) > 200 {
			return fmt.Errorf("invalid GitHub source")
		}
	case "https_zip":
		if source.Ref != "" {
			return fmt.Errorf("ZIP source cannot contain Git ref")
		}
	default:
		return fmt.Errorf("unknown remote source kind %q", source.Kind)
	}
	return nil
}

func validateCatalog(catalog Catalog) error {
	if catalog.SchemaVersion != 1 || catalog.Entries == nil || len(catalog.Entries) > 5000 {
		return fmt.Errorf("invalid catalog version or entry count")
	}
	seen := map[string]bool{}
	for _, e := range catalog.Entries {
		if !resourceID.MatchString(e.ID) || seen[e.ID] || len(e.Name) == 0 || len(e.Description) == 0 || len(e.Kinds) == 0 {
			return fmt.Errorf("invalid catalog entry %q", e.ID)
		}
		seen[e.ID] = true
		if e.Discovery != "" && (e.Discovery != "github_topic" || e.Source.Kind != "github" || e.Featured) {
			return fmt.Errorf("invalid catalog discovery origin %q", e.Discovery)
		}
		for _, textMap := range []map[string]string{e.Name, e.Description, e.Compatibility, e.Usage} {
			if len(textMap) > 8 {
				return fmt.Errorf("too many translations")
			}
			for _, text := range textMap {
				if strings.TrimSpace(text) == "" || len(text) > 8000 {
					return fmt.Errorf("invalid catalog text")
				}
			}
		}
		for _, kind := range e.Kinds {
			if !validKind(kind) {
				return fmt.Errorf("unknown catalog resource kind %q", kind)
			}
		}
		if !slices.Contains([]string{"skill", "extension.plugin", "extension.game", "denova.resource-pack", "character_card"}, e.Format) {
			return fmt.Errorf("unknown package format")
		}
		if _, err := time.Parse("2006-01-02", e.UpdatedAt); err != nil {
			return err
		}
		if err := validateSource(e.Source); err != nil {
			return err
		}
		if e.Source.Commit != "" || e.Source.Filename != "" {
			return fmt.Errorf("catalog cannot inject installation provenance")
		}
		if e.Cover != "" {
			if u, err := parseHTTPSURL(e.Cover); err != nil || !slices.Contains([]string{".png", ".jpg", ".jpeg", ".webp"}, strings.ToLower(filepath.Ext(u.Path))) {
				return fmt.Errorf("invalid cover URL or type")
			}
		}
	}
	return nil
}
