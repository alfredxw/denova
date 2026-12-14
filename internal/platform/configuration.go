package platform

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"denova/config"
	"denova/internal/revisionfile"
	toml "github.com/pelletier/go-toml/v2"
	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

type (
	ConfigurationDeclaration struct {
		Schema   string `json:"schema"`
		Defaults string `json:"defaults"`
		UISchema string `json:"uiSchema,omitempty"`
	}
	ConfigurationForm struct {
		Schema   map[string]any `json:"schema"`
		UISchema map[string]any `json:"uiSchema"`
		Defaults map[string]any `json:"defaults"`
	}
	ConfigurationIssue struct {
		Path    []string `json:"path"`
		Keyword string   `json:"keyword"`
	}
	ConfigurationDocument struct {
		Revision  string             `json:"revision"`
		Problem   *Error             `json:"problem,omitempty"`
		ReleaseID string             `json:"releaseId"`
		Form      *ConfigurationForm `json:"form"`
		Overrides map[string]any     `json:"overrides"`
		Values    map[string]any     `json:"values"`
	}
	ConfigurationInput struct {
		ExpectedRevision string         `json:"expectedRevision"`
		ReleaseID        string         `json:"releaseId"`
		Overrides        map[string]any `json:"overrides"`
	}
	RuntimeSetupDocument struct {
		ConfigurationDocument
		Models []ModelRequirement `json:"models"`
	}
	PackagePermissions struct {
		ReleaseID string   `json:"releaseId"`
		Grants    []string `json:"grants"`
	}
	ProjectConfiguration struct {
		Revision   string                   `json:"revision"`
		Extensions config.ExtensionSettings `json:"extensions"`
	}
	ProjectConfigurationInput struct {
		ExpectedRevision string                   `json:"expectedRevision"`
		Extensions       config.ExtensionSettings `json:"extensions"`
	}
	formSchemaPurpose int
)

const (
	configurationFormSchema formSchemaPurpose = iota
	toolInputFormSchema
)

func configurationValues(value any) (any, error) {
	const maxSafeInt = 9007199254740991
	switch v := value.(type) {
	case map[string]any:
		res := make(map[string]any, len(v))
		for k, item := range v {
			parsed, err := configurationValues(item)
			if err != nil {
				return nil, err
			}
			res[k] = parsed
		}
		return res, nil
	case []any:
		res := make([]any, len(v))
		for i, item := range v {
			parsed, err := configurationValues(item)
			if err != nil {
				return nil, err
			}
			res[i] = parsed
		}
		return res, nil
	case string, bool:
		return v, nil
	case int:
		return configurationValues(int64(v))
	case int64:
		if v > maxSafeInt || v < -maxSafeInt {
			return nil, failure("INVALID_CONFIGURATION", "Integer exceeds the browser's exact range")
		}
		return float64(v), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > maxSafeInt {
			return nil, failure("INVALID_CONFIGURATION", "Configuration numbers must be finite and safely representable")
		}
		return v, nil
	default:
		return nil, failure("INVALID_CONFIGURATION", "Unsupported configuration value %T; use strings for dates and omit unset fields", value)
	}
}

func parseConfiguration(raw []byte) (map[string]any, error) {
	if len(raw) > MaxDefinitionBytes {
		return nil, failure("LIMIT_EXCEEDED", "Configuration exceeds %d bytes", MaxDefinitionBytes)
	}
	value := map[string]any{}
	if err := toml.Unmarshal(raw, &value); err != nil {
		return nil, failure("INVALID_TOML", "Invalid configuration TOML: %v", err)
	}
	parsed, err := configurationValues(value)
	if err != nil {
		return nil, err
	}
	return parsed.(map[string]any), nil
}

func mergeConfiguration(base, overrides map[string]any) map[string]any {
	res := make(map[string]any, len(base)+len(overrides))
	maps.Copy(res, base)
	for k, v := range overrides {
		if obj, ok := v.(map[string]any); ok {
			prior, _ := res[k].(map[string]any)
			res[k] = mergeConfiguration(prior, obj)
		} else {
			res[k] = v
		}
	}
	return res
}

func readConfiguration(decl *ConfigurationDeclaration, read func(string) ([]byte, error)) (*ConfigurationForm, error) {
	if decl == nil {
		return nil, nil
	}
	if filepath.Ext(decl.Defaults) != ".toml" {
		return nil, failure("INVALID_PACKAGE", "Configuration defaults must use TOML")
	}
	loadJSON := func(p string, out *map[string]any) error {
		data, err := read(p)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, out)
	}
	form := &ConfigurationForm{UISchema: map[string]any{}}
	if err := loadJSON(decl.Schema, &form.Schema); err != nil {
		return nil, err
	}
	if form.Schema["type"] != "object" {
		return nil, failure("INVALID_PACKAGE", "Configuration schema must describe an object")
	}
	defaults, err := read(decl.Defaults)
	if err != nil {
		return nil, err
	}
	if form.Defaults, err = parseConfiguration(defaults); err != nil {
		return nil, err
	}
	if decl.UISchema != "" {
		if err := loadJSON(decl.UISchema, &form.UISchema); err != nil {
			return nil, err
		}
	}
	_, err = validateConfiguration(form, map[string]any{})
	return form, err
}

func validateConfiguration(form *ConfigurationForm, overrides map[string]any) (map[string]any, error) {
	if form == nil {
		if len(overrides) != 0 {
			return nil, failure("INVALID_CONFIGURATION", "The extension does not declare configuration")
		}
		return map[string]any{}, nil
	}
	parsed, err := configurationValues(mergeConfiguration(form.Defaults, overrides))
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(form.Schema)
	if err != nil {
		return nil, err
	}
	schema, err := compileSchema(raw)
	if err != nil {
		return nil, err
	}
	if err := schema.Validate(parsed); err != nil {
		problem := &Error{Code: "INVALID_CONFIGURATION", MessageKey: "platform.errors.INVALID_CONFIGURATION", Diagnostic: err.Error()}
		var validation *jsonschema.ValidationError
		if errors.As(err, &validation) {
			var visit func(*jsonschema.ValidationError)
			visit = func(v *jsonschema.ValidationError) {
				if len(v.Causes) == 0 {
					problem.Fields = append(problem.Fields, ConfigurationIssue{Path: v.InstanceLocation, Keyword: strings.Join(v.ErrorKind.KeywordPath(), "/")})
				}
				for _, child := range v.Causes {
					visit(child)
				}
			}
			visit(validation)
		}
		return nil, problem
	}
	return parsed.(map[string]any), nil
}

func (m *Manager) readReleaseFile(release Release, name string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(m.releasePath(release.Ref), filepath.FromSlash(name)))
	if err == nil && len(data) > MaxDefinitionBytes {
		return nil, failure("LIMIT_EXCEEDED", "Configuration definition exceeds %d bytes", MaxDefinitionBytes)
	}
	return data, err
}

func (m *Manager) releaseReader(release Release) func(string) ([]byte, error) {
	return func(name string) ([]byte, error) { return m.readReleaseFile(release, name) }
}

func (m *Manager) settingsPath(ref ReleaseRef) string {
	return filepath.Join(m.packagePath(ref.Package), "settings", ref.ReleaseID, "settings.toml")
}

func (m *Manager) settingsValues(release Release, environment string, supplied map[string]any) (map[string]any, error) {
	form, err := readConfiguration(release.Manifest.Settings, m.releaseReader(release))
	if err != nil {
		return nil, err
	}
	if form == nil {
		return validateConfiguration(nil, supplied)
	}
	overrides := map[string]any{}
	if environment == "installed" {
		if raw, err := os.ReadFile(m.settingsPath(release.Ref)); err == nil {
			if overrides, err = parseConfiguration(raw); err != nil {
				return nil, err
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	return validateConfiguration(form, mergeConfiguration(overrides, supplied))
}

func (m *Manager) gameSetup(release Release, supplied map[string]any) (map[string]any, error) {
	form, err := readConfiguration(release.Manifest.Game.Setup, m.releaseReader(release))
	if err != nil {
		return nil, err
	}
	return validateConfiguration(form, supplied)
}

func localizeFormSchema(value any, locales map[string]map[string]json.RawMessage, locale string, purpose formSchemaPurpose) error {
	switch node := value.(type) {
	case map[string]any:
		if _, exists := node["default"]; exists && purpose == configurationFormSchema {
			return failure("INVALID_PACKAGE", "Configuration defaults belong in the TOML defaults file")
		}
		if purpose == toolInputFormSchema && node["x-descriptionKey"] == nil {
			delete(node, "description")
		}
		if err := localizeConfigurationText(node, locales, locale, [][2]string{{"x-titleKey", "title"}, {"x-descriptionKey", "description"}}); err != nil {
			return err
		}
		for key, child := range node {
			switch key {
			case "const", "enum", "examples", "default", "x-titleKey", "x-descriptionKey", "title", "description":
				continue
			case "properties", "$defs", "definitions", "patternProperties", "dependentSchemas":
				fields, _ := child.(map[string]any)
				for name, field := range fields {
					if key == "properties" {
						obj, _ := field.(map[string]any)
						if l, _ := obj["x-titleKey"].(string); l == "" {
							return failure("INVALID_PACKAGE", "Configuration field %s requires x-titleKey", name)
						}
					}
					if err := localizeFormSchema(field, locales, locale, purpose); err != nil {
						return err
					}
				}
			default:
				if err := localizeFormSchema(child, locales, locale, purpose); err != nil {
					return err
				}
			}
		}
	case []any:
		for _, child := range node {
			if err := localizeFormSchema(child, locales, locale, purpose); err != nil {
				return err
			}
		}
	}
	return nil
}

func localizeConfigurationUI(node map[string]any, locales map[string]map[string]json.RawMessage, locale string) error {
	if err := localizeConfigurationText(node, locales, locale, [][2]string{{"ui:titleKey", "ui:title"}, {"ui:descriptionKey", "ui:description"}, {"ui:helpKey", "ui:help"}, {"ui:placeholderKey", "ui:placeholder"}}); err != nil {
		return err
	}
	for _, value := range node {
		if child, ok := value.(map[string]any); ok {
			if err := localizeConfigurationUI(child, locales, locale); err != nil {
				return err
			}
		}
	}
	return nil
}

func localizeConfigurationText(node map[string]any, locales map[string]map[string]json.RawMessage, locale string, pairs [][2]string) error {
	for _, pair := range pairs {
		key, _ := node[pair[0]].(string)
		if _, exists := node[pair[1]]; exists && key == "" {
			return failure("INVALID_PACKAGE", "Configuration text %s requires %s", pair[1], pair[0])
		}
		if key == "" {
			continue
		}
		if err := requireLocalized(locales, key, "INVALID_PACKAGE", pair[0]); err != nil {
			return err
		}
		if locale != "" {
			var text string
			if json.Unmarshal(locales[locale][key], &text) == nil {
				node[pair[1]] = text
			}
		}
	}
	return nil
}

func configurationDocument(releaseID string, manifest Manifest, decl *ConfigurationDeclaration, read func(string) ([]byte, error), overrides map[string]any, locale string) (ConfigurationDocument, error) {
	form, err := readConfiguration(decl, read)
	if err != nil {
		return ConfigurationDocument{}, err
	}
	values, validationErr := validateConfiguration(form, overrides)
	var problem *Error
	if validationErr != nil {
		_, problem = ErrorResponse(validationErr)
		values = overrides
		if form != nil {
			values = mergeConfiguration(form.Defaults, overrides)
		}
	}
	if form != nil {
		locales, err := readLocaleMaps(manifest.Locales, read)
		if err != nil {
			return ConfigurationDocument{}, err
		}
		if err := localizeFormSchema(form.Schema, locales, locale, configurationFormSchema); err != nil {
			return ConfigurationDocument{}, err
		}
		if err := localizeConfigurationUI(form.UISchema, locales, locale); err != nil {
			return ConfigurationDocument{}, err
		}
	}
	return ConfigurationDocument{ReleaseID: releaseID, Form: form, Overrides: overrides, Values: values, Problem: problem}, nil
}

func (m *Manager) runtimeSetup(release Release, read func(string) ([]byte, error), locale string) (RuntimeSetupDocument, error) {
	pins, err := m.resolveDependencies(release.Manifest, nil)
	if err != nil {
		return RuntimeSetupDocument{}, err
	}
	slots, err := m.modelRequirements(release, pins)
	if err != nil {
		return RuntimeSetupDocument{}, err
	}
	decl := release.Manifest.Settings
	if release.Manifest.Game != nil {
		decl = release.Manifest.Game.Setup
	}
	doc, err := configurationDocument(release.Ref.ReleaseID, release.Manifest, decl, read, map[string]any{}, locale)
	return RuntimeSetupDocument{ConfigurationDocument: doc, Models: slots}, err
}

func (m *Manager) SetupConfiguration(gameID, releaseID, locale string) (RuntimeSetupDocument, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	release, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: Game, ID: gameID}, ReleaseID: releaseID})
	if err != nil {
		return RuntimeSetupDocument{}, err
	}
	return m.runtimeSetup(release, m.releaseReader(release), locale)
}

func (m *Manager) CandidateSetup(id, locale string) (RuntimeSetupDocument, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	candidate := m.candidates[id]
	if candidate == nil {
		return RuntimeSetupDocument{}, failure("NOT_FOUND", "Preview candidate is unavailable")
	}
	release := Release{Ref: ReleaseRef{Package: PackageRef{Kind: candidate.Kind, ID: candidate.Manifest.ID}, ReleaseID: candidate.Digest}, Manifest: candidate.Manifest}
	return m.runtimeSetup(release, func(name string) ([]byte, error) { return candidate.files[name], nil }, locale)
}

// --- Release settings, permissions & project configuration ---

func (m *Manager) PackageConfiguration(ref ReleaseRef, locale string) (ConfigurationDocument, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	release, _, err := m.release(ref)
	if err != nil {
		return ConfigurationDocument{}, err
	}
	snap, err := revisionfile.Read(context.Background(), m.settingsPath(release.Ref))
	if err != nil {
		return ConfigurationDocument{}, err
	}
	overrides, parseErr := parseConfiguration(snap.Content)
	if parseErr != nil {
		overrides = map[string]any{}
	}
	doc, err := configurationDocument(release.Ref.ReleaseID, release.Manifest, release.Manifest.Settings, m.releaseReader(release), overrides, locale)
	if err != nil {
		return ConfigurationDocument{}, err
	}
	doc.Revision = snap.Revision
	if parseErr != nil {
		_, doc.Problem = ErrorResponse(parseErr)
	}
	return doc, nil
}

func (m *Manager) SavePackageConfiguration(kind Kind, id, locale string, input ConfigurationInput) (ConfigurationDocument, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	release, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: kind, ID: id}, ReleaseID: input.ReleaseID})
	if err != nil {
		return ConfigurationDocument{}, err
	}
	doc, err := configurationDocument(release.Ref.ReleaseID, release.Manifest, release.Manifest.Settings, m.releaseReader(release), input.Overrides, locale)
	if err != nil {
		return ConfigurationDocument{}, err
	}
	if doc.Problem != nil {
		return ConfigurationDocument{}, doc.Problem
	}
	raw, err := toml.Marshal(input.Overrides)
	if err != nil {
		return ConfigurationDocument{}, err
	}
	if len(raw) > MaxDefinitionBytes {
		return ConfigurationDocument{}, failure("LIMIT_EXCEEDED", "Configuration exceeds %d bytes", MaxDefinitionBytes)
	}
	if input.ExpectedRevision == "" {
		return ConfigurationDocument{}, failure("INVALID_ARGUMENT", "Expected settings revision is required")
	}
	p := m.settingsPath(release.Ref)
	result, err := revisionfile.Mutate(context.Background(), p, defaultFileOpts, func(prior revisionfile.Snapshot) ([]byte, error) {
		if prior.Revision != input.ExpectedRevision {
			return nil, failure("DOCUMENT_CONFLICT", "Settings changed since they were read; reload before saving")
		}
		if prior.Exists && string(prior.Content) != string(raw) {
			backup := filepath.Join(filepath.Dir(p), "backups", "settings-"+time.Now().UTC().Format("20060102T150405.000000000")+".toml")
			if err := writeBytes(backup, prior.Content); err != nil {
				return nil, err
			}
		}
		return raw, nil
	})
	if err != nil {
		return ConfigurationDocument{}, err
	}
	doc.Revision = result.Revision
	slog.Info("platform_extension_settings_saved", "kind", kind, "package", id, "applies", "next-start")
	return doc, nil
}

func (m *Manager) SetPackagePermissions(ctx context.Context, kind Kind, id string, input PackagePermissions) error {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	release, item, err := m.release(ReleaseRef{Package: PackageRef{Kind: kind, ID: id}})
	if err != nil {
		return err
	}
	if item.CurrentRelease != input.ReleaseID {
		return failure("DOCUMENT_CONFLICT", "Installed release changed; reload permissions")
	}
	grants, err := validateGrants(release.Manifest, input.Grants)
	if err != nil || slices.Equal(release.Grants, grants) {
		return err
	}
	if err := m.stopRuntimesLocked(ctx, func(rt *Runtime) bool { return rt.uses(kind, id) }); err != nil {
		return err
	}
	for i := range item.Releases {
		if item.Releases[i].Ref == release.Ref {
			item.Releases[i].Grants = grants
		}
	}
	item.Grants = slices.Clone(grants)
	if err := m.saveInstalled(kind, item); err != nil {
		return err
	}
	slog.Info("platform_extension_permissions_saved", "kind", kind, "package", id)
	return nil
}

func validateGrants(manifest Manifest, grants []string) ([]string, error) {
	for _, perm := range manifest.Permissions.Required {
		if !slices.Contains(grants, perm) {
			return nil, failure("PERMISSION_DENIED", "Permission %s must be granted explicitly", perm)
		}
	}
	for _, grant := range grants {
		if !slices.Contains(manifest.Permissions.Required, grant) && !slices.Contains(manifest.Permissions.Optional, grant) {
			return nil, failure("PERMISSION_DENIED", "Undeclared permission %s", grant)
		}
	}
	result := slices.Clone(grants)
	slices.Sort(result)
	return slices.Compact(result), nil
}

func (m *Manager) ProjectConfiguration(projectID string) (ProjectConfiguration, error) {
	_, layout, err := m.registry.Resolve(projectID, true)
	if err != nil {
		return ProjectConfiguration{}, err
	}
	snap, err := revisionfile.Read(context.Background(), layout.ConfigPath())
	if err != nil {
		return ProjectConfiguration{}, err
	}
	if len(snap.Content) > MaxDefinitionBytes {
		return ProjectConfiguration{}, failure("LIMIT_EXCEEDED", "Project configuration exceeds limit")
	}
	var settings config.Settings
	if err := toml.Unmarshal(snap.Content, &settings); err != nil {
		return ProjectConfiguration{}, failure("INVALID_CONFIGURATION", "Read project extension configuration: %v", err)
	}
	value := config.ExtensionSettings{DisabledPlugins: []string{}, Models: map[string]string{}}
	if settings.Extensions != nil {
		value.DisabledPlugins = append(value.DisabledPlugins, settings.Extensions.DisabledPlugins...)
		maps.Copy(value.Models, settings.Extensions.Models)
	}
	return ProjectConfiguration{Revision: snap.Revision, Extensions: value}, nil
}

func (m *Manager) SaveProjectConfiguration(ctx context.Context, projectID string, input ProjectConfigurationInput) (ProjectConfiguration, error) {
	if input.ExpectedRevision == "" {
		return ProjectConfiguration{}, failure("INVALID_ARGUMENT", "Project configuration revision is required")
	}
	for _, id := range input.Extensions.DisabledPlugins {
		if err := validateID(id); err != nil {
			return ProjectConfiguration{}, err
		}
	}
	slices.Sort(input.Extensions.DisabledPlugins)
	input.Extensions.DisabledPlugins = slices.Compact(input.Extensions.DisabledPlugins)
	for key, profile := range input.Extensions.Models {
		provider, slot, ok := strings.Cut(key, "/")
		if key != "builtin/assistant" && (!ok || validateID(provider) != nil || validateID(slot) != nil) {
			return ProjectConfiguration{}, failure("INVALID_ARGUMENT", "Invalid model binding %s", key)
		}
		if strings.TrimSpace(profile) == "" || len(profile) > 256 {
			return ProjectConfiguration{}, failure("INVALID_ARGUMENT", "Invalid model profile for %s", key)
		}
	}
	_, layout, err := m.registry.Resolve(projectID, true)
	if err != nil {
		return ProjectConfiguration{}, err
	}
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	if _, err = config.MutateSettingsFile(layout.ConfigPath(), input.ExpectedRevision, func(settings config.Settings) (config.Settings, error) {
		settings.Extensions = &input.Extensions
		return settings, nil
	}); err == config.ErrSettingsRevisionConflict {
		return ProjectConfiguration{}, failure("DOCUMENT_CONFLICT", "Project configuration changed")
	} else if err != nil {
		return ProjectConfiguration{}, err
	}
	if err := m.stopRuntimesLocked(ctx, func(rt *Runtime) bool {
		return rt.owner.context.Scope.ProjectID == projectID &&
			slices.ContainsFunc(input.Extensions.DisabledPlugins, func(id string) bool { return rt.uses(Plugin, id) })
	}); err != nil {
		return ProjectConfiguration{}, err
	}
	slog.Info("platform_project_configuration_saved", "project", projectID)
	return m.ProjectConfiguration(projectID)
}

func (m *Manager) checkProjectPlugins(projectID string, releases []Release) error {
	if projectID == "" {
		return nil
	}
	cfg, err := m.ProjectConfiguration(projectID)
	if err != nil {
		return err
	}
	for _, rel := range releases {
		if rel.Ref.Package.Kind == Plugin && slices.Contains(cfg.Extensions.DisabledPlugins, rel.Manifest.ID) {
			return failure("DEPENDENCY_UNAVAILABLE", "Plugin %s is disabled in Project %s", rel.Manifest.ID, projectID)
		}
	}
	return nil
}
