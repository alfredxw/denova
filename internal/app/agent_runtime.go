package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	a.mu.RLock()
	workspace, projectID := strings.TrimSpace(a.workspace), ""
	if a.cfg != nil {
		projectID = strings.TrimSpace(a.cfg.ProjectID)
	}
	a.mu.RUnlock()
	if workspace == "" || storyID == "" {
		return InteractiveAgentActiveView{}
	}
	operation, err := a.acquireWorkspaceOperation(ctx, workspace, true)
	if err != nil {
		return InteractiveAgentActiveView{}
	}
	defer operation.Release()

	a.mu.RLock()
	executionRuntime, store := a.executionRuntime, a.interactive
	task, info := activeInteractiveTaskLocked(a, storyID, branchID)
	a.mu.RUnlock()
	projectionBranch := branchID
	if task != nil && strings.TrimSpace(info.BranchID) != "" {
		projectionBranch = info.BranchID
	}
	resolved, err := resolveInteractiveProjectionBranch(store, storyID, projectionBranch)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[agent-runtime-projection] resolve game binding failed workspace=%s story_id=%s branch_id=%s err=%v", workspace, storyID, projectionBranch, err))
		resolved = ""
	}
	var runtimeSnapshot agentrun.RuntimeStatus
	projected, externalSelected := false, false
	if resolved != "" {
		if snapshot, found, err := store.BranchRuntimeConfig(storyID, resolved); err == nil && found {
			externalSelected = snapshot.Engine().Kind != config.RuntimeNative
		}
	}
	if resolved != "" && executionRuntime != nil {
		options := agentrun.Options{
			AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: projectID,
			Workspace: workspace, StoryID: storyID, BranchID: resolved,
		}
		if bound, err := a.agentSession(options, executionRuntime); err == nil {
			runtimeSnapshot, err = bound.Status(operation.Context())
			projected = err == nil
		}
	}
	pendingInterruptionID := ""
	if resolved != "" && store != nil {
		pending, pendingErr := store.PendingTurnInterruption(storyID, resolved)
		if externalSelected && (task == nil || task.Finished()) {
			pending, pendingErr = interactiveapp.ExternalTurnInterruption(store, storyID, resolved)
		}
		if pendingErr != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[agent-runtime-projection] load paused game turn failed workspace=%s story_id=%s branch_id=%s err=%v", workspace, storyID, resolved, pendingErr))
		} else if pending != nil {
			pendingInterruptionID = strings.TrimSpace(pending.ID)
		}
	}

	a.mu.RLock()
	currentTask, currentInfo := activeInteractiveTaskLocked(a, storyID, branchID)
	if lifecycleWorkspaceKey(a.workspace) != lifecycleWorkspaceKey(workspace) || a.executionRuntime != executionRuntime || a.interactive != store || currentTask != task || !sameInteractiveTaskInfo(currentInfo, info) {
		a.mu.RUnlock()
		return InteractiveAgentActiveView{}
	}
	var taskSnapshot *apptask.Snapshot
	if task != nil {
		snapshot := task.Snapshot()
		taskSnapshot = &snapshot
	}
	a.mu.RUnlock()
	return InteractiveAgentActiveView{
		Task: taskSnapshot, Info: info, Runtime: runtimeSnapshot, RuntimeProjectionOK: projected,
		PendingInterruptionID: pendingInterruptionID,
	}
}

func sameInteractiveTaskInfo(left, right InteractiveTaskInfo) bool {
	if left.TaskID != right.TaskID || left.CommandID != right.CommandID || left.ProjectID != right.ProjectID || left.Workspace != right.Workspace ||
		left.StoryID != right.StoryID || left.BranchID != right.BranchID || left.Message != right.Message ||
		left.RegenerateFromTurnID != right.RegenerateFromTurnID || len(left.Attachments) != len(right.Attachments) {
		return false
	}
	for index := range left.Attachments {
		if left.Attachments[index] != right.Attachments[index] {
			return false
		}
	}
	return true
}

func (a *App) InteractiveAgentRuntimeProjection(ctx context.Context, storyID, branchID string) (agentrun.RuntimeStatus, bool) {
	view := a.InteractiveAgentActiveView(ctx, storyID, branchID)
	return view.Runtime, view.RuntimeProjectionOK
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

func resolveInteractiveProjectionBranch(store *interactive.Store, storyID, requestedBranch string) (string, error) {
	if store == nil {
		return "", ErrNoWorkspace
	}
	branches, err := store.Branches(storyID)
	if err != nil {
		return "", err
	}
	for _, branch := range branches {
		if (requestedBranch != "" && branch.ID == requestedBranch) || (requestedBranch == "" && branch.Current) {
			return strings.TrimSpace(branch.ID), nil
		}
	}
	if requestedBranch != "" {
		return "", errors.New("interactive story branch does not exist")
	}
	return "", errors.New("interactive story has no current branch")
}

func projectAgentRuntime(ctx context.Context, executionRuntime *agentexecution.Runtime, options agentrun.Options) (agentrun.RuntimeStatus, bool) {
	return appagentruntime.RuntimeProjection(ctx, executionRuntime, options)
}

func (a *App) agentSession(options agentrun.Options, native *agentexecution.Runtime) (*agentruntime.Session, error) {
	if options.AgentKind != agentrun.AgentKindInteractiveStory {
		a.mu.RLock()
		sessions := a.sessionStore
		a.mu.RUnlock()
		journal, err := sessions.Get(options.SessionID)
		if err != nil {
			return nil, err
		}
		snapshot, _ := journal.RuntimeConfig()
		return a.AgentEngines().ConversationSession(native, options, journal, snapshot.Engine())
	}
	state, selected, err := a.externalProductState(options)
	if err != nil {
		return nil, err
	}
	if !selected {
		return agentruntime.NativeSession(native, options), nil
	}
	return a.AgentEngines().ExternalSession(options, state, nil)
}

func (a *App) externalProductState(options agentrun.Options) (agentruntime.ProductState, bool, error) {
	a.mu.RLock()
	sessions, stories := a.sessionStore, a.interactive
	a.mu.RUnlock()
	if options.AgentKind == agentrun.AgentKindInteractiveStory {
		snapshot, found, err := stories.BranchRuntimeConfig(options.StoryID, options.BranchID)
		if err != nil || !found || snapshot.Engine().Kind == config.RuntimeNative {
			return agentruntime.ProductState{}, false, err
		}
		state, err := agentruntime.GameState(options, stories)
		return state, true, err
	}
	sess, err := sessions.Get(options.SessionID)
	if err != nil {
		return agentruntime.ProductState{}, false, err
	}
	snapshot, found := sess.RuntimeConfig()
	if !found || snapshot.Engine().Kind == config.RuntimeNative {
		return agentruntime.ProductState{}, false, nil
	}
	state, err := agentruntime.SessionState(options, sess)
	return state, true, err
}

func (a *App) externalController(options agentrun.Options) (*agentruntime.ExternalController, bool, error) {
	state, selected, err := a.externalProductState(options)
	if err != nil || !selected {
		return nil, selected, err
	}
	control, err := a.AgentEngines().ExternalControl(options, state)
	return control, true, err
}

func (a *App) AgentHostCapabilities(_ context.Context, cfg *config.Config, agentKind string) (agents.AgentHostCapabilities, error) {
	host := agents.AgentHostCapabilities{Interactive: true}
	if a != nil && a.platform != nil {
		var err error
		if host.PluginTools, err = a.platform.HostAgentTools(cfg, agentKind); err != nil {
			return host, err
		}
	}
	return host, nil
}

func (a *App) AgentsProjectAgentHostCapabilities(ctx context.Context, cfg *config.Config, agentKind string) (agents.AgentHostCapabilities, error) {
	host, err := a.AgentHostCapabilities(ctx, cfg, agentKind)
	if err != nil || a == nil {
		return host, err
	}
	adapter, err := trajectory.NewReadAdapter(trajectory.Catalog{
		Sources: func(ctx context.Context) ([]trajectory.Source, error) {
			sources, issues, sourceErr := a.globalTrajectorySources(ctx)
			for _, issue := range issues {
				slog.WarnContext(ctx, "[trajectory] skip unavailable Project source", "project_id", issue.ProjectID, "error", issue.Message)
			}
			return sources, sourceErr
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

func (a *App) prepareChildDefinition(ctx context.Context, request agentexecution.ChildDefinitionRequest) (agentexecution.ChildDefinition, error) {
	binding, err := agentrun.RuntimeBindingFromAgentSessionKey(request.Parent)
	if err != nil {
		return agentexecution.ChildDefinition{}, fmt.Errorf("decode delegated parent Session: %w", err)
	}
	var parentText string
	if request.HostData != nil {
		var envelope struct {
			Caller struct {
				Message string `json:"message"`
			} `json:"caller"`
		}
		_ = json.Unmarshal(request.HostData.Data, &envelope)
		parentText = envelope.Caller.Message
	}
	turn, err := agentlifecycle.DecodeTurnHostData(agent.Input{Text: parentText, HostData: request.HostData})
	if err != nil {
		return agentexecution.ChildDefinition{}, fmt.Errorf("decode delegated parent input: %w", err)
	}
	parentRequest := turn.ChatRequest()
	finalize := func(definition agent.Definition, definitionErr error) (agentexecution.ChildDefinition, error) {
		if definitionErr != nil {
			return agentexecution.ChildDefinition{}, definitionErr
		}
		if a == nil || a.projectRegistry == nil {
			return agentexecution.ChildDefinition{}, agentexecution.ErrCyclePreparationUnavailable
		}
		record, err := a.projectRegistry.Get(binding.ProjectID)
		if err != nil {
			return agentexecution.ChildDefinition{}, err
		}
		layout, err := a.projectRegistry.EnsureStore(record)
		if err != nil {
			return agentexecution.ChildDefinition{}, err
		}
		definition.AttachmentRoot = layout.StoreRoot
		return agentexecution.ChildDefinition{Definition: definition, Workspace: layout.ContentRoot}, nil
	}
	switch binding.AgentKind {
	case agentrun.AgentKindGeneral, agentrun.AgentKindIDE:
		return finalize(a.AgentChat().PrepareChildDefinition(ctx, binding, request.Child, parentRequest))
	case agentrun.AgentKindInteractiveStory:
		cycle, err := a.prepareInteractiveAgentCycle(ctx, interactiveAgentCycleRequest{
			CommandID: parentRequest.CommandID, StoryID: binding.StoryID, BranchID: binding.BranchID,
			Message: parentRequest.Message, StyleScenes: parentRequest.StyleScenes, Locale: parentRequest.Locale,
			InputVisibility: parentRequest.InputVisibility,
		})
		if err != nil {
			return agentexecution.ChildDefinition{}, err
		}
		if cycle.externalAssembly != nil {
			return agentexecution.ChildDefinition{}, fmt.Errorf("%w: external Game does not support Native delegation", agentexecution.ErrCyclePreparationUnavailable)
		}
		return finalize(agentdelegation.ChildDefinition(cycle.definition, request.Child))
	default:
		return agentexecution.ChildDefinition{}, fmt.Errorf("%w: Agent kind %q does not support delegation", agentexecution.ErrCyclePreparationUnavailable, binding.AgentKind)
	}
}

func (a *App) prepareInteractiveProfileCycle(ctx context.Context, request agentexecution.CycleRestoreRequest, binding agentrun.RuntimeBinding) (agentexecution.Cycle, error) {
	var target interactiveAgentCommandTarget
	if strings.TrimSpace(request.Options.TaskID) != "" {
		var err error
		if target, err = a.activeAgentCommandTarget(binding.StoryID, binding.BranchID); err != nil {
			return agentexecution.Cycle{}, err
		}
		if target.task.ID() != strings.TrimSpace(request.Options.TaskID) {
			return agentexecution.Cycle{}, ErrAgentContextChanged
		}
	}
	cycle, err := a.prepareInteractiveAgentCycle(ctx, interactiveAgentCycleRequest{
		CommandID: string(request.CommandID), StoryID: binding.StoryID, BranchID: binding.BranchID,
		Message: request.Request.Message, StyleScenes: request.Request.StyleScenes,
		Locale: request.Request.Locale, InputVisibility: request.Request.InputVisibility,
	})
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	if cycle.externalAssembly != nil || cycle.runtimeCfg.ProjectID != binding.ProjectID || cycle.storyID != binding.StoryID || cycle.branchID != binding.BranchID {
		return agentexecution.Cycle{}, fmt.Errorf("%w: prepared game runtime does not match durable binding", agentexecution.ErrCyclePreparationUnavailable)
	}
	if target.task != nil {
		if cycle.executionRuntime != target.executionRuntime {
			return agentexecution.Cycle{}, ErrAgentContextChanged
		}
		if err := a.confirmActiveAgentCommandTarget(target); err != nil {
			return agentexecution.Cycle{}, err
		}
	}
	cycle.bindCommit(request.Emit)
	return agentexecution.Cycle{
		Definition: cycle.definition, Conversation: cycle.conversation, BookService: cycle.bookService,
		Request: cycle.request, Options: cycle.options(request.Options.TaskID),
	}, nil
}

type queuedExecutionProfile struct {
	id        agentexecution.ProfileID
	prepare   func(context.Context, agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error)
	canonical func(context.Context, agentexecution.CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error)
}

func (p queuedExecutionProfile) ID() agentexecution.ProfileID { return p.id }
func (p queuedExecutionProfile) PrepareCycle(ctx context.Context, req agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error) {
	if p.prepare == nil {
		return agentexecution.Cycle{}, fmt.Errorf("%w: profile %q cannot prepare a cycle", agentexecution.ErrProfileInvalid, p.id)
	}
	return p.prepare(ctx, req)
}
func (p queuedExecutionProfile) CanonicalInput(ctx context.Context, req agentexecution.CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error) {
	if p.canonical == nil {
		return nil, fmt.Errorf("%w: profile %q has no canonical input boundary", agentexecution.ErrProfileInvalid, p.id)
	}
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

func (a *App) sessionCanonicalInput(ctx context.Context, request agentexecution.CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error) {
	resolved := request.Request
	if len(resolved.CommentIDs) > 0 {
		workspace, stateRoot := strings.TrimSpace(request.Binding.Workspace), ""
		var versionSvc *book.VersionService
		if projectID := strings.TrimSpace(request.Binding.ProjectID); projectID != "" {
			_, layout, err := a.resolveProject(projectID, true)
			if err != nil {
				return nil, err
			}
			workspace, stateRoot = layout.ContentRoot, layout.StoreRoot
			if res, vErr := a.ProjectFiles().ProjectVersions(projectID); vErr == nil {
				versionSvc = res.VersionService
			}
		} else {
			a.mu.RLock()
			if a.cfg != nil {
				stateRoot = a.cfg.ProjectStoreDir
			}
			versionSvc = a.versionService
			a.mu.RUnlock()
		}
		if err := reviewapp.Resolve(ctx, reviewapp.Runtime{
			Workspace: workspace, StateRoot: stateRoot, SessionID: request.Binding.SessionID,
			BookService: book.NewService(workspace), VersionService: versionSvc,
		}, &resolved); err != nil {
			return nil, err
		}
	}
	request.Request = resolved
	return agentcanonical.CanonicalAdapterFuncs{
		CapabilityIdentity: request.Identity,
		MaterializeInputFn: func(ctx context.Context, input agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
			if request.Input.Text != agentchat.CallerView(request.Request).Message {
				return agentcanonical.CommitReceipt{}, errors.New("accepted Session input changed after admission")
			}
			intent, err := session.NewDomainCommitIntent(session.DomainCommitIdentity{
				CommandID: string(request.CommandID), OperationID: string(request.RunID), Cycle: request.Cycle,
			}, agentschema.UserMessageWithAttachments(request.Input.Text, request.Input.Attachments), session.MessageMetadata{
				AgentKind:      request.Options.AgentKind,
				UserReferences: append([]AgentSessionUserMessageReference(nil), agentchat.UserMessageReferencesForRequest(request.Request)...),
				DisplayContent: request.Request.DisplayMessage,
				ContextOnly:    request.Request.InputVisibility == agentrun.InputModelOnly,
			})
			if err != nil {
				return agentcanonical.CommitReceipt{}, err
			}
			intent.Checkpoint = input.Checkpoint
			receipt, err := a.commitSessionAcceptedInput(ctx, request.Binding, intent)
			if err != nil {
				return agentcanonical.CommitReceipt{}, err
			}
			if request.Options.InputCommitEffect != nil {
				if err := request.Options.InputCommitEffect.Apply(ctx, agentrun.InputCommitEffectRequest{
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
		projectID, store := "", a.sessionStore
		if a.cfg != nil {
			projectID = strings.TrimSpace(a.cfg.ProjectID)
		}
		a.mu.RUnlock()
		if store != nil && projectID != "" && projectID == strings.TrimSpace(binding.ProjectID) {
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

func (a *App) gameCanonicalInput(_ context.Context, request agentexecution.CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error) {
	_, layout, err := a.resolveProject(request.Binding.ProjectID, true)
	if err != nil {
		return nil, err
	}
	return agentcanonical.CanonicalAdapterFuncs{
		CapabilityIdentity: request.Identity,
		MaterializeInputFn: func(_ context.Context, input agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
			intent, err := interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{
				CommandID: string(request.CommandID), OperationID: string(request.RunID), Cycle: request.Cycle,
			}, request.Binding.BranchID, request.Input.Text)
			if err != nil {
				return agentcanonical.CommitReceipt{}, err
			}
			if intent, err = intent.WithAttachments(request.Input.Attachments); err != nil {
				return agentcanonical.CommitReceipt{}, err
			}
			if request.Request.InputVisibility == agentrun.InputModelOnly {
				if intent, err = intent.WithContextOnly(); err != nil {
					return agentcanonical.CommitReceipt{}, err
				}
			}
			intent.Checkpoint = input.Checkpoint
			receipt, err := interactive.NewStore(layout.ContentRoot).CommitPlayerInput(request.Binding.StoryID, intent)
			if err != nil {
				return agentcanonical.CommitReceipt{}, err
			}
			return agentcanonical.CommitReceipt{Revision: receipt.Revision}, nil
		},
	}, nil
}

func (a *App) sessionDirectoryForBinding(binding agentrun.RuntimeBinding) (string, error) {
	if strings.TrimSpace(binding.SessionID) == "" {
		return "", errors.New("Session canonical input binding has no session id")
	}
	if a != nil && a.projectRegistry != nil {
		if projectID := strings.TrimSpace(binding.ProjectID); projectID != "" {
			record, err := a.projectRegistry.Get(projectID)
			if err != nil {
				return "", err
			}
			layout, err := a.projectRegistry.EnsureStore(record)
			if err != nil {
				return "", err
			}
			return layout.SessionsDir(), nil
		}
		if workspace := strings.TrimSpace(binding.Workspace); workspace != "" {
			record, found, err := a.projectRegistry.FindByPath(workspace, true)
			if err != nil {
				return "", err
			}
			if found {
				layout, err := a.projectRegistry.EnsureStore(record)
				if err != nil {
					return "", err
				}
				return layout.SessionsDir(), nil
			}
		}
	}
	workspace := strings.TrimSpace(binding.Workspace)
	if workspace == "" {
		return "", errors.New("Session canonical input binding has no workspace")
	}
	return book.NewState(workspace).SessionDir(), nil
}

func portableApprovalRules(records []projectdomain.Record, rules []config.AgentApprovalRule) ([]config.AgentApprovalRule, bool) {
	rules = config.NormalizeAgentApprovalRules(rules)
	if rules == nil {
		return nil, false
	}
	byID, managed := make(map[string]projectdomain.Record, len(records)), make([]projectdomain.Record, 0, len(records))
	for _, record := range records {
		byID[strings.TrimSpace(record.ID)] = record
		if record.Location.Kind == projectdomain.LocationManaged {
			managed = append(managed, record)
		}
	}
	result, changed := make([]config.AgentApprovalRule, 0, len(rules)), false
	for _, rule := range rules {
		original := rule
		if record, found := byID[rule.ProjectID]; found {
			switch record.Location.Kind {
			case projectdomain.LocationManaged:
				rule.Workspace = ""
			case projectdomain.LocationExternal:
				if rule.Workspace == "" {
					changed = true
					continue
				}
			}
		} else if rule.ProjectID == "" && rule.Workspace != "" {
			if projectID, found := managedProjectForApprovalPath(managed, rule.Workspace); found {
				rule.ProjectID, rule.Workspace = projectID, ""
			}
		}
		if rule != original {
			changed = true
		}
		result = append(result, rule)
	}
	return result, changed
}

func managedProjectForApprovalPath(records []projectdomain.Record, workspace string) (string, bool) {
	if workspace = strings.TrimSpace(workspace); workspace == "" {
		return "", false
	}
	workspaceSlash, match := strings.TrimSuffix(strings.ReplaceAll(workspace, `\`, "/"), "/"), ""
	for _, record := range records {
		currentSlash := strings.TrimSuffix(strings.ReplaceAll(record.WorkspacePath, `\`, "/"), "/")
		locationSlash := strings.Trim(strings.ReplaceAll(record.Location.Path, `\`, "/"), "/")
		exact := currentSlash != "" && strings.EqualFold(workspaceSlash, currentSlash)
		movedRoot := locationSlash != "" && strings.HasSuffix(strings.ToLower(workspaceSlash), "/"+strings.ToLower(locationSlash))
		if !exact && !movedRoot {
			continue
		}
		if match != "" && match != record.ID {
			return "", false
		}
		match = record.ID
	}
	return match, match != ""
}

func canonicalApprovalRuleForPersistence(registry *projectdomain.Registry, rule config.AgentApprovalRule) config.AgentApprovalRule {
	if registry == nil || strings.TrimSpace(rule.ProjectID) == "" {
		return rule
	}
	if record, err := registry.Get(rule.ProjectID); err == nil && record.Location.Kind == projectdomain.LocationManaged {
		rule.Workspace = ""
	}
	return rule
}

// InferNovelSplitRegex runs the model-only Tool Agent for novel import chapter splitting.
func (a *App) InferNovelSplitRegex(ctx context.Context, sample string) (string, error) {
	a.mu.RLock()
	var runtimeCfg config.Config
	if a.cfg != nil {
		runtimeCfg = *a.cfg
	}
	workspace := a.workspace
	a.mu.RUnlock()
	runtimeCfg.Workspace = workspace
	if layered, err := config.LoadLayeredWithStartupConfigAt(runtimeCfg.DataDir(), workspace, config.ProjectConfigPath(runtimeCfg.ProjectStoreDir)); err == nil {
		appsettings.ApplyLayered(&runtimeCfg, layered)
	} else {
		slog.ErrorContext(ctx, fmt.Sprintf("[tool-agent] Failed to load layered settings workspace=%s err=%v", workspace, err))
	}
	regex, err := agentmodeltask.InferChapterSplitRegex(ctx, &runtimeCfg, sample)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[tool-agent] Novel import chapter regex inference failed workspace=%s err=%v", workspace, err))
		a.persistAgentCall(config.AgentKindToolAgent, sample, "执行失败："+err.Error())
		return "", err
	}
	a.persistAgentCall(config.AgentKindToolAgent, sample, regex)
	return regex, nil
}
