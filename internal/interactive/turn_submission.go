package interactive

import (
	"bytes"
	"context"
	interactivestate "denova/internal/interactive/state"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sort"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	TurnSubmissionModuleStateChanges = "state_changes"
	TurnSubmissionModuleChoices      = "choices"
	TurnSubmissionModulePlanUpdate   = "plan_update"

	TurnSubmissionModuleAccepted = "accepted"
	TurnSubmissionModuleRejected = "rejected"
	TurnSubmissionModuleMissing  = "missing"

	TurnSubmissionDiagnosticInvalidJSON            = "invalid_json"
	TurnSubmissionDiagnosticInvalidTopLevel        = "invalid_top_level"
	TurnSubmissionDiagnosticInvalidModule          = "invalid_module"
	TurnSubmissionDiagnosticChoiceCountMismatch    = "choice_count_mismatch"
	TurnSubmissionDiagnosticDuplicateChoice        = "duplicate_choice"
	TurnSubmissionDiagnosticEmptyChoice            = "empty_choice"
	TurnSubmissionDiagnosticStoryContextRequired   = "story_context_required"
	TurnSubmissionDiagnosticInitialStateIncomplete = "initial_state_incomplete"
	TurnSubmissionDiagnosticInvalidPlanMode        = "invalid_plan_update_mode"

	turnSubmissionSeverityError        = "error"
	maxTurnSubmissionDiagnostics       = 8
	maxTurnSubmissionDiagnosticMessage = 1024
	maxTurnSubmissionAllowedFields     = 16
	maxTurnSubmissionArgumentsBytes    = 256 * 1024
	maxTurnSubmissionChoiceBytes       = 512

	storyContextCurrentLocationField = "当前详细地点"
	storyContextCurrentEventField    = "当前事件"
)

// TurnResult is the complete hidden result produced by the Game Agent.
type TurnResult struct {
	Presentation *TurnPresentation         `json:"presentation,omitempty"`
	StateUpdates []interactivestate.Update `json:"state_updates"`
	Choices      []string                  `json:"choices"`
	PlanUpdate   *string                   `json:"-"`
}

func NormalizeTurnResult(result TurnResult) TurnResult {
	result.Presentation = result.Presentation.Clone()
	result.StateUpdates = interactivestate.NormalizeUpdates(result.StateUpdates)
	result.Choices = normalizeChoiceListLimit(result.Choices, MaxStoryChoiceCount+1)
	if result.PlanUpdate != nil {
		v := normalizeBranchPlanMarkdown(*result.PlanUpdate)
		result.PlanUpdate = &v
	}
	return result
}

func ValidateTurnResult(result TurnResult, configuredChoiceCount ...int) error {
	count := DefaultStoryChoiceCount
	if len(configuredChoiceCount) > 0 {
		count = normalizeStoryChoiceCount(configuredChoiceCount[0])
	}
	return validateTurnResult(result, count, false)
}

func validateTurnResult(result TurnResult, configuredChoiceCount int, terminal bool) error {
	count := normalizeStoryChoiceCount(configuredChoiceCount)
	if err := validateStoryChoiceCount(count); err != nil {
		return err
	}
	for i, u := range result.StateUpdates {
		if err := interactivestate.ValidateUpdate(u); err != nil {
			return fmt.Errorf("TurnResult state_updates[%d] is invalid: %w", i, err)
		}
	}
	if result.PlanUpdate != nil {
		if err := validateBranchPlanMarkdown(*result.PlanUpdate); err != nil {
			return fmt.Errorf("TurnResult plan_update is invalid: %w", err)
		}
	}
	if terminal {
		if len(result.Choices) != 0 {
			return fmt.Errorf("TurnResult choices must be empty for an explicitly terminal turn")
		}
		return nil
	}
	if len(result.Choices) != count {
		return fmt.Errorf("TurnResult choices must contain exactly %d distinct action suggestions", count)
	}
	return nil
}

func normalizeTurnResultPointer(result *TurnResult, configuredChoiceCount int, terminal bool) *TurnResult {
	if result == nil {
		return nil
	}
	norm := NormalizeTurnResult(*result)
	if err := validateTurnResult(norm, configuredChoiceCount, terminal); err != nil {
		return nil
	}
	return &norm
}

func normalizedChoiceKey(value string) string {
	return cases.Fold().String(norm.NFKC.String(strings.TrimSpace(value)))
}

// TurnStateChangeInput is the model-facing state mutation shape compiled
// directly into ActorStateOp/Op in a single pass.
type TurnStateChangeInput struct {
	Op           string         `json:"op" jsonschema:"enum=replace,enum=delta,enum=create,enum=archive,enum=restore" jsonschema_description:"replace writes a field's complete new value; delta changes an existing number; create adds an Actor; archive removes an Actor from runtime participation while preserving complete historical state; restore returns an archived Actor to active runtime participation."`
	ActorID      string         `json:"actor_id" jsonschema_description:"Copy existing IDs exactly. For create, use story for story continuity and world for world state. For new characters, use the story-language name."`
	FieldID      string         `json:"field_id,omitempty" jsonschema_description:"Required only for replace/delta. Copy an exact Field ID from the target Actor template in the Actor State Handbook. For delta, the field or selected subpath must be an existing number."`
	Subpath      []string       `json:"subpath,omitempty" jsonschema:"maxItems=16" jsonschema_description:"Optional only for replace/delta nested updates inside object fields. For delta, target an existing nested number. Supply one string segment per level; do not construct a path string."`
	Value        any            `json:"value,omitempty" jsonschema_description:"Required only for replace/delta. For replace, provide the complete non-empty field value at the end of this turn. For delta, provide a finite amount to add to or subtract from an existing number. Match the target field type; number, bool, object, and list fields require native JSON values, not quoted strings. Zero and false are valid values."`
	TemplateID   string         `json:"template_id,omitempty" jsonschema_description:"Required only for create. Choose an applicable template and copy its exact ID from the Actor State Handbook."`
	Name         string         `json:"name,omitempty" jsonschema_description:"Required only for create. Provide the display name in the story's language. For Actors without a reserved or configured ID, use the same name for actor_id."`
	Role         string         `json:"role,omitempty" jsonschema_description:"Optional new Actor's role in the current story, used only for create."`
	Description  string         `json:"description,omitempty" jsonschema_description:"Brief Actor description used only for create."`
	InitialState map[string]any `json:"initial_state,omitempty" jsonschema:"maxProperties=64" jsonschema_description:"Used only for create. Include every reliable initial field value; keys must be exact Field IDs from the selected template. Number, bool, object, and list fields require native JSON values, not quoted strings."`
	Reason       string         `json:"reason,omitempty" jsonschema_description:"Non-empty reason required only for archive/restore. For archive, cite facts established by prose that confirm death or permanent departure. For restore, cite facts established by prose that confirm the archived Actor's return."`
}

type TurnSubmissionDiagnostic struct {
	Module    string `json:"module"`
	Index     *int   `json:"index,omitempty"`
	Code      string `json:"code"`
	Severity  string `json:"severity"`
	Path      string `json:"path,omitempty"`
	Expected  string `json:"expected,omitempty"`
	Actual    string `json:"actual,omitempty"`
	Retryable bool   `json:"retryable"`
	Message   string `json:"message"`
}

type TurnSubmissionModuleStatus struct {
	StateChanges string `json:"state_changes"`
	Choices      string `json:"choices"`
	PlanUpdate   string `json:"plan_update"`
}

type TurnSubmissionReceipt struct {
	Presentation         *PresentationReceipt       `json:"presentation,omitempty"`
	Ready                bool                       `json:"ready"`
	ModuleStatus         TurnSubmissionModuleStatus `json:"module_status"`
	Diagnostics          []TurnSubmissionDiagnostic `json:"diagnostics,omitempty"`
	RetryModules         []string                   `json:"retry_modules,omitempty"`
	MissingModules       []string                   `json:"missing_modules,omitempty"`
	DiagnosticsTruncated bool                       `json:"diagnostics_truncated,omitempty"`
	PlanUpdateDetail     *TurnPlanUpdateReceipt     `json:"plan_update_detail,omitempty"`
}

type TurnPlanUpdateReceipt struct {
	Mode             string   `json:"mode"`
	AcceptedSections []string `json:"accepted_sections,omitempty"`
	RejectedSections []string `json:"rejected_sections,omitempty"`
	RetrySections    []string `json:"retry_sections,omitempty"`
	RetainedDraft    bool     `json:"retained_draft,omitempty"`
}

type TurnSubmissionInput struct {
	Presentation json.RawMessage
	StateChanges *[]TurnStateChangeInput
	StateUpdates *[]interactivestate.Update
	Choices      *[]string
	PlanUpdate   *TurnPlanUpdateInput
	Diagnostics  []TurnSubmissionDiagnostic
}

type TurnSubmissionContext struct {
	Presentation                *TurnPresentation
	PresentationReceipt         *PresentationReceipt
	ActorState                  StoryDirectorActorStateSystem
	CurrentState                map[string]any
	ChoiceCount                 int
	RuleResolution              *RuleResolution
	RuleStateConsumptionMode    string
	RequireCompleteInitialState bool
	PlanningMode                string
	CurrentPlan                 *BranchPlan
}

type PreparedTurnSubmission struct {
	result               TurnResult
	stateUpdatesAccepted bool
	choicesAccepted      bool
	planUpdateAccepted   bool
	planUpdateStarted    bool
}

func (s *PreparedTurnSubmission) TurnResult() TurnResult {
	if s == nil {
		return TurnResult{}
	}
	return TurnResult{
		StateUpdates: append([]interactivestate.Update(nil), s.result.StateUpdates...),
		Choices:      append([]string(nil), s.result.Choices...),
		PlanUpdate:   cloneStringPointer(s.result.PlanUpdate),
		Presentation: s.result.Presentation.Clone(),
	}
}

func (s *PreparedTurnSubmission) Ready() bool {
	return s != nil && s.stateUpdatesAccepted && s.choicesAccepted && s.planUpdateAccepted
}

// DecodeInteractiveTurnSubmissionInput independently decodes state_changes,
// choices, and plan_update directly into structured fields.
func DecodeInteractiveTurnSubmissionInput(arguments string) TurnSubmissionInput {
	if len(arguments) > maxTurnSubmissionArgumentsBytes {
		return invalidTopLevelSubmission("submission_too_large", fmt.Sprintf("%d bytes", len(arguments)), fmt.Sprintf("Tool arguments exceed %d bytes.", maxTurnSubmissionArgumentsBytes))
	}
	var root map[string]json.RawMessage
	if err := decodeStrictJSON([]byte(arguments), &root, false); err != nil {
		return invalidTopLevelSubmission(TurnSubmissionDiagnosticInvalidJSON, "invalid JSON", fmt.Sprintf("Turn submission arguments are not valid JSON: %v", err))
	}
	if root == nil {
		return invalidTopLevelSubmission(TurnSubmissionDiagnosticInvalidTopLevel, "null", "Turn submission arguments must be an object.")
	}
	if unknown := unknownKeys(root, TurnSubmissionModuleStateChanges, TurnSubmissionModuleChoices, TurnSubmissionModulePlanUpdate, "presentation"); len(unknown) > 0 {
		return invalidTopLevelSubmission(TurnSubmissionDiagnosticInvalidTopLevel, strings.Join(unknown, ","), "Turn submission arguments may only contain state_changes, choices, and optional plan_update and presentation.")
	}
	input := TurnSubmissionInput{Presentation: root["presentation"]}
	if raw, ok := root[TurnSubmissionModuleStateChanges]; ok {
		if changes, diags := decodeStateChangesModule(raw); len(diags) > 0 {
			input.Diagnostics = append(input.Diagnostics, diags...)
		} else {
			input.StateChanges = &changes
			updates := legacyUpdatesFromStateChanges(changes)
			input.StateUpdates = &updates
		}
	}
	if raw, ok := root[TurnSubmissionModuleChoices]; ok {
		if choices, diags := decodeChoicesModule(raw); len(diags) > 0 {
			input.Diagnostics = append(input.Diagnostics, diags...)
		} else {
			input.Choices = &choices
		}
	}
	if raw, ok := root[TurnSubmissionModulePlanUpdate]; ok {
		plan, diags := decodeTurnPlanUpdate(raw)
		input.Diagnostics = append(input.Diagnostics, diags...)
		input.PlanUpdate = plan
	}
	return input
}

// PrepareTurnSubmission accepts valid modules independently and retains any
// module accepted by an earlier call. state_changes remains atomic internally.
func PrepareTurnSubmission(validation TurnSubmissionContext, current *PreparedTurnSubmission, input TurnSubmissionInput) (*PreparedTurnSubmission, TurnSubmissionReceipt) {
	prepared := clonePreparedTurnSubmission(current)
	if validation.Presentation != nil {
		prepared.result.Presentation = validation.Presentation.Clone()
	}
	planningEnabled := normalizeStoryPlanningMode(validation.PlanningMode) == StoryPlanningModeEnabled
	diagnostics, rejected := make([]TurnSubmissionDiagnostic, 0, len(input.Diagnostics)), map[string]bool{}
	planDiagnostics, planFatal := false, false
	for _, d := range input.Diagnostics {
		if (d.Module == TurnSubmissionModulePlanUpdate && (!planningEnabled || prepared.planUpdateAccepted)) ||
			(d.Module == TurnSubmissionModuleStateChanges && prepared.stateUpdatesAccepted) ||
			(d.Module == TurnSubmissionModuleChoices && prepared.choicesAccepted) {
			continue
		}
		diagnostics = append(diagnostics, d)
		if d.Module == TurnSubmissionModulePlanUpdate {
			planDiagnostics, prepared.planUpdateStarted = true, true
			planFatal = planFatal || d.Index == nil
		} else if d.Module == TurnSubmissionModuleStateChanges || d.Module == TurnSubmissionModuleChoices {
			rejected[d.Module] = true
		}
	}

	if (input.StateChanges != nil || input.StateUpdates != nil) && !prepared.stateUpdatesAccepted && !rejected[TurnSubmissionModuleStateChanges] {
		var changes []TurnStateChangeInput
		var valErrs []*StateUpdateValidationError
		if input.StateChanges != nil {
			changes = append([]TurnStateChangeInput(nil), (*input.StateChanges)...)
		} else {
			changes, valErrs = stateChangesFromLegacyUpdates(*input.StateUpdates)
		}
		var compiled CompiledTurnStateUpdates
		if len(valErrs) == 0 {
			changes = repairFoundationalActorTargets(validation.ActorState, validation.CurrentState, changes)
			compiled, valErrs = compileTurnStateChanges(validation.ActorState, validation.CurrentState, changes, TurnStateUpdateCompileOptions{
				RuleResolution: validation.RuleResolution, RuleStateConsumptionMode: validation.RuleStateConsumptionMode,
			})
		}
		if len(valErrs) > 0 {
			diagnostics = append(diagnostics, diagnosticsFromValidationErrors(valErrs)...)
			rejected[TurnSubmissionModuleStateChanges] = true
		} else {
			before := len(diagnostics)
			if d := storyContextSubmissionDiagnostic(validation.ActorState, validation.CurrentState, changes); d != nil {
				diagnostics = append(diagnostics, *d)
			}
			if validation.RequireCompleteInitialState {
				if d := openingInitialStateSubmissionDiagnostic(validation.ActorState, validation.CurrentState, compiled); d != nil {
					diagnostics = append(diagnostics, *d)
				}
			}
			if len(diagnostics) > before {
				rejected[TurnSubmissionModuleStateChanges] = true
			} else {
				prepared.result.StateUpdates, prepared.stateUpdatesAccepted = compiled.Updates, true
			}
		}
	}

	if input.Choices != nil && !prepared.choicesAccepted && !rejected[TurnSubmissionModuleChoices] {
		if choices, diag := validateSubmittedChoices(*input.Choices, validation.ChoiceCount, validation.RuleResolution != nil && validation.RuleResolution.TerminalCandidate != nil); diag != nil {
			diagnostics = append(diagnostics, *diag)
			rejected[TurnSubmissionModuleChoices] = true
		} else {
			prepared.result.Choices, prepared.choicesAccepted = choices, true
		}
	}

	if !planningEnabled {
		prepared.result.PlanUpdate, prepared.planUpdateAccepted, prepared.planUpdateStarted = nil, true, false
	} else if input.PlanUpdate != nil && !prepared.planUpdateAccepted {
		prepared.planUpdateStarted = true
	}

	beforePlan := len(diagnostics)
	planDetail := applyTurnSubmissionPlanUpdate(validation, prepared, input.PlanUpdate, planFatal, &diagnostics)
	if planDiagnostics {
		prepared.planUpdateAccepted = false
		for _, d := range input.Diagnostics {
			if d.Module == TurnSubmissionModulePlanUpdate && d.Index != nil {
				if planDetail == nil {
					planDetail = &TurnPlanUpdateReceipt{Mode: TurnPlanUpdateModeReplaceSections}
				}
				label := fmt.Sprintf("sections[%d]", *d.Index)
				if !slices.Contains(planDetail.RejectedSections, label) {
					planDetail.RejectedSections = append(planDetail.RejectedSections, label)
					planDetail.RetrySections = append(planDetail.RetrySections, label)
				}
			}
		}
	}
	if planDetail != nil && len(planDetail.RejectedSections) > 0 && (len(planDetail.AcceptedSections) > 0 || prepared.result.PlanUpdate != nil) {
		planDetail.RetainedDraft = true
	}
	if planDiagnostics || len(diagnostics) > beforePlan || (planDetail != nil && len(planDetail.RejectedSections) > 0) {
		rejected[TurnSubmissionModulePlanUpdate] = true
	}
	if planningEnabled && !prepared.planUpdateAccepted && !prepared.planUpdateStarted && input.PlanUpdate == nil && validation.CurrentPlan != nil {
		prepared.planUpdateAccepted = true
	}

	receipt := buildTurnSubmissionReceipt(prepared, rejected, diagnostics)
	receipt.Presentation, receipt.PlanUpdateDetail = validation.PresentationReceipt, planDetail
	return prepared, receipt
}

func decodeStateChangesModule(raw json.RawMessage) ([]TurnStateChangeInput, []TurnSubmissionDiagnostic) {
	items, err := decodeStateChangeRawArray(raw)
	if err != nil {
		return nil, []TurnSubmissionDiagnostic{*newTurnSubmissionDiagnostic(TurnSubmissionModuleStateChanges, nil, TurnSubmissionDiagnosticInvalidModule, "/state_changes", "array", jsonValueKind(raw), fmt.Sprintf("state_changes must be a native array; only one string layer containing valid array JSON is tolerated: %v", err))}
	}
	changes := make([]TurnStateChangeInput, 0, len(items))
	var diags []TurnSubmissionDiagnostic
	for i, item := range items {
		var ch TurnStateChangeInput
		if err := decodeStrictJSON(item, &ch, true); err != nil {
			diags = append(diags, *newTurnSubmissionDiagnostic(TurnSubmissionModuleStateChanges, intPointer(i), TurnSubmissionDiagnosticInvalidModule, fmt.Sprintf("/state_changes/%d", i), "structured state change", jsonValueKind(item), fmt.Sprintf("The state change shape is invalid: %v", err)))
		} else if ch, err = normalizeAndCheckStructuredInput(ch); err != nil {
			diags = append(diags, *newTurnSubmissionDiagnostic(TurnSubmissionModuleStateChanges, intPointer(i), TurnSubmissionDiagnosticInvalidModule, fmt.Sprintf("/state_changes/%d", i), "valid replace, delta, create, archive, or restore fields", "invalid state change", err.Error()))
		} else {
			changes = append(changes, ch)
		}
	}
	if len(diags) > 0 {
		return nil, diags
	}
	return changes, nil
}

func legacyUpdatesFromStateChanges(changes []TurnStateChangeInput) []interactivestate.Update {
	out := make([]interactivestate.Update, 0, len(changes))
	for _, ch := range changes {
		var segs []string
		var val any
		switch ch.Op {
		case interactivestate.Replace, interactivestate.Delta:
			segs, val = append([]string{ch.ActorID, ch.FieldID}, ch.Subpath...), ch.Value
		case interactivestate.Create:
			segs, val = []string{ch.ActorID}, map[string]any{"template_id": ch.TemplateID, "name": ch.Name, "role": ch.Role, "description": ch.Description, "state": ch.InitialState}
		case interactivestate.Archive, interactivestate.Restore:
			segs, val = []string{ch.ActorID}, map[string]any{"reason": ch.Reason}
		}
		out = append(out, interactivestate.Update{Op: ch.Op, Path: interactivestate.FormatPath(segs), Value: val})
	}
	return out
}

func decodeStateChangeRawArray(raw json.RawMessage) ([]json.RawMessage, error) {
	var items []json.RawMessage
	err := decodeStrictJSON(raw, &items, false)
	if err == nil && items != nil {
		return items, nil
	}
	if jsonValueKind(raw) != "string" {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("state_changes cannot be null")
	}
	var encoded string
	if err := decodeStrictJSON(raw, &encoded, false); err != nil {
		return nil, err
	}
	if encoded = strings.TrimSpace(encoded); encoded == "" {
		return nil, errors.New("state_changes string cannot be empty")
	}
	items = nil
	if err := decodeStrictJSON([]byte(encoded), &items, false); err != nil {
		return nil, fmt.Errorf("state_changes string does not contain valid array JSON: %w", err)
	}
	if items == nil {
		return nil, errors.New("state_changes string cannot contain null")
	}
	slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-turn-submission] accepted one-layer string-encoded state_changes bytes=%d", len(encoded)))
	return items, nil
}

func normalizeAndCheckStructuredInput(ch TurnStateChangeInput) (TurnStateChangeInput, error) {
	ch.Op, ch.ActorID, ch.FieldID = strings.ToLower(strings.TrimSpace(ch.Op)), strings.TrimSpace(ch.ActorID), strings.TrimSpace(ch.FieldID)
	ch.TemplateID, ch.Name, ch.Role, ch.Description, ch.Reason = strings.TrimSpace(ch.TemplateID), strings.TrimSpace(ch.Name), strings.TrimSpace(ch.Role), strings.TrimSpace(ch.Description), strings.TrimSpace(ch.Reason)
	if ch.ActorID == "" {
		return ch, errors.New("state_changes requires actor_id")
	}
	hasCreateFields := ch.TemplateID != "" || ch.Name != "" || ch.Role != "" || ch.Description != "" || ch.InitialState != nil
	hasValueFields := ch.FieldID != "" || len(ch.Subpath) > 0 || ch.Value != nil
	switch ch.Op {
	case interactivestate.Replace, interactivestate.Delta:
		if ch.FieldID == "" || ch.Value == nil {
			return ch, fmt.Errorf("%s requires field_id and a non-null value", ch.Op)
		}
		if hasCreateFields || ch.Reason != "" {
			return ch, fmt.Errorf("%s does not accept template_id, name, role, description, initial_state, or reason", ch.Op)
		}
		for i, seg := range ch.Subpath {
			if ch.Subpath[i] = strings.TrimSpace(seg); ch.Subpath[i] == "" {
				return ch, errors.New("subpath must not contain empty segments")
			}
		}
	case interactivestate.Create:
		if ch.TemplateID == "" || ch.Name == "" {
			return ch, errors.New("create requires template_id and name matching actor_id")
		}
		if hasValueFields || ch.Reason != "" {
			return ch, errors.New("create does not accept field_id, subpath, value, or reason")
		}
	case interactivestate.Archive, interactivestate.Restore:
		if ch.Reason == "" || len(ch.Reason) > maxActorArchiveReasonBytes {
			return ch, fmt.Errorf("%s requires a non-empty reason up to %d bytes", ch.Op, maxActorArchiveReasonBytes)
		}
		if hasValueFields || hasCreateFields {
			return ch, fmt.Errorf("%s accepts only op, actor_id, and reason", ch.Op)
		}
	default:
		return ch, errors.New("op must be replace, delta, create, archive, or restore")
	}
	return ch, nil
}

func decodeTurnPlanUpdate(raw json.RawMessage) (*TurnPlanUpdateInput, []TurnSubmissionDiagnostic) {
	diag := func(idx *int, code, path, expected, actual, msg string) []TurnSubmissionDiagnostic {
		return []TurnSubmissionDiagnostic{*newTurnSubmissionDiagnostic(TurnSubmissionModulePlanUpdate, idx, code, path, expected, actual, msg)}
	}
	var root map[string]json.RawMessage
	if err := decodeStrictJSON(raw, &root, false); err != nil || root == nil {
		return nil, diag(nil, TurnSubmissionDiagnosticInvalidModule, "/plan_update", "plan update object", jsonValueKind(raw), "plan_update must be an object with mode and matching content.")
	}
	if unknown := unknownKeys(root, "mode", "markdown", "sections"); len(unknown) > 0 {
		return nil, diag(nil, TurnSubmissionDiagnosticInvalidModule, "/plan_update", "only mode, markdown, and sections", strings.Join(unknown, ","), "plan_update contains unsupported fields.")
	}
	var mode string
	if modeRaw, ok := root["mode"]; !ok || decodeStrictJSON(modeRaw, &mode, false) != nil {
		return nil, diag(nil, TurnSubmissionDiagnosticInvalidPlanMode, "/plan_update/mode", "replace_document or replace_sections", jsonValueKind(modeRaw), "plan_update.mode is required and must be a string.")
	}
	update := &TurnPlanUpdateInput{Mode: strings.ToLower(strings.TrimSpace(mode))}
	switch update.Mode {
	case TurnPlanUpdateModeReplaceDocument:
		if _, ok := root["sections"]; ok {
			return nil, diag(nil, TurnSubmissionDiagnosticInvalidModule, "/plan_update/sections", "omitted for replace_document", "present", "replace_document accepts markdown only.")
		}
		if mdRaw, ok := root["markdown"]; !ok || decodeStrictJSON(mdRaw, &update.Markdown, false) != nil {
			return nil, diag(nil, TurnSubmissionDiagnosticInvalidModule, "/plan_update/markdown", "complete Markdown string", jsonValueKind(mdRaw), "replace_document requires a Markdown string.")
		}
		return update, nil
	case TurnPlanUpdateModeReplaceSections:
		if _, ok := root["markdown"]; ok {
			return nil, diag(nil, TurnSubmissionDiagnosticInvalidModule, "/plan_update/markdown", "omitted for replace_sections", "present", "replace_sections accepts sections only.")
		}
		secRaw, ok := root["sections"]
		if !ok {
			return update, diag(nil, TurnSubmissionDiagnosticInvalidModule, "/plan_update/sections", "non-empty array", "missing", "replace_sections requires at least one section update.")
		}
		var items []json.RawMessage
		if err := decodeStrictJSON(secRaw, &items, false); err != nil || len(items) == 0 {
			actual := jsonValueKind(secRaw)
			if err == nil && items != nil {
				actual = "empty array"
			}
			return update, diag(nil, TurnSubmissionDiagnosticInvalidModule, "/plan_update/sections", "non-empty array", actual, "replace_sections.sections must be a non-empty array.")
		}
		var diags []TurnSubmissionDiagnostic
		for i, item := range items {
			path := fmt.Sprintf("/plan_update/sections/%d", i)
			var secRoot map[string]json.RawMessage
			var sec TurnPlanSectionUpdate
			if err := decodeStrictJSON(item, &secRoot, false); err != nil || secRoot == nil {
				diags = append(diags, *newTurnSubmissionDiagnostic(TurnSubmissionModulePlanUpdate, intPointer(i), TurnSubmissionDiagnosticInvalidModule, path, "object with heading and markdown", jsonValueKind(item), "Each plan section update must be an object."))
			} else if len(secRoot) != 2 || secRoot["heading"] == nil || secRoot["markdown"] == nil {
				diags = append(diags, *newTurnSubmissionDiagnostic(TurnSubmissionModulePlanUpdate, intPointer(i), TurnSubmissionDiagnosticInvalidModule, path, "exactly heading and markdown", "missing or unsupported fields", "Each plan section update accepts exactly heading and markdown."))
			} else if err := decodeStrictJSON(secRoot["heading"], &sec.Heading, false); err != nil {
				diags = append(diags, *newTurnSubmissionDiagnostic(TurnSubmissionModulePlanUpdate, intPointer(i), TurnSubmissionDiagnosticInvalidModule, path+"/heading", "string", jsonValueKind(secRoot["heading"]), "Plan section heading must be a string."))
			} else if err := decodeStrictJSON(secRoot["markdown"], &sec.Markdown, false); err != nil {
				diags = append(diags, *newTurnSubmissionDiagnostic(TurnSubmissionModulePlanUpdate, intPointer(i), TurnSubmissionDiagnosticInvalidModule, path+"/markdown", "string", jsonValueKind(secRoot["markdown"]), "Plan section markdown must be a string."))
			} else {
				sec.sourceIndex = intPointer(i)
				update.Sections = append(update.Sections, sec)
			}
		}
		return update, diags
	default:
		return update, diag(nil, TurnSubmissionDiagnosticInvalidPlanMode, "/plan_update/mode", "replace_document or replace_sections", update.Mode, "plan_update.mode is not supported.")
	}
}

func applyTurnSubmissionPlanUpdate(validation TurnSubmissionContext, prepared *PreparedTurnSubmission, update *TurnPlanUpdateInput, blocked bool, diagnostics *[]TurnSubmissionDiagnostic) *TurnPlanUpdateReceipt {
	if normalizeStoryPlanningMode(validation.PlanningMode) != StoryPlanningModeEnabled || update == nil || prepared.planUpdateAccepted {
		return nil
	}
	detail := &TurnPlanUpdateReceipt{Mode: update.Mode}
	if blocked {
		return detail
	}
	switch update.Mode {
	case TurnPlanUpdateModeReplaceDocument:
		value := normalizeBranchPlanMarkdown(update.Markdown)
		if err := validateBranchPlanMarkdown(value); err != nil {
			*diagnostics = append(*diagnostics, *newTurnSubmissionDiagnostic(TurnSubmissionModulePlanUpdate, nil, TurnSubmissionDiagnosticInvalidModule, "/plan_update/markdown", fmt.Sprintf("non-empty Markdown up to %d bytes", maxBranchPlanBytes), fmt.Sprintf("%d bytes", len(value)), err.Error()))
			return detail
		}
		prepared.result.PlanUpdate, prepared.planUpdateAccepted = &value, true
	case TurnPlanUpdateModeReplaceSections:
		baseline := ""
		if prepared.result.PlanUpdate != nil {
			baseline = *prepared.result.PlanUpdate
		} else if validation.CurrentPlan != nil {
			baseline = validation.CurrentPlan.Markdown
		}
		draft, accepted, sectionErrors, err := applyBranchPlanSectionUpdates(baseline, update.Sections)
		detail.AcceptedSections = accepted
		if len(accepted) > 0 {
			prepared.result.PlanUpdate = &draft
		}
		if err != nil {
			*diagnostics = append(*diagnostics, *newTurnSubmissionDiagnostic(TurnSubmissionModulePlanUpdate, nil, TurnSubmissionDiagnosticInvalidModule, "/plan_update/sections", "existing branch plan with unique ATX H2 sections", "uneditable plan structure", err.Error()))
			return detail
		}
		for _, se := range sectionErrors {
			idx := se.Index
			*diagnostics = append(*diagnostics, *newTurnSubmissionDiagnostic(TurnSubmissionModulePlanUpdate, &idx, se.Code, fmt.Sprintf("/plan_update/sections/%d", idx), se.Expected, se.Actual, se.Message))
			if label := firstNonEmptyString(se.Heading, fmt.Sprintf("sections[%d]", idx)); !slices.Contains(detail.RejectedSections, label) {
				detail.RejectedSections = append(detail.RejectedSections, label)
			}
		}
		detail.RetrySections = append(detail.RetrySections, detail.RejectedSections...)
		detail.RetainedDraft = len(accepted) > 0 && len(detail.RejectedSections) > 0
		if len(sectionErrors) == 0 && len(update.Sections) > 0 {
			prepared.planUpdateAccepted = true
		}
	default:
		*diagnostics = append(*diagnostics, *newTurnSubmissionDiagnostic(TurnSubmissionModulePlanUpdate, nil, TurnSubmissionDiagnosticInvalidPlanMode, "/plan_update/mode", "replace_document or replace_sections", update.Mode, "plan_update.mode is not supported."))
	}
	return detail
}

func validateSubmittedChoices(values []string, configured int, terminal bool) ([]string, *TurnSubmissionDiagnostic) {
	configured = normalizeStoryChoiceCount(configured)
	if err := validateStoryChoiceCount(configured); err != nil {
		return nil, newTurnSubmissionDiagnostic(TurnSubmissionModuleChoices, nil, "invalid_choice_count_config", "", fmt.Sprintf("%d-%d", MinStoryChoiceCount, MaxStoryChoiceCount), fmt.Sprint(configured), "The story choice count configuration is invalid.")
	}
	if len(values) == 0 {
		if terminal {
			return []string{}, nil
		}
		return nil, newTurnSubmissionDiagnostic(TurnSubmissionModuleChoices, nil, TurnSubmissionDiagnosticChoiceCountMismatch, "/choices", fmt.Sprintf("exactly %d choices", configured), "0 choices", fmt.Sprintf("Non-terminal turns must submit exactly %d distinct choices.", configured))
	}
	seen, out := map[string]bool{}, make([]string, 0, len(values))
	for i, v := range values {
		c := strings.TrimSpace(v)
		path := fmt.Sprintf("/choices/%d", i)
		if c == "" {
			return nil, newTurnSubmissionDiagnostic(TurnSubmissionModuleChoices, intPointer(i), TurnSubmissionDiagnosticEmptyChoice, path, "non-empty string", "empty string", "Choices must not be empty.")
		}
		if len(c) > maxTurnSubmissionChoiceBytes {
			return nil, newTurnSubmissionDiagnostic(TurnSubmissionModuleChoices, intPointer(i), "choice_too_large", path, fmt.Sprintf("at most %d bytes", maxTurnSubmissionChoiceBytes), fmt.Sprintf("%d bytes", len(c)), "The choice text is too long.")
		}
		if key := normalizedChoiceKey(c); seen[key] {
			return nil, newTurnSubmissionDiagnostic(TurnSubmissionModuleChoices, intPointer(i), TurnSubmissionDiagnosticDuplicateChoice, path, "distinct normalized choice", c, "Choices must remain distinct after text normalization.")
		} else {
			seen[key] = true
		}
		out = append(out, c)
	}
	if terminal {
		return nil, newTurnSubmissionDiagnostic(TurnSubmissionModuleChoices, nil, TurnSubmissionDiagnosticChoiceCountMismatch, "/choices", "empty array for the declared terminal turn", fmt.Sprintf("%d choices", len(out)), "RuleResolution declared a terminal turn, so choices must be an empty array.")
	}
	if len(out) != configured {
		return nil, newTurnSubmissionDiagnostic(TurnSubmissionModuleChoices, nil, TurnSubmissionDiagnosticChoiceCountMismatch, "/choices", fmt.Sprintf("exactly %d choices", configured), fmt.Sprintf("%d choices", len(out)), fmt.Sprintf("Non-terminal turns must submit exactly %d distinct choices.", configured))
	}
	return out, nil
}

func decodeChoicesModule(raw json.RawMessage) ([]string, []TurnSubmissionDiagnostic) {
	var items []json.RawMessage
	if err := decodeStrictJSON(raw, &items, false); err != nil || items == nil {
		if err == nil {
			err = errors.New("choices cannot be null")
		}
		return nil, []TurnSubmissionDiagnostic{*newTurnSubmissionDiagnostic(TurnSubmissionModuleChoices, nil, TurnSubmissionDiagnosticInvalidModule, "/choices", "array of strings", jsonValueKind(raw), fmt.Sprintf("choices must be an array of strings: %v", err))}
	}
	if len(items) > MaxStoryChoiceCount {
		return nil, []TurnSubmissionDiagnostic{*newTurnSubmissionDiagnostic(TurnSubmissionModuleChoices, nil, "too_many_choices", "/choices", fmt.Sprintf("at most %d choices", MaxStoryChoiceCount), fmt.Sprintf("%d choices", len(items)), fmt.Sprintf("choices cannot exceed %d items.", MaxStoryChoiceCount))}
	}
	choices := make([]string, 0, len(items))
	var diags []TurnSubmissionDiagnostic
	for i, item := range items {
		var c string
		if err := decodeStrictJSON(item, &c, false); err != nil {
			diags = append(diags, *newTurnSubmissionDiagnostic(TurnSubmissionModuleChoices, intPointer(i), TurnSubmissionDiagnosticInvalidModule, fmt.Sprintf("/choices/%d", i), "string", jsonValueKind(item), "Each choice must be a string."))
		} else {
			choices = append(choices, c)
		}
	}
	if len(diags) > 0 {
		return nil, diags
	}
	return choices, nil
}

func buildTurnSubmissionReceipt(prepared *PreparedTurnSubmission, rejected map[string]bool, diagnostics []TurnSubmissionDiagnostic) TurnSubmissionReceipt {
	statusOf := func(acc, rej bool) string {
		if acc {
			return TurnSubmissionModuleAccepted
		}
		if rej {
			return TurnSubmissionModuleRejected
		}
		return TurnSubmissionModuleMissing
	}
	receipt := TurnSubmissionReceipt{
		Ready: prepared.Ready(),
		ModuleStatus: TurnSubmissionModuleStatus{
			StateChanges: statusOf(prepared.stateUpdatesAccepted, rejected[TurnSubmissionModuleStateChanges]),
			Choices:      statusOf(prepared.choicesAccepted, rejected[TurnSubmissionModuleChoices]),
			PlanUpdate:   statusOf(prepared.planUpdateAccepted, rejected[TurnSubmissionModulePlanUpdate]),
		},
	}
	for _, m := range [][2]string{
		{TurnSubmissionModuleStateChanges, receipt.ModuleStatus.StateChanges},
		{TurnSubmissionModuleChoices, receipt.ModuleStatus.Choices},
		{TurnSubmissionModulePlanUpdate, receipt.ModuleStatus.PlanUpdate},
	} {
		if m[1] != TurnSubmissionModuleAccepted {
			receipt.RetryModules = append(receipt.RetryModules, m[0])
		}
		if m[1] == TurnSubmissionModuleMissing {
			receipt.MissingModules = append(receipt.MissingModules, m[0])
		}
	}
	if len(diagnostics) > maxTurnSubmissionDiagnostics {
		receipt.DiagnosticsTruncated, diagnostics = true, diagnostics[:maxTurnSubmissionDiagnostics]
	}
	receipt.Diagnostics = diagnostics
	return receipt
}

func invalidTopLevelSubmission(code, actual, message string) TurnSubmissionInput {
	diags := make([]TurnSubmissionDiagnostic, 0, 3)
	for _, mod := range []string{TurnSubmissionModuleStateChanges, TurnSubmissionModuleChoices, TurnSubmissionModulePlanUpdate} {
		diags = append(diags, *newTurnSubmissionDiagnostic(mod, nil, code, "", "object containing state_changes and/or choices", actual, message))
	}
	return TurnSubmissionInput{Diagnostics: diags}
}

func clonePreparedTurnSubmission(current *PreparedTurnSubmission) *PreparedTurnSubmission {
	if current == nil {
		return &PreparedTurnSubmission{result: TurnResult{StateUpdates: []interactivestate.Update{}, Choices: []string{}}}
	}
	return &PreparedTurnSubmission{
		result: current.TurnResult(), stateUpdatesAccepted: current.stateUpdatesAccepted,
		choicesAccepted: current.choicesAccepted, planUpdateAccepted: current.planUpdateAccepted, planUpdateStarted: current.planUpdateStarted,
	}
}

func cloneStringPointer(value *string) *string {
	if value == nil {
		return nil
	}
	v := *value
	return &v
}

func decodeStrictJSON(data []byte, target any, useNumber bool) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if useNumber {
		dec.UseNumber()
	}
	if err := dec.Decode(target); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return errors.New("multiple JSON values")
		}
		return err
	}
	return nil
}

func unknownKeys(m map[string]json.RawMessage, allowed ...string) (unknown []string) {
	for k := range m {
		if !slices.Contains(allowed, k) {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	return unknown
}

func newTurnSubmissionDiagnostic(module string, index *int, code, path, expected, actual, message string) *TurnSubmissionDiagnostic {
	return &TurnSubmissionDiagnostic{
		Module: module, Index: index, Code: code, Severity: turnSubmissionSeverityError,
		Path: path, Expected: trimBytes(expected, maxTurnSubmissionDiagnosticMessage),
		Actual: trimBytes(actual, maxTurnSubmissionDiagnosticMessage), Retryable: true,
		Message: trimBytes(message, maxTurnSubmissionDiagnosticMessage),
	}
}

func intPointer(v int) *int { return &v }

func jsonValueKind(raw []byte) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return "empty"
	}
	switch trimmed[0] {
	case '{':
		return "object"
	case '[':
		return "array"
	case '"':
		return "string"
	case 'n':
		return "null"
	case 't', 'f':
		return "bool"
	default:
		return "number or invalid JSON"
	}
}

func turnSubmissionAllowedFields(template ActorStateTemplate) []string {
	limit := min(len(template.Fields), maxTurnSubmissionAllowedFields)
	fields := make([]string, limit)
	for i := 0; i < limit; i++ {
		fields[i] = actorStateFieldID(template.Fields[i])
	}
	return fields
}
