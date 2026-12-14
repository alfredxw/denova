// Package context owns model-context assembly, compaction checkpoints, and read-only projections.
package context

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"denova/config"

	agentcontext "github.com/alfredxw/denova/agent/context"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

var ErrInvalidModelContextProtocol = errors.New("model context violates the tool call/result protocol")

const (
	PlacementLeadingMessage  = agentcontext.PlacementLeadingMessage
	PlacementFinalUserPrefix = agentcontext.PlacementFinalUserPrefix
	PlacementAuditOnly       = agentcontext.PlacementAuditOnly

	DefaultAuditPreviewChars = 100
	DefaultPreviewChars      = agentcontext.DefaultPreviewChars
	DefaultMaxFragmentBytes  = agentcontext.DefaultMaxFragmentBytes

	compactionSummaryPrefix        = "[Denova Context Compaction]"
	leadingSourceNote              = "The following content is a bounded, low-churn snapshot from the current workspace, placed near the beginning of model input for stable prefix caching. Use tools with the source path when more complete or current content is required."
	finalUserSourceNote            = "State snapshots may be stale; tool reads are authoritative."
	truncationNotice               = "Content truncated; use a tool to read the complete source if needed."
	contextSourceSeparator         = "\n\n---\n\n"
	compactionCheckpointSchemaText = "## Goal\n## Constraints\n## Current state\n## Decisions and rationale\n## Confirmed facts and sources\n## Tool outcomes and readable artifacts\n## Failures and rejected approaches\n## Unresolved issues\n## Next actions\n## Critical context that must not be lost\n"
	finalUserRequestWrapper        = "# Current User Request (Highest Priority)\n\n## Language Alignment\n\n- Use the same language as the current user input below for internal reasoning, thinking summaries, streamed thinking, intermediate progress updates, and all user-facing output.\n- Preserve fixed output protocols, JSON keys, code, paths, quoted source text, and any language explicitly required by the user or task.\n\n"
)

type (
	Placement            = agentcontext.Placement
	Budget               = agentcontext.Budget
	Fragment             = agentcontext.Fragment
	AssembleRequest      = agentcontext.AssembleRequest
	Result               = agentcontext.Result
	Source               = agentcontext.Source
	CompactionCheckpoint struct {
		Revision           uint64 `json:"revision"`
		Summary            string `json:"summary"`
		TokensBefore       int    `json:"tokens_before"`
		TokensAfter        int    `json:"tokens_after"`
		SourceMessageCount int    `json:"source_message_count"`
	}
	UserReference struct {
		Kind      string `json:"kind"`
		ID        string `json:"id,omitempty"`
		Label     string `json:"label"`
		Detail    string `json:"detail,omitempty"`
		StartLine int    `json:"start_line,omitempty"`
		EndLine   int    `json:"end_line,omitempty"`
	}
	ModelContextInput struct {
		UserMessage    string
		Attachments    []agentschema.Attachment
		UserReferences []UserReference
		Fragments      []Fragment
		Budget         Budget
	}
	ModelContextResult struct {
		Messages    []*agentschema.Message
		Context     Result
		CommitState any
	}
	ModelContextAssembler interface {
		AssembleModelContext(context.Context, string, ModelContextInput) (ModelContextResult, error)
	}
	denovaRenderer struct{}
)

func DefaultBudget() Budget                        { return agentcontext.DefaultBudget() }
func SourceSummary(sources []Source, n int) string { return agentcontext.SourceSummary(sources, n) }
func CompactionCheckpointSchema() string           { return compactionCheckpointSchemaText }
func ValidateToolArgumentsJSON(args string) error  { return agenttool.ValidateToolArgumentsJSON(args) }
func NewAssembler(budget Budget) *agentcontext.Assembler {
	return agentcontext.NewAssembler(budget, agentcontext.WithRenderer(denovaRenderer{}))
}
func IsCompactionSummaryMessage(m *agentschema.Message) bool {
	return m != nil && strings.HasPrefix(strings.TrimSpace(m.Content), compactionSummaryPrefix)
}

// TrimUTF8Bytes trims whitespace and bounds text without splitting a UTF-8 code point.
func TrimUTF8Bytes(value string, limit int) (string, bool) {
	value = strings.TrimSpace(value)
	if limit <= 0 {
		return "", value != ""
	}
	if len(value) <= limit {
		return value, false
	}
	for i := range value {
		if _, size := utf8.DecodeRuneInString(value[i:]); i+size > limit {
			return strings.TrimSpace(value[:i]), true
		}
	}
	return value, false
}

func ModelContextBudgetFor(conversation any) Budget {
	if p, ok := conversation.(interface{ ModelContextBudget() Budget }); ok {
		return p.ModelContextBudget()
	}
	return DefaultBudget()
}
func ContextBudgetForAgent(cfg *config.Config, agentKind string) Budget {
	r := config.ResolveAgentContext(cfg, agentKind)
	return Budget{MaxFragmentBytes: r.MaxFragmentBytes, MaxTotalBytes: r.MaxTotalInjectedBytes, MaxFragments: r.MaxFragments, MaxMetadataFieldBytes: r.MaxMetadataFieldBytes}
}
func AssembleModelContext(ctx context.Context, conversation any, originalMessage string, input ModelContextInput) (ModelContextResult, error) {
	if conversation == nil {
		return ModelContextResult{}, fmt.Errorf("conversation is required")
	}
	assembler, ok := conversation.(ModelContextAssembler)
	if !ok {
		return ModelContextResult{}, fmt.Errorf("conversation %T does not support pure model context assembly", conversation)
	}
	return assembler.AssembleModelContext(ctx, originalMessage, input)
}
func CommitModelInput(ctx context.Context, conversation any, originalMessage string, assembled ModelContextResult) error {
	if conversation == nil {
		return fmt.Errorf("conversation is required")
	}
	if c, ok := conversation.(interface {
		CommitModelInput(context.Context, string, ModelContextResult) error
	}); ok {
		return c.CommitModelInput(ctx, originalMessage, assembled)
	}
	return nil
}

func renderFragmentBlock(f Fragment, defaultTitle, note string) string {
	content := strings.TrimSpace(f.Content)
	if content == "" {
		return ""
	}
	if f.Source == "workspace.file.reference" {
		content = "```markdown\n" + content + "\n```"
	}
	if f.Truncated {
		content += "\n\n> " + truncationNotice
	}
	return "# " + cmp.Or(strings.TrimSpace(f.Title), defaultTitle) + "\n\n" + note + "\n\n" + content
}
func (denovaRenderer) RenderLeading(f Fragment) string {
	return renderFragmentBlock(f, "Stable Context", leadingSourceNote)
}
func (denovaRenderer) RenderFinalUser(userRequest string, fragments []Fragment) string {
	var blocks []string
	for _, f := range fragments {
		if f.Included {
			if block := renderFragmentBlock(f, "Current Dynamic Context", finalUserSourceNote); block != "" {
				blocks = append(blocks, block)
			}
		}
	}
	if len(blocks) == 0 {
		return userRequest
	}
	return strings.Join(blocks, contextSourceSeparator) + contextSourceSeparator + finalUserRequestWrapper + strings.TrimSpace(userRequest)
}

// NormalizeModelContextMessages repairs the provider-neutral tool protocol
// without applying retention, cleanup, or summarization policy.
func NormalizeModelContextMessages(messages []*agentschema.Message) ([]*agentschema.Message, error) {
	if len(messages) == 0 {
		return messages, nil
	}
	out := make([]*agentschema.Message, 0, len(messages))
	for i := 0; i < len(messages); {
		msg := messages[i]
		if msg == nil || msg.Role == agentschema.ToolRole {
			i++
			continue
		}
		switch msg.Role {
		case agentschema.System, agentschema.User, agentschema.RoleType("developer"):
			next := msg.Clone()
			next.ToolCalls, next.ToolCallID, next.ToolName, next.ToolResult = nil, "", "", nil
			out = append(out, next)
			i++
		case agentschema.Assistant:
			next := msg.Clone()
			next.ToolCallID, next.ToolName, next.ToolResult = "", "", nil
			if len(next.ToolCalls) == 0 {
				out = append(out, next)
				i++
				continue
			}
			var results []*agentschema.Message
			for i++; i < len(messages) && (messages[i] == nil || messages[i].Role == agentschema.ToolRole); i++ {
				if messages[i] != nil {
					results = append(results, messages[i])
				}
			}
			out = appendNormalizedToolBatch(out, next, results)
		default:
			return nil, fmt.Errorf("%w: message %d has unsupported role %q", ErrInvalidModelContextProtocol, i, msg.Role)
		}
	}
	return out, nil
}

func appendNormalizedToolBatch(dst []*agentschema.Message, next *agentschema.Message, results []*agentschema.Message) []*agentschema.Message {
	callCounts, resultIdxs := make(map[string]int, len(next.ToolCalls)), make(map[string][]int, len(results))
	for _, c := range next.ToolCalls {
		if id := strings.TrimSpace(c.ID); id != "" {
			callCounts[id]++
		}
	}
	for ri, r := range results {
		if id := strings.TrimSpace(r.ToolCallID); id != "" {
			resultIdxs[id] = append(resultIdxs[id], ri)
		}
	}
	keptCalls, keptResults := make([]agentschema.ToolCall, 0, len(next.ToolCalls)), make(map[int]bool, len(results))
	var missing []agentschema.ToolCall
	for _, c := range next.ToolCalls {
		id := strings.TrimSpace(c.ID)
		if id == "" || callCounts[id] != 1 {
			continue
		}
		switch idxs := resultIdxs[id]; len(idxs) {
		case 0:
			if _, err := agenttool.NormalizeToolCallForModelContext(c, nil); err == nil {
				keptCalls, missing = append(keptCalls, c), append(missing, c)
			}
		case 1:
			if ri := idxs[0]; results[ri].ToolCallID == id {
				if norm, err := agenttool.NormalizeToolCallForModelContext(c, results[ri].ToolResult); err == nil {
					keptCalls, keptResults[ri] = append(keptCalls, norm), true
				}
			}
		}
	}
	next.ToolCalls = keptCalls
	if len(keptCalls) == 0 && next.Content == "" && next.Name == "" && next.ReasoningContent == "" && len(next.MultiContent) == 0 && len(next.AssistantGenMultiContent) == 0 {
		return dst
	}
	dst = append(dst, next)
	for _, c := range missing {
		dst = append(dst, agentschema.ToolMessage(
			agenttool.SyntheticToolResult(agentschema.ToolResultError, agentschema.ToolSyntheticEffectUnknown, agenttool.UnknownToolEffectResult),
			strings.TrimSpace(c.ID), agentschema.WithToolName(c.Function.Name),
		))
	}
	for ri, r := range results {
		if keptResults[ri] {
			cloned := r.Clone()
			cloned.ToolCalls = nil
			dst = append(dst, cloned)
		}
	}
	return dst
}
