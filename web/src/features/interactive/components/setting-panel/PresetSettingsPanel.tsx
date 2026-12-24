import { useEffect, useRef, useState } from 'react'
import { Bot, Dice5, Loader2, RotateCcw, SlidersHorizontal, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { ConfigManagerChat } from '@/components/Chat/ConfigManagerChat'
import { ConfigManagerToggle } from '@/components/Chat/ConfigManagerToggle'
import type { ToolNavigationIntent } from '@/components/Chat/tool-navigation'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { AutosaveStatusIndicator } from '@/components/forms/autosave-status'
import { FeaturePageShell } from '@/components/layout/feature-page-shell'
import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import { ResourceWorkspace, useResponsiveAgentOpen } from '@/components/layout/resource-workspace'
import { applyResourceDirectoryOrder, useResourceDirectoryOrder } from '@/components/resource-directory/use-resource-directory-order'
import { Accordion, AccordionContent, AccordionItem, AccordionTrigger } from '@/components/ui/accordion'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Empty, EmptyDescription } from '@/components/ui/empty'
import { Field, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { ResourceExchangeActions } from '@/features/market/ResourceExchangeActions'
import { withErrorLogID } from '@/lib/api-client'
import { readTextFile } from '@/lib/text-file'
import { toast } from '@/lib/toast'
import { createInteractiveTeller } from '../../api'
import { buildNarrativeImportInstruction, directNarrativeSlots, NarrativeImportError, NARRATIVE_PRESET_FILE_LIMIT, orderedImportPrompts, parseNarrativePreset, type NarrativeImportTask, type NarrativePreset } from '../../narrative-preset-import'
import type { PresetResourceKind } from '../../preset-ownership'
import type { GamePlanningTemplate, ImagePreset, PresetResourceBase, Teller } from '../../types'
import { GamePlanningEditor } from '../game-planning/GamePlanningEditor'
import { ActorStateExplorer } from '../preset-config/actor-state-explorer/ActorStateExplorer'
import { PresetConfigSectionEditor, PresetEmptyState, PresetModuleEditorShell } from '../preset-config/PresetEditorChrome'
import { EventPackageVisualEditor, normalizeTRPGSystem, TRPGSystemVisualEditor } from '../preset-config/TRPGSystemVisualEditor'
import { TellerEditor } from '../SettingPanelTellerEditor'
import { ImagePresetEditor, imagePresetDraftIsValid } from './ImagePresetEditor'
import { buildPresetDirectorySections, parsePresetDirectoryEntryId, presetDirectoryEntryId, PresetDirectorySidebar } from './PresetDirectorySidebar'
import { EMPTY_IMAGE_PRESETS, EMPTY_STORY_DIRECTORS, EMPTY_TELLERS, PRESET_META, presetEditorHeader, presetKindForConfigResource, usePresetCollection, type PresetCollectionController } from './presetResources'

const actionBtnCls = 'gap-1.5 border-[var(--preset-line)] bg-[var(--preset-raised)] text-[var(--nova-text-muted)] shadow-none hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'
const iconBtnCls = 'border-[var(--preset-line)] bg-transparent text-[var(--nova-text-muted)] shadow-none hover:border-[var(--nova-danger-border)] hover:bg-[var(--nova-danger-bg)] hover:text-[var(--nova-danger)]'
const INVALID_TOAST_ID = 'preset-config-invalid'

export function PresetSettingsPanel({
  projectId, tellers: externalTellers = EMPTY_TELLERS, storyDirectors: externalStoryDirectors = EMPTY_STORY_DIRECTORS,
  imagePresets: externalImagePresets = EMPTY_IMAGE_PRESETS, onTellersChange, onStoryDirectorsChange, onImagePresetsChange,
  embedded = false, toolNavigationIntent,
}: {
  projectId: string; tellers?: Teller[]; storyDirectors?: GamePlanningTemplate[]; imagePresets?: ImagePreset[]
  onTellersChange?: (tellers: Teller[]) => void; onStoryDirectorsChange?: (directors: GamePlanningTemplate[]) => void
  onImagePresetsChange?: (presets: ImagePreset[]) => void; embedded?: boolean; toolNavigationIntent?: ToolNavigationIntent | null
}) {
  const { t } = useTranslation()
  const [saving, setSaving] = useState(false), [transitioning, setTransitioning] = useState(false)
  const [agentOpen, setAgentOpen] = useResponsiveAgentOpen()
  const [deleteTarget, setDeleteTarget] = useState<{ kind: PresetResourceKind; id: string; name: string } | null>(null)
  const [presetConfigValid, setPresetConfigValid] = useState(true)
  const presetConfigValidRef = useRef(true); presetConfigValidRef.current = presetConfigValid
  const closeDirectoryRef = useRef<() => void>(() => {})
  const [importOpen, setImportOpen] = useState(false), [importTask, setImportTask] = useState<NarrativeImportTask | null>(null)
  const importedStyleID = useRef(''), toolNavNonceRef = useRef(0)
  const [activeSlotId, setActiveSlotId] = useState(''), [kind, setKind] = useState<PresetResourceKind>('teller')
  const presetDirectoryOrder = useResourceDirectoryOrder('nova.preset-directory-order')

  const reportError = (scope: string, fallback: string, error: unknown) => { console.warn(scope, error); toast.error(withErrorLogID(fallback, error)) }
  const runMutation = async (scope: string, fallback: string, mutation: () => Promise<void>) => {
    setSaving(true)
    try { await mutation() } catch (error) { reportError(scope, fallback, error) } finally { setSaving(false) }
  }
  const onAutoSaveError = (scope: string, err: unknown) => reportError(`${scope} Failed to autosave`, t('editor.saveFailed'), err)

  const tellerCol = usePresetCollection('teller', { active: kind === 'teller', t, externalItems: externalTellers, onItemsChange: onTellersChange, onAutoSaveError })
  const directorCol = usePresetCollection('director', { active: kind === 'director', t, valid: presetConfigValid, externalItems: externalStoryDirectors, onItemsChange: onStoryDirectorsChange, onAutoSaveError })
  const imageCol = usePresetCollection('image', { active: kind === 'image', t, isValid: imagePresetDraftIsValid, externalItems: externalImagePresets, onItemsChange: onImagePresetsChange, onAutoSaveError })
  const eventCol = usePresetCollection('event', { active: kind === 'event', t, valid: presetConfigValid, onAutoSaveError })
  const ruleCol = usePresetCollection('rule', { active: kind === 'rule', t, valid: presetConfigValid, onAutoSaveError })
  const actorStateCol = usePresetCollection('actor-state', { active: kind === 'actor-state', t, valid: presetConfigValid, onAutoSaveError })

  const collections: Record<PresetResourceKind, Omit<PresetCollectionController<PresetResourceBase>, 'setDraft'>> = {
    teller: tellerCol, director: directorCol, image: imageCol, event: eventCol, rule: ruleCol, 'actor-state': actorStateCol,
  }
  const activeCol = collections[kind], activeMeta = PRESET_META[kind]

  useEffect(() => setPresetConfigValid(true), [actorStateCol.activeId, eventCol.activeId, ruleCol.activeId, directorCol.activeId, kind])
  useEffect(() => setActiveSlotId((cur) => (cur && tellerCol.draft?.slots?.some((s) => s.id === cur) ? cur : tellerCol.draft?.slots?.[0]?.id || '')), [tellerCol.draft])

  const draftNeedsFix = () => (kind === 'image' ? !imagePresetDraftIsValid(imageCol.draft) : activeMeta.isConfigResource && !presetConfigValidRef.current)
  const showInvalidNotice = () => {
    if (kind === 'image') { toast.error(t('settingPanel.imagePreset.invalidTitle'), { id: INVALID_TOAST_ID, description: t('settingPanel.imagePreset.invalidDescription') }); return }
    const canRestore = Boolean(activeCol.draft?.builtin_overridden)
    console.warn('[preset-settings] Invalid JSON blocked saving or switching presets', { kind, builtinOverride: canRestore })
    toast.error(t('settingPanel.presetConfig.invalidTitle'), {
      id: INVALID_TOAST_ID, description: t(canRestore ? 'settingPanel.presetConfig.invalidBuiltinDescription' : 'settingPanel.presetConfig.invalidDescription'),
      action: canRestore ? { label: t('settingPanel.restoreBuiltin'), onClick: () => void handleRestoreBuiltin() } : undefined,
    })
  }

  async function flushAutoSave() {
    if (draftNeedsFix()) { showInvalidNotice(); return false }
    const save = activeCol.autosave.flushPending() ?? (activeCol.autosave.status === 'error' ? activeCol.autosave.saveNow('manual') : null)
    if (!save) return true
    setTransitioning(true)
    try { await save; return true }
    catch (err) { reportError('[preset-settings] Save before resource switch failed; preserving the current editor', t('editor.saveFailed'), err); return false }
    finally { setTransitioning(false) }
  }

  const selectResource = async (targetKind: PresetResourceKind, id: string) => {
    if (kind === targetKind && collections[targetKind].activeId === id) { closeDirectoryRef.current(); return }
    if (!(await flushAutoSave())) return
    setKind(targetKind); collections[targetKind].setActiveId(id); closeDirectoryRef.current()
  }
  const refreshAll = () => Promise.all(Object.values(collections).map((c) => c.refresh()))

  useEffect(() => {
    const id = importedStyleID.current, imported = tellerCol.items.find((i) => i.id === id)
    if (!id || !imported || imported.invalid) return
    importedStyleID.current = ''; void selectResource('teller', id); setAgentOpen(false)
    toast.success(t('narrativeStyle.import.saved', { name: imported.name }))
  }, [tellerCol.items])

  useEffect(() => {
    const intent = toolNavigationIntent
    if (!intent || intent.nonce === toolNavNonceRef.current || intent.target.kind !== 'config_resource') return
    const targetKind = presetKindForConfigResource(intent.target.resource)
    if (!targetKind) return
    const items = collections[targetKind].items
    const id = (intent.target.resource === 'style_reference' ? '' : intent.target.id || '') || items[0]?.id || ''
    if (!id) { setKind(targetKind); toolNavNonceRef.current = intent.nonce; return }
    if (!items.some((i) => i.id === id)) return
    toolNavNonceRef.current = intent.nonce; void selectResource(targetKind, id)
  }, [actorStateCol.items, eventCol.items, imageCol.items, ruleCol.items, directorCol.items, tellerCol.items, toolNavigationIntent?.nonce])

  const handleCreate = async (targetKind: PresetResourceKind) => {
    if (!(await flushAutoSave())) return
    await runMutation(`[preset-settings] Failed to create ${targetKind}`, t('settingPanel.presetCreateFailed'), async () => {
      const created = await collections[targetKind].create()
      setKind(targetKind); await collections[targetKind].refresh(created.id); closeDirectoryRef.current()
    })
  }
  async function handleRestoreBuiltin() {
    if (!activeCol.draft?.builtin_overridden) return
    const id = activeCol.draft.id
    await runMutation('[preset-settings] Failed to restore built-in preset', t('settingPanel.restoreBuiltinFailed'), async () => {
      activeCol.autosave.cancelPending(); await activeCol.remove(id); await activeCol.refresh(id)
      toast.dismiss(INVALID_TOAST_ID); toast.success(t('settingPanel.restoreBuiltinDone'))
    })
  }
  const saveNow = async () => {
    if (draftNeedsFix()) { showInvalidNotice(); return }
    await runMutation('[preset-settings] Failed to save preset', t('editor.saveFailed'), async () => { await activeCol.autosave.saveNow('manual') })
  }

  const busy = saving || transitioning
  const { title, subtitle } = presetEditorHeader(kind, activeCol.draft, t)
  const presetDirectorySections = applyResourceDirectoryOrder(buildPresetDirectorySections({
    lists: { tellers: tellerCol.items, storyDirectors: directorCol.items, imagePresets: imageCol.items, eventPackages: eventCol.items, ruleSystems: ruleCol.items, actorStates: actorStateCol.items },
    onCreateKind: (k) => void handleCreate(k), t,
  }), presetDirectoryOrder.order)

  const renderEditor = () => {
    if (kind === 'teller') return <TellerEditor projectId={projectId} draft={tellerCol.draft} setDraft={tellerCol.setDraft} activeSlotId={activeSlotId} setActiveSlotId={setActiveSlotId} onSave={saveNow} />
    if (kind === 'image') return <ImagePresetEditor draft={imageCol.draft} setDraft={imageCol.setDraft} onSave={saveNow} />
    if (kind === 'director') return <GamePlanningEditor draft={directorCol.draft} setDraft={directorCol.setDraft} onValidityChange={setPresetConfigValid} />
    if (kind === 'event') {
      const draft = eventCol.draft
      if (!draft) return <PresetEmptyState title={t('settingPanel.editor.noEventPackageSelected')} description={t('settingPanel.editor.noEventPackageSelectedDesc')} />
      return (
        <PresetModuleEditorShell draft={draft} setDraft={eventCol.setDraft}>
          <PresetConfigSectionEditor sectionId="event-package.events" resetKey={`${draft.id}:events`} title={t('settingPanel.presetConfig.eventCards')} description={t('settingPanel.editor.eventPackageEventsDesc')} value={draft} summary={t('settingPanel.eventPackage.summaryCount', { count: draft.events?.length || 0 })} onChange={eventCol.setDraft} onSave={saveNow} onValidityChange={setPresetConfigValid}>
            {(props) => <EventPackageVisualEditor {...props} />}
          </PresetConfigSectionEditor>
        </PresetModuleEditorShell>
      )
    }
    if (kind === 'rule') {
      const draft = ruleCol.draft
      if (!draft) return <PresetEmptyState title={t('settingPanel.editor.noRuleSystemSelected')} description={t('settingPanel.editor.noRuleSystemSelectedDesc')} />
      return (
        <PresetModuleEditorShell draft={draft} setDraft={ruleCol.setDraft}>
          <PresetConfigSectionEditor sectionId="rule-system.trpg-system" resetKey={`${draft.id}:trpg_system`} title={t('settingPanel.storyDirector.trpgSystem')} description={t('settingPanel.storyDirector.trpgSystemDesc')} value={normalizeTRPGSystem(draft.trpg_system || { rule_templates: [] })} summary={t('settingPanel.storyDirector.trpgSystemSummary', { count: draft.trpg_system?.rule_templates?.length || 0 })} onChange={(trpg_system) => ruleCol.setDraft({ ...draft, trpg_system: normalizeTRPGSystem(trpg_system) })} onSave={saveNow} onValidityChange={setPresetConfigValid}>
            {(props) => <TRPGSystemVisualEditor {...props} actorStateId={draft.actor_state_id} actorStates={actorStateCol.items} onActorStateChange={(actor_state_id) => ruleCol.setDraft({ ...draft, actor_state_id })} onOpenActorState={(id) => void selectResource('actor-state', id)} />}
          </PresetConfigSectionEditor>
        </PresetModuleEditorShell>
      )
    }
    const draft = actorStateCol.draft
    if (!draft) return <PresetEmptyState title={t('settingPanel.editor.noActorStateSelected')} description={t('settingPanel.editor.noActorStateSelectedDesc')} />
    const explorerValue = draft.actor_state || { templates: [], trait_pools: [], initial_actors: [] }
    const linkedRules = ruleCol.items.filter((r) => r.actor_state_id === draft.id)
    return (
      <PresetModuleEditorShell draft={draft} setDraft={actorStateCol.setDraft} contentClassName="flex min-h-[320px] flex-1 p-0">
        <div className="flex min-h-0 min-w-0 flex-1 flex-col">
          <div className="flex min-h-10 shrink-0 items-center gap-2 overflow-x-auto border-b border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-1.5">
            <span className="shrink-0 text-[11px] text-[var(--nova-text-faint)]">{linkedRules.length ? t('settingPanel.actorState.usedByChecks', { count: linkedRules.length }) : t('settingPanel.actorState.notUsedByChecks')}</span>
            {linkedRules.map((rule) => (
              <Button key={rule.id} type="button" variant="ghost" size="sm" className="h-7 shrink-0 rounded-full px-2.5 text-[11px] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]" onClick={() => void selectResource('rule', rule.id)} aria-label={t('settingPanel.actorState.openCheck', { name: rule.name || rule.id })}>
                <Dice5 data-icon="inline-start" />{rule.name || rule.id}
              </Button>
            ))}
          </div>
          <PresetConfigSectionEditor sectionId="actor-state.unified" resetKey={`${draft.id}:unified`} title={t('settingPanel.actorState.title')} description={t('settingPanel.actorState.description')} value={explorerValue} summary={t('settingPanel.actorState.summaryCount', { templates: explorerValue.templates?.length || 0, pools: explorerValue.trait_pools?.length || 0, actors: explorerValue.initial_actors?.length || 0 })} onChange={(actor_state) => actorStateCol.setDraft({ ...draft, actor_state })} onSave={saveNow} onValidityChange={setPresetConfigValid} layout="flush">
            {(props) => <ActorStateExplorer value={props.value} onChange={props.onChange} onValidityChange={props.onValidityChange} layout="attached" />}
          </PresetConfigSectionEditor>
        </div>
      </PresetModuleEditorShell>
    )
  }

  return (
    <section className="preset-workspace h-full min-h-0 text-[var(--nova-text)]">
      <ResourceWorkspace
        title={t('settingPanel.mode.teller')} embedded={embedded} collapseAt={embedded ? 760 : 820}
        secondaryView={{ label: t('workbench.mobile.agent'), available: true, open: agentOpen, onOpenChange: setAgentOpen }}
        left={{
          id: 'setting-directory', title: t('settingPanel.mode.teller'), side: 'left', icon: <SlidersHorizontal className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" />,
          desktopClassName: 'min-h-0 border-r border-[var(--preset-line)]', mobileClassName: embedded ? 'w-[min(86vw,320px)]' : 'w-[min(90vw,360px)]',
          content: (
            <PresetDirectorySidebar
              sections={presetDirectorySections} activeId={presetDirectoryEntryId(kind, activeCol.activeId)} activeSectionId={kind} saving={busy}
              onImportNarrativeStyle={() => void flushAutoSave().then((ok) => ok && setImportOpen(true))}
              onSelect={(entryId) => { const p = parsePresetDirectoryEntryId(entryId); if (p) void selectResource(p.kind, p.itemId) }}
              onReorderItems={(sectionId, orderedIds) => { const k = sectionId as PresetResourceKind; presetDirectoryOrder.reorderItems(k, orderedIds, collections[k].items.map((i) => presetDirectoryEntryId(k, i.id))) }}
            />
          ),
        }}
        right={agentOpen ? {
          id: 'preset-config-manager', title: t('settingPanel.tellerAgent.title'), side: 'right', icon: <Bot className="h-3.5 w-3.5" />,
          desktopClassName: 'min-h-0 border-l border-[var(--preset-line)]', mobileClassName: 'w-[min(92vw,420px)]',
          content: (
            <ConfigManagerChat
              projectId={projectId} origin="teller" resourceId={kind}
              initialInstruction={importTask?.instruction} initialInstructionKey={importTask?.id}
              initialInstructionDisplayMessage={importTask?.displayMessage} onInitialInstructionAccepted={() => setImportTask(null)}
              context={{ active_resource_kind: kind, active_resource_id: activeCol.activeId, teller_count: String(tellerCol.items.length), event_package_count: String(eventCol.items.length), rule_system_count: String(ruleCol.items.length), actor_state_count: String(actorStateCol.items.length), game_planning_count: String(directorCol.items.length), image_preset_count: String(imageCol.items.length) }}
              onMutated={() => void refreshAll()}
            />
          ),
        } : undefined}
        className="h-full" mainClassName="min-h-0 min-w-0"
        leftResize={{ layoutKey: embedded ? 'nova-embedded-preset-directory-layout' : 'nova-preset-directory-layout', label: t('layout.resize.sidebar'), defaultSize: embedded ? '224px' : '280px', minSize: embedded ? '180px' : '220px', maxSize: '42%' }}
        rightResize={{ layoutKey: embedded ? 'nova-embedded-preset-config-manager-layout' : 'nova-preset-config-manager-layout', label: t('layout.resize.right'), defaultSize: '420px', minSize: '300px', maxSize: '65%', mainMinSize: '240px' }}
      >
        {({ closePane }) => {
          closeDirectoryRef.current = () => { closeMobilePanes(); closePane() }
          return (
            <main className="preset-workspace-main flex h-full min-h-0 min-w-0 flex-1 flex-col">
              <FeaturePageShell
                icon={activeMeta.icon} title={title} subtitle={subtitle} onSaveShortcut={saveNow}
                className="text-[var(--nova-text)]" topbarClassName="preset-workspace-toolbar"
                actions={
                  <>
                    <ResourceExchangeActions projectID={projectId} resources={activeCol.activeId ? [{ kind: activeMeta.exchangeKind, scope: 'global', id: activeCol.activeId }] : undefined} beforeOpen={flushAutoSave} onImported={async () => { await refreshAll() }} />
                    {activeCol.draft && <AutosaveStatusIndicator status={activeCol.autosave.status} onRetry={saveNow} />}
                    {activeCol.draft?.builtin_overridden && (
                      <Button className={actionBtnCls} variant="outline" size="sm" disabled={busy} onClick={() => void handleRestoreBuiltin()} aria-label={t('settingPanel.restoreBuiltin')}>
                        <RotateCcw data-icon="inline-start" /><span className="preset-action-label">{t('settingPanel.restoreBuiltin')}</span>
                      </Button>
                    )}
                    {activeCol.draft?.custom && (
                      <Button className={iconBtnCls} variant="outline" size="icon" disabled={busy} onClick={() => activeCol.draft?.custom && setDeleteTarget({ kind, id: activeCol.draft.id, name: activeCol.draft.name })} aria-label={t(activeMeta.deleteTitleKey)}>
                        <Trash2 data-icon="inline-start" />
                      </Button>
                    )}
                    <ConfigManagerToggle open={agentOpen} label={t('settingPanel.tellerAgent.title')} onToggle={() => setAgentOpen((open) => !open)} />
                  </>
                }
              >
                {renderEditor()}
              </FeaturePageShell>
            </main>
          )
        }}
      </ResourceWorkspace>
      {importOpen && (
        <NarrativePresetImportDialog
          onClose={() => setImportOpen(false)}
          onConvert={(task) => { importedStyleID.current = task.id; setImportTask(task); setImportOpen(false); setAgentOpen(true); console.info('[narrative-preset-import] Starting configuration task', { id: task.id }) }}
          onImported={(id) => { importedStyleID.current = id; setImportOpen(false); void tellerCol.refresh().catch((error) => reportError('[narrative-preset-import] Failed to refresh saved style', t('narrativeStyle.import.error.refreshFailed'), error)) }}
        />
      )}
      <ConfirmDialog
        open={Boolean(deleteTarget)} onOpenChange={(open) => { if (!open && !saving) setDeleteTarget(null) }}
        title={deleteTarget ? t(PRESET_META[deleteTarget.kind].deleteTitleKey) : t('common.delete')}
        description={deleteTarget ? t(PRESET_META[deleteTarget.kind].deleteDescriptionKey, { name: deleteTarget.name }) : ''}
        confirmLabel={t('common.delete')} tone="danger"
        onConfirm={async () => {
          if (!deleteTarget) return
          await runMutation('[preset-settings] Failed to delete preset', t('settingPanel.presetDeleteFailed'), async () => {
            const col = collections[deleteTarget.kind]
            col.autosave.cancelPending(); await col.remove(deleteTarget.id); await col.refresh(); setDeleteTarget(null)
          })
        }}
      />
    </section>
  )
}

function NarrativePresetImportDialog({ onClose, onConvert, onImported }: { onClose: () => void; onConvert: (task: NarrativeImportTask) => void; onImported: (id: string) => void }) {
  const { t, i18n } = useTranslation()
  const fileInput = useRef<HTMLInputElement>(null)
  const [preset, setPreset] = useState<NarrativePreset | null>(null), [filename, setFilename] = useState(''), [name, setName] = useState('')
  const [orderIndex, setOrderIndex] = useState(0), [selected, setSelected] = useState<Set<string>>(new Set()), [search, setSearch] = useState('')
  const [phase, setPhase] = useState<'idle' | 'loading' | 'saving'>('idle'), [error, setError] = useState('')

  const prompts = preset ? orderedImportPrompts(preset, orderIndex) : []
  const visiblePrompts = prompts.filter((p) => (p.name || p.identifier).toLowerCase().includes(search.toLowerCase()))
  const selectedPrompts = prompts.filter((p) => selected.has(p.identifier))
  const busy = phase !== 'idle', saving = phase === 'saving', canImport = Boolean(preset && !busy && name.trim() && selected.size), allSelected = prompts.length > 0 && selected.size === prompts.length

  const resetSelection = (source: NarrativePreset, index: number, selection: 'all' | 'enabled' = 'all') => {
    setOrderIndex(index)
    setSelected(new Set(orderedImportPrompts(source, index).filter((p) => selection === 'all' || p.enabled).map((p) => p.identifier)))
  }
  const readFile = async (file?: File) => {
    if (!file) return
    setPhase('loading'); setError(''); setPreset(null); setFilename(file.name)
    try {
      if (file.size > NARRATIVE_PRESET_FILE_LIMIT) throw new NarrativeImportError('tooLarge')
      const source = parseNarrativePreset(await readTextFile(file))
      setPreset(source); setName(file.name.replace(/\.json$/i, '')); setSearch(''); resetSelection(source, 0)
    } catch (err) {
      console.warn('[narrative-preset-import] Failed to read preset', err)
      setError(t(`narrativeStyle.import.error.${err instanceof NarrativeImportError ? err.key : 'invalidFile'}`))
    } finally { setPhase('idle') }
  }
  const startImport = async (method: 'direct' | 'ai') => {
    setError('')
    try {
      const id = `imported-${crypto.randomUUID()}`
      if (method === 'direct') {
        setPhase('saving')
        const saved = await createInteractiveTeller({ id, name: name.trim(), description: t('narrativeStyle.import.source', { filename }), slots: directNarrativeSlots(selectedPrompts) })
        console.info('[narrative-preset-import] Saved direct import', { id: saved.id, slots: saved.slots.length })
        onImported(saved.id); return
      }
      onConvert({ id, instruction: buildNarrativeImportInstruction({ id, name: name.trim(), filename, language: i18n.resolvedLanguage || i18n.language, prompts: selectedPrompts }), displayMessage: t('narrativeStyle.import.task', { name: name.trim() }) })
    } catch (err) {
      console.warn('[narrative-preset-import] Import failed', { method, err })
      setError(err instanceof NarrativeImportError ? t(`narrativeStyle.import.error.${err.key}`) : withErrorLogID(t('narrativeStyle.import.error.saveFailed'), err))
    } finally { setPhase('idle') }
  }

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !saving) onClose() }}>
      <DialogContent showCloseButton={!saving} className="flex max-h-[calc(100dvh-2rem)] min-h-0 flex-col overflow-hidden max-md:overflow-y-hidden sm:max-w-3xl" data-testid="narrative-preset-import">
        <DialogHeader><DialogTitle>{t('narrativeStyle.import.title')}</DialogTitle><DialogDescription>{t('narrativeStyle.import.description')}</DialogDescription></DialogHeader>
        <div className="flex shrink-0 flex-col gap-3">
          <FieldGroup className="gap-3 sm:grid sm:grid-cols-2">
            <Field>
              <FieldLabel htmlFor="narrative-preset-file">{t('narrativeStyle.import.file')}</FieldLabel>
              <input ref={fileInput} id="narrative-preset-file" type="file" accept=".json,application/json" hidden disabled={busy} onChange={(e) => { void readFile(e.target.files?.[0]); e.target.value = '' }} />
              <div className="flex min-w-0 items-center gap-3">
                <Button variant="outline" disabled={busy} onClick={() => fileInput.current?.click()}>{t('narrativeStyle.import.selectFile')}</Button>
                {filename && <span className="min-w-0 truncate text-sm" title={filename}>{filename}</span>}
              </div>
            </Field>
            {preset && <Field><FieldLabel htmlFor="narrative-preset-name">{t('narrativeStyle.import.name')}</FieldLabel><Input id="narrative-preset-name" value={name} disabled={busy} onChange={(e) => setName(e.target.value)} /></Field>}
            {preset && preset.prompt_order.length > 1 && (
              <Field>
                <FieldLabel htmlFor="narrative-preset-order">{t('narrativeStyle.import.configuration')}</FieldLabel>
                <Select value={String(orderIndex)} disabled={busy} onValueChange={(v) => resetSelection(preset, Number(v))}>
                  <SelectTrigger id="narrative-preset-order"><SelectValue /></SelectTrigger>
                  <SelectContent><SelectGroup>{preset.prompt_order.map((_, i) => <SelectItem key={i} value={String(i)}>{t('narrativeStyle.import.configurationNumber', { number: i + 1 })}</SelectItem>)}</SelectGroup></SelectContent>
                </Select>
              </Field>
            )}
          </FieldGroup>
          {phase === 'loading' && <div role="status" className="flex items-center gap-2 text-sm"><Loader2 className="size-4 animate-spin" />{t('router.loading')}</div>}
          {error && <InlineErrorNotice message={error} />}
          {preset && (
            <>
              <Input aria-label={t('narrativeStyle.import.search')} placeholder={t('narrativeStyle.import.search')} value={search} disabled={busy} onChange={(e) => setSearch(e.target.value)} />
              <div className="flex flex-wrap items-center gap-2">
                <Button variant="outline" size="sm" disabled={busy} onClick={() => setSelected(new Set(allSelected ? [] : prompts.map((p) => p.identifier)))}>{t(`narrativeStyle.import.${allSelected ? 'deselectAll' : 'selectAll'}`)}</Button>
                <Button variant="ghost" size="sm" disabled={busy} onClick={() => resetSelection(preset, orderIndex, 'enabled')}>{t('narrativeStyle.import.reset')}</Button>
              </div>
            </>
          )}
        </div>
        {preset && (
          <div className="min-h-0 flex-1 overflow-y-auto">
            <Accordion type="multiple" className="min-w-0">
              {visiblePrompts.map((p) => (
                <AccordionItem key={p.identifier} value={p.identifier}>
                  <div className="flex items-center gap-3">
                    <Checkbox aria-label={p.name || p.identifier} disabled={busy} checked={selected.has(p.identifier)} onCheckedChange={(c) => setSelected((cur) => { const next = new Set(cur); if (c === true) next.add(p.identifier); else next.delete(p.identifier); return next })} />
                    <div className="min-w-0 flex-1">
                      <AccordionTrigger aria-label={p.name || p.identifier}>
                        <span className="flex min-w-0 flex-1 items-start gap-2">
                          <span className="min-w-0 flex-1 break-words [overflow-wrap:anywhere]">{p.name || p.identifier}</span>
                          <Badge variant={p.enabled ? 'secondary' : 'outline'}>{t(`narrativeStyle.import.${p.enabled ? 'enabled' : 'disabled'}`)}</Badge>
                        </span>
                      </AccordionTrigger>
                    </div>
                  </div>
                  <AccordionContent><pre className="whitespace-pre-wrap break-words text-xs [overflow-wrap:anywhere]">{p.content}</pre></AccordionContent>
                </AccordionItem>
              ))}
            </Accordion>
            {!visiblePrompts.length && <Empty><EmptyDescription>{t('narrativeStyle.import.noMatches')}</EmptyDescription></Empty>}
          </div>
        )}
        <DialogFooter className="flex-col gap-3 sm:flex-row sm:items-center">
          {preset && <span className="mr-auto text-xs text-muted-foreground">{t('narrativeStyle.import.selected', { count: selected.size, total: prompts.length })} · {t('narrativeStyle.import.enabledCount', { count: selectedPrompts.filter((p) => p.enabled).length })}</span>}
          <div className="flex shrink-0 items-center justify-end gap-2 max-sm:[&>button]:px-2 max-sm:[&>button]:text-xs">
            <Button variant="outline" disabled={saving} onClick={onClose}>{t('common.cancel')}</Button>
            <Button disabled={!canImport} title={t('narrativeStyle.import.directHint')} onClick={() => void startImport('direct')}>{saving && <Loader2 data-icon="inline-start" className="animate-spin" />}{t('narrativeStyle.import.direct')}</Button>
            <Button variant="outline" disabled={!canImport} title={t('narrativeStyle.import.aiHint')} onClick={() => void startImport('ai')}>{t('narrativeStyle.import.convert')}</Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
