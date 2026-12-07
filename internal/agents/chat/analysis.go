package chat

import (
	"fmt"
	"strings"

	"denova/internal/agents/prompts"

	agentmodel "github.com/alfredxw/denova/agent/model"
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
	ID         string `json:"id,omitempty"`
	Source     string `json:"source"`
	Title      string `json:"title"`
	Role       string `json:"role,omitempty"`
	Kind       string `json:"kind,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	Content    string `json:"content"`
	Note       string `json:"note,omitempty"`
	Bytes      int    `json:"bytes"`
	// TokenEstimate measures the displayed text, excluding request framing and image pixels.
	TokenEstimate int `json:"token_estimate"`
	// Parts decomposes provider-neutral message fields and safe opaque-state
	// metadata for diagnostics. Content remains the copyable message body.
	Parts []ContextAnalysisPart `json:"parts,omitempty"`
}

type ContextAnalysisPartInput struct {
	ID         string
	Source     string
	Title      string
	Role       string
	Kind       string
	ToolName   string
	ToolCallID string
	Content    string
	Note       string
}

func NewContextAnalysisPart(in ContextAnalysisPartInput) ContextAnalysisPart {
	content := in.Content
	return ContextAnalysisPart{
		ID:            strings.TrimSpace(in.ID),
		Source:        strings.TrimSpace(in.Source),
		Title:         strings.TrimSpace(in.Title),
		Role:          strings.TrimSpace(in.Role),
		Kind:          strings.TrimSpace(in.Kind),
		ToolName:      strings.TrimSpace(in.ToolName),
		ToolCallID:    strings.TrimSpace(in.ToolCallID),
		Content:       content,
		Note:          strings.TrimSpace(in.Note),
		Bytes:         len(content),
		TokenEstimate: agentmodel.EstimateTextTokens(content),
	}
}

func contextAnalysisPartFromMessage(id, source, title string, msg *agentschema.Message) ContextAnalysisPart {
	if msg == nil {
		return NewContextAnalysisPart(ContextAnalysisPartInput{ID: id, Source: source, Title: title})
	}
	input := ContextAnalysisPartInput{
		ID:      id,
		Source:  source,
		Title:   title,
		Role:    string(msg.Role),
		Kind:    string(msg.Role),
		Content: msg.Content,
	}
	switch msg.Role {
	case agentschema.User:
		input.Kind = "body"
	case agentschema.Assistant:
		input.Kind = "body"
		if len(msg.ToolCalls) > 0 {
			input.Kind = "tool_call"
			input.ToolName = contextAnalysisToolCallNames(msg.ToolCalls)
			input.ToolCallID = contextAnalysisToolCallIDs(msg.ToolCalls)
			if strings.TrimSpace(msg.Content) == "" {
				input.Title = "工具调用：" + firstNonEmpty(input.ToolName, "unknown_tool")
				input.Content = contextAnalysisToolCallsContent(msg.ToolCalls)
			} else {
				input.Title = "助手正文与工具调用：" + firstNonEmpty(input.ToolName, "unknown_tool")
				input.Content = strings.TrimRight(msg.Content, "\n") + "\n\n" + contextAnalysisToolCallsContent(msg.ToolCalls)
			}
		}
	case agentschema.ToolRole:
		input.Kind = "tool_result"
		input.ToolName = msg.ToolName
		input.ToolCallID = msg.ToolCallID
		input.Title = "工具结果：" + firstNonEmpty(strings.TrimSpace(msg.ToolName), "unknown_tool")
		if strings.TrimSpace(input.ToolCallID) != "" {
			input.Note = "tool_call_id=" + strings.TrimSpace(input.ToolCallID)
		}
	}
	part := NewContextAnalysisPart(input)
	if parts := contextAnalysisAssistantParts(id, source, msg); len(parts) > 0 {
		part.Parts = parts
	}
	return part
}

func contextAnalysisToolCallNames(calls []agentschema.ToolCall) string {
	names := make([]string, 0, len(calls))
	seen := make(map[string]bool, len(calls))
	for _, call := range calls {
		name := strings.TrimSpace(call.Function.Name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	return strings.Join(names, ", ")
}

func contextAnalysisToolCallIDs(calls []agentschema.ToolCall) string {
	ids := make([]string, 0, len(calls))
	for _, call := range calls {
		if id := strings.TrimSpace(call.ID); id != "" {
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
	for i, call := range calls {
		if i > 0 {
			sb.WriteString("\n")
		}
		name := strings.TrimSpace(call.Function.Name)
		if name == "" {
			name = "unknown_tool"
		}
		sb.WriteString(fmt.Sprintf("%d. %s", i+1, name))
		if id := strings.TrimSpace(call.ID); id != "" {
			sb.WriteString(" (id: ")
			sb.WriteString(id)
			sb.WriteString(")")
		}
		sb.WriteString("\narguments:\n")
		sb.WriteString(strings.TrimSpace(call.Function.Arguments))
		sb.WriteString("\n")
	}
	return strings.TrimRight(sb.String(), "\n")
}

func systemPromptAnalysisParts(composition prompts.SystemPromptComposition) []ContextAnalysisPart {
	resolvedFragments := composition.Fragments()
	fragments := make(map[string]prompts.SystemPromptFragment, len(resolvedFragments))
	for _, fragment := range resolvedFragments {
		fragments[fragment.ID] = fragment
	}
	manifest := composition.Manifest()
	parts := make([]ContextAnalysisPart, 0, len(manifest))
	for _, entry := range manifest {
		fragment, included := fragments[entry.ID]
		content := ""
		if included {
			content = fragment.Prefix + fragment.Content + fragment.Suffix
		}
		note := fmt.Sprintf("included=%t; original_bytes=%d; included_bytes=%d; original_sha=%s; included_sha=%s", entry.Included, entry.OriginalBytes, entry.IncludedBytes, entry.OriginalSHA, entry.IncludedSHA)
		if entry.Truncated {
			note += "; truncated=true"
		}
		if entry.Rejected {
			note += "; rejected=true"
		}
		if entry.Reason != "" {
			note += "; reason=" + entry.Reason
		}
		parts = append(parts, NewContextAnalysisPart(ContextAnalysisPartInput{
			ID: entry.ID, Source: entry.Source, Title: entry.Title, Role: "system", Kind: "system_fragment",
			Content: content, Note: note,
		}))
	}
	return parts
}
