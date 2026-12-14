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
	PlacementLeadingMessage    Placement = "leading_message"
	PlacementFinalUserPrefix   Placement = "final_user_prefix"
	PlacementAuditOnly         Placement = "audit_only"
	MessageExtraPlacement                = "agent.context.placement"
	DefaultPreviewChars                  = 100
	DefaultTruncationNotice              = "Content truncated. Use a tool to read the complete source if needed."
	DefaultLifecycleHardLimit            = 64 << 10
)

type Renderer interface {
	RenderLeading(Fragment) string
	RenderFinalUser(userRequest string, fragments []Fragment) string
}

type DefaultRenderer struct{}

func (DefaultRenderer) RenderLeading(f Fragment) string {
	return "# " + defaultTitle(f.Title) + "\n\n" + defaultRenderedFragmentContent(f)
}

func (DefaultRenderer) RenderFinalUser(userRequest string, fragments []Fragment) string {
	if len(fragments) == 0 {
		return userRequest
	}
	var b strings.Builder
	for i, f := range fragments {
		if i > 0 {
			b.WriteString("\n\n---\n\n")
		}
		b.WriteString("# ")
		b.WriteString(defaultTitle(f.Title))
		b.WriteString("\n\n")
		b.WriteString(defaultRenderedFragmentContent(f))
	}
	b.WriteString("\n\n---\n\n# User request\n\n")
	b.WriteString(strings.TrimSpace(userRequest))
	return b.String()
}

func defaultTitle(title string) string {
	if title = strings.TrimSpace(title); title != "" {
		return title
	}
	return "Context"
}

func defaultRenderedFragmentContent(f Fragment) string {
	c := strings.TrimSpace(f.Content)
	if !f.Truncated {
		return c
	}
	return c + "\n\n> " + DefaultTruncationNotice
}

type Source struct {
	Source, Title, Purpose, Content string
	Placement                       Placement
	Limit                           int
	Included, Truncated             bool
	Note                            string
}

type Result struct {
	Messages      []*agentschema.Message
	Ledger        []LedgerPart
	AnalysisParts []AnalysisPart
	Fragments     []Fragment
	InjectedBytes int
}

type LedgerPart struct {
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

type AnalysisPart struct {
	ID      string `json:"id,omitempty"`
	Source  string `json:"source"`
	Title   string `json:"title"`
	Role    string `json:"role,omitempty"`
	Content string `json:"content"`
	Note    string `json:"note,omitempty"`
	Bytes   int    `json:"bytes"`
	Chars   int    `json:"chars"`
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
		src = normalizeSource(src)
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

func normalizeSource(s Source) Source {
	s.Source, s.Title, s.Purpose, s.Content, s.Note = strings.TrimSpace(s.Source), strings.TrimSpace(s.Title), strings.TrimSpace(s.Purpose), strings.TrimSpace(s.Content), strings.TrimSpace(s.Note)
	if s.Placement == "" {
		s.Placement = PlacementAuditOnly
	}
	if !s.Included && s.Placement != PlacementAuditOnly {
		s.Included = true
	}
	return s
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
