// Package conversationconfig owns durable per-conversation Agent runtime selection.
package conversationconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"denova/config"

	"github.com/alfredxw/denova/agent/model/providers"
)

var (
	ErrRevisionConflict             = errors.New("conversation configuration revision conflict")
	ErrNotInitialized               = errors.New("conversation configuration is not initialized")
	ErrRuntimeCapabilityUnsupported = errors.New("runtime does not support the requested configuration")
)

type Config struct {
	AgentKind     string                    `json:"agent_kind"`
	CustomAgentID string                    `json:"custom_agent_id,omitempty"`
	CustomAgent   *config.CustomAgentConfig `json:"custom_agent,omitempty"`
	ProfileID     string                    `json:"profile_id"`
	ThinkingLevel string                    `json:"thinking_level"`
	ApprovalMode  config.AgentApprovalMode  `json:"approval_mode"`
	Runtime       *config.RuntimeSelection  `json:"runtime,omitempty"`
}

type Snapshot struct {
	Config
	Revision uint64 `json:"revision"`
}

type Patch struct {
	CustomAgentID *string                            `json:"custom_agent_id,omitempty"`
	ProfileID     *string                            `json:"profile_id,omitempty"`
	ThinkingLevel *string                            `json:"thinking_level,omitempty"`
	ApprovalMode  *config.AgentApprovalMode          `json:"approval_mode,omitempty"`
	Runtime       *config.RuntimeSelection           `json:"runtime,omitempty"`
	Codex         *config.CodexRuntimeSettings       `json:"codex,omitempty"`
	Claude        *config.ClaudeRuntimeSettings      `json:"claude,omitempty"`
	Grok          *config.GrokRuntimeSettings        `json:"grok,omitempty"`
	Antigravity   *config.AntigravityRuntimeSettings `json:"antigravity,omitempty"`
}

func decodeStrict[T any](raw json.RawMessage, label string) (*T, error) {
	var v T
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", label, err)
	}
	return &v, nil
}

func decodeField[T any](raw json.RawMessage, field string) (*T, error) {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("invalid conversation config field %q: %w", field, err)
	}
	return &v, nil
}

// UnmarshalJSON rejects null fields because conversation snapshots are always fully resolved.
func (patch *Patch) UnmarshalJSON(data []byte) error {
	if patch == nil {
		return errors.New("conversation config patch is nil")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		if err == nil {
			err = errors.New("changes must be a JSON object")
		}
		return fmt.Errorf("invalid conversation config changes: %w", err)
	}
	var next Patch
	var err error
	for field, raw := range fields {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("conversation config field %q cannot be null", field)
		}
		switch field {
		case "codex":
			next.Codex, err = decodeStrict[config.CodexRuntimeSettings](raw, "conversation Codex model settings")
		case "claude":
			next.Claude, err = decodeStrict[config.ClaudeRuntimeSettings](raw, "conversation Claude model settings")
		case "grok":
			next.Grok, err = decodeStrict[config.GrokRuntimeSettings](raw, "conversation Grok model settings")
		case "antigravity":
			next.Antigravity, err = decodeStrict[config.AntigravityRuntimeSettings](raw, "conversation Antigravity model settings")
		case "runtime":
			next.Runtime, err = decodeStrict[config.RuntimeSelection](raw, "conversation runtime")
		case "custom_agent_id":
			next.CustomAgentID, err = decodeField[string](raw, field)
		case "profile_id":
			next.ProfileID, err = decodeField[string](raw, field)
		case "thinking_level":
			next.ThinkingLevel, err = decodeField[string](raw, field)
		case "approval_mode":
			next.ApprovalMode, err = decodeField[config.AgentApprovalMode](raw, field)
		default:
			return fmt.Errorf("unknown conversation config field %q", field)
		}
		if err != nil {
			return err
		}
	}
	*patch = next
	return nil
}

func (selection Config) Engine() config.RuntimeSelection {
	if selection.Runtime == nil {
		return config.RuntimeSelection{Kind: config.RuntimeNative}
	}
	return cloneSelection(*selection.Runtime)
}

func (selection Config) Clone() Config {
	if selection.Runtime != nil {
		v := cloneSelection(*selection.Runtime)
		selection.Runtime = &v
	}
	if selection.CustomAgent != nil {
		selection.CustomAgent = cloneCustomAgent(*selection.CustomAgent)
	}
	return selection
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneSelection(s config.RuntimeSelection) config.RuntimeSelection {
	s.Codex, s.Claude = clonePtr(s.Codex), clonePtr(s.Claude)
	s.Grok, s.Antigravity = clonePtr(s.Grok), clonePtr(s.Antigravity)
	return s
}

func Default(runtime *config.Config, agentKind string) Config {
	resolved, _ := DefaultWithCustomAgent(runtime, agentKind, "")
	return resolved
}

// LegacyDefault ignores newly configured engine defaults for conversations predating selection snapshots.
func LegacyDefault(runtime *config.Config, agentKind string) Config {
	clone := cloneRuntimeConfig(runtime)
	clone.AgentRuntimes = config.AgentRuntimeSettings{}
	return Default(&clone, agentKind)
}

func DefaultWithCustomAgent(runtime *config.Config, agentKind, customAgentID string) (Config, error) {
	clone := cloneRuntimeConfig(runtime)
	normalizedID := config.NormalizeCustomAgentID(customAgentID)
	var customAgent *config.CustomAgentConfig
	if normalizedID != "" {
		def, ok := config.FindCustomAgent(&clone, normalizedID)
		if !ok {
			return Config{}, fmt.Errorf("%w: %s", config.ErrCustomAgentNotFound, normalizedID)
		}
		customAgent = cloneCustomAgent(def)
	}
	if err := config.ApplyCustomAgent(&clone, agentKind, customAgentID); err != nil {
		return Config{}, err
	}
	prefs := clone.AgentRuntimes.ForAgent(agentKind)
	if customAgent != nil {
		prefs = config.RuntimePreferences{}
		if customAgent.Runtime != nil {
			prefs = *customAgent.Runtime
		}
	}
	sel, err := prefs.Selection(agentKind)
	if err != nil {
		return Config{}, err
	}
	var external *config.RuntimeSelection
	if sel.Kind != config.RuntimeNative {
		external = &sel
	}
	resolved := config.ResolveAgentModel(&clone, agentKind)
	profileID := strings.TrimSpace(resolved.ProfileID)
	if profileID == "" {
		profileID = "default"
	}
	approvalMode := config.AgentApprovalAsk
	if runtime != nil {
		approvalMode = runtime.AgentApprovalMode
	}
	return Config{
		AgentKind: strings.TrimSpace(agentKind), CustomAgentID: normalizedID, CustomAgent: customAgent,
		ProfileID: profileID, ThinkingLevel: strings.TrimSpace(resolved.ThinkingLevel),
		ApprovalMode: config.NormalizeAgentApprovalMode(approvalMode), Runtime: external,
	}, nil
}

func Merge(runtime *config.Config, base Config, patch Patch) (Config, error) {
	next := base
	var modelSel *config.RuntimeSelection
	for _, candidate := range []struct {
		present bool
		sel     config.RuntimeSelection
	}{
		{patch.Codex != nil, config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: clonePtr(patch.Codex)}},
		{patch.Claude != nil, config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: clonePtr(patch.Claude)}},
		{patch.Grok != nil, config.RuntimeSelection{Kind: config.RuntimeGrok, Grok: clonePtr(patch.Grok)}},
		{patch.Antigravity != nil, config.RuntimeSelection{Kind: config.RuntimeAntigravity, Antigravity: clonePtr(patch.Antigravity)}},
	} {
		if !candidate.present {
			continue
		}
		if modelSel != nil || patch.Runtime != nil || patch.CustomAgentID != nil || base.Engine().Kind != candidate.sel.Kind {
			return Config{}, ErrRuntimeCapabilityUnsupported
		}
		v := candidate.sel
		modelSel = &v
	}
	if modelSel != nil {
		next.Runtime = modelSel
	} else if patch.Runtime != nil {
		v := cloneSelection(*patch.Runtime)
		next.Runtime = &v
	}
	if next.Engine().Kind != config.RuntimeNative && (patch.ProfileID != nil || patch.ThinkingLevel != nil || patch.ApprovalMode != nil) {
		return Config{}, ErrRuntimeCapabilityUnsupported
	}
	customChanged := patch.CustomAgentID != nil && config.NormalizeCustomAgentID(*patch.CustomAgentID) != base.CustomAgentID
	if patch.Runtime != nil && customChanged {
		return Config{}, errors.New("conversation Agent identity cannot change with runtime selection")
	}
	if patch.CustomAgentID != nil {
		id := config.NormalizeCustomAgentID(*patch.CustomAgentID)
		if customChanged {
			defaults, err := DefaultWithCustomAgent(runtime, base.AgentKind, id)
			if err != nil {
				return Config{}, err
			}
			next.ProfileID, next.ThinkingLevel, next.CustomAgent = defaults.ProfileID, defaults.ThinkingLevel, defaults.CustomAgent
		}
		next.CustomAgentID = id
	}
	if patch.ProfileID != nil {
		next.ProfileID = strings.TrimSpace(*patch.ProfileID)
	}
	if patch.ThinkingLevel != nil {
		next.ThinkingLevel = strings.TrimSpace(*patch.ThinkingLevel)
	}
	if patch.ApprovalMode != nil {
		next.ApprovalMode = *patch.ApprovalMode
	}
	if err := validate(runtime, next, base.AgentKind, !customChanged); err != nil {
		return Config{}, err
	}
	return next, nil
}

func Validate(runtime *config.Config, candidate Config, agentKind string) error {
	return validate(runtime, candidate, agentKind, false)
}

func ValidatePersisted(runtime *config.Config, candidate Config, agentKind string) error {
	return validate(runtime, candidate, agentKind, true)
}

func validate(runtime *config.Config, candidate Config, agentKind string, persisted bool) error {
	agentKind = strings.TrimSpace(agentKind)
	if err := ValidateShape(candidate, agentKind); err != nil {
		return err
	}
	clone := cloneRuntimeConfig(runtime)
	if err := applyConversationCustomAgent(&clone, agentKind, candidate, persisted); err != nil {
		return err
	}
	if engine := candidate.Engine(); engine.Kind != config.RuntimeNative {
		if engine.ModelProfileID() != "" {
			_, err := config.ResolveRuntimeModel(&clone, engine)
			return err
		}
		return nil
	}
	if err := config.ApplyAgentModelSelection(&clone, agentKind, candidate.ProfileID, candidate.ThinkingLevel); err != nil {
		return err
	}
	_, err := config.ParseAgentApprovalMode(string(candidate.ApprovalMode))
	return err
}

func ValidateShape(candidate Config, agentKind string) error {
	agentKind = strings.TrimSpace(agentKind)
	if agentKind == "" || strings.TrimSpace(candidate.AgentKind) != agentKind {
		return fmt.Errorf("conversation Agent kind must be %q", agentKind)
	}
	if config.NormalizeCustomAgentID(candidate.CustomAgentID) != strings.TrimSpace(candidate.CustomAgentID) {
		return fmt.Errorf("invalid custom Agent ID %q", candidate.CustomAgentID)
	}
	if candidate.CustomAgentID == "" && candidate.CustomAgent != nil {
		return errors.New("conversation custom Agent snapshot requires custom_agent_id")
	}
	if candidate.CustomAgent != nil {
		if config.NormalizeCustomAgentID(candidate.CustomAgent.ID) != candidate.CustomAgentID {
			return errors.New("conversation custom Agent snapshot ID does not match custom_agent_id")
		}
		if config.CustomAgentRuntimeKind(*candidate.CustomAgent) != agentKind {
			return fmt.Errorf("conversation custom Agent snapshot does not satisfy Agent kind %q", agentKind)
		}
	}
	engine := candidate.Engine()
	if strings.TrimSpace(candidate.ProfileID) == "" && engine.Kind == config.RuntimeNative {
		return errors.New("conversation model profile is required")
	}
	if err := engine.Validate(agentKind); err != nil {
		return err
	}
	if engine.Kind != config.RuntimeNative {
		return nil
	}
	if _, err := providers.ParseThinkingLevel(candidate.ThinkingLevel); err != nil {
		return err
	}
	_, err := config.ParseAgentApprovalMode(string(candidate.ApprovalMode))
	return err
}

func Apply(runtime *config.Config, selection Config) error {
	if runtime == nil {
		return errors.New("runtime config is nil")
	}
	if err := ValidatePersisted(runtime, selection, selection.AgentKind); err != nil {
		return err
	}
	if err := applyConversationCustomAgent(runtime, selection.AgentKind, selection, true); err != nil {
		return err
	}
	engine := selection.Engine()
	runtime.ActiveAgentRuntime = &engine
	if engine.Kind != config.RuntimeNative {
		return nil
	}
	if err := config.ApplyAgentModelSelection(runtime, selection.AgentKind, selection.ProfileID, selection.ThinkingLevel); err != nil {
		return err
	}
	runtime.AgentApprovalMode = config.NormalizeAgentApprovalMode(selection.ApprovalMode)
	return nil
}

func applyConversationCustomAgent(runtime *config.Config, agentKind string, selection Config, persisted bool) error {
	if selection.CustomAgent != nil {
		return config.ApplyCustomAgentDefinition(runtime, agentKind, *selection.CustomAgent, persisted)
	}
	if persisted {
		return config.ApplyPersistedCustomAgent(runtime, agentKind, selection.CustomAgentID)
	}
	return config.ApplyCustomAgent(runtime, agentKind, selection.CustomAgentID)
}

func cloneCustomAgent(value config.CustomAgentConfig) *config.CustomAgentConfig {
	var clone config.CustomAgentConfig
	if encoded, err := json.Marshal(value); err != nil || json.Unmarshal(encoded, &clone) != nil {
		clone = value
	}
	return &clone
}

func cloneRuntimeConfig(runtime *config.Config) config.Config {
	if runtime == nil {
		return config.Config{}
	}
	return *runtime
}
