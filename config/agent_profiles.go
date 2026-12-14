package config

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"

	"denova/internal/revisionfile"
	"github.com/gofrs/flock"
	toml "github.com/pelletier/go-toml/v2"
)

const (
	AgentProfilesDirectoryName       = "agents"
	agentProfilesMarkerName          = ".profiles-v1"
	agentProfilesBackupSuffix        = ".v0.3.3-agent-profiles.bak"
	agentProfileSchemaVersion        = 1
	agentRuntimeProfileSchemaVersion = 2
	agentProfileDefaultsFilename     = "defaults.toml"
)

const agentsProjectInstructions = `# Agents Project

This Project contains the user's editable Agent Profiles. Built-in runtime contracts remain product-owned and are not copied here.

- main/defaults.toml stores shared Agent defaults; the remaining main/*.toml files store one main Agent override partitioned by runtime.
- custom/*.toml stores one complete Custom Main Agent per stable ID.
- subagents/*.toml stores one delegated SubAgent per stable ID. SubAgents are never main Agents.
- Read trajectory://index only when evidence is needed. Trajectory is a read-only projection of Sessions, Runs, and Outcomes.
- Make the smallest evidence-backed change. Keep each file independently valid so one bad profile cannot invalidate the catalog.
- Use Project Versions to review or restore changes. There is one working state; there are no Draft, Candidate, or Published profile states.
`

var ErrInvalidAgentProfile = errors.New("invalid Agent Profile")

type AgentProfileOperation string

const (
	AgentProfileReplace AgentProfileOperation = "replace"
	AgentProfileDelete  AgentProfileOperation = "delete"
)

type UserSettingsMutationRequest struct {
	ExpectedRevision string
	ProfilePaths     []string
	Mutate           func(Settings) (Settings, error)
}
type AgentProfileChange struct {
	Path, BaseRevision string
	Operation          AgentProfileOperation
	Content            []byte
	Err                error
}
type UserConfigChange struct {
	BaseRevision string
	Settings     Settings
}
type UserSettingsMutation struct {
	Config   *UserConfigChange
	Profiles []AgentProfileChange
}

type mainAgentProfileDocument struct {
	SchemaVersion       int                  `toml:"schema_version"`
	Kind                string               `toml:"kind"`
	Runtime             *RuntimePreferences  `toml:"runtime,omitempty"`
	Model               AgentModelOverride   `toml:"model,omitempty"`
	Tools               AgentToolOverride    `toml:"tools,omitempty"`
	Prompt              AgentPromptOverride  `toml:"prompt,omitempty"`
	Skills              AgentSkillOverride   `toml:"skills,omitempty"`
	Context             AgentContextOverride `toml:"context,omitempty"`
	GeneralSubAgent     *bool                `toml:"general_subagent_enabled,omitempty"`
	ToolParallelism     *int                 `toml:"tool_parallelism,omitempty"`
	SubAgentParallelism *int                 `toml:"subagent_parallelism,omitempty"`
	ImageAPIProfileID   string               `toml:"image_api_profile_id,omitempty"`
	DefaultImageAgentID *string              `toml:"default_image_agent_id,omitempty"`
}

type agentCollectionDocument[T any] struct {
	SchemaVersion int    `toml:"schema_version"`
	Kind          string `toml:"kind"`
	Agent         T      `toml:"agent"`
}

type fixedAgentProfile struct{ Kind, FileKind, Filename string }

var allMainAgentProfiles = []fixedAgentProfile{
	{"default", "defaults", agentProfileDefaultsFilename},
	{AgentKindGeneral, AgentKindGeneral, "general.toml"},
	{AgentKindIDE, AgentKindIDE, "writing.toml"},
	{AgentKindInteractiveStory, AgentKindInteractiveStory, "game.toml"},
	{AgentKindImage, AgentKindImage, "image.toml"},
	{AgentKindVersionSummary, AgentKindVersionSummary, "version-summary.toml"},
	{AgentKindToolAgent, AgentKindToolAgent, "tool-agent.toml"},
}
var agentProfileDirs = []string{"main", "custom", "subagents"}

func AgentProfilesRoot(dataDir string) string {
	return filepath.Join(strings.TrimSpace(dataDir), AgentProfilesDirectoryName)
}
func agentProfilesMarkerPath(dataDir string) string {
	return filepath.Join(AgentProfilesRoot(dataDir), agentProfilesMarkerName)
}

func withAgentProfilesLock(dataDir string, fn func() error) error {
	if dataDir = strings.TrimSpace(dataDir); dataDir == "" {
		return errors.New("Agent Profile data directory is required")
	}
	lockPath := filepath.Join(dataDir, "runtime", "agent-profiles.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return fmt.Errorf("create Agent Profile runtime directory: %w", err)
	}
	lock := flock.New(lockPath)
	if err := lock.Lock(); err != nil {
		return fmt.Errorf("lock Agent Profiles: %w", err)
	}
	defer func() { _ = lock.Unlock() }()
	return fn()
}

// EnsureAgentProfiles performs the v0.3.3 user-settings migration and seeds the Agents Project.
func EnsureAgentProfiles(dataDir string) error {
	return withAgentProfilesLock(dataDir, func() error { return ensureAgentProfilesLocked(dataDir) })
}

func ensureAgentProfilesLocked(dataDir string) error {
	root := AgentProfilesRoot(dataDir)
	for _, dir := range agentProfileDirs {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			return fmt.Errorf("create Agent Profile directory %s: %w", dir, err)
		}
	}
	if err := writeAgentProfileFile(filepath.Join(root, "AGENTS.md"), []byte(agentsProjectInstructions), 0o644, true); err != nil {
		return fmt.Errorf("write Agents Project instructions: %w", err)
	}
	if _, err := os.Stat(agentProfilesMarkerPath(dataDir)); err == nil {
		return writeEncodedProfiles(root, Settings{}, true)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("inspect Agent Profile marker: %w", err)
	}
	userPath := UserConfigPath(dataDir)
	legacy, err := ReadSettingsFile(userPath)
	if err != nil {
		return err
	}
	if legacyProfiles := extractAgentProfileSettings(legacy); !reflect.DeepEqual(legacyProfiles, Settings{}) {
		if content, err := os.ReadFile(userPath); err == nil {
			if err := writeAgentProfileFile(userPath+agentProfilesBackupSuffix, content, 0o600, true); err != nil {
				return fmt.Errorf("write Agent settings migration backup: %w", err)
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("read Agent settings migration source: %w", err)
		}
		if err := writeEncodedProfiles(root, legacyProfiles, false); err != nil {
			return fmt.Errorf("import v0.3.3 Agent settings: %w", err)
		}
		applyAgentProfileLayer(&legacy, Settings{})
		if err := WriteSettingsFile(userPath, legacy); err != nil {
			return fmt.Errorf("remove migrated Agent settings from user config: %w", err)
		}
		slog.Info("[config/agent_profiles.go] migrated v0.3.3 Agent settings into Agents Project", "source", userPath, "destination", root)
	} else if err := writeEncodedProfiles(root, Settings{}, true); err != nil {
		return err
	}
	return writeAgentProfileFile(agentProfilesMarkerPath(dataDir), []byte("schema_version = 1\n"), 0o644, false)
}

func writeEncodedProfiles(root string, s Settings, onlyIfMissing bool) error {
	files, err := encodeAgentProfileFiles(s)
	if err != nil {
		return err
	}
	for rel, content := range files {
		if err := writeAgentProfileFile(filepath.Join(root, filepath.FromSlash(rel)), content, 0o644, onlyIfMissing); err != nil {
			return fmt.Errorf("write Agent Profile %s: %w", rel, err)
		}
	}
	return nil
}

func writeAgentProfileFile(path string, content []byte, mode fs.FileMode, onlyIfMissing bool) error {
	if onlyIfMissing {
		if _, err := os.Stat(path); err == nil {
			return nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	_, err := revisionfile.ReplaceIfRevision(context.Background(), path, "", content, revisionfile.Options{FileMode: mode, DirectoryMode: 0o755})
	return err
}

// LoadAgentProfileSettings loads only valid files; malformed profiles are isolated and logged.
func LoadAgentProfileSettings(dataDir string) (Settings, bool, error) {
	var settings Settings
	var ready bool
	err := withAgentProfilesLock(dataDir, func() error {
		if _, err := os.Stat(agentProfilesMarkerPath(dataDir)); errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return fmt.Errorf("inspect Agent Profile marker: %w", err)
		}
		ready = true
		files, err := readAgentProfileSnapshots(AgentProfilesRoot(dataDir), false)
		if err == nil {
			settings = loadAgentProfileSettingsFromSnapshots(AgentProfilesRoot(dataDir), files)
		}
		return err
	})
	return settings, ready, err
}

func readUserStateLocked(dataDir string, withRevision bool) (plain Settings, plainRev string, files map[string]revisionfile.Snapshot, merged Settings, rev string, err error) {
	if plain, plainRev, err = readSettingsFileWithRevision(UserConfigPath(dataDir)); err != nil {
		return
	}
	root := AgentProfilesRoot(dataDir)
	if files, err = readAgentProfileSnapshots(root, withRevision); err != nil {
		return
	}
	merged = plain
	applyAgentProfileLayer(&merged, loadAgentProfileSettingsFromSnapshots(root, files))
	rev = userSettingsFilesRevision(plainRev, files)
	return
}

func loadUserSettingsWithProfilesAndRevision(dataDir string) (Settings, string, error) {
	var merged Settings
	var rev string
	err := withAgentProfilesLock(dataDir, func() error {
		if err := ensureAgentProfilesLocked(dataDir); err != nil {
			return err
		}
		var err error
		_, _, _, merged, rev, err = readUserStateLocked(dataDir, false)
		return err
	})
	return merged, rev, err
}

func readAgentProfileSnapshots(root string, withRevision bool) (map[string]revisionfile.Snapshot, error) {
	files := make(map[string]revisionfile.Snapshot, len(allMainAgentProfiles))
	for _, dir := range agentProfileDirs {
		dirPath := filepath.Join(root, dir)
		entries, err := os.ReadDir(dirPath)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".toml") || entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			rel, abs := dir+"/"+entry.Name(), filepath.Join(dirPath, entry.Name())
			if withRevision {
				if snap, err := revisionfile.Read(context.Background(), abs); err != nil {
					return nil, err
				} else if snap.Exists {
					files[rel] = snap
				}
			} else if content, err := os.ReadFile(abs); err == nil {
				files[rel] = revisionfile.Snapshot{Content: content, Exists: true}
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
		}
	}
	return files, nil
}

func loadAgentProfileSettingsFromSnapshots(root string, files map[string]revisionfile.Snapshot) Settings {
	var s Settings
	for _, p := range allMainAgentProfiles {
		if snap, ok := files["main/"+p.Filename]; ok {
			abs := filepath.Join(root, "main", p.Filename)
			if doc, err := decodeMainAgentProfile(abs, snap.Content, p); err != nil {
				slog.Warn("[config/agent_profiles.go] ignored invalid main Agent Profile", "path", abs, "error", err)
			} else {
				_ = applyMainAgentProfile(&s, doc, p)
			}
		}
	}
	for rel, snap := range files {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		switch filepath.ToSlash(filepath.Dir(rel)) {
		case "custom":
			if agent, err := decodeCustomAgentProfile(abs, snap.Content); err != nil {
				slog.Warn("[config/agent_profiles.go] ignored invalid Custom Main Agent Profile", "path", abs, "error", err)
			} else {
				s.CustomAgents = append(s.CustomAgents, agent)
			}
		case "subagents":
			if agent, err := decodeSubAgentProfile(abs, snap.Content); err != nil {
				slog.Warn("[config/agent_profiles.go] ignored invalid SubAgent Profile", "path", abs, "error", err)
			} else {
				s.SubAgents = append(s.SubAgents, agent)
			}
		}
	}
	sort.Slice(s.CustomAgents, func(i, j int) bool { return s.CustomAgents[i].ID < s.CustomAgents[j].ID })
	sort.Slice(s.SubAgents, func(i, j int) bool { return s.SubAgents[i].ID < s.SubAgents[j].ID })
	return sanitizeEditableSettings(s)
}

func encodeMainAgentProfile(s Settings, p fixedAgentProfile) ([]byte, error) {
	if p.Kind != "default" {
		if err := validateSettingsRuntimes(s); err != nil {
			return nil, err
		}
		if _, ok := LookupAgentKind(p.Kind); !ok {
			return nil, fmt.Errorf("unknown main Agent kind %q", p.Kind)
		}
	}
	doc := mainAgentProfileDocument{
		SchemaVersion: agentProfileSchemaVersion, Kind: p.FileKind,
		Model: *s.AgentModels.slotPtr(p.Kind), Tools: *s.AgentTools.slotPtr(p.Kind),
		Prompt: *s.AgentPrompts.slotPtr(p.Kind), Skills: *s.AgentSkills.slotPtr(p.Kind), Context: *s.AgentContexts.slotPtr(p.Kind),
	}
	if ptr := s.GeneralSubAgents.slotPtr(p.Kind); ptr != nil {
		doc.GeneralSubAgent = *ptr
	}
	if ptr := s.AgentRuntimes.slotPtr(p.Kind); ptr != nil {
		doc.Runtime = *ptr
	}
	switch p.Kind {
	case AgentKindInteractiveStory:
		doc.ToolParallelism, doc.SubAgentParallelism = s.AgentToolParallelism, s.AgentSubAgentParallelism
	case AgentKindImage:
		doc.ImageAPIProfileID, doc.DefaultImageAgentID = strings.TrimSpace(s.DefaultImageAPIProfileID), s.DefaultImageAgentID
	}
	if doc.Runtime != nil {
		doc.SchemaVersion = agentRuntimeProfileSchemaVersion
	}
	return toml.Marshal(doc)
}

func decodeMainAgentProfile(path string, content []byte, p fixedAgentProfile) (mainAgentProfileDocument, error) {
	var doc mainAgentProfileDocument
	if err := toml.Unmarshal(content, &doc); err != nil {
		return doc, fmt.Errorf("decode Agent Profile %s: %w", path, err)
	}
	var probe Settings
	if err := applyMainAgentProfile(&probe, doc, p); err != nil {
		return mainAgentProfileDocument{}, fmt.Errorf("validate Agent Profile %s: %w", path, err)
	}
	return doc, nil
}

func applyMainAgentProfile(s *Settings, doc mainAgentProfileDocument, p fixedAgentProfile) error {
	maxVer := agentRuntimeProfileSchemaVersion
	if p.Kind == "default" {
		maxVer = agentProfileSchemaVersion
	}
	if doc.SchemaVersion < agentProfileSchemaVersion || doc.SchemaVersion > maxVer {
		return fmt.Errorf("unsupported Agent Profile schema_version %d", doc.SchemaVersion)
	}
	if doc.Kind = strings.TrimSpace(doc.Kind); doc.Kind != p.FileKind {
		return fmt.Errorf("Agent Profile kind %q does not match file kind %q", doc.Kind, p.FileKind)
	}
	applySlots := true
	if p.Kind != "default" {
		if doc.Runtime != nil {
			if doc.SchemaVersion != agentRuntimeProfileSchemaVersion {
				return fmt.Errorf("runtime preferences require Agent Profile schema_version %d", agentRuntimeProfileSchemaVersion)
			}
			if !isExternalRuntimeAgentKind(p.Kind) {
				return fmt.Errorf("%w: runtime preferences are not supported for %q", ErrInvalidAgentRuntime, p.Kind)
			}
			if err := doc.Runtime.Validate(); err != nil {
				return err
			}
		}
		def, ok := LookupAgentKind(p.Kind)
		if !ok {
			return fmt.Errorf("unknown main Agent kind %q", p.Kind)
		}
		applySlots = len(def.ToolCapabilities) > 0
	}
	*s.AgentModels.slotPtr(p.Kind) = doc.Model
	if applySlots {
		*s.AgentTools.slotPtr(p.Kind), *s.AgentPrompts.slotPtr(p.Kind) = doc.Tools, doc.Prompt
		*s.AgentSkills.slotPtr(p.Kind), *s.AgentContexts.slotPtr(p.Kind) = doc.Skills, doc.Context
	}
	if ptr := s.GeneralSubAgents.slotPtr(p.Kind); ptr != nil {
		*ptr = doc.GeneralSubAgent
	}
	if ptr := s.AgentRuntimes.slotPtr(p.Kind); ptr != nil {
		*ptr = doc.Runtime
	}
	switch p.Kind {
	case AgentKindInteractiveStory:
		s.AgentToolParallelism, s.AgentSubAgentParallelism = doc.ToolParallelism, doc.SubAgentParallelism
	case AgentKindImage:
		s.DefaultImageAPIProfileID, s.DefaultImageAgentID = strings.TrimSpace(doc.ImageAPIProfileID), doc.DefaultImageAgentID
	}
	return nil
}

func decodeProfileItem[T any](path string, content []byte, label, expectedKind string, allowV2 bool, sanitize func([]T) []T) (T, int, error) {
	var zero T
	var doc agentCollectionDocument[T]
	if err := toml.Unmarshal(content, &doc); err != nil {
		return zero, 0, fmt.Errorf("decode %s %s: %w", label, path, err)
	}
	if (doc.SchemaVersion != agentProfileSchemaVersion && (!allowV2 || doc.SchemaVersion != agentRuntimeProfileSchemaVersion)) || strings.TrimSpace(doc.Kind) != expectedKind {
		return zero, 0, fmt.Errorf("invalid %s header in %s", label, path)
	}
	items := sanitize([]T{doc.Agent})
	if len(items) != 1 {
		return zero, 0, fmt.Errorf("invalid %s in %s", label, path)
	}
	if id := strField(items[0], "ID"); id != strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)) {
		return zero, 0, fmt.Errorf("%s ID %q does not match filename %q", label, id, filepath.Base(path))
	}
	return items[0], doc.SchemaVersion, nil
}

func decodeCustomAgentProfile(path string, content []byte) (CustomAgentConfig, error) {
	agent, ver, err := decodeProfileItem(path, content, "Custom Main Agent Profile", "custom_main_agent", true, SanitizeCustomAgents)
	if err != nil {
		return CustomAgentConfig{}, err
	}
	if agent.Runtime != nil && ver != agentRuntimeProfileSchemaVersion {
		return CustomAgentConfig{}, fmt.Errorf("runtime preferences require Agent Profile schema_version %d", agentRuntimeProfileSchemaVersion)
	}
	if agent.Name == "" || CustomAgentRuntimeKind(agent) == "" {
		return CustomAgentConfig{}, fmt.Errorf("invalid Custom Main Agent Profile in %s", path)
	}
	if err := validateSettingsRuntimes(Settings{CustomAgents: []CustomAgentConfig{agent}}); err != nil {
		return CustomAgentConfig{}, fmt.Errorf("validate Custom Main Agent Profile %s: %w", path, err)
	}
	return agent, nil
}

func decodeSubAgentProfile(path string, content []byte) (SubAgentConfig, error) {
	agent, _, err := decodeProfileItem(path, content, "SubAgent Profile", "subagent", false, SanitizeSubAgents)
	return agent, err
}

func extractAgentProfileSettings(s Settings) Settings {
	var out Settings
	applyAgentProfileLayer(&out, s)
	return out
}

func applyAgentProfileLayer(dst *Settings, src Settings) {
	dst.DefaultImageAPIProfileID, dst.DefaultImageAgentID = src.DefaultImageAPIProfileID, src.DefaultImageAgentID
	dst.AgentRuntimes = MergeAgentRuntimeSettings(AgentRuntimeSettings{}, src.AgentRuntimes)
	replaceActiveAgentSlots(&dst.AgentModels, src.AgentModels)
	replaceActiveAgentSlots(&dst.AgentTools, src.AgentTools)
	replaceActiveAgentSlots(&dst.AgentPrompts, src.AgentPrompts)
	replaceActiveAgentSlots(&dst.AgentSkills, src.AgentSkills)
	replaceActiveAgentSlots(&dst.AgentContexts, src.AgentContexts)
	cm := dst.GeneralSubAgents.ConfigManager
	dst.GeneralSubAgents = src.GeneralSubAgents
	dst.GeneralSubAgents.ConfigManager = cm
	dst.SubAgents, dst.CustomAgents = slices.Clone(src.SubAgents), slices.Clone(src.CustomAgents)
	dst.AgentToolParallelism, dst.AgentSubAgentParallelism = src.AgentToolParallelism, src.AgentSubAgentParallelism
}

// UserSettingsRevision covers config.toml plus every Profile file for stale UI snapshot detection.
func UserSettingsRevision(dataDir string) (string, error) {
	if _, err := os.Stat(agentProfilesMarkerPath(dataDir)); errors.Is(err, fs.ErrNotExist) {
		return SettingsFileRevision(UserConfigPath(dataDir))
	} else if err != nil {
		return "", err
	}
	var rev string
	err := withAgentProfilesLock(dataDir, func() error {
		plain, err := revisionfile.Read(context.Background(), UserConfigPath(dataDir))
		if err != nil {
			return err
		}
		files, err := readAgentProfileSnapshots(AgentProfilesRoot(dataDir), true)
		if err == nil {
			rev = userSettingsFilesRevision(plain.Revision, files)
		}
		return err
	})
	return rev, err
}

func userSettingsFilesRevision(plainRev string, files map[string]revisionfile.Snapshot) string {
	hash := sha256.New()
	_, _ = hash.Write([]byte("config\x00" + plainRev + "\x00"))
	for _, p := range slices.Sorted(maps.Keys(files)) {
		_, _ = hash.Write([]byte(p + "\x00"))
		_, _ = hash.Write(files[p].Content)
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func MutateUserSettings(dataDir, expectedRevision string, mutate func(Settings) (Settings, error)) (string, error) {
	plan, err := PlanUserSettingsMutation(dataDir, UserSettingsMutationRequest{ExpectedRevision: expectedRevision, Mutate: mutate})
	if err != nil {
		return "", err
	}
	if len(plan.Profiles) != 0 {
		return "", errors.New("Agent Profile mutations require the Agents Project change service")
	}
	if plan.Config != nil {
		if err := WriteSettingsFileIfRevision(UserConfigPath(dataDir), plan.Config.Settings, plan.Config.BaseRevision); err != nil {
			return "", err
		}
	}
	return UserSettingsRevision(dataDir)
}

func PlanUserSettingsMutation(dataDir string, request UserSettingsMutationRequest) (UserSettingsMutation, error) {
	if request.Mutate == nil {
		return UserSettingsMutation{}, errors.New("settings mutator is nil")
	}
	if err := EnsureAgentProfiles(dataDir); err != nil {
		return UserSettingsMutation{}, err
	}
	var plan UserSettingsMutation
	err := withAgentProfilesLock(dataDir, func() error {
		plain, plainRev, files, current, rev, err := readUserStateLocked(dataDir, true)
		if err != nil {
			return err
		}
		if request.ExpectedRevision != "" && request.ExpectedRevision != rev {
			return ErrSettingsRevisionConflict
		}
		before, err := encodeAgentProfileFiles(current)
		if err != nil {
			return err
		}
		marshalPlain := func(s Settings) (Settings, []byte, error) {
			applyAgentProfileLayer(&s, Settings{})
			b, err := toml.Marshal(sanitizeEditableSettings(s))
			return s, b, err
		}
		_, plainBefore, err := marshalPlain(plain)
		if err != nil {
			return err
		}
		next, err := request.Mutate(current)
		if err != nil {
			return err
		}
		next = sanitizeEditableSettings(next)
		after, err := encodeAgentProfileFiles(next)
		if err != nil {
			return err
		}
		nextPlain, plainAfter, err := marshalPlain(next)
		if err != nil {
			return err
		}
		if !bytes.Equal(plainBefore, plainAfter) {
			plan.Config = &UserConfigChange{BaseRevision: plainRev, Settings: nextPlain}
		}
		pathSet, explicit := map[string]bool{}, map[string]bool{}
		for _, m := range []map[string][]byte{before, after} {
			for p := range m {
				pathSet[p] = true
			}
		}
		for _, p := range request.ProfilePaths {
			pathSet[p], explicit[p] = true, true
		}
		for _, p := range slices.Sorted(maps.Keys(pathSet)) {
			changed := !bytes.Equal(before[p], after[p])
			if !changed && !explicit[p] {
				continue
			}
			base := files[p]
			if !base.Exists {
				base.Revision = revisionfile.MissingRevision
			}
			change := AgentProfileChange{Path: p, BaseRevision: base.Revision, Operation: AgentProfileReplace, Content: after[p]}
			if base.Exists {
				if err := validateAgentProfileFile(p, base.Content); err != nil {
					change.Err = fmt.Errorf("%w: %s: %v", ErrInvalidAgentProfile, p, err)
				}
			}
			if change.Err == nil && !changed {
				continue
			}
			if !hasKey(after, p) {
				change.Operation = AgentProfileDelete
			}
			plan.Profiles = append(plan.Profiles, change)
		}
		return nil
	})
	return plan, err
}

func AgentProfilePath(kind string) (string, error) {
	if p, ok := findByID(allMainAgentProfiles, kind, func(f fixedAgentProfile) string { return f.Kind }); ok {
		return "main/" + p.Filename, nil
	}
	return "", fmt.Errorf("unknown Agent Profile kind %q", kind)
}

func AgentProfilePatchPaths(changes json.RawMessage) ([]string, error) {
	if _, err := decodeSettingsPatchObject(changes); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(changes, &fields); err != nil {
		return nil, err
	}
	paths := map[string]bool{}
	for field, value := range fields {
		switch field {
		case "agent_runtimes", "agent_models", "agent_tools", "agent_prompts", "agent_skills", "agent_context", "general_sub_agents":
			var kinds map[string]json.RawMessage
			if err := json.Unmarshal(value, &kinds); err != nil {
				return nil, err
			}
			if kinds == nil {
				if field == "agent_runtimes" {
					paths["main/writing.toml"], paths["main/general.toml"] = true, true
					continue
				}
				for _, p := range allMainAgentProfiles {
					paths["main/"+p.Filename] = true
				}
			}
			for kind := range kinds {
				if kind != AgentKindConfigManager {
					p, err := AgentProfilePath(kind)
					if err != nil {
						return nil, err
					}
					paths[p] = true
				}
			}
		case "agent_tool_parallelism", "agent_subagent_parallelism":
			paths["main/general.toml"] = true
		case "default_image_api_profile_id", "default_image_agent_id":
			paths["main/image.toml"] = true
		}
	}
	return slices.Sorted(maps.Keys(paths)), nil
}

func encodeAgentProfileFiles(s Settings) (map[string][]byte, error) {
	files := make(map[string][]byte, len(allMainAgentProfiles)+len(s.CustomAgents)+len(s.SubAgents))
	for _, p := range allMainAgentProfiles {
		content, err := encodeMainAgentProfile(s, p)
		if err != nil {
			return nil, err
		}
		files["main/"+p.Filename] = content
	}
	for _, a := range SanitizeCustomAgents(s.CustomAgents) {
		if err := validateSettingsRuntimes(Settings{CustomAgents: []CustomAgentConfig{a}}); err != nil {
			return nil, err
		}
		ver := agentProfileSchemaVersion
		if a.Runtime != nil {
			ver = agentRuntimeProfileSchemaVersion
		}
		content, err := toml.Marshal(agentCollectionDocument[CustomAgentConfig]{ver, "custom_main_agent", a})
		if err != nil {
			return nil, err
		}
		files["custom/"+a.ID+".toml"] = content
	}
	for _, a := range SanitizeSubAgents(s.SubAgents) {
		content, err := toml.Marshal(agentCollectionDocument[SubAgentConfig]{agentProfileSchemaVersion, "subagent", a})
		if err != nil {
			return nil, err
		}
		files["subagents/"+a.ID+".toml"] = content
	}
	return files, nil
}

func validateAgentProfileFile(path string, content []byte) error {
	for _, p := range allMainAgentProfiles {
		if path == "main/"+p.Filename {
			_, err := decodeMainAgentProfile(path, content, p)
			return err
		}
	}
	switch filepath.ToSlash(filepath.Dir(path)) {
	case "custom":
		_, err := decodeCustomAgentProfile(path, content)
		return err
	case "subagents":
		_, err := decodeSubAgentProfile(path, content)
		return err
	}
	return fmt.Errorf("unknown Agent Profile path %q", strings.TrimSpace(path))
}
