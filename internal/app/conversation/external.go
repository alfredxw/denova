package conversationapp

import (
	"context"
	"fmt"
	"time"

	"denova/config"
	"denova/internal/agents"
	agentchat "denova/internal/agents/chat"
	agentconversation "denova/internal/agents/conversation"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/runtime/external"
	"denova/internal/agents/session"
	"denova/internal/agents/toolruntime"
	appagentruntime "denova/internal/app/agentruntime"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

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

// prepareExternalInput is shared by initial input and live native steering.
// It assembles product context without reading an idle-only runtime checkpoint
// or committing a second operation while the current one is still running.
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
		message := prepared.ModelContext.Messages[i]
		if message != nil && message.Role == agentschema.User {
			text = message.Content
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
		Metadata: session.MessageMetadata{MessageID: request.CommandID + "-input", AgentKind: runtime.AgentKind,
			ContextOnly:    request.InputVisibility == agentrun.InputModelOnly,
			DisplayContent: request.DisplayMessage, UserReferences: agentchat.UserMessageReferences(request)},
		Definitions: definitions, ReviewThreadID: options.ReviewThreadID, Emit: emit,
		ToolPolicy: toolruntime.OrchestratorConfig{AgentKind: runtime.AgentKind, PolicyKind: runtime.AgentKind,
			Workspace: runtime.Workspace, ToolSettings: assembly.ToolSettings, EnforceToolSettings: true,
			ToolResultMaxBytes: appagentruntime.ToolResultMaxBytes(runtime.Config)},
		InputCommitEffect: options.InputCommitEffect, BookService: runtime.BookService, OnMutationsVerified: options.OnMutationsVerified,
		ProviderInputMaxBytes: config.ResolveAgentContext(&runtime.Config, runtime.AgentKind).MaxProviderInputBytes,
		Locale:                runtime.Config.Language,
	}, nil
}
