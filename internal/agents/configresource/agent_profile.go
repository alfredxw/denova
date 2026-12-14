package configresource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"denova/config"
	"denova/internal/agentprofiles"
)

const (
	kindAgent, kindCustomAgent, kindGeneralSubAgent, kindSubAgent = "agent", "custom_agent", "general_sub_agent", "sub_agent"
	profileSnapshotID                                             = "registry"
)

type agentProfileValue struct {
	Kind        string                       `json:"kind,omitempty"`
	Model       *config.AgentModelOverride   `json:"model,omitempty"`
	Tools       *config.AgentToolOverride    `json:"tools,omitempty"`
	Prompt      *config.AgentPromptOverride  `json:"prompt,omitempty"`
	Skills      *config.AgentSkillOverride   `json:"skills,omitempty"`
	Context     *config.AgentContextOverride `json:"context,omitempty"`
	Enabled     *bool                        `json:"enabled,omitempty"`
	CustomAgent *config.CustomAgentConfig    `json:"custom_agent,omitempty"`
	SubAgent    *config.SubAgentConfig       `json:"sub_agent,omitempty"`
}

type agentProfileReadResult struct {
	ID        string                   `json:"id"`
	Revisions config.SettingsRevisions `json:"revisions"`
	Snapshot  map[string]any           `json:"snapshot"`
}

var (
	allowModelEndpoint = allowKeys("id", "name", "enabled", "provider", "protocol", "base_url")
	allowModelProfile  = allowKeys("id", "name", "enabled", "endpoint_id", "provider", "protocol", "base_url", "model", "temperature", "context_window_tokens", "max_tokens")
	allowImageEndpoint = allowKeys("id", "name", "provider", "protocol", "base_url")
	allowImageProfile  = allowKeysWith(
		map[string]any{"comfyui": allowKeys("workflow_mode", "workflow_name")},
		"id", "name", "endpoint_id", "provider", "protocol", "base_url", "model", "prompt_guide", "default_size", "default_aspect_ratio", "default_resolution", "default_quality", "default_output_format",
	)
)

func allowKeys(keys ...string) map[string]any { return allowKeysWith(nil, keys...) }

func allowKeysWith(nested map[string]any, keys ...string) map[string]any {
	m := make(map[string]any, len(keys)+len(nested))
	for _, k := range keys {
		m[k] = true
	}
	for k, v := range nested {
		m[k] = v
	}
	return m
}

func redactSlice[T any](items []T, allow map[string]any) []map[string]any {
	if len(items) == 0 {
		return nil
	}
	raw, err := json.Marshal(items)
	var decoded []map[string]any
	if err != nil || json.Unmarshal(raw, &decoded) != nil {
		return nil
	}
	var pick func(src, rules map[string]any) map[string]any
	pick = func(src, rules map[string]any) map[string]any {
		dst := make(map[string]any, len(rules))
		for k, rule := range rules {
			val, ok := src[k]
			if !ok {
				continue
			}
			if sub, ok := rule.(map[string]any); ok {
				if m, ok := val.(map[string]any); ok {
					dst[k] = pick(m, sub)
				}
			} else {
				dst[k] = val
			}
		}
		return dst
	}
	out := make([]map[string]any, len(decoded))
	for i, item := range decoded {
		out[i] = pick(item, allow)
	}
	return out
}

func projectSettingsLayer(s config.Settings) map[string]any {
	raw, _ := json.Marshal(struct {
		DefaultModel      string                              `json:"default_model,omitempty"`
		ModelEndpoints    []map[string]any                    `json:"model_endpoints,omitempty"`
		ModelProfiles     []map[string]any                    `json:"model_profiles,omitempty"`
		DefaultImageAPI   string                              `json:"default_image_api_profile_id,omitempty"`
		ImageAPIEndpoints []map[string]any                    `json:"image_api_endpoints,omitempty"`
		ImageAPIProfiles  []map[string]any                    `json:"image_api_profiles,omitempty"`
		AgentModels       config.AgentModelSettings           `json:"agent_models,omitempty"`
		AgentTools        config.AgentToolSettings            `json:"agent_tools,omitempty"`
		AgentPrompts      config.AgentPromptSettings          `json:"agent_prompts,omitempty"`
		AgentSkills       config.AgentSkillSettings           `json:"agent_skills,omitempty"`
		AgentContext      config.AgentContextSettings         `json:"agent_context,omitempty"`
		GeneralSubAgents  config.AgentGeneralSubAgentSettings `json:"general_sub_agents,omitempty"`
		CustomAgents      []config.CustomAgentConfig          `json:"custom_agents,omitempty"`
		DefaultImageAgent *string                             `json:"default_image_agent_id,omitempty"`
		SubAgents         []config.SubAgentConfig             `json:"sub_agents,omitempty"`
	}{
		s.OpenAIModel, redactSlice(s.ModelEndpoints, allowModelEndpoint), redactSlice(s.ModelProfiles, allowModelProfile),
		s.DefaultImageAPIProfileID, redactSlice(s.ImageAPIEndpoints, allowImageEndpoint), redactSlice(s.ImageAPIProfiles, allowImageProfile),
		s.AgentModels, s.AgentTools, s.AgentPrompts, s.AgentSkills, s.AgentContexts,
		s.GeneralSubAgents, s.CustomAgents, s.DefaultImageAgentID, s.SubAgents,
	})
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

func loadLayered(cfg *config.Config) (config.LayeredSettings, error) {
	l, err := config.LoadLayeredWithStartupConfigAt(cfg.DataDir(), cfg.Workspace, config.ProjectConfigPath(cfg.ProjectStoreDir))
	if err != nil {
		return config.LayeredSettings{}, fmt.Errorf("read Agent configuration: %w", err)
	}
	return l, nil
}

func newAgentProfileHandler(cfg *config.Config) resourceHandler {
	validateRead := func(req readRequest, exact bool) error {
		switch {
		case req.Scope != "" && req.Scope != "user" && req.Scope != "workspace":
			return errors.New("agent_profile read scope must be user or workspace")
		case req.Query != "":
			return errors.New("agent_profile snapshot does not support query")
		case !exact && len(req.IDs) != 0:
			return fmt.Errorf("agent_profile list does not accept ids; use get with id %q", profileSnapshotID)
		case exact && (len(req.IDs) != 1 || req.IDs[0] != profileSnapshotID):
			return fmt.Errorf("agent_profile get requires the exact singleton id %q", profileSnapshotID)
		}
		return nil
	}
	readSnapshot := func() (agentProfileReadResult, error) {
		layered, err := loadLayered(cfg)
		if err != nil {
			return agentProfileReadResult{}, err
		}
		defs := config.AgentKindDefinitions()
		agents := make([]map[string]any, len(defs))
		for i, d := range defs {
			agents[i] = map[string]any{"kind": d.Kind, "subagent_parent": config.IsSubAgentParentKind(d.Kind)}
			if d.SessionID != "" {
				agents[i]["session_id"] = d.SessionID
			}
		}
		rawCaps := config.AgentToolCapabilities()
		caps := make([]map[string]string, len(rawCaps))
		for i, c := range rawCaps {
			caps[i] = map[string]string{"source": c.Source}
		}
		var subIndex []map[string]any
		for _, layer := range []struct {
			name string
			subs []config.SubAgentConfig
		}{{"user", layered.User.SubAgents}, {"workspace", layered.Workspace.SubAgents}, {"effective", layered.Effective.SubAgents}} {
			for _, s := range layer.subs {
				subIndex = append(subIndex, map[string]any{"id": s.ID, "name": s.Name, "enabled": config.SubAgentEnabled(s), "parents": s.Parents, "description": s.Description, "layer": layer.name})
			}
		}
		return agentProfileReadResult{
			ID: profileSnapshotID, Revisions: layered.Revisions,
			Snapshot: map[string]any{
				"paths": layered.Paths, "agents": agents, "agent_contracts": config.AgentContractDefinitions(),
				"subagent_parents": config.SubAgentParentKinds(), "tool_capabilities": caps,
				"layers":          map[string]any{"user": projectSettingsLayer(layered.User), "workspace": projectSettingsLayer(layered.Workspace), "effective": projectSettingsLayer(layered.Effective)},
				"sub_agent_index": subIndex,
				"notes": []string{
					"custom Agents and model overrides are user-only; fixed Agent and SubAgent behavior may use user or workspace scope",
					"API keys and other secrets are never returned by this resource",
					"kind selects agent, custom_agent, general_sub_agent, or sub_agent",
					"custom_agent and sub_agent create require the latest target-scope revision; fixed profiles use update",
					"delete requires value.kind to disambiguate agent, custom_agent, general_sub_agent, or sub_agent",
				},
			},
		}, nil
	}
	return resourceHandler{
		desc: descriptor{
			Name: "agent_profile", Description: "Singleton registry snapshot for layered fixed Agent, custom Agent, capability, prompt, Skill, context, and SubAgent configuration; its read ID is registry.",
			Scopes: []string{"user", "workspace"}, Operations: crudOps, RevisionField: "revision", Reference: "references/agent-profile.md",
		},
		list: func(_ context.Context, req readRequest) (catalog, error) {
			if err := validateRead(req, false); err != nil {
				return catalog{}, err
			}
			item, err := readSnapshot()
			return newCatalog([]agentProfileReadResult{item}), err
		},
		get: func(_ context.Context, req readRequest) (any, error) {
			if err := validateRead(req, true); err != nil {
				return nil, err
			}
			return readSnapshot()
		},
		apply: func(ctx context.Context, m mutation) (mutationReceipt, error) { return applyAgentProfile(ctx, cfg, m) },
	}
}

func applyAgentProfile(ctx context.Context, cfg *config.Config, m mutation) (mutationReceipt, error) {
	if m.Scope != "user" && m.Scope != "workspace" {
		return mutationReceipt{}, errors.New("agent_profile scope must be user or workspace")
	}
	var val agentProfileValue
	if m.Operation == opDelete {
		var del struct {
			Kind string `json:"kind"`
		}
		if err := decodeValue(m.Value, &del); err != nil {
			return mutationReceipt{}, fmt.Errorf("agent_profile delete requires value.kind: %w", err)
		}
		if val.Kind = strings.TrimSpace(del.Kind); val.Kind == "" {
			return mutationReceipt{}, errors.New("agent_profile delete requires value.kind to be agent, custom_agent, general_sub_agent, or sub_agent")
		}
	} else if err := decodeValue(m.Value, &val); err != nil {
		return mutationReceipt{}, err
	}
	kind := strings.TrimSpace(val.Kind)
	if kind == "" {
		kind = kindAgent
	}
	if m.Operation == opCreate {
		if m.Revision == "" {
			return mutationReceipt{}, fmt.Errorf("agent_profile create requires the latest %s scope revision", m.Scope)
		}
		if kind != kindSubAgent && kind != kindCustomAgent {
			return mutationReceipt{}, errors.New("agent_profile create is only valid for a new custom_agent or sub_agent; fixed Agent profiles use update")
		}
	}
	id := m.ID
	if id == "" && val.CustomAgent != nil {
		id = config.NormalizeCustomAgentID(val.CustomAgent.ID)
	} else if id == "" && val.SubAgent != nil {
		id = config.NormalizeSubAgentID(val.SubAgent.ID)
	}
	layered, err := loadLayered(cfg)
	if err != nil {
		return mutationReceipt{}, err
	}
	mutateFn := func(s config.Settings) (config.Settings, error) {
		if err := mutateProfileSettings(&s, layered, m.Scope, kind, m.Operation, id, val); err != nil {
			return config.Settings{}, err
		}
		if kind == kindAgent && val.Tools != nil {
			if err := validateToolOverride(id, *val.Tools); err != nil {
				return config.Settings{}, err
			}
		}
		return s, nil
	}
	var rev string
	if m.Scope == "user" {
		var p string
		switch kind {
		case kindAgent, kindGeneralSubAgent:
			p, err = config.AgentProfilePath(id)
		case kindCustomAgent:
			p = "custom/" + config.NormalizeCustomAgentID(id) + ".toml"
		case kindSubAgent:
			p = "subagents/" + config.NormalizeSubAgentID(id) + ".toml"
		}
		if err != nil {
			return mutationReceipt{}, err
		}
		rev, err = agentprofiles.Mutate(ctx, cfg.DataDir(), config.UserSettingsMutationRequest{ExpectedRevision: m.Revision, ProfilePaths: []string{p}, Mutate: mutateFn})
	} else {
		wsPath := config.ProjectConfigPath(cfg.ProjectStoreDir)
		if wsPath == "" {
			if strings.TrimSpace(cfg.Workspace) == "" {
				return mutationReceipt{}, errors.New("cannot write workspace configuration because no workspace is open")
			}
			wsPath = config.WorkspaceConfigPath(cfg.Workspace)
		}
		rev, err = config.MutateSettingsFile(wsPath, m.Revision, mutateFn)
	}
	return mutationReceipt{m.Resource, m.Operation, id, rev}, err
}

func mutateProfileSettings(s *config.Settings, layered config.LayeredSettings, scope, kind, op, id string, val agentProfileValue) error {
	switch kind {
	case kindAgent:
		if _, ok := config.LookupAgentKind(id); id != "default" && !ok {
			return fmt.Errorf("invalid agent kind %q", id)
		}
		if scope == "workspace" && val.Model != nil {
			return errors.New("agent model selection is user-scoped")
		}
		bindings := []struct {
			dst, ptr any
		}{
			{&s.AgentModels, val.Model}, {&s.AgentTools, val.Tools}, {&s.AgentPrompts, val.Prompt},
			{&s.AgentSkills, val.Skills}, {&s.AgentContexts, val.Context},
		}
		applied := false
		for _, b := range bindings {
			pv := reflect.ValueOf(b.ptr)
			if op == opDelete {
				setAgentField(b.dst, id, reflect.Zero(pv.Type().Elem()))
			} else if !pv.IsNil() {
				setAgentField(b.dst, id, pv.Elem())
				applied = true
			}
		}
		if op != opDelete && !applied {
			return errors.New("agent_profile value must include model, tools, prompt, skills, or context")
		}
		return nil
	case kindGeneralSubAgent:
		if id != "default" && !config.IsSubAgentParentKind(id) {
			return fmt.Errorf("invalid general SubAgent parent %q", id)
		}
		if op == opDelete {
			val.Enabled = nil
		}
		setAgentField(&s.GeneralSubAgents, id, reflect.ValueOf(val.Enabled))
		return nil
	case kindCustomAgent:
		if scope != "user" {
			return errors.New("custom Agents are user-scoped")
		}
		return mutateCustomAgent(s, layered, id, op, val.CustomAgent)
	case kindSubAgent:
		return mutateSubAgent(s, layered, id, op, val.SubAgent)
	default:
		return fmt.Errorf("invalid agent_profile kind %q", kind)
	}
}

func mutateSubAgent(s *config.Settings, layered config.LayeredSettings, id, op string, val *config.SubAgentConfig) error {
	key := func(x config.SubAgentConfig) string { return config.NormalizeSubAgentID(x.ID) }
	if op == opDelete {
		if id = config.NormalizeSubAgentID(id); id == "" {
			return errors.New("sub_agent delete requires id")
		}
		s.SubAgents = slices.DeleteFunc(append([]config.SubAgentConfig(nil), s.SubAgents...), func(x config.SubAgentConfig) bool { return key(x) == id })
		return nil
	}
	if val == nil {
		return errors.New("sub_agent create/update requires value.sub_agent")
	}
	sub := *val
	if strings.TrimSpace(sub.ID) == "" {
		sub.ID = id
	}
	if sub.ID = config.NormalizeSubAgentID(sub.ID); op == opCreate {
		if sub.ID == "" {
			return errors.New("sub_agent create requires a stable id")
		}
		if slices.ContainsFunc(layered.Effective.SubAgents, func(x config.SubAgentConfig) bool { return key(x) == sub.ID }) {
			return fmt.Errorf("sub_agent %q already exists; use update", sub.ID)
		}
	}
	for _, list := range [][]config.SubAgentConfig{s.SubAgents, layered.Effective.SubAgents} {
		if idx := slices.IndexFunc(list, func(x config.SubAgentConfig) bool { return key(x) == sub.ID }); idx >= 0 {
			base := list[idx]
			if strings.TrimSpace(sub.Name) == "" {
				sub.Name = base.Name
			}
			if strings.TrimSpace(sub.Description) == "" {
				sub.Description = base.Description
			}
			if strings.TrimSpace(sub.SystemPrompt) == "" {
				sub.SystemPrompt = base.SystemPrompt
			}
			break
		}
	}
	san := config.SanitizeSubAgents([]config.SubAgentConfig{sub})
	if len(san) != 1 {
		return errors.New("invalid SubAgent: id, description, and system_prompt are required")
	}
	s.SubAgents = upsertByKey(s.SubAgents, san[0], key)
	return nil
}

func mutateCustomAgent(s *config.Settings, layered config.LayeredSettings, id, op string, val *config.CustomAgentConfig) error {
	key := func(x config.CustomAgentConfig) string { return config.NormalizeCustomAgentID(x.ID) }
	id = config.NormalizeCustomAgentID(id)
	if op == opDelete {
		if id == "" {
			return errors.New("custom_agent delete requires id")
		}
		s.CustomAgents = slices.DeleteFunc(append([]config.CustomAgentConfig(nil), s.CustomAgents...), func(x config.CustomAgentConfig) bool { return key(x) == id })
		return nil
	}
	if val == nil {
		return errors.New("custom_agent create/update requires value.custom_agent")
	}
	agent := *val
	if vid := config.NormalizeCustomAgentID(agent.ID); id != "" && vid != "" && id != vid {
		return fmt.Errorf("custom_agent id %q does not match mutation id %q", vid, id)
	} else if id == "" {
		id = vid
	}
	if id == "" {
		return errors.New("custom_agent create/update requires a stable id")
	}
	agent.ID = id
	idx := slices.IndexFunc(layered.Effective.CustomAgents, func(x config.CustomAgentConfig) bool { return key(x) == id })
	exists := idx >= 0
	var existing config.CustomAgentConfig
	if exists {
		existing = layered.Effective.CustomAgents[idx]
	}
	if op == opCreate {
		if exists {
			return fmt.Errorf("custom_agent %q already exists; use update", id)
		}
		if strings.TrimSpace(agent.Name) == "" {
			return errors.New("invalid custom Agent: name is required")
		}
	} else {
		if !exists {
			return fmt.Errorf("custom_agent %q does not exist; use create", id)
		}
		if c := strings.TrimSpace(agent.Contract); c != "" && c != existing.Contract {
			return fmt.Errorf("custom Agent contract is immutable: %q uses %q", id, existing.Contract)
		}
	}
	cid := strings.TrimSpace(agent.Contract)
	if cid == "" {
		cid = existing.Contract
	}
	contract, ok := config.LookupAgentContract(cid)
	if !ok {
		return fmt.Errorf("invalid custom Agent contract %q", cid)
	}
	if err := validateToolOverride(contract.RuntimeKind, agent.Tools); err != nil {
		return err
	}
	san := config.SanitizeCustomAgents([]config.CustomAgentConfig{agent})
	if len(san) != 1 {
		return fmt.Errorf("invalid custom Agent %q", id)
	}
	s.CustomAgents = upsertByKey(s.CustomAgents, san[0], key)
	return nil
}

func validateToolOverride(agentKind string, override config.AgentToolOverride) error {
	known := make(map[string]struct{}, len(config.AgentToolCapabilities()))
	for _, c := range config.AgentToolCapabilities() {
		known[c.Source] = struct{}{}
	}
	var ceiling []string
	if agentKind = strings.TrimSpace(agentKind); agentKind != "default" {
		def, ok := config.LookupAgentKind(agentKind)
		if !ok {
			return fmt.Errorf("invalid agent kind %q", agentKind)
		}
		ceiling = def.ToolCapabilities
	}
	for c := range override {
		if _, ok := known[c]; !ok {
			return fmt.Errorf("unknown Agent capability %q", c)
		}
		if ceiling != nil && !slices.Contains(ceiling, c) {
			return fmt.Errorf("Agent %q does not support capability %q", agentKind, c)
		}
	}
	return nil
}

func setAgentField(container any, agent string, value reflect.Value) {
	rv := reflect.ValueOf(container).Elem()
	for i := range rv.NumField() {
		if name, _, _ := strings.Cut(rv.Type().Field(i).Tag.Get("json"), ","); name == agent {
			rv.Field(i).Set(value)
			return
		}
	}
}

func upsertByKey[T any](items []T, item T, fn func(T) string) []T {
	k, out := fn(item), append([]T(nil), items...)
	if idx := slices.IndexFunc(out, func(x T) bool { return fn(x) == k }); idx >= 0 {
		out[idx] = item
		return out
	}
	return append(out, item)
}
