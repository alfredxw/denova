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
	"strings"
	"sync"

	"denova/internal/revisionfile"
	"github.com/gofrs/flock"
	toml "github.com/pelletier/go-toml/v2"
)

const (
	agentProfilesMarkerName          = ".profiles-v1"
	agentProfilesBackupSuffix        = ".v0.3.3-agent-profiles.bak"
	agentProfileSchemaVersion        = 1
	agentRuntimeProfileSchemaVersion = 2
	agentsProjectInstructions        = `# Agents Project

This Project contains the user's editable Agent Profiles. Built-in runtime contracts remain product-owned and are not copied here.

- main/defaults.toml stores shared Agent defaults; the remaining main/*.toml files store one main Agent override partitioned by runtime.
- custom/*.toml stores one complete Custom Main Agent per stable ID.
- subagents/*.toml stores one delegated SubAgent per stable ID. SubAgents are never main Agents.
- Read trajectory://index only when evidence is needed. Trajectory is a read-only projection of Sessions, Runs, and Outcomes.
- Make the smallest evidence-backed change. Keep each file independently valid so one bad profile cannot invalidate the catalog.
- Use Project Versions to review or restore changes. There is one working state; there are no Draft, Candidate, or Published profile states.
`
)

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

var (
	allMainAgentProfiles = []fixedAgentProfile{
		{"default", "defaults", "defaults.toml"}, {AgentKindGeneral, AgentKindGeneral, "general.toml"},
		{AgentKindIDE, AgentKindIDE, "writing.toml"}, {AgentKindInteractiveStory, AgentKindInteractiveStory, "game.toml"},
		{AgentKindImage, AgentKindImage, "image.toml"}, {AgentKindVersionSummary, AgentKindVersionSummary, "version-summary.toml"},
		{AgentKindToolAgent, AgentKindToolAgent, "tool-agent.toml"},
	}
	agentProfileDirs = [3]string{"main", "custom", "subagents"}

	userSettingsReadCache struct {
		mu      sync.RWMutex
		entries map[string]*cachedUserSettings
	}
)

type fileStatStamp struct {
	rel         string
	size        int64
	modTimeNano int64
}

type cachedUserSettings struct {
	configExists  bool
	configSize    int64
	configModTime int64
	profileStamps []fileStatStamp
	merged        Settings
	rev           string
}

func invalidateUserSettingsCache(dataDir string) {
	if dataDir = strings.TrimSpace(dataDir); dataDir == "" {
		return
	}
	userSettingsReadCache.mu.Lock()
	delete(userSettingsReadCache.entries, filepath.Clean(dataDir))
	userSettingsReadCache.mu.Unlock()
}

func cloneCachedSettings(s Settings) Settings {
	out := s
	if s.ModelEndpoints != nil {
		out.ModelEndpoints = slices.Clone(s.ModelEndpoints)
		for i := range out.ModelEndpoints {
			out.ModelEndpoints[i].Headers = maps.Clone(out.ModelEndpoints[i].Headers)
		}
	}
	if s.ModelProfiles != nil {
		out.ModelProfiles = slices.Clone(s.ModelProfiles)
		for i := range out.ModelProfiles {
			out.ModelProfiles[i].Headers = maps.Clone(out.ModelProfiles[i].Headers)
		}
	}
	if s.ImageAPIEndpoints != nil {
		out.ImageAPIEndpoints = slices.Clone(s.ImageAPIEndpoints)
		for i := range out.ImageAPIEndpoints {
			out.ImageAPIEndpoints[i].Headers = maps.Clone(out.ImageAPIEndpoints[i].Headers)
		}
	}
	out.ImageAPIProfiles = slices.Clone(s.ImageAPIProfiles)
	out.TerminalCommands = slices.Clone(s.TerminalCommands)
	out.AgentApprovalRules = slices.Clone(s.AgentApprovalRules)
	out.SubAgents = slices.Clone(s.SubAgents)
	out.CustomAgents = slices.Clone(s.CustomAgents)
	if s.AgentQuickPrompts != nil {
		out.AgentQuickPrompts = make(AgentQuickPromptRegistry, len(s.AgentQuickPrompts))
		for k, v := range s.AgentQuickPrompts {
			out.AgentQuickPrompts[k] = slices.Clone(v)
		}
	}
	return out
}

func statUserSettingsFast(dataDir string) (cfgExists bool, cfgSize, cfgMod int64, stamps []fileStatStamp, seeded bool, err error) {
	root := AgentProfilesRoot(dataDir)
	if _, statErr := os.Stat(filepath.Join(root, agentProfilesMarkerName)); errors.Is(statErr, fs.ErrNotExist) {
		return false, 0, 0, nil, false, nil
	} else if statErr != nil {
		return false, 0, 0, nil, false, statErr
	}
	if _, statErr := os.Stat(filepath.Join(root, "AGENTS.md")); errors.Is(statErr, fs.ErrNotExist) {
		return false, 0, 0, nil, false, nil
	} else if statErr != nil {
		return false, 0, 0, nil, false, statErr
	}
	if info, statErr := os.Stat(UserConfigPath(dataDir)); statErr == nil && !info.IsDir() {
		cfgExists, cfgSize, cfgMod = true, info.Size(), info.ModTime().UnixNano()
	} else if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return false, 0, 0, nil, false, statErr
	}
	mainFound := 0
	stamps = make([]fileStatStamp, 0, len(allMainAgentProfiles)+4)
	for _, dir := range agentProfileDirs {
		entries, readErr := os.ReadDir(filepath.Join(root, dir))
		if errors.Is(readErr, fs.ErrNotExist) {
			return false, 0, 0, nil, false, nil
		} else if readErr != nil {
			return false, 0, 0, nil, false, readErr
		}
		for _, e := range entries {
			if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".toml") || e.Type()&os.ModeSymlink != 0 {
				continue
			}
			info, infoErr := e.Info()
			if infoErr != nil {
				return false, 0, 0, nil, false, infoErr
			}
			rel := dir + "/" + e.Name()
			if dir == "main" {
				if _, ok := findByID(allMainAgentProfiles, e.Name(), func(f fixedAgentProfile) string { return f.Filename }); ok {
					mainFound++
				}
			}
			stamps = append(stamps, fileStatStamp{rel: rel, size: info.Size(), modTimeNano: info.ModTime().UnixNano()})
		}
	}
	if mainFound < len(allMainAgentProfiles) {
		return false, 0, 0, nil, false, nil
	}
	slices.SortFunc(stamps, func(a, b fileStatStamp) int { return strings.Compare(a.rel, b.rel) })
	return cfgExists, cfgSize, cfgMod, stamps, true, nil
}

func AgentProfilesRoot(dataDir string) string {
	return filepath.Join(strings.TrimSpace(dataDir), "agents")
}

func hasProfileMarker(dataDir string) (bool, error) {
	if _, err := os.Stat(filepath.Join(AgentProfilesRoot(dataDir), agentProfilesMarkerName)); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else {
		return err == nil, err
	}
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
	invalidateUserSettingsCache(dataDir)
	return withAgentProfilesLock(dataDir, func() error { return ensureAgentProfilesLocked(dataDir) })
}

func ensureAgentProfilesLocked(dataDir string) error {
	root := AgentProfilesRoot(dataDir)
	writeFile := func(path string, content []byte, mode fs.FileMode, onlyMissing bool) error {
		exp := ""
		if onlyMissing {
			exp = revisionfile.MissingRevision
		}
		if _, err := revisionfile.ReplaceIfRevision(context.Background(), path, exp, content, revisionfile.Options{FileMode: mode, DirectoryMode: 0o755}); !onlyMissing || !errors.Is(err, revisionfile.ErrRevisionConflict) {
			return err
		}
		return nil
	}
	writeProfiles := func(s Settings, onlyMissing bool) error {
		files, err := encodeAgentProfileFiles(s)
		for rel, content := range files {
			if err == nil {
				err = writeFile(filepath.Join(root, filepath.FromSlash(rel)), content, 0o644, onlyMissing)
			}
		}
		return err
	}
	for _, dir := range agentProfileDirs {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			return err
		}
	}
	if err := writeFile(filepath.Join(root, "AGENTS.md"), []byte(agentsProjectInstructions), 0o644, true); err != nil {
		return err
	}
	if ready, err := hasProfileMarker(dataDir); err != nil {
		return err
	} else if ready {
		return writeProfiles(Settings{}, true)
	}
	userPath := UserConfigPath(dataDir)
	legacy, err := ReadSettingsFile(userPath)
	if err != nil {
		return err
	}
	if lp := extractAgentProfileSettings(legacy); !reflect.DeepEqual(lp, Settings{}) {
		if content, rErr := os.ReadFile(userPath); rErr == nil {
			err = writeFile(userPath+agentProfilesBackupSuffix, content, 0o600, true)
		} else if !errors.Is(rErr, fs.ErrNotExist) {
			err = rErr
		}
		if err == nil {
			if err = writeProfiles(lp, false); err == nil {
				applyAgentProfileLayer(&legacy, Settings{})
				err = WriteSettingsFile(userPath, legacy)
			}
		}
		if err != nil {
			return err
		}
		slog.Info("[config/agent_profiles.go] migrated v0.3.3 Agent settings into Agents Project", "source", userPath, "destination", root)
	} else if err = writeProfiles(Settings{}, true); err != nil {
		return err
	}
	return writeFile(filepath.Join(root, agentProfilesMarkerName), []byte("schema_version = 1\n"), 0o644, false)
}

// LoadAgentProfileSettings loads only valid files; malformed profiles are isolated and logged.
func LoadAgentProfileSettings(dataDir string) (settings Settings, ready bool, err error) {
	err = withAgentProfilesLock(dataDir, func() error {
		if ready, err = hasProfileMarker(dataDir); err != nil || !ready {
			return err
		}
		root := AgentProfilesRoot(dataDir)
		files, rErr := readAgentProfileSnapshots(root)
		if rErr == nil {
			settings = loadAgentProfileSettingsFromSnapshots(root, files)
		}
		return rErr
	})
	return settings, ready, err
}

func readUserStateLocked(dataDir string) (plain Settings, plainRev string, files map[string]revisionfile.Snapshot, merged Settings, rev string, err error) {
	if plain, plainRev, err = readSettingsFileWithRevision(UserConfigPath(dataDir)); err == nil {
		root := AgentProfilesRoot(dataDir)
		if files, err = readAgentProfileSnapshots(root); err == nil {
			merged = plain
			applyAgentProfileLayer(&merged, loadAgentProfileSettingsFromSnapshots(root, files))
			rev = userSettingsFilesRevision(plainRev, files)
		}
	}
	return
}

func loadUserSettingsWithProfilesAndRevision(dataDir string) (merged Settings, rev string, err error) {
	cleanDir := filepath.Clean(strings.TrimSpace(dataDir))
	if cleanDir != "" && cleanDir != "." {
		if cfgExists, cfgSize, cfgMod, stamps, seeded, statErr := statUserSettingsFast(cleanDir); statErr == nil && seeded {
			userSettingsReadCache.mu.RLock()
			cached := userSettingsReadCache.entries[cleanDir]
			if cached != nil && cached.configExists == cfgExists && cached.configSize == cfgSize && cached.configModTime == cfgMod && slices.Equal(cached.profileStamps, stamps) {
				merged, rev = cloneCachedSettings(cached.merged), cached.rev
				userSettingsReadCache.mu.RUnlock()
				return merged, rev, nil
			}
			userSettingsReadCache.mu.RUnlock()

			// Profiles are already seeded: read without running the write-probing seeding path.
			if _, _, _, m, r, readErr := readUserStateLocked(cleanDir); readErr == nil {
				// Re-stat after reading to avoid caching a torn concurrent write.
				if c2, s2, m2, st2, ok2, err2 := statUserSettingsFast(cleanDir); err2 == nil && ok2 &&
					c2 == cfgExists && s2 == cfgSize && m2 == cfgMod && slices.Equal(st2, stamps) {
					userSettingsReadCache.mu.Lock()
					if userSettingsReadCache.entries == nil {
						userSettingsReadCache.entries = make(map[string]*cachedUserSettings, 4)
					}
					userSettingsReadCache.entries[cleanDir] = &cachedUserSettings{
						configExists: cfgExists, configSize: cfgSize, configModTime: cfgMod,
						profileStamps: stamps, merged: cloneCachedSettings(m), rev: r,
					}
					userSettingsReadCache.mu.Unlock()
				}
				return m, r, nil
			}
		}
	}
	err = withAgentProfilesLock(dataDir, func() error {
		if err = ensureAgentProfilesLocked(dataDir); err == nil {
			_, _, _, merged, rev, err = readUserStateLocked(dataDir)
		}
		return err
	})
	if err == nil && cleanDir != "" && cleanDir != "." {
		if cfgExists, cfgSize, cfgMod, stamps, seeded, statErr := statUserSettingsFast(cleanDir); statErr == nil && seeded {
			userSettingsReadCache.mu.Lock()
			if userSettingsReadCache.entries == nil {
				userSettingsReadCache.entries = make(map[string]*cachedUserSettings, 4)
			}
			userSettingsReadCache.entries[cleanDir] = &cachedUserSettings{
				configExists: cfgExists, configSize: cfgSize, configModTime: cfgMod,
				profileStamps: stamps, merged: cloneCachedSettings(merged), rev: rev,
			}
			userSettingsReadCache.mu.Unlock()
		}
	}
	return merged, rev, err
}

func readAgentProfileSnapshots(root string) (map[string]revisionfile.Snapshot, error) {
	files := make(map[string]revisionfile.Snapshot, len(allMainAgentProfiles))
	for _, dir := range agentProfileDirs {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".toml") || e.Type()&os.ModeSymlink != 0 {
				continue
			}
			snap, err := revisionfile.Read(context.Background(), filepath.Join(root, dir, e.Name()))
			if err != nil {
				return nil, err
			}
			if snap.Exists {
				files[dir+"/"+e.Name()] = snap
			}
		}
	}
	return files, nil
}

func decodeProfileSnapshot(rel, displayPath string, content []byte, dst *Settings) error {
	if p, ok := findByID(allMainAgentProfiles, rel, func(f fixedAgentProfile) string { return "main/" + f.Filename }); ok {
		return decodeMainAgentProfile(displayPath, content, p, dst)
	}
	switch filepath.ToSlash(filepath.Dir(rel)) {
	case "custom":
		a, ver, err := decodeProfileItem(displayPath, content, "Custom Main Agent Profile", "custom_main_agent", true, SanitizeCustomAgents)
		switch {
		case err != nil:
			return err
		case a.Runtime != nil && ver != agentRuntimeProfileSchemaVersion:
			return fmt.Errorf("runtime preferences require Agent Profile schema_version %d", agentRuntimeProfileSchemaVersion)
		case a.Name == "" || CustomAgentRuntimeKind(a) == "":
			return fmt.Errorf("invalid Custom Main Agent Profile in %s", displayPath)
		}
		if err = validateSettingsRuntimes(Settings{CustomAgents: []CustomAgentConfig{a}}); err != nil {
			return fmt.Errorf("validate Custom Main Agent Profile %s: %w", displayPath, err)
		}
		if dst != nil {
			dst.CustomAgents = append(dst.CustomAgents, a)
		}
		return nil
	case "subagents":
		a, _, err := decodeProfileItem(displayPath, content, "SubAgent Profile", "subagent", false, SanitizeSubAgents)
		if err == nil && dst != nil {
			dst.SubAgents = append(dst.SubAgents, a)
		}
		return err
	}
	return fmt.Errorf("unknown Agent Profile path %q", strings.TrimSpace(rel))
}

func loadAgentProfileSettingsFromSnapshots(root string, files map[string]revisionfile.Snapshot) (s Settings) {
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		if abs := filepath.Join(root, filepath.FromSlash(rel)); decodeProfileSnapshot(rel, abs, files[rel].Content, &s) != nil {
			slog.Warn("[config/agent_profiles.go] ignored invalid Agent Profile", "path", abs)
		}
	}
	slices.SortFunc(s.CustomAgents, func(a, b CustomAgentConfig) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(s.SubAgents, func(a, b SubAgentConfig) int { return strings.Compare(a.ID, b.ID) })
	return sanitizeEditableSettings(s)
}

func encodeMainAgentProfile(s Settings, p fixedAgentProfile) ([]byte, error) {
	doc := mainAgentProfileDocument{
		SchemaVersion: agentProfileSchemaVersion, Kind: p.FileKind,
		Model: *s.AgentModels.slotPtr(p.Kind), Tools: *s.AgentTools.slotPtr(p.Kind),
		Prompt: *s.AgentPrompts.slotPtr(p.Kind), Skills: *s.AgentSkills.slotPtr(p.Kind), Context: *s.AgentContexts.slotPtr(p.Kind),
	}
	if pt := s.GeneralSubAgents.slotPtr(p.Kind); pt != nil {
		doc.GeneralSubAgent = *pt
	}
	if pt := s.AgentRuntimes.slotPtr(p.Kind); pt != nil && *pt != nil {
		if err := (*pt).Validate(); err != nil {
			return nil, err
		}
		doc.Runtime, doc.SchemaVersion = *pt, agentRuntimeProfileSchemaVersion
	}
	if p.Kind == AgentKindInteractiveStory {
		doc.ToolParallelism, doc.SubAgentParallelism = s.AgentToolParallelism, s.AgentSubAgentParallelism
	} else if p.Kind == AgentKindImage {
		doc.ImageAPIProfileID, doc.DefaultImageAgentID = strings.TrimSpace(s.DefaultImageAPIProfileID), s.DefaultImageAgentID
	}
	return toml.Marshal(doc)
}

func decodeMainAgentProfile(path string, content []byte, p fixedAgentProfile, dst *Settings) error {
	var doc mainAgentProfileDocument
	if err := toml.Unmarshal(content, &doc); err != nil {
		return fmt.Errorf("decode Agent Profile %s: %w", path, err)
	}
	maxVer, applySlots := agentRuntimeProfileSchemaVersion, true
	if p.Kind == "default" {
		maxVer = agentProfileSchemaVersion
	}
	switch {
	case doc.SchemaVersion < agentProfileSchemaVersion || doc.SchemaVersion > maxVer || strings.TrimSpace(doc.Kind) != p.FileKind:
		return fmt.Errorf("validate Agent Profile %s: invalid header (version=%d kind=%q)", path, doc.SchemaVersion, doc.Kind)
	case p.Kind != "default" && doc.Runtime != nil && doc.SchemaVersion != agentRuntimeProfileSchemaVersion:
		return fmt.Errorf("validate Agent Profile %s: runtime preferences require schema_version %d", path, agentRuntimeProfileSchemaVersion)
	case p.Kind != "default" && doc.Runtime != nil && !isExternalRuntimeAgentKind(p.Kind):
		return fmt.Errorf("validate Agent Profile %s: %w: runtime preferences unsupported for %q", path, errInvalidAgentRuntime, p.Kind)
	case p.Kind != "default" && doc.Runtime != nil:
		if err := doc.Runtime.Validate(); err != nil {
			return fmt.Errorf("validate Agent Profile %s: %w", path, err)
		}
	}
	if p.Kind != "default" {
		def, ok := LookupAgentKind(p.Kind)
		if !ok {
			return fmt.Errorf("validate Agent Profile %s: unknown main Agent kind %q", path, p.Kind)
		}
		applySlots = len(def.ToolCapabilities) > 0
	}
	if dst == nil {
		return nil
	}
	*dst.AgentModels.slotPtr(p.Kind) = doc.Model
	if applySlots {
		*dst.AgentTools.slotPtr(p.Kind), *dst.AgentPrompts.slotPtr(p.Kind), *dst.AgentSkills.slotPtr(p.Kind), *dst.AgentContexts.slotPtr(p.Kind) = doc.Tools, doc.Prompt, doc.Skills, doc.Context
	}
	if pt := dst.GeneralSubAgents.slotPtr(p.Kind); pt != nil {
		*pt = doc.GeneralSubAgent
	}
	if pt := dst.AgentRuntimes.slotPtr(p.Kind); pt != nil {
		*pt = doc.Runtime
	}
	if p.Kind == AgentKindInteractiveStory {
		dst.AgentToolParallelism, dst.AgentSubAgentParallelism = doc.ToolParallelism, doc.SubAgentParallelism
	} else if p.Kind == AgentKindImage {
		dst.DefaultImageAPIProfileID, dst.DefaultImageAgentID = strings.TrimSpace(doc.ImageAPIProfileID), doc.DefaultImageAgentID
	}
	return nil
}

func decodeProfileItem[T any](path string, content []byte, label, expectedKind string, allowV2 bool, sanitize func([]T) []T) (zero T, _ int, _ error) {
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

func extractAgentProfileSettings(s Settings) (out Settings) {
	applyAgentProfileLayer(&out, s)
	return out
}

func applyAgentProfileLayer(dst *Settings, src Settings) {
	dst.DefaultImageAPIProfileID, dst.DefaultImageAgentID = src.DefaultImageAPIProfileID, src.DefaultImageAgentID
	dst.AgentRuntimes = mergeAgentRuntimeSettings(AgentRuntimeSettings{}, src.AgentRuntimes)
	replaceActiveAgentSlots(&dst.AgentModels, src.AgentModels)
	replaceActiveAgentSlots(&dst.AgentTools, src.AgentTools)
	replaceActiveAgentSlots(&dst.AgentPrompts, src.AgentPrompts)
	replaceActiveAgentSlots(&dst.AgentSkills, src.AgentSkills)
	replaceActiveAgentSlots(&dst.AgentContexts, src.AgentContexts)
	cm := dst.GeneralSubAgents.ConfigManager
	dst.GeneralSubAgents, dst.SubAgents, dst.CustomAgents = src.GeneralSubAgents, slices.Clone(src.SubAgents), slices.Clone(src.CustomAgents)
	dst.GeneralSubAgents.ConfigManager, dst.AgentToolParallelism, dst.AgentSubAgentParallelism = cm, src.AgentToolParallelism, src.AgentSubAgentParallelism
}

// UserSettingsRevision covers config.toml plus every Profile file for stale UI snapshot detection.
func UserSettingsRevision(dataDir string) (rev string, err error) {
	if ready, err := hasProfileMarker(dataDir); err != nil {
		return "", err
	} else if !ready {
		snap, err := revisionfile.Read(context.Background(), UserConfigPath(dataDir))
		return snap.Revision, err
	}
	err = withAgentProfilesLock(dataDir, func() error {
		plain, err := revisionfile.Read(context.Background(), UserConfigPath(dataDir))
		if err != nil {
			return err
		}
		files, err := readAgentProfileSnapshots(AgentProfilesRoot(dataDir))
		if err == nil {
			rev = userSettingsFilesRevision(plain.Revision, files)
		}
		return err
	})
	return rev, err
}

func userSettingsFilesRevision(plainRev string, files map[string]revisionfile.Snapshot) string {
	h := sha256.New()
	_, _ = h.Write([]byte("config\x00" + plainRev + "\x00"))
	for _, p := range slices.Sorted(maps.Keys(files)) {
		_, _ = h.Write([]byte(p + "\x00"))
		_, _ = h.Write(files[p].Content)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func MutateUserSettings(dataDir, expectedRevision string, mutate func(Settings) (Settings, error)) (string, error) {
	defer invalidateUserSettingsCache(dataDir)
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

func PlanUserSettingsMutation(dataDir string, request UserSettingsMutationRequest) (plan UserSettingsMutation, err error) {
	if request.Mutate == nil {
		return plan, errors.New("settings mutator is nil")
	}
	if err = EnsureAgentProfiles(dataDir); err != nil {
		return plan, err
	}
	split := func(plainSrc, profSrc Settings) (Settings, []byte, map[string][]byte, error) {
		profs, err := encodeAgentProfileFiles(profSrc)
		if err != nil {
			return Settings{}, nil, nil, err
		}
		applyAgentProfileLayer(&plainSrc, Settings{})
		b, err := toml.Marshal(sanitizeEditableSettings(plainSrc))
		return plainSrc, b, profs, err
	}
	err = withAgentProfilesLock(dataDir, func() error {
		plain, plainRev, files, current, rev, err := readUserStateLocked(dataDir)
		if err != nil {
			return err
		}
		if request.ExpectedRevision != "" && request.ExpectedRevision != rev {
			return ErrSettingsRevisionConflict
		}
		_, plainBefore, before, err := split(plain, current)
		if err != nil {
			return err
		}
		next, err := request.Mutate(current)
		if err != nil {
			return err
		}
		cleanNext := sanitizeEditableSettings(next)
		nextPlain, plainAfter, after, err := split(cleanNext, cleanNext)
		if err != nil {
			return err
		}
		if !bytes.Equal(plainBefore, plainAfter) {
			plan.Config = &UserConfigChange{plainRev, nextPlain}
		}
		pathSet := map[string]bool{}
		for _, p := range request.ProfilePaths {
			pathSet[p] = true
		}
		for _, m := range [2]map[string][]byte{before, after} {
			for p := range m {
				pathSet[p] = true
			}
		}
		for _, p := range slices.Sorted(maps.Keys(pathSet)) {
			changed := !bytes.Equal(before[p], after[p])
			if !changed && !slices.Contains(request.ProfilePaths, p) {
				continue
			}
			base, op, parseErr := files[p], AgentProfileReplace, error(nil)
			if !base.Exists {
				base.Revision = revisionfile.MissingRevision
			} else if dErr := decodeProfileSnapshot(p, p, base.Content, nil); dErr != nil {
				parseErr = fmt.Errorf("%w: %s: %v", ErrInvalidAgentProfile, p, dErr)
			}
			if _, ok := after[p]; !ok {
				op = AgentProfileDelete
			}
			if parseErr != nil || changed {
				plan.Profiles = append(plan.Profiles, AgentProfileChange{p, base.Revision, op, after[p], parseErr})
			}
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
	var fields map[string]json.RawMessage
	if _, err := decodeStrictSettingsJSON(changes, true); err != nil {
		return nil, err
	} else if err := json.Unmarshal(changes, &fields); err != nil {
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
			if kinds == nil && field == "agent_runtimes" {
				paths["main/writing.toml"], paths["main/general.toml"] = true, true
			} else if kinds == nil {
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
	custom, subs := SanitizeCustomAgents(s.CustomAgents), SanitizeSubAgents(s.SubAgents)
	if err := validateSettingsRuntimes(Settings{AgentRuntimes: s.AgentRuntimes, CustomAgents: custom}); err != nil {
		return nil, err
	}
	files := make(map[string][]byte, len(allMainAgentProfiles)+len(custom)+len(subs))
	for _, p := range allMainAgentProfiles {
		b, err := encodeMainAgentProfile(s, p)
		if err != nil {
			return nil, err
		}
		files["main/"+p.Filename] = b
	}
	for _, a := range custom {
		ver := agentProfileSchemaVersion
		if a.Runtime != nil {
			ver = agentRuntimeProfileSchemaVersion
		}
		b, err := toml.Marshal(agentCollectionDocument[CustomAgentConfig]{ver, "custom_main_agent", a})
		if err != nil {
			return nil, err
		}
		files["custom/"+a.ID+".toml"] = b
	}
	for _, a := range subs {
		b, err := toml.Marshal(agentCollectionDocument[SubAgentConfig]{agentProfileSchemaVersion, "subagent", a})
		if err != nil {
			return nil, err
		}
		files["subagents/"+a.ID+".toml"] = b
	}
	return files, nil
}
