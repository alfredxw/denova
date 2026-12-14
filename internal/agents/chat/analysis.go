package chat

import (
	"encoding/json"
	"fmt"
	"strings"

	"denova/config"
	agentcontext "denova/internal/agents/context"
	agentcompaction "denova/internal/agents/context/compaction"
	"denova/internal/agents/prompts"

	"github.com/alfredxw/denova/agent"
	sdkcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type ContextAnalysis struct {
	AgentKind                string                     `json:"agent_kind"`
	Mode                     string                     `json:"mode"`
	SystemPrompt             string                     `json:"system_prompt"`
	SystemPromptParts        []ContextAnalysisPart      `json:"system_prompt_parts"`
	ContextParts             []ContextAnalysisPart      `json:"context_parts"`
	ContextMessages          []ContextAnalysisPart      `json:"context_messages"`
	MessageCount             int                        `json:"message_count"`
	TokenEstimate            int                        `json:"token_estimate"`
	ProjectedTokenEstimate   int                        `json:"projected_token_estimate"`
	ReservedCompletionTokens int                        `json:"reserved_completion_tokens"`
	ReservedToolResultTokens int                        `json:"reserved_tool_result_tokens"`
	ContextWindowTokens      int                        `json:"context_window_tokens"`
	ContextUsageRatio        float64                    `json:"context_usage_ratio"`
	CompactionRevision       uint64                     `json:"compaction_revision,omitempty"`
	CompactionActive         bool                       `json:"compaction_active,omitempty"`
	WouldCompact             bool                       `json:"would_compact,omitempty"`
	Compaction               *ContextAnalysisCompaction `json:"compaction,omitempty"`
}

type ContextAnalysisCompaction struct {
	ID                 string `json:"id,omitempty"`
	Revision           uint64 `json:"revision"`
	Summary            string `json:"summary"`
	TokensBefore       int    `json:"tokens_before"`
	TokensAfter        int    `json:"tokens_after"`
	SourceMessageCount int    `json:"source_message_count,omitempty"`
	Removable          bool   `json:"removable"`
}

type ContextAnalysisPart struct {
	ID            string                `json:"id,omitempty"`
	Source        string                `json:"source"`
	Title         string                `json:"title"`
	Role          string                `json:"role,omitempty"`
	Kind          string                `json:"kind,omitempty"`
	ToolName      string                `json:"tool_name,omitempty"`
	ToolCallID    string                `json:"tool_call_id,omitempty"`
	Content       string                `json:"content"`
	Note          string                `json:"note,omitempty"`
	Bytes         int                   `json:"bytes"`
	TokenEstimate int                   `json:"token_estimate"`
	Parts         []ContextAnalysisPart `json:"parts,omitempty"`
}

type ContextAnalysisPartInput struct {
	ID, Source, Title, Role, Kind, ToolName, ToolCallID, Content, Note string
}

func NewContextAnalysisPart(in ContextAnalysisPartInput) ContextAnalysisPart {
	return ContextAnalysisPart{
		ID: strings.TrimSpace(in.ID), Source: strings.TrimSpace(in.Source), Title: strings.TrimSpace(in.Title),
		Role: strings.TrimSpace(in.Role), Kind: strings.TrimSpace(in.Kind), ToolName: strings.TrimSpace(in.ToolName),
		ToolCallID: strings.TrimSpace(in.ToolCallID), Content: in.Content, Note: strings.TrimSpace(in.Note),
		Bytes: len(in.Content), TokenEstimate: agentmodel.EstimateTextTokens(in.Content),
	}
}

// BuildInspectedContextAnalysis projects an inspected provider request into Denova's diagnostics DTO.
func BuildInspectedContextAnalysis(
	cfg *config.Config, agentKind, mode string, composition prompts.SystemPromptComposition, inspection agent.Inspection,
) (ContextAnalysis, error) {
	messages := inspection.ModelRequest.Messages
	stablePrefix := min(max(0, inspection.ModelRequest.StablePrefixMessages), len(messages))
	var systemMessages []*agentschema.Message
	contextMessages := make([]ContextAnalysisPart, 0, len(messages))
	for i, msg := range messages {
		if msg == nil {
			continue
		}
		if msg.Role == agentschema.System {
			systemMessages = append(systemMessages, msg)
			continue
		}
		source, title := "Conversation history / 会话历史", fmt.Sprintf("Model message %d / 模型消息 %d", i+1, i+1)
		switch {
		case agentcontext.IsCompactionSummaryMessage(msg):
			source, title = "Compaction / 上下文压缩", "Model-visible history checkpoint / 模型可见历史检查点"
		case i < stablePrefix:
			source, title = "Stable context / 稳定上下文", "Stable model-prefix message / 稳定模型前缀消息"
		case i == len(messages)-1:
			source, title = "Current turn / 本轮上下文", "Current user message / 本轮用户消息"
		}
		contextMessages = append(contextMessages, contextAnalysisPartFromMessage(fmt.Sprintf("model_message_%d", i+1), source, title, msg))
	}

	systemPrompt, systemParts := inspectedSystemPrompt(composition, systemMessages)
	size, err := inspection.ModelRequest.EstimateInput()
	if err != nil {
		return ContextAnalysis{}, err
	}
	completionReserve, toolResultReserve := agentcompaction.EstimateProjectionReserves(cfg, agentKind, 0)
	window := config.ResolveAgentModel(cfg, agentKind).ContextWindowTokens
	threshold := config.ResolveAgentContext(cfg, agentKind).CompactionThreshold
	if inspection.Compaction != nil {
		if inspection.CompactionMetrics.ContextWindowTokens > 0 {
			window = inspection.CompactionMetrics.ContextWindowTokens
		}
		if inspection.CompactionMetrics.Threshold > 0 {
			threshold = inspection.CompactionMetrics.Threshold
		}
	}
	if maxTokens := inspection.ModelRequest.Options.MaxTokens; maxTokens != nil {
		totalReserve := agentmodel.CapacityAwareTokenReserve(completionReserve+toolResultReserve, *maxTokens, window, threshold)
		completionReserve = max(0, totalReserve-toolResultReserve)
	}
	projected := size.Tokens + completionReserve + toolResultReserve
	ratio := 0.0
	if window > 0 {
		ratio = float64(projected) / float64(window)
	}
	parts := inspectedContextProvenanceParts(inspection)
	if len(parts) == 0 {
		parts = append([]ContextAnalysisPart(nil), contextMessages...)
	}
	var compaction *ContextAnalysisCompaction
	var compactionRevision uint64
	if c := inspection.Compaction; c != nil {
		compactionRevision = c.Revision
		compaction = &ContextAnalysisCompaction{ID: c.ID, Revision: c.Revision, Summary: c.Summary, TokensBefore: c.TokensBefore, TokensAfter: c.TokensAfter, SourceMessageCount: c.SourceMessageCount, Removable: true}
	}
	return ContextAnalysis{
		AgentKind: agentKind, Mode: mode, SystemPrompt: systemPrompt, SystemPromptParts: systemParts,
		ContextParts: parts, ContextMessages: contextMessages, MessageCount: len(contextMessages),
		TokenEstimate: size.Tokens, ProjectedTokenEstimate: projected, ReservedCompletionTokens: completionReserve,
		ReservedToolResultTokens: toolResultReserve, ContextWindowTokens: window, ContextUsageRatio: ratio,
		CompactionRevision: compactionRevision, CompactionActive: compaction != nil,
		WouldCompact: window > 0 && threshold > 0 && ratio >= threshold, Compaction: compaction,
	}, nil
}

// BuildInteractiveInspectedContextAnalysis adds structured breakdown for the final interactive turn prompt.
func BuildInteractiveInspectedContextAnalysis(cfg *config.Config, composition prompts.SystemPromptComposition, inspection agent.Inspection) (ContextAnalysis, error) {
	analysis, err := BuildInspectedContextAnalysis(cfg, config.AgentKindInteractiveStory, "interactive", composition, inspection)
	if err != nil || len(analysis.ContextMessages) == 0 {
		return analysis, err
	}
	last := len(analysis.ContextMessages) - 1
	analysis.ContextMessages[last].Source = "Current interactive turn / 本轮互动"
	analysis.ContextMessages[last].Title = "Interactive instruction and dynamic context / 互动指令与动态上下文"
	analysis.ContextMessages[last].Parts = buildInteractiveStoryInstructionContextParts(analysis.ContextMessages[last].Content)
	analysis.ContextParts = append([]ContextAnalysisPart(nil), analysis.ContextMessages...)
	return analysis, nil
}

func inspectedContextProvenanceParts(inspection agent.Inspection) []ContextAnalysisPart {
	parts := make([]ContextAnalysisPart, 0, len(inspection.ContextFragments))
	for _, f := range inspection.ContextFragments {
		content := strings.TrimSpace(f.Content)
		if content == "" {
			continue
		}
		found := false
		for _, m := range inspection.ModelRequest.Messages {
			if m != nil && strings.Contains(m.Content, content) {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		parts = append(parts, NewContextAnalysisPart(ContextAnalysisPartInput{
			ID: f.Resource, Source: f.Source, Title: f.Resource, Content: f.Content,
			Note: fmt.Sprintf("purpose=%s; revision=%s; placement=%s; hard_limit_bytes=%d", strings.TrimSpace(f.Purpose), strings.TrimSpace(f.Revision), f.Placement, f.HardLimit),
		}))
	}
	return parts
}

func inspectedSystemPrompt(composition prompts.SystemPromptComposition, messages []*agentschema.Message) (string, []ContextAnalysisPart) {
	contents := make([]string, 0, len(messages))
	for _, m := range messages {
		if m != nil {
			contents = append(contents, m.Content)
		}
	}
	prompt := strings.Join(contents, "\n\n")
	if len(messages) == 1 && composition.Instruction() == messages[0].Content {
		return prompt, systemPromptAnalysisParts(composition)
	}
	parts := make([]ContextAnalysisPart, 0, len(messages))
	for i, m := range messages {
		parts = append(parts, contextAnalysisPartFromMessage(fmt.Sprintf("system_message_%d", i+1), "Exact model request / 精确模型请求", fmt.Sprintf("System message %d / 系统消息 %d", i+1, i+1), m))
	}
	return prompt, parts
}

func systemPromptAnalysisParts(composition prompts.SystemPromptComposition) []ContextAnalysisPart {
	byID := make(map[string]prompts.SystemPromptFragment)
	for _, f := range composition.Fragments() {
		byID[f.ID] = f
	}
	manifest := composition.Manifest()
	parts := make([]ContextAnalysisPart, 0, len(manifest))
	for _, e := range manifest {
		content := ""
		if f, ok := byID[e.ID]; ok {
			content = f.Prefix + f.Content + f.Suffix
		}
		note := fmt.Sprintf("included=%t; original_bytes=%d; included_bytes=%d; original_sha=%s; included_sha=%s", e.Included, e.OriginalBytes, e.IncludedBytes, e.OriginalSHA, e.IncludedSHA)
		if e.Truncated {
			note += "; truncated=true"
		}
		if e.Rejected {
			note += "; rejected=true"
		}
		if e.Reason != "" {
			note += "; reason=" + e.Reason
		}
		parts = append(parts, NewContextAnalysisPart(ContextAnalysisPartInput{ID: e.ID, Source: e.Source, Title: e.Title, Role: "system", Kind: "system_fragment", Content: content, Note: note}))
	}
	return parts
}

func contextAnalysisPartFromMessage(id, source, title string, msg *agentschema.Message) ContextAnalysisPart {
	if msg == nil {
		return NewContextAnalysisPart(ContextAnalysisPartInput{ID: id, Source: source, Title: title})
	}
	in := ContextAnalysisPartInput{ID: id, Source: source, Title: title, Role: string(msg.Role), Kind: string(msg.Role), Content: msg.Content}
	switch msg.Role {
	case agentschema.User:
		in.Kind = "body"
	case agentschema.Assistant:
		in.Kind = "body"
		if len(msg.ToolCalls) > 0 {
			in.Kind = "tool_call"
			in.ToolName = strings.Join(toolNamesFromCalls(msg.ToolCalls), ", ")
			in.ToolCallID = contextAnalysisToolCallIDs(msg.ToolCalls)
			if strings.TrimSpace(msg.Content) == "" {
				in.Title = "工具调用：" + firstNonEmpty(in.ToolName, "unknown_tool")
				in.Content = contextAnalysisToolCallsContent(msg.ToolCalls)
			} else {
				in.Title = "助手正文与工具调用：" + firstNonEmpty(in.ToolName, "unknown_tool")
				in.Content = strings.TrimRight(msg.Content, "\n") + "\n\n" + contextAnalysisToolCallsContent(msg.ToolCalls)
			}
		}
	case agentschema.ToolRole:
		in.Kind, in.ToolName, in.ToolCallID = "tool_result", msg.ToolName, msg.ToolCallID
		in.Title = "工具结果：" + firstNonEmpty(msg.ToolName, "unknown_tool")
		if idStr := strings.TrimSpace(in.ToolCallID); idStr != "" {
			in.Note = "tool_call_id=" + idStr
		}
	}
	part := NewContextAnalysisPart(in)
	if subParts := contextAnalysisAssistantParts(id, source, msg); len(subParts) > 0 {
		part.Parts = subParts
	}
	return part
}

func contextAnalysisToolCallIDs(calls []agentschema.ToolCall) string {
	ids := make([]string, 0, len(calls))
	for _, c := range calls {
		if id := strings.TrimSpace(c.ID); id != "" {
			ids = append(ids, id)
		}
	}
	return strings.Join(ids, ", ")
}

func contextAnalysisToolCallsContent(calls []agentschema.ToolCall) string {
	if len(calls) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("[工具调用]\n")
	for i, c := range calls {
		if i > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString(fmt.Sprintf("%d. %s", i+1, firstNonEmpty(c.Function.Name, "unknown_tool")))
		if id := strings.TrimSpace(c.ID); id != "" {
			sb.WriteString(" (id: " + id + ")")
		}
		sb.WriteString("\narguments:\n" + strings.TrimSpace(c.Function.Arguments) + "\n")
	}
	return strings.TrimRight(sb.String(), "\n")
}

func contextAnalysisAssistantParts(id, source string, msg *agentschema.Message) []ContextAnalysisPart {
	if msg == nil || msg.Role != agentschema.Assistant || (strings.TrimSpace(msg.ReasoningContent) == "" && len(providers.ContinuationExtra(msg.Extra)) == 0) {
		return nil
	}
	var parts []ContextAnalysisPart
	if strings.TrimSpace(msg.ReasoningContent) != "" {
		parts = append(parts, NewContextAnalysisPart(ContextAnalysisPartInput{ID: id + "_reasoning", Source: source, Title: "推理摘要 / Reasoning summary", Role: string(agentschema.Assistant), Kind: "reasoning", Content: msg.ReasoningContent}))
	}
	if strings.TrimSpace(msg.Content) != "" {
		parts = append(parts, NewContextAnalysisPart(ContextAnalysisPartInput{ID: id + "_body", Source: source, Title: "助手正文 / Assistant body", Role: string(agentschema.Assistant), Kind: "body", Content: msg.Content}))
	}
	if len(msg.ToolCalls) > 0 {
		parts = append(parts, NewContextAnalysisPart(ContextAnalysisPartInput{
			ID: id + "_tool_calls", Source: source, Title: "工具调用 / Tool calls", Role: string(agentschema.Assistant), Kind: "tool_call",
			ToolName: strings.Join(toolNamesFromCalls(msg.ToolCalls), ", "), ToolCallID: contextAnalysisToolCallIDs(msg.ToolCalls), Content: contextAnalysisToolCallsContent(msg.ToolCalls),
		}))
	}
	if stored, ok := providers.ContinuationExtra(msg.Extra)[providers.ExtraKeyContinuation]; ok {
		in := ContextAnalysisPartInput{
			ID: id + "_provider_continuation", Source: source, Title: "不透明模型延续状态 / Opaque model continuation",
			Role: string(agentschema.Assistant), Kind: "provider_continuation",
			Content: "Opaque provider payload retained; raw content hidden.\n已保留不透明模型载荷；原始内容已隐藏。",
		}
		var cont providers.Continuation
		if raw, err := json.Marshal(stored); err == nil && json.Unmarshal(raw, &cont) == nil {
			in.Note = fmt.Sprintf("provider=%s · protocol=%s · model=%s · payload_bytes=%d", cont.Provider, cont.Protocol, strings.TrimSpace(cont.Model), len(cont.Payload))
		} else {
			in.Note = "metadata unavailable / 元数据不可用"
		}
		parts = append(parts, NewContextAnalysisPart(in))
	}
	return parts
}

func buildInteractiveStoryInstructionContextParts(content string) []ContextAnalysisPart {
	content = strings.TrimSpace(content)
	if content == "" {
		return nil
	}
	instruction, dynamic, _ := strings.Cut(content, "[Current Turn Runtime Context]")
	parts := buildInteractiveTurnInstructionParts(strings.TrimSpace(instruction))
	return append(parts, buildInteractiveDynamicContextParts(strings.TrimSpace(dynamic))...)
}

func buildInteractiveTurnInstructionParts(content string) []ContextAnalysisPart {
	const (
		actionPrefix        = "User action:\n"
		directorRulesPrefix = "\n\nStoryteller context rule for this turn:\n"
		directorRulesEnd    = "\n\nThe rule above must materially affect"
		builtInPrefix       = "\n\nContinue the interactive story"
	)
	if !strings.HasPrefix(content, "# Current turn") {
		return nil
	}
	_, actionTail, ok := strings.Cut(content, actionPrefix)
	if !ok {
		return nil
	}
	actionEnd := len(actionTail)
	directorOffset := strings.Index(actionTail, directorRulesPrefix)
	builtInOffset := strings.Index(actionTail, builtInPrefix)
	if directorOffset >= 0 {
		actionEnd = directorOffset
	} else if builtInOffset >= 0 {
		actionEnd = builtInOffset
	}
	parts := []ContextAnalysisPart{NewContextAnalysisPart(ContextAnalysisPartInput{
		ID: "interactive_instruction_action", Source: "Current turn action", Title: "Current user action", Role: "user", Kind: "body",
		Content: strings.TrimSpace(actionTail[:actionEnd]), Note: "final_user_message",
	})}
	builtIn := ""
	if directorOffset >= 0 {
		if rules, rest, hasEnd := strings.Cut(actionTail[directorOffset+len(directorRulesPrefix):], directorRulesEnd); hasEnd {
			parts = append(parts, NewContextAnalysisPart(ContextAnalysisPartInput{
				ID: "interactive_instruction_director_rules", Source: "StoryTeller.turn_context", Title: "Storyteller context rule for this turn", Kind: "body",
				Content: strings.TrimSpace(rules), Note: "final_user_message",
			}))
			builtIn = strings.TrimSpace(directorRulesEnd + rest)
		}
	} else if builtInOffset >= 0 {
		builtIn = strings.TrimSpace(actionTail[builtInOffset:])
	}
	if builtIn != "" {
		parts = append(parts, NewContextAnalysisPart(ContextAnalysisPartInput{
			ID: "interactive_instruction_runtime_rules", Source: "Denova built-in", Title: "Interactive turn execution rules", Kind: "body",
			Content: builtIn, Note: "final_user_message",
		}))
	}
	return parts
}

func buildInteractiveDynamicContextParts(content string) []ContextAnalysisPart {
	if content == "" {
		return nil
	}
	type headingSec struct {
		start, contentStart int
		heading             string
	}
	findSections := func(requireSource bool) []headingSec {
		var secs []headingSec
		for off := 0; off < len(content); {
			end := strings.IndexByte(content[off:], '\n')
			if end < 0 {
				end = len(content)
			} else {
				end += off
			}
			line := strings.TrimSpace(content[off:end])
			if strings.HasPrefix(line, "## ") && (!requireSource || strings.Contains(line, "source:")) {
				cs := min(end+1, len(content))
				secs = append(secs, headingSec{start: off, contentStart: cs, heading: strings.TrimSpace(strings.TrimPrefix(line, "## "))})
			}
			if end >= len(content) {
				break
			}
			off = end + 1
		}
		return secs
	}
	sections := findSections(true)
	if len(sections) == 0 {
		sections = findSections(false)
	}
	parts := make([]ContextAnalysisPart, 0, len(sections)+1)
	preambleEnd := len(content)
	if len(sections) > 0 {
		preambleEnd = sections[0].start
	}
	if preamble := strings.TrimSpace(content[:preambleEnd]); preamble != "" {
		parts = append(parts, NewContextAnalysisPart(ContextAnalysisPartInput{
			ID: "interactive_dynamic_rules", Source: "Denova built-in", Title: "Dynamic context rules", Kind: "body", Content: preamble, Note: "final_user_message",
		}))
	}
	carriedNote, partIndex := "", 0
	for i, sec := range sections {
		end := len(content)
		if i+1 < len(sections) {
			end = sections[i+1].start
		}
		title, source, note := interactiveDynamicContextHeadingMeta(sec.heading)
		body := strings.TrimSpace(content[sec.contentStart:end])
		note = joinContextAnalysisNotes(carriedNote, note)
		if body == "" && i+1 < len(sections) {
			nextTitle, nextSource, _ := interactiveDynamicContextHeadingMeta(sections[i+1].heading)
			if nextTitle == title && nextSource == source {
				carriedNote = note
				continue
			}
		}
		carriedNote = ""
		partIndex++
		parts = append(parts, NewContextAnalysisPart(ContextAnalysisPartInput{
			ID: fmt.Sprintf("interactive_dynamic_part_%02d", partIndex), Source: source, Title: title, Kind: "body",
			Content: body, Note: joinContextAnalysisNotes(note, "final_user_message"),
		}))
	}
	return parts
}

func interactiveDynamicContextHeadingMeta(heading string) (title, source, note string) {
	title = strings.TrimSpace(heading)
	rawSource := ""
	if before, after, ok := strings.Cut(title, "（source:"); ok {
		title, rawSource = strings.TrimSpace(before), strings.TrimSpace(strings.TrimSuffix(after, "）"))
	} else if before, after, ok := strings.Cut(title, "(source:"); ok {
		title, rawSource = strings.TrimSpace(before), strings.TrimSpace(strings.TrimSuffix(after, ")"))
	}
	if rawSource != "" {
		source = rawSource
		if src, qual, ok := strings.Cut(rawSource, ","); ok {
			source, note = strings.TrimSpace(src), strings.TrimSpace(qual)
		}
	}
	return firstNonEmpty(title, "Dynamic context fragment"), firstNonEmpty(source, "Current turn dynamic context"), note
}

func joinContextAnalysisNotes(values ...string) string {
	var parts []string
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, " · ")
}

var _ = sdkcompaction.CompactionState{}
