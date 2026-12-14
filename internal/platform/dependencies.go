package platform

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
)

type ModelRequirement struct {
	Key      string `json:"key"`
	Kind     string `json:"kind"`
	Required bool   `json:"required"`
}

type PluginPage struct {
	ID        string        `json:"id"`
	PluginID  string        `json:"pluginId"`
	ReleaseID string        `json:"releaseId"`
	Title     LocalizedText `json:"title"`
	Agent     bool          `json:"agent"`
}

type PluginAction struct {
	ID     string             `json:"id"`
	Kind   string             `json:"kind"`
	Title  LocalizedText      `json:"title"`
	Target CommandTarget      `json:"target"`
	Form   *ConfigurationForm `json:"form,omitempty"`
}

type ProjectPlugin struct {
	ID        string             `json:"id"`
	ReleaseID string             `json:"releaseId"`
	Name      LocalizedText      `json:"name"`
	Enabled   bool               `json:"enabled"`
	Problem   *Error             `json:"problem,omitempty"`
	Models    []ModelRequirement `json:"models"`
	Pages     []PluginPage       `json:"pages"`
	Actions   []PluginAction     `json:"actions"`
}

type OpenPluginAction struct {
	ReleaseID  string              `json:"releaseId"`
	PluginID   string              `json:"pluginId"`
	ProjectID  string              `json:"projectId"`
	Context    ContributionContext `json:"context"`
	Kind       string              `json:"kind"`
	ActionID   string              `json:"actionId"`
	ConsumerID string              `json:"consumerId"`
	OpenOptions
}

func (m *Manager) resolveDependencies(manifest Manifest, requested []DependencyPin) ([]DependencyPin, error) {
	installed, err := m.List(Plugin)
	if err != nil {
		return nil, err
	}
	pins, err := resolveAvailableDependencies(manifest, requested, installed)
	if err != nil {
		return nil, err
	}
	for _, command := range manifest.contributions().Commands {
		provider, _, qualified := strings.Cut(command.Target.ID, "/")
		if command.Target.Kind != "tool" || !qualified || provider == manifest.ID {
			continue
		}
		owner, tool, err := m.commandTool(Release{Manifest: manifest}, pins, command.Target.ID)
		if err != nil {
			return nil, err
		}
		if _, err := m.commandForm(owner, tool, ""); err != nil {
			return nil, err
		}
	}
	return pins, nil
}

func resolveAvailableDependencies(manifest Manifest, requested []DependencyPin, installed []Installed) ([]DependencyPin, error) {
	available := make(map[string]Installed, len(installed))
	for _, item := range installed {
		available[item.ID] = item
	}
	chosen := map[string]Release{}
	visiting := map[string]bool{}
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
			if !ok || !item.Enabled || item.Removed {
				return failure("DEPENDENCY_UNAVAILABLE", "Plugin %s is unavailable", dep.PluginID)
			}
			constraint, err := semver.NewConstraint(dep.VersionRange)
			if err != nil {
				return failure("DEPENDENCY_UNAVAILABLE", "Invalid version range: %v", err)
			}
			release, exists := chosen[dep.PluginID]
			if !exists {
				pin := ""
				for _, rp := range requested {
					if rp.PluginID == dep.PluginID {
						pin = rp.ReleaseID
					}
				}
				if pin == "" {
					pin = item.CurrentRelease
				}
				for _, candidate := range item.Releases {
					if v, err := semver.StrictNewVersion(candidate.Manifest.Version); err == nil && constraint.Check(v) && candidate.Ref.ReleaseID == pin {
						release = candidate
						break
					}
				}
			}
			version, parseErr := semver.StrictNewVersion(release.Manifest.Version)
			if parseErr != nil || !constraint.Check(version) {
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
				chosen[dep.PluginID] = release
				visiting[dep.PluginID] = true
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
	releases := map[string]Release{owner.Manifest.ID: owner}
	settings := map[string]map[string]any{}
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

func (m *Manager) modelRequirements(release Release, pins []DependencyPin) ([]ModelRequirement, error) {
	releases := []Release{release}
	for _, pin := range pins {
		dep, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: Plugin, ID: pin.PluginID}, ReleaseID: pin.ReleaseID})
		if err != nil {
			return nil, err
		}
		releases = append(releases, dep)
	}
	result := []ModelRequirement{}
	assistant, requiredAssistant := false, false
	for _, cur := range releases {
		if cur.Ref.Package.Kind == Plugin && !slices.ContainsFunc(cur.Manifest.contributions().Pages, func(p PageContribution) bool { return p.Agent != nil }) {
			req := slices.Contains(cur.Manifest.Permissions.Required, "agents.run")
			assistant = assistant || req || slices.Contains(cur.Manifest.Permissions.Optional, "agents.run")
			requiredAssistant = requiredAssistant || req
		}
		for _, slot := range cur.Manifest.ModelSlots {
			key := cur.Manifest.ID + "/" + slot.ID
			if cur.Ref.Package.Kind == Game {
				key = "local:" + slot.ID
			}
			result = append(result, ModelRequirement{Key: key, Kind: slot.Kind, Required: slot.Required})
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
	return readLocaleMaps(release.Manifest.Locales, func(name string) ([]byte, error) { return m.readReleaseFile(release, name) })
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
		if item.Removed || !item.Enabled || item.Problem != nil {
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
	items, err := m.List(Plugin)
	if err != nil {
		return "", err
	}
	var selected Installed
	for _, item := range items {
		if item.ID == pluginID {
			selected = item
			break
		}
	}
	rel, installed, err := m.release(ReleaseRef{Package: PackageRef{Kind: Plugin, ID: pluginID}, ReleaseID: selected.CurrentRelease})
	if err != nil {
		return "", err
	}
	if !installed.Enabled || installed.Removed {
		return "", failure("PERMISSION_DENIED", "Plugin is unavailable")
	}
	for _, page := range rel.Manifest.Contributes.Pages {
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
			ID: item.ID, ReleaseID: item.CurrentRelease,
			Name:    LocalizedText{Chinese: item.ID, English: item.ID},
			Enabled: item.Enabled && !slices.Contains(cfg.Extensions.DisabledPlugins, item.ID),
			Actions: []PluginAction{}, Models: []ModelRequirement{},
		}
		rel, _, problem := m.release(ReleaseRef{Package: PackageRef{Kind: Plugin, ID: item.ID}, ReleaseID: item.CurrentRelease})
		if item.Problem != nil {
			problem = item.Problem
		}
		if problem == nil {
			entry.Name = rel.Manifest.Name
			pins, err := m.resolveDependencies(rel.Manifest, nil)
			problem = err
			if problem == nil {
				_, _, problem = m.pluginBindings(rel, pins)
			}
			if problem == nil {
				entry.Models, problem = m.modelRequirements(rel, pins)
			}
			if entry.Pages, err = m.pluginPages(rel); problem == nil {
				problem = err
			}
			if entry.Actions, err = m.pluginActions(rel, pins, scene, locale); problem == nil {
				problem = err
			}
			if problem == nil {
				for _, pin := range pins {
					if slices.Contains(cfg.Extensions.DisabledPlugins, pin.PluginID) {
						problem = failure("DEPENDENCY_UNAVAILABLE", "Plugin %s is disabled in this Project", pin.PluginID)
						break
					}
				}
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
	var def ToolDefinition
	if err := decodeJSON(data, &def); err != nil {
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
	if err := localizeFormSchema(form.Schema, labels, locale, toolInputFormSchema); err != nil {
		return nil, err
	}
	return form, nil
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
	for _, tool := range owner.Manifest.contributions().Tools {
		if tool.ID == id {
			return owner, tool, nil
		}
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
	release, _, err := m.currentPackage(Plugin, input.PluginID)
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	if input.ReleaseID != release.Ref.ReleaseID {
		return RuntimeSnapshot{}, failure("DOCUMENT_CONFLICT", "Plugin updated; refresh its actions before opening")
	}
	panelID, viewID, found := "", "", false
	switch input.Kind {
	case "page":
		for _, page := range release.Manifest.contributions().Pages {
			if page.ID == input.ActionID {
				viewID, found = page.ViewID, true
			}
		}
	case "panel":
		panelID = input.ActionID
	case "command":
		for _, cmd := range release.Manifest.contributions().Commands {
			if cmd.ID == input.ActionID && slices.Contains(cmd.Contexts, input.Context) {
				found = true
				if cmd.Target.Kind == "panel" {
					panelID = cmd.Target.ID
				}
			}
		}
	default:
		return RuntimeSnapshot{}, failure("INVALID_ARGUMENT", "Unknown plugin action kind")
	}
	if panelID != "" {
		found = false
		for _, panel := range release.Manifest.contributions().Panels {
			if panel.ID == panelID && slices.Contains(panel.Contexts, input.Context) {
				viewID, found = panel.ViewID, true
			}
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
