package context

import (
	stdcontext "context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type (
	ClearState     = agenthistory.ClearState
	ElisionPolicy  = agenthistory.ElisionPolicy
	ElisionMetrics = agenthistory.ElisionMetrics
)

func IsContextStateMessage(message *agentschema.Message) bool {
	return agenthistory.IsContextStateMessage(message)
}

// ContextSource returns accountable model-visible fragments for one cycle.
type ContextSource interface {
	Identity() agentschema.CapabilityIdentity
	Materialize(stdcontext.Context, ContextRequest) ([]agentschema.ContextFragment, error)
}

type ContextRequest struct {
	Session    agentschema.SessionView
	Run        agentschema.RunView
	Input      agentschema.Input
	Compaction *agenthistory.CompactionState
}

func CombineContextSources(sources ...ContextSource) (ContextSource, error) {
	filtered := make([]ContextSource, 0, len(sources))
	identities := make([]agentschema.CapabilityIdentity, 0, len(sources))
	for i, src := range sources {
		if src == nil {
			continue
		}
		id := src.Identity()
		if err := id.Validate("Context"); err != nil {
			return nil, fmt.Errorf("combine context source %d: %w", i, err)
		}
		filtered, identities = append(filtered, src), append(identities, id)
	}
	if len(filtered) == 0 {
		return nil, nil
	}
	if len(filtered) == 1 {
		return filtered[0], nil
	}
	encoded, err := json.Marshal(identities)
	if err != nil {
		return nil, fmt.Errorf("encode combined context identity: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return combinedContextSource{
		sources:  filtered,
		identity: agentschema.CapabilityIdentity{Kind: "context.combined", Version: 1, ConfigHash: hex.EncodeToString(digest[:])},
	}, nil
}

type combinedContextSource struct {
	identity agentschema.CapabilityIdentity
	sources  []ContextSource
}

func (s combinedContextSource) Identity() agentschema.CapabilityIdentity { return s.identity }

func (s combinedContextSource) Materialize(ctx stdcontext.Context, req ContextRequest) ([]agentschema.ContextFragment, error) {
	fragments := make([]agentschema.ContextFragment, 0, len(s.sources))
	for i, child := range s.sources {
		mat, err := child.Materialize(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("materialize combined context source %d (%s): %w", i, child.Identity().Kind, err)
		}
		fragments = append(fragments, mat...)
	}
	return fragments, nil
}

type Placement string

const (
	PlacementLeadingMessage      Placement = "leading_message"
	PlacementFinalUserPrefix     Placement = "final_user_prefix"
	PlacementAuditOnly           Placement = "audit_only"
	MessageExtraPlacement                  = "agent.context.placement"
	DefaultPreviewChars                    = 100
	DefaultTruncationNotice                = "Content truncated. Use a tool to read the complete source if needed."
	DefaultLifecycleHardLimit              = 64 << 10
	DefaultMaxFragmentBytes                = 256 * 1024
	DefaultMaxTotalBytes                   = 4 * 1024 * 1024
	DefaultMaxFragments                    = 256
	DefaultMaxMetadataFieldBytes           = 4 * 1024
)

type Renderer interface {
	RenderLeading(Fragment) string
	RenderFinalUser(userRequest string, fragments []Fragment) string
}

type DefaultRenderer struct{}

func (DefaultRenderer) RenderLeading(f Fragment) string {
	title := strings.TrimSpace(f.Title)
	if title == "" {
		title = "Context"
	}
	body := strings.TrimSpace(f.Content)
	if f.Truncated {
		body += "\n\n> " + DefaultTruncationNotice
	}
	return "# " + title + "\n\n" + body
}

func (r DefaultRenderer) RenderFinalUser(userRequest string, fragments []Fragment) string {
	if len(fragments) == 0 {
		return userRequest
	}
	parts := make([]string, len(fragments)+1)
	for i, f := range fragments {
		parts[i] = r.RenderLeading(f)
	}
	parts[len(fragments)] = "# User request\n\n" + strings.TrimSpace(userRequest)
	return strings.Join(parts, "\n\n---\n\n")
}

type (
	Budget struct {
		MaxFragmentBytes      int `json:"max_fragment_bytes"`
		MaxTotalBytes         int `json:"max_total_bytes"`
		MaxFragments          int `json:"max_fragments"`
		MaxMetadataFieldBytes int `json:"max_metadata_field_bytes"`
	}
	Source struct {
		Source, Title, Purpose, Content string
		Placement                       Placement
		Limit                           int
		Included, Truncated             bool
		Note                            string
	}
	Fragment struct {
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
	AssembleRequest struct {
		Messages     []*agentschema.Message
		Fragments    []Fragment
		PreviewChars int
	}
	Result struct {
		Messages      []*agentschema.Message
		Ledger        []LedgerPart
		AnalysisParts []AnalysisPart
		Fragments     []Fragment
		InjectedBytes int
	}
	LedgerPart struct {
		Source    string    `json:"source"`
		Title     string    `json:"title"`
		Purpose   string    `json:"purpose,omitempty"`
		Placement Placement `json:"placement"`
		Bytes     int       `json:"bytes"`
		Chars     int       `json:"chars"`
		Preview   string    `json:"preview"`
		Hash      string    `json:"hash"`
		Note      string    `json:"note,omitempty"`
		Included  bool      `json:"included"`
		Truncated bool      `json:"truncated,omitempty"`
		Limit     int       `json:"limit,omitempty"`
	}
	AnalysisPart struct {
		ID      string `json:"id,omitempty"`
		Source  string `json:"source"`
		Title   string `json:"title"`
		Role    string `json:"role,omitempty"`
		Content string `json:"content"`
		Note    string `json:"note,omitempty"`
		Bytes   int    `json:"bytes"`
		Chars   int    `json:"chars"`
	}
	Assembler struct {
		budget   Budget
		renderer Renderer
	}
	Option func(*Assembler)
)

func DefaultBudget() Budget {
	return Budget{DefaultMaxFragmentBytes, DefaultMaxTotalBytes, DefaultMaxFragments, DefaultMaxMetadataFieldBytes}
}

func (b Budget) normalized() Budget {
	d := DefaultBudget()
	for _, pair := range []struct {
		p *int
		v int
	}{
		{&b.MaxFragmentBytes, d.MaxFragmentBytes}, {&b.MaxTotalBytes, d.MaxTotalBytes},
		{&b.MaxFragments, d.MaxFragments}, {&b.MaxMetadataFieldBytes, d.MaxMetadataFieldBytes},
	} {
		if *pair.p <= 0 {
			*pair.p = pair.v
		}
	}
	return b
}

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
	fragments := make([]Fragment, 0, len(req.Fragments))
	leading, finalUser := make([]Fragment, 0, len(req.Fragments)), make([]Fragment, 0, len(req.Fragments))
	ledger, analysis := make([]LedgerPart, 0, len(req.Fragments)), make([]AnalysisPart, 0, len(req.Fragments))
	injectedBytes := 0
	for _, f := range req.Fragments {
		resolved, err := resolveFragment(f, budget, finalUserIdx >= 0)
		if err != nil {
			return Result{}, err
		}
		injectable := resolved.Included && resolved.Placement != PlacementAuditOnly && resolved.Content != ""
		var renderedBytes int
		if injectable {
			if resolved.Placement == PlacementLeadingMessage {
				renderedBytes = len(renderer.RenderLeading(resolved))
			} else if resolved.Placement == PlacementFinalUserPrefix {
				renderedBytes = max(0, len(renderer.RenderFinalUser("", append(append([]Fragment(nil), finalUser...), resolved)))-len(renderer.RenderFinalUser("", finalUser)))
			}
			if renderedBytes > budget.MaxTotalBytes-injectedBytes {
				return Result{}, fmt.Errorf("context injected bytes exceed limit: source=%s required=%d remaining=%d limit=%d",
					resolved.Source, renderedBytes, max(0, budget.MaxTotalBytes-injectedBytes), budget.MaxTotalBytes)
			}
		}
		fragments = append(fragments, resolved)
		ledger = append(ledger, ledgerPartForFragment(resolved, previewChars, budget.MaxMetadataFieldBytes))
		if resolved.Included {
			analysis = append(analysis, AnalysisPart{
				ID: fmt.Sprintf("source_%d", len(analysis)+1), Source: resolved.Source, Title: resolved.Title,
				Role: string(agentschema.User), Content: resolved.Content, Note: resolved.Note,
				Bytes: len(resolved.Content), Chars: utf8.RuneCountInString(resolved.Content),
			})
		}
		if !injectable {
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

var placementDefaultStability = map[Placement]agentschema.ContextStability{
	PlacementLeadingMessage:  agentschema.ContextStablePrefix,
	PlacementFinalUserPrefix: agentschema.ContextTurn,
	PlacementAuditOnly:       agentschema.ContextAudit,
}

func resolveFragment(f Fragment, budget Budget, hasFinal bool) (Fragment, error) {
	f.Content = strings.TrimSpace(strings.ToValidUTF8(f.Content, "\uFFFD"))
	if f.Placement == "" {
		f.Placement = PlacementAuditOnly
	}
	defStab, ok := placementDefaultStability[f.Placement]
	if !ok {
		p, _ := truncateUTF8Bytes(strings.TrimSpace(string(f.Placement)), budget.MaxMetadataFieldBytes)
		return Fragment{}, fmt.Errorf("invalid context fragment placement %q", p)
	}
	if f.Stability == "" {
		f.Stability = defStab
	}
	if f.Stability == agentschema.ContextSessionState && strings.TrimSpace(f.StateID) == "" {
		return Fragment{}, fmt.Errorf("session-state context fragment requires StateID: source=%s", strings.TrimSpace(f.Source))
	}
	if f.Included && f.Placement != PlacementAuditOnly {
		if strings.TrimSpace(f.Source) == "" {
			return Fragment{}, fmt.Errorf("context fragment source is required")
		}
		if strings.TrimSpace(f.Purpose) == "" {
			return Fragment{}, fmt.Errorf("context fragment purpose is required: source=%s", strings.TrimSpace(f.Source))
		}
	}
	if f.Limit <= 0 || f.Limit > budget.MaxFragmentBytes {
		f.Limit = budget.MaxFragmentBytes
	}
	if content, truncated := truncateUTF8Bytes(f.Content, f.Limit); truncated {
		f.Content, f.Truncated, f.Note = content, true, appendFragmentNote(strings.TrimSpace(f.Note), "fragment_limit_applied")
	}
	if f.Included && f.Placement == PlacementFinalUserPrefix && !hasFinal {
		f.Included, f.Note = false, appendFragmentNote(strings.TrimSpace(f.Note), "no_final_user_message")
	}
	f = boundFragmentMetadata(f, budget.MaxMetadataFieldBytes)
	f.Hash = fragmentContentHash(f.Content)
	return f, nil
}

func SourceSummary(sources []Source, previewChars int) string {
	if previewChars <= 0 {
		previewChars = DefaultPreviewChars
	}
	if len(sources) == 0 {
		return "count=0"
	}
	items := make([]string, 0, len(sources))
	for i, src := range sources {
		src.Source, src.Title, src.Purpose, src.Content, src.Note = strings.TrimSpace(src.Source), strings.TrimSpace(src.Title), strings.TrimSpace(src.Purpose), strings.TrimSpace(src.Content), strings.TrimSpace(src.Note)
		if src.Placement == "" {
			src.Placement = PlacementAuditOnly
		}
		if !src.Included && src.Placement != PlacementAuditOnly {
			src.Included = true
		}
		if src.Content == "" {
			continue
		}
		f := boundFragmentMetadata(Fragment{
			Source: src.Source, Title: src.Title, Purpose: src.Purpose, Content: src.Content,
			Placement: src.Placement, Limit: src.Limit, Included: src.Included, Truncated: src.Truncated,
			Note: src.Note, Hash: fragmentContentHash(src.Content),
		}, DefaultMaxMetadataFieldBytes)
		p := ledgerPartForFragment(f, previewChars, DefaultMaxMetadataFieldBytes)
		fields := []string{
			fmt.Sprintf("%d:source=%q", i, p.Source), fmt.Sprintf("title=%q", p.Title),
			fmt.Sprintf("placement=%q", p.Placement), "bytes=" + strconv.Itoa(p.Bytes),
			"chars=" + strconv.Itoa(p.Chars), "preview=" + strconv.Quote(p.Preview), "hash=" + p.Hash,
		}
		if p.Purpose != "" {
			fields = append(fields, "purpose="+strconv.Quote(p.Purpose))
		}
		if p.Note != "" {
			fields = append(fields, "note="+strconv.Quote(p.Note))
		}
		if p.Truncated {
			fields = append(fields, "truncated=true")
		}
		if p.Limit > 0 {
			fields = append(fields, "limit="+strconv.Itoa(p.Limit))
		}
		items = append(items, strings.Join(fields, ","))
	}
	return fmt.Sprintf("count=%d parts=[%s]", len(items), strings.Join(items, "; "))
}

func Preview(value string, maxRunes int) string {
	value = strings.TrimSpace(value)
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= maxRunes {
		return value
	}
	return string(runes[:maxRunes]) + "..."
}

// ExportLifecycleFragments bridges Assembler output to ContextSource fragments.
func ExportLifecycleFragments(result Result) ([]agentschema.ContextFragment, error) {
	var leading []*agentschema.Message
	for _, m := range result.Messages {
		if m == nil || m.Extra == nil || m.Extra[MessageExtraPlacement] != string(PlacementLeadingMessage) {
			break
		}
		leading = append(leading, m)
	}
	leadingIdx := 0
	fragments := make([]agentschema.ContextFragment, 0, len(result.Fragments))
	for i, f := range result.Fragments {
		if !f.Included || strings.TrimSpace(f.Content) == "" {
			continue
		}
		resource := strings.TrimSpace(f.ID)
		if resource == "" {
			resource = fmt.Sprintf("%s:%d", strings.TrimSpace(f.Source), i+1)
		}
		content, placement, stability, rendering, role := f.Content, agentschema.ContextAuditOnly, agentschema.ContextAudit, agentschema.ContextRenderAttributed, agentschema.RoleType("")
		if f.Placement == PlacementLeadingMessage {
			if leadingIdx >= len(leading) {
				return nil, errors.New("context assembly is missing a rendered leading message")
			}
			content, placement, stability, rendering, role = leading[leadingIdx].Content, agentschema.ContextLeadingMessage, agentschema.ContextStablePrefix, agentschema.ContextRenderVerbatim, agentschema.User
			leadingIdx++
		}
		if f.Stability == agentschema.ContextSessionState {
			placement, stability, rendering, role = agentschema.ContextStateMessage, agentschema.ContextSessionState, agentschema.ContextRenderVerbatim, ""
		}
		fragments = append(fragments, agentschema.ContextFragment{
			Source: strings.TrimSpace(f.Source), Purpose: strings.TrimSpace(f.Purpose), Resource: resource,
			Revision: f.Hash, StateID: f.StateID, Stability: stability, Placement: placement,
			Rendering: rendering, Role: role, Content: content,
			HardLimit: max(DefaultLifecycleHardLimit, f.Limit, len(content)),
		})
	}
	if leadingIdx != len(leading) {
		return nil, errors.New("context assembly contains an unaccounted rendered leading message")
	}
	return fragments, nil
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
	for _, s := range []*string{&f.ID, &f.Source, &f.Title, &f.Purpose, &f.Note} {
		var t bool
		*s, t = truncateUTF8Bytes(strings.TrimSpace(*s), maxBytes)
		f.Truncated = f.Truncated || t
	}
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
