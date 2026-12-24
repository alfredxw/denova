import { useCallback, useEffect, useRef, useState } from 'react'
import { Compass, Database, Dice5, ScrollText, SlidersHorizontal, Sparkles, type LucideIcon } from 'lucide-react'
import type { TFunction } from 'i18next'
import type { AutosaveStatus } from '@/components/forms/autosave-status'
import type { ResourceKind } from '@/features/market/api'
import { useAutoSave } from '@/hooks/useAutoSave'
import { rebaseJSONValue, rebaseJSONWithRecovery } from '@/lib/three-way-rebase'
import {
  createActorState, createEventPackage, createGamePlanningTemplate, createImagePreset, createInteractiveTeller, createRuleSystem,
  deleteActorState, deleteEventPackage, deleteGamePlanningTemplate, deleteImagePreset, deleteInteractiveTeller, deleteRuleSystem,
  getActorStates, getEventPackages, getGamePlanningTemplates, getImagePresets, getInteractiveTellers, getRuleSystems,
  updateActorState, updateEventPackage, updateGamePlanningTemplate, updateImagePreset, updateInteractiveTeller, updateRuleSystem,
} from '../../api'
import { PRESET_RESOURCE_SCOPE, type PresetResourceKind } from '../../preset-ownership'
import { gamePlanningTemplateDescription, gamePlanningTemplateName } from '../../story-helpers'
import type { ActorStateModule, EventPackageModule, GamePlanningTemplate, ImagePreset, PresetResourceBase, RuleSystemModule, Teller } from '../../types'
import { defaultRuleTemplates, normalizeTRPGSystem } from '../preset-config/TRPGSystemVisualEditor'

export const EMPTY_TELLERS: Teller[] = []
export const EMPTY_STORY_DIRECTORS: GamePlanningTemplate[] = []
export const EMPTY_IMAGE_PRESETS: ImagePreset[] = []
const EMPTY_LIST: never[] = []

export interface PresetKindMeta {
  icon: LucideIcon; exchangeKind: ResourceKind; rebaseResource: string; autosaveResource: string; logScope: string
  directoryLabelKey: string; createLabelKey: string; deleteTitleKey: string; deleteDescriptionKey: string
  defaultTitleKey: string; subtitleKey: string; isConfigResource: boolean
}

export const PRESET_META: Record<PresetResourceKind, PresetKindMeta> = {
  teller: { icon: SlidersHorizontal, exchangeKind: 'preset.narrative', rebaseResource: 'teller', autosaveResource: 'interactive_teller', logScope: '[teller-editor]', directoryLabelKey: 'settingPanel.rulePackages', createLabelKey: 'settingPanel.newTeller', deleteTitleKey: 'settingPanel.deleteTeller', deleteDescriptionKey: 'settingPanel.confirmDeleteTeller', defaultTitleKey: 'settingPanel.editor.defaultTeller', subtitleKey: 'settingPanel.editor.tellerSubtitle', isConfigResource: false },
  image: { icon: Sparkles, exchangeKind: 'preset.image', rebaseResource: 'image_preset', autosaveResource: 'image_preset', logScope: '[image-preset-editor]', directoryLabelKey: 'settingPanel.imagePresetDirectory', createLabelKey: 'settingPanel.newImagePreset', deleteTitleKey: 'settingPanel.deleteImagePreset', deleteDescriptionKey: 'settingPanel.confirmDeleteImagePreset', defaultTitleKey: 'settingPanel.editor.defaultImagePreset', subtitleKey: 'settingPanel.editor.imagePresetSubtitle', isConfigResource: false },
  director: { icon: Compass, exchangeKind: 'preset.game_planning', rebaseResource: 'game_planning', autosaveResource: 'game_planning', logScope: '[game-planning-editor]', directoryLabelKey: 'settingPanel.storyDirectorDirectory', createLabelKey: 'settingPanel.newStoryDirector', deleteTitleKey: 'settingPanel.deleteStoryDirector', deleteDescriptionKey: 'settingPanel.confirmDeleteStoryDirector', defaultTitleKey: 'settingPanel.editor.defaultStoryDirector', subtitleKey: 'settingPanel.editor.storyDirectorSubtitle', isConfigResource: true },
  event: { icon: ScrollText, exchangeKind: 'preset.events', rebaseResource: 'event_package', autosaveResource: 'event_package', logScope: '[event-package-editor]', directoryLabelKey: 'settingPanel.eventPackageDirectory', createLabelKey: 'settingPanel.newEventPackage', deleteTitleKey: 'settingPanel.deleteEventPackage', deleteDescriptionKey: 'settingPanel.confirmDeleteEventPackage', defaultTitleKey: 'settingPanel.editor.defaultEventPackage', subtitleKey: 'settingPanel.editor.eventPackageSubtitle', isConfigResource: true },
  rule: { icon: Dice5, exchangeKind: 'preset.rules', rebaseResource: 'rule_system', autosaveResource: 'rule_system', logScope: '[rule-system-editor]', directoryLabelKey: 'settingPanel.ruleSystemDirectory', createLabelKey: 'settingPanel.newRuleSystem', deleteTitleKey: 'settingPanel.deleteRuleSystem', deleteDescriptionKey: 'settingPanel.confirmDeleteRuleSystem', defaultTitleKey: 'settingPanel.editor.defaultRuleSystem', subtitleKey: 'settingPanel.editor.ruleSystemSubtitle', isConfigResource: true },
  'actor-state': { icon: Database, exchangeKind: 'preset.actor_state', rebaseResource: 'actor_state', autosaveResource: 'actor_state', logScope: '[actor-state-editor]', directoryLabelKey: 'settingPanel.actorStateDirectory', createLabelKey: 'settingPanel.newActorState', deleteTitleKey: 'settingPanel.deleteActorState', deleteDescriptionKey: 'settingPanel.confirmDeleteActorState', defaultTitleKey: 'settingPanel.editor.defaultActorState', subtitleKey: 'settingPanel.editor.actorStateSubtitle', isConfigResource: true },
}

const CONFIG_RESOURCE_TO_KIND: Record<string, PresetResourceKind> = {
  style_reference: 'teller', narrative_style: 'teller', game_planning: 'director', event_package: 'event',
  rule_system: 'rule', state_system: 'actor-state', image_preset: 'image',
}
export const presetKindForConfigResource = (resource: string): PresetResourceKind | null => CONFIG_RESOURCE_TO_KIND[resource] ?? null

export function presetResourceDraftSignature(item: object) {
  const { created_at: _c, updated_at: _u, revision: _r, ...editable } = item as Record<string, unknown>
  return JSON.stringify(editable)
}
const cloneJSON = <T,>(value: T): T => JSON.parse(JSON.stringify(value)) as T
const cloneTeller = (t: Teller): Teller => ({ ...t, slots: [...(t.slots || [])], context_policy: { ...t.context_policy }, style_refs: [...(t.style_refs || [])], style_rules: [...(t.style_rules || [])] })

type PresetResourceSpec<T extends PresetResourceBase = PresetResourceBase> = {
  load: () => Promise<T[]>
  createApi: (input: Partial<T>) => Promise<T>
  updateApi: (id: string, input: Partial<T>, baseRevision?: string) => Promise<T>
  deleteApi: (id: string) => Promise<void>
  createDraft: (t: TFunction) => Partial<T>
  clone?: (v: T) => T
  makePayload?: (draft: T) => Partial<T>
}

export interface PresetResourceMap {
  teller: Teller; director: GamePlanningTemplate; image: ImagePreset; event: EventPackageModule; rule: RuleSystemModule; 'actor-state': ActorStateModule
}

const PRESET_SPECS: { [K in PresetResourceKind]: PresetResourceSpec<PresetResourceMap[K]> } = {
  teller: {
    load: getInteractiveTellers, createApi: createInteractiveTeller, updateApi: updateInteractiveTeller, deleteApi: deleteInteractiveTeller, clone: cloneTeller,
    createDraft: (t) => ({
      id: `custom-${Date.now()}`, name: t('settingPanel.presetDraft.teller.name'), description: t('settingPanel.presetDraft.teller.description'),
      style_refs: [], style_rules: [], context_policy: { creator: 'always', lore: 'relevant', runtime_state: 'always' },
      slots: [
        { id: 'identity', name: t('settingPanel.presetDraft.teller.systemName'), target: 'system', enabled: true, content: t('settingPanel.presetDraft.teller.systemContent') },
        { id: 'turn_context', name: t('settingPanel.presetDraft.teller.turnName'), target: 'turn_context', enabled: true, content: t('settingPanel.presetDraft.teller.turnContent') },
      ],
    }),
  },
  director: {
    load: getGamePlanningTemplates, createApi: createGamePlanningTemplate, updateApi: updateGamePlanningTemplate, deleteApi: deleteGamePlanningTemplate,
    createDraft: (t) => ({
      id: `custom-planning-${Date.now()}`, name: t('settingPanel.presetDraft.director.name'), description: t('settingPanel.presetDraft.director.description'),
      sections: [{ id: 'long-term-direction', title: t('settingPanel.presetDraft.director.sectionTitle'), description: t('settingPanel.presetDraft.director.sectionDescription') }],
      version: 1, custom: true,
    }),
  },
  image: {
    load: getImagePresets, createApi: createImagePreset, updateApi: updateImagePreset, deleteApi: deleteImagePreset,
    createDraft: (t) => ({ id: `custom-image-${Date.now()}`, name: t('settingPanel.presetDraft.image.name'), description: t('settingPanel.presetDraft.image.description'), prompt: t('settingPanel.presetDraft.image.prompt'), version: 1, custom: true }),
  },
  event: {
    load: getEventPackages, createApi: createEventPackage, updateApi: updateEventPackage, deleteApi: deleteEventPackage,
    createDraft: (t) => ({ id: `custom-event-package-${Date.now()}`, name: t('settingPanel.presetDraft.event.name'), description: t('settingPanel.presetDraft.event.description'), events: [], version: 1, custom: true }),
  },
  rule: {
    load: getRuleSystems, createApi: createRuleSystem, updateApi: updateRuleSystem, deleteApi: deleteRuleSystem,
    makePayload: (draft) => ({ ...draft, id: draft.id, trpg_system: normalizeTRPGSystem(draft.trpg_system) }),
    createDraft: (t) => ({ id: `custom-rule-${Date.now()}`, name: t('settingPanel.presetDraft.rule.name'), description: t('settingPanel.presetDraft.rule.description'), trpg_system: { rule_templates: defaultRuleTemplates() }, version: 1, custom: true }),
  },
  'actor-state': {
    load: getActorStates, createApi: createActorState, updateApi: updateActorState, deleteApi: deleteActorState,
    createDraft: (t) => ({
      id: `custom-actor-state-${Date.now()}`, name: t('settingPanel.presetDraft.actor.name'), description: t('settingPanel.presetDraft.actor.description'),
      actor_state: {
        templates: [{ id: 'protagonist', name: t('settingPanel.presetDraft.actor.templateName'), description: t('settingPanel.presetDraft.actor.templateDescription'), fields: [{ id: 'current_status', path: 'current.status', name: t('settingPanel.presetDraft.actor.fieldName'), type: 'string', default: t('settingPanel.presetDraft.actor.fieldDefault') }] }],
        trait_pools: [], initial_actors: [{ id: 'protagonist', name: t('settingPanel.presetDraft.actor.initialName'), template_id: 'protagonist', role: 'protagonist' }],
      },
      version: 5, custom: true,
    }),
  },
}

export function presetEditorHeader(kind: PresetResourceKind, draft: PresetResourceBase | null, t: TFunction) {
  const meta = PRESET_META[kind]
  if (kind === 'director' && draft) {
    const dir = draft as GamePlanningTemplate
    return { title: gamePlanningTemplateName(dir, t), subtitle: gamePlanningTemplateDescription(dir, t) }
  }
  return { title: draft?.name || t(meta.defaultTitleKey), subtitle: draft?.description || t(meta.subtitleKey) }
}

export async function reconcileRebasedJSON<T extends { id: string }>({
  resource, scope, previousBaseline, currentDraft, nextBaseline, acknowledged = false,
  getRevision, getLatestDraft, isCancelled, isSameDraft = Object.is,
}: {
  resource: string; scope: string; previousBaseline: T | null; currentDraft: T | null; nextBaseline: T | null; acknowledged?: boolean
  getRevision: (v: T) => string | undefined; getLatestDraft: () => T | null; isCancelled: () => boolean; isSameDraft?: (a: T, b: T) => boolean
}): Promise<T | null> {
  let rebasedFrom = currentDraft
  let nextDraft = nextBaseline
    ? previousBaseline?.id === nextBaseline.id && currentDraft?.id === nextBaseline.id
      ? acknowledged ? rebaseJSONValue(previousBaseline, currentDraft, nextBaseline)
        : await rebaseJSONWithRecovery({ resource, scope, id: nextBaseline.id, baseline: { revision: getRevision(previousBaseline), value: previousBaseline }, local: { revision: getRevision(previousBaseline), value: currentDraft }, external: { revision: getRevision(nextBaseline), value: nextBaseline } })
      : nextBaseline
    : null
  while (!isCancelled() && nextDraft && rebasedFrom?.id === nextDraft.id) {
    const latestDraft = getLatestDraft()
    if (!latestDraft || latestDraft.id !== nextDraft.id || isSameDraft(latestDraft, rebasedFrom)) break
    nextDraft = await rebaseJSONWithRecovery({ resource, scope, id: nextDraft.id, baseline: { revision: getRevision(rebasedFrom), value: rebasedFrom }, local: { revision: getRevision(rebasedFrom), value: latestDraft }, external: { revision: nextBaseline ? getRevision(nextBaseline) : undefined, value: nextDraft } })
    rebasedFrom = latestDraft
  }
  return nextDraft
}

export interface PresetCollectionController<T extends PresetResourceBase = PresetResourceBase> {
  items: T[]; activeId: string; setActiveId: (id: string) => void; draft: T | null; setDraft: (draft: T | null) => void
  refresh: (nextActiveId?: string) => Promise<void>; create: () => Promise<T>; remove: (id: string) => Promise<void>
  autosave: { cancelPending: () => void; flushPending: () => Promise<unknown> | null; saveNow: (mode: 'manual' | 'auto') => Promise<unknown>; status: AutosaveStatus }
}

export function usePresetCollection<K extends PresetResourceKind>(kind: K, {
  active, t, valid = true, isValid, externalItems = EMPTY_LIST, onItemsChange, onAutoSaveError,
}: {
  active: boolean; t: TFunction; valid?: boolean; isValid?: (draft: PresetResourceMap[K] | null) => boolean
  externalItems?: PresetResourceMap[K][]; onItemsChange?: (items: PresetResourceMap[K][]) => void; onAutoSaveError: (scope: string, err: unknown) => void
}): PresetCollectionController<PresetResourceMap[K]> {
  type T = PresetResourceMap[K]
  const meta = PRESET_META[kind], spec = PRESET_SPECS[kind]
  const clone = spec.clone ?? cloneJSON
  const makePayload = spec.makePayload ?? ((d: T): Partial<T> => cloneJSON({ ...d, id: d.id }))
  const [items, setItems] = useState<T[]>(externalItems)
  const [activeId, setActiveId] = useState(externalItems[0]?.id || '')
  const [draft, setDraft] = useState<T | null>(null)
  const itemsRef = useRef(items); itemsRef.current = items
  const draftRef = useRef(draft); draftRef.current = draft
  const prevBaselineRef = useRef<T | null>(null)

  useEffect(() => {
    if (onItemsChange || externalItems.length > 0) return
    let cancelled = false
    spec.load().then((data) => { if (!cancelled) { setItems(data); setActiveId((c) => c || data[0]?.id || '') } }).catch(() => { if (!cancelled) setItems([]) })
    return () => { cancelled = true }
  }, [externalItems.length, onItemsChange, spec])

  useEffect(() => {
    if (externalItems === EMPTY_LIST) return
    setItems(externalItems)
    setActiveId((c) => (c && externalItems.some((i) => i.id === c) ? c : externalItems[0]?.id || ''))
  }, [externalItems])

  const mergeSaved = useCallback((saved: T) => { const next = itemsRef.current.map((e) => (e.id === saved.id ? saved : e)); setItems(next); onItemsChange?.(next) }, [onItemsChange])
  const refresh = useCallback(async (nextActiveId?: string) => {
    const data = await spec.load()
    setItems(data); onItemsChange?.(data)
    setActiveId((c) => nextActiveId || (c && data.some((i) => i.id === c) ? c : data[0]?.id || ''))
  }, [onItemsChange, spec])

  const autosave = useAutoSave<T, Partial<T>, T>({
    draft, scopeKey: PRESET_RESOURCE_SCOPE, active, valid: valid && (isValid ? isValid(draft) : true),
    getRevision: (v) => v.revision, makePayload, baselineFromSaved: (s) => s, signature: presetResourceDraftSignature, save: spec.updateApi,
    rebase: {
      kind: 'json', resource: meta.autosaveResource, scope: PRESET_RESOURCE_SCOPE,
      loadLatest: async (submitted) => {
        const latest = (await spec.load()).find((i) => i.id === submitted.id)
        if (!latest?.revision) throw new Error(latest ? `Preset ${submitted.id} has no content revision` : `Preset ${submitted.id} no longer exists`)
        return { value: latest, revision: latest.revision }
      },
    },
    onSaved: mergeSaved,
    onAutoSaveError: (err) => onAutoSaveError(meta.logScope, err),
    onFlushError: (err) => console.warn(`${meta.logScope} Failed to autosave before selection change`, err),
  })

  const baseline = items.find((e) => e.id === activeId) || null
  const { isBaselineAcknowledged, resetBaseline } = autosave
  useEffect(() => {
    let cancelled = false
    const nextBaseline = baseline ? clone(baseline) : null
    void reconcileRebasedJSON({
      resource: meta.rebaseResource, scope: PRESET_RESOURCE_SCOPE, previousBaseline: prevBaselineRef.current,
      currentDraft: draftRef.current, nextBaseline, acknowledged: isBaselineAcknowledged(nextBaseline),
      getRevision: (v) => v.revision, getLatestDraft: () => draftRef.current, isCancelled: () => cancelled,
    }).then((nextDraft) => {
      if (cancelled) return
      prevBaselineRef.current = nextBaseline; resetBaseline(nextBaseline); setDraft(nextDraft)
    }).catch((error) => console.error(`[preset-autosave] failed to reconcile external ${meta.rebaseResource} update`, error))
    return () => { cancelled = true }
  }, [baseline, clone, isBaselineAcknowledged, meta.rebaseResource, resetBaseline])

  return { items, activeId, setActiveId, draft, setDraft, refresh, create: () => spec.createApi(spec.createDraft(t)), remove: spec.deleteApi, autosave }
}
