package chat

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	agentattachment "denova/internal/agents/attachment"
	agentinteractive "denova/internal/agents/interactive"
	agentplan "denova/internal/agents/plan"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	"denova/internal/agents/toolresult"
	producttools "denova/internal/agents/tools"
	workspacefs "denova/internal/workspace/fs"

	"github.com/alfredxw/denova/agent"
	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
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
	recorder                displayEventRecorder
	plan                    *agentplan.Parser
	output                  [2]strings.Builder // 0=thinking, 1=assistant
	nested                  map[string]*[2]strings.Builder
	usage                   runTokenUsageCollector
	generatedBytes          int
	flushed, terminal       bool
	tools                   []*publicToolInput
	interactions            map[string]publicInteraction
	runID                   string
	runStartedAt            time.Time
	runSummarized           bool
	interactive             publicInteractiveOutput
	explicitSkillsProjected bool
	previews                map[string]*publicResponsePreview
}

type (
	publicToolInput struct {
		callID, providerCallID, parentCallID, name string
		index                                      int
		meta                                       agentEventMetadata
		descriptor                                 *agenttool.ToolDescriptor
		presentation                               *agenttool.ToolPresentation
		arguments                                  strings.Builder
		targetEmitted                              bool
	}
	publicInteraction struct {
		request agentinteraction.InteractionRequest
		ask     *session.AskInteraction
	}
	publicResponsePreview struct {
		ordinal  int
		start    [2]int // 0=thinking, 1=assistant
		segments map[string]bool
	}
	publicInteractiveOutput struct {
		active, candidate, reclassified bool
		provisional                     strings.Builder
		meta                            agentEventMetadata
	}
	agentEventMetadata struct {
		agentplan.Metadata
		ParentCallID                string
		AgentCycle, ResponseOrdinal int
	}
	runTokenUsageCollector struct {
		calls      []session.TokenUsageCall
		afterTools []string
		emitted    bool
	}
)

func NewPublicEventProjector(conversation Conversation, request ChatRequest, options agentrun.Options, emit func(agentrun.Event)) *PublicEventProjector {
	appender, _ := conversation.(interface {
		AppendDisplayEvent(session.DisplayEvent) error
	})
	return &PublicEventProjector{
		conversation: conversation, request: request, options: options, emit: emit,
		recorder:     displayEventRecorder{appender: appender, suppressRootAssistantSegments: request.PlanMode},
		interactions: map[string]publicInteraction{}, nested: map[string]*[2]strings.Builder{}, previews: map[string]*publicResponsePreview{},
	}
}
func (p *PublicEventProjector) SetEmit(emit func(agentrun.Event)) {
	if p != nil {
		p.mu.Lock()
		p.emit = emit
		p.mu.Unlock()
	}
}
func (p *PublicEventProjector) EmitProduct(event agentrun.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.recorder.recordProduct(event)
	if p.emit != nil {
		p.emit(event)
	}
}
func (p *PublicEventProjector) Project(event agentevent.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.projectLocked(event, agentevent.EventSource{}, "")
}
func (p *PublicEventProjector) tool(callID string, remove bool) *publicToolInput {
	i := slices.IndexFunc(p.tools, func(in *publicToolInput) bool { return in.callID == callID })
	if i < 0 {
		return nil
	}
	in := p.tools[i]
	if remove {
		p.tools = slices.Delete(p.tools, i, i+1)
	}
	return in
}
func (p *PublicEventProjector) emitEvent(meta agentEventMetadata, event agentrun.Event) {
	preview := p.previews[meta.SubAgentSessionID]
	if data, ok := event.Data.(map[string]any); ok {
		if preview != nil && preview.ordinal > 0 {
			data["response_ordinal"] = preview.ordinal
		}
		if p.recorder.cycle > 0 && event.DataString("run_id") == p.runID {
			data["agent_cycle"] = p.recorder.cycle
		}
	}
	if preview != nil {
		if id := event.DataString(displaySegmentIDEventKey); id != "" {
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
func (p *PublicEventProjector) emitMeta(typ string, meta agentEventMetadata, data map[string]any) {
	p.emitEvent(meta, agentrun.Event{Type: typ, Data: meta.appendTo(data)})
}
func (p *PublicEventProjector) emitText(typ string, roleIdx int, meta agentEventMetadata, text string) {
	data := meta.appendTo(map[string]any{"content": text})
	p.recorder.recordText(meta, roleIdx, data, text)
	p.emitEvent(meta, agentrun.Event{Type: typ, Data: data})
}
func (p *PublicEventProjector) emitStreamText(meta agentEventMetadata, roleIdx int, displayOnly bool, text string) {
	if text == "" {
		return
	}
	if !displayOnly {
		p.outputBuilder(meta, roleIdx).WriteString(text)
	}
	p.emitText(segEventNames[roleIdx], roleIdx, meta, text)
}
func (p *PublicEventProjector) emitAsk(meta agentEventMetadata, evType string, ask *session.AskInteraction, includeAllowOther bool) {
	p.recorder.recordAsk(meta, evType, ask)
	p.emitEvent(meta, agentrun.Event{Type: evType, Data: askEventData(ask, meta, includeAllowOther)})
}
func (p *PublicEventProjector) planEmitter(meta agentEventMetadata) func(agentplan.Event) {
	return func(ev agentplan.Event) {
		runEv := agentrun.Event{Type: ev.Type, Data: ev.Data}
		if ev.Type == "proposed_plan" && p.recorder.appender != nil {
			src := p.recorder.source(meta, true)
			p.recorder.flush(src, flushPending|flushSealed, session.DisplayPhaseProgress)
			p.recorder.persistSegment(src.active[segThinking].take(), segThinking, "")
			if content := runEv.DataString("content"); strings.TrimSpace(content) != "" {
				out := baseDisplayEvent(meta, runEv.DataString("id"), ev.Type)
				out.Content, out.Status = content, runEv.DataString("status")
				p.recorder.append(out, ev.Type)
			}
		}
		p.emitEvent(meta, runEv)
	}
}
func (p *PublicEventProjector) projectLocked(event agentevent.Event, inherited agentevent.EventSource, parentCallID string) {
	p.bindRunIDLocked(event.RunID)
	meta := p.metadata(event.RunID, inherited, parentCallID)
	srcMeta := func(src agentevent.EventSource, ord int) agentEventMetadata {
		m := p.metadata(event.RunID, inheritedEventSource(src, inherited), parentCallID)
		m.ResponseOrdinal = ord
		return m
	}
	switch pl := event.Payload.(type) {
	case agentevent.NestedEvent:
		child := pl.Child
		child.RunID = event.RunID
		p.projectLocked(child, inheritedEventSource(pl.Source, inherited), firstNonEmpty(pl.ParentCallID, parentCallID))
	case agentevent.AssistantDelta:
		meta, content := srcMeta(pl.Source, pl.ResponseOrdinal), pl.Delta
		p.beginPreview(meta)
		if !meta.SubAgent && !pl.DisplayOnly {
			p.generatedBytes += len(pl.Delta)
			content = p.plan.Push(content)
		}
		if content != "" && !p.projectInteractiveDelta(meta, pl.DisplayOnly, content) {
			p.emitStreamText(meta, segAssistant, pl.DisplayOnly, content)
		}
	case agentevent.ThinkingDelta:
		meta = srcMeta(pl.Source, pl.ResponseOrdinal)
		p.beginPreview(meta)
		p.emitStreamText(meta, segThinking, pl.DisplayOnly, pl.Delta)
	case agentevent.AssistantFinal:
		if !meta.SubAgent {
			p.finishInteractiveResponse(nil)
		}
		for idx, text := range [2]string{pl.Thinking, pl.Content} {
			if suffix := strings.TrimPrefix(text, p.outputBuilder(meta, idx).String()); text != "" && suffix != text && suffix != "" {
				if idx == segAssistant && !meta.SubAgent {
					p.generatedBytes += len(suffix)
				}
				p.emitStreamText(meta, idx, false, suffix)
			}
		}
	case agentevent.ModelCompleted:
		meta = srcMeta(pl.Source, 0)
		p.finishInteractiveResponse(pl.RequestedTools)
		p.recorder.completeModelStep(meta, len(pl.RequestedTools) > 0)
		delete(p.previews, meta.SubAgentSessionID)
		p.usage.add(pl)
	case agentevent.ModelRetry:
		p.projectRetry(srcMeta(pl.Source, 0), pl)
	case agentevent.ContextNormalized:
		p.emitMeta("context_normalizer", meta, map[string]any{"status": "repaired", "context_normalizer_repair_count": pl.RepairCount, "messages_before": pl.MessagesBefore, "messages_after": pl.MessagesAfter})
	case agentevent.ToolInputStarted:
		meta = srcMeta(pl.Source, 0)
		p.beginPreview(meta)
		p.observeInteractiveTool(meta, pl.Name)
		if !agentplan.EmitToolRunning(pl.Name, meta.Metadata, p.planEmitter(meta)) && p.tool(pl.CallID, false) == nil {
			p.upsertToolInput(meta, pl.CallID, pl.ProviderCallID, pl.ParentCallID, pl.Name, pl.Index, pl.Descriptor, "", false)
		}
	case agentevent.ToolInputDelta:
		meta = srcMeta(pl.Source, 0)
		if !agentplan.IsToolName(pl.Name) && pl.Delta != "" {
			in := p.upsertToolInput(meta, pl.CallID, pl.ProviderCallID, "", pl.Name, -1, nil, pl.Delta, true)
			p.emitMeta("tool_args_delta", meta, map[string]any{"id": pl.CallID, "provider_call_id": in.providerCallID, "name": in.name, "index": in.index, "delta": pl.Delta})
		}
	case agentevent.ToolStarted:
		meta, args := srcMeta(pl.Source, 0), string(pl.Arguments)
		p.observeInteractiveTool(meta, pl.Name)
		if handled, ok := agentplan.EmitToolCall(pl.Name, args, meta.Metadata, p.planEmitter(meta)); handled {
			if ok {
				p.plan.NoteSuccessfulBlock()
			}
			return
		}
		in := p.upsertToolInput(meta, pl.CallID, pl.ProviderCallID, "", pl.Name, pl.Index, pl.Descriptor, args, false)
		p.emitEvent(meta, agentrun.Event{Type: "tool_started", Data: toolEventData(meta, pl.CallID, in.providerCallID, in.parentCallID, pl.Name, pl.Index, in.descriptor)})
	case agentevent.ToolProgress:
		meta, parentID := srcMeta(pl.Source, 0), ""
		if in := p.tool(pl.CallID, false); in != nil {
			parentID = in.parentCallID
		}
		data := toolEventData(meta, pl.CallID, firstNonEmpty(pl.ProviderCallID, pl.CallID), parentID, pl.Name, pl.Index, pl.Descriptor)
		data["delta"] = pl.Delta
		p.emitEvent(meta, agentrun.Event{Type: "tool_progress", Data: data})
	case agentevent.ToolFinished:
		p.projectToolFinished(srcMeta(pl.Source, 0), pl)
	case agentevent.ArtifactProduced:
		if meta.SubAgent {
			p.emitMeta("subagent_artifact", meta, map[string]any{"call_id": pl.CallID, "artifact": pl.Artifact})
		}
	case agentevent.EventStreamGap:
		p.emitMeta("agent_event_stream_gap", meta, map[string]any{"dropped": pl.Dropped, "resume_after": pl.ResumeAfter})
	case agentevent.GoalUpdated:
		s := pl.State
		p.emitMeta("goal_updated", meta, map[string]any{
			"schema": "agent.goal.v1", "present": pl.Present, "id": s.ID, "objective": s.Objective, "status": s.Status, "revision": s.Revision,
			"report": s.Report, "created_at": s.CreatedAt, "updated_at": s.UpdatedAt, "active_since": s.ActiveSince, "active_duration_millis": s.ActiveDurationMillis,
		})
	case agentevent.GoalEvaluationFailed:
		p.emitMeta("goal_evaluation_failed", meta, map[string]any{
			"code": pl.Code, "goal_id": pl.GoalID, "goal_revision": pl.GoalRevision, "detail": pl.Detail,
			"message": "目标完成度评估失败，目标仍保持进行中；请重试或继续执行。 / Goal completion evaluation failed; the goal remains active. Retry or continue execution.",
		})
	case agentevent.TodoUpdated:
		items := slices.Clone(pl.State.Items)
		if items == nil {
			items = []agentevent.TodoItem{}
		}
		p.emitMeta("todo_updated", meta, map[string]any{"schema": "agent.todo.v1", "revision": pl.State.Revision, "items": items})
	case agentevent.InteractionRequested:
		ask := cmp.Or(session.ProjectInteractionRequest(pl.Request, time.Time{}), &session.AskInteraction{Schema: "ask.pending.v1", ID: pl.Request.ID, Kind: session.AskKindQuestion, ToolCallID: pl.Request.ID, Status: session.AskPending, AllowOther: pl.Request.AllowOther})
		ask.AgentKind = meta.AgentKind
		p.interactions[pl.Request.ID] = publicInteraction{pl.Request, ask}
		p.emitAsk(meta, "ask_pending", ask, true)
	case agentevent.InteractionResolved:
		status, inter := session.AskAnswered, p.interactions[pl.ID]
		if pl.Resolution.Cancelled || pl.Resolution.Permission == agentinteraction.PermissionDeny {
			status = session.AskCancelled
		}
		delete(p.interactions, pl.ID)
		ask := *cmp.Or(inter.ask, &session.AskInteraction{Schema: "ask.pending.v1", ID: pl.ID, ToolCallID: pl.ID, AgentKind: meta.AgentKind})
		ask.Status, ask.Answers = status, projectInteractionAnswers(inter.request, pl.Resolution)
		p.emitAsk(meta, "ask_resolved", &ask, inter.ask != nil)
	case agentevent.CompactionStarted:
		action := "compact"
		if pl.Remove {
			action = "remove"
		}
		p.emitCompaction(meta, pl.Automatic, "started", nil, map[string]any{"id": pl.ID, "action": action}, &pl.Metrics)
	case agentevent.CompactionCommitted:
		state, metrics := pl.State, pl.Metrics
		metrics.SourceMessageCount = state.SourceMessageCount
		p.emitCompaction(meta, pl.Automatic, "completed", &state, map[string]any{"id": state.ID, "summary": state.Summary, "tokens_after": state.TokensAfter, "revision": int(state.Revision)}, &metrics)
	case agentevent.CompactionRemoved:
		p.emitCompaction(meta, false, "removed", nil, map[string]any{"id": pl.ID, "revision": pl.Revision}, nil)
	case agentevent.CompactionFailed:
		p.emitCompaction(meta, true, "failed", nil, map[string]any{"id": pl.ID, "reason": pl.Reason, "consecutive_failures": pl.ConsecutiveFailures, "failure_fuse_open": pl.FailureFuseOpen}, &pl.Metrics)
	case agentevent.CompactionSkipped:
		p.emitCompaction(meta, true, "skipped", nil, map[string]any{"id": pl.ID, "skipped_reason": pl.Reason, "consecutive_failures": pl.ConsecutiveFailures, "failure_fuse_open": pl.FailureFuseOpen}, &pl.Metrics)
	case agentevent.RunSettled:
		if meta.SubAgent {
			p.recorder.flush(p.recorder.source(meta, false), flushSealed|flushActive, "")
			p.emitMeta("subagent_settled", meta, map[string]any{"status": pl.Status, "reason": pl.Reason})
			delete(p.nested, nestedEventKey(meta))
			return
		}
		p.finishInteractiveResponse(nil)
	}
}
func (p *PublicEventProjector) upsertToolInput(meta agentEventMetadata, callID, providerID, parentID, name string, index int, desc *agenttool.ToolDescriptor, args string, appendDelta bool) *publicToolInput {
	in := p.tool(callID, false)
	if in == nil {
		if src := p.recorder.source(meta, false); p.recorder.appender != nil && src != nil {
			p.recorder.flush(src, flushPending, session.DisplayPhaseProgress)
			src.seal(0)
			src.seal(1)
		}
		initIdx, initArgs, providerID := max(0, index), args, firstNonEmpty(providerID, callID)
		if appendDelta {
			initArgs = ""
		}
		data := toolEventData(meta, callID, providerID, parentID, name, initIdx, desc)
		data["args"] = initArgs
		in = &publicToolInput{callID: callID, providerCallID: providerID, parentCallID: parentID, name: firstNonEmpty(name, "unknown_tool"), index: initIdx, meta: meta, descriptor: desc, presentation: normalizePresentation(desc)}
		if initArgs != "" {
			in.arguments.WriteString(initArgs)
			if target := toolresult.TargetFromArguments(initArgs); target != "" {
				data["target"], in.targetEmitted = target, true
			}
		}
		p.tools = append(p.tools, in)
		p.emitEvent(meta, agentrun.Event{Type: "tool_call", Data: data})
		if !appendDelta {
			return in
		}
	}
	in.providerCallID, in.name = firstNonEmpty(providerID, in.providerCallID), firstNonEmpty(name, in.name)
	if index >= 0 {
		in.index = index
	}
	if desc != nil {
		in.descriptor, in.presentation = desc, cmp.Or(normalizePresentation(desc), in.presentation)
	}
	prevLen := in.arguments.Len()
	if appendDelta || (prevLen == 0 && args != "") {
		in.arguments.WriteString(args)
	}
	if !in.targetEmitted && (!appendDelta || prevLen < toolresult.MaxPartialTargetScanBytes || strings.HasSuffix(strings.TrimSpace(args), "}")) {
		if target := toolresult.TargetFromArguments(cmp.Or(in.arguments.String(), args)); target != "" {
			in.targetEmitted = true
			p.emitMeta("tool_target", meta, map[string]any{"id": callID, "provider_call_id": in.providerCallID, "name": in.name, "index": in.index, "target": target})
		}
	}
	return in
}
func (p *PublicEventProjector) emitCompaction(meta agentEventMetadata, auto bool, status string, bindState *agentcompaction.CompactionState, data map[string]any, m *agentcompaction.CompactionMetrics) {
	data["status"], data["phase"] = status, "agent"
	if auto {
		data["phase"] = "model_step"
	}
	if (status == "completed" || status == "removed") && p.conversation != nil {
		if binder, ok := p.conversation.(interface {
			BindAgentCompaction(*agentcompaction.CompactionState) error
		}); ok {
			if err := binder.BindAgentCompaction(bindState); err != nil {
				slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] update Compaction projection failed id=%v revision=%v err=%v", data["id"], data["revision"], err))
			}
		}
	}
	if m != nil {
		if merged, ok := decodeEventJSON[map[string]any](*m); ok {
			maps.Copy(merged, data)
			data = merged
		}
		ratio := 0.0
		if m.CacheExpectedPrefixTokens > 0 {
			ratio = float64(m.CacheReadTokens) / float64(m.CacheExpectedPrefixTokens)
		}
		data["cache_hit_ratio"] = ratio
	}
	if status == "completed" || status == "failed" {
		p.recorder.flushAll(flushAllParts, session.DisplayPhaseProgress)
		out, _ := decodeEventJSON[session.DisplayEvent](data)
		out.Role, out.Status, out.Content = "context_compaction", "error", fmt.Sprint(cmp.Or(data["summary"], any("")))
		if status == "completed" {
			out.Status = "success"
		}
		if m != nil {
			out.TokensBefore, out.TokensAfter = cmp.Or(out.TokensBefore, m.ObservedPromptTokens, m.EstimatedTokensBefore), cmp.Or(out.TokensAfter, m.EstimatedTokensAfter)
		}
		p.recorder.append(out, "context_compaction")
	}
	p.emitMeta("context_compaction", meta, data)
}
func toolEventData(meta agentEventMetadata, callID, providerID, parentID, name string, index int, d *agenttool.ToolDescriptor) map[string]any {
	data := meta.appendTo(map[string]any{"id": callID, "provider_call_id": providerID, "name": name, "index": index})
	if parentID != "" {
		data["parent_call_id"] = parentID
	}
	if d != nil && d.Execution != "" {
		data["source"], data["mutation_scope"], data["post_check"], data["max_result_bytes"] = string(d.Source), string(d.MutationScope), string(d.PostCheck), d.MaxResultBytes
		if pres := normalizePresentation(d); pres != nil {
			data["tool_presentation"] = *pres
		}
	}
	return data
}
func (p *PublicEventProjector) projectToolFinished(meta agentEventMetadata, pl agentevent.ToolFinished) {
	p.recorder.flush(p.recorder.source(meta, false), flushAllParts, session.DisplayPhaseProgress)
	in := p.tool(pl.CallID, true)
	inProvider, inParent, args, name, desc := "", "", "", pl.Name, pl.Descriptor
	var inPres *agenttool.ToolPresentation
	if in != nil {
		inProvider, inParent, args, inPres, name, desc = in.providerCallID, in.parentCallID, in.arguments.String(), in.presentation, firstNonEmpty(name, in.name), cmp.Or(desc, in.descriptor)
	}
	data := toolEventData(meta, pl.CallID, firstNonEmpty(pl.ProviderCallID, inProvider, pl.CallID), inParent, pl.Name, pl.Index, desc)
	content, status := pl.Result, "success"
	if pl.IsError {
		status = "error"
	}
	if proj := pl.Projection; proj != nil {
		content, status = firstNonEmpty(proj.DisplayContent, proj.ModelContent, "(无返回内容)"), string(proj.Status)
		maps.Copy(data, map[string]any{
			"synthetic_reason": string(proj.SyntheticReason), "model_truncated": proj.Metadata.ModelTruncated, "display_truncated": proj.Metadata.DisplayTruncated,
			"target": proj.Metadata.Target, "tool_result_original_tokens": toolresult.EstimatedTokens(int64(proj.Metadata.OriginalModelBytes)),
			"tool_result_inline_tokens": toolresult.EstimatedTokens(int64(proj.Metadata.ReturnedModelBytes)), "tool_result_retention_mode": string(proj.ResultRetention), "artifact_count": len(proj.Artifacts),
		})
		if proj.ContextHints != nil {
			data["tool_result_context_value"], data["tool_result_recovery_kind"] = string(proj.ContextHints.ContextValue), string(proj.ContextHints.Recovery.Kind)
		}
		if persist := proj.Metadata.ArtifactPersistence; persist != nil {
			data["artifact_persist_attempted"], data["artifact_persist_complete"], data["artifact_persist_failure_reason"] = persist.Attempted, persist.Complete, persist.FailureReason
			if persist.Attempted && !persist.Complete {
				data["artifact_persist_failure_count"] = 1
			}
		}
		if proj.Status == agentschema.ToolResultSuccess && strings.TrimSpace(pl.Name) == "read" {
			targetPath := "/" + strings.ToLower(strings.ReplaceAll(strings.TrimSpace(proj.Metadata.Target), "\\", "/"))
			if slices.ContainsFunc([]string{"/.denova/artifacts/", "/.nova/artifacts/", ".jsonl.artifacts/", "/artifacts/game/"}, func(m string) bool {
				return strings.Contains(targetPath, m)
			}) {
				data["artifact_reread_count"] = 1
			}
		}
		domainPayload := proj.ModelContent
		if len(proj.Details) != 0 && json.Valid(proj.Details) {
			domainPayload = string(proj.Details)
		}
		for _, w := range ProjectToolResult(p.options.ProjectID, pl.Name, domainPayload, data, func(ev agentrun.Event) { p.emitMeta(ev.Type, meta, ev.Data.(map[string]any)) }) {
			slog.WarnContext(context.Background(), "[agent-public-runtime] project ToolResult display data failed", "tool", pl.Name, "error", w)
		}
	}
	data["content"], data["status"] = content, status
	if !agentplan.IsToolName(name) {
		var illPtr *session.ChapterIllustration
		if ill, ok := decodeEventJSON[session.ChapterIllustration](data["illustration"]); ok && strings.TrimSpace(ill.Schema) != "" && strings.TrimSpace(ill.ImagePath) != "" {
			illPtr = &ill
		}
		p.recorder.appendTool(meta, pl.CallID, firstNonEmpty(name, "unknown_tool"), args, firstNonEmpty(status, "success"), content, cmp.Or(eventDataToolPresentation(data), inPres), illPtr, "tool_result")
	}
	if n := strings.TrimSpace(pl.Name); n != "" && !slices.Contains(p.usage.afterTools, n) {
		p.usage.afterTools = append(p.usage.afterTools, n)
	}
	p.emitEvent(meta, agentrun.Event{Type: "tool_result", Data: data})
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
	if delivery = strings.TrimSpace(delivery); delivery == "start" {
		delivery = "start_turn"
	}
	data := map[string]any{"command_id": strings.TrimSpace(commandID), "delivery": delivery, "message": p.request.Message, "operation_id": strings.TrimSpace(runID), "run_id": strings.TrimSpace(runID), "cycle": cycle}
	if files := agentattachment.Descriptors(p.request.AttachedFiles); len(files) > 0 {
		data["attachments"] = files
	}
	if !p.runStartedAt.IsZero() {
		data["run_started_at"] = p.runStartedAt.Format(time.RFC3339Nano)
	}
	p.emitEvent(agentEventMetadata{}, agentrun.Event{Type: "agent_cycle_started", Data: data})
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
	p.explicitSkillsProjected, p.recorder.cycle = true, run.Cycle
	p.bindRunIDLocked(run.ID)
	meta := p.rootMetadata()
	for i, inv := range prepared.ExplicitSkills {
		if name := strings.TrimSpace(inv.Name); name != "" {
			if args, err := json.Marshal(map[string]string{"name": name}); err == nil {
				callID := fmt.Sprintf("%s-cycle-%03d-explicit-skill-%02d", firstNonEmpty(p.runID, "run"), run.Cycle, i+1)
				p.emitMeta("tool_call", meta, map[string]any{"id": callID, "provider_call_id": callID, "name": "skill", "args": string(args)})
				p.recorder.flush(p.recorder.source(meta, false), flushAllParts, session.DisplayPhaseProgress)
				p.recorder.appendTool(meta, callID, "skill", string(args), "success", inv.Instructions, nil, nil, "tool_result")
				p.emitMeta("tool_result", meta, map[string]any{"id": callID, "provider_call_id": callID, "name": "skill", "status": "success", "content": inv.Instructions})
			}
		}
	}
}
func (p *PublicEventProjector) Flush()                                  { p.finish(agentschema.ResultCompleted, "", false, false) }
func (p *PublicEventProjector) SummarizeRun(s agent.ResultStatus)       { p.finish(s, "", true, false) }
func (p *PublicEventProjector) Finalize(s agent.ResultStatus, r string) { p.finish(s, r, true, true) }
func (p *PublicEventProjector) finish(status agent.ResultStatus, reason string, summarize, terminal bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.recorder.finalizeCycle(status)
	if !p.flushed {
		p.flushed = true
		if rem := p.plan.Flush(); rem != "" {
			p.emitText("chunk", segAssistant, p.rootMetadata(), rem)
		}
		p.emitTokenUsageLocked()
	}
	if !summarize || (terminal && p.terminal) {
		return
	}
	if terminal {
		p.terminal = true
		if status == agentschema.ResultAborted && strings.TrimSpace(reason) == agentrun.AbortReasonUserRequested && p.conversation != nil {
			if err := p.conversation.MarkInterrupted(p.request.Message, p.output[segAssistant].String(), reason); err != nil {
				slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] mark interruption failed err=%v", err))
			}
		}
	}
	if !p.runSummarized && !p.runStartedAt.IsZero() && strings.TrimSpace(p.runID) != "" {
		p.runSummarized = true
		now := time.Now().UTC()
		startStr, endStr, dur := p.runStartedAt.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), max(0, now.Sub(p.runStartedAt)).Milliseconds()
		p.recorder.flushAll(flushSealed|flushActive, session.DisplayPhaseProgress)
		p.recorder.append(session.DisplayEvent{ID: p.runID, Role: "execution_summary", RunID: p.runID, RunStartedAt: startStr, RunFinishedAt: endStr, DurationMS: dur, RunStatus: string(status)}, "execution_summary")
		p.emitEvent(agentEventMetadata{}, agentrun.Event{Type: "execution_summary", Data: map[string]any{"run_id": p.runID, "run_started_at": startStr, "run_finished_at": endStr, "duration_ms": dur, "status": string(status)}})
	}
	if !terminal {
		return
	}
	outcomeStatus, toolStatus := agentrun.OutcomeStatusFor(status), "success"
	if outcomeStatus == agentrun.OutcomeAborted && strings.TrimSpace(reason) == agentrun.AbortReasonUserRequested {
		toolStatus = "cancelled"
	} else if outcomeStatus != agentrun.OutcomeCompleted {
		toolStatus = "error"
	}
	if p.recorder.appender != nil && len(p.tools) > 0 {
		p.recorder.flushAll(flushSealed|flushActive, session.DisplayPhaseProgress)
		for _, in := range p.tools {
			if in.callID != "" {
				p.recorder.appendTool(in.meta, in.callID, in.name, in.arguments.String(), toolStatus, "", in.presentation, nil, "tool_terminal")
			}
		}
		p.tools = nil
	}
	code := ""
	if outcomeStatus == agentrun.OutcomeFailed && (agentmodel.IsModelIncompleteTerminalReason(reason) || reason == agentschema.ModelImageInputRejectedReason || reason == agentschema.ModelRequestTooLargeReason) {
		code = reason
	}
	p.emitEvent(agentEventMetadata{}, agentrun.TerminalEvent(outcomeStatus, reason, code))
}
func (p *PublicEventProjector) Output() (string, string) {
	if p == nil {
		return "", ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.output[segAssistant].String(), p.output[segThinking].String()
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
	p.runID = cmp.Or(p.runID, strings.TrimSpace(runID))
	if p.request.PlanMode && p.plan == nil && p.runID != "" {
		meta := p.rootMetadata()
		p.plan = agentplan.NewParser(meta.Metadata, p.planEmitter(meta))
	}
}
func (p *PublicEventProjector) outputBuilder(meta agentEventMetadata, idx int) *strings.Builder {
	if !meta.SubAgent {
		return &p.output[idx]
	}
	key := nestedEventKey(meta)
	if p.nested[key] == nil {
		p.nested[key] = &[2]strings.Builder{}
	}
	return &p.nested[key][idx]
}
func (p *PublicEventProjector) rootMetadata() agentEventMetadata {
	return p.metadata(firstNonEmpty(p.runID, p.options.TaskID), agentevent.EventSource{Name: p.options.RootAgentName}, "")
}
func (p *PublicEventProjector) metadata(runID string, source agentevent.EventSource, parentCallID string) agentEventMetadata {
	name, root, path := firstNonEmpty(source.Name, p.options.RootAgentName), strings.TrimSpace(p.options.RootAgentName), slices.Clone(source.Path)
	if len(path) == 0 && name != "" {
		path = []string{name}
	}
	subAgent := len(path) > 1 || (root != "" && name != "" && name != root)
	meta := agentEventMetadata{
		Metadata:     agentplan.Metadata{RunID: firstNonEmpty(runID, p.options.TaskID), AgentKind: p.options.AgentKind, AgentName: name, RootAgentName: root, RunPath: path, SubAgent: subAgent},
		ParentCallID: strings.TrimSpace(parentCallID),
	}
	if p.recorder.cycle > 0 && meta.RunID == p.runID {
		meta.AgentCycle = p.recorder.cycle
	}
	if subAgent {
		meta.SubAgentSessionID, meta.SubAgentType = strings.TrimSpace(source.InvocationID), firstNonEmpty(source.InvocationType, name)
	}
	return meta
}
func (p *PublicEventProjector) beginPreview(meta agentEventMetadata) {
	if existing := p.previews[meta.SubAgentSessionID]; existing != nil {
		existing.ordinal = cmp.Or(meta.ResponseOrdinal, existing.ordinal)
		return
	}
	p.previews[meta.SubAgentSessionID] = &publicResponsePreview{meta.ResponseOrdinal, [2]int{p.outputBuilder(meta, segThinking).Len(), p.outputBuilder(meta, segAssistant).Len()}, map[string]bool{}}
}
func (p *PublicEventProjector) projectRetry(meta agentEventMetadata, retry agentevent.ModelRetry) {
	incomplete, discard := retry.OutputState != agentmodel.ModelOutputComplete, []string{}
	if preview := p.previews[meta.SubAgentSessionID]; preview != nil {
		for id, isTool := range preview.segments {
			if isTool || incomplete {
				discard = append(discard, id)
				p.tool(id, true)
			}
		}
		if incomplete {
			for idx, start := range preview.start {
				b := p.outputBuilder(meta, idx)
				prefix := b.String()[:min(start, b.Len())]
				b.Reset()
				b.WriteString(prefix)
			}
			if !meta.SubAgent {
				p.interactive = publicInteractiveOutput{}
			}
		} else if !meta.SubAgent {
			p.finishInteractiveResponse(nil)
		}
		delete(p.previews, meta.SubAgentSessionID)
	}
	if incomplete {
		if src := p.recorder.source(meta, false); src != nil {
			src.sealed, src.active = nil, [2]displayTextSegment{}
		}
	}
	slices.Sort(discard)
	p.emitMeta("model_retry", meta, map[string]any{
		"attempt": retry.Attempt, "max_attempts": retry.MaxAttempts, "delay_ms": retry.Delay.Milliseconds(), "reason": retry.Reason,
		"output_state": string(retry.OutputState), "response_ordinal": retry.ResponseOrdinal, "discard_ids": discard, "accepted_content": p.output[segAssistant].String(),
	})
}
func (p *PublicEventProjector) projectInteractiveDelta(meta agentEventMetadata, displayOnly bool, content string) bool {
	if displayOnly || meta.SubAgent || meta.AgentKind != agentrun.AgentKindInteractiveStory {
		return false
	}
	st := &p.interactive
	if !st.active {
		*st = publicInteractiveOutput{active: true, candidate: p.output[segAssistant].Len() == 0, meta: meta}
	}
	if st.candidate && !st.reclassified {
		st.provisional.WriteString(content)
		p.emitText("chunk", segAssistant, meta, content)
		return true
	}
	p.emitStreamText(meta, segThinking, false, content)
	return true
}
func (p *PublicEventProjector) observeInteractiveTool(meta agentEventMetadata, name string) {
	if meta.SubAgent || meta.AgentKind != agentrun.AgentKindInteractiveStory || !p.interactive.active || agentinteractive.IsInteractiveTurnSubmissionTool(name) || p.interactive.reclassified {
		return
	}
	p.interactive.reclassified = true
	if content := p.interactive.provisional.String(); content != "" {
		p.interactive.provisional.Reset()
		p.output[segThinking].WriteString(content)
		p.emitText(interactiveContentReclassifiedEvent, segThinking, p.interactive.meta, content)
	}
}
func (p *PublicEventProjector) finishInteractiveResponse(requestedTools []string) {
	if !p.interactive.active {
		return
	}
	for _, name := range requestedTools {
		p.observeInteractiveTool(p.interactive.meta, name)
	}
	if p.interactive.candidate && !p.interactive.reclassified && p.interactive.provisional.Len() > 0 {
		p.output[segAssistant].WriteString(p.interactive.provisional.String())
	}
	p.interactive = publicInteractiveOutput{}
}

// ProjectCanonicalOutput derives the final canonical message from the synchronous turn transcript.
func ProjectCanonicalOutput(request ChatRequest, options agentrun.Options, output agentcanonical.OutputCommitRequest) (*agentschema.Message, *agentcanonical.OutputProjection) {
	projected := output.Message.Clone()
	if projected == nil {
		return nil, nil
	}
	if request.PlanMode {
		pm := agentplan.Metadata{RunID: output.Identity.RunID, AgentKind: options.AgentKind, AgentName: options.RootAgentName, RootAgentName: options.RootAgentName}
		if options.RootAgentName != "" {
			pm.RunPath = []string{options.RootAgentName}
		}
		parser := agentplan.NewParser(pm, nil)
		visible := parser.Push(projected.Content) + parser.Flush()
		if parser.HasSuccessfulBlock() {
			projected.Content, projected.ReasoningContent, projected.ToolCalls, projected.Extra = "", "", nil, agentschema.ClearProviderContinuation(projected.Extra)
			return projected, &agentcanonical.OutputProjection{}
		}
		if visible != projected.Content {
			projected.Content, projected.Extra = visible, agentschema.ClearProviderContinuation(projected.Extra)
		}
		return projected, nil
	}
	if options.AgentKind != agentrun.AgentKindInteractiveStory {
		return projected, nil
	}
	turnMessages := output.ContextMessages
	if len(turnMessages) == 0 {
		turnMessages = []*agentschema.Message{projected}
	} else if output.ActiveUserIndex >= 0 && output.ActiveUserIndex < len(turnMessages) {
		turnMessages = turnMessages[output.ActiveUserIndex+1:]
	}
	var narrative string
	var thinking strings.Builder
	for _, msg := range turnMessages {
		if msg == nil || msg.Role != agentschema.Assistant {
			continue
		}
		thinking.WriteString(msg.ReasoningContent)
		if msg.Content == "" {
			continue
		}
		if narrative != "" || slices.ContainsFunc(msg.ToolCalls, func(c agentschema.ToolCall) bool {
			return !agentinteractive.IsInteractiveTurnSubmissionTool(c.Function.Name)
		}) {
			thinking.WriteString(msg.Content)
		} else {
			narrative = msg.Content
		}
	}
	if output.CompletedByTool || (narrative != "" && narrative != projected.Content) {
		projected.Extra = agentschema.ClearProviderContinuation(projected.Extra)
	}
	if narrative == "" {
		return projected, nil
	}
	projected.Content, projected.ReasoningContent, projected.ToolCalls = narrative, thinking.String(), nil
	return projected, &agentcanonical.OutputProjection{Content: narrative, Thinking: thinking.String()}
}

func ProjectToolResult(projectID, toolName, payload string, data map[string]any, emit func(agentrun.Event)) (warnings []error) {
	if itemIDs, deletedIDs := parseWriteLoreItemsToolResult(toolName, payload); len(itemIDs) > 0 || len(deletedIDs) > 0 {
		data["item_ids"], data["deleted_ids"] = itemIDs, deletedIDs
	}
	if ill, err := producttools.ParseChapterIllustrationResult(toolName, payload); err != nil {
		warnings = append(warnings, err)
	} else if ill != nil {
		data["illustration"], data["target"] = ill, ill.MetaPath
	} else if img, err := producttools.ParseInteractiveImageResult(toolName, payload); err != nil {
		warnings = append(warnings, err)
	} else if img != nil {
		pres := *cmp.Or(eventDataToolPresentation(data), &agenttool.ToolPresentation{Call: agenttool.ToolPresentationImage})
		pres.Result = agenttool.ToolPresentationInteractiveMedia
		data["interactive_image"], data["target"], data["tool_presentation"] = img, img.MetaPath, pres
	} else if target := producttools.ParseGeneratedImageTarget(toolName, payload); target != "" {
		data["target"] = target
	}
	if receipt, ok := workspacefs.ParseToolReceipt(toolName, payload); ok {
		data["workspace_change"] = receipt
		if emit != nil {
			emit(agentrun.Event{Type: "workspace_change", Data: map[string]any{
				"id": receipt.ChangeSetID, "project_id": projectID, "run_id": receipt.RunID, "change_group_id": receipt.ChangeGroupID,
				"review_thread_id": receipt.ReviewThreadID, "path": receipt.Path, "affected_paths": []string{receipt.Path},
				"base_revision": receipt.BaseRevision, "revision": receipt.Revision, "review_status": receipt.ReviewStatus,
				"apply_state": receipt.ApplyState, "workspace_change": receipt,
			}})
		}
	}
	return warnings
}
func ProjectPendingInteraction(request agentinteraction.InteractionRequest, status agentrun.RuntimeStatus) *session.AskInteraction {
	if projected := session.ProjectInteractionRequest(request, time.Now().UTC()); projected != nil {
		projected.AgentKind, projected.AgentCommandID, projected.AgentOperationID, projected.AgentCycle = status.Binding.AgentKind, string(status.ActiveCommandID), string(status.ActiveOperation), status.ActiveCycle
		return projected
	}
	return nil
}
func parseWriteLoreItemsToolResult(toolName, content string) ([]string, []string) {
	if toolName != "write_lore_items" {
		return nil, nil
	}
	var s struct {
		ItemIDs    []string `json:"item_ids"`
		DeletedIDs []string `json:"deleted_ids"`
	}
	if json.Unmarshal([]byte(content), &s) != nil || (s.ItemIDs == nil && s.DeletedIDs == nil) {
		targets := map[string]*[]string{"item_ids": &s.ItemIDs, "deleted_ids": &s.DeletedIDs}
		for _, line := range strings.Split(content, "\n") {
			if k, v, ok := strings.Cut(strings.TrimSpace(line), ":"); ok && targets[k] != nil {
				_ = json.Unmarshal([]byte(strings.TrimSpace(v)), targets[k])
			}
		}
	}
	return s.ItemIDs, s.DeletedIDs
}
func inheritedEventSource(source, inherited agentevent.EventSource) agentevent.EventSource {
	if source.Name == "" && len(source.Path) == 0 && source.InvocationID == "" && source.InvocationType == "" {
		return inherited
	}
	if source.InvocationID == "" && inherited.InvocationID != "" {
		source.InvocationID, source.InvocationType = inherited.InvocationID, inherited.InvocationType
	}
	if len(inherited.Path) != 0 {
		overlap := 0
		for size := min(len(inherited.Path), len(source.Path)); size > 0; size-- {
			if slices.Equal(inherited.Path[len(inherited.Path)-size:], source.Path[:size]) {
				overlap = size
				break
			}
		}
		if source.Path = append(slices.Clone(inherited.Path), source.Path[overlap:]...); len(source.Path) != 0 {
			source.Name = source.Path[len(source.Path)-1]
		}
	}
	return source
}
func nestedEventKey(meta agentEventMetadata) string {
	return firstNonEmpty(meta.SubAgentSessionID, strings.Join(meta.RunPath, "/"), meta.AgentName)
}
func askEventData(ask *session.AskInteraction, meta agentEventMetadata, includeAllowOther bool) map[string]any {
	data, _ := decodeEventJSON[map[string]any](ask)
	if data == nil {
		data = map[string]any{}
	}
	delete(data, "created_at")
	if includeAllowOther {
		data["allow_other"] = ask.AllowOther
	}
	if data["questions"] == nil || ask.Kind == session.AskKindToolApproval {
		data["questions"] = []session.AskQuestion{}
	}
	return meta.appendTo(data)
}
func projectInteractionAnswers(req agentinteraction.InteractionRequest, res agentinteraction.InteractionResolution) []session.AskAnswerResult {
	if req.Kind == agentinteraction.InteractionPermission && res.Permission != "" {
		opt := cmp.Or(map[agentinteraction.PermissionChoice]string{agentinteraction.PermissionRemember: "allow-workspace", agentinteraction.PermissionDeny: "deny"}[res.Permission], "allow-once")
		return []session.AskAnswerResult{{QuestionID: "tool-approval", Question: "工具授权 / Tool approval", SelectedOptions: []session.AskSelectedOption{{ID: opt, Label: opt}}}}
	}
	answers := make([]session.AskAnswerResult, 0, len(res.Answers))
	for _, a := range res.Answers {
		var q agentinteraction.InteractionQuestion
		if qi := slices.IndexFunc(req.Questions, func(it agentinteraction.InteractionQuestion) bool { return it.ID == a.QuestionID }); qi >= 0 {
			q = req.Questions[qi]
		}
		selected := make([]session.AskSelectedOption, len(a.Values))
		for i, v := range a.Values {
			label := v
			if oi := slices.IndexFunc(q.Options, func(o agentinteraction.InteractionOption) bool { return o.Value == v }); oi >= 0 {
				label = firstNonEmpty(q.Options[oi].Label, v)
			}
			selected[i] = session.AskSelectedOption{ID: v, Label: label}
		}
		answers = append(answers, session.AskAnswerResult{QuestionID: a.QuestionID, Question: strings.TrimSpace(q.Prompt), SelectedOptions: selected, CustomInput: strings.TrimSpace(a.Text)})
	}
	return answers
}
func (m agentEventMetadata) appendTo(data map[string]any) map[string]any {
	if data == nil {
		data = map[string]any{}
	}
	for _, kv := range [][2]string{{"agent_name", m.AgentName}, {"agent_kind", m.AgentKind}, {"run_id", m.RunID}, {"root_agent_name", m.RootAgentName}, {"subagent_session_id", m.SubAgentSessionID}, {"subagent_type", m.SubAgentType}, {"parent_call_id", m.ParentCallID}} {
		if kv[1] != "" {
			data[kv[0]] = kv[1]
		}
	}
	if len(m.RunPath) > 0 {
		data["run_path"] = slices.Clone(m.RunPath)
	}
	data["subagent"] = m.SubAgent
	return data
}
func (c *runTokenUsageCollector) add(pl agentevent.ModelCompleted) {
	u := pl.Usage
	if u.PromptTokens <= 0 && u.CompletionTokens <= 0 && u.TotalTokens <= 0 {
		return
	}
	call := session.TokenUsageCall{
		Index: len(c.calls) + 1, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), FinishReason: strings.TrimSpace(pl.FinishReason),
		RequestedTools: uniqueTrimmed(pl.RequestedTools), AfterTools: slices.Clone(c.afterTools), PromptTokens: u.PromptTokens,
		CachedPromptTokens: u.PromptTokenDetails.CachedTokens, CacheWritePromptTokens: u.PromptTokenDetails.CacheWriteTokens,
		UncachedPromptTokens: agentrun.UncachedPromptTokens(u.PromptTokens, u.PromptTokenDetails.CachedTokens),
		CompletionTokens:     u.CompletionTokens, ReasoningTokens: u.CompletionTokensDetails.ReasoningTokens, TotalTokens: u.TotalTokens,
	}
	c.afterTools = nil
	if call.PromptTokens > 0 {
		call.CacheHitRate = agentrun.RoundRatio(float64(call.CachedPromptTokens) / float64(call.PromptTokens))
	}
	c.calls = append(c.calls, call)
}
func (p *PublicEventProjector) emitTokenUsageLocked() {
	if p.usage.emitted || len(p.usage.calls) == 0 || p.emit == nil {
		return
	}
	p.usage.emitted = true
	now, agentKind := time.Now().UTC(), strings.TrimSpace(p.options.AgentKind)
	s := session.DisplayEvent{ID: p.runID, Role: "token_usage", Name: "token_usage", RunID: p.runID, AgentKind: agentKind, ModelCalls: len(p.usage.calls), GeneratedBytes: p.generatedBytes, UsageCalls: p.usage.calls, CreatedAt: now}
	for _, call := range p.usage.calls {
		s.PromptTokens += call.PromptTokens
		s.CachedPromptTokens += call.CachedPromptTokens
		s.CacheWritePromptTokens += call.CacheWritePromptTokens
		s.UncachedPromptTokens += call.UncachedPromptTokens
		s.CompletionTokens += call.CompletionTokens
		s.ReasoningTokens += call.ReasoningTokens
		s.TotalTokens += call.TotalTokens
	}
	if s.PromptTokens > 0 {
		s.CacheHitRate = agentrun.RoundRatio(float64(s.CachedPromptTokens) / float64(s.PromptTokens))
		s.Content = fmt.Sprintf("cache_hit_rate=%.1f%% prompt_tokens=%d cached_prompt_tokens=%d uncached_prompt_tokens=%d total_tokens=%d model_calls=%d", s.CacheHitRate*100, s.PromptTokens, s.CachedPromptTokens, s.UncachedPromptTokens, s.TotalTokens, s.ModelCalls)
	} else {
		s.Content = fmt.Sprintf("model_calls=%d total_tokens=%d", s.ModelCalls, s.TotalTokens)
	}
	p.recorder.flushAll(flushSealed|flushActive, session.DisplayPhaseProgress)
	p.recorder.append(s, "token_usage")
	data := map[string]any{
		"created_at": now.Format(time.RFC3339Nano), "run_id": p.runID, "agent_kind": agentKind,
		"prompt_tokens": s.PromptTokens, "cached_prompt_tokens": s.CachedPromptTokens, "uncached_prompt_tokens": s.UncachedPromptTokens,
		"cache_hit_rate": s.CacheHitRate, "completion_tokens": s.CompletionTokens, "reasoning_tokens": s.ReasoningTokens,
		"total_tokens": s.TotalTokens, "model_calls": s.ModelCalls, "generated_bytes": p.generatedBytes, "usage_calls": s.UsageCalls,
	}
	if s.CacheWritePromptTokens > 0 {
		data["cache_write_prompt_tokens"] = s.CacheWritePromptTokens
	}
	p.emitEvent(agentEventMetadata{}, agentrun.Event{Type: "token_usage", Data: data})
}
