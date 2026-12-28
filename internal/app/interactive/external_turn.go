package interactiveapp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"denova/config"
	"denova/internal/agents"
	"denova/internal/agents/attachment"
	agentchat "denova/internal/agents/chat"
	agentcompaction "denova/internal/agents/context/compaction"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"
	"denova/internal/agents/session"
	"denova/internal/agents/toolruntime"
	"denova/internal/book"
	"denova/internal/i18n"
	"denova/internal/interactive"
	"denova/internal/observability"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	publicresult "github.com/alfredxw/denova/agent/tool/result"
)

const (
	externalGameOperationPrefix = "external-game-"
	maxStalledRounds            = 3
)

// ExternalTurnConfig is the app-owned Game execution boundary for external runtimes. Goal is never enabled for Game.
type ExternalTurnConfig struct {
	Conversation   *Conversation
	Request        agentchat.ChatRequest
	Config         config.Config
	Assembly       agents.ExternalAssembly
	BookService    *book.Service
	Adapter        external.Adapter
	Runtime        *external.Runtime
	Release        func()
	Emit           func(agentrun.Event)
	Plan           []agentevent.TodoItem
	ObservePlan    func(context.Context, agentrun.Event) error
	Guidance       []agentchat.ChatRequest
	PrepareHistory func(context.Context, external.HistoryPreparation) (external.Input, error)
}

type externalGameCall struct {
	call   external.ToolCall
	result external.ToolResult
	err    error
}

type ExternalTurn struct {
	config          ExternalTurnConfig
	identity        agentrun.CycleIdentity
	once            sync.Once
	outcome         agentrun.Outcome
	mu              sync.Mutex
	ctx             context.Context
	cancel          context.CancelFunc
	closed          bool
	text, segment   string
	tools           map[string]agenttool.ToolDefinition
	calls           map[string]externalGameCall
	restored        []*agentschema.Message
	replayed        *interactive.TurnEvent
	observations    []external.Message
	toolError       error
	runtimeSession  *external.RuntimeSession
	sourceBoundary  string
	providerSettled bool
	toolCalls       int
}

func failOutcome(err error) agentrun.Outcome {
	return agentrun.Outcome{Status: agentrun.OutcomeFailed, Error: err}
}

func StartExternalTurn(ctx context.Context, cfg ExternalTurnConfig) (*ExternalTurn, error) {
	c := cfg.Conversation
	if c == nil || (cfg.Adapter == nil && cfg.Runtime == nil) || cfg.Config.ActiveAgentRuntime == nil {
		return nil, errors.New("external Game turn requires a conversation and engine")
	}
	sum := sha256.Sum256([]byte(cfg.Request.CommandID))
	turn := &ExternalTurn{
		config:   cfg,
		identity: agentrun.CycleIdentity{CommandID: agentrun.CommandID(cfg.Request.CommandID), OperationID: agentrun.OperationID(externalGameOperationPrefix + hex.EncodeToString(sum[:16])), Cycle: 1},
		calls:    map[string]externalGameCall{},
	}
	target := c.regenerateTargetSnapshot()
	if target != "" {
		turn.identity.OperationID += agentrun.OperationID(".replace." + target)
	}
	snap, err := c.store.Snapshot(c.storyID, c.branchID)
	if err != nil {
		return nil, err
	}
	turn.sourceBoundary = gameRuntimeBoundary(snap)
	if target != "" {
		turn.sourceBoundary = "replace/" + target + "/" + turn.sourceBoundary
	}
	if cfg.Request.ResumeInterruptionID != "" {
		pending, err := ExternalTurnInterruption(c.store, c.storyID, c.branchID)
		if err != nil {
			return nil, err
		}
		if pending == nil || pending.ID != cfg.Request.ResumeInterruptionID {
			return nil, errors.New("Game interruption changed before resume")
		}
		idx := slices.IndexFunc(snap.PendingPlayerInputs, func(in interactive.PlayerInputAcceptedEvent) bool { return in.ID == pending.PlayerInputID })
		if idx < 0 {
			return nil, errors.New("interrupted Game input is unavailable")
		}
		in := snap.PendingPlayerInputs[idx]
		if !strings.HasPrefix(in.AgentOperationID, externalGameOperationPrefix) {
			return nil, errors.New("finish the interrupted turn with its original runtime")
		}
		turn.identity = agentrun.CycleIdentity{CommandID: agentrun.CommandID(in.AgentCommandID), OperationID: agentrun.OperationID(in.AgentOperationID), Cycle: in.AgentCycle}
		if cfg.Request.CommandID != in.AgentCommandID && strings.TrimSpace(cfg.Request.Message) != "" {
			turn.config.Guidance = append(turn.config.Guidance, cfg.Request)
		}
		turn.config.Request.Message, turn.config.Request.AttachedFiles, turn.config.Request.ResumeInterruptionID = in.Text, in.Attachments, ""
		c.user = in.Text
		if in.ContextOnly {
			c.WithInputVisibility(agentrun.InputModelOnly)
		}
	}
	if slices.ContainsFunc(snap.PendingPlayerInputs, func(in interactive.PlayerInputAcceptedEvent) bool {
		return strings.HasPrefix(in.AgentOperationID, externalGameOperationPrefix) && in.AgentOperationID != string(turn.identity.OperationID)
	}) {
		return nil, fmt.Errorf("%w: resume the unfinished Game turn before starting another", agentschema.ErrSessionBusy)
	}
	c.BindAgentCycleIdentity(turn.identity)
	c.draftCommit = func(_ context.Context, draft interactive.TurnDraft, _ *agentschema.ToolResult) error {
		return c.store.SaveTurnDraft(c.storyID, c.branchID, draft, nil)
	}
	input, err := c.MaterializeAgentCanonicalInput(ctx, turn.config.Request.Message, turn.config.Request.AttachedFiles, nil)
	if err != nil {
		return nil, err
	}
	if snap, err = c.store.Snapshot(c.storyID, c.branchID); err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(snap.PendingPlayerInputs, func(acc interactive.PlayerInputAcceptedEvent) bool { return acc.ID == input.Event.ID }) {
		if idx := slices.IndexFunc(snap.Turns, func(t interactive.TurnEvent) bool { return t.PlayerInputID == input.Event.ID }); idx >= 0 {
			v := snap.Turns[idx]
			turn.replayed = &v
			return turn, nil
		}
		return nil, fmt.Errorf("%w: Game command is already settled", agentschema.ErrSessionBusy)
	}
	for _, b := range snap.PendingModelContextBatches {
		if b.AgentOperationID == string(turn.identity.OperationID) {
			c.modelContextBatchSequence = max(c.modelContextBatchSequence, b.Sequence+1)
			turn.restored = append(turn.restored, interactive.AgentMessagesFromModelContext(b.Messages)...)
		}
	}
	return turn, nil
}

func (turn *ExternalTurn) OperationID() agentrun.OperationID { return turn.identity.OperationID }

func (turn *ExternalTurn) Wait(ctx context.Context) agentrun.Outcome {
	turn.once.Do(func() {
		if turn.config.Release != nil {
			defer turn.config.Release()
		}
		turn.outcome = turn.run(ctx)
	})
	return turn.outcome
}

func (turn *ExternalTurn) persistRuntimeBoundary(ctx context.Context, warnMsg string) {
	if turn.runtimeSession == nil {
		return
	}
	c := turn.config.Conversation
	if snap, err := c.store.Snapshot(c.storyID, c.branchID); err != nil || turn.runtimeSession.Accept(ctx, gameRuntimeBoundary(snap)) != nil {
		slog.WarnContext(ctx, warnMsg, "story_id", c.storyID, "branch_id", c.branchID)
	}
}

func (turn *ExternalTurn) run(ctx context.Context) (outcome agentrun.Outcome) {
	c := turn.config.Conversation
	turn.ctx, turn.cancel = context.WithCancel(ctx)
	defer turn.cancel()
	defer func() {
		if turn.runtimeSession != nil {
			_ = turn.runtimeSession.Close()
		}
	}()
	defer func() {
		if v := recover(); v != nil {
			outcome = failOutcome(fmt.Errorf("external Game panic: %v", v))
		}
		turn.mu.Lock()
		turn.closed = true
		text := turn.text
		turn.mu.Unlock()
		if outcome.Status == agentrun.OutcomeCompleted {
			turn.send(agentrun.Event{Type: "done", Data: map[string]any{"content": outcome.Content}})
			return
		}
		pending, err := c.store.PendingTurnInterruption(c.storyID, c.branchID)
		if err == nil && pending == nil {
			err = c.MarkInterrupted(c.user, text, "external_runtime_interrupted")
		}
		outcome.Error = errors.Join(outcome.Error, err)
		if turn.providerSettled && err == nil {
			turn.persistRuntimeBoundary(context.WithoutCancel(ctx), "Could not retain interrupted Game runtime cache")
		}
		slog.ErrorContext(ctx, "External Game turn interrupted", "story_id", c.storyID, "branch_id", c.branchID, "operation_id", turn.identity.OperationID, "error", outcome.Error)
		if ctx.Err() != nil {
			outcome.Status = agentrun.OutcomeAborted
			turn.send(agentrun.NewAbortedEvent(agentrun.AbortReasonUserRequested))
		} else {
			key := external.FailureKey(outcome.Error)
			turn.send(agentrun.Event{Type: "error", Data: map[string]any{"error_key": key, "message": i18n.New(turn.config.Config.Language).T(key), "details": map[string]any{"detail": observability.ErrorCause(outcome.Error)}, "run_id": string(turn.identity.OperationID)}})
		}
	}()
	turn.send(agentrun.Event{Type: "agent_cycle_started", Data: map[string]any{
		"id": string(turn.identity.OperationID) + "-output", "command_id": turn.config.Request.CommandID,
		"delivery": "start_turn", "message": turn.config.Request.Message, "run_started_at": time.Now().UTC().Format(time.RFC3339Nano),
	}})
	if turn.replayed != nil {
		c.withLock(func() { c.lastTurn, c.lastStateReady = turn.replayed, true })
		if err := c.CommitAgentCycle(ctx, agentrun.Outcome{Status: agentrun.OutcomeCompleted}); err != nil {
			return failOutcome(err)
		}
		return agentrun.Outcome{Status: agentrun.OutcomeCompleted, Content: turn.replayed.Narrative}
	}
	input, err := turn.prepareInput(turn.ctx, external.OperationTurn)
	if err != nil {
		return failOutcome(err)
	}
	if narrative, err := c.LoadNarrativeCandidate(ctx); err != nil {
		return failOutcome(err)
	} else if c.InteractiveNarrativeReady() && narrative != "" {
		return turn.commit(ctx, narrative)
	}
	for stalled, lastCalls, lastNarrative := 0, 0, ""; ; {
		if err := turn.ctx.Err(); err != nil {
			return failOutcome(err)
		}
		var result external.Result
		var runErr error
		if rt := turn.config.Runtime; rt != nil {
			if turn.runtimeSession == nil {
				resp, err := rt.Run(turn.ctx, external.SessionRequest{Key: turn.config.Config.ProjectID + "/" + c.storyID + "/" + c.branchID, Boundary: turn.sourceBoundary, Input: input, Prepare: turn.prepareRuntimeInput}, turn)
				result, turn.runtimeSession, runErr = resp.Result, resp.Session, err
			} else {
				result, runErr = turn.runtimeSession.Continue(turn.ctx, input, turn)
			}
		} else {
			result, runErr = turn.config.Adapter.Run(turn.ctx, input, turn)
		}
		turn.providerSettled = result.Settled
		if err := turn.recordUsage(result.Usage); err != nil {
			return failOutcome(err)
		}
		turn.mu.Lock()
		if turn.toolError != nil {
			err := turn.toolError
			turn.mu.Unlock()
			return failOutcome(err)
		}
		narrative, err := c.LoadNarrativeCandidate(context.WithoutCancel(ctx))
		if err == nil && narrative == "" && runErr == nil {
			text := turn.segment
			if text == "" {
				if text = result.Text; text != "" {
					turn.text += text
					turn.send(agentrun.Event{Type: "chunk", Data: map[string]any{"content": text}})
				}
			}
			err, narrative = c.AcceptNarrativeCandidate(ctx, text), text
		}
		ready := c.InteractiveNarrativeReady() && narrative != ""
		turn.mu.Unlock()
		if err != nil {
			return failOutcome(err)
		}
		if ready {
			return turn.commit(ctx, narrative)
		}
		if runErr != nil {
			return failOutcome(runErr)
		}
		if turn.toolCalls == lastCalls && narrative == lastNarrative {
			stalled++
		} else {
			stalled = 0
		}
		lastCalls, lastNarrative = turn.toolCalls, narrative
		slog.InfoContext(ctx, "[external-game] attempt outcome", "operation_id", turn.identity.OperationID, "ready", c.InteractiveNarrativeReady(), "tool_calls", turn.toolCalls, "narrative_bytes", len(narrative), "stalled_rounds", stalled)
		if stalled >= maxStalledRounds {
			return failOutcome(fmt.Errorf("%w: %d consecutive rounds without a host tool call or new narrative", external.ErrTurnNotConverged, stalled))
		}
		input.History = append(append(input.History, external.Message{Role: "user", Text: input.Text}), turn.observations...)
		turn.observations, turn.segment, turn.calls = nil, "", map[string]externalGameCall{}
		if narrative != "" {
			input.History = append(input.History, external.Message{Role: "assistant", Text: narrative})
			input.Text = "Complete the current turn by calling submit_interactive_turn for its missing modules. The first narrative is retained; do not repeat or rewrite it. Do not finish before state_changes and choices are accepted."
		} else if c.InteractiveNarrativeReady() {
			input.Text, input.Tools = "Turn submission is already accepted. Write the complete player-visible narrative now without any tool calls.", nil
		} else {
			input.Text = "Write the complete player-visible narrative for this turn. Then complete any missing turn submission modules."
		}
		if turn.config.Runtime == nil {
			if input, err = turn.prepareRuntimeInput(turn.ctx, input, turn.config.Adapter); err != nil {
				return failOutcome(err)
			}
		}
	}
}

func (turn *ExternalTurn) commit(ctx context.Context, narrative string) agentrun.Outcome {
	c := turn.config.Conversation
	if _, err := c.CommitAgentCanonicalOutput(context.WithoutCancel(ctx), agentschema.AssistantMessage(narrative, nil), session.MessageMetadata{RunID: string(turn.identity.OperationID), AgentKind: config.AgentKindInteractiveStory}, nil); err != nil {
		return failOutcome(err)
	}
	turn.persistRuntimeBoundary(ctx, "Game runtime cache binding could not be saved")
	return agentrun.Outcome{Status: agentrun.OutcomeCompleted, Content: narrative}
}

func (turn *ExternalTurn) appendRuntimeDisplay(disp session.DisplayEvent) error {
	disp.RunID, disp.AgentKind = string(turn.identity.OperationID), config.AgentKindInteractiveStory
	return turn.config.Conversation.AppendDisplayEvent(disp)
}

func (turn *ExternalTurn) recordToolObservation(id, name, args string, res agentschema.ToolResult) error {
	inv := agentschema.AssistantMessage(turn.segment, []agentschema.ToolCall{{ID: id, Type: "function", Function: agentschema.FunctionCall{Name: name, Arguments: args}}})
	obs := agentschema.ToolMessage(res, id)
	obs.ToolName = name
	if err := turn.config.Conversation.AppendContextMessages(inv, obs); err != nil {
		return err
	}
	turn.observations, turn.segment = append(turn.observations, externalGameMessages([]*agentschema.Message{inv, obs})...), ""
	return nil
}

func (turn *ExternalTurn) Emit(event agentrun.Event) error {
	turn.mu.Lock()
	defer turn.mu.Unlock()
	if turn.closed {
		return errors.New("external Game turn is closed")
	}
	if err := turn.ctx.Err(); err != nil && event.Type != "native_tool" {
		return err
	}
	switch event.Type {
	case "native_tool":
		return turn.observeNative(event)
	case "chunk":
		if cand, err := turn.config.Conversation.LoadNarrativeCandidate(turn.ctx); err != nil || cand != "" {
			return err
		}
		chunk := event.DataString("content")
		turn.text += chunk
		turn.segment += chunk
	case "thinking":
	case "todo_updated":
		if turn.config.ObservePlan != nil {
			if err := turn.config.ObservePlan(turn.ctx, event); err != nil {
				return err
			}
		}
		disp, err := external.PlanDisplay(event)
		if err != nil {
			return err
		}
		if err := turn.appendRuntimeDisplay(disp); err != nil {
			return err
		}
	case "context_compaction":
		if disp, ok := external.CompactionDisplay(event); ok {
			if err := turn.appendRuntimeDisplay(disp); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unsupported external Game event %q", event.Type)
	}
	turn.send(event)
	return nil
}

func (turn *ExternalTurn) observeNative(event agentrun.Event) error {
	tool, ok := event.Data.(external.NativeTool)
	if !ok {
		return fmt.Errorf("invalid native Game tool observation")
	}
	opID := string(turn.identity.OperationID)
	id := tool.ExecutionID(opID)
	if tool.Status != "running" {
		if err := turn.recordToolObservation(id, tool.Name, string(tool.Arguments), agentschema.ToolResult{Status: agentschema.ToolResultStatus(tool.Status), ModelContent: tool.Result, DisplayContent: tool.Result}); err != nil {
			return err
		}
	}
	if err := turn.appendRuntimeDisplay(session.DisplayEvent{ID: id, Role: "tool_call", Name: tool.Name, Args: string(tool.Arguments), Status: tool.Status, Result: tool.Result, RuntimeManaged: true}); err != nil {
		return err
	}
	turn.send(tool.DisplayEvent(opID))
	return nil
}

func (turn *ExternalTurn) CallTool(ctx context.Context, call external.ToolCall) (result external.ToolResult, err error) {
	turn.mu.Lock()
	defer turn.mu.Unlock()
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("external Game tool panic: %v", v)
			turn.toolError = err
			turn.cancel()
		}
	}()
	if turn.closed {
		return result, errors.New("external Game turn is closed")
	}
	if err := turn.ctx.Err(); err != nil {
		return result, err
	}
	if call.ID == "" || len(call.ID) > 4096 || len(call.Arguments) > 4<<20 || !json.Valid(call.Arguments) {
		return external.ToolResult{Text: "Invalid host tool call."}, nil
	}
	if prior, ok := turn.calls[call.ID]; ok {
		if prior.call.Name != call.Name || !bytes.Equal(prior.call.Arguments, call.Arguments) {
			return result, errors.New("provider call ID was reused with different arguments")
		}
		return prior.result, prior.err
	}
	def, ok := turn.tools[call.Name]
	if !ok {
		return external.ToolResult{Text: "Unknown host tool."}, nil
	}
	if result, err = turn.invokeTool(ctx, call, def); err != nil {
		turn.toolError = err
		turn.cancel()
	} else {
		turn.toolCalls++
	}
	turn.calls[call.ID] = externalGameCall{call: call, result: result, err: err}
	return result, err
}

func (turn *ExternalTurn) invokeTool(ctx context.Context, call external.ToolCall, def agenttool.ToolDefinition) (external.ToolResult, error) {
	c := turn.config.Conversation
	if call.Name == "submit_interactive_turn" {
		if turn.segment != "" {
			if err := c.AcceptNarrativeCandidate(ctx, turn.segment); err != nil {
				return external.ToolResult{}, err
			}
		}
		if narrative, err := c.LoadNarrativeCandidate(ctx); err != nil {
			return external.ToolResult{}, err
		} else if narrative == "" {
			slog.WarnContext(ctx, "[interactive-agent] rejected turn submission before narrative", "story_id", c.storyID, "operation_id", turn.identity.OperationID)
			return external.ToolResult{Text: "Output the complete player-visible narrative before calling submit_interactive_turn. No submission modules have been accepted. Write the prose now, then retry this tool with the state_changes and choices established by that prose."}, nil
		}
	}
	sum := sha256.Sum256([]byte(call.ID))
	execID := fmt.Sprintf("%s-%d-%s", turn.identity.OperationID, c.modelContextBatchSequence, hex.EncodeToString(sum[:16]))
	ctx, cancel := context.WithCancel(ctx)
	defer context.AfterFunc(turn.ctx, cancel)()
	defer cancel()
	ctx = agenttool.ContextWithToolArtifactBackend(ctx, c.ToolArtifactStore())
	limitKB := turn.config.Config.AgentToolResultLimitKB
	if limitKB <= 0 {
		limitKB = config.DefaultAgentToolResultLimitKB
	}
	policy := toolruntime.OrchestratorConfig{
		AgentKind: config.AgentKindInteractiveStory, PolicyKind: config.AgentKindInteractiveStory,
		Workspace: c.workspace, ToolSettings: turn.config.Assembly.ToolSettings, EnforceToolSettings: true, ToolResultMaxBytes: limitKB * 1024,
	}
	ident := toolruntime.HostToolIdentity{OperationID: string(turn.identity.OperationID), ExecutionID: execID, ProviderCallID: call.ID, SessionID: c.storyID + ":" + c.branchID}
	if err := turn.appendRuntimeDisplay(session.DisplayEvent{ID: execID, Role: "tool_call", Name: call.Name, Args: string(call.Arguments), ToolPresentation: &def.Descriptor.Presentation}); err != nil {
		return external.ToolResult{}, err
	}
	turn.send(agentrun.Event{Type: "tool_call", Data: map[string]any{"id": execID, "name": call.Name, "args": string(call.Arguments), "tool_presentation": def.Descriptor.Presentation}})
	var result agentschema.ToolResult
	var callErr error
	noCancel := context.WithoutCancel(ctx)
	info, err := def.Tool.Info(noCancel)
	if err != nil {
		return external.ToolResult{}, err
	}
	files := append([]agentschema.Attachment(nil), turn.config.Request.AttachedFiles...)
	for _, g := range turn.config.Guidance {
		files = append(files, g.AttachedFiles...)
	}
	var selection config.RuntimeSelection
	if turn.config.Config.ActiveAgentRuntime != nil {
		selection = *turn.config.Config.ActiveAgentRuntime
	}
	normalizedCall, normErr := external.NormalizeHostToolCall(info, call)
	if normErr != nil {
		result = agenttool.ToolErrorResult("Invalid tool arguments: "+normErr.Error(), i18n.New(turn.config.Config.Language).T("agentRuntime.toolNotExecuted"))
	} else {
		executionCall, artifactPath := external.ProjectArtifactRead(ctx, c.ToolArtifactStore(), normalizedCall)
		if artifactPath != "" {
			files = append(files, agentschema.Attachment{RuntimePath: artifactPath})
		}
		if reason := external.HostPermissionError(selection, turn.config.Config.ProjectID, c.workspace, executionCall, def.Descriptor, files); reason != "" {
			result = agenttool.ToolErrorResult(reason, i18n.New(turn.config.Config.Language).T("agentRuntime.toolPermissionDenied", "tool", call.Name))
		} else {
			out, err := toolruntime.InvokeHostTool(ctx, policy, ident, def, string(executionCall.Arguments))
			result, callErr = out.Result, err
			if callErr != nil && out.Invocation == toolruntime.HostToolNotInvoked {
				result = agenttool.ToolErrorResult("Tool execution did not start. No tool side effects occurred.", i18n.New(turn.config.Config.Language).T("agentRuntime.toolNotExecuted"))
			}
		}
	}
	if callErr != nil && result.ModelContent == "" {
		return external.ToolResult{}, callErr
	}
	processed, err := publicresult.Standard(publicresult.Policy{MaxBytes: policy.ToolResultMaxBytes}).Process(noCancel, publicresult.ToolResultProcessRequest{
		ToolName: call.Name, Arguments: string(call.Arguments), ExecutionID: execID, ProviderCallID: call.ID,
		Definition: agenttool.ToolDefinitionSnapshot{Info: info, Descriptor: def.Descriptor}, Result: result,
	})
	if err != nil {
		return external.ToolResult{}, err
	}
	if processed, err = agenttool.NormalizeToolResult(processed, def.Descriptor); err != nil {
		return external.ToolResult{}, err
	}
	if err := turn.recordToolObservation(execID, call.Name, string(call.Arguments), processed); err != nil {
		return external.ToolResult{}, err
	}
	if err := c.UpdateDisplayToolResult(execID, call.Name, string(processed.Status), processed.DisplayContent, &def.Descriptor.Presentation); err != nil {
		return external.ToolResult{}, err
	}
	turn.send(agentrun.Event{Type: "tool_result", Data: map[string]any{"id": execID, "name": call.Name, "content": processed.DisplayContent, "status": string(processed.Status), "tool_presentation": def.Descriptor.Presentation}})
	images, err := turn.media().ResolveToolImages(noCancel, processed.Attachments)
	if err != nil {
		return external.ToolResult{}, err
	}
	if cand, err := c.LoadNarrativeCandidate(noCancel); err != nil {
		return external.ToolResult{}, err
	} else if cand != "" && c.InteractiveNarrativeReady() && len(turn.config.Guidance) == 0 {
		turn.cancel()
	}
	return external.ToolResult{Text: processed.ModelContent, Success: !processed.IsError(), Images: images}, callErr
}

func (turn *ExternalTurn) prepareInput(ctx context.Context, mode external.OperationMode) (external.Input, error) {
	defs, err := turn.config.Assembly.PrepareTools(ctx)
	if err != nil {
		return external.Input{}, err
	}
	c := turn.config.Conversation
	for _, g := range turn.config.Guidance {
		if err := turn.commitGuidance(g); err != nil {
			return external.Input{}, err
		}
	}
	if c.openingStateSchemaDraft != nil {
		for _, def := range defs {
			if info, err := def.Tool.Info(ctx); err != nil {
				return external.Input{}, err
			} else if info.Name == "initialize_story_state_schema" {
				for _, msg := range turn.restored {
					for _, call := range msg.ToolCalls {
						if call.Function.Name == info.Name {
							if _, err := def.Tool.Run(ctx, call.Function.Arguments); err != nil {
								return external.Input{}, err
							}
						}
					}
				}
			}
		}
	}
	prepared, err := agentchat.PrepareAgentContext(ctx, c, turn.config.Request, turn.config.BookService, c.workspace, time.Now().UTC())
	if err != nil {
		return external.Input{}, err
	}
	if mode == external.OperationTurn {
		if err := c.CommitModelInput(ctx, prepared.OriginalMessage, prepared.ModelContext); err != nil {
			return external.Input{}, err
		}
	}
	instructions, turnPrefix, err := turn.config.Assembly.PrepareContext(ctx, prepared.ModelContext.Context, turn.config.Config.ActiveAgentRuntime)
	if err != nil {
		return external.Input{}, err
	}
	input := external.Input{
		Selection: *turn.config.Config.ActiveAgentRuntime, Instructions: instructions, Plan: turn.config.Plan,
		Workspace: c.workspace, StoreRoot: turn.config.Config.ProjectStoreDir, DataRoot: turn.config.Config.DataDir(),
		AgentKind: config.AgentKindInteractiveStory, Locale: turn.config.Config.Language,
	}
	for i := len(prepared.ModelContext.Messages) - 1; i >= 0; i-- {
		if m := prepared.ModelContext.Messages[i]; m != nil && m.Role == agentschema.User {
			input.Text, input.Attachments = m.Content, m.Attachments
			break
		}
	}
	input.Text = turnPrefix + input.Text
	for _, g := range turn.config.Guidance {
		input.Text += "\n\nAdditional user instructions:\n" + g.Message
		input.Attachments = append(input.Attachments, g.AttachedFiles...)
	}
	story, err := c.storyContextForCycle()
	if err != nil {
		return external.Input{}, err
	}
	history, _, err := c.modelHistoryForCycle(story)
	if err != nil {
		return external.Input{}, err
	}
	proj, err := BuildModelContextProjection(history, nil, story.Snapshot, canonicalToolContextPolicy(c.ToolResultContextPolicy()), turn.identity)
	if err != nil {
		return external.Input{}, err
	}
	input.History = externalGameMessages(append(append([]*agentschema.Message(nil), proj.Messages...), turn.restored...))
	input.HistoryBoundary = fmt.Sprintf("%s/%s/%d", gameRuntimeBoundary(story.Snapshot), turn.identity.OperationID, c.modelContextBatchSequence)
	if err := c.loadTurnDraft(); err != nil {
		return external.Input{}, err
	}
	if narrative, err := c.LoadNarrativeCandidate(ctx); err != nil {
		return external.Input{}, err
	} else if narrative != "" {
		input.Text += "\n\nThe following narrative has already been accepted. Retain it verbatim and complete only missing turn submission modules:\n" + narrative
	}
	turn.tools = make(map[string]agenttool.ToolDefinition, len(defs))
	for _, def := range defs {
		if err := def.Validate(ctx); err != nil {
			return external.Input{}, err
		}
		info, err := def.Tool.Info(ctx)
		if err != nil {
			return external.Input{}, err
		}
		schema, err := info.ToJSONSchema()
		if err != nil {
			return external.Input{}, err
		}
		body, err := json.Marshal(schema)
		if err != nil {
			return external.Input{}, err
		}
		turn.tools[info.Name] = def
		input.Tools = append(input.Tools, external.Tool{Name: info.Name, Description: info.Desc, Schema: body})
	}
	if turn.config.Runtime != nil {
		return input, nil
	}
	return turn.prepareRuntimeInput(ctx, input, turn.config.Adapter)
}

func (turn *ExternalTurn) PrepareSteer(ctx context.Context, guidance external.Guidance) (external.PreparedSteer, error) {
	turn.mu.Lock()
	defer turn.mu.Unlock()
	if turn.closed {
		return external.PreparedSteer{}, external.ErrSteerUnavailable
	}
	input, err := turn.media().Prepare(ctx, external.Input{Text: guidance.Request.Message, Attachments: guidance.Request.AttachedFiles}, turn.inputLimit())
	if err != nil {
		return external.PreparedSteer{}, err
	}
	return external.PreparedSteer{Input: input, Commit: func(context.Context) error {
		turn.mu.Lock()
		defer turn.mu.Unlock()
		if guidance.Count != len(turn.config.Guidance)+1 {
			return errors.New("Game guidance does not extend the accepted input prefix")
		}
		if err := turn.commitGuidance(guidance.Request); err != nil {
			return err
		}
		turn.config.Guidance = append(turn.config.Guidance, guidance.Request)
		return nil
	}}, nil
}

func (turn *ExternalTurn) commitGuidance(g agentchat.ChatRequest) error {
	if slices.ContainsFunc(turn.restored, func(m *agentschema.Message) bool { return interactive.UserGuidanceCommand(m) == g.CommandID }) {
		return nil
	}
	c, msg := turn.config.Conversation, interactive.UserGuidanceMessage(g.CommandID, g.Message, g.AttachedFiles)
	intent, err := interactive.NewAgentContextBatchIntent(
		interactive.DomainCommitIdentity{CommandID: string(turn.identity.CommandID), OperationID: string(turn.identity.OperationID), Cycle: turn.identity.Cycle},
		c.branchID, c.modelContextBatchSequence, []interactive.ModelContextMessage{interactive.ModelContextMessageFromAgent(msg, nil)},
	)
	if err != nil {
		return err
	}
	receipt, err := c.store.AppendModelContextBatch(c.storyID, intent)
	if err != nil {
		return err
	}
	c.modelContextBatchSequence, turn.restored = receipt.Event.Sequence+1, append(turn.restored, msg)
	return nil
}

func (turn *ExternalTurn) Status() agentrun.RuntimeStatus {
	c := turn.config.Conversation
	return agentrun.RuntimeStatus{
		Binding: agentrun.RuntimeBinding{AgentKind: config.AgentKindInteractiveStory, ProjectID: turn.config.Config.ProjectID, Mode: "interactive", Workspace: c.workspace, StoryID: c.storyID, BranchID: c.branchID},
		Phase:   agentrun.RunPhaseRunning, ActiveCommandID: turn.identity.CommandID, ActiveOperation: turn.identity.OperationID, ActiveCycle: turn.identity.Cycle,
	}
}

func (turn *ExternalTurn) ConsumedGuidance() int {
	if turn.replayed == nil {
		return len(turn.config.Guidance)
	}
	accepted := map[string]bool{}
	for _, m := range interactive.AgentMessagesFromModelContext(turn.replayed.ModelContextMessages) {
		if cmd := interactive.UserGuidanceCommand(m); cmd != "" {
			accepted[cmd] = true
		}
	}
	for i, g := range turn.config.Guidance {
		if !accepted[g.CommandID] {
			return i
		}
	}
	return len(turn.config.Guidance)
}

func ExternalTurnReplacement(store *interactive.Store, storyID, branchID, interruptionID string) (string, error) {
	pending, err := ExternalTurnInterruption(store, storyID, branchID)
	if err != nil || pending == nil {
		return "", err
	}
	if pending.ID != interruptionID {
		return "", fmt.Errorf("Game interruption changed before preparation")
	}
	snap, err := store.Snapshot(storyID, branchID)
	if err != nil {
		return "", err
	}
	if idx := slices.IndexFunc(snap.PendingPlayerInputs, func(in interactive.PlayerInputAcceptedEvent) bool {
		return in.ID == pending.PlayerInputID && strings.HasPrefix(in.AgentOperationID, externalGameOperationPrefix)
	}); idx >= 0 {
		_, target, _ := strings.Cut(snap.PendingPlayerInputs[idx].AgentOperationID, ".replace.")
		return target, nil
	}
	return "", nil
}

func ExternalTurnInterruption(store *interactive.Store, storyID, branchID string) (*interactive.TurnInterruptedEvent, error) {
	if pending, err := store.PendingTurnInterruption(storyID, branchID); err != nil || pending != nil {
		return pending, err
	}
	snap, err := store.Snapshot(storyID, branchID)
	if err != nil {
		return nil, err
	}
	if idx := slices.IndexFunc(snap.PendingPlayerInputs, func(in interactive.PlayerInputAcceptedEvent) bool {
		return strings.HasPrefix(in.AgentOperationID, externalGameOperationPrefix)
	}); idx >= 0 {
		in := snap.PendingPlayerInputs[idx]
		return &interactive.TurnInterruptedEvent{ID: in.ID + "-interrupted", PlayerInputID: in.ID, UserMessage: in.Text, BranchID: branchID, Reason: "external_runtime_interrupted"}, nil
	}
	return nil, nil
}

func CompactExternal(ctx context.Context, cfg ExternalTurnConfig) (agentcompaction.Result, error) {
	c := cfg.Conversation
	cfg.Request.Message = "Maintain the current story context."
	snap, err := c.store.Snapshot(c.storyID, c.branchID)
	if err != nil {
		return agentcompaction.Result{}, err
	}
	if snap.CurrentTurn == nil {
		return agentcompaction.Result{}, errors.New("Game context maintenance requires a completed turn")
	}
	turn := &ExternalTurn{config: cfg, ctx: ctx}
	input, err := turn.prepareInput(ctx, external.OperationCompact)
	if err != nil {
		return agentcompaction.Result{}, err
	}
	sessionKey, obs := cfg.Config.ProjectID+"/"+c.storyID+"/"+c.branchID, &external.MaintenanceObserver{Append: c.AppendDisplayEvent, EmitEvent: cfg.Emit}
	if !external.ProviderCompactionSupported(cfg.Runtime.Selection.Kind) {
		return external.CompactThroughCheckpoint(ctx, cfg.Runtime, sessionKey, input, turn.inputLimit(), turn.media().Resolve, nil, turn.runHistoryPreparation, obs)
	}
	res, err := cfg.Runtime.Compact(ctx, external.SessionRequest{Key: sessionKey, Boundary: gameRuntimeBoundary(snap), Input: input, Prepare: turn.prepareRuntimeInput}, obs)
	err = errors.Join(err, turn.recordUsage(res.Usage))
	if err == nil && !obs.Completed {
		err = errors.New("runtime did not acknowledge Game context compaction")
	}
	return agentcompaction.Result{Triggered: obs.Completed, RuntimeManaged: true}, err
}

func (turn *ExternalTurn) runHistoryPreparation(ctx context.Context, prep external.HistoryPreparation) (external.Input, error) {
	var usageErr error
	prep.AddUsage = func(u *agentschema.TokenUsage) { usageErr = turn.recordUsage(u) }
	prepare := turn.config.PrepareHistory
	if prepare == nil {
		prepare = func(ctx context.Context, p external.HistoryPreparation) (external.Input, error) {
			return p.Prepare(ctx)
		}
	}
	input, err := prepare(ctx, prep)
	if err == nil {
		err = usageErr
	}
	return input, err
}

func (turn *ExternalTurn) send(ev agentrun.Event) {
	if turn.config.Emit == nil {
		return
	}
	if src, ok := ev.Data.(map[string]any); ok {
		data := maps.Clone(src)
		if data == nil {
			data = map[string]any{}
		}
		data["run_id"], data["operation_id"], data["cycle"] = string(turn.identity.OperationID), string(turn.identity.OperationID), turn.identity.Cycle
		ev.Data = data
	}
	turn.config.Emit(ev)
}

func (turn *ExternalTurn) prepareRuntimeInput(ctx context.Context, src external.Input, adapter external.Adapter) (external.Input, error) {
	return turn.runHistoryPreparation(ctx, external.HistoryPreparation{Input: src, Adapter: adapter, ProviderInputMaxBytes: turn.inputLimit(), ResolveMedia: turn.media().Resolve})
}

func (turn *ExternalTurn) inputLimit() int {
	return config.ResolveAgentContext(&turn.config.Config, config.AgentKindInteractiveStory).MaxProviderInputBytes
}

func (turn *ExternalTurn) media() external.MediaProjection {
	resolver, _ := turn.config.Conversation.ToolArtifactStore().(agenttool.ToolArtifactPathResolver)
	return external.MediaProjection{Root: turn.config.Config.ProjectStoreDir, Scope: attachment.StoryScope(turn.config.Conversation.storyID), Artifacts: resolver}
}

func (turn *ExternalTurn) recordUsage(usage *agentschema.TokenUsage) error {
	if usage == nil {
		return nil
	}
	return turn.appendRuntimeDisplay(external.UsageDisplay(usage))
}

func gameRuntimeBoundary(snap interactive.Snapshot) string {
	head := ""
	if snap.CurrentTurn != nil {
		head = snap.CurrentTurn.ID
	}
	return fmt.Sprintf("%s/%d", head, snap.ContextRevision)
}

func externalGameMessages(messages []*agentschema.Message) []external.Message {
	res := make([]external.Message, 0, len(messages))
	for _, m := range messages {
		if m == nil {
			continue
		}
		p := external.Message{Role: string(m.Role), Text: m.Content, Attachments: m.Attachments, Cursor: uint64(len(res) + 1)}
		if m.Role == agentschema.ToolRole {
			p.Role, p.Text, p.ToolImages, p.Attachments = "user", "Confirmed tool observation ("+m.ToolName+"):\n"+m.Content, m.Attachments, nil
		}
		if strings.TrimSpace(p.Text) != "" || len(p.Attachments)+len(p.ToolImages) > 0 {
			res = append(res, p)
		}
	}
	return res
}
