import { useEffect, useMemo, useRef, useState } from 'react'
import { Bot, Dices, ImagePlus, MoreHorizontal, SlidersHorizontal, UserRound } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { AutosaveStatusIndicator, type AutosaveStatus } from '@/components/forms/autosave-status'
import { Accordion, AccordionContent, AccordionItem, AccordionTrigger } from '@/components/ui/accordion'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Empty, EmptyDescription } from '@/components/ui/empty'
import { Field, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { requestSettingsSection } from '@/features/onboarding/events'
import { useImageModelConfigured } from '@/features/settings/use-image-model-configured'
import { createAutoSaveQueue, type AutoSaveQueue } from '@/hooks/useAutoSave'
import { errorMessage } from '@/lib/error-diagnostics'
import { toast } from '@/lib/toast'
import { createInteractiveTeller } from '../../api'
import { narrativeStyleName, resolveNarrativeStyle } from '../../narrative-style'
import { useInteractiveStore } from '../../stores/interactive-store'
import { gamePlanningTemplateName, MAX_INTERACTIVE_CHOICE_COUNT, MIN_INTERACTIVE_CHOICE_COUNT, normalizeStoryCheckSettings, normalizeStoryImageSettings } from '../../story-helpers'
import type { GamePlanningTemplate, ImagePreset, InteractiveStoryUpdateInput, StoryDirectorModuleRefs, StoryNarrativeStyleOverrides, StorySummary, Teller, TurnEvent, TurnPresentationPatch } from '../../types'
import { StateDisplayPreferenceMenu, type StoryStateDisplayPreference } from '../story-state/StoryStateLedger'
import { StoryPresentationControls } from './StoryPresentationControls'
import {
  CheckTuningRows, cloneModuleRefs, ControlSection, EventPackagesRow, ImageTuningRows, ModuleSelectRow,
  moduleSelectOption, NumberSettingInput, ReplyLengthSetting, SortableControlSections, StorySpeechControls,
  TuningLinkButton, TuningRow, TuningSelect, useStoryModuleCatalog, type ModuleDisabledKey, type ModuleIDKey,
} from './StoryTuningControls'

export interface StoryTuningViewProps {
  currentTurn?: TurnEvent
  onPresentationChange?: (turnId: string, patch: TurnPresentationPatch) => Promise<void>
  presentationDisabled?: boolean
  projectId?: string
  story?: StorySummary
  planningTemplates: GamePlanningTemplate[]
  tellers: Teller[]
  imagePresets: ImagePreset[]
  stateDisplayPreference: StoryStateDisplayPreference
  onStateDisplayPreferenceChange: (value: StoryStateDisplayPreference) => void
  onPlanningTemplateChange?: (templateId: string) => void | Promise<void>
  onUpdate?: (input: InteractiveStoryUpdateInput) => void | Promise<void>
  onOpenPresets?: () => void
}

const DEFAULT_MODULE_REFS: StoryDirectorModuleRefs = {
  narrative_style_id: 'rhythm', event_package_ids: ['default'], rule_system_id: 'default', actor_state_id: 'default', image_preset_id: 'game-cg',
}

export function StoryTuningView({
  projectId, currentTurn, onPresentationChange, presentationDisabled, story, planningTemplates, tellers, imagePresets,
  stateDisplayPreference, onStateDisplayPreferenceChange, onPlanningTemplateChange, onUpdate, onOpenPresets,
}: StoryTuningViewProps) {
  const { t } = useTranslation()
  const imageConfigured = useImageModelConfigured(projectId)
  const [savingKey, setSavingKey] = useState('')
  const { eventPackages, ruleSystems, actorStates } = useStoryModuleCatalog('story-console')

  const refs = { ...DEFAULT_MODULE_REFS, ...(story?.module_refs || {}) }
  const imageSettings = normalizeStoryImageSettings(story?.image_settings)
  const checkSettings = normalizeStoryCheckSettings(story?.check_settings)
  const structureLocked = (story?.turn_count || 0) > 0
  const disabled = !story || !onUpdate || Boolean(savingKey)

  const runSave = async (key: string, action: () => void | Promise<void>) => {
    if (!story || savingKey) return
    setSavingKey(key)
    try { await action() }
    catch (error) { console.error('[story-console] Failed to update story tuning', { storyId: story.id, key, error }); toast.error(errorMessage(error, t('directorPanel.tuning.saveFailed'))) }
    finally { setSavingKey('') }
  }
  const save = (key: string, input: InteractiveStoryUpdateInput) => { if (onUpdate) void runSave(key, () => onUpdate(input)) }

  const updateModule = (key: string, idKey: ModuleIDKey, disabledKey: ModuleDisabledKey, value: string, extra?: (nextID: string) => InteractiveStoryUpdateInput, rebuildState = false) => {
    const nextRefs = cloneModuleRefs(refs)
    nextRefs[idKey] = value; nextRefs[disabledKey] = false
    const input: InteractiveStoryUpdateInput = { module_refs: nextRefs, ...(extra?.(value) || {}) }
    if (rebuildState && !structureLocked && story?.state_schema_policy) input.state_schema_policy = story.state_schema_policy
    save(key, input)
  }

  const planningOptions = useMemo(() => planningTemplates.map((i) => ({ id: i.id, label: gamePlanningTemplateName(i, t) })), [planningTemplates, t])
  const imageOptions = useMemo(() => imagePresets.map(moduleSelectOption), [imagePresets])
  const ruleOptions = useMemo(() => ruleSystems.map(moduleSelectOption), [ruleSystems])
  const stateOptions = useMemo(() => actorStates.map(moduleSelectOption), [actorStates])

  return (
    <div className="director-console__scroll h-full min-h-0 overflow-y-auto px-2.5 py-2.5">
      <SortableControlSections>
        <StoryNarrativeStyleControls key="narrative" story={story} tellers={tellers} onUpdate={onUpdate} onOpenPresets={onOpenPresets} />
        <ControlSection key="agent" icon={<Bot className="size-4" />} title={t('directorPanel.tuning.agent.title')} action={<TuningLinkButton label={t('directorPanel.tuning.editPlanning')} onClick={onOpenPresets} />}>
          <TuningRow title={t('directorPanel.tuning.agent.planningTemplate')} busy={savingKey === 'planning-template'}>
            <TuningSelect value={story?.planning_template_id || 'default'} options={planningOptions} label={t('directorPanel.tuning.agent.planningTemplate')} disabled={!story || !onPlanningTemplateChange || Boolean(savingKey)} onChange={(id) => { if (onPlanningTemplateChange && id !== story?.planning_template_id) void runSave('planning-template', () => onPlanningTemplateChange(id)) }} />
          </TuningRow>
          <TuningRow title={t('directorPanel.tuning.agent.planning')} busy={savingKey === 'planning'}>
            <Switch checked={story?.planning_mode === 'enabled'} disabled={disabled} aria-label={t('directorPanel.tuning.agent.planning')} onCheckedChange={(en) => save('planning', { planning_mode: en ? 'enabled' : 'disabled' })} />
          </TuningRow>
          <EventPackagesRow refs={refs} options={eventPackages} busy={savingKey === 'events'} disabled={disabled} onChange={(event_package_ids, event_packages_disabled) => save('events', { module_refs: { ...cloneModuleRefs(refs), event_package_ids, event_packages_disabled } })} />
          <TuningRow title={t('directorPanel.tuning.agent.replyLength')} busy={savingKey === 'reply-length'}>
            <ReplyLengthSetting value={story?.reply_target_chars || 2000} label={t('directorPanel.tuning.agent.replyLength')} disabled={disabled} onCommit={(reply_target_chars) => save('reply-length', { reply_target_chars })} />
          </TuningRow>
          <TuningRow title={t('directorPanel.tuning.agent.choiceCount')} busy={savingKey === 'choice-count'}>
            <NumberSettingInput value={story?.choice_count || 5} min={MIN_INTERACTIVE_CHOICE_COUNT} max={MAX_INTERACTIVE_CHOICE_COUNT} label={t('directorPanel.tuning.agent.choiceCount')} disabled={disabled} onCommit={(choice_count) => save('choice-count', { choice_count })} />
          </TuningRow>
        </ControlSection>
        <ControlSection key="checks" icon={<Dices className="size-4" />} title={t('directorPanel.tuning.check.title')}>
          <CheckTuningRows
            refs={refs} checkSettings={checkSettings} ruleOptions={ruleOptions} disabled={disabled} structureLocked={structureLocked} savingKey={savingKey}
            onToggleEnabled={(en) => { const next = cloneModuleRefs(refs); next.rule_system_disabled = !en; if (en && !next.rule_system_id) next.rule_system_id = ruleSystems[0]?.id || 'default'; save('checks-enabled', { module_refs: next }) }}
            onRuleSystemChange={(v) => updateModule('rule-system', 'rule_system_id', 'rule_system_disabled', v, undefined, true)}
            onCheckSettingsChange={(key, check_settings) => save(key, { check_settings })}
          />
        </ControlSection>
        <ControlSection key="image" icon={<ImagePlus className="size-4" />} title={t('directorPanel.tuning.image.title')} action={<TuningLinkButton label={t('directorPanel.tuning.image.configure')} onClick={() => requestSettingsSection('image')} />}>
          {imageConfigured && (
            <ImageTuningRows
              refs={refs} imageSettings={imageSettings} imageOptions={imageOptions} disabled={disabled} savingKey={savingKey}
              onImageSettingsChange={(key, image_settings) => save(key, { image_settings })}
              onPresetChange={(v) => updateModule('image-preset', 'image_preset_id', 'image_preset_disabled', v, (id) => ({ image_settings: { ...imageSettings, preset_id: id } }))}
            />
          )}
        </ControlSection>
        <StoryPresentationControls key="presentation" currentTurn={currentTurn} onPresentationChange={onPresentationChange} presentationDisabled={presentationDisabled} projectId={projectId} value={story?.presentation_settings} disabled={disabled} onChange={(presentation_settings) => save('presentation_settings', { presentation_settings })} />
        <StorySpeechControls key="speech" story={story} disabled={disabled} onChange={(speech_settings) => save('speech_settings', { speech_settings })} />
        <ControlSection key="state" icon={<UserRound className="size-4" />} title={t('directorPanel.tuning.state.title')}>
          <ModuleSelectRow label={t('directorPanel.tuning.state.system')} value={String(refs.actor_state_id || '')} moduleDisabled={Boolean(refs.actor_state_disabled)} options={stateOptions} busy={savingKey === 'state-system'} disabled={disabled || structureLocked} locked={structureLocked} onChange={(v) => updateModule('state-system', 'actor_state_id', 'actor_state_disabled', v, undefined, true)} />
          <TuningRow title={t('directorPanel.tuning.state.display')}><StateDisplayPreferenceMenu value={stateDisplayPreference} onChange={onStateDisplayPreferenceChange} /></TuningRow>
        </ControlSection>
      </SortableControlSections>
    </div>
  )
}

interface NarrativeStyleProps {
  story?: StorySummary; tellers: Teller[]; onUpdate?: (input: InteractiveStoryUpdateInput) => void | Promise<void>; onOpenPresets?: () => void
}

export function StoryNarrativeStyleControls(props: NarrativeStyleProps) {
  const teller = resolveNarrativeStyle(props.tellers, props.story?.story_teller_id)
  return <NarrativeStyleControlsInner key={`${props.story?.id}:${teller?.id}`} {...props} teller={teller} />
}

function NarrativeStyleControlsInner({ story, tellers, teller, onUpdate, onOpenPresets }: NarrativeStyleProps & { teller?: Teller }) {
  const { t } = useTranslation()
  const [slots, setSlots] = useState(story?.narrative_style_overrides?.slots ?? {})
  const slotsRef = useRef(slots)
  const laneRef = useRef<AutoSaveQueue<StoryNarrativeStyleOverrides['slots']> | null>(null)
  const [status, setStatus] = useState<AutosaveStatus>('saved')
  const [search, setSearch] = useState('')
  const [onlyEnabled, setOnlyEnabled] = useState(false)
  const [busy, setBusy] = useState(false)
  const [saveAsName, setSaveAsName] = useState<string | null>(null)
  const disabled = !story || !teller || !onUpdate || busy
  const styleEnabled = !story?.module_refs?.narrative_style_disabled
  const effectiveSlots = (teller?.slots ?? []).map((s) => ({ ...s, ...slots[s.id] }))
  const visibleSlots = effectiveSlots.filter((s) => (!onlyEnabled || s.enabled) && s.name.toLocaleLowerCase().includes(search.toLocaleLowerCase()))
  const customized = Object.keys(slots).length > 0

  const reportError = (error: unknown) => {
    console.error('[story-narrative-style] Failed to save story rules', { storyId: story?.id, styleId: teller?.id, error })
    toast.error(errorMessage(error, t('directorPanel.tuning.saveFailed')))
  }

  useEffect(() => {
    if (!story || !teller || !onUpdate) return
    const lane = createAutoSaveQueue<StoryNarrativeStyleOverrides['slots']>({
      delayMs: 500, save: async ({ value }) => { await onUpdate({ narrative_style_overrides: { style_id: teller.id, slots: value } }) }, onError: (_, error) => reportError(error),
    })
    lane.reset(`${story.id}:${teller.id}`)
    laneRef.current = lane
    const unsub = lane.subscribe(() => setStatus(lane.getSnapshot().status))
    return () => { unsub(); void lane.dispose('flush').catch(reportError) }
  }, [])

  useEffect(() => {
    if (laneRef.current?.hasWork()) return
    const next = story?.narrative_style_overrides?.slots ?? {}
    slotsRef.current = next; setSlots(next)
  }, [story?.narrative_style_overrides, status])

  const changeSlots = (next: StoryNarrativeStyleOverrides['slots']) => { slotsRef.current = next; setSlots(next); laneRef.current?.edit(next) }
  const changeRule = (id: string, patch: { enabled?: boolean; content?: string }) => {
    const original = teller?.slots.find((s) => s.id === id)
    if (!original) return
    const next = { ...slotsRef.current[id], ...patch }
    if (next.enabled === original.enabled) delete next.enabled
    if (next.content === original.content) delete next.content
    const updated = { ...slotsRef.current }
    if (Object.keys(next).length) updated[id] = next; else delete updated[id]
    changeSlots(updated)
  }
  const afterSave = async (action: () => void | Promise<void>) => {
    setBusy(true)
    try { await laneRef.current?.flush(); if (laneRef.current?.getSnapshot().status !== 'error') await action() }
    catch (error) { reportError(error) } finally { setBusy(false) }
  }
  const saveAs = () => void afterSave(async () => {
    if (!teller || !saveAsName?.trim()) return
    const saved = await createInteractiveTeller({
      id: `style-${crypto.randomUUID()}`, name: saveAsName.trim(), description: teller.description,
      slots: effectiveSlots, style_refs: teller.style_refs, style_rules: teller.style_rules, context_policy: teller.context_policy,
    })
    const state = useInteractiveStore.getState()
    state.setTellers([...state.tellers, saved])
    setSaveAsName(null)
    toast.success(t('narrativeStyle.import.saved', { name: saved.name }))
  })

  return (
    <ControlSection
      icon={<SlidersHorizontal className="size-4" />} title={t('directorPanel.tuning.agent.narrativeStyle')}
      action={
        <DropdownMenu>
          <DropdownMenuTrigger asChild><Button variant="ghost" size="icon-xs" aria-label={t('narrativeStyle.story.actions')} disabled={disabled}><MoreHorizontal /></Button></DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuGroup>
              <DropdownMenuItem disabled={!customized} onSelect={() => { changeSlots({}); void laneRef.current?.flush().catch(reportError) }}>{t('narrativeStyle.story.reset')}</DropdownMenuItem>
              <DropdownMenuItem onSelect={() => setSaveAsName(t('narrativeStyle.story.copyName', { name: teller ? narrativeStyleName(teller, t) : '' }))}>{t('narrativeStyle.story.saveAs')}</DropdownMenuItem>
            </DropdownMenuGroup>
            <DropdownMenuSeparator />
            <DropdownMenuGroup>
              <DropdownMenuItem disabled={!onOpenPresets} onSelect={() => void afterSave(() => onOpenPresets?.())}>{t('narrativeStyle.story.manage')}</DropdownMenuItem>
            </DropdownMenuGroup>
          </DropdownMenuContent>
        </DropdownMenu>
      }
      summary={
        <div className="flex min-w-0 items-center gap-2 px-2.5 py-2">
          <Select value={teller?.id ?? ''} onValueChange={(id) => void afterSave(() => onUpdate?.({ story_teller_id: id, module_refs: { ...story?.module_refs, narrative_style_id: id, narrative_style_disabled: false } }))} disabled={disabled}>
            <SelectTrigger size="sm" className="min-w-0 flex-1" aria-label={t('directorPanel.tuning.agent.narrativeStyle')}><SelectValue /></SelectTrigger>
            <SelectContent><SelectGroup>{tellers.map((item) => <SelectItem key={item.id} value={item.id}>{narrativeStyleName(item, t)}</SelectItem>)}</SelectGroup></SelectContent>
          </Select>
          <Switch aria-label={t('narrativeStyle.story.enabled')} checked={styleEnabled} disabled={disabled} onCheckedChange={(en) => void afterSave(() => onUpdate?.({ module_refs: { ...story?.module_refs, narrative_style_disabled: !en } }))} />
        </div>
      }
    >
      <div className="flex min-w-0 flex-col gap-2 p-2.5">
        <div className="flex flex-wrap items-center justify-between gap-1">
          <Badge variant="outline">{t(`narrativeStyle.story.${customized ? 'customized' : 'scope'}`)}</Badge>
          <AutosaveStatusIndicator status={status} showSavedLabel={false} onRetry={() => laneRef.current?.flush()} />
        </div>
        <Input aria-label={t('narrativeStyle.import.search')} placeholder={t('narrativeStyle.import.search')} value={search} onChange={(e) => setSearch(e.target.value)} />
        <label className="flex items-center gap-2 text-xs text-muted-foreground"><Checkbox checked={onlyEnabled} onCheckedChange={(c) => setOnlyEnabled(c === true)} />{t('narrativeStyle.story.onlyEnabled')}</label>
        <Accordion type="single" collapsible className="max-h-80 min-w-0 overflow-y-auto">
          {visibleSlots.map((slot) => (
            <AccordionItem key={slot.id} value={slot.id}>
              <div className="flex items-center gap-2">
                <AccordionTrigger className="min-w-0 flex-1 text-xs" aria-label={slot.name}><span className="min-w-0 break-words [overflow-wrap:anywhere]">{slot.name}</span></AccordionTrigger>
                <Switch aria-label={slot.name} checked={slot.enabled} disabled={disabled} onCheckedChange={(en) => { changeRule(slot.id, { enabled: en }); void laneRef.current?.flush().catch(reportError) }} />
              </div>
              <AccordionContent><Textarea aria-label={t('narrativeStyle.story.ruleContent', { name: slot.name })} className="min-h-40 text-xs" value={slot.content} disabled={disabled} onChange={(e) => changeRule(slot.id, { content: e.target.value })} onBlur={() => void laneRef.current?.flush().catch(reportError)} /></AccordionContent>
            </AccordionItem>
          ))}
        </Accordion>
        {!visibleSlots.length && <Empty className="p-3"><EmptyDescription>{t('narrativeStyle.import.noMatches')}</EmptyDescription></Empty>}
        <span className="text-xs text-muted-foreground">{t('narrativeStyle.story.nextGeneration')}</span>
      </div>
      <Dialog open={saveAsName !== null} onOpenChange={(open) => { if (!open && !busy) setSaveAsName(null) }}>
        <DialogContent aria-describedby={undefined}>
          <DialogHeader><DialogTitle>{t('narrativeStyle.story.saveAs')}</DialogTitle></DialogHeader>
          <Field><FieldLabel htmlFor="story-style-name">{t('narrativeStyle.import.name')}</FieldLabel><Input id="story-style-name" value={saveAsName ?? ''} disabled={busy} onChange={(e) => setSaveAsName(e.target.value)} /></Field>
          <DialogFooter><Button variant="outline" disabled={busy} onClick={() => setSaveAsName(null)}>{t('common.cancel')}</Button><Button disabled={busy || !saveAsName?.trim()} onClick={saveAs}>{t('common.save')}</Button></DialogFooter>
        </DialogContent>
      </Dialog>
    </ControlSection>
  )
}
