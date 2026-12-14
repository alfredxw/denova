package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	agentattachment "denova/internal/agents/attachment"
	agentplan "denova/internal/agents/plan"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/toolresult"

	"github.com/alfredxw/denova/agent"
	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const interactiveContentReclassifiedEvent = "interactive_content_reclassified"

// PublicEventProjector converts the reusable Agent event vocabulary into Denova
// task/SSE and display transcript projections.
type PublicEventProjector struct {
	mu                      sync.Mutex
	conversation            Conversation
	request                 ChatRequest
	options                 agentrun.Options
	emit                    func(agentrun.Event)
	recorder                *displayEventRecorder
	plan                    *agentplan.Parser
	content                 strings.Builder
	thinking                strings.Builder
	usage                   *runTokenUsageCollector
	generatedBytes          int
	flushed                 bool
	terminal                bool
	compaction              publicCompactionBinder
	toolInputs              map[string]publicToolInput
	interactions            map[string]publicInteraction
	nestedContent           map[string]*strings.Builder
	nestedThinking          map[string]*strings.Builder
	runID                   string
	runStartedAt            time.Time
	runSummarized           bool
	interactive             publicInteractiveOutput
	explicitSkillsProjected bool
	previews                map[string]*publicResponsePreview
}

type publicToolInput struct {
	providerCallID, parentCallID, name string
	index                              int
	descriptor                         *agenttool.ToolDescriptor
	arguments                          *strings.Builder
	targetEmitted                      bool
}

type publicInteraction struct {
	request agentinteraction.InteractionRequest
	data    map[string]any
}

type publicCompactionBinder interface {
	BindAgentCompaction(*agentcompaction.CompactionState) error
}

type publicResponsePreview struct {
	ordinal, contentStart, thinkingStart int
	segments                             map[string]bool // true for tool input, false for prose
}

type publicInteractiveOutput struct {
	active, candidate, reclassified bool
	provisional                     strings.Builder
	meta                            agentEventMetadata
}

func NewPublicEventProjector(conversation Conversation, request ChatRequest, options agentrun.Options, emit func(agentrun.Event)) *PublicEventProjector {
	p := &PublicEventProjector{
		conversation: conversation, request: request, options: options, emit: emit,
		toolInputs: make(map[string]publicToolInput), interactions: make(map[string]publicInteraction),
		nestedContent: make(map[string]*strings.Builder), nestedThinking: make(map[string]*strings.Builder),
		previews: make(map[string]*publicResponsePreview),
	}
	p.compaction, _ = conversation.(publicCompactionBinder)
	p.recorder = newDisplayEventRecorder(conversation, displayEventRecorderOptions{SuppressRootAssistantSegments: request.PlanMode})
	return p
}

func (p *PublicEventProjector) SetEmit(emit func(agentrun.Event)) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.emit = emit
	p.mu.Unlock()
}

func (p *PublicEventProjector) EmitProduct(event agentrun.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.emitEvent(event)
}

func (p *PublicEventProjector) Project(event agentevent.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.projectLocked(event, agentevent.EventSource{}, "")
}

func (p *PublicEventProjector) projectLocked(event agentevent.Event, inherited agentevent.EventSource, parentCallID string) {
	p.bindRunIDLocked(event.RunID)
	meta := p.metadata(event.RunID, inherited, parentCallID)
	switch payload := event.Payload.(type) {
	case agentevent.NestedEvent:
		child := payload.Child
		child.RunID = event.RunID
		p.projectLocked(child, inheritedEventSource(payload.Source, inherited), firstNonEmpty(payload.ParentCallID, parentCallID))
	case agentevent.RunAccepted, agentevent.RunStarted, agentevent.SessionCleared, agentevent.ContextLimitReached:
	case agentevent.AssistantDelta:
		meta = p.metadata(event.RunID, inheritedEventSource(payload.Source, inherited), parentCallID)
		meta.ResponseOrdinal = payload.ResponseOrdinal
		p.beginPreview(meta)
		content := payload.Delta
		if !meta.SubAgent && !payload.DisplayOnly {
			p.generatedBytes += len(payload.Delta)
		}
		if p.plan != nil && !meta.SubAgent && !payload.DisplayOnly {
			content = p.plan.Push(content)
		}
		if content == "" || p.projectInteractiveAssistantDeltaLocked(meta, payload.DisplayOnly, content) {
			return
		}
		if !payload.DisplayOnly {
			p.outputBuilder(meta, false).WriteString(content)
		}
		p.emitEvent(agentrun.Event{Type: "chunk", Data: meta.appendTo(map[string]any{"content": content})})
	case agentevent.ThinkingDelta:
		meta = p.metadata(event.RunID, inheritedEventSource(payload.Source, inherited), parentCallID)
		meta.ResponseOrdinal = payload.ResponseOrdinal
		p.beginPreview(meta)
		if payload.Delta != "" {
			if !payload.DisplayOnly {
				p.outputBuilder(meta, true).WriteString(payload.Delta)
			}
			p.emitEvent(agentrun.Event{Type: "thinking", Data: meta.appendTo(map[string]any{"content": payload.Delta})})
		}
	case agentevent.AssistantFinal:
		if !meta.SubAgent {
			p.finishInteractiveResponseLocked(nil)
		}
		contentBuf := p.outputBuilder(meta, false)
		if content := missingPublicOutputSuffix(contentBuf.String(), payload.Content); content != "" {
			contentBuf.WriteString(content)
			if !meta.SubAgent {
				p.generatedBytes += len(content)
			}
			p.emitEvent(agentrun.Event{Type: "chunk", Data: meta.appendTo(map[string]any{"content": content})})
		}
		thinkingBuf := p.outputBuilder(meta, true)
		if thinking := missingPublicOutputSuffix(thinkingBuf.String(), payload.Thinking); thinking != "" {
			thinkingBuf.WriteString(thinking)
			p.emitEvent(agentrun.Event{Type: "thinking", Data: meta.appendTo(map[string]any{"content": thinking})})
		}
	case agentevent.ModelCompleted:
		meta = p.metadata(event.RunID, inheritedEventSource(payload.Source, inherited), parentCallID)
		p.finishInteractiveResponseLocked(payload.RequestedTools)
		p.recorder.completeModelStep(meta, len(payload.RequestedTools) > 0)
		delete(p.previews, meta.SubAgentSessionID)
		if p.usage == nil {
			p.usage = newRunTokenUsageCollector(event.RunID, p.options.AgentKind)
		}
		calls := make([]agentschema.ToolCall, len(payload.RequestedTools))
		for i, name := range payload.RequestedTools {
			calls[i] = agentschema.ToolCall{Function: agentschema.FunctionCall{Name: name}}
		}
		usage := payload.Usage
		p.usage.AddMessage(&agentschema.Message{Role: agentschema.Assistant, ToolCalls: calls, ResponseMeta: &agentschema.ResponseMeta{FinishReason: payload.FinishReason, Usage: &usage}})
	case agentevent.ModelRetry:
		p.projectRetry(p.metadata(event.RunID, inheritedEventSource(payload.Source, inherited), parentCallID), payload)
	case agentevent.ContextNormalized:
		p.emitEvent(agentrun.Event{Type: "context_normalizer", Data: meta.appendTo(map[string]any{
			"status": "repaired", "context_normalizer_repair_count": payload.RepairCount,
			"messages_before": payload.MessagesBefore, "messages_after": payload.MessagesAfter,
		})})
	case agentevent.ToolInputStarted:
		meta = p.metadata(event.RunID, inheritedEventSource(payload.Source, inherited), parentCallID)
		p.beginPreview(meta)
		p.observeInteractiveToolLocked(meta, payload.Name)
		if agentplan.EmitToolRunning(payload.Name, meta.planMetadata(), planEventEmitter(p.emitEvent)) {
			return
		}
		if _, exists := p.toolInputs[payload.CallID]; exists {
			return
		}
		providerID := firstNonEmpty(payload.ProviderCallID, payload.CallID)
		p.toolInputs[payload.CallID] = publicToolInput{providerCallID: providerID, parentCallID: payload.ParentCallID, name: payload.Name, index: payload.Index, descriptor: payload.Descriptor, arguments: &strings.Builder{}}
		data := meta.appendTo(map[string]any{"id": payload.CallID, "provider_call_id": providerID, "name": payload.Name, "index": payload.Index, "args": ""})
		if payload.ParentCallID != "" {
			data["parent_call_id"] = payload.ParentCallID
		}
		appendToolDescriptorProjection(data, payload.Descriptor)
		p.emitEvent(agentrun.Event{Type: "tool_call", Data: data})
	case agentevent.ToolInputDelta:
		meta = p.metadata(event.RunID, inheritedEventSource(payload.Source, inherited), parentCallID)
		if agentplan.IsToolName(payload.Name) || payload.Delta == "" {
			return
		}
		input, exists := p.toolInputs[payload.CallID]
		if !exists {
			providerID := firstNonEmpty(payload.ProviderCallID, payload.CallID)
			input = publicToolInput{providerCallID: providerID, name: payload.Name, arguments: &strings.Builder{}}
			p.emitEvent(agentrun.Event{Type: "tool_call", Data: meta.appendTo(map[string]any{"id": payload.CallID, "provider_call_id": providerID, "name": payload.Name, "args": ""})})
		}
		input.providerCallID, input.name = firstNonEmpty(payload.ProviderCallID, input.providerCallID), firstNonEmpty(payload.Name, input.name)
		if input.arguments == nil {
			input.arguments = &strings.Builder{}
		}
		input.arguments.WriteString(payload.Delta)
		if !input.targetEmitted {
			if target := toolresult.TargetFromArguments(input.arguments.String()); target != "" {
				input.targetEmitted = true
				p.emitEvent(agentrun.Event{Type: "tool_target", Data: meta.appendTo(map[string]any{"id": payload.CallID, "provider_call_id": input.providerCallID, "name": input.name, "index": input.index, "target": target})})
			}
		}
		p.toolInputs[payload.CallID] = input
		p.emitEvent(agentrun.Event{Type: "tool_args_delta", Data: meta.appendTo(map[string]any{"id": payload.CallID, "provider_call_id": input.providerCallID, "name": input.name, "index": input.index, "delta": payload.Delta})})
	case agentevent.ToolStarted:
		meta = p.metadata(event.RunID, inheritedEventSource(payload.Source, inherited), parentCallID)
		p.observeInteractiveToolLocked(meta, payload.Name)
		arguments := string(payload.Arguments)
		if handled, ok := agentplan.EmitToolCall(payload.Name, arguments, meta.planMetadata(), planEventEmitter(p.emitEvent)); handled {
			if ok && p.plan != nil {
				p.plan.NoteSuccessfulBlock()
			}
			return
		}
		input, streamed := p.toolInputs[payload.CallID]
		if !streamed {
			input = publicToolInput{providerCallID: firstNonEmpty(payload.ProviderCallID, payload.CallID), name: payload.Name, index: payload.Index, descriptor: payload.Descriptor, arguments: &strings.Builder{}}
			data := meta.appendTo(map[string]any{"id": payload.CallID, "provider_call_id": input.providerCallID, "name": payload.Name, "index": payload.Index, "args": arguments})
			if target := toolresult.TargetFromArguments(arguments); target != "" {
				data["target"], input.targetEmitted = target, true
			}
			appendToolDescriptorProjection(data, payload.Descriptor)
			p.emitEvent(agentrun.Event{Type: "tool_call", Data: data})
		}
		input.providerCallID = firstNonEmpty(payload.ProviderCallID, input.providerCallID)
		if payload.Descriptor != nil {
			input.descriptor = payload.Descriptor
		}
		input.index = payload.Index
		if input.arguments == nil {
			input.arguments = &strings.Builder{}
		}
		if input.arguments.Len() == 0 && arguments != "" {
			input.arguments.WriteString(arguments)
		}
		if streamed && !input.targetEmitted {
			if target := toolresult.TargetFromArguments(arguments); target != "" {
				input.targetEmitted = true
				p.emitEvent(agentrun.Event{Type: "tool_target", Data: meta.appendTo(map[string]any{"id": payload.CallID, "provider_call_id": input.providerCallID, "name": payload.Name, "index": payload.Index, "target": target})})
			}
		}
		p.toolInputs[payload.CallID] = input
		data := meta.appendTo(map[string]any{"id": payload.CallID, "provider_call_id": input.providerCallID, "name": payload.Name, "index": payload.Index})
		if input.parentCallID != "" {
			data["parent_call_id"] = input.parentCallID
		}
		appendToolDescriptorProjection(data, input.descriptor)
		p.emitEvent(agentrun.Event{Type: "tool_started", Data: data})
	case agentevent.ToolProgress:
		meta = p.metadata(event.RunID, inheritedEventSource(payload.Source, inherited), parentCallID)
		data := meta.appendTo(map[string]any{"id": payload.CallID, "provider_call_id": firstNonEmpty(payload.ProviderCallID, payload.CallID), "name": payload.Name, "index": payload.Index, "delta": payload.Delta})
		if parent := p.toolInputs[payload.CallID].parentCallID; parent != "" {
			data["parent_call_id"] = parent
		}
		appendToolDescriptorProjection(data, payload.Descriptor)
		p.emitEvent(agentrun.Event{Type: "tool_progress", Data: data})
	case agentevent.ToolFinished:
		p.projectToolFinishedLocked(p.metadata(event.RunID, inheritedEventSource(payload.Source, inherited), parentCallID), payload)
	case agentevent.ArtifactProduced:
		if meta.SubAgent {
			p.emitEvent(agentrun.Event{Type: "subagent_artifact", Data: meta.appendTo(map[string]any{"call_id": payload.CallID, "artifact": payload.Artifact})})
		}
	case agentevent.EventStreamGap:
		p.emitEvent(agentrun.Event{Type: "agent_event_stream_gap", Data: meta.appendTo(map[string]any{"dropped": payload.Dropped, "resume_after": payload.ResumeAfter})})
	case agentevent.GoalUpdated:
		s := payload.State
		p.emitEvent(agentrun.Event{Type: "goal_updated", Data: meta.appendTo(map[string]any{
			"schema": "agent.goal.v1", "present": payload.Present, "id": s.ID, "objective": s.Objective, "status": s.Status,
			"revision": s.Revision, "report": s.Report, "created_at": s.CreatedAt, "updated_at": s.UpdatedAt, "active_since": s.ActiveSince, "active_duration_millis": s.ActiveDurationMillis,
		})})
	case agentevent.GoalEvaluationFailed:
		p.emitEvent(agentrun.Event{Type: "goal_evaluation_failed", Data: meta.appendTo(map[string]any{
			"code": payload.Code, "goal_id": payload.GoalID, "goal_revision": payload.GoalRevision,
			"message": "目标完成度评估失败，目标仍保持进行中；请重试或继续执行。 / Goal completion evaluation failed; the goal remains active. Retry or continue execution.", "detail": payload.Detail,
		})})
	case agentevent.TodoUpdated:
		items := make([]map[string]any, len(payload.State.Items))
		for i, it := range payload.State.Items {
			items[i] = map[string]any{"id": it.ID, "text": it.Text, "status": it.Status}
		}
		p.emitEvent(agentrun.Event{Type: "todo_updated", Data: meta.appendTo(map[string]any{"schema": "agent.todo.v1", "revision": payload.State.Revision, "items": items})})
	case agentevent.InteractionRequested:
		projected := projectInteractionRequested(payload.Request, meta)
		data, _ := projected.Data.(map[string]any)
		p.interactions[payload.Request.ID] = publicInteraction{request: payload.Request, data: maps.Clone(data)}
		p.emitEvent(projected)
	case agentevent.InteractionResolved:
		status := "answered"
		if payload.Resolution.Cancelled || payload.Resolution.Permission == agentinteraction.PermissionDeny {
			status = "cancelled"
		}
		interaction := p.interactions[payload.ID]
		delete(p.interactions, payload.ID)
		data := maps.Clone(interaction.data)
		if data == nil {
			data = meta.appendTo(map[string]any{"schema": "ask.pending.v1", "id": payload.ID, "tool_call_id": payload.ID, "agent_kind": meta.AgentKind, "questions": []map[string]any{}})
		}
		data["status"] = status
		if answers := projectInteractionAnswers(interaction.request, payload.Resolution); len(answers) > 0 {
			data["answers"] = answers
		}
		p.emitEvent(agentrun.Event{Type: "ask_resolved", Data: data})
	case agentevent.CompactionStarted:
		action, phase := "compact", "agent"
		if payload.Remove {
			action = "remove"
		}
		if payload.Automatic {
			phase = "model_step"
		}
		p.emitEvent(agentrun.Event{Type: "context_compaction", Data: meta.appendTo(compactionMetricsData(map[string]any{"id": payload.ID, "phase": phase, "status": "started", "action": action}, payload.Metrics))})
	case agentevent.CompactionCommitted:
		if p.compaction != nil {
			state := payload.State
			if err := p.compaction.BindAgentCompaction(&state); err != nil {
				slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] bind committed Compaction projection failed id=%s revision=%d err=%v", state.ID, state.Revision, err))
			}
		}
		phase := "agent"
		if payload.Automatic {
			phase = "model_step"
		}
		metrics := payload.Metrics
		metrics.SourceMessageCount = payload.State.SourceMessageCount
		p.emitEvent(agentrun.Event{Type: "context_compaction", Data: meta.appendTo(compactionMetricsData(map[string]any{
			"id": payload.State.ID, "phase": phase, "status": "completed", "summary": payload.State.Summary, "tokens_after": payload.State.TokensAfter, "revision": int(payload.State.Revision),
		}, metrics))})
	case agentevent.CompactionRemoved:
		if p.compaction != nil {
			if err := p.compaction.BindAgentCompaction(nil); err != nil {
				slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] clear removed Compaction projection failed id=%s revision=%d err=%v", payload.ID, payload.Revision, err))
			}
		}
		p.emitEvent(agentrun.Event{Type: "context_compaction", Data: meta.appendTo(map[string]any{"id": payload.ID, "phase": "agent", "status": "removed", "revision": payload.Revision})})
	case agentevent.CompactionFailed:
		p.emitEvent(agentrun.Event{Type: "context_compaction", Data: meta.appendTo(compactionMetricsData(map[string]any{"id": payload.ID, "phase": "model_step", "status": "failed", "reason": payload.Reason, "consecutive_failures": payload.ConsecutiveFailures, "failure_fuse_open": payload.FailureFuseOpen}, payload.Metrics))})
	case agentevent.CompactionSkipped:
		p.emitEvent(agentrun.Event{Type: "context_compaction", Data: meta.appendTo(compactionMetricsData(map[string]any{"id": payload.ID, "phase": "model_step", "status": "skipped", "skipped_reason": payload.Reason, "consecutive_failures": payload.ConsecutiveFailures, "failure_fuse_open": payload.FailureFuseOpen}, payload.Metrics))})
	case agentevent.RunSettled:
		if meta.SubAgent {
			p.emitEvent(agentrun.Event{Type: "subagent_settled", Data: meta.appendTo(map[string]any{"status": payload.Status, "reason": payload.Reason})})
			delete(p.nestedContent, nestedEventKey(meta))
			delete(p.nestedThinking, nestedEventKey(meta))
			return
		}
		p.finishInteractiveResponseLocked(nil)
	}
}

func (p *PublicEventProjector) projectToolFinishedLocked(meta agentEventMetadata, payload agentevent.ToolFinished) {
	input := p.toolInputs[payload.CallID]
	delete(p.toolInputs, payload.CallID)
	data := meta.appendTo(map[string]any{"id": payload.CallID, "provider_call_id": firstNonEmpty(payload.ProviderCallID, input.providerCallID, payload.CallID), "name": payload.Name, "index": payload.Index, "content": payload.Result})
	if input.parentCallID != "" {
		data["parent_call_id"] = input.parentCallID
	}
	descriptor := payload.Descriptor
	if descriptor == nil {
		descriptor = input.descriptor
	}
	appendToolDescriptorProjection(data, descriptor)
	if proj := payload.Projection; proj == nil {
		data["status"] = "success"
		if payload.IsError {
			data["status"] = "error"
		}
	} else {
		data["content"] = firstNonEmpty(proj.DisplayContent, proj.ModelContent, "(无返回内容)")
		data["status"], data["synthetic_reason"] = string(proj.Status), string(proj.SyntheticReason)
		data["model_truncated"], data["display_truncated"], data["target"] = proj.Metadata.ModelTruncated, proj.Metadata.DisplayTruncated, proj.Metadata.Target
		data["tool_result_original_tokens"] = toolresult.EstimatedTokens(int64(proj.Metadata.OriginalModelBytes))
		data["tool_result_inline_tokens"] = toolresult.EstimatedTokens(int64(proj.Metadata.ReturnedModelBytes))
		data["tool_result_retention_mode"] = string(proj.ResultRetention)
		if proj.ContextHints != nil {
			data["tool_result_context_value"], data["tool_result_recovery_kind"] = string(proj.ContextHints.ContextValue), string(proj.ContextHints.Recovery.Kind)
		}
		data["artifact_count"] = len(proj.Artifacts)
		if persist := proj.Metadata.ArtifactPersistence; persist != nil {
			data["artifact_persist_attempted"], data["artifact_persist_complete"], data["artifact_persist_failure_reason"] = persist.Attempted, persist.Complete, persist.FailureReason
			if persist.Attempted && !persist.Complete {
				data["artifact_persist_failure_count"] = 1
			}
		}
		if proj.Status == agentschema.ToolResultSuccess && isWorkspaceArtifactRead(payload.Name, proj.Metadata.Target) {
			data["artifact_reread_count"] = 1
		}
		domainPayload := proj.ModelContent
		if len(proj.Details) != 0 && json.Valid(proj.Details) {
			domainPayload = string(proj.Details)
		}
		for _, w := range ProjectToolResult(p.options.ProjectID, payload.Name, domainPayload, data, func(ev agentrun.Event) {
			ev.Data = meta.appendTo(ev.Data.(map[string]any))
			p.emitEvent(ev)
		}) {
			slog.WarnContext(context.Background(), "[agent-public-runtime] project ToolResult display data failed", "tool", payload.Name, "error", w)
		}
	}
	if p.usage != nil {
		p.usage.NoteToolResult(payload.Name)
	}
	p.emitEvent(agentrun.Event{Type: "tool_result", Data: data})
}

func (p *PublicEventProjector) ProjectRunStarted(runID string, cycle int, commandID, delivery string, startedAt time.Time) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bindRunIDLocked(runID)
	p.recorder.cycle = cycle
	if !startedAt.IsZero() && (p.runStartedAt.IsZero() || startedAt.Before(p.runStartedAt)) {
		p.runStartedAt = startedAt.UTC()
	}
	delivery = strings.TrimSpace(delivery)
	if delivery == "start" {
		delivery = "start_turn"
	}
	data := map[string]any{"command_id": strings.TrimSpace(commandID), "delivery": delivery, "message": p.request.Message, "operation_id": strings.TrimSpace(runID), "run_id": strings.TrimSpace(runID), "cycle": cycle}
	if files := agentattachment.Descriptors(p.request.AttachedFiles); len(files) > 0 {
		data["attachments"] = files
	}
	if !p.runStartedAt.IsZero() {
		data["run_started_at"] = p.runStartedAt.Format(time.RFC3339Nano)
	}
	p.emitEvent(agentrun.Event{Type: "agent_cycle_started", Data: data})
}

func (p *PublicEventProjector) ProjectPreparedContext(run agentschema.RunView, prepared AgentContextPreparation) {
	if p == nil || len(prepared.ExplicitSkills) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.explicitSkillsProjected {
		return
	}
	p.explicitSkillsProjected = true
	p.bindRunIDLocked(run.ID)
	p.recorder.cycle = run.Cycle
	meta := p.rootMetadata()
	for i, inv := range prepared.ExplicitSkills {
		name := strings.TrimSpace(inv.Name)
		if name == "" {
			continue
		}
		args, err := json.Marshal(map[string]string{"name": name})
		if err != nil {
			continue
		}
		callID := fmt.Sprintf("%s-cycle-%03d-explicit-skill-%02d", firstNonEmpty(p.runID, "run"), run.Cycle, i+1)
		p.emitEvent(agentrun.Event{Type: "tool_call", Data: meta.appendTo(map[string]any{"id": callID, "provider_call_id": callID, "name": "skill", "args": string(args)})})
		p.emitEvent(agentrun.Event{Type: "tool_result", Data: meta.appendTo(map[string]any{"id": callID, "provider_call_id": callID, "name": "skill", "status": "success", "content": inv.Instructions})})
	}
}

func (p *PublicEventProjector) Flush() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.recorder.finalizeCycle(agentschema.ResultCompleted)
	p.flushLocked()
}

func (p *PublicEventProjector) SummarizeRun(status agent.ResultStatus) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.recorder.finalizeCycle(status)
	p.flushLocked()
	p.emitExecutionSummaryLocked(status)
}

func (p *PublicEventProjector) Finalize(status agent.ResultStatus, reason string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.recorder.finalizeCycle(status)
	p.flushLocked()
	if p.terminal {
		return
	}
	p.terminal = true
	if status == agentschema.ResultAborted && strings.TrimSpace(reason) == agentrun.AbortReasonUserRequested {
		markInterruptionIfNeeded(p.conversation, p.request.Message, p.content.String(), reason)
	}
	p.emitExecutionSummaryLocked(status)
	switch status {
	case agentschema.ResultCompleted:
		p.emitEvent(agentrun.Event{Type: "done", Data: map[string]string{}})
	case agentschema.ResultAborted:
		p.emitEvent(agentrun.NewAbortedEvent(reason))
	case agentschema.ResultSuspended:
		p.emitEvent(agentrun.Event{Type: "suspended", Data: map[string]string{"reason": reason}})
	default:
		data := map[string]string{"message": reason}
		if agentmodel.IsModelIncompleteTerminalReason(reason) || reason == agentschema.ModelImageInputRejectedReason || reason == agentschema.ModelRequestTooLargeReason {
			data["code"] = reason
		}
		p.emitEvent(agentrun.Event{Type: "error", Data: data})
	}
}

func (p *PublicEventProjector) Output() (string, string) {
	if p == nil {
		return "", ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.content.String(), p.thinking.String()
}

func (p *PublicEventProjector) TerminalProjected() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.terminal
}

func (p *PublicEventProjector) bindRunIDLocked(runID string) {
	if runID = strings.TrimSpace(runID); runID != "" && p.runID == "" {
		p.runID = runID
	}
	if p.request.PlanMode && p.plan == nil && p.runID != "" {
		p.plan = agentplan.NewParser(p.rootMetadata().planMetadata(), planEventEmitter(p.emitEvent))
	}
}

func (p *PublicEventProjector) emitExecutionSummaryLocked(status agent.ResultStatus) {
	if p.runSummarized || p.runStartedAt.IsZero() || strings.TrimSpace(p.runID) == "" {
		return
	}
	p.runSummarized = true
	finishedAt := time.Now().UTC()
	duration := max(0, finishedAt.Sub(p.runStartedAt))
	p.emitEvent(agentrun.Event{Type: "execution_summary", Data: map[string]any{
		"run_id": p.runID, "run_started_at": p.runStartedAt.Format(time.RFC3339Nano),
		"run_finished_at": finishedAt.Format(time.RFC3339Nano), "duration_ms": duration.Milliseconds(), "status": string(status),
	}})
}

func (p *PublicEventProjector) flushLocked() {
	if p.flushed {
		return
	}
	p.flushed = true
	if p.plan != nil {
		if remainder := p.plan.Flush(); remainder != "" {
			p.emitEvent(agentrun.Event{Type: "chunk", Data: p.rootMetadata().appendTo(map[string]any{"content": remainder})})
		}
	}
	if p.usage != nil {
		p.usage.EmitIfAny(p.emitEvent, p.generatedBytes)
	}
}

func (p *PublicEventProjector) emitEvent(event agentrun.Event) {
	meta := eventMetadataFromData(event.Data)
	if preview := p.previews[meta.SubAgentSessionID]; preview != nil && preview.ordinal > 0 {
		if data, ok := event.Data.(map[string]any); ok {
			data["response_ordinal"] = preview.ordinal
		}
	}
	if p.recorder != nil {
		if data, ok := event.Data.(map[string]any); ok && p.recorder.cycle > 0 && event.DataString("run_id") == p.runID {
			data["agent_cycle"] = p.recorder.cycle
		}
		p.recorder.Record(event)
	}
	if preview := p.previews[meta.SubAgentSessionID]; preview != nil {
		if id := event.DataString("display_segment_id"); id != "" {
			preview.segments[id] = false
		}
		if event.Type == "tool_call" {
			preview.segments[event.DataString("id")] = true
		}
	}
	if p.emit != nil {
		p.emit(event)
	}
}

func (p *PublicEventProjector) outputBuilder(meta agentEventMetadata, thinking bool) *strings.Builder {
	if !meta.SubAgent {
		if thinking {
			return &p.thinking
		}
		return &p.content
	}
	outputs := p.nestedContent
	if thinking {
		outputs = p.nestedThinking
	}
	key := nestedEventKey(meta)
	if out := outputs[key]; out != nil {
		return out
	}
	out := &strings.Builder{}
	outputs[key] = out
	return out
}

func (p *PublicEventProjector) rootMetadata() agentEventMetadata {
	return p.metadata(firstNonEmpty(p.runID, p.options.TaskID), agentevent.EventSource{Name: p.options.RootAgentName}, "")
}

func (p *PublicEventProjector) metadata(runID string, source agentevent.EventSource, parentCallID string) agentEventMetadata {
	name := firstNonEmpty(source.Name, p.options.RootAgentName)
	path := append([]string(nil), source.Path...)
	if len(path) == 0 && name != "" {
		path = []string{name}
	}
	root := strings.TrimSpace(p.options.RootAgentName)
	subAgent := len(path) > 1 || (root != "" && name != "" && name != root)
	meta := agentEventMetadata{
		RunID: firstNonEmpty(runID, p.options.TaskID), AgentKind: p.options.AgentKind,
		AgentName: name, RootAgentName: root, RunPath: path, SubAgent: subAgent, ParentCallID: strings.TrimSpace(parentCallID),
	}
	if p.recorder != nil && p.recorder.cycle > 0 && meta.RunID == p.runID {
		meta.AgentCycle = p.recorder.cycle
	}
	if subAgent {
		meta.SubAgentSessionID, meta.SubAgentType = strings.TrimSpace(source.InvocationID), firstNonEmpty(source.InvocationType, name)
	}
	return meta
}

func (p *PublicEventProjector) beginPreview(meta agentEventMetadata) {
	if existing := p.previews[meta.SubAgentSessionID]; existing != nil {
		if meta.ResponseOrdinal > 0 {
			existing.ordinal = meta.ResponseOrdinal
		}
		return
	}
	p.previews[meta.SubAgentSessionID] = &publicResponsePreview{
		ordinal: meta.ResponseOrdinal, contentStart: p.outputBuilder(meta, false).Len(),
		thinkingStart: p.outputBuilder(meta, true).Len(), segments: make(map[string]bool),
	}
}

func (p *PublicEventProjector) projectRetry(meta agentEventMetadata, retry agentevent.ModelRetry) {
	preview := p.previews[meta.SubAgentSessionID]
	discard := []string{}
	if preview != nil {
		for id, isTool := range preview.segments {
			if isTool || retry.OutputState != agentmodel.ModelOutputComplete {
				discard = append(discard, id)
				delete(p.toolInputs, id)
				delete(p.recorder.pendingTools, id)
			}
		}
		if retry.OutputState != agentmodel.ModelOutputComplete {
			truncateBuilder(p.outputBuilder(meta, false), preview.contentStart)
			truncateBuilder(p.outputBuilder(meta, true), preview.thinkingStart)
			if !meta.SubAgent {
				p.interactive = publicInteractiveOutput{}
			}
		} else if !meta.SubAgent {
			p.finishInteractiveResponseLocked(nil)
		}
	}
	p.recorder.discardPreview(meta, discard, retry.OutputState != agentmodel.ModelOutputComplete)
	delete(p.previews, meta.SubAgentSessionID)
	sort.Strings(discard)
	p.emitEvent(agentrun.Event{Type: "model_retry", Data: meta.appendTo(map[string]any{
		"attempt": retry.Attempt, "max_attempts": retry.MaxAttempts, "delay_ms": retry.Delay.Milliseconds(),
		"reason": retry.Reason, "output_state": string(retry.OutputState), "response_ordinal": retry.ResponseOrdinal,
		"discard_ids": discard, "accepted_content": p.content.String(),
	})})
}

func truncateBuilder(b *strings.Builder, n int) {
	prefix := b.String()[:min(n, b.Len())]
	b.Reset()
	b.WriteString(prefix)
}
