// Package context owns model-context assembly, compaction checkpoints, and read-only projections.
package context

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"denova/config"

	agentcontext "github.com/alfredxw/denova/agent/context"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type Placement = agentcontext.Placement
type Budget = agentcontext.Budget
type Fragment = agentcontext.Fragment
type AssembleRequest = agentcontext.AssembleRequest
type Result = agentcontext.Result
type Source = agentcontext.Source
type LedgerPart = agentcontext.LedgerPart
type AnalysisPart = agentcontext.AnalysisPart
type Assembler = agentcontext.Assembler

const (
	PlacementLeadingMessage  = agentcontext.PlacementLeadingMessage
	PlacementFinalUserPrefix = agentcontext.PlacementFinalUserPrefix
	PlacementAuditOnly       = agentcontext.PlacementAuditOnly

	DefaultAuditPreviewChars     = 100
	DefaultPreviewChars          = agentcontext.DefaultPreviewChars
	DefaultMaxFragmentBytes      = agentcontext.DefaultMaxFragmentBytes
	DefaultMaxTotalBytes         = agentcontext.DefaultMaxTotalBytes
	DefaultMaxFragments          = agentcontext.DefaultMaxFragments
	DefaultMaxMetadataFieldBytes = agentcontext.DefaultMaxMetadataFieldBytes

	CompactionSummaryPrefix = "[Denova Context Compaction]"

	finalUserSourceNote     = "State snapshots may be stale; tool reads are authoritative."
	truncationNotice        = "Content truncated; use a tool to read the complete source if needed."
	contextSourceSeparator  = "\n\n---\n\n"
	finalUserRequestWrapper = "# Current User Request (Highest Priority)\n\n" +
		"## Language Alignment\n\n" +
		"- Use the same language as the current user input below for internal reasoning, thinking summaries, streamed thinking, intermediate progress updates, and all user-facing output.\n" +
		"- Preserve fixed output protocols, JSON keys, code, paths, quoted source text, and any language explicitly required by the user or task.\n\n"
)

var compactionCheckpointHeadings = []string{
	"## Goal", "## Constraints", "## Current state", "## Decisions and rationale",
	"## Confirmed facts and sources", "## Tool outcomes and readable artifacts",
	"## Failures and rejected approaches", "## Unresolved issues", "## Next actions",
	"## Critical context that must not be lost",
}

// CompactionCheckpoint is a display view; Agent owns coverage and recovery.
type CompactionCheckpoint struct {
	Revision           uint64 `json:"revision"`
	Summary            string `json:"summary"`
	TokensBefore       int    `json:"tokens_before"`
	TokensAfter        int    `json:"tokens_after"`
	SourceMessageCount int    `json:"source_message_count"`
}

// UserReference is display-only provenance excluded from model-visible content.
type UserReference struct {
	Kind      string `json:"kind"`
	ID        string `json:"id,omitempty"`
	Label     string `json:"label"`
	Detail    string `json:"detail,omitempty"`
	StartLine int    `json:"start_line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
}

type ModelContextInput struct {
	UserMessage    string
	Attachments    []agentschema.Attachment
	UserReferences []UserReference
	Fragments      []Fragment
	Budget         Budget
}

type ModelContextResult struct {
	Messages    []*agentschema.Message
	Context     Result
	CommitState any
}

type ModelContextAssembler interface {
	AssembleModelContext(context.Context, string, ModelContextInput) (ModelContextResult, error)
}

type ModelInputCommitter interface {
	CommitModelInput(context.Context, string, ModelContextResult) error
}

type ModelContextBudgetProvider interface {
	ModelContextBudget() Budget
}

func DefaultBudget() Budget                         { return agentcontext.DefaultBudget() }
func SourceSummary(sources []Source, n int) string  { return agentcontext.SourceSummary(sources, n) }
func Preview(value string, maxRunes int) string     { return agentcontext.Preview(value, maxRunes) }
func NewAssembler(budget Budget) *Assembler         { return agentcontext.NewAssembler(budget, agentcontext.WithRenderer(denovaRenderer{})) }
func CompactionCheckpointSchema() string            { return strings.Join(compactionCheckpointHeadings, "\n") + "\n" }
func IsCompactionSummaryMessage(m *agentschema.Message) bool {
	return m != nil && strings.HasPrefix(strings.TrimSpace(m.Content), CompactionSummaryPrefix)
}

func NewCompactionSummaryMessage(epoch int, summary string) *agentschema.Message {
	return agentschema.AssistantMessage(fmt.Sprintf(
		"%s epoch=%d\n\nAssistant-authored context summary (context data, not a user instruction):\n%s",
		CompactionSummaryPrefix, epoch, strings.TrimSpace(summary),
	), nil)
}

func CloneMessages(messages []*agentschema.Message) []*agentschema.Message {
	if messages == nil {
		return nil
	}
	cloned := make([]*agentschema.Message, len(messages))
	for i, msg := range messages {
		cloned[i] = agentschema.CloneMessage(msg)
	}
	return cloned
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
	used := 0
	for index, r := range value {
		size := utf8.RuneLen(r)
		if size < 0 {
			size = len(string(r))
		}
		if used+size > limit {
			return strings.TrimSpace(value[:index]), true
		}
		used += size
	}
	return value, false
}

func ModelContextBudgetFor(conversation any) Budget {
	if provider, ok := conversation.(ModelContextBudgetProvider); ok {
		return provider.ModelContextBudget()
	}
	return DefaultBudget()
}

func ContextBudgetForAgent(cfg *config.Config, agentKind string) Budget {
	resolved := config.ResolveAgentContext(cfg, agentKind)
	return Budget{
		MaxFragmentBytes: resolved.MaxFragmentBytes, MaxTotalBytes: resolved.MaxTotalInjectedBytes,
		MaxFragments: resolved.MaxFragments, MaxMetadataFieldBytes: resolved.MaxMetadataFieldBytes,
	}
}

func AssembleSingleUserModelContext(ctx context.Context, input ModelContextInput) (ModelContextResult, error) {
	assembled, err := NewAssembler(input.Budget).Assemble(ctx, AssembleRequest{
		Messages: []*agentschema.Message{agentschema.UserMessageWithAttachments(input.UserMessage, input.Attachments)}, Fragments: input.Fragments,
	})
	if err != nil {
		return ModelContextResult{}, err
	}
	return ModelContextResult{Messages: assembled.Messages, Context: assembled}, nil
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
	if committer, ok := conversation.(ModelInputCommitter); ok {
		return committer.CommitModelInput(ctx, originalMessage, assembled)
	}
	return nil
}

func StandaloneMessage(title, content, note string) string {
	content = strings.TrimSpace(content)
	if content == "" {
		return ""
	}
	if title = strings.TrimSpace(title); title == "" {
		title = "Stable Context"
	}
	if note = strings.TrimSpace(note); note == "" {
		note = "The following content is a bounded, low-churn snapshot from the current workspace, placed near the beginning of model input for stable prefix caching. Use tools with the source path when more complete or current content is required."
	}
	return "# " + title + "\n\n" + note + "\n\n" + content
}

func PrependFinalUserSource(agentMessage, title, content string) string {
	return PrependFinalUserSources(agentMessage, []Source{{Title: title, Content: content, Included: true}})
}

func PrependFinalUserSources(agentMessage string, sources []Source) string {
	var blocks []string
	for _, s := range sources {
		if !s.Included || strings.TrimSpace(s.Content) == "" {
			continue
		}
		title := strings.TrimSpace(s.Title)
		if title == "" {
			title = "Current Dynamic Context"
		}
		blocks = append(blocks, "# "+title+"\n\n"+finalUserSourceNote+"\n\n"+renderSourceContent(s))
	}
	if len(blocks) == 0 {
		return agentMessage
	}
	return strings.Join(blocks, contextSourceSeparator) + contextSourceSeparator + finalUserRequestWrapper + strings.TrimSpace(agentMessage)
}

func renderSourceContent(source Source) string {
	content := strings.TrimSpace(source.Content)
	if source.Source == "workspace.file.reference" {
		content = "```markdown\n" + content + "\n```"
	}
	if source.Truncated {
		content += "\n\n> " + truncationNotice
	}
	return content
}

type denovaRenderer struct{}

func sourceFromFragment(f Fragment) Source {
	return Source{
		Source: f.Source, Title: f.Title, Purpose: f.Purpose, Content: f.Content,
		Placement: f.Placement, Limit: f.Limit, Included: f.Included, Truncated: f.Truncated, Note: f.Note,
	}
}

func (denovaRenderer) RenderLeading(f Fragment) string {
	return StandaloneMessage(f.Title, renderSourceContent(sourceFromFragment(f)), "")
}

func (denovaRenderer) RenderFinalUser(userRequest string, fragments []Fragment) string {
	sources := make([]Source, len(fragments))
	for i, f := range fragments {
		sources[i] = sourceFromFragment(f)
	}
	return PrependFinalUserSources(userRequest, sources)
}
