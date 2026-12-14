package interactive

import (
	"encoding/json"
	"errors"
	"strings"
)

const (
	storyDirectorVersion                = 6
	DefaultStoryDirectorID              = "default"
	MaxStoryDirectorStrategyPromptBytes = StoryContextMaxBytes
	DefaultRuleVisibilityMode           = RuleVisibilityModeAuditOnly
	RuleVisibilityModeAuditOnly         = "audit_only"
	RuleVisibilityModePublicRoll        = "public_roll"
)

var ErrStoryDirectorRevisionConflict = errors.New("game preset changed elsewhere; reload before saving")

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
	d.EventPackages = normalizeEventPackagesNoDefault(d.EventPackages)
	d.TRPGSystem.RuleTemplates = normalizeRuleChecks(d.TRPGSystem.RuleTemplates)
	if d.ModuleRefs.ActorStateDisabled {
		d.ActorState = normalizeActorStateSystem(StoryDirectorActorStateSystem{})
	} else {
		d.ActorState = normalizeActorStateSystem(d.ActorState)
	}
	d.TRPGSystem = resolveRuleStateFieldIDs(d.ActorState, d.TRPGSystem)
	d.ResolvedSnapshot = normalizeStoryDirectorResolvedSnapshot(d.ResolvedSnapshot)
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
