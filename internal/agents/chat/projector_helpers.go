package chat

import (
	"fmt"
	"math"
	"strings"
	"time"

	agentinteractive "denova/internal/agents/interactive"
	agentplan "denova/internal/agents/plan"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	producttools "denova/internal/agents/tools"
	workspacefs "denova/internal/workspace/fs"

	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

// --- Interactive Provisional Output & Canonical Output Projection ---

func (p *PublicEventProjector) projectInteractiveAssistantDeltaLocked(meta agentEventMetadata, displayOnly bool, content string) bool {
	if p == nil || displayOnly || meta.SubAgent || meta.AgentKind != agentrun.AgentKindInteractiveStory {
		return false
	}
	state := &p.interactive
	if !state.active {
		*state = publicInteractiveOutput{active: true, candidate: p.content.Len() == 0, meta: meta}
	}
	if state.candidate && !state.reclassified {
		state.provisional.WriteString(content)
		p.emitEvent(agentrun.Event{Type: "chunk", Data: meta.appendTo(map[string]any{"content": content})})
		return true
	}
	p.thinking.WriteString(content)
	p.emitEvent(agentrun.Event{Type: "thinking", Data: meta.appendTo(map[string]any{"content": content})})
	return true
}

func (p *PublicEventProjector) observeInteractiveToolLocked(meta agentEventMetadata, name string) {
	if p == nil || meta.SubAgent || meta.AgentKind != agentrun.AgentKindInteractiveStory || !p.interactive.active ||
		agentinteractive.IsInteractiveTurnSubmissionTool(name) || p.interactive.reclassified {
		return
	}
	p.interactive.reclassified = true
	if p.interactive.provisional.Len() == 0 {
		return
	}
	content := p.interactive.provisional.String()
	p.interactive.provisional.Reset()
	p.thinking.WriteString(content)
	p.emitEvent(agentrun.Event{Type: interactiveContentReclassifiedEvent, Data: p.interactive.meta.appendTo(map[string]any{"content": content})})
}

func (p *PublicEventProjector) finishInteractiveResponseLocked(requestedTools []string) {
	if p == nil || !p.interactive.active {
		return
	}
	for _, name := range requestedTools {
		p.observeInteractiveToolLocked(p.interactive.meta, name)
	}
	if p.interactive.candidate && !p.interactive.reclassified && p.interactive.provisional.Len() > 0 {
		p.content.WriteString(p.interactive.provisional.String())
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
		meta := agentEventMetadata{RunID: output.Identity.RunID, AgentCycle: output.Identity.Cycle, AgentKind: options.AgentKind, AgentName: options.RootAgentName, RootAgentName: options.RootAgentName}
		if options.RootAgentName != "" {
			meta.RunPath = []string{options.RootAgentName}
		}
		parser := agentplan.NewParser(meta.planMetadata(), nil)
		visible := parser.Push(projected.Content) + parser.Flush()
		if !parser.HasSuccessfulBlock() {
			if visible != projected.Content {
				projected.Extra = agentschema.ClearProviderContinuation(projected.Extra)
			}
			projected.Content = visible
			return projected, nil
		}
		projected.Content, projected.ReasoningContent, projected.ToolCalls, projected.Extra = "", "", nil, agentschema.ClearProviderContinuation(projected.Extra)
		return projected, &agentcanonical.OutputProjection{}
	}
	if options.AgentKind != agentrun.AgentKindInteractiveStory {
		return projected, nil
	}
	turnMessages := output.ContextMessages
	if len(turnMessages) == 0 && projected != nil {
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
		nonSub := false
		for _, c := range msg.ToolCalls {
			if !agentinteractive.IsInteractiveTurnSubmissionTool(c.Function.Name) {
				nonSub = true
				break
			}
		}
		if nonSub || narrative != "" {
			thinking.WriteString(msg.Content)
		} else {
			narrative = msg.Content
		}
	}
	if narrative == "" {
		if output.CompletedByTool {
			projected.Extra = agentschema.ClearProviderContinuation(projected.Extra)
		}
		return projected, nil
	}
	if output.CompletedByTool || narrative != projected.Content {
		projected.Extra = agentschema.ClearProviderContinuation(projected.Extra)
	}
	projected.Content, projected.ReasoningContent, projected.ToolCalls = narrative, thinking.String(), nil
	return projected, &agentcanonical.OutputProjection{Content: narrative, Thinking: thinking.String()}
}

// --- Tool Result, Interaction & Metadata Projections ---

func ProjectToolResult(projectID, toolName, payload string, data map[string]any, emit func(agentrun.Event)) []error {
	var warnings []error
	if itemIDs, deletedIDs := parseWriteLoreItemsToolResult(toolName, payload); len(itemIDs) > 0 || len(deletedIDs) > 0 {
		data["item_ids"], data["deleted_ids"] = itemIDs, deletedIDs
	}
	if illustration, err := producttools.ParseChapterIllustrationResult(toolName, payload); err != nil {
		warnings = append(warnings, err)
	} else if illustration != nil {
		data["illustration"], data["target"] = illustration, illustration.MetaPath
	} else if image, err := producttools.ParseInteractiveImageResult(toolName, payload); err != nil {
		warnings = append(warnings, err)
	} else if image != nil {
		data["interactive_image"], data["target"] = image, image.MetaPath
		pres := agenttool.UniformToolPresentation(agenttool.ToolPresentationImage)
		if projected := eventDataToolPresentation(data); projected != nil {
			pres = *projected
		}
		pres.Result = agenttool.ToolPresentationInteractiveMedia
		data["tool_presentation"] = pres
	} else if target := producttools.ParseGeneratedImageTarget(toolName, payload); target != "" {
		data["target"] = target
	}
	if receipt, ok := workspacefs.ParseToolReceipt(toolName, payload); ok {
		data["workspace_change"] = receipt
		if emit != nil {
			emit(agentrun.Event{Type: "workspace_change", Data: map[string]any{
				"id": receipt.ChangeSetID, "project_id": projectID, "run_id": receipt.RunID,
				"change_group_id": receipt.ChangeGroupID, "review_thread_id": receipt.ReviewThreadID,
				"path": receipt.Path, "affected_paths": []string{receipt.Path}, "base_revision": receipt.BaseRevision,
				"revision": receipt.Revision, "review_status": receipt.ReviewStatus, "apply_state": receipt.ApplyState, "workspace_change": receipt,
			}})
		}
	}
	return warnings
}

func ProjectPendingInteraction(request agentinteraction.InteractionRequest, status agentrun.RuntimeStatus) *session.AskInteraction {
	projected := session.ProjectInteractionRequest(request, time.Now().UTC())
	if projected == nil {
		return nil
	}
	projected.AgentKind, projected.AgentCommandID, projected.AgentOperationID, projected.AgentCycle =
		status.Binding.AgentKind, string(status.ActiveCommandID), string(status.ActiveOperation), status.ActiveCycle
	return projected
}

func isWorkspaceArtifactRead(toolName, target string) bool {
	if strings.TrimSpace(toolName) != "read" {
		return false
	}
	p := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(target), "\\", "/"))
	return strings.HasPrefix(p, ".denova/artifacts/") || strings.HasPrefix(p, ".nova/artifacts/") ||
		strings.Contains(p, "/.denova/artifacts/") || strings.Contains(p, "/.nova/artifacts/") ||
		strings.Contains(p, ".jsonl.artifacts/") || strings.Contains(p, "/artifacts/game/")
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
			matched := true
			for i := range size {
				if inherited.Path[len(inherited.Path)-size+i] != source.Path[i] {
					matched = false
					break
				}
			}
			if matched {
				overlap = size
				break
			}
		}
		path := append(append([]string(nil), inherited.Path...), source.Path[overlap:]...)
		source.Path = path
		if len(path) != 0 {
			source.Name = path[len(path)-1]
		}
	}
	return source
}

func nestedEventKey(meta agentEventMetadata) string {
	return firstNonEmpty(meta.SubAgentSessionID, strings.Join(meta.RunPath, "/"), meta.AgentName)
}

func missingPublicOutputSuffix(current, final string) string {
	if final == "" || current == final {
		return ""
	}
	if strings.HasPrefix(final, current) {
		return strings.TrimPrefix(final, current)
	}
	if current == "" {
		return final
	}
	return ""
}

func compactionMetricsData(data map[string]any, m agentcompaction.CompactionMetrics) map[string]any {
	data["estimated_tokens_before"], data["observed_prompt_tokens"], data["observed_estimate_tokens"] = m.EstimatedTokensBefore, m.ObservedPromptTokens, m.ObservedEstimateTokens
	data["estimated_tokens_after"], data["projected_tokens_before"], data["projected_tokens_after"] = m.EstimatedTokensAfter, m.ProjectedTokensBefore, m.ProjectedTokensAfter
	data["reserved_tokens"], data["context_window_tokens"], data["threshold"] = m.ReservedTokens, m.ContextWindowTokens, m.Threshold
	data["recovery_band"], data["recovery_target_tokens"], data["recovery_band_met"], data["degraded"] = m.RecoveryBand, m.RecoveryTargetTokens, m.RecoveryBandMet, m.Degraded
	data["stable_prefix_tokens"], data["source_message_count"], data["message_count_before"], data["message_count_after"] = m.StablePrefixTokens, m.SourceMessageCount, m.MessageCountBefore, m.MessageCountAfter
	data["cache_expected_prefix_tokens"], data["cache_read_tokens"], data["candidate_fingerprint"], data["candidate_generation"] = m.CacheExpectedPrefixTokens, m.CacheReadTokens, m.CandidateFingerprint, m.CandidateGeneration
	if m.CacheExpectedPrefixTokens > 0 {
		data["cache_hit_ratio"] = float64(m.CacheReadTokens) / float64(m.CacheExpectedPrefixTokens)
	} else {
		data["cache_hit_ratio"] = float64(0)
	}
	return data
}

func appendToolDescriptorProjection(data map[string]any, d *agenttool.ToolDescriptor) {
	if data == nil || d == nil || d.Execution == "" {
		return
	}
	data["source"], data["mutation_scope"], data["post_check"], data["max_result_bytes"] = string(d.Source), string(d.MutationScope), string(d.PostCheck), d.MaxResultBytes
	if pres, err := d.Presentation.Normalize(); err == nil {
		data["tool_presentation"] = pres
	}
}

func projectInteractionRequested(req agentinteraction.InteractionRequest, meta agentEventMetadata) agentrun.Event {
	questions := make([]map[string]any, len(req.Questions))
	for i, q := range req.Questions {
		opts := make([]map[string]any, len(q.Options))
		rec := ""
		for j, opt := range q.Options {
			opts[j] = map[string]any{"id": opt.Value, "label": strings.TrimSpace(opt.Label), "description": strings.TrimSpace(opt.Description)}
			if opt.Recommended && rec == "" {
				rec = opt.Value
			}
		}
		questions[i] = map[string]any{"id": q.ID, "question": strings.TrimSpace(q.Prompt), "options": opts, "multi_select": q.Multiple, "recommended_option_id": rec}
	}
	data := meta.appendTo(map[string]any{"schema": "ask.pending.v1", "id": req.ID, "kind": "question", "tool_call_id": req.ID, "agent_kind": meta.AgentKind, "status": "pending", "questions": questions, "allow_other": req.AllowOther})
	if req.Verification != nil {
		data["verification"] = req.Verification
	}
	if req.Kind == agentinteraction.InteractionPermission && req.Permission != nil {
		perm := req.Permission
		data["kind"], data["tool_call_id"], data["questions"] = "tool_approval", firstNonEmpty(perm.CallID, req.ID), []map[string]any{}
		data["approval"] = map[string]any{
			"mode": perm.Mode, "tool_name": perm.Tool, "command": perm.Command, "details": perm.Details, "cwd": perm.Cwd,
			"risk": perm.Risk, "rule_id": perm.RuleID, "args_hash": perm.ArgsHash, "can_remember": perm.CanRemember,
			"rule_matcher_version": perm.RuleMatcherVersion, "rule_match_key": perm.RuleMatchKey, "rule_display_pattern": perm.RuleDisplayPattern,
		}
	}
	return agentrun.Event{Type: "ask_pending", Data: data}
}

func projectInteractionAnswers(req agentinteraction.InteractionRequest, res agentinteraction.InteractionResolution) []map[string]any {
	if req.Kind == agentinteraction.InteractionPermission && res.Permission != "" {
		opt := "allow-once"
		if res.Permission == agentinteraction.PermissionRemember {
			opt = "allow-workspace"
		} else if res.Permission == agentinteraction.PermissionDeny {
			opt = "deny"
		}
		return []map[string]any{{"question_id": "tool-approval", "question": "工具授权 / Tool approval", "selected_options": []map[string]any{{"id": opt, "label": opt}}}}
	}
	qMap := make(map[string]agentinteraction.InteractionQuestion, len(req.Questions))
	for _, q := range req.Questions {
		qMap[q.ID] = q
	}
	answers := make([]map[string]any, 0, len(res.Answers))
	for _, a := range res.Answers {
		q := qMap[a.QuestionID]
		labels := make(map[string]string, len(q.Options))
		for _, opt := range q.Options {
			labels[opt.Value] = strings.TrimSpace(opt.Label)
		}
		selected := make([]map[string]any, 0, len(a.Values))
		for _, v := range a.Values {
			selected = append(selected, map[string]any{"id": v, "label": firstNonEmpty(labels[v], v)})
		}
		answers = append(answers, map[string]any{"question_id": a.QuestionID, "question": strings.TrimSpace(q.Prompt), "selected_options": selected, "custom_input": strings.TrimSpace(a.Text)})
	}
	return answers
}

// --- Event Metadata & Token Usage ---

type agentEventMetadata struct {
	AgentKind, RunID, AgentName, RootAgentName, SubAgentSessionID, SubAgentType, ParentCallID string
	AgentCycle, ResponseOrdinal                                                               int
	RunPath                                                                                   []string
	SubAgent                                                                                  bool
}

func (m agentEventMetadata) planMetadata() agentplan.Metadata {
	return agentplan.Metadata{
		AgentKind: m.AgentKind, RunID: m.RunID, AgentName: m.AgentName, RootAgentName: m.RootAgentName,
		RunPath: append([]string(nil), m.RunPath...), SubAgent: m.SubAgent, SubAgentSessionID: m.SubAgentSessionID, SubAgentType: m.SubAgentType,
	}
}

func planEventEmitter(emit func(agentrun.Event)) func(agentplan.Event) {
	if emit == nil {
		return nil
	}
	return func(ev agentplan.Event) { emit(agentrun.Event{Type: ev.Type, Data: ev.Data}) }
}

func (m agentEventMetadata) appendTo(data map[string]any) map[string]any {
	if data == nil {
		data = map[string]any{}
	}
	for k, v := range map[string]string{
		"agent_name": m.AgentName, "agent_kind": m.AgentKind, "run_id": m.RunID,
		"root_agent_name": m.RootAgentName, "subagent_session_id": m.SubAgentSessionID,
		"subagent_type": m.SubAgentType, "parent_call_id": m.ParentCallID,
	} {
		if v != "" {
			data[k] = v
		}
	}
	if len(m.RunPath) > 0 {
		data["run_path"] = append([]string(nil), m.RunPath...)
	}
	data["subagent"] = m.SubAgent
	return data
}

func eventMetadataFromData(data any) agentEventMetadata {
	meta := agentEventMetadata{
		AgentCycle: eventDataInt(data, "agent_cycle"), ResponseOrdinal: eventDataInt(data, "response_ordinal"),
		AgentKind: eventDataString(data, "agent_kind"), RunID: eventDataString(data, "run_id"),
		AgentName: eventDataString(data, "agent_name"), RootAgentName: eventDataString(data, "root_agent_name"),
		SubAgentSessionID: eventDataString(data, "subagent_session_id"), SubAgentType: eventDataString(data, "subagent_type"),
		ParentCallID: eventDataString(data, "parent_call_id"), SubAgent: eventDataBool(data, "subagent"),
	}
	if raw := eventDataField(data, "run_path"); raw != nil {
		switch v := raw.(type) {
		case []string:
			meta.RunPath = append([]string(nil), v...)
		case []any:
			for _, item := range v {
				if item != nil {
					if s := strings.TrimSpace(fmt.Sprint(item)); s != "" {
						meta.RunPath = append(meta.RunPath, s)
					}
				}
			}
		}
	}
	if meta.SubAgent && meta.SubAgentType == "" {
		meta.SubAgentType = meta.AgentName
	}
	return meta
}

func sanitizeSubAgentSessionPart(value string) string {
	var sb strings.Builder
	for _, r := range strings.TrimSpace(value) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			sb.WriteRune(r)
		} else {
			sb.WriteByte('-')
		}
	}
	return strings.Trim(sb.String(), "-_")
}

type runTokenUsage struct {
	RunID                  string                   `json:"run_id,omitempty"`
	AgentKind              string                   `json:"agent_kind,omitempty"`
	PromptTokens           int                      `json:"prompt_tokens,omitempty"`
	CachedPromptTokens     int                      `json:"cached_prompt_tokens,omitempty"`
	CacheWritePromptTokens int                      `json:"cache_write_prompt_tokens,omitempty"`
	UncachedPromptTokens   int                      `json:"uncached_prompt_tokens,omitempty"`
	CacheHitRate           float64                  `json:"cache_hit_rate,omitempty"`
	CompletionTokens       int                      `json:"completion_tokens,omitempty"`
	ReasoningTokens        int                      `json:"reasoning_tokens,omitempty"`
	TotalTokens            int                      `json:"total_tokens,omitempty"`
	ModelCalls             int                      `json:"model_calls,omitempty"`
	GeneratedBytes         int                      `json:"generated_bytes,omitempty"`
	Calls                  []session.TokenUsageCall `json:"usage_calls,omitempty"`
}

type runTokenUsageCollector struct {
	runID, agentKind string
	stats            runTokenUsage
	afterTools       []string
	emitted          bool
}

func newRunTokenUsageCollector(runID, agentKind string) *runTokenUsageCollector {
	return &runTokenUsageCollector{runID: strings.TrimSpace(runID), agentKind: strings.TrimSpace(agentKind)}
}

func (c *runTokenUsageCollector) AddMessage(msg *agentschema.Message) {
	if c == nil || msg == nil || msg.ResponseMeta == nil || msg.ResponseMeta.Usage == nil {
		return
	}
	u := msg.ResponseMeta.Usage
	if u.PromptTokens <= 0 && u.CompletionTokens <= 0 && u.TotalTokens <= 0 {
		return
	}
	c.stats.ModelCalls++
	uncached := max(0, u.PromptTokens-max(0, u.PromptTokenDetails.CachedTokens))
	call := session.TokenUsageCall{
		Index: c.stats.ModelCalls, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		FinishReason: strings.TrimSpace(msg.ResponseMeta.FinishReason), RequestedTools: toolNamesFromCalls(msg.ToolCalls),
		AfterTools: append([]string(nil), c.afterTools...), PromptTokens: u.PromptTokens,
		CachedPromptTokens: u.PromptTokenDetails.CachedTokens, CacheWritePromptTokens: u.PromptTokenDetails.CacheWriteTokens,
		UncachedPromptTokens: uncached, CompletionTokens: u.CompletionTokens, ReasoningTokens: u.CompletionTokensDetails.ReasoningTokens, TotalTokens: u.TotalTokens,
	}
	c.afterTools = nil
	if call.PromptTokens > 0 {
		call.CacheHitRate = roundRatio(float64(call.CachedPromptTokens) / float64(call.PromptTokens))
	}
	c.stats.Calls = append(c.stats.Calls, call)
	c.stats.PromptTokens += u.PromptTokens
	c.stats.CachedPromptTokens += u.PromptTokenDetails.CachedTokens
	c.stats.CacheWritePromptTokens += u.PromptTokenDetails.CacheWriteTokens
	c.stats.UncachedPromptTokens += uncached
	c.stats.CompletionTokens += u.CompletionTokens
	c.stats.ReasoningTokens += u.CompletionTokensDetails.ReasoningTokens
	c.stats.TotalTokens += u.TotalTokens
}

func (c *runTokenUsageCollector) NoteToolResult(name string) {
	if c == nil {
		return
	}
	if name = strings.TrimSpace(name); name == "" {
		return
	}
	for _, existing := range c.afterTools {
		if existing == name {
			return
		}
	}
	c.afterTools = append(c.afterTools, name)
}

func (c *runTokenUsageCollector) EmitIfAny(emit func(agentrun.Event), generatedBytes int) {
	if c == nil || c.emitted || c.stats.ModelCalls == 0 || emit == nil {
		return
	}
	c.emitted = true
	s := c.stats
	s.RunID, s.AgentKind, s.GeneratedBytes = c.runID, c.agentKind, generatedBytes
	if s.PromptTokens > 0 {
		s.CacheHitRate = roundRatio(float64(s.CachedPromptTokens) / float64(s.PromptTokens))
	}
	data := map[string]any{
		"created_at": time.Now().UTC().Format(time.RFC3339Nano), "run_id": s.RunID, "agent_kind": s.AgentKind,
		"prompt_tokens": s.PromptTokens, "cached_prompt_tokens": s.CachedPromptTokens, "uncached_prompt_tokens": s.UncachedPromptTokens,
		"cache_hit_rate": s.CacheHitRate, "completion_tokens": s.CompletionTokens, "reasoning_tokens": s.ReasoningTokens,
		"total_tokens": s.TotalTokens, "model_calls": s.ModelCalls, "generated_bytes": s.GeneratedBytes, "usage_calls": s.Calls,
	}
	if s.CacheWritePromptTokens > 0 {
		data["cache_write_prompt_tokens"] = s.CacheWritePromptTokens
	}
	emit(agentrun.Event{Type: "token_usage", Data: data})
}

func toolNamesFromCalls(calls []agentschema.ToolCall) []string {
	if len(calls) == 0 {
		return nil
	}
	names, seen := make([]string, 0, len(calls)), make(map[string]bool, len(calls))
	for _, c := range calls {
		if name := strings.TrimSpace(c.Function.Name); name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

func tokenUsageContent(s runTokenUsage) string {
	if s.PromptTokens <= 0 {
		return fmt.Sprintf("model_calls=%d total_tokens=%d", s.ModelCalls, s.TotalTokens)
	}
	return fmt.Sprintf("cache_hit_rate=%.1f%% prompt_tokens=%d cached_prompt_tokens=%d uncached_prompt_tokens=%d total_tokens=%d model_calls=%d",
		s.CacheHitRate*100, s.PromptTokens, s.CachedPromptTokens, s.UncachedPromptTokens, s.TotalTokens, s.ModelCalls)
}

func roundRatio(v float64) float64 {
	if v <= 0 {
		return 0
	}
	return math.Round(v*10000) / 10000
}
