// Package conversationapp owns the shared project conversation runtime policy
// used by foreground Writing and independent AgentChat sessions.
package conversationapp

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"denova/config"
	"denova/internal/agents"
	agentchat "denova/internal/agents/chat"
	agentcompaction "denova/internal/agents/context/compaction"
	agentstructural "denova/internal/agents/context/structural"
	agentconversation "denova/internal/agents/conversation"
	"denova/internal/agents/conversationconfig"
	agentexecution "denova/internal/agents/execution"
	"denova/internal/agents/prompts"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/runtime/external"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"
	novaskills "denova/internal/agents/skills"
	"denova/internal/agents/toolruntime"
	appagentruntime "denova/internal/app/agentruntime"
	interactiveapp "denova/internal/app/interactive"
	reviewapp "denova/internal/app/review"
	appsettings "denova/internal/app/settings"
	"denova/internal/book"
	booklore "denova/internal/book/lore"
	imagepreset "denova/internal/image/preset"
	projectdomain "denova/internal/project"
	"denova/internal/style"

	"github.com/alfredxw/denova/agent"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

// Runtime is an immutable project adapter snapshot.
type Runtime struct {
	PageInstructions func(context.Context, string, string, string) (string, error)
	ProjectID        string
	ProjectType      projectdomain.Type
	ProjectStore     string
	AgentKind        string
	Session          *session.Session
	State            *book.State
	BookService      *book.Service
	ExecutionRuntime *agentexecution.Runtime
	Workspace        string
	VersionService   *book.VersionService
	Config           config.Config
	IDETeller        prompts.IDEStoryTeller
}

// InspectedTurn is the read-only prospective provider request and prompt composition.
type InspectedTurn struct {
	Inspection  agent.Inspection
	Composition prompts.SystemPromptComposition
}

func InspectPrepared(ctx context.Context, runtime Runtime, request agentchat.ChatRequest, options agentrun.Options) (InspectedTurn, error) {
	if runtime.ExecutionRuntime == nil {
		return InspectedTurn{}, fmt.Errorf("conversation Agent runtime is unavailable")
	}
	built, err := appagentruntime.BuildConversationAgent(ctx, &runtime.Config, runtime.State, runtime.IDETeller, runtime.AgentKind, agents.AgentHostCapabilities{Interactive: true})
	if err != nil {
		return InspectedTurn{}, err
	}
	options.IdleTimeout, options.ToolResultMaxBytes, options.SystemPromptLog = appagentruntime.IdleTimeout(runtime.Config), appagentruntime.ToolResultMaxBytes(runtime.Config), built.Composition
	inspection, err := runtime.ExecutionRuntime.Inspect(ctx, agentexecution.Cycle{
		Definition: built.Definition, Conversation: ProjectConversation(runtime, request),
		BookService: runtime.BookService, Request: request, Options: options,
	})
	return InspectedTurn{Inspection: inspection, Composition: built.Composition}, err
}

func Prepare(ctx context.Context, runtime Runtime, request agentchat.ChatRequest) (Runtime, agentchat.ChatRequest, error) {
	if page := request.PageContext; page != nil {
		if page.PluginID == "" || page.PageID == "" || len(page.Data) > 32<<10 || !json.Valid(page.Data) || runtime.PageInstructions == nil {
			return Runtime{}, request, fmt.Errorf("invalid plugin page context")
		}
		var err error
		if request.PageInstructions, err = runtime.PageInstructions(ctx, runtime.ProjectID, page.PluginID, page.PageID); err != nil {
			return Runtime{}, request, err
		}
		request.WritingSkill = ""
	}
	switch runtime.ProjectType {
	case projectdomain.TypeGeneral, projectdomain.TypeAgents, projectdomain.TypeBook:
	default:
		return Runtime{}, request, fmt.Errorf("unsupported project type %q", runtime.ProjectType)
	}
	dataDir := runtime.Config.DataDir()
	isBook := runtime.ProjectType == projectdomain.TypeBook
	if !isBook {
		if err := ctx.Err(); err != nil {
			return Runtime{}, request, err
		}
		runtime.Config.Workspace, runtime.Config.ProjectID, runtime.Config.ProjectStoreDir = runtime.Workspace, runtime.ProjectID, runtime.ProjectStore
	} else {
		runtime.Config.Workspace = runtime.Workspace
		runtime.IDETeller = appagentruntime.WritingTellerForConfig(&runtime.Config)
	}
	storeDir := runtime.ProjectStore
	if isBook {
		storeDir = runtime.Config.ProjectStoreDir
	}
	layered, loadErr := config.LoadLayeredWithStartupConfigAt(dataDir, runtime.Workspace, config.ProjectConfigPath(storeDir))
	if loadErr != nil && !isBook {
		return Runtime{}, request, fmt.Errorf("load General Agent project settings: %w", loadErr)
	}
	if loadErr == nil {
		appsettings.ApplyLayered(&runtime.Config, layered)
	} else {
		slog.ErrorContext(ctx, fmt.Sprintf("[agent-task] load layered settings failed workspace=%s err=%v", runtime.Workspace, loadErr))
	}
	if !isBook {
		runtime.Config.Workspace, runtime.Config.ProjectID, runtime.Config.ProjectStoreDir = runtime.Workspace, runtime.ProjectID, runtime.ProjectStore
	}
	appsettings.ApplyLocale(&runtime.Config, request.Locale)
	if isBook {
		if loadErr == nil {
			runtime.Config.IDEStoryTellerID = cmp.Or(strings.TrimSpace(request.TellerID), layered.Effective.IDEStoryTellerID, style.DefaultID)
			teller := interactiveapp.LoadWritingTeller(dataDir, runtime.Config.IDEStoryTellerID)
			runtime.Config.IDEStoryTellerID = cmp.Or(teller.ID, runtime.Config.IDEStoryTellerID)
			request.TellerID = runtime.Config.IDEStoryTellerID
			slog.InfoContext(ctx, fmt.Sprintf("[agent-task] load ide narrative style id=%s workspace=%s", runtime.Config.IDEStoryTellerID, runtime.Workspace))
			if len(teller.StyleRefs) > 0 || len(teller.StyleRules) > 0 {
				request.StyleRules = appagentruntime.StyleRules(dataDir, teller.StyleRefs, teller.StyleRules)
				slog.InfoContext(ctx, fmt.Sprintf("[agent-task] inject teller style rules teller_id=%s scenes=%q count=%d rules=%q", teller.ID, request.StyleScenes, len(request.StyleRules), appagentruntime.StyleRuleNames(request.StyleRules)))
			}
			runtime.IDETeller = appagentruntime.WritingTeller(teller, request.StyleRules)
		}
		if request.PageContext == nil {
			applyImagePresetPolicy(&runtime, &request)
			if err := ApplyWritingSkillPolicy(ctx, &runtime, &request); err != nil {
				return Runtime{}, request, err
			}
		}
	}
	if err := reviewapp.Resolve(ctx, ReviewRuntime(runtime), &request); err != nil {
		return Runtime{}, request, err
	}
	if isBook {
		if _, err := booklore.NewStore(runtime.Workspace).ProgressiveContextMarkdown(); err != nil {
			return Runtime{}, request, fmt.Errorf("prepare lore index context: %w", err)
		}
	}
	if _, err := agentconversation.ApplySession(runtime.Session, &runtime.Config, runtime.AgentKind); err != nil {
		return Runtime{}, request, err
	}
	return runtime, request, nil
}

func ProjectConversation(runtime Runtime, request agentchat.ChatRequest) *agentconversation.SessionConversation {
	if runtime.AgentKind == agentrun.AgentKindGeneral {
		return agentconversation.NewSessionConversationForAgent(runtime.Session, &runtime.Config, runtime.AgentKind).
			WithInputVisibility(request.InputVisibility).WithInputDisplayContent(request.DisplayMessage)
	}
	rc := prompts.IDEWorkspaceRuntimeContextsForContext(runtime.State, request.IDEContext)
	return agentconversation.NewSessionConversationForAgentWithRuntimeContexts(
		runtime.Session, &runtime.Config, config.AgentKindIDE, rc.StableTitle, rc.Stable, rc.DynamicTitle, rc.Dynamic,
	).WithInputVisibility(request.InputVisibility).WithInputDisplayContent(request.DisplayMessage)
}

func BindReviewFeedback(options agentrun.Options, runtime Runtime, request agentchat.ChatRequest) agentrun.Options {
	return reviewapp.BindInputCommit(options, ReviewRuntime(runtime), request)
}

func ReviewRuntime(runtime Runtime) reviewapp.Runtime {
	sessionID := ""
	if runtime.Session != nil {
		sessionID = runtime.Session.ID
	}
	return reviewapp.Runtime{
		Workspace: runtime.Workspace, StateRoot: runtime.ProjectStore, SessionID: sessionID,
		BookService: runtime.BookService, VersionService: runtime.VersionService,
	}
}

func applyImagePresetPolicy(runtime *Runtime, request *agentchat.ChatRequest) {
	if runtime == nil || request == nil {
		return
	}
	presetID := cmp.Or(imagepreset.NormalizeID(request.ImagePresetID), imagepreset.NormalizeID(runtime.Config.IDEImagePresetID), imagepreset.DefaultID)
	request.ImagePresetID = presetID
	preset := imagepreset.DefaultPreset()
	if strings.TrimSpace(runtime.Config.DataDir()) != "" {
		if loaded, err := imagepreset.NewLibrary(runtime.Config.DataDir()).Get(presetID); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-task] load image preset failed id=%s workspace=%s err=%v; fallback=%s", presetID, runtime.Workspace, err, imagepreset.DefaultID))
		} else {
			preset = loaded
		}
	}
	sysPrompt, toolPrompt := preset.PromptForTargets(imagepreset.TargetAgentSystem), preset.PromptForTargets(imagepreset.TargetToolRequest)
	request.ImagePreset = agentchat.ImagePresetContext{ID: preset.ID, Name: preset.Name, AgentSystemPrompt: sysPrompt, ToolRequestPrompt: toolPrompt}
	runtime.Config.ImagePresetToolPrompt = toolPrompt
	runtime.IDETeller.ImagePresetID, runtime.IDETeller.ImagePresetName, runtime.IDETeller.ImagePresetSystemPrompt = preset.ID, preset.Name, sysPrompt
	slog.InfoContext(context.Background(), fmt.Sprintf("[agent-task] selected image preset id=%s name=%q workspace=%s agent_system_chars=%d tool_request_chars=%d", preset.ID, preset.Name, runtime.Workspace, len([]rune(sysPrompt)), len([]rune(toolPrompt))))
}

func ApplyWritingSkillPolicy(ctx context.Context, runtime *Runtime, request *agentchat.ChatRequest) error {
	if runtime == nil || request == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	selected := novaskills.ResolveWritingSkillName(&runtime.Config, request.WritingSkill)
	backend := novaskills.NewAgentBackend(
		novaskills.NewDirectories(runtime.Config.SkillsDir, runtime.Config.DataDir(), runtime.Workspace),
		config.AgentKindIDE, config.ResolveAgentSkillOverrides(&runtime.Config, config.AgentKindIDE),
	)
	available, err := backend.List(ctx)
	if err != nil {
		return fmt.Errorf("list available writing Skills: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	availableNames := make(map[string]bool, len(available))
	for _, skill := range available {
		if skill.HasCapability(novaskills.CapabilityWritingWorkflow) {
			availableNames[skill.Name] = true
		}
	}
	switch {
	case availableNames[selected]:
		request.WritingSkill = selected
		slog.InfoContext(ctx, fmt.Sprintf("[agent-task] selected writing skill name=%s workspace=%s", request.WritingSkill, runtime.Workspace))
	case selected != config.DefaultWritingSkillName && availableNames[config.DefaultWritingSkillName]:
		request.WritingSkill = config.DefaultWritingSkillName
		slog.WarnContext(ctx, fmt.Sprintf("[agent-task] writing skill unavailable name=%s workspace=%s; fallback=%s", selected, runtime.Workspace, config.DefaultWritingSkillName))
	default:
		request.WritingSkill = ""
		slog.InfoContext(ctx, fmt.Sprintf("[agent-task] no active writing skill available requested=%s workspace=%s; continue without writing skill", selected, runtime.Workspace))
	}
	return nil
}

// Execution keeps product preparation and task lifecycle common while selecting
// one executor. Automation stays on the Native lane.
type Execution struct {
	Composition prompts.SystemPromptComposition
	runtime     Runtime
	native      appagentruntime.BuiltAgent
	external    *agents.ExternalAssembly
	engines     *agentruntime.Engines
}

func BuildExecution(ctx context.Context, runtime Runtime, host agents.AgentHostCapabilities, engines *agentruntime.Engines, origin string) (Execution, error) {
	execution := Execution{runtime: runtime, engines: engines}
	if runtime.Config.ActiveAgentRuntime == nil || runtime.Config.ActiveAgentRuntime.Kind == config.RuntimeNative {
		built, err := appagentruntime.BuildConversationAgent(ctx, &runtime.Config, runtime.State, runtime.IDETeller, runtime.AgentKind, host)
		execution.native, execution.Composition = built, built.Composition
		return execution, err
	}
	if origin != "" || engines == nil {
		return Execution{}, conversationconfig.ErrRuntimeCapabilityUnsupported
	}
	host.Interactive = true
	assembly, err := agents.BuildExternalConversationAssembly(ctx, &runtime.Config, runtime.State, runtime.IDETeller, runtime.AgentKind, host)
	execution.external, execution.Composition = &assembly, assembly.Composition
	return execution, err
}

type acceptedOperation interface {
	Receipt() agentrun.CommandReceipt
	Wait(context.Context) agentrun.Outcome
}

// Operation owns the engine lease through settlement.
type Operation struct {
	accepted     acceptedOperation
	conversation *agentconversation.SessionConversation
	external     bool
	release      func()
	once         sync.Once
	outcome      agentrun.Outcome
}

func (o *Operation) Receipt() agentrun.CommandReceipt { return o.accepted.Receipt() }
func (o *Operation) IsExternal() bool                 { return o.external }
func (o *Operation) Wait(ctx context.Context) agentrun.Outcome {
	o.once.Do(func() {
		if o.release != nil {
			defer o.release()
		}
		o.outcome = o.accepted.Wait(ctx)
	})
	return o.outcome
}
func (o *Operation) OutputCommitted() bool {
	if o.external {
		return o.outcome.Status == agentrun.OutcomeCompleted
	}
	_, committed := o.conversation.LastAgentCycleCommitReceipt(agentrun.DomainCommitOutput)
	return committed
}

func (e Execution) Start(ctx context.Context, request agentchat.ChatRequest, conversation *agentconversation.SessionConversation, options agentrun.Options, emit func(agentrun.Event)) (*Operation, error) {
	if e.engines != nil && e.runtime.Session != nil {
		release, err := e.engines.AdmitExecution(ctx, e.runtime.Session, e.runtime.Config.ActiveAgentRuntime)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	op := &Operation{conversation: conversation}
	if e.external == nil {
		accepted, err := e.runtime.ExecutionRuntime.Start(ctx, agentexecution.StartRequest{
			Cycle: agentexecution.Cycle{Definition: e.native.Definition, Conversation: conversation, BookService: e.runtime.BookService, Request: request, Options: options}, Emit: emit,
		})
		op.accepted = accepted
		return op, err
	}
	if e.runtime.Session == nil {
		return nil, errors.New("external execution requires a Session")
	}
	if request.PlanMode {
		return nil, conversationconfig.ErrRuntimeCapabilityUnsupported
	}
	if err := e.engines.RecoverAndReconcile(ctx, e.runtime.ProjectID, e.runtime.Session, e.runtime.Workspace, e.runtime.ProjectStore); err != nil {
		return nil, err
	}
	control, err := e.externalControl(options)
	if err != nil {
		return nil, err
	}
	accepted, err := control.Start(ctx, agentruntime.ExternalCycleInput{Request: request}, e.ExternalFactory(request, conversation, options), emit)
	if err != nil {
		return nil, err
	}
	op.accepted, op.external = accepted, true
	return op, nil
}

func (e Execution) externalControl(options agentrun.Options) (*agentruntime.ExternalController, error) {
	state, err := agentruntime.SessionState(options, e.runtime.Session)
	if err != nil {
		return nil, err
	}
	return e.engines.ExternalControl(options, state)
}

// ExternalFactory rebuilds product context at each accepted input boundary.
func (e Execution) ExternalFactory(initial agentchat.ChatRequest, conversation *agentconversation.SessionConversation, options agentrun.Options) agentruntime.ExternalCycleFactory {
	return func(ctx context.Context, input agentruntime.ExternalCycleInput, emit func(agentrun.Event), after func(context.Context, *external.RuntimeSession) error) (agentruntime.ExternalCycle, error) {
		request, cycleOptions := input.Request, options
		if err := e.engines.Operations.Recover(ctx, e.runtime.ProjectID, e.runtime.Session); err != nil {
			return nil, err
		}
		var previous *externaljournal.Operation
		if input.Resume {
			if err := e.runtime.Session.ReadExternal(ctx, func(state session.ExternalState) error {
				for _, op := range state.Projection.Operations {
					if (op.CommandID == request.CommandID || op.InputCommandID == request.CommandID) && (previous == nil || previous.Accepted.Cursor < op.Accepted.Cursor) {
						copied := *op
						previous = &copied
					}
				}
				return nil
			}); err != nil {
				return nil, err
			}
		}
		resumeAccepted := previous != nil && previous.Status != externaljournal.Completed
		if request.CommandID != initial.CommandID || resumeAccepted {
			cycleOptions.InputCommitEffect = nil
		}
		if resumeAccepted {
			request = agentchat.CallerView(input.Request).Request()
			request.CommandID, request.DisplayMessage = "resume-"+rand.Text(), ""
			request.Message = "Continue the accepted task from the confirmed conversation and tool outcomes. Do not repeat effects that already succeeded."
			request.InputVisibility, request.AttachedFiles = agentrun.InputModelOnly, input.Request.AttachedFiles
		}
		if previous == nil || resumeAccepted {
			consumed := 0
			if previous != nil {
				consumed = previous.GuidanceCount
			}
			var guidance []string
			for _, add := range input.Guidance[consumed:] {
				guidance = append(guidance, add.Message)
				request.AttachedFiles = append(request.AttachedFiles, add.AttachedFiles...)
				request.AttachmentIDs = append(request.AttachmentIDs, add.AttachmentIDs...)
			}
			if len(guidance) > 0 {
				joined := strings.Join(guidance, "\n\n")
				request.Message += "\n\nAdditional user instructions:\n" + joined
				request.DisplayMessage, request.InputVisibility = joined, agentrun.InputVisible
			}
		}
		request = agentchat.CaptureChatRequestCallerInput(request)
		if err := external.Reconcile(ctx, e.runtime.Session, e.runtime.Workspace, e.runtime.ProjectStore); err != nil {
			return nil, err
		}
		rt, resolved, err := Prepare(ctx, e.runtime, request)
		if err != nil {
			return nil, err
		}
		projected := conversation
		if input.Resume || request.CommandID != initial.CommandID {
			projected = ProjectConversation(rt, resolved)
		}
		continuesID := ""
		if resumeAccepted && previous.Status == externaljournal.Interrupted {
			continuesID = previous.ID
		}
		prepared, err := prepareExternal(ctx, rt, resolved, projected, *e.external, cycleOptions, continuesID, emit)
		if err != nil {
			return nil, err
		}
		prepared.Runtime, prepared.AfterCommit = e.engines.ExternalRuntime(rt.Config), after
		prepared.InputCommandID, prepared.GuidanceCount = input.Request.CommandID, len(input.Guidance)
		prepared.PrepareGuidance = func(ctx context.Context, guidance agentchat.ChatRequest) (external.StartRequest, error) {
			current, resolved, err := Prepare(ctx, e.runtime, guidance)
			if err != nil {
				return external.StartRequest{}, err
			}
			return prepareExternalInput(ctx, current, resolved, ProjectConversation(current, resolved), *e.external, cycleOptions, emit)
		}
		if previous != nil && previous.Status == externaljournal.Completed {
			prepared.CommandID, prepared.Fingerprint = previous.CommandID, previous.Fingerprint
		}
		return e.engines.Operations.Start(ctx, prepared)
	}
}

// Compact dispatches maintenance to the selected peer runtime.
func (e Execution) Compact(ctx context.Context, commandID string, options agentrun.Options) (agentcompaction.Result, error) {
	if e.external == nil {
		res, err := e.runtime.ExecutionRuntime.ExecuteStructuralOperation(ctx, e.nativeStructuralCycle(options), agentstructural.Spec{
			CommandID: commandID, Action: agentstructural.Compact, Ref: agentrun.ContextCompactionRef{Force: true},
		})
		return res.Compaction, err
	}
	control, err := e.externalControl(options)
	if err != nil {
		return agentcompaction.Result{}, err
	}
	return control.Maintain(ctx, commandID, func() (agentcompaction.Result, error) {
		if err := e.engines.RecoverAndReconcile(ctx, e.runtime.ProjectID, e.runtime.Session, e.runtime.Workspace, e.runtime.ProjectStore); err != nil {
			return agentcompaction.Result{}, err
		}
		req := agentchat.ChatRequest{CommandID: commandID, Message: "Maintain the current conversation context."}
		prepared, err := prepareExternal(ctx, e.runtime, req, ProjectConversation(e.runtime, req), *e.external, options, "", nil)
		if err != nil {
			return agentcompaction.Result{}, err
		}
		prepared.Runtime = e.engines.ExternalRuntime(e.runtime.Config)
		return external.CompactSession(ctx, prepared, func(ctx context.Context, prep external.HistoryPreparation) (external.Input, error) {
			var usageErr error
			prep.Checkpoint = prepared.Checkpoint
			prep.AddUsage = func(usage *agentschema.TokenUsage) {
				if usage != nil {
					usageErr = e.runtime.Session.AppendDisplayEvent(external.UsageDisplay(usage))
				}
			}
			prep.SaveCheckpoint = func(cp externaljournal.Checkpoint) error {
				return external.SaveStandaloneCheckpoint(ctx, e.runtime.Session, cp)
			}
			bounded, err := prep.Prepare(ctx)
			if err == nil {
				err = usageErr
			}
			return bounded, err
		})
	})
}

// RemoveCompaction removes an active Native compaction checkpoint so the full
// canonical transcript is restored for subsequent turns.
func (e Execution) RemoveCompaction(ctx context.Context, commandID string, options agentrun.Options) (bool, error) {
	if e.external != nil {
		return false, fmt.Errorf("external runtime compaction cannot be removed through Native checkpoint controls")
	}
	res, err := e.runtime.ExecutionRuntime.ExecuteStructuralOperation(ctx, e.nativeStructuralCycle(options), agentstructural.Spec{CommandID: commandID, Action: agentstructural.Remove})
	return res.Removed, err
}

func (e Execution) nativeStructuralCycle(options agentrun.Options) agentexecution.Cycle {
	return agentexecution.Cycle{
		Definition: e.native.Definition, Conversation: ProjectConversation(e.runtime, agentchat.ChatRequest{}),
		BookService: e.runtime.BookService, Options: options,
	}
}

func prepareExternal(ctx context.Context, runtime Runtime, request agentchat.ChatRequest, conversation *agentconversation.SessionConversation, assembly agents.ExternalAssembly, options agentrun.Options, continuesOperationID string, emit func(agentrun.Event)) (external.StartRequest, error) {
	state, err := agentruntime.SessionState(options, runtime.Session)
	if err != nil {
		return external.StartRequest{}, err
	}
	goalContext, err := state.GoalContext(ctx)
	if err != nil {
		return external.StartRequest{}, err
	}
	plan, err := state.Plan(ctx)
	if err != nil {
		return external.StartRequest{}, err
	}
	history, err := external.PrepareHistory(ctx, runtime.Session, continuesOperationID)
	if err != nil {
		return external.StartRequest{}, err
	}
	input, err := prepareExternalInput(ctx, runtime, request, conversation, assembly, options, emit)
	if err != nil {
		return external.StartRequest{}, err
	}
	input.Revision, input.PreparedCursor, input.ContinuesOperationID = history.Revision, history.Cursor, history.ContinuesOperationID
	input.SourceBoundary = fmt.Sprint(history.ContextCursor)
	input.Input.Selection, input.LoadHistory, input.Input.Plan = history.Selection, history.Messages, plan
	input.Input.Text = goalContext + input.Input.Text
	input.ObservePlan, input.Checkpoint, input.PriorMutations = state.ObservePlan, history.Checkpoint, history.PriorMutations
	return input, nil
}

func prepareExternalInput(ctx context.Context, runtime Runtime, request agentchat.ChatRequest, conversation *agentconversation.SessionConversation, assembly agents.ExternalAssembly, options agentrun.Options, emit func(agentrun.Event)) (external.StartRequest, error) {
	prepared, err := agentchat.PrepareAgentContext(ctx, conversation, request, runtime.BookService, runtime.Workspace, time.Now().UTC())
	if err != nil {
		return external.StartRequest{}, err
	}
	instructions, turnPrefix, err := assembly.PrepareContext(ctx, prepared.ModelContext.Context, runtime.Config.ActiveAgentRuntime)
	if err != nil {
		return external.StartRequest{}, err
	}
	text := ""
	for i := len(prepared.ModelContext.Messages) - 1; i >= 0; i-- {
		if msg := prepared.ModelContext.Messages[i]; msg != nil && msg.Role == agentschema.User {
			text = msg.Content
			break
		}
	}
	if text == "" {
		return external.StartRequest{}, fmt.Errorf("external turn has no assembled user input")
	}
	definitions, err := assembly.PrepareTools(ctx)
	if err != nil {
		return external.StartRequest{}, err
	}
	return external.StartRequest{
		ProjectID: runtime.ProjectID, AttachmentRoot: runtime.ProjectStore, Session: runtime.Session, CommandID: request.CommandID,
		Fingerprint: agentexecution.RequestSemanticFingerprint(request),
		Input:       external.Input{Instructions: instructions, Text: turnPrefix + text, Attachments: request.AttachedFiles, Workspace: runtime.Workspace, StoreRoot: runtime.ProjectStore, DataRoot: runtime.Config.DataDir(), AgentKind: runtime.AgentKind, Locale: runtime.Config.Language},
		Message:     agentschema.Message{Role: agentschema.User, Content: request.Message, Attachments: request.AttachedFiles},
		Metadata: session.MessageMetadata{
			MessageID: request.CommandID + "-input", AgentKind: runtime.AgentKind,
			ContextOnly: request.InputVisibility == agentrun.InputModelOnly, DisplayContent: request.DisplayMessage,
			UserReferences: agentchat.UserMessageReferences(request),
		},
		Definitions: definitions, ReviewThreadID: options.ReviewThreadID, Emit: emit,
		ToolPolicy: toolruntime.OrchestratorConfig{
			AgentKind: runtime.AgentKind, PolicyKind: runtime.AgentKind, Workspace: runtime.Workspace,
			ToolSettings: assembly.ToolSettings, EnforceToolSettings: true, ToolResultMaxBytes: appagentruntime.ToolResultMaxBytes(runtime.Config),
		},
		InputCommitEffect: options.InputCommitEffect, BookService: runtime.BookService, OnMutationsVerified: options.OnMutationsVerified,
		ProviderInputMaxBytes: config.ResolveAgentContext(&runtime.Config, runtime.AgentKind).MaxProviderInputBytes,
		Locale:                runtime.Config.Language,
	}, nil
}

var _ acceptedOperation = (*external.Operation)(nil)
