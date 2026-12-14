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
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"denova/internal/platform/assets"
	"denova/internal/portablepath"
	"denova/internal/project"
	"denova/internal/revisionfile"
	"github.com/google/uuid"
)

const (
	MaxCoverBytes = 4 << 20
	BuiltinGameID = "builtin.story"
)

type Candidate struct {
	Source   *GitHubSource `json:"source,omitempty"`
	ID       string        `json:"candidateId"`
	Kind     Kind          `json:"kind"`
	Manifest Manifest      `json:"manifest"`
	Digest   string        `json:"digest"`
	Files    []string      `json:"files"`
	Bytes    int           `json:"bytes"`
	files    map[string][]byte
	replaces *ReleaseRef
}

type CatalogEntry struct {
	Kind Kind `json:"kind"`
	Installed
	UnavailableReason string `json:"unavailableReason,omitempty"`
}

type GamePreferences struct {
	DefaultGameID string `json:"defaultGameId"`
}

// Manager owns package and instance mutations. Runtime handles and candidate
// bytes are process-local; only stable references enter the data directory.
type Manager struct {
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

func New(root string, registry *project.Registry) *Manager {
	return &Manager{root: root, registry: registry, candidates: map[string]*Candidate{}, runtimes: map[string]*Runtime{}, githubHTTP: newGitHubClient()}
}

// --- Storage & catalog ---

func (m *Manager) packagePath(ref PackageRef) string {
	return filepath.Join(m.root, ref.Kind.directory(), ref.ID)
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
	ids := []string{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if err := validateID(entry.Name()); err != nil {
			slog.Warn("platform_package_directory_invalid", "kind", kind, "directory", entry.Name(), "error", err)
			continue
		}
		if err := portablepath.CheckNoCollision(root, entry.Name()); err != nil {
			return nil, err
		}
		ids = append(ids, entry.Name())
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
		var item Installed
		err := readJSON(filepath.Join(m.packagePath(PackageRef{Kind: kind, ID: id}), "installed.json"), &item)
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

func (m *Manager) instancePath(gameID, id string) string {
	return filepath.Join(m.packagePath(PackageRef{Kind: Game, ID: gameID}), "instances", id)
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
		for _, item := range items {
			if item.ID == id {
				return item, nil
			}
		}
	}
	ids, err := m.packageIDs(Game)
	if err != nil {
		return Instance{}, err
	}
	for _, gameID := range ids {
		var item Instance
		err := readJSON(filepath.Join(m.instancePath(gameID, id), "instance.json"), &item)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return Instance{}, err
		}
		if item.ID != id || item.GameID != gameID {
			return Instance{}, failure("INVALID_PACKAGE", "Instance identity does not match directory")
		}
		return item, nil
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
		managed, err := m.stories.Instances(context.Background())
		if err != nil {
			return nil, err
		}
		items = append(items, managed...)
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
			var item Instance
			if err := readJSON(filepath.Join(m.instancePath(gameID, entry.Name()), "instance.json"), &item); err != nil {
				return nil, err
			}
			if item.ID != entry.Name() || item.GameID != gameID {
				return nil, failure("INVALID_PACKAGE", "Instance identity does not match directory")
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
			release, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: kind, ID: item.ID}, ReleaseID: item.CurrentRelease})
			if item.Problem != nil {
				err = item.Problem
			}
			if err == nil {
				err = compatibleManifest(release.Manifest)
			}
			if err == nil {
				var pins []DependencyPin
				if pins, err = m.resolveDependencies(release.Manifest, nil); err == nil {
					_, _, err = m.pluginBindings(release, pins)
				}
			}
			if err == nil {
				_, err = m.settingsValues(release, "installed", nil)
			}
			if err != nil {
				_, body := ErrorResponse(err)
				entry.UnavailableReason = body.MessageKey
			}
			result = append(result, entry)
		}
	}
	return result, nil
}

func (m *Manager) isAvailableGame(id string) (bool, error) {
	items, err := m.Catalog()
	if err != nil {
		return false, err
	}
	for _, item := range items {
		if item.Kind == Game && item.ID == id && item.Enabled && !item.Removed && item.UnavailableReason == "" {
			return true, nil
		}
	}
	return false, nil
}

func (m *Manager) GamePreferences() (GamePreferences, error) {
	value := GamePreferences{DefaultGameID: BuiltinGameID}
	err := readJSON(filepath.Join(m.root, "games", "preferences.json"), &value)
	if err != nil && !os.IsNotExist(err) {
		return value, err
	}
	if value.DefaultGameID != BuiltinGameID {
		ok, err := m.isAvailableGame(value.DefaultGameID)
		if err != nil {
			return value, err
		}
		if !ok {
			value.DefaultGameID = BuiltinGameID
		}
	}
	return value, nil
}

func (m *Manager) SetDefaultGame(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id != BuiltinGameID {
		ok, err := m.isAvailableGame(id)
		if err != nil {
			return err
		}
		if !ok {
			return failure("DEPENDENCY_UNAVAILABLE", "Default game is unavailable")
		}
	}
	if err := writeJSON(filepath.Join(m.root, "games", "preferences.json"), GamePreferences{DefaultGameID: id}); err != nil {
		return err
	}
	slog.Info("platform_default_game_updated", "game", id)
	return nil
}

// --- Detection, preview, bundle, cover & export ---

func DetectKind(directory string) (Kind, error) {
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
			if name != kind.manifestFile() {
				continue
			}
			if selected != "" {
				return "", failure("INVALID_ARGUMENT", "A package must contain exactly one root manifest")
			}
			selected = kind
		}
	}
	if selected == "" {
		return "", failure("INVALID_ARGUMENT", "No supported extension manifest was found")
	}
	return selected, nil
}

func (m *Manager) PreviewExtensionDirectory(directory string) (Candidate, error) {
	kind, err := DetectKind(directory)
	if err != nil {
		return Candidate{}, err
	}
	return m.PreviewDirectory(kind, directory)
}

func (m *Manager) PreviewExtensionZIP(data []byte) (Candidate, error) {
	if len(data) > MaxPackageBytes {
		return Candidate{}, failure("LIMIT_EXCEEDED", "Archive exceeds package limit")
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return Candidate{}, err
	}
	names := make([]string, len(archive.File))
	for i, file := range archive.File {
		names[i] = file.Name
	}
	kind, err := detectManifestKind(names)
	if err != nil {
		return Candidate{}, err
	}
	return m.PreviewZIP(kind, data)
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
	raw, err := root.ReadFile(kind.manifestFile())
	if err != nil {
		return Candidate{}, err
	}
	var manifest Manifest
	if err := decodeJSON(raw, &manifest); err != nil {
		return Candidate{}, err
	}
	if _, err := root.Stat(Plugin.manifestFile()); err == nil {
		if _, err := root.Stat(Game.manifestFile()); err == nil {
			return Candidate{}, failure("INVALID_ARGUMENT", "A product root cannot have both manifests")
		}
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

func (m *Manager) PreviewBundled(kind Kind, source fs.FS) (Candidate, error) {
	if !kind.valid() {
		return Candidate{}, failure("INVALID_ARGUMENT", "Invalid package kind")
	}
	files, err := readArchiveFiles(source, []string{"."}, MaxFileBytes)
	if err != nil {
		return Candidate{}, err
	}
	if _, exists := files["client.mjs"]; !exists {
		if files["client.mjs"], err = assets.Files().ReadFile("sdk/client.mjs"); err != nil {
			return Candidate{}, err
		}
	}
	total := 0
	for _, data := range files {
		total += len(data)
	}
	if len(files) > MaxPackageFiles || total > MaxPackageBytes {
		return Candidate{}, failure("LIMIT_EXCEEDED", "Bundled package exceeds file or byte limit")
	}
	return m.freeze(kind, files)
}

func (m *Manager) PreviewZIP(kind Kind, raw []byte) (Candidate, error) {
	files, err := readPackageZIP(raw)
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
				selected[name] = data
				found = true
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
		var manifest Manifest
		if err := decodeJSON(raw, &manifest); err != nil {
			return Candidate{}, nil, err
		}
		var err error
		if files, err = filterDistributionFiles(kind, manifest, files, "INVALID_ARGUMENT", "Missing distribution path %s"); err != nil {
			return Candidate{}, nil, err
		}
	}
	candidate, err := m.freeze(kind, files)
	return candidate, files, err
}

func (m *Manager) CandidateFiles(id string) (map[string][]byte, error) {
	m.mu.Lock()
	candidate := m.candidates[id]
	m.mu.Unlock()
	if candidate == nil {
		return nil, failure("NOT_FOUND", "Candidate %s is unavailable", id)
	}
	out := make(map[string][]byte, len(candidate.files))
	for k, v := range candidate.files {
		out[k] = v
	}
	return out, nil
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
		Ref:         ReleaseRef{Package: PackageRef{Kind: candidate.Kind, ID: candidate.Manifest.ID}, ReleaseID: "preview-" + uuid.NewString()},
		Manifest:    candidate.Manifest,
		Digest:      candidate.Digest,
		InstalledAt: time.Now().UTC(),
		Grants:      slices.Clone(grants),
	}
	directory := m.releasePath(release.Ref)
	if err := m.publishCandidate(candidate, release.Ref); err != nil {
		return Release{}, err
	}
	installed := Installed{ID: candidate.Manifest.ID, Enabled: true, CurrentRelease: release.Ref.ReleaseID, Grants: slices.Clone(grants), Releases: []Release{release}}
	if err := writeJSON(filepath.Join(filepath.Dir(directory), "release.json"), installed); err != nil {
		_ = os.RemoveAll(filepath.Dir(directory))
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
	if err := writePackageArchive(checked, writer); err != nil {
		return err
	}
	slog.Info("platform_package_exported", "kind", ref.Package.Kind, "package", ref.Package.ID, "release", ref.ReleaseID)
	return nil
}

func coverContentType(data []byte) (string, error) {
	if len(data) > MaxCoverBytes {
		return "", failure("LIMIT_EXCEEDED", "Game cover exceeds %d bytes", MaxCoverBytes)
	}
	ct := http.DetectContentType(data)
	switch ct {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return ct, nil
	default:
		return "", failure("INVALID_ARGUMENT", "Game cover must be a PNG, JPEG, GIF or WebP image")
	}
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
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, MaxCoverBytes+1))
	if err != nil {
		return nil, "", err
	}
	contentType, err := coverContentType(data)
	return data, contentType, err
}

// --- Archive I/O, freeze & install ---

func readArchiveFiles(root fs.FS, paths []string, fileLimit int) (map[string][]byte, error) {
	files := map[string][]byte{}
	total := 0
	for _, p := range paths {
		if p != "." {
			if err := portablepath.Validate(p); err != nil {
				return nil, failure("INVALID_ARGUMENT", "%v", err)
			}
		}
		err := fs.WalkDir(root, p, func(name string, entry fs.DirEntry, walkErr error) error {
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
			data, err := io.ReadAll(io.LimitReader(file, int64(fileLimit)+1))
			_ = file.Close()
			if err != nil {
				return err
			}
			if len(data) > fileLimit || total+len(data) > MaxPackageBytes {
				return failure("LIMIT_EXCEEDED", "Package changed beyond byte limit")
			}
			files[name] = data
			total += len(data)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

func readPackageZIP(raw []byte) (map[string][]byte, error) {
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
	return readPackageEntries(reader.File, MaxFileBytes)
}

func readPackageEntries(entries []*zip.File, fileLimit int) (map[string][]byte, error) {
	files := map[string][]byte{}
	seen := map[string]bool{}
	total := 0
	for _, file := range entries {
		name := strings.TrimSuffix(file.Name, "/")
		if err := portablepath.Validate(name); err != nil {
			return nil, failure("INVALID_ARGUMENT", "%v", err)
		}
		if seen[portablepath.FoldKey(name)] {
			return nil, failure("INVALID_ARGUMENT", "Duplicate or case-conflicting ZIP path %s", name)
		}
		seen[portablepath.FoldKey(name)] = true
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
		data, err := io.ReadAll(io.LimitReader(stream, int64(fileLimit)+1))
		_ = stream.Close()
		if err != nil {
			return nil, err
		}
		total += len(data)
		if len(data) > fileLimit || total > MaxPackageBytes {
			return nil, failure("LIMIT_EXCEEDED", "Archive exceeds byte limits")
		}
		files[name] = data
	}
	if _, err := packageFileNames(files); err != nil {
		return nil, err
	}
	return files, nil
}

func packageFileNames(files map[string][]byte) ([]string, error) {
	names := make([]string, 0, len(files))
	seen := map[string]string{}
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
	digest := sha256.New()
	total := 0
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

func (m *Manager) DiscardCandidate(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.candidates, id)
}

func (m *Manager) ExportCandidate(id string, writer io.Writer) error {
	m.mu.Lock()
	candidate := m.candidates[id]
	m.mu.Unlock()
	if candidate == nil {
		return failure("NOT_FOUND", "Candidate %s is unavailable", id)
	}
	return writePackageArchive(*candidate, writer)
}

func writePackageArchive(candidate Candidate, writer io.Writer) error {
	archive := zip.NewWriter(writer)
	for _, name := range candidate.Files {
		entry, err := archive.Create(name)
		if err != nil {
			_ = archive.Close()
			return err
		}
		if _, err := entry.Write(candidate.files[name]); err != nil {
			_ = archive.Close()
			return err
		}
	}
	return archive.Close()
}

func (m *Manager) Install(candidateID string, grants []string) (Release, error) {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	candidate := m.candidates[candidateID]
	if candidate == nil {
		return Release{}, failure("NOT_FOUND", "Candidate %s is unavailable", candidateID)
	}
	manifest := candidate.Manifest
	grants, err := validateGrants(manifest, grants)
	if err != nil {
		return Release{}, err
	}
	if _, err := m.resolveDependencies(manifest, nil); err != nil {
		return Release{}, err
	}
	items, err := m.List(candidate.Kind)
	if err != nil {
		return Release{}, err
	}
	index := slices.IndexFunc(items, func(item Installed) bool { return item.ID == manifest.ID })
	if candidate.replaces != nil && (index < 0 || items[index].Removed || items[index].CurrentRelease != candidate.replaces.ReleaseID) {
		return Release{}, failure("DOCUMENT_CONFLICT", "Installed package changed while its update was being reviewed")
	}
	if candidate.Kind == Plugin {
		if err := validatePluginToolNames(items, manifest); err != nil {
			return Release{}, err
		}
	}
	if index < 0 {
		items = append(items, Installed{ID: manifest.ID, Releases: []Release{}})
		index = len(items) - 1
	}
	release := Release{Ref: ReleaseRef{Package: PackageRef{Kind: candidate.Kind, ID: manifest.ID}, ReleaseID: candidate.Digest}, Manifest: manifest, Digest: candidate.Digest, InstalledAt: time.Now().UTC(), Grants: slices.Clone(grants)}
	for priorIndex, prior := range items[index].Releases {
		if prior.Digest != candidate.Digest {
			continue
		}
		release = prior
		if !slices.Equal(prior.Grants, grants) {
			for id, rt := range m.runtimes {
				if rt.uses(candidate.Kind, manifest.ID) {
					if err := m.stopLocked(context.Background(), id); err != nil {
						return Release{}, err
					}
				}
			}
			release.Grants = grants
			items[index].Releases[priorIndex] = release
		}
	}
	if err := m.publishCandidate(candidate, release.Ref); err != nil {
		return Release{}, err
	}
	if !slices.ContainsFunc(items[index].Releases, func(r Release) bool { return r.Digest == release.Digest }) {
		items[index].Releases = append(items[index].Releases, release)
	}
	settings := m.settingsPath(release.Ref)
	if _, err := os.Stat(settings); os.IsNotExist(err) && items[index].CurrentRelease != "" {
		previous := ReleaseRef{Package: release.Ref.Package, ReleaseID: items[index].CurrentRelease}
		if raw, err := os.ReadFile(m.settingsPath(previous)); err == nil {
			if err := writeBytes(settings, raw); err != nil {
				return Release{}, err
			}
		} else if !os.IsNotExist(err) {
			return Release{}, err
		}
	} else if err != nil && !os.IsNotExist(err) {
		return Release{}, err
	}
	items[index].CurrentRelease, items[index].Source, items[index].Enabled, items[index].Removed, items[index].Grants = release.Ref.ReleaseID, candidate.Source, true, false, slices.Clone(grants)
	if err := m.saveInstalled(candidate.Kind, items[index]); err != nil {
		return Release{}, err
	}
	slog.Info("platform_package_installed", "kind", candidate.Kind, "package", manifest.ID, "release", release.Ref.ReleaseID)
	return release, nil
}

func (m *Manager) publishCandidate(candidate *Candidate, ref ReleaseRef) error {
	destination := m.releasePath(ref)
	if _, err := os.Stat(destination); os.IsNotExist(err) {
		parent := filepath.Dir(destination)
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return err
		}
		staging, err := os.MkdirTemp(parent, ".install-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(staging)
		for _, name := range candidate.Files {
			p := filepath.Join(staging, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				return err
			}
			if err := writeBytes(p, candidate.files[name]); err != nil {
				return err
			}
		}
		return publishReleaseDirectory(staging, destination)
	} else if err != nil {
		return err
	}
	return nil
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
	if strings.HasPrefix(ref.ReleaseID, "preview-") {
		if _, err := uuid.Parse(strings.TrimPrefix(ref.ReleaseID, "preview-")); err != nil {
			return Release{}, Installed{}, failure("INVALID_ARGUMENT", "Invalid preview release")
		}
		var item Installed
		if err := readJSON(filepath.Join(filepath.Dir(m.releasePath(ref)), "release.json"), &item); err != nil {
			return Release{}, Installed{}, err
		}
		if len(item.Releases) != 1 || item.Releases[0].Ref != ref {
			return Release{}, Installed{}, failure("NOT_FOUND", "Preview identity mismatch")
		}
		return item.Releases[0], item, nil
	}
	items, err := m.List(ref.Package.Kind)
	if err != nil {
		return Release{}, Installed{}, err
	}
	for _, item := range items {
		if item.ID == ref.Package.ID {
			for _, rel := range item.Releases {
				if rel.Ref.ReleaseID == ref.ReleaseID {
					return rel, item, nil
				}
			}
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

func writeJSON(p string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeBytes(p, data)
}

func writeBytes(p string, data []byte) error {
	_, err := revisionfile.ReplaceIfRevision(context.Background(), p, "", data, revisionfile.Options{FileMode: 0o600, DirectoryMode: 0o700})
	return err
}
