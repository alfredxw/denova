package interactive

import (
	"encoding/json"
	"fmt"
	"strings"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	interactivestate "denova/internal/interactive/state"
)

const (
	StoryEventTypeMeta                             = "meta"
	StoryEventTypePlayerInput                      = "player_input_accepted"
	StoryEventTypeTurnDraft                        = "turn_draft"
	StoryEventTypeTurnInterrupted                  = "turn_interrupted"
	StoryEventTypeTurnAbandoned                    = "turn_abandoned"
	StoryEventTypeModelContextBatch                = "model_context_batch"
	StoryEventTypeModelContextProviderContinuation = "model_context_provider_continuation"
	StoryEventTypeTurn                             = "turn"
	StoryEventTypeStateDelta                       = "state_delta"
	StoryEventTypeBranch                           = "branch"
	StoryEventTypeHotChoices                       = "hot_choices"
	StoryEventTypeTurnVersionSelected              = "turn_version_selected"
	StoryEventTypeTurnPresentationRevised          = "turn_presentation_revised"
	StoryEventTypeTurnBackgroundRevised            = "turn_background_revised"
	StoryEventTypeTurnNarrativeRevised             = "turn_narrative_revised"
	StoryEventTypeTurnDisplayAppended              = "turn_display_appended"
	StoryEventTypeTurnStateRevised                 = "turn_state_revised"
	StoryEventTypeStoryConfigUpdated               = "story_config_updated"
	StoryEventTypeBranchSwitched                   = "branch_switched"
	StoryEventTypeBranchArchived                   = "branch_archived"
	StoryEventTypeBranchHeadMoved                  = "branch_head_moved"
	StoryEventTypeBranchPlanUpdated                = "branch_plan_updated"
	StoryEventTypeBranchPlanRevised                = "branch_plan_revised"

	stateOpSchemaVersion = 2
)

var persistedStoryEventModelContextChanges = map[string]bool{
	StoryEventTypeExtensionRecord:                  false,
	StoryEventTypePlayerInput:                      true,
	StoryEventTypeTurnDraft:                        false,
	StoryEventTypeTurnInterrupted:                  true,
	StoryEventTypeTurnAbandoned:                    true,
	StoryEventTypeModelContextBatch:                true,
	StoryEventTypeModelContextProviderContinuation: false,
	StoryEventTypeTurn:                             true,
	StoryEventTypeStateDelta:                       true,
	StoryEventTypeBranch:                           true,
	StoryEventTypeHotChoices:                       false,
	StoryEventTypeTurnVersionSelected:              true,
	StoryEventTypeTurnBackgroundRevised:            true,
	StoryEventTypeTurnPresentationRevised:          true,
	StoryEventTypeTurnNarrativeRevised:             true,
	StoryEventTypeTurnDisplayAppended:              false,
	StoryEventTypeTurnStateRevised:                 true,
	StoryEventTypeStoryConfigUpdated:               true,
	StoryEventTypeBranchSwitched:                   false,
	StoryEventTypeBranchArchived:                   false,
	StoryEventTypeBranchHeadMoved:                  true,
	StoryEventTypeBranchPlanUpdated:                false,
	StoryEventTypeBranchPlanRevised:                true,
}

func storyEventChangesModelContext(eventType string) (bool, error) {
	v, ok := persistedStoryEventModelContextChanges[eventType]
	if !ok {
		return false, fmt.Errorf("unknown story event type: %q", eventType)
	}
	return v, nil
}

type StoryEventEnvelope struct {
	V        int    `json:"v"`
	Type     string `json:"type"`
	ID       string `json:"id,omitempty"`
	ParentID any    `json:"parent_id,omitempty"`
	BranchID string `json:"branch_id,omitempty"`
	Ts       string `json:"ts,omitempty"`
}

type StoryEventRecord struct {
	Envelope StoryEventEnvelope
	Raw      map[string]any
}

func decodeStoryEventRecord(data []byte) (StoryEventRecord, error) {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return StoryEventRecord{}, err
	}
	return mapToStoryEventRecord(raw)
}

func decodeAndValidateRecord[T any](raw map[string]any, validate func(T) error) error {
	var event T
	if err := mapToStruct(raw, &event); err != nil {
		return err
	}
	return validate(event)
}

func mapToStoryEventRecord(raw map[string]any) (StoryEventRecord, error) {
	if raw == nil {
		return StoryEventRecord{}, fmt.Errorf("story event payload is empty")
	}
	var env StoryEventEnvelope
	if err := mapToStruct(raw, &env); err != nil {
		return StoryEventRecord{}, err
	}
	if err := validateStoryEventEnvelope(env); err != nil {
		return StoryEventRecord{}, err
	}
	var err error
	switch env.Type {
	case StoryEventTypeExtensionRecord:
		err = decodeAndValidateRecord(raw, func(e extensionRecordEvent) error { return validateExtensionRecord(e.ExtensionRecord) })
	case StoryEventTypeTurn:
		err = decodeAndValidateRecord(raw, func(t TurnEvent) error {
			if _, err := normalizeResolvedPlayerInputContexts(t.ResolvedPlayerInputContexts, t.BranchID, t.PlayerInputID, t.ConsumedPlayerInputIDs); err != nil {
				return err
			}
			if t.StateDelta != nil {
				return validateStateDelta(*t.StateDelta, false)
			}
			return nil
		})
	case StoryEventTypeModelContextProviderContinuation:
		err = decodeAndValidateRecord(raw, func(e modelContextProviderContinuationEvent) error { _, err := normalizeModelContextProviderContinuationEvent(e); return err })
	case StoryEventTypeStateDelta:
		err = decodeAndValidateRecord(raw, func(d StateDeltaEvent) error {
			return validateStateDelta(StateDelta{SchemaVersion: d.SchemaVersion, Ops: d.Ops, ActorOps: d.ActorOps}, false)
		})
	case StoryEventTypeTurnVersionSelected:
		err = decodeAndValidateRecord(raw, validateTurnVersionSelection)
	case StoryEventTypeTurnStateRevised:
		err = decodeAndValidateRecord(raw, func(r TurnStateRevisedEvent) error {
			if r.StateDelta != nil {
				return validateStateDelta(*r.StateDelta, false)
			}
			return nil
		})
	case StoryEventTypeModelContextBatch:
		err = decodeAndValidateRecord(raw, func(b ModelContextBatchEvent) error { _, err := normalizeModelContextBatchEvent(b); return err })
	case StoryEventTypePlayerInput:
		err = decodeAndValidateRecord(raw, func(i PlayerInputAcceptedEvent) error { _, err := normalizePlayerInputAcceptedEvent(i); return err })
	case StoryEventTypeTurnDraft:
		err = decodeAndValidateRecord(raw, func(e TurnDraftEvent) error { return validateTurnDraft(e.Draft) })
	case StoryEventTypeTurnInterrupted:
		err = decodeAndValidateRecord(raw, validateTurnInterruptedEvent)
	case StoryEventTypeTurnAbandoned:
		err = decodeAndValidateRecord(raw, validateTurnAbandonedEvent)
	case StoryEventTypeBranchPlanUpdated, StoryEventTypeBranchPlanRevised:
		err = decodeAndValidateRecord(raw, func(e BranchPlanUpdatedEvent) error {
			if strings.TrimSpace(e.TurnID) == "" {
				return fmt.Errorf("branch plan update must reference its latest turn")
			}
			if env.Type == StoryEventTypeBranchPlanUpdated && strings.TrimSpace(e.ParentID) != strings.TrimSpace(e.TurnID) {
				return fmt.Errorf("agent branch plan update must reference its owning turn")
			}
			if err := validateBranchPlanMarkdown(e.Markdown); err != nil {
				return err
			}
			if env.Type == StoryEventTypeBranchPlanRevised {
				if strings.TrimSpace(e.ParentID) == "" {
					return fmt.Errorf("creator branch plan revision must reference the current branch head")
				}
				return validateEditableBranchPlanMarkdown(e.Markdown)
			}
			return nil
		})
	}
	if err != nil {
		return StoryEventRecord{}, err
	}
	return StoryEventRecord{Envelope: env, Raw: raw}, nil
}

func storyEventRecordForWrite(event any) (StoryEventRecord, error) {
	data, err := json.Marshal(event)
	if err != nil {
		return StoryEventRecord{}, err
	}
	rec, err := decodeStoryEventRecord(data)
	if err != nil {
		return StoryEventRecord{}, err
	}
	var delta *StateDelta
	switch rec.Envelope.Type {
	case StoryEventTypeTurn:
		var t TurnEvent
		if err := mapToStruct(rec.Raw, &t); err != nil {
			return StoryEventRecord{}, err
		}
		delta = t.StateDelta
	case StoryEventTypeStateDelta:
		var d StateDeltaEvent
		if err := mapToStruct(rec.Raw, &d); err != nil {
			return StoryEventRecord{}, err
		}
		delta = &StateDelta{SchemaVersion: d.SchemaVersion, Ops: d.Ops, ActorOps: d.ActorOps}
	case StoryEventTypeTurnStateRevised:
		var r TurnStateRevisedEvent
		if err := mapToStruct(rec.Raw, &r); err != nil {
			return StoryEventRecord{}, err
		}
		delta = r.StateDelta
	}
	if delta != nil {
		if err := validateStateDelta(*delta, true); err != nil {
			return StoryEventRecord{}, fmt.Errorf("validate state delta for write (%s): %w", rec.Envelope.Type, err)
		}
	}
	return rec, nil
}

func validateStoryMeta(meta StoryMeta) error {
	meta = normalizeStoryMeta(meta)
	if meta.Type != StoryEventTypeMeta || meta.V <= 0 || meta.V > schemaVersion {
		return fmt.Errorf("invalid story meta type=%q version=%d", meta.Type, meta.V)
	}
	if strings.TrimSpace(meta.StoryID) == "" || strings.TrimSpace(meta.CurrentBranch) == "" || len(meta.Branches) == 0 {
		return fmt.Errorf("story meta is missing story_id, current_branch, or branches")
	}
	for branchID, branch := range meta.Branches {
		if branch.RuntimeConfig == nil {
			if branch.RuntimeConfigRevision != 0 {
				return fmt.Errorf("branch %q has runtime config revision without config", branchID)
			}
			continue
		}
		if branch.RuntimeConfigRevision == 0 {
			return fmt.Errorf("branch %q runtime config revision is missing", branchID)
		}
		if err := conversationconfig.ValidateShape(*branch.RuntimeConfig, config.AgentKindInteractiveStory); err != nil {
			return fmt.Errorf("branch %q runtime config: %w", branchID, err)
		}
	}
	if meta.ReplyTargetChars <= 0 {
		return fmt.Errorf("invalid reply_target_chars: %d", meta.ReplyTargetChars)
	}
	for _, err := range []error{
		validateStoryChoiceCount(meta.ChoiceCount),
		validateStoryPlanningMode(meta.PlanningMode),
		validateStoryProtagonist(meta.Protagonist),
		validateStorySpeechSettings(meta.SpeechSettings),
		validateStoryCheckSettings(meta.CheckSettings),
	} {
		if err != nil {
			return err
		}
	}
	if meta.ImageSettings.Mode != StoryImageModeManual && meta.ImageSettings.Mode != StoryImageModeInterval {
		return fmt.Errorf("invalid image mode: %q", meta.ImageSettings.Mode)
	}
	if meta.ImageSettings.IntervalTurns <= 0 || strings.TrimSpace(meta.ImageSettings.PresetID) == "" {
		return fmt.Errorf("invalid image settings: interval=%d preset=%q", meta.ImageSettings.IntervalTurns, meta.ImageSettings.PresetID)
	}
	switch meta.Opening.Mode {
	case StoryOpeningModeAI:
	case StoryOpeningModePreset:
		if strings.TrimSpace(meta.Opening.PresetText) == "" {
			return fmt.Errorf("preset opening text is required")
		}
	case StoryOpeningModeCustom:
		if strings.TrimSpace(meta.Opening.CustomText) == "" {
			return fmt.Errorf("custom opening text is required")
		}
	default:
		return fmt.Errorf("invalid opening mode: %q", meta.Opening.Mode)
	}
	return nil
}

func validateStoryEventEnvelope(env StoryEventEnvelope) error {
	if env.V <= 0 || env.V > schemaVersion {
		return fmt.Errorf("unsupported story event schema version: %d", env.V)
	}
	if _, err := storyEventChangesModelContext(env.Type); err != nil {
		return err
	}
	if strings.TrimSpace(env.ID) == "" || strings.TrimSpace(env.BranchID) == "" || strings.TrimSpace(env.Ts) == "" {
		return fmt.Errorf("story event missing required id, branch_id, or ts: type=%s id=%s", env.Type, env.ID)
	}
	return nil
}

func validateTurnVersionSelection(sel TurnVersionSelectionEvent) error {
	if strings.TrimSpace(sel.ReplacedTurnID) == "" || strings.TrimSpace(sel.SelectedTurnID) == "" {
		return fmt.Errorf("turn version selection requires replaced_turn_id and selected_turn_id")
	}
	if strings.TrimSpace(sel.ProjectedHeadID) == "" || strings.TrimSpace(sel.ParentID) != strings.TrimSpace(sel.ProjectedHeadID) {
		return fmt.Errorf("turn version selection projected_head_id must match parent_id")
	}
	seenSrc, seenProj := make(map[string]bool, len(sel.ProjectedEvents)), make(map[string]bool, len(sel.ProjectedEvents))
	for _, p := range sel.ProjectedEvents {
		src, proj := strings.TrimSpace(p.SourceID), strings.TrimSpace(p.ProjectedID)
		if src == "" || proj == "" || strings.TrimSpace(p.EventType) == "" || seenSrc[src] || seenProj[proj] {
			return fmt.Errorf("invalid or duplicate turn version suffix projection")
		}
		seenSrc[src], seenProj[proj] = true, true
	}
	return nil
}

func newStateDeltaWithActorOps(ops []interactivestate.Op, actorOps []ActorStateOp) StateDelta {
	return StateDelta{SchemaVersion: stateOpSchemaVersion, Ops: ops, ActorOps: actorOps}
}

func newStateDeltaEvent(id, parentID, branchID, ts string, ops []interactivestate.Op) StateDeltaEvent {
	return newStateDeltaEventWithActorOps(id, parentID, branchID, ts, ops, nil)
}

func newStateDeltaEventWithActorOps(id, parentID, branchID, ts string, ops []interactivestate.Op, actorOps []ActorStateOp) StateDeltaEvent {
	return StateDeltaEvent{
		V: schemaVersion, Type: StoryEventTypeStateDelta, ID: id, ParentID: parentID, BranchID: branchID, Ts: ts,
		SchemaVersion: stateOpSchemaVersion, Ops: ops, ActorOps: actorOps,
	}
}

func validateStateDelta(delta StateDelta, forWrite bool) error {
	if delta.SchemaVersion < 0 || delta.SchemaVersion > stateOpSchemaVersion {
		return fmt.Errorf("unsupported state delta schema version: %d", delta.SchemaVersion)
	}
	for _, op := range delta.Ops {
		if err := validateStateOp(op); err != nil {
			return err
		}
		if forWrite && strings.TrimSpace(op.Op) == "set" && op.Value == nil {
			return fmt.Errorf("state op set requires value: path=%s", op.Path)
		}
	}
	for _, op := range delta.ActorOps {
		if err := validateActorStateOp(op); err != nil {
			return err
		}
		if forWrite && strings.TrimSpace(op.Op) == "set" && op.Value == nil {
			return fmt.Errorf("actor state op set requires value: actor_id=%s field_id=%s", op.ActorID, op.FieldID)
		}
	}
	return nil
}

func validateActorStateOp(op ActorStateOp) error {
	switch strings.TrimSpace(op.Op) {
	case "set", "inc", "unset":
	default:
		return fmt.Errorf("unknown actor state op: %q", op.Op)
	}
	if normalizeStatePanelActorID(op.ActorID) == "" || normalizeActorStateFieldName(op.FieldID) == "" {
		return fmt.Errorf("actor state op requires actor_id and field_id")
	}
	return nil
}

func validateStateOp(op interactivestate.Op) error {
	opName := strings.TrimSpace(op.Op)
	switch opName {
	case "set", "merge", "push", "pull", "inc", "unset":
	default:
		return fmt.Errorf("unknown state op: %q", op.Op)
	}
	path := strings.TrimSpace(op.Path)
	if path == "" || strings.HasPrefix(path, ".") || strings.HasSuffix(path, ".") || strings.Contains(path, "..") {
		return fmt.Errorf("invalid state op path: %q", op.Path)
	}
	return nil
}
