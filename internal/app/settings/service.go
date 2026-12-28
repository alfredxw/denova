package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"

	"denova/config"
	"denova/internal/agentprofiles"
	contextcompaction "denova/internal/agents/context/compaction"
	"denova/internal/agents/prompts"
	appagentruntime "denova/internal/app/agentruntime"
	"denova/internal/book"
)

var ErrProjectRequired = errors.New("Project settings require an explicit Project")

type Target struct{ projectID string }

func Global() Target                    { return Target{} }
func Project(projectID string) Target   { return Target{projectID: strings.TrimSpace(projectID)} }
func (target Target) ProjectID() string { return target.projectID }

type Runtime struct {
	Config                                  config.Config
	Layered                                 *config.LayeredSettings
	ProjectID, Workspace, ProjectConfigPath string
	BookState                               *book.State
}

type Host interface {
	SettingsRuntime(Target) (Runtime, error)
	ApplySettings(Target, config.LayeredSettings, config.SettingsLayer)
}

type Service struct{ host Host }

func NewService(host Host) *Service { return &Service{host: host} }

func (s *Service) Snapshot(target Target) (config.LayeredSettings, error) {
	rt, err := s.runtime(target)
	if err != nil {
		return config.LayeredSettings{}, err
	}
	var layered config.LayeredSettings
	if rt.Layered != nil {
		layered = *rt.Layered
	} else {
		layered, err = config.LoadLayeredWithStartupConfigAt(rt.Config.DataDir(), rt.Workspace, rt.ProjectConfigPath)
		if err != nil {
			return config.LayeredSettings{}, err
		}
	}
	if rt.Config.RuntimeWebPort > 0 {
		lanURL, err := url.Parse(layered.Access.LANURL)
		if err != nil {
			return config.LayeredSettings{}, err
		}
		layered.Access.LocalURL = config.LocalHTTPURL(rt.Config.RuntimeWebPort)
		layered.Access.LANURL = config.HTTPURL(lanURL.Hostname(), rt.Config.RuntimeWebPort)
	}
	layered.Runtime.DevMode = rt.Config.DevMode
	promptCfg := rt.Config
	promptCfg.Workspace = rt.Workspace
	ApplyLayer(&promptCfg, layered.User)
	ApplyLayer(&promptCfg, layered.Workspace)
	promptCfg.AgentPrompts = config.AgentPromptSettings{}
	teller := appagentruntime.WritingTellerForConfig(&promptCfg)
	layered.BuiltinAgentPrompts = prompts.BuiltinAgentPrompts(&promptCfg, rt.BookState, teller)
	layered.BuiltinAgentPromptBlocks = prompts.BuiltinAgentPromptBlocks(&promptCfg, rt.BookState, teller)
	layered.BuiltinAgentPromptSources = prompts.BuiltinAgentPromptSources(&promptCfg, rt.BookState, teller)
	layered.BuiltinCompactionSources = contextcompaction.BuiltinPromptSources()
	return layered, nil
}

func (s *Service) Reload(target Target, layer config.SettingsLayer) (config.LayeredSettings, error) {
	if layer != config.SettingsLayerUser && layer != config.SettingsLayerWorkspace {
		return config.LayeredSettings{}, fmt.Errorf("%w: %q", config.ErrUnsupportedSettingsLayer, layer)
	}
	return s.refresh(target, layer)
}

func (s *Service) Patch(target Target, layer config.SettingsLayer, changes json.RawMessage, baseRevision string) (config.LayeredSettings, error) {
	switch layer {
	case config.SettingsLayerUser:
		rt, err := s.runtime(target)
		if err != nil {
			return config.LayeredSettings{}, err
		}
		paths, err := config.AgentProfilePatchPaths(changes)
		if err != nil {
			return config.LayeredSettings{}, err
		}
		_, mutationErr := agentprofiles.Mutate(context.Background(), rt.Config.DataDir(), config.UserSettingsMutationRequest{
			ExpectedRevision: baseRevision, ProfilePaths: paths,
			Mutate: func(existing config.Settings) (config.Settings, error) {
				merged, err := config.ApplySettingsMergePatch(existing, changes)
				if err != nil {
					return config.Settings{}, err
				}
				return config.PrepareUserSettingsForWrite(existing, merged)
			},
		})
		if mutationErr != nil {
			var partial *agentprofiles.MutationError
			if !errors.As(mutationErr, &partial) {
				return config.LayeredSettings{}, mutationErr
			}
		}
		layered, refreshErr := s.refresh(target, layer)
		return layered, errors.Join(mutationErr, refreshErr)

	case config.SettingsLayerWorkspace:
		if err := config.ValidateWorkspaceSettingsPatch(changes); err != nil {
			return config.LayeredSettings{}, err
		}
		if target.ProjectID() == "" {
			return config.LayeredSettings{}, ErrProjectRequired
		}
		rt, err := s.runtime(target)
		if err != nil {
			return config.LayeredSettings{}, err
		}
		if rt.ProjectConfigPath == "" {
			return config.LayeredSettings{}, fmt.Errorf("project config path is unavailable")
		}
		if _, err := config.MutateSettingsFile(rt.ProjectConfigPath, baseRevision, func(existing config.Settings) (config.Settings, error) {
			merged, err := config.ApplySettingsMergePatch(existing, changes)
			if err != nil {
				return config.Settings{}, err
			}
			return config.PrepareWorkspaceAgentSettingsForWrite(existing, merged), nil
		}); err != nil {
			return config.LayeredSettings{}, err
		}
		slog.InfoContext(context.Background(), fmt.Sprintf("[app/settings] applied partial workspace settings mutation path=%s", rt.ProjectConfigPath))
		return s.refresh(target, layer)
	}
	return config.LayeredSettings{}, fmt.Errorf("%w: %q", config.ErrUnsupportedSettingsLayer, layer)
}

func (s *Service) EnsureAgentApprovalRule(rule config.AgentApprovalRule) (bool, error) {
	rules := config.NormalizeAgentApprovalRules([]config.AgentApprovalRule{rule})
	if err := config.ValidateAgentApprovalRules(rules); err != nil {
		return false, err
	}
	rule, created := rules[0], false
	rt, _, err := s.mutateGlobalUser(func(existing *config.Settings) error {
		existing.AgentApprovalRules = config.NormalizeAgentApprovalRules(existing.AgentApprovalRules)
		for _, cur := range existing.AgentApprovalRules {
			if cur.ID != rule.ID {
				continue
			}
			if cur.Scope != rule.Scope || cur.ProjectID != rule.ProjectID || cur.Workspace != rule.Workspace ||
				cur.ToolName != rule.ToolName || cur.Matcher != rule.Matcher || cur.MatcherVersion != rule.MatcherVersion ||
				cur.MatchKey != rule.MatchKey || cur.DisplayPattern != rule.DisplayPattern {
				return fmt.Errorf("agent approval rule id %q is already bound to another authorization boundary", rule.ID)
			}
			return nil
		}
		existing.AgentApprovalRules = append(existing.AgentApprovalRules, rule)
		created = true
		return nil
	})
	if err == nil {
		slog.InfoContext(context.Background(), fmt.Sprintf("[app/settings] persisted workspace approval rule id=%s project_id=%s matcher=%s pattern=%q path=%s",
			rule.ID, rule.ProjectID, rule.Matcher, rule.DisplayPattern, config.UserConfigPath(rt.Config.DataDir())))
	}
	return created, err
}

func (s *Service) RemoveAgentApprovalRule(id string) (bool, config.LayeredSettings, error) {
	if id = strings.TrimSpace(id); id == "" {
		return false, config.LayeredSettings{}, fmt.Errorf("agent approval rule id is required")
	}
	removed := false
	rt, layered, err := s.mutateGlobalUser(func(existing *config.Settings) error {
		before := len(existing.AgentApprovalRules)
		existing.AgentApprovalRules = slices.DeleteFunc(slices.Clone(existing.AgentApprovalRules), func(r config.AgentApprovalRule) bool { return r.ID == id })
		removed = len(existing.AgentApprovalRules) != before
		return nil
	})
	if err == nil && removed {
		slog.InfoContext(context.Background(), fmt.Sprintf("[app/settings] removed workspace command approval rule id=%s path=%s", id, config.UserConfigPath(rt.Config.DataDir())))
	}
	return removed, layered, err
}

func (s *Service) mutateGlobalUser(fn func(*config.Settings) error) (Runtime, config.LayeredSettings, error) {
	rt, err := s.runtime(Global())
	if err != nil {
		return Runtime{}, config.LayeredSettings{}, err
	}
	if _, err := config.MutateUserSettings(rt.Config.DataDir(), "", func(existing config.Settings) (config.Settings, error) {
		if err := fn(&existing); err != nil {
			return config.Settings{}, err
		}
		return config.PrepareUserSettingsForWrite(existing, existing)
	}); err != nil {
		return rt, config.LayeredSettings{}, err
	}
	layered, err := s.refresh(Global(), config.SettingsLayerUser)
	return rt, layered, err
}

func (s *Service) refresh(target Target, layer config.SettingsLayer) (config.LayeredSettings, error) {
	layered, err := s.Snapshot(target)
	if err != nil {
		return config.LayeredSettings{}, err
	}
	if s != nil && s.host != nil {
		s.host.ApplySettings(target, layered, layer)
	}
	return layered, nil
}

func (s *Service) runtime(target Target) (Runtime, error) {
	if s == nil || s.host == nil {
		return Runtime{}, errors.New("settings host is not configured")
	}
	return s.host.SettingsRuntime(target)
}
