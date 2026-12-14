// Package platform owns installed plugin capabilities and playable game releases.
// Package identities and frozen releases are shared mechanics; game instances,
// plugin activation scopes, and Product Session journals keep distinct lifetimes.
package platform

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"denova/internal/buildinfo"
	"denova/internal/portablepath"
	"github.com/Masterminds/semver/v3"
	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	APIMajor           = 1
	MaxDefinitionBytes = 1 << 20
	MaxFileBytes       = 16 << 20
	MaxPackageBytes    = 256 << 20
	MaxPackageFiles    = 10000
)

type (
	Kind                string
	ContributionContext string
)

const (
	Plugin Kind = "plugin"
	Game   Kind = "game"

	ContextWriting ContributionContext = "writing"
	ContextGame    ContributionContext = "game"
	ContextGeneral ContributionContext = "general"
)

func (k Kind) valid() bool { return k == Plugin || k == Game }
func (k Kind) directory() string {
	if k == Plugin {
		return "plugins"
	}
	return "games"
}
func (k Kind) manifestFile() string { return "denova." + string(k) + ".json" }
func (k Kind) other() Kind {
	if k == Plugin {
		return Game
	}
	return Plugin
}

type (
	LocalizedText struct {
		Chinese string `json:"zh-CN"`
		English string `json:"en-US"`
	}
	PackageRef struct {
		Kind Kind   `json:"kind" jsonschema:"enum=plugin,enum=game"`
		ID   string `json:"id"`
	}
	ReleaseRef struct {
		Package   PackageRef `json:"package"`
		ReleaseID string     `json:"releaseId"`
	}
	Command struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	Backend struct {
		Protocol string `json:"protocol"`
		Launch   struct {
			Kind    string   `json:"kind"`
			Runtime string   `json:"runtime"`
			Entry   string   `json:"entry"`
			Args    []string `json:"args"`
		} `json:"launch"`
	}
	View struct {
		ID     string `json:"id"`
		Source struct {
			Kind string `json:"kind"`
			Path string `json:"path"`
		} `json:"source"`
	}
	Tool struct {
		ID            string                `json:"id"`
		AgentContexts []ContributionContext `json:"agentContexts,omitempty"`
		Definition    string                `json:"definition"`
		Endpoint      struct {
			Method string `json:"method"`
			Path   string `json:"path"`
		} `json:"endpoint"`
	}
	Toolset struct {
		ID    string   `json:"id"`
		Tools []string `json:"tools"`
	}
	DefinitionFile struct {
		ID         string `json:"id"`
		Definition string `json:"definition"`
	}
	CommandContribution struct {
		ID       string                `json:"id"`
		TitleKey string                `json:"titleKey"`
		Contexts []ContributionContext `json:"contexts"`
		Target   CommandTarget         `json:"target"`
	}
	CommandTarget struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	PanelContribution struct {
		ID       string                `json:"id"`
		TitleKey string                `json:"titleKey"`
		Contexts []ContributionContext `json:"contexts"`
		ViewID   string                `json:"viewId"`
	}
	PageContribution struct {
		ID       string     `json:"id"`
		TitleKey string     `json:"titleKey"`
		ViewID   string     `json:"viewId"`
		Agent    *PageAgent `json:"agent,omitempty"`
	}
	PageAgent struct {
		Instructions string `json:"instructions"`
	}
	Contributions struct {
		Tools    []Tool                `json:"tools,omitempty"`
		Toolsets []Toolset             `json:"toolsets,omitempty"`
		Commands []CommandContribution `json:"commands,omitempty"`
		Panels   []PanelContribution   `json:"panels,omitempty"`
		Pages    []PageContribution    `json:"pages,omitempty"`
	}
	GameDefinitions struct {
		Contributions
		Agents []DefinitionFile `json:"agents,omitempty"`
	}
	Dependency struct {
		PluginID      string   `json:"pluginId"`
		VersionRange  string   `json:"versionRange"`
		Contributions []string `json:"contributions"`
	}
	DependencyPin struct {
		PluginID  string `json:"pluginId"`
		ReleaseID string `json:"releaseId"`
	}
	Uses struct {
		Agents   []string `json:"agents,omitempty"`
		Toolsets []string `json:"toolsets,omitempty"`
	}
	StoryDeclaration struct {
		ModelSlot string `json:"modelSlot"`
	}
	GameDeclaration struct {
		Cover   string                    `json:"cover,omitempty"`
		ViewID  string                    `json:"viewId"`
		Setup   *ConfigurationDeclaration `json:"setup,omitempty"`
		Uses    Uses                      `json:"uses,omitempty"`
		Story   *StoryDeclaration         `json:"story,omitempty"`
		Storage struct {
			Kind       string `json:"kind"`
			SaveFormat string `json:"saveFormat,omitempty"`
		} `json:"storage"`
	}
	ModelSlot struct {
		ID       string `json:"id"`
		TitleKey string `json:"titleKey"`
		Kind     string `json:"kind"`
		Required bool   `json:"required"`
	}
	Manifest struct {
		ManifestVersion int               `json:"manifestVersion"`
		ID              string            `json:"id"`
		Version         string            `json:"version"`
		APIMajor        int               `json:"apiMajor"`
		MinHostVersion  string            `json:"minHostVersion"`
		Name            LocalizedText     `json:"name"`
		Description     *LocalizedText    `json:"description,omitempty"`
		Locales         map[string]string `json:"locales,omitempty"`
		Development     *struct {
			Build *Command `json:"build,omitempty"`
			Dev   *Command `json:"dev,omitempty"`
		} `json:"development,omitempty"`
		Distribution *struct {
			Files []string `json:"files"`
		} `json:"distribution,omitempty"`
		Runtime *struct {
			Backend *Backend `json:"backend,omitempty"`
		} `json:"runtime,omitempty"`
		ProjectContent []string                  `json:"projectContent,omitempty"`
		Views          []View                    `json:"views,omitempty"`
		ModelSlots     []ModelSlot               `json:"modelSlots,omitempty"`
		Settings       *ConfigurationDeclaration `json:"settings,omitempty"`
		Permissions    struct {
			Required []string `json:"required"`
			Optional []string `json:"optional"`
		} `json:"permissions"`
		Requires    []Dependency     `json:"requires,omitempty"`
		Contributes *Contributions   `json:"contributes,omitempty"`
		Definitions *GameDefinitions `json:"definitions,omitempty"`
		Game        *GameDeclaration `json:"game,omitempty"`
	}
	Release struct {
		Ref         ReleaseRef `json:"ref"`
		Manifest    Manifest   `json:"manifest"`
		Digest      string     `json:"digest"`
		InstalledAt time.Time  `json:"installedAt"`
		Grants      []string   `json:"grants"`
	}
	Installed struct {
		Problem        *Error        `json:"problem,omitempty"`
		Source         *GitHubSource `json:"source,omitempty"`
		ID             string        `json:"id"`
		Enabled        bool          `json:"enabled"`
		Removed        bool          `json:"removed,omitempty"`
		CurrentRelease string        `json:"currentRelease"`
		Grants         []string      `json:"grants"`
		Releases       []Release     `json:"releases"`
	}
	// Scope is supplied by trusted management, then bound to runtime credentials.
	Scope struct {
		Kind       string `json:"kind"`
		InstanceID string `json:"instanceId,omitempty"`
		ProjectID  string `json:"projectId,omitempty"`
		SessionID  string `json:"sessionId,omitempty"`
		StoryID    string `json:"storyId,omitempty"`
		BranchID   string `json:"branchId,omitempty"`
	}
	Instance struct {
		StoryID      string            `json:"storyId,omitempty"`
		ID           string            `json:"instanceId"`
		GameID       string            `json:"gameId"`
		ReleaseID    string            `json:"releaseId"`
		Title        string            `json:"title"`
		ProjectID    string            `json:"projectId,omitempty"`
		Dependencies []DependencyPin   `json:"dependencies"`
		Setup        map[string]any    `json:"setup"`
		Models       map[string]string `json:"models"`
		Preview      bool              `json:"preview"`
		CreatedAt    time.Time         `json:"createdAt"`
	}
	Error struct {
		Fields     []ConfigurationIssue `json:"fields,omitempty"`
		Code       string               `json:"code"`
		MessageKey string               `json:"messageKey"`
		Diagnostic string               `json:"diagnostic"`
		RetryAt    string               `json:"retryAt,omitempty"`
	}
	ToolDefinition struct {
		Description  string          `json:"description"`
		InputSchema  json.RawMessage `json:"inputSchema"`
		OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
		Effect       string          `json:"effect"`
		TitleKey     string          `json:"titleKey,omitempty"`
	}
	AgentDefinition struct {
		Instructions string   `json:"instructions"`
		ModelSlot    string   `json:"modelSlot"`
		Tools        []string `json:"tools,omitempty"`
		Toolsets     []string `json:"toolsets,omitempty"`
	}
)

func (i Installed) active() bool { return i.Enabled && !i.Removed }
func (s Scope) boundStory() bool {
	return s.Kind == "game-instance" && s.StoryID != "" && s.InstanceID != ""
}
func (ref ReleaseRef) Environment() string {
	if strings.HasPrefix(ref.ReleaseID, "preview-") {
		return "preview"
	}
	return "installed"
}

func (e *Error) Error() string { return e.Code + ": " + e.Diagnostic }
func failure(code, format string, args ...any) error {
	return &Error{Code: code, MessageKey: "platform.errors." + code, Diagnostic: fmt.Sprintf(format, args...)}
}

func (m Manifest) backend() *Backend {
	if m.Runtime == nil {
		return nil
	}
	return m.Runtime.Backend
}

func (m Manifest) contributions() Contributions {
	if m.Contributes != nil {
		return *m.Contributes
	}
	if m.Definitions != nil {
		return m.Definitions.Contributions
	}
	return Contributions{}
}

func (m Manifest) privateAgents() []DefinitionFile {
	if m.Definitions == nil {
		return nil
	}
	return m.Definitions.Agents
}

func (m Manifest) hasTextModelSlot(id string) bool {
	return slices.ContainsFunc(m.ModelSlots, func(s ModelSlot) bool { return s.ID == id && s.Kind == "text" })
}

func modelSlotKey(kind Kind, pkgID, slotID string) string {
	if kind == Game {
		return "local:" + slotID
	}
	return pkgID + "/" + slotID
}

// --- Validation, locales & JSON Schema ---

var (
	identifier     = regexp.MustCompile(`^[a-z][a-z0-9]*(?:[.-][a-z0-9]+)*$`)
	toolIdentifier = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
)

func validateID(id string) error {
	if len(id) > 120 || !identifier.MatchString(id) || id == "builtin" || id == "local" {
		return failure("INVALID_ARGUMENT", "Invalid package or contribution ID %q", id)
	}
	return portablepath.ValidateComponent(id)
}

func agentToolName(kind Kind, id string) string { return string(kind) + "_" + id }

func validateToolID(kind Kind, id string) error {
	if !toolIdentifier.MatchString(id) || len(agentToolName(kind, id)) > 64 {
		return failure("INVALID_ARGUMENT", "Tool ID %q must match [a-z][a-z0-9_-]* and fit within 64 characters including the %s_ prefix", id, kind)
	}
	return nil
}

func addUnique(seen map[string]bool, id, label string) error {
	if seen[id] {
		return failure("INVALID_ARGUMENT", "Duplicate %s %s", label, id)
	}
	seen[id] = true
	return nil
}

func validatePluginToolNames(plugins []Installed, additions ...Manifest) error {
	owners := map[string]string{}
	claim := func(m Manifest) error {
		for _, tool := range m.contributions().Tools {
			name := agentToolName(Plugin, tool.ID)
			if owner, exists := owners[name]; exists && owner != m.ID {
				return failure("TOOL_NAME_CONFLICT", "Tool %s is declared by both plugins %s and %s", name, owner, m.ID)
			}
			owners[name] = m.ID
		}
		return nil
	}
	for _, p := range plugins {
		if p.Removed && !slices.ContainsFunc(additions, func(m Manifest) bool { return m.ID == p.ID }) {
			continue
		}
		if p.Problem != nil {
			return p.Problem
		}
		for _, rel := range p.Releases {
			if err := claim(rel.Manifest); err != nil {
				return err
			}
		}
	}
	for _, m := range additions {
		if err := claim(m); err != nil {
			return err
		}
	}
	return nil
}

func validContexts(values []ContributionContext, required bool) error {
	if required && len(values) == 0 {
		return failure("INVALID_ARGUMENT", "Contribution contexts must not be empty")
	}
	seen := map[ContributionContext]bool{}
	for _, v := range values {
		if seen[v] || !slices.Contains([]ContributionContext{ContextWriting, ContextGame, ContextGeneral}, v) {
			return failure("INVALID_ARGUMENT", "Unknown or duplicate contribution context %q", v)
		}
		seen[v] = true
	}
	return nil
}

func hostVersion() string {
	if buildinfo.Version == "dev" {
		return buildinfo.DevelopmentVersion
	}
	return strings.TrimPrefix(buildinfo.Version, "v")
}

func compatibleManifest(m Manifest) error {
	if m.APIMajor != APIMajor {
		return failure("API_INCOMPATIBLE", "Package %s requires API %d; host provides %d", m.ID, m.APIMajor, APIMajor)
	}
	minimum, err := semver.StrictNewVersion(m.MinHostVersion)
	if err != nil {
		return failure("INVALID_ARGUMENT", "minHostVersion must be a semantic version: %v", err)
	}
	if host, err := semver.StrictNewVersion(hostVersion()); err != nil || host.LessThan(minimum) {
		return failure("API_INCOMPATIBLE", "Package %s requires Denova %s; host provides %s", m.ID, minimum, hostVersion())
	}
	return nil
}

func readLocaleMaps(locales map[string]string, read func(string) ([]byte, error)) (map[string]map[string]json.RawMessage, error) {
	result := map[string]map[string]json.RawMessage{}
	for lang, p := range locales {
		raw, err := read(p)
		if err != nil {
			return nil, err
		}
		var labels map[string]json.RawMessage
		if err := json.Unmarshal(raw, &labels); err != nil {
			return nil, err
		}
		result[lang] = labels
	}
	return result, nil
}

func localizedTitle(labels map[string]map[string]json.RawMessage, key string) LocalizedText {
	var title LocalizedText
	_ = json.Unmarshal(labels["zh-CN"][key], &title.Chinese)
	_ = json.Unmarshal(labels["en-US"][key], &title.English)
	return title
}

func requireLocalized(locales map[string]map[string]json.RawMessage, key, code, label string) error {
	for _, lang := range []string{"zh-CN", "en-US"} {
		var text string
		if key == "" || json.Unmarshal(locales[lang][key], &text) != nil || strings.TrimSpace(text) == "" {
			return failure(code, "Missing %s label %s for %s", lang, key, label)
		}
	}
	return nil
}

func decodeJSON(data []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return failure("INVALID_ARGUMENT", "Invalid JSON: %v", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return failure("INVALID_ARGUMENT", "Expected exactly one JSON value")
	}
	return nil
}

func decodeAs[T any](data []byte) (T, error) {
	var out T
	return out, decodeJSON(data, &out)
}

func sameJSON(a, b any) bool {
	ra, errA := json.Marshal(a)
	rb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ra, rb)
}

func validateManifest(kind Kind, files map[string][]byte) (m Manifest, err error) {
	if !kind.valid() {
		return m, failure("INVALID_ARGUMENT", "Unknown package kind %q", kind)
	}
	if _, found := files[kind.other().manifestFile()]; found {
		return m, failure("INVALID_ARGUMENT", "A package must contain exactly one manifest")
	}
	raw, found := files[kind.manifestFile()]
	if !found || len(raw) > MaxDefinitionBytes {
		return m, failure("INVALID_ARGUMENT", "Missing or oversized %s", kind.manifestFile())
	}
	if m, err = decodeAs[Manifest](raw); err != nil {
		return m, err
	}
	if m.ManifestVersion != 1 {
		return m, failure("UNSUPPORTED", "Unsupported manifest version %d", m.ManifestVersion)
	}
	if err = compatibleManifest(m); err != nil {
		return m, err
	}
	if err = validateID(m.ID); err != nil {
		return m, err
	}
	if _, err = semver.StrictNewVersion(m.Version); err != nil {
		return m, failure("INVALID_ARGUMENT", "version: %v", err)
	}
	if err = portablepath.ValidateComponent(m.Version); err != nil {
		return m, err
	}
	if strings.TrimSpace(m.Name.Chinese) == "" || strings.TrimSpace(m.Name.English) == "" {
		return m, failure("INVALID_ARGUMENT", "Both localized names are required")
	}
	if m.Description != nil && (m.Description.Chinese == "" || m.Description.English == "") {
		return m, failure("INVALID_ARGUMENT", "Both localized descriptions are required")
	}
	if kind == Plugin && (m.Game != nil || m.Definitions != nil || m.Contributes == nil) || kind == Game && (m.Game == nil || m.Contributes != nil) {
		return m, failure("INVALID_ARGUMENT", "Manifest fields do not match %s identity", kind)
	}
	read := func(p string) ([]byte, error) {
		if err := portablepath.Validate(p); err != nil {
			return nil, failure("INVALID_ARGUMENT", "%v", err)
		}
		data, ok := files[p]
		if !ok {
			return nil, failure("INVALID_ARGUMENT", "Referenced file %s is not distributed", p)
		}
		if len(data) > MaxDefinitionBytes {
			return nil, failure("LIMIT_EXCEEDED", "Definition %s exceeds %d bytes", p, MaxDefinitionBytes)
		}
		return data, nil
	}
	if b := m.backend(); b != nil {
		if b.Protocol != "denova-runtime-v1" || b.Launch.Kind != "runtime" || b.Launch.Runtime != "node" {
			return m, failure("UNSUPPORTED", "Only the Node denova-runtime-v1 backend is supported")
		}
		if _, err = read(b.Launch.Entry); err != nil {
			return m, err
		}
	}
	views := map[string]bool{}
	for _, view := range m.Views {
		if err = validateID(view.ID); err != nil {
			return m, err
		}
		if err = addUnique(views, view.ID, "view"); err != nil {
			return m, err
		}
		switch view.Source.Kind {
		case "static":
			if _, err = read(view.Source.Path); err != nil {
				return m, err
			}
		case "backend":
			if m.backend() == nil || !validEndpoint(view.Source.Path) {
				return m, failure("INVALID_ARGUMENT", "Invalid backend view %s", view.ID)
			}
		default:
			return m, failure("UNSUPPORTED", "Unsupported view source %s", view.Source.Kind)
		}
	}
	localeKeys := map[string]map[string]json.RawMessage{}
	if len(m.Locales) > 0 {
		if localeKeys, err = readLocaleMaps(map[string]string{"zh-CN": m.Locales["zh-CN"], "en-US": m.Locales["en-US"]}, read); err != nil {
			return m, err
		}
		if len(localeKeys["zh-CN"]) != len(localeKeys["en-US"]) {
			return m, failure("INVALID_ARGUMENT", "Locale files must define identical keys")
		}
		for key := range localeKeys["zh-CN"] {
			if _, ok := localeKeys["en-US"][key]; !ok {
				return m, failure("INVALID_ARGUMENT", "Missing en-US locale key %s", key)
			}
		}
	}
	decls := []*ConfigurationDeclaration{m.Settings}
	if m.Game != nil {
		decls = append(decls, m.Game.Setup)
	}
	for _, decl := range decls {
		form, err := readConfiguration(decl, read)
		if err != nil {
			return m, err
		}
		if form != nil {
			if err = localizeFormSchema(form.Schema, localeKeys, "", configurationFormSchema); err != nil {
				return m, err
			}
			if err = localizeConfigurationUI(form.UISchema, localeKeys, ""); err != nil {
				return m, err
			}
		}
	}
	slots, permissions := map[string]bool{}, map[string]bool{}
	for _, slot := range m.ModelSlots {
		if kind == Plugin && slot.Kind == "text" {
			return m, failure("INVALID_ARGUMENT", "Plugin pages use the host Project Agent model")
		}
		if err = validateID(slot.ID); err != nil {
			return m, err
		}
		if slots[slot.ID] || !slices.Contains([]string{"text", "image"}, slot.Kind) {
			return m, failure("INVALID_ARGUMENT", "Model slots must have unique IDs and text or image kind")
		}
		slots[slot.ID] = true
		if err = requireLocalized(localeKeys, slot.TitleKey, "INVALID_ARGUMENT", "model slot "+slot.ID); err != nil {
			return m, err
		}
	}
	for _, perm := range append(slices.Clone(m.Permissions.Required), m.Permissions.Optional...) {
		if !slices.Contains(supportedPermissions, perm) {
			return m, failure("UNSUPPORTED", "Unsupported permission %s", perm)
		}
		if err = addUnique(permissions, perm, "permission"); err != nil {
			return m, err
		}
		if kind == Plugin && perm == "gameData" || kind == Game && perm == "pluginData" {
			return m, failure("INVALID_ARGUMENT", "Permission %s belongs to another product kind", perm)
		}
	}
	if g := m.Game; g != nil {
		if g.Cover != "" {
			if err = portablepath.Validate(g.Cover); err != nil {
				return m, err
			}
			data, ok := files[g.Cover]
			if !ok {
				return m, failure("INVALID_ARGUMENT", "Game cover %s is not distributed", g.Cover)
			}
			if _, _, err = detectMediaType(data, MaxCoverBytes, false, "INVALID_ARGUMENT"); err != nil {
				return m, err
			}
		}
		if !views[g.ViewID] || !slices.Contains([]string{"self", "story"}, g.Storage.Kind) || (g.Storage.Kind == "story") != (g.Story != nil) {
			return m, failure("INVALID_ARGUMENT", "Game requires a declared view and valid storage declaration")
		}
		if g.Story != nil && (!m.hasTextModelSlot(g.Story.ModelSlot) || !slices.Contains(m.Permissions.Required, "stories.read") || !slices.Contains(m.Permissions.Required, "stories.write")) {
			return m, failure("INVALID_ARGUMENT", "Story games require a declared text model slot and stories.read/stories.write")
		}
	}
	deps := map[string]Dependency{}
	for _, dep := range m.Requires {
		if err = validateID(dep.PluginID); err != nil {
			return m, err
		}
		if _, err = semver.NewConstraint(dep.VersionRange); err != nil || dep.VersionRange == "" {
			return m, failure("INVALID_ARGUMENT", "Invalid dependency version range for %s", dep.PluginID)
		}
		if _, exists := deps[dep.PluginID]; exists || kind == Plugin && dep.PluginID == m.ID {
			return m, failure("INVALID_ARGUMENT", "Duplicate or circular dependency %s", dep.PluginID)
		}
		deps[dep.PluginID] = dep
	}
	return m, validateManifestContributions(kind, m, views, localeKeys, deps, read)
}

func validateManifestContributions(kind Kind, m Manifest, views map[string]bool, localeKeys map[string]map[string]json.RawMessage, deps map[string]Dependency, read func(string) ([]byte, error)) error {
	c := m.contributions()
	ids, tools, sets, agents := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	toolDefs := map[string]ToolDefinition{}
	addID := func(id string) error {
		if err := validateID(id); err != nil {
			return err
		}
		return addUnique(ids, id, "contribution")
	}
	decodeFile := func(p string, out any) error {
		data, err := read(p)
		if err != nil {
			return err
		}
		return decodeJSON(data, out)
	}
	for _, tool := range c.Tools {
		if err := validContexts(tool.AgentContexts, false); err != nil {
			return err
		}
		if err := validateToolID(kind, tool.ID); err != nil {
			return err
		}
		if err := addUnique(ids, tool.ID, "contribution"); err != nil {
			return err
		}
		tools[tool.ID] = true
		if m.backend() == nil || tool.Endpoint.Method != "POST" || !validEndpoint(tool.Endpoint.Path) {
			return failure("INVALID_ARGUMENT", "Tool %s requires a backend and relative POST endpoint", tool.ID)
		}
		var def ToolDefinition
		if err := decodeFile(tool.Definition, &def); err != nil {
			return err
		}
		if def.Description == "" || !slices.Contains([]string{"pure", "read", "propose", "write"}, def.Effect) {
			return failure("INVALID_ARGUMENT", "Tool %s requires description and effect", tool.ID)
		}
		if _, err := compileSchema(def.InputSchema); err != nil {
			return err
		}
		if len(def.OutputSchema) > 0 {
			if _, err := compileSchema(def.OutputSchema); err != nil {
				return err
			}
		}
		toolDefs[tool.ID] = def
	}
	for _, set := range c.Toolsets {
		if err := addID(set.ID); err != nil {
			return err
		}
		sets[set.ID] = true
		for _, id := range set.Tools {
			if !tools[id] {
				return failure("INVALID_ARGUMENT", "Unknown tool %s in %s", id, set.ID)
			}
		}
	}
	checkRef := func(ref string, local map[string]bool) error {
		if rest, ok := strings.CutPrefix(ref, "local:"); ok {
			if kind != Game || !local[rest] {
				return failure("INVALID_ARGUMENT", "Unknown local reference %s", ref)
			}
			return nil
		}
		if local[ref] {
			return nil
		}
		provider, id, ok := strings.Cut(ref, "/")
		if !ok {
			return failure("INVALID_ARGUMENT", "Unknown reference %s", ref)
		}
		if provider == "builtin" && id == "assistant" || provider == m.ID && kind == Plugin && local[id] {
			return nil
		}
		if dep, ok := deps[provider]; !ok || !slices.Contains(dep.Contributions, id) {
			return failure("INVALID_ARGUMENT", "Reference %s is not covered by requires", ref)
		}
		return nil
	}
	checkRefs := func(refs []string, local map[string]bool) error {
		for _, ref := range refs {
			if err := checkRef(ref, local); err != nil {
				return err
			}
		}
		return nil
	}
	if kind == Game && (len(c.Panels) != 0 || len(c.Commands) != 0 || len(c.Pages) != 0) {
		return failure("INVALID_ARGUMENT", "Game views belong to instances, not plugin contributions")
	}
	validateUI := func(id, title string, contexts []ContributionContext) error {
		if err := addID(id); err != nil {
			return err
		}
		if err := requireLocalized(localeKeys, title, "INVALID_ARGUMENT", "contribution "+id); err != nil {
			return err
		}
		return validContexts(contexts, true)
	}
	for _, page := range c.Pages {
		if err := validateUI(page.ID, page.TitleKey, []ContributionContext{ContextGeneral}); err != nil {
			return err
		}
		if !views[page.ViewID] {
			return failure("INVALID_ARGUMENT", "Page %s references an unknown view", page.ID)
		}
		if page.Agent != nil && (strings.TrimSpace(page.Agent.Instructions) == "" || len(page.Agent.Instructions) > 16<<10) {
			return failure("INVALID_ARGUMENT", "Page %s requires instructions up to 16 KiB", page.ID)
		}
	}
	panels := map[string]PanelContribution{}
	for _, panel := range c.Panels {
		if err := validateUI(panel.ID, panel.TitleKey, panel.Contexts); err != nil {
			return err
		}
		if !views[panel.ViewID] {
			return failure("INVALID_ARGUMENT", "Panel %s references an unknown view", panel.ID)
		}
		panels[panel.ID] = panel
	}
	for _, cmd := range c.Commands {
		if err := validateUI(cmd.ID, cmd.TitleKey, cmd.Contexts); err != nil {
			return err
		}
		switch cmd.Target.Kind {
		case "tool":
			if cmd.Target.ID == "builtin/assistant" {
				return failure("INVALID_ARGUMENT", "Commands must target a declared tool")
			}
			if err := checkRef(cmd.Target.ID, tools); err != nil {
				return err
			}
			if def, ok := toolDefs[strings.TrimPrefix(cmd.Target.ID, m.ID+"/")]; ok {
				var schema map[string]any
				_ = json.Unmarshal(def.InputSchema, &schema)
				if err := localizeFormSchema(schema, localeKeys, "", toolInputFormSchema); err != nil {
					return err
				}
			}
		case "panel":
			panel, ok := panels[cmd.Target.ID]
			if !ok {
				return failure("INVALID_ARGUMENT", "Unknown command panel %s", cmd.Target.ID)
			}
			for _, scene := range cmd.Contexts {
				if !slices.Contains(panel.Contexts, scene) {
					return failure("INVALID_ARGUMENT", "Panel %s is unavailable in command context %s", panel.ID, scene)
				}
			}
		default:
			return failure("INVALID_ARGUMENT", "Unsupported command target %s", cmd.Target.Kind)
		}
	}
	for _, root := range m.ProjectContent {
		if kind != Plugin || portablepath.Validate(root) != nil || strings.Contains(root, "/") || strings.HasPrefix(root, ".") {
			return failure("INVALID_ARGUMENT", "Project content roots must be portable top-level plugin directories")
		}
	}
	for _, entry := range m.privateAgents() {
		if err := addID(entry.ID); err != nil {
			return err
		}
		agents[entry.ID] = true
		var def AgentDefinition
		if err := decodeFile(entry.Definition, &def); err != nil {
			return err
		}
		if def.Instructions == "" || len(def.Instructions) > 256<<10 || !m.hasTextModelSlot(def.ModelSlot) {
			return failure("INVALID_ARGUMENT", "Agent %s requires bounded instructions and a declared text model slot", entry.ID)
		}
		if err := checkRefs(def.Tools, tools); err != nil {
			return err
		}
		if err := checkRefs(def.Toolsets, sets); err != nil {
			return err
		}
	}
	if m.Game != nil {
		for _, ref := range m.Game.Uses.Agents {
			if rest, ok := strings.CutPrefix(ref, "local:"); ref != "builtin/assistant" && (!ok || !agents[rest]) {
				return failure("INVALID_ARGUMENT", "Game Agent %s must be a private definition or builtin/assistant", ref)
			}
		}
		return checkRefs(m.Game.Uses.Toolsets, sets)
	}
	return nil
}

func validEndpoint(p string) bool {
	u, err := url.Parse(p)
	return err == nil && strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") && !strings.ContainsAny(p, "\\\r\n") && u.Host == "" && u.RawQuery == "" && u.Fragment == "" && !strings.Contains(u.Path, "..")
}

type closedSchemaLoader struct{}

func (closedSchemaLoader) Load(location string) (any, error) {
	return nil, fmt.Errorf("external schema references are disabled: %s", location)
}

func compileSchema(raw []byte) (*jsonschema.Schema, error) {
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, failure("INVALID_ARGUMENT", "Invalid JSON Schema: %v", err)
	}
	c := jsonschema.NewCompiler()
	c.UseLoader(closedSchemaLoader{})
	c.DefaultDraft(jsonschema.Draft2020)
	if err = c.AddResource("https://denova.invalid/schema", value); err == nil {
		if schema, cerr := c.Compile("https://denova.invalid/schema"); cerr == nil {
			return schema, nil
		} else {
			err = cerr
		}
	}
	return nil, failure("INVALID_ARGUMENT", "Invalid JSON Schema: %v", err)
}

func validateJSONSchema(schemaRaw, data []byte) error {
	schema, err := compileSchema(schemaRaw)
	if err != nil {
		return err
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err == nil {
		err = schema.Validate(value)
	}
	if err != nil {
		return failure("INVALID_ARGUMENT", "Schema validation failed: %v", err)
	}
	return nil
}
