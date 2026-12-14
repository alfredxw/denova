package platform

import (
	"archive/zip"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"denova/internal/portablepath"
	"github.com/Masterminds/semver/v3"
	"github.com/google/uuid"
)

type (
	ModelRequirement struct {
		Key      string `json:"key"`
		Kind     string `json:"kind"`
		Required bool   `json:"required"`
	}
	PluginPage struct {
		ID        string        `json:"id"`
		PluginID  string        `json:"pluginId"`
		ReleaseID string        `json:"releaseId"`
		Title     LocalizedText `json:"title"`
		Agent     bool          `json:"agent"`
	}
	PluginAction struct {
		ID     string             `json:"id"`
		Kind   string             `json:"kind"`
		Title  LocalizedText      `json:"title"`
		Target CommandTarget      `json:"target"`
		Form   *ConfigurationForm `json:"form,omitempty"`
	}
	ProjectPlugin struct {
		ID        string             `json:"id"`
		ReleaseID string             `json:"releaseId"`
		Name      LocalizedText      `json:"name"`
		Enabled   bool               `json:"enabled"`
		Problem   *Error             `json:"problem,omitempty"`
		Models    []ModelRequirement `json:"models"`
		Pages     []PluginPage       `json:"pages"`
		Actions   []PluginAction     `json:"actions"`
	}
	OpenPluginAction struct {
		ReleaseID  string              `json:"releaseId"`
		PluginID   string              `json:"pluginId"`
		ProjectID  string              `json:"projectId"`
		Context    ContributionContext `json:"context"`
		Kind       string              `json:"kind"`
		ActionID   string              `json:"actionId"`
		ConsumerID string              `json:"consumerId"`
		OpenOptions
	}
	CreateInstance struct {
		GameID      string            `json:"gameId"`
		ReleaseID   string            `json:"releaseId"`
		Title       string            `json:"title"`
		ProjectID   string            `json:"projectId,omitempty"`
		StoryID     string            `json:"storyId,omitempty"`
		StoryOrigin string            `json:"storyOrigin,omitempty"`
		Setup       map[string]any    `json:"setup"`
		Models      map[string]string `json:"models"`
	}
	PackageAvailability struct {
		Enabled bool `json:"enabled"`
		Removed bool `json:"removed"`
	}
)

// --- Dependency resolution, model requirements & release bindings ---

func (m *Manager) resolveDependencies(manifest Manifest, requested []DependencyPin) ([]DependencyPin, error) {
	installed, err := m.List(Plugin)
	if err != nil {
		return nil, err
	}
	pins, err := resolveAvailableDependencies(manifest, requested, installed)
	if err != nil {
		return nil, err
	}
	for _, cmd := range manifest.contributions().Commands {
		if provider, _, qualified := strings.Cut(cmd.Target.ID, "/"); cmd.Target.Kind == "tool" && qualified && provider != manifest.ID {
			owner, tool, err := m.commandTool(Release{Manifest: manifest}, pins, cmd.Target.ID)
			if err != nil {
				return nil, err
			}
			if _, err := m.commandForm(owner, tool, ""); err != nil {
				return nil, err
			}
		}
	}
	return pins, nil
}

func resolveAvailableDependencies(manifest Manifest, requested []DependencyPin, installed []Installed) ([]DependencyPin, error) {
	available := make(map[string]Installed, len(installed))
	for _, item := range installed {
		available[item.ID] = item
	}
	chosen, visiting := map[string]Release{}, map[string]bool{}
	if manifest.Contributes != nil {
		visiting[manifest.ID] = true
	}
	var visit func(Manifest) error
	visit = func(parent Manifest) error {
		for _, dep := range parent.Requires {
			if visiting[dep.PluginID] {
				return failure("DEPENDENCY_UNAVAILABLE", "Dependency cycle at %s", dep.PluginID)
			}
			item, ok := available[dep.PluginID]
			if !ok || !item.active() {
				return failure("DEPENDENCY_UNAVAILABLE", "Plugin %s is unavailable", dep.PluginID)
			}
			constraint, err := semver.NewConstraint(dep.VersionRange)
			if err != nil {
				return failure("DEPENDENCY_UNAVAILABLE", "Invalid version range: %v", err)
			}
			release, exists := chosen[dep.PluginID]
			if !exists {
				pin := item.CurrentRelease
				for _, rp := range requested {
					if rp.PluginID == dep.PluginID {
						pin = rp.ReleaseID
					}
				}
				for _, candidate := range item.Releases {
					if v, err := semver.StrictNewVersion(candidate.Manifest.Version); err == nil && constraint.Check(v) && candidate.Ref.ReleaseID == pin {
						release = candidate
						break
					}
				}
			}
			if version, err := semver.StrictNewVersion(release.Manifest.Version); err != nil || !constraint.Check(version) {
				return failure("DEPENDENCY_UNAVAILABLE", "No single selected release of %s satisfies %s", dep.PluginID, dep.VersionRange)
			}
			if err := compatibleManifest(release.Manifest); err != nil {
				return err
			}
			ids := contributionIDs(release.Manifest.contributions())
			for _, id := range dep.Contributions {
				if !slices.Contains(ids, id) {
					return failure("DEPENDENCY_UNAVAILABLE", "Plugin %s has no contribution %s", dep.PluginID, id)
				}
			}
			if !exists {
				chosen[dep.PluginID], visiting[dep.PluginID] = release, true
				if err := visit(release.Manifest); err != nil {
					return err
				}
				delete(visiting, dep.PluginID)
			}
		}
		return nil
	}
	if err := visit(manifest); err != nil {
		return nil, err
	}
	pins := make([]DependencyPin, 0, len(chosen))
	for id, rel := range chosen {
		pins = append(pins, DependencyPin{PluginID: id, ReleaseID: rel.Ref.ReleaseID})
	}
	sort.Slice(pins, func(i, j int) bool { return pins[i].PluginID < pins[j].PluginID })
	for _, pin := range requested {
		if _, ok := chosen[pin.PluginID]; !ok {
			return nil, failure("DEPENDENCY_UNAVAILABLE", "Unneeded dependency pin %s", pin.PluginID)
		}
	}
	return pins, nil
}

func contributionIDs(c Contributions) []string {
	ids := make([]string, 0, len(c.Tools)+len(c.Toolsets))
	for _, item := range c.Tools {
		ids = append(ids, item.ID)
	}
	for _, item := range c.Toolsets {
		ids = append(ids, item.ID)
	}
	return ids
}

func (m *Manager) pluginBindings(owner Release, pins []DependencyPin) (map[string]Release, map[string]map[string]any, error) {
	releases, settings := map[string]Release{owner.Manifest.ID: owner}, map[string]map[string]any{}
	for _, pin := range pins {
		rel, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: Plugin, ID: pin.PluginID}, ReleaseID: pin.ReleaseID})
		if err != nil {
			return nil, nil, err
		}
		releases[pin.PluginID] = rel
	}
	for id, rel := range releases {
		if err := compatibleManifest(rel.Manifest); err != nil {
			return nil, nil, err
		}
		values, err := m.settingsValues(rel, owner.Ref.Environment(), nil)
		if err != nil {
			return nil, nil, err
		}
		settings[id] = values
	}
	return releases, settings, nil
}

func (m *Manager) resolveReleaseBindings(release Release, disabled []string) ([]DependencyPin, map[string]Release, map[string]map[string]any, error) {
	if err := compatibleManifest(release.Manifest); err != nil {
		return nil, nil, nil, err
	}
	pins, err := m.resolveDependencies(release.Manifest, nil)
	if err != nil {
		return nil, nil, nil, err
	}
	releases, settings, err := m.pluginBindings(release, pins)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, pin := range pins {
		if slices.Contains(disabled, pin.PluginID) {
			return nil, nil, nil, failure("DEPENDENCY_UNAVAILABLE", "Plugin %s is disabled in this Project", pin.PluginID)
		}
	}
	return pins, releases, settings, nil
}

func (m *Manager) modelRequirements(release Release, pins []DependencyPin) ([]ModelRequirement, error) {
	releases := []Release{release}
	for _, pin := range pins {
		dep, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: Plugin, ID: pin.PluginID}, ReleaseID: pin.ReleaseID})
		if err != nil {
			return nil, err
		}
		releases = append(releases, dep)
	}
	result, assistant, requiredAssistant := []ModelRequirement{}, false, false
	for _, cur := range releases {
		if cur.Ref.Package.Kind == Plugin && !slices.ContainsFunc(cur.Manifest.contributions().Pages, func(p PageContribution) bool { return p.Agent != nil }) {
			req := slices.Contains(cur.Manifest.Permissions.Required, "agents.run")
			assistant = assistant || req || slices.Contains(cur.Manifest.Permissions.Optional, "agents.run")
			requiredAssistant = requiredAssistant || req
		}
		for _, slot := range cur.Manifest.ModelSlots {
			result = append(result, ModelRequirement{Key: modelSlotKey(cur.Ref.Package.Kind, cur.Manifest.ID, slot.ID), Kind: slot.Kind, Required: slot.Required})
		}
	}
	if release.Manifest.Game != nil && slices.Contains(release.Manifest.Game.Uses.Agents, "builtin/assistant") {
		assistant, requiredAssistant = true, true
	}
	if assistant {
		result = append(result, ModelRequirement{Key: "builtin/assistant", Kind: "text", Required: requiredAssistant})
	}
	return result, nil
}

func (m *Manager) validateModels(release Release, pins []DependencyPin, projectID string, models map[string]string) error {
	slots, err := m.modelRequirements(release, pins)
	if err != nil {
		return err
	}
	for _, slot := range slots {
		if slot.Required && (projectID == "" || models[slot.Key] == "") {
			return failure("NOT_CONFIGURED", "Select a Project and model for %s", slot.Key)
		}
	}
	return nil
}

func (m *Manager) ExportDependencies(manifest Manifest) ([]DependencyPin, error) {
	return m.resolveDependencies(manifest, nil)
}

// --- Plugin pages & UI contributions ---

func (m *Manager) readReleaseLocales(release Release) (map[string]map[string]json.RawMessage, error) {
	return readLocaleMaps(release.Manifest.Locales, m.releaseReader(release))
}

func (m *Manager) pluginPages(release Release) ([]PluginPage, error) {
	labels, err := m.readReleaseLocales(release)
	if err != nil {
		return nil, err
	}
	pages := []PluginPage{}
	for _, page := range release.Manifest.contributions().Pages {
		pages = append(pages, PluginPage{ID: page.ID, PluginID: release.Manifest.ID, ReleaseID: release.Ref.ReleaseID, Title: localizedTitle(labels, page.TitleKey), Agent: page.Agent != nil})
	}
	return pages, nil
}

func (m *Manager) PluginPages() ([]PluginPage, error) {
	installed, err := m.List(Plugin)
	if err != nil {
		return nil, err
	}
	pages := []PluginPage{}
	for _, item := range installed {
		if !item.active() || item.Problem != nil {
			continue
		}
		rel, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: Plugin, ID: item.ID}, ReleaseID: item.CurrentRelease})
		if err != nil {
			return nil, err
		}
		entries, err := m.pluginPages(rel)
		if err != nil {
			return nil, err
		}
		pages = append(pages, entries...)
	}
	return pages, nil
}

func (m *Manager) PageInstructions(projectID, pluginID, pageID string) (string, error) {
	if _, _, err := m.registry.Resolve(projectID, true); err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg, err := m.ProjectConfiguration(projectID)
	if err != nil {
		return "", err
	}
	if slices.Contains(cfg.Extensions.DisabledPlugins, pluginID) {
		return "", failure("PERMISSION_DENIED", "Plugin is disabled in this Project")
	}
	rel, installed, err := m.release(ReleaseRef{Package: PackageRef{Kind: Plugin, ID: pluginID}})
	if err != nil {
		return "", err
	}
	if !installed.active() {
		return "", failure("PERMISSION_DENIED", "Plugin is unavailable")
	}
	for _, page := range rel.Manifest.contributions().Pages {
		if page.ID == pageID && page.Agent != nil {
			return page.Agent.Instructions, nil
		}
	}
	return "", failure("NOT_FOUND", "Plugin page assistant is unavailable")
}

func (m *Manager) ProjectPlugins(projectID string, scene ContributionContext, locale string) ([]ProjectPlugin, error) {
	if err := validContexts([]ContributionContext{scene}, true); err != nil {
		return nil, err
	}
	cfg, err := m.ProjectConfiguration(projectID)
	if err != nil {
		return nil, err
	}
	installed, err := m.List(Plugin)
	if err != nil {
		return nil, err
	}
	result := []ProjectPlugin{}
	for _, item := range installed {
		if item.Removed {
			continue
		}
		entry := ProjectPlugin{
			ID: item.ID, ReleaseID: item.CurrentRelease, Name: LocalizedText{Chinese: item.ID, English: item.ID},
			Enabled: item.Enabled && !slices.Contains(cfg.Extensions.DisabledPlugins, item.ID),
			Actions: []PluginAction{}, Models: []ModelRequirement{},
		}
		var problem error
		if item.Problem != nil {
			problem = item.Problem
		} else if rel, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: Plugin, ID: item.ID}, ReleaseID: item.CurrentRelease}); err != nil {
			problem = err
		} else {
			entry.Name = rel.Manifest.Name
			var pins []DependencyPin
			if pins, _, _, problem = m.resolveReleaseBindings(rel, cfg.Extensions.DisabledPlugins); problem == nil {
				entry.Models, problem = m.modelRequirements(rel, pins)
			}
			if problem == nil {
				entry.Pages, problem = m.pluginPages(rel)
			}
			if problem == nil {
				entry.Actions, problem = m.pluginActions(rel, pins, scene, locale)
			}
		}
		if problem != nil {
			_, entry.Problem = ErrorResponse(problem)
		}
		result = append(result, entry)
	}
	return result, nil
}

func (m *Manager) pluginActions(release Release, pins []DependencyPin, scene ContributionContext, locale string) ([]PluginAction, error) {
	labels, err := m.readReleaseLocales(release)
	if err != nil {
		return nil, err
	}
	actions := []PluginAction{}
	for _, panel := range release.Manifest.contributions().Panels {
		if slices.Contains(panel.Contexts, scene) {
			actions = append(actions, PluginAction{ID: panel.ID, Kind: "panel", Title: localizedTitle(labels, panel.TitleKey), Target: CommandTarget{Kind: "panel", ID: panel.ID}})
		}
	}
	for _, cmd := range release.Manifest.contributions().Commands {
		if !slices.Contains(cmd.Contexts, scene) {
			continue
		}
		action := PluginAction{ID: cmd.ID, Kind: "command", Title: localizedTitle(labels, cmd.TitleKey), Target: cmd.Target}
		if cmd.Target.Kind == "tool" {
			owner, tool, err := m.commandTool(release, pins, cmd.Target.ID)
			if err != nil {
				return actions, err
			}
			form, err := m.commandForm(owner, tool, locale)
			if err != nil {
				return actions, err
			}
			action.Form, action.Target.ID = form, owner.Manifest.ID+"/"+tool.ID
		}
		actions = append(actions, action)
	}
	return actions, nil
}

func (m *Manager) commandForm(owner Release, tool Tool, locale string) (*ConfigurationForm, error) {
	data, err := m.readReleaseFile(owner, tool.Definition)
	if err != nil {
		return nil, err
	}
	def, err := decodeAs[ToolDefinition](data)
	if err != nil {
		return nil, err
	}
	form := &ConfigurationForm{Defaults: map[string]any{}, UISchema: map[string]any{}}
	if err := json.Unmarshal(def.InputSchema, &form.Schema); err != nil {
		return nil, err
	}
	labels, err := m.readReleaseLocales(owner)
	if err != nil {
		return nil, err
	}
	return form, localizeFormSchema(form.Schema, labels, locale, toolInputFormSchema)
}

func (m *Manager) commandTool(owner Release, pins []DependencyPin, reference string) (Release, Tool, error) {
	provider, id, qualified := strings.Cut(reference, "/")
	if !qualified {
		id, provider = reference, owner.Manifest.ID
	}
	if provider != owner.Manifest.ID {
		idx := slices.IndexFunc(pins, func(pin DependencyPin) bool { return pin.PluginID == provider })
		if idx < 0 {
			return Release{}, Tool{}, failure("DEPENDENCY_UNAVAILABLE", "Command provider %s is unavailable", provider)
		}
		var err error
		if owner, _, err = m.release(ReleaseRef{Package: PackageRef{Kind: Plugin, ID: provider}, ReleaseID: pins[idx].ReleaseID}); err != nil {
			return Release{}, Tool{}, err
		}
	}
	if idx := slices.IndexFunc(owner.Manifest.contributions().Tools, func(t Tool) bool { return t.ID == id }); idx >= 0 {
		return owner, owner.Manifest.contributions().Tools[idx], nil
	}
	return Release{}, Tool{}, failure("DEPENDENCY_UNAVAILABLE", "Command target %s is not a tool", reference)
}

func (m *Manager) OpenPluginAction(ctx context.Context, input OpenPluginAction) (RuntimeSnapshot, error) {
	if input.ConsumerID == "" {
		return RuntimeSnapshot{}, failure("INVALID_ARGUMENT", "A plugin action requires a consumer")
	}
	if err := validContexts([]ContributionContext{input.Context}, true); err != nil {
		return RuntimeSnapshot{}, err
	}
	release, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: Plugin, ID: input.PluginID}})
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	if input.ReleaseID != release.Ref.ReleaseID {
		return RuntimeSnapshot{}, failure("DOCUMENT_CONFLICT", "Plugin updated; refresh its actions before opening")
	}
	c, panelID, viewID, found := release.Manifest.contributions(), "", "", false
	switch input.Kind {
	case "page":
		if i := slices.IndexFunc(c.Pages, func(p PageContribution) bool { return p.ID == input.ActionID }); i >= 0 {
			viewID, found = c.Pages[i].ViewID, true
		}
	case "panel":
		panelID = input.ActionID
	case "command":
		if i := slices.IndexFunc(c.Commands, func(cmd CommandContribution) bool {
			return cmd.ID == input.ActionID && slices.Contains(cmd.Contexts, input.Context)
		}); i >= 0 {
			found = true
			if c.Commands[i].Target.Kind == "panel" {
				panelID = c.Commands[i].Target.ID
			}
		}
	default:
		return RuntimeSnapshot{}, failure("INVALID_ARGUMENT", "Unknown plugin action kind")
	}
	if panelID != "" {
		if i := slices.IndexFunc(c.Panels, func(p PanelContribution) bool { return p.ID == panelID && slices.Contains(p.Contexts, input.Context) }); i >= 0 {
			viewID, found = c.Panels[i].ViewID, true
		} else {
			found = false
		}
	}
	if !found {
		return RuntimeSnapshot{}, failure("NOT_FOUND", "Plugin action is unavailable in this context")
	}
	cfg, err := m.ProjectConfiguration(input.ProjectID)
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	return m.ActivatePlugin(ctx, ActivatePlugin{
		PluginID: input.PluginID, ReleaseID: release.Ref.ReleaseID,
		Scope: Scope{Kind: "project", ProjectID: input.ProjectID}, Models: cfg.Extensions.Models,
		ConsumerID: input.ConsumerID, ViewID: viewID, OpenOptions: input.OpenOptions,
	})
}

// --- Game instances & package availability ---

func validateTitle(title string) (string, error) {
	if title = strings.TrimSpace(title); title == "" || len(title) > 512 {
		return "", failure("INVALID_ARGUMENT", "Instance title must contain 1..512 bytes")
	}
	return title, nil
}

func (m *Manager) saveInstance(ctx context.Context, inst Instance) error {
	if inst.StoryID != "" {
		return m.stories.SaveBinding(ctx, inst)
	}
	return writeJSON(filepath.Join(m.instancePath(inst.GameID, inst.ID), "instance.json"), inst)
}

func (m *Manager) exportInstanceData(ctx context.Context, inst Instance, writer io.Writer) error {
	if inst.StoryID != "" {
		return m.stories.Export(ctx, inst, writer)
	}
	return zipDirectory(m.instancePath(inst.GameID, inst.ID), writer)
}

func (m *Manager) prepareInstanceRelease(rel Release, requested []DependencyPin, projectID string, setup map[string]any, models map[string]string) ([]DependencyPin, map[string]any, error) {
	if rel.Manifest.APIMajor != APIMajor {
		return nil, nil, failure("API_INCOMPATIBLE", "Game requires API %d", rel.Manifest.APIMajor)
	}
	pins, err := m.resolveDependencies(rel.Manifest, requested)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := m.gameSetup(rel, setup)
	if err != nil {
		return nil, nil, err
	}
	return pins, cfg, m.validateModels(rel, pins, projectID, models)
}

func (m *Manager) CreateInstance(req CreateInstance) (Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	release, item, err := m.release(ReleaseRef{Package: PackageRef{Kind: Game, ID: req.GameID}, ReleaseID: req.ReleaseID})
	if err != nil {
		return Instance{}, err
	}
	if !item.active() {
		return Instance{}, failure("DEPENDENCY_UNAVAILABLE", "Game %s is unavailable", item.ID)
	}
	if req.ProjectID != "" {
		if _, _, err := m.registry.Resolve(req.ProjectID, true); err != nil {
			return Instance{}, err
		}
	}
	pins, cfg, err := m.prepareInstanceRelease(release, nil, req.ProjectID, req.Setup, req.Models)
	if err != nil {
		return Instance{}, err
	}
	title, err := validateTitle(req.Title)
	if err != nil {
		return Instance{}, err
	}
	inst := Instance{
		ID: uuid.NewString(), GameID: req.GameID, ReleaseID: req.ReleaseID,
		Title: title, ProjectID: req.ProjectID, Dependencies: pins, Setup: cfg,
		Models: req.Models, Preview: release.Ref.Environment() == "preview", CreatedAt: time.Now().UTC(),
	}
	if inst.Models == nil {
		inst.Models = map[string]string{}
	}
	if release.Manifest.Game.Storage.Kind == "story" {
		if m.stories == nil {
			return Instance{}, failure("UNSUPPORTED", "Story host is unavailable")
		}
		if req.ProjectID == "" {
			return Instance{}, failure("NOT_CONFIGURED", "Select a Project for this Story")
		}
		inst.StoryID = req.StoryID
		opts := StoryBindingOptions{Origin: req.StoryOrigin, ModelProfile: req.Models["local:"+release.Manifest.Game.Story.ModelSlot]}
		if inst, err = m.stories.Bind(context.Background(), inst, opts); err != nil {
			return Instance{}, err
		}
		slog.Info("platform_story_instance_created", "game", inst.GameID, "instance", inst.ID, "story", inst.StoryID)
		return inst, nil
	}
	if req.StoryID != "" {
		return Instance{}, failure("INVALID_ARGUMENT", "Only Story games can bind an existing Story")
	}
	if err := os.MkdirAll(filepath.Join(m.instancePath(inst.GameID, inst.ID), "data"), 0o700); err != nil {
		return Instance{}, err
	}
	if err := m.saveInstance(context.Background(), inst); err != nil {
		return Instance{}, err
	}
	slog.Info("platform_game_instance_created", "game", inst.GameID, "instance", inst.ID, "preview", inst.Preview)
	return inst, nil
}

func (m *Manager) RenameInstance(id, title string) (Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	title, err := validateTitle(title)
	if err != nil {
		return Instance{}, err
	}
	inst, err := m.Instance(id)
	if err != nil {
		return Instance{}, err
	}
	inst.Title = title
	if err := m.saveInstance(context.Background(), inst); err != nil {
		return Instance{}, err
	}
	slog.Info("platform_instance_renamed", "instance", id, "story", inst.StoryID != "")
	return inst, nil
}

func (m *Manager) UpgradeInstance(ctx context.Context, id, releaseID string, pins []DependencyPin) (Instance, error) {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	if err := m.stopLocked(ctx, id); err != nil {
		return Instance{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	inst, err := m.Instance(id)
	if err != nil {
		return Instance{}, err
	}
	old, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: Game, ID: inst.GameID}, ReleaseID: inst.ReleaseID})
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
	if pins == nil {
		pins = inst.Dependencies
	}
	deps, cfg, err := m.prepareInstanceRelease(next, pins, inst.ProjectID, inst.Setup, inst.Models)
	if err != nil {
		return Instance{}, err
	}
	if _, err := m.backupInstance(inst); err != nil {
		return Instance{}, err
	}
	inst.Setup = cfg
	if err := m.checkUpgrade(ctx, inst, next, deps); err != nil {
		return Instance{}, err
	}
	inst.ReleaseID, inst.Dependencies = releaseID, deps
	if err := m.saveInstance(ctx, inst); err != nil {
		return Instance{}, err
	}
	slog.Info("platform_instance_upgraded", "instance", id, "release", releaseID, "story", inst.StoryID != "")
	return inst, nil
}

func (m *Manager) checkUpgrade(ctx context.Context, inst Instance, rel Release, pins []DependencyPin) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := ".upgrade-" + uuid.NewString()
	dir := m.instancePath(inst.GameID, id)
	defer os.RemoveAll(dir)
	if inst.StoryID == "" {
		src := filepath.Join(m.instancePath(inst.GameID, inst.ID), "data")
		if err := portablepath.PreflightTree(src); err != nil {
			return err
		}
		if err := os.CopyFS(filepath.Join(dir, "data"), os.DirFS(src)); err != nil {
			return err
		}
	}
	rt, err := m.startRuntime(id, rel, Scope{Kind: "upgrade", InstanceID: id, ProjectID: inst.ProjectID}, pins, RuntimeConfiguration{Setup: inst.Setup}, inst.Models, OpenOptions{ParentOrigin: "http://127.0.0.1"})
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
	inst, err := m.Instance(id)
	if err != nil {
		return err
	}
	return m.exportInstanceData(ctx, inst, writer)
}

func (m *Manager) RemoveInstance(ctx context.Context, id string) (string, error) {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	if err := m.stopLocked(ctx, id); err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	inst, err := m.Instance(id)
	if err != nil {
		return "", err
	}
	backup, err := m.backupInstance(inst)
	if err != nil {
		return "", err
	}
	if inst.StoryID != "" {
		err = m.stories.RemoveBinding(ctx, inst)
	} else {
		err = os.RemoveAll(m.instancePath(inst.GameID, id))
	}
	if err != nil {
		return "", err
	}
	slog.Info("platform_instance_removed", "instance", id, "backup", backup, "story", inst.StoryID != "")
	return backup, nil
}

func (m *Manager) backupInstance(inst Instance) (string, error) {
	relative := "games/" + inst.GameID + "/backups/" + inst.ID + "-" + uuid.NewString() + ".zip"
	p := filepath.Join(m.root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	file, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	err = m.exportInstanceData(context.Background(), inst, file)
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

func zipDirectory(dir string, writer io.Writer) error {
	if err := portablepath.PreflightTree(dir); err != nil {
		return err
	}
	archive := zip.NewWriter(writer)
	err := filepath.WalkDir(dir, func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		target, err := archive.Create(filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(target, f)
		return err
	})
	if closeErr := archive.Close(); err == nil {
		err = closeErr
	}
	return err
}

func (m *Manager) SetAvailability(ctx context.Context, kind Kind, id string, state PackageAvailability) error {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	if state.Removed || !state.Enabled {
		if err := m.stopRuntimesLocked(ctx, func(rt *Runtime) bool { return rt.uses(kind, id) }); err != nil {
			return err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	items, err := m.List(kind)
	if err != nil {
		return err
	}
	idx := slices.IndexFunc(items, func(item Installed) bool { return item.ID == id })
	if idx < 0 {
		return failure("NOT_FOUND", "Package %s is not installed", id)
	}
	restoring := items[idx].Removed && !state.Removed
	items[idx].Enabled, items[idx].Removed = state.Enabled && !state.Removed, state.Removed
	if kind == Plugin && restoring {
		if err := validatePluginToolNames(items); err != nil {
			return err
		}
	}
	if err := m.saveInstalled(kind, items[idx]); err != nil {
		return err
	}
	slog.Info("platform_package_availability_changed", "kind", kind, "package", id, "enabled", items[idx].Enabled, "removed", state.Removed)
	return nil
}
