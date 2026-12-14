import { useId, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Images } from 'lucide-react'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import type { StageCharacterLayout } from '@/features/settings/types'
import { Switch } from '@/components/ui/switch'
import { Slider } from '@/components/ui/slider'
import { Field, FieldTitle } from '@/components/ui/field'
import { patchProjectSettings, patchSettings, type SettingsPatch } from '@/features/settings/api'
import { useLoreLensPreferences } from '@/features/lore/lore-lens-preferences'
import { toast } from '@/lib/toast'
import { visibleStoryPresentation } from '../../presentation'
import { StoryMaterialSelect } from './StoryMaterialSelect'
import type { PresentationMaterial, StoryPresentationSettings, TurnEvent, TurnPresentationPatch } from '../../types'
import { useStagePreferences } from '../story-stage/use-stage-preferences'
import { ControlSection, NumberSettingInput, TuningRow, TuningSelect } from './StoryTuningControls'

const patchUserDisplay = (projectId: string | undefined, changes: SettingsPatch) =>
  projectId ? patchProjectSettings(projectId, 'user', changes) : patchSettings('user', changes)

interface StoryPresentationControlsProps {
  projectId?: string
  value?: StoryPresentationSettings
  disabled: boolean
  onChange: (settings: StoryPresentationSettings) => void
  currentTurn?: TurnEvent
  onPresentationChange?: (turnId: string, patch: TurnPresentationPatch) => Promise<void>
  presentationDisabled?: boolean
}

export function StoryPresentationControls({
  projectId, value, disabled, onChange, currentTurn, onPresentationChange, presentationDisabled = false,
}: StoryPresentationControlsProps) {
  const { t } = useTranslation()
  const { theme, scrimOpacity, textOutline, textMaxWidth, lineHeight, characterLayout, characterSize } = useStagePreferences(projectId || '')
  const { preferences: loreLensPreferences, update: updateLoreLens } = useLoreLensPreferences()
  const [savingPref, setSavingPref] = useState(false)
  const [savingPresentation, setSavingPresentation] = useState(false)

  const savePref = async (changes: SettingsPatch) => {
    setSavingPref(true)
    try {
      await patchUserDisplay(projectId, changes)
      console.info('[story-presentation] user display preference saved', changes)
    } catch (error) {
      console.warn('[story-presentation] failed to save user display preference', { changes, error })
      toast.error(t('storyStage.presentation.saveFailed'))
    } finally {
      setSavingPref(false)
    }
  }

  const changeCurrentPresentation = async (layer: 'background' | 'ambient', material?: PresentationMaterial) => {
    if (!currentTurn || !onPresentationChange) return
    setSavingPresentation(true)
    try {
      await onPresentationChange(currentTurn.id, { [layer]: material ?? null })
    } catch (error) {
      console.warn('[story-presentation] failed to change current presentation', error)
      toast.error(t('storyStage.presentation.updateFailed'))
    } finally {
      setSavingPresentation(false)
    }
  }

  const settings = { background: true, characters: true, ambient: false, ...value }
  return (
    <ControlSection icon={<Images className="size-4" />} title={t('storyStage.presentation.title')}>
      {(['background', 'ambient'] as const).map((layer) => (
        <StoryMaterialSelect
          key={layer} layer={layer} projectId={projectId}
          value={visibleStoryPresentation(currentTurn?.turn_result?.presentation, settings)[layer]}
          disabled={disabled || savingPresentation || (!!currentTurn && (presentationDisabled || !onPresentationChange))}
          onChange={(material) => {
            if (currentTurn) void changeCurrentPresentation(layer, material)
            else onChange({ ...settings, [layer === 'background' ? 'default_background' : 'default_ambient']: material })
          }}
        />
      ))}
      {(['ambient', 'background', 'characters'] as const).map((key) => (
        <TuningRow key={key} title={t(`storyStage.presentation.${key}`)}>
          <Switch aria-label={t(`storyStage.presentation.${key}`)} checked={settings[key]} disabled={disabled} onCheckedChange={(checked) => onChange({ ...settings, [key]: checked })} />
        </TuningRow>
      ))}
      <Field className="director-control-row min-w-0 gap-2 px-2.5 py-2">
        <FieldTitle>{t('storyStage.presentation.characterLayout')}</FieldTitle>
        <ToggleGroup
          type="single" variant="outline" size="sm" className="w-full flex-wrap" disabled={savingPref}
          aria-label={t('storyStage.presentation.characterLayout')} value={characterLayout}
          onValueChange={(v) => { if (v) void savePref({ interactive_stage_character_layout: v as StageCharacterLayout }) }}
        >
          {(['center', 'left', 'right', 'sides'] as const).map((layout) => (
            <ToggleGroupItem key={layout} value={layout}>{t(`storyStage.presentation.layout.${layout}`)}</ToggleGroupItem>
          ))}
        </ToggleGroup>
      </Field>
      <StageDisplaySlider projectId={projectId} setting="interactive_stage_character_size" label={t('storyStage.presentation.characterSize')} value={characterSize} min={0.4} />
      <StageDisplayNumber projectId={projectId} setting="interactive_stage_text_max_width" label={t('storyStage.presentation.textMaxWidth')} value={textMaxWidth} min={480} max={1600} />
      <StageDisplayNumber projectId={projectId} setting="interactive_stage_line_height" label={t('storyStage.presentation.lineHeight')} value={lineHeight} min={1.35} max={2.4} step={0.01} />
      <TuningRow title={t('storyStage.presentation.theme')}>
        <TuningSelect
          label={t('storyStage.presentation.theme')} value={theme ?? 'app'} disabled={savingPref}
          options={[
            { id: 'app', label: t('storyStage.presentation.followAppTheme') },
            { id: 'light', label: t('settings.theme.light') },
            { id: 'dark', label: t('settings.theme.dark') },
          ]}
          onChange={(v) => void savePref({ interactive_stage_theme: v === 'light' || v === 'dark' ? v : null })}
        />
      </TuningRow>
      <TuningRow title={t('storyStage.presentation.textOutline')}>
        <Switch aria-label={t('storyStage.presentation.textOutline')} checked={textOutline} disabled={savingPref} onCheckedChange={(checked) => void savePref({ interactive_stage_text_outline: checked })} />
      </TuningRow>
      <TuningRow title={t('storyStage.presentation.loreLens')}>
        <Switch aria-label={t('storyStage.presentation.loreLens')} checked={loreLensPreferences.loreLensEnabled} onCheckedChange={(loreLensEnabled) => updateLoreLens({ loreLensEnabled })} />
      </TuningRow>
      <StageDisplaySlider projectId={projectId} setting="interactive_stage_scrim_opacity" label={t('storyStage.presentation.scrim')} value={scrimOpacity} min={0} />
    </ControlSection>
  )
}

function StageDisplayNumber({ projectId, setting, label, value, min, max, step }: {
  projectId?: string
  setting: 'interactive_stage_text_max_width' | 'interactive_stage_line_height'
  label: string; value: number; min: number; max: number; step?: number
}) {
  const { t } = useTranslation()
  const [draft, setDraft] = useState<number>()
  const [saving, setSaving] = useState(false)
  const save = async (next: number) => {
    setDraft(next); setSaving(true)
    try {
      const saved = await patchUserDisplay(projectId, { [setting]: next })
      setDraft(projectId ? undefined : saved.effective[setting] ?? next)
      console.info('[story-presentation] user display preference saved', { setting, value: next })
    } catch (error) {
      console.warn('[story-presentation] failed to save user display preference', { setting, error })
      toast.error(t('storyStage.presentation.saveFailed'))
      setDraft(undefined)
    } finally {
      setSaving(false)
    }
  }
  return (
    <TuningRow title={label}>
      <NumberSettingInput label={label} value={draft ?? value} min={min} max={max} step={step} disabled={saving} onCommit={(next) => void save(next)} />
    </TuningRow>
  )
}

function StageDisplaySlider({ projectId, setting, label, value, min }: {
  projectId?: string
  setting: 'interactive_stage_character_size' | 'interactive_stage_scrim_opacity'
  label: string; value: number; min: number
}) {
  const { t } = useTranslation()
  const labelId = useId()
  const [draft, setDraft] = useState<number>()
  const latestEdit = useRef({ value, version: 0 })
  const saveQueue = useRef(Promise.resolve())
  const change = (next: number) => {
    if (latestEdit.current.value !== next) latestEdit.current = { value: next, version: latestEdit.current.version + 1 }
    setDraft(next)
  }
  const save = (next: number) => {
    change(next)
    const version = latestEdit.current.version
    saveQueue.current = saveQueue.current.then(async () => {
      try {
        const saved = await patchUserDisplay(projectId, { [setting]: next })
        console.info('[story-presentation] user display preference saved', { setting, value: next })
        if (version === latestEdit.current.version) setDraft(projectId ? undefined : saved.effective[setting] ?? next)
      } catch (error) {
        console.warn('[story-presentation] failed to save user display preference', { setting, error })
        toast.error(t('storyStage.presentation.saveFailed'))
        if (version === latestEdit.current.version) setDraft(undefined)
      }
    })
  }
  const current = draft ?? value
  const pct = `${Math.round(current * 100)}%`
  return (
    <Field className="director-control-row min-w-0 gap-2 px-2.5 py-2">
      <div className="flex min-w-0 items-start justify-between gap-2">
        <FieldTitle id={labelId} className="min-w-0 text-xs">{label}</FieldTitle>
        <span className="w-9 shrink-0 text-right text-xs tabular-nums" aria-hidden="true">{pct}</span>
      </div>
      <Slider aria-labelledby={labelId} aria-valuetext={pct} min={min} max={1} step={0.01} value={[current]} className="min-h-5" onValueChange={([n]) => change(n)} onValueCommit={([n]) => save(n)} />
    </Field>
  )
}
