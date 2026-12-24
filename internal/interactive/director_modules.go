package interactive

import (
	"errors"
	"fmt"
	"strings"
	"time"

	imagepreset "denova/internal/image/preset"
	"denova/internal/interactive/modulelib"
	interactivestate "denova/internal/interactive/state"
	"denova/internal/interactive/teller"
	"denova/internal/presetlayout"
	"denova/internal/style"
)

const (
	storyDirectorModuleVersion     = 6
	MaxEventCardDescriptionChars   = 8000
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

// EventPackage is one creator-editable collection of director event cards.
type EventPackage struct {
	ID      string      `json:"id,omitempty"`
	Name    string      `json:"name,omitempty"`
	Enabled bool        `json:"enabled"`
	Events  []EventCard `json:"events,omitempty"`
}

// EventCard is a reusable director event whose full behavior is expressed as
// Markdown and projected into DirectorEvent.Template at runtime.
type EventCard struct {
	ID                  string   `json:"id,omitempty"`
	TypeName            string   `json:"type_name,omitempty"`
	DescriptionMarkdown string   `json:"description_markdown,omitempty"`
	Enabled             bool     `json:"enabled"`
	Category            string   `json:"category,omitempty"`
	Tags                []string `json:"tags,omitempty"`
	Intensity           string   `json:"intensity,omitempty"`
}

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
	return &EventPackageLibrary{Library: modulelib.New(modulelib.Spec[EventPackageModule]{
		Dir: presetlayout.EventPackages(novaDir), DefaultID: DefaultEventPackageID,
		TypeLabel: "event package", RevisionConflictErr: ErrEventPackageRevisionConflict,
		Builtins: builtinEventPackageModules, NormalizeID: NormalizeStoryDirectorID,
		ValidateID:    func(id string) error { return validateDirectorModuleID(id, "event package") },
		NewID:         func(EventPackageModule) string { return newDirectorModuleID("event-package") },
		ValidateWrite: func(m EventPackageModule) error { return validateDirectorModuleWriteBounds(m.Name, m.Description) },
		Normalize:     normalizeEventPackageModule, Validate: validateEventPackageModule,
		KeepBuiltin: func(cur, b EventPackageModule, _ int, _ func() bool) bool {
			return cur.BuiltinOverridden || cur.Version == b.Version
		},
		Less: func(a, b EventPackageModule, _ map[string]int) bool {
			if a.Custom != b.Custom {
				return !a.Custom
			}
			return a.ID < b.ID
		},
	})}
}

func NewRuleSystemLibrary(novaDir string) *RuleSystemLibrary {
	return &RuleSystemLibrary{Library: modulelib.New(modulelib.Spec[RuleSystemModule]{
		Dir: presetlayout.RuleSystems(novaDir), DefaultID: DefaultRuleSystemID,
		TypeLabel: "rule system", RevisionConflictErr: ErrRuleSystemRevisionConflict,
		Builtins: builtinRuleSystemModules, NormalizeID: NormalizeStoryDirectorID,
		ValidateID:    func(id string) error { return validateDirectorModuleID(id, "rule system") },
		NewID:         func(RuleSystemModule) string { return newDirectorModuleID("rule-system") },
		ValidateWrite: func(m RuleSystemModule) error { return validateDirectorModuleWriteBounds(m.Name, m.Description) },
		Normalize:     normalizeRuleSystemModule, Validate: validateRuleSystemModule,
		KeepBuiltin: func(cur, _ RuleSystemModule, _ int, differs func() bool) bool {
			return cur.BuiltinOverridden || (cur.Version == storyDirectorModuleVersion && !differs())
		},
	})}
}

func NewActorStateLibrary(novaDir string) *ActorStateLibrary {
	return &ActorStateLibrary{Library: modulelib.New(modulelib.Spec[ActorStateModule]{
		Dir: presetlayout.ActorStates(novaDir), DefaultID: DefaultActorStateModuleID,
		TypeLabel: "actor state preset", RevisionConflictErr: ErrActorStateRevisionConflict,
		Builtins: builtinActorStateModules, NormalizeID: NormalizeStoryDirectorID,
		ValidateID:    func(id string) error { return validateDirectorModuleID(id, "actor state preset") },
		NewID:         func(ActorStateModule) string { return newDirectorModuleID("actor-state") },
		ValidateWrite: func(m ActorStateModule) error { return validateDirectorModuleWriteBounds(m.Name, m.Description) },
		Normalize:     normalizeActorStateModule,
		AfterDecode: func(m ActorStateModule) ActorStateModule {
			m.ActorState = attachBuiltinActorStateLegacyPaths(m.ID, m.ActorState)
			return m
		},
		Validate: validateActorStateModule,
		KeepBuiltin: func(cur, b ActorStateModule, _ int, differs func() bool) bool {
			return cur.BuiltinOverridden || (cur.ID == b.ID && cur.Version == storyDirectorModuleVersion && !differs())
		},
	})}
}

func DefaultStoryDirectorModuleRefs() StoryDirectorModuleRefs {
	return StoryDirectorModuleRefs{
		NarrativeStyleID: style.DefaultID, EventPackageIDs: []string{DefaultEventPackageID},
		RuleSystemID: DefaultRuleSystemID, ActorStateID: DefaultActorStateModuleID, ImagePresetID: imagepreset.DefaultID,
	}
}

func NormalizeStoryDirectorModuleRefs(refs StoryDirectorModuleRefs) StoryDirectorModuleRefs {
	return StoryDirectorModuleRefs{
		NarrativeStyleID: strings.TrimSpace(refs.NarrativeStyleID), NarrativeStyleDisabled: refs.NarrativeStyleDisabled,
		EventPackageIDs: normalizeEventPackageIDs(refs.EventPackageIDs), EventPackagesDisabled: refs.EventPackagesDisabled,
		RuleSystemID: NormalizeStoryDirectorID(refs.RuleSystemID), RuleSystemDisabled: refs.RuleSystemDisabled,
		ActorStateID: NormalizeStoryDirectorID(refs.ActorStateID), ActorStateDisabled: refs.ActorStateDisabled,
		ImagePresetID: imagepreset.NormalizeID(refs.ImagePresetID), ImagePresetDisabled: refs.ImagePresetDisabled,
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
		packages, pkgWarnings := resolveEventPackages(novaDir, refs.EventPackageIDs)
		warnings = append(warnings, pkgWarnings...)
		if (len(packages) == 0 || len(pkgWarnings) > 0) && len(snapshot.EventPackages) > 0 {
			effective.EventPackages = snapshot.EventPackages
		} else {
			effective.EventPackages = packages
		}
	}
	if !refs.RuleSystemDisabled && refs.RuleSystemID != "" {
		if m, err := NewRuleSystemLibrary(novaDir).Get(refs.RuleSystemID); err == nil {
			effective.TRPGSystem = m.TRPGSystem
		} else {
			if len(snapshot.TRPGSystem.RuleTemplates) > 0 {
				effective.TRPGSystem = snapshot.TRPGSystem
			}
			warnings = append(warnings, moduleWarning("rule_system", refs.RuleSystemID, err))
		}
	}
	if !refs.ActorStateDisabled && refs.ActorStateID != "" {
		if m, err := NewActorStateLibrary(novaDir).Get(refs.ActorStateID); err == nil {
			effective.ActorState = m.ActorState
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
		Version: storyDirectorModuleVersion, ResolvedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Status: status, Warnings: warnings, ModuleRefs: refs,
		NarrativeStyleID: refs.NarrativeStyleID, ImagePresetID: refs.ImagePresetID,
		EventPackages: director.EventPackages, TRPGSystem: director.TRPGSystem, ActorState: director.ActorState,
	})
	prevCmp, nextCmp := previous, next
	prevCmp.ResolvedAt, nextCmp.ResolvedAt = "", ""
	if previous.ResolvedAt != "" && sameCanonicalJSON(prevCmp, nextCmp) {
		next.ResolvedAt = previous.ResolvedAt
	}
	return next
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
		Version: storyDirectorModuleVersion, ID: DefaultEventPackageID, Name: "默认事件包",
		Description: "通用爽文与互动叙事事件卡，覆盖打脸、奇遇、冲突、恋爱、伏笔回收等基础事件。",
		Events:      defaultEventCards(),
	})
}

func DefaultRuleCheckTemplates() []RuleCheck {
	return normalizeRuleChecks([]RuleCheck{{
		ID: "balanced-dice-check", Label: "均衡骰子检定", Dice: "1d20", FailurePolicy: "fail_forward",
		DifficultyGuidance:  "默认 normal。角色有明确能力、合适工具、合理计划或环境优势时降一档；时间压力、敌对环境、信息不足、受伤或连续失败后升一档。",
		StateEffectGuidance: "失败优先落到可承接的状态变化：资源消耗、警戒度、关系损伤、位置暴露、时间压力或后续劣势；避免因一次失败直接卡死剧情。",
		Trigger:             "玩家行动存在风险、不确定性和有意义的失败后果时使用；没有风险、结果显然、或玩家方案已直接解决问题时不要检定。",
		MustCheckExamples:   []string{"在守卫逼近时强行撬锁。", "试图说服立场摇摆的关键 NPC。", "冒险穿越正在崩塌的桥。"},
		SkipCheckExamples:   []string{"观察没有风险的空房间。", "和友善同伴闲聊。", "使用正确钥匙打开普通门。"},
		SuccessHint:         "成功时让行动达成核心目标，并给出清楚收益、线索、位置或关系推进。",
		FailureHint:         "失败时保留剧情推进空间，但写清楚代价、阻碍、资源消耗、关系变化或新的危险选择。",
	}})
}

func DefaultRuleSystemModule() RuleSystemModule {
	module, _ := builtinRuleSystemModuleByID(DefaultRuleSystemID)
	return module
}

func builtinRuleSystemModules() []RuleSystemModule {
	type ruleSpec struct {
		id, name, desc, policy, diff, effect, trig, okHint, failHint string
		mod                                                          float64
		must, skip                                                   []string
	}
	specs := []ruleSpec{
		{RuleSystemFailForwardID, "推进型 DM：失败也前进", "失败不会让故事停住；检定决定推进方式、代价、压力和新选择。", "fail_forward",
			"默认 normal。计划充分、资源合适、处境有利时降一档；时间压力、敌对环境、信息不足或连续失败后升一档。",
			"失败优先增加时间压力、敌意、警戒度、资源消耗、关系损伤或后续劣势，而不是直接否定行动。",
			"当玩家行动有风险和不确定性，但故事不应该因为一次失败停住时使用。检定用于决定推进方式和代价，而不是决定剧情是否继续。",
			"成功时让玩家达成目标，并给出清楚的新信息、新位置或新机会。", "失败时仍推进局势，但附加代价、暴露、误导、延迟或更糟的选择。", 0,
			[]string{"玩家强行穿过守卫封锁线，失败也会进入新局面。", "玩家尝试说服关键 NPC，失败会改变条件而不是关闭剧情。", "玩家在危险现场搜索线索，失败仍能得到方向但会带来压力。"},
			[]string{"行动没有明确风险或代价。", "失败只会让剧情卡住且没有有趣后果。", "玩家提出了足够合理且无阻碍的解决方案。"}},
		{RuleSystemOSRPlayerSkillID, "OSR 型 DM：玩家技巧优先", "优先奖励具体方案和谨慎探索；只有风险仍未解除时才掷骰，失败后果较硬。", "blocked",
			"根据风险和信息差设定。方法粗糙或信息不足升一档；准备充分、工具合适、描述具体降一档。玩家方案直接解决问题时不要检定。",
			"失败可以触发陷阱、消耗工具、浪费时间、暴露位置或封锁当前路径。代价应具体且和玩家选择相关。",
			"当玩法重点是探索、谨慎决策、描述细节和规避风险时使用。玩家说清楚方法且方法合理时尽量不掷骰；只有方法不足、风险仍未解除时才检定。",
			"成功时确认玩家方案有效，并奖励谨慎观察、工具使用或环境互动。", "失败时后果较硬，但要让玩家明白风险来自自己的选择。", 0,
			[]string{"玩家只说“我检查陷阱”，但没有说明检查哪里或怎么检查。", "玩家在不了解机关原理的情况下强行拆除。", "玩家冒险尝试未经验证的计划。"},
			[]string{"玩家明确描述检查铰链、地缝、线孔和压力板。", "玩家用长杆安全触发可疑地砖。", "玩家找到正确钥匙并确认门没有额外机关。"}},
		{RuleSystemCinematicHeroicID, "电影英雄型 DM：高光优先", "优先保护角色高光和类型片节奏；检定决定高光是否完美以及是否付出代价。", "success_at_cost",
			"默认 easy 或 normal。符合角色专长、场面高光、前文铺垫充分时降一档；挑战远超能力或连续冒险时升一档。",
			"代价偏叙事化：装备受损、体力消耗、暴露身份、欠下人情、留下伤痕或引出更强敌人。避免轻易阻断高光。",
			"当玩家行动符合角色高光、类型片节奏或英雄幻想时使用。检定重点不是惩罚失败，而是决定高光是否完美、是否付出代价。",
			"成功时放大角色魅力和场面反馈，让玩家感到行动确实改变局势。", "失败时也允许完成部分目标，但附带明显代价或新的危机。", -1,
			[]string{"主角从爆炸边缘跃出并救下同伴。", "主角在众目睽睽下完成逆转式发言。", "主角以冒险方式突破强敌封锁。"},
			[]string{"普通移动、普通对话或没有戏剧张力的动作。", "角色能力明显足够且失败不会产生戏剧价值。", "只是补充帅气描述，不改变局势。"}},
		{RuleSystemGrittySurvivalID, "硬核生存型 DM：资源与后果", "强调危险、稀缺和长期状态；失败会明确消耗资源或恶化处境。", "hard_failure",
			"默认 normal。装备、防护、休息和补给充足时降一档；疲劳、伤病、恶劣天气、黑暗、饥饿、追兵或缺工具时升一档。",
			"失败应落到资源和状态：体力、生命、补给、伤势、感染、疲劳、寒冷、士气或装备耐久。连续失败会累积后果。",
			"当故事强调危险、稀缺、伤病、疲劳、补给和长期后果时使用。检定用于让风险真实落地，失败可以明显恶化处境。",
			"成功时渡过当前危险，但仍保留环境压力。", "失败时明确扣减资源或施加状态，不要只给轻描淡写的叙事惩罚。", 1,
			[]string{"玩家在饥饿和受伤状态下继续赶路。", "玩家冒雨攀爬湿滑峭壁。", "玩家在缺少工具时处理感染伤口。"},
			[]string{"角色在安全营地完成常规休整。", "资源充足且行动没有压力。", "失败不会消耗资源或改变处境。"}},
		{RuleSystemMysteryClueForwardID, "悬疑调查型 DM：线索不断线", "核心线索不因失败消失；检定决定信息质量、误导、时间压力和调查代价。", "fail_forward",
			"线索新鲜、现场完整、推理合理时降一档；线索被伪装、时间久远、证人撒谎、现场被污染时升一档。",
			"失败不删除核心线索，而是增加误导、时间压力、敌人警觉、线索噪音或调查资源消耗。",
			"当检定关系到线索、真相、调查方向或谜题推进时使用。核心线索不应因失败完全消失，检定决定信息质量、代价和误导程度。",
			"成功时给出清晰、可行动、能推进判断的线索。", "失败时给出不完整或带偏差的信息，并制造新的调查压力。", 0,
			[]string{"玩家在混乱现场寻找凶手留下的关键痕迹。", "玩家判断证词中的矛盾是否有意义。", "玩家试图从残缺记录里还原事件顺序。"},
			[]string{"玩家查看明摆在桌上的信件。", "NPC 已经明确告诉玩家的信息。", "玩家提出的推理已经足以连接已知证据。"}},
		{RuleSystemDramaStakesID, "戏剧张力型 DM：只为重大赌注掷骰", "只在关系、信念、承诺、身份或剧情方向会被改变时掷骰。", "success_at_cost",
			"赌注越大、关系越紧张、对方立场越坚定，难度越高。已有信任、共同利益、真诚让步或强证据可降低难度。",
			"结果应影响关系、信任、债务、名声、阵营态度、秘密暴露或人物承诺。代价可以是情感、人情或长期剧情负担。",
			"当行动关系到人物关系、信念、承诺、身份暴露、道德选择或剧情转折时使用。只有结果会改变角色关系或故事方向时才检定。",
			"成功时让关系或立场发生可见变化。", "失败时不一定完全拒绝，但会附加条件、伤害关系、暴露弱点或制造长期后果。", 0,
			[]string{"玩家向背叛过自己的盟友再次求助。", "玩家为了保护同伴公开暴露身份。", "玩家试图说服敌人放弃复仇。"},
			[]string{"普通寒暄或交换已知信息。", "没有关系变化的礼貌请求。", "玩家只是表达情绪但不承担行动后果。"}},
	}
	out := make([]RuleSystemModule, 0, len(specs)+1)
	out = append(out, normalizeRuleSystemModule(RuleSystemModule{
		Version: storyDirectorModuleVersion, ID: DefaultRuleSystemID, Name: "均衡 DM 检定",
		Description: "通用均衡裁定风格：有风险和不确定性时掷骰，失败保留推进空间并给出明确代价。",
		TRPGSystem:  StoryDirectorTRPGSystem{RuleTemplates: []RuleCheck{DefaultRuleCheckTemplates()[0]}},
	}))
	for _, s := range specs {
		out = append(out, normalizeRuleSystemModule(RuleSystemModule{
			Version: storyDirectorModuleVersion, ID: s.id, Name: s.name, Description: s.desc,
			TRPGSystem: StoryDirectorTRPGSystem{RuleTemplates: []RuleCheck{{
				ID: s.id, Label: s.name, Dice: "1d20", Modifier: s.mod, FailurePolicy: s.policy,
				DifficultyGuidance: s.diff, StateEffectGuidance: s.effect, Trigger: s.trig,
				MustCheckExamples: s.must, SkipCheckExamples: s.skip, SuccessHint: s.okHint, FailureHint: s.failHint,
			}}},
		}))
	}
	return out
}

func DefaultActorStateModule() ActorStateModule {
	return actorStatePresetModule(builtinActorStatePresetSpecs()[0])
}

func builtinRuleSystemModuleByID(id string) (RuleSystemModule, bool) {
	id = NormalizeStoryDirectorID(id)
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
	legacy := make(map[string]map[string]string, len(builtin.ActorState.Templates))
	for _, tmpl := range builtin.ActorState.Templates {
		legacy[tmpl.ID] = make(map[string]string, len(tmpl.Fields))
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
	*version, *id = storyDirectorModuleVersion, NormalizeStoryDirectorID(*id)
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
	item.ActorStateID = NormalizeStoryDirectorID(item.ActorStateID)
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

func validateDirectorModuleID(id, label string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("%s ID is required", label)
	}
	if id != NormalizeStoryDirectorID(id) {
		return fmt.Errorf("%s ID may contain only lowercase letters, digits, and hyphens: %s", label, id)
	}
	return nil
}

func newDirectorModuleID(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, time.Now().Unix())
}

func normalizeEventPackageIDs(ids []string) []string {
	out, seen := make([]string, 0, len(ids)), map[string]bool{}
	for _, id := range ids {
		if id = NormalizeStoryDirectorID(id); id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func resolveEventPackages(novaDir string, ids []string) ([]EventPackage, []StoryDirectorModuleWarning) {
	library := NewEventPackageLibrary(novaDir)
	packages, warnings := make([]EventPackage, 0, len(ids)), []StoryDirectorModuleWarning{}
	for _, id := range normalizeEventPackageIDs(ids) {
		m, err := library.Get(id)
		if err != nil {
			warnings = append(warnings, moduleWarning("event_packages", id, err))
			continue
		}
		packages = append(packages, tellerEventPackageFromModule(m))
	}
	return normalizeEventPackagesNoDefault(packages), warnings
}

func tellerEventPackageFromModule(m EventPackageModule) EventPackage {
	m = normalizeEventPackageModule(m)
	return EventPackage{ID: m.ID, Name: m.Name, Enabled: true, Events: m.Events}
}

func normalizeEventPackagesNoDefault(packages []EventPackage) []EventPackage {
	if packages == nil {
		return []EventPackage{}
	}
	result, seen := make([]EventPackage, 0, len(packages)), map[string]bool{}
	for _, pkg := range packages {
		if pkg.ID = normalizeActorStateID(pkg.ID); pkg.ID == "" {
			pkg.ID = fmt.Sprintf("event-package-%d", len(result)+1)
		}
		if seen[pkg.ID] {
			continue
		}
		seen[pkg.ID] = true
		pkg.Name = firstNonEmptyString(pkg.Name, pkg.ID)
		pkg.Events = normalizeEventCards(pkg.Events, pkg.ID)
		result = append(result, pkg)
	}
	return result
}

func normalizeEventCards(events []EventCard, packageID string) []EventCard {
	result, seen := make([]EventCard, 0, len(events)), map[string]bool{}
	for _, event := range events {
		if event.ID = normalizeActorStateID(event.ID); event.ID == "" {
			event.ID = fmt.Sprintf("%s-event-%d", packageID, len(result)+1)
		}
		if seen[event.ID] {
			continue
		}
		event.TypeName, event.DescriptionMarkdown = strings.TrimSpace(event.TypeName), strings.TrimSpace(event.DescriptionMarkdown)
		if event.TypeName == "" && event.DescriptionMarkdown == "" {
			continue
		}
		seen[event.ID] = true
		event.TypeName = firstNonEmptyString(event.TypeName, event.ID)
		event.Category = firstNonEmptyString(event.Category, event.TypeName)
		event.Tags = normalizeStringList(event.Tags)
		event.Intensity = firstNonEmptyString(event.Intensity, "medium")
		result = append(result, event)
	}
	return result
}

func normalizeRuleChecks(checks []RuleCheck) []RuleCheck {
	result := make([]RuleCheck, 0, len(checks))
	for index, check := range checks {
		if strings.TrimSpace(check.ID) == "" && strings.TrimSpace(check.Label) == "" &&
			strings.TrimSpace(check.Dice) == "" && strings.TrimSpace(check.FailurePolicy) == "" &&
			strings.TrimSpace(check.DifficultyGuidance) == "" && strings.TrimSpace(check.StateEffectGuidance) == "" &&
			strings.TrimSpace(check.Trigger) == "" && len(check.MustCheckExamples) == 0 &&
			len(check.SkipCheckExamples) == 0 && len(check.StateBindings) == 0 &&
			strings.TrimSpace(check.SuccessHint) == "" && strings.TrimSpace(check.FailureHint) == "" && check.Modifier == 0 {
			continue
		}
		if check = normalizeRuleCheck(check, index); check.ID != "" || check.Label != "" {
			result = append(result, check)
		}
	}
	return result
}

func normalizeStateOps(ops []interactivestate.Op) []interactivestate.Op {
	result := make([]interactivestate.Op, 0, len(ops))
	for _, op := range ops {
		op.Op, op.Path = strings.TrimSpace(op.Op), canonicalStatePath(op.Path)
		op.Reason = trimBytes(op.Reason, maxInteractiveTextBytes)
		op.SourceTurnID, op.SourceKind, op.SourceID = trimBytes(op.SourceTurnID, 128), trimBytes(op.SourceKind, 128), trimBytes(op.SourceID, 128)
		if op.Op != "" && op.Path != "" {
			result = append(result, op)
		}
	}
	return result
}

// PreparePortableEventPackage normalizes and validates portable author content
// before its digest becomes a native preset identity. It performs no writes.
func PreparePortableEventPackage(item EventPackageModule) (EventPackageModule, error) {
	if err := validateDirectorModuleWriteBounds(item.Name, item.Description); err != nil {
		return EventPackageModule{}, err
	}
	item = normalizeEventPackageModule(item)
	return item, validateEventPackageModule(item)
}

// PreparePortablePlanningTemplate uses the native editor's normalization and
// bounds without assigning timestamps, file paths or generated identities.
func PreparePortablePlanningTemplate(item GamePlanningTemplate) (GamePlanningTemplate, error) {
	if err := validateGamePlanningTemplateWriteBounds(item); err != nil {
		return GamePlanningTemplate{}, err
	}
	item = normalizeGamePlanningTemplate(item)
	return item, validateDirectorModuleID(item.ID, "planning template")
}

// PreparePortableStoryState validates a work's state and rule snapshots using
// the same native field, trait and rule-reference checks as opening adaptation.
func PreparePortableStoryState(system StoryDirectorActorStateSystem, rules StoryDirectorTRPGSystem) (*ActorStateSchemaSnapshot, error) {
	for _, rule := range rules.RuleTemplates {
		if err := validateRuleCheck(rule); err != nil {
			return nil, err
		}
	}
	normalized, _, err := ApplyActorStateSchemaAdaptation(system, rules, ActorStateSchemaAdaptation{})
	if err != nil {
		return nil, err
	}
	return FreezeActorStateSchemaWithRules(normalized, rules, false), nil
}

func latestTurnForBranchHead(lines []StoryEventRecord, head string) *TurnEvent {
	if projected, err := projectStoryEventOverlays(lines); err == nil {
		lines = projected
	}
	path, _ := eventPath(head, eventsByID(lines))
	for i := len(path) - 1; i >= 0; i-- {
		if path[i].Envelope.Type != StoryEventTypeTurn {
			continue
		}
		if turn, err := decodeRaw[TurnEvent](path[i].Raw); err == nil {
			return &turn
		}
	}
	return nil
}
