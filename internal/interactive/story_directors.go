package interactive

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	storyDirectorVersion   = 6
	DefaultStoryDirectorID = "default"

	MaxStoryDirectorStrategyPromptBytes = StoryContextMaxBytes
	DefaultRuleVisibilityMode           = RuleVisibilityModeAuditOnly
	RuleVisibilityModeAuditOnly         = "audit_only"
	RuleVisibilityModePublicRoll        = "public_roll"
)

var ErrStoryDirectorRevisionConflict = errors.New("游戏预设已被其他操作更新，请重新加载后再保存 / Game Preset changed elsewhere; reload before saving")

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
	refs := DefaultStoryDirectorModuleRefs()
	defaultActorState := DefaultActorStateModule()
	return normalizeStoryDirector(StoryDirector{
		Version:     storyDirectorVersion,
		ID:          DefaultStoryDirectorID,
		Name:        "默认游戏预设",
		Description: "组合叙事、事件、规则、状态、图像与可自定义的 Game Agent 长短期规划模板。",
		ModuleRefs:  refs,
		Strategy: StoryDirectorStrategy{
			RuleStateConsumptionMode: DefaultRuleStateConsumptionMode,
			RuleVisibilityMode:       DefaultRuleVisibilityMode,
			PromptMarkdown:           DefaultStoryPlanningTemplateMarkdown(),
		},
		EventPackages: []EventPackage{tellerEventPackageFromModule(DefaultEventPackageModule())},
		TRPGSystem:    DefaultRuleSystemModule().TRPGSystem,
		ActorState:    defaultActorState.ActorState,
	})
}

// DefaultStoryPlanningTemplateMarkdown is stable model-visible scaffolding for
// branch-plan initialization. Custom presets can replace it with any Markdown;
// unique ATX H2 headings make routine section updates possible.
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

func normalizeStoryDirector(director StoryDirector) StoryDirector {
	director.Version = storyDirectorVersion
	director.ID = NormalizeStoryDirectorID(director.ID)
	director.Name = trimBytes(firstNonEmptyString(director.Name, director.ID, "游戏预设"), 256)
	director.Description = trimBytes(director.Description, 1024)
	director.ModuleRefs = NormalizeStoryDirectorModuleRefs(director.ModuleRefs)
	if StoryDirectorModuleRefsEmpty(director.ModuleRefs) {
		director.ModuleRefs = DefaultStoryDirectorModuleRefs()
	}
	director.Strategy = normalizeStoryDirectorStrategy(director.Strategy)
	director.EventPackages = normalizeEventPackagesNoDefault(director.EventPackages)
	director.TRPGSystem.RuleTemplates = normalizeRuleChecks(director.TRPGSystem.RuleTemplates)
	if director.ModuleRefs.ActorStateDisabled {
		director.ActorState = normalizeActorStateSystem(StoryDirectorActorStateSystem{})
	} else {
		director.ActorState = normalizeActorStateSystem(director.ActorState)
	}
	director.TRPGSystem = resolveRuleStateFieldIDs(director.ActorState, director.TRPGSystem)
	director.ResolvedSnapshot = normalizeStoryDirectorResolvedSnapshot(director.ResolvedSnapshot)
	return director
}

func NormalizeStoryDirectorStrategy(strategy StoryDirectorStrategy) StoryDirectorStrategy {
	return normalizeStoryDirectorStrategy(strategy)
}

func normalizeStoryDirectorStrategy(strategy StoryDirectorStrategy) StoryDirectorStrategy {
	strategy.RuleStateConsumptionMode = normalizeRuleStateConsumptionMode(strategy.RuleStateConsumptionMode)
	strategy.RuleVisibilityMode = normalizeRuleVisibilityMode(strategy.RuleVisibilityMode)
	strategy.PromptMarkdown = trimBytes(strategy.PromptMarkdown, MaxStoryDirectorStrategyPromptBytes)
	return strategy
}

func validateStoryDirectorWriteBounds(director StoryDirector) error {
	if len([]byte(strings.TrimSpace(director.Name))) > 256 {
		return errors.New("name 超过 256 字节 / exceeds 256 bytes")
	}
	if len([]byte(strings.TrimSpace(director.Description))) > 1024 {
		return errors.New("description 超过 1024 字节 / exceeds 1024 bytes")
	}
	if len([]byte(strings.TrimSpace(director.Strategy.PromptMarkdown))) > MaxStoryDirectorStrategyPromptBytes {
		return fmt.Errorf("strategy.prompt_markdown 超过 %d 字节 / exceeds %d bytes", MaxStoryDirectorStrategyPromptBytes, MaxStoryDirectorStrategyPromptBytes)
	}
	return nil
}

func normalizeRuleVisibilityMode(mode string) string {
	switch strings.TrimSpace(mode) {
	case "", RuleVisibilityModeAuditOnly:
		return RuleVisibilityModeAuditOnly
	case RuleVisibilityModePublicRoll:
		return RuleVisibilityModePublicRoll
	default:
		return RuleVisibilityModeAuditOnly
	}
}

// StoryPlanningGuideMarkdown projects a stable creator-authored planning
// template and optional event material. An empty custom template uses the
// built-in template at runtime without rewriting the user's preset.
func StoryPlanningGuideMarkdown(director StoryDirector, limitBytes int) string {
	director = normalizeStoryDirector(director)
	var sb strings.Builder
	prompt := strings.TrimSpace(director.Strategy.PromptMarkdown)
	if prompt == "" {
		prompt = DefaultStoryPlanningTemplateMarkdown()
	}
	sb.WriteString("### Planning document template\n\n")
	sb.WriteString("Use the creator-authored Markdown below to initialize the branch plan and decide which long-, mid-, and near-horizon modules need attention. Preserve its unique ATX H2 headings so routine turns can update section bodies independently. The template guides planning quality; it is not established canon or a fixed plot.\n\n")
	sb.WriteString(prompt)
	for _, pkg := range director.EventPackages {
		if !pkg.Enabled {
			continue
		}
		for _, card := range pkg.Events {
			if !card.Enabled || strings.TrimSpace(card.DescriptionMarkdown) == "" {
				continue
			}
			if sb.Len() > 0 {
				sb.WriteString("\n\n")
			}
			fmt.Fprintf(&sb, "### Optional event material: %s / %s\n\n%s", strings.TrimSpace(pkg.Name), strings.TrimSpace(card.TypeName), strings.TrimSpace(card.DescriptionMarkdown))
		}
	}
	return trimBytes(strings.TrimSpace(sb.String()), limitBytes)
}

func StoryDirectorRuleSummary(director StoryDirector, limitBytes int) string {
	director = normalizeStoryDirector(director)
	payload := map[string]any{
		"source": map[string]string{"kind": "story_rule_summary"},
		"limits": map[string]int{"max_bytes": limitBytes},
		"rule_policy": map[string]string{
			"state_consumption_mode": director.Strategy.RuleStateConsumptionMode,
			"visibility_mode":        director.Strategy.RuleVisibilityMode,
		},
		"rule_system_id": director.ModuleRefs.RuleSystemID,
		"trpg_system":    director.TRPGSystem,
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return ""
	}
	return trimBytes(string(data), limitBytes)
}

func StoryRuleSummary(runtime StoryDirector, limitBytes int) string {
	return StoryDirectorRuleSummary(runtime, limitBytes)
}

func NormalizeStoryDirectorID(id string) string {
	id = strings.TrimSpace(strings.ToLower(id))
	id = strings.ReplaceAll(id, "_", "-")
	id = strings.ReplaceAll(id, " ", "-")
	var sb strings.Builder
	lastDash := false
	for _, r := range id {
		allowed := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if allowed {
			sb.WriteRune(r)
			lastDash = false
			continue
		}
		if r == '-' && !lastDash {
			sb.WriteRune('-')
			lastDash = true
		}
	}
	return strings.Trim(sb.String(), "-")
}

func validateStoryDirectorID(id string) error {
	if id == "" {
		return fmt.Errorf("游戏预设 ID 不能为空 / Game Preset ID is required")
	}
	if id != NormalizeStoryDirectorID(id) {
		return fmt.Errorf("游戏预设 ID 只能包含小写字母、数字和连字符 / Game Preset ID may contain only lowercase letters, digits, and hyphens: %s", id)
	}
	return nil
}

func IsBuiltinStoryDirectorID(id string) bool {
	return NormalizeStoryDirectorID(id) == DefaultStoryDirectorID
}

func newStoryDirectorID(name string) string {
	base := NormalizeStoryDirectorID(name)
	if base == "" {
		base = "story-director"
	}
	return fmt.Sprintf("%s-%d", base, time.Now().Unix())
}
