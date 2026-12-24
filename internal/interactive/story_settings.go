package interactive

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"denova/internal/book"
	"denova/internal/book/lore"
	imagepreset "denova/internal/image/preset"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	StoryTitleSourcePending     = "pending"
	StoryTitleSourceGenerated   = "generated"
	StoryTitleSourceUser        = "user"
	maxGeneratedStoryTitleRunes = 32

	MinStoryCheckDifficultyShift = -2
	MaxStoryCheckDifficultyShift = 2
	MinStoryCheckRollModifier    = -20
	MaxStoryCheckRollModifier    = 20

	StoryProtagonistModeDefault = "default"
	StoryProtagonistModeCustom  = "custom"
	StoryProtagonistModeLore    = "lore"

	storyNarrativeOverridesMaxBytes = 512 << 10
	userGuidanceKey                 = "denova.user_guidance"
)

var (
	ErrSpeechContentMode       = errors.New("invalid speech content mode")
	ErrNarrativeStyleOverrides = errors.New("invalid story narrative style overrides")
	ErrDefaultBackground       = errors.New("default background must be an enabled associated local image")
	ErrDefaultAmbient          = errors.New("default ambient must be an enabled associated local audio file")
)

type StorySpeechSettings struct {
	AutoRead        bool   `json:"auto_read"`
	Mode            string `json:"mode"`
	IgnoreAsterisks bool   `json:"ignore_asterisks"`
}

type StoryCheckSettings struct {
	DifficultyShift          int    `json:"difficulty_shift,omitempty"`
	RollModifier             int    `json:"roll_modifier,omitempty"`
	RuleStateConsumptionMode string `json:"rule_state_consumption_mode,omitempty"`
	RuleVisibilityMode       string `json:"rule_visibility_mode,omitempty"`
}

type StoryNarrativeStyleOverrides struct {
	StyleID string                           `json:"style_id"`
	Slots   map[string]NarrativeSlotOverride `json:"slots"`
}

type NarrativeSlotOverride struct {
	Enabled *bool   `json:"enabled,omitempty"`
	Content *string `json:"content,omitempty"`
}

type StoryPresentationSettings struct {
	Background        bool                  `json:"background"`
	DefaultBackground *PresentationMaterial `json:"default_background,omitempty"`
	Characters        bool                  `json:"characters"`
	Ambient           bool                  `json:"ambient"`
	DefaultAmbient    *PresentationMaterial `json:"default_ambient,omitempty"`
}

type PresentationMaterial struct {
	ItemID  string      `json:"item_id"`
	AssetID string      `json:"asset_id"`
	Path    string      `json:"path"`
	Name    string      `json:"name"`
	Focus   *ImageFocus `json:"focus,omitempty"`
}

type ImageFocus struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type TurnPresentation struct {
	Background *PresentationMaterial  `json:"background,omitempty"`
	Characters []PresentationMaterial `json:"characters,omitempty"`
	Ambient    *PresentationMaterial  `json:"ambient,omitempty"`
}

type PresentationPatchSchema struct {
	Background *PresentationReferenceSchema  `json:"background,omitempty" jsonschema_description:"Replace the background with an enabled Lore image reference. null clears it; omission preserves it."`
	Characters []PresentationReferenceSchema `json:"characters,omitempty" jsonschema_description:"Patch characters by Lore item_id. Omitted characters and an empty array preserve the cast. Existing characters keep their position; new ones append. At most 16 characters can be on stage."`
	Ambient    *PresentationReferenceSchema  `json:"ambient,omitempty" jsonschema_description:"Replace the single looping ambience with an enabled local Lore audio reference. null clears it; omission preserves it. Select for the final scene, not mentions or memories."`
}

type PresentationReferenceSchema struct {
	ItemID  string  `json:"item_id" jsonschema_description:"Exact enabled Lore item ID, not an Actor ID."`
	AssetID *string `json:"asset_id" jsonschema_description:"Exact associated asset ID: an image for background/characters or audio for ambient. For a character only, explicit null removes that character. Missing or invalid IDs preserve the previous slot."`
}

type PresentationReceipt struct {
	Applied int      `json:"applied"`
	Ignored int      `json:"ignored"`
	Reasons []string `json:"reasons,omitempty"`
}

func jsonClone[T any](v T) (T, error) {
	var out T
	data, err := json.Marshal(v)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(data, &out)
}

func normalizeStoryTitleSource(source string) string {
	switch s := strings.ToLower(strings.TrimSpace(source)); s {
	case StoryTitleSourcePending, StoryTitleSourceGenerated, StoryTitleSourceUser:
		return s
	default:
		return StoryTitleSourceUser
	}
}

func generatedStoryTitle(narrative string) string {
	s := strings.TrimSpace(narrative)
	if end := strings.IndexAny(s, "。！？.!?…\r\n"); end >= 0 {
		s = s[:end]
	}
	s = strings.Trim(strings.Join(strings.Fields(s), " "), " \t\r\n#*_~'\"“”‘’「」『』《》〈〉[]【】（）()")
	if runes := []rune(s); len(runes) > maxGeneratedStoryTitleRunes {
		return strings.TrimSpace(string(runes[:maxGeneratedStoryTitleRunes-1])) + "…"
	}
	return s
}

func generatePendingStoryTitle(meta *StoryMeta, narrative string) bool {
	if meta == nil || normalizeStoryTitleSource(meta.TitleSource) != StoryTitleSourcePending {
		return false
	}
	if title := generatedStoryTitle(narrative); title != "" {
		meta.Title, meta.TitleSource = title, StoryTitleSourceGenerated
		return true
	}
	return false
}

func defaultStoryTitle(stories []StorySummary) string {
	if len(stories) == 0 {
		return defaultFirstStoryTitle
	}
	next := max(2, len(stories)+1)
	for _, st := range stories {
		if raw, ok := strings.CutPrefix(strings.TrimSpace(st.Title), "故事线"); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n >= next {
				next = n + 1
			}
		}
	}
	return fmt.Sprintf("故事线 %d", next)
}

func normalizeStorySpeechSettings(s StorySpeechSettings) StorySpeechSettings {
	if s.Mode == "" {
		s.Mode = "all"
	}
	return s
}

func validateStorySpeechSettings(s StorySpeechSettings) error {
	if s.Mode != "" && s.Mode != "all" && s.Mode != "quoted" {
		return ErrSpeechContentMode
	}
	return nil
}

func normalizeStoryCheckSettings(s StoryCheckSettings) StoryCheckSettings {
	s.DifficultyShift = max(MinStoryCheckDifficultyShift, min(MaxStoryCheckDifficultyShift, s.DifficultyShift))
	s.RollModifier = max(MinStoryCheckRollModifier, min(MaxStoryCheckRollModifier, s.RollModifier))
	s.RuleStateConsumptionMode, s.RuleVisibilityMode = normalizeRuleStateConsumptionMode(s.RuleStateConsumptionMode), normalizeRuleVisibilityMode(s.RuleVisibilityMode)
	return s
}

func validateStoryCheckSettings(s StoryCheckSettings) error {
	if s.DifficultyShift < MinStoryCheckDifficultyShift || s.DifficultyShift > MaxStoryCheckDifficultyShift {
		return fmt.Errorf("story check difficulty shift must be between %d and %d", MinStoryCheckDifficultyShift, MaxStoryCheckDifficultyShift)
	}
	if s.RollModifier < MinStoryCheckRollModifier || s.RollModifier > MaxStoryCheckRollModifier {
		return fmt.Errorf("story check roll modifier must be between %d and %d", MinStoryCheckRollModifier, MaxStoryCheckRollModifier)
	}
	if raw := strings.TrimSpace(s.RuleStateConsumptionMode); raw != "" && normalizeRuleStateConsumptionMode(raw) != raw {
		return fmt.Errorf("unsupported rule state consumption mode: %q", raw)
	}
	if raw := strings.TrimSpace(s.RuleVisibilityMode); raw != "" && normalizeRuleVisibilityMode(raw) != raw {
		return fmt.Errorf("unsupported rule visibility mode: %q", raw)
	}
	return nil
}

func storyCheckDifficulty(value string, shift int) string {
	diffs := []string{"very_easy", "easy", "normal", "hard", "very_hard"}
	idx := slices.Index(diffs, normalizeTurnCheckDifficulty(value))
	if idx < 0 {
		idx = 2
	}
	idx += normalizeStoryCheckSettings(StoryCheckSettings{DifficultyShift: shift}).DifficultyShift
	return diffs[max(0, min(len(diffs)-1, idx))]
}

func cloneNarrativeStyleOverrides(v *StoryNarrativeStyleOverrides) *StoryNarrativeStyleOverrides {
	if v == nil {
		return nil
	}
	cloned, _ := jsonClone(*v)
	if cloned.Slots == nil {
		cloned.Slots = map[string]NarrativeSlotOverride{}
	}
	return &cloned
}

func validateNarrativeStyleOverrides(v *StoryNarrativeStyleOverrides, styleID string) error {
	if v.StyleID != styleID {
		return fmt.Errorf("%w: selected style changed", ErrNarrativeStyleOverrides)
	}
	if data, err := json.Marshal(v); err != nil || len(data) > storyNarrativeOverridesMaxBytes {
		return fmt.Errorf("%w: rules exceed 512 KiB", ErrNarrativeStyleOverrides)
	}
	return nil
}

func normalizeStoryProtagonist(p StoryProtagonist) StoryProtagonist {
	mode := firstNonEmptyString(strings.ToLower(strings.TrimSpace(p.Mode)), StoryProtagonistModeDefault)
	if mode == StoryProtagonistModeDefault {
		return StoryProtagonist{Mode: StoryProtagonistModeDefault}
	}
	res := StoryProtagonist{Mode: mode, Name: strings.TrimSpace(p.Name), Profile: strings.TrimSpace(p.Profile), SourceLoreItemID: strings.TrimSpace(p.SourceLoreItemID), SourceLoreUpdatedAt: strings.TrimSpace(p.SourceLoreUpdatedAt)}
	if mode == StoryProtagonistModeCustom {
		res.SourceLoreItemID, res.SourceLoreUpdatedAt = "", ""
	}
	return res
}

func validateStoryProtagonist(p StoryProtagonist) error {
	switch p.Mode {
	case StoryProtagonistModeDefault:
		return nil
	case StoryProtagonistModeCustom:
		if p.Name == "" {
			return fmt.Errorf("custom protagonist name is required")
		}
	case StoryProtagonistModeLore:
		if p.SourceLoreItemID == "" || p.Name == "" {
			return fmt.Errorf("lore protagonist source and name are required")
		}
	default:
		return fmt.Errorf("invalid protagonist mode: %q", p.Mode)
	}
	return nil
}

func applyStoryProtagonistToActorState(system StoryDirectorActorStateSystem, p StoryProtagonist) StoryDirectorActorStateSystem {
	system, p = normalizeActorStateSystem(system), normalizeStoryProtagonist(p)
	if p.Name != "" {
		if idx := actorStateInitialActorIndex(system.InitialActors, DefaultActorID); idx >= 0 {
			system.InitialActors[idx].Name = p.Name
		}
	}
	return system
}

func StoryProtagonistContext(p StoryProtagonist) string {
	if p = normalizeStoryProtagonist(p); p.Mode == StoryProtagonistModeDefault {
		return ""
	}
	out := "The player controls this story-owned protagonist. Treat this snapshot as canonical for identity and backstory.\n" +
		"Reuse the existing state Actor for this character when present. Otherwise, use the normal Actor creation rules when state tracking is needed.\nName: " + p.Name
	if p.Profile != "" {
		out += "\nProfile:\n" + p.Profile
	}
	return out
}

func StoryOpeningInstruction(meta StoryMeta) (string, error) {
	meta = normalizeStoryMeta(meta)
	var source string
	switch meta.Opening.Mode {
	case StoryOpeningModeAI:
		source = "Create the opening from the story premise."
	case StoryOpeningModePreset:
		if meta.Opening.PresetText == "" {
			return "", fmt.Errorf("preset opening text is required")
		}
		source = "Preserve the core scene and hook from this story-owned preset snapshot:\n" + meta.Opening.PresetText
	case StoryOpeningModeCustom:
		if meta.Opening.CustomText == "" {
			return "", fmt.Errorf("custom opening text is required")
		}
		source = "Treat this user-authored opening as authoritative and continue from it:\n" + meta.Opening.CustomText
	default:
		return "", fmt.Errorf("unsupported story opening mode: %q", meta.Opening.Mode)
	}
	parts := []string{"[Source: story opening configuration; purpose: generate the first playable turn]"}
	if meta.TitleSource != StoryTitleSourcePending {
		parts = append(parts, "Story title: "+strings.TrimSpace(meta.Title))
	}
	parts = append(parts, "Story premise: "+firstNonEmptyString(meta.Origin, "No additional premise was provided."), source)
	if meta.Protagonist.Mode == StoryProtagonistModeDefault {
		parts = append(parts, "No protagonist tag matched. Before writing prose, choose the best player-controlled protagonist from the provided enabled Lore character catalog and call select_story_protagonist with that character's exact Lore item ID. Every enabled Lore character is eligible; tags are recommendations, never restrictions.")
	}
	parts = append(parts, "Generate the first playable interactive-story scene. Establish the immediate situation, a meaningful objective or pressure, and actionable space for the protagonist. Do not explain rules or provide an outline. Output narrative only and stop at a meaningful decision point.")
	return strings.Join(parts, "\n\n"), nil
}

func UserGuidanceMessage(commandID, text string, attachments []agentschema.Attachment) *agentschema.Message {
	m := agentschema.UserMessage(text)
	m.Attachments, m.Extra = attachments, map[string]any{userGuidanceKey: commandID}
	return m
}

func UserGuidanceCommand(m *agentschema.Message) string {
	if m == nil || m.Role != agentschema.User {
		return ""
	}
	if id, _ := m.Extra[userGuidanceKey].(string); strings.TrimSpace(id) != "" && agentexecution.ValidateIdempotencyKey(id) == nil {
		return id
	}
	return ""
}

func normalizeStoryReplyTargetChars(v int) int {
	if v <= 0 {
		return DefaultStoryReplyTargetChars
	}
	return v
}
func normalizeStoryChoiceCount(v int) int {
	if v == 0 {
		return DefaultStoryChoiceCount
	}
	return v
}
func validateStoryChoiceCount(v int) error {
	if v < MinStoryChoiceCount || v > MaxStoryChoiceCount {
		return fmt.Errorf("story choice count must be between %d and %d", MinStoryChoiceCount, MaxStoryChoiceCount)
	}
	return nil
}
func normalizedGamePlanningTemplateID(id string) string {
	return firstNonEmptyString(NormalizeGamePlanningTemplateID(id), DefaultGamePlanningTemplateID)
}

func normalizeStoryPolicyPtr(p *StoryStateSchemaPolicy) *StoryStateSchemaPolicy {
	if p == nil {
		return fixedStoryStateSchemaPolicy()
	}
	return cloneStoryStateSchemaPolicy(p)
}

func normalizeStorySummary(s StorySummary) StorySummary {
	s.TitleSource, s.PlanningTemplateID, s.LegacyStoryDirectorID = normalizeStoryTitleSource(s.TitleSource), normalizedGamePlanningTemplateID(s.PlanningTemplateID), ""
	s.PlanningMode, s.ReplyTargetChars, s.ChoiceCount = normalizeStoryPlanningMode(s.PlanningMode), normalizeStoryReplyTargetChars(s.ReplyTargetChars), normalizeStoryChoiceCount(s.ChoiceCount)
	s.Protagonist, s.Opening = normalizeStoryProtagonist(s.Protagonist), normalizeStoryOpeningConfig(s.Opening)
	s.ImageSettings, s.PresentationSettings = normalizeStoryImageSettings(s.ImageSettings), NormalizeStoryPresentationSettings(s.PresentationSettings)
	s.SpeechSettings, s.CheckSettings = normalizeStorySpeechSettings(s.SpeechSettings), normalizeStoryCheckSettings(s.CheckSettings)
	s.ModuleRefs, s.StateSchemaPolicy = cloneStoryDirectorModuleRefs(s.ModuleRefs), normalizeStoryPolicyPtr(s.StateSchemaPolicy)
	return s
}

func normalizeStoryMeta(m StoryMeta) StoryMeta {
	m.TitleSource = normalizeStoryTitleSource(m.TitleSource)
	m.PlanningTemplateID = normalizedGamePlanningTemplateID(firstNonEmptyString(m.PlanningTemplateID, m.StoryDirectorID))
	m.PlanningMode, m.ReplyTargetChars, m.ChoiceCount = normalizeStoryPlanningMode(m.PlanningMode), normalizeStoryReplyTargetChars(m.ReplyTargetChars), normalizeStoryChoiceCount(m.ChoiceCount)
	m.Protagonist, m.Opening = normalizeStoryProtagonist(m.Protagonist), normalizeStoryOpeningConfig(m.Opening)
	m.ImageSettings, m.PresentationSettings = normalizeStoryImageSettings(m.ImageSettings), NormalizeStoryPresentationSettings(m.PresentationSettings)
	m.SpeechSettings, m.CheckSettings = normalizeStorySpeechSettings(m.SpeechSettings), normalizeStoryCheckSettings(m.CheckSettings)
	m.ActorStateSchema, m.ModuleRefs, m.StateSchemaPolicy = normalizeActorStateSchemaSnapshot(m.ActorStateSchema), cloneStoryDirectorModuleRefs(m.ModuleRefs), normalizeStoryPolicyPtr(m.StateSchemaPolicy)
	normalizeFixedStoryStateSchemaInitialization(&m)
	return m
}

func storyContainsTurn(events []StoryEventRecord) bool {
	return slices.ContainsFunc(events, func(e StoryEventRecord) bool { return e.Envelope.Type == StoryEventTypeTurn })
}

func cloneStoryDirectorModuleRefs(refs *StoryDirectorModuleRefs) *StoryDirectorModuleRefs {
	if refs == nil {
		return nil
	}
	c := NormalizeStoryDirectorModuleRefs(*refs)
	c.EventPackageIDs = append([]string(nil), c.EventPackageIDs...)
	return &c
}

func normalizeStoryOpeningConfig(cfg StoryOpeningConfig) StoryOpeningConfig {
	trunc := func(s string) string {
		s = strings.TrimSpace(s)
		if r := []rune(s); len(r) > maxStoryOpeningTextRunes {
			return string(r[:maxStoryOpeningTextRunes])
		}
		return s
	}
	mode := strings.TrimSpace(cfg.Mode)
	if mode != StoryOpeningModePreset && mode != StoryOpeningModeCustom {
		mode = StoryOpeningModeAI
	}
	out := StoryOpeningConfig{Mode: mode}
	if mode == StoryOpeningModePreset {
		out.PresetID, out.PresetText = strings.TrimSpace(cfg.PresetID), trunc(cfg.PresetText)
	} else if mode == StoryOpeningModeCustom {
		out.CustomText = trunc(cfg.CustomText)
	}
	return out
}

func normalizeStoryImageSettings(s StoryImageSettings) StoryImageSettings {
	mode, interval := StoryImageModeManual, s.IntervalTurns
	switch strings.TrimSpace(s.Mode) {
	case "every_turn":
		mode, interval = StoryImageModeInterval, 1
	case StoryImageModeInterval:
		mode = StoryImageModeInterval
	}
	if interval <= 0 {
		interval = 3
	}
	return StoryImageSettings{Mode: mode, IntervalTurns: min(50, interval), PresetID: firstNonEmptyString(imagepreset.NormalizeID(s.PresetID), imagepreset.DefaultID)}
}

func newID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + strconv.FormatInt(time.Now().UnixNano(), 36) + hex.EncodeToString(b[:])
}

func (m PresentationMaterial) clone() PresentationMaterial {
	if m.Focus != nil {
		f := *m.Focus
		m.Focus = &f
	}
	return m
}
func cloneMaterialPtr(m *PresentationMaterial) *PresentationMaterial {
	if m == nil {
		return nil
	}
	cp := m.clone()
	return &cp
}
func (f *ImageFocus) valid() bool {
	return f == nil || (!math.IsNaN(f.X) && !math.IsNaN(f.Y) && f.X >= 0 && f.X <= 1 && f.Y >= 0 && f.Y <= 1)
}

func NormalizeStoryPresentationSettings(settings *StoryPresentationSettings) *StoryPresentationSettings {
	if settings == nil {
		return &StoryPresentationSettings{Background: true, Characters: true}
	}
	cp := *settings
	cp.DefaultBackground, cp.DefaultAmbient = cloneMaterialPtr(settings.DefaultBackground), cloneMaterialPtr(settings.DefaultAmbient)
	return &cp
}

func (p *TurnPresentation) Clone() *TurnPresentation {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Background, cp.Ambient, cp.Characters = cloneMaterialPtr(p.Background), cloneMaterialPtr(p.Ambient), append([]PresentationMaterial(nil), p.Characters...)
	for i := range cp.Characters {
		cp.Characters[i] = cp.Characters[i].clone()
	}
	return &cp
}

func ApplyPresentationPatch(base *TurnPresentation, raw json.RawMessage, settings *StoryPresentationSettings, resolve func(itemID, assetID, mimePrefix string) (PresentationMaterial, error)) (*TurnPresentation, *PresentationReceipt) {
	result := base.Clone()
	if result == nil {
		result = &TurnPresentation{}
	}
	if len(raw) == 0 {
		return result, nil
	}
	receipt := &PresentationReceipt{}
	ignore := func(reason string) {
		receipt.Ignored++
		if len(receipt.Reasons) < 8 {
			receipt.Reasons = append(receipt.Reasons, reason)
		}
	}
	var patch map[string]json.RawMessage
	if err := json.Unmarshal(raw, &patch); err != nil || patch == nil {
		ignore("presentation must be an object; previous stage retained")
		return result, receipt
	}
	settings = NormalizeStoryPresentationSettings(settings)
	enabled := map[string]bool{"background": settings.Background, "characters": settings.Characters, "ambient": settings.Ambient}
	apply := func(raw json.RawMessage, layer string, index int) {
		label := layer
		if layer == "characters" {
			label = fmt.Sprintf("characters[%d]", index)
		}
		if !enabled[layer] {
			ignore(label + ": layer disabled")
			return
		}
		if layer != "characters" && bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			if layer == "background" {
				result.Background = nil
			} else {
				result.Ambient = nil
			}
			receipt.Applied++
			return
		}
		var ref struct {
			ItemID  string          `json:"item_id"`
			AssetID json.RawMessage `json:"asset_id"`
		}
		if err := json.Unmarshal(raw, &ref); err != nil || ref.ItemID == "" || len(ref.AssetID) == 0 {
			ignore(label + ": item_id and asset_id are required")
			return
		}
		pos := slices.IndexFunc(result.Characters, func(c PresentationMaterial) bool { return c.ItemID == ref.ItemID })
		if layer == "characters" && bytes.Equal(bytes.TrimSpace(ref.AssetID), []byte("null")) {
			if pos >= 0 {
				result.Characters = slices.Delete(result.Characters, pos, pos+1)
			}
			receipt.Applied++
			return
		}
		var assetID string
		if err := json.Unmarshal(ref.AssetID, &assetID); err != nil || assetID == "" {
			ignore(label + ": invalid asset_id")
			return
		}
		mime := "image/"
		if layer == "ambient" {
			mime = "audio/"
		}
		mat, err := resolve(ref.ItemID, assetID, mime)
		if err != nil {
			ignore(label + ": " + err.Error())
			return
		}
		switch {
		case layer == "background":
			if prev := result.Background; prev != nil && prev.ItemID == mat.ItemID && prev.AssetID == mat.AssetID && prev.Path == mat.Path {
				mat.Focus = prev.Focus
			}
			result.Background = &mat
		case layer == "ambient":
			result.Ambient = &mat
		case pos >= 0:
			result.Characters[pos] = mat
		case len(result.Characters) < 16:
			result.Characters = append(result.Characters, mat)
		default:
			ignore(label + ": stage supports at most 16 characters")
			return
		}
		receipt.Applied++
	}
	if bg, ok := patch["background"]; ok {
		apply(bg, "background", 0)
	}
	if amb, ok := patch["ambient"]; ok {
		apply(amb, "ambient", 0)
	}
	if rawChars, ok := patch["characters"]; ok {
		var chars []json.RawMessage
		if err := json.Unmarshal(rawChars, &chars); err != nil || bytes.Equal(bytes.TrimSpace(rawChars), []byte("null")) {
			ignore("characters must be an array; previous cast retained")
		} else {
			for i, c := range chars {
				apply(c, "characters", i)
			}
		}
	}
	return result, receipt
}

func (s *Store) resolveStoryPresentationSettings(input, current *StoryPresentationSettings) (*StoryPresentationSettings, error) {
	settings, cur := NormalizeStoryPresentationSettings(input), NormalizeStoryPresentationSettings(current)
	resolveDefault := func(layer string, sel, prev *PresentationMaterial, allow *StoryPresentationSettings, keepFocus bool, sentinel error) (*PresentationMaterial, error) {
		if sel == nil {
			return nil, nil
		}
		if keepFocus && !sel.Focus.valid() {
			return nil, sentinel
		}
		if current != nil && prev != nil && sel.ItemID == prev.ItemID && sel.AssetID == prev.AssetID {
			out := prev.clone()
			if keepFocus {
				out.Focus = sel.Focus
			}
			return &out, nil
		}
		raw, _ := json.Marshal(map[string]any{layer: sel})
		stage, receipt := ResolvePresentationPatch(s.root, nil, raw, allow)
		if receipt.Ignored > 0 {
			slog.Warn("[interactive-presentation] default "+layer+" rejected", "item_id", sel.ItemID, "asset_id", sel.AssetID, "reasons", receipt.Reasons)
			return nil, sentinel
		}
		out := stage.Ambient
		if layer == "background" {
			out = stage.Background
			if out != nil && keepFocus {
				out.Focus = sel.Focus
			}
		}
		return out, nil
	}
	var err error
	if settings.DefaultAmbient, err = resolveDefault("ambient", settings.DefaultAmbient, cur.DefaultAmbient, &StoryPresentationSettings{Ambient: true}, false, ErrDefaultAmbient); err != nil {
		return nil, err
	}
	settings.DefaultBackground, err = resolveDefault("background", settings.DefaultBackground, cur.DefaultBackground, nil, true, ErrDefaultBackground)
	return settings, err
}

func ResolvePresentationPatch(workspace string, base *TurnPresentation, raw json.RawMessage, settings *StoryPresentationSettings) (*TurnPresentation, *PresentationReceipt) {
	var items []lore.Item
	var loadErr error
	loaded := false
	return ApplyPresentationPatch(base, raw, settings, func(itemID, assetID, mimePrefix string) (PresentationMaterial, error) {
		if !loaded {
			items, loadErr = lore.NewStore(workspace).List()
			loaded = true
		}
		if loadErr != nil {
			slog.Warn("[interactive-presentation] failed to read Lore materials", "error", loadErr)
			return PresentationMaterial{}, fmt.Errorf("material catalog unavailable")
		}
		for _, item := range items {
			if item.ID != itemID {
				continue
			}
			for _, m := range item.ResolvedMaterials {
				if m.ID != assetID || !strings.HasPrefix(m.MIMEType, mimePrefix) {
					continue
				}
				full, err := book.SafePath(workspace, m.Path)
				if err != nil {
					break
				}
				root, rErr := filepath.EvalSymlinks(workspace)
				res, pErr := filepath.EvalSymlinks(full)
				info, sErr := os.Stat(full)
				if rErr != nil || pErr != nil || sErr != nil || !info.Mode().IsRegular() || res != filepath.Join(root, filepath.FromSlash(m.Path)) {
					break
				}
				sel := PresentationMaterial{ItemID: item.ID, AssetID: m.ID, Path: m.Path, Name: m.Name}
				if enc, _ := json.Marshal(sel); len(enc) > 2048 {
					return PresentationMaterial{}, fmt.Errorf("material identity exceeds 2048 bytes")
				}
				return sel, nil
			}
			break
		}
		return PresentationMaterial{}, fmt.Errorf("enabled associated %s material or local file unavailable", mimePrefix)
	})
}
