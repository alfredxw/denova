package context

import (
	stdcontext "context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	DefaultMaxFragmentBytes      = 256 * 1024
	DefaultMaxTotalBytes         = 4 * 1024 * 1024
	DefaultMaxFragments          = 256
	DefaultMaxMetadataFieldBytes = 4 * 1024
)

type Budget struct {
	MaxFragmentBytes      int `json:"max_fragment_bytes"`
	MaxTotalBytes         int `json:"max_total_bytes"`
	MaxFragments          int `json:"max_fragments"`
	MaxMetadataFieldBytes int `json:"max_metadata_field_bytes"`
}

func DefaultBudget() Budget {
	return Budget{
		MaxFragmentBytes: DefaultMaxFragmentBytes, MaxTotalBytes: DefaultMaxTotalBytes,
		MaxFragments: DefaultMaxFragments, MaxMetadataFieldBytes: DefaultMaxMetadataFieldBytes,
	}
}

func (b Budget) normalized() Budget {
	d := DefaultBudget()
	if b.MaxFragmentBytes <= 0 {
		b.MaxFragmentBytes = d.MaxFragmentBytes
	}
	if b.MaxTotalBytes <= 0 {
		b.MaxTotalBytes = d.MaxTotalBytes
	}
	if b.MaxFragments <= 0 {
		b.MaxFragments = d.MaxFragments
	}
	if b.MaxMetadataFieldBytes <= 0 {
		b.MaxMetadataFieldBytes = d.MaxMetadataFieldBytes
	}
	return b
}

type Fragment struct {
	ID        string                       `json:"id,omitempty"`
	StateID   string                       `json:"state_id,omitempty"`
	Source    string                       `json:"source"`
	Title     string                       `json:"title,omitempty"`
	Purpose   string                       `json:"purpose"`
	Content   string                       `json:"content"`
	Placement Placement                    `json:"placement"`
	Stability agentschema.ContextStability `json:"stability,omitempty"`
	Limit     int                          `json:"limit"`
	Hash      string                       `json:"hash"`
	Included  bool                         `json:"included"`
	Truncated bool                         `json:"truncated,omitempty"`
	Note      string                       `json:"note,omitempty"`
}

type AssembleRequest struct {
	Messages     []*agentschema.Message
	Fragments    []Fragment
	PreviewChars int
}

type Assembler struct {
	budget   Budget
	renderer Renderer
}

type Option func(*Assembler)

func WithRenderer(renderer Renderer) Option {
	return func(a *Assembler) {
		if renderer != nil {
			a.renderer = renderer
		}
	}
}

func NewAssembler(budget Budget, options ...Option) *Assembler {
	a := &Assembler{budget: budget.normalized(), renderer: DefaultRenderer{}}
	for _, opt := range options {
		if opt != nil {
			opt(a)
		}
	}
	return a
}

func (a *Assembler) Assemble(ctx stdcontext.Context, req AssembleRequest) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	budget, renderer := DefaultBudget(), Renderer(DefaultRenderer{})
	if a != nil {
		budget = a.budget.normalized()
		if a.renderer != nil {
			renderer = a.renderer
		}
	}
	previewChars := req.PreviewChars
	if previewChars <= 0 {
		previewChars = DefaultPreviewChars
	}
	if len(req.Fragments) > budget.MaxFragments {
		return Result{}, fmt.Errorf("context fragment count %d exceeds limit %d", len(req.Fragments), budget.MaxFragments)
	}
	messages := agentschema.CloneMessages(req.Messages)
	finalUserIdx := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if m := messages[i]; m != nil && m.Role == agentschema.User && !IsContextStateMessage(m) && m.TaskCompletion == nil && !agentschema.IsAgentContinuationMessage(m) {
			finalUserIdx = i
			break
		}
	}
	var (
		fragments     = make([]Fragment, 0, len(req.Fragments))
		leading       = make([]Fragment, 0, len(req.Fragments))
		finalUser     = make([]Fragment, 0, len(req.Fragments))
		ledger        = make([]LedgerPart, 0, len(req.Fragments))
		analysis      = make([]AnalysisPart, 0, len(req.Fragments))
		injectedBytes int
	)
	for _, f := range req.Fragments {
		resolved, err := resolveFragment(f, budget, finalUserIdx >= 0)
		if err != nil {
			return Result{}, err
		}
		var renderedBytes int
		if resolved.Included && resolved.Placement != PlacementAuditOnly && resolved.Content != "" {
			renderedBytes = renderedFragmentBytes(renderer, resolved, finalUser)
			if renderedBytes > budget.MaxTotalBytes-injectedBytes {
				return Result{}, fmt.Errorf("context injected bytes exceed limit: source=%s required=%d remaining=%d limit=%d",
					resolved.Source, renderedBytes, max(0, budget.MaxTotalBytes-injectedBytes), budget.MaxTotalBytes)
			}
		}
		resolved = boundFragmentMetadata(resolved, budget.MaxMetadataFieldBytes)
		resolved.Hash = fragmentContentHash(resolved.Content)
		fragments = append(fragments, resolved)
		ledger = append(ledger, ledgerPartForFragment(resolved, previewChars, budget.MaxMetadataFieldBytes))
		if resolved.Included {
			analysis = append(analysis, AnalysisPart{
				ID: fmt.Sprintf("source_%d", len(analysis)+1), Source: resolved.Source, Title: resolved.Title,
				Role: string(agentschema.User), Content: resolved.Content, Note: resolved.Note,
				Bytes: len(resolved.Content), Chars: utf8.RuneCountInString(resolved.Content),
			})
		}
		if !resolved.Included || resolved.Placement == PlacementAuditOnly || resolved.Content == "" {
			continue
		}
		injectedBytes += renderedBytes
		if resolved.Placement == PlacementLeadingMessage {
			leading = append(leading, resolved)
		} else if resolved.Placement == PlacementFinalUserPrefix {
			finalUser = append(finalUser, resolved)
		}
	}
	if len(leading) > 0 {
		prefix := make([]*agentschema.Message, len(leading))
		for i, f := range leading {
			m := agentschema.UserMessage(renderer.RenderLeading(f))
			m.Extra = map[string]any{MessageExtraPlacement: string(PlacementLeadingMessage)}
			prefix[i] = m
		}
		messages = append(prefix, messages...)
		if finalUserIdx >= 0 {
			finalUserIdx += len(prefix)
		}
	}
	if len(finalUser) > 0 && finalUserIdx >= 0 {
		user := *messages[finalUserIdx]
		user.Content = renderer.RenderFinalUser(user.Content, finalUser)
		messages[finalUserIdx] = &user
	}
	return Result{Messages: messages, Ledger: ledger, AnalysisParts: analysis, Fragments: fragments, InjectedBytes: injectedBytes}, nil
}

func renderedFragmentBytes(r Renderer, f Fragment, prior []Fragment) int {
	if f.Placement == PlacementLeadingMessage {
		return len(r.RenderLeading(f))
	}
	if f.Placement == PlacementFinalUserPrefix {
		before := len(r.RenderFinalUser("", prior))
		after := len(r.RenderFinalUser("", append(append([]Fragment(nil), prior...), f)))
		return max(0, after-before)
	}
	return 0
}

func resolveFragment(f Fragment, budget Budget, hasFinal bool) (Fragment, error) {
	f = boundFragmentMetadata(f, budget.MaxMetadataFieldBytes)
	f.Content = strings.TrimSpace(strings.ToValidUTF8(f.Content, "\uFFFD"))
	if f.Placement == "" {
		f.Placement = PlacementAuditOnly
	}
	switch f.Placement {
	case PlacementLeadingMessage:
		if f.Stability == "" {
			f.Stability = agentschema.ContextStablePrefix
		}
	case PlacementFinalUserPrefix:
		if f.Stability == "" {
			f.Stability = agentschema.ContextTurn
		}
	case PlacementAuditOnly:
		if f.Stability == "" {
			f.Stability = agentschema.ContextAudit
		}
	default:
		p, _ := truncateUTF8Bytes(strings.TrimSpace(string(f.Placement)), budget.MaxMetadataFieldBytes)
		return Fragment{}, fmt.Errorf("invalid context fragment placement %q", p)
	}
	if f.Stability == agentschema.ContextSessionState && strings.TrimSpace(f.StateID) == "" {
		return Fragment{}, fmt.Errorf("session-state context fragment requires StateID: source=%s", f.Source)
	}
	if f.Included && f.Placement != PlacementAuditOnly {
		if f.Source == "" {
			return Fragment{}, fmt.Errorf("context fragment source is required")
		}
		if f.Purpose == "" {
			return Fragment{}, fmt.Errorf("context fragment purpose is required: source=%s", f.Source)
		}
	}
	if f.Limit <= 0 || f.Limit > budget.MaxFragmentBytes {
		f.Limit = budget.MaxFragmentBytes
	}
	if content, truncated := truncateUTF8Bytes(f.Content, f.Limit); truncated {
		f.Content, f.Truncated, f.Note = content, true, appendFragmentNote(f.Note, "fragment_limit_applied")
	}
	if f.Included && f.Placement == PlacementFinalUserPrefix && !hasFinal {
		f.Included, f.Note = false, appendFragmentNote(f.Note, "no_final_user_message")
	}
	f = boundFragmentMetadata(f, budget.MaxMetadataFieldBytes)
	f.Hash = fragmentContentHash(f.Content)
	return f, nil
}

func truncateUTF8Bytes(value string, maxBytes int) (string, bool) {
	value = strings.ToValidUTF8(value, "\uFFFD")
	if maxBytes <= 0 || len(value) <= maxBytes {
		return value, false
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return strings.TrimSpace(value[:end]), true
}

func boundFragmentMetadata(f Fragment, maxBytes int) Fragment {
	trim := func(s *string) {
		var t bool
		*s, t = truncateUTF8Bytes(strings.TrimSpace(*s), maxBytes)
		f.Truncated = f.Truncated || t
	}
	trim(&f.ID)
	trim(&f.Source)
	trim(&f.Title)
	trim(&f.Purpose)
	trim(&f.Note)
	return f
}

func fragmentContentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func appendFragmentNote(note, value string) string {
	if note == "" {
		return value
	}
	return note + "; " + value
}

func ledgerPartForFragment(f Fragment, previewChars, maxMeta int) LedgerPart {
	preview, _ := truncateUTF8Bytes(strings.TrimSpace(Preview(f.Content, previewChars)), maxMeta)
	return LedgerPart{
		Source: f.Source, Title: f.Title, Purpose: f.Purpose, Placement: f.Placement,
		Bytes: len(f.Content), Chars: utf8.RuneCountInString(f.Content),
		Preview: preview, Hash: f.Hash, Note: f.Note, Included: f.Included, Truncated: f.Truncated, Limit: f.Limit,
	}
}
