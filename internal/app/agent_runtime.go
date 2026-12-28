package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"denova/config"
	"denova/internal/agents"
	agentchat "denova/internal/agents/chat"
	agentdelegation "denova/internal/agents/delegation"
	agentexecution "denova/internal/agents/execution"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentmodeltask "denova/internal/agents/modeltask"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/session"
	producttools "denova/internal/agents/tools"
	"denova/internal/agents/trajectory"
	appagentruntime "denova/internal/app/agentruntime"
	interactiveapp "denova/internal/app/interactive"
	reviewapp "denova/internal/app/review"
	appsettings "denova/internal/app/settings"
	apptask "denova/internal/app/task"
	"denova/internal/book"
	"denova/internal/interactive"
	projectdomain "denova/internal/project"

	"github.com/alfredxw/denova/agent"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

type (
	AgentRuntimeRecoveryRequest = appagentruntime.RecoveryRequest
	AgentRuntimeRecoveryResult  = appagentruntime.RecoveryResult
)

type InteractiveAgentActiveView struct {
	Task                  *apptask.Snapshot
	Info                  InteractiveTaskInfo
	Runtime               agentrun.RuntimeStatus
	RuntimeProjectionOK   bool
	PendingInterruptionID string
}

// InteractiveAgentActiveView binds reconnect metadata and runtime projection
// to one exact workspace/story/branch generation.
func (a *App) InteractiveAgentActiveView(ctx context.Context, storyID, branchID string) InteractiveAgentActiveView {
	if a == nil {
		return InteractiveAgentActiveView{}
	}
	storyID, branchID = strings.TrimSpace(storyID), strings.TrimSpace(branchID)
	ws, projectID, _, _ := a.workspaceRuntimeSnapshot()
	if ws == "" || storyID == "" {
		return InteractiveAgentActiveView{}
	}
	op, err := a.acquireWorkspaceOperation(ctx, ws, true)
	if err != nil {
		return InteractiveAgentActiveView{}
	}
	defer op.Release()

	a.mu.RLock()
	execRT, store := a.executionRuntime, a.interactive
	task, info := activeInteractiveTaskLocked(a, storyID, branchID)
	a.mu.RUnlock()
	projBranch := branchID
	if task != nil && strings.TrimSpace(info.BranchID) != "" {
		projBranch = info.BranchID
	}
	resolved, err := resolveInteractiveProjectionBranch(store, storyID, projBranch)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[agent-runtime-projection] resolve game binding failed workspace=%s story_id=%s branch_id=%s err=%v", ws, storyID, projBranch, err))
		resolved = ""
	}
	var runtimeSnap agentrun.RuntimeStatus
	projected, externalSelected := false, false
	if resolved != "" {
		if snap, found, err := store.BranchRuntimeConfig(storyID, resolved); err == nil && found {
			externalSelected = snap.Engine().Kind != config.RuntimeNative
		}
		if execRT != nil {
			opts := agentrun.Options{AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: projectID, Workspace: ws, StoryID: storyID, BranchID: resolved}
			if bound, err := a.agentSession(opts, execRT); err == nil {
				runtimeSnap, err = bound.Status(op.Context())
				projected = err == nil
			}
		}
	}
	pendingIntID := ""
	if resolved != "" && store != nil {
		pending, pendingErr := store.PendingTurnInterruption(storyID, resolved)
		if externalSelected && (task == nil || task.Finished()) {
			pending, pendingErr = interactiveapp.ExternalTurnInterruption(store, storyID, resolved)
		}
		if pendingErr != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[agent-runtime-projection] load paused game turn failed workspace=%s story_id=%s branch_id=%s err=%v", ws, storyID, resolved, pendingErr))
		} else if pending != nil {
			pendingIntID = strings.TrimSpace(pending.ID)
		}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	curTask, curInfo := activeInteractiveTaskLocked(a, storyID, branchID)
	if lifecycleWorkspaceKey(a.workspace) != lifecycleWorkspaceKey(ws) || a.executionRuntime != execRT || a.interactive != store || curTask != task || !sameInteractiveTaskInfo(curInfo, info) {
		return InteractiveAgentActiveView{}
	}
	var taskSnap *apptask.Snapshot
	if task != nil {
		snap := task.Snapshot()
		taskSnap = &snap
	}
	return InteractiveAgentActiveView{Task: taskSnap, Info: info, Runtime: runtimeSnap, RuntimeProjectionOK: projected, PendingInterruptionID: pendingIntID}
}

func sameInteractiveTaskInfo(l, r InteractiveTaskInfo) bool {
	return l.TaskID == r.TaskID && l.CommandID == r.CommandID && l.ProjectID == r.ProjectID &&
		l.Workspace == r.Workspace && l.StoryID == r.StoryID && l.BranchID == r.BranchID &&
		l.Message == r.Message && l.RegenerateFromTurnID == r.RegenerateFromTurnID && slices.Equal(l.Attachments, r.Attachments)
}

func activeInteractiveTaskLocked(a *App, storyID, branchID string) (*apptask.Task, InteractiveTaskInfo) {
	if a == nil || a.activeInteractiveRun == nil || a.activeInteractiveRun.task == nil {
		return nil, InteractiveTaskInfo{}
	}
	run := a.activeInteractiveRun
	if run.info.Workspace == "" || run.info.Workspace != a.workspace || (storyID != "" && run.info.StoryID != storyID) || (branchID != "" && run.info.BranchID != branchID) {
		return nil, InteractiveTaskInfo{}
	}
	return run.task, run.info
}

func resolveInteractiveProjectionBranch(store *interactive.Store, storyID, requested string) (string, error) {
	if store == nil {
		return "", ErrNoWorkspace
	}
	branches, err := store.Branches(storyID)
	if err != nil {
		return "", err
	}
	for _, b := range branches {
		if (requested != "" && b.ID == requested) || (requested == "" && b.Current) {
			return strings.TrimSpace(b.ID), nil
		}
	}
	if requested != "" {
		return "", errors.New("interactive story branch does not exist")
	}
	return "", errors.New("interactive story has no current branch")
}

func (a *App) agentSession(opts agentrun.Options, native *agentexecution.Runtime) (*agentruntime.Session, error) {
	if opts.AgentKind != agentrun.AgentKindInteractiveStory {
		a.mu.RLock()
		sessions := a.sessionStore
		a.mu.RUnlock()
		journal, err := sessions.Get(opts.SessionID)
		if err != nil {
			return nil, err
		}
		snap, _ := journal.RuntimeConfig()
		return a.AgentEngines().ConversationSession(native, opts, journal, snap.Engine())
	}
	state, selected, err := a.externalProductState(opts)
	if err != nil {
		return nil, err
	}
	if !selected {
		return agentruntime.NativeSession(native, opts), nil
	}
	return a.AgentEngines().ExternalSession(opts, state, nil)
}

func (a *App) externalProductState(opts agentrun.Options) (agentruntime.ProductState, bool, error) {
	a.mu.RLock()
	sessions, stories := a.sessionStore, a.interactive
	a.mu.RUnlock()
	if opts.AgentKind == agentrun.AgentKindInteractiveStory {
		snap, found, err := stories.BranchRuntimeConfig(opts.StoryID, opts.BranchID)
		if err != nil || !found || snap.Engine().Kind == config.RuntimeNative {
			return agentruntime.ProductState{}, false, err
		}
		state, err := agentruntime.GameState(opts, stories)
		return state, true, err
	}
	sess, err := sessions.Get(opts.SessionID)
	if err != nil {
		return agentruntime.ProductState{}, false, err
	}
	if snap, found := sess.RuntimeConfig(); !found || snap.Engine().Kind == config.RuntimeNative {
		return agentruntime.ProductState{}, false, nil
	}
	state, err := agentruntime.SessionState(opts, sess)
	return state, true, err
}

func (a *App) externalController(opts agentrun.Options) (*agentruntime.ExternalController, bool, error) {
	state, selected, err := a.externalProductState(opts)
	if err != nil || !selected {
		return nil, selected, err
	}
	control, err := a.AgentEngines().ExternalControl(opts, state)
	return control, true, err
}

func (a *App) AgentHostCapabilities(_ context.Context, cfg *config.Config, agentKind string) (agents.AgentHostCapabilities, error) {
	host := agents.AgentHostCapabilities{Interactive: true}
	if a != nil && a.platform != nil {
		var err error
		host.PluginTools, err = a.platform.HostAgentTools(cfg, agentKind)
		return host, err
	}
	return host, nil
}

func (a *App) agentsProjectAgentHostCapabilities(ctx context.Context, cfg *config.Config, agentKind string) (agents.AgentHostCapabilities, error) {
	host, err := a.AgentHostCapabilities(ctx, cfg, agentKind)
	if err != nil || a == nil {
		return host, err
	}
	adapter, err := trajectory.NewReadAdapter(trajectory.Catalog{
		Sources: func(ctx context.Context) ([]trajectory.Source, error) {
			sources, issues, err := a.globalTrajectorySources(ctx)
			for _, issue := range issues {
				slog.WarnContext(ctx, "[trajectory] skip unavailable Project source", "project_id", issue.ProjectID, "error", issue.Message)
			}
			return sources, err
		},
		Outcomes: a.trajectoryOutcomes,
		Limit:    100,
	})
	if err != nil {
		return agents.AgentHostCapabilities{}, err
	}
	binding, err := producttools.NewReadAdapterBinding(config.AgentToolTrajectory, adapter)
	if err != nil {
		return agents.AgentHostCapabilities{}, err
	}
	host.ReadAdapters = []producttools.ReadAdapterBinding{binding}
	return host, nil
}

func (a *App) prepareChildDefinition(ctx context.Context, req agentexecution.ChildDefinitionRequest) (agentexecution.ChildDefinition, error) {
	binding, err := agentrun.RuntimeBindingFromAgentSessionKey(req.Parent)
	if err != nil {
		return agentexecution.ChildDefinition{}, fmt.Errorf("decode delegated parent Session: %w", err)
	}
	var parentText string
	if req.HostData != nil {
		var env struct {
			Caller struct {
				Message string `json:"message"`
			} `json:"caller"`
		}
		_ = json.Unmarshal(req.HostData.Data, &env)
		parentText = env.Caller.Message
	}
	turn, err := agentlifecycle.DecodeTurnHostData(agent.Input{Text: parentText, HostData: req.HostData})
	if err != nil {
		return agentexecution.ChildDefinition{}, fmt.Errorf("decode delegated parent input: %w", err)
	}
	parentReq := turn.ChatRequest()
	finalize := func(def agent.Definition, defErr error) (agentexecution.ChildDefinition, error) {
		if defErr != nil {
			return agentexecution.ChildDefinition{}, defErr
		}
		if a == nil || a.projectRegistry == nil {
			return agentexecution.ChildDefinition{}, agentexecution.ErrCyclePreparationUnavailable
		}
		rec, err := a.projectRegistry.Get(binding.ProjectID)
		if err != nil {
			return agentexecution.ChildDefinition{}, err
		}
		layout, err := a.projectRegistry.EnsureStore(rec)
		if err != nil {
			return agentexecution.ChildDefinition{}, err
		}
		def.AttachmentRoot = layout.StoreRoot
		return agentexecution.ChildDefinition{Definition: def, Workspace: layout.ContentRoot}, nil
	}
	switch binding.AgentKind {
	case agentrun.AgentKindGeneral, agentrun.AgentKindIDE:
		return finalize(a.AgentChat().PrepareChildDefinition(ctx, binding, req.Child, parentReq))
	case agentrun.AgentKindInteractiveStory:
		cycle, err := a.prepareInteractiveAgentCycle(ctx, InteractiveAgentStartRequest{
			CommandID: parentReq.CommandID, StoryID: binding.StoryID, BranchID: binding.BranchID,
			Message: parentReq.Message, StyleScenes: parentReq.StyleScenes, Locale: parentReq.Locale, InputVisibility: parentReq.InputVisibility,
		})
		if err != nil {
			return agentexecution.ChildDefinition{}, err
		}
		if cycle.externalAssembly != nil {
			return agentexecution.ChildDefinition{}, fmt.Errorf("%w: external Game does not support Native delegation", agentexecution.ErrCyclePreparationUnavailable)
		}
		return finalize(agentdelegation.ChildDefinition(cycle.definition, req.Child))
	default:
		return agentexecution.ChildDefinition{}, fmt.Errorf("%w: Agent kind %q does not support delegation", agentexecution.ErrCyclePreparationUnavailable, binding.AgentKind)
	}
}

func (a *App) prepareInteractiveProfileCycle(ctx context.Context, req agentexecution.CycleRestoreRequest, binding agentrun.RuntimeBinding) (agentexecution.Cycle, error) {
	var target interactiveAgentCommandTarget
	if taskID := strings.TrimSpace(req.Options.TaskID); taskID != "" {
		var err error
		if target, err = a.activeAgentCommandTarget(binding.StoryID, binding.BranchID); err != nil {
			return agentexecution.Cycle{}, err
		}
		if target.task.ID() != taskID {
			return agentexecution.Cycle{}, ErrAgentContextChanged
		}
	}
	cycle, err := a.prepareInteractiveAgentCycle(ctx, InteractiveAgentStartRequest{
		CommandID: string(req.CommandID), StoryID: binding.StoryID, BranchID: binding.BranchID,
		Message: req.Request.Message, StyleScenes: req.Request.StyleScenes,
		Locale: req.Request.Locale, InputVisibility: req.Request.InputVisibility,
	})
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	if cycle.externalAssembly != nil || cycle.runtimeCfg.ProjectID != binding.ProjectID || cycle.storyID != binding.StoryID || cycle.branchID != binding.BranchID {
		return agentexecution.Cycle{}, fmt.Errorf("%w: prepared game runtime does not match durable binding", agentexecution.ErrCyclePreparationUnavailable)
	}
	if target.task != nil {
		cur, err := a.activeAgentCommandTarget(target.info.StoryID, target.info.BranchID)
		if err != nil {
			return agentexecution.Cycle{}, err
		}
		if cycle.executionRuntime != target.executionRuntime || cur.task != target.task || cur.executionRuntime != target.executionRuntime || cur.info.Workspace != target.info.Workspace {
			return agentexecution.Cycle{}, ErrAgentContextChanged
		}
	}
	cycle.bindCommit(req.Emit)
	return cycle.executionCycle(req.Options.TaskID), nil
}

type queuedExecutionProfile struct {
	id        agentexecution.ProfileID
	prepare   func(context.Context, agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error)
	canonical func(context.Context, agentexecution.CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error)
}

func (p queuedExecutionProfile) ID() agentexecution.ProfileID { return p.id }
func (p queuedExecutionProfile) PrepareCycle(ctx context.Context, req agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error) {
	return p.prepare(ctx, req)
}
func (p queuedExecutionProfile) CanonicalInput(ctx context.Context, req agentexecution.CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error) {
	return p.canonical(ctx, req)
}

func (a *App) executionProfiles() []agentexecution.Profile {
	chatPrepare := func(ctx context.Context, req agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error) {
		return a.AgentChat().PrepareCycle(ctx, req, req.Binding)
	}
	return []agentexecution.Profile{
		queuedExecutionProfile{agentexecution.ProfileWriting, chatPrepare, a.sessionCanonicalInput},
		queuedExecutionProfile{agentexecution.ProfileAgentChat, chatPrepare, a.sessionCanonicalInput},
		queuedExecutionProfile{agentexecution.ProfileGame, func(ctx context.Context, req agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error) {
			return a.prepareInteractiveProfileCycle(ctx, req, req.Binding)
		}, a.gameCanonicalInput},
		queuedExecutionProfile{agentexecution.ProfileImage, func(ctx context.Context, req agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error) {
			return a.Images().PrepareCycle(ctx, req, req.Binding)
		}, a.sessionCanonicalInput},
	}
}

func (a *App) sessionCanonicalInput(ctx context.Context, req agentexecution.CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error) {
	resolved := req.Request
	if len(resolved.CommentIDs) > 0 {
		ws, stateRoot := strings.TrimSpace(req.Binding.Workspace), ""
		var verSvc *book.VersionService
		if pid := strings.TrimSpace(req.Binding.ProjectID); pid != "" {
			_, layout, err := a.resolveProject(pid, true)
			if err != nil {
				return nil, err
			}
			ws, stateRoot = layout.ContentRoot, layout.StoreRoot
			if res, err := a.ProjectFiles().ProjectVersions(pid); err == nil {
				verSvc = res.VersionService
			}
		} else {
			var fallbackID string
			a.mu.RLock()
			if a.cfg != nil {
				stateRoot = a.cfg.ProjectStoreDir
				fallbackID = strings.TrimSpace(a.cfg.ProjectID)
			}
			a.mu.RUnlock()
			if fallbackID != "" {
				if res, err := a.ProjectFiles().ProjectVersions(fallbackID); err == nil {
					verSvc = res.VersionService
				}
			}
		}
		if err := reviewapp.Resolve(ctx, reviewapp.Runtime{
			Workspace: ws, StateRoot: stateRoot, SessionID: req.Binding.SessionID,
			BookService: book.NewService(ws), VersionService: verSvc,
		}, &resolved); err != nil {
			return nil, err
		}
	}
	req.Request = resolved
	return agentcanonical.CanonicalAdapterFuncs{
		CapabilityIdentity: req.Identity,
		MaterializeInputFn: func(ctx context.Context, input agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
			if req.Input.Text != agentchat.CallerView(req.Request).Message {
				return agentcanonical.CommitReceipt{}, errors.New("accepted Session input changed after admission")
			}
			intent, err := session.NewDomainCommitIntent(session.DomainCommitIdentity{
				CommandID: string(req.CommandID), OperationID: string(req.RunID), Cycle: req.Cycle,
			}, agentschema.UserMessageWithAttachments(req.Input.Text, req.Input.Attachments), session.MessageMetadata{
				AgentKind:      req.Options.AgentKind,
				UserReferences: slices.Clone(agentchat.UserMessageReferencesForRequest(req.Request)),
				DisplayContent: req.Request.DisplayMessage,
				ContextOnly:    req.Request.InputVisibility == agentrun.InputModelOnly,
			})
			if err != nil {
				return agentcanonical.CommitReceipt{}, err
			}
			intent.Checkpoint = input.Checkpoint
			receipt, err := a.commitSessionAcceptedInput(ctx, req.Binding, intent)
			if err != nil {
				return agentcanonical.CommitReceipt{}, err
			}
			if req.Options.InputCommitEffect != nil {
				if err := req.Options.InputCommitEffect.Apply(ctx, agentrun.InputCommitEffectRequest{
					CommandID: input.Identity.CommandID, OperationID: input.Identity.RunID, Cycle: input.Identity.Cycle, Hash: input.Hash,
				}); err != nil {
					return agentcanonical.CommitReceipt{}, fmt.Errorf("run Denova input-commit callback: %w", err)
				}
			}
			return agentcanonical.CommitReceipt{Revision: strconv.FormatUint(receipt.ContextRevision, 10)}, nil
		},
	}, nil
}

func (a *App) commitSessionAcceptedInput(ctx context.Context, binding agentrun.RuntimeBinding, intent session.DomainCommitIntent) (session.DomainCommitReceipt, error) {
	if a != nil {
		a.mu.RLock()
		pid, store := "", a.sessionStore
		if a.cfg != nil {
			pid = strings.TrimSpace(a.cfg.ProjectID)
		}
		a.mu.RUnlock()
		if store != nil && pid != "" && pid == strings.TrimSpace(binding.ProjectID) {
			sess, err := store.Get(binding.SessionID)
			if err != nil {
				return session.DomainCommitReceipt{}, err
			}
			return sess.CommitDomainMessageContext(ctx, intent)
		}
	}
	dir, err := a.sessionDirectoryForBinding(binding)
	if err != nil {
		return session.DomainCommitReceipt{}, err
	}
	return session.CommitStoredDomainMessage(ctx, dir, binding.SessionID, intent)
}

func (a *App) gameCanonicalInput(_ context.Context, req agentexecution.CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error) {
	_, layout, err := a.resolveProject(req.Binding.ProjectID, true)
	if err != nil {
		return nil, err
	}
	return agentcanonical.CanonicalAdapterFuncs{
		CapabilityIdentity: req.Identity,
		MaterializeInputFn: func(_ context.Context, input agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
			intent, err := interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{
				CommandID: string(req.CommandID), OperationID: string(req.RunID), Cycle: req.Cycle,
			}, req.Binding.BranchID, req.Input.Text)
			if err != nil {
				return agentcanonical.CommitReceipt{}, err
			}
			if intent, err = intent.WithAttachments(req.Input.Attachments); err != nil {
				return agentcanonical.CommitReceipt{}, err
			}
			if req.Request.InputVisibility == agentrun.InputModelOnly {
				if intent, err = intent.WithContextOnly(); err != nil {
					return agentcanonical.CommitReceipt{}, err
				}
			}
			intent.Checkpoint = input.Checkpoint
			receipt, err := interactive.NewStore(layout.ContentRoot).CommitPlayerInput(req.Binding.StoryID, intent)
			return agentcanonical.CommitReceipt{Revision: receipt.Revision}, err
		},
	}, nil
}

func (a *App) sessionDirectoryForBinding(binding agentrun.RuntimeBinding) (string, error) {
	if strings.TrimSpace(binding.SessionID) == "" {
		return "", errors.New("Session canonical input binding has no session id")
	}
	ws := strings.TrimSpace(binding.Workspace)
	if a != nil && a.projectRegistry != nil {
		if pid := strings.TrimSpace(binding.ProjectID); pid != "" {
			_, layout, err := a.projectRegistry.Resolve(pid, false)
			return layout.SessionsDir(), err
		}
		if ws != "" {
			if rec, found, err := a.projectRegistry.FindByPath(ws, true); err != nil {
				return "", err
			} else if found {
				layout, err := a.projectRegistry.EnsureStore(rec)
				return layout.SessionsDir(), err
			}
		}
	}
	if ws == "" {
		return "", errors.New("Session canonical input binding has no workspace")
	}
	return book.NewState(ws).SessionDir(), nil
}

func portableApprovalRules(records []projectdomain.Record, rules []config.AgentApprovalRule) ([]config.AgentApprovalRule, bool) {
	rules = config.NormalizeAgentApprovalRules(rules)
	if rules == nil {
		return nil, false
	}
	byID, managed := make(map[string]projectdomain.Record, len(records)), make([]projectdomain.Record, 0, len(records))
	for _, r := range records {
		byID[strings.TrimSpace(r.ID)] = r
		if r.Location.Kind == projectdomain.LocationManaged {
			managed = append(managed, r)
		}
	}
	out, changed := make([]config.AgentApprovalRule, 0, len(rules)), false
	for _, rule := range rules {
		orig := rule
		if rec, found := byID[rule.ProjectID]; found {
			if rec.Location.Kind == projectdomain.LocationManaged {
				rule.Workspace = ""
			} else if rec.Location.Kind == projectdomain.LocationExternal && rule.Workspace == "" {
				changed = true
				continue
			}
		} else if rule.ProjectID == "" && rule.Workspace != "" {
			if pid, found := managedProjectForApprovalPath(managed, rule.Workspace); found {
				rule.ProjectID, rule.Workspace = pid, ""
			}
		}
		changed = changed || rule != orig
		out = append(out, rule)
	}
	return out, changed
}

func managedProjectForApprovalPath(records []projectdomain.Record, ws string) (string, bool) {
	if ws = strings.TrimSpace(ws); ws == "" {
		return "", false
	}
	wsSlash, match := strings.TrimSuffix(strings.ReplaceAll(ws, `\`, "/"), "/"), ""
	for _, rec := range records {
		curSlash := strings.TrimSuffix(strings.ReplaceAll(rec.WorkspacePath, `\`, "/"), "/")
		locSlash := strings.Trim(strings.ReplaceAll(rec.Location.Path, `\`, "/"), "/")
		if (curSlash == "" || !strings.EqualFold(wsSlash, curSlash)) && (locSlash == "" || !strings.HasSuffix(strings.ToLower(wsSlash), "/"+strings.ToLower(locSlash))) {
			continue
		}
		if match != "" && match != rec.ID {
			return "", false
		}
		match = rec.ID
	}
	return match, match != ""
}

func canonicalApprovalRuleForPersistence(registry *projectdomain.Registry, rule config.AgentApprovalRule) config.AgentApprovalRule {
	if registry != nil && strings.TrimSpace(rule.ProjectID) != "" {
		if rec, err := registry.Get(rule.ProjectID); err == nil && rec.Location.Kind == projectdomain.LocationManaged {
			rule.Workspace = ""
		}
	}
	return rule
}

// InferNovelSplitRegex runs the model-only Tool Agent for novel import chapter splitting.
func (a *App) InferNovelSplitRegex(ctx context.Context, sample string) (string, error) {
	runtimeCfg, _ := a.configCopy()
	ws := a.Workspace()
	runtimeCfg.Workspace = ws
	if layered, err := config.LoadLayeredWithStartupConfigAt(runtimeCfg.DataDir(), ws, config.ProjectConfigPath(runtimeCfg.ProjectStoreDir)); err == nil {
		appsettings.ApplyLayered(&runtimeCfg, layered)
	} else {
		slog.ErrorContext(ctx, fmt.Sprintf("[tool-agent] Failed to load layered settings workspace=%s err=%v", ws, err))
	}
	regex, err := agentmodeltask.InferChapterSplitRegex(ctx, &runtimeCfg, sample)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[tool-agent] Novel import chapter regex inference failed workspace=%s err=%v", ws, err))
		a.persistAgentCall(config.AgentKindToolAgent, sample, "执行失败："+err.Error())
		return "", err
	}
	a.persistAgentCall(config.AgentKindToolAgent, sample, regex)
	return regex, nil
}

func (a *App) RecoverInteractiveAgent(ctx context.Context, req AgentRuntimeRecoveryRequest) (AgentRuntimeRecoveryResult, error) {
	if a == nil {
		return AgentRuntimeRecoveryResult{}, ErrNoWorkspace
	}
	req.StoryID, req.BranchID = strings.TrimSpace(req.StoryID), strings.TrimSpace(req.BranchID)
	if req.StoryID == "" {
		return AgentRuntimeRecoveryResult{}, fmt.Errorf("interactive story is required")
	}
	a.interactiveAdmission.Lock()
	defer a.interactiveAdmission.Unlock()
	ws, projectID, store, execRT := a.workspaceRuntimeSnapshot()
	a.mu.RLock()
	existing := a.activeInteractiveRun
	a.mu.RUnlock()
	if ws == "" || execRT == nil || store == nil {
		return AgentRuntimeRecoveryResult{}, ErrNoWorkspace
	}
	op, err := a.acquireWorkspaceOperation(ctx, ws, true)
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	defer op.Release()
	branchID, err := resolveInteractiveProjectionBranch(store, req.StoryID, req.BranchID)
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	if existing != nil && existing.task != nil && existing.info.Workspace == ws && existing.info.StoryID == req.StoryID && existing.info.BranchID == branchID {
		key := agentruntime.RecoveryActionKey(req.Action)
		if existing.recovery == nil {
			if receipt, ok := existing.recoveryActions[key]; ok {
				return AgentRuntimeRecoveryResult{Task: existing.task, Action: req.Action, Receipt: receipt}, nil
			}
		} else if current, err := appagentruntime.FinishedRecoveryActionStillCurrent(op.Context(), existing.task, existing.recovery, req.Action); err != nil {
			return AgentRuntimeRecoveryResult{}, err
		} else if !current {
			if receipt, ok := existing.recoveryActions[key]; ok {
				return AgentRuntimeRecoveryResult{Task: existing.task, Action: req.Action, Receipt: receipt}, nil
			}
			if existing.task.Finished() {
				return AgentRuntimeRecoveryResult{}, fmt.Errorf("%w: recovery display task is already settled", agentexecution.ErrRecoveryActionChanged)
			}
			receipt, err := existing.recovery.Resume(op.Context(), req.Action, existing.task.ID(), existing.task.Emit)
			if err != nil {
				return AgentRuntimeRecoveryResult{}, err
			}
			existing.recoveryActions[key] = receipt
			return AgentRuntimeRecoveryResult{Task: existing.task, Action: req.Action, Receipt: receipt}, nil
		}
	}
	if existing != nil && existing.task != nil && !existing.task.Finished() {
		return AgentRuntimeRecoveryResult{}, ErrAgentOperationActive
	}
	opts := agentrun.Options{AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: projectID, Workspace: ws, StoryID: req.StoryID, BranchID: branchID, Mode: "interactive"}
	if control, selected, err := a.externalController(opts); selected || err != nil {
		if err != nil {
			return AgentRuntimeRecoveryResult{}, err
		}
		return a.recoverExternal(op.Context(), control, opts, req.Action)
	}
	recovery, err := execRT.OpenRecoveryObservation(op.Context(), opts)
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	if err := agentruntime.ValidateRecoveryAction(recovery.InitialStatus(), req.Action); err != nil {
		recovery.Close()
		return AgentRuntimeRecoveryResult{}, err
	}
	display, err := recovery.DisplayMetadata(op.Context(), req.Action)
	if err != nil {
		recovery.Close()
		return AgentRuntimeRecoveryResult{}, err
	}
	info := InteractiveTaskInfo{
		CommandID: string(req.Action.CommandID), ProjectID: projectID, Workspace: ws, StoryID: req.StoryID, BranchID: branchID,
		Message: display.Message, RegenerateFromTurnID: display.RegenerateFromTurnID, Attachments: display.Attachments,
	}
	task, run, err := a.admitInteractiveTask(ctx, ws, func() error {
		if a.workspaceTransition || a.workspace != ws || a.interactive != store || a.executionRuntime != execRT {
			return ErrAgentContextChanged
		}
		if a.activeInteractiveRun != existing && a.interactiveRunActiveLocked() {
			return ErrAgentOperationActive
		}
		return nil
	}, func(task *apptask.Task) *interactiveTaskRun {
		info.TaskID = task.ID()
		return &interactiveTaskRun{task: task, info: info, recovery: recovery, recoveryActions: map[string]agentrun.CommandReceipt{}}
	})
	if err != nil {
		recovery.Close()
		return AgentRuntimeRecoveryResult{}, err
	}
	receipt, err := recovery.Resume(op.Context(), req.Action, task.ID(), task.Emit)
	if err == nil {
		run.recoveryActions[agentruntime.RecoveryActionKey(req.Action)] = receipt
		err = task.Start(func(taskCtx context.Context, task *apptask.Task, emit func(agentrun.Event)) {
			defer a.unregisterWorkspaceTask(task)
			defer recovery.Close()
			outcome := recovery.Wait(taskCtx, emit)
			slog.InfoContext(taskCtx, fmt.Sprintf("[agent-recovery] game task settled task_id=%s story_id=%s branch_id=%s action=%s command_id=%s operation_id=%s outcome=%s", task.ID(), req.StoryID, branchID, req.Action.Kind, req.Action.CommandID, req.Action.OperationID, outcome.Status))
		})
	}
	if err != nil {
		recovery.Close()
		rollbackInteractiveAttachTask(a, task, err)
		return AgentRuntimeRecoveryResult{}, err
	}
	return AgentRuntimeRecoveryResult{Task: task, Action: req.Action, Receipt: receipt}, nil
}

func (a *App) recoverExternal(ctx context.Context, control *agentruntime.ExternalController, opts agentrun.Options, action agentexecution.RuntimeRecoveryAction) (AgentRuntimeRecoveryResult, error) {
	input, err := control.RecoveryInput(ctx)
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	pending, err := interactiveapp.ExternalTurnInterruption(a.interactiveStore(), opts.StoryID, opts.BranchID)
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	resumeID := ""
	if pending != nil {
		resumeID = pending.ID
	}
	var cycle *interactiveAgentCycle
	if action.Kind == agentexecution.RuntimeRecoveryAbort {
		// Abort is bookkeeping; a disconnected model must not block settling.
		a.mu.RLock()
		cycle = &interactiveAgentCycle{store: a.interactive, workspace: a.workspace, storyID: opts.StoryID, branchID: opts.BranchID}
		a.mu.RUnlock()
	} else if cycle, err = a.prepareInteractiveAgentCycle(ctx, InteractiveAgentStartRequest{
		CommandID: input.Request.CommandID, ResumeInterruptionID: resumeID, StoryID: opts.StoryID, BranchID: opts.BranchID,
		Message: input.Request.Message, Locale: input.Request.Locale, StyleScenes: input.Request.StyleScenes,
		AttachedFiles: input.Request.AttachedFiles, InputVisibility: input.Request.InputVisibility, RegenerateFromTurnID: input.RegenerateFromTurnID,
	}); err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	task, runEntry, err := a.admitInteractiveTask(ctx, cycle.workspace, func() error {
		if a.workspaceTransition || a.workspace != cycle.workspace || a.interactive != cycle.store {
			return ErrAgentContextChanged
		}
		return nil
	}, func(task *apptask.Task) *interactiveTaskRun {
		return &interactiveTaskRun{
			task: task,
			info: InteractiveTaskInfo{
				TaskID: task.ID(), ProjectID: opts.ProjectID, Workspace: opts.Workspace,
				StoryID: opts.StoryID, BranchID: opts.BranchID, CommandID: input.Request.CommandID,
				Message: input.Request.Message, RegenerateFromTurnID: input.RegenerateFromTurnID, Attachments: input.Request.AttachedFiles,
			},
			recoveryActions: map[string]agentrun.CommandReceipt{},
		}
	})
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	run, err := control.Resume(ctx, action, a.externalGameFactory(cycle, task.ID()), task.Emit)
	if err != nil {
		rollbackInteractiveAttachTask(a, task, err)
		return AgentRuntimeRecoveryResult{}, err
	}
	if action.Kind == agentexecution.RuntimeRecoveryAbort {
		if settleErr := settleRecoveredAbortedGameInput(ctx, control, cycle.store, opts.StoryID, opts.BranchID, action); settleErr != nil {
			run.Wait(context.WithoutCancel(ctx))
			rollbackInteractiveAttachTask(a, task, settleErr)
			return AgentRuntimeRecoveryResult{}, settleErr
		}
	}
	a.mu.Lock()
	runEntry.recoveryActions[agentruntime.RecoveryActionKey(action)] = run.Receipt()
	a.mu.Unlock()
	if err := task.Start(func(ctx context.Context, task *apptask.Task, _ func(agentrun.Event)) {
		defer a.unregisterWorkspaceTask(task)
		run.Wait(ctx)
	}); err != nil {
		task.Abort()
		run.Wait(task.Context())
		rollbackInteractiveAttachTask(a, task, err)
		return AgentRuntimeRecoveryResult{}, err
	}
	return AgentRuntimeRecoveryResult{Task: task, Action: action, Receipt: run.Receipt()}, nil
}

func rollbackInteractiveAttachTask(a *App, task *apptask.Task, err error) {
	task.RejectStart(err)
	clearActiveInteractiveTask(a, task)
}

func clearActiveInteractiveTask(a *App, task *apptask.Task) {
	a.unregisterWorkspaceTask(task)
	a.mu.Lock()
	if a.activeInteractiveRun != nil && a.activeInteractiveRun.task == task {
		a.activeInteractiveRun = nil
	}
	a.mu.Unlock()
}
