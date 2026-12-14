import { Bot, Dices, ImagePlus, UserRound } from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import { CustomAgentSelect } from '@/features/agents/CustomAgentSelect'
import { fetchSettings } from '@/features/settings/api'
import { buildModelProfileOptions } from '@/features/settings/model-profile-options'
import { THINKING_LEVELS, type ThinkingLevel } from '@/features/settings/thinking-levels'
import type { LayeredSettings } from '@/features/settings/types'
import { narrativeStyleName } from '../../narrative-style'
import { MAX_INTERACTIVE_CHOICE_COUNT, MIN_INTERACTIVE_CHOICE_COUNT } from '../../opening'
import type { ImagePreset, StoryCheckSettings, StoryDirectorModuleRefs, StoryImageSettings, StoryStateSchemaMode, Teller } from '../../types'
import { ReplyLengthSetting } from '../director-console/ReplyLengthSetting'
import {
  CheckTuningRows, cloneModuleRefs, ControlSection, EventPackagesRow, ImageTuningRows,
  ModuleSelectRow, moduleSelectOption, NumberSettingInput, TuningLinkButton, TuningRow, TuningSelect,
  useStoryModuleCatalog, type ModuleDisabledKey, type ModuleIDKey, type TuningSelectOption,
} from '../director-console/StoryTuningControls'

export interface StorySetupSettings {
  customAgentId: string
  modelProfileId: string
  thinkingLevel: ThinkingLevel
  planningEnabled: boolean
  moduleRefs: StoryDirectorModuleRefs
  replyTargetChars: number
  choiceCount: number
  imageSettings: StoryImageSettings
  checkSettings: StoryCheckSettings
  stateSchemaMode: StoryStateSchemaMode
}

interface StorySetupAdvancedProps {
  planningControl: ReactNode
  presentationControl: ReactNode
  projectId: string
  newStory: boolean
  tellers: Teller[]
  imagePresets: ImagePreset[]
  value: StorySetupSettings
  onChange: (value: StorySetupSettings) => void
  runtimeConfigLoading?: boolean
  runtimeConfigPending?: boolean
  runtimeConfigError?: string | null
  onRuntimeConfigReload?: () => void
  onOpenPresets?: () => void
}

export function StorySetupAdvanced({
  planningControl, presentationControl, projectId, newStory, tellers, imagePresets, value, onChange,
  runtimeConfigLoading = false, runtimeConfigPending = false, runtimeConfigError, onRuntimeConfigReload, onOpenPresets,
}: StorySetupAdvancedProps) {
  const { t } = useTranslation()
  const { eventPackages, ruleSystems, actorStates } = useStoryModuleCatalog('story-setup')
  const [modelCatalog, setModelCatalog] = useState<LayeredSettings | null>(null)
  const [modelCatalogLoading, setModelCatalogLoading] = useState(true)
  const [modelCatalogFailed, setModelCatalogFailed] = useState(false)
  const modelCatalogRequestRef = useRef(0)
  const refs = value.moduleRefs

  const loadModelCatalog = useCallback(() => {
    const request = ++modelCatalogRequestRef.current
    setModelCatalogLoading(true)
    setModelCatalogFailed(false)
    void fetchSettings()
      .then((settings) => { if (request === modelCatalogRequestRef.current) setModelCatalog(settings) })
      .catch((error) => {
        if (request !== modelCatalogRequestRef.current) return
        console.error('[story-setup] Failed to load model profiles', error)
        setModelCatalogFailed(true)
      })
      .finally(() => { if (request === modelCatalogRequestRef.current) setModelCatalogLoading(false) })
  }, [])

  useEffect(() => {
    loadModelCatalog()
    return () => { modelCatalogRequestRef.current += 1 }
  }, [loadModelCatalog])

  const narrativeOptions = useMemo(() => tellers.map((item) => ({ id: item.id, label: narrativeStyleName(item, t) })), [t, tellers])
  const imageOptions = useMemo(() => imagePresets.map(moduleSelectOption), [imagePresets])
  const ruleOptions = useMemo(() => ruleSystems.map(moduleSelectOption), [ruleSystems])
  const stateOptions = useMemo(() => actorStates.map(moduleSelectOption), [actorStates])
  const modelOptions = useMemo<TuningSelectOption[]>(() => {
    const options = buildModelProfileOptions(modelCatalog, t).map(({ id, label }) => ({ id, label }))
    const currentID = value.modelProfileId.trim()
    if (currentID && !options.some((o) => o.id === currentID)) options.unshift({ id: currentID, label: currentID })
    return options
  }, [modelCatalog, t, value.modelProfileId])

  const runtimeUnavailable = runtimeConfigLoading || runtimeConfigPending || Boolean(runtimeConfigError)
  const modelUnavailable = runtimeUnavailable || modelCatalogLoading || modelCatalogFailed
  const modelDescription = runtimeConfigError
    ? t('storyPicker.setup.model.loadFailed')
    : modelCatalogFailed ? t('storyPicker.setup.model.catalogFailed')
    : runtimeConfigLoading ? t('storyPicker.setup.model.loading')
    : t('storyPicker.setup.model.description')

  const patch = (next: Partial<StorySetupSettings>) => onChange({ ...value, ...next })
  const updateModule = (idKey: ModuleIDKey, disabledKey: ModuleDisabledKey, selected: string) => {
    const next = cloneModuleRefs(refs)
    next[idKey] = selected
    next[disabledKey] = false
    patch(idKey === 'image_preset_id'
      ? { moduleRefs: next, imageSettings: { ...value.imageSettings, preset_id: String(next[idKey] || '') } }
      : { moduleRefs: next })
  }

  return (
    <div className="grid gap-3 lg:grid-cols-2">
      <div className="flex min-w-0 flex-col gap-3">
        {planningControl}
        <ControlSection icon={<Bot className="size-4" />} title={t('directorPanel.tuning.agent.title')} action={<TuningLinkButton label={t('directorPanel.tuning.editPresets')} onClick={onOpenPresets} />}>
          {newStory ? (
            <TuningRow title={t('agents.custom.select')} description={t('agents.custom.switchNote')}>
              <CustomAgentSelect projectId={projectId} runtimeKind="interactive_story" value={value.customAgentId} onValueChange={(id) => patch({ customAgentId: id || '' })} className="director-control-select h-7 w-[min(10rem,60cqw)]" />
            </TuningRow>
          ) : null}
          <TuningRow title={t('storyPicker.setup.model.profile')} description={modelDescription} busy={runtimeConfigLoading || modelCatalogLoading} disabled={modelUnavailable}>
            {runtimeConfigError || modelCatalogFailed ? (
              <Button type="button" variant="ghost" size="xs" onClick={() => { if (runtimeConfigError) onRuntimeConfigReload?.(); if (modelCatalogFailed) loadModelCatalog() }}>
                {t('common.retry')}
              </Button>
            ) : (
              <TuningSelect value={value.modelProfileId} options={modelOptions} label={t('storyPicker.setup.model.profile')} disabled={modelUnavailable} onChange={(modelProfileId) => patch({ modelProfileId })} />
            )}
          </TuningRow>
          <TuningRow title={t('storyPicker.setup.model.thinking')} disabled={runtimeUnavailable}>
            <TuningSelect
              value={value.thinkingLevel}
              options={THINKING_LEVELS.map((l) => ({ id: l, label: t(`chat.modelProfile.thinking.${l}`) }))}
              label={t('storyPicker.setup.model.thinking')} disabled={runtimeUnavailable}
              onChange={(thinkingLevel) => patch({ thinkingLevel: thinkingLevel as ThinkingLevel })}
            />
          </TuningRow>
          <TuningRow title={t('directorPanel.tuning.agent.planning')}>
            <Switch checked={value.planningEnabled} aria-label={t('directorPanel.tuning.agent.planning')} onCheckedChange={(planningEnabled) => patch({ planningEnabled })} />
          </TuningRow>
          <ModuleSelectRow
            label={t('directorPanel.tuning.agent.narrativeStyle')} value={String(refs.narrative_style_id || '')}
            moduleDisabled={Boolean(refs.narrative_style_disabled)} options={narrativeOptions}
            onChange={(s) => updateModule('narrative_style_id', 'narrative_style_disabled', s)}
          />
          <EventPackagesRow
            refs={refs} options={eventPackages}
            onChange={(event_package_ids, event_packages_disabled) => patch({ moduleRefs: { ...cloneModuleRefs(refs), event_package_ids, event_packages_disabled } })}
          />
          <TuningRow title={t('directorPanel.tuning.agent.replyLength')}>
            <ReplyLengthSetting value={value.replyTargetChars} label={t('directorPanel.tuning.agent.replyLength')} onCommit={(replyTargetChars) => patch({ replyTargetChars })} />
          </TuningRow>
          <TuningRow title={t('directorPanel.tuning.agent.choiceCount')}>
            <NumberSettingInput value={value.choiceCount} min={MIN_INTERACTIVE_CHOICE_COUNT} max={MAX_INTERACTIVE_CHOICE_COUNT} label={t('directorPanel.tuning.agent.choiceCount')} onCommit={(choiceCount) => patch({ choiceCount })} />
          </TuningRow>
        </ControlSection>
        <ControlSection icon={<ImagePlus className="size-4" />} title={t('directorPanel.tuning.image.title')}>
          <ImageTuningRows
            refs={refs} imageSettings={value.imageSettings} imageOptions={imageOptions}
            onImageSettingsChange={(_, imageSettings) => patch({ imageSettings })}
            onPresetChange={(s) => updateModule('image_preset_id', 'image_preset_disabled', s)}
          />
        </ControlSection>
      </div>
      <div className="flex min-w-0 flex-col gap-3">
        {presentationControl}
        <ControlSection icon={<Dices className="size-4" />} title={t('directorPanel.tuning.check.title')}>
          <CheckTuningRows
            refs={refs} checkSettings={value.checkSettings} ruleOptions={ruleOptions}
            onToggleEnabled={(en) => {
              const next = cloneModuleRefs(refs)
              next.rule_system_disabled = !en
              if (en && !next.rule_system_id) next.rule_system_id = String(ruleSystems[0]?.id || 'default')
              patch({ moduleRefs: next })
            }}
            onRuleSystemChange={(s) => updateModule('rule_system_id', 'rule_system_disabled', s)}
            onCheckSettingsChange={(_, checkSettings) => patch({ checkSettings })}
          />
        </ControlSection>
        <ControlSection icon={<UserRound className="size-4" />} title={t('directorPanel.tuning.state.title')}>
          <ModuleSelectRow
            label={t('directorPanel.tuning.state.system')} value={String(refs.actor_state_id || '')}
            moduleDisabled={Boolean(refs.actor_state_disabled)} options={stateOptions} disabled={value.stateSchemaMode === 'generate'}
            onChange={(s) => updateModule('actor_state_id', 'actor_state_disabled', s)}
          />
          <TuningRow title={t('storyPicker.setup.stateSchema.title')} description={t('storyPicker.setup.stateSchema.description')}>
            <TuningSelect
              value={value.stateSchemaMode}
              options={(['adapt_template', 'fixed_template', 'generate'] as const).map((m) => ({ id: m, label: t(`storyPicker.setup.stateSchema.${m}.title`) }))}
              label={t('storyPicker.setup.stateSchema.title')}
              onChange={(mode) => {
                const next = cloneModuleRefs(refs)
                next.actor_state_disabled = mode === 'generate'
                patch({ stateSchemaMode: mode as StoryStateSchemaMode, moduleRefs: next })
              }}
            />
          </TuningRow>
        </ControlSection>
      </div>
    </div>
  )
}
