package interactive

import (
	"errors"
	"fmt"
	"strings"
)

const (
	StoryPlanningModeEnabled          = "enabled"
	StoryPlanningModeDisabled         = "disabled"
	TurnPlanUpdateModeReplaceDocument = "replace_document"
	TurnPlanUpdateModeReplaceSections = "replace_sections"
	maxBranchPlanBytes                = 64 * 1024
	StoryContextMaxBytes              = 256 * 1024
)

var ErrBranchPlanRevisionConflict = errors.New("branch plan changed elsewhere; reload before saving")

type BranchPlan struct {
	Markdown      string `json:"markdown"`
	UpdatedTurnID string `json:"updated_turn_id"`
	UpdatedAt     string `json:"updated_at"`
	Revision      string `json:"revision,omitempty"`
}

type UpdateBranchPlanRequest struct {
	BranchID     string `json:"-"`
	Markdown     string `json:"markdown"`
	BaseRevision string `json:"base_revision"`
}

type UpdateBranchPlanResult struct {
	BranchPlan      BranchPlan `json:"branch_plan"`
	ContextRevision uint64     `json:"context_revision"`
}

type TurnPlanUpdateInput struct {
	Mode     string                  `json:"mode" jsonschema:"enum=replace_document,enum=replace_sections" jsonschema_description:"Use replace_document to initialize or substantially restructure the plan. Use replace_sections for routine edits to existing unique H2 sections."`
	Markdown string                  `json:"markdown,omitempty" jsonschema_description:"Required only for replace_document; omit for replace_sections. Complete non-empty branch-plan Markdown following the injected planning template; this replaces the entire current document."`
	Sections []TurnPlanSectionUpdate `json:"sections,omitempty" jsonschema:"minItems=1" jsonschema_description:"Required only for replace_sections; omit for replace_document. Send only changed existing unique H2 section bodies. Each item is accepted or rejected independently; retry only failed headings listed in retry_sections."`
}

type TurnPlanSectionUpdate struct {
	Heading     string `json:"heading" jsonschema_description:"Exact visible text of one existing unique H2 heading, without the leading ##."`
	Markdown    string `json:"markdown" jsonschema_description:"Complete non-empty replacement body for this section. H1 and H2 headings are not allowed; H3 and deeper headings are allowed."`
	sourceIndex *int
}

type BranchPlanUpdatedEvent struct {
	V        int    `json:"v"`
	Type     string `json:"type"`
	ID       string `json:"id"`
	ParentID string `json:"parent_id"`
	BranchID string `json:"branch_id"`
	Ts       string `json:"ts"`
	TurnID   string `json:"turn_id"`
	Markdown string `json:"markdown"`
}

func normalizeStoryPlanningMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), StoryPlanningModeEnabled) {
		return StoryPlanningModeEnabled
	}
	return StoryPlanningModeDisabled
}

func validateStoryPlanningMode(mode string) error {
	if mode == StoryPlanningModeEnabled || mode == StoryPlanningModeDisabled {
		return nil
	}
	return fmt.Errorf("invalid story planning mode: %q", mode)
}

func normalizeBranchPlanMarkdown(md string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(md, "\r\n", "\n"), "\r", "\n"))
}

func validateBranchPlanMarkdown(md string) error {
	md = normalizeBranchPlanMarkdown(md)
	if md == "" {
		return fmt.Errorf("branch plan Markdown must be non-empty")
	}
	if len([]byte(md)) > maxBranchPlanBytes {
		return fmt.Errorf("plan_update exceeds %d bytes", maxBranchPlanBytes)
	}
	return nil
}

func validateEditableBranchPlanMarkdown(md string) error {
	if err := validateBranchPlanMarkdown(md); err != nil {
		return err
	}
	if _, err := parseBranchPlanSections(normalizeBranchPlanMarkdown(md)); err != nil {
		return fmt.Errorf("branch plan must keep a modular H2 structure: %w", err)
	}
	return nil
}

func cloneBranchPlan(plan *BranchPlan) *BranchPlan {
	if plan == nil {
		return nil
	}
	cp := *plan
	return &cp
}

type branchPlanSection struct {
	heading   string
	bodyStart int
	bodyEnd   int
}

type branchPlanSectionUpdateError struct {
	Index    int
	Heading  string
	Code     string
	Expected string
	Actual   string
	Message  string
}

func applyBranchPlanSectionUpdates(current string, updates []TurnPlanSectionUpdate) (string, []string, []branchPlanSectionUpdateError, error) {
	draft := normalizeBranchPlanMarkdown(current)
	if err := validateBranchPlanMarkdown(draft); err != nil {
		return draft, nil, nil, fmt.Errorf("current branch plan is unavailable for section replacement: %w", err)
	}
	if _, err := parseBranchPlanSections(draft); err != nil {
		return draft, nil, nil, err
	}
	counts := map[string]int{}
	for _, u := range updates {
		if k := normalizePlanSectionHeadingKey(u.Heading); k != "" {
			counts[k]++
		}
	}
	accepted, errsOut := make([]string, 0, len(updates)), make([]branchPlanSectionUpdateError, 0)
	addErr := func(idx int, h, code, exp, act, msg string) {
		errsOut = append(errsOut, branchPlanSectionUpdateError{Index: idx, Heading: h, Code: code, Expected: exp, Actual: act, Message: msg})
	}
	for li, u := range updates {
		idx := li
		if u.sourceIndex != nil {
			idx = *u.sourceIndex
		}
		h := normalizePlanSectionHeading(u.Heading)
		k, body := normalizePlanSectionHeadingKey(h), strings.TrimSpace(u.Markdown)
		switch {
		case h == "":
			addErr(idx, h, "empty_plan_section_heading", "non-empty existing H2 heading", "empty heading", "A plan section update must name an existing H2 heading.")
			continue
		case counts[k] > 1:
			addErr(idx, h, "duplicate_plan_section_update", "each H2 heading at most once per call", h, "The same plan section cannot be replaced more than once in one call.")
			continue
		case body == "":
			addErr(idx, h, "empty_plan_section_body", "non-empty Markdown section body", "empty body", "A replacement section body must be non-empty.")
			continue
		case branchPlanBodyChangesStructure(body):
			addErr(idx, h, "plan_section_structure_change", "section body without H1 or H2 headings", "structural heading", "replace_sections cannot add, rename, remove, or reorder H2 modules. Use replace_document for structural changes.")
			continue
		}
		sections, err := parseBranchPlanSections(draft)
		if err != nil {
			return draft, accepted, errsOut, err
		}
		sec, ok := sections[k]
		if !ok {
			addErr(idx, h, "plan_section_not_found", "exact text of an existing unique H2 heading", h, "The requested H2 section does not exist in the current branch plan. Use replace_document to change the plan structure.")
			continue
		}
		cand := normalizeBranchPlanMarkdown(draft[:sec.bodyStart] + "\n" + body + "\n\n" + draft[sec.bodyEnd:])
		if err := validateBranchPlanMarkdown(cand); err != nil {
			addErr(idx, h, "plan_document_too_large", fmt.Sprintf("complete plan up to %d bytes", maxBranchPlanBytes), fmt.Sprintf("%d bytes", len([]byte(cand))), err.Error())
			continue
		}
		draft, accepted = cand, append(accepted, sec.heading)
	}
	return draft, accepted, errsOut, nil
}

func parseBranchPlanSections(md string) (map[string]branchPlanSection, error) {
	headings, sections := scanBranchPlanATXHeadings(md), map[string]branchPlanSection{}
	for i, h := range headings {
		if h.level != 2 {
			continue
		}
		vis := normalizePlanSectionHeading(h.text)
		key := normalizePlanSectionHeadingKey(vis)
		if key == "" {
			return nil, fmt.Errorf("current branch plan contains an empty H2 heading; use replace_document to repair its structure")
		}
		if _, dup := sections[key]; dup {
			return nil, fmt.Errorf("current branch plan contains duplicate H2 heading %q; use replace_document to repair its structure", vis)
		}
		bodyEnd := len(md)
		for next := i + 1; next < len(headings); next++ {
			if headings[next].level == 2 {
				bodyEnd = headings[next].lineStart
				break
			}
		}
		sections[key] = branchPlanSection{heading: vis, bodyStart: h.lineEnd, bodyEnd: bodyEnd}
	}
	if len(sections) == 0 {
		return nil, fmt.Errorf("current branch plan has no ATX H2 sections; use replace_document to create a modular plan")
	}
	return sections, nil
}

func branchPlanBodyChangesStructure(md string) bool {
	for _, h := range scanBranchPlanATXHeadings(md) {
		if h.level <= 2 {
			return true
		}
	}
	return false
}

type branchPlanATXHeading struct {
	level, lineStart, lineEnd int
	text                      string
}

func scanBranchPlanATXHeadings(md string) []branchPlanATXHeading {
	var headings []branchPlanATXHeading
	var fenceMarker byte
	fenceLen := 0
	for start := 0; start <= len(md); {
		end, next := len(md), len(md)+1
		if nl := strings.IndexByte(md[start:], '\n'); nl >= 0 {
			end, next = start+nl, start+nl+1
		}
		line := strings.TrimSuffix(md[start:end], "\r")
		indent := 0
		for indent < len(line) && indent < 4 && line[indent] == ' ' {
			indent++
		}
		content := line[indent:]
		marker, count := markdownFencePrefix(content)
		if fenceMarker != 0 {
			if marker == fenceMarker && count >= fenceLen && strings.TrimSpace(content[count:]) == "" {
				fenceMarker, fenceLen = 0, 0
			}
		} else if indent <= 3 && marker != 0 {
			fenceMarker, fenceLen = marker, count
		} else if indent <= 3 {
			if lvl, txt, ok := parseBranchPlanATXHeading(content); ok {
				headings = append(headings, branchPlanATXHeading{level: lvl, text: txt, lineStart: start, lineEnd: min(next, len(md))})
			}
		}
		if next > len(md) {
			break
		}
		start = next
	}
	return headings
}

func markdownFencePrefix(line string) (byte, int) {
	if len(line) < 3 || (line[0] != '`' && line[0] != '~') {
		return 0, 0
	}
	c := 0
	for c < len(line) && line[c] == line[0] {
		c++
	}
	if c < 3 {
		return 0, 0
	}
	return line[0], c
}

func parseBranchPlanATXHeading(line string) (int, string, bool) {
	lvl := 0
	for lvl < len(line) && lvl < 6 && line[lvl] == '#' {
		lvl++
	}
	if lvl == 0 || (lvl < len(line) && line[lvl] != ' ' && line[lvl] != '\t') {
		return 0, "", false
	}
	txt := strings.TrimSpace(line[lvl:])
	end := len(txt)
	for end > 0 && txt[end-1] == '#' {
		end--
	}
	if end < len(txt) && end > 0 && (txt[end-1] == ' ' || txt[end-1] == '\t') {
		txt = strings.TrimSpace(txt[:end])
	}
	return lvl, txt, true
}

func normalizePlanSectionHeading(v string) string    { return strings.Join(strings.Fields(strings.TrimSpace(v)), " ") }
func normalizePlanSectionHeadingKey(v string) string { return strings.ToLower(normalizePlanSectionHeading(v)) }
