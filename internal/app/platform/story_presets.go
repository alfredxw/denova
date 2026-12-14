package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"

	imagepreset "denova/internal/image/preset"
	"denova/internal/interactive"
	"denova/internal/interactive/teller"
	"denova/internal/platform"
	"denova/internal/style"
)

type portableNarrativeContent struct {
	StyleRefs     []string             `json:"styleRefs"`
	StyleRules    []teller.StyleRule   `json:"styleRules"`
	ContextPolicy teller.ContextPolicy `json:"contextPolicy"`
	Slots         []teller.PromptSlot  `json:"slots"`
}

type portableImageContent struct {
	Prompt string             `json:"prompt"`
	Slots  []imagepreset.Slot `json:"slots"`
}

func platformStoryConfiguration(meta interactive.StoryMeta) platform.StoryConfiguration {
	p := platform.StoryProtagonist(meta.Protagonist)
	var refs *platform.StoryModuleRefs
	if meta.ModuleRefs != nil {
		v := platform.StoryModuleRefs(*meta.ModuleRefs)
		refs = &v
	}
	result := platform.StoryConfiguration{
		Origin: meta.Origin, Protagonist: &p, ModuleRefs: refs,
		PlanningTemplateID: meta.PlanningTemplateID, PlanningMode: meta.PlanningMode,
		ReplyTargetChars: meta.ReplyTargetChars, ChoiceCount: meta.ChoiceCount,
	}
	if meta.StateSchemaPolicy != nil {
		result.StateSchemaMode = meta.StateSchemaPolicy.Mode
	}
	if meta.ActorStateSchema != nil {
		result.StatePreset, _ = json.Marshal(meta.ActorStateSchema.System)
		result.RulePreset, _ = json.Marshal(meta.ActorStateSchema.TRPGSystem)
		for _, actor := range meta.ActorStateSchema.System.InitialActors {
			result.InitialActors = append(result.InitialActors, platform.StoryInitialActor(actor))
		}
	}
	return result
}

func (h Stories) Tune(ctx context.Context, scope platform.Scope, input platform.StoryPacing) (platform.StorySnapshot, error) {
	operation, err := h.host.AcquireStory(ctx, scope.ProjectID)
	if err != nil {
		return platform.StorySnapshot{}, err
	}
	defer operation.Release()
	ctx = operation.Context()
	if input.ReplyTargetChars <= 0 {
		return platform.StorySnapshot{}, platformStoryError("INVALID_ARGUMENT", "Reply target must be positive")
	}
	if _, err := h.host.UpdateInteractiveStory(scope.StoryID, interactive.UpdateStoryRequest{ReplyTargetChars: &input.ReplyTargetChars}); err != nil {
		slog.WarnContext(ctx, "platform_story_pacing_failed", "story", scope.StoryID, "error", err)
		return platform.StorySnapshot{}, err
	}
	slog.InfoContext(ctx, "platform_story_pacing_updated", "story", scope.StoryID, "reply_target_chars", input.ReplyTargetChars)
	return h.Snapshot(ctx, scope)
}

func (h Stories) Configure(ctx context.Context, scope platform.Scope, input platform.StoryConfiguration) (platform.StorySnapshot, error) {
	operation, err := h.host.AcquireStory(ctx, scope.ProjectID)
	if err != nil {
		return platform.StorySnapshot{}, err
	}
	defer operation.Release()
	ctx = operation.Context()
	if len(input.Origin) > 256*1024 {
		return platform.StorySnapshot{}, platformStoryError("INVALID_ARGUMENT", "Story origin exceeds 256 KiB")
	}
	if err := validatePlatformStoryPresetSelection(h.host.DataDir(), input); err != nil {
		slog.WarnContext(ctx, "platform_story_preset_unavailable", "story", scope.StoryID, "error", err)
		return platform.StorySnapshot{}, platformStoryError("INVALID_ARGUMENT", "Selected Story preset is unavailable")
	}
	if err := h.host.WithStoryOpening(ctx, scope.StoryID, func(opening Opening) error {
		return configureStoryOpening(ctx, scope, opening, input)
	}); err != nil {
		slog.WarnContext(ctx, "platform_story_configuration_rejected", "story", scope.StoryID, "error", err)
		return platform.StorySnapshot{}, err
	}
	slog.InfoContext(ctx, "platform_story_configured", "story", scope.StoryID, "instance", scope.InstanceID, "actors", len(input.InitialActors))
	return h.Snapshot(ctx, scope)
}

func configureStoryOpening(ctx context.Context, scope platform.Scope, opening Opening, input platform.StoryConfiguration) error {
	snapshot, err := opening.Store().Snapshot(scope.StoryID, "")
	if err != nil {
		return err
	}
	if snapshot.TurnCount != 0 || len(snapshot.Graph.Branches) != 1 {
		return platformStoryError("DOCUMENT_CONFLICT", "Opening configuration requires a Story without turns or additional branches")
	}
	mode := input.StateSchemaMode
	if mode == "" {
		mode = interactive.StoryStateSchemaModeFixedTemplate
	}
	switch mode {
	case interactive.StoryStateSchemaModeFixedTemplate, interactive.StoryStateSchemaModeAdaptTemplate, interactive.StoryStateSchemaModeGenerate:
	default:
		return platformStoryError("INVALID_ARGUMENT", "Unknown stateSchemaMode")
	}
	var refs *interactive.StoryDirectorModuleRefs
	if input.ModuleRefs != nil {
		v := interactive.StoryDirectorModuleRefs(*input.ModuleRefs)
		refs = &v
	}
	request := interactive.UpdateStoryRequest{
		Origin: &input.Origin, ModuleRefs: refs,
		PlanningTemplateID: input.PlanningTemplateID, StateSchemaPolicy: &interactive.StoryStateSchemaPolicy{Mode: mode},
	}
	if len(input.StatePreset) > 0 || len(input.RulePreset) > 0 {
		if mode != interactive.StoryStateSchemaModeFixedTemplate {
			return platformStoryError("INVALID_ARGUMENT", "Portable state and rule snapshots require fixed_template mode")
		}
		if request.ModuleRefs == nil {
			d := interactive.DefaultStoryDirectorModuleRefs()
			request.ModuleRefs = &d
		}
		if len(input.StatePreset) > 0 {
			if request.ModuleRefs.ActorStateDisabled {
				return platformStoryError("INVALID_ARGUMENT", "A state snapshot cannot enable an explicitly disabled state system")
			}
			request.ModuleRefs.ActorStateID, request.ModuleRefs.ActorStateDisabled = "", false
		}
		if len(input.RulePreset) > 0 {
			request.ModuleRefs.RuleSystemID, request.ModuleRefs.RuleSystemDisabled = "", false
		}
	}
	if input.PlanningMode != "" {
		request.PlanningMode = &input.PlanningMode
	}
	if input.ReplyTargetChars != 0 {
		request.ReplyTargetChars = &input.ReplyTargetChars
	}
	if input.ChoiceCount != 0 {
		request.ChoiceCount = &input.ChoiceCount
	}
	if input.Protagonist != nil {
		protagonist, err := opening.ResolveProtagonist(ctx, interactive.StoryProtagonist(*input.Protagonist))
		if err != nil {
			return platformStoryError("INVALID_ARGUMENT", err.Error())
		}
		request.Protagonist = &protagonist
	}
	if request, err = opening.PrepareUpdate(request); err != nil {
		return platformStoryError("INVALID_ARGUMENT", err.Error())
	}
	if len(input.StatePreset) > 0 || len(input.RulePreset) > 0 {
		var state interactive.StoryDirectorActorStateSystem
		var rules interactive.StoryDirectorTRPGSystem
		if request.ActorState != nil {
			state = *request.ActorState
		}
		if request.TRPGSystem != nil {
			rules = *request.TRPGSystem
		}
		if len(input.StatePreset) > 0 {
			state = interactive.StoryDirectorActorStateSystem{}
			if err := decodePortableStoryContent(input.StatePreset, &state); err != nil {
				return err
			}
		}
		if len(input.RulePreset) > 0 {
			rules = interactive.StoryDirectorTRPGSystem{}
			if err := decodePortableStoryContent(input.RulePreset, &rules); err != nil {
				return err
			}
			if input.ModuleRefs != nil && input.ModuleRefs.RuleSystemDisabled && len(rules.RuleTemplates) > 0 {
				return platformStoryError("INVALID_ARGUMENT", "A nonempty rule snapshot cannot enable an explicitly disabled rule system")
			}
		}
		if len(state.Templates) == 0 {
			return platformStoryError("INVALID_ARGUMENT", "Portable state requires Actor templates")
		}
		frozen, err := interactive.PreparePortableStoryState(state, rules)
		if err != nil {
			return platformStoryError("INVALID_ARGUMENT", err.Error())
		}
		request.ActorState, request.TRPGSystem = &frozen.System, &frozen.TRPGSystem
		if len(input.RulePreset) > 0 && len(frozen.TRPGSystem.RuleTemplates) == 0 {
			request.ModuleRefs.RuleSystemDisabled = true
		}
	}
	if len(input.InitialActors) > 0 {
		if request.ActorState == nil {
			return platformStoryError("INVALID_ARGUMENT", "Initial Actors require an enabled state template")
		}
		if mode != interactive.StoryStateSchemaModeFixedTemplate {
			return platformStoryError("INVALID_ARGUMENT", "Explicit initial Actors require fixed_template mode")
		}
		actors := request.ActorState.InitialActors
		byID := make(map[string]int, len(actors))
		for i, a := range actors {
			byID[a.ID] = i
		}
		seen := map[string]bool{}
		for _, actor := range input.InitialActors {
			if actor.ID == "" || strings.TrimSpace(actor.ID) != actor.ID || seen[actor.ID] {
				return platformStoryError("INVALID_ARGUMENT", "Initial Actor IDs must be nonempty and unique")
			}
			seen[actor.ID] = true
			if strings.TrimSpace(actor.Name) == "" || len(actor.Name) > 128 || len(actor.Role) > 128 || len(actor.Description) > 4000 {
				return platformStoryError("INVALID_ARGUMENT", "Initial Actor name requires 1..128 UTF-8 bytes; role allows 128 and description 4000 bytes. Put full profiles in origin")
			}
			patch := interactive.ActorStatePatch{ActorID: actor.ID, ActorName: actor.Name, TemplateID: actor.TemplateID, Role: actor.Role, Description: actor.Description, State: actor.State}
			validated, err := interactive.ValidateActorStatePatches(*request.ActorState, []interactive.ActorStatePatch{patch}, "")
			if err != nil {
				return platformStoryError("INVALID_ARGUMENT", fmt.Sprintf("Invalid initial Actor %q: %v", actor.ID, err))
			}
			if len(validated.AppliedActors) != 1 || validated.AppliedActors[0] != actor.ID {
				return platformStoryError("INVALID_ARGUMENT", "Initial Actor IDs must already use their exact native identity without dots, controls or normalization changes")
			}
			value := interactive.ActorStateInitialActor(actor)
			if i, exists := byID[actor.ID]; exists {
				actors[i] = value
			} else {
				byID[actor.ID] = len(actors)
				actors = append(actors, value)
			}
		}
		request.ActorState.InitialActors = actors
	}
	return opening.Commit(ctx, scope.StoryID, request)
}

func validatePlatformStoryPresetSelection(dataDir string, input platform.StoryConfiguration) error {
	if input.PlanningTemplateID != "" {
		if _, err := interactive.NewGamePlanningTemplateLibrary(dataDir).Get(input.PlanningTemplateID); err != nil {
			return err
		}
	}
	refs := input.ModuleRefs
	if refs == nil {
		return nil
	}
	checks := []struct {
		skip bool
		ids  []string
		get  func(string) error
	}{
		{refs.ActorStateID == "" || refs.ActorStateDisabled || len(input.StatePreset) > 0, []string{refs.ActorStateID}, func(id string) error { _, err := interactive.NewActorStateLibrary(dataDir).Get(id); return err }},
		{refs.RuleSystemID == "" || refs.RuleSystemDisabled || len(input.RulePreset) > 0, []string{refs.RuleSystemID}, func(id string) error { _, err := interactive.NewRuleSystemLibrary(dataDir).Get(id); return err }},
		{refs.EventPackagesDisabled, refs.EventPackageIDs, func(id string) error {
			if id == "" {
				return fmt.Errorf("Event preset ID is empty")
			}
			_, err := interactive.NewEventPackageLibrary(dataDir).Get(id)
			return err
		}},
		{refs.NarrativeStyleID == "" || refs.NarrativeStyleDisabled, []string{refs.NarrativeStyleID}, func(id string) error { _, err := teller.NewLibrary(dataDir).Get(id); return err }},
		{refs.ImagePresetID == "" || refs.ImagePresetDisabled, []string{refs.ImagePresetID}, func(id string) error { _, err := imagepreset.NewLibrary(dataDir).Get(id); return err }},
	}
	for _, c := range checks {
		if c.skip {
			continue
		}
		for _, id := range c.ids {
			if err := c.get(id); err != nil {
				return err
			}
		}
	}
	return nil
}

func appendValidPresets[T any](items *[]platform.StoryPreset, list []T, err error, project func(T) (platform.StoryPreset, bool)) error {
	if err != nil {
		return err
	}
	for _, it := range list {
		if p, ok := project(it); ok {
			*items = append(*items, p)
		}
	}
	return nil
}

func (h Stories) Presets(ctx context.Context, scope platform.Scope) ([]platform.StoryPreset, error) {
	operation, err := h.host.AcquireStory(ctx, scope.ProjectID)
	if err != nil {
		return nil, err
	}
	defer operation.Release()
	dataDir := h.host.DataDir()
	items := []platform.StoryPreset{}

	states, sErr := interactive.NewActorStateLibrary(dataDir).List()
	if err := appendValidPresets(&items, states, sErr, func(it interactive.ActorStateModule) (platform.StoryPreset, bool) {
		return platform.StoryPreset{Kind: "state", ID: it.ID, Name: it.Name, Description: it.Description, Revision: it.Revision, Content: it.ActorState}, !it.Invalid
	}); err != nil {
		return nil, err
	}
	rules, rErr := interactive.NewRuleSystemLibrary(dataDir).List()
	if err := appendValidPresets(&items, rules, rErr, func(it interactive.RuleSystemModule) (platform.StoryPreset, bool) {
		return platform.StoryPreset{Kind: "rules", ID: it.ID, Name: it.Name, Description: it.Description, Revision: it.Revision, Content: it.TRPGSystem}, !it.Invalid
	}); err != nil {
		return nil, err
	}
	events, eErr := interactive.NewEventPackageLibrary(dataDir).List()
	if err := appendValidPresets(&items, events, eErr, func(it interactive.EventPackageModule) (platform.StoryPreset, bool) {
		return platform.StoryPreset{Kind: "events", ID: it.ID, Name: it.Name, Description: it.Description, Revision: it.Revision, Content: it.Events}, !it.Invalid
	}); err != nil {
		return nil, err
	}
	plans, pErr := interactive.NewGamePlanningTemplateLibrary(dataDir).List()
	if err := appendValidPresets(&items, plans, pErr, func(it interactive.GamePlanningTemplate) (platform.StoryPreset, bool) {
		return platform.StoryPreset{Kind: "planning", ID: it.ID, Name: it.Name, Description: it.Description, Revision: it.Revision, Content: it.Sections}, !it.Invalid
	}); err != nil {
		return nil, err
	}
	narratives, nErr := teller.NewLibrary(dataDir).List()
	if err := appendValidPresets(&items, narratives, nErr, func(it teller.Definition) (platform.StoryPreset, bool) {
		if it.Invalid {
			return platform.StoryPreset{}, false
		}
		content, err := portableStoryNarrative(dataDir, it)
		if err != nil {
			slog.WarnContext(ctx, "platform_story_preset_unavailable", "kind", "narrative", "preset", it.ID, "error", err)
			return platform.StoryPreset{}, false
		}
		return platform.StoryPreset{Kind: "narrative", ID: it.ID, Name: it.Name, Description: it.Description, Revision: it.Revision, Content: content}, true
	}); err != nil {
		return nil, err
	}
	images, iErr := imagepreset.NewLibrary(dataDir).List()
	if err := appendValidPresets(&items, images, iErr, func(it imagepreset.Preset) (platform.StoryPreset, bool) {
		return platform.StoryPreset{Kind: "image", ID: it.ID, Name: it.Name, Description: it.Description, Revision: it.Revision, Content: portableImageContent{Prompt: it.Prompt, Slots: it.Slots}}, !it.Invalid
	}); err != nil {
		return nil, err
	}
	return items, nil
}

func portableStoryNarrative(dataDir string, item teller.Definition) (portableNarrativeContent, error) {
	rules := make([]teller.StyleRule, 0, len(item.StyleRules)+1)
	if len(item.StyleRefs) > 0 {
		rules = append(rules, teller.StyleRule{Scene: "global", StyleRefs: item.StyleRefs})
	}
	rules = append(rules, item.StyleRules...)
	styles := style.NewLibrary(dataDir)
	for i := range rules {
		rules[i].StyleContents = append([]string(nil), rules[i].StyleContents...)
		for _, ref := range rules[i].StyleRefs {
			file, err := styles.Read(ref)
			if err != nil {
				return portableNarrativeContent{}, platformStoryError("INVALID_ARGUMENT", "A narrative style reference is unavailable")
			}
			rules[i].StyleContents = append(rules[i].StyleContents, file.Content)
		}
		rules[i].StyleRefs = nil
	}
	return portableNarrativeContent{StyleRules: teller.NormalizeStyleRules(rules), ContextPolicy: item.ContextPolicy, Slots: item.Slots}, nil
}

func decodePortableStoryContent(raw json.RawMessage, target any) error {
	if len(raw) == 0 || len(raw) > platform.MaxDefinitionBytes || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return platformStoryError("INVALID_ARGUMENT", "Portable preset content requires non-null JSON; the complete request must fit within 1 MiB")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return platformStoryError("INVALID_ARGUMENT", "Invalid portable preset content: "+err.Error())
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return platformStoryError("INVALID_ARGUMENT", "Portable preset content must contain one JSON value")
	}
	return nil
}

func portableStoryPresetDigest(value platform.StoryPreset) (string, error) {
	data, err := json.Marshal(struct {
		Kind, Name, Description string
		Content                 any
	}{value.Kind, value.Name, value.Description, value.Content})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return "imported-" + hex.EncodeToString(digest[:]), nil
}

func importPortablePreset[T any](ctx context.Context, storyID string, value platform.StoryPreset, get func(string) (T, error), create func(string) (T, error), project func(T) platform.StoryPreset) (platform.StoryPreset, error) {
	id, err := portableStoryPresetDigest(value)
	if err != nil {
		return value, err
	}
	verify := func(existing T) (platform.StoryPreset, error) {
		projected := project(existing)
		digest, err := portableStoryPresetDigest(projected)
		if err != nil {
			return projected, err
		}
		if digest != id {
			return projected, platformStoryError("DOCUMENT_CONFLICT", "Content-addressed preset was changed locally; restore or remove the conflicting custom copy")
		}
		return projected, nil
	}
	if existing, err := get(id); err == nil {
		return verify(existing)
	}
	created, err := create(id)
	if err != nil {
		if existing, getErr := get(id); getErr == nil {
			return verify(existing)
		}
		slog.WarnContext(ctx, "platform_story_preset_import_failed", "kind", value.Kind, "preset", id, "error", err)
		return value, fmt.Errorf("Create portable Story preset: %w", err)
	}
	slog.InfoContext(ctx, "platform_story_preset_imported", "kind", value.Kind, "preset", id, "story", storyID)
	return verify(created)
}

func runPresetImport[C, T any](ctx context.Context, storyID string, raw json.RawMessage, prepare func(C) (T, error), get func(string) (T, error), create func(string, T) (T, error), project func(T) platform.StoryPreset) (platform.StoryPreset, error) {
	var content C
	if err := decodePortableStoryContent(raw, &content); err != nil {
		return platform.StoryPreset{}, err
	}
	item, err := prepare(content)
	if err != nil {
		return platform.StoryPreset{}, err
	}
	return importPortablePreset(ctx, storyID, project(item), get, func(id string) (T, error) { return create(id, item) }, project)
}

func (h Stories) ImportPreset(ctx context.Context, scope platform.Scope, input platform.StoryPresetImport) (platform.StoryPreset, error) {
	operation, err := h.host.AcquireStory(ctx, scope.ProjectID)
	if err != nil {
		return platform.StoryPreset{}, err
	}
	defer operation.Release()
	if _, err := h.host.InteractiveSnapshot(scope.StoryID, ""); err != nil {
		return platform.StoryPreset{}, err
	}
	if strings.TrimSpace(input.Name) == "" || len(input.Name) > 256 || len(input.Description) > 1024 {
		return platform.StoryPreset{}, platformStoryError("INVALID_ARGUMENT", "Preset name requires 1..256 bytes and description allows 1024 bytes")
	}
	dataDir := h.host.DataDir()
	name, desc := strings.TrimSpace(input.Name), strings.TrimSpace(input.Description)
	wrapInvalid := func(err error) error {
		if err == nil {
			return nil
		}
		return platformStoryError("INVALID_ARGUMENT", err.Error())
	}
	switch input.Kind {
	case "events":
		lib := interactive.NewEventPackageLibrary(dataDir)
		return runPresetImport(ctx, scope.StoryID, input.Content,
			func(c []interactive.EventCard) (interactive.EventPackageModule, error) {
				v, err := interactive.PreparePortableEventPackage(interactive.EventPackageModule{ID: "portable-import", Name: name, Description: desc, Events: c})
				return v, wrapInvalid(err)
			}, lib.Get, func(id string, v interactive.EventPackageModule) (interactive.EventPackageModule, error) { v.ID = id; return lib.Create(v) },
			func(v interactive.EventPackageModule) platform.StoryPreset {
				return platform.StoryPreset{Kind: input.Kind, ID: v.ID, Name: v.Name, Description: v.Description, Revision: v.Revision, Content: v.Events}
			})
	case "planning":
		lib := interactive.NewGamePlanningTemplateLibrary(dataDir)
		return runPresetImport(ctx, scope.StoryID, input.Content,
			func(c []interactive.GamePlanningSection) (interactive.GamePlanningTemplate, error) {
				v, err := interactive.PreparePortablePlanningTemplate(interactive.GamePlanningTemplate{ID: "portable-import", Name: name, Description: desc, Sections: c})
				return v, wrapInvalid(err)
			}, lib.Get, func(id string, v interactive.GamePlanningTemplate) (interactive.GamePlanningTemplate, error) { v.ID = id; return lib.Create(v) },
			func(v interactive.GamePlanningTemplate) platform.StoryPreset {
				return platform.StoryPreset{Kind: input.Kind, ID: v.ID, Name: v.Name, Description: v.Description, Revision: v.Revision, Content: v.Sections}
			})
	case "narrative":
		lib := teller.NewLibrary(dataDir)
		return runPresetImport(ctx, scope.StoryID, input.Content,
			func(c portableNarrativeContent) (teller.Definition, error) {
				if len(c.StyleRefs) > 0 {
					return teller.Definition{}, platformStoryError("INVALID_ARGUMENT", "Portable narrative styles must embed references as style_contents")
				}
				for _, rule := range c.StyleRules {
					if len(rule.StyleRefs) > 0 {
						return teller.Definition{}, platformStoryError("INVALID_ARGUMENT", "Portable narrative styles must embed references as style_contents")
					}
				}
				v, err := teller.PreparePortable(teller.Definition{ID: "portable-import", Name: name, Description: desc, StyleRules: c.StyleRules, ContextPolicy: c.ContextPolicy, Slots: c.Slots})
				return v, wrapInvalid(err)
			}, lib.Get, func(id string, v teller.Definition) (teller.Definition, error) { v.ID = id; return lib.Create(v) },
			func(v teller.Definition) platform.StoryPreset {
				return platform.StoryPreset{Kind: input.Kind, ID: v.ID, Name: v.Name, Description: v.Description, Revision: v.Revision, Content: portableNarrativeContent{StyleRefs: v.StyleRefs, StyleRules: v.StyleRules, ContextPolicy: v.ContextPolicy, Slots: v.Slots}}
			})
	case "image":
		lib := imagepreset.NewLibrary(dataDir)
		return runPresetImport(ctx, scope.StoryID, input.Content,
			func(c portableImageContent) (imagepreset.Preset, error) {
				v, err := imagepreset.PreparePortable(imagepreset.Preset{ID: "portable-import", Name: name, Description: desc, Prompt: c.Prompt, Slots: c.Slots})
				return v, wrapInvalid(err)
			}, lib.Get, func(id string, v imagepreset.Preset) (imagepreset.Preset, error) { v.ID = id; return lib.Create(v) },
			func(v imagepreset.Preset) platform.StoryPreset {
				return platform.StoryPreset{Kind: input.Kind, ID: v.ID, Name: v.Name, Description: v.Description, Revision: v.Revision, Content: portableImageContent{Prompt: v.Prompt, Slots: v.Slots}}
			})
	default:
		return platform.StoryPreset{}, platformStoryError("INVALID_ARGUMENT", "Import supports events, planning, narrative and image; freeze state and rules through Story configuration")
	}
}
