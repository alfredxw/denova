package app

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"denova/config"
	agentconversation "denova/internal/agents/conversation"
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

// ErrConversationDefaultsNotSaved distinguishes a failed preference write from
// a rejected conversation update.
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

func (a *App) resolveChatBinding(b ConversationConfigBinding) (agentchatapp.Binding, error) {
	switch strings.ToLower(strings.TrimSpace(b.Mode)) {
	case ConversationModeAgentChat:
		return agentchatapp.Binding{ProjectID: b.ProjectID, SessionID: b.SessionID}, nil
	case ConversationModeWriting:
		if err := a.requireForegroundConversationProject(b.ProjectID); err != nil {
			return agentchatapp.Binding{}, err
		}
		sid := strings.TrimSpace(b.SessionID)
		if sid == "" {
			if sess := a.Session(); sess != nil {
				sid = strings.TrimSpace(sess.ID)
			}
		}
		if sid == "" || agentconversation.IsReservedSessionID(sid) {
			return agentchatapp.Binding{}, ErrNoWorkspace
		}
		return agentchatapp.Binding{ProjectID: strings.TrimSpace(b.ProjectID), SessionID: sid}, nil
	default:
		return agentchatapp.Binding{}, conversationconfig.ErrRuntimeCapabilityUnsupported
	}
}

func (a *App) ConversationGoal(ctx context.Context, b ConversationConfigBinding) (publicgoal.GoalState, bool, error) {
	scoped, err := a.resolveChatBinding(b)
	if err != nil {
		return publicgoal.GoalState{}, false, err
	}
	return a.AgentChat().ConversationGoal(ctx, scoped)
}

func (a *App) MutateConversationGoal(ctx context.Context, b ConversationConfigBinding, m ConversationGoalMutation) (publicgoal.GoalState, error) {
	scoped, err := a.resolveChatBinding(b)
	if err != nil {
		return publicgoal.GoalState{}, err
	}
	return a.AgentChat().MutateConversationGoal(ctx, scoped, strings.TrimSpace(m.Action), m.Objective, m.ExpectedRevision)
}

func (a *App) interactiveSessionRuntime(b ConversationConfigBinding) (*agentexecution.Runtime, agentrun.Options, error) {
	store, runtimeCfg, err := a.interactiveConversationRuntime(b)
	if err != nil {
		return nil, agentrun.Options{}, err
	}
	branchID, err := resolveInteractiveProjectionBranch(store, b.StoryID, b.BranchID)
	if err != nil {
		return nil, agentrun.Options{}, err
	}
	ws, _, _, execRT := a.workspaceRuntimeSnapshot()
	if execRT == nil || ws == "" {
		return nil, agentrun.Options{}, ErrNoWorkspace
	}
	return execRT, agentrun.Options{
		AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: runtimeCfg.ProjectID, StateRoot: runtimeCfg.ProjectStoreDir,
		Workspace: ws, StoryID: b.StoryID, BranchID: branchID, Mode: "interactive",
	}, nil
}

func (a *App) ConversationConfig(ctx context.Context, b ConversationConfigBinding) (conversationconfig.Snapshot, error) {
	if a == nil {
		return conversationconfig.Snapshot{}, ErrNoWorkspace
	}
	switch strings.ToLower(strings.TrimSpace(b.Mode)) {
	case ConversationModeWriting, ConversationModeAgentChat:
		scoped, err := a.resolveChatBinding(b)
		if err != nil {
			return conversationconfig.Snapshot{}, err
		}
		return a.AgentChat().ConversationConfig(ctx, scoped)
	case ConversationModeInteractive:
		if err := a.requireForegroundConversationProject(b.ProjectID); err != nil {
			return conversationconfig.Snapshot{}, err
		}
		a.interactiveAdmission.Lock()
		defer a.interactiveAdmission.Unlock()
		store, runtimeCfg, err := a.interactiveStoreRuntime()
		if err != nil {
			return conversationconfig.Snapshot{}, err
		}
		if strings.TrimSpace(b.StoryID) == "" {
			seed, err := interactiveapp.RecentConversationSeed(store, &runtimeCfg, "")
			return conversationconfig.Snapshot{Config: seed}, err
		}
		return interactiveapp.EnsureConversationConfig(store, &runtimeCfg, b.StoryID, b.BranchID)
	default:
		return conversationconfig.Snapshot{}, fmt.Errorf("unsupported conversation mode %q", b.Mode)
	}
}

func hasEnginePatch(p conversationconfig.Patch) bool {
	return p.Runtime != nil || p.Codex != nil || p.Claude != nil || p.Grok != nil || p.Antigravity != nil
}

func (a *App) PatchConversationConfig(ctx context.Context, b ConversationConfigBinding, patch ConversationConfigPatch, baseRevision uint64) (conversationconfig.Snapshot, error) {
	if patch.CustomAgentID == nil && patch.ProfileID == nil && patch.ThinkingLevel == nil && patch.ApprovalMode == nil && !hasEnginePatch(patch) {
		return conversationconfig.Snapshot{}, errors.New("conversation config changes are empty")
	}
	if patch.ProfileID != nil || patch.ThinkingLevel != nil || patch.Runtime != nil {
		a.conversationSelectionMu.Lock()
		defer a.conversationSelectionMu.Unlock()
	}
	var snap conversationconfig.Snapshot
	var err error
	switch strings.ToLower(strings.TrimSpace(b.Mode)) {
	case ConversationModeWriting, ConversationModeAgentChat:
		var scoped agentchatapp.Binding
		if scoped, err = a.resolveChatBinding(b); err != nil {
			return conversationconfig.Snapshot{}, err
		}
		snap, err = a.AgentChat().PatchConversationConfig(ctx, scoped, patch, baseRevision)
	case ConversationModeInteractive:
		if err := a.requireForegroundConversationProject(b.ProjectID); err != nil {
			return conversationconfig.Snapshot{}, err
		}
		snap, err = a.patchInteractiveConversationConfig(ctx, b, patch, baseRevision)
	default:
		return conversationconfig.Snapshot{}, fmt.Errorf("unsupported conversation mode %q", b.Mode)
	}
	if err != nil {
		return snap, err
	}
	return snap, a.rememberConversationDefaults(b, snap, patch)
}

func (a *App) requireForegroundConversationProject(projectID string) error {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return errors.New("Project ID is required for a foreground conversation")
	}
	if cur := a.ProjectID(); cur == "" || cur != projectID {
		return fmt.Errorf("foreground conversation Project mismatch: requested=%s current=%s", projectID, cur)
	}
	return nil
}

func (a *App) patchInteractiveConversationConfig(ctx context.Context, b ConversationConfigBinding, patch conversationconfig.Patch, baseRevision uint64) (conversationconfig.Snapshot, error) {
	a.interactiveAdmission.Lock()
	defer a.interactiveAdmission.Unlock()
	store, runtimeCfg, err := a.interactiveStoreRuntime()
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	if strings.TrimSpace(b.StoryID) == "" {
		if baseRevision != 0 || patch.CustomAgentID != nil || patch.ApprovalMode != nil {
			return conversationconfig.Snapshot{}, errors.New("a Game draft only accepts model preferences")
		}
		seed, err := interactiveapp.RecentConversationSeed(store, &runtimeCfg, "")
		if err != nil {
			return conversationconfig.Snapshot{}, err
		}
		next, err := conversationconfig.Merge(&runtimeCfg, seed, patch)
		return conversationconfig.Snapshot{Config: next}, err
	}
	current, err := interactiveapp.EnsureConversationConfig(store, &runtimeCfg, b.StoryID, b.BranchID)
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	next, err := conversationconfig.Merge(&runtimeCfg, current.Config, patch)
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	if hasEnginePatch(patch) {
		if saved, handled, err := a.prepareInteractiveEngineSwitch(ctx, b, store, runtimeCfg, current, next, baseRevision); handled || err != nil {
			return saved, err
		}
	}
	return store.SetBranchRuntimeConfig(b.StoryID, b.BranchID, next, baseRevision)
}

func (a *App) prepareInteractiveEngineSwitch(
	ctx context.Context, b ConversationConfigBinding, store *interactive.Store, runtimeCfg config.Config,
	current conversationconfig.Snapshot, next conversationconfig.Config, baseRevision uint64,
) (conversationconfig.Snapshot, bool, error) {
	rt, opts, err := a.interactiveSessionRuntime(b)
	if err != nil {
		return conversationconfig.Snapshot{}, false, err
	}
	a.mu.RLock()
	task := interactiveTaskForScopeLocked(a, runtimeCfg.Workspace, opts.StoryID, opts.BranchID)
	a.mu.RUnlock()
	if task != nil {
		return conversationconfig.Snapshot{}, false, ErrAgentOperationActive
	}
	pending, err := interactiveapp.ExternalTurnInterruption(store, b.StoryID, opts.BranchID)
	if err != nil {
		return conversationconfig.Snapshot{}, false, err
	}
	if pending != nil && next.Engine().Kind == config.RuntimeNative {
		return conversationconfig.Snapshot{}, false, fmt.Errorf("%w: finish or abandon the interrupted CLI turn before switching to Native", agentruntime.ErrOperationActive)
	}
	if next.Engine().Kind != config.RuntimeNative {
		if next.Engine().Kind == current.Engine().Kind {
			if err := a.AgentEngines().ValidateSelection(ctx, next.Engine()); err != nil {
				return conversationconfig.Snapshot{}, false, err
			}
		} else if _, release, err := a.AgentEngines().Acquire(ctx, next.Engine(), runtimeCfg); err != nil {
			return conversationconfig.Snapshot{}, false, err
		} else {
			release()
		}
	}
	if err := rt.ReleaseIdleForEngineSwitch(ctx, opts); err != nil && !errors.Is(err, agentexecution.ErrRuntimeProjectionUnavailable) {
		if errors.Is(err, agentschema.ErrSessionBusy) {
			return conversationconfig.Snapshot{}, false, agentruntime.ErrOperationActive
		}
		return conversationconfig.Snapshot{}, false, err
	}
	if pending == nil {
		return conversationconfig.Snapshot{}, false, nil
	}
	controller, selected, err := a.externalController(opts)
	if err != nil || !selected {
		return conversationconfig.Snapshot{}, false, cmp.Or(err, agentruntime.ErrOperationActive)
	}
	if _, err := controller.Status(ctx); err != nil {
		return conversationconfig.Snapshot{}, false, err
	}
	acceptedCmdID, err := pendingPlayerInputCommandID(store, b.StoryID, opts.BranchID, pending.PlayerInputID)
	if err != nil || acceptedCmdID == "" {
		return conversationconfig.Snapshot{}, false, cmp.Or(err, agentruntime.ErrOperationActive)
	}
	key, err := agentrun.AgentSessionKeyForOptions(opts)
	if err != nil {
		return conversationconfig.Snapshot{}, false, err
	}
	var saved conversationconfig.Snapshot
	err = controller.DetachSuspendedGameInTransaction(ctx, acceptedCmdID, func(update func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error)) error {
		var commitErr error
		saved, commitErr = store.SetBranchRuntimeConfigWithCapabilities(b.StoryID, b.BranchID, next, baseRevision, key, update)
		return commitErr
	})
	return saved, err == nil, err
}

func (a *App) ConversationProjectionWarning(ctx context.Context, b ConversationConfigBinding) string {
	if a == nil || strings.ToLower(strings.TrimSpace(b.Mode)) != ConversationModeInteractive || strings.TrimSpace(b.StoryID) == "" {
		return ""
	}
	store := a.interactiveStore()
	if store == nil {
		return ""
	}
	err := store.ConsumeStoryProjectionFailure(b.StoryID)
	if err == nil {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	slog.ErrorContext(ctx, fmt.Sprintf("[conversation-config] story catalog projection update failed; the switch is committed but the catalog may be stale story_id=%s err=%v", b.StoryID, err))
	return "story catalog projection update failed; the catalog may be stale until the next successful update"
}

func (a *App) rememberConversationDefaults(b ConversationConfigBinding, snap conversationconfig.Snapshot, patch conversationconfig.Patch) (err error) {
	defer func() {
		if err != nil {
			slog.Error("[conversation-config] remember selection failed", "agent_kind", snap.AgentKind, "custom_agent_id", snap.CustomAgentID, "error", err)
			err = fmt.Errorf("%w: %v", ErrConversationDefaultsNotSaved, err)
		}
	}()
	changes, model := map[string]any{}, map[string]string{}
	if snap.AgentKind == config.AgentKindIDE || snap.AgentKind == config.AgentKindInteractiveStory {
		if patch.ProfileID != nil {
			model["profile_id"] = snap.ProfileID
		}
		if patch.ThinkingLevel != nil {
			model["thinking_level"] = snap.ThinkingLevel
		}
	}
	if len(model) > 0 {
		changes["agent_models"] = map[string]any{snap.AgentKind: model}
	}
	patchLayer := func(target appsettings.Target, layer config.SettingsLayer, payload map[string]any, rev string) error {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		_, err = a.SettingsService().Patch(target, layer, data, rev)
		return err
	}
	baseRev := ""
	if patch.Runtime != nil {
		sel := snap.Engine()
		prefs := config.RuntimePreferences{Selected: sel.Kind, Codex: sel.Codex, Claude: sel.Claude, Grok: sel.Grok, Antigravity: sel.Antigravity}
		if snap.CustomAgentID != "" {
			layered, err := a.SettingsService().Snapshot(appsettings.Global())
			if err != nil {
				return err
			}
			agents, found := layered.User.CustomAgents, false
			for i := range agents {
				if agents[i].ID != snap.CustomAgentID {
					continue
				}
				if agents[i].Runtime != nil {
					r := *agents[i].Runtime
					r.Selected = sel.Kind
					r.Codex, r.Claude = cmp.Or(sel.Codex, r.Codex), cmp.Or(sel.Claude, r.Claude)
					r.Grok, r.Antigravity = cmp.Or(sel.Grok, r.Grok), cmp.Or(sel.Antigravity, r.Antigravity)
					prefs = r
				}
				agents[i].Runtime, found = &prefs, true
				break
			}
			if !found {
				return fmt.Errorf("%w: %s", config.ErrCustomAgentNotFound, snap.CustomAgentID)
			}
			changes["custom_agents"], baseRev = agents, layered.Revisions.User
		} else {
			layered, err := a.SettingsService().Snapshot(appsettings.Project(b.ProjectID))
			if err != nil {
				return err
			}
			rtChanges := map[string]any{"agent_runtimes": map[string]any{snap.AgentKind: prefs}}
			if layered.Workspace.AgentRuntimes.ForAgent(snap.AgentKind).Selected != "" {
				if err := patchLayer(appsettings.Project(b.ProjectID), config.SettingsLayerWorkspace, rtChanges, ""); err != nil {
					return err
				}
			} else {
				changes["agent_runtimes"] = rtChanges["agent_runtimes"]
			}
		}
	}
	if len(changes) > 0 {
		if err := patchLayer(appsettings.Global(), config.SettingsLayerUser, changes, baseRev); err != nil {
			return err
		}
	}
	if len(changes) > 0 || patch.Runtime != nil {
		slog.Info("[conversation-config] remembered selection", "agent_kind", snap.AgentKind, "custom_agent_id", snap.CustomAgentID, "runtime", snap.Engine().Kind)
	}
	return nil
}

func (a *App) interactiveConversationRuntime(b ConversationConfigBinding) (*interactive.Store, config.Config, error) {
	if strings.TrimSpace(b.StoryID) == "" {
		return nil, config.Config{}, errors.New("interactive story is required")
	}
	return a.interactiveStoreRuntime()
}

func (a *App) interactiveStoreRuntime() (*interactive.Store, config.Config, error) {
	a.mu.RLock()
	store, ws, runtimeCfg := a.interactive, strings.TrimSpace(a.workspace), config.Config{}
	if a.cfg != nil {
		runtimeCfg = *a.cfg
	}
	a.mu.RUnlock()
	if store == nil || ws == "" {
		return nil, config.Config{}, ErrNoWorkspace
	}
	fresh, err := appsettings.RefreshProject(runtimeCfg, ws, runtimeCfg.ProjectStoreDir)
	return store, fresh, err
}
