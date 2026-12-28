package platform

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"denova/internal/portablepath"
	"denova/internal/project"
	"denova/internal/revisionfile"
	"github.com/google/uuid"
)

const (
	MaxCoverBytes = 4 << 20
	BuiltinGameID = "builtin.story"
)

var defaultFileOpts = revisionfile.Options{FileMode: 0o600, DirectoryMode: 0o700}

type (
	Candidate struct {
		Source   *GitHubSource `json:"source,omitempty"`
		ID       string        `json:"candidateId"`
		Kind     Kind          `json:"kind"`
		Manifest Manifest      `json:"manifest"`
		Digest   string        `json:"digest"`
		Files    []string      `json:"files"`
		Bytes    int           `json:"bytes"`
		files    map[string][]byte
	}
	CatalogEntry struct {
		Kind Kind `json:"kind"`
		Installed
		UnavailableReason string `json:"unavailableReason,omitempty"`
	}
	GamePreferences struct {
		DefaultGameID string `json:"defaultGameId"`
	}
	InstallSelection struct {
		CandidateID string
		Grants      []string
		Reference   bool
	}
	InstallWrite struct {
		Path     string
		Expected string
		Content  []byte
	}
	// Manager owns package and instance mutations; runtime handles and candidates stay process-local.
	Manager struct {
		root            string
		registry        *project.Registry
		mu              sync.Mutex
		candidates      map[string]*Candidate
		runtimeMu       sync.Mutex
		runtimes        map[string]*Runtime
		agents          *AgentService
		resources       *ResourceService
		stories         StoryHost
		githubHTTP      *http.Client
		githubToken     func() string
		githubMu        sync.Mutex
		githubCache     map[string]githubCachedResponse
		githubTokenHash [32]byte
	}
)

func New(root string, registry *project.Registry) *Manager {
	return &Manager{root: root, registry: registry, candidates: map[string]*Candidate{}, runtimes: map[string]*Runtime{}, githubHTTP: newGitHubClient()}
}

// --- Storage, catalog & preferences ---

func (m *Manager) packagePath(ref PackageRef) string {
	return filepath.Join(m.root, ref.Kind.directory(), ref.ID)
}

func (m *Manager) instancePath(gameID, id string) string {
	return filepath.Join(m.packagePath(PackageRef{Kind: Game, ID: gameID}), "instances", id)
}

func (m *Manager) saveInstalled(kind Kind, item Installed) error {
	if item.Problem != nil {
		return item.Problem
	}
	return writeJSON(filepath.Join(m.packagePath(PackageRef{Kind: kind, ID: item.ID}), "installed.json"), item)
}

func (m *Manager) packageIDs(kind Kind) ([]string, error) {
	if !kind.valid() {
		return nil, failure("INVALID_ARGUMENT", "Unknown package kind %q", kind)
	}
	root := filepath.Join(m.root, kind.directory())
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(entries))
	seenFold := make(map[string]string, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		fold := portablepath.FoldKey(name)
		if prev, exists := seenFold[fold]; exists && prev != name {
			return nil, fmt.Errorf("portable filename collision between %q and %q", prev, name)
		}
		seenFold[fold] = name
		if !entry.IsDir() {
			continue
		}
		if err := validateID(name); err != nil {
			slog.Warn("platform_package_directory_invalid", "kind", kind, "directory", name, "error", err)
			continue
		}
		ids = append(ids, name)
	}
	return ids, nil
}

func (m *Manager) List(kind Kind) ([]Installed, error) {
	ids, err := m.packageIDs(kind)
	if err != nil {
		return nil, err
	}
	items := []Installed{}
	for _, id := range ids {
		item, err := readJSONAs[Installed](filepath.Join(m.packagePath(PackageRef{Kind: kind, ID: id}), "installed.json"))
		if os.IsNotExist(err) {
			continue
		}
		if err == nil && item.ID != id {
			err = failure("INVALID_PACKAGE", "Installation identity does not match directory %s", id)
		}
		if err != nil {
			slog.Warn("platform_installation_unavailable", "kind", kind, "package", id, "error", err)
			item = Installed{ID: id, Releases: []Release{}, Problem: &Error{Code: "INVALID_PACKAGE", MessageKey: "platform.errors.INVALID_PACKAGE", Diagnostic: err.Error()}}
		}
		items = append(items, item)
	}
	return items, nil
}

func (m *Manager) readInstanceFile(gameID, id string) (Instance, error) {
	item, err := readJSONAs[Instance](filepath.Join(m.instancePath(gameID, id), "instance.json"))
	if err == nil && (item.ID != id || item.GameID != gameID) {
		return Instance{}, failure("INVALID_PACKAGE", "Instance identity does not match directory")
	}
	return item, err
}

func (m *Manager) Instance(id string) (Instance, error) {
	if _, err := uuid.Parse(id); err != nil {
		return Instance{}, failure("INVALID_ARGUMENT", "Invalid instance ID")
	}
	if m.stories != nil {
		items, err := m.stories.Instances(context.Background())
		if err != nil {
			return Instance{}, err
		}
		if idx := slices.IndexFunc(items, func(it Instance) bool { return it.ID == id }); idx >= 0 {
			return items[idx], nil
		}
	}
	ids, err := m.packageIDs(Game)
	if err != nil {
		return Instance{}, err
	}
	for _, gameID := range ids {
		if item, err := m.readInstanceFile(gameID, id); !os.IsNotExist(err) {
			return item, err
		}
	}
	return Instance{}, failure("NOT_FOUND", "Instance %s is unavailable", id)
}

func (m *Manager) Instances() ([]Instance, error) {
	ids, err := m.packageIDs(Game)
	if err != nil {
		return nil, err
	}
	items := []Instance{}
	if m.stories != nil {
		if items, err = m.stories.Instances(context.Background()); err != nil {
			return nil, err
		}
	}
	for _, gameID := range ids {
		entries, err := os.ReadDir(filepath.Join(m.packagePath(PackageRef{Kind: Game, ID: gameID}), "instances"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			if _, err := uuid.Parse(entry.Name()); err != nil {
				return nil, err
			}
			item, err := m.readInstanceFile(gameID, entry.Name())
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt.After(items[j].CreatedAt) })
	return items, nil
}

func (m *Manager) Catalog() ([]CatalogEntry, error) {
	result := []CatalogEntry{}
	for _, kind := range []Kind{Plugin, Game} {
		items, err := m.List(kind)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			entry := CatalogEntry{Kind: kind, Installed: item}
			var problem error
			if item.Problem != nil {
				problem = item.Problem
			} else if release, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: kind, ID: item.ID}, ReleaseID: item.CurrentRelease}); err != nil {
				problem = err
			} else {
				_, _, _, problem = m.resolveReleaseBindings(release, nil)
			}
			if problem != nil {
				_, body := ErrorResponse(problem)
				entry.UnavailableReason = body.MessageKey
			}
			result = append(result, entry)
		}
	}
	return result, nil
}

func (m *Manager) isAvailableGame(id string) (bool, error) {
	items, err := m.Catalog()
	return slices.ContainsFunc(items, func(it CatalogEntry) bool {
		return it.Kind == Game && it.ID == id && it.Enabled && !it.Removed && it.UnavailableReason == ""
	}), err
}

func (m *Manager) GamePreferences() (GamePreferences, error) {
	value := GamePreferences{DefaultGameID: BuiltinGameID}
	if err := readJSON(filepath.Join(m.root, "games", "preferences.json"), &value); err != nil && !os.IsNotExist(err) {
		return value, err
	}
	if value.DefaultGameID != BuiltinGameID {
		if ok, err := m.isAvailableGame(value.DefaultGameID); err != nil {
			return value, err
		} else if !ok {
			value.DefaultGameID = BuiltinGameID
		}
	}
	return value, nil
}

func (m *Manager) SetDefaultGame(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id != BuiltinGameID {
		if ok, err := m.isAvailableGame(id); err != nil {
			return err
		} else if !ok {
			return failure("DEPENDENCY_UNAVAILABLE", "Default game is unavailable")
		}
	}
	if err := writeJSON(filepath.Join(m.root, "games", "preferences.json"), GamePreferences{DefaultGameID: id}); err != nil {
		return err
	}
	slog.Info("platform_default_game_updated", "game", id)
	return nil
}

// --- Detection, preview, cover & export ---

func detectKind(directory string) (Kind, error) {
	names := []string{}
	for _, kind := range []Kind{Plugin, Game} {
		if _, err := os.Stat(filepath.Join(directory, kind.manifestFile())); err == nil {
			names = append(names, kind.manifestFile())
		} else if !os.IsNotExist(err) {
			return "", err
		}
	}
	return detectManifestKind(names)
}

func detectManifestKind(names []string) (Kind, error) {
	var selected Kind
	for _, name := range names {
		for _, kind := range []Kind{Plugin, Game} {
			if name == kind.manifestFile() {
				if selected != "" {
					return "", failure("INVALID_ARGUMENT", "A package must contain exactly one root manifest")
				}
				selected = kind
			}
		}
	}
	if selected == "" {
		return "", failure("INVALID_ARGUMENT", "No supported extension manifest was found")
	}
	return selected, nil
}

func readRootManifest(root *os.Root, kind Kind) (Manifest, error) {
	file, err := root.Open(kind.manifestFile())
	if err != nil {
		return Manifest{}, err
	}
	data, err := readLimitedClose(file, MaxDefinitionBytes, "Source manifest")
	if err != nil {
		return Manifest{}, err
	}
	return decodeAs[Manifest](data)
}

func readBoundedManifest(directory string, kind Kind) (Manifest, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return Manifest{}, err
	}
	defer root.Close()
	return readRootManifest(root, kind)
}

func (m *Manager) PreviewExtensionDirectory(directory string) (Candidate, error) {
	kind, err := detectKind(directory)
	if err != nil {
		return Candidate{}, err
	}
	return m.PreviewDirectory(kind, directory)
}

func (m *Manager) PreviewExtensionZIP(data []byte) (Candidate, error) {
	files, err := ArchiveFiles(data)
	if err != nil {
		return Candidate{}, err
	}
	kind, err := detectManifestKind(slices.Collect(maps.Keys(files)))
	if err != nil {
		return Candidate{}, err
	}
	return m.freeze(kind, files)
}

func (m *Manager) PreviewDirectory(kind Kind, directory string) (Candidate, error) {
	if !kind.valid() {
		return Candidate{}, failure("INVALID_ARGUMENT", "Invalid package kind")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return Candidate{}, err
	}
	defer root.Close()
	manifest, err := readRootManifest(root, kind)
	if err != nil {
		return Candidate{}, err
	}
	if _, err := root.Stat(kind.other().manifestFile()); err == nil {
		return Candidate{}, failure("INVALID_ARGUMENT", "A product root cannot have both manifests")
	}
	paths := []string{"."}
	if manifest.Distribution != nil {
		paths = append(slices.Clone(manifest.Distribution.Files), kind.manifestFile())
	}
	files, err := readArchiveFiles(root.FS(), paths, MaxFileBytes)
	if err != nil {
		return Candidate{}, err
	}
	return m.freeze(kind, files)
}

func (m *Manager) PreviewZIP(kind Kind, raw []byte) (Candidate, error) {
	files, err := ArchiveFiles(raw)
	if err != nil {
		return Candidate{}, err
	}
	return m.freeze(kind, files)
}

func filterDistributionFiles(kind Kind, manifest Manifest, files map[string][]byte, missingCode, missingFormat string) (map[string][]byte, error) {
	if manifest.Distribution == nil {
		return files, nil
	}
	selected := map[string][]byte{kind.manifestFile(): files[kind.manifestFile()]}
	for _, p := range manifest.Distribution.Files {
		if err := validateDevelopmentPath(p); err != nil {
			return nil, failure("INVALID_ARGUMENT", "Invalid distribution path: %v", err)
		}
		found := false
		for name, data := range files {
			if p == "." || name == p || strings.HasPrefix(name, p+"/") {
				selected[name], found = data, true
			}
		}
		if !found {
			return nil, failure(missingCode, missingFormat, p)
		}
	}
	return selected, nil
}

func (m *Manager) PreviewFiles(kind Kind, files map[string][]byte, filterDistribution bool) (Candidate, map[string][]byte, error) {
	if !kind.valid() {
		return Candidate{}, nil, failure("INVALID_ARGUMENT", "Invalid package kind")
	}
	if filterDistribution {
		if files[Plugin.manifestFile()] != nil && files[Game.manifestFile()] != nil {
			return Candidate{}, nil, failure("INVALID_ARGUMENT", "A product root cannot have both manifests")
		}
		raw, ok := files[kind.manifestFile()]
		if !ok {
			return Candidate{}, nil, failure("INVALID_ARGUMENT", "Missing %s", kind.manifestFile())
		}
		manifest, err := decodeAs[Manifest](raw)
		if err != nil {
			return Candidate{}, nil, err
		}
		if files, err = filterDistributionFiles(kind, manifest, files, "INVALID_ARGUMENT", "Missing distribution path %s"); err != nil {
			return Candidate{}, nil, err
		}
	}
	candidate, err := m.freeze(kind, files)
	return candidate, files, err
}

func (m *Manager) CandidateInfo(id string) (Candidate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if candidate := m.candidates[id]; candidate != nil {
		return *candidate, nil
	}
	return Candidate{}, failure("NOT_FOUND", "Candidate %s is unavailable", id)
}

func (m *Manager) CandidateFiles(id string) (map[string][]byte, error) {
	candidate, err := m.CandidateInfo(id)
	return maps.Clone(candidate.files), err
}

func (m *Manager) DiscardCandidate(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.candidates, id)
}

func (m *Manager) ExportCandidate(id string, writer io.Writer) error {
	candidate, err := m.CandidateInfo(id)
	if err != nil {
		return err
	}
	return writeFilesZIP(candidate.files, candidate.Files, writer)
}

func (m *Manager) PreparePreview(candidateID string, grants []string) (Release, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	candidate := m.candidates[candidateID]
	if candidate == nil {
		return Release{}, failure("NOT_FOUND", "Preview candidate is unavailable")
	}
	grants, err := validateGrants(candidate.Manifest, grants)
	if err != nil {
		return Release{}, err
	}
	if _, err := m.resolveDependencies(candidate.Manifest, nil); err != nil {
		return Release{}, err
	}
	release := Release{
		Ref:      ReleaseRef{Package: PackageRef{Kind: candidate.Kind, ID: candidate.Manifest.ID}, ReleaseID: "preview-" + uuid.NewString()},
		Manifest: candidate.Manifest, Digest: candidate.Digest, InstalledAt: time.Now().UTC(), Grants: slices.Clone(grants),
	}
	if err := m.publishCandidate(candidate, release.Ref); err != nil {
		return Release{}, err
	}
	previewDir := filepath.Dir(m.releasePath(release.Ref))
	installed := Installed{ID: candidate.Manifest.ID, Enabled: true, CurrentRelease: release.Ref.ReleaseID, Grants: slices.Clone(grants), Releases: []Release{release}}
	if err := writeJSON(filepath.Join(previewDir, "release.json"), installed); err != nil {
		_ = os.RemoveAll(previewDir)
		return Release{}, err
	}
	return release, nil
}

func (m *Manager) ExportInstalled(ref ReleaseRef, writer io.Writer) error {
	if strings.HasPrefix(ref.ReleaseID, "preview-") {
		return failure("INVALID_ARGUMENT", "Only installed releases can be exported")
	}
	release, installed, err := m.release(ref)
	if err != nil {
		return err
	}
	if installed.Removed {
		return failure("NOT_FOUND", "Package is not installed")
	}
	root, err := os.OpenRoot(m.releasePath(release.Ref))
	if err != nil {
		return err
	}
	defer root.Close()
	files, err := readArchiveFiles(root.FS(), []string{"."}, MaxFileBytes)
	if err != nil {
		return err
	}
	checked, err := checkPackage(ref.Package.Kind, files)
	if err != nil {
		return err
	}
	if checked.Digest != release.Digest {
		return failure("DOCUMENT_CONFLICT", "Installed package bytes changed")
	}
	if err := writeFilesZIP(checked.files, checked.Files, writer); err != nil {
		return err
	}
	slog.Info("platform_package_exported", "kind", ref.Package.Kind, "package", ref.Package.ID, "release", ref.ReleaseID)
	return nil
}

func (m *Manager) GameCover(id, releaseID string) ([]byte, string, error) {
	if strings.HasPrefix(releaseID, "preview-") {
		return nil, "", failure("NOT_FOUND", "Game cover requires an installed release")
	}
	release, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: Game, ID: id}, ReleaseID: releaseID})
	if err != nil {
		return nil, "", err
	}
	if release.Manifest.Game == nil || release.Manifest.Game.Cover == "" {
		return nil, "", failure("NOT_FOUND", "Game has no cover")
	}
	name := release.Manifest.Game.Cover
	if err := portablepath.Validate(name); err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(m.releasePath(release.Ref))
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	file, err := root.Open(name)
	if err != nil {
		return nil, "", err
	}
	data, err := readLimitedClose(file, MaxCoverBytes, "Game cover")
	if err != nil {
		return nil, "", err
	}
	contentType, _, err := detectMediaType(data, MaxCoverBytes, false, "INVALID_ARGUMENT")
	return data, contentType, err
}

// --- Archive I/O, staging, freeze & install ---

// ArchiveFiles shares extension-grade archive admission with resource imports.
func ArchiveFiles(raw []byte) (map[string][]byte, error) {
	return readZIPFiles(raw, MaxFileBytes, nil)
}

func readLimited(r io.Reader, limit int, label string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, failure("LIMIT_EXCEEDED", "%s exceeds %d bytes", label, limit)
	}
	return data, nil
}

func readLimitedClose(rc io.ReadCloser, limit int, label string) ([]byte, error) {
	data, err := readLimited(rc, limit, label)
	_ = rc.Close()
	return data, err
}

func readArchiveFiles(root fs.FS, paths []string, fileLimit int) (map[string][]byte, error) {
	files, total := map[string][]byte{}, 0
	for _, p := range paths {
		if p != "." {
			if err := portablepath.Validate(p); err != nil {
				return nil, failure("INVALID_ARGUMENT", "%v", err)
			}
		}
		if err := fs.WalkDir(root, p, func(name string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil || name == "." {
				return walkErr
			}
			if err := portablepath.Validate(name); err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
				return failure("INVALID_ARGUMENT", "Package entry %s is not a regular file or directory", name)
			}
			if entry.IsDir() || files[name] != nil {
				return nil
			}
			if len(files) >= MaxPackageFiles || info.Size() > int64(fileLimit) || int64(total)+info.Size() > MaxPackageBytes {
				return failure("LIMIT_EXCEEDED", "Package exceeds file or byte limit")
			}
			file, err := root.Open(name)
			if err != nil {
				return err
			}
			data, err := readLimitedClose(file, fileLimit, "Package file")
			if err != nil {
				return err
			}
			if total += len(data); total > MaxPackageBytes {
				return failure("LIMIT_EXCEEDED", "Package changed beyond byte limit")
			}
			files[name] = data
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return files, nil
}

func readZIPFiles(raw []byte, fileLimit int, transform func(string) (string, bool, error)) (map[string][]byte, error) {
	if len(raw) > MaxPackageBytes {
		return nil, failure("LIMIT_EXCEEDED", "Archive is too large")
	}
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, failure("INVALID_ARGUMENT", "Invalid ZIP archive: %v", err)
	}
	if len(reader.File) > MaxPackageFiles {
		return nil, failure("LIMIT_EXCEEDED", "Archive exceeds entry limits")
	}
	files, seen, total := map[string][]byte{}, map[string]bool{}, 0
	for _, file := range reader.File {
		name := file.Name
		if transform != nil {
			var keep bool
			if name, keep, err = transform(name); err != nil {
				return nil, err
			}
			if !keep {
				continue
			}
		}
		name = strings.TrimSuffix(name, "/")
		if err := portablepath.Validate(name); err != nil {
			return nil, failure("INVALID_ARGUMENT", "%v", err)
		}
		if err := addUnique(seen, portablepath.FoldKey(name), "ZIP path"); err != nil {
			return nil, err
		}
		if file.Mode()&os.ModeSymlink != 0 || (!file.FileInfo().IsDir() && !file.Mode().IsRegular()) {
			return nil, failure("INVALID_ARGUMENT", "ZIP contains a special file: %s", name)
		}
		if file.FileInfo().IsDir() {
			continue
		}
		if len(files) >= MaxPackageFiles || file.UncompressedSize64 > uint64(fileLimit) {
			return nil, failure("LIMIT_EXCEEDED", "Archive exceeds file limits")
		}
		stream, err := file.Open()
		if err != nil {
			return nil, err
		}
		data, err := readLimitedClose(stream, fileLimit, "Archive entry")
		if err != nil {
			return nil, err
		}
		if total += len(data); total > MaxPackageBytes {
			return nil, failure("LIMIT_EXCEEDED", "Archive exceeds byte limits")
		}
		files[name] = data
	}
	_, err = packageFileNames(files)
	return files, err
}

func stripSubtree(files map[string][]byte, relative string) map[string][]byte {
	if relative == "." {
		return files
	}
	prefix, out := relative+"/", map[string][]byte{}
	for name, data := range files {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			out[rest] = data
		}
	}
	return out
}

func writeFilesZIP(files map[string][]byte, names []string, writer io.Writer) error {
	if names == nil {
		names = slices.Sorted(maps.Keys(files))
	}
	archive := zip.NewWriter(writer)
	for _, name := range names {
		entry, err := archive.Create(name)
		if err == nil {
			_, err = entry.Write(files[name])
		}
		if err != nil {
			_ = archive.Close()
			return err
		}
	}
	return archive.Close()
}

func stageFiles(parent, prefix string, files map[string][]byte) (string, error) {
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	staging, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return "", err
	}
	for name, data := range files {
		if err := writeBytes(filepath.Join(staging, filepath.FromSlash(name)), data); err != nil {
			_ = os.RemoveAll(staging)
			return "", err
		}
	}
	return staging, nil
}

func packageFileNames(files map[string][]byte) ([]string, error) {
	names, seen := make([]string, 0, len(files)), map[string]string{}
	for name := range files {
		if err := portablepath.Validate(name); err != nil {
			return nil, err
		}
		parts := strings.Split(name, "/")
		for i := range parts {
			prefix := strings.Join(parts[:i+1], "/")
			key := portablepath.FoldKey(prefix)
			if prior, ok := seen[key]; ok && prior != prefix {
				return nil, failure("INVALID_ARGUMENT", "Case-conflicting package paths %s and %s", prior, prefix)
			}
			seen[key] = prefix
			if i < len(parts)-1 && files[prefix] != nil {
				return nil, failure("INVALID_ARGUMENT", "File is also a directory: %s", prefix)
			}
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

func checkPackage(kind Kind, files map[string][]byte) (Candidate, error) {
	names, err := packageFileNames(files)
	if err != nil {
		return Candidate{}, err
	}
	manifest, err := validateManifest(kind, files)
	if err != nil {
		return Candidate{}, err
	}
	digest, total := sha256.New(), 0
	for _, name := range names {
		fmt.Fprintf(digest, "%d:%s:%d:", len(name), name, len(files[name]))
		_, _ = digest.Write(files[name])
		total += len(files[name])
	}
	return Candidate{Kind: kind, Manifest: manifest, Digest: hex.EncodeToString(digest.Sum(nil)), Files: names, Bytes: total, files: files}, nil
}

func (m *Manager) freeze(kind Kind, files map[string][]byte) (Candidate, error) {
	candidate, err := checkPackage(kind, files)
	if err != nil {
		return Candidate{}, err
	}
	candidate.ID = uuid.NewString()
	m.mu.Lock()
	defer m.mu.Unlock()
	used := candidate.Bytes
	for _, cur := range m.candidates {
		used += cur.Bytes
	}
	if len(m.candidates) >= 32 || used > MaxPackageBytes {
		return Candidate{}, failure("LIMIT_EXCEEDED", "Discard unused package previews before creating another")
	}
	m.candidates[candidate.ID] = &candidate
	return candidate, nil
}

// InstallState captures installed identities, grants, enabled state and current settings.
func (m *Manager) InstallState() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.installState()
}

func (m *Manager) installState() (string, error) {
	states := map[string]string{}
	for _, kind := range []Kind{Plugin, Game} {
		items, err := m.List(kind)
		if err != nil {
			return "", err
		}
		for _, item := range items {
			raw, err := json.Marshal(item)
			if err != nil {
				return "", err
			}
			key := string(kind) + "/" + item.ID
			states[key] = revisionfile.Revision(raw)
			if item.CurrentRelease != "" {
				snap, err := revisionfile.Read(context.Background(), m.settingsPath(ReleaseRef{Package: PackageRef{Kind: kind, ID: item.ID}, ReleaseID: item.CurrentRelease}))
				if err != nil {
					return "", err
				}
				states[key+"/settings"] = snap.Revision
			}
		}
	}
	raw, err := json.Marshal(states)
	return revisionfile.Revision(raw), err
}

func (m *Manager) hasActiveRuntimeLocked(kind Kind, id string) bool {
	for _, rt := range m.runtimes {
		if rt.uses(kind, id) {
			return true
		}
	}
	return false
}

func (m *Manager) withInstallLock(expectedState, conflictMsg string, fn func() error) error {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if current, err := m.installState(); err != nil {
		return err
	} else if current != expectedState {
		return failure("DOCUMENT_CONFLICT", "%s", conflictMsg)
	}
	return fn()
}

// WithInstallBatch prevents runtime admission and platform mutations until the
// application's durable commit finishes.
func (m *Manager) WithInstallBatch(ctx context.Context, expectedState string, selections []InstallSelection, commit func([]InstallWrite) error) error {
	return m.withInstallLock(expectedState, "Extension state changed while reviewing installation", func() error {
		byKind := map[Kind][]Installed{}
		for _, kind := range []Kind{Plugin, Game} {
			items, err := m.List(kind)
			if err != nil {
				return err
			}
			byKind[kind] = items
		}
		writes, candidates, seen := []InstallWrite{}, []*Candidate{}, map[PackageRef]bool{}
		addWrite := func(absPath, expected string, content []byte) error {
			relative, err := filepath.Rel(m.root, absPath)
			if err != nil {
				return err
			}
			writes = append(writes, InstallWrite{Path: filepath.ToSlash(relative), Expected: expected, Content: content})
			return nil
		}
		for _, selected := range selections {
			cand := m.candidates[selected.CandidateID]
			if cand == nil {
				return failure("NOT_FOUND", "Frozen extension candidate expired")
			}
			ref := PackageRef{Kind: cand.Kind, ID: cand.Manifest.ID}
			if seen[ref] {
				return failure("INVALID_ARGUMENT", "Repeated extension identity in batch")
			}
			seen[ref] = true
			list := byKind[cand.Kind]
			idx := slices.IndexFunc(list, func(i Installed) bool { return i.ID == ref.ID })
			item := Installed{ID: ref.ID, Enabled: true, Releases: []Release{}}
			if idx >= 0 {
				item = list[idx]
			}
			if selected.Reference {
				if !item.active() || item.CurrentRelease != cand.Digest {
					return failure("DEPENDENCY_UNAVAILABLE", "Referenced extension changed or is unavailable")
				}
				if _, err := validateGrants(cand.Manifest, item.Grants); err != nil {
					return err
				}
				candidates = append(candidates, cand)
				continue
			}
			grants, err := validateGrants(cand.Manifest, selected.Grants)
			if err != nil {
				return err
			}
			if slices.ContainsFunc(item.Releases, func(prev Release) bool { return prev.Digest == cand.Digest && !slices.Equal(prev.Grants, grants) }) && m.hasActiveRuntimeLocked(cand.Kind, ref.ID) {
				return failure("DOCUMENT_CONFLICT", "Stop the extension runtime before changing release permissions")
			}
			rel := Release{Ref: ReleaseRef{Package: ref, ReleaseID: cand.Digest}, Manifest: cand.Manifest, Digest: cand.Digest, InstalledAt: time.Now().UTC(), Grants: slices.Clone(grants)}
			if rIdx := slices.IndexFunc(item.Releases, func(r Release) bool { return r.Digest == rel.Digest }); rIdx < 0 {
				item.Releases = append(item.Releases, rel)
			} else {
				rel.InstalledAt = item.Releases[rIdx].InstalledAt
				item.Releases[rIdx] = rel
			}
			if err := m.publishCandidate(cand, rel.Ref); err != nil {
				return err
			}
			settings := m.settingsPath(rel.Ref)
			nextSettings, err := revisionfile.Read(ctx, settings)
			if err != nil {
				return err
			}
			if !nextSettings.Exists && item.CurrentRelease != "" {
				if prev, err := revisionfile.Read(ctx, m.settingsPath(ReleaseRef{Package: ref, ReleaseID: item.CurrentRelease})); err != nil {
					return err
				} else if prev.Exists {
					if err := addWrite(settings, nextSettings.Revision, prev.Content); err != nil {
						return err
					}
				}
			}
			item.CurrentRelease, item.Grants, item.Removed, item.Source = rel.Digest, slices.Clone(grants), false, nil
			path := filepath.Join(m.packagePath(ref), "installed.json")
			before, err := revisionfile.Read(ctx, path)
			if err != nil {
				return err
			}
			raw, err := json.MarshalIndent(item, "", "  ")
			if err != nil {
				return err
			}
			if err := addWrite(path, before.Revision, raw); err != nil {
				return err
			}
			if idx < 0 {
				byKind[cand.Kind] = append(list, item)
			} else {
				list[idx] = item
			}
			candidates = append(candidates, cand)
		}
		if err := validatePluginToolNames(byKind[Plugin]); err != nil {
			return err
		}
		for _, cand := range candidates {
			if _, err := resolveAvailableDependencies(cand.Manifest, nil, byKind[Plugin]); err != nil {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if commit == nil {
			return fmt.Errorf("installation batch requires a durable commit callback")
		}
		return commit(writes)
	})
}

// WithRestoreBarrier protects installed pointers restored by an application backup.
func (m *Manager) WithRestoreBarrier(expected string, packages []PackageRef, commit func() error) error {
	return m.withInstallLock(expected, "Extension state changed before restoring backup", func() error {
		for _, ref := range packages {
			if m.hasActiveRuntimeLocked(ref.Kind, ref.ID) {
				return failure("DOCUMENT_CONFLICT", "Stop extension runtime before restoring backup")
			}
		}
		return commit()
	})
}

func (m *Manager) Install(candidateID string, grants []string) (Release, error) {
	cand, err := m.CandidateInfo(candidateID)
	if err != nil {
		return Release{}, err
	}
	ctx := context.Background()
	if normalized, gErr := validateGrants(cand.Manifest, grants); gErr == nil {
		if prev, _, rErr := m.release(ReleaseRef{Package: PackageRef{Kind: cand.Kind, ID: cand.Manifest.ID}, ReleaseID: cand.Digest}); rErr == nil && !slices.Equal(prev.Grants, normalized) {
			m.runtimeMu.Lock()
			stopErr := m.stopRuntimesLocked(ctx, func(rt *Runtime) bool { return rt.uses(cand.Kind, cand.Manifest.ID) })
			m.runtimeMu.Unlock()
			if stopErr != nil {
				return Release{}, stopErr
			}
		}
	}
	state, err := m.InstallState()
	if err != nil {
		return Release{}, err
	}
	if err := m.WithInstallBatch(ctx, state, []InstallSelection{{CandidateID: candidateID, Grants: grants}}, func(writes []InstallWrite) error {
		for _, w := range writes {
			if _, err := revisionfile.ReplaceIfRevision(ctx, filepath.Join(m.root, filepath.FromSlash(w.Path)), w.Expected, w.Content, defaultFileOpts); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return Release{}, err
	}
	rel, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: cand.Kind, ID: cand.Manifest.ID}, ReleaseID: cand.Digest})
	if err == nil {
		slog.Info("platform_package_installed", "kind", cand.Kind, "package", cand.Manifest.ID, "release", rel.Ref.ReleaseID)
	}
	return rel, err
}

func (m *Manager) publishCandidate(candidate *Candidate, ref ReleaseRef) error {
	destination := m.releasePath(ref)
	if _, err := os.Stat(destination); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	staging, err := stageFiles(filepath.Dir(destination), ".install-", candidate.files)
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	return publishReleaseDirectory(staging, destination)
}

func (m *Manager) releasePath(ref ReleaseRef) string {
	if strings.HasPrefix(ref.ReleaseID, "preview-") {
		return filepath.Join(m.packagePath(ref.Package), "previews", ref.ReleaseID, "package")
	}
	return filepath.Join(m.packagePath(ref.Package), "releases", ref.ReleaseID)
}

func (m *Manager) release(ref ReleaseRef) (Release, Installed, error) {
	if !ref.Package.Kind.valid() {
		return Release{}, Installed{}, failure("INVALID_ARGUMENT", "Invalid package kind")
	}
	if err := validateID(ref.Package.ID); err != nil {
		return Release{}, Installed{}, err
	}
	if rest, ok := strings.CutPrefix(ref.ReleaseID, "preview-"); ok {
		if _, err := uuid.Parse(rest); err != nil {
			return Release{}, Installed{}, failure("INVALID_ARGUMENT", "Invalid preview release")
		}
		item, err := readJSONAs[Installed](filepath.Join(filepath.Dir(m.releasePath(ref)), "release.json"))
		if err != nil {
			return Release{}, Installed{}, err
		}
		if len(item.Releases) != 1 || item.Releases[0].Ref != ref {
			return Release{}, Installed{}, failure("NOT_FOUND", "Preview identity mismatch")
		}
		return item.Releases[0], item, nil
	}
	item, err := readJSONAs[Installed](filepath.Join(m.packagePath(ref.Package), "installed.json"))
	if err == nil && item.ID == ref.Package.ID {
		target := ref.ReleaseID
		if target == "" {
			if item.Removed {
				return Release{}, Installed{}, failure("NOT_FOUND", "Release %s/%s is not installed", ref.Package.ID, ref.ReleaseID)
			}
			target = item.CurrentRelease
		}
		if i := slices.IndexFunc(item.Releases, func(r Release) bool { return r.Ref.ReleaseID == target }); i >= 0 {
			return item.Releases[i], item, nil
		}
	}
	return Release{}, Installed{}, failure("NOT_FOUND", "Release %s/%s is not installed", ref.Package.ID, ref.ReleaseID)
}

func readJSON(p string, out any) error {
	snapshot, err := revisionfile.Read(context.Background(), p)
	if err != nil {
		return err
	}
	if !snapshot.Exists {
		return &os.PathError{Op: "read", Path: p, Err: os.ErrNotExist}
	}
	return json.Unmarshal(snapshot.Content, out)
}

func readJSONAs[T any](p string) (T, error) {
	var out T
	return out, readJSON(p, &out)
}

func writeJSON(p string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeBytes(p, data)
}

func writeBytes(p string, data []byte) error {
	_, err := revisionfile.ReplaceIfRevision(context.Background(), p, "", data, defaultFileOpts)
	return err
}
