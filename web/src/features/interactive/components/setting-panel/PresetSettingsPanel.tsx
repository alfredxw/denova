import { ResourceExchangeActions } from '@/features/market/ResourceExchangeActions'
import type { ResourceKind } from '@/features/market/api'
import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import { useEffect, useRef, useState } from 'react'
import { Bot, Compass, Database, Dice5, RotateCcw, ScrollText, SlidersHorizontal, Sparkles, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { ConfigManagerChat } from '@/components/Chat/ConfigManagerChat'
import { ConfigManagerToggle } from '@/components/Chat/ConfigManagerToggle'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { AutosaveStatusIndicator } from '@/components/forms/autosave-status'
import type { AutosaveStatus } from '@/components/forms/autosave-status'
import { ResourceWorkspace, useResponsiveAgentOpen } from '@/components/layout/resource-workspace'
import { FeaturePageShell } from '@/components/layout/feature-page-shell'
import { Button } from '@/components/ui/button'
import { withErrorLogID } from '@/lib/api-client'
import {
  createActorState,
  createEventPackage,
  createGamePlanningTemplate,
  createImagePreset,
  createInteractiveTeller,
  createRuleSystem,
  deleteActorState,
  deleteEventPackage,
  deleteGamePlanningTemplate,
  deleteImagePreset,
  deleteInteractiveTeller,
  deleteRuleSystem,
  getActorStates,
  getEventPackages,
  getGamePlanningTemplates,
  getImagePresets,
  getInteractiveTellers,
  getRuleSystems,
  updateActorState,
  updateEventPackage,
  updateGamePlanningTemplate,
  updateImagePreset,
  updateInteractiveTeller,
  updateRuleSystem,
} from '../../api'
import { PRESET_RESOURCE_SCOPE, type PresetResourceKind } from '../../preset-ownership'
import type { ActorStateModule, EventPackageModule, GamePlanningTemplate, ImagePreset, RuleSystemModule, Teller } from '../../types'
import { PresetResourcePane } from './PresetResourcePane'
import { imagePresetDraftIsValid } from './ImagePresetEditor'
import { PresetDirectorySidebar } from './PresetDirectorySidebar'
import { buildPresetDirectorySections, presetDirectoryEntryId } from './preset-directory-sections'
import { applyResourceDirectoryOrder, useResourceDirectoryOrder } from '@/components/resource-directory/use-resource-directory-order'
import { useAutoSave } from '@/hooks/useAutoSave'
import { usePresetDraftSync, usePresetResources } from './use-preset-resources'
import { usePresetSelection } from './use-preset-selection'
import { currentPresetBuiltinOverridden, EMPTY_IMAGE_PRESETS, EMPTY_STORY_DIRECTORS, EMPTY_TELLERS, isPresetConfigResourceKind, makeActorStatePayload, makeEventPackagePayload, makeImagePresetPayload, makeRuleSystemPayload, makeStoryDirectorPayload, makeTellerPayload, newActorStateDraft, newEventPackageDraft, newImagePresetDraft, newRuleSystemDraft, newStoryDirectorDraft, newTellerDraft, presetEditorSubtitle, presetEditorTitle, presetResourceDraftSignature, PRESET_DELETE_COPY, type PresetDeleteTarget } from './presetResources'
import type { ToolNavigationIntent } from '@/components/Chat/tool-navigation'
import { NarrativePresetImportDialog } from './NarrativePresetImportDialog'
import type { NarrativeImportTask } from '../../narrative-preset-import'

interface PresetSettingsPanelProps {
  projectId: string
  tellers?: Teller[]
  storyDirectors?: GamePlanningTemplate[]
  imagePresets?: ImagePreset[]
  onTellersChange?: (tellers: Teller[]) => void
  onStoryDirectorsChange?: (directors: GamePlanningTemplate[]) => void
  onImagePresetsChange?: (presets: ImagePreset[]) => void
  embedded?: boolean
  toolNavigationIntent?: ToolNavigationIntent | null
}

interface AutosaveController {
  cancelPending: () => void
  flushPending: () => Promise<unknown> | null
  saveNow: (mode: 'manual' | 'auto') => Promise<unknown>
  status: AutosaveStatus
}

const actionButtonClassName = 'gap-1.5 border-[var(--preset-line)] bg-[var(--preset-raised)] text-[var(--nova-text-muted)] shadow-none hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'
const iconActionClassName = 'border-[var(--preset-line)] bg-transparent text-[var(--nova-text-muted)] shadow-none hover:border-[var(--nova-danger-border)] hover:bg-[var(--nova-danger-bg)] hover:text-[var(--nova-danger)]'
const PRESET_CONFIG_INVALID_TOAST_ID = 'preset-config-invalid'
const exchangeKinds: Record<PresetResourceKind, ResourceKind> = { teller: 'preset.narrative', event: 'preset.events', rule: 'preset.rules', 'actor-state': 'preset.actor_state', director: 'preset.game_planning', image: 'preset.image' }

export function PresetSettingsPanel({
  projectId,
  tellers: externalTellers = EMPTY_TELLERS,
  storyDirectors: externalStoryDirectors = EMPTY_STORY_DIRECTORS,
  imagePresets: externalImagePresets = EMPTY_IMAGE_PRESETS,
  onTellersChange,
  onStoryDirectorsChange,
  onImagePresetsChange,
  embedded = false,
  toolNavigationIntent,
}: PresetSettingsPanelProps) {
  const { t } = useTranslation()
  const [saving, setSaving] = useState(false)
  const [transitioning, setTransitioning] = useState(false)
  const [agentOpen, setAgentOpen] = useResponsiveAgentOpen()
  const [deletePresetTarget, setDeletePresetTarget] = useState<PresetDeleteTarget | null>(null)
  const [presetConfigValid, setPresetConfigValid] = useState(true)
  const presetConfigValidRef = useRef(true)
  const closeDirectoryRef = useRef<() => void>(() => {})
  const [importOpen, setImportOpen] = useState(false)
  const [importTask, setImportTask] = useState<NarrativeImportTask | null>(null)
  const importedStyleID = useRef('')

  const [presetResourceKind, setPresetResourceKind] = useState<PresetResourceKind>('teller')

  const resources = usePresetResources({
    externalTellers,
    externalStoryDirectors,
    externalImagePresets,
    onTellersChange,
    onStoryDirectorsChange,
    onImagePresetsChange,
  })
  const {
    tellers,
    activeTellerId,
    setActiveTellerId,
    tellerDraft,
    setTellerDraft,
    activeSlotId,
    setActiveSlotId,
    storyDirectors,
    activeStoryDirectorId,
    setActiveStoryDirectorId,
    storyDirectorDraft,
    setStoryDirectorDraft,
    imagePresets,
    activeImagePresetId,
    setActiveImagePresetId,
    imagePresetDraft,
    setImagePresetDraft,
    eventPackages,
    activeEventPackageId,
    setActiveEventPackageId,
    eventPackageDraft,
    setEventPackageDraft,
    ruleSystems,
    activeRuleSystemId,
    setActiveRuleSystemId,
    ruleSystemDraft,
    setRuleSystemDraft,
    actorStates,
    activeActorStateId,
    setActiveActorStateId,
    actorStateDraft,
    setActorStateDraft,
    presetDrafts,
    mergeSavedTeller,
    mergeSavedStoryDirector,
    mergeSavedImagePreset,
    mergeSavedEventPackage,
    mergeSavedRuleSystem,
    mergeSavedActorState,
    refreshTellers,
    refreshStoryDirectors,
    refreshImagePresets,
    refreshEventPackages,
    refreshRuleSystems,
    refreshActorStates,
  } = resources
  const presetDirectoryOrder = useResourceDirectoryOrder('nova.preset-directory-order')

  function reportPresetError(scope: string, fallback: string, error: unknown): void {
    console.warn(scope, error)
    toast.error(withErrorLogID(fallback, error))
  }

  async function runPresetMutation(scope: string, fallback: string, mutation: () => Promise<void>): Promise<void> {
    setSaving(true)
    try {
      await mutation()
    } catch (error) {
      reportPresetError(scope, fallback, error)
    } finally {
      setSaving(false)
    }
  }

  useEffect(() => {
    presetConfigValidRef.current = presetConfigValid
  }, [presetConfigValid])

  useEffect(() => {
    setPresetConfigValid(true)
  }, [activeActorStateId, activeEventPackageId, activeRuleSystemId, activeStoryDirectorId, presetResourceKind])

  const loadPresetLatest = <T extends { id: string; revision?: string }>(load: () => Promise<T[]>) =>
    async (draft: T) => {
      const latest = (await load()).find((item) => item.id === draft.id)
      if (!latest) throw new Error(`Preset ${draft.id} no longer exists`)
      if (!latest.revision) throw new Error(`Preset ${draft.id} has no content revision`)
      return { value: latest, revision: latest.revision }
    }

  const tellerAutosave = useAutoSave<Teller, Partial<Teller>, Teller>({
    draft: tellerDraft,
    scopeKey: PRESET_RESOURCE_SCOPE,
    active: presetResourceKind === 'teller',
    getRevision: (value) => value.revision,
    makePayload: makeTellerPayload,
    baselineFromSaved: (saved) => saved,
    signature: presetResourceDraftSignature,
    save: (id, payload, baseRevision) => updateInteractiveTeller(id, payload, baseRevision),
    rebase: { kind: 'json', resource: 'interactive_teller', scope: PRESET_RESOURCE_SCOPE, loadLatest: loadPresetLatest(getInteractiveTellers) },
    onSaved: mergeSavedTeller,
    onAutoSaveError: (err) => reportPresetError('[teller-editor] Failed to autosave narrative style', t('editor.saveFailed'), err),
    onFlushError: (err) => console.warn('[teller-editor] Failed to autosave narrative style before selection change', err),
  })

  const storyDirectorAutosave = useAutoSave<GamePlanningTemplate, Partial<GamePlanningTemplate>, GamePlanningTemplate>({
    draft: storyDirectorDraft,
    scopeKey: PRESET_RESOURCE_SCOPE,
    active: presetResourceKind === 'director',
    valid: presetConfigValid,
    getRevision: (value) => value.revision,
    makePayload: makeStoryDirectorPayload,
    baselineFromSaved: (saved) => saved,
    signature: presetResourceDraftSignature,
    save: (id, payload, baseRevision) => updateGamePlanningTemplate(id, payload, baseRevision),
    rebase: { kind: 'json', resource: 'game_planning', scope: PRESET_RESOURCE_SCOPE, loadLatest: loadPresetLatest(getGamePlanningTemplates) },
    onSaved: mergeSavedStoryDirector,
    onAutoSaveError: (err) => reportPresetError('[game-planning-editor] Failed to autosave Planning Template', t('editor.saveFailed'), err),
    onFlushError: (err) => console.warn('[game-planning-editor] Failed to autosave Planning Template before selection change', err),
  })

  const imagePresetDraftValid = imagePresetDraftIsValid(imagePresetDraft)

  const imagePresetAutosave = useAutoSave<ImagePreset, Partial<ImagePreset>, ImagePreset>({
    draft: imagePresetDraft,
    scopeKey: PRESET_RESOURCE_SCOPE,
    active: presetResourceKind === 'image',
    valid: imagePresetDraftValid,
    getRevision: (value) => value.revision,
    makePayload: makeImagePresetPayload,
    baselineFromSaved: (saved) => saved,
    signature: presetResourceDraftSignature,
    save: (id, payload, baseRevision) => updateImagePreset(id, payload, baseRevision),
    rebase: { kind: 'json', resource: 'image_preset', scope: PRESET_RESOURCE_SCOPE, loadLatest: loadPresetLatest(getImagePresets) },
    onSaved: mergeSavedImagePreset,
    onAutoSaveError: (err) => reportPresetError('[image-preset-editor] Failed to autosave image preset', t('editor.saveFailed'), err),
    onFlushError: (err) => console.warn('[image-preset-editor] Failed to autosave image preset before selection change', err),
  })

  const eventPackageAutosave = useAutoSave<EventPackageModule, Partial<EventPackageModule>, EventPackageModule>({
    draft: eventPackageDraft,
    scopeKey: PRESET_RESOURCE_SCOPE,
    active: presetResourceKind === 'event',
    valid: presetConfigValid,
    getRevision: (value) => value.revision,
    makePayload: makeEventPackagePayload,
    baselineFromSaved: (saved) => saved,
    signature: presetResourceDraftSignature,
    save: (id, payload, baseRevision) => updateEventPackage(id, payload, baseRevision),
    rebase: { kind: 'json', resource: 'event_package', scope: PRESET_RESOURCE_SCOPE, loadLatest: loadPresetLatest(getEventPackages) },
    onSaved: mergeSavedEventPackage,
    onAutoSaveError: (err) => reportPresetError('[event-package-editor] Failed to autosave event package', t('editor.saveFailed'), err),
    onFlushError: (err) => console.warn('[event-package-editor] Failed to autosave event package before selection change', err),
  })

  const ruleSystemAutosave = useAutoSave<RuleSystemModule, Partial<RuleSystemModule>, RuleSystemModule>({
    draft: ruleSystemDraft,
    scopeKey: PRESET_RESOURCE_SCOPE,
    active: presetResourceKind === 'rule',
    valid: presetConfigValid,
    getRevision: (value) => value.revision,
    makePayload: makeRuleSystemPayload,
    baselineFromSaved: (saved) => saved,
    signature: presetResourceDraftSignature,
    save: (id, payload, baseRevision) => updateRuleSystem(id, payload, baseRevision),
    rebase: { kind: 'json', resource: 'rule_system', scope: PRESET_RESOURCE_SCOPE, loadLatest: loadPresetLatest(getRuleSystems) },
    onSaved: mergeSavedRuleSystem,
    onAutoSaveError: (err) => reportPresetError('[rule-system-editor] Failed to autosave TRPG rules', t('editor.saveFailed'), err),
    onFlushError: (err) => console.warn('[rule-system-editor] Failed to autosave TRPG rules before selection change', err),
  })

  const actorStateAutosave = useAutoSave<ActorStateModule, Partial<ActorStateModule>, ActorStateModule>({
    draft: actorStateDraft,
    scopeKey: PRESET_RESOURCE_SCOPE,
    active: presetResourceKind === 'actor-state',
    valid: presetConfigValid,
    getRevision: (value) => value.revision,
    makePayload: makeActorStatePayload,
    baselineFromSaved: (saved) => saved,
    signature: presetResourceDraftSignature,
    save: (id, payload, baseRevision) => updateActorState(id, payload, baseRevision),
    rebase: { kind: 'json', resource: 'actor_state', scope: PRESET_RESOURCE_SCOPE, loadLatest: loadPresetLatest(getActorStates) },
    onSaved: mergeSavedActorState,
    onAutoSaveError: (err) => reportPresetError('[actor-state-editor] Failed to autosave actor state system', t('editor.saveFailed'), err),
    onFlushError: (err) => console.warn('[actor-state-editor] Failed to autosave actor state system before selection change', err),
  })

  usePresetDraftSync(resources, {
    teller: tellerAutosave,
    director: storyDirectorAutosave,
    image: imagePresetAutosave,
    event: eventPackageAutosave,
    rule: ruleSystemAutosave,
    'actor-state': actorStateAutosave,
  })

  const autosaveForKind = (kind: PresetResourceKind): AutosaveController => {
    if (kind === 'director') return storyDirectorAutosave
    if (kind === 'image') return imagePresetAutosave
    if (kind === 'event') return eventPackageAutosave
    if (kind === 'rule') return ruleSystemAutosave
    if (kind === 'actor-state') return actorStateAutosave
    return tellerAutosave
  }

  const showInvalidPresetConfigNotice = () => {
    const canRestoreBuiltin = currentPresetBuiltinOverridden(presetResourceKind, presetDrafts)
    console.warn('[preset-settings] Invalid JSON blocked saving or switching presets', {
      kind: presetResourceKind,
      builtinOverride: canRestoreBuiltin,
    })
    toast.error(t('settingPanel.presetConfig.invalidTitle'), {
      id: PRESET_CONFIG_INVALID_TOAST_ID,
      description: t(canRestoreBuiltin
        ? 'settingPanel.presetConfig.invalidBuiltinDescription'
        : 'settingPanel.presetConfig.invalidDescription'),
      action: canRestoreBuiltin
        ? {
            label: t('settingPanel.restoreBuiltin'),
            onClick: () => void handleRestoreBuiltinPreset(),
          }
        : undefined,
    })
  }

  const presetDraftNeedsFix = () => presetResourceKind === 'image'
    ? !imagePresetDraftValid
    : isPresetConfigResourceKind(presetResourceKind) && !presetConfigValidRef.current

  const showInvalidPresetDraftNotice = () => {
    if (presetResourceKind !== 'image') {
      showInvalidPresetConfigNotice()
      return
    }
    toast.error(t('settingPanel.imagePreset.invalidTitle'), {
      id: PRESET_CONFIG_INVALID_TOAST_ID,
      description: t('settingPanel.imagePreset.invalidDescription'),
    })
  }

  const canLeavePresetResource = () => {
    if (presetDraftNeedsFix()) {
      showInvalidPresetDraftNotice()
      return false
    }
    return true
  }

  async function flushPresetResourceAutoSave() {
    if (!canLeavePresetResource()) return false
    const controller = autosaveForKind(presetResourceKind)
    const pendingSave = controller.flushPending()
    const save = pendingSave ?? (controller.status === 'error' ? controller.saveNow('manual') : null)
    if (!save) return true
    setTransitioning(true)
    try {
      await save
      return true
    } catch (err) {
      reportPresetError('[preset-settings] Save before resource switch failed; preserving the current editor', t('editor.saveFailed'), err)
      return false
    } finally {
      setTransitioning(false)
    }
  }

  const currentActivePresetId = (kind: PresetResourceKind) => {
    if (kind === 'director') return activeStoryDirectorId
    if (kind === 'image') return activeImagePresetId
    if (kind === 'event') return activeEventPackageId
    if (kind === 'rule') return activeRuleSystemId
    if (kind === 'actor-state') return activeActorStateId
    return activeTellerId
  }

  const setActivePresetId = (kind: Exclude<PresetResourceKind, 'teller'>, id: string) => {
    if (kind === 'director') setActiveStoryDirectorId(id)
    if (kind === 'image') setActiveImagePresetId(id)
    if (kind === 'event') setActiveEventPackageId(id)
    if (kind === 'rule') setActiveRuleSystemId(id)
    if (kind === 'actor-state') setActiveActorStateId(id)
  }

  const presetItemsForKind = (kind: PresetResourceKind): { id: string }[] => {
    if (kind === 'director') return storyDirectors
    if (kind === 'image') return imagePresets
    if (kind === 'event') return eventPackages
    if (kind === 'rule') return ruleSystems
    if (kind === 'actor-state') return actorStates
    return tellers
  }

  const { handleSelectTeller, selectPresetResource, handleSelectDirectoryEntry } = usePresetSelection({
    presetResourceKind,
    setPresetResourceKind,
    activeTellerId,
    setActiveTellerId,
    currentActivePresetId,
    setActivePresetId,
    flushPresetResourceAutoSave,
    closeDirectory: () => closeDirectoryRef.current(),
  })
  const toolNavigationNonceRef = useRef(0)
  useEffect(() => {
    const id = importedStyleID.current
    const imported = tellers.find(item => item.id === id)
    if (!id || !imported || imported.invalid) return
    // Both import paths refresh the persisted catalog before opening the result,
    // preserving any current editor's pending save.
    importedStyleID.current = ''
    void handleSelectTeller(id)
    setAgentOpen(false)
    toast.success(t('narrativeStyle.import.saved', { name: imported.name }))
  }, [tellers])

  function startNarrativeImport(task: NarrativeImportTask) {
    importedStyleID.current = task.id
    setImportTask(task)
    setImportOpen(false)
    setAgentOpen(true)
    console.info('[narrative-preset-import] Starting configuration task', { id: task.id })
  }

  useEffect(() => {
    const intent = toolNavigationIntent
    if (!intent || intent.nonce === toolNavigationNonceRef.current || intent.target.kind !== 'config_resource') return
    const kind = presetKindForConfigResource(intent.target.resource)
    if (!kind) return
    const items = presetItemsForKind(kind)
    const requestedID = intent.target.resource === 'style_reference' ? '' : intent.target.id || ''
    const id = requestedID || items[0]?.id || ''
    if (!id) {
      setPresetResourceKind(kind)
      toolNavigationNonceRef.current = intent.nonce
      return
    }
    if (!items.some((item) => item.id === id)) return
    toolNavigationNonceRef.current = intent.nonce
    if (kind === 'teller') void handleSelectTeller(id)
    else void selectPresetResource(kind, id)
  }, [actorStates, eventPackages, imagePresets, ruleSystems, storyDirectors, tellers, toolNavigationIntent?.nonce])

  const handleCreateTeller = async () => {
    if (!(await flushPresetResourceAutoSave())) return
    await runPresetMutation('[preset-settings] Failed to create narrative style', t('settingPanel.presetCreateFailed'), async () => {
      const teller = await createInteractiveTeller(newTellerDraft(t))
      setPresetResourceKind('teller')
      await refreshTellers(teller.id)
      closeDirectoryRef.current()
    })
  }

  const handleCreateStoryDirector = async () => {
    if (!(await flushPresetResourceAutoSave())) return
    await runPresetMutation('[preset-settings] Failed to create Planning Template', t('settingPanel.presetCreateFailed'), async () => {
      const director = await createGamePlanningTemplate(newStoryDirectorDraft(t))
      setPresetResourceKind('director')
      await refreshStoryDirectors(director.id)
      closeDirectoryRef.current()
    })
  }

  const handleCreateEventPackage = async () => {
    if (!(await flushPresetResourceAutoSave())) return
    await runPresetMutation('[preset-settings] Failed to create event package', t('settingPanel.presetCreateFailed'), async () => {
      const item = await createEventPackage(newEventPackageDraft(t))
      setPresetResourceKind('event')
      await refreshEventPackages(item.id)
      closeDirectoryRef.current()
    })
  }

  const handleCreateRuleSystem = async () => {
    if (!(await flushPresetResourceAutoSave())) return
    await runPresetMutation('[preset-settings] Failed to create TRPG checks', t('settingPanel.presetCreateFailed'), async () => {
      const item = await createRuleSystem(newRuleSystemDraft(t))
      setPresetResourceKind('rule')
      await refreshRuleSystems(item.id)
      closeDirectoryRef.current()
    })
  }

  const handleCreateActorState = async () => {
    if (!(await flushPresetResourceAutoSave())) return
    await runPresetMutation('[preset-settings] Failed to create State System', t('settingPanel.presetCreateFailed'), async () => {
      const item = await createActorState(newActorStateDraft(t))
      setPresetResourceKind('actor-state')
      await refreshActorStates(item.id)
      closeDirectoryRef.current()
    })
  }

  const handleCreateImagePreset = async () => {
    if (!(await flushPresetResourceAutoSave())) return
    await runPresetMutation('[preset-settings] Failed to create image preset', t('settingPanel.presetCreateFailed'), async () => {
      const preset = await createImagePreset(newImagePresetDraft(t))
      setPresetResourceKind('image')
      await refreshImagePresets(preset.id)
      closeDirectoryRef.current()
    })
  }

  const createPresetResource = (kind: PresetResourceKind) => {
    if (kind === 'director') return handleCreateStoryDirector()
    if (kind === 'image') return handleCreateImagePreset()
    if (kind === 'event') return handleCreateEventPackage()
    if (kind === 'rule') return handleCreateRuleSystem()
    if (kind === 'actor-state') return handleCreateActorState()
    return handleCreateTeller()
  }

  const requestDeletePreset = (kind: PresetResourceKind, target: { id: string; name: string; custom?: boolean } | null) => {
    if (!target?.custom) return
    setDeletePresetTarget({
      kind,
      id: target.id,
      name: target.name,
      ...PRESET_DELETE_COPY[kind],
    })
  }

  const handleDelete = () => {
    const target = currentPresetDraft()
    requestDeletePreset(presetResourceKind, target)
  }

  const confirmDeletePresetTarget = async () => {
    const target = deletePresetTarget
    if (!target) return
    await runPresetMutation('[preset-settings] Failed to delete preset', t('settingPanel.presetDeleteFailed'), async () => {
      autosaveForKind(target.kind).cancelPending()
      if (target.kind === 'image') {
        await deleteImagePreset(target.id)
        await refreshImagePresets()
      } else if (target.kind === 'event') {
        await deleteEventPackage(target.id)
        await refreshEventPackages()
      } else if (target.kind === 'rule') {
        await deleteRuleSystem(target.id)
        await refreshRuleSystems()
      } else if (target.kind === 'actor-state') {
        await deleteActorState(target.id)
        await refreshActorStates()
      } else if (target.kind === 'director') {
        await deleteGamePlanningTemplate(target.id)
        await refreshStoryDirectors()
      } else {
        await deleteInteractiveTeller(target.id)
        await refreshTellers()
      }
      setDeletePresetTarget(null)
    })
  }

  async function handleRestoreBuiltinPreset() {
    if (!currentPresetBuiltinOverridden(presetResourceKind, presetDrafts)) return
    await runPresetMutation('[preset-settings] Failed to restore built-in preset', t('settingPanel.restoreBuiltinFailed'), async () => {
      autosaveForKind(presetResourceKind).cancelPending()
      if (presetResourceKind === 'image' && imagePresetDraft) {
        await deleteImagePreset(imagePresetDraft.id)
        await refreshImagePresets(imagePresetDraft.id)
      } else if (presetResourceKind === 'event' && eventPackageDraft) {
        await deleteEventPackage(eventPackageDraft.id)
        await refreshEventPackages(eventPackageDraft.id)
      } else if (presetResourceKind === 'rule' && ruleSystemDraft) {
        await deleteRuleSystem(ruleSystemDraft.id)
        await refreshRuleSystems(ruleSystemDraft.id)
      } else if (presetResourceKind === 'actor-state' && actorStateDraft) {
        await deleteActorState(actorStateDraft.id)
        await refreshActorStates(actorStateDraft.id)
      } else if (presetResourceKind === 'director' && storyDirectorDraft) {
        await deleteGamePlanningTemplate(storyDirectorDraft.id)
        await refreshStoryDirectors(storyDirectorDraft.id)
      } else if (tellerDraft) {
        await deleteInteractiveTeller(tellerDraft.id)
        await refreshTellers(tellerDraft.id)
      }
      toast.dismiss(PRESET_CONFIG_INVALID_TOAST_ID)
      toast.success(t('settingPanel.restoreBuiltinDone'))
    })
  }

  const flushActivePresetAutosave = async () => {
    if (presetDraftNeedsFix()) {
      showInvalidPresetDraftNotice()
      return
    }
    await runPresetMutation('[preset-settings] Failed to save preset', t('editor.saveFailed'), async () => {
      await autosaveForKind(presetResourceKind).saveNow('manual')
    })
  }

  const currentPresetDraft = () => {
    if (presetResourceKind === 'director') return storyDirectorDraft
    if (presetResourceKind === 'image') return imagePresetDraft
    if (presetResourceKind === 'event') return eventPackageDraft
    if (presetResourceKind === 'rule') return ruleSystemDraft
    if (presetResourceKind === 'actor-state') return actorStateDraft
    return tellerDraft
  }

  const activeDraft = currentPresetDraft()
  const activeAutosave = autosaveForKind(presetResourceKind)
  const busy = saving || transitioning
  const canRestoreBuiltinPreset = currentPresetBuiltinOverridden(presetResourceKind, presetDrafts)
  const titleIcon = presetResourceIcon(presetResourceKind)
  const title = presetEditorTitle(presetResourceKind, presetDrafts, t)
  const subtitle = presetEditorSubtitle(presetResourceKind, presetDrafts, t)

  const presetDirectorySections = applyResourceDirectoryOrder(buildPresetDirectorySections({
    lists: { tellers, storyDirectors, imagePresets, eventPackages, ruleSystems, actorStates },
    onCreateKind: (kind) => void createPresetResource(kind),
    t,
  }), presetDirectoryOrder.order)

  const directoryItemIdsForKind = (kind: PresetResourceKind) => {
    if (kind === 'director') return storyDirectors.map((item) => presetDirectoryEntryId(kind, item.id))
    if (kind === 'image') return imagePresets.map((item) => presetDirectoryEntryId(kind, item.id))
    if (kind === 'event') return eventPackages.map((item) => presetDirectoryEntryId(kind, item.id))
    if (kind === 'rule') return ruleSystems.map((item) => presetDirectoryEntryId(kind, item.id))
    if (kind === 'actor-state') return actorStates.map((item) => presetDirectoryEntryId(kind, item.id))
    return tellers.map((item) => presetDirectoryEntryId(kind, item.id))
  }

  const activeDirectoryId = presetDirectoryEntryId(presetResourceKind, currentActivePresetId(presetResourceKind))

  const directoryPanel = (
    <PresetDirectorySidebar
      sections={presetDirectorySections}
      activeId={activeDirectoryId}
      activeSectionId={presetResourceKind}
      saving={busy}
      onImportNarrativeStyle={() => { void (async () => { if (await flushPresetResourceAutoSave()) setImportOpen(true) })() }}
      onSelect={handleSelectDirectoryEntry}
      onReorderItems={(sectionId, orderedItemIds) => {
        const kind = sectionId as PresetResourceKind
        presetDirectoryOrder.reorderItems(kind, orderedItemIds, directoryItemIdsForKind(kind))
      }}
    />
  )

  return (
    <section className="preset-workspace h-full min-h-0 text-[var(--nova-text)]">
      <ResourceWorkspace
        title={t('settingPanel.mode.teller')}
        embedded={embedded}
        secondaryView={{ label: t('workbench.mobile.agent'), available: true, open: agentOpen, onOpenChange: setAgentOpen }}
        left={{
          id: 'setting-directory',
          title: t('settingPanel.mode.teller'),
          side: 'left',
          icon: <SlidersHorizontal className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" />,
          content: directoryPanel,
          desktopClassName: 'min-h-0 border-r border-[var(--preset-line)]',
          mobileClassName: embedded ? 'w-[min(86vw,320px)]' : 'w-[min(90vw,360px)]',
        }}
        right={agentOpen ? {
          id: 'preset-config-manager',
          title: t('settingPanel.tellerAgent.title'),
          side: 'right',
          icon: <Bot className="h-3.5 w-3.5" />,
          content: (
            <ConfigManagerChat
              projectId={projectId}
              origin="teller"
              resourceId={presetResourceKind}
              initialInstruction={importTask?.instruction}
              initialInstructionKey={importTask?.id}
              initialInstructionDisplayMessage={importTask?.displayMessage}
              onInitialInstructionAccepted={() => setImportTask(null)}
              context={{
                active_resource_kind: presetResourceKind,
                active_resource_id: currentActivePresetId(presetResourceKind),
                teller_count: String(tellers.length),
                event_package_count: String(eventPackages.length),
                rule_system_count: String(ruleSystems.length),
                actor_state_count: String(actorStates.length),
                game_planning_count: String(storyDirectors.length),
                image_preset_count: String(imagePresets.length),
              }}
              onMutated={() => {
                void refreshTellers()
                void refreshEventPackages()
                void refreshRuleSystems()
                void refreshActorStates()
                void refreshStoryDirectors()
                void refreshImagePresets()
              }}
            />
          ),
          desktopClassName: 'min-h-0 border-l border-[var(--preset-line)]',
          mobileClassName: 'w-[min(92vw,420px)]',
        } : undefined}
        className="h-full"
        mainClassName="min-h-0 min-w-0"
        leftResize={{
          layoutKey: embedded ? 'nova-embedded-preset-directory-layout' : 'nova-preset-directory-layout',
          label: t('layout.resize.sidebar'),
          defaultSize: embedded ? '224px' : '280px',
          minSize: embedded ? '180px' : '220px',
          maxSize: '42%',
        }}
        rightResize={{
          layoutKey: embedded ? 'nova-embedded-preset-config-manager-layout' : 'nova-preset-config-manager-layout',
          label: t('layout.resize.right'),
          defaultSize: '420px',
          minSize: '300px',
          maxSize: '65%',
          mainMinSize: '240px',
        }}
        collapseAt={embedded ? 760 : 820}
      >
        {({ closePane }) => {
          closeDirectoryRef.current = () => { closeMobilePanes(); closePane() }
          return (
          <main className="preset-workspace-main flex h-full min-h-0 min-w-0 flex-1 flex-col">
            <FeaturePageShell
              icon={titleIcon}
              title={title}
              subtitle={subtitle}
              onSaveShortcut={flushActivePresetAutosave}
              actions={(
                <>
                  <ResourceExchangeActions projectID={projectId} resources={currentActivePresetId(presetResourceKind) ? [{ kind: exchangeKinds[presetResourceKind], scope: 'global', id: currentActivePresetId(presetResourceKind) }] : undefined} beforeOpen={flushPresetResourceAutoSave} onImported={async () => { await Promise.all([refreshTellers(), refreshEventPackages(), refreshRuleSystems(), refreshActorStates(), refreshStoryDirectors(), refreshImagePresets()]) }} />
                  {activeDraft ? (
                    <AutosaveStatusIndicator
                      status={activeAutosave.status}
                      onRetry={flushActivePresetAutosave}
                    />
                  ) : null}
                  {canRestoreBuiltinPreset && (
                    <Button className={actionButtonClassName} variant="outline" size="sm" disabled={busy} onClick={() => void handleRestoreBuiltinPreset()} aria-label={t('settingPanel.restoreBuiltin')}>
                      <RotateCcw data-icon="inline-start" />
                      <span className="preset-action-label">{t('settingPanel.restoreBuiltin')}</span>
                    </Button>
                  )}
                  {activeDraft?.custom ? (
                    <Button className={iconActionClassName} variant="outline" size="icon" disabled={busy} onClick={handleDelete} aria-label={t(PRESET_DELETE_COPY[presetResourceKind].titleKey)}>
                      <Trash2 data-icon="inline-start" />
                    </Button>
                  ) : null}
                  <ConfigManagerToggle
                    open={agentOpen}
                    label={t('settingPanel.tellerAgent.title')}
                    onToggle={() => setAgentOpen((open) => !open)}
                  />
                </>
              )}
              className="text-[var(--nova-text)]"
              topbarClassName="preset-workspace-toolbar"
            >
              <PresetResourcePane
                kind={presetResourceKind}
                projectId={projectId}
                ruleSystems={ruleSystems}
                actorStates={actorStates}
                tellerDraft={tellerDraft}
                setTellerDraft={setTellerDraft}
                activeSlotId={activeSlotId}
                setActiveSlotId={setActiveSlotId}
                storyDirectorDraft={storyDirectorDraft}
                setStoryDirectorDraft={setStoryDirectorDraft}
                imagePresetDraft={imagePresetDraft}
                setImagePresetDraft={setImagePresetDraft}
                eventPackageDraft={eventPackageDraft}
                setEventPackageDraft={setEventPackageDraft}
                ruleSystemDraft={ruleSystemDraft}
                setRuleSystemDraft={setRuleSystemDraft}
                actorStateDraft={actorStateDraft}
                setActorStateDraft={setActorStateDraft}
                onOpenActorState={(id) => selectPresetResource('actor-state', id)}
                onOpenRuleSystem={(id) => selectPresetResource('rule', id)}
                onSave={flushActivePresetAutosave}
                  onValidityChange={setPresetConfigValid}
              />
            </FeaturePageShell>
          </main>
          )
        }}
      </ResourceWorkspace>
      {importOpen && <NarrativePresetImportDialog onClose={() => setImportOpen(false)} onConvert={startNarrativeImport} onImported={id => {
        importedStyleID.current = id
        setImportOpen(false)
        void refreshTellers().catch(error => reportPresetError('[narrative-preset-import] Failed to refresh saved style', t('narrativeStyle.import.error.refreshFailed'), error))
      }} />}
      <ConfirmDialog
        open={Boolean(deletePresetTarget)}
        onOpenChange={(open) => {
          if (!open && !saving) setDeletePresetTarget(null)
        }}
        title={deletePresetTarget ? t(deletePresetTarget.titleKey) : t('common.delete')}
        description={deletePresetTarget ? t(deletePresetTarget.descriptionKey, { name: deletePresetTarget.name }) : ''}
        confirmLabel={t('common.delete')}
        tone="danger"
        onConfirm={confirmDeletePresetTarget}
      />
    </section>
  )
}

function presetKindForConfigResource(resource: string): PresetResourceKind | null {
  switch (resource) {
    case 'style_reference':
    case 'narrative_style':
      return 'teller'
    case 'game_planning':
      return 'director'
    case 'event_package':
      return 'event'
    case 'rule_system':
      return 'rule'
    case 'state_system':
      return 'actor-state'
    case 'image_preset':
      return 'image'
    default:
      return null
  }
}

function presetResourceIcon(kind: PresetResourceKind) {
  if (kind === 'director') return Compass
  if (kind === 'image') return Sparkles
  if (kind === 'event') return ScrollText
  if (kind === 'rule') return Dice5
  if (kind === 'actor-state') return Database
  return SlidersHorizontal
}
