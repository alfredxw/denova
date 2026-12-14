package interactive

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	mathrand "math/rand"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	storyDirectorVersion                = 6
	DefaultStoryDirectorID              = "default"
	MaxStoryDirectorStrategyPromptBytes = StoryContextMaxBytes
	DefaultRuleVisibilityMode           = RuleVisibilityModeAuditOnly
	RuleVisibilityModeAuditOnly         = "audit_only"
	RuleVisibilityModePublicRoll        = "public_roll"

	maxInteractiveTextBytes      = 4000
	maxInteractiveListItems      = 24
	turnCheckAllowedDifficulties = "very_easy/easy/normal/hard/very_hard"
	turnCheckAllowedTemplates    = "dice_check"
	turnCheckAllowedDice         = "1d20"
	turnCheckAllowedRollModes    = "normal/advantage/disadvantage"
)

var (
	ErrStoryDirectorRevisionConflict = errors.New("game preset changed elsewhere; reload before saving")
	turnCheckD20DifficultyTargets    = map[string]float64{"very_easy": 2, "easy": 5, "normal": 10, "hard": 15, "very_hard": 20}
)

type StoryDirector struct {
	Version           int                           `json:"version"`
	ID                string                        `json:"id"`
	Name              string                        `json:"name"`
	Description       string                        `json:"description"`
	ModuleRefs        StoryDirectorModuleRefs       `json:"module_refs,omitempty"`
	Strategy          StoryDirectorStrategy         `json:"strategy"`
	EventPackages     []EventPackage                `json:"event_packages,omitempty"`
	TRPGSystem        StoryDirectorTRPGSystem       `json:"trpg_system"`
	ActorState        StoryDirectorActorStateSystem `json:"actor_state,omitempty"`
	ResolvedSnapshot  StoryDirectorResolvedSnapshot `json:"resolved_snapshot,omitempty"`
	Path              string                        `json:"path,omitempty"`
	Custom            bool                          `json:"custom"`
	BuiltinOverridden bool                          `json:"builtin_overridden,omitempty"`
	Invalid           bool                          `json:"invalid,omitempty"`
	Error             string                        `json:"error,omitempty"`
	CreatedAt         string                        `json:"created_at,omitempty"`
	UpdatedAt         string                        `json:"updated_at,omitempty"`
	Revision          string                        `json:"revision,omitempty"`
}

type StoryDirectorStrategy struct {
	RuleStateConsumptionMode string `json:"rule_state_consumption_mode,omitempty"`
	RuleVisibilityMode       string `json:"rule_visibility_mode,omitempty"`
	PromptMarkdown           string `json:"prompt_markdown,omitempty"`
}

type StoryDirectorTRPGSystem struct {
	RuleTemplates []RuleCheck `json:"rule_templates,omitempty"`
}

type DirectorEvent struct {
	ID                      string   `json:"id,omitempty"`
	Name                    string   `json:"name,omitempty"`
	Category                string   `json:"category,omitempty"`
	Status                  string   `json:"status,omitempty"`
	Enabled                 bool     `json:"enabled"`
	Summary                 string   `json:"summary,omitempty"`
	PublicSummary           string   `json:"public_summary,omitempty"`
	HiddenTruth             string   `json:"hidden_truth,omitempty"`
	Template                string   `json:"template,omitempty"`
	NormalizedTrigger       string   `json:"normalized_trigger,omitempty"`
	Intensity               string   `json:"intensity,omitempty"`
	RequiredForeshadowing   []string `json:"required_foreshadowing,omitempty"`
	PayoffTarget            string   `json:"payoff_target,omitempty"`
	Reward                  string   `json:"reward,omitempty"`
	Cost                    string   `json:"cost,omitempty"`
	FailureLevel            string   `json:"failure_level,omitempty"`
	CompatibleGenres        []string `json:"compatible_genres,omitempty"`
	IncompatibleStateFlags  []string `json:"incompatible_state_flags,omitempty"`
	UserConfigured          bool     `json:"user_configured,omitempty"`
	DirectorInstructionNote string   `json:"director_instruction_note,omitempty"`
}

type RuleCheck struct {
	ID                  string             `json:"id,omitempty"`
	Label               string             `json:"label,omitempty"`
	Dice                string             `json:"dice,omitempty"`
	Modifier            float64            `json:"modifier,omitempty"`
	FailurePolicy       string             `json:"failure_policy,omitempty"`
	DifficultyGuidance  string             `json:"difficulty_guidance,omitempty"`
	StateEffectGuidance string             `json:"state_effect_guidance,omitempty"`
	Trigger             string             `json:"trigger,omitempty"`
	MustCheckExamples   []string           `json:"must_check_examples,omitempty"`
	SkipCheckExamples   []string           `json:"skip_check_examples,omitempty"`
	SuccessHint         string             `json:"success_hint,omitempty"`
	FailureHint         string             `json:"failure_hint,omitempty"`
	StateBindings       []RuleStateBinding `json:"state_bindings,omitempty"`
}

type TurnCheckRequest struct {
	Action       string                `json:"action" jsonschema_description:"The player's actual attempted action this turn."`
	Intent       string                `json:"intent" jsonschema_description:"The goal the player intends to achieve through this action."`
	Challenge    string                `json:"challenge" jsonschema_description:"The risk, obstacle, or conflict that requires a fixed d20 check."`
	Cost         string                `json:"cost" jsonschema_description:"Potential consequences such as failure, exposure, resource loss, or relationship damage."`
	State        string                `json:"state" jsonschema_description:"Only visible state, resources, position, relationships, or restrictions directly relevant to this check."`
	Adjudication TurnCheckAdjudication `json:"adjudication,omitempty" jsonschema_description:"Pre-roll adjudication: why a check is required, the stakes, the difficulty basis, and the advantage/disadvantage basis. Reference state with actor_id and field_id."`
	Rule         TurnCheckRule         `json:"rule,omitempty" jsonschema_description:"Optional rule settings. Defaults are template=dice_check and roll_mode=normal. For a TRPG template, include template_id, label, and failure_policy; the backend applies template constants. For a state binding, include binding_id, actor_id, and target_actor_id when required."`
	Bonuses      []TurnCheckBonus      `json:"bonuses,omitempty" jsonschema_description:"Runtime bonuses and penalties. Positive values are favorable and negative values are unfavorable; both are added to the fixed d20 total."`
	Difficulty   string                `json:"difficulty" jsonschema:"enum=very_easy,enum=easy,enum=normal,enum=hard,enum=very_hard" jsonschema_description:"Use exactly one of very_easy/easy/normal/hard/very_hard. Use normal for ordinary difficulty, never medium or moderate."`
	Outcomes     TurnCheckOutcomes     `json:"outcomes" jsonschema_description:"Define result for all four tiers: critical_success, success, failure, and critical_failure. Optional state_changes are returned only for the selected outcome."`
}

type TurnCheckAdjudication struct {
	Reason           string          `json:"reason,omitempty" jsonschema_description:"Why this action requires a fixed check instead of direct adjudication."`
	Stakes           string          `json:"stakes,omitempty" jsonschema_description:"The explicit risk, cost, or irreversible consequence of this check."`
	DifficultyReason string          `json:"difficulty_reason,omitempty" jsonschema_description:"The basis for the selected difficulty."`
	RollModeReason   string          `json:"roll_mode_reason,omitempty" jsonschema_description:"The basis for advantage, disadvantage, or a normal roll."`
	StateRefs        []ActorStateRef `json:"state_refs,omitempty" jsonschema_description:"State fields directly used in adjudication. Each item uses actor_id and a field_id from the story's frozen schema."`
}

type ActorStateRef struct {
	ActorID string `json:"actor_id" jsonschema_description:"Actor ID."`
	FieldID string `json:"field_id" jsonschema_description:"State name/ID from the story's frozen schema."`
}

type TurnCheckRule struct {
	Template      string `json:"template,omitempty" jsonschema:"enum=dice_check" jsonschema_description:"Optional rule template; when present it must be dice_check."`
	TemplateID    string `json:"template_id,omitempty" jsonschema_description:"Matched TRPG check configuration ID for auditing."`
	Label         string `json:"label,omitempty" jsonschema_description:"Matched TRPG check configuration label for auditing."`
	FailurePolicy string `json:"failure_policy,omitempty" jsonschema:"enum=fail_forward,enum=success_at_cost,enum=blocked,enum=hard_failure" jsonschema_description:"Failure policy from the matched template for auditing."`
	RollMode      string `json:"roll_mode,omitempty" jsonschema:"enum=normal,enum=advantage,enum=disadvantage" jsonschema_description:"Optional roll mode. normal rolls once; advantage keeps the higher roll; disadvantage keeps the lower roll."`
	BindingID     string `json:"binding_id,omitempty" jsonschema_description:"Optional State Binding scenario ID. When set, the tool reads state and computes modifiers from the TRPG configuration."`
	ActorID       string `json:"actor_id,omitempty" jsonschema_description:"Acting Actor ID for State Binding; required when binding_id is set."`
	TargetActorID string `json:"target_actor_id,omitempty" jsonschema_description:"Target Actor ID for State Binding; required when the binding defines target_template_id."`
}

type TurnCheckBonus struct {
	Kind    string  `json:"kind,omitempty" jsonschema_description:"Modifier source type, such as attribute/state/equipment/environment/help/other."`
	ActorID string  `json:"actor_id,omitempty" jsonschema_description:"Actor ID supplying structured state; omit when there is no state source."`
	FieldID string  `json:"field_id,omitempty" jsonschema_description:"Field ID supplying structured state; omit when there is no state source."`
	Reason  string  `json:"reason" jsonschema_description:"Reason for the bonus or penalty, grounded in current state or known setting facts."`
	Value   float64 `json:"value" jsonschema_description:"Modifier value. Positive values increase the check total; negative values decrease it."`
}

type TurnCheckOutcomes struct {
	CriticalSuccess TurnCheckOutcome `json:"critical_success" jsonschema_description:"Critical-success consequence, selected only on a natural 20."`
	Success         TurnCheckOutcome `json:"success" jsonschema_description:"Success consequence, selected when the d20 total reaches the target."`
	Failure         TurnCheckOutcome `json:"failure" jsonschema_description:"Failure consequence, selected when neither success nor critical failure applies."`
	CriticalFailure TurnCheckOutcome `json:"critical_failure" jsonschema_description:"Critical-failure consequence, selected only on a natural 1."`
}

type TurnCheckOutcome struct {
	Result       string            `json:"result" jsonschema_description:"Final consequence that the narrative must follow when this tier is selected."`
	StateChanges []TurnStateChange `json:"state_changes,omitempty" jsonschema_description:"Optional structured state deltas caused directly by this check."`
}

type TurnStateChange struct {
	ActorID string  `json:"actor_id" jsonschema_description:"Actor ID to change."`
	FieldID string  `json:"field_id" jsonschema_description:"Number-state name/ID from the story's frozen schema."`
	Change  float64 `json:"change" jsonschema_description:"Numeric delta; negative decreases and positive increases."`
	Reason  string  `json:"reason,omitempty" jsonschema_description:"Why this outcome causes the state change."`
}

type RuleResolution struct {
	ID                string                 `json:"id,omitempty"`
	Request           TurnCheckRequest       `json:"request"`
	Result            RuleResult             `json:"result"`
	StateConsumption  *RuleStateConsumption  `json:"state_consumption,omitempty"`
	StateBinding      *RuleStateBindingAudit `json:"state_binding,omitempty"`
	TerminalCandidate *TerminalCandidate     `json:"terminal_candidate,omitempty"`
	RuleConstraints   []string               `json:"rule_constraints,omitempty"`
	CreatedAt         string                 `json:"created_at,omitempty"`
	Seed              int64                  `json:"seed,omitempty"`
}

type RuleResult struct {
	ID                  string            `json:"id,omitempty"`
	Label               string            `json:"label,omitempty"`
	Kind                string            `json:"kind,omitempty"`
	Mode                string            `json:"mode,omitempty"`
	Dice                string            `json:"dice,omitempty"`
	Rolls               []int             `json:"rolls,omitempty"`
	RollTotal           float64           `json:"roll_total,omitempty"`
	Modifier            float64           `json:"modifier,omitempty"`
	Difficulty          float64           `json:"difficulty,omitempty"`
	Total               float64           `json:"total,omitempty"`
	Outcome             string            `json:"outcome"`
	Seed                int64             `json:"seed,omitempty"`
	Constraints         []string          `json:"constraints,omitempty"`
	Error               string            `json:"error,omitempty"`
	RollMode            string            `json:"roll_mode,omitempty"`
	KeptRoll            float64           `json:"kept_roll,omitempty"`
	BonusTotal          float64           `json:"bonus_total,omitempty"`
	BonusDetails        []TurnCheckBonus  `json:"bonus_details,omitempty"`
	BaseTarget          float64           `json:"base_target,omitempty"`
	Target              float64           `json:"target,omitempty"`
	RequestedDifficulty string            `json:"requested_difficulty,omitempty"`
	EffectiveDifficulty string            `json:"effective_difficulty,omitempty"`
	DifficultyShift     int               `json:"difficulty_shift,omitempty"`
	StoryRollModifier   int               `json:"story_roll_modifier,omitempty"`
	Result              string            `json:"result,omitempty"`
	StateChanges        []TurnStateChange `json:"state_changes,omitempty"`
}

type RuleResolutionToolOutput struct {
	ResolutionID        string            `json:"resolution_id"`
	Label               string            `json:"label,omitempty"`
	Dice                string            `json:"dice"`
	RollMode            string            `json:"roll_mode"`
	Rolls               []int             `json:"rolls"`
	KeptRoll            int               `json:"kept_roll"`
	BonusTotal          float64           `json:"bonus_total"`
	BonusDetails        []TurnCheckBonus  `json:"bonus_details,omitempty"`
	BaseTarget          float64           `json:"base_target"`
	Total               float64           `json:"total"`
	Difficulty          string            `json:"difficulty"`
	RequestedDifficulty string            `json:"requested_difficulty,omitempty"`
	DifficultyShift     int               `json:"difficulty_shift,omitempty"`
	Target              float64           `json:"target"`
	Outcome             string            `json:"outcome"`
	Result              string            `json:"result"`
	Cost                string            `json:"cost,omitempty"`
	Stakes              string            `json:"stakes,omitempty"`
	StateChanges        []TurnStateChange `json:"state_changes,omitempty"`
}

type RuleResolutionModelOutput struct {
	ResolutionID      string             `json:"resolution_id"`
	Outcome           string             `json:"outcome"`
	Result            string             `json:"result"`
	StateChanges      []TurnStateChange  `json:"state_changes,omitempty"`
	TerminalCandidate *TerminalCandidate `json:"terminal_candidate,omitempty"`
}

type TerminalCandidate struct {
	Type    string `json:"type,omitempty"`
	Reason  string `json:"reason,omitempty"`
	CheckID string `json:"check_id,omitempty"`
}

type TerminalOutcome struct {
	Terminal              bool     `json:"terminal"`
	Type                  string   `json:"type,omitempty"`
	Reason                string   `json:"reason,omitempty"`
	FinalNarrativeSummary string   `json:"final_narrative_summary,omitempty"`
	CausedByTurnID        string   `json:"caused_by_turn_id,omitempty"`
	RuleResolutionID      string   `json:"rule_resolution_id,omitempty"`
	RestartSuggestions    []string `json:"restart_suggestions,omitempty"`
}

func DefaultStoryDirector() StoryDirector {
	return normalizeStoryDirector(StoryDirector{
		Version: storyDirectorVersion, ID: DefaultStoryDirectorID, Name: "默认游戏预设",
		Description: "组合叙事、事件、规则、状态、图像与可自定义的 Game Agent 长短期规划模板。",
		ModuleRefs:  DefaultStoryDirectorModuleRefs(),
		Strategy: StoryDirectorStrategy{
			RuleStateConsumptionMode: DefaultRuleStateConsumptionMode,
			RuleVisibilityMode:       DefaultRuleVisibilityMode,
			PromptMarkdown:           DefaultStoryPlanningTemplateMarkdown(),
		},
		EventPackages: []EventPackage{tellerEventPackageFromModule(DefaultEventPackageModule())},
		TRPGSystem:    DefaultRuleSystemModule().TRPGSystem,
		ActorState:    DefaultActorStateModule().ActorState,
	})
}

func DefaultStoryPlanningTemplateMarkdown() string {
	return strings.TrimSpace(`## Long-term direction

Define the likely end states, irreversible transformations, central dramatic question, and what must remain open to player choice. Plan possibilities rather than a fixed script.

## Mid-term arcs

Track the next major arcs, their prerequisites, escalation, turning points, and possible exits. Explain how each arc advances or complicates the long-term direction.

## Near-term beats

Plan the next few meaningful beats with purpose, pressure, information, consequences, and a return point for player agency. Vary intensity and leave room for detours.

## Character deployment

Assign active, resting, entering, and exiting characters. Track each important character's current motive, agency, relationship movement, and next useful collision. Avoid crowding every beat with the same cast.

## Threads and payoffs

Track open promises, clues, mysteries, threats, debts, setups, and expected payoff windows. Give important payoffs perceptible preparation and retire threads that no longer serve the story.

## Branch possibilities

Preserve distinct responses to the player's plausible directions. State what can change, what remains invariant, and how abandoned preparation can be recycled without forcing the player back onto a route.

## Continuity and replanning

Record constraints from committed history, Actor State, Lore, and user intent. State the triggers that require a local adjustment or a full replan. Wrap an exact Lore name in double brackets only when that character is likely to need full context in the next few turns; use plain text for distant cast.`)
}

func normalizeStoryDirector(d StoryDirector) StoryDirector {
	d.Version, d.ID = storyDirectorVersion, NormalizeStoryDirectorID(d.ID)
	d.Name, d.Description = trimBytes(firstNonEmptyString(d.Name, d.ID, "游戏预设"), 256), trimBytes(d.Description, 1024)
	d.ModuleRefs = NormalizeStoryDirectorModuleRefs(d.ModuleRefs)
	if StoryDirectorModuleRefsEmpty(d.ModuleRefs) {
		d.ModuleRefs = DefaultStoryDirectorModuleRefs()
	}
	d.Strategy = StoryDirectorStrategy{
		RuleStateConsumptionMode: normalizeRuleStateConsumptionMode(d.Strategy.RuleStateConsumptionMode),
		RuleVisibilityMode:       normalizeRuleVisibilityMode(d.Strategy.RuleVisibilityMode),
		PromptMarkdown:           trimBytes(d.Strategy.PromptMarkdown, MaxStoryDirectorStrategyPromptBytes),
	}
	d.EventPackages, d.TRPGSystem.RuleTemplates = normalizeEventPackagesNoDefault(d.EventPackages), normalizeRuleChecks(d.TRPGSystem.RuleTemplates)
	if d.ModuleRefs.ActorStateDisabled {
		d.ActorState = normalizeActorStateSystem(StoryDirectorActorStateSystem{})
	} else {
		d.ActorState = normalizeActorStateSystem(d.ActorState)
	}
	d.TRPGSystem, d.ResolvedSnapshot = resolveRuleStateFieldIDs(d.ActorState, d.TRPGSystem), normalizeStoryDirectorResolvedSnapshot(d.ResolvedSnapshot)
	return d
}

func normalizeRuleVisibilityMode(mode string) string {
	if strings.TrimSpace(mode) == RuleVisibilityModePublicRoll {
		return RuleVisibilityModePublicRoll
	}
	return RuleVisibilityModeAuditOnly
}

func StoryDirectorRuleSummary(director StoryDirector, limitBytes int) string {
	director = normalizeStoryDirector(director)
	data, err := json.MarshalIndent(map[string]any{
		"source":         map[string]string{"kind": "story_rule_summary"},
		"limits":         map[string]int{"max_bytes": limitBytes},
		"rule_policy":    map[string]string{"state_consumption_mode": director.Strategy.RuleStateConsumptionMode, "visibility_mode": director.Strategy.RuleVisibilityMode},
		"rule_system_id": director.ModuleRefs.RuleSystemID,
		"trpg_system":    director.TRPGSystem,
	}, "", "  ")
	if err != nil {
		return ""
	}
	return trimBytes(string(data), limitBytes)
}

func StoryRuleSummary(runtime StoryDirector, limitBytes int) string {
	return StoryDirectorRuleSummary(runtime, limitBytes)
}

func NormalizeStoryDirectorID(id string) string {
	id = strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(strings.ToLower(id)), "_", "-"), " ", "-")
	var sb strings.Builder
	lastDash := false
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
			lastDash = false
		} else if r == '-' && !lastDash {
			sb.WriteRune('-')
			lastDash = true
		}
	}
	return strings.Trim(sb.String(), "-")
}

// ParseLoreReferences extracts unique [[name]] references from free-form model-visible content.
func ParseLoreReferences(content string) []string {
	result, seen := []string{}, map[string]bool{}
	for {
		_, after, ok := strings.Cut(content, "[[")
		if !ok {
			return result
		}
		raw, rest, ok := strings.Cut(after, "]]")
		if !ok {
			return result
		}
		if name, key := strings.TrimSpace(raw), strings.ToLower(strings.TrimSpace(raw)); name != "" && !seen[key] {
			seen[key] = true
			result = append(result, name)
		}
		content = rest
	}
}

func normalizeRuleResolutionPointer(r *RuleResolution) *RuleResolution {
	if r == nil {
		return nil
	}
	n := *r
	n.Request = NormalizeTurnCheckRequest(n.Request)
	n.Result.BonusDetails, n.Result.StateChanges = normalizeTurnCheckBonuses(n.Result.BonusDetails), normalizeTurnStateChanges(n.Result.StateChanges)
	n.StateConsumption, n.StateBinding = normalizeRuleStateConsumptionPointer(n.StateConsumption), normalizeRuleStateBindingAuditPointer(n.StateBinding)
	n.RuleConstraints = normalizeStringListLimit(n.RuleConstraints, maxInteractiveListItems)
	return &n
}

func normalizeTerminalOutcomePointer(o *TerminalOutcome) *TerminalOutcome {
	if o == nil || !o.Terminal {
		return nil
	}
	n := *o
	n.Type, n.Reason, n.FinalNarrativeSummary = trimBytes(n.Type, 128), trimBytes(n.Reason, maxInteractiveTextBytes), trimBytes(n.FinalNarrativeSummary, maxInteractiveTextBytes)
	n.CausedByTurnID, n.RuleResolutionID = trimBytes(n.CausedByTurnID, 128), trimBytes(n.RuleResolutionID, 128)
	if n.RestartSuggestions = normalizeStringListLimit(n.RestartSuggestions, 5); len(n.RestartSuggestions) == 0 {
		n.RestartSuggestions = DefaultTerminalRestartSuggestions()
	}
	return &n
}

func DefaultTerminalRestartSuggestions() []string {
	return []string{"从上一安全回合创建新分支，改用更稳妥的行动。", "从关键选择前创建新分支，先收集情报、资源或盟友。"}
}

func NormalizeTurnCheckRequest(req TurnCheckRequest) TurnCheckRequest {
	req.Action, req.Intent = trimBytes(req.Action, maxInteractiveTextBytes), trimBytes(req.Intent, maxInteractiveTextBytes)
	req.Challenge, req.Cost, req.State = trimBytes(req.Challenge, maxInteractiveTextBytes), trimBytes(req.Cost, maxInteractiveTextBytes), trimBytes(req.State, maxInteractiveTextBytes)
	req.Adjudication = TurnCheckAdjudication{
		Reason: trimBytes(req.Adjudication.Reason, maxInteractiveTextBytes), Stakes: trimBytes(req.Adjudication.Stakes, maxInteractiveTextBytes),
		DifficultyReason: trimBytes(req.Adjudication.DifficultyReason, maxInteractiveTextBytes), RollModeReason: trimBytes(req.Adjudication.RollModeReason, maxInteractiveTextBytes),
		StateRefs: normalizeActorStateRefs(req.Adjudication.StateRefs),
	}
	req.Rule.Template = firstNonEmptyString(normalizeTurnCheckEnumToken(req.Rule.Template), "dice_check")
	req.Rule.TemplateID, req.Rule.Label = trimBytes(req.Rule.TemplateID, 128), trimBytes(req.Rule.Label, 256)
	if strings.TrimSpace(req.Rule.FailurePolicy) != "" {
		req.Rule.FailurePolicy = normalizeTurnCheckEnumToken(req.Rule.FailurePolicy)
	}
	req.Rule.RollMode = firstNonEmptyString(normalizeTurnCheckEnumToken(req.Rule.RollMode), "normal")
	req.Rule.BindingID, req.Rule.ActorID, req.Rule.TargetActorID = normalizeActorStateID(req.Rule.BindingID), normalizeStatePanelActorID(req.Rule.ActorID), normalizeStatePanelActorID(req.Rule.TargetActorID)
	req.Difficulty, req.Bonuses = normalizeTurnCheckDifficulty(req.Difficulty), normalizeTurnCheckBonuses(req.Bonuses)
	normOut := func(o TurnCheckOutcome) TurnCheckOutcome {
		return TurnCheckOutcome{Result: trimBytes(o.Result, maxInteractiveTextBytes), StateChanges: normalizeTurnStateChanges(o.StateChanges)}
	}
	req.Outcomes = TurnCheckOutcomes{
		CriticalSuccess: normOut(req.Outcomes.CriticalSuccess), Success: normOut(req.Outcomes.Success),
		Failure: normOut(req.Outcomes.Failure), CriticalFailure: normOut(req.Outcomes.CriticalFailure),
	}
	return req
}

func ValidateTurnCheckRequest(req TurnCheckRequest) error {
	for _, f := range [][2]string{{"action", req.Action}, {"intent", req.Intent}, {"challenge", req.Challenge}, {"cost", req.Cost}, {"state", req.State}} {
		if strings.TrimSpace(f[1]) == "" {
			return fmt.Errorf("prepare_interactive_turn is missing %s", f[0])
		}
	}
	if req.Rule.Template != "" && normalizeTurnCheckEnumToken(req.Rule.Template) != "dice_check" {
		return fmt.Errorf("prepare_interactive_turn invalid rule.template: %s (allowed: %s)", req.Rule.Template, turnCheckAllowedTemplates)
	}
	if req.Rule.FailurePolicy != "" && !validRuleCheckFailurePolicy(req.Rule.FailurePolicy) {
		return fmt.Errorf("prepare_interactive_turn invalid rule.failure_policy: %s", req.Rule.FailurePolicy)
	}
	if _, ok := turnCheckDifficultyTarget(req.Difficulty); !ok {
		return fmt.Errorf("prepare_interactive_turn invalid difficulty: %s (allowed: %s)", req.Difficulty, turnCheckAllowedDifficulties)
	}
	for name, o := range map[string]TurnCheckOutcome{
		"critical_success": req.Outcomes.CriticalSuccess, "success": req.Outcomes.Success,
		"failure": req.Outcomes.Failure, "critical_failure": req.Outcomes.CriticalFailure,
	} {
		if strings.TrimSpace(o.Result) == "" {
			return fmt.Errorf("prepare_interactive_turn outcomes.%s is missing result", name)
		}
		for _, ch := range o.StateChanges {
			if ch.ActorID == "" || ch.FieldID == "" {
				return fmt.Errorf("prepare_interactive_turn outcomes.%s.state_changes requires actor_id and field_id", name)
			}
		}
	}
	return nil
}

func ResolveTurnRulesWithStorySettings(storyID, branchID string, state map[string]any, director StoryDirector, settings StoryCheckSettings, req TurnCheckRequest) (RuleResolution, error) {
	return resolveTurnRulesWithSeedAndDirectorAndSettings(storyID, branchID, state, director, settings, req, 0)
}

func resolveTurnRulesWithSeed(storyID, branchID string, state map[string]any, req TurnCheckRequest, seed int64) (RuleResolution, error) {
	return resolveTurnRulesWithSeedAndDirectorAndSettings(storyID, branchID, state, StoryDirector{}, StoryCheckSettings{}, req, seed)
}

func resolveTurnRulesWithSeedAndDirectorAndSettings(storyID, branchID string, state map[string]any, director StoryDirector, settings StoryCheckSettings, req TurnCheckRequest, seed int64) (RuleResolution, error) {
	req = NormalizeTurnCheckRequest(req)
	if err := ValidateTurnCheckRequest(req); err != nil {
		return RuleResolution{}, err
	}
	settings, director = normalizeStoryCheckSettings(settings), normalizeStoryDirector(director)
	templateModifier, err := applyTurnCheckTemplate(&req, director.TRPGSystem.RuleTemplates)
	if err != nil {
		return RuleResolution{}, err
	}
	bindingAudit, err := resolveRuleStateBinding(state, director, req)
	if err != nil {
		return RuleResolution{}, err
	}
	if seed == 0 {
		seed = newRuleSeed()
	}
	rolls, keptRoll, err := rollTurnCheck(seed, req.Rule.RollMode)
	if err != nil {
		return RuleResolution{}, err
	}
	manualBonus, advTotal, resTotal := 0.0, 0.0, 0.0
	for _, b := range req.Bonuses {
		manualBonus += b.Value
	}
	bonusDetails := append([]TurnCheckBonus(nil), req.Bonuses...)
	if bindingAudit != nil {
		advTotal, resTotal, bindingAudit.ManualBonusTotal = bindingAudit.BindingBonusTotal, bindingAudit.BindingResistanceTotal, manualBonus
		bonusDetails = append(bonusDetails, bindingAudit.BonusDetails...)
	}
	bonusTotal := manualBonus + advTotal
	reqDiff, effDiff := req.Difficulty, storyCheckDifficulty(req.Difficulty, settings.DifficultyShift)
	baseTarget := turnCheckD20DifficultyTargets[effDiff]
	if settings.RollModifier != 0 {
		bonusTotal += float64(settings.RollModifier)
		bonusDetails = append(bonusDetails, TurnCheckBonus{Kind: "story", Reason: "Story-wide roll modifier.", Value: float64(settings.RollModifier)})
	}
	target, total := baseTarget+templateModifier+resTotal, float64(keptRoll)+bonusTotal
	outcomeName := resolveTurnCheckOutcome(keptRoll, total, target)
	outcome := req.outcomeByName(outcomeName)
	stateChanges := normalizeTurnStateChanges(outcome.StateChanges)
	if bindingAudit != nil {
		configured, warnings, err := computeBindingOutcomeStateChanges(state, director.ActorState, bindingAudit, outcomeName)
		if err != nil {
			return RuleResolution{}, err
		}
		bindingAudit.ComputedStateChanges, bindingAudit.ManualStateChanges = configured, append([]TurnStateChange(nil), stateChanges...)
		bindingAudit.Warnings = append(append(bindingAudit.Warnings, warnings...), duplicateStateChangeWarnings(configured, outcome.StateChanges)...)
		stateChanges = mergeBindingStateChanges(configured, stateChanges)
	}
	constraint := fmt.Sprintf("%s：%s，总值 %.0f / 目标 %.0f。", firstNonEmptyString(req.Challenge, req.Action), turnCheckOutcomeText(outcomeName), total, target)
	return RuleResolution{
		ID: newID("rr"), Request: req, StateBinding: bindingAudit, RuleConstraints: []string{constraint},
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Seed: seed,
		Result: RuleResult{
			ID: "check_1", Label: firstNonEmptyString(req.Rule.Label, req.Challenge, req.Action), Kind: "dice_check", Mode: "d20_dc",
			Dice: "1d20", Rolls: rolls, RollTotal: float64(keptRoll), Modifier: templateModifier + resTotal, Difficulty: target, Total: total,
			Outcome: outcomeName, Seed: seed, Constraints: []string{constraint}, RollMode: req.Rule.RollMode, KeptRoll: float64(keptRoll),
			BonusTotal: bonusTotal, BonusDetails: bonusDetails, BaseTarget: baseTarget, Target: target,
			RequestedDifficulty: reqDiff, EffectiveDifficulty: effDiff, DifficultyShift: settings.DifficultyShift,
			StoryRollModifier: settings.RollModifier, Result: outcome.Result, StateChanges: stateChanges,
		},
	}, nil
}

func (req TurnCheckRequest) outcomeByName(name string) TurnCheckOutcome {
	switch name {
	case "critical_success":
		return req.Outcomes.CriticalSuccess
	case "success":
		return req.Outcomes.Success
	case "critical_failure":
		return req.Outcomes.CriticalFailure
	default:
		return req.Outcomes.Failure
	}
}

func (r RuleResolution) ToolOutput() RuleResolutionToolOutput {
	kept := int(r.Result.KeptRoll)
	if kept == 0 {
		kept = int(r.Result.RollTotal)
	}
	return RuleResolutionToolOutput{
		ResolutionID: r.ID, Label: r.Result.Label, Dice: firstNonEmptyString(r.Result.Dice, "1d20"), RollMode: firstNonEmptyString(r.Result.RollMode, "normal"),
		Rolls: append([]int(nil), r.Result.Rolls...), KeptRoll: kept, BonusTotal: r.Result.BonusTotal, BonusDetails: append([]TurnCheckBonus(nil), r.Result.BonusDetails...),
		BaseTarget: r.Result.BaseTarget, Total: r.Result.Total, Difficulty: firstNonEmptyString(r.Result.EffectiveDifficulty, r.Request.Difficulty),
		RequestedDifficulty: r.Result.RequestedDifficulty, DifficultyShift: r.Result.DifficultyShift, Target: r.Result.Target,
		Outcome: r.Result.Outcome, Result: r.Result.Result, Cost: r.Request.Cost, Stakes: r.Request.Adjudication.Stakes,
		StateChanges: append([]TurnStateChange(nil), r.Result.StateChanges...),
	}
}

func (r RuleResolution) ModelToolOutput() RuleResolutionModelOutput {
	return RuleResolutionModelOutput{ResolutionID: r.ID, Outcome: r.Result.Outcome, Result: r.Result.Result, StateChanges: append([]TurnStateChange(nil), r.Result.StateChanges...), TerminalCandidate: r.TerminalCandidate}
}

func applyTurnCheckTemplate(req *TurnCheckRequest, checks []RuleCheck) (float64, error) {
	if len(checks) == 0 {
		return 0, nil
	}
	if len(checks) == 1 {
		req.Rule.TemplateID, req.Rule.Label, req.Rule.FailurePolicy = checks[0].ID, checks[0].Label, checks[0].FailurePolicy
		return checks[0].Modifier, nil
	}
	ids := make([]string, 0, len(checks))
	for _, c := range checks {
		if c.ID == req.Rule.TemplateID {
			req.Rule.Label, req.Rule.FailurePolicy = c.Label, c.FailurePolicy
			return c.Modifier, nil
		}
		ids = append(ids, c.ID)
	}
	return 0, fmt.Errorf("prepare_interactive_turn rule.template_id must match one of: %s", strings.Join(ids, ", "))
}

func normalizeTurnCheckBonuses(values []TurnCheckBonus) []TurnCheckBonus {
	if len(values) == 0 {
		return nil
	}
	out := make([]TurnCheckBonus, 0, min(len(values), maxInteractiveListItems))
	for _, v := range values[:min(len(values), maxInteractiveListItems)] {
		v.Kind, v.ActorID, v.FieldID, v.Reason = normalizeTurnCheckEnumToken(v.Kind), normalizeStatePanelActorID(v.ActorID), normalizeActorStateFieldName(v.FieldID), trimBytes(v.Reason, 512)
		out = append(out, v)
	}
	return out
}

func normalizeTurnStateChanges(values []TurnStateChange) []TurnStateChange {
	if len(values) == 0 {
		return nil
	}
	out := make([]TurnStateChange, 0, min(len(values), maxInteractiveListItems))
	for _, v := range values[:min(len(values), maxInteractiveListItems)] {
		v.ActorID, v.FieldID, v.Reason = normalizeStatePanelActorID(v.ActorID), normalizeActorStateFieldName(v.FieldID), trimBytes(v.Reason, 512)
		out = append(out, v)
	}
	return out
}

func normalizeActorStateRefs(values []ActorStateRef) []ActorStateRef {
	var out []ActorStateRef
	seen := map[string]bool{}
	for _, v := range values[:min(len(values), maxInteractiveListItems)] {
		v.ActorID, v.FieldID = normalizeStatePanelActorID(v.ActorID), normalizeActorStateFieldName(v.FieldID)
		key := v.ActorID + "\x00" + actorStateFieldNameKey(v.FieldID)
		if v.ActorID != "" && v.FieldID != "" && !seen[key] {
			seen[key] = true
			out = append(out, v)
		}
	}
	return out
}

func turnCheckDifficultyTarget(difficulty string) (float64, bool) {
	t, ok := turnCheckD20DifficultyTargets[normalizeTurnCheckDifficulty(difficulty)]
	return t, ok
}
func normalizeTurnCheckDifficulty(value string) string {
	return firstNonEmptyString(normalizeTurnCheckEnumToken(value), "normal")
}
func normalizeTurnCheckEnumToken(value string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(strings.ToLower(strings.TrimSpace(value)), "-", " ")), "_")
}

func rollTurnCheck(seed int64, rollMode string) ([]int, int, error) {
	mode, count := firstNonEmptyString(normalizeTurnCheckEnumToken(rollMode), "normal"), 1
	switch mode {
	case "normal":
	case "advantage", "disadvantage":
		count = 2
	default:
		return nil, 0, fmt.Errorf("prepare_interactive_turn invalid rule.roll_mode: %s (allowed: %s)", rollMode, turnCheckAllowedRollModes)
	}
	rng, rolls := mathrand.New(mathrand.NewSource(seed)), make([]int, count)
	for i := range rolls {
		rolls[i] = rng.Intn(20) + 1
	}
	kept := rolls[0]
	if mode == "advantage" && len(rolls) > 1 {
		kept = max(kept, rolls[1])
	} else if mode == "disadvantage" && len(rolls) > 1 {
		kept = min(kept, rolls[1])
	}
	return rolls, kept, nil
}

func resolveTurnCheckOutcome(keptRoll int, total, target float64) string {
	switch {
	case keptRoll == 20:
		return "critical_success"
	case keptRoll == 1:
		return "critical_failure"
	case total >= target:
		return "success"
	default:
		return "failure"
	}
}

func turnCheckOutcomeText(outcome string) string {
	if s, ok := map[string]string{"critical_success": "大成功", "success": "成功", "critical_failure": "大失败"}[outcome]; ok {
		return s
	}
	return "失败"
}

func normalizeRuleCheck(check RuleCheck, index int) RuleCheck {
	if check.ID = strings.TrimSpace(check.ID); check.ID == "" {
		check.ID = fmt.Sprintf("check_%d", index+1)
	}
	check.Label = strings.TrimSpace(firstNonEmptyString(check.Label, check.ID))
	check.Dice = firstNonEmptyString(strings.ToLower(strings.TrimSpace(check.Dice)), "1d20")
	check.FailurePolicy = firstNonEmptyString(normalizeTurnCheckEnumToken(check.FailurePolicy), "fail_forward")
	check.DifficultyGuidance, check.StateEffectGuidance, check.Trigger = strings.TrimSpace(check.DifficultyGuidance), strings.TrimSpace(check.StateEffectGuidance), strings.TrimSpace(check.Trigger)
	check.MustCheckExamples, check.SkipCheckExamples = normalizeStringList(check.MustCheckExamples), normalizeStringList(check.SkipCheckExamples)
	check.SuccessHint, check.FailureHint = strings.TrimSpace(check.SuccessHint), strings.TrimSpace(check.FailureHint)
	check.StateBindings = normalizeRuleStateBindings(check.StateBindings)
	return check
}

func validateRuleCheck(check RuleCheck) error {
	if firstNonEmptyString(strings.ToLower(strings.TrimSpace(check.Dice)), "1d20") != "1d20" {
		return fmt.Errorf("invalid rule check dice: %s (allowed: %s)", check.Dice, turnCheckAllowedDice)
	}
	if !validRuleCheckFailurePolicy(check.FailurePolicy) {
		return fmt.Errorf("invalid rule check failure_policy: %s", check.FailurePolicy)
	}
	return validateRuleStateBindings(check.StateBindings)
}

func validRuleCheckFailurePolicy(v string) bool {
	return slices.Contains([]string{"fail_forward", "success_at_cost", "blocked", "hard_failure"}, v)
}

func newRuleSeed() int64 {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return int64(binary.LittleEndian.Uint64(buf[:]))
	}
	return time.Now().UnixNano()
}

func numberFromAny(value any) float64 {
	if n, ok := actorStateNumber(value); ok {
		return n
	}
	if s, ok := value.(string); ok {
		out, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
		return out
	}
	return 0
}

func normalizeStringListLimit(values []string, limit int) []string {
	if limit <= 0 {
		limit = maxInteractiveListItems
	}
	return normalizeStrings(values, limit, 512)
}
func normalizeStringList(values []string) []string { return normalizeStrings(values, 0, 0) }

func normalizeStrings(values []string, limit, maxBytes int) []string {
	out, seen := make([]string, 0, len(values)), map[string]bool{}
	for _, v := range values {
		v = trimBytes(v, maxBytes)
		if key := strings.ToLower(v); v != "" && !seen[key] {
			seen[key] = true
			out = append(out, v)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out
}

func trimBytes(value string, limit int) string {
	value = strings.TrimSpace(value)
	if limit <= 0 || len(value) <= limit {
		return value
	}
	return strings.TrimSpace(truncateUTF8(value, limit))
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func truncateUTF8(value string, limit int) string {
	if limit <= 0 || len(value) <= limit {
		return value
	}
	for limit > 0 && (value[limit]&0xC0) == 0x80 {
		limit--
	}
	return value[:limit]
}
