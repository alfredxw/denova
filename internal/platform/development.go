package platform

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"denova/internal/platform/assets"
	"denova/internal/portablepath"
	"github.com/google/uuid"
)

func validateDevelopmentPath(p string) error {
	if p == "." {
		return nil
	}
	return portablepath.Validate(p)
}

func checkDevelopmentLocation(root, relative string) error {
	if relative == "." {
		return nil
	}
	return portablepath.CheckNoCollision(root, relative)
}

type Development struct {
	Source       *GitHubSource `json:"source,omitempty"`
	ID           string        `json:"developmentId"`
	Kind         Kind          `json:"kind"`
	ProjectID    string        `json:"projectId"`
	RelativePath string        `json:"relativePath"`
}

type DevelopmentSource struct {
	Development
	ProjectName string    `json:"projectName"`
	Manifest    *Manifest `json:"manifest,omitempty"`
	MessageKey  string    `json:"messageKey,omitempty"`
}

type CreateDevelopment struct {
	Kind         Kind          `json:"kind"`
	ProjectID    string        `json:"projectId"`
	RelativePath string        `json:"relativePath"`
	ID           string        `json:"id"`
	Name         LocalizedText `json:"name"`
}

func (m *Manager) Developments() ([]Development, error) {
	projects, err := m.registry.List(false)
	if err != nil {
		return nil, err
	}
	items := []Development{}
	for _, record := range projects {
		layout, err := m.registry.Layout(record)
		if err != nil {
			return nil, err
		}
		var linked []Development
		if err := readJSON(filepath.Join(layout.StoreRoot, "development.json"), &linked); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		items = append(items, linked...)
		if !slices.ContainsFunc(linked, func(item Development) bool { return item.RelativePath == "." }) {
			if kind, err := DetectKind(layout.ContentRoot); err == nil {
				items = append(items, Development{ID: record.ID, Kind: kind, ProjectID: record.ID, RelativePath: "."})
			}
		}
	}
	return items, nil
}

func (m *Manager) DevelopmentSources() ([]DevelopmentSource, error) {
	items, err := m.Developments()
	if err != nil {
		return nil, err
	}
	result := make([]DevelopmentSource, 0, len(items))
	for _, item := range items {
		source := DevelopmentSource{Development: item}
		record, layout, err := m.registry.Resolve(item.ProjectID, true)
		if err == nil {
			source.ProjectName = record.Name
			err = validateDevelopmentPath(item.RelativePath)
		}
		if err == nil {
			source.Manifest, err = readSourceManifest(filepath.Join(layout.ContentRoot, filepath.FromSlash(item.RelativePath)), item.Kind)
		}
		if err != nil {
			source.MessageKey = "platform.sourceInvalid"
			slog.Warn("platform_source_read_failed", "project", item.ProjectID, "source", item.RelativePath, "error", err)
		}
		result = append(result, source)
	}
	return result, nil
}

func readSourceManifest(directory string, kind Kind) (*Manifest, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.Open(kind.manifestFile())
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, MaxDefinitionBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxDefinitionBytes {
		return nil, failure("LIMIT_EXCEEDED", "Source manifest exceeds the definition size limit")
	}
	var manifest Manifest
	if err := decodeJSON(data, &manifest); err != nil {
		return nil, err
	}
	return &manifest, nil
}

func (m *Manager) Development(id string) (Development, string, error) {
	items, err := m.Developments()
	if err != nil {
		return Development{}, "", err
	}
	for _, item := range items {
		if item.ID != id {
			continue
		}
		_, layout, err := m.registry.Resolve(item.ProjectID, true)
		if err != nil {
			return Development{}, "", err
		}
		if err := validateDevelopmentPath(item.RelativePath); err != nil {
			return Development{}, "", err
		}
		return item, filepath.Join(layout.ContentRoot, filepath.FromSlash(item.RelativePath)), nil
	}
	return Development{}, "", failure("NOT_FOUND", "Development binding is unavailable")
}

func (m *Manager) LinkDevelopment(kind Kind, projectID, relative string) (Development, error) {
	if !kind.valid() {
		return Development{}, failure("INVALID_ARGUMENT", "Invalid development kind")
	}
	if err := validateDevelopmentPath(relative); err != nil {
		return Development{}, failure("INVALID_ARGUMENT", "%v", err)
	}
	_, layout, err := m.registry.Resolve(projectID, true)
	if err != nil {
		return Development{}, err
	}
	if err := checkDevelopmentLocation(layout.ContentRoot, relative); err != nil {
		return Development{}, failure("INVALID_ARGUMENT", "%v", err)
	}
	root, err := os.OpenRoot(layout.ContentRoot)
	if err != nil {
		return Development{}, err
	}
	defer root.Close()
	file, err := root.Open(filepath.ToSlash(filepath.Join(relative, kind.manifestFile())))
	if err != nil {
		return Development{}, err
	}
	_ = file.Close()
	if relative == "." {
		return Development{ID: projectID, Kind: kind, ProjectID: projectID, RelativePath: "."}, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p := filepath.Join(layout.StoreRoot, "development.json")
	items := []Development{}
	if err := readJSON(p, &items); err != nil && !os.IsNotExist(err) {
		return Development{}, err
	}
	for _, item := range items {
		if item.RelativePath == relative {
			if item.Kind != kind {
				return Development{}, failure("INVALID_ARGUMENT", "Directory is already linked to another product kind")
			}
			return item, nil
		}
	}
	item := Development{ID: uuid.NewString(), Kind: kind, ProjectID: projectID, RelativePath: relative}
	items = append(items, item)
	return item, writeJSON(p, items)
}

func (m *Manager) CreateDevelopment(request CreateDevelopment) (Development, error) {
	if err := validateID(request.ID); err != nil {
		return Development{}, err
	}
	if err := validateDevelopmentPath(request.RelativePath); err != nil {
		return Development{}, err
	}
	if request.Name.Chinese == "" || request.Name.English == "" {
		return Development{}, failure("INVALID_ARGUMENT", "Both localized names are required")
	}
	if !request.Kind.valid() {
		return Development{}, failure("INVALID_ARGUMENT", "Invalid development kind")
	}
	_, layout, err := m.registry.Resolve(request.ProjectID, true)
	if err != nil {
		return Development{}, err
	}
	if err := checkDevelopmentLocation(layout.ContentRoot, request.RelativePath); err != nil {
		return Development{}, err
	}
	root, err := os.OpenRoot(layout.ContentRoot)
	if err != nil {
		return Development{}, err
	}
	defer root.Close()
	if err := root.MkdirAll(request.RelativePath, 0o700); err != nil {
		return Development{}, err
	}
	directory, err := root.OpenRoot(request.RelativePath)
	if err != nil {
		return Development{}, err
	}
	defer directory.Close()
	entries, err := fs.ReadDir(directory.FS(), ".")
	if err != nil {
		return Development{}, err
	}
	if len(entries) != 0 {
		return Development{}, failure("DOCUMENT_CONFLICT", "Development directory must be empty")
	}
	writeNewFile := func(rel string, data []byte) error {
		if err := directory.MkdirAll(filepath.ToSlash(filepath.Dir(rel)), 0o700); err != nil {
			return err
		}
		file, err := directory.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, writeErr := file.Write(data)
		syncErr := file.Sync()
		closeErr := file.Close()
		if writeErr != nil {
			return writeErr
		}
		if syncErr != nil {
			return syncErr
		}
		return closeErr
	}
	starterRoot := "starters/" + string(request.Kind)
	starterFiles := assets.Files()
	err = fs.WalkDir(starterFiles, starterRoot, func(p string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel := strings.TrimPrefix(p, starterRoot+"/")
		data, err := starterFiles.ReadFile(p)
		if err != nil {
			return err
		}
		if rel == request.Kind.manifestFile() {
			var manifest Manifest
			if err := decodeJSON(data, &manifest); err != nil {
				return err
			}
			manifest.ID, manifest.Name = request.ID, request.Name
			if data, err = json.MarshalIndent(manifest, "", "  "); err != nil {
				return err
			}
		}
		return writeNewFile(rel, data)
	})
	if err != nil {
		return Development{}, err
	}
	shared := []string{"starters/DEVELOPMENT.md", "sdk/client.mjs", "sdk/client.d.mts"}
	if request.Kind == Plugin {
		shared = append(shared, "sdk/runtime.mjs")
	}
	for _, s := range shared {
		data, err := starterFiles.ReadFile(s)
		if err != nil {
			return Development{}, err
		}
		if err := writeNewFile(filepath.Base(s), data); err != nil {
			return Development{}, err
		}
	}
	dev, err := m.LinkDevelopment(request.Kind, request.ProjectID, request.RelativePath)
	if err == nil {
		slog.Info("platform_development_initialized", "kind", request.Kind, "project", request.ProjectID, "package", request.ID)
	}
	return dev, err
}

func (m *Manager) BuildRecipe(id string) (*Command, string, error) {
	item, directory, err := m.Development(id)
	if err != nil {
		return nil, "", err
	}
	var manifest Manifest
	if err := readJSON(filepath.Join(directory, item.Kind.manifestFile()), &manifest); err != nil {
		return nil, "", err
	}
	if manifest.Development == nil || manifest.Development.Build == nil {
		return nil, directory, nil
	}
	command := *manifest.Development.Build
	if strings.TrimSpace(command.Command) == "" || filepath.IsAbs(command.Command) {
		return nil, "", failure("INVALID_ARGUMENT", "Build command must name a host executable")
	}
	return &command, directory, nil
}

func (m *Manager) CheckDevelopment(id string) (Candidate, error) {
	item, directory, err := m.Development(id)
	if err != nil {
		return Candidate{}, err
	}
	return m.PreviewDirectory(item.Kind, directory)
}

func (m *Manager) Impact(kind Kind, id string) ([]string, error) {
	instances, err := m.Instances()
	if err != nil {
		return nil, err
	}
	affected := []string{}
	for _, inst := range instances {
		if kind == Game && inst.GameID == id || kind == Plugin && slices.ContainsFunc(inst.Dependencies, func(pin DependencyPin) bool { return pin.PluginID == id }) {
			affected = append(affected, inst.Title)
		}
	}
	for _, rt := range m.RuntimeSnapshots() {
		if rt.Context.Source.Package == (PackageRef{Kind: kind, ID: id}) && rt.Context.Scope.Kind != "game-instance" {
			affected = append(affected, fmt.Sprintf("%s / %s", rt.Context.Scope.ProjectID, rt.Context.Scope.SessionID))
		}
	}
	return affected, nil
}
