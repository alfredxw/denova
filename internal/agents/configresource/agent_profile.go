package configresource

import (
	"cmp"
	"context"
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

func redactSlice[T any](in []T, clear func(*T)) []T {
	out := slices.Clone(in)
	for i := range out {
		clear(&out[i])
	}
	return out
}

func projectSettingsLayer(s config.Settings) any {
	return struct {
		DefaultModel      string                              `json:"default_model,omitempty"`
		ModelEndpoints    []config.ModelEndpointSettings      `json:"model_endpoints,omitempty"`
		ModelProfiles     []config.ModelProfileSettings       `json:"model_profiles,omitempty"`
		DefaultImageAPI   string                              `json:"default_image_api_profile_id,omitempty"`
		ImageAPIEndpoints []config.ImageAPIEndpointSettings   `json:"image_api_endpoints,omitempty"`
		ImageAPIProfiles  []config.ImageAPIProfileSettings    `json:"image_api_profiles,omitempty"`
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
		s.OpenAIModel,
		redactSlice(s.ModelEndpoints, func(e *config.ModelEndpointSettings) {
			e.APIKey, e.Headers, e.ProtocolOptions, e.SessionKeyMapping = "", nil, nil, nil
		}),
		redactSlice(s.ModelProfiles, func(p *config.ModelProfileSettings) {
			p.APIKey, p.LegacyOpenAIAPIKey, p.LegacyOpenAIBaseURL, p.LegacyOpenAIModel, p.Headers, p.ProtocolOptions, p.SessionKeyMapping = "", "", "", "", nil, nil, nil
		}),
		s.DefaultImageAPIProfileID,
		redactSlice(s.ImageAPIEndpoints, func(e *config.ImageAPIEndpointSettings) { e.APIKey, e.Headers = "", nil }),
		redactSlice(s.ImageAPIProfiles, func(p *config.ImageAPIProfileSettings) {
			p.APIKey, p.Headers = "", nil
			if p.ComfyUI != nil {
				p.ComfyUI = &config.ComfyUIProfileSettings{WorkflowMode: p.ComfyUI.WorkflowMode, WorkflowName: p.ComfyUI.WorkflowName}
			}
		}),
		s.AgentModels, s.AgentTools, s.AgentPrompts, s.AgentSkills, s.AgentContexts, s.GeneralSubAgents, s.CustomAgents, s.DefaultImageAgentID, s.SubAgents,
	}
}

func newAgentProfileHandler(cfg *config.Config) resourceHandler {
	readSnapshot := func(req configReadInput, exact bool) (res agentProfileReadResult, err error) {
		switch {
		case req.Query != "":
			return res, errors.New("agent_profile snapshot does not support query")
		case !exact && len(req.IDs) != 0:
			return res, fmt.Errorf("agent_profile list does not accept ids; use get with id %q", profileSnapshotID)
		case exact && (len(req.IDs) != 1 || req.IDs[0] != profileSnapshotID):
			return res, fmt.Errorf("agent_profile get requires the exact singleton id %q", profileSnapshotID)
		}
		layered, err := config.LoadLayeredWithStartupConfigAt(cfg.DataDir(), cfg.Workspace, config.ProjectConfigPath(cfg.ProjectStoreDir))
		if err != nil {
			return res, fmt.Errorf("read Agent configuration: %w", err)
		}
		agents := mapAny(config.AgentKindDefinitions(), func(d config.AgentKindDefinition) any {
			m := map[string]any{"kind": d.Kind, "subagent_parent": config.IsSubAgentParentKind(d.Kind)}
			if d.SessionID != "" {
				m["session_id"] = d.SessionID
			}
			return m
		})
		var subIndex []map[string]any
		for _, l := range [3]struct {
			name string
			subs []config.SubAgentConfig
		}{{"user", layered.User.SubAgents}, {"workspace", layered.Workspace.SubAgents}, {"effective", layered.Effective.SubAgents}} {
			for _, s := range l.subs {
				subIndex = append(subIndex, map[string]any{"id": s.ID, "name": s.Name, "enabled": config.SubAgentEnabled(s), "parents": s.Parents, "description": s.Description, "layer": l.name})
			}
		}
		return agentProfileReadResult{
			profileSnapshotID, layered.Revisions,
			map[string]any{
				"paths": layered.Paths, "agents": agents, "agent_contracts": config.AgentContractDefinitions(),
				"subagent_parents": config.SubAgentParentKinds(), "sub_agent_index": subIndex,
				"tool_capabilities": mapAny(config.AgentToolCapabilities(), func(c config.AgentToolCapability) any { return map[string]string{"source": c.Source} }),
				"layers":            map[string]any{"user": projectSettingsLayer(layered.User), "workspace": projectSettingsLayer(layered.Workspace), "effective": projectSettingsLayer(layered.Effective)},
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
		requiredScopeOps: []string{opCreate, opUpdate, opDelete},
		list: func(_ context.Context, req configReadInput) ([]any, any, error) {
			it, err := readSnapshot(req, false)
			return []any{it}, nil, err
		},
		get: func(_ context.Context, req configReadInput) (any, error) { return readSnapshot(req, true) },
		apply: func(ctx context.Context, m configApplyInput) (string, string, error) {
			return applyAgentProfile(ctx, cfg, m)
		},
	}
}

func applyAgentProfile(ctx context.Context, cfg *config.Config, m configApplyInput) (string, string, error) {
	val, err := decode[agentProfileValue](m.Value)
	if err != nil {
		if m.Operation == opDelete {
			return "", "", fmt.Errorf("agent_profile delete requires value.kind: %w", err)
		}
		return "", "", err
	}
	kind := strings.TrimSpace(val.Kind)
	switch {
	case m.Operation == opDelete && (kind == "" || len(m.Value) != 1):
		return "", "", errors.New("agent_profile delete requires value.kind to be agent, custom_agent, general_sub_agent, or sub_agent")
	case m.Operation != opDelete && kind == "":
		kind = kindAgent
	case m.Operation == opCreate && m.Revision == "":
		return "", "", fmt.Errorf("agent_profile create requires the latest %s scope revision", m.Scope)
	case m.Operation == opCreate && kind != kindSubAgent && kind != kindCustomAgent:
		return "", "", errors.New("agent_profile create is only valid for a new custom_agent or sub_agent; fixed Agent profiles use update")
	}
	id := m.ID
	if id == "" && val.CustomAgent != nil {
		id = config.NormalizeCustomAgentID(val.CustomAgent.ID)
	} else if id == "" && val.SubAgent != nil {
		id = config.NormalizeSubAgentID(val.SubAgent.ID)
	}
	layered, err := config.LoadLayeredWithStartupConfigAt(cfg.DataDir(), cfg.Workspace, config.ProjectConfigPath(cfg.ProjectStoreDir))
	if err != nil {
		return "", "", fmt.Errorf("read Agent configuration: %w", err)
	}
	mutateFn := func(s config.Settings) (config.Settings, error) {
		return s, mutateProfileSettings(&s, layered, m.Scope, kind, m.Operation, id, val)
	}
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
			return "", "", err
		}
		rev, err := agentprofiles.Mutate(ctx, cfg.DataDir(), config.UserSettingsMutationRequest{ExpectedRevision: m.Revision, ProfilePaths: []string{p}, Mutate: mutateFn})
		return id, rev, err
	}
	wsPath := config.ProjectConfigPath(cfg.ProjectStoreDir)
	if wsPath == "" && strings.TrimSpace(cfg.Workspace) == "" {
		return "", "", errors.New("cannot write workspace configuration because no workspace is open")
	}
	rev, err := config.MutateSettingsFile(cmp.Or(wsPath, config.WorkspaceConfigPath(cfg.Workspace)), m.Revision, mutateFn)
	return id, rev, err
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
		if op != opDelete && val.Tools != nil {
			if err := validateToolOverride(id, *val.Tools); err != nil {
				return err
			}
		}
		applied := false
		for _, b := range [5]struct{ dst, ptr any }{
			{&s.AgentModels, val.Model}, {&s.AgentTools, val.Tools}, {&s.AgentPrompts, val.Prompt}, {&s.AgentSkills, val.Skills}, {&s.AgentContexts, val.Context},
		} {
			if pv := reflect.ValueOf(b.ptr); op == opDelete {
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
		return mutateAgentItem(&s.CustomAgents, layered.Effective.CustomAgents, id, op, kindCustomAgent, val.CustomAgent,
			func(normID string, cur *config.CustomAgentConfig, a config.CustomAgentConfig) (config.CustomAgentConfig, error) {
				cid := strings.TrimSpace(a.Contract)
				switch {
				case a.ID != "" && config.NormalizeCustomAgentID(a.ID) != normID:
					return a, fmt.Errorf("custom_agent id %q does not match mutation id %q", config.NormalizeCustomAgentID(a.ID), normID)
				case op == opCreate && strings.TrimSpace(a.Name) == "":
					return a, errors.New("invalid custom Agent: name is required")
				case op != opCreate && cur == nil:
					return a, fmt.Errorf("custom_agent %q does not exist; use create", normID)
				case op != opCreate && cid != "" && cid != cur.Contract:
					return a, fmt.Errorf("custom Agent contract is immutable: %q uses %q", normID, cur.Contract)
				}
				if cid == "" && cur != nil {
					cid = cur.Contract
				}
				contract, ok := config.LookupAgentContract(cid)
				if !ok {
					return a, fmt.Errorf("invalid custom Agent contract %q", cid)
				}
				if err := validateToolOverride(contract.RuntimeKind, a.Tools); err != nil {
					return a, err
				}
				a.ID = normID
				if san := config.SanitizeCustomAgents([]config.CustomAgentConfig{a}); len(san) == 1 {
					return san[0], nil
				}
				return a, fmt.Errorf("invalid custom Agent %q", normID)
			})
	case kindSubAgent:
		return mutateAgentItem(&s.SubAgents, layered.Effective.SubAgents, id, op, kindSubAgent, val.SubAgent,
			func(normID string, cur *config.SubAgentConfig, sub config.SubAgentConfig) (config.SubAgentConfig, error) {
				sub.ID = normID
				if cur != nil {
					sub.Name, sub.Description, sub.SystemPrompt = cmp.Or(strings.TrimSpace(sub.Name), cur.Name), cmp.Or(strings.TrimSpace(sub.Description), cur.Description), cmp.Or(strings.TrimSpace(sub.SystemPrompt), cur.SystemPrompt)
				}
				if san := config.SanitizeSubAgents([]config.SubAgentConfig{sub}); len(san) == 1 {
					return san[0], nil
				}
				return sub, errors.New("invalid SubAgent: id, description, and system_prompt are required")
			})
	default:
		return fmt.Errorf("invalid agent_profile kind %q", kind)
	}
}

func mutateAgentItem[T any](items *[]T, effective []T, id, op, label string, val *T, prepare func(string, *T, T) (T, error)) error {
	key := func(x T) string { return config.NormalizeSubAgentID(reflect.ValueOf(x).FieldByName("ID").String()) }
	find := func(list []T) int { return slices.IndexFunc(list, func(x T) bool { return key(x) == id }) }
	if id = config.NormalizeSubAgentID(id); op == opDelete {
		if id == "" {
			return fmt.Errorf("%s delete requires id", label)
		}
		*items = slices.DeleteFunc(slices.Clone(*items), func(x T) bool { return key(x) == id })
		return nil
	}
	if val == nil {
		return fmt.Errorf("%s create/update requires value.%s", label, label)
	}
	if id = cmp.Or(id, key(*val)); id == "" {
		return fmt.Errorf("%s requires a stable id", label)
	}
	var existing *T
	if i := find(effective); i >= 0 {
		existing = &effective[i]
	}
	if op == opCreate && existing != nil {
		return fmt.Errorf("%s %q already exists; use update", label, id)
	}
	out, idx := slices.Clone(*items), find(*items)
	if idx >= 0 {
		existing = &out[idx]
	}
	next, err := prepare(id, existing, *val)
	if err != nil {
		return err
	}
	if idx >= 0 {
		out[idx] = next
	} else {
		out = append(out, next)
	}
	*items = out
	return nil
}

func validateToolOverride(agentKind string, override config.AgentToolOverride) error {
	caps := config.AgentToolCapabilities()
	var ceiling []string
	if agentKind = strings.TrimSpace(agentKind); agentKind != "default" {
		def, ok := config.LookupAgentKind(agentKind)
		if !ok {
			return fmt.Errorf("invalid agent kind %q", agentKind)
		}
		ceiling = def.ToolCapabilities
	}
	for c := range override {
		if !slices.ContainsFunc(caps, func(x config.AgentToolCapability) bool { return x.Source == c }) {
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
