package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	jsonpatch "github.com/evanphx/json-patch/v5"
)

type SettingsLayer string

const (
	SettingsLayerUser      SettingsLayer = "user"
	SettingsLayerWorkspace SettingsLayer = "workspace"
)

var (
	ErrInvalidSettingsPatch     = errors.New("invalid settings patch")
	ErrUnsupportedSettingsLayer = errors.New("unsupported settings layer")
)

func ParseSettingsLayer(value string) (SettingsLayer, error) {
	if layer := SettingsLayer(strings.ToLower(strings.TrimSpace(value))); layer == SettingsLayerUser || layer == SettingsLayerWorkspace {
		return layer, nil
	}
	return "", fmt.Errorf("%w: %q", ErrUnsupportedSettingsLayer, value)
}

// ApplySettingsMergePatch applies RFC 7386 object merge semantics to Settings.
func ApplySettingsMergePatch(existing Settings, changes json.RawMessage) (Settings, error) {
	patch, err := decodeSettingsPatchObject(changes)
	if err != nil {
		return Settings{}, err
	}
	document, err := json.Marshal(existing)
	if err != nil {
		return Settings{}, fmt.Errorf("encode current settings: %w", err)
	}
	merged, err := jsonpatch.MergePatch(document, changes)
	if err != nil {
		return Settings{}, fmt.Errorf("%w: %v", ErrInvalidSettingsPatch, err)
	}
	next, err := decodeStrictSettingsJSON(merged)
	if err != nil {
		return Settings{}, fmt.Errorf("%w: %v", ErrInvalidSettingsPatch, err)
	}
	if patch.GameCreationDefaults != nil && patch.GameCreationDefaults.DefaultBackground != nil {
		next.GameCreationDefaults.DefaultBackground = clonePtr(patch.GameCreationDefaults.DefaultBackground)
	}
	patchSlots, nextSlots := patch.AgentRuntimes.slots(), next.AgentRuntimes.slots()
	for i := range patchSlots {
		if *patchSlots[i] != nil && *nextSlots[i] != nil {
			p := **patchSlots[i]
			p.Selected = ""
			**nextSlots[i] = *mergeRuntimePreferences(*nextSlots[i], &p)
		}
	}
	for _, err := range []error{
		validateSettingsRuntimes(next),
		validateSettingsCheckpointGuidance(next),
		next.GameCreationDefaults.Validate(),
		next.WebAccess.Validate(),
	} {
		if err != nil {
			return Settings{}, fmt.Errorf("%w: %v", ErrInvalidSettingsPatch, err)
		}
	}
	if err := next.Market.Validate(); err != nil {
		return Settings{}, err
	}
	if !slices.Contains([]string{"", "light", "dark"}, next.InteractiveStageTheme) {
		return Settings{}, fmt.Errorf("%w: invalid stage theme %q", ErrInvalidSettingsPatch, next.InteractiveStageTheme)
	}
	if !slices.Contains([]string{"", "center", "left", "right", "sides"}, next.InteractiveStageCharacterLayout) {
		return Settings{}, fmt.Errorf("%w: invalid stage character layout %q", ErrInvalidSettingsPatch, next.InteractiveStageCharacterLayout)
	}
	if size := next.InteractiveStageCharacterSize; size != nil && (*size < 0.4 || *size > 1) {
		return Settings{}, fmt.Errorf("%w: stage character size must be between 0.4 and 1", ErrInvalidSettingsPatch)
	}
	return next, nil
}

var workspaceScopedFields = []string{
	"agent_runtimes", "agent_tools", "agent_prompts", "agent_skills", "agent_context",
	"general_sub_agents", "sub_agents", "default_image_agent_id",
	"agent_tool_parallelism", "agent_subagent_parallelism", "game_creation_defaults",
}

func ValidateWorkspaceSettingsPatch(changes json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(changes, &fields); err != nil || fields == nil {
		return fmt.Errorf("%w: changes must be a JSON object", ErrInvalidSettingsPatch)
	}
	for field := range fields {
		if !slices.Contains(workspaceScopedFields, field) {
			return fmt.Errorf("%w: field %q is not workspace-scoped", ErrInvalidSettingsPatch, field)
		}
	}
	return nil
}

func decodeSettingsPatchObject(changes json.RawMessage) (Settings, error) {
	trimmed := bytes.TrimSpace(changes)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return Settings{}, fmt.Errorf("%w: changes must be a JSON object", ErrInvalidSettingsPatch)
	}
	shape, err := decodeStrictSettingsJSON(trimmed)
	if err != nil {
		return Settings{}, fmt.Errorf("%w: %v", ErrInvalidSettingsPatch, err)
	}
	return shape, nil
}

func decodeStrictSettingsJSON(data []byte) (Settings, error) {
	var out Settings
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return Settings{}, err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return Settings{}, errors.New("unexpected trailing JSON value")
		}
		return Settings{}, err
	}
	return out, nil
}
