package interactive

import (
	interactivestate "denova/internal/interactive/state"
	"fmt"
	"math"
	"slices"
	"strings"
)

const (
	DefaultRuleStateConsumptionMode            = RuleStateConsumptionModeHybridAuto
	RuleStateConsumptionModeHybridAuto         = "hybrid_auto"
	RuleStateConsumptionModeSuggestionsOnly    = "suggestions_only"
	legacyRuleStateConsumptionModeDirectorOnly = "director_only"
	StateOpSourceRuleResolution                = "rule_resolution"
)

type RuleStateBinding struct {
	ID                  string                          `json:"id,omitempty"`
	Label               string                          `json:"label,omitempty"`
	Trigger             string                          `json:"trigger,omitempty"`
	ActorTemplateID     string                          `json:"actor_template_id,omitempty"`
	TargetTemplateID    string                          `json:"target_template_id,omitempty"`
	Modifiers           []RuleStateBindingModifier      `json:"modifiers,omitempty"`
	NarrativeStateRefs  []RuleNarrativeStateRef         `json:"narrative_state_refs,omitempty"`
	OutcomeStateChanges []RuleOutcomeStateChangeBinding `json:"outcome_state_changes,omitempty"`
}

type RuleStateBindingModifier struct {
	Source    string   `json:"source,omitempty"`
	FieldID   string   `json:"field_id,omitempty"`
	ValuePath []string `json:"value_path,omitempty"`
	Effect    string   `json:"effect,omitempty"`
	Scale     float64  `json:"scale,omitempty"`
	Offset    float64  `json:"offset,omitempty"`
	Min       *float64 `json:"min,omitempty"`
	Max       *float64 `json:"max,omitempty"`
	Rounding  string   `json:"rounding,omitempty"`
	Required  *bool    `json:"required,omitempty"`
}

type RuleNarrativeStateRef struct {
	Source   string `json:"source,omitempty"`
	FieldID  string `json:"field_id,omitempty"`
	Usage    string `json:"usage,omitempty"`
	Guidance string `json:"guidance,omitempty"`
}

type RuleOutcomeStateChangeBinding struct {
	Outcome      string                    `json:"outcome,omitempty"`
	StateChanges []RuleComputedStateChange `json:"state_changes,omitempty"`
}

type RuleComputedStateChange struct {
	Source        string                 `json:"source,omitempty"`
	FieldID       string                 `json:"field_id,omitempty"`
	ChangeFormula RuleStateChangeFormula `json:"change_formula,omitempty"`
	Reason        string                 `json:"reason,omitempty"`
}

type RuleStateChangeFormula struct {
	Base     float64                `json:"base,omitempty"`
	Terms    []RuleStateFormulaTerm `json:"terms,omitempty"`
	Min      *float64               `json:"min,omitempty"`
	Max      *float64               `json:"max,omitempty"`
	Rounding string                 `json:"rounding,omitempty"`
}

type RuleStateFormulaTerm struct {
	Source    string   `json:"source,omitempty"`
	FieldID   string   `json:"field_id,omitempty"`
	ValuePath []string `json:"value_path,omitempty"`
	Scale     float64  `json:"scale,omitempty"`
	Offset    float64  `json:"offset,omitempty"`
}

type RuleStateBindingAudit struct {
	binding                     RuleStateBinding
	BindingID                   string                    `json:"binding_id,omitempty"`
	ActorID                     string                    `json:"actor_id,omitempty"`
	TargetActorID               string                    `json:"target_actor_id,omitempty"`
	StateInputs                 []RuleStateBindingInput   `json:"state_inputs,omitempty"`
	BindingBonusTotal           float64                   `json:"binding_bonus_total,omitempty"`
	BindingResistanceTotal      float64                   `json:"binding_resistance_total,omitempty"`
	ManualBonusTotal            float64                   `json:"manual_bonus_total,omitempty"`
	BonusDetails                []TurnCheckBonus          `json:"bonus_details,omitempty"`
	NarrativeStateRefs          []RuleNarrativeStateRef   `json:"narrative_state_refs,omitempty"`
	ConfiguredStateChangeInputs []RuleComputedStateChange `json:"configured_state_change_inputs,omitempty"`
	ComputedStateChanges        []TurnStateChange         `json:"computed_state_changes,omitempty"`
	ManualStateChanges          []TurnStateChange         `json:"manual_state_changes,omitempty"`
	Warnings                    []RuleStateBindingWarning `json:"warnings,omitempty"`
}

type RuleStateBindingInput struct {
	Source        string   `json:"source,omitempty"`
	ActorID       string   `json:"actor_id,omitempty"`
	TemplateID    string   `json:"template_id,omitempty"`
	FieldID       string   `json:"field_id,omitempty"`
	ValuePath     []string `json:"value_path,omitempty"`
	RawValue      float64  `json:"raw_value"`
	ComputedValue float64  `json:"computed_value"`
	Effect        string   `json:"effect,omitempty"`
}

type RuleStateBindingWarning struct {
	ActorID string `json:"actor_id,omitempty"`
	FieldID string `json:"field_id,omitempty"`
	Reason  string `json:"reason"`
}

type RuleStateConsumption struct {
	Status          string                        `json:"status"`
	Mode            string                        `json:"mode,omitempty"`
	AppliedOps      []interactivestate.Op         `json:"applied_ops,omitempty"`
	AppliedActorOps []ActorStateOp                `json:"applied_actor_ops,omitempty"`
	Warnings        []RuleStateConsumptionWarning `json:"warnings,omitempty"`
}

type RuleStateConsumptionWarning struct {
	ActorID string `json:"actor_id,omitempty"`
	FieldID string `json:"field_id,omitempty"`
	Reason  string `json:"reason"`
}

func ruleEnumToken(raw, fallback string, allowed ...string) string {
	if token := normalizeTurnCheckEnumToken(raw); slices.Contains(allowed, token) {
		return token
	}
	return fallback
}

func bindingSourceTemplateID(b RuleStateBinding, source string) string {
	if source == "target" {
		return b.TargetTemplateID
	}
	return b.ActorTemplateID
}

func bindingSourceActorID(actorID, targetActorID, source string) string {
	if source == "target" {
		return targetActorID
	}
	return actorID
}

func forEachTRPGFieldRef(trpg *StoryDirectorTRPGSystem, fn func(b *RuleStateBinding, src string, fieldID *string, vp []string, numReq bool) error) error {
	for ci := range trpg.RuleTemplates {
		for bi := range trpg.RuleTemplates[ci].StateBindings {
			b := &trpg.RuleTemplates[ci].StateBindings[bi]
			for i := range b.Modifiers {
				if err := fn(b, b.Modifiers[i].Source, &b.Modifiers[i].FieldID, b.Modifiers[i].ValuePath, true); err != nil {
					return err
				}
			}
			for i := range b.NarrativeStateRefs {
				if b.NarrativeStateRefs[i].Source != "scene" {
					if err := fn(b, b.NarrativeStateRefs[i].Source, &b.NarrativeStateRefs[i].FieldID, nil, false); err != nil {
						return err
					}
				}
			}
			for gi := range b.OutcomeStateChanges {
				for chi := range b.OutcomeStateChanges[gi].StateChanges {
					ch := &b.OutcomeStateChanges[gi].StateChanges[chi]
					if err := fn(b, ch.Source, &ch.FieldID, nil, true); err != nil {
						return err
					}
					for ti := range ch.ChangeFormula.Terms {
						t := &ch.ChangeFormula.Terms[ti]
						if err := fn(b, t.Source, &t.FieldID, t.ValuePath, true); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	return nil
}

func normalizeRuleStateBindings(values []RuleStateBinding) []RuleStateBinding {
	if len(values) == 0 {
		return nil
	}
	out := make([]RuleStateBinding, 0, len(values))
	for i, b := range values {
		if b.ID = normalizeActorStateID(b.ID); b.ID == "" {
			b.ID = fmt.Sprintf("binding-%d", i+1)
		}
		b.Label, b.Trigger = strings.TrimSpace(firstNonEmptyString(b.Label, b.ID)), strings.TrimSpace(b.Trigger)
		b.ActorTemplateID, b.TargetTemplateID = normalizeActorStateID(b.ActorTemplateID), normalizeActorStateID(b.TargetTemplateID)
		var mods []RuleStateBindingModifier
		for _, m := range b.Modifiers {
			m.Source, m.FieldID, m.ValuePath = ruleEnumToken(m.Source, "", "actor", "target"), normalizeActorStateFieldName(m.FieldID), normalizeRuleStateValuePath(m.ValuePath)
			m.Effect, m.Rounding = ruleEnumToken(m.Effect, "", "advantage", "resistance"), ruleEnumToken(m.Rounding, "nearest", "none", "floor", "ceil", "nearest")
			if m.Scale == 0 {
				m.Scale = 1
			}
			if m.Min != nil && m.Max != nil && *m.Min > *m.Max {
				m.Min, m.Max = m.Max, m.Min
			}
			if m.Source != "" && m.FieldID != "" && m.Effect != "" {
				mods = append(mods, m)
			}
		}
		b.Modifiers, b.NarrativeStateRefs = mods, normalizeRuleNarrativeStateRefs(b.NarrativeStateRefs)
		var outcomes []RuleOutcomeStateChangeBinding
		for _, g := range b.OutcomeStateChanges {
			g.Outcome, g.StateChanges = ruleEnumToken(g.Outcome, "", "critical_success", "success", "failure", "critical_failure"), normalizeRuleComputedStateChanges(g.StateChanges)
			if g.Outcome != "" && len(g.StateChanges) > 0 {
				outcomes = append(outcomes, g)
			}
		}
		b.OutcomeStateChanges = outcomes
		out = append(out, b)
	}
	return out
}

func normalizeRuleNarrativeStateRefs(values []RuleNarrativeStateRef) (out []RuleNarrativeStateRef) {
	for _, r := range values {
		r.Source, r.FieldID = ruleEnumToken(r.Source, "", "actor", "target", "scene"), normalizeActorStateFieldName(r.FieldID)
		r.Usage, r.Guidance = ruleEnumToken(r.Usage, "outcome_design", "check_decision", "difficulty", "outcome_design", "prose"), strings.TrimSpace(r.Guidance)
		if r.Source != "" && (r.Source == "scene" || r.FieldID != "") {
			out = append(out, r)
		}
	}
	return out
}

func normalizeRuleComputedStateChanges(values []RuleComputedStateChange) (out []RuleComputedStateChange) {
	for _, c := range values {
		c.Source, c.FieldID, c.Reason = ruleEnumToken(c.Source, "", "actor", "target"), normalizeActorStateFieldName(c.FieldID), strings.TrimSpace(c.Reason)
		terms := make([]RuleStateFormulaTerm, 0, len(c.ChangeFormula.Terms))
		for _, t := range c.ChangeFormula.Terms {
			t.Source, t.FieldID, t.ValuePath = ruleEnumToken(t.Source, "", "actor", "target"), normalizeActorStateFieldName(t.FieldID), normalizeRuleStateValuePath(t.ValuePath)
			if t.Scale == 0 {
				t.Scale = 1
			}
			if t.Source != "" && t.FieldID != "" {
				terms = append(terms, t)
			}
		}
		c.ChangeFormula.Terms, c.ChangeFormula.Rounding = terms, ruleEnumToken(c.ChangeFormula.Rounding, "nearest", "none", "floor", "ceil", "nearest")
		if c.ChangeFormula.Min != nil && c.ChangeFormula.Max != nil && *c.ChangeFormula.Min > *c.ChangeFormula.Max {
			c.ChangeFormula.Min, c.ChangeFormula.Max = c.ChangeFormula.Max, c.ChangeFormula.Min
		}
		if c.Source != "" && c.FieldID != "" {
			out = append(out, c)
		}
	}
	return out
}

func resolveRuleStateFieldIDs(system StoryDirectorActorStateSystem, trpg StoryDirectorTRPGSystem) StoryDirectorTRPGSystem {
	system, trpg.RuleTemplates = normalizeActorStateSystem(system), normalizeRuleChecks(trpg.RuleTemplates)
	_ = forEachTRPGFieldRef(&trpg, func(b *RuleStateBinding, src string, fieldID *string, _ []string, _ bool) error {
		ref := normalizeActorStateFieldName(*fieldID)
		if field, ok := actorStateFieldByID(actorStateTemplateByID(system, bindingSourceTemplateID(*b, src)), ref); ok {
			*fieldID = actorStateFieldID(field)
		} else {
			*fieldID = ref
		}
		return nil
	})
	return trpg
}

func validateRuleStateBindings(values []RuleStateBinding) error {
	seen := map[string]bool{}
	for _, b := range values {
		if b.ID == "" || seen[b.ID] || b.ActorTemplateID == "" {
			return fmt.Errorf("state binding %q requires a unique id and actor_template_id", b.ID)
		}
		seen[b.ID] = true
		for _, m := range b.Modifiers {
			if (m.Source != "actor" && m.Source != "target") || (m.Effect != "advantage" && m.Effect != "resistance") || (m.Source == "target" && b.TargetTemplateID == "") {
				return fmt.Errorf("state binding %s has invalid modifier %s/%s", b.ID, m.Source, m.Effect)
			}
		}
		for _, g := range b.OutcomeStateChanges {
			if g.Outcome == "" || slices.ContainsFunc(g.StateChanges, func(c RuleComputedStateChange) bool { return c.Source == "target" && b.TargetTemplateID == "" }) {
				return fmt.Errorf("state binding %s has invalid outcome_state_changes", b.ID)
			}
		}
	}
	return nil
}

func normalizeRuleStateBindingAuditPointer(value *RuleStateBindingAudit) *RuleStateBindingAudit {
	if value == nil {
		return nil
	}
	next := *value
	next.BindingID, next.ActorID, next.TargetActorID = normalizeActorStateID(next.BindingID), normalizeStatePanelActorID(next.ActorID), normalizeStatePanelActorID(next.TargetActorID)
	next.NarrativeStateRefs = normalizeRuleNarrativeStateRefs(next.NarrativeStateRefs)
	next.ComputedStateChanges, next.ManualStateChanges = normalizeTurnStateChanges(next.ComputedStateChanges), normalizeTurnStateChanges(next.ManualStateChanges)
	next.ConfiguredStateChangeInputs, next.BonusDetails = normalizeRuleComputedStateChanges(next.ConfiguredStateChangeInputs), normalizeTurnCheckBonuses(next.BonusDetails)
	var inputs []RuleStateBindingInput
	for _, in := range next.StateInputs[:min(len(next.StateInputs), maxInteractiveListItems)] {
		in.Source, in.Effect = ruleEnumToken(in.Source, "", "actor", "target"), ruleEnumToken(in.Effect, "", "advantage", "resistance")
		in.ActorID, in.TemplateID, in.FieldID, in.ValuePath = normalizeStatePanelActorID(in.ActorID), normalizeActorStateID(in.TemplateID), normalizeActorStateFieldName(in.FieldID), normalizeRuleStateValuePath(in.ValuePath)
		if in.Source != "" || in.FieldID != "" {
			inputs = append(inputs, in)
		}
	}
	var warnings []RuleStateBindingWarning
	for _, w := range next.Warnings[:min(len(next.Warnings), maxInteractiveListItems)] {
		w.ActorID, w.FieldID, w.Reason = normalizeStatePanelActorID(w.ActorID), normalizeActorStateFieldName(w.FieldID), trimBytes(w.Reason, 512)
		if w.ActorID != "" || w.FieldID != "" || w.Reason != "" {
			warnings = append(warnings, w)
		}
	}
	next.StateInputs, next.Warnings = inputs, warnings
	return &next
}

func ruleChecksHaveStateBindings(checks []RuleCheck) bool {
	return slices.ContainsFunc(checks, func(c RuleCheck) bool { return len(normalizeRuleStateBindings(c.StateBindings)) > 0 })
}

func resolveRuleStateBinding(state map[string]any, director StoryDirector, req TurnCheckRequest) (*RuleStateBindingAudit, error) {
	bindingID := normalizeActorStateID(req.Rule.BindingID)
	if bindingID == "" {
		return nil, nil
	}
	director = normalizeStoryDirector(director)
	binding, ok := findRuleStateBinding(director.TRPGSystem.RuleTemplates, req.Rule.TemplateID, bindingID)
	if !ok {
		return nil, fmt.Errorf("prepare_interactive_turn rule.binding_id does not exist: %s", bindingID)
	}
	if actorStateEmpty(director.ActorState) {
		return nil, fmt.Errorf("prepare_interactive_turn rule.binding_id=%s requires an actor state system", bindingID)
	}
	actorID := normalizeStatePanelActorID(req.Rule.ActorID)
	actorTmpl, err := validateBindingActor(state, director.ActorState, actorID, binding.ActorTemplateID, "actor")
	if err != nil {
		return nil, err
	}
	targetActorID := ""
	if binding.TargetTemplateID != "" {
		targetActorID = normalizeStatePanelActorID(req.Rule.TargetActorID)
		if _, err := validateBindingActor(state, director.ActorState, targetActorID, binding.TargetTemplateID, "target_actor"); err != nil {
			return nil, err
		}
	}
	audit := &RuleStateBindingAudit{
		binding: binding, BindingID: binding.ID, ActorID: actorID, TargetActorID: targetActorID,
		NarrativeStateRefs: append([]RuleNarrativeStateRef(nil), binding.NarrativeStateRefs...),
	}
	for _, m := range binding.Modifiers {
		required, inActor := m.Required == nil || *m.Required, bindingSourceActorID(actorID, targetActorID, m.Source)
		rawVal, fieldTmpl, ok, err := readBindingNumber(state, director.ActorState, inActor, m.Source, m.FieldID, m.ValuePath)
		if err != nil || !ok {
			if required {
				if err == nil {
					err = fmt.Errorf("missing numeric value")
				}
				return nil, fmt.Errorf("prepare_interactive_turn rule.binding_id=%s modifier %s.%s: %w", bindingID, m.Source, m.FieldID, err)
			}
			reason := "optional modifier is missing numeric value"
			if err != nil {
				reason = err.Error()
			}
			audit.Warnings = append(audit.Warnings, RuleStateBindingWarning{ActorID: inActor, FieldID: m.FieldID, Reason: reason})
			continue
		}
		computed := roundAndClamp(rawVal*m.Scale+m.Offset, m.Rounding, m.Min, m.Max)
		audit.StateInputs = append(audit.StateInputs, RuleStateBindingInput{
			Source: m.Source, ActorID: inActor, TemplateID: firstNonEmptyString(fieldTmpl, actorTmpl),
			FieldID: m.FieldID, ValuePath: append([]string(nil), m.ValuePath...), RawValue: rawVal, ComputedValue: computed, Effect: m.Effect,
		})
		if m.Effect == "advantage" {
			audit.BindingBonusTotal += computed
			audit.BonusDetails = append(audit.BonusDetails, TurnCheckBonus{Kind: "state_binding", ActorID: inActor, FieldID: m.FieldID, Reason: fmt.Sprintf("%s: %s", firstNonEmptyString(binding.Label, binding.ID), m.FieldID), Value: computed})
		} else {
			audit.BindingResistanceTotal += computed
		}
	}
	return audit, nil
}

func findRuleStateBinding(checks []RuleCheck, templateID, bindingID string) (RuleStateBinding, bool) {
	templateID, bindingID = strings.TrimSpace(templateID), normalizeActorStateID(bindingID)
	for _, check := range normalizeRuleChecks(checks) {
		if templateID != "" && check.ID != templateID {
			continue
		}
		if idx := slices.IndexFunc(check.StateBindings, func(b RuleStateBinding) bool { return b.ID == bindingID }); idx >= 0 {
			return check.StateBindings[idx], true
		}
	}
	return RuleStateBinding{}, false
}

func computeBindingOutcomeStateChanges(state map[string]any, system StoryDirectorActorStateSystem, audit *RuleStateBindingAudit, outcome string) ([]TurnStateChange, []RuleStateBindingWarning, error) {
	if audit == nil || audit.binding.ID == "" {
		return nil, nil, nil
	}
	outcome = ruleEnumToken(outcome, "", "critical_success", "success", "failure", "critical_failure")
	var configured []RuleComputedStateChange
	for _, g := range audit.binding.OutcomeStateChanges {
		if g.Outcome == outcome {
			configured = append(configured, g.StateChanges...)
		}
	}
	if len(configured) == 0 {
		return nil, nil, nil
	}
	audit.ConfiguredStateChangeInputs = append([]RuleComputedStateChange(nil), configured...)
	changes := make([]TurnStateChange, 0, len(configured))
	for _, item := range configured {
		targetActor := bindingSourceActorID(audit.ActorID, audit.TargetActorID, item.Source)
		field, _, err := bindingNumberField(system, state, targetActor, item.FieldID)
		if err != nil || field.Type != "number" {
			return nil, nil, fmt.Errorf("prepare_interactive_turn rule.binding_id=%s outcome %s.%s must reference a numeric field", audit.BindingID, item.Source, item.FieldID)
		}
		total := item.ChangeFormula.Base
		for _, term := range item.ChangeFormula.Terms {
			v, _, ok, err := readBindingNumber(state, system, bindingSourceActorID(audit.ActorID, audit.TargetActorID, term.Source), term.Source, term.FieldID, term.ValuePath)
			if err != nil || !ok {
				return nil, nil, fmt.Errorf("prepare_interactive_turn rule.binding_id=%s outcome formula %s.%s missing numeric value", audit.BindingID, term.Source, term.FieldID)
			}
			total += v*term.Scale + term.Offset
		}
		changes = append(changes, TurnStateChange{
			ActorID: targetActor, FieldID: actorStateFieldID(field),
			Change: roundAndClamp(total, item.ChangeFormula.Rounding, item.ChangeFormula.Min, item.ChangeFormula.Max),
			Reason: firstNonEmptyString(item.Reason, fmt.Sprintf("state binding %s %s", audit.BindingID, outcome)),
		})
	}
	return normalizeTurnStateChanges(changes), nil, nil
}

func validateBindingActor(state map[string]any, system StoryDirectorActorStateSystem, actorID, wantTmpl, role string) (string, error) {
	if actorID == "" {
		return "", fmt.Errorf("prepare_interactive_turn rule.%s_id is required", role)
	}
	if actorIsArchived(state, actorID) {
		return "", fmt.Errorf("prepare_interactive_turn rule.%s_id is archived: %s", role, actorID)
	}
	tid, ok := actorTemplateIDFromStateOrSystem(state, system, actorID)
	if !ok || (wantTmpl != "" && tid != wantTmpl) || actorStateTemplateByID(system, tid).ID == "" {
		return "", fmt.Errorf("prepare_interactive_turn rule.%s_id template mismatch or missing: actor=%s got=%s want=%s", role, actorID, tid, wantTmpl)
	}
	return tid, nil
}

func readBindingNumber(state map[string]any, system StoryDirectorActorStateSystem, actorID, source, fieldPath string, valuePath []string) (float64, string, bool, error) {
	if actorID == "" {
		return 0, "", false, fmt.Errorf("missing %s actor", source)
	}
	field, tid, err := bindingNumberField(system, state, actorID, fieldPath)
	if err != nil {
		return 0, "", false, err
	}
	vp := normalizeRuleStateValuePath(valuePath)
	if (len(vp) == 0 && field.Type != "number") || (len(vp) > 0 && field.Type != "object") {
		return 0, tid, false, fmt.Errorf("field type mismatch for %s", fieldPath)
	}
	var legacyVal any
	if strings.TrimSpace(field.LegacyPath) != "" {
		legacyVal = getPath(state, actorStateFieldPath(actorID, field.LegacyPath))
	}
	for _, cand := range []any{actorStateFieldValue(state, actorID, actorStateFieldID(field)), legacyVal, field.Default} {
		raw, ok := cand, true
		for _, seg := range vp {
			rec, isMap := raw.(map[string]any)
			if !isMap {
				ok = false
				break
			}
			if raw, ok = rec[seg]; !ok {
				break
			}
		}
		if ok {
			if v, isNum := actorStateNumber(raw); isNum {
				return v, tid, true, nil
			}
		}
	}
	return 0, tid, false, nil
}

func bindingNumberField(system StoryDirectorActorStateSystem, state map[string]any, actorID, fieldPath string) (ActorStateField, string, error) {
	tid, ok := actorTemplateIDFromStateOrSystem(state, system, actorID)
	if !ok {
		return ActorStateField{}, "", fmt.Errorf("actor does not exist: %s", actorID)
	}
	field, ok := actorStateFieldByID(actorStateTemplateByID(system, tid), fieldPath)
	if !ok {
		return ActorStateField{}, tid, fmt.Errorf("field is not in state system: %s", fieldPath)
	}
	return field, tid, nil
}

func normalizeRuleStateValuePath(value []string) (out []string) {
	for _, seg := range value {
		if seg = normalizeActorStateFieldName(seg); seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

func roundAndClamp(v float64, rounding string, minV, maxV *float64) float64 {
	switch ruleEnumToken(rounding, "nearest", "none", "floor", "ceil", "nearest") {
	case "floor":
		v = math.Floor(v)
	case "ceil":
		v = math.Ceil(v)
	case "nearest":
		v = math.Round(v)
	}
	if minV != nil && v < *minV {
		v = *minV
	}
	if maxV != nil && v > *maxV {
		v = *maxV
	}
	return v
}

func mergeBindingStateChanges(configured, manual []TurnStateChange) []TurnStateChange {
	return normalizeTurnStateChanges(append(append([]TurnStateChange(nil), configured...), normalizeTurnStateChanges(manual)...))
}

func duplicateStateChangeWarnings(configured, manual []TurnStateChange) (warnings []RuleStateBindingWarning) {
	if len(configured) == 0 || len(manual) == 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, c := range normalizeTurnStateChanges(configured) {
		seen[c.ActorID+"\x00"+actorStateFieldNameKey(c.FieldID)] = true
	}
	for _, c := range normalizeTurnStateChanges(manual) {
		if seen[c.ActorID+"\x00"+actorStateFieldNameKey(c.FieldID)] {
			warnings = append(warnings, RuleStateBindingWarning{ActorID: c.ActorID, FieldID: c.FieldID, Reason: "binding and manual state_changes update the same field and will apply sequentially"})
		}
	}
	return warnings
}

func applyRuleStateConsumptionV2(state map[string]any, system StoryDirectorActorStateSystem, turnID string, resolution *RuleResolution, mode string) ([]interactivestate.Op, []ActorStateOp) {
	if resolution == nil {
		return nil, nil
	}
	mode, changes := normalizeRuleStateConsumptionMode(mode), normalizeTurnStateChanges(resolution.Result.StateChanges)
	if len(changes) == 0 {
		resolution.StateConsumption = &RuleStateConsumption{Status: "none", Mode: mode}
		return nil, nil
	}
	if mode == RuleStateConsumptionModeSuggestionsOnly {
		resolution.StateConsumption = &RuleStateConsumption{Status: "disabled", Mode: mode, Warnings: []RuleStateConsumptionWarning{{Reason: "Automatic rule-state consumption is disabled; reflect this outcome through narration and submitted state changes."}}}
		return nil, nil
	}
	system = normalizeActorStateSystem(system)
	var actorOps []ActorStateOp
	var warnings []RuleStateConsumptionWarning
	for _, ch := range changes {
		field, _, err := bindingNumberField(system, state, ch.ActorID, ch.FieldID)
		if err != nil || field.Type != "number" {
			reason := "field is not numeric"
			if err != nil {
				reason = err.Error()
			}
			warnings = append(warnings, RuleStateConsumptionWarning{ActorID: ch.ActorID, FieldID: ch.FieldID, Reason: reason})
			continue
		}
		cur, ok := actorStateNumber(actorStateFieldValue(state, ch.ActorID, actorStateFieldID(field)))
		if !ok {
			cur, _ = actorStateNumber(field.Default)
		}
		op := ActorStateOp{
			Op: "set", ActorID: ch.ActorID, FieldID: actorStateFieldID(field), Value: clampActorStateNumber(cur+ch.Change, field),
			Reason:       firstNonEmptyString(ch.Reason, resolution.Result.Result, resolution.Request.Cost, resolution.Request.Challenge),
			SourceTurnID: turnID, SourceKind: StateOpSourceRuleResolution, SourceID: resolution.ID,
		}
		actorOps = append(actorOps, op)
		applyActorStateOp(state, op)
	}
	for i, op := range actorOps {
		tid, _ := actorTemplateIDFromStateOrSystem(state, system, op.ActorID)
		field, _ := actorStateFieldByID(actorStateTemplateByID(system, tid), op.FieldID)
		if field.MaxField == "" {
			continue
		}
		v, _ := actorStateNumber(op.Value)
		minB := 0.0
		if field.Min != nil {
			minB = *field.Min
		}
		v = max(minB, v)
		if capV, ok := actorStateNumber(actorStateFieldValue(state, op.ActorID, field.MaxField)); ok {
			v = min(v, capV)
		}
		actorOps[i].Value = v
		applyActorStateOp(state, actorOps[i])
	}
	status := "applied"
	if len(actorOps) == 0 {
		status = "skipped"
	} else if len(warnings) > 0 {
		status = "partial"
	}
	resolution.StateConsumption = normalizeRuleStateConsumptionPointer(&RuleStateConsumption{Status: status, Mode: mode, AppliedActorOps: actorOps, Warnings: warnings})
	return nil, actorOps
}

func actorTemplateIDFromStateOrSystem(state map[string]any, system StoryDirectorActorStateSystem, actorID string) (string, bool) {
	if raw := getPath(state, actorStateActorPath(actorID, "template_id")); raw != nil {
		if v := normalizeActorStateID(fmt.Sprint(raw)); v != "" {
			return v, true
		}
	}
	norm := normalizeActorStateSystem(system)
	if i := actorStateInitialActorIndex(norm.InitialActors, actorID); i >= 0 && strings.TrimSpace(norm.InitialActors[i].TemplateID) != "" {
		return normalizeActorStateID(norm.InitialActors[i].TemplateID), true
	}
	return "", false
}

func removeRuleResolutionStateOps(ops []interactivestate.Op, id string) []interactivestate.Op {
	return slices.DeleteFunc(slices.Clone(ops), func(op interactivestate.Op) bool {
		return op.SourceKind == StateOpSourceRuleResolution && (id == "" || op.SourceID == id)
	})
}

func removeRuleResolutionActorOps(ops []ActorStateOp, id string) []ActorStateOp {
	return normalizeActorStateOps(slices.DeleteFunc(slices.Clone(ops), func(op ActorStateOp) bool {
		return op.SourceKind == StateOpSourceRuleResolution && (id == "" || op.SourceID == id)
	}))
}

func normalizeRuleStateConsumptionMode(mode string) string {
	switch strings.TrimSpace(mode) {
	case RuleStateConsumptionModeSuggestionsOnly, legacyRuleStateConsumptionModeDirectorOnly:
		return RuleStateConsumptionModeSuggestionsOnly
	default:
		return RuleStateConsumptionModeHybridAuto
	}
}

func normalizeRuleStateConsumptionPointer(value *RuleStateConsumption) *RuleStateConsumption {
	if value == nil {
		return nil
	}
	next := *value
	next.Status = ruleEnumToken(next.Status, "none", "none", "disabled", "applied", "partial", "skipped")
	next.Mode = normalizeRuleStateConsumptionMode(next.Mode)
	next.AppliedOps, next.AppliedActorOps = normalizeStateOps(next.AppliedOps), normalizeActorStateOps(next.AppliedActorOps)
	var warnings []RuleStateConsumptionWarning
	for _, w := range next.Warnings[:min(len(next.Warnings), maxInteractiveListItems)] {
		w.ActorID, w.FieldID, w.Reason = normalizeStatePanelActorID(w.ActorID), normalizeActorStateFieldName(w.FieldID), trimBytes(w.Reason, 1024)
		if w.ActorID != "" || w.FieldID != "" || w.Reason != "" {
			warnings = append(warnings, w)
		}
	}
	next.Warnings = warnings
	return &next
}
