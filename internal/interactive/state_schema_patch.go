package interactive

import (
	interactivestate "denova/internal/interactive/state"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	StateSchemaInitializationWaitingOpening = "waiting_opening"
	StateSchemaInitializationReady          = "ready"
	ActorStateSchemaValuePolicySchemaOnly   = "schema_only"

	stateSchemaMigrationSourceKind       = "state_schema_initialization"
	maxActorStateSchemaAdaptationOps     = 64
	maxActorStateSchemaBatchDependencies = 16
	maxActorStateSchemaBatchItemIDBytes  = 128 - len("state_schema_batch:")
)

type ActorStateSchemaAdaptation struct {
	Summary     string                       `json:"summary,omitempty"`
	TemplateOps []ActorStateTemplateSchemaOp `json:"template_ops,omitempty"`
}

type ActorStateTemplateSchemaOp struct {
	Op         string                    `json:"op" jsonschema:"enum=add,enum=remove,enum=fields" jsonschema_description:"add supplies a complete new template; remove deletes template_id; fields applies field_ops to an existing template_id."`
	TemplateID string                    `json:"template_id,omitempty" jsonschema_description:"Required for remove/fields. Copy an existing Template ID exactly."`
	Template   ActorStateTemplate        `json:"template,omitempty" jsonschema_description:"Complete new template required only for add."`
	FieldOps   []ActorStateFieldSchemaOp `json:"field_ops,omitempty" jsonschema:"maxItems=64" jsonschema_description:"Used only with fields; each item is add/replace/remove."`
	Reason     string                    `json:"reason,omitempty" jsonschema_description:"Why this story requires this minimal schema change."`
}

type ActorStateFieldSchemaOp struct {
	Op      string          `json:"op" jsonschema:"enum=add,enum=replace,enum=remove" jsonschema_description:"Field operation type."`
	FieldID string          `json:"field_id,omitempty" jsonschema_description:"Required for replace/remove. Copy the existing Field ID exactly."`
	Field   ActorStateField `json:"field,omitempty" jsonschema_description:"Complete field definition required for add/replace."`
	Reason  string          `json:"reason,omitempty" jsonschema_description:"Why this story requires this field change."`
}

type ActorStateSchemaRequirementSource struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type ActorStateSchemaRequirementReview struct {
	ItemID       string                            `json:"item_id,omitempty" jsonschema:"-"`
	Source       ActorStateSchemaRequirementSource `json:"source"`
	Requirement  string                            `json:"requirement"`
	ValuePolicy  string                            `json:"value_policy"`
	ActorID      string                            `json:"actor_id,omitempty"`
	ExpectedType string                            `json:"expected_type,omitempty"`
	Min          *float64                          `json:"min,omitempty"`
	Max          *float64                          `json:"max,omitempty"`
	Decision     string                            `json:"decision"`
	TemplateID   string                            `json:"template_id,omitempty"`
	FieldID      string                            `json:"field_id,omitempty"`
	Reason       string                            `json:"reason,omitempty"`
}

type ActorStateSchemaAdaptationRecord struct {
	Source          string                              `json:"source"`
	Summary         string                              `json:"summary,omitempty"`
	SourceTurnID    string                              `json:"source_turn_id,omitempty"`
	LoreRevision    string                              `json:"lore_revision,omitempty"`
	TemplateOps     int                                 `json:"template_ops,omitempty"`
	FieldOps        int                                 `json:"field_ops,omitempty"`
	InitialActorOps int                                 `json:"initial_actor_ops,omitempty"`
	ActorOps        int                                 `json:"actor_ops,omitempty"`
	ReviewedLoreIDs []string                            `json:"reviewed_lore_ids,omitempty"`
	Requirements    []ActorStateSchemaRequirementReview `json:"requirements,omitempty"`
	Changes         []ActorStateSchemaAdaptationChange  `json:"changes,omitempty"`
	Warnings        []string                            `json:"warnings,omitempty"`
}

type ActorStateSchemaAdaptationChange struct {
	Kind       string `json:"kind"`
	Op         string `json:"op"`
	TemplateID string `json:"template_id,omitempty"`
	FieldID    string `json:"field_id,omitempty"`
	TargetID   string `json:"target_id,omitempty"`
	ActorID    string `json:"actor_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

type StateSchemaInitializationStatus struct {
	Mode            string                              `json:"mode"`
	Status          string                              `json:"status"`
	Outcome         string                              `json:"outcome,omitempty"`
	SourceTurnID    string                              `json:"source_turn_id,omitempty"`
	BaseRevision    int                                 `json:"base_revision,omitempty"`
	TargetRevision  int                                 `json:"target_revision,omitempty"`
	Summary         string                              `json:"summary,omitempty"`
	LoreRevision    string                              `json:"lore_revision,omitempty"`
	ReviewedLoreIDs []string                            `json:"reviewed_lore_ids,omitempty"`
	Requirements    []ActorStateSchemaRequirementReview `json:"requirements,omitempty"`
	Changes         []ActorStateSchemaAdaptationChange  `json:"changes,omitempty"`
	Warnings        []string                            `json:"warnings,omitempty"`
	StartedAt       string                              `json:"started_at,omitempty"`
	CompletedAt     string                              `json:"completed_at,omitempty"`
	UpdatedAt       string                              `json:"updated_at,omitempty"`
}

type ActorStateSchemaProposal struct {
	Summary            string                              `json:"summary,omitempty"`
	Requirements       []ActorStateSchemaRequirementReview `json:"requirements,omitempty"`
	Adaptation         ActorStateSchemaAdaptation          `json:"adaptation"`
	ReviewedLoreIDs    []string                            `json:"-"`
	SourceLoreRevision string                              `json:"-"`
}

type ActorStateSchemaProposalPreview struct {
	Summary     string `json:"summary,omitempty"`
	TemplateOps int    `json:"template_ops,omitempty"`
	FieldOps    int    `json:"field_ops,omitempty"`
}

type ActorStateSchemaBatch struct {
	Summary  string                      `json:"summary,omitempty"`
	Items    []ActorStateSchemaBatchItem `json:"items"`
	Finalize bool                        `json:"finalize"`
}

type ActorStateSchemaBatchItem struct {
	ItemID       string                              `json:"item_id"`
	DependsOn    []string                            `json:"depends_on,omitempty"`
	Summary      string                              `json:"summary,omitempty"`
	Requirements []ActorStateSchemaRequirementReview `json:"requirements"`
	Adaptation   ActorStateSchemaAdaptation          `json:"adaptation"`
}

type ActorStateSchemaBatchAudit struct {
	ReviewedLoreIDs     []string
	OpeningSourceIDs    []string
	TurnResultSourceIDs []string
	TRPGSourceIDs       []string
	SourceLoreRevision  string
	CurrentState        map[string]any
}

type ActorStateSchemaBatchAccepted struct {
	ItemID          string                          `json:"item_id"`
	AlreadyAccepted bool                            `json:"already_accepted,omitempty"`
	Preview         ActorStateSchemaProposalPreview `json:"preview"`
}

type ActorStateSchemaBatchIssue struct {
	ItemID    string   `json:"item_id,omitempty"`
	Code      string   `json:"code"`
	Path      string   `json:"path"`
	Message   string   `json:"message"`
	Retryable bool     `json:"retryable"`
	DependsOn []string `json:"depends_on,omitempty"`
}

type ActorStateSchemaBatchResult struct {
	Accepted            []ActorStateSchemaBatchAccepted  `json:"accepted"`
	Rejected            []ActorStateSchemaBatchIssue     `json:"rejected"`
	Blocked             []ActorStateSchemaBatchIssue     `json:"blocked"`
	DraftAcceptedItems  int                              `json:"draft_accepted_items"`
	Finalized           bool                             `json:"finalized"`
	Preview             *ActorStateSchemaProposalPreview `json:"preview,omitempty"`
	InitializationGuide *OpeningStateInitializationGuide `json:"initialization_guide,omitempty"`
}

type OpeningStateInitializationField struct {
	ActorID    string `json:"actor_id"`
	TemplateID string `json:"template_id"`
	FieldID    string `json:"field_id"`
	Type       string `json:"type"`
}

type OpeningStateInitializationGuide struct {
	TotalWritableFields   int                               `json:"total_writable_fields"`
	AutoInitializedFields int                               `json:"auto_initialized_fields"`
	RequiredStateChanges  []OpeningStateInitializationField `json:"required_state_changes"`
}

type ActorStateSchemaBatchDraft = OpeningSchemaPatch

type openingSchemaPatchItem struct {
	summary      string
	requirements []ActorStateSchemaRequirementReview
	templateOps  []ActorStateTemplateSchemaOp
	fingerprint  string
}

// OpeningSchemaPatch stages Turn-0 template/field customizations in memory
// until atomic commit with Turn 1.
type OpeningSchemaPatch struct {
	base, current   StoryDirectorActorStateSystem
	trpg            StoryDirectorTRPGSystem
	summary         string
	order           []string
	items           map[string]openingSchemaPatchItem
	claims          map[string]string
	templateTouched map[string]string
	finalized       *ActorStateSchemaProposal
}

func NewOpeningActorStateSchemaBatchDraft(base StoryDirectorActorStateSystem, trpg StoryDirectorTRPGSystem) *OpeningSchemaPatch {
	norm := normalizeActorStateSystem(base)
	return &OpeningSchemaPatch{
		base: norm, trpg: trpg, current: normalizeActorStateSystem(norm),
		items: map[string]openingSchemaPatchItem{}, claims: map[string]string{}, templateTouched: map[string]string{},
	}
}

func (p *OpeningSchemaPatch) SubmitStructureOnly(batch ActorStateSchemaBatch, audit ActorStateSchemaBatchAudit) ActorStateSchemaBatchResult {
	res := ActorStateSchemaBatchResult{Accepted: []ActorStateSchemaBatchAccepted{}, Rejected: []ActorStateSchemaBatchIssue{}, Blocked: []ActorStateSchemaBatchIssue{}}
	if p == nil {
		res.Rejected = append(res.Rejected, schemaBatchIssue("", "draft_unavailable", "", "Opening schema patch is unavailable."))
		return res
	}
	if p.finalized != nil {
		for i, it := range batch.Items {
			res.Rejected = append(res.Rejected, schemaBatchIssue(strings.TrimSpace(it.ItemID), "draft_finalized", fmt.Sprintf("items[%d]", i), "Opening schema patch is already finalized."))
		}
		preview := previewTemplateOps(firstNonEmptyString(p.finalized.Summary, p.finalized.Adaptation.Summary), p.finalized.Adaptation.TemplateOps)
		res.DraftAcceptedItems, res.Finalized, res.Preview = len(p.order), true, &preview
		return res
	}

	type pendingEntry struct {
		index       int
		item        ActorStateSchemaBatchItem
		fingerprint string
	}
	idCounts := map[string]int{}
	for _, it := range batch.Items {
		idCounts[strings.TrimSpace(it.ItemID)]++
	}
	var pending []pendingEntry
	for i, raw := range batch.Items {
		item, path := normalizeOpeningItem(p.base, raw), fmt.Sprintf("items[%d]", i)
		if err := validateSchemaItemID(item.ItemID); err != nil {
			res.Rejected = append(res.Rejected, schemaBatchIssue(item.ItemID, "invalid_item_id", path+".item_id", err.Error()))
		} else if idCounts[item.ItemID] > 1 {
			res.Rejected = append(res.Rejected, schemaBatchIssue(item.ItemID, "duplicate_item_id", path+".item_id", "item_id is duplicated within this batch."))
		} else if len(item.DependsOn) > maxActorStateSchemaBatchDependencies {
			res.Rejected = append(res.Rejected, schemaBatchIssue(item.ItemID, "too_many_dependencies", path+".depends_on", fmt.Sprintf("too many depends_on values: %d > %d", len(item.DependsOn), maxActorStateSchemaBatchDependencies)))
		} else if badIdx := slices.IndexFunc(item.DependsOn, func(d string) bool { return validateSchemaItemID(d) != nil || d == item.ItemID }); badIdx >= 0 {
			res.Rejected = append(res.Rejected, schemaBatchIssue(item.ItemID, "invalid_dependency", fmt.Sprintf("%s.depends_on[%d]", path, badIdx), "depends_on must reference another valid item_id."))
		} else {
			fpData, _ := json.Marshal(item)
			fp := string(fpData)
			if existing, ok := p.items[item.ItemID]; ok {
				if existing.fingerprint != fp {
					res.Rejected = append(res.Rejected, schemaBatchIssue(item.ItemID, "item_id_conflict", path, "An accepted item_id cannot be reused for different content."))
				} else {
					res.Accepted = append(res.Accepted, ActorStateSchemaBatchAccepted{ItemID: item.ItemID, AlreadyAccepted: true, Preview: previewTemplateOps(existing.summary, existing.templateOps)})
				}
			} else {
				pending = append(pending, pendingEntry{index: i, item: item, fingerprint: fp})
			}
		}
	}

	reviewedLore := toStringSet(audit.ReviewedLoreIDs)
	missingDeps := func(deps []string) (m []string) {
		for _, d := range deps {
			if _, ok := p.items[d]; !ok {
				m = append(m, d)
			}
		}
		return m
	}
	for progressed := true; len(pending) > 0 && progressed; {
		progressed = false
		rem := pending[:0]
		for _, e := range pending {
			if len(missingDeps(e.item.DependsOn)) > 0 {
				rem = append(rem, e)
				continue
			}
			progressed = true
			nextSys, newClaims, issue, blocked := p.validateAndApplyItem(e.item, fmt.Sprintf("items[%d]", e.index), audit, reviewedLore)
			if issue != nil {
				if blocked {
					res.Blocked = append(res.Blocked, *issue)
				} else {
					res.Rejected = append(res.Rejected, *issue)
				}
				continue
			}
			p.current = nextSys
			for k, tid := range newClaims {
				p.claims[k] = e.item.ItemID
				if tid != "" && (strings.HasPrefix(k, "template:") || p.templateTouched[tid] == "") {
					p.templateTouched[tid] = e.item.ItemID
				}
			}
			stored := openingSchemaPatchItem{
				summary:      trimBytes(firstNonEmptyString(e.item.Summary, e.item.Adaptation.Summary), maxInteractiveTextBytes),
				requirements: e.item.Requirements, templateOps: e.item.Adaptation.TemplateOps, fingerprint: e.fingerprint,
			}
			p.items[e.item.ItemID], p.order = stored, append(p.order, e.item.ItemID)
			res.Accepted = append(res.Accepted, ActorStateSchemaBatchAccepted{ItemID: e.item.ItemID, Preview: previewTemplateOps(stored.summary, stored.templateOps)})
		}
		pending = rem
	}
	for _, e := range pending {
		res.Blocked = append(res.Blocked, ActorStateSchemaBatchIssue{
			ItemID: e.item.ItemID, Code: "dependency_not_accepted", Path: fmt.Sprintf("items[%d].depends_on", e.index),
			Message: "Dependencies have not been accepted yet.", Retryable: true, DependsOn: missingDeps(e.item.DependsOn),
		})
	}
	if s := trimBytes(batch.Summary, maxInteractiveTextBytes); s != "" && (len(res.Accepted) > 0 || len(batch.Items) == 0) {
		p.summary = s
	}
	res.DraftAcceptedItems = len(p.order)
	if !batch.Finalize || len(res.Rejected) > 0 || len(res.Blocked) > 0 {
		return res
	}
	if len(p.order) == 0 {
		res.Rejected = append(res.Rejected, schemaBatchIssue("", "empty_draft", "items", "Opening schema patch requires at least one sourced review item."))
		return res
	}
	proposal := ActorStateSchemaProposal{Summary: p.summary, ReviewedLoreIDs: sortedSetKeys(reviewedLore), SourceLoreRevision: strings.TrimSpace(audit.SourceLoreRevision)}
	for _, id := range p.order {
		it := p.items[id]
		proposal.Summary = firstNonEmptyString(proposal.Summary, it.summary)
		proposal.Requirements = append(proposal.Requirements, it.requirements...)
		proposal.Adaptation.TemplateOps = append(proposal.Adaptation.TemplateOps, it.templateOps...)
	}
	proposal.Adaptation.Summary = proposal.Summary
	normalized, preview, err := ValidateOpeningGameStateSchemaProposal(p.base, p.trpg, proposal)
	if err != nil {
		res.Rejected = append(res.Rejected, schemaBatchIssue("", "finalize_validation_failed", "items", err.Error()))
		return res
	}
	p.finalized, res.Finalized, res.Preview = &normalized, true, &preview
	if guide, err := buildOpeningStateInitializationGuide(p.current); err == nil {
		res.InitializationGuide = &guide
	}
	return res
}

func (p *OpeningSchemaPatch) FinalProposal() (ActorStateSchemaProposal, bool) {
	if p == nil || p.finalized == nil {
		return ActorStateSchemaProposal{}, false
	}
	cloned, err := jsonClone(*p.finalized)
	if err != nil {
		return *p.finalized, true
	}
	cloned.ReviewedLoreIDs = append([]string(nil), p.finalized.ReviewedLoreIDs...)
	cloned.SourceLoreRevision = p.finalized.SourceLoreRevision
	return cloned, true
}

func (p *OpeningSchemaPatch) validateAndApplyItem(item ActorStateSchemaBatchItem, path string, audit ActorStateSchemaBatchAudit, reviewedLore map[string]bool) (StoryDirectorActorStateSystem, map[string]string, *ActorStateSchemaBatchIssue, bool) {
	fail := func(code, subPath, msg string, blocked bool) (StoryDirectorActorStateSystem, map[string]string, *ActorStateSchemaBatchIssue, bool) {
		issue := schemaBatchIssue(item.ItemID, code, subPath, msg)
		return StoryDirectorActorStateSystem{}, nil, &issue, blocked
	}
	if len(item.Requirements) == 0 {
		return fail("missing_requirements", path+".requirements", "Each item must include at least one sourced requirement review.", false)
	}
	reqs, tmplOps, fieldOps := len(item.Requirements), len(item.Adaptation.TemplateOps), countFieldOps(item.Adaptation.TemplateOps)
	for _, id := range p.order {
		it := p.items[id]
		reqs, tmplOps, fieldOps = reqs+len(it.requirements), tmplOps+len(it.templateOps), fieldOps+countFieldOps(it.templateOps)
	}
	if reqs > maxActorStateSchemaAdaptationOps || tmplOps > maxActorStateSchemaAdaptationOps || fieldOps > maxActorStateSchemaAdaptationOps {
		return fail("too_many_operations", path, fmt.Sprintf("Opening schema patch exceeds max limit of %d operations or requirements.", maxActorStateSchemaAdaptationOps), false)
	}
	sourceSets := map[string]struct {
		code, msg string
		ids       []string
	}{
		"opening":     {"opening_source_not_available", "Opening source ID is not available in the current backend context.", audit.OpeningSourceIDs},
		"turn_result": {"turn_result_source_not_available", "Turn result source ID is not available in the current backend context.", audit.TurnResultSourceIDs},
		"trpg":        {"trpg_source_not_available", "TRPG source ID is not present in active rule bindings.", audit.TRPGSourceIDs},
	}
	for i, r := range item.Requirements {
		rp := fmt.Sprintf("%s.requirements[%d]", path, i)
		if r.ValuePolicy != ActorStateSchemaValuePolicySchemaOnly || r.ActorID != "" {
			return fail("value_policy_not_allowed", rp+".value_policy", "Opening schema-tool requirements must use value_policy=schema_only without actor_id.", false)
		}
		if r.Source.Kind == "lore" {
			if !reviewedLore[r.Source.ID] {
				return fail("lore_not_reviewed", rp+".source.id", "Referenced lore item has not been confirmed as read by the backend.", true)
			}
			continue
		}
		spec, ok := sourceSets[r.Source.Kind]
		if !ok {
			return fail("invalid_source", rp+".source.kind", fmt.Sprintf("Invalid requirement source kind: %s", r.Source.Kind), false)
		}
		if r.Source.ID == "" || !slices.Contains(spec.ids, r.Source.ID) {
			return fail(spec.code, rp+".source.id", spec.msg, false)
		}
	}
	if issue := validateTemplateOpsSourced(item, path); issue != nil {
		return StoryDirectorActorStateSystem{}, nil, issue, false
	}
	newClaims, issue := p.checkTargetConflicts(item, path)
	if issue != nil {
		return StoryDirectorActorStateSystem{}, nil, issue, false
	}
	nextSys, err := applyTemplateOps(normalizeActorStateSystem(p.current), item.Adaptation.TemplateOps)
	if err == nil {
		err = validateAdaptedActorStateSystem(nextSys)
	}
	if err != nil {
		return fail("validation_failed", path+".adaptation", err.Error(), false)
	}
	if err := validateSchemaRequirementReviews(item.Requirements, p.current, nextSys, item.Adaptation, reviewedLore); err != nil {
		return fail(schemaValidationCode(err), path+".requirements", err.Error(), false)
	}
	return normalizeActorStateSystem(nextSys), newClaims, nil, false
}

func (p *OpeningSchemaPatch) checkTargetConflicts(item ActorStateSchemaBatchItem, basePath string) (map[string]string, *ActorStateSchemaBatchIssue) {
	local, touched := map[string]string{}, map[string]bool{}
	claim := func(key, tid, path string, whole bool) *ActorStateSchemaBatchIssue {
		conflict := p.claims[key]
		if conflict == "" {
			if whole {
				conflict = p.templateTouched[tid]
			} else {
				conflict = p.claims["template:"+tid]
			}
		}
		if conflict == "" && (local[key] != "" || (whole && touched[tid]) || (!whole && local["template:"+tid] != "")) {
			conflict = item.ItemID
		}
		if conflict != "" {
			issue := schemaBatchIssue(item.ItemID, "target_conflict", path, fmt.Sprintf("Target %s conflicts with item %s; each target may appear at most once.", key, conflict))
			return &issue
		}
		local[key], touched[tid] = tid, true
		return nil
	}
	for ti, op := range item.Adaptation.TemplateOps {
		tid, tp := normalizeActorStateID(firstNonEmptyString(op.TemplateID, op.Template.ID)), fmt.Sprintf("%s.adaptation.template_ops[%d]", basePath, ti)
		if op.Op != "fields" {
			if tid != "" {
				if issue := claim("template:"+tid, tid, tp, true); issue != nil {
					return nil, issue
				}
			}
			continue
		}
		for fi, fop := range op.FieldOps {
			if fid := normalizeActorStateFieldName(firstNonEmptyString(fop.FieldID, fop.Field.Name)); tid != "" && fid != "" {
				if issue := claim("field:"+tid+":"+fid, tid, fmt.Sprintf("%s.field_ops[%d]", tp, fi), false); issue != nil {
					return nil, issue
				}
			}
		}
	}
	return local, nil
}

func schemaFieldOpTarget(fOp ActorStateFieldSchemaOp) string {
	if fOp.Op == "remove" {
		return fOp.FieldID
	}
	return actorStateFieldID(fOp.Field)
}

func validateTemplateOpsSourced(item ActorStateSchemaBatchItem, basePath string) *ActorStateSchemaBatchIssue {
	unsourced := func(path, msg string) *ActorStateSchemaBatchIssue {
		i := schemaBatchIssue(item.ItemID, "unsourced_adaptation_op", path, msg)
		return &i
	}
	hasReview := func(dec, tid, fid string) bool {
		return slices.ContainsFunc(item.Requirements, func(r ActorStateSchemaRequirementReview) bool {
			return r.Decision == dec && r.TemplateID == tid && r.FieldID == fid
		})
	}
	for ti, tOp := range item.Adaptation.TemplateOps {
		tid, tp := normalizeActorStateID(firstNonEmptyString(tOp.TemplateID, tOp.Template.ID)), fmt.Sprintf("%s.adaptation.template_ops[%d]", basePath, ti)
		switch tOp.Op {
		case "add":
			if len(tOp.Template.Fields) == 0 {
				return unsourced(tp, "Adding an empty template cannot satisfy a long-lived state requirement.")
			}
			for fi, f := range tOp.Template.Fields {
				if fid := actorStateFieldID(f); !hasReview("add", tid, fid) {
					return unsourced(fmt.Sprintf("%s.template.fields[%d]", tp, fi), fmt.Sprintf("Field add lacks matching requirement for template=%s field=%s.", tid, fid))
				}
			}
		case "remove":
			if !hasReview("ignored", tid, "") {
				return unsourced(tp, fmt.Sprintf("Template removal lacks matching ignored requirement for template=%s.", tid))
			}
		case "fields":
			if len(tOp.FieldOps) == 0 {
				return unsourced(tp+".field_ops", "fields operation requires at least one sourced field operation.")
			}
			for fi, fOp := range tOp.FieldOps {
				if fid := schemaFieldOpTarget(fOp); slices.Contains([]string{"add", "replace", "remove"}, fOp.Op) && !hasReview(fOp.Op, tid, fid) {
					return unsourced(fmt.Sprintf("%s.field_ops[%d]", tp, fi), fmt.Sprintf("Field %s lacks matching requirement for template=%s field=%s.", fOp.Op, tid, fid))
				}
			}
		}
	}
	return nil
}

func ApplyActorStateSchemaAdaptation(base StoryDirectorActorStateSystem, trpg StoryDirectorTRPGSystem, adaptation ActorStateSchemaAdaptation) (StoryDirectorActorStateSystem, ActorStateSchemaAdaptationRecord, error) {
	adaptation = normalizeAdaptation(adaptation)
	fieldOps := countFieldOps(adaptation.TemplateOps)
	if len(adaptation.TemplateOps) > maxActorStateSchemaAdaptationOps || fieldOps > maxActorStateSchemaAdaptationOps {
		return StoryDirectorActorStateSystem{}, ActorStateSchemaAdaptationRecord{}, fmt.Errorf("too many state schema operations (max %d)", maxActorStateSchemaAdaptationOps)
	}
	system, err := applyTemplateOps(normalizeActorStateSystem(base), adaptation.TemplateOps)
	if err == nil {
		err = validateAdaptedActorStateSystem(system)
	}
	if err == nil {
		err = validateActorStateTRPGReferences(system, trpg)
	}
	if err != nil {
		return StoryDirectorActorStateSystem{}, ActorStateSchemaAdaptationRecord{}, err
	}
	return normalizeActorStateSystem(system), ActorStateSchemaAdaptationRecord{
		Source: "game_agent", Summary: adaptation.Summary, TemplateOps: len(adaptation.TemplateOps), FieldOps: fieldOps,
	}, nil
}

func ValidateOpeningGameStateSchemaProposal(base StoryDirectorActorStateSystem, trpg StoryDirectorTRPGSystem, proposal ActorStateSchemaProposal) (ActorStateSchemaProposal, ActorStateSchemaProposalPreview, error) {
	normalized, _, _, err := validateOpeningProposal(base, trpg, proposal)
	if err != nil {
		return ActorStateSchemaProposal{}, ActorStateSchemaProposalPreview{}, err
	}
	return normalized, previewTemplateOps(firstNonEmptyString(normalized.Summary, normalized.Adaptation.Summary), normalized.Adaptation.TemplateOps), nil
}

func validateOpeningProposal(base StoryDirectorActorStateSystem, trpg StoryDirectorTRPGSystem, proposal ActorStateSchemaProposal) (ActorStateSchemaProposal, StoryDirectorActorStateSystem, ActorStateSchemaAdaptationRecord, error) {
	proposal.Summary = trimBytes(proposal.Summary, maxInteractiveTextBytes)
	if len(proposal.Requirements) == 0 || len(proposal.Requirements) > maxActorStateSchemaAdaptationOps {
		return ActorStateSchemaProposal{}, StoryDirectorActorStateSystem{}, ActorStateSchemaAdaptationRecord{}, fmt.Errorf("state schema proposal requires 1..%d requirement reviews", maxActorStateSchemaAdaptationOps)
	}
	proposal.Adaptation = normalizeAdaptation(proposal.Adaptation)
	proposal.Adaptation.Summary = firstNonEmptyString(proposal.Adaptation.Summary, proposal.Summary)
	proposal.Requirements = normalizeRequirements(proposal.Requirements, "")
	reviewedLore := toStringSet(proposal.ReviewedLoreIDs)
	target, record, err := ApplyActorStateSchemaAdaptation(base, trpg, proposal.Adaptation)
	if err != nil {
		return ActorStateSchemaProposal{}, StoryDirectorActorStateSystem{}, ActorStateSchemaAdaptationRecord{}, err
	}
	if err := validateSchemaRequirementReviews(proposal.Requirements, normalizeActorStateSystem(base), target, proposal.Adaptation, reviewedLore); err != nil {
		return ActorStateSchemaProposal{}, StoryDirectorActorStateSystem{}, ActorStateSchemaAdaptationRecord{}, err
	}
	proposal.ReviewedLoreIDs = sortedSetKeys(reviewedLore)
	return proposal, target, record, nil
}

func prepareOpeningGameStateSchemaCommit(meta *StoryMeta, events []StoryEventRecord, state map[string]any, actorState StoryDirectorActorStateSystem, branchID, sourceTurnID, now string, proposal *ActorStateSchemaProposal) (StoryDirectorActorStateSystem, []interactivestate.Op, []ActorStateOp, error) {
	if meta == nil {
		return StoryDirectorActorStateSystem{}, nil, nil, fmt.Errorf("story metadata is missing")
	}
	if !storyStateSchemaPolicyRequiresOpeningDraft(meta.StateSchemaPolicy) {
		if proposal != nil {
			return StoryDirectorActorStateSystem{}, nil, nil, fmt.Errorf("a fixed-template story cannot submit an opening schema proposal")
		}
		return actorState, nil, nil, nil
	}
	if meta.ActorStateSchema == nil || meta.StateSchemaInitialization == nil {
		return StoryDirectorActorStateSystem{}, nil, nil, fmt.Errorf("story is missing its frozen state schema or initialization status")
	}
	actorState, status := meta.ActorStateSchema.System, *meta.StateSchemaInitialization
	rawActors, _ := state[actorStateRoot].(map[string]any)
	hasActors := len(rawActors) > 0
	if status.Status == StateSchemaInitializationReady {
		if proposal != nil {
			return StoryDirectorActorStateSystem{}, nil, nil, fmt.Errorf("the story state schema is already frozen")
		}
		if hasActors {
			return actorState, nil, nil, nil
		}
		ops, actorOps, err := bootstrapOpeningActors(actorState, meta.InitialTraitRolls, state, sourceTurnID)
		return actorState, ops, actorOps, err
	}
	if status.Status != StateSchemaInitializationWaitingOpening || proposal == nil || hasActors || len(meta.Branches) != 1 || branchID != meta.CurrentBranch || storyContainsTurn(events) {
		return StoryDirectorActorStateSystem{}, nil, nil, fmt.Errorf("opening state schema must be finalized and committed atomically with Turn 1 on the initial branch")
	}
	normalized, targetSystem, record, err := validateOpeningProposal(actorState, meta.ActorStateSchema.TRPGSystem, *proposal)
	if err != nil {
		return StoryDirectorActorStateSystem{}, nil, nil, err
	}
	changed := !reflect.DeepEqual(normalizeActorStateSystem(actorState), targetSystem)
	record.Source, record.SourceTurnID = "game_agent", sourceTurnID
	record.Summary, record.LoreRevision = firstNonEmptyString(normalized.Summary, record.Summary), strings.TrimSpace(normalized.SourceLoreRevision)
	record.ReviewedLoreIDs = append([]string(nil), normalized.ReviewedLoreIDs...)
	record.Requirements = append([]ActorStateSchemaRequirementReview(nil), normalized.Requirements...)
	record.Changes = stateSchemaAdaptationChanges(normalized.Adaptation)

	target := FreezeActorStateSchemaWithRules(targetSystem, meta.ActorStateSchema.TRPGSystem, false)
	if target.Revision = status.BaseRevision; target.Revision <= 0 {
		target.Revision = actorStateSchemaRevision(meta.ActorStateSchema)
	}
	if changed {
		target.Revision++
	}
	target.Adaptation, target.LegacyFieldPaths, target.FieldMigrations = &record, meta.ActorStateSchema.LegacyFieldPaths, meta.ActorStateSchema.FieldMigrations

	ops, actorOps, err := bootstrapOpeningActors(targetSystem, meta.InitialTraitRolls, state, sourceTurnID)
	if err != nil {
		return StoryDirectorActorStateSystem{}, nil, nil, err
	}
	status.Status, status.Outcome = StateSchemaInitializationReady, "unchanged"
	if changed {
		status.Outcome = "changed"
	}
	status.SourceTurnID, status.TargetRevision, status.Summary, status.LoreRevision = sourceTurnID, target.Revision, record.Summary, record.LoreRevision
	status.ReviewedLoreIDs = append([]string(nil), record.ReviewedLoreIDs...)
	status.Requirements = append([]ActorStateSchemaRequirementReview(nil), record.Requirements...)
	status.Changes = append([]ActorStateSchemaAdaptationChange(nil), record.Changes...)
	status.StartedAt, status.CompletedAt, status.UpdatedAt = now, now, now
	meta.ActorStateSchema, meta.StateSchemaInitialization = target, &status
	return targetSystem, ops, actorOps, nil
}

func bootstrapOpeningActors(system StoryDirectorActorStateSystem, rolls []InitialActorTraitRoll, state map[string]any, sourceTurnID string) ([]interactivestate.Op, []ActorStateOp, error) {
	ops, actorOps, err := BuildActorStateInitialChanges(system, rolls)
	if err != nil {
		return nil, nil, err
	}
	for i := range ops {
		ops[i].SourceKind, ops[i].SourceID, ops[i].SourceTurnID = stateSchemaMigrationSourceKind, "opening_state_schema", sourceTurnID
	}
	for i := range actorOps {
		actorOps[i].SourceKind, actorOps[i].SourceID, actorOps[i].SourceTurnID = stateSchemaMigrationSourceKind, "opening_state_schema", sourceTurnID
	}
	applyOpsToState(state, ops, actorOps)
	return normalizeStateOps(ops), normalizeActorStateOps(actorOps), nil
}

func applyTemplateOps(system StoryDirectorActorStateSystem, ops []ActorStateTemplateSchemaOp) (StoryDirectorActorStateSystem, error) {
	for _, op := range ops {
		switch op.Op {
		case "add":
			for _, f := range op.Template.Fields {
				if err := validateAdaptationField(f); err != nil {
					return system, fmt.Errorf("add state template %s: %w", op.Template.ID, err)
				}
			}
			tmpls := normalizeActorStateTemplates([]ActorStateTemplate{op.Template})
			if len(tmpls) != 1 || tmpls[0].ID == "" {
				return system, fmt.Errorf("new state template is missing a valid template.id")
			}
			if actorStateTemplateByID(system, tmpls[0].ID).ID != "" {
				return system, fmt.Errorf("state template already exists: %s", tmpls[0].ID)
			}
			system.Templates = append(system.Templates, tmpls[0])
		case "remove":
			tid := normalizeActorStateID(op.TemplateID)
			if tid == ActorStateStoryContextTemplateID {
				return system, fmt.Errorf("core story state template cannot be removed: %s", tid)
			}
			idx := actorStateTemplateIndex(system.Templates, tid)
			if idx < 0 {
				return system, fmt.Errorf("state template to remove does not exist: %s", tid)
			}
			system.Templates = slices.Delete(system.Templates, idx, idx+1)
		case "fields":
			tid := normalizeActorStateID(op.TemplateID)
			idx := actorStateTemplateIndex(system.Templates, tid)
			if idx < 0 {
				return system, fmt.Errorf("state field operation references a missing template: %s", tid)
			}
			tmpl := system.Templates[idx]
			for _, fOp := range op.FieldOps {
				var err error
				if tmpl, err = applyFieldOp(tmpl, fOp); err != nil {
					return system, fmt.Errorf("state template %s: %w", tid, err)
				}
			}
			system.Templates[idx] = tmpl
		default:
			return system, fmt.Errorf("invalid state template operation: %s", op.Op)
		}
	}
	return system, nil
}

func applyFieldOp(tmpl ActorStateTemplate, op ActorStateFieldSchemaOp) (ActorStateTemplate, error) {
	switch op.Op {
	case "add", "replace":
		if err := validateAdaptationField(op.Field); err != nil {
			return tmpl, err
		}
		fields := normalizeActorStateFields([]ActorStateField{op.Field})
		if len(fields) != 1 || actorStateFieldID(fields[0]) == "" {
			return tmpl, fmt.Errorf("state field is missing a valid field.name")
		}
		fid := actorStateFieldID(fields[0])
		if op.Op == "add" {
			if _, exists := actorStateFieldByID(tmpl, fid); exists {
				return tmpl, fmt.Errorf("state field already exists: %s", fid)
			}
			tmpl.Fields = normalizeActorStateFields(append(tmpl.Fields, fields[0]))
			return tmpl, nil
		}
		idx := actorStateFieldIndex(tmpl.Fields, op.FieldID)
		if idx < 0 {
			return tmpl, fmt.Errorf("state field to replace does not exist: %s", op.FieldID)
		}
		for i, existing := range tmpl.Fields {
			if i != idx && actorStateFieldNameKey(actorStateFieldID(existing)) == actorStateFieldNameKey(fid) {
				return tmpl, fmt.Errorf("replacement state field duplicates a name: %s", fid)
			}
		}
		tmpl.Fields[idx] = fields[0]
		tmpl.Fields = normalizeActorStateFields(tmpl.Fields)
		return tmpl, nil
	case "remove":
		idx := actorStateFieldIndex(tmpl.Fields, op.FieldID)
		if idx < 0 {
			return tmpl, fmt.Errorf("state field to remove does not exist: %s", op.FieldID)
		}
		tmpl.Fields = slices.Delete(tmpl.Fields, idx, idx+1)
		return tmpl, nil
	default:
		return tmpl, fmt.Errorf("invalid state field operation: %s", op.Op)
	}
}

func validateAdaptationField(field ActorStateField) error {
	if err := validateActorStateFieldName(field.Name); err != nil {
		return err
	}
	if !isValidSchemaFieldType(strings.TrimSpace(field.Type)) {
		return fmt.Errorf("invalid field type for %s: %s", field.Name, field.Type)
	}
	if field.Type == "enum" && len(field.Options) == 0 {
		return fmt.Errorf("enum state field %s requires options", field.Name)
	}
	if field.Default != nil {
		_, err := normalizeActorStateValue(field, field.Default)
		return err
	}
	return nil
}

func validateAdaptedActorStateSystem(system StoryDirectorActorStateSystem) error {
	if err := validateActorStateSystem(system); err != nil {
		return err
	}
	if err := validateActorTraitSystem(system); err != nil {
		return err
	}
	for _, tmpl := range system.Templates {
		for _, field := range tmpl.Fields {
			if field.Default != nil {
				if _, err := normalizeActorStateValue(field, field.Default); err != nil {
					return fmt.Errorf("invalid default value on template %s: %w", tmpl.ID, err)
				}
			}
		}
	}
	for _, actor := range system.InitialActors {
		tmpl := actorStateTemplateByID(system, actor.TemplateID)
		if actor.ID == DefaultStoryContextActorID && normalizeActorStateID(actor.TemplateID) != ActorStateStoryContextTemplateID {
			return fmt.Errorf("story Actor must use the %s template", ActorStateStoryContextTemplateID)
		}
		if tmpl.ID == "" {
			return fmt.Errorf("initial Actor references a missing template: actor=%s template=%s", actor.ID, actor.TemplateID)
		}
		for fid, val := range actor.State {
			field, ok := actorStateFieldByID(tmpl, fid)
			if val == nil || !ok {
				return fmt.Errorf("invalid initial Actor field: actor=%s field=%s", actor.ID, fid)
			}
			if _, err := normalizeActorStateValue(field, val); err != nil {
				return fmt.Errorf("invalid initial Actor state value for %s/%s: %w", actor.ID, fid, err)
			}
		}
	}
	return nil
}

func validateActorStateTRPGReferences(system StoryDirectorActorStateSystem, trpg StoryDirectorTRPGSystem) error {
	trpg = normalizeFrozenTRPGSystem(trpg)
	for _, rule := range trpg.RuleTemplates {
		for _, b := range rule.StateBindings {
			if actorStateTemplateByID(system, b.ActorTemplateID).ID == "" || (b.TargetTemplateID != "" && actorStateTemplateByID(system, b.TargetTemplateID).ID == "") {
				return fmt.Errorf("TRPG binding %s references missing template", b.ID)
			}
		}
	}
	return forEachTRPGFieldRef(&trpg, func(b *RuleStateBinding, src string, fid *string, vp []string, numReq bool) error {
		tid := bindingSourceTemplateID(*b, src)
		field, ok := actorStateFieldByID(actorStateTemplateByID(system, tid), *fid)
		if !ok {
			return fmt.Errorf("TRPG binding %s missing field: template=%s field=%s", b.ID, tid, *fid)
		}
		vp = normalizeRuleStateValuePath(vp)
		if numReq && ((len(vp) == 0 && field.Type != "number") || (len(vp) > 0 && field.Type != "object")) {
			return fmt.Errorf("TRPG binding %s incompatible field type: template=%s field=%s type=%s", b.ID, tid, *fid, field.Type)
		}
		return nil
	})
}

func validateSchemaRequirementReviews(reviews []ActorStateSchemaRequirementReview, base, target StoryDirectorActorStateSystem, adaptation ActorStateSchemaAdaptation, reviewedLore map[string]bool) error {
	for _, r := range reviews {
		if !slices.Contains([]string{"lore", "opening", "turn_result", "trpg"}, r.Source.Kind) || r.Source.ID == "" || r.Requirement == "" {
			return fmt.Errorf("invalid or incomplete state requirement source: %s/%s", r.Source.Kind, r.Source.ID)
		}
		if r.Source.Kind == "lore" && !reviewedLore[r.Source.ID] {
			return fmt.Errorf("state requirement references unreviewed lore: %s", r.Source.ID)
		}
		if r.ValuePolicy != ActorStateSchemaValuePolicySchemaOnly || r.ActorID != "" {
			return fmt.Errorf("opening schema requirements must use value_policy=schema_only without actor_id")
		}
		switch r.Decision {
		case "ignored":
			if r.Reason == "" {
				return fmt.Errorf("ignored state requirement requires a reason: source=%s", r.Source.ID)
			}
		case "remove":
			field, ok := actorStateFieldByID(actorStateTemplateByID(base, r.TemplateID), r.FieldID)
			if r.TemplateID == "" || r.FieldID == "" || r.Reason == "" || !ok {
				return fmt.Errorf("removal review references a missing original state field: template=%s field=%s", r.TemplateID, r.FieldID)
			}
			if (r.ExpectedType != "" && field.Type != r.ExpectedType) || !adaptationHasFieldDecision(adaptation, "remove", r.TemplateID, r.FieldID) {
				return fmt.Errorf("removed state requirement lacks matching schema operation or type: template=%s field=%s", r.TemplateID, r.FieldID)
			}
		case "covered", "add", "replace":
			if !isValidSchemaFieldType(r.ExpectedType) {
				return fmt.Errorf("invalid expected_type: %s (source=%s)", r.ExpectedType, r.Source.ID)
			}
			field, ok := actorStateFieldByID(actorStateTemplateByID(target, r.TemplateID), r.FieldID)
			if r.TemplateID == "" || r.FieldID == "" || !ok {
				return fmt.Errorf("state requirement coverage field does not exist: template=%s field=%s", r.TemplateID, r.FieldID)
			}
			if field.Type != r.ExpectedType || (r.Min != nil && (field.Min == nil || *field.Min != *r.Min)) || (r.Max != nil && (field.Max == nil || *field.Max != *r.Max)) {
				return fmt.Errorf("state requirement field mismatch: template=%s field=%s", r.TemplateID, r.FieldID)
			}
			if r.Decision != "covered" && !adaptationHasFieldDecision(adaptation, r.Decision, r.TemplateID, r.FieldID) {
				return fmt.Errorf("state requirement decision has no matching schema operation: decision=%s template=%s field=%s", r.Decision, r.TemplateID, r.FieldID)
			}
		default:
			return fmt.Errorf("invalid state requirement coverage decision: %s", r.Decision)
		}
	}
	return nil
}

func adaptationHasFieldDecision(adaptation ActorStateSchemaAdaptation, decision, tid, fid string) bool {
	for _, tOp := range adaptation.TemplateOps {
		if decision == "add" && tOp.Op == "add" && normalizeActorStateID(tOp.Template.ID) == tid &&
			slices.ContainsFunc(tOp.Template.Fields, func(f ActorStateField) bool { return normalizeActorStateFieldName(f.Name) == fid }) {
			return true
		}
		if tOp.Op == "fields" && normalizeActorStateID(tOp.TemplateID) == tid &&
			slices.ContainsFunc(tOp.FieldOps, func(fOp ActorStateFieldSchemaOp) bool {
				return fOp.Op == decision && normalizeActorStateFieldName(schemaFieldOpTarget(fOp)) == fid
			}) {
			return true
		}
	}
	return false
}

func normalizeOpeningItem(base StoryDirectorActorStateSystem, item ActorStateSchemaBatchItem) ActorStateSchemaBatchItem {
	resolve := func(ref string) string {
		tid := normalizeActorStateID(ref)
		if tid != "" && actorStateTemplateByID(base, tid).ID != "" {
			return tid
		}
		aid := normalizeStatePanelActorID(ref)
		for _, a := range base.InitialActors {
			if a.ID == aid && actorStateTemplateByID(base, a.TemplateID).ID != "" {
				return a.TemplateID
			}
		}
		return tid
	}
	item.ItemID, item.Summary = strings.TrimSpace(item.ItemID), trimBytes(item.Summary, maxInteractiveTextBytes)
	deps := make([]string, len(item.DependsOn))
	for i, d := range item.DependsOn {
		deps[i] = strings.TrimSpace(d)
	}
	item.DependsOn, item.Requirements, item.Adaptation = deps, normalizeRequirements(item.Requirements, item.ItemID), normalizeAdaptation(item.Adaptation)
	for i := range item.Requirements {
		item.Requirements[i].TemplateID = resolve(item.Requirements[i].TemplateID)
	}
	for i := range item.Adaptation.TemplateOps {
		if item.Adaptation.TemplateOps[i].Op != "add" {
			item.Adaptation.TemplateOps[i].TemplateID = resolve(item.Adaptation.TemplateOps[i].TemplateID)
		}
	}
	return item
}

func normalizeAdaptation(a ActorStateSchemaAdaptation) ActorStateSchemaAdaptation {
	out := ActorStateSchemaAdaptation{Summary: trimBytes(a.Summary, maxInteractiveTextBytes), TemplateOps: make([]ActorStateTemplateSchemaOp, len(a.TemplateOps))}
	for i, op := range a.TemplateOps {
		op.Op, op.TemplateID, op.Reason = strings.TrimSpace(op.Op), normalizeActorStateID(op.TemplateID), trimBytes(op.Reason, maxInteractiveTextBytes)
		op.FieldOps = append([]ActorStateFieldSchemaOp(nil), op.FieldOps...)
		for j := range op.FieldOps {
			op.FieldOps[j].Op, op.FieldOps[j].FieldID, op.FieldOps[j].Reason = strings.TrimSpace(op.FieldOps[j].Op), normalizeActorStateFieldName(op.FieldOps[j].FieldID), trimBytes(op.FieldOps[j].Reason, maxInteractiveTextBytes)
		}
		out.TemplateOps[i] = op
	}
	return out
}

func normalizeRequirements(reqs []ActorStateSchemaRequirementReview, itemID string) []ActorStateSchemaRequirementReview {
	out := make([]ActorStateSchemaRequirementReview, len(reqs))
	for i, r := range reqs {
		r.ItemID = strings.TrimSpace(firstNonEmptyString(itemID, r.ItemID))
		r.Source.Kind, r.Source.ID = strings.TrimSpace(r.Source.Kind), strings.TrimSpace(r.Source.ID)
		r.Requirement, r.ValuePolicy = trimBytes(r.Requirement, maxInteractiveTextBytes), strings.TrimSpace(r.ValuePolicy)
		r.ActorID, r.ExpectedType, r.Decision = normalizeStatePanelActorID(r.ActorID), strings.TrimSpace(r.ExpectedType), strings.TrimSpace(r.Decision)
		r.TemplateID, r.FieldID, r.Reason = normalizeActorStateID(r.TemplateID), normalizeActorStateFieldName(r.FieldID), trimBytes(r.Reason, maxInteractiveTextBytes)
		out[i] = r
	}
	return out
}

func stateSchemaAdaptationChanges(a ActorStateSchemaAdaptation) (changes []ActorStateSchemaAdaptationChange) {
	for _, tOp := range a.TemplateOps {
		if len(tOp.FieldOps) == 0 {
			changes = append(changes, ActorStateSchemaAdaptationChange{Kind: "template", Op: tOp.Op, TemplateID: firstNonEmptyString(tOp.TemplateID, tOp.Template.ID), TargetID: tOp.Template.ID, Reason: tOp.Reason})
		}
		for _, fOp := range tOp.FieldOps {
			changes = append(changes, ActorStateSchemaAdaptationChange{Kind: "field", Op: fOp.Op, TemplateID: tOp.TemplateID, FieldID: fOp.FieldID, TargetID: actorStateFieldID(fOp.Field), Reason: fOp.Reason})
		}
	}
	if len(changes) > maxActorStateSchemaAdaptationOps {
		return changes[:maxActorStateSchemaAdaptationOps]
	}
	return changes
}

func buildOpeningStateInitializationGuide(system StoryDirectorActorStateSystem) (OpeningStateInitializationGuide, error) {
	system = normalizeActorStateSystem(system)
	state := initialStoryState()
	rawActors := state[actorStateRoot].(map[string]any)
	for _, actor := range system.InitialActors {
		tmpl := actorStateTemplateByID(system, actor.TemplateID)
		if tmpl.ID == "" {
			continue
		}
		_, normalizedState, err := buildActorStateValueOps(tmpl, actor.ID, actor.State, "", "")
		if err != nil {
			return OpeningStateInitializationGuide{}, err
		}
		rawActors[actor.ID] = map[string]any{"id": actor.ID, "template_id": tmpl.ID, "state": normalizedState}
	}
	total, missing := openingInitialStateCoverage(system, state)
	return OpeningStateInitializationGuide{TotalWritableFields: total, AutoInitializedFields: total - len(missing), RequiredStateChanges: missing}, nil
}

func openingInitialStateCoverage(system StoryDirectorActorStateSystem, state map[string]any) (int, []OpeningStateInitializationField) {
	system = normalizeActorStateSystem(system)
	total, missing := 0, []OpeningStateInitializationField{}
	for _, actorID := range turnSubmissionExistingActorIDs(system, state) {
		tid, _ := actorTemplateIDFromStateOrSystem(state, system, actorID)
		tmpl := actorStateTemplateByID(system, tid)
		if tmpl.ID == "" {
			continue
		}
		for _, field := range tmpl.Fields {
			total++
			if fid := actorStateFieldID(field); !hasConcreteActorStateValue(actorStateFieldValue(state, actorID, fid)) {
				missing = append(missing, OpeningStateInitializationField{ActorID: actorID, TemplateID: tmpl.ID, FieldID: fid, Type: field.Type})
			}
		}
	}
	return total, missing
}

func hasConcreteActorStateValue(value any) bool {
	if value == nil {
		return false
	}
	text, ok := value.(string)
	return !ok || strings.TrimSpace(text) != ""
}

func openingInitialStateSubmissionDiagnostic(system StoryDirectorActorStateSystem, currentState map[string]any, compiled CompiledTurnStateUpdates) *TurnSubmissionDiagnostic {
	state := cloneActorStateRoot(currentState)
	applyStateDeltaToProjection(state, StateDelta{Ops: compiled.Ops, ActorOps: compiled.ActorOps})
	_, missing := openingInitialStateCoverage(system, state)
	if len(missing) == 0 {
		return nil
	}
	labels := make([]string, 0, min(len(missing), 8))
	for i := 0; i < len(missing) && i < 8; i++ {
		labels = append(labels, missing[i].ActorID+"/"+missing[i].FieldID+" ("+missing[i].Type+")")
	}
	actual := strings.Join(labels, ", ")
	if len(missing) > len(labels) {
		actual += fmt.Sprintf(", plus %d more", len(missing)-len(labels))
	}
	return newTurnSubmissionDiagnostic(TurnSubmissionModuleStateChanges, nil, TurnSubmissionDiagnosticInitialStateIncomplete, "/state_changes", "every writable field of each opening Actor has a concrete value", actual,
		"The opening state is incomplete: "+actual+". Fill initialization_guide.required_state_changes and every field without a default on Actors created in this submission. Put new Actor values in create.initial_state; do not use empty, unset, unknown, or pending placeholders.")
}

// coerceActorStateFieldValue converts legacy persisted field values on read when applying v0.9.0 FieldMigrations.
func coerceActorStateFieldValue(value any, field ActorStateField) (any, bool) {
	if value == nil {
		return nil, field.Default == nil
	}
	switch field.Type {
	case "string":
		switch value.(type) {
		case string, float64, float32, int, int64, int32, bool, json.Number:
			return fmt.Sprint(value), true
		}
		return nil, false
	case "enum":
		s, ok := value.(string)
		return s, ok && slices.Contains(field.Options, s)
	case "bool":
		if s, ok := value.(string); ok {
			b, err := strconv.ParseBool(strings.TrimSpace(s))
			return b, err == nil
		}
	case "number":
		if conv, ok := normalizeLosslessFieldValue(field, value); ok {
			value = conv
		}
	}
	v, err := normalizeActorStateValue(field, value)
	return v, err == nil
}

func clampActorStateNumber(v float64, f ActorStateField) float64 {
	if f.Min != nil && v < *f.Min {
		v = *f.Min
	}
	if f.Max != nil && v > *f.Max {
		v = *f.Max
	}
	return v
}

func isValidSchemaFieldType(t string) bool {
	return slices.Contains([]string{"number", "string", "bool", "enum", "object", "list"}, t)
}
func countFieldOps(ops []ActorStateTemplateSchemaOp) (n int) {
	for _, op := range ops {
		n += len(op.FieldOps)
	}
	return n
}
func previewTemplateOps(summary string, ops []ActorStateTemplateSchemaOp) ActorStateSchemaProposalPreview {
	return ActorStateSchemaProposalPreview{Summary: summary, TemplateOps: len(ops), FieldOps: countFieldOps(ops)}
}
func schemaBatchIssue(itemID, code, path, msg string) ActorStateSchemaBatchIssue {
	return ActorStateSchemaBatchIssue{ItemID: itemID, Code: code, Path: path, Message: msg, Retryable: true}
}
func validateSchemaItemID(id string) error {
	if id == "" || len(id) > maxActorStateSchemaBatchItemIDBytes {
		return fmt.Errorf("item_id must be 1..%d bytes", maxActorStateSchemaBatchItemIDBytes)
	}
	for i, r := range id {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || (i > 0 && strings.ContainsRune("._:-", r))) {
			return fmt.Errorf("item_id contains invalid character")
		}
	}
	return nil
}
func schemaValidationCode(err error) string {
	msg := err.Error()
	for _, m := range [][2]string{
		{"expected_type", "invalid_expected_type"}, {"source", "invalid_source"},
		{"coverage field does not exist", "target_field_not_found"}, {"schema operation", "missing_schema_operation"},
	} {
		if strings.Contains(msg, m[0]) {
			return m[1]
		}
	}
	return "validation_failed"
}
func toStringSet(items []string) map[string]bool {
	set := make(map[string]bool, len(items))
	for _, s := range items {
		if s = strings.TrimSpace(s); s != "" {
			set[s] = true
		}
	}
	return set
}
func sortedSetKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
func actorStateSchemaRevision(s *ActorStateSchemaSnapshot) int {
	if s == nil || s.Revision <= 0 {
		return 1
	}
	return s.Revision
}
func actorStateTemplateIndex(templates []ActorStateTemplate, tid string) int {
	return slices.IndexFunc(templates, func(t ActorStateTemplate) bool { return t.ID == tid })
}
func actorStateFieldIndex(fields []ActorStateField, fid string) int {
	key := actorStateFieldNameKey(fid)
	return slices.IndexFunc(fields, func(f ActorStateField) bool { return actorStateFieldNameKey(actorStateFieldID(f)) == key })
}
func actorStateInitialActorIndex(actors []ActorStateInitialActor, aid string) int {
	return slices.IndexFunc(actors, func(a ActorStateInitialActor) bool { return a.ID == aid })
}
