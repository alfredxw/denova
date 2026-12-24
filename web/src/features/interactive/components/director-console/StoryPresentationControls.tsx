import { useEffect, useId, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Crosshair, Images, Music2 } from 'lucide-react'
import { CoverImage, type ImageFocus } from '@/components/cover-image'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldGroup, FieldLabel, FieldTitle } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Slider } from '@/components/ui/slider'
import { Switch } from '@/components/ui/switch'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { MaterialImage } from '@/features/lore/MaterialImage'
import { useLoreLensPreferences } from '@/features/lore/lore-lens-preferences'
import { patchProjectSettings, patchSettings, type SettingsPatch } from '@/features/settings/api'
import type { StageCharacterLayout } from '@/features/settings/types'
import { getProjectLoreItems, type LoreItem } from '@/lib/api'
import { projectFileAssetURL } from '@/lib/api-client/project-files'
import { toast } from '@/lib/toast'
import { cn } from '@/lib/utils'
import { clampNum, visibleStoryPresentation } from '../../story-helpers'
import type { PresentationMaterial, StoryPresentationSettings, TurnEvent, TurnPresentationPatch } from '../../types'
import { useStagePreferences } from '../story-stage/use-stage-preferences'
import { ControlSection, NumberSettingInput, TuningRow, TuningSelect } from './StoryTuningControls'

async function persistDisplayPref(projectId: string | undefined, changes: SettingsPatch, failMsg: string) {
  try {
    const saved = await (projectId ? patchProjectSettings(projectId, 'user', changes) : patchSettings('user', changes))
    console.info('[story-presentation] user display preference saved', changes)
    return saved
  } catch (error) {
    console.warn('[story-presentation] failed to save user display preference', { changes, error })
    toast.error(failMsg)
    return null
  }
}

export function StoryPresentationControls({
  projectId, value, disabled, onChange, currentTurn, onPresentationChange, presentationDisabled = false,
}: {
  projectId?: string; value?: StoryPresentationSettings; disabled: boolean; onChange: (settings: StoryPresentationSettings) => void
  currentTurn?: TurnEvent; onPresentationChange?: (turnId: string, patch: TurnPresentationPatch) => Promise<void>; presentationDisabled?: boolean
}) {
  const { t } = useTranslation()
  const { theme, scrimOpacity, textOutline, textMaxWidth, lineHeight, characterLayout, characterSize } = useStagePreferences(projectId || '')
  const { preferences: loreLensPreferences, update: updateLoreLens } = useLoreLensPreferences()
  const [savingPref, setSavingPref] = useState(false)
  const [savingPresentation, setSavingPresentation] = useState(false)

  const savePref = async (changes: SettingsPatch) => {
    setSavingPref(true)
    try { await persistDisplayPref(projectId, changes, t('storyStage.presentation.saveFailed')) } finally { setSavingPref(false) }
  }
  const changeCurrentPresentation = async (layer: 'background' | 'ambient', material?: PresentationMaterial) => {
    if (!currentTurn || !onPresentationChange) return
    setSavingPresentation(true)
    try { await onPresentationChange(currentTurn.id, { [layer]: material ?? null }) }
    catch (error) { console.warn('[story-presentation] failed to change current presentation', error); toast.error(t('storyStage.presentation.updateFailed')) }
    finally { setSavingPresentation(false) }
  }

  const settings = { background: true, characters: true, ambient: false, ...value }
  const visible = visibleStoryPresentation(currentTurn?.turn_result?.presentation, settings)
  return (
    <ControlSection icon={<Images className="size-4" />} title={t('storyStage.presentation.title')}>
      {(['background', 'ambient'] as const).map((layer) => (
        <StoryMaterialSelect
          key={layer} layer={layer} projectId={projectId} value={visible[layer]}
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
        <ToggleGroup type="single" variant="outline" size="sm" className="w-full flex-wrap" disabled={savingPref} aria-label={t('storyStage.presentation.characterLayout')} value={characterLayout} onValueChange={(v) => { if (v) void savePref({ interactive_stage_character_layout: v as StageCharacterLayout }) }}>
          {(['center', 'left', 'right', 'sides'] as const).map((layout) => <ToggleGroupItem key={layout} value={layout}>{t(`storyStage.presentation.layout.${layout}`)}</ToggleGroupItem>)}
        </ToggleGroup>
      </Field>
      <StageDisplaySlider projectId={projectId} setting="interactive_stage_character_size" label={t('storyStage.presentation.characterSize')} value={characterSize} min={0.4} />
      <StageDisplayNumber projectId={projectId} setting="interactive_stage_text_max_width" label={t('storyStage.presentation.textMaxWidth')} value={textMaxWidth} min={480} max={1600} />
      <StageDisplayNumber projectId={projectId} setting="interactive_stage_line_height" label={t('storyStage.presentation.lineHeight')} value={lineHeight} min={1.35} max={2.4} step={0.01} />
      <TuningRow title={t('storyStage.presentation.theme')}>
        <TuningSelect
          label={t('storyStage.presentation.theme')} value={theme ?? 'app'} disabled={savingPref}
          options={[{ id: 'app', label: t('storyStage.presentation.followAppTheme') }, { id: 'light', label: t('settings.theme.light') }, { id: 'dark', label: t('settings.theme.dark') }]}
          onChange={(v) => void savePref({ interactive_stage_theme: v === 'light' || v === 'dark' ? v : null })}
        />
      </TuningRow>
      <TuningRow title={t('storyStage.presentation.textOutline')}><Switch aria-label={t('storyStage.presentation.textOutline')} checked={textOutline} disabled={savingPref} onCheckedChange={(checked) => void savePref({ interactive_stage_text_outline: checked })} /></TuningRow>
      <TuningRow title={t('storyStage.presentation.loreLens')}><Switch aria-label={t('storyStage.presentation.loreLens')} checked={loreLensPreferences.loreLensEnabled} onCheckedChange={(loreLensEnabled) => updateLoreLens({ loreLensEnabled })} /></TuningRow>
      <StageDisplaySlider projectId={projectId} setting="interactive_stage_scrim_opacity" label={t('storyStage.presentation.scrim')} value={scrimOpacity} min={0} />
    </ControlSection>
  )
}

function StageDisplayNumber({ projectId, setting, label, value, min, max, step }: {
  projectId?: string; setting: 'interactive_stage_text_max_width' | 'interactive_stage_line_height'; label: string; value: number; min: number; max: number; step?: number
}) {
  const { t } = useTranslation()
  const [draft, setDraft] = useState<number>()
  const [saving, setSaving] = useState(false)
  const save = async (next: number) => {
    setDraft(next); setSaving(true)
    const saved = await persistDisplayPref(projectId, { [setting]: next }, t('storyStage.presentation.saveFailed'))
    setDraft(saved && !projectId ? saved.effective[setting] ?? next : undefined)
    setSaving(false)
  }
  return <TuningRow title={label}><NumberSettingInput label={label} value={draft ?? value} min={min} max={max} step={step} disabled={saving} onCommit={(next) => void save(next)} /></TuningRow>
}

function StageDisplaySlider({ projectId, setting, label, value, min }: {
  projectId?: string; setting: 'interactive_stage_character_size' | 'interactive_stage_scrim_opacity'; label: string; value: number; min: number
}) {
  const { t } = useTranslation()
  const labelId = useId()
  const [draft, setDraft] = useState<number>()
  const latest = useRef({ value, version: 0 }), queue = useRef(Promise.resolve())
  const change = (next: number) => { if (latest.current.value !== next) latest.current = { value: next, version: latest.current.version + 1 }; setDraft(next) }
  const save = (next: number) => {
    change(next)
    const version = latest.current.version
    queue.current = queue.current.then(async () => {
      const saved = await persistDisplayPref(projectId, { [setting]: next }, t('storyStage.presentation.saveFailed'))
      if (version === latest.current.version) setDraft(saved && !projectId ? saved.effective[setting] ?? next : undefined)
    })
  }
  const current = draft ?? value, pct = `${Math.round(current * 100)}%`
  return (
    <Field className="director-control-row min-w-0 gap-2 px-2.5 py-2">
      <div className="flex min-w-0 items-start justify-between gap-2"><FieldTitle id={labelId} className="min-w-0 text-xs">{label}</FieldTitle><span className="w-9 shrink-0 text-right text-xs tabular-nums" aria-hidden="true">{pct}</span></div>
      <Slider aria-labelledby={labelId} aria-valuetext={pct} min={min} max={1} step={0.01} value={[current]} className="min-h-5" onValueChange={([n]) => change(n)} onValueCommit={([n]) => save(n)} />
    </Field>
  )
}

export function StoryMaterialSelect({ projectId, value, disabled, onChange, layer }: {
  projectId?: string; layer: 'background' | 'ambient'; value?: PresentationMaterial; disabled: boolean; onChange: (value?: PresentationMaterial) => void
}) {
  const { t } = useTranslation()
  const audio = layer === 'ambient'
  const title = t(audio ? 'storyStage.presentation.currentAmbient' : 'storyStage.presentation.currentBackground')
  const none = t(audio ? 'storyStage.presentation.noAmbient' : 'storyStage.presentation.noBackground')
  const searchLabel = t(audio ? 'storyStage.presentation.searchAudio' : 'storyStage.presentation.searchBackgrounds')
  const [open, setOpen] = useState(false), [focusOpen, setFocusOpen] = useState(false), [search, setSearch] = useState('')
  const [items, setItems] = useState<LoreItem[]>([]), [status, setStatus] = useState<'idle' | 'loading' | 'failed'>('idle'), [reload, setReload] = useState(0)

  useEffect(() => {
    if (!open || !projectId) return
    let cancelled = false
    setStatus('loading')
    void getProjectLoreItems(projectId)
      .then((res) => { if (!cancelled) { setItems(res); setStatus('idle') } })
      .catch((error) => { console.warn('[story-presentation] failed to load stage materials', { projectId, error }); if (!cancelled) setStatus('failed') })
    return () => { cancelled = true }
  }, [open, projectId, reload])

  const filtered = items.filter((item) => item.enabled).flatMap((item) =>
    (item.resolved_materials ?? []).filter((a) => a.path && a.mime_type.startsWith(audio ? 'audio/' : 'image/'))
      .map((a) => ({ itemName: item.name, material: { item_id: item.id, asset_id: a.id, path: a.path!, name: a.name } })),
  ).filter(({ itemName, material }) => `${itemName} ${material.name}`.toLocaleLowerCase().includes(search.trim().toLocaleLowerCase()))
  const choose = (material?: PresentationMaterial) => { onChange(material); setOpen(false) }

  return (
    <>
      <TuningRow title={title}>
        <Button variant="outline" size="sm" disabled={disabled || !projectId} onClick={() => { setSearch(''); setOpen(true) }} aria-label={title} title={value?.name} className="max-w-40 min-w-0">
          <span className="truncate">{value?.name || none}</span>
        </Button>
      </TuningRow>
      {!audio && value?.path && projectId && (
        <div className="relative mx-2.5 mb-2.5">
          <MaterialImage key={value.path} src={projectFileAssetURL(projectId, value.path)} alt={value.name} focus={value.focus} className="aspect-[3/1] max-h-36 w-full rounded-md object-cover object-center" />
          <Button type="button" variant="secondary" size="icon-sm" disabled={disabled} className="absolute right-1 bottom-1" title={t('storyStage.presentation.focus')} aria-label={t('storyStage.presentation.focus')} onClick={() => setFocusOpen(true)}><Crosshair /></Button>
        </div>
      )}
      {!audio && focusOpen && value && projectId && (
        <BackgroundFocusDialog key={`${value.item_id}:${value.asset_id}`} src={projectFileAssetURL(projectId, value.path)} focus={value.focus} disabled={disabled} onClose={() => setFocusOpen(false)} onSave={(focus) => onChange({ ...value, focus })} />
      )}
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="flex max-h-[85dvh] flex-col sm:max-w-2xl">
          <DialogHeader><DialogTitle>{title}</DialogTitle><DialogDescription>{t(audio ? 'storyStage.presentation.audioPickerHelp' : 'storyStage.presentation.backgroundPickerHelp')}</DialogDescription></DialogHeader>
          <Input value={search} onChange={(e) => setSearch(e.target.value)} placeholder={searchLabel} aria-label={searchLabel} />
          <div className="min-h-0 overflow-y-auto">
            <Button variant="outline" disabled={disabled} onClick={() => choose()}>{none}</Button>
            {status === 'loading' ? <p role="status" className="py-6 text-sm text-muted-foreground">{t('common.loading')}</p> : status === 'failed' ? (
              <div className="py-6 text-sm text-muted-foreground" role="alert"><p>{t(audio ? 'storyStage.presentation.loadAudioFailed' : 'storyStage.presentation.loadBackgroundsFailed')}</p><Button variant="ghost" onClick={() => setReload((r) => r + 1)}>{t('common.retry')}</Button></div>
            ) : (
              <div className={cn('mt-3 grid gap-3', audio ? 'grid-cols-1' : 'grid-cols-2 sm:grid-cols-3')}>
                {filtered.map(({ itemName, material }) => (
                  <button key={`${material.item_id}:${material.asset_id}`} type="button" disabled={disabled} aria-pressed={value?.item_id === material.item_id && value.asset_id === material.asset_id} onClick={() => choose(material)} className="min-w-0 overflow-hidden rounded-lg border border-border text-left transition-colors hover:border-ring focus-visible:outline-2 focus-visible:outline-ring aria-pressed:border-primary">
                    {audio ? <Music2 className="mx-2 mt-2 size-4 text-muted-foreground" aria-hidden="true" /> : <MaterialImage src={projectFileAssetURL(projectId!, material.path)} alt="" className="aspect-video w-full object-cover" />}
                    <span className="block truncate px-2 pt-2 text-sm" title={material.name}>{material.name}</span>
                    <span className="block truncate px-2 pb-2 text-xs text-muted-foreground" title={itemName}>{itemName}</span>
                  </button>
                ))}
              </div>
            )}
            {status === 'idle' && !filtered.length && <p className="py-6 text-sm text-muted-foreground">{t(audio ? 'storyStage.presentation.noAudio' : 'storyStage.presentation.noBackgrounds')}</p>}
          </div>
        </DialogContent>
      </Dialog>
    </>
  )
}

function BackgroundFocusDialog({ src, focus, disabled, onClose, onSave }: { src: string; focus?: ImageFocus; disabled: boolean; onClose: () => void; onSave: (focus?: ImageFocus) => void }) {
  const { t } = useTranslation()
  const [draft, setDraft] = useState(focus ?? { x: 0.5, y: 0.5 }), [loaded, setLoaded] = useState(false), [failed, setFailed] = useState(false)
  const pickPoint = (e: React.PointerEvent<HTMLButtonElement>) => {
    const r = e.currentTarget.getBoundingClientRect()
    setDraft({ x: clampNum((e.clientX - r.left) / r.width, 0, 1, 0.5), y: clampNum((e.clientY - r.top) / r.height, 0, 1, 0.5) })
  }
  return (
    <Dialog open onOpenChange={(open) => { if (!open) onClose() }}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto">
        <DialogHeader><DialogTitle>{t('storyStage.presentation.focus')}</DialogTitle><DialogDescription>{t('storyStage.presentation.focusHelp')}</DialogDescription></DialogHeader>
        <div className="flex justify-center rounded-md bg-muted p-3">
          <button type="button" disabled={disabled || !loaded} aria-label={t('storyStage.presentation.focusPoint')} className="relative block max-w-full touch-none cursor-crosshair focus-visible:outline-2 focus-visible:outline-ring" onPointerDown={(e) => { e.currentTarget.setPointerCapture(e.pointerId); pickPoint(e) }} onPointerMove={(e) => { if (e.currentTarget.hasPointerCapture(e.pointerId)) pickPoint(e) }}>
            <img src={src} alt="" draggable={false} className="block max-h-[22dvh] max-w-full" onLoad={() => setLoaded(true)} onError={() => { setFailed(true); console.warn('[story-presentation] focus image failed to load') }} />
            {loaded && <Crosshair aria-hidden className="pointer-events-none absolute size-6 -translate-x-1/2 -translate-y-1/2 rounded-full bg-background text-foreground shadow" style={{ left: `${draft.x * 100}%`, top: `${draft.y * 100}%` }} />}
          </button>
        </div>
        {failed && <p role="alert" className="text-sm text-destructive">{t('lore.materials.imageFailed')}</p>}
        <FieldGroup>
          {(['x', 'y'] as const).map((axis) => (
            <Field key={axis}>
              <FieldLabel>{t(`storyStage.presentation.focus${axis === 'x' ? 'Horizontal' : 'Vertical'}`)} · {Math.round(draft[axis] * 100)}%</FieldLabel>
              <Slider min={0} max={100} step={1} disabled={disabled || !loaded} value={[Math.round(draft[axis] * 100)]} aria-label={t(`storyStage.presentation.focus${axis === 'x' ? 'Horizontal' : 'Vertical'}`)} onValueChange={([v]) => setDraft((c) => ({ ...c, [axis]: v / 100 }))} />
            </Field>
          ))}
        </FieldGroup>
        <div className="mx-auto flex w-full max-w-64 items-start gap-3">
          <figure className="min-w-0 flex-[3]"><CoverImage src={src} focus={draft} alt="" className="aspect-video w-full rounded-md" /><figcaption className="mt-1 text-xs text-muted-foreground">{t('storyStage.presentation.focusWide')}</figcaption></figure>
          <figure className="min-w-0 flex-1"><CoverImage src={src} focus={draft} alt="" className="aspect-[9/16] w-full rounded-md" /><figcaption className="mt-1 text-xs text-muted-foreground">{t('storyStage.presentation.focusTall')}</figcaption></figure>
        </div>
        <DialogFooter>
          <Button variant="outline" disabled={disabled} onClick={() => setDraft({ x: 0.5, y: 0.5 })}>{t('storyStage.presentation.focusReset')}</Button>
          <Button variant="ghost" onClick={onClose}>{t('common.cancel')}</Button>
          <Button disabled={disabled || !loaded} onClick={() => { onSave(draft.x === 0.5 && draft.y === 0.5 ? undefined : draft); onClose() }}>{t('common.save')}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
