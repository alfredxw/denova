import { Compass, Database, Dice5, ScrollText, SlidersHorizontal, Sparkles, type LucideIcon } from 'lucide-react'
import type { TFunction } from 'i18next'
import type { ResourceKind } from '@/features/market/api'
import type { PresetResourceKind } from '../../preset-ownership'
import type { ActorStateModule, EventPackageModule, GamePlanningTemplate, ImagePreset, PresetResourceBase, RuleSystemModule, Teller } from '../../types'
import { gamePlanningTemplateDescription, gamePlanningTemplateName } from '../../game-planning'
import { defaultRuleTemplates, normalizeTRPGSystem } from '../preset-config/ruleTemplates'

export const EMPTY_TELLERS: Teller[] = []
export const EMPTY_STORY_DIRECTORS: GamePlanningTemplate[] = []
export const EMPTY_IMAGE_PRESETS: ImagePreset[] = []

export interface PresetKindMeta {
  icon: LucideIcon
  exchangeKind: ResourceKind
  rebaseResource: string
  autosaveResource: string
  logScope: string
  directoryLabelKey: string
  createLabelKey: string
  deleteTitleKey: string
  deleteDescriptionKey: string
  defaultTitleKey: string
  subtitleKey: string
  isConfigResource: boolean
}

export const PRESET_META: Record<PresetResourceKind, PresetKindMeta> = {
  teller: {
    icon: SlidersHorizontal,
    exchangeKind: 'preset.narrative',
    rebaseResource: 'teller',
    autosaveResource: 'interactive_teller',
    logScope: '[teller-editor]',
    directoryLabelKey: 'settingPanel.rulePackages',
    createLabelKey: 'settingPanel.newTeller',
    deleteTitleKey: 'settingPanel.deleteTeller',
    deleteDescriptionKey: 'settingPanel.confirmDeleteTeller',
    defaultTitleKey: 'settingPanel.editor.defaultTeller',
    subtitleKey: 'settingPanel.editor.tellerSubtitle',
    isConfigResource: false,
  },
  image: {
    icon: Sparkles,
    exchangeKind: 'preset.image',
    rebaseResource: 'image_preset',
    autosaveResource: 'image_preset',
    logScope: '[image-preset-editor]',
    directoryLabelKey: 'settingPanel.imagePresetDirectory',
    createLabelKey: 'settingPanel.newImagePreset',
    deleteTitleKey: 'settingPanel.deleteImagePreset',
    deleteDescriptionKey: 'settingPanel.confirmDeleteImagePreset',
    defaultTitleKey: 'settingPanel.editor.defaultImagePreset',
    subtitleKey: 'settingPanel.editor.imagePresetSubtitle',
    isConfigResource: false,
  },
  director: {
    icon: Compass,
    exchangeKind: 'preset.game_planning',
    rebaseResource: 'game_planning',
    autosaveResource: 'game_planning',
    logScope: '[game-planning-editor]',
    directoryLabelKey: 'settingPanel.storyDirectorDirectory',
    createLabelKey: 'settingPanel.newStoryDirector',
    deleteTitleKey: 'settingPanel.deleteStoryDirector',
    deleteDescriptionKey: 'settingPanel.confirmDeleteStoryDirector',
    defaultTitleKey: 'settingPanel.editor.defaultStoryDirector',
    subtitleKey: 'settingPanel.editor.storyDirectorSubtitle',
    isConfigResource: true,
  },
  event: {
    icon: ScrollText,
    exchangeKind: 'preset.events',
    rebaseResource: 'event_package',
    autosaveResource: 'event_package',
    logScope: '[event-package-editor]',
    directoryLabelKey: 'settingPanel.eventPackageDirectory',
    createLabelKey: 'settingPanel.newEventPackage',
    deleteTitleKey: 'settingPanel.deleteEventPackage',
    deleteDescriptionKey: 'settingPanel.confirmDeleteEventPackage',
    defaultTitleKey: 'settingPanel.editor.defaultEventPackage',
    subtitleKey: 'settingPanel.editor.eventPackageSubtitle',
    isConfigResource: true,
  },
  rule: {
    icon: Dice5,
    exchangeKind: 'preset.rules',
    rebaseResource: 'rule_system',
    autosaveResource: 'rule_system',
    logScope: '[rule-system-editor]',
    directoryLabelKey: 'settingPanel.ruleSystemDirectory',
    createLabelKey: 'settingPanel.newRuleSystem',
    deleteTitleKey: 'settingPanel.deleteRuleSystem',
    deleteDescriptionKey: 'settingPanel.confirmDeleteRuleSystem',
    defaultTitleKey: 'settingPanel.editor.defaultRuleSystem',
    subtitleKey: 'settingPanel.editor.ruleSystemSubtitle',
    isConfigResource: true,
  },
  'actor-state': {
    icon: Database,
    exchangeKind: 'preset.actor_state',
    rebaseResource: 'actor_state',
    autosaveResource: 'actor_state',
    logScope: '[actor-state-editor]',
    directoryLabelKey: 'settingPanel.actorStateDirectory',
    createLabelKey: 'settingPanel.newActorState',
    deleteTitleKey: 'settingPanel.deleteActorState',
    deleteDescriptionKey: 'settingPanel.confirmDeleteActorState',
    defaultTitleKey: 'settingPanel.editor.defaultActorState',
    subtitleKey: 'settingPanel.editor.actorStateSubtitle',
    isConfigResource: true,
  },
}

const CONFIG_RESOURCE_TO_KIND: Record<string, PresetResourceKind> = {
  style_reference: 'teller',
  narrative_style: 'teller',
  game_planning: 'director',
  event_package: 'event',
  rule_system: 'rule',
  state_system: 'actor-state',
  image_preset: 'image',
}

export const presetKindForConfigResource = (resource: string): PresetResourceKind | null =>
  CONFIG_RESOURCE_TO_KIND[resource] ?? null

export function presetResourceDraftSignature(item: object) {
  const { created_at: _c, updated_at: _u, revision: _r, ...editable } = item as Record<string, unknown>
  return JSON.stringify(editable)
}

export const cloneJSON = <T,>(value: T): T => JSON.parse(JSON.stringify(value)) as T

export const cloneTeller = (teller: Teller): Teller => ({
  ...teller,
  slots: [...(teller.slots || [])],
  context_policy: { ...teller.context_policy },
  style_refs: [...(teller.style_refs || [])],
  style_rules: [...(teller.style_rules || [])],
})

export const makeRuleSystemPayload = (draft: RuleSystemModule): Partial<RuleSystemModule> => ({
  ...draft,
  id: draft.id,
  trpg_system: normalizeTRPGSystem(draft.trpg_system),
})

export const makeDefaultPresetPayload = <T extends PresetResourceBase>(draft: T): Partial<T> => cloneJSON({ ...draft, id: draft.id })

type Translator = (key: string) => string
const text = (t: Translator | undefined, key: string, fallback: string) => t?.(key) || fallback

export const newTellerDraft = (t?: Translator): Partial<Teller> => ({
  id: `custom-${Date.now()}`,
  name: text(t, 'settingPanel.presetDraft.teller.name', '自定义叙事风格'),
  description: text(t, 'settingPanel.presetDraft.teller.description', '新的叙事风格'),
  style_refs: [],
  style_rules: [],
  context_policy: { creator: 'always', lore: 'relevant', runtime_state: 'always' },
  slots: [
    {
      id: 'identity',
      name: text(t, 'settingPanel.presetDraft.teller.systemName', '系统提示'),
      target: 'system',
      enabled: true,
      content: text(t, 'settingPanel.presetDraft.teller.systemContent', '你是一套自定义叙事风格。你要明确影响故事的文风倾向、角色反应、剧情裁定、节奏推进和长期叙事原则。'),
    },
    {
      id: 'turn_context',
      name: text(t, 'settingPanel.presetDraft.teller.turnName', '本轮上下文'),
      target: 'turn_context',
      enabled: true,
      content: text(t, 'settingPanel.presetDraft.teller.turnContent', '每轮都要让用户行动带来具体后果，并主动制造符合叙事风格的反馈、阻碍、发现、NPC 反应、代价、暗线推进或新的行动入口。'),
    },
  ],
})

export const newStoryDirectorDraft = (t?: Translator): Partial<GamePlanningTemplate> => ({
  id: `custom-planning-${Date.now()}`,
  name: text(t, 'settingPanel.presetDraft.director.name', '自定义规划模板'),
  description: text(t, 'settingPanel.presetDraft.director.description', '用有序章节定义当前规划需要持续维护的内容。'),
  sections: [{
    id: 'long-term-direction',
    title: text(t, 'settingPanel.presetDraft.director.sectionTitle', '长期方向'),
    description: text(t, 'settingPanel.presetDraft.director.sectionDescription', '记录长期可能性、关键转变与必须留给玩家的选择空间。'),
  }],
  version: 1,
  custom: true,
})

export const newEventPackageDraft = (t?: Translator): Partial<EventPackageModule> => ({
  id: `custom-event-package-${Date.now()}`,
  name: text(t, 'settingPanel.presetDraft.event.name', '自定义事件包'),
  description: text(t, 'settingPanel.presetDraft.event.description', '新的事件包，配置事件卡、强度、冷却和事件描述。'),
  events: [],
  version: 1,
  custom: true,
})

export const newRuleSystemDraft = (t?: Translator): Partial<RuleSystemModule> => ({
  id: `custom-rule-${Date.now()}`,
  name: text(t, 'settingPanel.presetDraft.rule.name', '自定义 TRPG 检定'),
  description: text(t, 'settingPanel.presetDraft.rule.description', '新的 TRPG 检定，代表一种 DM 检定风格，并配置固定 d20、难度修正、失败处理、难度判断、状态影响指引和可选 State Binding。'),
  trpg_system: { rule_templates: defaultRuleTemplates() },
  version: 1,
  custom: true,
})

export const newActorStateDraft = (t?: Translator): Partial<ActorStateModule> => ({
  id: `custom-actor-state-${Date.now()}`,
  name: text(t, 'settingPanel.presetDraft.actor.name', '自定义状态系统'),
  description: text(t, 'settingPanel.presetDraft.actor.description', '新的状态系统，配置状态表模板、字段 schema 和初始状态对象。'),
  actor_state: {
    templates: [{
      id: 'protagonist',
      name: text(t, 'settingPanel.presetDraft.actor.templateName', '默认主角状态表'),
      description: text(t, 'settingPanel.presetDraft.actor.templateDescription', '示例主角状态表，可替换或新增世界、故事、势力、基地、特定角色等状态表。'),
      fields: [{
        id: 'current_status',
        path: 'current.status',
        name: text(t, 'settingPanel.presetDraft.actor.fieldName', '当前状态'),
        type: 'string',
        default: text(t, 'settingPanel.presetDraft.actor.fieldDefault', '状态稳定，等待剧情确定。'),
      }],
    }],
    trait_pools: [],
    initial_actors: [{ id: 'protagonist', name: text(t, 'settingPanel.presetDraft.actor.initialName', '主角'), template_id: 'protagonist', role: 'protagonist' }],
  },
  version: 5,
  custom: true,
})

export const newImagePresetDraft = (t?: Translator): Partial<ImagePreset> => ({
  id: `custom-image-${Date.now()}`,
  name: text(t, 'settingPanel.presetDraft.image.name', '自定义图像方案'),
  description: text(t, 'settingPanel.presetDraft.image.description', '新的图像风格方案'),
  prompt: text(t, 'settingPanel.presetDraft.image.prompt', '描述画面风格、媒介、构图、镜头语言、光影、色彩、角色与环境呈现限制，以及需要避免的内容。'),
  version: 1,
  custom: true,
})

export function presetEditorHeader(kind: PresetResourceKind, draft: PresetResourceBase | null, t: TFunction) {
  const meta = PRESET_META[kind]
  if (kind === 'director' && draft) {
    const dir = draft as GamePlanningTemplate
    return { title: gamePlanningTemplateName(dir, t), subtitle: gamePlanningTemplateDescription(dir, t) }
  }
  return {
    title: draft?.name || t(meta.defaultTitleKey),
    subtitle: draft?.description || t(meta.subtitleKey),
  }
}
