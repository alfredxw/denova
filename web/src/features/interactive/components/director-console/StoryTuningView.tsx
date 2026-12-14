import { useMemo, useState } from 'react'
import { Bot, Dices, ImagePlus, UserRound } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { errorMessage } from '@/lib/error-diagnostics'
import { toast } from '@/lib/toast'
import { Switch } from '@/components/ui/switch'
import { useImageModelConfigured } from '@/features/settings/use-image-model-configured'
import { requestSettingsSection } from '@/features/onboarding/events'
import { normalizeStoryCheckSettings } from '../../check-settings'
import { gamePlanningTemplateName } from '../../game-planning'
import { normalizeStoryImageSettings } from '../../image-settings'
import { MAX_INTERACTIVE_CHOICE_COUNT, MIN_INTERACTIVE_CHOICE_COUNT } from '../../opening'
import type {
  GamePlanningTemplate, ImagePreset, InteractiveStoryUpdateInput, StoryDirectorModuleRefs,
  StorySummary, Teller, TurnEvent, TurnPresentationPatch,
} from '../../types'
import { StateDisplayPreferenceMenu } from '../story-state/StateDisplayPreferenceMenu'
import type { StoryStateDisplayPreference } from '../story-state/display-preference'
import { ReplyLengthSetting } from './ReplyLengthSetting'
import { SortableControlSections } from './SortableControlSections'
import { StoryNarrativeStyleControls } from './StoryNarrativeStyleControls'
import { StoryPresentationControls } from './StoryPresentationControls'
import { StorySpeechControls } from './StorySpeechControls'
import {
  CheckTuningRows, cloneModuleRefs, ControlSection, EventPackagesRow, ImageTuningRows,
  ModuleSelectRow, moduleSelectOption, NumberSettingInput, TuningLinkButton, TuningRow, TuningSelect,
  useStoryModuleCatalog, type ModuleDisabledKey, type ModuleIDKey,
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
    try {
      await action()
    } catch (error) {
      console.error('[story-console] Failed to update story tuning', { storyId: story.id, key, error })
      toast.error(errorMessage(error, t('directorPanel.tuning.saveFailed')))
    } finally {
      setSavingKey('')
    }
  }

  const save = (key: string, input: InteractiveStoryUpdateInput) => {
    if (onUpdate) void runSave(key, () => onUpdate(input))
  }

  const updateModule = (
    key: string, idKey: ModuleIDKey, disabledKey: ModuleDisabledKey, value: string,
    extra?: (nextID: string) => InteractiveStoryUpdateInput, rebuildState = false,
  ) => {
    const nextRefs = cloneModuleRefs(refs)
    nextRefs[idKey] = value
    nextRefs[disabledKey] = false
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
            <TuningSelect
              value={story?.planning_template_id || 'default'} options={planningOptions}
              label={t('directorPanel.tuning.agent.planningTemplate')}
              disabled={!story || !onPlanningTemplateChange || Boolean(savingKey)}
              onChange={(templateId) => {
                if (onPlanningTemplateChange && templateId !== story?.planning_template_id) void runSave('planning-template', () => onPlanningTemplateChange(templateId))
              }}
            />
          </TuningRow>
          <TuningRow title={t('directorPanel.tuning.agent.planning')} busy={savingKey === 'planning'}>
            <Switch checked={story?.planning_mode === 'enabled'} disabled={disabled} aria-label={t('directorPanel.tuning.agent.planning')} onCheckedChange={(en) => save('planning', { planning_mode: en ? 'enabled' : 'disabled' })} />
          </TuningRow>
          <EventPackagesRow
            refs={refs} options={eventPackages} busy={savingKey === 'events'} disabled={disabled}
            onChange={(event_package_ids, event_packages_disabled) => save('events', { module_refs: { ...cloneModuleRefs(refs), event_package_ids, event_packages_disabled } })}
          />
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
            onToggleEnabled={(en) => {
              const nextRefs = cloneModuleRefs(refs)
              nextRefs.rule_system_disabled = !en
              if (en && !nextRefs.rule_system_id) nextRefs.rule_system_id = ruleSystems[0]?.id || 'default'
              save('checks-enabled', { module_refs: nextRefs })
            }}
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
          <ModuleSelectRow
            label={t('directorPanel.tuning.state.system')} value={String(refs.actor_state_id || '')} moduleDisabled={Boolean(refs.actor_state_disabled)}
            options={stateOptions} busy={savingKey === 'state-system'} disabled={disabled || structureLocked} locked={structureLocked}
            onChange={(v) => updateModule('state-system', 'actor_state_id', 'actor_state_disabled', v, undefined, true)}
          />
          <TuningRow title={t('directorPanel.tuning.state.display')}>
            <StateDisplayPreferenceMenu value={stateDisplayPreference} onChange={onStateDisplayPreferenceChange} />
          </TuningRow>
        </ControlSection>
      </SortableControlSections>
    </div>
  )
}
