package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agenttool "github.com/alfredxw/denova/agent/tool"
)

func TestMergeOverridesNonZero(t *testing.T) {
	parent := Settings{
		OpenAIBaseURL:              "https://parent",
		OpenAIModel:                "p-model",
		OpenAIContextWindowTokens:  intPtr(DefaultContextWindowTokens),
		MaxIteration:               intPtr(10),
		AgentIdleTimeoutSeconds:    intPtr(120),
		AgentToolResultLimitKB:     intPtr(0),
		AgentToolParallelism:       intPtr(4),
		AgentSubAgentParallelism:   intPtr(2),
		UIFontFamily:               "apple-system",
		UIFontSize:                 intPtr(14),
		ReadingFontFamily:          "apple-system",
		ReadingFontSize:            intPtr(18),
		SourceEditorFontFamily:     "mono",
		Language:                   "auto",
		Theme:                      "dark",
		MotionIntensity:            "system",
		UpdateCheckEnabled:         boolPtr(true),
		ChapterFilenameFormat:      "old-chapter",
		VolumeDirFormat:            "old-volume",
		BackendPort:                intPtr(7789),
		FrontendPort:               intPtr(7788),
		AllowLANAccess:             boolPtr(false),
		WritingSkillDefault:        "novel-standard",
		IDEImagePresetID:           "realistic",
		InteractiveStageFontSize:   intPtr(16),
		InteractiveStageLineHeight: floatPtr(1.78),
	}
	child := Settings{
		OpenAIModel:                "c-model", // override
		OpenAIContextWindowTokens:  intPtr(1000000),
		MaxIteration:               nil, // 继承 parent
		AgentIdleTimeoutSeconds:    intPtr(240),
		AgentToolResultLimitKB:     intPtr(64),
		AgentToolParallelism:       intPtr(12),
		AgentSubAgentParallelism:   intPtr(6),
		UIFontFamily:               "humanist-sans",
		UIFontSize:                 intPtr(13),
		ReadingFontFamily:          "system-serif",
		ReadingFontSize:            intPtr(20),
		SourceEditorFontFamily:     "custom:Sarasa Mono SC",
		Language:                   "en-US",
		Theme:                      "light",
		MotionIntensity:            "reduced",
		UpdateCheckEnabled:         boolPtr(false),
		ChapterFilenameFormat:      "new-chapter",
		VolumeDirFormat:            "new-volume",
		BackendPort:                intPtr(18080),
		FrontendPort:               intPtr(15173),
		AllowLANAccess:             boolPtr(true),
		WritingSkillDefault:        "scene-first",
		IDEImagePresetID:           "2d-illustration",
		RemoteAccessUsername:       "reader",
		RemoteAccessPasswordHash:   "$2a$10$hash",
		InteractiveStageFontSize:   intPtr(18),
		InteractiveStageLineHeight: floatPtr(1.95),
	}
	out := Merge(parent, child)
	if out.OpenAIBaseURL != "https://parent" {
		t.Fatalf("BaseURL should inherit: %s", out.OpenAIBaseURL)
	}
	if out.OpenAIModel != "c-model" {
		t.Fatalf("Model should override: %s", out.OpenAIModel)
	}
	if out.OpenAIContextWindowTokens == nil || *out.OpenAIContextWindowTokens != 1000000 {
		t.Fatalf("OpenAIContextWindowTokens should override parent")
	}
	if out.MaxIteration == nil || *out.MaxIteration != 10 {
		t.Fatalf("MaxIteration should inherit parent")
	}
	if out.AgentIdleTimeoutSeconds == nil || *out.AgentIdleTimeoutSeconds != 240 {
		t.Fatalf("AgentIdleTimeoutSeconds should override parent")
	}
	if out.AgentToolResultLimitKB == nil || *out.AgentToolResultLimitKB != 64 {
		t.Fatalf("AgentToolResultLimitKB should override parent")
	}
	if out.AgentToolParallelism == nil || *out.AgentToolParallelism != 12 {
		t.Fatalf("AgentToolParallelism should override parent")
	}
	if out.AgentSubAgentParallelism == nil || *out.AgentSubAgentParallelism != 6 {
		t.Fatalf("AgentSubAgentParallelism should override parent")
	}
	if out.UIFontFamily != "humanist-sans" {
		t.Fatalf("UIFontFamily should override parent: %s", out.UIFontFamily)
	}
	if out.UIFontSize == nil || *out.UIFontSize != 13 {
		t.Fatalf("UIFontSize should override parent")
	}
	if out.ReadingFontFamily != "system-serif" {
		t.Fatalf("ReadingFontFamily should override parent: %s", out.ReadingFontFamily)
	}
	if out.ReadingFontSize == nil || *out.ReadingFontSize != 20 {
		t.Fatalf("ReadingFontSize should override parent")
	}
	if out.SourceEditorFontFamily != "custom:Sarasa Mono SC" {
		t.Fatalf("SourceEditorFontFamily should override parent: %s", out.SourceEditorFontFamily)
	}
	if out.Language != "en-US" {
		t.Fatalf("Language should override parent: %s", out.Language)
	}
	if out.Theme != "light" {
		t.Fatalf("Theme should override parent: %s", out.Theme)
	}
	if out.MotionIntensity != "reduced" {
		t.Fatalf("MotionIntensity should override parent: %s", out.MotionIntensity)
	}
	if out.UpdateCheckEnabled == nil || *out.UpdateCheckEnabled != false {
		t.Fatalf("UpdateCheckEnabled should override parent")
	}
	if out.ChapterFilenameFormat != "new-chapter" || out.VolumeDirFormat != "new-volume" {
		t.Fatalf("filename formats should override parent: %#v", out)
	}
	if out.BackendPort == nil || *out.BackendPort != 18080 {
		t.Fatalf("BackendPort should override parent")
	}
	if out.FrontendPort == nil || *out.FrontendPort != 15173 {
		t.Fatalf("FrontendPort should override parent")
	}
	if out.AllowLANAccess == nil || !*out.AllowLANAccess {
		t.Fatalf("AllowLANAccess should override parent")
	}
	if out.WritingSkillDefault != "scene-first" {
		t.Fatalf("WritingSkillDefault should override parent: %s", out.WritingSkillDefault)
	}
	if out.IDEImagePresetID != "2d-illustration" {
		t.Fatalf("IDEImagePresetID should override parent: %s", out.IDEImagePresetID)
	}
	if out.RemoteAccessUsername != "reader" || out.RemoteAccessPasswordHash == "" || !out.RemoteAccessPasswordSet {
		t.Fatalf("remote access credentials should override parent: %#v", out)
	}
	if out.InteractiveStageFontSize == nil || *out.InteractiveStageFontSize != 18 {
		t.Fatalf("InteractiveStageFontSize should override parent")
	}
	if out.InteractiveStageLineHeight == nil || *out.InteractiveStageLineHeight != 1.95 {
		t.Fatalf("InteractiveStageLineHeight should override parent")
	}
}

func TestMergePointerExplicitOverride(t *testing.T) {
	parent := Settings{AutoSaveEnabled: boolPtr(true)}
	child := Settings{AutoSaveEnabled: boolPtr(false)}
	out := Merge(parent, child)
	if out.AutoSaveEnabled == nil || *out.AutoSaveEnabled != false {
		t.Fatalf("explicit false should override true")
	}
}

func TestMergeTerminalCommandsReplacesRegistryInConfiguredOrder(t *testing.T) {
	parent := Settings{TerminalCommands: DefaultTerminalCommands()}
	child := Settings{TerminalCommands: []TerminalCommandSettings{
		{ID: "aider", Name: "Aider", Command: "aider --model sonnet", Enabled: true},
		{ID: "codex", Name: "Codex Nightly", Command: "codex --full-auto", Enabled: false},
	}}
	out := Merge(parent, child)
	if len(out.TerminalCommands) != 2 || out.TerminalCommands[0] != child.TerminalCommands[0] || out.TerminalCommands[1] != child.TerminalCommands[1] {
		t.Fatalf("terminal commands should override: %#v", out)
	}
}

func TestMergeTerminalCommandsPreservesExplicitlyEmptyRegistry(t *testing.T) {
	child := Settings{TerminalCommands: []TerminalCommandSettings{}}
	out := Merge(Settings{TerminalCommands: DefaultTerminalCommands()}, child)
	if out.TerminalCommands == nil || len(out.TerminalCommands) != 0 {
		t.Fatalf("explicit empty terminal registry should override defaults: %#v", out.TerminalCommands)
	}
}

func TestWriteSettingsFilePreservesExplicitlyEmptyTerminalRegistry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := WriteSettingsFile(path, Settings{TerminalCommands: []TerminalCommandSettings{}}); err != nil {
		t.Fatal(err)
	}
	out, err := ReadSettingsFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if out.TerminalCommands == nil || len(out.TerminalCommands) != 0 {
		t.Fatalf("explicit empty terminal registry was not preserved: %#v", out.TerminalCommands)
	}
}

func TestPrepareUserSettingsForWriteAcceptsUnboundedTerminalRegistry(t *testing.T) {
	commands := make([]TerminalCommandSettings, 48)
	for index := range commands {
		commands[index] = TerminalCommandSettings{
			ID:      fmt.Sprintf("cli-%d", index),
			Name:    fmt.Sprintf("CLI %d", index),
			Command: fmt.Sprintf("cli-%d --interactive", index),
			Enabled: true,
		}
	}
	prepared, err := PrepareUserSettingsForWrite(Settings{}, Settings{TerminalCommands: commands})
	if err != nil {
		t.Fatal(err)
	}
	if len(prepared.TerminalCommands) != len(commands) {
		t.Fatalf("terminal registry was truncated: got=%d want=%d", len(prepared.TerminalCommands), len(commands))
	}
}

func TestPrepareUserSettingsForWriteRejectsAmbiguousTerminalRegistry(t *testing.T) {
	_, err := PrepareUserSettingsForWrite(Settings{}, Settings{TerminalCommands: []TerminalCommandSettings{
		{ID: "aider", Name: "Aider", Command: "aider", Enabled: true},
		{ID: "aider", Name: "Other", Command: "other", Enabled: true},
	}})
	if !errors.Is(err, ErrInvalidTerminalCommand) {
		t.Fatalf("duplicate terminal IDs should fail with ErrInvalidTerminalCommand, got %v", err)
	}
}

func TestReadSettingsFileMissingReturnsZero(t *testing.T) {
	s, err := ReadSettingsFile(filepath.Join(t.TempDir(), "nope.toml"))
	if err != nil {
		t.Fatalf("missing file should not error: %v", err)
	}
	if s.OpenAIModel != "" {
		t.Fatalf("missing file should yield zero value")
	}
}

func TestWriteThenReadSettings(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	in := Settings{ModelProfiles: []ModelProfileSettings{{ID: "default", EndpointID: "default", Model: "abc"}}, AutoSaveEnabled: boolPtr(false), Language: "en-US", InteractiveStageTextMaxWidth: intPtr(1120)}
	if err := WriteSettingsFile(p, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadSettingsFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.ModelProfiles) != 1 || out.ModelProfiles[0].Model != "abc" {
		t.Fatalf("model")
	}
	if out.AutoSaveEnabled == nil || *out.AutoSaveEnabled != false {
		t.Fatalf("auto save")
	}
	if out.Language != "en-US" {
		t.Fatalf("language")
	}
	if effective := Merge(DefaultSettings(), out); effective.InteractiveStageTextMaxWidth == nil || *effective.InteractiveStageTextMaxWidth != 1120 {
		t.Fatal("saved stage text width must override the default after reload")
	}
}

func TestWriteSettingsFileFiltersInvalidLanguage(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	in := Settings{OpenAIModel: "abc", Language: "fr-FR"}
	if err := WriteSettingsFile(p, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadSettingsFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if out.Language != "" {
		t.Fatalf("invalid language should be filtered: %q", out.Language)
	}
}

func TestWriteSettingsFileFiltersInvalidTheme(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	in := Settings{OpenAIModel: "abc", Theme: "neon"}
	if err := WriteSettingsFile(p, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadSettingsFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if out.Theme != "" {
		t.Fatalf("invalid theme should be filtered: %q", out.Theme)
	}
}

func TestWriteSettingsFileFiltersInvalidMotionIntensity(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	in := Settings{OpenAIModel: "abc", MotionIntensity: "chaotic"}
	if err := WriteSettingsFile(p, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadSettingsFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if out.MotionIntensity != "" {
		t.Fatalf("invalid motion intensity should be filtered: %q", out.MotionIntensity)
	}
}

func TestWriteSettingsFileFiltersNovaDir(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	in := Settings{OpenAIModel: "abc", NovaDir: "/tmp/ignored"}
	if err := WriteSettingsFile(p, in); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) == "" {
		t.Fatalf("settings file should not be empty")
	}
	if strings.Contains(string(data), "nova_dir") {
		t.Fatalf("nova_dir should not be persisted in editable settings: %s", string(data))
	}
}

func TestWriteSettingsFileFiltersInvalidBackendPort(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	in := Settings{OpenAIModel: "abc", BackendPort: intPtr(70000)}
	if err := WriteSettingsFile(p, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadSettingsFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if out.BackendPort != nil {
		t.Fatalf("invalid backend_port should be filtered: %v", *out.BackendPort)
	}
}

func TestWriteSettingsFileFiltersInvalidFrontendPort(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	in := Settings{OpenAIModel: "abc", FrontendPort: intPtr(70000)}
	if err := WriteSettingsFile(p, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadSettingsFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if out.FrontendPort != nil {
		t.Fatalf("invalid frontend_port should be filtered: %v", *out.FrontendPort)
	}
}

func TestWriteSettingsFileNormalizesAgentIdleTimeout(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	in := Settings{OpenAIModel: "abc", AgentIdleTimeoutSeconds: intPtr(7200)}
	if err := WriteSettingsFile(p, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadSettingsFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if out.AgentIdleTimeoutSeconds == nil || *out.AgentIdleTimeoutSeconds != 7200 {
		t.Fatalf("agent idle timeout should preserve positive values, got %v", out.AgentIdleTimeoutSeconds)
	}
}

func TestWriteSettingsFileAllowsUnlimitedAgentIdleTimeout(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	in := Settings{OpenAIModel: "abc", AgentIdleTimeoutSeconds: intPtr(0)}
	if err := WriteSettingsFile(p, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadSettingsFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if out.AgentIdleTimeoutSeconds == nil || *out.AgentIdleTimeoutSeconds != 0 {
		t.Fatalf("agent idle timeout should preserve explicit 0, got %v", out.AgentIdleTimeoutSeconds)
	}
}

func TestWriteSettingsFileFiltersNegativeAgentIdleTimeout(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	in := Settings{OpenAIModel: "abc", AgentIdleTimeoutSeconds: intPtr(-1)}
	if err := WriteSettingsFile(p, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadSettingsFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if out.AgentIdleTimeoutSeconds != nil {
		t.Fatalf("negative agent idle timeout should be filtered, got %v", *out.AgentIdleTimeoutSeconds)
	}
}

func TestWriteSettingsFileMapsZeroToolResultLimitToDefault(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	in := Settings{OpenAIModel: "abc", AgentToolResultLimitKB: intPtr(0)}
	if err := WriteSettingsFile(p, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadSettingsFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if out.AgentToolResultLimitKB == nil || *out.AgentToolResultLimitKB != DefaultAgentToolResultLimitKB {
		t.Fatalf("agent tool result limit should persist the default, got %v", out.AgentToolResultLimitKB)
	}
}

func TestWriteSettingsFileFiltersNegativeAgentToolResultLimit(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	in := Settings{OpenAIModel: "abc", AgentToolResultLimitKB: intPtr(-1)}
	if err := WriteSettingsFile(p, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadSettingsFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if out.AgentToolResultLimitKB != nil {
		t.Fatalf("negative agent tool result limit should be filtered, got %v", *out.AgentToolResultLimitKB)
	}
}

func TestPrepareUserSettingsForWriteHashesRemoteAccessPassword(t *testing.T) {
	enabled := true
	prepared, err := PrepareUserSettingsForWrite(Settings{}, Settings{
		AllowLANAccess:       &enabled,
		RemoteAccessUsername: " reader ",
		RemoteAccessPassword: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	if prepared.RemoteAccessUsername != "reader" {
		t.Fatalf("username should be trimmed: %q", prepared.RemoteAccessUsername)
	}
	if prepared.RemoteAccessPassword != "" {
		t.Fatalf("plain password should be cleared")
	}
	if prepared.RemoteAccessPasswordHash == "" || !prepared.RemoteAccessPasswordSet {
		t.Fatalf("password hash should be set: %#v", prepared)
	}
	if !CheckRemoteAccessPassword(prepared.RemoteAccessPasswordHash, "secret") {
		t.Fatalf("password hash should verify")
	}
	data, err := json.Marshal(prepared)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "remote_access_password_hash") {
		t.Fatalf("password hash should not be exposed in JSON: %s", string(data))
	}
}

func TestPrepareUserSettingsForWritePreservesRemoteAccessPasswordHash(t *testing.T) {
	enabled := true
	existing := Settings{RemoteAccessPasswordHash: "$2a$10$existing", RemoteAccessPasswordSet: true}
	prepared, err := PrepareUserSettingsForWrite(existing, Settings{
		AllowLANAccess:       &enabled,
		RemoteAccessUsername: "reader",
	})
	if err != nil {
		t.Fatal(err)
	}
	if prepared.RemoteAccessPasswordHash != existing.RemoteAccessPasswordHash {
		t.Fatalf("password hash should be preserved")
	}
}

func TestPrepareUserSettingsForWriteRejectsEnabledRemoteAccessWithoutCredentials(t *testing.T) {
	enabled := true
	if _, err := PrepareUserSettingsForWrite(Settings{}, Settings{AllowLANAccess: &enabled}); err == nil {
		t.Fatalf("enabled remote access should require credentials")
	}
}

func TestLoadLayeredKeepsGeneralSettingsUserScopedAndAppliesWorkspaceAgentOverrides(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".nova"), 0o755); err != nil {
		t.Fatal(err)
	}

	user := Settings{OpenAIModel: "user-model", MaxIteration: intPtr(20), InteractiveStageCharacterLayout: "left"}
	wsCfg := Settings{
		OpenAIModel:                     "ws-model",
		InteractiveStageCharacterLayout: "right",
		AgentTools: AgentToolSettings{
			IDE: AgentToolOverride{AgentToolShell: false},
		},
	}
	if err := WriteSettingsFile(filepath.Join(home, "config.toml"), user); err != nil {
		t.Fatal(err)
	}
	if err := WriteSettingsFile(filepath.Join(ws, ".nova", "config.toml"), wsCfg); err != nil {
		t.Fatal(err)
	}

	layered, err := LoadLayered(home, ws)
	if err != nil {
		t.Fatal(err)
	}
	if modelFromProfiles(layered.Effective.ModelProfiles, "default") != "user-model" {
		t.Fatalf("general settings should stay user-scoped: %#v", layered.Effective.ModelProfiles)
	}
	if layered.Effective.MaxIteration == nil || *layered.Effective.MaxIteration != 20 {
		t.Fatalf("user MaxIteration should inherit: %v", layered.Effective.MaxIteration)
	}
	if modelFromProfiles(layered.User.ModelProfiles, "default") != "user-model" {
		t.Fatalf("raw user should be preserved")
	}
	if layered.Workspace.OpenAIModel != "" {
		t.Fatalf("workspace general setting should be filtered: %s", layered.Workspace.OpenAIModel)
	}
	if layered.Effective.InteractiveStageCharacterLayout != "left" || layered.Workspace.InteractiveStageCharacterLayout != "" {
		t.Fatalf("character layout must remain user-scoped: effective=%q workspace=%q", layered.Effective.InteractiveStageCharacterLayout, layered.Workspace.InteractiveStageCharacterLayout)
	}
	if modelFromProfiles(layered.Inherited.User.ModelProfiles, "default") == "user-model" {
		t.Fatalf("user inheritance must exclude the user layer")
	}
	if modelFromProfiles(layered.Inherited.Workspace.ModelProfiles, "default") != "user-model" {
		t.Fatalf("workspace inheritance must include the user layer: %#v", layered.Inherited.Workspace.ModelProfiles)
	}
	if enabled, present := layered.Effective.AgentTools.IDE[AgentToolShell]; !present || enabled {
		t.Fatalf("workspace Agent override should remain effective: %#v", layered.Effective.AgentTools.IDE)
	}
}

func TestWithResolvedLabsNormalizesInheritedValues(t *testing.T) {
	enabled := true
	resolved := withResolvedLabs(Settings{Labs: LabSettings{DeveloperMode: &enabled}})
	if got := resolved.Labs.DeveloperMode; got == nil || !*got {
		t.Fatalf("Developer Mode should remain enabled: %v", got)
	}
}

func TestLoadLayeredPublishesResolvedAgentToolCatalogAndManifests(t *testing.T) {
	novaDir := t.TempDir()
	if err := WriteSettingsFile(UserConfigPath(novaDir), Settings{
		AgentTools: AgentToolSettings{IDE: AgentToolOverride{AgentToolShell: false}},
	}); err != nil {
		t.Fatal(err)
	}
	layered, err := LoadLayered(novaDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(layered.AgentToolCapabilities) != len(AgentToolCapabilities()) {
		t.Fatalf("tool capability catalog length = %d, want %d", len(layered.AgentToolCapabilities), len(AgentToolCapabilities()))
	}
	ide, found := layered.ResolvedAgentToolManifests[AgentKindIDE]
	if !found || len(ide) == 0 {
		t.Fatalf("resolved IDE manifest is missing: %#v", layered.ResolvedAgentToolManifests)
	}
	shell, found := resolvedManifestCapability(ide, AgentToolShell)
	if !found || shell.Allowed || shell.Availability != AgentToolAvailabilityUnavailable ||
		shell.UnavailableReasonKey != AgentToolUnavailableDisabledByPolicy {
		t.Fatalf("resolved IDE shell = %#v", shell)
	}
	wantShell := "bash"
	if layered.Runtime.GOOS == "windows" {
		wantShell = "pwsh"
	}
	if len(shell.ToolNames) != 1 || shell.ToolNames[0] != wantShell {
		t.Fatalf("resolved shell tools = %#v, want [%s]", shell.ToolNames, wantShell)
	}
	delegation, found := resolvedManifestCapability(ide, AgentToolDelegation)
	if !found || strings.Join(delegation.ToolNames, ",") != "send,await,list_agents" {
		t.Fatalf("resolved delegation tools = %#v", delegation)
	}
	waitDescriptor, found := delegation.ToolDescriptors["await"]
	if !found || waitDescriptor.Execution != agenttool.ToolExecutionInteractiveWait ||
		waitDescriptor.Steering != agenttool.SteeringInterruptibleWait ||
		waitDescriptor.Recovery != agenttool.ToolRecoveryReadOnly {
		t.Fatalf("resolved task_wait descriptor = %#v", waitDescriptor)
	}
	for _, kind := range []string{AgentKindVersionSummary, AgentKindToolAgent} {
		manifest, present := layered.ResolvedAgentToolManifests[kind]
		if !present || manifest == nil || len(manifest) != 0 {
			t.Fatalf("model-only manifest %q = %#v, present=%v", kind, manifest, present)
		}
	}
}

func TestLoadLayeredPublishesCanonicalResolvedAgentContexts(t *testing.T) {
	novaDir := t.TempDir()
	lowThreshold := 0.20
	disableToolContext := false
	defaultGuidance := "Preserve rejected approaches and verification evidence."
	clearGuidance := ""
	if err := WriteSettingsFile(UserConfigPath(novaDir), Settings{
		AgentContexts: AgentContextSettings{
			Default: AgentContextOverride{CompactionThreshold: &lowThreshold, CheckpointGuidance: &defaultGuidance},
			IDE: AgentContextOverride{
				ToolResultContextEnabled: &disableToolContext,
				CheckpointGuidance:       &clearGuidance,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	layered, err := LoadLayered(novaDir, "")
	if err != nil {
		t.Fatal(err)
	}
	ide, found := layered.ResolvedAgentContexts[AgentKindIDE]
	if !found {
		t.Fatalf("resolved IDE context is missing: %#v", layered.ResolvedAgentContexts)
	}
	if ide.CompactionThreshold != 0.50 || ide.ToolResultContextEnabled || ide.CheckpointGuidance != "" {
		t.Fatalf("resolved IDE context = %#v", ide)
	}
	if general := layered.ResolvedAgentContexts[AgentKindGeneral]; general.CheckpointGuidance != defaultGuidance {
		t.Fatalf("resolved General checkpoint guidance = %q", general.CheckpointGuidance)
	}
	for _, definition := range AgentKindDefinitions() {
		if _, ok := layered.ResolvedAgentContexts[definition.Kind]; !ok {
			t.Fatalf("resolved context is missing agent kind %q", definition.Kind)
		}
	}
}

func TestLoadLayeredIgnoresNovaDirFromEditableLayers(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("nova_dir = \"/tmp/user\"\nopenai_model = \"user-model\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".nova"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".nova", "config.toml"), []byte("nova_dir = \"/tmp/ws\"\nopenai_model = \"ws-model\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	layered, err := LoadLayered(home, ws)
	if err != nil {
		t.Fatal(err)
	}
	if layered.User.NovaDir != "" || layered.Workspace.NovaDir != "" {
		t.Fatalf("nova_dir should be filtered from editable layers: user=%q workspace=%q", layered.User.NovaDir, layered.Workspace.NovaDir)
	}
	if layered.Effective.NovaDir != normalizePath(home) {
		t.Fatalf("editable layers should not override startup nova_dir: %q", layered.Effective.NovaDir)
	}
	if modelFromProfiles(layered.Effective.ModelProfiles, "default") != "user-model" {
		t.Fatalf("workspace general fields should not override user settings: %#v", layered.Effective.ModelProfiles)
	}
}

func modelFromProfiles(profiles []ModelProfileSettings, id string) string {
	for _, profile := range profiles {
		if modelProfileID(profile) == id {
			return profile.Model
		}
	}
	return ""
}

func TestPrepareWorkspaceAgentSettingsForWritePreservesLegacyGeneralValues(t *testing.T) {
	existing := Settings{
		OpenAIModel:                     "legacy-workspace-model",
		InteractiveStageCharacterLayout: "right",
		AgentTools: AgentToolSettings{
			IDE: AgentToolOverride{AgentToolShell: true},
		},
	}
	incoming := Settings{
		OpenAIModel:                     "ignored-new-model",
		InteractiveStageCharacterLayout: "left",
		AgentModels: AgentModelSettings{
			IDE: AgentModelOverride{ProfileID: "ignored-workspace-profile"},
		},
		AgentTools: AgentToolSettings{
			IDE: AgentToolOverride{AgentToolShell: false},
		},
	}

	prepared := PrepareWorkspaceAgentSettingsForWrite(existing, incoming)
	if prepared.OpenAIModel != "legacy-workspace-model" {
		t.Fatalf("legacy general value should remain reversible on disk: %q", prepared.OpenAIModel)
	}
	if prepared.InteractiveStageCharacterLayout != "right" {
		t.Fatalf("inactive workspace character layout should remain unchanged on disk: %q", prepared.InteractiveStageCharacterLayout)
	}
	if prepared.AgentModels.IDE.ProfileID != "" {
		t.Fatalf("workspace model selection must remain user-scoped: %#v", prepared.AgentModels)
	}
	if enabled, present := prepared.AgentTools.IDE[AgentToolShell]; !present || enabled {
		t.Fatalf("workspace Agent override should be replaced: %#v", prepared.AgentTools.IDE)
	}
}

func TestWorkspaceSettingsCannotOverrideUserSafetyOrShellEnvironment(t *testing.T) {
	prepared := PrepareWorkspaceAgentSettingsForWrite(Settings{}, Settings{
		AgentApprovalMode:     AgentApprovalFullAccess,
		ShellEnvironmentMode:  ShellEnvironmentProcess,
		ShellEnvironmentShell: "/tmp/untrusted-shell",
		AgentBashPath:         "/tmp/untrusted-bash",
		AgentPrompts: AgentPromptSettings{
			IDE: AgentPromptOverride{SystemPrompt: "workspace prompt"},
		},
	})
	if prepared.AgentApprovalMode != "" || prepared.ShellEnvironmentMode != "" ||
		prepared.ShellEnvironmentShell != "" || prepared.AgentBashPath != "" {
		t.Fatalf("workspace retained user-owned execution settings: %#v", prepared)
	}
	if prepared.AgentPrompts.IDE.SystemPrompt != "workspace prompt" {
		t.Fatalf("workspace Agent customization was lost: %#v", prepared.AgentPrompts)
	}
}

func TestLoadLayeredIgnoresPersistedWorkspaceSafetyOrShellEnvironment(t *testing.T) {
	novaDir := t.TempDir()
	workspace := t.TempDir()
	if err := WriteSettingsFile(UserConfigPath(novaDir), Settings{
		AgentApprovalMode:     AgentApprovalAsk,
		ShellEnvironmentMode:  ShellEnvironmentAuto,
		ShellEnvironmentShell: "/bin/zsh",
		AgentBashPath:         "/bin/bash",
	}); err != nil {
		t.Fatal(err)
	}
	if err := WriteSettingsFile(WorkspaceConfigPath(workspace), Settings{
		AgentApprovalMode:     AgentApprovalFullAccess,
		ShellEnvironmentMode:  ShellEnvironmentProcess,
		ShellEnvironmentShell: "/tmp/untrusted-shell",
		AgentBashPath:         "/tmp/untrusted-bash",
	}); err != nil {
		t.Fatal(err)
	}
	layered, err := LoadLayered(novaDir, workspace)
	if err != nil {
		t.Fatal(err)
	}
	if layered.Effective.AgentApprovalMode != AgentApprovalAsk ||
		layered.Effective.ShellEnvironmentMode != ShellEnvironmentAuto ||
		layered.Effective.ShellEnvironmentShell != "/bin/zsh" ||
		layered.Effective.AgentBashPath != "/bin/bash" {
		t.Fatalf("workspace changed user execution settings: %#v", layered.Effective)
	}
	if layered.Workspace.AgentApprovalMode != "" || layered.Workspace.ShellEnvironmentMode != "" ||
		layered.Workspace.ShellEnvironmentShell != "" || layered.Workspace.AgentBashPath != "" {
		t.Fatalf("workspace safety settings leaked into public layer: %#v", layered.Workspace)
	}
}

func TestLoadLayeredIgnoresHostOnlySettingsFromWorkspaceLayer(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".nova"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteSettingsFile(filepath.Join(home, "config.toml"), Settings{
		BackendPort:              intPtr(18080),
		FrontendPort:             intPtr(15173),
		AllowLANAccess:           boolPtr(true),
		RemoteAccessUsername:     "user",
		RemoteAccessPasswordHash: "$2a$10$user",
		TraceCaptureLevel:        "debug",
		TraceExporter:            "local",
		TraceRetentionRuns:       intPtr(7),
		AgentModels:              AgentModelSettings{InteractiveStory: AgentModelOverride{ProfileID: "user-model"}},
	}); err != nil {
		t.Fatal(err)
	}
	wsTOML := strings.Join([]string{
		`backend_port = 19090`,
		`frontend_port = 16173`,
		`allow_lan_access = false`,
		`remote_access_username = "workspace"`,
		`remote_access_password_hash = "workspace-hash"`,
		`llm_input_log_enabled = true`,
		`trace_capture_level = "off"`,
		`trace_exporter = "otlp"`,
		`trace_retention_runs = 1`,
		`[agent_models.interactive_story]`,
		`profile_id = "workspace-model"`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(ws, ".nova", "config.toml"), []byte(wsTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	layered, err := LoadLayered(home, ws)
	if err != nil {
		t.Fatal(err)
	}
	if layered.Workspace.BackendPort != nil || layered.Workspace.FrontendPort != nil ||
		layered.Workspace.AllowLANAccess != nil || layered.Workspace.RemoteAccessUsername != "" ||
		layered.Workspace.RemoteAccessPasswordHash != "" || layered.Workspace.LLMInputLogEnabled != nil ||
		layered.Workspace.TraceCaptureLevel != "" || layered.Workspace.TraceExporter != "" ||
		layered.Workspace.TraceRetentionRuns != nil || layered.Workspace.AgentModels.InteractiveStory.ProfileID != "" {
		t.Fatalf("workspace leaked host-only settings: %#v", layered.Workspace)
	}
	if *layered.Effective.BackendPort != 18080 || *layered.Effective.FrontendPort != 15173 ||
		!*layered.Effective.AllowLANAccess || layered.Effective.RemoteAccessUsername != "user" ||
		*layered.Effective.LLMInputLogEnabled || layered.Effective.TraceCaptureLevel != "debug" ||
		layered.Effective.TraceExporter != "local" || *layered.Effective.TraceRetentionRuns != 7 ||
		layered.Effective.AgentModels.InteractiveStory.ProfileID != "user-model" {
		t.Fatalf("effective host-only settings overridden by workspace: %#v", layered.Effective)
	}
}

func resolvedManifestCapability(manifest []ResolvedAgentToolCapability, capability string) (ResolvedAgentToolCapability, bool) {
	for _, entry := range manifest {
		if entry.Capability == capability {
			return entry, true
		}
	}
	return ResolvedAgentToolCapability{}, false
}
