package chat

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"denova/config"
	agentcontext "denova/internal/agents/context"
	agentcompaction "denova/internal/agents/context/compaction"
	"denova/internal/agents/prompts"
	agentrun "denova/internal/agents/run"

	"github.com/alfredxw/denova/agent"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type (
	ContextAnalysis struct {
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
	ContextAnalysisCompaction struct {
		ID                 string `json:"id,omitempty"`
		Revision           uint64 `json:"revision"`
		Summary            string `json:"summary"`
		TokensBefore       int    `json:"tokens_before"`
		TokensAfter        int    `json:"tokens_after"`
		SourceMessageCount int    `json:"source_message_count,omitempty"`
		Removable          bool   `json:"removable"`
	}
	ContextAnalysisPart struct {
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
)

func makeAnalysisPart(id, source, title, role, kind, content, note string) ContextAnalysisPart {
	return ContextAnalysisPart{
		ID: strings.TrimSpace(id), Source: strings.TrimSpace(source), Title: strings.TrimSpace(title),
		Role: strings.TrimSpace(role), Kind: strings.TrimSpace(kind), Content: content, Note: strings.TrimSpace(note),
		Bytes: len(content), TokenEstimate: agentmodel.EstimateTextTokens(content),
	}
}

// BuildInspectedContextAnalysis projects an inspected provider request into Denova's diagnostics DTO.
func BuildInspectedContextAnalysis(cfg *config.Config, agentKind, mode string, composition prompts.SystemPromptComposition, inspection agent.Inspection) (ContextAnalysis, error) {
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
	size, err := inspection.ModelRequest.EstimateInput()
	if err != nil {
		return ContextAnalysis{}, err
	}
	systemPrompt, systemParts := inspectedSystemPrompt(composition, systemMessages)
	completionReserve, toolResultReserve := agentcompaction.EstimateProjectionReserves(cfg, agentKind, 0)
	window, threshold := config.ResolveAgentModel(cfg, agentKind).ContextWindowTokens, config.ResolveAgentContext(cfg, agentKind).CompactionThreshold
	var compaction *ContextAnalysisCompaction
	var compactionRevision uint64
	if c := inspection.Compaction; c != nil {
		window, threshold, compactionRevision = cmp.Or(inspection.CompactionMetrics.ContextWindowTokens, window), cmp.Or(inspection.CompactionMetrics.Threshold, threshold), c.Revision
		compaction = &ContextAnalysisCompaction{c.ID, c.Revision, c.Summary, c.TokensBefore, c.TokensAfter, c.SourceMessageCount, true}
	}
	if maxTokens := inspection.ModelRequest.Options.MaxTokens; maxTokens != nil {
		completionReserve = max(0, agentmodel.CapacityAwareTokenReserve(completionReserve+toolResultReserve, *maxTokens, window, threshold)-toolResultReserve)
	}
	projected, ratio := size.Tokens+completionReserve+toolResultReserve, 0.0
	if window > 0 {
		ratio = float64(projected) / float64(window)
	}
	parts := make([]ContextAnalysisPart, 0, len(inspection.ContextFragments))
	for _, f := range inspection.ContextFragments {
		if content := strings.TrimSpace(f.Content); content != "" && slices.ContainsFunc(messages, func(m *agentschema.Message) bool { return m != nil && strings.Contains(m.Content, content) }) {
			parts = append(parts, makeAnalysisPart(f.Resource, f.Source, f.Resource, "", "", f.Content,
				fmt.Sprintf("purpose=%s; revision=%s; placement=%s; hard_limit_bytes=%d", strings.TrimSpace(f.Purpose), strings.TrimSpace(f.Revision), f.Placement, f.HardLimit)))
		}
	}
	if len(parts) == 0 {
		parts = slices.Clone(contextMessages)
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
	last := &analysis.ContextMessages[len(analysis.ContextMessages)-1]
	last.Source, last.Title = "Current interactive turn / 本轮互动", "Interactive instruction and dynamic context / 互动指令与动态上下文"
	if trimmed := strings.TrimSpace(last.Content); trimmed != "" {
		instruction, dynamic, _ := strings.Cut(trimmed, "[Current Turn Runtime Context]")
		last.Parts = append(buildInteractiveTurnInstructionParts(strings.TrimSpace(instruction)), buildInteractiveDynamicContextParts(strings.TrimSpace(dynamic))...)
	}
	analysis.ContextParts = slices.Clone(analysis.ContextMessages)
	return analysis, nil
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
		frags, manifest := composition.Fragments(), composition.Manifest()
		parts := make([]ContextAnalysisPart, len(manifest))
		for i, e := range manifest {
			var f prompts.SystemPromptFragment
			if fi := slices.IndexFunc(frags, func(it prompts.SystemPromptFragment) bool { return it.ID == e.ID }); fi >= 0 {
				f = frags[fi]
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
			parts[i] = makeAnalysisPart(e.ID, e.Source, e.Title, "system", "system_fragment", f.Prefix+f.Content+f.Suffix, note)
		}
		return prompt, parts
	}
	parts := make([]ContextAnalysisPart, len(messages))
	for i, m := range messages {
		parts[i] = contextAnalysisPartFromMessage(fmt.Sprintf("system_message_%d", i+1), "Exact model request / 精确模型请求", fmt.Sprintf("System message %d / 系统消息 %d", i+1, i+1), m)
	}
	return prompt, parts
}
func contextAnalysisPartFromMessage(id, source, title string, msg *agentschema.Message) ContextAnalysisPart {
	if msg == nil {
		return makeAnalysisPart(id, source, title, "", "", "", "")
	}
	role, kind, content, toolName, toolCallID, note, callsText := string(msg.Role), string(msg.Role), msg.Content, "", "", "", ""
	switch msg.Role {
	case agentschema.User:
		kind = "body"
	case agentschema.Assistant:
		kind = "body"
		if len(msg.ToolCalls) > 0 {
			var idList []string
			var sb strings.Builder
			sb.WriteString("[工具调用]\n")
			for i, c := range msg.ToolCalls {
				if i > 0 {
					sb.WriteByte('\n')
				}
				fmt.Fprintf(&sb, "%d. %s", i+1, firstNonEmpty(c.Function.Name, "unknown_tool"))
				if cid := strings.TrimSpace(c.ID); cid != "" {
					idList = append(idList, cid)
					sb.WriteString(" (id: " + cid + ")")
				}
				sb.WriteString("\narguments:\n" + strings.TrimSpace(c.Function.Arguments) + "\n")
			}
			kind, toolName, toolCallID, callsText = "tool_call", strings.Join(agentrun.ToolNamesFromCalls(msg.ToolCalls), ", "), strings.Join(idList, ", "), strings.TrimRight(sb.String(), "\n")
			if strings.TrimSpace(msg.Content) == "" {
				title, content = "工具调用："+firstNonEmpty(toolName, "unknown_tool"), callsText
			} else {
				title, content = "助手正文与工具调用："+firstNonEmpty(toolName, "unknown_tool"), strings.TrimRight(msg.Content, "\n")+"\n\n"+callsText
			}
		}
	case agentschema.ToolRole:
		kind, toolName, toolCallID, title = "tool_result", msg.ToolName, msg.ToolCallID, "工具结果："+firstNonEmpty(msg.ToolName, "unknown_tool")
		if idStr := strings.TrimSpace(toolCallID); idStr != "" {
			note = "tool_call_id=" + idStr
		}
	}
	part := makeAnalysisPart(id, source, title, role, kind, content, note)
	part.ToolName, part.ToolCallID = strings.TrimSpace(toolName), strings.TrimSpace(toolCallID)
	if contExtra, hasReasoning := providers.ContinuationExtra(msg.Extra), strings.TrimSpace(msg.ReasoningContent) != ""; msg.Role == agentschema.Assistant && (hasReasoning || len(contExtra) > 0) {
		addSub := func(suffix, subTitle, subKind, text, subNote string) *ContextAnalysisPart {
			part.Parts = append(part.Parts, makeAnalysisPart(id+suffix, source, subTitle, role, subKind, text, subNote))
			return &part.Parts[len(part.Parts)-1]
		}
		if hasReasoning {
			addSub("_reasoning", "推理摘要 / Reasoning summary", "reasoning", msg.ReasoningContent, "")
		}
		if strings.TrimSpace(msg.Content) != "" {
			addSub("_body", "助手正文 / Assistant body", "body", msg.Content, "")
		}
		if len(msg.ToolCalls) > 0 {
			p := addSub("_tool_calls", "工具调用 / Tool calls", "tool_call", callsText, "")
			p.ToolName, p.ToolCallID = part.ToolName, part.ToolCallID
		}
		if stored, ok := contExtra[providers.ExtraKeyContinuation]; ok {
			cNote := "metadata unavailable / 元数据不可用"
			if cont, ok := decodeEventJSON[providers.Continuation](stored); ok {
				cNote = fmt.Sprintf("provider=%s · protocol=%s · model=%s · payload_bytes=%d", cont.Provider, cont.Protocol, strings.TrimSpace(cont.Model), len(cont.Payload))
			}
			addSub("_provider_continuation", "不透明模型延续状态 / Opaque model continuation", "provider_continuation", "Opaque provider payload retained; raw content hidden.\n已保留不透明模型载荷；原始内容已隐藏。", cNote)
		}
	}
	return part
}
func buildInteractiveTurnInstructionParts(content string) []ContextAnalysisPart {
	const directorPrefix, directorEnd, builtInPrefix = "\n\nStoryteller context rule for this turn:\n", "\n\nThe rule above must materially affect", "\n\nContinue the interactive story"
	_, tail, ok := strings.Cut(content, "User action:\n")
	if !strings.HasPrefix(content, "# Current turn") || !ok {
		return nil
	}
	dirOff, builtOff, end := strings.Index(tail, directorPrefix), strings.Index(tail, builtInPrefix), len(tail)
	if dirOff >= 0 {
		end = dirOff
	} else if builtOff >= 0 {
		end = builtOff
	}
	parts, builtIn := []ContextAnalysisPart{makeAnalysisPart("interactive_instruction_action", "Current turn action", "Current user action", "user", "body", strings.TrimSpace(tail[:end]), "final_user_message")}, ""
	if dirOff >= 0 {
		if rules, rest, hasEnd := strings.Cut(tail[dirOff+len(directorPrefix):], directorEnd); hasEnd {
			parts = append(parts, makeAnalysisPart("interactive_instruction_director_rules", "StoryTeller.turn_context", "Storyteller context rule for this turn", "", "body", strings.TrimSpace(rules), "final_user_message"))
			builtIn = strings.TrimSpace(directorEnd + rest)
		}
	} else if builtOff >= 0 {
		builtIn = strings.TrimSpace(tail[builtOff:])
	}
	if builtIn != "" {
		parts = append(parts, makeAnalysisPart("interactive_instruction_runtime_rules", "Denova built-in", "Interactive turn execution rules", "", "body", builtIn, "final_user_message"))
	}
	return parts
}
func buildInteractiveDynamicContextParts(content string) []ContextAnalysisPart {
	if content == "" {
		return nil
	}
	lines := strings.Split(content, "\n")
	type sec struct {
		idx                 int
		title, source, note string
		hasSource           bool
	}
	var sections []sec
	anySource := false
	for i, raw := range lines {
		heading, ok := strings.CutPrefix(strings.TrimSpace(raw), "## ")
		if !ok {
			continue
		}
		title, rawSource, source, note := strings.TrimSpace(heading), "", "", ""
		for _, pair := range [][2]string{{"（source:", "）"}, {"(source:", ")"}} {
			if b, a, ok := strings.Cut(title, pair[0]); ok {
				title, rawSource = strings.TrimSpace(b), strings.TrimSpace(strings.TrimSuffix(a, pair[1]))
				break
			}
		}
		if rawSource != "" {
			src, qual, _ := strings.Cut(rawSource, ",")
			source, note = strings.TrimSpace(src), strings.TrimSpace(qual)
		}
		has := strings.Contains(heading, "source:")
		anySource = anySource || has
		sections = append(sections, sec{i, firstNonEmpty(title, "Dynamic context fragment"), firstNonEmpty(source, "Current turn dynamic context"), note, has})
	}
	if anySource {
		sections = slices.DeleteFunc(sections, func(s sec) bool { return !s.hasSource })
	}
	parts, preEnd := make([]ContextAnalysisPart, 0, len(sections)+1), len(lines)
	if len(sections) > 0 {
		preEnd = sections[0].idx
	}
	if preamble := strings.TrimSpace(strings.Join(lines[:preEnd], "\n")); preamble != "" {
		parts = append(parts, makeAnalysisPart("interactive_dynamic_rules", "Denova built-in", "Dynamic context rules", "", "body", preamble, "final_user_message"))
	}
	carried, partIdx := "", 0
	for i, s := range sections {
		end := len(lines)
		if i+1 < len(sections) {
			end = sections[i+1].idx
		}
		body, note := strings.TrimSpace(strings.Join(lines[s.idx+1:end], "\n")), strings.Join(uniqueTrimmed([]string{carried, s.note}), " · ")
		if body == "" && i+1 < len(sections) && sections[i+1].title == s.title && sections[i+1].source == s.source {
			carried = note
			continue
		}
		carried, partIdx = "", partIdx+1
		parts = append(parts, makeAnalysisPart(fmt.Sprintf("interactive_dynamic_part_%02d", partIdx), s.source, s.title, "", "body", body, strings.Join(uniqueTrimmed([]string{note, "final_user_message"}), " · ")))
	}
	return parts
}
