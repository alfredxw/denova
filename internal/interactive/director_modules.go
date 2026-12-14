package interactive

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	imagepreset "denova/internal/image/preset"
	"denova/internal/interactive/modulelib"
	"denova/internal/interactive/teller"
	"denova/internal/presetlayout"
	"denova/internal/style"
)

const (
	storyDirectorModuleVersion     = 6
	DefaultEventPackageID          = "default"
	DefaultRuleSystemID            = "default"
	RuleSystemFailForwardID        = "dm-fail-forward"
	RuleSystemOSRPlayerSkillID     = "dm-osr-player-skill"
	RuleSystemCinematicHeroicID    = "dm-cinematic-heroic"
	RuleSystemGrittySurvivalID     = "dm-gritty-survival"
	RuleSystemMysteryClueForwardID = "dm-mystery-clue-forward"
	RuleSystemDramaStakesID        = "dm-drama-stakes"
)

var (
	ErrEventPackageRevisionConflict = errors.New("event package changed elsewhere; reload before saving")
	ErrRuleSystemRevisionConflict   = errors.New("rule system changed elsewhere; reload before saving")
	ErrActorStateRevisionConflict   = errors.New("actor state preset changed elsewhere; reload before saving")
)

// StoryDirectorModuleRefs is the legacy storage type for the reusable resources
// a story combines at runtime. Changing a referenced module affects future resolution.
type StoryDirectorModuleRefs struct {
	NarrativeStyleID       string   `json:"narrative_style_id,omitempty"`
	NarrativeStyleDisabled bool     `json:"narrative_style_disabled,omitempty"`
	EventPackageIDs        []string `json:"event_package_ids,omitempty"`
	EventPackagesDisabled  bool     `json:"event_packages_disabled,omitempty"`
	RuleSystemID           string   `json:"rule_system_id,omitempty"`
	RuleSystemDisabled     bool     `json:"rule_system_disabled,omitempty"`
	ActorStateID           string   `json:"actor_state_id,omitempty"`
	ActorStateDisabled     bool     `json:"actor_state_disabled,omitempty"`
	ImagePresetID          string   `json:"image_preset_id,omitempty"`
	ImagePresetDisabled    bool     `json:"image_preset_disabled,omitempty"`
}

type StoryDirectorModuleWarning struct {
	Module  string `json:"module"`
	ID      string `json:"id,omitempty"`
	Message string `json:"message"`
}

// StoryDirectorResolvedSnapshot is the last known-good expanded module graph.
type StoryDirectorResolvedSnapshot struct {
	Version          int                           `json:"version"`
	ResolvedAt       string                        `json:"resolved_at,omitempty"`
	Status           string                        `json:"status,omitempty"`
	Warnings         []StoryDirectorModuleWarning  `json:"warnings,omitempty"`
	ModuleRefs       StoryDirectorModuleRefs       `json:"module_refs"`
	NarrativeStyleID string                        `json:"narrative_style_id,omitempty"`
	ImagePresetID    string                        `json:"image_preset_id,omitempty"`
	EventPackages    []EventPackage                `json:"event_packages,omitempty"`
	TRPGSystem       StoryDirectorTRPGSystem       `json:"trpg_system,omitempty"`
	ActorState       StoryDirectorActorStateSystem `json:"actor_state,omitempty"`
}

type EventPackageModule struct {
	Version           int         `json:"version"`
	ID                string      `json:"id"`
	Name              string      `json:"name"`
	Description       string      `json:"description"`
	Events            []EventCard `json:"events,omitempty"`
	Path              string      `json:"path,omitempty"`
	Custom            bool        `json:"custom"`
	BuiltinOverridden bool        `json:"builtin_overridden,omitempty"`
	Invalid           bool        `json:"invalid,omitempty"`
	Error             string      `json:"error,omitempty"`
	CreatedAt         string      `json:"created_at,omitempty"`
	UpdatedAt         string      `json:"updated_at,omitempty"`
	Revision          string      `json:"revision,omitempty"`
}

type RuleSystemModule struct {
	Version           int                     `json:"version"`
	ID                string                  `json:"id"`
	Name              string                  `json:"name"`
	Description       string                  `json:"description"`
	ActorStateID      string                  `json:"actor_state_id,omitempty"`
	TRPGSystem        StoryDirectorTRPGSystem `json:"trpg_system"`
	Path              string                  `json:"path,omitempty"`
	Custom            bool                    `json:"custom"`
	BuiltinOverridden bool                    `json:"builtin_overridden,omitempty"`
	Invalid           bool                    `json:"invalid,omitempty"`
	Error             string                  `json:"error,omitempty"`
	CreatedAt         string                  `json:"created_at,omitempty"`
	UpdatedAt         string                  `json:"updated_at,omitempty"`
	Revision          string                  `json:"revision,omitempty"`
}

type ActorStateModule struct {
	Version           int                           `json:"version"`
	ID                string                        `json:"id"`
	Name              string                        `json:"name"`
	Description       string                        `json:"description"`
	ActorState        StoryDirectorActorStateSystem `json:"actor_state"`
	Path              string                        `json:"path,omitempty"`
	Custom            bool                          `json:"custom"`
	BuiltinOverridden bool                          `json:"builtin_overridden,omitempty"`
	Invalid           bool                          `json:"invalid,omitempty"`
	Error             string                        `json:"error,omitempty"`
	CreatedAt         string                        `json:"created_at,omitempty"`
	UpdatedAt         string                        `json:"updated_at,omitempty"`
	Revision          string                        `json:"revision,omitempty"`
}

type EventPackageLibrary struct {
	*modulelib.Library[EventPackageModule]
}

type RuleSystemLibrary struct {
	*modulelib.Library[RuleSystemModule]
}

type ActorStateLibrary struct {
	*modulelib.Library[ActorStateModule]
}

func NewEventPackageLibrary(novaDir string) *EventPackageLibrary {
	return &EventPackageLibrary{
		Library: modulelib.New(modulelib.Spec[EventPackageModule]{
			Dir:                 presetlayout.EventPackages(novaDir),
			DefaultID:           DefaultEventPackageID,
			TypeLabel:           "event package",
			RevisionConflictErr: ErrEventPackageRevisionConflict,
			Builtins:            builtinEventPackageModules,
			GetMeta: func(m EventPackageModule) modulelib.Meta {
				return modulelib.Meta{ID: m.ID, Path: m.Path, Custom: m.Custom, BuiltinOverridden: m.BuiltinOverridden, Invalid: m.Invalid, Error: m.Error, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt, Revision: m.Revision}
			},
			SetMeta: func(m *EventPackageModule, meta modulelib.Meta) {
				m.ID, m.Path, m.Custom, m.BuiltinOverridden = meta.ID, meta.Path, meta.Custom, meta.BuiltinOverridden
				m.Invalid, m.Error, m.CreatedAt, m.UpdatedAt, m.Revision = meta.Invalid, meta.Error, meta.CreatedAt, meta.UpdatedAt, meta.Revision
			},
			NormalizeID:   normalizeDirectorModuleID,
			ValidateID:    func(id string) error { return validateDirectorModuleID(id, "event package") },
			NewID:         func(EventPackageModule) string { return newDirectorModuleID("event-package") },
			ValidateWrite: func(m EventPackageModule) error { return validateDirectorModuleWriteBounds(m.Name, m.Description) },
			Normalize:     normalizeEventPackageModule,
			Validate:      validateEventPackageModule,
			KeepBuiltin: func(current, builtin EventPackageModule, _ int, _ func() bool) bool {
				return current.BuiltinOverridden || current.Version == builtin.Version
			},
			Less: func(a, b EventPackageModule, _ map[string]int) bool {
				if a.Custom != b.Custom {
					return !a.Custom
				}
				return a.ID < b.ID
			},
		}),
	}
}

func NewRuleSystemLibrary(novaDir string) *RuleSystemLibrary {
	return &RuleSystemLibrary{
		Library: modulelib.New(modulelib.Spec[RuleSystemModule]{
			Dir:                 presetlayout.RuleSystems(novaDir),
			DefaultID:           DefaultRuleSystemID,
			TypeLabel:           "rule system",
			RevisionConflictErr: ErrRuleSystemRevisionConflict,
			Builtins:            builtinRuleSystemModules,
			GetMeta: func(m RuleSystemModule) modulelib.Meta {
				return modulelib.Meta{ID: m.ID, Path: m.Path, Custom: m.Custom, BuiltinOverridden: m.BuiltinOverridden, Invalid: m.Invalid, Error: m.Error, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt, Revision: m.Revision}
			},
			SetMeta: func(m *RuleSystemModule, meta modulelib.Meta) {
				m.ID, m.Path, m.Custom, m.BuiltinOverridden = meta.ID, meta.Path, meta.Custom, meta.BuiltinOverridden
				m.Invalid, m.Error, m.CreatedAt, m.UpdatedAt, m.Revision = meta.Invalid, meta.Error, meta.CreatedAt, meta.UpdatedAt, meta.Revision
			},
			NormalizeID:   normalizeDirectorModuleID,
			ValidateID:    func(id string) error { return validateDirectorModuleID(id, "rule system") },
			NewID:         func(RuleSystemModule) string { return newDirectorModuleID("rule-system") },
			ValidateWrite: func(m RuleSystemModule) error { return validateDirectorModuleWriteBounds(m.Name, m.Description) },
			Normalize:     normalizeRuleSystemModule,
			Validate:      validateRuleSystemModule,
			KeepBuiltin: func(current, _ RuleSystemModule, _ int, differs func() bool) bool {
				return current.BuiltinOverridden || (current.Version == storyDirectorModuleVersion && !differs())
			},
		}),
	}
}

func NewActorStateLibrary(novaDir string) *ActorStateLibrary {
	return &ActorStateLibrary{
		Library: modulelib.New(modulelib.Spec[ActorStateModule]{
			Dir:                 presetlayout.ActorStates(novaDir),
			DefaultID:           DefaultActorStateModuleID,
			TypeLabel:           "actor state preset",
			RevisionConflictErr: ErrActorStateRevisionConflict,
			Builtins:            builtinActorStateModules,
			GetMeta: func(m ActorStateModule) modulelib.Meta {
				return modulelib.Meta{ID: m.ID, Path: m.Path, Custom: m.Custom, BuiltinOverridden: m.BuiltinOverridden, Invalid: m.Invalid, Error: m.Error, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt, Revision: m.Revision}
			},
			SetMeta: func(m *ActorStateModule, meta modulelib.Meta) {
				m.ID, m.Path, m.Custom, m.BuiltinOverridden = meta.ID, meta.Path, meta.Custom, meta.BuiltinOverridden
				m.Invalid, m.Error, m.CreatedAt, m.UpdatedAt, m.Revision = meta.Invalid, meta.Error, meta.CreatedAt, meta.UpdatedAt, meta.Revision
			},
			NormalizeID:   normalizeDirectorModuleID,
			ValidateID:    func(id string) error { return validateDirectorModuleID(id, "actor state preset") },
			NewID:         func(ActorStateModule) string { return newDirectorModuleID("actor-state") },
			ValidateWrite: func(m ActorStateModule) error { return validateDirectorModuleWriteBounds(m.Name, m.Description) },
			Normalize:     normalizeActorStateModule,
			AfterDecode: func(m ActorStateModule) ActorStateModule {
				m.ActorState = attachBuiltinActorStateLegacyPaths(m.ID, m.ActorState)
				return m
			},
			Validate: validateActorStateModule,
			KeepBuiltin: func(current, builtin ActorStateModule, _ int, differs func() bool) bool {
				return current.BuiltinOverridden || (current.ID == builtin.ID && current.Version == storyDirectorModuleVersion && !differs())
			},
		}),
	}
}

func DefaultStoryDirectorModuleRefs() StoryDirectorModuleRefs {
	return StoryDirectorModuleRefs{
		NarrativeStyleID: style.DefaultID,
		EventPackageIDs:  []string{DefaultEventPackageID},
		RuleSystemID:     DefaultRuleSystemID,
		ActorStateID:     DefaultActorStateModuleID,
		ImagePresetID:    imagepreset.DefaultID,
	}
}

func NormalizeStoryDirectorModuleRefs(refs StoryDirectorModuleRefs) StoryDirectorModuleRefs {
	return StoryDirectorModuleRefs{
		NarrativeStyleID:       strings.TrimSpace(refs.NarrativeStyleID),
		NarrativeStyleDisabled: refs.NarrativeStyleDisabled,
		EventPackageIDs:        normalizeEventPackageIDs(refs.EventPackageIDs),
		EventPackagesDisabled:  refs.EventPackagesDisabled,
		RuleSystemID:           normalizeDirectorModuleID(refs.RuleSystemID),
		RuleSystemDisabled:     refs.RuleSystemDisabled,
		ActorStateID:           normalizeDirectorModuleID(refs.ActorStateID),
		ActorStateDisabled:     refs.ActorStateDisabled,
		ImagePresetID:          imagepreset.NormalizeID(refs.ImagePresetID),
		ImagePresetDisabled:    refs.ImagePresetDisabled,
	}
}

func StoryDirectorModuleRefsEmpty(refs StoryDirectorModuleRefs) bool {
	refs = NormalizeStoryDirectorModuleRefs(refs)
	return refs.NarrativeStyleID == "" && len(refs.EventPackageIDs) == 0 && refs.RuleSystemID == "" &&
		refs.ActorStateID == "" && refs.ImagePresetID == "" &&
		!refs.NarrativeStyleDisabled && !refs.EventPackagesDisabled &&
		!refs.RuleSystemDisabled && !refs.ActorStateDisabled && !refs.ImagePresetDisabled
}

func StoryDirectorNarrativeStyleEnabled(director StoryDirector) bool {
	return !NormalizeStoryDirectorModuleRefs(director.ModuleRefs).NarrativeStyleDisabled
}

func StoryDirectorImagePresetEnabled(director StoryDirector) bool {
	return !NormalizeStoryDirectorModuleRefs(director.ModuleRefs).ImagePresetDisabled
}

func ResolveStoryDirectorModules(novaDir string, director StoryDirector) StoryDirector {
	director = normalizeStoryDirector(director)
	refs := NormalizeStoryDirectorModuleRefs(director.ModuleRefs)
	if StoryDirectorModuleRefsEmpty(refs) {
		refs = DefaultStoryDirectorModuleRefs()
		director.ModuleRefs = refs
	}
	if refs.ActorStateID == "" && !refs.ActorStateDisabled && actorStateEmpty(director.ActorState) {
		refs.ActorStateID = DefaultActorStateModuleID
		director.ModuleRefs = refs
	}

	warnings, snapshot := []StoryDirectorModuleWarning{}, normalizeStoryDirectorResolvedSnapshot(director.ResolvedSnapshot)
	effective := director
	effective.ModuleRefs = refs
	if refs.EventPackagesDisabled {
		effective.EventPackages = []EventPackage{}
	}
	if refs.RuleSystemDisabled {
		effective.TRPGSystem = StoryDirectorTRPGSystem{RuleTemplates: []RuleCheck{}}
	}
	if refs.ActorStateDisabled {
		effective.ActorState = StoryDirectorActorStateSystem{Templates: []ActorStateTemplate{}, InitialActors: []ActorStateInitialActor{}}
	}
	if strings.TrimSpace(novaDir) == "" {
		effective.ResolvedSnapshot = snapshotFromEffectiveDirector(effective, refs, warnings)
		return normalizeStoryDirector(effective)
	}
	if !refs.EventPackagesDisabled && len(refs.EventPackageIDs) > 0 {
		packages, packageWarnings := resolveEventPackages(novaDir, refs.EventPackageIDs)
		warnings = append(warnings, packageWarnings...)
		if (len(packages) == 0 || len(packageWarnings) > 0) && len(snapshot.EventPackages) > 0 {
			effective.EventPackages = snapshot.EventPackages
		} else {
			effective.EventPackages = packages
		}
	}
	if !refs.RuleSystemDisabled && refs.RuleSystemID != "" {
		if module, err := NewRuleSystemLibrary(novaDir).Get(refs.RuleSystemID); err == nil {
			effective.TRPGSystem = module.TRPGSystem
		} else {
			if len(snapshot.TRPGSystem.RuleTemplates) > 0 {
				effective.TRPGSystem = snapshot.TRPGSystem
			}
			warnings = append(warnings, moduleWarning("rule_system", refs.RuleSystemID, err))
		}
	}
	if !refs.ActorStateDisabled && refs.ActorStateID != "" {
		if module, err := NewActorStateLibrary(novaDir).Get(refs.ActorStateID); err == nil {
			effective.ActorState = module.ActorState
		} else {
			if !actorStateEmpty(snapshot.ActorState) {
				effective.ActorState = snapshot.ActorState
			}
			warnings = append(warnings, moduleWarning("actor_state", refs.ActorStateID, err))
		}
	}
	if !refs.NarrativeStyleDisabled && refs.NarrativeStyleID != "" {
		if _, err := teller.NewLibrary(novaDir).Get(refs.NarrativeStyleID); err != nil {
			warnings = append(warnings, moduleWarning("narrative_style", refs.NarrativeStyleID, err))
		}
	}
	if !refs.ImagePresetDisabled && refs.ImagePresetID != "" {
		if _, err := imagepreset.NewLibrary(novaDir).Get(refs.ImagePresetID); err != nil {
			warnings = append(warnings, moduleWarning("image_preset", refs.ImagePresetID, err))
		}
	}
	effective.ResolvedSnapshot = snapshotFromEffectiveDirector(effective, refs, warnings)
	return normalizeStoryDirector(effective)
}

func snapshotFromEffectiveDirector(director StoryDirector, refs StoryDirectorModuleRefs, warnings []StoryDirectorModuleWarning) StoryDirectorResolvedSnapshot {
	status := "ready"
	if len(warnings) > 0 {
		status = "warning"
	}
	previous := normalizeStoryDirectorResolvedSnapshot(director.ResolvedSnapshot)
	next := normalizeStoryDirectorResolvedSnapshot(StoryDirectorResolvedSnapshot{
		Version:          storyDirectorModuleVersion,
		ResolvedAt:       time.Now().UTC().Format(time.RFC3339Nano),
		Status:           status,
		Warnings:         warnings,
		ModuleRefs:       refs,
		NarrativeStyleID: refs.NarrativeStyleID,
		ImagePresetID:    refs.ImagePresetID,
		EventPackages:    director.EventPackages,
		TRPGSystem:       director.TRPGSystem,
		ActorState:       director.ActorState,
	})
	if previous.ResolvedAt != "" && storyDirectorResolvedSnapshotsEqual(previous, next) {
		next.ResolvedAt = previous.ResolvedAt
	}
	return next
}

func storyDirectorResolvedSnapshotsEqual(left, right StoryDirectorResolvedSnapshot) bool {
	left.ResolvedAt, right.ResolvedAt = "", ""
	leftJSON, leftErr := json.Marshal(left)
	rightJSON, rightErr := json.Marshal(right)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftJSON, rightJSON)
}

func moduleWarning(module, id string, err error) StoryDirectorModuleWarning {
	message := "module unavailable; fell back to last known-good snapshot"
	if err != nil {
		message = err.Error()
	}
	return StoryDirectorModuleWarning{Module: module, ID: id, Message: trimBytes(message, 512)}
}

func DefaultEventPackageModule() EventPackageModule {
	return normalizeEventPackageModule(EventPackageModule{
		Version:     storyDirectorModuleVersion,
		ID:          DefaultEventPackageID,
		Name:        "默认事件包",
		Description: "通用爽文与互动叙事事件卡，覆盖打脸、奇遇、冲突、恋爱、伏笔回收等基础事件。",
		Events:      defaultEventCards(),
	})
}

func DefaultRuleSystemModule() RuleSystemModule {
	module, _ := builtinRuleSystemModuleByID(DefaultRuleSystemID)
	return module
}

func builtinRuleSystemModules() []RuleSystemModule {
	return []RuleSystemModule{
		builtinRuleSystemModule(
			DefaultRuleSystemID,
			"均衡 DM 检定",
			"通用均衡裁定风格：有风险和不确定性时掷骰，失败保留推进空间并给出明确代价。",
			DefaultRuleCheckTemplates()[0],
		),
		builtinRuleSystemModule(
			RuleSystemFailForwardID,
			"推进型 DM：失败也前进",
			"失败不会让故事停住；检定决定推进方式、代价、压力和新选择。",
			RuleCheck{
				ID:                  RuleSystemFailForwardID,
				Label:               "推进型 DM：失败也前进",
				Dice:                "1d20",
				FailurePolicy:       "fail_forward",
				DifficultyGuidance:  "默认 normal。计划充分、资源合适、处境有利时降一档；时间压力、敌对环境、信息不足或连续失败后升一档。",
				StateEffectGuidance: "失败优先增加时间压力、敌意、警戒度、资源消耗、关系损伤或后续劣势，而不是直接否定行动。",
				Trigger:             "当玩家行动有风险和不确定性，但故事不应该因为一次失败停住时使用。检定用于决定推进方式和代价，而不是决定剧情是否继续。",
				MustCheckExamples:   []string{"玩家强行穿过守卫封锁线，失败也会进入新局面。", "玩家尝试说服关键 NPC，失败会改变条件而不是关闭剧情。", "玩家在危险现场搜索线索，失败仍能得到方向但会带来压力。"},
				SkipCheckExamples:   []string{"行动没有明确风险或代价。", "失败只会让剧情卡住且没有有趣后果。", "玩家提出了足够合理且无阻碍的解决方案。"},
				SuccessHint:         "成功时让玩家达成目标，并给出清楚的新信息、新位置或新机会。",
				FailureHint:         "失败时仍推进局势，但附加代价、暴露、误导、延迟或更糟的选择。",
			},
		),
		builtinRuleSystemModule(
			RuleSystemOSRPlayerSkillID,
			"OSR 型 DM：玩家技巧优先",
			"优先奖励具体方案和谨慎探索；只有风险仍未解除时才掷骰，失败后果较硬。",
			RuleCheck{
				ID:                  RuleSystemOSRPlayerSkillID,
				Label:               "OSR 型 DM：玩家技巧优先",
				Dice:                "1d20",
				FailurePolicy:       "blocked",
				DifficultyGuidance:  "根据风险和信息差设定。方法粗糙或信息不足升一档；准备充分、工具合适、描述具体降一档。玩家方案直接解决问题时不要检定。",
				StateEffectGuidance: "失败可以触发陷阱、消耗工具、浪费时间、暴露位置或封锁当前路径。代价应具体且和玩家选择相关。",
				Trigger:             "当玩法重点是探索、谨慎决策、描述细节和规避风险时使用。玩家说清楚方法且方法合理时尽量不掷骰；只有方法不足、风险仍未解除时才检定。",
				MustCheckExamples:   []string{"玩家只说“我检查陷阱”，但没有说明检查哪里或怎么检查。", "玩家在不了解机关原理的情况下强行拆除。", "玩家冒险尝试未经验证的计划。"},
				SkipCheckExamples:   []string{"玩家明确描述检查铰链、地缝、线孔和压力板。", "玩家用长杆安全触发可疑地砖。", "玩家找到正确钥匙并确认门没有额外机关。"},
				SuccessHint:         "成功时确认玩家方案有效，并奖励谨慎观察、工具使用或环境互动。",
				FailureHint:         "失败时后果较硬，但要让玩家明白风险来自自己的选择。",
			},
		),
		builtinRuleSystemModule(
			RuleSystemCinematicHeroicID,
			"电影英雄型 DM：高光优先",
			"优先保护角色高光和类型片节奏；检定决定高光是否完美以及是否付出代价。",
			RuleCheck{
				ID:                  RuleSystemCinematicHeroicID,
				Label:               "电影英雄型 DM：高光优先",
				Dice:                "1d20",
				Modifier:            -1,
				FailurePolicy:       "success_at_cost",
				DifficultyGuidance:  "默认 easy 或 normal。符合角色专长、场面高光、前文铺垫充分时降一档；挑战远超能力或连续冒险时升一档。",
				StateEffectGuidance: "代价偏叙事化：装备受损、体力消耗、暴露身份、欠下人情、留下伤痕或引出更强敌人。避免轻易阻断高光。",
				Trigger:             "当玩家行动符合角色高光、类型片节奏或英雄幻想时使用。检定重点不是惩罚失败，而是决定高光是否完美、是否付出代价。",
				MustCheckExamples:   []string{"主角从爆炸边缘跃出并救下同伴。", "主角在众目睽睽下完成逆转式发言。", "主角以冒险方式突破强敌封锁。"},
				SkipCheckExamples:   []string{"普通移动、普通对话或没有戏剧张力的动作。", "角色能力明显足够且失败不会产生戏剧价值。", "只是补充帅气描述，不改变局势。"},
				SuccessHint:         "成功时放大角色魅力和场面反馈，让玩家感到行动确实改变局势。",
				FailureHint:         "失败时也允许完成部分目标，但附带明显代价或新的危机。",
			},
		),
		builtinRuleSystemModule(
			RuleSystemGrittySurvivalID,
			"硬核生存型 DM：资源与后果",
			"强调危险、稀缺和长期状态；失败会明确消耗资源或恶化处境。",
			RuleCheck{
				ID:                  RuleSystemGrittySurvivalID,
				Label:               "硬核生存型 DM：资源与后果",
				Dice:                "1d20",
				Modifier:            1,
				FailurePolicy:       "hard_failure",
				DifficultyGuidance:  "默认 normal。装备、防护、休息和补给充足时降一档；疲劳、伤病、恶劣天气、黑暗、饥饿、追兵或缺工具时升一档。",
				StateEffectGuidance: "失败应落到资源和状态：体力、生命、补给、伤势、感染、疲劳、寒冷、士气或装备耐久。连续失败会累积后果。",
				Trigger:             "当故事强调危险、稀缺、伤病、疲劳、补给和长期后果时使用。检定用于让风险真实落地，失败可以明显恶化处境。",
				MustCheckExamples:   []string{"玩家在饥饿和受伤状态下继续赶路。", "玩家冒雨攀爬湿滑峭壁。", "玩家在缺少工具时处理感染伤口。"},
				SkipCheckExamples:   []string{"角色在安全营地完成常规休整。", "资源充足且行动没有压力。", "失败不会消耗资源或改变处境。"},
				SuccessHint:         "成功时渡过当前危险，但仍保留环境压力。",
				FailureHint:         "失败时明确扣减资源或施加状态，不要只给轻描淡写的叙事惩罚。",
			},
		),
		builtinRuleSystemModule(
			RuleSystemMysteryClueForwardID,
			"悬疑调查型 DM：线索不断线",
			"核心线索不因失败消失；检定决定信息质量、误导、时间压力和调查代价。",
			RuleCheck{
				ID:                  RuleSystemMysteryClueForwardID,
				Label:               "悬疑调查型 DM：线索不断线",
				Dice:                "1d20",
				FailurePolicy:       "fail_forward",
				DifficultyGuidance:  "线索新鲜、现场完整、推理合理时降一档；线索被伪装、时间久远、证人撒谎、现场被污染时升一档。",
				StateEffectGuidance: "失败不删除核心线索，而是增加误导、时间压力、敌人警觉、线索噪音或调查资源消耗。",
				Trigger:             "当检定关系到线索、真相、调查方向或谜题推进时使用。核心线索不应因失败完全消失，检定决定信息质量、代价和误导程度。",
				MustCheckExamples:   []string{"玩家在混乱现场寻找凶手留下的关键痕迹。", "玩家判断证词中的矛盾是否有意义。", "玩家试图从残缺记录里还原事件顺序。"},
				SkipCheckExamples:   []string{"玩家查看明摆在桌上的信件。", "NPC 已经明确告诉玩家的信息。", "玩家提出的推理已经足以连接已知证据。"},
				SuccessHint:         "成功时给出清晰、可行动、能推进判断的线索。",
				FailureHint:         "失败时给出不完整或带偏差的信息，并制造新的调查压力。",
			},
		),
		builtinRuleSystemModule(
			RuleSystemDramaStakesID,
			"戏剧张力型 DM：只为重大赌注掷骰",
			"只在关系、信念、承诺、身份或剧情方向会被改变时掷骰。",
			RuleCheck{
				ID:                  RuleSystemDramaStakesID,
				Label:               "戏剧张力型 DM：只为重大赌注掷骰",
				Dice:                "1d20",
				FailurePolicy:       "success_at_cost",
				DifficultyGuidance:  "赌注越大、关系越紧张、对方立场越坚定，难度越高。已有信任、共同利益、真诚让步或强证据可降低难度。",
				StateEffectGuidance: "结果应影响关系、信任、债务、名声、阵营态度、秘密暴露或人物承诺。代价可以是情感、人情或长期剧情负担。",
				Trigger:             "当行动关系到人物关系、信念、承诺、身份暴露、道德选择或剧情转折时使用。只有结果会改变角色关系或故事方向时才检定。",
				MustCheckExamples:   []string{"玩家向背叛过自己的盟友再次求助。", "玩家为了保护同伴公开暴露身份。", "玩家试图说服敌人放弃复仇。"},
				SkipCheckExamples:   []string{"普通寒暄或交换已知信息。", "没有关系变化的礼貌请求。", "玩家只是表达情绪但不承担行动后果。"},
				SuccessHint:         "成功时让关系或立场发生可见变化。",
				FailureHint:         "失败时不一定完全拒绝，但会附加条件、伤害关系、暴露弱点或制造长期后果。",
			},
		),
	}
}

func builtinRuleSystemModule(id, name, description string, check RuleCheck) RuleSystemModule {
	return normalizeRuleSystemModule(RuleSystemModule{
		Version:     storyDirectorModuleVersion,
		ID:          id,
		Name:        name,
		Description: description,
		TRPGSystem:  StoryDirectorTRPGSystem{RuleTemplates: []RuleCheck{check}},
	})
}

func DefaultActorStateModule() ActorStateModule {
	return actorStatePresetModule(defaultActorStatePresetSpec())
}

func builtinRuleSystemModuleByID(id string) (RuleSystemModule, bool) {
	id = normalizeDirectorModuleID(id)
	for _, item := range builtinRuleSystemModules() {
		if item.ID == id {
			return item, true
		}
	}
	return RuleSystemModule{}, false
}

func attachBuiltinActorStateLegacyPaths(id string, system StoryDirectorActorStateSystem) StoryDirectorActorStateSystem {
	builtin, ok := builtinActorStateModuleByID(id)
	if !ok {
		return system
	}
	legacy := map[string]map[string]string{}
	for _, tmpl := range builtin.ActorState.Templates {
		legacy[tmpl.ID] = map[string]string{}
		for _, field := range tmpl.Fields {
			legacy[tmpl.ID][actorStateFieldNameKey(field.Name)] = field.LegacyPath
		}
	}
	for ti := range system.Templates {
		tmpl := &system.Templates[ti]
		for fi := range tmpl.Fields {
			if lp := legacy[tmpl.ID][actorStateFieldNameKey(tmpl.Fields[fi].Name)]; lp != "" {
				tmpl.Fields[fi].LegacyPath, tmpl.Fields[fi].Path = lp, lp
			}
		}
	}
	return system
}

func normalizeDirectorModuleHeader(version *int, id, name, desc *string, fallbackName string) {
	*version, *id = storyDirectorModuleVersion, normalizeDirectorModuleID(*id)
	*name, *desc = trimBytes(firstNonEmptyString(*name, *id, fallbackName), 256), trimBytes(*desc, 1024)
}

func validateDirectorModuleHeader(id, name, label string) error {
	if err := validateDirectorModuleID(id, label); err != nil {
		return err
	}
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("%s name is required", label)
	}
	return nil
}

func normalizeEventPackageModule(item EventPackageModule) EventPackageModule {
	normalizeDirectorModuleHeader(&item.Version, &item.ID, &item.Name, &item.Description, "事件包")
	item.Events = normalizeEventCards(item.Events, item.ID)
	return item
}

func normalizeRuleSystemModule(item RuleSystemModule) RuleSystemModule {
	normalizeDirectorModuleHeader(&item.Version, &item.ID, &item.Name, &item.Description, "TRPG 检定")
	item.ActorStateID = normalizeDirectorModuleID(item.ActorStateID)
	item.TRPGSystem.RuleTemplates = normalizeRuleChecks(item.TRPGSystem.RuleTemplates)
	if len(item.TRPGSystem.RuleTemplates) == 0 {
		item.TRPGSystem.RuleTemplates = DefaultRuleCheckTemplates()
	}
	return item
}

func normalizeActorStateModule(item ActorStateModule) ActorStateModule {
	normalizeDirectorModuleHeader(&item.Version, &item.ID, &item.Name, &item.Description, "状态系统")
	item.ActorState = normalizeActorStateSystem(item.ActorState)
	return item
}

func normalizeStoryDirectorResolvedSnapshot(snapshot StoryDirectorResolvedSnapshot) StoryDirectorResolvedSnapshot {
	if snapshot.Version <= 0 {
		snapshot.Version = storyDirectorModuleVersion
	}
	snapshot.ResolvedAt = trimBytes(snapshot.ResolvedAt, 128)
	snapshot.Status = trimBytes(firstNonEmptyString(snapshot.Status, "ready"), 128)
	snapshot.ModuleRefs = NormalizeStoryDirectorModuleRefs(snapshot.ModuleRefs)
	snapshot.NarrativeStyleID = strings.TrimSpace(firstNonEmptyString(snapshot.NarrativeStyleID, snapshot.ModuleRefs.NarrativeStyleID))
	snapshot.ImagePresetID = imagepreset.NormalizeID(firstNonEmptyString(snapshot.ImagePresetID, snapshot.ModuleRefs.ImagePresetID))
	snapshot.EventPackages = normalizeEventPackagesNoDefault(snapshot.EventPackages)
	snapshot.TRPGSystem.RuleTemplates = normalizeRuleChecks(snapshot.TRPGSystem.RuleTemplates)
	if snapshot.ModuleRefs.ActorStateDisabled {
		snapshot.ActorState = normalizeActorStateSystem(StoryDirectorActorStateSystem{})
	} else {
		snapshot.ActorState = normalizeActorStateSystem(snapshot.ActorState)
	}
	outWarnings := make([]StoryDirectorModuleWarning, 0, len(snapshot.Warnings))
	for _, w := range snapshot.Warnings {
		w.Module, w.ID, w.Message = trimBytes(w.Module, 128), trimBytes(w.ID, 128), trimBytes(w.Message, 512)
		if w.Module != "" || w.Message != "" {
			outWarnings = append(outWarnings, w)
			if len(outWarnings) >= maxInteractiveListItems {
				break
			}
		}
	}
	snapshot.Warnings = outWarnings
	return snapshot
}

func validateDirectorModuleWriteBounds(name, description string) error {
	if len([]byte(strings.TrimSpace(name))) > 256 {
		return errors.New("name exceeds 256 bytes")
	}
	if len([]byte(strings.TrimSpace(description))) > 1024 {
		return errors.New("description exceeds 1024 bytes")
	}
	return nil
}

func validateEventPackageModule(item EventPackageModule) error {
	if err := validateDirectorModuleHeader(item.ID, item.Name, "event package"); err != nil {
		return err
	}
	for index, event := range item.Events {
		if len([]rune(event.DescriptionMarkdown)) > MaxEventCardDescriptionChars {
			return fmt.Errorf("events[%d].description_markdown exceeds %d characters", index, MaxEventCardDescriptionChars)
		}
	}
	return nil
}

func validateRuleSystemModule(item RuleSystemModule) error {
	if err := validateDirectorModuleHeader(item.ID, item.Name, "rule system"); err != nil {
		return err
	}
	if ruleChecksHaveStateBindings(item.TRPGSystem.RuleTemplates) && item.ActorStateID == "" {
		return errors.New("rule system with state_bindings requires actor_state_id")
	}
	for _, check := range item.TRPGSystem.RuleTemplates {
		if err := validateRuleCheck(check); err != nil {
			return err
		}
	}
	return nil
}

func validateActorStateModule(item ActorStateModule) error {
	if err := validateDirectorModuleHeader(item.ID, item.Name, "actor state preset"); err != nil {
		return err
	}
	if len(item.ActorState.Templates) == 0 {
		return errors.New("actor state preset requires at least one actor template")
	}
	if err := validateActorStateSystem(item.ActorState); err != nil {
		return err
	}
	return validateActorTraitSystem(item.ActorState)
}

func normalizeDirectorModuleID(id string) string { return NormalizeStoryDirectorID(id) }

func validateDirectorModuleID(id, label string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("%s ID is required", label)
	}
	if id != normalizeDirectorModuleID(id) {
		return fmt.Errorf("%s ID may contain only lowercase letters, digits, and hyphens: %s", label, id)
	}
	return nil
}

func newDirectorModuleID(prefix string) string { return fmt.Sprintf("%s-%d", prefix, time.Now().Unix()) }

func normalizeEventPackageIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if id = normalizeDirectorModuleID(id); id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func resolveEventPackages(novaDir string, ids []string) ([]EventPackage, []StoryDirectorModuleWarning) {
	library := NewEventPackageLibrary(novaDir)
	packages := make([]EventPackage, 0, len(ids))
	warnings := []StoryDirectorModuleWarning{}
	for _, id := range normalizeEventPackageIDs(ids) {
		module, err := library.Get(id)
		if err != nil {
			warnings = append(warnings, moduleWarning("event_packages", id, err))
			continue
		}
		packages = append(packages, tellerEventPackageFromModule(module))
	}
	return normalizeEventPackagesNoDefault(packages), warnings
}

func tellerEventPackageFromModule(module EventPackageModule) EventPackage {
	module = normalizeEventPackageModule(module)
	return EventPackage{ID: module.ID, Name: module.Name, Enabled: true, Events: module.Events}
}
