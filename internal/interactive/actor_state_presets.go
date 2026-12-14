package interactive

import "fmt"

const (
	ActorStateXiuxianID                    = "xiuxian-state"
	ActorStateWesternFantasyID             = "western-fantasy-state"
	ActorStateApocalypseID                 = "apocalypse-state"
	ActorStateInfiniteFlowID               = "infinite-flow-state"
	ActorStateImportantCharacterTemplateID = "important_character"
	ActorStateOpponentTemplateID           = "opponent"
	ActorStateStoryContextTemplateID       = "story_context"
	ActorStateWorldEntitiesTemplateID      = "world_entities"
	DefaultStoryContextActorID             = "story"
	DefaultWorldEntitiesActorID            = "world"
	actorStateFavorabilityGuidance         = "0 为路人基线，表示尚无个人好恶；1–100 表示好感逐渐加深，-1–-100 表示敌意逐渐加深。好感度只描述个人好恶的方向与强度，不自动改变关系类型或关系阶段；朋友、恋爱、亲属、师徒、竞争、敌对等关系使用各自符合故事设定的阶段与行为表现。"
)

// actorStatePresetSpec contains only the deltas that genuinely vary by genre.
// All presets keep the same five-template boundary so genre additions do not
// reintroduce fragmented global ledgers.
type actorStatePresetSpec struct {
	id, name, desc                                                               string
	stateFields, protagonistFields, importantFields, opponentFields, storyFields []ActorStateField
	ability, item, relation, quest, location, faction                            string
}

func f64Ptr(v float64) *float64 { return &v }

func strField(path, name, desc, group, display, instruction string) ActorStateField {
	return ActorStateField{Path: path, Name: name, Type: "string", Description: desc, Group: group, Display: display, UpdateInstruction: instruction}
}

func listField(path, name, desc, group, instruction string) ActorStateField {
	return ActorStateField{Path: path, Name: name, Type: "list", Description: desc, Group: group, Display: "list", Default: []any{}, UpdateInstruction: instruction}
}

func objField(path, name, desc, group, instruction string) ActorStateField {
	return ActorStateField{Path: path, Name: name, Type: "object", Description: desc, Group: group, Default: map[string]any{}, UpdateInstruction: instruction}
}

func numField(path, name, desc, group, instruction string) ActorStateField {
	return ActorStateField{Path: path, Name: name, Type: "number", Description: desc, Group: group, Display: "inline", UpdateInstruction: instruction}
}

func scaledNumField(path, name, desc, group string, def, minV, maxV float64, scale, instruction string) ActorStateField {
	if scale != "" {
		desc += " 数值区间：" + scale
	}
	return ActorStateField{Path: path, Name: name, Type: "number", Description: desc, Group: group, Display: "stat", Default: def, Min: f64Ptr(minV), Max: f64Ptr(maxV), UpdateInstruction: instruction}
}

func readableKeyHint(kind string) string {
	return fmt.Sprintf("map key 直接使用故事语言中稳定、可读的%s名称，名称即 ID；不得翻译成英文、转写拼音或生成 slug；子值不要求重复名称字段。", kind)
}

func builtinActorStatePresetSpecs() []actorStatePresetSpec {
	survivalCond := strField("state.survival_condition", "生存状态", "合并记录当前伤势、疲劳、饥渴、感染或污染中真正会影响行动的部分。", "角色状态", "block", "只在生理或环境压力已经造成行动影响时写入，并注明影响与缓解条件；无影响时使用“稳定”。")
	survivalCond.Default = "稳定"
	return []actorStatePresetSpec{
		{
			id: DefaultActorStateModuleID, name: "默认状态系统",
			desc: "以故事、主角和世界实体三个初始 Actor 集中维护关键状态；角色位阶沿用故事自己的称谓；数值等级、生命及其他资源由开局按实际规则建立。",
			stateFields: []ActorStateField{
				strField("panel.rank", "位阶", "The story's established progression tier or rating, including any meaningful substage; do not infer combat power or mix in occupation, social identity, or temporary effects.", "角色状态", "inline", "Use the story's canonical terminology and update only after an established promotion, demotion, or rating change. During opening adaptation, rename to the story's term, replace with a numeric level when rules require calculation, or remove when no progression system exists. Do not invent a universal initial tier."),
			},
			ability: "类型使用战斗、社交、探索、制造或其他符合故事设定的分类。", item: "类型使用装备、消耗品、资源、任务物、线索或其他符合故事设定的分类。",
			relation: "关系类型按故事实际使用亲属、朋友、同伴、竞争、敌对、恋爱、主从或师徒等自然语言。", quest: "任务类型按故事实际使用主线、支线、个人、委托或世界事件。",
			location: "地点类型按世界观使用城市、建筑、野外、遗迹、设施或房间等自然语言。", faction: "势力类型按世界观使用组织、国家、公司、教会、帮派或其他自然语言。",
		},
		{
			id: ActorStateXiuxianID, name: "修仙状态系统",
			desc: "面向境界、灵根与特殊体质、功法法宝、宗门关系和天地异变；只使用设定真正需要的面板与状态字段，不套用通用六维。",
			stateFields: []ActorStateField{
				strField("panel.realm", "当前境界", "记录作品采用的完整境界称谓、层次或小境界；不自行换算成战力数值。", "角色状态", "inline", "只在正式突破、跌境、封印导致境界称谓变化，或设定被明确补充时更新。"),
				scaledNumField("state.realm_progress", "境界进度", "当前小境界或突破准备的相对进度，不等同于胜负或绝对战力。", "角色状态", 0, 0, 100, "0–20 初入；21–50 积累；51–80 深化；81–99 临界；100 具备突破条件。", "只有修炼、机缘、损伤或突破结算明确影响进度时更新；突破后按新境界规则重置。"),
				listField("state.effects", "持续状态", "只列仍会影响修行或行动的伤势、封印、增益与异常。", "角色状态", "每项使用“名称｜影响｜解除条件或时长”；结束后移除，不记录已经结算的瞬时变化。"),
				listField("state.cooldowns", "冷却状态", "只列尚未恢复的功法、术法、神通或法宝。", "角色状态", "每项写名称与剩余时间、次数或恢复条件；恢复后移除。"),
			},
			protagonistFields: []ActorStateField{strField("cultivation.foundation", "灵根与特殊体质", "记录灵根、血脉、特殊体质、道基等会决定修行路径的根本特征；没有对应设定时保持空白。", "人物设定", "block", "")},
			importantFields:   []ActorStateField{strField("cultivation.profile", "根基与传承", "记录已知灵根、特殊体质和主要传承；境界、伤势与临时异常由对应分组字段维护，未知部分不估算。", "人物设定", "block", "")},
			opponentFields:    []ActorStateField{strField("cultivation.threat_profile", "本相与传承特征", "记录已确认的妖身、法相、传承特征和境界压制方式；具体招式放入技能与能力。", "威胁", "block", "")},
			storyFields:       []ActorStateField{strField("cultivation_world.state", "修行世界状态", "合并记录天地灵气、天道或飞升规则、宗门秩序及正在影响多地的修行界异变。", "场景与局势", "block", "")},
			ability:           "类型可使用功法、术法、神通、秘术、剑诀、身法或天赋；阶段与效果按正文设定表达，不换算成统一数值。",
			item:              "类型可使用法宝、法器、丹药、符箓、阵盘、灵材、灵石或传承物；记录品阶、认主、耐久或剩余次数等实际存在的状态。",
			relation:          "关系按师徒、同门、道侣、盟友、因果、恩怨、主从或敌对等修仙语义表达。", quest: "任务类型可使用修炼、突破、宗门、历练、秘境、因果或主线。",
			location: "地点类型可使用洞府、宗门、坊市、秘境、禁地、城池、洞天或战场。", faction: "势力类型可使用宗门、世家、仙朝、魔门、妖族、商会、散修盟或上界势力。",
		},
		{
			id: ActorStateWesternFantasyID, name: "西幻状态系统",
			desc: "面向职业与超凡位阶、魔法神术、种族血脉、装备、阵营势力和冒险任务；默认提供职业、等级与 AC/DC，各角色生命上限独立维护，施法资源按作品规则建立独立数值字段。",
			stateFields: []ActorStateField{
				strField("panel.profession", "职业", "记录当前主要职业、兼职或等价成长路径。", "角色状态", "inline", "转职、兼职或职业身份正式变化时更新，不把临时伪装写入。"),
				numField("panel.level", "等级", "The numeric level used by the story's actual progression rules; no universal maximum or initial level is assumed.", "角色状态", "Initialize from story facts; update only on an established level change. Remove or replace when the story does not use numeric levels."),
				numField("panel.attack_ac", "攻击 AC", "The numeric attack check value defined by the active story rules; it is not a resource or a percentage.", "角色状态", "Retain only when the active rules require this value. Initialize and update from those rules, without inventing a universal numeric scale."),
				numField("panel.defense_dc", "防御 DC", "The numeric defense check value defined by the active story rules; it is not a resource or a percentage.", "角色状态", "Retain only when the active rules require this value. Initialize and update from those rules, without inventing a universal numeric scale."),
				{Path: "state.health", Name: "生命", Type: "number", Min: f64Ptr(0), MaxField: "生命上限", Group: "角色状态", Display: "stat", Description: "Current health under the story's numeric health rules. Its capacity is this Actor's separate 生命上限 field.", UpdateInstruction: "Initialize both health values from story facts; update current health on damage or healing and capacity on lasting capacity changes. Submit related changes together. Remove both fields during opening adaptation when numeric health does not apply; do not invent a universal default."},
				{Path: "state.health_capacity", Name: "生命上限", Type: "number", Min: f64Ptr(0), Group: "角色状态", Display: "inline", Description: "This Actor's current health capacity; different Actors can have different capacities.", UpdateInstruction: "Initialize from the same rules as health. Update when progression, equipment, injury, or another established rule changes capacity; adjust current health in the same submission if needed."},
				listField("state.effects", "持续效果", "只列仍在生效的祝福、诅咒、专注、伤势与异常。", "角色状态", "每项写名称、影响及剩余条件或时长；结束后移除。"),
				listField("state.cooldowns", "冷却状态", "只列尚未恢复的职业能力、法术或物品。", "角色状态", "每项写名称与剩余回合、时间、次数或恢复条件；恢复后移除。"),
			},
			protagonistFields: []ActorStateField{strField("fantasy.progression", "超凡来源与血脉契约", "记录魔法、神术或其他超凡来源，以及会持续影响能力的血脉与契约；职业等级放入角色状态。", "人物设定", "block", "")},
			importantFields:   []ActorStateField{strField("fantasy.profile", "超凡来源与阵营职责", "记录已知超凡来源、血脉契约和其在阵营中的职责；职业等级与检定项放入角色状态。", "人物设定", "block", "")},
			opponentFields:    []ActorStateField{strField("fantasy.threat_profile", "生物特性与抗性", "记录已确认的种族或生物类型、抗性与免疫；阶位与检定项放入角色状态，具体能力放入技能与能力。", "威胁", "block", "")},
			storyFields:       []ActorStateField{strField("fantasy_world.order", "魔法、信仰与政治秩序", "合并记录当前世界的魔法环境、神祇或教会规则、王国秩序及跨地区冲突。", "场景与局势", "block", "")},
			ability:           "类型可使用职业能力、法术、神术、战技、专长、血脉能力或仪式；记录法术环阶、次数、冷却、专注等作品实际采用的限制。",
			item:              "类型可使用武器、护甲、饰品、药剂、卷轴、材料、货币或任务物；记录品质、充能、耐久、诅咒或绑定等实际状态。",
			relation:          "关系按家族、同伴、效忠、契约、教会、雇佣、盟友、竞争或敌对等语义表达。", quest: "任务类型可使用主线、委托、探索、阵营、誓约、讨伐或个人任务。",
			location: "地点类型可使用王国、城市、村镇、城堡、地城、遗迹、荒野、位面或神域。", faction: "势力类型可使用王国、贵族、教会、公会、学院、商会、部族、军团或邪教。",
		},
		{
			id: ActorStateApocalypseID, name: "末世状态系统",
			desc: "面向灾变求生、感染异变、稀缺资源、基地与幸存者冲突；默认不创建数值面板，也不为饥饿、口渴、疲劳逐项造字段。",
			stateFields: []ActorStateField{
				survivalCond,
				listField("state.effects", "持续效果", "只列仍在生效的增益、异常、药物效果或变异影响。", "角色状态", "每项写名称、行动影响及解除条件或时长；结束后移除。"),
				listField("state.cooldowns", "冷却状态", "只列尚未恢复的技能、装备或消耗品能力。", "角色状态", "每项写名称与剩余时间、次数或恢复条件；恢复后移除。"),
			},
			importantFields: []ActorStateField{strField("survival.profile", "生存专长与职责", "记录关键生存专长，以及其在队伍或基地中的职责；感染、污染和伤势放入状态。", "人物设定", "block", "")},
			opponentFields:  []ActorStateField{strField("survival.mutation_profile", "感染与变异特征", "合并记录传播方式、变异形态、感知方式和群体行为；具体攻击能力放入技能与能力。", "威胁", "block", "")},
			storyFields: []ActorStateField{
				strField("apocalypse.situation", "灾变与生存局势", "合并记录灾变类型、感染或变异扩散、基础设施、区域污染和跨地点资源压力。", "场景与局势", "block", ""),
				objField("apocalypse.base", "基地状态", "基地存在时记录其当前运行状态；未建立基地时保持空 object。", "基地", "object 只写基地名称与地点名称（名称即 ID）、存续与安全状态、人员、关键储备、设施能力、当前威胁和紧急需求。地点名称使用故事语言并与地点记录一致。安全状态使用崩溃、危险、勉强、稳定、安全等文字等级；删除基地时 replace 为空 object。"),
			},
			ability: "类型可使用生存、医疗、维修、战斗、驾驶、侦察、制造或谈判。", item: "类型可使用武器、弹药、食物、饮水、药品、燃料、工具、防具或任务物；记录数量、耐久、弹药、保质或污染等实际状态。",
			relation: "关系按团队信任、资源互助、保护、服从、竞争、交易或敌对等末世语义表达。", quest: "任务类型可使用生存、搜救、补给、撤离、调查、基地、势力或主线。",
			location: "地点类型可使用安全屋、基地、城市、郊区、野外、设施、道路或污染区。", faction: "势力类型可使用幸存者团队、聚居地、军方、公司、邪教、匪帮或感染群体。",
		},
		{
			id: ActorStateInfiniteFlowID, name: "无限流状态系统",
			desc: "面向副本规则、任务结算、空间资源、规则污染、队伍博弈和异常实体；评级沿用故事称谓，生命、精神、积分和次数按实际规则独立维护，不使用混合资源文字字段。",
			stateFields: []ActorStateField{
				strField("panel.space_rating", "空间评级", "The progression rating explicitly established by the story; do not infer a rating from combat power.", "角色状态", "inline", "Update only after an explicit rating or settlement. Remove this field during opening adaptation when no rating exists."),
				listField("state.rule_effects", "规则影响", "只列正在作用于当前 Actor 的污染、死亡标记、规则限制、增益与异常。", "角色状态", "每项写名称、影响及解除条件或时限；已经结算或解除后移除。"),
				listField("state.cooldowns", "冷却状态", "只列尚未恢复的技能、血统能力或道具。", "角色状态", "每项写名称与剩余时间、次数或恢复条件；恢复后移除。"),
			},
			protagonistFields: []ActorStateField{strField("infinite_space.profile", "空间身份", "记录权限、队伍身份和已完成副本等长期信息；评级放入角色状态，积分与规则污染放入状态。", "人物设定", "block", "")},
			importantFields:   []ActorStateField{strField("infinite_space.role", "队伍角色与空间身份", "合并记录当前队伍职责和空间权限；已公开的个人任务统一写入当前目标与处境。", "人物设定", "block", "")},
			opponentFields:    []ActorStateField{strField("infinite_space.rule_profile", "触发、规避与规则影响", "合并记录触发条件、规避方式、规则领域和追击阶段；持续污染放入状态，只写已经确认或有充分线索支持的内容。", "威胁", "block", "")},
			storyFields: []ActorStateField{
				strField("infinite_space.status", "轮回空间状态", "记录跨副本长期生效的空间规则、权限体系、结算秩序和当前整体局势。", "场景与局势", "block", ""),
				objField("infinite_space.current_instance", "当前副本", "记录当前副本的阶段、规则、时限和结算条件。", "当前副本", "object 只写副本名称、类型与难度、当前阶段与区域、剩余时间、任务名称（名称即 ID）、已确认规则、违规记录、核心威胁、结算和逃离条件。任务名称使用故事语言并与当前任务记录一致。稳定程度使用稳定、波动、崩坏等文字状态；副本结算后 replace 为空 object。"),
			},
			ability:  "类型可使用主动技能、被动技能、血统、天赋、临时能力或职业能力；记录次数、冷却、积分代价和规则限制等实际存在的约束。",
			item:     "类型可使用道具、消耗品、诅咒物、线索物、兑换物、任务物或装备；记录剩余次数、绑定、污染和诅咒等实际状态。",
			relation: "关系按合作、竞争、资源债务、救命债、队伍承诺或敌对等副本语义表达。", quest: "任务类型可使用副本主线、支线、隐藏、生存、团队、个人或结算。",
			location: "地点类型可使用空间大厅、副本区域、房间、规则节点、安全区、禁区或出口。", faction: "势力类型可使用轮回队伍、空间组织、原住民阵营、规则实体或敌对小队。",
		},
	}
}

func builtinActorStateModules() []ActorStateModule {
	specs := builtinActorStatePresetSpecs()
	out := make([]ActorStateModule, 0, len(specs))
	for _, s := range specs {
		out = append(out, actorStatePresetModule(s))
	}
	return out
}

func builtinActorStateModuleByID(id string) (ActorStateModule, bool) {
	id = NormalizeStoryDirectorID(id)
	for _, item := range builtinActorStateModules() {
		if item.ID == id {
			return item, true
		}
	}
	return ActorStateModule{}, false
}

func actorStatePresetModule(spec actorStatePresetSpec) ActorStateModule {
	return normalizeActorStateModule(ActorStateModule{
		Version: storyDirectorModuleVersion, ID: spec.id, Name: spec.name, Description: spec.desc,
		ActorState: actorStateSystemForPreset(spec),
	})
}

func actorStateSystemForPreset(spec actorStatePresetSpec) StoryDirectorActorStateSystem {
	owned := func(abLim, itLim, relLim int, relScope string) []ActorStateField {
		relInstr := fmt.Sprintf("键使用目标 Actor 或势力的精确 ID；新建目标直接使用故事语言中的名称，目标 Actor 或势力的名称即 ID，不得翻译成英文、转写拼音或生成 slug。只表示当前 Actor 对目标的单向关系，不自动镜像；每项只写关系类型、阶段、好感度、当前态度、边界或承诺、主要矛盾，最多 %d 条。好感度规则：%s 普通同场或闲聊不自动增加；删除记录时 replace 整个 object。%s", relLim, actorStateFavorabilityGuidance, spec.relation)
		if relScope != "" {
			relInstr += " " + relScope
		}
		return []ActorStateField{
			objField("abilities.records", "技能与能力", "记录属于当前 Actor、会再次使用或仍有可变状态的能力。", "持有与关系", fmt.Sprintf("%s子值按需记录类型、掌握或当前状态、效果、代价与限制、来源，最多 %d 条。删除记录时 replace 整个 object。%s", readableKeyHint("技能或能力"), abLim, spec.ability)),
			objField("assets.important_items", "重要物品", "记录由当前 Actor 持有、会影响后续行动的物品。", "持有与关系", fmt.Sprintf("%s当前 Actor 即持有者；子值按需记录类型、数量或状态、作用、限制与来源，最多 %d 条。物品转移时同轮从原持有者移除并写入新持有者；删除记录时 replace 整个 object。%s", readableKeyHint("物品"), itLim, spec.item)),
			objField("relations.records", "关系", "记录当前 Actor 对目标 Actor 或势力的有方向关系。", "持有与关系", relInstr),
		}
	}
	cat := func(groups ...[]ActorStateField) []ActorStateField {
		var out []ActorStateField
		for _, g := range groups {
			out = append(out, g...)
		}
		return out
	}
	protagonist := ActorStateTemplate{
		ID: DefaultActorID, Name: "主角状态表", Description: "集中维护主角人物设定、检定面板、动态状态、技能、重要物品和有方向的关系；不假设 Lore 已包含完整角色资料。",
		Fields: cat([]ActorStateField{
			strField("identity.name", "姓名", "主角姓名；尚未确定时保持空白，确认后只在正式改名时更新。", "人物设定", "inline", ""),
			strField("identity.profile", "基本身份", "合并记录年龄、性别、职业、种族、社会身份等当前故事确实使用的信息。", "人物设定", "block", ""),
			strField("identity.appearance_style", "外貌与装扮", "合并记录有辨识度的外貌、衣着、装备外观和当前伪装；忽略无承接价值的临时描写。", "人物设定", "block", ""),
			strField("identity.character_background", "性格与背景", "记录会持续影响选择的性格倾向与已确认背景，不复述回合经历。", "人物设定", "block", ""),
		}, spec.stateFields, []ActorStateField{
			strField("current.situation", "当前处境", "记录当前优势、危险、限制和直接压力；具体地点由故事状态维护。", "角色状态", "block", ""),
		}, spec.protagonistFields, owned(12, 16, 12, "")),
	}
	storyCtx := ActorStateTemplate{
		ID: ActorStateStoryContextTemplateID, Name: "故事状态表", Description: "集中维护当前场景、世界局势和当前任务；不保存纪要、总结、行动选项或幕后计划。",
		Fields: cat([]ActorStateField{
			strField("scene.current_time", "当前时间", "按世界观记录当前日期、时段或阶段；只保留对行动有意义的精度。", "场景与局势", "inline", ""),
			strField("scene.location", "当前详细地点", "用一个字段表达当前具体地点及必要的上级范围，不再拆分大区、区域和房间。", "场景与局势", "inline", ""),
			strField("scene.current_event", "当前事件", "合并记录正在发生的事件、直接压力和下一步必须面对的问题。", "场景与局势", "block", ""),
			listField("scene.present_actors", "在场角色", "使用 Actor 状态中已有的精确 ID；新建 Actor 直接使用故事语言中的角色名称，Actor 名称即 ID。只保留当前可感知或正在互动的角色。", "场景与局势", ""),
			strField("scene.continuation_hook", "可承接钩子", "保留一个下一段可以直接承接的未完成动作、对话、发现或迫近威胁；它不是剧情总结或选项列表。", "场景与局势", "block", "只写一个当前最直接的承接点。原钩子已经兑现、失效或被更强的新钩子替代时更新；使用具体对象与动作，不写泛泛的“继续探索”或多个备选项。"),
			strField("world.situation", "世界局势", "合并记录当前阶段、环境变化、跨场景威胁与倒计时；只写仍会影响后续剧情的变化。", "场景与局势", "block", ""),
			objField("tasks.current", "当前任务", "记录已经成立且仍需推进的任务。", "当前任务", readableKeyHint("任务")+"子值按需记录类型、状态、目标与进度、时限、明确的奖惩和关联对象名称/ID，最多 8 条；关联对象引用已有状态面板名称/ID。任务结算且结果已进入正文后删除；删除记录时 replace 整个 object。"+spec.quest),
		}, spec.storyFields),
	}
	important := ActorStateTemplate{
		ID: ActorStateImportantCharacterTemplateID, Name: "重要角色状态表", Description: "每个反复登场的重要角色使用独立 Actor；重点维护当前状态、对主角好感与已知信息，以及自身技能、物品和其他关系。",
		Fields: cat([]ActorStateField{
			strField("identity.profile", "基本身份", "合并记录年龄、性别、职业、种族、组织与公开身份等有用信息。", "人物设定", "block", ""),
			strField("identity.appearance_style", "外貌与装扮", "合并记录辨识特征、常见装束、装备外观和当前伪装。", "人物设定", "block", ""),
			strField("identity.character_background", "性格与背景", "记录稳定性格、关键来历和会持续影响行为的背景。", "人物设定", "block", ""),
			strField("current.presence_location", "出场与位置", "用一句话记录在场、离场、失联、死亡等存续状态及当前位置或最后确认位置。", "角色状态", "inline", ""),
		}, spec.stateFields, []ActorStateField{
			strField("current.goal_situation", "当前目标与处境", "记录已经由行为、对话或设定确认的近期目标、压力、优势与限制，不猜测幕后计划。", "角色状态", "block", ""),
			strField("protagonist_relation.summary", "与主角关系", "记录关系类型、当前态度、关系阶段、重要承诺、边界和主要矛盾。", "主角关系", "block", ""),
			scaledNumField("protagonist_relation.favorability", "对主角好感度", "该角色对主角的总体情感倾向，不代表信任、服从或恋爱关系。 "+actorStateFavorabilityGuidance, "主角关系", 0, -100, 100, "", "只有会改变双方关系的有效互动或事件才调整；一般事件变化 1–5，重大选择变化 6–15，越过 0 或发生大幅变化必须有明确剧情依据。关系类型与关系阶段只随相应剧情事实更新，不根据好感度自动推导。"),
			listField("knowledge.about_protagonist", "对主角的已知信息", "只列会影响该角色判断或行动、且该角色确实已经得知的信息，最多 6 项。", "主角关系", ""),
		}, spec.importantFields, owned(6, 6, 6, "对主角的关系已由专用字段维护，此处只记录该角色对其他 Actor 或势力的关系。")),
	}
	opponent := ActorStateTemplate{
		ID: ActorStateOpponentTemplateID, Name: "敌对对象状态表", Description: "每个需要持续追踪的敌人、怪物、Boss 或异常实体使用独立 Actor；相近威胁信息合并维护。",
		Fields: cat([]ActorStateField{
			strField("identity.profile", "类型与外观", "合并记录敌人、怪物、Boss、陷阱或异常实体的类型、身份与辨识特征。", "威胁", "block", ""),
			strField("current.lifecycle_location", "存续与位置", "用一句话记录活跃、撤退、被俘、失效、消灭等状态及所在或最后确认位置。", "威胁", "inline", ""),
			strField("threat.assessment", "威胁态势", "合并记录威胁级别、警戒或追击状态和当前目标。", "威胁", "block", "使用低、中、高、致命四档：低=通常无需专门准备；中=会造成明确损失；高=需要资源、协作或针对性策略；致命=正面对抗很可能导致死亡或不可逆后果。只有能力、数量、环境或目标发生实质变化时调整。"),
		}, spec.stateFields, []ActorStateField{
			strField("behavior.pattern", "行动模式", "记录已经观察或可靠确认的攻击倾向、触发方式和行为规律。", "角色状态", "block", ""),
			strField("weakness.exit_condition", "弱点与退场条件", "合并记录已确认弱点，以及击败、驱散、封印、谈判或摆脱条件。", "角色状态", "block", ""),
		}, spec.opponentFields, owned(6, 4, 4, "")),
	}
	world := ActorStateTemplate{
		ID: ActorStateWorldEntitiesTemplateID, Name: "世界实体表", Description: "地点与势力集中在同一个世界 Actor 中，以两个 object 字段保持不同记录结构。",
		Fields: []ActorStateField{
			objField("world.locations", "地点记录", "记录仍有探索、通行、资源或剧情价值的重要地点。", "地点", readableKeyHint("地点")+"子值按需记录类型、所属范围、当前状态、风险、关键特征与通路，最多 16 条。风险使用低、中、高、致命等文字等级，不保存画布坐标；删除记录时 replace 整个 object。"+spec.location),
			objField("world.factions", "势力记录", "记录仍在影响主角、任务或世界局势的重要势力。", "势力", readableKeyHint("势力")+"子值按需记录类型、核心特征、存续状态、对主角立场、主要范围和当前行动，最多 8 条。删除记录时 replace 整个 object。"+spec.faction),
		},
	}
	return normalizeActorStateSystem(StoryDirectorActorStateSystem{
		Templates: []ActorStateTemplate{protagonist, storyCtx, important, opponent, world},
		InitialActors: []ActorStateInitialActor{
			{ID: DefaultActorID, Name: "主角", TemplateID: DefaultActorID, Role: "protagonist", Description: "当前故事的可玩主角；身份、状态、技能、重要物品和关系集中维护在此 Actor。"},
			{ID: DefaultStoryContextActorID, Name: "故事状态", TemplateID: ActorStateStoryContextTemplateID, Role: "story_context", Description: "当前场景、世界局势与当前任务的统一状态对象。"},
			{ID: DefaultWorldEntitiesActorID, Name: "世界实体", TemplateID: ActorStateWorldEntitiesTemplateID, Role: "world", Description: "仍对当前故事有行动价值的重要地点与势力。"},
		},
	})
}

// applyFrozenMissingInitialActors materializes only initial Actors absent after
// event replay, avoiding current-schema defaults shadowing historical migrations.
func applyFrozenMissingInitialActors(state map[string]any, snapshot *ActorStateSchemaSnapshot) error {
	if snapshot == nil || len(snapshot.System.InitialActors) == 0 {
		return nil
	}
	return applyMissingInitialActors(state, snapshot.System, "冻结 schema 初始状态")
}

// applyMissingInitialActors projects schema-defined initial Actors only when
// replayed state has no authoritative record for the same stable ID.
func applyMissingInitialActors(state map[string]any, system StoryDirectorActorStateSystem, reason string) error {
	system = normalizeActorStateSystem(system)
	rawActors, _ := state[actorStateRoot].(map[string]any)
	for _, actor := range system.InitialActors {
		if current, exists := rawActors[actor.ID]; exists && current != nil {
			continue
		}
		template := actorStateTemplateByID(system, actor.TemplateID)
		if template.ID == "" {
			return fmt.Errorf("初始 Actor %s 的模板不存在: %s", actor.ID, actor.TemplateID)
		}
		ops, actorOps, _, err := buildNewActorStateOps(template, actor.ID, actor.Name, actor.Role, actor.Description, actor.State, reason, "")
		if err != nil {
			return err
		}
		for _, op := range ops {
			applyStateOp(state, op)
		}
		for _, op := range actorOps {
			applyActorStateOp(state, op)
		}
	}
	return nil
}
