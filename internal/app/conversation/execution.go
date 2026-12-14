package conversationapp

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"denova/config"
	agents "denova/internal/agents"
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
	"denova/internal/agents/toolruntime"
	appagentruntime "denova/internal/app/agentruntime"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

// Execution keeps product preparation and task lifecycle common while selecting
// one executor. Only foreground entries may use external runtimes; automation
// must stay on the Native lane.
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
			Cycle: agentexecution.Cycle{
				Definition: e.native.Definition, Conversation: conversation,
				BookService: e.runtime.BookService, Request: request, Options: options,
			}, Emit: emit,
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
	state, err := agentruntime.SessionState(options, e.runtime.Session)
	if err != nil {
		return nil, err
	}
	control, err := e.engines.ExternalControl(options, state)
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
			request.CommandID = "resume-" + rand.Text()
			request.Message = "Continue the accepted task from the confirmed conversation and tool outcomes. Do not repeat effects that already succeeded."
			request.InputVisibility = agentrun.InputModelOnly
			request.AttachedFiles = input.Request.AttachedFiles
			request.DisplayMessage = ""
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
				request.DisplayMessage = joined
				request.InputVisibility = agentrun.InputVisible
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
	state, err := agentruntime.SessionState(options, e.runtime.Session)
	if err != nil {
		return agentcompaction.Result{}, err
	}
	control, err := e.engines.ExternalControl(options, state)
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
	res, err := e.runtime.ExecutionRuntime.ExecuteStructuralOperation(ctx, e.nativeStructuralCycle(options), agentstructural.Spec{
		CommandID: commandID, Action: agentstructural.Remove,
	})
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
