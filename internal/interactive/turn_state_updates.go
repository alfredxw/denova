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
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	maxTurnStateUpdateValueBytes = maxInteractiveTextBytes
	actorArchiveRoot             = "actor_archives"
	maxActorArchiveReasonBytes   = 1024
)

// TurnStateUpdateCompileOptions carries story-scoped validation context.
type TurnStateUpdateCompileOptions struct {
	SourceTurnID             string
	RuleResolution           *RuleResolution
	RuleStateConsumptionMode string
}

// CompiledTurnStateUpdates contains canonical audit updates and deterministic reducer operations.
type CompiledTurnStateUpdates struct {
	Updates  []interactivestate.Update
	Ops      []interactivestate.Op
	ActorOps []ActorStateOp
}

// StateUpdateValidationError identifies one invalid state change directly in English.
type StateUpdateValidationError struct {
	Index                                        int
	Code, Path, DiagnosticPath, Expected, Actual string
	Cause                                        error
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

// ActorArchiveRecord is the replayed participation overlay for an Actor.
type ActorArchiveRecord struct {
	Reason       string `json:"reason"`
	SourceTurnID string `json:"source_turn_id,omitempty"`
}

// ActorArchiveSummary is the compact read-only archive entry exposed to model contexts.
type ActorArchiveSummary struct {
	ActorID      string `json:"actor_id"`
	Name         string `json:"name,omitempty"`
	TemplateID   string `json:"template_id,omitempty"`
	Reason       string `json:"reason,omitempty"`
	SourceTurnID string `json:"source_turn_id,omitempty"`
}

type actorLifecycleIntent struct {
	Index               int
	ActorID, Op, Reason string
}

// CompileTurnStateUpdates compiles persisted or legacy interactivestate.Update
// inputs by translating them into TurnStateChangeInput and running the single-pass compiler.
func CompileTurnStateUpdates(system StoryDirectorActorStateSystem, currentState map[string]any, updates []interactivestate.Update, options TurnStateUpdateCompileOptions) (CompiledTurnStateUpdates, error) {
	changes, errs := stateChangesFromLegacyUpdates(updates)
	if len(errs) == 0 {
		var compiled CompiledTurnStateUpdates
		if compiled, errs = compileTurnStateChanges(system, currentState, changes, options); len(errs) == 0 {
			return compiled, nil
		}
	}
	return CompiledTurnStateUpdates{}, &StateUpdateValidationErrors{Items: errs}
}

// compileTurnStateChanges compiles []TurnStateChangeInput directly into
// ActorStateOp/Op in a single pass, collecting all independent English validation errors.
func compileTurnStateChanges(system StoryDirectorActorStateSystem, currentState map[string]any, changes []TurnStateChangeInput, options TurnStateUpdateCompileOptions) (CompiledTurnStateUpdates, []*StateUpdateValidationError) {
	system = normalizeActorStateSystem(system)
	workingState := cloneActorStateRoot(currentState)
	compiled := CompiledTurnStateUpdates{Updates: []interactivestate.Update{}, Ops: []interactivestate.Op{}, ActorOps: []ActorStateOp{}}

	intents, lifecycleErrs := planActorLifecycleChanges(system, currentState, changes)
	errs, failedIndex := make([]*StateUpdateValidationError, 0, len(lifecycleErrs)), map[int]bool{}
	var failedPaths, canonicalPaths [][]string
	addErr := func(e *StateUpdateValidationError, segs []string) {
		errs, failedIndex[e.Index] = append(errs, e), true
		if len(segs) > 0 {
			failedPaths = append(failedPaths, segs)
		}
	}
	for _, le := range lifecycleErrs {
		var segs []string
		if le.Index >= 0 && le.Index < len(changes) {
			segs = changePathSegments(changes[le.Index])
		}
		addErr(le, segs)
	}

	for idx, ch := range changes {
		if len(errs) > maxTurnSubmissionDiagnostics {
			break
		}
		segs := changePathSegments(ch)
		if failedIndex[idx] || (len(segs) > 0 && interactivestate.OverlappingPath(failedPaths, segs) != "") {
			continue
		}
		fail := func(code, expected, actual, msg string, pathSegs []string) {
			addErr(stateUpdateErr(idx, code, "", expected, actual, msg), pathSegs)
		}
		ch.Op, ch.ActorID = strings.ToLower(strings.TrimSpace(ch.Op)), strings.TrimSpace(ch.ActorID)
		if ch.ActorID == "" || normalizeStatePanelActorID(ch.ActorID) != ch.ActorID {
			fail("invalid_actor_id", "normalized actor_id", ch.ActorID, "actor_id must be a normalized state-panel Actor ID.", segs)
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
				fail("overlapping_state_path", "one lifecycle operation per Actor", conflict, "State changes in one atomic module must not duplicate or overlap.", canonical)
				continue
			}
			op := interactivestate.Op{Op: "unset", Path: actorArchiveStatePath(ch.ActorID), Reason: intent.Reason, SourceTurnID: options.SourceTurnID, SourceKind: interactivestate.SourceTurnResult}
			if ch.Op == interactivestate.Archive {
				op.Op, op.Value = "set", map[string]any{"reason": intent.Reason, "source_turn_id": options.SourceTurnID}
			}
			applyStateOp(workingState, op)
			canonicalPaths = append(canonicalPaths, canonical)
			compiled.Updates = append(compiled.Updates, interactivestate.Update{Op: ch.Op, Path: interactivestate.FormatPath([]string{ch.ActorID}), Value: map[string]any{"reason": intent.Reason}})
			compiled.Ops = append(compiled.Ops, op)

		case interactivestate.Create:
			canonical := []string{ch.ActorID}
			if conflict := interactivestate.OverlappingPath(canonicalPaths, canonical); conflict != "" {
				fail("overlapping_state_path", "non-overlapping paths", conflict, "State changes in one atomic module must not duplicate or overlap.", canonical)
				continue
			}
			if validateStateUpdateValueSize(ch.InitialState) != nil {
				fail("state_value_too_large", fmt.Sprintf("at most %d JSON bytes", maxTurnStateUpdateValueBytes), "object", "The state change value exceeds the bounded payload limit.", canonical)
				continue
			}
			stable := ch.ActorID == DefaultStoryContextActorID || ch.ActorID == DefaultWorldEntitiesActorID || actorStateInitialActorIndex(system.InitialActors, ch.ActorID) >= 0
			actorName := strings.TrimSpace(ch.Name)
			if !stable && (actorName == "" || normalizeStatePanelActorID(actorName) != ch.ActorID) {
				fail("actor_name_id_mismatch", "actor_id identical to name", actorName, "A new Actor without a reserved or configured ID must use its story-language name as both actor_id and name.", canonical)
				continue
			}
			if !stable {
				actorName = ch.ActorID
			}
			tmpl := actorStateTemplateByID(system, normalizeActorStateID(ch.TemplateID))
			if tmpl.ID == "" {
				fail("actor_create_invalid", "valid template_id from handbook", ch.TemplateID, fmt.Sprintf("State template does not exist: %s", ch.TemplateID), canonical)
				continue
			}
			initState := normalizeActorStateValuesLossless(ch.ActorID, tmpl, ch.InitialState)
			if fieldErrs := validateNewActorInitialState(idx, tmpl, initState); len(fieldErrs) > 0 {
				for _, fe := range fieldErrs {
					addErr(fe, canonical)
				}
				continue
			}
			ops, actorOps, normalizedState, _, err := buildNewActorWithTraitsOps(system, tmpl, ch.ActorID, actorName, strings.TrimSpace(ch.Role), strings.TrimSpace(ch.Description), initState, "", options.SourceTurnID, "")
			if err != nil {
				fail("actor_create_invalid", "valid template, state, and traits", "object", err.Error(), canonical)
				continue
			}
			applyOpsToState(workingState, ops, actorOps)
			canonicalPaths = append(canonicalPaths, canonical)
			auditVal := map[string]any{"template_id": tmpl.ID}
			for _, kv := range [][2]string{{"name", actorName}, {"role", strings.TrimSpace(ch.Role)}, {"description", strings.TrimSpace(ch.Description)}} {
				if kv[1] != "" {
					auditVal[kv[0]] = kv[1]
				}
			}
			if len(normalizedState) > 0 {
				auditVal["state"] = normalizedState
			}
			compiled.Updates = append(compiled.Updates, interactivestate.Update{Op: interactivestate.Create, Path: interactivestate.FormatPath(canonical), Value: auditVal})
			compiled.Ops, compiled.ActorOps = append(compiled.Ops, ops...), append(compiled.ActorOps, actorOps...)

		case interactivestate.Replace, interactivestate.Delta:
			if ch.FieldID == "" {
				fail("missing_state_field", "field_id", "", "replace and delta require field_id.", segs)
				continue
			}
			if ch.Value == nil {
				fail("invalid_state_update", "non-null value", "null", "replace and delta require a non-null value.", segs)
				continue
			}
			if ch.Op == interactivestate.Delta {
				if converted, changed := normalizeLosslessFieldValue(ActorStateField{Type: "number"}, ch.Value); changed {
					ch.Value = converted
					slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-turn-submission] normalized lossless delta actor_id=%q field_id=%q from=string to=number", ch.ActorID, ch.FieldID))
				}
				if _, ok := actorStateNumber(ch.Value); !ok {
					fail("invalid_state_update", "finite number", stateUpdateActual(ch.Value), "delta value must be a finite number.", segs)
					continue
				}
			}
			if validateStateUpdateValueSize(ch.Value) != nil {
				fail("state_value_too_large", fmt.Sprintf("at most %d JSON bytes", maxTurnStateUpdateValueBytes), stateUpdateActual(ch.Value), "The state change value exceeds the bounded payload limit.", segs)
				continue
			}
			tid, found := actorTemplateIDFromStateOrSystem(workingState, system, ch.ActorID)
			if !found {
				fail("actor_not_found", "existing actor_id", ch.ActorID, "The referenced Actor ID does not exist in the current state.", segs)
				continue
			}
			tmpl := actorStateTemplateByID(system, tid)
			field, found := actorStateFieldByID(tmpl, ch.FieldID)
			if !found {
				fail("state_field_not_found", strings.Join(turnSubmissionAllowedFields(tmpl), ", "), ch.FieldID, "The state field does not exist in the Actor's frozen schema.", segs)
				continue
			}
			fieldID := actorStateFieldID(field)
			canonical := append([]string{ch.ActorID, fieldID}, ch.Subpath...)
			if conflict := interactivestate.OverlappingPath(canonicalPaths, canonical); conflict != "" {
				fail("overlapping_state_path", "non-overlapping paths", conflict, "State changes in one atomic module must not duplicate or overlap.", canonical)
				continue
			}
			if stateUpdateConflictsWithRuleResolution(options, ch.ActorID, fieldID) {
				fail("duplicate_rule_state_update", "a field not consumed by RuleResolution", fieldID, "RuleResolution already consumes this field in the current turn.", canonical)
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
				code, expected, actual, msg := "state_value_invalid", field.Type, stateUpdateActual(ch.Value), err.Error()
				if ch.Op == interactivestate.Delta {
					code, expected, msg = "delta_target_not_number", "existing number", "delta requires an existing numeric target and never treats a missing value as zero."
					leafVal := currentVal
					if obj, ok := currentVal.(map[string]any); ok && len(ch.Subpath) > 0 {
						leafVal, _ = interactivestate.NestedValue(obj, ch.Subpath)
					}
					actual = stateUpdateActual(leafVal)
				} else if len(ch.Subpath) > 0 {
					expected, actual = "value inside object field", stateUpdateActual(currentVal)
				} else if isNativeJSONFieldType(field.Type) {
					msg = fmt.Sprintf("Expected JSON %s but received %s. Use native JSON values such as 0, false, {}, or [] instead of quoted encodings.", field.Type, actual)
				}
				fail(code, expected, actual, msg, canonical)
				continue
			}
			if reflect.DeepEqual(currentVal, nextVal) {
				continue
			}
			var ops []interactivestate.Op
			var actorOps []ActorStateOp
			if getPath(workingState, actorStateRoot+"."+ch.ActorID) == nil {
				var ia ActorStateInitialActor
				if i := actorStateInitialActorIndex(system.InitialActors, ch.ActorID); i >= 0 {
					ia = system.InitialActors[i]
				}
				var buildErr error
				if ops, actorOps, _, _, buildErr = buildNewActorWithTraitsOps(system, tmpl, ch.ActorID, ia.Name, ia.Role, ia.Description, map[string]any{fieldID: nextVal}, "", options.SourceTurnID, ""); buildErr != nil {
					fail("actor_state_invalid", field.Type, stateUpdateActual(nextVal), buildErr.Error(), canonical)
					continue
				}
			} else {
				actorOps = []ActorStateOp{{Op: "set", ActorID: ch.ActorID, FieldID: fieldID, Value: nextVal, SourceTurnID: options.SourceTurnID}}
			}
			applyOpsToState(workingState, ops, actorOps)
			canonicalPaths = append(canonicalPaths, canonical)
			compiled.Updates = append(compiled.Updates, interactivestate.Update{Op: ch.Op, Path: interactivestate.FormatPath(canonical), Value: auditVal})
			compiled.Ops, compiled.ActorOps = append(compiled.Ops, ops...), append(compiled.ActorOps, actorOps...)

		default:
			fail("invalid_state_update", "replace, delta, create, archive, or restore", ch.Op, "op must be replace, delta, create, archive, or restore.", segs)
		}
	}

	if len(errs) > 0 {
		return CompiledTurnStateUpdates{}, errs
	}
	var archiveIntents []actorLifecycleIntent
	for _, intent := range intents {
		if intent.Op == interactivestate.Archive {
			archiveIntents = append(archiveIntents, intent)
		}
	}
	sort.Slice(archiveIntents, func(i, j int) bool { return archiveIntents[i].Index < archiveIntents[j].Index })
	for _, intent := range archiveIntents {
		ops, actorOps := compileActorArchivePresenceCleanup(system, workingState, intent, options.SourceTurnID)
		compiled.Ops, compiled.ActorOps = append(compiled.Ops, ops...), append(compiled.ActorOps, actorOps...)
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
	compiled.Ops, compiled.ActorOps = normalizeStateOps(compiled.Ops), normalizeActorStateOps(compiled.ActorOps)
	return compiled, nil
}

func planActorLifecycleChanges(system StoryDirectorActorStateSystem, currentState map[string]any, changes []TurnStateChangeInput) (map[string]actorLifecycleIntent, []*StateUpdateValidationError) {
	intents, createdInBatch := map[string]actorLifecycleIntent{}, map[string]bool{}
	var errs []*StateUpdateValidationError
	for idx, ch := range changes {
		op, aid := strings.ToLower(strings.TrimSpace(ch.Op)), strings.TrimSpace(ch.ActorID)
		if aid == "" {
			continue
		}
		switch op {
		case interactivestate.Create:
			if actorRecordExists(currentState, aid) {
				errs = append(errs, stateUpdateErr(idx, "actor_already_exists", "", "new actor_id", aid, "The Actor already exists. Restore an archived Actor instead of creating it again."))
			} else {
				createdInBatch[aid] = true
			}
		case interactivestate.Archive, interactivestate.Restore:
			if normalizeStatePanelActorID(aid) != aid {
				errs = append(errs, stateUpdateErr(idx, "invalid_actor_id", "", "normalized actor_id", aid, "actor_id must be a normalized state-panel Actor ID."))
			} else if actorArchiveProtected(aid) {
				errs = append(errs, stateUpdateErr(idx, "protected_actor_archive", "", "non-system actor_id", aid, "System Actors story, protagonist, and world cannot be archived or restored."))
			} else if prev, dup := intents[aid]; dup {
				errs = append(errs, stateUpdateErr(idx, "duplicate_actor_lifecycle", "", "one lifecycle operation per Actor", prev.Op, "Each Actor may have only one compatible archive or restore operation in an atomic state_changes module."))
			} else if reason := strings.TrimSpace(ch.Reason); reason == "" || len(reason) > maxActorArchiveReasonBytes {
				errs = append(errs, stateUpdateErr(idx, "invalid_actor_lifecycle_reason", "", "non-empty reason", stateUpdateActual(reason), "archive and restore require only an existing actor_id and a non-empty reason."))
			} else {
				intents[aid] = actorLifecycleIntent{Index: idx, ActorID: aid, Op: op, Reason: reason}
			}
		}
	}
	for aid, intent := range intents {
		exists := actorRecordExists(currentState, aid)
		if !exists {
			_, exists = actorTemplateIDFromStateOrSystem(currentState, system, aid)
		}
		archived := actorIsArchived(currentState, aid)
		if intent.Op == interactivestate.Archive {
			if archived {
				errs = append(errs, stateUpdateErr(intent.Index, "actor_already_archived", "", "active actor_id", aid, "The Actor is already archived."))
			} else if !exists && !createdInBatch[aid] {
				errs = append(errs, stateUpdateErr(intent.Index, "actor_not_found", "", "existing actor_id", aid, "The referenced Actor ID does not exist in the current state."))
			}
		} else {
			if createdInBatch[aid] && !exists {
				errs = append(errs, stateUpdateErr(intent.Index, "actor_lifecycle_conflict", "", "create or restore, not both", aid, "Each Actor may have only one compatible archive or restore operation in an atomic state_changes module."))
			} else if !exists {
				errs = append(errs, stateUpdateErr(intent.Index, "actor_not_found", "", "existing actor_id", aid, "The referenced Actor ID does not exist in the current state."))
			} else if !archived {
				errs = append(errs, stateUpdateErr(intent.Index, "actor_not_archived", "", "archived actor_id", aid, "The Actor is active and does not need to be restored."))
			}
		}
	}
	for idx, ch := range changes {
		op, aid := strings.ToLower(strings.TrimSpace(ch.Op)), strings.TrimSpace(ch.ActorID)
		if op != interactivestate.Archive && op != interactivestate.Restore && op != interactivestate.Create &&
			aid != "" && actorIsArchived(currentState, aid) && intents[aid].Op != interactivestate.Restore {
			errs = append(errs, stateUpdateErr(idx, "actor_archived", "", "active actor_id or restore in the same module", aid, "The referenced Actor is archived and read-only until the same atomic state_changes module explicitly restores it."))
		}
	}
	return intents, errs
}

func repairFoundationalActorTargets(system StoryDirectorActorStateSystem, currentState map[string]any, changes []TurnStateChangeInput) []TurnStateChangeInput {
	if len(changes) == 0 {
		return changes
	}
	system, created := normalizeActorStateSystem(system), map[string]bool{}
	for _, ch := range changes {
		if strings.ToLower(strings.TrimSpace(ch.Op)) == interactivestate.Create && strings.TrimSpace(ch.ActorID) != "" {
			created[strings.TrimSpace(ch.ActorID)] = true
		}
	}
	actorIDs, out := turnSubmissionExistingActorIDs(system, currentState), append([]TurnStateChangeInput(nil), changes...)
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
	values, created := map[string]any{}, false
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
		return newTurnSubmissionDiagnostic(TurnSubmissionModuleStateChanges, nil, TurnSubmissionDiagnosticStoryContextRequired,
			interactivestate.FormatPath([]string{DefaultStoryContextActorID, field}), fmt.Sprintf("a non-empty %s value on the story Actor", field), "missing",
			reason+" Use create.initial_state when creating story, or replace the field on an existing story Actor. Do not clear unchanged fields.")
	}
	if _, ok := actorStateFieldByID(tmpl, storyContextCurrentEventField); ok && !hasConcreteActorStateValue(values[actorStateFieldNameKey(storyContextCurrentEventField)]) {
		return missingDiag(storyContextCurrentEventField, "This turn's state_changes is missing a non-empty story/当前事件 value.")
	}
	if _, ok := actorStateFieldByID(tmpl, storyContextCurrentLocationField); ok {
		loc, _ := actorStateFieldValue(currentState, DefaultStoryContextActorID, storyContextCurrentLocationField).(string)
		if strings.TrimSpace(loc) == "" && !hasConcreteActorStateValue(values[actorStateFieldNameKey(storyContextCurrentLocationField)]) {
			return missingDiag(storyContextCurrentLocationField, "Story state has not been initialized, so state_changes must provide a non-empty story/当前详细地点 value.")
		}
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
			obj, ok := u.Value.(map[string]any)
			if len(segs) != 1 {
				errs = append(errs, stateUpdateErr(i, "invalid_create_path", "", "/<actor_id>", u.Path, "create targets an Actor root path only."))
				continue
			}
			if !ok {
				errs = append(errs, stateUpdateErr(i, "invalid_actor_create", "", "actor create object", stateUpdateActual(u.Value), "create value must be an object."))
				continue
			}
			dsts := map[string]*string{"template_id": &ch.TemplateID, "name": &ch.Name, "role": &ch.Role, "description": &ch.Description}
			var createErr error
			for k, v := range obj {
				if dst, ok := dsts[k]; ok {
					if s, ok := v.(string); ok {
						*dst = strings.TrimSpace(s)
					} else {
						createErr = fmt.Errorf("create.%s must be a string", k)
					}
				} else if k == "state" {
					if m, ok := v.(map[string]any); ok {
						ch.InitialState = m
					} else {
						createErr = errors.New("create.state must be an object")
					}
				} else {
					createErr = fmt.Errorf("create contains unknown field: %s", k)
				}
				if createErr != nil {
					break
				}
			}
			if createErr != nil {
				errs = append(errs, stateUpdateErr(i, "invalid_actor_create", "", "actor create object", stateUpdateActual(u.Value), createErr.Error()))
				continue
			}
		case interactivestate.Archive, interactivestate.Restore:
			if len(segs) != 1 {
				errs = append(errs, stateUpdateErr(i, "invalid_actor_lifecycle_path", "", "/<actor_id>", u.Path, "archive and restore target an Actor root path only."))
				continue
			}
			obj, ok := u.Value.(map[string]any)
			reason, rOK := "", false
			if ok {
				reason, rOK = obj["reason"].(string)
			}
			if !ok || len(obj) != 1 || !rOK || strings.TrimSpace(reason) == "" || len(strings.TrimSpace(reason)) > maxActorArchiveReasonBytes {
				errs = append(errs, stateUpdateErr(i, "invalid_actor_lifecycle_reason", "", "non-empty reason", stateUpdateActual(u.Value), "archive and restore require only an existing actor_id and a non-empty reason."))
				continue
			}
			ch.Reason = strings.TrimSpace(reason)
		}
		out = append(out, ch)
	}
	return out, errs
}

func validateNewActorInitialState(index int, tmpl ActorStateTemplate, state map[string]any) []*StateUpdateValidationError {
	if len(state) == 0 || tmpl.ID == "" {
		return nil
	}
	fields, keys := actorStateFieldsByReference(tmpl), make([]string, 0, len(state))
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
			actual, msg := stateUpdateActual(v), err.Error()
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
		return root, val, interactivestate.SetNestedValue(root, subpath, val, false)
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
	return root, delta, interactivestate.SetNestedValue(root, subpath, cur+delta, true)
}

func normalizeActorStateValuesLossless(actorID string, tmpl ActorStateTemplate, values map[string]any) map[string]any {
	if len(values) == 0 || tmpl.ID == "" {
		return values
	}
	fields, out := actorStateFieldsByReference(tmpl), make(map[string]any, len(values))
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
		if strings.EqualFold(text, "true") {
			return true, true
		}
		if strings.EqualFold(text, "false") {
			return false, true
		}
	case "object":
		var obj map[string]any
		if decodeStrictJSON([]byte(text), &obj, true) == nil && obj != nil {
			return obj, true
		}
	case "list":
		var list []any
		if decodeStrictJSON([]byte(text), &list, true) == nil && list != nil {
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
	applyStateDeltaToProjection(state, StateDelta{Ops: ops, ActorOps: actorOps})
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
	return &StateUpdateValidationError{Index: index, Code: code, DiagnosticPath: diagPath, Expected: expected, Actual: actual, Cause: errors.New(message)}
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

func actorArchiveRecordFromState(state map[string]any, actorID string) (ActorArchiveRecord, bool) {
	archives, _ := state[actorArchiveRoot].(map[string]any)
	raw, exists := archives[normalizeStatePanelActorID(actorID)]
	if !exists {
		return ActorArchiveRecord{}, false
	}
	switch typed := raw.(type) {
	case ActorArchiveRecord:
		typed.Reason, typed.SourceTurnID = strings.TrimSpace(typed.Reason), strings.TrimSpace(typed.SourceTurnID)
		return typed, true
	case map[string]any:
		r, _ := typed["reason"].(string)
		s, _ := typed["source_turn_id"].(string)
		return ActorArchiveRecord{Reason: strings.TrimSpace(r), SourceTurnID: strings.TrimSpace(s)}, true
	default:
		return ActorArchiveRecord{}, true
	}
}

func actorIsArchived(state map[string]any, actorID string) bool {
	_, archived := actorArchiveRecordFromState(state, actorID)
	return archived
}

func actorArchiveStatePath(actorID string) string {
	return actorArchiveRoot + "." + normalizeStatePanelActorID(actorID)
}

func actorRecordExists(state map[string]any, actorID string) bool {
	actors, _ := state[actorStateRoot].(map[string]any)
	_, exists := actors[normalizeStatePanelActorID(actorID)]
	return exists
}

func actorArchiveProtected(actorID string) bool {
	id := normalizeStatePanelActorID(actorID)
	return id == "story" || id == "protagonist" || id == "world"
}

func compileActorArchivePresenceCleanup(system StoryDirectorActorStateSystem, state map[string]any, intent actorLifecycleIntent, sourceTurnID string) ([]interactivestate.Op, []ActorStateOp) {
	filter := func(value any) ([]any, bool) {
		items, ok := value.([]any)
		if !ok {
			return nil, false
		}
		next, changed := make([]any, 0, len(items)), false
		for _, item := range items {
			if text, ok := item.(string); ok && normalizeStatePanelActorID(text) == intent.ActorID {
				changed = true
				continue
			}
			next = append(next, item)
		}
		return next, changed
	}
	var ops []interactivestate.Op
	var actorOps []ActorStateOp
	if next, changed := filter(getPathExact(state, "scene.present_actors")); changed {
		ops = append(ops, interactivestate.Op{Op: "set", Path: "scene.present_actors", Value: next, Reason: intent.Reason, SourceTurnID: sourceTurnID, SourceKind: interactivestate.SourceTurnResult})
	}
	if tid, found := actorTemplateIDFromStateOrSystem(state, system, "story"); found {
		for _, field := range actorStateTemplateByID(system, tid).Fields {
			if strings.TrimSpace(field.LegacyPath) == "scene.present_actors" || strings.TrimSpace(field.Path) == "scene.present_actors" {
				fid := actorStateFieldID(field)
				if next, changed := filter(actorStateFieldValue(state, "story", fid)); changed {
					actorOps = append(actorOps, ActorStateOp{Op: "set", ActorID: "story", FieldID: fid, Value: next, Reason: intent.Reason, SourceTurnID: sourceTurnID, SourceKind: interactivestate.SourceTurnResult})
				}
				break
			}
		}
	}
	return ops, actorOps
}

// ActorStateRuntimeProjection returns active Actors in full and archived Actors in a compact read-only index.
func ActorStateRuntimeProjection(system StoryDirectorActorStateSystem, state map[string]any) map[string]any {
	system, projected := normalizeActorStateSystem(system), cloneActorStateRoot(state)
	if err := applyMissingInitialActors(projected, system, "runtime Actor projection"); err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-state] project initial Actors into runtime projection failed err=%v", err))
	}
	rawActors, _ := projected[actorStateRoot].(map[string]any)
	activeActors := map[string]any{}
	for actorID, record := range rawActors {
		if !actorIsArchived(projected, actorID) {
			activeActors[actorID] = record
		}
	}
	rawArchives, _ := projected[actorArchiveRoot].(map[string]any)
	archiveIDs := make([]string, 0, len(rawArchives))
	for actorID := range rawArchives {
		archiveIDs = append(archiveIDs, actorID)
	}
	sort.Strings(archiveIDs)
	archived := make([]ActorArchiveSummary, 0, len(archiveIDs))
	for _, actorID := range archiveIDs {
		record, _ := rawActors[actorID].(map[string]any)
		archive, _ := actorArchiveRecordFromState(projected, actorID)
		name, _ := record["name"].(string)
		tid, _ := record["template_id"].(string)
		archived = append(archived, ActorArchiveSummary{ActorID: actorID, Name: strings.TrimSpace(name), TemplateID: normalizeActorStateID(tid), Reason: archive.Reason, SourceTurnID: archive.SourceTurnID})
	}
	return map[string]any{actorStateRoot: activeActors, actorArchiveRoot: archived}
}

func validateActorResourceFields(template ActorStateTemplate) error {
	for _, f := range template.Fields {
		if f.MaxField == "" {
			continue
		}
		capField, ok := actorStateFieldByID(template, f.MaxField)
		if f.Type != "number" || f.Max != nil || !ok || actorStateFieldID(capField) != f.MaxField || capField.Type != "number" || capField.MaxField != "" || actorStateFieldID(capField) == actorStateFieldID(f) {
			return fmt.Errorf("invalid resource capacity reference: template=%s field=%s max_field=%s; use a separate numeric field and omit max", template.ID, actorStateFieldID(f), f.MaxField)
		}
	}
	return nil
}

func validateActorResourceValues(template ActorStateTemplate, actorID string, values map[string]any) error {
	for _, f := range template.Fields {
		if f.MaxField == "" {
			continue
		}
		val, capVal := values[actorStateFieldID(f)], values[f.MaxField]
		if val == nil && capVal == nil {
			continue
		}
		cur, curOK := actorStateNumber(val)
		maxV, maxOK := actorStateNumber(capVal)
		minV := float64(0)
		if f.Min != nil {
			minV = *f.Min
		}
		if !curOK || !maxOK || maxV < 0 || cur > maxV || cur < minV {
			return fmt.Errorf("invalid resource values: actor=%s field=%s value=%v max_field=%s capacity=%v; initialize both numeric values and keep current within its bounds", actorID, actorStateFieldID(f), val, f.MaxField, capVal)
		}
	}
	return nil
}

func validateActorResources(system StoryDirectorActorStateSystem, state map[string]any) error {
	if !actorStateHasResources(system) {
		return nil
	}
	templates := make(map[string]ActorStateTemplate, len(system.Templates))
	for _, t := range system.Templates {
		templates[t.ID] = t
	}
	actors, _ := state[actorStateRoot].(map[string]any)
	for aid, raw := range actors {
		actor, _ := raw.(map[string]any)
		tid, _ := actor["template_id"].(string)
		values, _ := actor["state"].(map[string]any)
		if err := validateActorResourceValues(templates[tid], aid, values); err != nil {
			return err
		}
	}
	return nil
}

func validateActorResourcesAfterOps(system StoryDirectorActorStateSystem, state map[string]any, ops []interactivestate.Op, actorOps []ActorStateOp) error {
	if !actorStateHasResources(system) {
		return nil
	}
	finalState := cloneActorStateRoot(state)
	applyStateDeltaToProjection(finalState, StateDelta{Ops: ops, ActorOps: actorOps})
	return validateActorResources(system, finalState)
}

func actorStateHasResources(system StoryDirectorActorStateSystem) bool {
	return slices.ContainsFunc(system.Templates, func(t ActorStateTemplate) bool {
		return slices.ContainsFunc(t.Fields, func(f ActorStateField) bool { return f.MaxField != "" })
	})
}
