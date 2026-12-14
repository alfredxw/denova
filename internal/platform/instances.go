package platform

import (
	"archive/zip"
	"context"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"denova/internal/portablepath"
	"github.com/google/uuid"
)

type CreateInstance struct {
	GameID      string            `json:"gameId"`
	ReleaseID   string            `json:"releaseId"`
	Title       string            `json:"title"`
	ProjectID   string            `json:"projectId,omitempty"`
	StoryID     string            `json:"storyId,omitempty"`
	StoryOrigin string            `json:"storyOrigin,omitempty"`
	Setup       map[string]any    `json:"setup"`
	Models      map[string]string `json:"models"`
}

type PackageAvailability struct {
	Enabled bool `json:"enabled"`
	Removed bool `json:"removed"`
}

func (m *Manager) CreateInstance(request CreateInstance) (Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	release, item, err := m.release(ReleaseRef{Package: PackageRef{Kind: Game, ID: request.GameID}, ReleaseID: request.ReleaseID})
	if err != nil {
		return Instance{}, err
	}
	if item.Removed || !item.Enabled {
		return Instance{}, failure("DEPENDENCY_UNAVAILABLE", "Game %s is unavailable", item.ID)
	}
	if release.Manifest.APIMajor != APIMajor {
		return Instance{}, failure("API_INCOMPATIBLE", "Game requires API %d", release.Manifest.APIMajor)
	}
	pins, err := m.resolveDependencies(release.Manifest, nil)
	if err != nil {
		return Instance{}, err
	}
	if request.ProjectID != "" {
		if _, _, err := m.registry.Resolve(request.ProjectID, true); err != nil {
			return Instance{}, err
		}
	}
	configuration, err := m.gameSetup(release, request.Setup)
	if err != nil {
		return Instance{}, err
	}
	if err := m.validateModels(release, pins, request.ProjectID, request.Models); err != nil {
		return Instance{}, err
	}
	title := strings.TrimSpace(request.Title)
	if title == "" || len(title) > 512 {
		return Instance{}, failure("INVALID_ARGUMENT", "Instance title must contain 1..512 bytes")
	}
	instance := Instance{
		ID: uuid.NewString(), GameID: request.GameID, ReleaseID: request.ReleaseID,
		Title: title, ProjectID: request.ProjectID, Dependencies: pins, Setup: configuration,
		Models: request.Models, Preview: release.Ref.Environment() == "preview", CreatedAt: time.Now().UTC(),
	}
	if instance.Models == nil {
		instance.Models = map[string]string{}
	}
	if release.Manifest.Game.Storage.Kind == "story" {
		if m.stories == nil {
			return Instance{}, failure("UNSUPPORTED", "Story host is unavailable")
		}
		if request.ProjectID == "" {
			return Instance{}, failure("NOT_CONFIGURED", "Select a Project for this Story")
		}
		instance.StoryID = request.StoryID
		options := StoryBindingOptions{Origin: request.StoryOrigin, ModelProfile: request.Models["local:"+release.Manifest.Game.Story.ModelSlot]}
		if instance, err = m.stories.Bind(context.Background(), instance, options); err != nil {
			return Instance{}, err
		}
		slog.Info("platform_story_instance_created", "game", instance.GameID, "instance", instance.ID, "story", instance.StoryID)
		return instance, nil
	}
	if request.StoryID != "" {
		return Instance{}, failure("INVALID_ARGUMENT", "Only Story games can bind an existing Story")
	}
	if err := os.MkdirAll(filepath.Join(m.instancePath(instance.GameID, instance.ID), "data"), 0o700); err != nil {
		return Instance{}, err
	}
	if err := writeJSON(filepath.Join(m.instancePath(instance.GameID, instance.ID), "instance.json"), instance); err != nil {
		return Instance{}, err
	}
	slog.Info("platform_game_instance_created", "game", instance.GameID, "instance", instance.ID, "preview", instance.Preview)
	return instance, nil
}

func (m *Manager) RenameInstance(id, title string) (Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	title = strings.TrimSpace(title)
	if title == "" || len(title) > 512 {
		return Instance{}, failure("INVALID_ARGUMENT", "Instance title must contain 1..512 bytes")
	}
	instance, err := m.Instance(id)
	if err != nil {
		return Instance{}, err
	}
	instance.Title = title
	if instance.StoryID != "" {
		if err := m.stories.SaveBinding(context.Background(), instance); err != nil {
			return Instance{}, err
		}
		slog.Info("platform_story_instance_renamed", "instance", id)
		return instance, nil
	}
	if err := writeJSON(filepath.Join(m.instancePath(instance.GameID, id), "instance.json"), instance); err != nil {
		return Instance{}, err
	}
	slog.Info("platform_game_instance_renamed", "instance", id)
	return instance, nil
}

func (m *Manager) UpgradeInstance(ctx context.Context, id, releaseID string, pins []DependencyPin) (Instance, error) {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	if err := m.stopLocked(ctx, id); err != nil {
		return Instance{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	instance, err := m.Instance(id)
	if err != nil {
		return Instance{}, err
	}
	old, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: Game, ID: instance.GameID}, ReleaseID: instance.ReleaseID})
	if err != nil {
		return Instance{}, err
	}
	next, _, err := m.release(ReleaseRef{Package: old.Ref.Package, ReleaseID: releaseID})
	if err != nil {
		return Instance{}, err
	}
	if next.Manifest.Game.Storage.SaveFormat == "" || next.Manifest.Game.Storage.SaveFormat != old.Manifest.Game.Storage.SaveFormat {
		return Instance{}, failure("SAVE_INCOMPATIBLE", "Author must declare the same nonempty saveFormat for an instance upgrade")
	}
	if next.Manifest.Game.Storage.Kind != old.Manifest.Game.Storage.Kind {
		return Instance{}, failure("SAVE_INCOMPATIBLE", "Storage ownership cannot change during an upgrade")
	}
	if next.Manifest.APIMajor != APIMajor {
		return Instance{}, failure("API_INCOMPATIBLE", "Target game release requires API %d", next.Manifest.APIMajor)
	}
	if pins == nil {
		pins = instance.Dependencies
	}
	dependencies, err := m.resolveDependencies(next.Manifest, pins)
	if err != nil {
		return Instance{}, err
	}
	configuration, err := m.gameSetup(next, instance.Setup)
	if err != nil {
		return Instance{}, err
	}
	if err := m.validateModels(next, dependencies, instance.ProjectID, instance.Models); err != nil {
		return Instance{}, err
	}
	if _, err := m.backupInstance(instance); err != nil {
		return Instance{}, err
	}
	instance.Setup = configuration
	if err := m.checkUpgrade(ctx, instance, next, dependencies); err != nil {
		return Instance{}, err
	}
	instance.ReleaseID, instance.Dependencies = releaseID, dependencies
	if instance.StoryID != "" {
		if err := m.stories.SaveBinding(ctx, instance); err != nil {
			return Instance{}, err
		}
		slog.Info("platform_story_instance_upgraded", "instance", id, "release", releaseID)
		return instance, nil
	}
	if err := writeJSON(filepath.Join(m.instancePath(instance.GameID, id), "instance.json"), instance); err != nil {
		return Instance{}, err
	}
	slog.Info("platform_game_instance_upgraded", "instance", id, "release", releaseID)
	return instance, nil
}

func (m *Manager) checkUpgrade(ctx context.Context, instance Instance, release Release, pins []DependencyPin) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := ".upgrade-" + uuid.NewString()
	directory := m.instancePath(instance.GameID, id)
	defer os.RemoveAll(directory)
	if instance.StoryID == "" {
		source := filepath.Join(m.instancePath(instance.GameID, instance.ID), "data")
		if err := portablepath.PreflightTree(source); err != nil {
			return err
		}
		if err := filepath.WalkDir(source, func(p string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(source, p)
			if err != nil {
				return err
			}
			target := filepath.Join(directory, "data", rel)
			if entry.IsDir() {
				return os.MkdirAll(target, 0o700)
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			return writeBytes(target, data)
		}); err != nil {
			return err
		}
	}
	rt, err := m.startRuntime(id, release, Scope{Kind: "upgrade", InstanceID: id, ProjectID: instance.ProjectID}, pins, RuntimeConfiguration{Setup: instance.Setup}, instance.Models, OpenOptions{ParentOrigin: "http://127.0.0.1"})
	if err != nil {
		return err
	}
	return rt.close(ctx)
}

func (m *Manager) ExportInstance(ctx context.Context, id string, writer io.Writer) error {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	if err := m.stopLocked(ctx, id); err != nil {
		return err
	}
	instance, err := m.Instance(id)
	if err != nil {
		return err
	}
	if instance.StoryID != "" {
		return m.stories.Export(ctx, instance, writer)
	}
	return zipDirectory(m.instancePath(instance.GameID, id), writer)
}

func (m *Manager) RemoveInstance(ctx context.Context, id string) (string, error) {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	if err := m.stopLocked(ctx, id); err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	instance, err := m.Instance(id)
	if err != nil {
		return "", err
	}
	backup, err := m.backupInstance(instance)
	if err != nil {
		return "", err
	}
	if instance.StoryID != "" {
		if err := m.stories.RemoveBinding(ctx, instance); err != nil {
			return "", err
		}
		slog.Info("platform_story_instance_removed", "instance", id, "backup", backup)
		return backup, nil
	}
	if err := os.RemoveAll(m.instancePath(instance.GameID, id)); err != nil {
		return "", err
	}
	slog.Info("platform_game_instance_removed", "instance", id, "backup", backup)
	return backup, nil
}

func (m *Manager) backupInstance(instance Instance) (string, error) {
	relative := "games/" + instance.GameID + "/backups/" + instance.ID + "-" + uuid.NewString() + ".zip"
	p := filepath.Join(m.root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	file, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	if instance.StoryID != "" {
		err = m.stories.Export(context.Background(), instance, file)
	} else {
		err = zipDirectory(m.instancePath(instance.GameID, instance.ID), file)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(p)
		return "", err
	}
	return relative, nil
}

func zipDirectory(directory string, writer io.Writer) error {
	if err := portablepath.PreflightTree(directory); err != nil {
		return err
	}
	archive := zip.NewWriter(writer)
	err := filepath.WalkDir(directory, func(p string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(directory, p)
		if err != nil {
			return err
		}
		target, err := archive.Create(filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		file, err := os.Open(p)
		if err != nil {
			return err
		}
		defer file.Close()
		_, err = io.Copy(target, file)
		return err
	})
	closeErr := archive.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func (m *Manager) SetAvailability(ctx context.Context, kind Kind, id string, state PackageAvailability) error {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	if state.Removed || !state.Enabled {
		for key, rt := range m.runtimes {
			if rt.uses(kind, id) {
				if err := m.stopLocked(ctx, key); err != nil {
					return err
				}
			}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	items, err := m.List(kind)
	if err != nil {
		return err
	}
	index := slices.IndexFunc(items, func(item Installed) bool { return item.ID == id })
	if index < 0 {
		return failure("NOT_FOUND", "Package %s is not installed", id)
	}
	restoring := items[index].Removed && !state.Removed
	items[index].Enabled = state.Enabled && !state.Removed
	items[index].Removed = state.Removed
	if kind == Plugin && restoring {
		if err := validatePluginToolNames(items); err != nil {
			return err
		}
	}
	if err := m.saveInstalled(kind, items[index]); err != nil {
		return err
	}
	slog.Info("platform_package_availability_changed", "kind", kind, "package", id, "enabled", items[index].Enabled, "removed", state.Removed)
	return nil
}
