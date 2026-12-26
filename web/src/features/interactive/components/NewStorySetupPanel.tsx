import { BookOpen, BookUser, Bot, Check, ChevronDown, Dices, ImagePlus, Library, Pencil, Play, SlidersHorizontal, Sparkles, UserRound } from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from '@/components/ui/command'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldDescription, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Spinner } from '@/components/ui/spinner'
import { Switch } from '@/components/ui/switch'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Textarea } from '@/components/ui/textarea'
import { CustomAgentSelect } from '@/features/agents/CustomAgentSelect'
import { ConversationConfigError } from '@/features/conversation-config/ConversationConfigError'
import type { ConversationConfigChanges, ConversationConfigController, ConversationConfigSnapshot } from '@/features/conversation-config/types'
import { hasLoreProtagonistTag } from '@/features/lore/tags'
import { fetchSettings, refreshProjectSettings } from '@/features/settings/api'
import { buildModelProfileOptions } from '@/features/settings/model-profile-options'
import { normalizeThinkingLevel, THINKING_LEVELS, type ThinkingLevel } from '@/features/settings/thinking-levels'
import type { LayeredSettings } from '@/features/settings/types'
import { useIsMobile } from '@/hooks/useIsMobile'
import { loreImageURL, type LoreItem } from '@/lib/api'
import { cn } from '@/lib/utils'
import { gameDefaultPresentation, withGameDefaultModules, type GameCreationDefaults, type GameCreationPreferences } from '../game-creation-defaults'
import { DEFAULT_NARRATIVE_STYLE_ID, narrativeStyleName } from '../narrative-style'
import { DEFAULT_INTERACTIVE_CHOICE_COUNT, DEFAULT_INTERACTIVE_REPLY_TARGET_CHARS, gamePlanningTemplateName, MAX_INTERACTIVE_CHOICE_COUNT, MIN_INTERACTIVE_CHOICE_COUNT, normalizeStoryCheckSettings, normalizeStoryImageSettings, truncateStoryOpeningText, type BookOpeningPreset, type StoryCreateInput } from '../story-helpers'
import type { GamePlanningTemplate, ImagePreset, StoryCheckSettings, StoryDirectorModuleRefs, StoryImageSettings, StoryOpeningConfig, StoryPresentationSettings, StoryProtagonist, StoryStateSchemaMode, StorySummary, Teller } from '../types'
import { StoryPresentationControls } from './director-console/StoryPresentationControls'
import {
  CheckTuningRows, cloneModuleRefs, ControlSection, EventPackagesRow, ImageTuningRows, ModuleSelectRow,
  moduleSelectOption, NumberSettingInput, ReplyLengthSetting, TuningLinkButton, TuningRow, TuningSelect,
  useStoryModuleCatalog, type ModuleDisabledKey, type ModuleIDKey, type TuningSelectOption,
} from './director-console/StoryTuningControls'
import { GameDefaultsDialog } from './GameDefaultsDialog'

interface StorySetupSettings {
  customAgentId: string; modelProfileId: string; thinkingLevel: ThinkingLevel; planningEnabled: boolean
  moduleRefs: StoryDirectorModuleRefs; replyTargetChars: number; choiceCount: number
  imageSettings: StoryImageSettings; checkSettings: StoryCheckSettings; stateSchemaMode: StoryStateSchemaMode
}

export function NewStorySetupPanel({
  projectId, tellers, planningTemplates, imagePresets, loreItems = [], bookOpeningPresets = [],
  conversationConfig, story, onRequestLoreInit, onOpenPresets, onCancel, onCreate,
}: {
  projectId: string; tellers: Teller[]; planningTemplates: GamePlanningTemplate[]; imagePresets: ImagePreset[]
  loreItems?: LoreItem[]; bookOpeningPresets?: BookOpeningPreset[]; conversationConfig: ConversationConfigController
  story?: StorySummary; onRequestLoreInit?: () => void; onOpenPresets?: () => void; onCancel: () => void
  onCreate: (input: StoryCreateInput) => void | Promise<void>
}) {
  const { t } = useTranslation()
  const isMobile = useIsMobile()
  const initialProtagonist = story?.protagonist || defaultStoryProtagonist(loreItems)
  const [planningTemplateId, setPlanningTemplateId] = useState(story?.planning_template_id || 'default')
  const [protagonist, setProtagonist] = useState<StoryProtagonist>(initialProtagonist)
  const [rememberedProtagonist, setRememberedProtagonist] = useState<StoryProtagonist>()
  const [opening, setOpening] = useState<StoryOpeningConfig>(() => story?.opening || { mode: 'custom' })
  const [settings, setSettings] = useState<StorySetupSettings>(() => initialSettings(story, conversationConfig.snapshot))
  const [advancedOpen, setAdvancedOpen] = useState(!isMobile)
  const [presentationSettings, setPresentationSettings] = useState<StoryPresentationSettings>(() => ({ background: true, characters: true, ...story?.presentation_settings }))
  const [creating, setCreating] = useState(false), [error, setError] = useState('')
  const [defaultsLoaded, setDefaultsLoaded] = useState(story ? projectId : ''), [defaultsError, setDefaultsError] = useState(false), [defaultsReload, setDefaultsReload] = useState(0)
  const [prefillSource, setPrefillSource] = useState<'remembered' | 'prefilled' | 'newStoryHelp' | 'resetApplied'>('newStoryHelp')
  const [resetting, setResetting] = useState(false), [saveDefaultsOpen, setSaveDefaultsOpen] = useState(false)
  const initialProtagonistRef = useRef<StoryProtagonist>(initialProtagonist), protagonistTouchedRef = useRef(false)

  const defaultsLoading = resetting || (!story && defaultsLoaded !== projectId)
  const planningTemplate = planningTemplates.find((i) => i.id === planningTemplateId)
  const planningTemplateName = planningTemplate ? gamePlanningTemplateName(planningTemplate, t) : planningTemplateId
  const advancedSummary = t('storyPicker.setup.advanced.summary', {
    planning: t(settings.planningEnabled ? 'storyPicker.setup.advanced.planningOn' : 'storyPicker.setup.advanced.planningOff'),
    checks: t(settings.moduleRefs.rule_system_disabled ? 'storyPicker.setup.advanced.checksOff' : 'storyPicker.setup.advanced.checksOn'),
    images: t(settings.imageSettings.mode === 'interval' ? 'storyPicker.setup.advanced.imagesOn' : 'storyPicker.setup.advanced.imagesOff'),
  })
  const runtimeConfigLoading = (conversationConfig.loading && !conversationConfig.initialized) || (!conversationConfig.error && !settings.modelProfileId)
  const runtimeConfigPending = conversationConfig.loading || conversationConfig.saving
  const runtimeConfigReady = conversationConfig.initialized && Boolean(settings.modelProfileId)
  const startButtonLoading = creating || runtimeConfigLoading || defaultsLoading
  const startButtonLabel = t(creating ? 'storyPicker.setup.starting' : runtimeConfigLoading || defaultsLoading ? 'common.loading' : 'storyPicker.setup.start')

  useEffect(() => { if (conversationConfig.error) setAdvancedOpen(true) }, [conversationConfig.error])

  const applyCreationPreferences = (defaults?: GameCreationDefaults, previous?: GameCreationPreferences) => {
    const resources = previous?.resources || defaults || {}
    setSettings((cur) => {
      const base = initialSettings(undefined, null), moduleRefs = withGameDefaultModules(base.moduleRefs, resources)
      for (const flag of previous?.disabled_modules || []) moduleRefs[flag] = true
      return {
        ...base, modelProfileId: cur.modelProfileId, thinkingLevel: cur.thinkingLevel, moduleRefs,
        imageSettings: normalizeStoryImageSettings(previous ? { mode: previous.image_mode, interval_turns: previous.image_interval_turns, preset_id: previous.image_preset_id } : { ...base.imageSettings, preset_id: resources.image_preset_id || base.imageSettings.preset_id }),
        stateSchemaMode: previous?.state_schema_mode || (resources.actor_state_id === '' ? 'generate' : base.stateSchemaMode),
        ...(previous ? {
          customAgentId: previous.custom_agent_id, planningEnabled: previous.planning_enabled,
          replyTargetChars: previous.reply_target_chars, choiceCount: previous.choice_count,
          checkSettings: normalizeStoryCheckSettings({ difficulty_shift: previous.difficulty_shift, roll_modifier: previous.roll_modifier, rule_state_consumption_mode: previous.rule_state_consumption_mode, rule_visibility_mode: previous.rule_visibility_mode }),
        } : {}),
      }
    })
    setPlanningTemplateId(resources.planning_template_id || 'default')
    const presentation = gameDefaultPresentation(resources, loreItems, t('gameDefaults.unavailable'))
    if (presentation.default_background && previous?.background_focus) presentation.default_background.focus = previous.background_focus
    setPresentationSettings({ ...presentation, ...(previous ? { background: previous.background, characters: previous.characters } : {}) })
  }

  useEffect(() => {
    if (story || !projectId) return
    let cancelled = false
    setDefaultsError(false)
    void refreshProjectSettings(projectId).then((snap) => {
      if (cancelled) return
      const defaults = snap.workspace?.game_creation_defaults, previous = snap.workspace?.game_last_creation
      setRememberedProtagonist(previous?.protagonist); applyCreationPreferences(defaults, previous)
      setPrefillSource(previous ? 'remembered' : defaults && Object.keys(defaults).length ? 'prefilled' : 'newStoryHelp')
      setDefaultsLoaded(projectId)
    }).catch((reason) => { console.error('[story-setup] failed to load book defaults', reason); if (!cancelled) setDefaultsError(true) })
    return () => { cancelled = true }
  }, [projectId, story?.id, defaultsReload])

  const resetDefaults = async () => {
    setResetting(true); setError('')
    try {
      const snap = await refreshProjectSettings(projectId)
      applyCreationPreferences(snap.workspace?.game_creation_defaults); setPrefillSource('resetApplied')
      console.info('[story-setup] restored creation defaults', { projectId })
    } catch (reason) { console.error('[story-setup] failed to restore creation defaults', reason); setError(t('gameDefaults.loadFailed')) }
    finally { setResetting(false) }
  }

  useEffect(() => {
    setPresentationSettings((cur) => {
      const bg = cur.default_background
      if (!bg || bg.path) return cur
      const asset = loreItems.find((i) => i.id === bg.item_id && i.enabled)?.resolved_materials?.find((a) => a.id === bg.asset_id)
      return asset ? { ...cur, default_background: { ...bg, name: asset.name, path: asset.path || '' } } : cur
    })
  }, [loreItems])

  useEffect(() => {
    const snap = conversationConfig.snapshot
    if (snap) setSettings((cur) => ({ ...cur, modelProfileId: snap.profile_id || 'default', thinkingLevel: normalizeThinkingLevel(snap.thinking_level) || 'default' }))
  }, [conversationConfig.snapshot])

  useEffect(() => {
    if (protagonistTouchedRef.current || (story && protagonist.mode !== 'default')) return
    const selected = defaultStoryProtagonist(loreItems, rememberedProtagonist)
    setProtagonist((cur) => (sameProtagonist(cur, selected) ? cur : selected))
  }, [loreItems, rememberedProtagonist, protagonist.mode, story])

  const formDefaults = useMemo<GameCreationDefaults>(() => ({
    narrative_style_id: settings.moduleRefs.narrative_style_disabled ? '' : settings.moduleRefs.narrative_style_id,
    image_preset_id: settings.moduleRefs.image_preset_disabled ? '' : settings.moduleRefs.image_preset_id,
    actor_state_id: settings.stateSchemaMode === 'generate' ? '' : settings.moduleRefs.actor_state_id,
    rule_system_id: settings.moduleRefs.rule_system_disabled ? '' : settings.moduleRefs.rule_system_id,
    event_package_ids: settings.moduleRefs.event_packages_disabled ? [] : settings.moduleRefs.event_package_ids,
    planning_template_id: planningTemplateId,
    default_background: presentationSettings.default_background ? { mode: 'image', item_id: presentationSettings.default_background.item_id, asset_id: presentationSettings.default_background.asset_id } : { mode: 'none' },
  }), [planningTemplateId, presentationSettings.default_background, settings.moduleRefs, settings.stateSchemaMode])

  const changeSettings = async (next: StorySetupSettings) => {
    const changes: ConversationConfigChanges = {}
    if (next.modelProfileId !== settings.modelProfileId) changes.profile_id = next.modelProfileId
    if (next.thinkingLevel !== settings.thinkingLevel) changes.thinking_level = next.thinkingLevel
    if (Object.keys(changes).length) {
      setError('')
      if (!(await conversationConfig.patch(changes))) { setError(t('storyPicker.setup.model.saveFailed')); return }
      setSettings((cur) => ({ ...cur, modelProfileId: next.modelProfileId, thinkingLevel: next.thinkingLevel }))
      return
    }
    setSettings(next)
  }

  const submit = async () => {
    if (creating || defaultsLoading || defaultsError) return
    setError('')
    if (!conversationConfig.initialized || !settings.modelProfileId) { setError(t('storyPicker.setup.model.loadFailed')); return }
    const validationError = validateDraft(protagonist, opening, loreItems, t)
    if (validationError) { setError(validationError); return }
    setCreating(true)
    try {
      const tellerID = settings.moduleRefs.narrative_style_disabled ? '' : settings.moduleRefs.narrative_style_id || DEFAULT_NARRATIVE_STYLE_ID
      const moduleRefs = { ...settings.moduleRefs, actor_state_id: settings.moduleRefs.actor_state_id || 'default', actor_state_disabled: settings.stateSchemaMode === 'generate' }
      await onCreate({
        title: story?.title_source === 'pending' ? '' : story?.title || '',
        ...(!story ? { custom_agent_id: settings.customAgentId } : {}),
        profile_id: settings.modelProfileId, thinking_level: settings.thinkingLevel, origin: story?.origin || '',
        ...(!story || !sameProtagonist(protagonist, initialProtagonistRef.current) ? { protagonist: protagonistForSubmit(protagonist) } : {}),
        story_teller_id: tellerID, planning_template_id: planningTemplateId,
        planning_mode: settings.planningEnabled ? 'enabled' : 'disabled', module_refs: moduleRefs,
        reply_target_chars: settings.replyTargetChars, choice_count: settings.choiceCount, opening: openingForSubmit(opening),
        image_settings: { ...settings.imageSettings, preset_id: settings.imageSettings.preset_id || moduleRefs.image_preset_id || 'game-cg' },
        check_settings: settings.checkSettings, presentation_settings: presentationSettings, state_schema_policy: { mode: settings.stateSchemaMode },
      })
    } catch (reason) {
      console.error('[story-setup] Failed to save and start story', reason)
      setError(reason instanceof Error ? reason.message : t('storyPicker.createFailed'))
      setCreating(false)
    }
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-[var(--nova-surface-2)]">
      <div className="min-h-0 flex-1 overflow-y-auto px-4 pb-6 pt-5 sm:px-7 lg:px-10">
        <section className="mx-auto w-full max-w-5xl" aria-labelledby="new-story-title">
          <header className="mb-4">
            <h2 id="new-story-title" className="text-xl font-semibold tracking-[-0.02em] text-foreground sm:text-2xl">{t(story ? 'storyPicker.setup.resumeTitle' : 'storyPicker.setup.title')}</h2>
            <p className="mt-1 text-sm text-muted-foreground">{t('storyPicker.setup.description')}</p>
          </header>
          {defaultsError && <div role="alert" className="mb-3 text-sm text-destructive">{t('gameDefaults.loadFailed')} <Button variant="outline" onClick={() => setDefaultsReload((v) => v + 1)}>{t('common.retry')}</Button></div>}
          <fieldset disabled={defaultsLoading || creating} className="flex min-w-0 flex-col gap-4">
            <ConversationConfigError controller={conversationConfig} agentKey="interactive_story" />
            <StoryProtagonistSelector projectId={projectId} value={protagonist} loreItems={loreItems} onChange={(next) => { protagonistTouchedRef.current = true; setProtagonist(next) }} onRequestLoreInit={onRequestLoreInit} />
            <StoryOpeningSelector value={opening} presets={bookOpeningPresets} onChange={setOpening} />
            <Collapsible open={advancedOpen} onOpenChange={setAdvancedOpen} className="overflow-hidden rounded-xl border border-border bg-card">
              <CollapsibleTrigger asChild>
                <button type="button" className="flex w-full items-center gap-3 px-4 py-3 text-left transition-colors hover:bg-muted/50 sm:px-5" aria-label={t('storyPicker.setup.advanced.title')}>
                  <span className="flex size-8 shrink-0 items-center justify-center rounded-lg border border-border bg-background text-primary"><SlidersHorizontal className="size-4" /></span>
                  <span className="min-w-0 flex-1"><span className="block text-sm font-medium text-foreground">{t('storyPicker.setup.advanced.title')}</span><span className="mt-0.5 block truncate text-xs text-muted-foreground">{advancedSummary}</span></span>
                  <ChevronDown className={cn('size-4 shrink-0 text-muted-foreground transition-transform', advancedOpen && 'rotate-180')} />
                </button>
              </CollapsibleTrigger>
              <CollapsibleContent className="border-t border-border bg-muted/20 p-3 sm:p-4">
                {!story && (
                  <div className="mb-4 flex min-w-0 flex-col gap-2" data-testid="story-creation-preferences">
                    <p className="text-xs text-muted-foreground">{t(`gameDefaults.${prefillSource}`)}</p>
                    <div className="flex flex-wrap gap-2">
                      <Button type="button" variant="outline" size="sm" className="h-auto min-h-7 max-w-full whitespace-normal" disabled={defaultsLoading || defaultsError || creating} onClick={() => setSaveDefaultsOpen(true)}>{t('gameDefaults.saveSelection')}</Button>
                      <Button type="button" variant="ghost" size="sm" disabled={defaultsLoading || defaultsError || creating || conversationConfig.saving} onClick={() => void resetDefaults()}>{t('gameDefaults.reset')}</Button>
                    </div>
                  </div>
                )}
                <StorySetupAdvanced
                  planningControl={
                    <Field className="rounded-lg border border-border bg-background p-3">
                      <FieldLabel htmlFor="story-setup-planning-template">{t('storyPicker.gamePlanning')}</FieldLabel>
                      <Select value={planningTemplateId} onValueChange={setPlanningTemplateId}>
                        <SelectTrigger id="story-setup-planning-template" className="w-full bg-background"><SelectValue /></SelectTrigger>
                        <SelectContent position="popper"><SelectGroup>
                          {!planningTemplate && <SelectItem value={planningTemplateId}>{t('gameDefaults.resourceUnavailable', { id: planningTemplateId })}</SelectItem>}
                          {planningTemplates.map((item) => <SelectItem key={item.id} value={item.id}>{gamePlanningTemplateName(item, t)}</SelectItem>)}
                        </SelectGroup></SelectContent>
                      </Select>
                      <FieldDescription className="text-xs">{t('storyPicker.setup.planningTemplateHint', { template: planningTemplateName })}</FieldDescription>
                    </Field>
                  }
                  presentationControl={<StoryPresentationControls projectId={projectId} value={presentationSettings} disabled={creating} onChange={setPresentationSettings} />}
                  projectId={projectId} newStory={!story} tellers={tellers} imagePresets={imagePresets} value={settings}
                  onChange={(next) => { void changeSettings(next) }}
                  runtimeConfigLoading={runtimeConfigLoading} runtimeConfigPending={runtimeConfigPending}
                  runtimeConfigError={conversationConfig.error} onRuntimeConfigReload={() => void conversationConfig.reload()} onOpenPresets={onOpenPresets}
                />
              </CollapsibleContent>
            </Collapsible>
          </fieldset>
          {error && <div role="alert" className="mt-4 rounded-lg border border-destructive/30 bg-destructive/10 px-3 py-2 text-xs text-destructive">{error}</div>}
        </section>
      </div>
      <footer data-testid="story-setup-footer" className="shrink-0 border-t border-border bg-[var(--nova-surface-2)] px-4 py-3 sm:px-7 lg:px-10">
        <div className="mx-auto flex w-full max-w-5xl items-center justify-end gap-2">
          {!story && <Button type="button" variant="ghost" disabled={creating} onClick={onCancel}>{t('common.cancel')}</Button>}
          <Button type="button" disabled={creating || defaultsLoading || defaultsError || runtimeConfigPending || !runtimeConfigReady} onClick={() => void submit()}>
            {startButtonLoading ? <Spinner /> : <Play data-icon="inline-start" />}{startButtonLabel}
          </Button>
        </div>
      </footer>
      {saveDefaultsOpen && <GameDefaultsDialog defaults={formDefaults} projectID={projectId} onClose={() => setSaveDefaultsOpen(false)} />}
    </div>
  )
}

function StoryProtagonistSelector({ projectId, value, loreItems, onChange, onRequestLoreInit }: {
  projectId: string; value: StoryProtagonist; loreItems: LoreItem[]; onChange: (value: StoryProtagonist) => void; onRequestLoreInit?: () => void
}) {
  const { t } = useTranslation()
  const [pickerOpen, setPickerOpen] = useState(false)
  const customDraftRef = useRef<StoryProtagonist>(value.mode === 'custom' ? value : { mode: 'custom', name: '', profile: '' })
  const loreDraftRef = useRef<StoryProtagonist>(value.mode !== 'custom' ? value : { mode: 'default' })
  if (value.mode === 'custom') customDraftRef.current = value; else loreDraftRef.current = value

  const characters = useMemo(() => loreItems.filter((i) => i.enabled && i.type === 'character'), [loreItems])
  const selected = characters.find((i) => i.id === value.source_lore_item_id)
  const selectedName = selected?.name || value.name || '', selectedDescription = selected?.brief_description || value.profile || ''
  const selectedChoice = value.mode === 'custom' ? 'custom' : 'lore'
  const avatar = (item: LoreItem | undefined, name: string) => {
    const src = loreImageURL(projectId, item)
    return src ? <img referrerPolicy="no-referrer" src={src} alt="" loading="lazy" decoding="async" className="size-10 shrink-0 rounded-lg border border-border object-cover" />
      : <span className="flex size-10 shrink-0 items-center justify-center rounded-lg border border-border bg-muted text-sm font-semibold text-muted-foreground">{Array.from(name)[0] || '?'}</span>
  }

  return (
    <section aria-labelledby="story-protagonist-title" className="rounded-xl border border-border bg-card p-4 sm:p-5">
      <div className="flex flex-wrap items-baseline gap-x-2.5 gap-y-1">
        <h3 id="story-protagonist-title" className="text-sm font-semibold text-foreground">{t('storyPicker.setup.protagonist.title')}</h3>
        <p className="text-xs text-muted-foreground">{t('storyPicker.setup.protagonist.description')}</p>
      </div>
      <RadioGroup value={selectedChoice} onValueChange={(m) => { if (m !== selectedChoice) onChange(m === 'custom' ? customDraftRef.current : loreDraftRef.current) }} className="mt-3 grid gap-2 sm:grid-cols-2" aria-label={t('storyPicker.setup.protagonist.title')}>
        {([{ mode: 'lore', icon: Library }, { mode: 'custom', icon: BookUser }] as const).map(({ mode, icon: Icon }) => (
          <label key={mode} htmlFor={`protagonist-${mode}`} className={cn('flex cursor-pointer items-start gap-2.5 rounded-lg border p-3 transition-colors', selectedChoice === mode ? 'border-primary/55 bg-primary/5' : 'border-border bg-background hover:bg-muted/50')}>
            <RadioGroupItem id={`protagonist-${mode}`} value={mode} aria-label={t(`storyPicker.setup.protagonist.${mode}.title`)} className="mt-0.5" />
            <span className="min-w-0">
              <span className="flex items-center gap-1.5 text-xs font-medium text-foreground"><Icon className="size-3.5 text-muted-foreground" />{t(`storyPicker.setup.protagonist.${mode}.title`)}</span>
              <span className="mt-1 block text-[11px] leading-4 text-muted-foreground">{t(`storyPicker.setup.protagonist.${mode}.description`)}</span>
            </span>
          </label>
        ))}
      </RadioGroup>
      {value.mode === 'custom' ? (
        <div className="mt-3 grid gap-3 border-t border-border pt-3">
          <label className="text-xs font-medium text-foreground">
            {t('storyPicker.setup.protagonist.custom.name')}
            <Input value={value.name || ''} maxLength={120} className="mt-1 bg-background" placeholder={t('storyPicker.setup.protagonist.custom.namePlaceholder')} onChange={(e) => { const next = { ...value, name: e.target.value }; customDraftRef.current = next; onChange(next) }} />
          </label>
          <label className="text-xs font-medium text-foreground">
            {t('storyPicker.setup.protagonist.custom.profile')}
            <Textarea autoResize value={value.profile || ''} maxLength={32000} className="mt-1 min-h-24 resize-y bg-background" placeholder={t('storyPicker.setup.protagonist.custom.profilePlaceholder')} onChange={(e) => { const next = { ...value, profile: e.target.value }; customDraftRef.current = next; onChange(next) }} />
          </label>
        </div>
      ) : (
        <div className="mt-3 border-t border-border pt-3">
          {selectedName ? (
            <div className="flex min-w-0 items-center gap-3 rounded-lg border border-border bg-background p-3">
              {avatar(selected, selectedName)}
              <div className="min-w-0 flex-1">
                <div className="truncate text-sm font-medium text-foreground">{selectedName}</div>
                <div className="mt-0.5 line-clamp-2 text-xs leading-5 text-muted-foreground">{selectedDescription || t('storyPicker.setup.protagonist.lore.noDescription')}</div>
                <div className="mt-1 text-[10px] text-muted-foreground">{t('storyPicker.setup.protagonist.lore.snapshotHint')}</div>
              </div>
              <Button type="button" variant="outline" size="sm" onClick={() => setPickerOpen(true)}>{t('storyPicker.setup.protagonist.lore.change')}</Button>
            </div>
          ) : (
            <div className="flex flex-col items-start justify-between gap-3 rounded-lg border border-dashed border-border bg-background p-3 sm:flex-row sm:items-center">
              <p className="text-xs leading-5 text-muted-foreground">{t(characters.length > 0 ? 'storyPicker.setup.protagonist.lore.autoIdentify' : 'storyPicker.setup.protagonist.lore.empty')}</p>
              <div className="flex shrink-0 gap-2">
                {characters.length === 0 && onRequestLoreInit && <Button type="button" variant="ghost" size="sm" onClick={onRequestLoreInit}>{t('storyPicker.setup.protagonist.lore.openLore')}</Button>}
                <Button type="button" variant="outline" size="sm" aria-label={t('storyPicker.setup.protagonist.lore.choose')} disabled={characters.length === 0} onClick={() => setPickerOpen(true)}>{t('storyPicker.setup.protagonist.lore.choose')}</Button>
              </div>
            </div>
          )}
        </div>
      )}
      <Dialog open={pickerOpen} onOpenChange={setPickerOpen}>
        <DialogContent className="gap-0 overflow-hidden p-0 sm:max-w-xl">
          <DialogHeader className="border-b border-border px-4 py-3"><DialogTitle>{t('storyPicker.setup.protagonist.lore.dialogTitle')}</DialogTitle><DialogDescription>{t('storyPicker.setup.protagonist.lore.dialogDescription')}</DialogDescription></DialogHeader>
          <Command className="rounded-none p-1">
            <CommandInput placeholder={t('storyPicker.setup.protagonist.lore.search')} />
            <CommandList className="max-h-[min(24rem,60vh)]">
              <CommandEmpty>{t('storyPicker.setup.protagonist.lore.noResults')}</CommandEmpty>
              <CommandGroup>
                {characters.map((item) => (
                  <CommandItem key={item.id} value={`${item.name} ${item.brief_description} ${item.tags.join(' ')}`} role="option" aria-label={`${item.name} ${item.brief_description}`.trim()} data-checked={item.id === value.source_lore_item_id} className="items-start py-2.5" onSelect={() => { const next: StoryProtagonist = { mode: 'lore', name: item.name, profile: item.content || item.brief_description, source_lore_item_id: item.id, source_lore_updated_at: item.updated_at }; loreDraftRef.current = next; onChange(next); setPickerOpen(false) }}>
                    {avatar(item, item.name)}
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-2 text-sm font-medium text-foreground">{item.name}</div>
                      <div className="mt-0.5 line-clamp-2 text-xs leading-4 text-muted-foreground">{item.brief_description || item.content}</div>
                      {item.tags.length > 0 && <div className="mt-1 truncate text-[10px] text-muted-foreground">{item.tags.join(' · ')}</div>}
                    </div>
                  </CommandItem>
                ))}
              </CommandGroup>
            </CommandList>
          </Command>
        </DialogContent>
      </Dialog>
    </section>
  )
}

function StoryOpeningSelector({ value, presets, onChange }: { value: StoryOpeningConfig; presets: BookOpeningPreset[]; onChange: (value: StoryOpeningConfig) => void }) {
  const { t } = useTranslation()
  const customTextRef = useRef(value.mode === 'custom' ? value.custom_text || '' : '')
  const presetDraftRef = useRef<StoryOpeningConfig | null>(value.mode === 'preset' ? value : null)
  if (value.mode === 'custom') customTextRef.current = value.custom_text || ''
  if (value.mode === 'preset') presetDraftRef.current = value

  const availablePresets = presets.filter((p) => p.content.trim())
  const savedPreset = value.mode === 'preset' ? value : presetDraftRef.current
  if (savedPreset?.mode === 'preset' && savedPreset.preset_text?.trim() && !availablePresets.some((p) => p.id === savedPreset.preset_id)) {
    availablePresets.unshift({ id: savedPreset.preset_id || 'story-snapshot', title: t('storyPicker.setup.opening.savedPreset'), content: savedPreset.preset_text })
  }
  const selectedPreset = availablePresets.find((p) => p.id === (value.mode === 'preset' ? value.preset_id : presetDraftRef.current?.preset_id)) || availablePresets[0]
  const pickPreset = (preset: BookOpeningPreset) => {
    const next: StoryOpeningConfig = { mode: 'preset', preset_id: preset.id, preset_text: truncateStoryOpeningText(preset.content) }
    presetDraftRef.current = next; onChange(next)
  }

  return (
    <section aria-labelledby="story-opening-choice-title" className="overflow-hidden rounded-xl border border-border bg-card">
      <div className="px-4 pb-3 pt-4 sm:px-5">
        <div className="flex flex-wrap items-baseline gap-x-2.5 gap-y-1">
          <h3 id="story-opening-choice-title" className="text-sm font-semibold text-foreground">{t('storyPicker.setup.opening.title')}</h3>
          <p className="text-xs text-muted-foreground">{t('storyPicker.setup.opening.description')}</p>
        </div>
      </div>
      <Tabs value={value.mode} onValueChange={(mode) => { if (mode === 'preset') { if (selectedPreset) pickPreset(selectedPreset) } else onChange(mode === 'custom' ? { mode, custom_text: customTextRef.current } : { mode: 'ai' }) }} className="gap-0 border-t border-border">
        <TabsList className="grid h-10 w-full grid-cols-3 rounded-none border-b border-border bg-muted/40 p-0 group-data-horizontal/tabs:h-10">
          {([['ai', <Sparkles key="ai" />, false], ['preset', <BookOpen key="preset" />, availablePresets.length === 0], ['custom', <Pencil key="custom" />, false]] as const).map(([mode, icon, disabled]) => (
            <TabsTrigger key={mode} value={mode} disabled={disabled} className="h-10 min-w-0 rounded-none border-0 border-b-2 border-transparent px-2 text-xs shadow-none after:hidden data-[state=active]:border-primary data-[state=active]:bg-background data-[state=active]:shadow-none">
              <span className="flex min-w-0 items-center gap-1.5 [&_svg]:size-3.5">{icon}<span className="truncate">{t(`storyPicker.setup.opening.${mode}`)}</span></span>
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="ai" className="m-0 min-h-48 p-4 sm:p-5">
          <div className="flex h-full flex-col justify-center rounded-lg border border-dashed border-border bg-background p-4">
            <span className="flex size-9 items-center justify-center rounded-lg border border-border bg-muted text-primary"><Sparkles className="size-4" /></span>
            <h4 className="mt-3 text-sm font-medium text-foreground">{t('storyPicker.setup.opening.aiTitle')}</h4>
            <p className="mt-1 text-xs leading-5 text-muted-foreground">{t('storyPicker.setup.opening.aiDescription')}</p>
          </div>
        </TabsContent>
        <TabsContent value="preset" className="m-0 min-h-48 p-3 sm:p-4">
          <div role="listbox" aria-label={t('storyPicker.setup.opening.preset')} className="grid max-h-64 gap-2 overflow-y-auto pr-1">
            {availablePresets.map((preset) => {
              const active = selectedPreset?.id === preset.id
              return (
                <button key={preset.id} type="button" role="option" aria-selected={active} aria-label={`${preset.title} ${preset.content}`} className={cn('rounded-lg border p-3 text-left transition-colors', active ? 'border-primary/55 bg-primary/5' : 'border-border bg-background hover:bg-muted/50')} onClick={() => pickPreset(preset)}>
                  <span className="flex min-w-0 items-center gap-2 text-xs font-medium text-foreground"><span className="min-w-0 flex-1 truncate">{preset.title}</span>{active && <Check className="size-3.5 shrink-0 text-primary" />}</span>
                  <span className="mt-1.5 line-clamp-3 block text-xs leading-5 text-muted-foreground">{preset.content}</span>
                </button>
              )
            })}
          </div>
        </TabsContent>
        <TabsContent value="custom" className="m-0 min-h-48 p-4 sm:p-5">
          <Textarea autoResize value={value.mode === 'custom' ? value.custom_text || '' : ''} maxLength={4000} className="min-h-40 resize-y bg-background text-sm leading-6" placeholder={t('storyPicker.setup.opening.customPlaceholder')} onChange={(e) => { customTextRef.current = e.target.value; onChange({ mode: 'custom', custom_text: e.target.value }) }} />
          <div className="mt-1.5 text-right font-mono text-[10px] tabular-nums text-muted-foreground">{t('storyPicker.setup.opening.characterCount', { count: value.mode === 'custom' ? value.custom_text?.length || 0 : 0 })}</div>
        </TabsContent>
      </Tabs>
    </section>
  )
}

function StorySetupAdvanced({
  planningControl, presentationControl, projectId, newStory, tellers, imagePresets, value, onChange,
  runtimeConfigLoading = false, runtimeConfigPending = false, runtimeConfigError, onRuntimeConfigReload, onOpenPresets,
}: {
  planningControl: ReactNode; presentationControl: ReactNode; projectId: string; newStory: boolean; tellers: Teller[]; imagePresets: ImagePreset[]
  value: StorySetupSettings; onChange: (value: StorySetupSettings) => void
  runtimeConfigLoading?: boolean; runtimeConfigPending?: boolean; runtimeConfigError?: string | null; onRuntimeConfigReload?: () => void; onOpenPresets?: () => void
}) {
  const { t } = useTranslation()
  const { eventPackages, ruleSystems, actorStates } = useStoryModuleCatalog('story-setup')
  const [modelCatalog, setModelCatalog] = useState<LayeredSettings | null>(null), [catalogStatus, setCatalogStatus] = useState<'loading' | 'ready' | 'failed'>('loading')
  const reqRef = useRef(0), refs = value.moduleRefs

  const loadModelCatalog = useCallback(() => {
    const req = ++reqRef.current
    setCatalogStatus('loading')
    void fetchSettings()
      .then((s) => { if (req === reqRef.current) { setModelCatalog(s); setCatalogStatus('ready') } })
      .catch((error) => { if (req === reqRef.current) { console.error('[story-setup] Failed to load model profiles', error); setCatalogStatus('failed') } })
  }, [])
  useEffect(() => { loadModelCatalog(); return () => { reqRef.current += 1 } }, [loadModelCatalog])

  const modelOptions = useMemo<TuningSelectOption[]>(() => {
    const opts = buildModelProfileOptions(modelCatalog, t).map(({ id, label }) => ({ id, label })), cur = value.modelProfileId.trim()
    if (cur && !opts.some((o) => o.id === cur)) opts.unshift({ id: cur, label: cur })
    return opts
  }, [modelCatalog, t, value.modelProfileId])

  const runtimeUnavailable = runtimeConfigLoading || runtimeConfigPending || Boolean(runtimeConfigError)
  const modelUnavailable = runtimeUnavailable || catalogStatus !== 'ready'
  const modelDescription = t(runtimeConfigError ? 'storyPicker.setup.model.loadFailed' : catalogStatus === 'failed' ? 'storyPicker.setup.model.catalogFailed' : runtimeConfigLoading ? 'storyPicker.setup.model.loading' : 'storyPicker.setup.model.description')
  const patch = (next: Partial<StorySetupSettings>) => onChange({ ...value, ...next })
  const updateModule = (idKey: ModuleIDKey, disabledKey: ModuleDisabledKey, selected: string) => {
    const next = cloneModuleRefs(refs); next[idKey] = selected; next[disabledKey] = false
    patch(idKey === 'image_preset_id' ? { moduleRefs: next, imageSettings: { ...value.imageSettings, preset_id: String(next[idKey] || '') } } : { moduleRefs: next })
  }

  return (
    <div className="grid gap-3 lg:grid-cols-2">
      <div className="flex min-w-0 flex-col gap-3">
        {planningControl}
        <ControlSection icon={<Bot className="size-4" />} title={t('directorPanel.tuning.agent.title')} action={<TuningLinkButton label={t('directorPanel.tuning.editPresets')} onClick={onOpenPresets} />}>
          {newStory && (
            <TuningRow title={t('agents.custom.select')} description={t('agents.custom.switchNote')}>
              <CustomAgentSelect projectId={projectId} runtimeKind="interactive_story" value={value.customAgentId} onValueChange={(id) => patch({ customAgentId: id || '' })} className="director-control-select h-7 w-[min(10rem,60cqw)]" />
            </TuningRow>
          )}
          <TuningRow title={t('storyPicker.setup.model.profile')} description={modelDescription} busy={runtimeConfigLoading || catalogStatus === 'loading'} disabled={modelUnavailable}>
            {runtimeConfigError || catalogStatus === 'failed'
              ? <Button type="button" variant="ghost" size="xs" onClick={() => { if (runtimeConfigError) onRuntimeConfigReload?.(); if (catalogStatus === 'failed') loadModelCatalog() }}>{t('common.retry')}</Button>
              : <TuningSelect value={value.modelProfileId} options={modelOptions} label={t('storyPicker.setup.model.profile')} disabled={modelUnavailable} onChange={(modelProfileId) => patch({ modelProfileId })} />}
          </TuningRow>
          <TuningRow title={t('storyPicker.setup.model.thinking')} disabled={runtimeUnavailable}>
            <TuningSelect value={value.thinkingLevel} options={THINKING_LEVELS.map((l) => ({ id: l, label: t(`chat.modelProfile.thinking.${l}`) }))} label={t('storyPicker.setup.model.thinking')} disabled={runtimeUnavailable} onChange={(thinkingLevel) => patch({ thinkingLevel: thinkingLevel as ThinkingLevel })} />
          </TuningRow>
          <TuningRow title={t('directorPanel.tuning.agent.planning')}><Switch checked={value.planningEnabled} aria-label={t('directorPanel.tuning.agent.planning')} onCheckedChange={(planningEnabled) => patch({ planningEnabled })} /></TuningRow>
          <ModuleSelectRow label={t('directorPanel.tuning.agent.narrativeStyle')} value={String(refs.narrative_style_id || '')} moduleDisabled={Boolean(refs.narrative_style_disabled)} options={tellers.map((i) => ({ id: i.id, label: narrativeStyleName(i, t) }))} onChange={(s) => updateModule('narrative_style_id', 'narrative_style_disabled', s)} />
          <EventPackagesRow refs={refs} options={eventPackages} onChange={(event_package_ids, event_packages_disabled) => patch({ moduleRefs: { ...cloneModuleRefs(refs), event_package_ids, event_packages_disabled } })} />
          <TuningRow title={t('directorPanel.tuning.agent.replyLength')}><ReplyLengthSetting value={value.replyTargetChars} label={t('directorPanel.tuning.agent.replyLength')} onCommit={(replyTargetChars) => patch({ replyTargetChars })} /></TuningRow>
          <TuningRow title={t('directorPanel.tuning.agent.choiceCount')}><NumberSettingInput value={value.choiceCount} min={MIN_INTERACTIVE_CHOICE_COUNT} max={MAX_INTERACTIVE_CHOICE_COUNT} label={t('directorPanel.tuning.agent.choiceCount')} onCommit={(choiceCount) => patch({ choiceCount })} /></TuningRow>
        </ControlSection>
        <ControlSection icon={<ImagePlus className="size-4" />} title={t('directorPanel.tuning.image.title')}>
          <ImageTuningRows refs={refs} imageSettings={value.imageSettings} imageOptions={imagePresets.map(moduleSelectOption)} onImageSettingsChange={(_, imageSettings) => patch({ imageSettings })} onPresetChange={(s) => updateModule('image_preset_id', 'image_preset_disabled', s)} />
        </ControlSection>
      </div>
      <div className="flex min-w-0 flex-col gap-3">
        {presentationControl}
        <ControlSection icon={<Dices className="size-4" />} title={t('directorPanel.tuning.check.title')}>
          <CheckTuningRows
            refs={refs} checkSettings={value.checkSettings} ruleOptions={ruleSystems.map(moduleSelectOption)}
            onToggleEnabled={(en) => { const next = cloneModuleRefs(refs); next.rule_system_disabled = !en; if (en && !next.rule_system_id) next.rule_system_id = String(ruleSystems[0]?.id || 'default'); patch({ moduleRefs: next }) }}
            onRuleSystemChange={(s) => updateModule('rule_system_id', 'rule_system_disabled', s)}
            onCheckSettingsChange={(_, checkSettings) => patch({ checkSettings })}
          />
        </ControlSection>
        <ControlSection icon={<UserRound className="size-4" />} title={t('directorPanel.tuning.state.title')}>
          <ModuleSelectRow label={t('directorPanel.tuning.state.system')} value={String(refs.actor_state_id || '')} moduleDisabled={Boolean(refs.actor_state_disabled)} options={actorStates.map(moduleSelectOption)} disabled={value.stateSchemaMode === 'generate'} onChange={(s) => updateModule('actor_state_id', 'actor_state_disabled', s)} />
          <TuningRow title={t('storyPicker.setup.stateSchema.title')} description={t('storyPicker.setup.stateSchema.description')}>
            <TuningSelect value={value.stateSchemaMode} options={(['adapt_template', 'fixed_template', 'generate'] as const).map((m) => ({ id: m, label: t(`storyPicker.setup.stateSchema.${m}.title`) }))} label={t('storyPicker.setup.stateSchema.title')} onChange={(mode) => { const next = cloneModuleRefs(refs); next.actor_state_disabled = mode === 'generate'; patch({ stateSchemaMode: mode as StoryStateSchemaMode, moduleRefs: next }) }} />
          </TuningRow>
        </ControlSection>
      </div>
    </div>
  )
}

function initialSettings(story: StorySummary | undefined, runtimeConfig: ConversationConfigSnapshot | null): StorySetupSettings {
  const moduleRefs = { narrative_style_id: story?.module_refs?.narrative_style_id || story?.story_teller_id || DEFAULT_NARRATIVE_STYLE_ID, narrative_style_disabled: story?.module_refs?.narrative_style_disabled, event_package_ids: ['default'], rule_system_id: 'default', actor_state_id: 'default', image_preset_id: 'game-cg', ...(story?.module_refs || {}) }
  return {
    customAgentId: '', modelProfileId: runtimeConfig ? runtimeConfig.profile_id || 'default' : '',
    thinkingLevel: normalizeThinkingLevel(runtimeConfig?.thinking_level) || 'default',
    planningEnabled: story ? story.planning_mode === 'enabled' : true, moduleRefs,
    replyTargetChars: story?.reply_target_chars || DEFAULT_INTERACTIVE_REPLY_TARGET_CHARS,
    choiceCount: story?.choice_count || DEFAULT_INTERACTIVE_CHOICE_COUNT,
    imageSettings: normalizeStoryImageSettings(story?.image_settings || { mode: 'manual', interval_turns: 3, preset_id: moduleRefs.image_preset_id || 'game-cg' }),
    checkSettings: normalizeStoryCheckSettings(story?.check_settings), stateSchemaMode: story?.state_schema_policy?.mode || 'adapt_template',
  }
}

function validateDraft(protagonist: StoryProtagonist, opening: StoryOpeningConfig, loreItems: LoreItem[], t: ReturnType<typeof useTranslation>['t']): string {
  if (protagonist.mode === 'custom' && !protagonist.name?.trim()) return t('storyPicker.setup.protagonist.custom.nameRequired')
  if (protagonist.mode === 'lore' && !protagonist.source_lore_item_id?.trim()) return t('storyPicker.setup.protagonist.lore.required')
  if (protagonist.mode === 'default' && !loreItems.some((i) => i.enabled && i.type === 'character')) return t('storyPicker.setup.protagonist.lore.emptyRequired')
  if (opening.mode === 'preset' && !opening.preset_text?.trim()) return t('storyPicker.setup.opening.presetRequired')
  return ''
}

function defaultStoryProtagonist(loreItems: LoreItem[], remembered?: StoryProtagonist): StoryProtagonist {
  if (remembered?.mode === 'custom') return remembered
  const chars = loreItems.filter((i) => i.enabled && i.type === 'character')
  const sel = chars.find((i) => i.id === remembered?.source_lore_item_id) || chars.find((i) => hasLoreProtagonistTag(i.tags))
  return sel ? { mode: 'lore', name: sel.name, profile: sel.content || sel.brief_description, source_lore_item_id: sel.id, source_lore_updated_at: sel.updated_at } : { mode: 'default' }
}

const protagonistForSubmit = (p: StoryProtagonist): StoryProtagonist =>
  p.mode === 'custom' ? { mode: 'custom', name: p.name?.trim(), profile: p.profile?.trim() }
    : p.mode === 'lore' ? { mode: 'lore', source_lore_item_id: p.source_lore_item_id?.trim() } : { mode: 'default' }
const openingForSubmit = (o: StoryOpeningConfig): StoryOpeningConfig => {
  if (o.mode === 'preset') return { mode: 'preset', preset_id: o.preset_id?.trim(), preset_text: truncateStoryOpeningText(o.preset_text || '') }
  if (o.mode === 'custom') { const custom_text = truncateStoryOpeningText(o.custom_text || ''); return custom_text ? { mode: 'custom', custom_text } : { mode: 'ai' } }
  return { mode: 'ai' }
}
const sameProtagonist = (a: StoryProtagonist, b: StoryProtagonist) => JSON.stringify(protagonistForSubmit(a)) === JSON.stringify(protagonistForSubmit(b))
