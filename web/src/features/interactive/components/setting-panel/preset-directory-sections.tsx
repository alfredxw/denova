import type { TFunction } from 'i18next'
import type { ResourceDirectoryItem, ResourceDirectorySection } from '@/components/resource-directory/types'
import type { PresetResourceKind } from '../../preset-ownership'
import type { ActorStateModule, EventPackageModule, GamePlanningTemplate, ImagePreset, RuleSystemModule, Teller } from '../../types'
import { narrativeStyleDescription, narrativeStyleName } from '../../narrative-style'
import { gamePlanningTemplateDescription, gamePlanningTemplateName } from '../../game-planning'
import { presetStatusLabel } from '../preset-config/PresetEditorChrome'
import { enabledImagePresetSlotCount, normalizedImagePresetSlots } from './ImagePresetEditor'
import { PRESET_META } from './presetResources'

// Keep ownership groups stable: shared, writing-only, then game-only.
const PRESET_DIRECTORY_ORDER: PresetResourceKind[] = ['teller', 'image', 'director', 'actor-state', 'rule', 'event']

export const presetDirectoryEntryId = (kind: PresetResourceKind, itemId: string) => `${kind}:${itemId}`

export function parsePresetDirectoryEntryId(entryId: string): { kind: PresetResourceKind; itemId: string } | null {
  const sep = entryId.indexOf(':')
  return sep > 0 ? { kind: entryId.slice(0, sep) as PresetResourceKind, itemId: entryId.slice(sep + 1) } : null
}

interface PresetDirectoryLists {
  tellers: Teller[]
  storyDirectors: GamePlanningTemplate[]
  imagePresets: ImagePreset[]
  eventPackages: EventPackageModule[]
  ruleSystems: RuleSystemModule[]
  actorStates: ActorStateModule[]
}

export function buildPresetDirectorySections({
  lists,
  onCreateKind,
  t,
}: {
  lists: PresetDirectoryLists
  onCreateKind: (kind: PresetResourceKind) => void
  t: TFunction
}): ResourceDirectorySection[] {
  return PRESET_DIRECTORY_ORDER.map((kind) => ({
    id: kind,
    label: t(PRESET_META[kind].directoryLabelKey),
    icon: PRESET_META[kind].icon,
    items: itemsForKind(kind, lists, t),
    onCreate: () => onCreateKind(kind),
    createLabel: t(PRESET_META[kind].createLabelKey),
    defaultCollapsed: true,
    reorderable: true,
  }))
}

function itemsForKind(kind: PresetResourceKind, lists: PresetDirectoryLists, t: TFunction): ResourceDirectoryItem[] {
  switch (kind) {
    case 'director':
      return lists.storyDirectors.map((d) => ({
        id: presetDirectoryEntryId('director', d.id),
        title: gamePlanningTemplateName(d, t),
        summary: `${presetStatusLabel(d, t)} · ${t('settingPanel.gamePlanning.summaryCount', { count: d.sections?.length || 0 })}`,
        searchText: gamePlanningTemplateDescription(d, t),
      }))
    case 'teller':
      return lists.tellers.map((item) => ({
        id: presetDirectoryEntryId('teller', item.id),
        title: narrativeStyleName(item, t),
        summary: `${presetStatusLabel(item, t)} · ${t('settingPanel.enabledRules', { count: (item.slots || []).filter((s) => s.enabled).length })}`,
        searchText: narrativeStyleDescription(item, t),
      }))
    case 'image':
      return lists.imagePresets.map((p) => ({
        id: presetDirectoryEntryId('image', p.id),
        title: p.name,
        summary: `${presetStatusLabel(p, t)} · ${t('settingPanel.imagePreset.ruleCount', { count: enabledImagePresetSlotCount(p), total: normalizedImagePresetSlots(p).length })}`,
        searchText: p.description || '',
      }))
    case 'event':
      return lists.eventPackages.map((item) => ({
        id: presetDirectoryEntryId('event', item.id),
        title: item.name,
        summary: `${presetStatusLabel(item, t)} · ${t('settingPanel.eventPackage.summaryCount', { count: item.events?.length || 0 })}`,
        searchText: item.description || '',
      }))
    case 'rule':
      return lists.ruleSystems.map((item) => ({
        id: presetDirectoryEntryId('rule', item.id),
        title: item.name,
        summary: t('settingPanel.trpgRule.directorySummary', {
          policy: t(`settingPanel.trpgRule.failurePolicy.${item.trpg_system?.rule_templates?.[0]?.failure_policy || 'fail_forward'}`),
          state: lists.actorStates.find((s) => s.id === item.actor_state_id)?.name || t('settingPanel.trpgRule.noActorStateBinding'),
        }),
        searchText: item.description || '',
      }))
    case 'actor-state':
      return lists.actorStates.map((item) => ({
        id: presetDirectoryEntryId('actor-state', item.id),
        title: item.name,
        summary: t('settingPanel.actorState.directorySummary', {
          templates: item.actor_state?.templates?.length || 0,
          checks: lists.ruleSystems.filter((r) => r.actor_state_id === item.id).length,
        }),
        searchText: item.description || '',
      }))
  }
}
