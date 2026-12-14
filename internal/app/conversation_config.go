package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/sessionjournal"
	agentchatapp "denova/internal/app/agentchat"
	interactiveapp "denova/internal/app/interactive"
	appsettings "denova/internal/app/settings"
	"denova/internal/interactive"

	publicgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	ConversationModeWriting     = "writing"
	ConversationModeAgentChat   = "agent_chat"
	ConversationModeInteractive = "interactive"
)

// ErrConversationDefaultsNotSaved distinguishes a failed preference write
// from a rejected conversation update. The conversation may already be saved.
var ErrConversationDefaultsNotSaved = errors.New("conversation defaults were not saved")

// ConversationConfigBinding is the stable transport identity for every
// creator-visible conversation surface. AgentKind is always derived server-side.
type ConversationConfigBinding struct {
	Mode       string `json:"mode"`
	ProjectID  string `json:"project_id,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	StoryID    string `json:"story_id,omitempty"`
	BranchID   string `json:"branch_id,omitempty"`
	Origin     string `json:"origin,omitempty"`
	ResourceID string `json:"resource_id,omitempty"`
	RunID      string `json:"run_id,omitempty"`
}

type ConversationConfigPatch = conversationconfig.Patch

type ConversationGoalMutation struct {
	Action           string `json:"action"`
	Objective        string `json:"objective,omitempty"`
	ExpectedRevision uint64 `json:"expected_revision,omitempty"`
}

func IsConversationGoalRevisionConflict(err error) bool {
	return errors.Is(err, publicgoal.ErrRevisionConflict) || agentchatapp.IsGoalRevisionConflict(err)
}

func IsConversationGoalStateChanged(err error) bool {
	return errors.Is(err, publicgoal.ErrNotFound) || errors.Is(err, publicgoal.ErrNotActive)
}

func IsConversationConfigRevisionConflict(err error) bool {
	return errors.Is(err, conversationconfig.ErrRevisionConflict)
}

func (a *App) resolveWritingAgentChatBinding(binding ConversationConfigBinding) (agentchatapp.Binding, error) {
	if err := a.requireForegroundConversationProject(binding.ProjectID); err != nil {
		return agentchatapp.Binding{}, err
	}
	sessionID := strings.TrimSpace(binding.SessionID)
	if sessionID == "" {
		a.mu.RLock()
		if a.session != nil {
			sessionID = strings.TrimSpace(a.session.ID)
		}
		a.mu.RUnlock()
	}
	if sessionID == "" || isAgentSessionID(sessionID) {
		return agentchatapp.Binding{}, ErrNoWorkspace
	}
	return agentchatapp.Binding{ProjectID: strings.TrimSpace(binding.ProjectID), SessionID: sessionID}, nil
}

func (a *App) resolveChatBinding(binding ConversationConfigBinding) (agentchatapp.Binding, error) {
	switch normalizeConversationMode(binding.Mode) {
	case ConversationModeAgentChat:
		return agentchatapp.Binding{ProjectID: binding.ProjectID, SessionID: binding.SessionID}, nil
	case ConversationModeWriting:
		return a.resolveWritingAgentChatBinding(binding)
	default:
		return agentchatapp.Binding{}, conversationconfig.ErrRuntimeCapabilityUnsupported
	}
}

func (a *App) ConversationGoal(ctx context.Context, binding ConversationConfigBinding) (publicgoal.GoalState, bool, error) {
	scoped, err := a.resolveChatBinding(binding)
	if err != nil {
		return publicgoal.GoalState{}, false, err
	}
	return a.AgentChat().ConversationGoal(ctx, scoped)
}

func (a *App) MutateConversationGoal(ctx context.Context, binding ConversationConfigBinding, mutation ConversationGoalMutation) (publicgoal.GoalState, error) {
	scoped, err := a.resolveChatBinding(binding)
	if err != nil {
		return publicgoal.GoalState{}, err
	}
	return a.AgentChat().MutateConversationGoal(ctx, scoped, strings.TrimSpace(mutation.Action), mutation.Objective, mutation.ExpectedRevision)
}

func (a *App) interactiveSessionRuntime(binding ConversationConfigBinding) (*agentexecution.Runtime, agentrun.Options, error) {
	store, runtimeCfg, err := a.interactiveConversationRuntime(binding)
	if err != nil {
		return nil, agentrun.Options{}, err
	}
	branchID, err := resolveInteractiveProjectionBranch(store, binding.StoryID, binding.BranchID)
	if err != nil {
		return nil, agentrun.Options{}, err
	}
	a.mu.RLock()
	executionRuntime, workspace := a.executionRuntime, strings.TrimSpace(a.workspace)
	a.mu.RUnlock()
	if executionRuntime == nil || workspace == "" {
		return nil, agentrun.Options{}, ErrNoWorkspace
	}
	return executionRuntime, agentrun.Options{
		AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: runtimeCfg.ProjectID, StateRoot: runtimeCfg.ProjectStoreDir,
		Workspace: workspace, StoryID: binding.StoryID, BranchID: branchID, Mode: "interactive",
	}, nil
}

func (a *App) ConversationConfig(ctx context.Context, binding ConversationConfigBinding) (conversationconfig.Snapshot, error) {
	if a == nil {
		return conversationconfig.Snapshot{}, ErrNoWorkspace
	}
	switch normalizeConversationMode(binding.Mode) {
	case ConversationModeWriting, ConversationModeAgentChat:
		scoped, err := a.resolveChatBinding(binding)
		if err != nil {
			return conversationconfig.Snapshot{}, err
		}
		return a.AgentChat().ConversationConfig(ctx, scoped)
	case ConversationModeInteractive:
		if err := a.requireForegroundConversationProject(binding.ProjectID); err != nil {
			return conversationconfig.Snapshot{}, err
		}
		return a.interactiveConversationConfig(binding)
	default:
		return conversationconfig.Snapshot{}, fmt.Errorf("unsupported conversation mode %q", binding.Mode)
	}
}

func (a *App) PatchConversationConfig(ctx context.Context, binding ConversationConfigBinding, patch ConversationConfigPatch, baseRevision uint64) (conversationconfig.Snapshot, error) {
	if patch.CustomAgentID == nil && patch.ProfileID == nil && patch.ThinkingLevel == nil && patch.ApprovalMode == nil && patch.Runtime == nil && patch.Codex == nil && patch.Claude == nil && patch.Grok == nil && patch.Antigravity == nil {
		return conversationconfig.Snapshot{}, errors.New("conversation config changes are empty")
	}
	if patch.ProfileID != nil || patch.ThinkingLevel != nil || patch.Runtime != nil {
		a.conversationSelectionMu.Lock()
		defer a.conversationSelectionMu.Unlock()
	}
	var (
		snapshot conversationconfig.Snapshot
		err      error
	)
	switch normalizeConversationMode(binding.Mode) {
	case ConversationModeWriting, ConversationModeAgentChat:
		var scoped agentchatapp.Binding
		if scoped, err = a.resolveChatBinding(binding); err != nil {
			return conversationconfig.Snapshot{}, err
		}
		snapshot, err = a.AgentChat().PatchConversationConfig(ctx, scoped, patch, baseRevision)
	case ConversationModeInteractive:
		if err := a.requireForegroundConversationProject(binding.ProjectID); err != nil {
			return conversationconfig.Snapshot{}, err
		}
		snapshot, err = a.patchInteractiveConversationConfig(ctx, binding, patch, baseRevision)
	default:
		return conversationconfig.Snapshot{}, fmt.Errorf("unsupported conversation mode %q", binding.Mode)
	}
	if err != nil {
		return snapshot, err
	}
	return snapshot, a.rememberConversationDefaults(binding, snapshot, patch)
}

func (a *App) requireForegroundConversationProject(projectID string) error {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return errors.New("Project ID is required for a foreground conversation")
	}
	a.mu.RLock()
	foregroundProjectID := ""
	if a.cfg != nil {
		foregroundProjectID = strings.TrimSpace(a.cfg.ProjectID)
	}
	a.mu.RUnlock()
	if foregroundProjectID == "" || foregroundProjectID != projectID {
		return fmt.Errorf("foreground conversation Project mismatch: requested=%s current=%s", projectID, foregroundProjectID)
	}
	return nil
}

func (a *App) interactiveConversationConfig(binding ConversationConfigBinding) (conversationconfig.Snapshot, error) {
	a.interactiveAdmission.Lock()
	defer a.interactiveAdmission.Unlock()
	if strings.TrimSpace(binding.StoryID) == "" {
		store, runtimeCfg, err := a.interactiveStoreRuntime()
		if err != nil {
			return conversationconfig.Snapshot{}, err
		}
		seed, err := interactiveapp.RecentConversationSeed(store, &runtimeCfg, "")
		return conversationconfig.Snapshot{Config: seed}, err
	}
	store, runtimeCfg, err := a.interactiveConversationRuntime(binding)
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	return interactiveapp.EnsureConversationConfig(store, &runtimeCfg, binding.StoryID, binding.BranchID)
}

func (a *App) patchInteractiveConversationConfig(ctx context.Context, binding ConversationConfigBinding, patch conversationconfig.Patch, baseRevision uint64) (conversationconfig.Snapshot, error) {
	a.interactiveAdmission.Lock()
	defer a.interactiveAdmission.Unlock()
	if strings.TrimSpace(binding.StoryID) == "" {
		if baseRevision != 0 || patch.CustomAgentID != nil || patch.ApprovalMode != nil {
			return conversationconfig.Snapshot{}, errors.New("a Game draft only accepts model preferences")
		}
		store, runtimeCfg, err := a.interactiveStoreRuntime()
		if err != nil {
			return conversationconfig.Snapshot{}, err
		}
		seed, err := interactiveapp.RecentConversationSeed(store, &runtimeCfg, "")
		if err != nil {
			return conversationconfig.Snapshot{}, err
		}
		next, err := conversationconfig.Merge(&runtimeCfg, seed, patch)
		return conversationconfig.Snapshot{Config: next}, err
	}
	store, runtimeCfg, err := a.interactiveConversationRuntime(binding)
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	current, err := interactiveapp.EnsureConversationConfig(store, &runtimeCfg, binding.StoryID, binding.BranchID)
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	next, err := conversationconfig.Merge(&runtimeCfg, current.Config, patch)
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	if patch.Runtime != nil || patch.Codex != nil || patch.Claude != nil || patch.Grok != nil || patch.Antigravity != nil {
		runtime, options, err := a.interactiveSessionRuntime(binding)
		if err != nil {
			return conversationconfig.Snapshot{}, err
		}
		a.mu.RLock()
		task := interactiveTaskForScopeLocked(a, runtimeCfg.Workspace, options.StoryID, options.BranchID)
		a.mu.RUnlock()
		if task != nil && !task.Finished() {
			return conversationconfig.Snapshot{}, ErrAgentOperationActive
		}
		pending, err := interactiveapp.ExternalTurnInterruption(store, binding.StoryID, options.BranchID)
		if err != nil {
			return conversationconfig.Snapshot{}, err
		}
		if pending != nil && next.Engine().Kind == config.RuntimeNative {
			return conversationconfig.Snapshot{}, fmt.Errorf("%w: finish or abandon the interrupted CLI turn before switching to Native", agentruntime.ErrOperationActive)
		}
		if next.Engine().Kind != config.RuntimeNative {
			if next.Engine().Kind == current.Engine().Kind {
				if err := a.AgentEngines().ValidateSelection(ctx, next.Engine()); err != nil {
					return conversationconfig.Snapshot{}, err
				}
			} else {
				_, release, err := a.AgentEngines().Acquire(ctx, next.Engine(), runtimeCfg)
				if err != nil {
					return conversationconfig.Snapshot{}, err
				}
				release()
			}
		}
		if err := runtime.ReleaseIdleForEngineSwitch(ctx, options); err != nil && !errors.Is(err, agentexecution.ErrRuntimeProjectionUnavailable) {
			if errors.Is(err, agentschema.ErrSessionBusy) {
				return conversationconfig.Snapshot{}, agentruntime.ErrOperationActive
			}
			return conversationconfig.Snapshot{}, err
		}
		if pending != nil {
			controller, selected, err := a.externalController(options)
			if err != nil {
				return conversationconfig.Snapshot{}, err
			}
			if !selected {
				return conversationconfig.Snapshot{}, agentruntime.ErrOperationActive
			}
			if _, err := controller.Status(ctx); err != nil {
				return conversationconfig.Snapshot{}, err
			}
			snapshot, err := store.Snapshot(binding.StoryID, options.BranchID)
			if err != nil {
				return conversationconfig.Snapshot{}, err
			}
			acceptedCommandID := ""
			for _, input := range snapshot.PendingPlayerInputs {
				if input.ID == pending.PlayerInputID {
					acceptedCommandID = input.AgentCommandID
					break
				}
			}
			if acceptedCommandID == "" {
				return conversationconfig.Snapshot{}, agentruntime.ErrOperationActive
			}
			key, err := agentrun.AgentSessionKeyForOptions(options)
			if err != nil {
				return conversationconfig.Snapshot{}, err
			}
			var saved conversationconfig.Snapshot
			if err := controller.DetachSuspendedGameInTransaction(ctx, acceptedCommandID, func(update func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error)) error {
				var commitErr error
				saved, commitErr = store.SetBranchRuntimeConfigWithCapabilities(binding.StoryID, binding.BranchID, next, baseRevision, key, update)
				return commitErr
			}); err != nil {
				return conversationconfig.Snapshot{}, err
			}
			return saved, nil
		}
	}
	return store.SetBranchRuntimeConfig(binding.StoryID, binding.BranchID, next, baseRevision)
}

func (a *App) ConversationProjectionWarning(ctx context.Context, binding ConversationConfigBinding) string {
	if a == nil || normalizeConversationMode(binding.Mode) != ConversationModeInteractive || strings.TrimSpace(binding.StoryID) == "" {
		return ""
	}
	store := a.interactiveStore()
	if store == nil {
		return ""
	}
	projectionErr := store.ConsumeStoryProjectionFailure(binding.StoryID)
	if projectionErr == nil {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	slog.ErrorContext(ctx, fmt.Sprintf("[conversation-config] story catalog projection update failed; the switch is committed but the catalog may be stale story_id=%s err=%v", binding.StoryID, projectionErr))
	return "story catalog projection update failed; the catalog may be stale until the next successful update"
}

func (a *App) rememberConversationDefaults(binding ConversationConfigBinding, snapshot conversationconfig.Snapshot, patch conversationconfig.Patch) (err error) {
	defer func() {
		if err != nil {
			slog.Error("[conversation-config] remember selection failed", "agent_kind", snapshot.AgentKind, "custom_agent_id", snapshot.CustomAgentID, "error", err)
			err = fmt.Errorf("%w: %v", ErrConversationDefaultsNotSaved, err)
		}
	}()
	changes, model := map[string]any{}, map[string]string{}
	if snapshot.AgentKind == config.AgentKindIDE || snapshot.AgentKind == config.AgentKindInteractiveStory {
		if patch.ProfileID != nil {
			model["profile_id"] = snapshot.ProfileID
		}
		if patch.ThinkingLevel != nil {
			model["thinking_level"] = snapshot.ThinkingLevel
		}
	}
	if len(model) > 0 {
		changes["agent_models"] = map[string]any{snapshot.AgentKind: model}
	}
	baseRevision := ""
	if patch.Runtime != nil {
		selection := snapshot.Engine()
		preferences := config.RuntimePreferences{Selected: selection.Kind, Codex: selection.Codex, Claude: selection.Claude, Grok: selection.Grok, Antigravity: selection.Antigravity}
		if snapshot.CustomAgentID != "" {
			layered, loadErr := a.SettingsService().Snapshot(appsettings.Global())
			if loadErr != nil {
				return loadErr
			}
			agents, found := layered.User.CustomAgents, false
			for index := range agents {
				if agents[index].ID != snapshot.CustomAgentID {
					continue
				}
				if agents[index].Runtime != nil {
					retained := *agents[index].Runtime
					retained.Selected = selection.Kind
					if selection.Codex != nil {
						retained.Codex = selection.Codex
					}
					if selection.Claude != nil {
						retained.Claude = selection.Claude
					}
					if selection.Grok != nil {
						retained.Grok = selection.Grok
					}
					if selection.Antigravity != nil {
						retained.Antigravity = selection.Antigravity
					}
					preferences = retained
				}
				agents[index].Runtime, found = &preferences, true
				break
			}
			if !found {
				return fmt.Errorf("%w: %s", config.ErrCustomAgentNotFound, snapshot.CustomAgentID)
			}
			changes["custom_agents"], baseRevision = agents, layered.Revisions.User
		} else {
			layered, loadErr := a.SettingsService().Snapshot(appsettings.Project(binding.ProjectID))
			if loadErr != nil {
				return loadErr
			}
			runtimeChanges := map[string]any{"agent_runtimes": map[string]any{snapshot.AgentKind: preferences}}
			if layered.Workspace.AgentRuntimes.ForAgent(snapshot.AgentKind).Selected != "" {
				data, marshalErr := json.Marshal(runtimeChanges)
				if marshalErr != nil {
					return marshalErr
				}
				if _, err = a.SettingsService().Patch(appsettings.Project(binding.ProjectID), config.SettingsLayerWorkspace, data, ""); err != nil {
					return err
				}
			} else {
				changes["agent_runtimes"] = runtimeChanges["agent_runtimes"]
			}
		}
	}
	if len(changes) > 0 {
		data, marshalErr := json.Marshal(changes)
		if marshalErr != nil {
			return marshalErr
		}
		if _, err = a.SettingsService().Patch(appsettings.Global(), config.SettingsLayerUser, data, baseRevision); err != nil {
			return err
		}
	}
	if len(changes) > 0 || patch.Runtime != nil {
		slog.Info("[conversation-config] remembered selection", "agent_kind", snapshot.AgentKind, "custom_agent_id", snapshot.CustomAgentID, "runtime", snapshot.Engine().Kind)
	}
	return nil
}

func (a *App) interactiveConversationRuntime(binding ConversationConfigBinding) (*interactive.Store, config.Config, error) {
	if strings.TrimSpace(binding.StoryID) == "" {
		return nil, config.Config{}, errors.New("interactive story is required")
	}
	return a.interactiveStoreRuntime()
}

func (a *App) interactiveStoreRuntime() (*interactive.Store, config.Config, error) {
	a.mu.RLock()
	store, workspace, runtimeCfg := a.interactive, strings.TrimSpace(a.workspace), config.Config{}
	if a.cfg != nil {
		runtimeCfg = *a.cfg
	}
	a.mu.RUnlock()
	if store == nil || workspace == "" {
		return nil, config.Config{}, ErrNoWorkspace
	}
	fresh, err := refreshConversationRuntimeConfig(runtimeCfg, workspace, runtimeCfg.ProjectStoreDir)
	return store, fresh, err
}

func refreshConversationRuntimeConfig(runtimeCfg config.Config, workspace, stateRoot string) (config.Config, error) {
	return appsettings.RefreshProject(runtimeCfg, workspace, stateRoot)
}

func normalizeConversationMode(mode string) string { return strings.ToLower(strings.TrimSpace(mode)) }
