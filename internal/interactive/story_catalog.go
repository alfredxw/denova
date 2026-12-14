package interactive

import (
	"context"
	interactivestate "denova/internal/interactive/state"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/conversationjournal"
	"denova/internal/style"
)

func (s *Store) withStoryMutation(storyID string, fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	release, err := s.acquireStoryMutationLeaseLocked(storyID)
	if err != nil {
		return err
	}
	defer release()
	return fn()
}

func (s *Store) appendAndSyncLocked(storyID string, meta StoryMeta, events ...any) error {
	if err := s.appendStoryTransactionLocked(storyID, meta, events...); err != nil {
		return err
	}
	return s.syncStorySummaryLocked(storyID)
}

func initSchemaStatusForPolicy(reqInit *StateSchemaInitializationStatus, policy *StoryStateSchemaPolicy, now string) *StateSchemaInitializationStatus {
	if reqInit != nil {
		init := *reqInit
		init.UpdatedAt = now
		if init.Status == StateSchemaInitializationReady {
			init.CompletedAt = now
		}
		return &init
	}
	if storyStateSchemaPolicyRequiresOpeningDraft(policy) {
		return &StateSchemaInitializationStatus{Mode: policy.Mode, Status: StateSchemaInitializationWaitingOpening, BaseRevision: 1, UpdatedAt: now}
	}
	return &StateSchemaInitializationStatus{Mode: StoryStateSchemaModeFixedTemplate, Status: StateSchemaInitializationReady, Outcome: "fixed", BaseRevision: 1, TargetRevision: 1, CompletedAt: now, UpdatedAt: now}
}

func (s *Store) Index() (Index, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readIndexLocked()
}

func (s *Store) SelectStory(storyID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	storyID = strings.TrimSpace(storyID)
	index, err := s.readIndexLocked()
	if err != nil {
		return err
	}
	for _, st := range index.Stories {
		if st.ID != storyID {
			continue
		}
		if st.Preview {
			return fmt.Errorf("preview Stories are available only through their extension test journey")
		}
		if index.CurrentStoryID == storyID {
			return nil
		}
		if prev := strings.TrimSpace(index.CurrentStoryID); prev != "" {
			if err := s.evictStoryJournalLocked(prev); err != nil {
				slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-story] flush index on story switch failed story_id=%s error=%v", prev, err))
			}
		}
		index.CurrentStoryID = storyID
		return s.writeIndexLocked(index)
	}
	return fmt.Errorf("story not found: %s", storyID)
}

func (s *Store) CreateStory(req CreateStoryRequest) (StorySummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.storyDir(), 0o755); err != nil {
		return StorySummary{}, err
	}
	index, err := s.readIndexLocked()
	if err != nil {
		return StorySummary{}, err
	}
	title, titleSource := strings.TrimSpace(req.Title), StoryTitleSourceUser
	if title == "" {
		title, titleSource = defaultStoryTitle(index.Stories), StoryTitleSourcePending
	}
	planningMode := strings.ToLower(strings.TrimSpace(req.PlanningMode))
	if planningMode != "" {
		if err := validateStoryPlanningMode(planningMode); err != nil {
			return StorySummary{}, err
		}
	}
	if err := validateStorySpeechSettings(req.SpeechSettings); err != nil {
		return StorySummary{}, err
	}
	if err := validateStoryCheckSettings(req.CheckSettings); err != nil {
		return StorySummary{}, err
	}
	presSettings, err := s.resolveStoryPresentationSettings(req.PresentationSettings, nil)
	if err != nil {
		return StorySummary{}, err
	}
	protagonist := normalizeStoryProtagonist(req.Protagonist)
	if err := validateStoryProtagonist(protagonist); err != nil {
		return StorySummary{}, err
	}
	now, policy := time.Now().UTC().Format(time.RFC3339Nano), cloneStoryStateSchemaPolicy(req.StateSchemaPolicy)
	refs := cloneStoryDirectorModuleRefs(req.ModuleRefs)
	if refs == nil {
		d := DefaultStoryDirectorModuleRefs()
		refs = &d
	}
	story := StorySummary{
		Preview: req.Preview, ID: newID("st"), Title: title, TitleSource: titleSource, Origin: strings.TrimSpace(req.Origin),
		Protagonist: protagonist, StoryTellerID: firstNonEmptyString(req.StoryTellerID, style.DefaultID),
		PlanningTemplateID: normalizedGamePlanningTemplateID(req.PlanningTemplateID), PlanningMode: normalizeStoryPlanningMode(planningMode),
		ModuleRefs: refs, ReplyTargetChars: normalizeStoryReplyTargetChars(req.ReplyTargetChars), ChoiceCount: normalizeStoryChoiceCount(req.ChoiceCount),
		Opening: normalizeStoryOpeningConfig(req.Opening), ImageSettings: normalizeStoryImageSettings(req.ImageSettings),
		CheckSettings: normalizeStoryCheckSettings(req.CheckSettings), SpeechSettings: normalizeStorySpeechSettings(req.SpeechSettings),
		PresentationSettings: presSettings, StateSchemaPolicy: cloneStoryStateSchemaPolicy(policy), CreatedAt: now, UpdatedAt: now, Branches: 1,
	}
	if err := validateStoryChoiceCount(story.ChoiceCount); err != nil {
		return StorySummary{}, err
	}
	meta := StoryMeta{
		Preview: req.Preview, V: schemaVersion, Type: StoryEventTypeMeta, StoryID: story.ID, Title: story.Title, TitleSource: story.TitleSource,
		Origin: story.Origin, Protagonist: story.Protagonist, StoryTellerID: story.StoryTellerID, PlanningTemplateID: story.PlanningTemplateID,
		PlanningMode: story.PlanningMode, ModuleRefs: cloneStoryDirectorModuleRefs(story.ModuleRefs), ReplyTargetChars: story.ReplyTargetChars,
		ChoiceCount: story.ChoiceCount, Opening: story.Opening, ImageSettings: story.ImageSettings, CheckSettings: story.CheckSettings,
		SpeechSettings: story.SpeechSettings, PresentationSettings: NormalizeStoryPresentationSettings(story.PresentationSettings),
		StateSchemaPolicy: cloneStoryStateSchemaPolicy(policy), InitialTraitRolls: append([]InitialActorTraitRoll(nil), req.InitialTraitRolls...),
		CurrentBranch: "main", Branches: map[string]BranchMeta{"main": {CreatedAt: now}}, CreatedAt: now, UpdatedAt: now,
		StateSchemaInitialization: initSchemaStatusForPolicy(req.StateSchemaInitialization, policy, now),
	}
	if req.RuntimeConfig != nil {
		if err := conversationconfig.ValidateShape(*req.RuntimeConfig, config.AgentKindInteractiveStory); err != nil {
			return StorySummary{}, err
		}
		v := *req.RuntimeConfig
		b := meta.Branches["main"]
		b.RuntimeConfig, b.RuntimeConfigRevision = &v, 1
		meta.Branches["main"] = b
	}
	actorState, trpg := StoryDirectorActorStateSystem{}, StoryDirectorTRPGSystem{}
	if req.ActorState != nil {
		actorState = *req.ActorState
	} else if strings.TrimSpace(s.novaDir) != "" {
		d := s.storyDirectorForMeta(meta)
		actorState, trpg = d.ActorState, d.TRPGSystem
	}
	if req.TRPGSystem != nil {
		trpg = *req.TRPGSystem
	}
	if !actorStateEmpty(actorState) {
		actorState = applyStoryProtagonistToActorState(actorState, protagonist)
		if err := validateActorStateSystem(actorState); err != nil {
			return StorySummary{}, fmt.Errorf("invalid state system for story creation: %w", err)
		}
		meta.ActorStateSchema = FreezeActorStateSchemaWithRules(actorState, trpg, len(req.InitialStateOps) > 0)
		if req.ActorStateAdaptation != nil {
			rec := *req.ActorStateAdaptation
			meta.ActorStateSchema.Adaptation = &rec
		}
	}
	if storyStateSchemaPolicyRequiresOpeningDraft(policy) && meta.ActorStateSchema == nil {
		return StorySummary{}, fmt.Errorf("state schema policy requires a freezable base state system")
	}
	initOps := normalizeStateOps(req.InitialStateOps)
	var genOps []interactivestate.Op
	var initActorOps []ActorStateOp
	if meta.ActorStateSchema != nil && !storyStateSchemaPolicyRequiresOpeningDraft(policy) {
		if genOps, initActorOps, err = BuildActorStateInitialChanges(meta.ActorStateSchema.System, req.InitialTraitRolls); err != nil {
			return StorySummary{}, err
		}
	}
	initOps, initActorOps = normalizeStateOps(append(initOps, genOps...)), normalizeActorStateOps(initActorOps)
	if len(initOps) > 0 || len(initActorOps) > 0 {
		for _, op := range initOps {
			if err := validateStateOp(op); err != nil {
				return StorySummary{}, err
			}
		}
		b := meta.Branches["main"]
		b.Head = newID("sd")
		meta.Branches["main"] = b
		story.Events = 1
	}
	if policy == nil {
		story.StateSchemaPolicy, meta.StateSchemaPolicy = fixedStoryStateSchemaPolicy(), fixedStoryStateSchemaPolicy()
	}
	normalizeFixedStoryStateSchemaInitialization(&meta)
	if err := validateStoryMeta(meta); err != nil {
		return StorySummary{}, err
	}
	events := []any{meta}
	if len(initOps) > 0 || len(initActorOps) > 0 {
		events = append(events, newStateDeltaEventWithActorOps(meta.Branches["main"].Head, "", "main", now, initOps, initActorOps))
	}
	if err := writeJSONL(s.storyPath(story.ID), events); err != nil {
		return StorySummary{}, err
	}
	if !story.Preview {
		index.CurrentStoryID = story.ID
	}
	index.Stories = append(index.Stories, story)
	return story, s.writeIndexLocked(index)
}

func (s *Store) UpdateStory(storyID string, req UpdateStoryRequest) (StorySummary, error) {
	var summary StorySummary
	err := s.withStoryMutation(storyID, func() error {
		meta, snapshot, err := s.boundedStorySnapshotWithLimitLocked(storyID, "", 1)
		if err != nil {
			return err
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		var fields []string
		var appended []any
		if title := strings.TrimSpace(req.Title); title != "" {
			meta.Title, meta.TitleSource = title, StoryTitleSourceUser
			fields = append(fields, "title", "title_source")
		}
		if req.Origin != nil {
			meta.Origin = strings.TrimSpace(*req.Origin)
			fields = append(fields, "origin")
		}
		if req.Protagonist != nil {
			if snapshot.TurnCount > 0 {
				return fmt.Errorf("the protagonist cannot be changed after the first turn")
			}
			p := normalizeStoryProtagonist(*req.Protagonist)
			if err := validateStoryProtagonist(p); err != nil {
				return err
			}
			meta.Protagonist = p
			fields = append(fields, "protagonist")
			if meta.ActorStateSchema != nil {
				meta.ActorStateSchema = normalizeActorStateSchemaSnapshot(meta.ActorStateSchema)
				meta.ActorStateSchema.System = applyStoryProtagonistToActorState(meta.ActorStateSchema.System, p)
			}
			if req.StateSchemaPolicy == nil && p.Name != "" && getPath(snapshot.State, actorStateActorPath(DefaultActorID, "id")) != nil {
				b := meta.Branches[meta.CurrentBranch]
				prev, did := b.Head, newID("sd")
				b.Head = did
				meta.Branches[meta.CurrentBranch] = b
				appended = append(appended, newStateDeltaEvent(did, prev, meta.CurrentBranch, now, []interactivestate.Op{{Op: "set", Path: actorStateActorPath(DefaultActorID, "name"), Value: trimBytes(p.Name, 128), Reason: "story protagonist selected"}}))
			}
		}
		if tid := strings.TrimSpace(req.StoryTellerID); tid != "" {
			if meta.StoryTellerID != tid {
				meta.NarrativeStyleOverrides = nil
			}
			meta.StoryTellerID = tid
			fields = append(fields, "story_teller_id", "narrative_style_overrides")
		}
		if req.NarrativeStyleOverrides != nil {
			if err := validateNarrativeStyleOverrides(req.NarrativeStyleOverrides, meta.StoryTellerID); err != nil {
				return err
			}
			meta.NarrativeStyleOverrides = cloneNarrativeStyleOverrides(req.NarrativeStyleOverrides)
			if len(meta.NarrativeStyleOverrides.Slots) == 0 {
				meta.NarrativeStyleOverrides = nil
			}
			if strings.TrimSpace(req.StoryTellerID) == "" {
				fields = append(fields, "narrative_style_overrides")
			}
		}
		if ptid := NormalizeGamePlanningTemplateID(req.PlanningTemplateID); ptid != "" {
			meta.PlanningTemplateID = ptid
			fields = append(fields, "planning_template_id")
		}
		if req.ModuleRefs != nil {
			meta.ModuleRefs = cloneStoryDirectorModuleRefs(req.ModuleRefs)
			fields = append(fields, "module_refs")
		}
		if req.PlanningMode != nil {
			mode := strings.ToLower(strings.TrimSpace(*req.PlanningMode))
			if err := validateStoryPlanningMode(mode); err != nil {
				return err
			}
			meta.PlanningMode = mode
			fields = append(fields, "planning_mode")
		}
		if req.ReplyTargetChars != nil {
			if *req.ReplyTargetChars <= 0 {
				return fmt.Errorf("reply target chars must be positive")
			}
			meta.ReplyTargetChars = *req.ReplyTargetChars
			fields = append(fields, "reply_target_chars")
		}
		if req.ChoiceCount != nil {
			if err := validateStoryChoiceCount(*req.ChoiceCount); err != nil {
				return err
			}
			meta.ChoiceCount = *req.ChoiceCount
			fields = append(fields, "choice_count")
		}
		if req.Opening != nil {
			meta.Opening = normalizeStoryOpeningConfig(*req.Opening)
			fields = append(fields, "opening")
		}
		if req.ImageSettings != nil {
			meta.ImageSettings = normalizeStoryImageSettings(*req.ImageSettings)
			fields = append(fields, "image_settings")
		}
		if req.PresentationSettings != nil {
			if meta.PresentationSettings, err = s.resolveStoryPresentationSettings(req.PresentationSettings, meta.PresentationSettings); err != nil {
				return err
			}
			fields = append(fields, "presentation_settings")
		}
		if req.SpeechSettings != nil {
			if err := validateStorySpeechSettings(*req.SpeechSettings); err != nil {
				return err
			}
			meta.SpeechSettings = normalizeStorySpeechSettings(*req.SpeechSettings)
			fields = append(fields, "speech_settings")
		}
		if req.CheckSettings != nil {
			if err := validateStoryCheckSettings(*req.CheckSettings); err != nil {
				return err
			}
			meta.CheckSettings = normalizeStoryCheckSettings(*req.CheckSettings)
			fields = append(fields, "check_settings")
		}
		if req.StateSchemaPolicy != nil {
			if snapshot.TurnCount > 0 || len(meta.Branches) != 1 {
				return fmt.Errorf("state schema policy cannot be modified after Turn 1 or branching")
			}
			policy := NormalizeStoryStateSchemaPolicy(*req.StateSchemaPolicy)
			if (req.ActorState == nil || actorStateEmpty(*req.ActorState)) && storyStateSchemaPolicyRequiresOpeningDraft(&policy) {
				return fmt.Errorf("state schema policy requires a freezable base state system")
			}
			meta.StateSchemaPolicy = &policy
			trpg := StoryDirectorTRPGSystem{}
			if req.TRPGSystem != nil {
				trpg = *req.TRPGSystem
			}
			if req.ActorState == nil || actorStateEmpty(*req.ActorState) {
				meta.ActorStateSchema = nil
			} else {
				if err := validateActorStateSystem(*req.ActorState); err != nil {
					return fmt.Errorf("invalid state system for story update: %w", err)
				}
				meta.ActorStateSchema = FreezeActorStateSchemaWithRules(applyStoryProtagonistToActorState(*req.ActorState, meta.Protagonist), trpg, false)
			}
			meta.StateSchemaInitialization = initSchemaStatusForPolicy(req.StateSchemaInitialization, &policy, now)
			b := meta.Branches[meta.CurrentBranch]
			prevHead := b.Head
			b.Head = ""
			meta.Branches[meta.CurrentBranch] = b
			appended = append(appended, BranchHeadMovedEvent{V: schemaVersion, Type: StoryEventTypeBranchHeadMoved, ID: newID("bhm"), BranchID: meta.CurrentBranch, Ts: now, PreviousHead: prevHead, StateCheckpoint: initialStoryState(), Reason: "state_schema_reinitialized"})
			if meta.ActorStateSchema != nil && !storyStateSchemaPolicyRequiresOpeningDraft(&policy) {
				ops, aOps, err := BuildActorStateInitialChanges(meta.ActorStateSchema.System, meta.InitialTraitRolls)
				if err != nil {
					return err
				}
				if ops, aOps = normalizeStateOps(ops), normalizeActorStateOps(aOps); len(ops) > 0 || len(aOps) > 0 {
					b.Head = newID("sd")
					meta.Branches[meta.CurrentBranch] = b
					appended = append(appended, newStateDeltaEventWithActorOps(b.Head, "", meta.CurrentBranch, now, ops, aOps))
				}
			}
			fields = append(fields, "state_schema_policy", "actor_state_schema", "state_schema_initialization")
		}
		meta.UpdatedAt = now
		cfgEv := StoryConfigUpdatedEvent{V: schemaVersion, Type: StoryEventTypeStoryConfigUpdated, ID: newID("scu"), ParentID: meta.Branches[meta.CurrentBranch].Head, BranchID: meta.CurrentBranch, Ts: now, Fields: fields}
		if err := s.appendStoryTransactionLocked(storyID, meta, append([]any{cfgEv}, appended...)...); err != nil {
			return err
		}
		if req.NarrativeStyleOverrides != nil {
			slog.Info("Updated story narrative rules", "story_id", storyID, "style_id", meta.StoryTellerID, "adjusted_slots", len(req.NarrativeStyleOverrides.Slots))
		}
		summary, err = s.publishStorySummaryLocked(storyID)
		return err
	})
	return summary, err
}

func (s *Store) DeleteStory(storyID string) error {
	return s.withStoryMutation(storyID, func() error {
		index, err := s.readIndexLocked()
		if err != nil {
			return err
		}
		next, removed := index.Stories[:0], false
		for _, st := range index.Stories {
			if st.ID == storyID {
				removed = true
			} else {
				next = append(next, st)
			}
		}
		if !removed {
			return fmt.Errorf("story not found: %s", storyID)
		}
		index.Stories = next
		if index.CurrentStoryID == storyID {
			index.CurrentStoryID = ""
			for _, cand := range index.Stories {
				if !cand.Preview {
					index.CurrentStoryID = cand.ID
					break
				}
			}
		}
		if err := s.evictStoryJournalLocked(storyID); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-story] flush index before story delete failed story_id=%s error=%v", storyID, err))
		}
		for _, p := range []string{s.storyPath(storyID), conversationjournal.SidecarPath(s.storyPath(storyID)), s.actorStateSchemaPath(storyID), s.usagePath(storyID)} {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		if err := os.RemoveAll(filepath.Join(s.root, "interactive", "stories", storyID)); err != nil {
			return err
		}
		if err := s.writeIndexLocked(index); err != nil {
			return err
		}
		if err := s.removeStoryToolArtifacts(storyID); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-story] remove deleted story tool artifacts failed story_id=%s error=%v", storyID, err))
		}
		return nil
	})
}
