package interactive

import (
	"context"
	interactivestate "denova/internal/interactive/state"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

const maxTurnStateUpdateValueBytes = maxInteractiveTextBytes

// TurnStateUpdateCompileOptions carries story-scoped validation context.
type TurnStateUpdateCompileOptions struct {
	SourceTurnID             string
	RuleResolution           *RuleResolution
	RuleStateConsumptionMode string
}

// CompiledTurnStateUpdates contains canonical audit updates and deterministic
// reducer operations. Reducer operations remain the replay source of truth.
type CompiledTurnStateUpdates struct {
	Updates  []interactivestate.Update
	Ops      []interactivestate.Op
	ActorOps []ActorStateOp
}

// StateUpdateValidationError identifies one invalid state change directly in English.
type StateUpdateValidationError struct {
	Index          int
	Code           string
	Path           string
	DiagnosticPath string
	Expected       string
	Actual         string
	Cause          error
}

func (e *StateUpdateValidationError) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return e.Code
}

// StateUpdateValidationErrors groups independent errors collected in one pass.
type StateUpdateValidationErrors struct{ Items []*StateUpdateValidationError }

func (e *StateUpdateValidationErrors) Error() string {
	if e == nil || len(e.Items) == 0 {
		return ""
	}
	return e.Items[0].Error()
}

func (e *StateUpdateValidationErrors) Unwrap() []error {
	if e == nil {
		return nil
	}
	out := make([]error, 0, len(e.Items))
	for _, item := range e.Items {
		if item != nil {
			out = append(out, item)
		}
	}
	return out
}

// CompileTurnStateUpdates compiles persisted or legacy interactivestate.Update
// inputs by translating them into TurnStateChangeInput and running the single-pass compiler.
func CompileTurnStateUpdates(system StoryDirectorActorStateSystem, currentState map[string]any, updates []interactivestate.Update, options TurnStateUpdateCompileOptions) (CompiledTurnStateUpdates, error) {
	changes, convErrs := stateChangesFromLegacyUpdates(updates)
	if len(convErrs) > 0 {
		return CompiledTurnStateUpdates{}, &StateUpdateValidationErrors{Items: convErrs}
	}
	compiled, errs := compileTurnStateChanges(system, currentState, changes, options)
	if len(errs) > 0 {
		return CompiledTurnStateUpdates{}, &StateUpdateValidationErrors{Items: errs}
	}
	return compiled, nil
}

// compileTurnStateChanges compiles []TurnStateChangeInput directly into
// ActorStateOp/Op in a single pass, collecting all independent English validation
// errors without re-running compilation or roundtripping through JSON Pointers.
func compileTurnStateChanges(system StoryDirectorActorStateSystem, currentState map[string]any, changes []TurnStateChangeInput, options TurnStateUpdateCompileOptions) (CompiledTurnStateUpdates, []*StateUpdateValidationError) {
	system = normalizeActorStateSystem(system)
	workingState := cloneActorStateRoot(currentState)
	compiled := CompiledTurnStateUpdates{Updates: []interactivestate.Update{}, Ops: []interactivestate.Op{}, ActorOps: []ActorStateOp{}}

	intents, lifecycleErrs := planActorLifecycleChanges(system, currentState, changes)
	errs := make([]*StateUpdateValidationError, 0, len(lifecycleErrs))
	failedIndex := map[int]bool{}
	var failedPaths [][]string
	addErr := func(e *StateUpdateValidationError, pathSegs []string) {
		errs = append(errs, e)
		failedIndex[e.Index] = true
		if len(pathSegs) > 0 {
			failedPaths = append(failedPaths, pathSegs)
		}
	}
	for _, le := range lifecycleErrs {
		var segs []string
		if le.Index >= 0 && le.Index < len(changes) {
			segs = changePathSegments(changes[le.Index])
		}
		addErr(le, segs)
	}

	var canonicalPaths [][]string
	for idx, ch := range changes {
		if len(errs) > maxTurnSubmissionDiagnostics {
			break
		}
		if failedIndex[idx] {
			continue
		}
		segs := changePathSegments(ch)
		if len(segs) > 0 && interactivestate.OverlappingPath(failedPaths, segs) != "" {
			continue
		}
		ch.Op = strings.ToLower(strings.TrimSpace(ch.Op))
		ch.ActorID = strings.TrimSpace(ch.ActorID)
		if ch.ActorID == "" || normalizeStatePanelActorID(ch.ActorID) != ch.ActorID {
			addErr(stateUpdateErr(idx, "invalid_actor_id", "", "normalized actor_id", ch.ActorID, "actor_id must be a normalized state-panel Actor ID."), segs)
			continue
		}

		switch ch.Op {
		case interactivestate.Archive, interactivestate.Restore:
			intent, ok := intents[ch.ActorID]
			if !ok {
				continue
			}
			canonical := []string{actorArchiveRoot, ch.ActorID}
			if conflict := interactivestate.OverlappingPath(canonicalPaths, canonical); conflict != "" {
				addErr(stateUpdateErr(idx, "overlapping_state_path", "", "one lifecycle operation per Actor", conflict, "State changes in one atomic module must not duplicate or overlap."), canonical)
				continue
			}
			op := interactivestate.Op{
				Op: "unset", Path: actorArchiveStatePath(ch.ActorID), Reason: intent.Reason,
				SourceTurnID: options.SourceTurnID, SourceKind: interactivestate.SourceTurnResult,
			}
			if ch.Op == interactivestate.Archive {
				op.Op = "set"
				op.Value = map[string]any{"reason": intent.Reason, "source_turn_id": options.SourceTurnID}
			}
			applyStateOp(workingState, op)
			canonicalPaths = append(canonicalPaths, canonical)
			compiled.Updates = append(compiled.Updates, interactivestate.Update{Op: ch.Op, Path: interactivestate.FormatPath([]string{ch.ActorID}), Value: map[string]any{"reason": intent.Reason}})
			compiled.Ops = append(compiled.Ops, op)

		case interactivestate.Create:
			canonical := []string{ch.ActorID}
			if conflict := interactivestate.OverlappingPath(canonicalPaths, canonical); conflict != "" {
				addErr(stateUpdateErr(idx, "overlapping_state_path", "", "non-overlapping paths", conflict, "State changes in one atomic module must not duplicate or overlap."), canonical)
				continue
			}
			if err := validateStateUpdateValueSize(ch.InitialState); err != nil {
				addErr(stateUpdateErr(idx, "state_value_too_large", "", fmt.Sprintf("at most %d JSON bytes", maxTurnStateUpdateValueBytes), "object", "The state change value exceeds the bounded payload limit."), canonical)
				continue
			}
			stableActorID := ch.ActorID == DefaultStoryContextActorID || ch.ActorID == DefaultWorldEntitiesActorID || actorStateInitialActorIndex(system.InitialActors, ch.ActorID) >= 0
			actorName := strings.TrimSpace(ch.Name)
			if !stableActorID && (actorName == "" || normalizeStatePanelActorID(actorName) != ch.ActorID) {
				addErr(stateUpdateErr(idx, "actor_name_id_mismatch", "", "actor_id identical to name", actorName, "A new Actor without a reserved or configured ID must use its story-language name as both actor_id and name."), canonical)
				continue
			}
			if !stableActorID {
				actorName = ch.ActorID
			}
			templateID := normalizeActorStateID(ch.TemplateID)
			tmpl := actorStateTemplateByID(system, templateID)
			if tmpl.ID == "" {
				addErr(stateUpdateErr(idx, "actor_create_invalid", "", "valid template_id from handbook", ch.TemplateID, fmt.Sprintf("State template does not exist: %s", ch.TemplateID)), canonical)
				continue
			}
			initState := normalizeActorStateValuesLossless(ch.ActorID, tmpl, ch.InitialState)
			if fieldErrs := validateNewActorInitialState(idx, tmpl, initState); len(fieldErrs) > 0 {
				for _, fe := range fieldErrs {
					addErr(fe, canonical)
				}
				continue
			}
			ops, actorOps, normalizedState, err := buildNewActorStateOps(tmpl, ch.ActorID, actorName, strings.TrimSpace(ch.Role), strings.TrimSpace(ch.Description), initState, "", options.SourceTurnID)
			if err != nil {
				addErr(stateUpdateErr(idx, "actor_create_invalid", "", "valid template and state", "object", err.Error()), canonical)
				continue
			}
			if traitRes, err := rollActorTraits(system, ActorTraitRollRequest{ActorID: ch.ActorID, TemplateID: tmpl.ID}, "actor_create", options.SourceTurnID); err != nil {
				addErr(stateUpdateErr(idx, "actor_create_invalid", "", "valid traits", "object", err.Error()), canonical)
				continue
			} else if len(traitRes.Traits) > 0 {
				ops = append(ops, interactivestate.Op{Op: "set", Path: actorStateActorPath(ch.ActorID, "traits"), Value: traitRes.Traits, SourceTurnID: options.SourceTurnID})
			}
			applyOpsToState(workingState, ops, actorOps)
			canonicalPaths = append(canonicalPaths, canonical)
			auditVal := map[string]any{"template_id": tmpl.ID}
			for k, v := range map[string]string{"name": actorName, "role": strings.TrimSpace(ch.Role), "description": strings.TrimSpace(ch.Description)} {
				if v != "" {
					auditVal[k] = v
				}
			}
			if len(normalizedState) > 0 {
				auditVal["state"] = normalizedState
			}
			compiled.Updates = append(compiled.Updates, interactivestate.Update{Op: interactivestate.Create, Path: interactivestate.FormatPath(canonical), Value: auditVal})
			compiled.Ops = append(compiled.Ops, ops...)
			compiled.ActorOps = append(compiled.ActorOps, actorOps...)

		case interactivestate.Replace, interactivestate.Delta:
			if ch.FieldID == "" {
				addErr(stateUpdateErr(idx, "missing_state_field", "", "field_id", "", "replace and delta require field_id."), segs)
				continue
			}
			if ch.Value == nil {
				addErr(stateUpdateErr(idx, "invalid_state_update", "", "non-null value", "null", "replace and delta require a non-null value."), segs)
				continue
			}
			if ch.Op == interactivestate.Delta {
				if converted, changed := normalizeLosslessFieldValue(ActorStateField{Type: "number"}, ch.Value); changed {
					ch.Value = converted
					slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-turn-submission] normalized lossless delta actor_id=%q field_id=%q from=string to=number", ch.ActorID, ch.FieldID))
				}
				if _, ok := actorStateNumber(ch.Value); !ok {
					addErr(stateUpdateErr(idx, "invalid_state_update", "", "finite number", stateUpdateActual(ch.Value), "delta value must be a finite number."), segs)
					continue
				}
			}
			if err := validateStateUpdateValueSize(ch.Value); err != nil {
				addErr(stateUpdateErr(idx, "state_value_too_large", "", fmt.Sprintf("at most %d JSON bytes", maxTurnStateUpdateValueBytes), stateUpdateActual(ch.Value), "The state change value exceeds the bounded payload limit."), segs)
				continue
			}
			templateID, found := actorTemplateIDFromStateOrSystem(workingState, system, ch.ActorID)
			if !found {
				addErr(stateUpdateErr(idx, "actor_not_found", "", "existing actor_id", ch.ActorID, "The referenced Actor ID does not exist in the current state."), segs)
				continue
			}
			tmpl := actorStateTemplateByID(system, templateID)
			field, found := actorStateFieldByID(tmpl, ch.FieldID)
			if !found {
				addErr(stateUpdateErr(idx, "state_field_not_found", "", strings.Join(turnSubmissionAllowedFields(tmpl), ", "), ch.FieldID, "The state field does not exist in the Actor's frozen schema."), segs)
				continue
			}
			fieldID := actorStateFieldID(field)
			canonical := append([]string{ch.ActorID, fieldID}, ch.Subpath...)
			if conflict := interactivestate.OverlappingPath(canonicalPaths, canonical); conflict != "" {
				addErr(stateUpdateErr(idx, "overlapping_state_path", "", "non-overlapping paths", conflict, "State changes in one atomic module must not duplicate or overlap."), canonical)
				continue
			}
			if stateUpdateConflictsWithRuleResolution(options, ch.ActorID, fieldID) {
				addErr(stateUpdateErr(idx, "duplicate_rule_state_update", "", "a field not consumed by RuleResolution", fieldID, "RuleResolution already consumes this field in the current turn."), canonical)
				continue
			}
			if len(ch.Subpath) == 0 && ch.Op == interactivestate.Replace {
				if converted, changed := normalizeLosslessFieldValue(field, ch.Value); changed {
					slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-turn-submission] normalized lossless field value actor_id=%q field_id=%q from=string to=%s", ch.ActorID, fieldID, field.Type))
					ch.Value = converted
				}
			}
			currentVal := actorStateFieldValue(workingState, ch.ActorID, fieldID)
			nextVal, auditVal, err := applyFieldChange(field, currentVal, ch.Subpath, ch.Op, ch.Value)
			if err != nil {
				code, expected, actual := "state_value_invalid", field.Type, stateUpdateActual(ch.Value)
				msg := err.Error()
				if ch.Op == interactivestate.Delta {
					code, expected = "delta_target_not_number", "existing number"
					leafVal := currentVal
					if len(ch.Subpath) > 0 {
						if obj, ok := currentVal.(map[string]any); ok {
							leafVal, _ = interactivestate.NestedValue(obj, ch.Subpath)
						}
					}
					actual = stateUpdateActual(leafVal)
					msg = "delta requires an existing numeric target and never treats a missing value as zero."
				} else if len(ch.Subpath) > 0 {
					expected, actual = "value inside object field", stateUpdateActual(currentVal)
				} else if isNativeJSONFieldType(field.Type) {
					msg = fmt.Sprintf("Expected JSON %s but received %s. Use native JSON values such as 0, false, {}, or [] instead of quoted encodings.", field.Type, actual)
				}
				addErr(stateUpdateErr(idx, code, "", expected, actual, msg), canonical)
				continue
			}
			if reflect.DeepEqual(currentVal, nextVal) {
				continue
			}
			var ops []interactivestate.Op
			var actorOps []ActorStateOp
			if getPath(workingState, actorStateRoot+"."+ch.ActorID) == nil {
				// Materialize configured InitialActor lazily on first write.
				var name, role, desc string
				for _, ia := range system.InitialActors {
					if ia.ID == ch.ActorID {
						name, role, desc = ia.Name, ia.Role, ia.Description
						break
					}
				}
				var buildErr error
				ops, actorOps, _, buildErr = buildNewActorStateOps(tmpl, ch.ActorID, name, role, desc, map[string]any{fieldID: nextVal}, "", options.SourceTurnID)
				if buildErr != nil {
					addErr(stateUpdateErr(idx, "actor_state_invalid", "", field.Type, stateUpdateActual(nextVal), buildErr.Error()), canonical)
					continue
				}
				if traitRes, err := rollActorTraits(system, ActorTraitRollRequest{ActorID: ch.ActorID, TemplateID: tmpl.ID}, "actor_create", options.SourceTurnID); err == nil && len(traitRes.Traits) > 0 {
					ops = append(ops, interactivestate.Op{Op: "set", Path: actorStateActorPath(ch.ActorID, "traits"), Value: traitRes.Traits, SourceTurnID: options.SourceTurnID})
				}
			} else {
				actorOps = []ActorStateOp{{Op: "set", ActorID: ch.ActorID, FieldID: fieldID, Value: nextVal, SourceTurnID: options.SourceTurnID}}
			}
			applyOpsToState(workingState, ops, actorOps)
			canonicalPaths = append(canonicalPaths, canonical)
			compiled.Updates = append(compiled.Updates, interactivestate.Update{Op: ch.Op, Path: interactivestate.FormatPath(canonical), Value: auditVal})
			compiled.Ops = append(compiled.Ops, ops...)
			compiled.ActorOps = append(compiled.ActorOps, actorOps...)

		default:
			addErr(stateUpdateErr(idx, "invalid_state_update", "", "replace, delta, create, archive, or restore", ch.Op, "op must be replace, delta, create, archive, or restore."), segs)
		}
	}

	if len(errs) > 0 {
		return CompiledTurnStateUpdates{}, errs
	}
	for _, intent := range sortedActorLifecycleIntents(intents, interactivestate.Archive) {
		ops, actorOps := compileActorArchivePresenceCleanup(system, workingState, intent, options.SourceTurnID)
		compiled.Ops = append(compiled.Ops, ops...)
		compiled.ActorOps = append(compiled.ActorOps, actorOps...)
	}
	if options.RuleResolution != nil && actorStateHasResources(system) {
		res := *options.RuleResolution
		applyRuleStateConsumptionV2(workingState, system, options.SourceTurnID, &res, options.RuleStateConsumptionMode)
	}
	if err := validateActorResources(system, workingState); err != nil {
		return CompiledTurnStateUpdates{}, []*StateUpdateValidationError{
			stateUpdateErr(max(0, len(changes)-1), "resource_bounds_invalid", "", "initialized numeric resource values within their final capacity", err.Error(), err.Error()),
		}
	}
	compiled.Ops = normalizeStateOpsUnbounded(compiled.Ops)
	compiled.ActorOps = normalizeActorStateOps(compiled.ActorOps)
	return compiled, nil
}

func planActorLifecycleChanges(system StoryDirectorActorStateSystem, currentState map[string]any, changes []TurnStateChangeInput) (map[string]actorLifecycleIntent, []*StateUpdateValidationError) {
	intents := map[string]actorLifecycleIntent{}
	createdInBatch := map[string]bool{}
	var errs []*StateUpdateValidationError
	for idx, ch := range changes {
		op := strings.ToLower(strings.TrimSpace(ch.Op))
		actorID := strings.TrimSpace(ch.ActorID)
		if actorID == "" {
			continue
		}
		if op == interactivestate.Create {
			if actorRecordExists(currentState, actorID) {
				msg := "The Actor already exists. Restore an archived Actor instead of creating it again."
				errs = append(errs, stateUpdateErr(idx, "actor_already_exists", "", "new actor_id", actorID, msg))
				continue
			}
			createdInBatch[actorID] = true
			continue
		}
		if op != interactivestate.Archive && op != interactivestate.Restore {
			continue
		}
		if normalizeStatePanelActorID(actorID) != actorID {
			errs = append(errs, stateUpdateErr(idx, "invalid_actor_id", "", "normalized actor_id", actorID, "actor_id must be a normalized state-panel Actor ID."))
			continue
		}
		if actorArchiveProtected(actorID) {
			errs = append(errs, stateUpdateErr(idx, "protected_actor_archive", "", "non-system actor_id", actorID, "System Actors story, protagonist, and world cannot be archived or restored."))
			continue
		}
		if prev, dup := intents[actorID]; dup {
			errs = append(errs, stateUpdateErr(idx, "duplicate_actor_lifecycle", "", "one lifecycle operation per Actor", prev.Op, "Each Actor may have only one compatible archive or restore operation in an atomic state_changes module."))
			continue
		}
		reason := strings.TrimSpace(ch.Reason)
		if reason == "" || len([]byte(reason)) > maxActorArchiveReasonBytes {
			errs = append(errs, stateUpdateErr(idx, "invalid_actor_lifecycle_reason", "", "non-empty reason", stateUpdateActual(reason), "archive and restore require only an existing actor_id and a non-empty reason."))
			continue
		}
		intents[actorID] = actorLifecycleIntent{Index: idx, ActorID: actorID, Op: op, Reason: reason}
	}
	for actorID, intent := range intents {
		exists := actorRecordExists(currentState, actorID)
		if !exists {
			_, exists = actorTemplateIDFromStateOrSystem(currentState, system, actorID)
		}
		archived := actorIsArchived(currentState, actorID)
		switch intent.Op {
		case interactivestate.Archive:
			if archived {
				errs = append(errs, stateUpdateErr(intent.Index, "actor_already_archived", "", "active actor_id", actorID, "The Actor is already archived."))
			} else if !exists && !createdInBatch[actorID] {
				errs = append(errs, stateUpdateErr(intent.Index, "actor_not_found", "", "existing actor_id", actorID, "The referenced Actor ID does not exist in the current state."))
			}
		case interactivestate.Restore:
			if createdInBatch[actorID] && !exists {
				errs = append(errs, stateUpdateErr(intent.Index, "actor_lifecycle_conflict", "", "create or restore, not both", actorID, "Each Actor may have only one compatible archive or restore operation in an atomic state_changes module."))
			} else if !exists {
				errs = append(errs, stateUpdateErr(intent.Index, "actor_not_found", "", "existing actor_id", actorID, "The referenced Actor ID does not exist in the current state."))
			} else if !archived {
				errs = append(errs, stateUpdateErr(intent.Index, "actor_not_archived", "", "archived actor_id", actorID, "The Actor is active and does not need to be restored."))
			}
		}
	}
	for idx, ch := range changes {
		op := strings.ToLower(strings.TrimSpace(ch.Op))
		if op == interactivestate.Archive || op == interactivestate.Restore || op == interactivestate.Create {
			continue
		}
		actorID := strings.TrimSpace(ch.ActorID)
		if actorID != "" && actorIsArchived(currentState, actorID) && intents[actorID].Op != interactivestate.Restore {
			errs = append(errs, stateUpdateErr(idx, "actor_archived", "", "active actor_id or restore in the same module", actorID, "The referenced Actor is archived and read-only until the same atomic state_changes module explicitly restores it."))
		}
	}
	return intents, errs
}

// repairFoundationalActorTargets repairs one unambiguous error directly on
// TurnStateChangeInput: a field owned exclusively by protagonist/story/world
// was attached to another existing Actor.
func repairFoundationalActorTargets(system StoryDirectorActorStateSystem, currentState map[string]any, changes []TurnStateChangeInput) []TurnStateChangeInput {
	if len(changes) == 0 {
		return changes
	}
	system = normalizeActorStateSystem(system)
	created := map[string]bool{}
	for _, ch := range changes {
		if strings.ToLower(strings.TrimSpace(ch.Op)) == interactivestate.Create && strings.TrimSpace(ch.ActorID) != "" {
			created[strings.TrimSpace(ch.ActorID)] = true
		}
	}
	actorIDs := turnSubmissionExistingActorIDs(system, currentState)
	out := append([]TurnStateChangeInput(nil), changes...)
	for i, ch := range out {
		op := strings.ToLower(strings.TrimSpace(ch.Op))
		if (op != interactivestate.Replace && op != interactivestate.Delta) || ch.ActorID == "" || ch.FieldID == "" || created[ch.ActorID] {
			continue
		}
		srcTmpl, ok := actorTemplateIDFromStateOrSystem(currentState, system, ch.ActorID)
		if !ok {
			continue
		}
		if _, found := actorStateFieldByID(actorStateTemplateByID(system, srcTmpl), ch.FieldID); found {
			continue
		}
		var matches []string
		for _, aid := range actorIDs {
			if aid == ch.ActorID || created[aid] {
				continue
			}
			if tid, ok := actorTemplateIDFromStateOrSystem(currentState, system, aid); ok {
				if _, found := actorStateFieldByID(actorStateTemplateByID(system, tid), ch.FieldID); found {
					matches = append(matches, aid)
				}
			}
		}
		if len(matches) == 1 && (matches[0] == DefaultActorID || matches[0] == DefaultStoryContextActorID || matches[0] == DefaultWorldEntitiesActorID) {
			slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-turn-submission] repaired unambiguous foundational Actor target from=%q to=%q field_id=%q", ch.ActorID, matches[0], ch.FieldID))
			out[i].ActorID = matches[0]
		}
	}
	return out
}

func storyContextSubmissionDiagnostic(system StoryDirectorActorStateSystem, currentState map[string]any, changes []TurnStateChangeInput) *TurnSubmissionDiagnostic {
	tmpl := actorStateTemplateByID(system, ActorStateStoryContextTemplateID)
	if len(tmpl.Fields) == 0 {
		return nil
	}
	values := map[string]any{}
	created := false
	for _, ch := range changes {
		if ch.ActorID != DefaultStoryContextActorID {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(ch.Op)) {
		case interactivestate.Create:
			if normalizeActorStateID(ch.TemplateID) == ActorStateStoryContextTemplateID {
				created = true
				for k, v := range ch.InitialState {
					values[actorStateFieldNameKey(k)] = v
				}
			}
		case interactivestate.Replace:
			if len(ch.Subpath) == 0 && ch.FieldID != "" {
				values[actorStateFieldNameKey(ch.FieldID)] = ch.Value
			}
		}
	}
	tid, hasStory := actorTemplateIDFromStateOrSystem(currentState, system, DefaultStoryContextActorID)
	if !created && (!hasStory || tid != ActorStateStoryContextTemplateID) {
		return nil
	}
	missingDiag := func(field, reason string) *TurnSubmissionDiagnostic {
		return newTurnSubmissionDiagnostic(
			TurnSubmissionModuleStateChanges, nil, TurnSubmissionDiagnosticStoryContextRequired,
			interactivestate.FormatPath([]string{DefaultStoryContextActorID, field}),
			fmt.Sprintf("a non-empty %s value on the story Actor", field), "missing",
			reason+" Use create.initial_state when creating story, or replace the field on an existing story Actor. Do not clear unchanged fields.",
		)
	}
	if _, ok := actorStateFieldByID(tmpl, storyContextCurrentEventField); ok && !hasConcreteActorStateValue(values[actorStateFieldNameKey(storyContextCurrentEventField)]) {
		return missingDiag(storyContextCurrentEventField, "This turn's state_changes is missing a non-empty story/当前事件 value.")
	}
	if _, ok := actorStateFieldByID(tmpl, storyContextCurrentLocationField); !ok {
		return nil
	}
	loc, _ := actorStateFieldValue(currentState, DefaultStoryContextActorID, storyContextCurrentLocationField).(string)
	if strings.TrimSpace(loc) == "" && !hasConcreteActorStateValue(values[actorStateFieldNameKey(storyContextCurrentLocationField)]) {
		return missingDiag(storyContextCurrentLocationField, "Story state has not been initialized, so state_changes must provide a non-empty story/当前详细地点 value.")
	}
	return nil
}

func stateChangesFromLegacyUpdates(updates []interactivestate.Update) ([]TurnStateChangeInput, []*StateUpdateValidationError) {
	updates = interactivestate.NormalizeUpdates(updates)
	out := make([]TurnStateChangeInput, 0, len(updates))
	var errs []*StateUpdateValidationError
	for i, u := range updates {
		if u.Op == interactivestate.Delta {
			if converted, changed := normalizeLosslessFieldValue(ActorStateField{Type: "number"}, u.Value); changed {
				u.Value = converted
			}
		}
		if err := interactivestate.ValidateUpdate(u); err != nil {
			errs = append(errs, stateUpdateErr(i, "invalid_state_update", "", "replace, delta, create, archive, or restore with a non-null value", stateUpdateActual(u.Value), err.Error()))
			continue
		}
		segs, err := interactivestate.ParsePath(u.Path)
		if err != nil {
			errs = append(errs, stateUpdateErr(i, "invalid_state_path", "", "schema-bound JSON Pointer", u.Path, err.Error()))
			continue
		}
		ch := TurnStateChangeInput{Op: u.Op, ActorID: segs[0]}
		switch u.Op {
		case interactivestate.Replace, interactivestate.Delta:
			if len(segs) < 2 {
				errs = append(errs, stateUpdateErr(i, "missing_state_field", "", "/<actor_id>/<field_id>", u.Path, "replace and delta require a state field."))
				continue
			}
			ch.FieldID, ch.Subpath, ch.Value = segs[1], segs[2:], u.Value
		case interactivestate.Create:
			if len(segs) != 1 {
				errs = append(errs, stateUpdateErr(i, "invalid_create_path", "", "/<actor_id>", u.Path, "create targets an Actor root path only."))
				continue
			}
			obj, ok := u.Value.(map[string]any)
			if !ok {
				errs = append(errs, stateUpdateErr(i, "invalid_actor_create", "", "actor create object", stateUpdateActual(u.Value), "create value must be an object."))
				continue
			}
			if err := populateCreateFromMap(&ch, obj); err != nil {
				errs = append(errs, stateUpdateErr(i, "invalid_actor_create", "", "actor create object", stateUpdateActual(u.Value), err.Error()))
				continue
			}
		case interactivestate.Archive, interactivestate.Restore:
			if len(segs) != 1 {
				errs = append(errs, stateUpdateErr(i, "invalid_actor_lifecycle_path", "", "/<actor_id>", u.Path, "archive and restore target an Actor root path only."))
				continue
			}
			obj, ok := u.Value.(map[string]any)
			if !ok {
				errs = append(errs, stateUpdateErr(i, "invalid_actor_lifecycle_reason", "", "non-empty reason", stateUpdateActual(u.Value), "archive/restore value must be an object with reason."))
				continue
			}
			badKey := ""
			for k := range obj {
				if k != "reason" {
					badKey = k
					break
				}
			}
			reason, rOK := obj["reason"].(string)
			if badKey != "" || !rOK || strings.TrimSpace(reason) == "" || len([]byte(strings.TrimSpace(reason))) > maxActorArchiveReasonBytes {
				errs = append(errs, stateUpdateErr(i, "invalid_actor_lifecycle_reason", "", "non-empty reason", stateUpdateActual(u.Value), "archive and restore require only an existing actor_id and a non-empty reason."))
				continue
			}
			ch.Reason = strings.TrimSpace(reason)
		}
		out = append(out, ch)
	}
	return out, errs
}

func populateCreateFromMap(ch *TurnStateChangeInput, obj map[string]any) error {
	dsts := map[string]*string{"template_id": &ch.TemplateID, "name": &ch.Name, "role": &ch.Role, "description": &ch.Description}
	for k, v := range obj {
		if dst, ok := dsts[k]; ok {
			s, ok := v.(string)
			if !ok {
				return fmt.Errorf("create.%s must be a string", k)
			}
			*dst = strings.TrimSpace(s)
		} else if k == "state" {
			m, ok := v.(map[string]any)
			if !ok {
				return errors.New("create.state must be an object")
			}
			ch.InitialState = m
		} else {
			return fmt.Errorf("create contains unknown field: %s", k)
		}
	}
	return nil
}

func validateNewActorInitialState(index int, tmpl ActorStateTemplate, state map[string]any) []*StateUpdateValidationError {
	if len(state) == 0 || tmpl.ID == "" {
		return nil
	}
	fields := actorStateFieldsByReference(tmpl)
	keys := make([]string, 0, len(state))
	for k := range state {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var errs []*StateUpdateValidationError
	for _, k := range keys {
		if len(errs) > maxTurnSubmissionDiagnostics {
			break
		}
		v := state[k]
		if v == nil {
			continue
		}
		diagPath := interactivestate.FormatPath([]string{"initial_state", k})
		field, ok := fields[actorStateFieldNameKey(k)]
		if !ok {
			errs = append(errs, stateUpdateErr(index, "actor_create_invalid", diagPath, strings.Join(turnSubmissionAllowedFields(tmpl), ", "), k, "The state field does not exist in the Actor's frozen schema."))
			continue
		}
		if _, err := normalizeActorStateValue(field, v); err != nil {
			actual := stateUpdateActual(v)
			msg := err.Error()
			if isNativeJSONFieldType(field.Type) {
				msg = fmt.Sprintf("Expected JSON %s but received %s. Use native JSON values such as 0, false, {}, or [] instead of quoted encodings.", field.Type, actual)
			}
			errs = append(errs, stateUpdateErr(index, "actor_create_invalid", diagPath, field.Type, actual, msg))
		}
	}
	return errs
}

func applyFieldChange(field ActorStateField, current any, subpath []string, op string, val any) (any, any, error) {
	if len(subpath) == 0 {
		if op == interactivestate.Replace {
			next, err := normalizeActorStateValue(field, val)
			return next, next, err
		}
		if field.Type != "number" {
			return nil, nil, errors.New("delta requires a number field")
		}
		cur, ok := actorStateNumber(current)
		if !ok {
			return nil, nil, errors.New("delta requires an existing numeric value")
		}
		delta, _ := actorStateNumber(val)
		next, err := normalizeActorStateValue(field, cur+delta)
		return next, delta, err
	}
	if field.Type != "object" {
		return nil, nil, errors.New("subpath updates are only allowed on object fields")
	}
	root, ok := interactivestate.CloneObject(current)
	if !ok {
		if current != nil {
			return nil, nil, errors.New("target object field has an invalid value")
		}
		root = map[string]any{}
	}
	if op == interactivestate.Replace {
		if err := interactivestate.SetNestedValue(root, subpath, val, false); err != nil {
			return nil, nil, err
		}
		return root, val, nil
	}
	leaf, found := interactivestate.NestedValue(root, subpath)
	if !found {
		return nil, nil, errors.New("delta target leaf does not exist")
	}
	cur, ok := actorStateNumber(leaf)
	if !ok {
		return nil, nil, errors.New("delta target leaf must be an existing number")
	}
	delta, _ := actorStateNumber(val)
	if err := interactivestate.SetNestedValue(root, subpath, cur+delta, true); err != nil {
		return nil, nil, err
	}
	return root, delta, nil
}

func normalizeActorStateValuesLossless(actorID string, tmpl ActorStateTemplate, values map[string]any) map[string]any {
	if len(values) == 0 || tmpl.ID == "" {
		return values
	}
	fields := actorStateFieldsByReference(tmpl)
	out := make(map[string]any, len(values))
	for k, v := range values {
		if field, ok := fields[actorStateFieldNameKey(k)]; ok {
			if conv, changed := normalizeLosslessFieldValue(field, v); changed {
				slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-turn-submission] normalized lossless field value actor_id=%q field_id=%q from=string to=%s", actorID, actorStateFieldID(field), field.Type))
				v = conv
			}
		}
		out[k] = v
	}
	return out
}

func normalizeLosslessFieldValue(field ActorStateField, value any) (any, bool) {
	text, ok := value.(string)
	if !ok {
		return value, false
	}
	text = strings.TrimSpace(text)
	switch field.Type {
	case "number":
		if n, err := strconv.ParseFloat(text, 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
			return n, true
		}
	case "bool":
		switch strings.ToLower(text) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	case "object":
		var obj map[string]any
		if err := decodeStrictJSON([]byte(text), &obj, true); err == nil && obj != nil {
			return obj, true
		}
	case "list":
		var list []any
		if err := decodeStrictJSON([]byte(text), &list, true); err == nil && list != nil {
			return list, true
		}
	}
	return value, false
}

func diagnosticsFromValidationErrors(errs []*StateUpdateValidationError) []TurnSubmissionDiagnostic {
	out := make([]TurnSubmissionDiagnostic, 0, len(errs))
	for _, ve := range errs {
		if ve == nil {
			continue
		}
		path := fmt.Sprintf("/state_changes/%d", ve.Index)
		if d := strings.TrimSpace(ve.DiagnosticPath); d != "" {
			if !strings.HasPrefix(d, "/") {
				path += "/"
			}
			path += d
		}
		out = append(out, *newTurnSubmissionDiagnostic(TurnSubmissionModuleStateChanges, intPointer(ve.Index), ve.Code, path, ve.Expected, ve.Actual, ve.Error()))
	}
	return out
}

func turnSubmissionExistingActorIDs(system StoryDirectorActorStateSystem, currentState map[string]any) []string {
	seen := map[string]bool{}
	for _, a := range system.InitialActors {
		if a.ID != "" {
			seen[a.ID] = true
		}
	}
	if actors, ok := currentState[actorStateRoot].(map[string]any); ok {
		for id := range actors {
			if id = normalizeStatePanelActorID(id); id != "" {
				seen[id] = true
			}
		}
	}
	return sortedSetKeys(seen)
}

func changePathSegments(ch TurnStateChangeInput) []string {
	if ch.ActorID == "" {
		return nil
	}
	op := strings.ToLower(strings.TrimSpace(ch.Op))
	if op == interactivestate.Archive || op == interactivestate.Restore {
		return []string{actorArchiveRoot, ch.ActorID}
	}
	if op == interactivestate.Create || ch.FieldID == "" {
		return []string{ch.ActorID}
	}
	return append([]string{ch.ActorID, ch.FieldID}, ch.Subpath...)
}

func applyOpsToState(state map[string]any, ops []interactivestate.Op, actorOps []ActorStateOp) {
	for _, op := range ops {
		applyStateOp(state, op)
	}
	for _, op := range actorOps {
		applyActorStateOp(state, op)
	}
}

func stateUpdateConflictsWithRuleResolution(options TurnStateUpdateCompileOptions, actorID, fieldID string) bool {
	if options.RuleResolution == nil || normalizeRuleStateConsumptionMode(options.RuleStateConsumptionMode) == RuleStateConsumptionModeSuggestionsOnly {
		return false
	}
	for _, ch := range normalizeTurnStateChanges(options.RuleResolution.Result.StateChanges) {
		if normalizeStatePanelActorID(ch.ActorID) == actorID && actorStateFieldNameKey(ch.FieldID) == actorStateFieldNameKey(fieldID) {
			return true
		}
	}
	return false
}

func validateStateUpdateValueSize(value any) error {
	if value == nil {
		return nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("state value cannot be encoded as JSON: %w", err)
	}
	if len(data) > maxTurnStateUpdateValueBytes {
		return fmt.Errorf("state value exceeds %d bytes", maxTurnStateUpdateValueBytes)
	}
	return nil
}

func stateUpdateErr(index int, code, diagPath, expected, actual, message string) *StateUpdateValidationError {
	return &StateUpdateValidationError{
		Index: index, Code: code, DiagnosticPath: diagPath,
		Expected: expected, Actual: actual, Cause: errors.New(message),
	}
}

func isNativeJSONFieldType(t string) bool {
	return t == "number" || t == "bool" || t == "object" || t == "list"
}

func stateUpdateActual(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "bool"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	}
	if _, ok := actorStateNumber(value); ok {
		return "number"
	}
	return fmt.Sprintf("%T", value)
}
