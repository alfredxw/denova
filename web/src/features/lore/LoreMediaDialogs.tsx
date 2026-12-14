import { useCallback, useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { Check, Copy, Download, ImageIcon, ImagePlus, Sparkles, Trash2, Upload } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { ImagePreviewDialog } from '@/components/common/ImagePreviewDialog'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { Field, FieldDescription, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Spinner } from '@/components/ui/spinner'
import { Textarea } from '@/components/ui/textarea'
import { getImagePresets } from '@/features/interactive/api'
import type { ImagePreset } from '@/features/interactive/types'
import { claimAudioFocus, releaseAudioFocus } from '@/features/speech/audio-focus'
import { speechPlayer } from '@/features/speech/player'
import {
  createAgentCommandID, generateLoreItemImage, loreImageURL, loreMaterialURL, mutateLoreMaterial,
  uploadLoreItemMaterial, type LoreItem, type LoreItemImageGenerateRequest,
  type LoreItemSpeechGenerateRequest, type LoreMaterial, type LoreMaterialMutation,
} from '@/lib/api'
import { cn } from '@/lib/utils'
import type { LoreCoverAction } from './LoreCard'
import { MaterialImage } from './MaterialImage'
import { notifyLoreUpdated } from './events'

/** Shared async mutex + lore change notifier for cover and materials panels. */
export function useLoreMaterialRunner(projectId: string, itemId: string, onChanged: (item: LoreItem) => void) {
  const { t } = useTranslation()
  const [busy, setBusy] = useState(false)
  const alive = useRef(true)
  const running = useRef(false)
  const onChangedRef = useRef(onChanged)
  onChangedRef.current = onChanged
  useEffect(() => { alive.current = true; return () => { alive.current = false } }, [])

  const accept = (saved: LoreItem) => {
    if (alive.current) onChangedRef.current(saved)
    notifyLoreUpdated({ projectId, ids: [saved.id], source: 'materials' })
  }

  const perform = async (operation: () => Promise<void>) => {
    if (running.current) return false
    running.current = true; setBusy(true)
    try { await operation(); return true }
    catch (error) {
      console.error('[lore-materials] operation failed', { projectId, itemId, error })
      toast.error(error instanceof Error ? error.message : t('lore.materials.failed'))
      return false
    } finally {
      running.current = false
      if (alive.current) setBusy(false)
    }
  }

  return { busy, setBusy, alive, running, accept, perform }
}

/** Shared busy-guarded modal shell for lore media dialogs. */
function MediaDialogShell({ busy, title, description, contentClassName, onClose, footer, children }: {
  busy: boolean; title: string; description: string; contentClassName?: string
  onClose: () => void; footer?: ReactNode; children: ReactNode
}) {
  return (
    <Dialog open onOpenChange={open => { if (!open && !busy) onClose() }}>
      <DialogContent className={cn('max-h-[90dvh] overflow-y-auto', contentClassName)} onPointerDownOutside={e => { if (busy) e.preventDefault() }}>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        {children}
        {footer && <DialogFooter>{footer}</DialogFooter>}
      </DialogContent>
    </Dialog>
  )
}

export function MaterialAudio({ src, name, preload = 'none' }: { src: string; name: string; preload?: 'none' | 'metadata' }) {
  const { t } = useTranslation()
  const audio = useRef<HTMLAudioElement>(null)
  const pause = useCallback(() => audio.current?.pause(), [])
  useEffect(() => {
    const element = audio.current
    return () => { element?.pause(); releaseAudioFocus(pause) }
  }, [pause])
  return (
    <audio ref={audio} controls preload={preload} src={src} aria-label={name} className="w-full min-w-0"
      onError={() => toast.error(t('lore.materials.previewFailed'))}
      onPause={() => releaseAudioFocus(pause)} onEnded={() => releaseAudioFocus(pause)}
      onPlay={() => { speechPlayer.stop(); claimAudioFocus(pause) }} />
  )
}

export function LoreMaterialDialog({ projectId, itemName, material, cover, busy, onClose, onMutate, onInspect }: {
  projectId: string; itemName: string; material: LoreMaterial; cover: boolean; busy: boolean
  onClose: () => void; onMutate: (mutation: LoreMaterialMutation) => Promise<boolean>; onInspect?: (material: LoreMaterial) => void
}) {
  const { t } = useTranslation()
  const id = useId()
  const [name, setName] = useState(material.name)
  const [description, setDescription] = useState(material.description ?? '')
  const [replaceURL, setReplaceURL] = useState(false)
  const [imageAttempt, setImageAttempt] = useState(0)
  const src = loreMaterialURL(projectId, material)
  const image = material.mime_type.startsWith('image/')
  if (replaceURL) return <LoreMaterialRemoteDialog material={material} busy={busy} onClose={() => setReplaceURL(false)} onSave={onMutate} />

  const sourceKey = material.source.kind === 'web' ? 'lore.materials.webSource'
    : material.source.kind === 'generated' ? 'lore.materials.generatedSource' : 'lore.materials.uploadSource'

  return (
    <MediaDialogShell busy={busy} title={material.name} description={t('lore.materials.detailDescription', { name: itemName })} contentClassName="sm:max-w-4xl" onClose={onClose}>
      <div className="grid min-w-0 gap-6 md:grid-cols-2">
        <div className="flex min-w-0 flex-col justify-center gap-3">
          {image ? (
            <ImagePreviewDialog src={src} title={material.name} alt={description}>
              <button type="button" aria-label={t('settingPanel.loreImage.openPreview')} className="overflow-hidden rounded-lg bg-muted">
                <MaterialImage key={`${src}:${imageAttempt}`} src={src} alt={material.name} className="max-h-[50dvh] w-full object-contain" />
              </button>
            </ImagePreviewDialog>
          ) : <MaterialAudio src={src} name={material.name} preload="metadata" />}
          <p className="break-words text-xs text-muted-foreground">
            {material.original_name}{!material.url && <> · {material.mime_type} · {(material.size_bytes / 1024 / 1024).toFixed(2)} MB</>}
          </p>
          <p className="text-xs text-muted-foreground">{t('lore.materials.source')}: {t(sourceKey)}</p>
          {material.source.url && <a href={material.source.url} target="_blank" rel="noreferrer" className="break-all text-xs underline">{new URL(material.source.url).hostname}</a>}
          {material.url && <p className="text-xs text-muted-foreground">{t('lore.materials.webHint')}</p>}
          <div className="flex flex-wrap gap-2">
            {material.url ? (
              <>
                <Button variant="outline" size="sm" disabled={busy} onClick={() => void onMutate({ op: 'localize', asset_id: material.id })}>{t('lore.materials.saveLocally')}</Button>
                <Button variant="outline" size="sm" disabled={busy} onClick={() => setReplaceURL(true)}>{t('lore.materials.replaceURL')}</Button>
                <Button variant="outline" size="sm" onClick={() => setImageAttempt(n => n + 1)}>{t('common.retry')}</Button>
              </>
            ) : (
              <Button variant="outline" size="sm" asChild>
                <a href={src} download={material.original_name}><Download data-icon="inline-start" />{t('lore.materials.download')}</a>
              </Button>
            )}
            <Button variant="outline" size="sm" onClick={() => {
              void navigator.clipboard.writeText(JSON.stringify({ lore: itemName, material_id: material.id, path: material.path, url: material.url, name, description }))
                .then(() => toast.success(t('lore.materials.copied'))).catch(() => toast.error(t('lore.materials.copyFailed')))
            }}><Copy data-icon="inline-start" />{t('lore.materials.copyReference')}</Button>
            {image && onInspect && !material.url && (
              <Button variant="outline" size="sm" onClick={() => { onInspect({ ...material, name, description }); onClose() }}>{t('lore.materials.inspect')}</Button>
            )}
          </div>
          {material.url && <p className="text-xs text-muted-foreground">{t('lore.materials.remoteInspectHint')}</p>}
        </div>
        <FieldGroup>
          <Field><FieldLabel htmlFor={`${id}-name`}>{t('lore.materials.name')}</FieldLabel><Input id={`${id}-name`} value={name} onChange={e => setName(e.target.value)} disabled={busy} /></Field>
          <Field>
            <FieldLabel htmlFor={`${id}-description`}>{t('lore.materials.description')}</FieldLabel>
            <Textarea id={`${id}-description`} className="min-h-32" value={description} onChange={e => setDescription(e.target.value)} disabled={busy} />
            <FieldDescription>{t('lore.materials.descriptionHint')}</FieldDescription>
          </Field>
          <div className="flex flex-wrap gap-2">
            <Button disabled={busy} onClick={() => void onMutate({ op: 'update', asset_id: material.id, name, description }).then(ok => { if (ok) onClose() })}>{t('common.save')}</Button>
            {image && <Button variant="outline" disabled={busy} onClick={() => void onMutate({ op: 'cover', asset_id: cover ? '' : material.id })}><ImageIcon data-icon="inline-start" />{t(cover ? 'lore.materials.clearCover' : 'lore.materials.setCover')}</Button>}
            <Button variant="outline" disabled={busy} onClick={() => void onMutate({ op: 'remove', asset_id: material.id }).then(ok => { if (ok) onClose() })}><Trash2 data-icon="inline-start" />{t('lore.materials.remove')}</Button>
          </div>
          <FieldDescription>{t('lore.materials.removeHint')}</FieldDescription>
        </FieldGroup>
      </div>
    </MediaDialogShell>
  )
}

export function LoreMaterialRemoteDialog({ material, busy, onClose, onSave }: {
  material?: LoreMaterial; busy: boolean; onClose: () => void; onSave: (mutation: LoreMaterialMutation) => Promise<boolean>
}) {
  const { t } = useTranslation()
  const id = useId()
  const [url, setURL] = useState(material?.url ?? '')
  const [preview, setPreview] = useState(material?.url ?? '')
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [saveLocally, setSaveLocally] = useState(false)
  let valid = false
  try {
    const parsed = new URL(url.trim())
    valid = parsed.protocol === 'https:' && !parsed.username && !parsed.password && url.length <= 8192
  } catch { /* editable until valid URL */ }

  return (
    <MediaDialogShell busy={busy} title={t(material ? 'lore.materials.replaceURL' : 'lore.materials.fromWeb')} description={t('lore.materials.webHint')} contentClassName="sm:max-w-xl" onClose={onClose}>
      <form onSubmit={e => {
        e.preventDefault()
        if (valid && !busy) void onSave({ op: 'remote', asset_id: material?.id, url: url.trim(), name, description, save_locally: saveLocally }).then(ok => { if (ok) onClose() })
      }}>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor={`${id}-url`}>{t('lore.materials.url')}</FieldLabel>
            <Input id={`${id}-url`} type="url" placeholder="https://…" value={url} maxLength={8192} disabled={busy}
              onChange={e => setURL(e.target.value)} onBlur={() => setPreview(valid ? url.trim() : '')} />
            <FieldDescription>{t('lore.materials.directLinkHint')}</FieldDescription>
          </Field>
          <div className="flex h-40 items-center justify-center overflow-hidden rounded-md bg-muted text-xs text-muted-foreground">
            {preview ? <MaterialImage key={preview} src={preview} alt={t('lore.materials.webPreview')} className="h-full w-full object-contain" /> : t('lore.materials.webPreview')}
          </div>
          {!material && (
            <>
              <Field><FieldLabel htmlFor={`${id}-name`}>{t('lore.materials.name')}</FieldLabel><Input id={`${id}-name`} value={name} disabled={busy} onChange={e => setName(e.target.value)} /></Field>
              <Field><FieldLabel htmlFor={`${id}-description`}>{t('lore.materials.description')}</FieldLabel><Textarea id={`${id}-description`} value={description} disabled={busy} onChange={e => setDescription(e.target.value)} /></Field>
            </>
          )}
          <Field>
            <div className="flex items-center gap-2">
              <Checkbox id={`${id}-local`} checked={saveLocally} disabled={busy} onCheckedChange={c => setSaveLocally(c === true)} />
              <FieldLabel htmlFor={`${id}-local`}>{t('lore.materials.saveLocally')}</FieldLabel>
            </div>
            <FieldDescription>{t('lore.materials.saveLocallyHint')}</FieldDescription>
          </Field>
          <Button type="submit" disabled={busy || !valid}>{t(busy ? 'common.saving' : 'common.save')}</Button>
        </FieldGroup>
      </form>
    </MediaDialogShell>
  )
}

export function LoreMaterialGenerateDialog({ busy, onClose, onGenerate, title, description, modes = ['agent', 'custom'], children }: {
  busy: boolean; onClose: () => void; onGenerate: (input: LoreItemImageGenerateRequest) => Promise<boolean>
  title?: string; description?: string; modes?: Array<'agent' | 'custom'>; children?: ReactNode
}) {
  const { t } = useTranslation()
  const id = useId()
  const [mode, setMode] = useState<'agent' | 'custom'>('agent')
  const [prompt, setPrompt] = useState('')
  const [presets, setPresets] = useState<ImagePreset[]>([])
  const [preset, setPreset] = useState('game-cg')
  useEffect(() => {
    let alive = true
    void getImagePresets().then(items => { if (alive) setPresets(items.filter(item => !item.invalid)) })
      .catch(error => { if (alive) toast.error(error instanceof Error ? error.message : t('lore.materials.failed')) })
    return () => { alive = false }
  }, [t])

  return (
    <MediaDialogShell busy={busy} title={title ?? t('lore.materials.generate')} description={description ?? t('lore.materials.generateHint')} onClose={onClose}
      footer={
        <>
          <Button variant="outline" disabled={busy} onClick={onClose}>{t('common.cancel')}</Button>
          <Button disabled={busy || (mode === 'custom' && !prompt.trim())} onClick={() => {
            void onGenerate({ mode, image_preset_id: preset, instruction: mode === 'agent' ? prompt : undefined, prompt: mode === 'custom' ? prompt : undefined }).then(ok => { if (ok) onClose() })
          }}>{busy && <Spinner data-icon="inline-start" />}{t('lore.materials.generate')}</Button>
        </>
      }>
      <FieldGroup>
        {modes.length > 1 && (
          <Field>
            <FieldLabel htmlFor={`${id}-mode`}>{t('settingPanel.loreImage.generationMode')}</FieldLabel>
            <Select value={mode} onValueChange={v => setMode(v as typeof mode)} disabled={busy}>
              <SelectTrigger id={`${id}-mode`}><SelectValue /></SelectTrigger>
              <SelectContent><SelectGroup>{modes.map(v => <SelectItem key={v} value={v}>{t(v === 'agent' ? 'settingPanel.loreImage.modeAgent' : 'settingPanel.loreImage.modeCustom')}</SelectItem>)}</SelectGroup></SelectContent>
            </Select>
          </Field>
        )}
        {children}
        {mode === 'agent' && (
          <Field>
            <FieldLabel htmlFor={`${id}-preset`}>{t('settingPanel.loreImage.preset')}</FieldLabel>
            <Select value={preset} onValueChange={setPreset} disabled={busy}>
              <SelectTrigger id={`${id}-preset`}><SelectValue /></SelectTrigger>
              <SelectContent><SelectGroup>
                {presets.length ? presets.map(item => <SelectItem key={item.id} value={item.id}>{item.name}</SelectItem>) : <SelectItem value="game-cg">{t('settingPanel.editor.defaultImagePreset')}</SelectItem>}
              </SelectGroup></SelectContent>
            </Select>
          </Field>
        )}
        <Field>
          <FieldLabel htmlFor={`${id}-prompt`}>{t(mode === 'custom' ? 'settingPanel.loreImage.customPrompt' : 'settingPanel.loreImage.instruction')}</FieldLabel>
          <Textarea id={`${id}-prompt`} value={prompt} onChange={e => setPrompt(e.target.value)} disabled={busy} className="min-h-32" />
        </Field>
      </FieldGroup>
    </MediaDialogShell>
  )
}

export function LoreMaterialSpeechDialog({ itemName, busy, onClose, onGenerate }: {
  itemName: string; busy: boolean; onClose: () => void; onGenerate: (input: LoreItemSpeechGenerateRequest) => Promise<boolean>
}) {
  const { t } = useTranslation()
  const id = useId()
  const [name, setName] = useState(itemName)
  const [text, setText] = useState('')
  return (
    <MediaDialogShell busy={busy} title={t('lore.materials.generateSpeech')} description={t('lore.materials.speechHint')} onClose={onClose}
      footer={
        <>
          <Button variant="outline" disabled={busy} onClick={onClose}>{t('common.cancel')}</Button>
          <Button disabled={busy || !text.trim()} onClick={() => void onGenerate({ name, text }).then(ok => { if (ok) onClose() })}>
            {busy && <Spinner data-icon="inline-start" />}{t('lore.materials.generateSpeech')}
          </Button>
        </>
      }>
      <FieldGroup>
        <Field><FieldLabel htmlFor={`${id}-name`}>{t('lore.materials.name')}</FieldLabel><Input id={`${id}-name`} value={name} disabled={busy} onChange={e => setName(e.target.value)} /></Field>
        <Field>
          <FieldLabel htmlFor={`${id}-text`}>{t('lore.materials.speechText')}</FieldLabel>
          <Textarea id={`${id}-text`} className="min-h-40" value={text} maxLength={4096} disabled={busy} onChange={e => setText(e.target.value)} />
          <FieldDescription>{t('lore.materials.speechTextHint')}</FieldDescription>
        </Field>
      </FieldGroup>
    </MediaDialogShell>
  )
}

/** Cover actions append media first; changing the cover never removes old images. */
export function LoreCoverDialog({ projectId, item, action, imageConfigured, onChanged, onClose }: {
  projectId: string; item: LoreItem; action: LoreCoverAction; imageConfigured: boolean; onChanged: (item: LoreItem) => void; onClose: () => void
}) {
  const { t } = useTranslation()
  const [generateOpen, setGenerateOpen] = useState(action === 'generate')
  const [selectedID, setSelectedID] = useState('')
  const fileInput = useRef<HTMLInputElement>(null)
  const { busy, accept, perform } = useLoreMaterialRunner(projectId, item.id, onChanged)
  const images = (item.resolved_materials ?? []).filter(m => m.mime_type.startsWith('image/'))
  const selected = images.find(m => m.id === selectedID)
  const currentCoverURL = loreImageURL(projectId, item)

  const generate = (request: LoreItemImageGenerateRequest) => perform(async () => {
    const previous = new Set(images.map(image => loreMaterialURL(projectId, image)))
    const saved = await generateLoreItemImage(projectId, item.id, { ...request, command_id: request.mode === 'agent' ? createAgentCommandID() : undefined })
    accept(saved)
    const generated = saved.resolved_materials?.find(img => img.mime_type.startsWith('image/') && !previous.has(loreMaterialURL(projectId, img)))
    if (generated) {
      setSelectedID(generated.id)
      if (!currentCoverURL) accept(await mutateLoreMaterial(projectId, item.id, { op: 'cover_if_missing', asset_id: generated.id }))
    }
    setGenerateOpen(false)
    toast.success(t('lore.library.generated'))
  })

  const upload = (file: File) => perform(async () => {
    const saved = await uploadLoreItemMaterial(projectId, item.id, file)
    accept(saved)
    const uploaded = saved.resolved_materials?.at(-1)
    if (uploaded) {
      setSelectedID(uploaded.id)
      accept(await mutateLoreMaterial(projectId, item.id, { op: 'cover', asset_id: uploaded.id }))
    }
    toast.success(t('lore.library.coverSaved'))
  })

  if (generateOpen) {
    return (
      <LoreMaterialGenerateDialog busy={busy} title={t(currentCoverURL ? 'lore.library.regenerate' : 'lore.library.generateCover')}
        description={t('lore.library.generationHint', { name: item.name })} onClose={() => setGenerateOpen(false)} onGenerate={generate} />
    )
  }

  return (
    <MediaDialogShell busy={busy} title={t('lore.library.coverFor', { name: item.name })} description={t('lore.library.coverHint')} contentClassName="sm:max-w-2xl" onClose={onClose}
      footer={
        <>
          <Button variant="outline" disabled={busy} onClick={onClose}>{t('common.close')}</Button>
          <Button disabled={busy || !selected} onClick={() => void perform(async () => {
            accept(await mutateLoreMaterial(projectId, item.id, { op: 'cover', asset_id: selected!.id }))
            toast.success(t('lore.library.coverSaved'))
            onClose()
          })}>{busy && <Spinner data-icon="inline-start" />}{t('lore.materials.setCover')}</Button>
        </>
      }>
      <div className="flex flex-wrap gap-2">
        <Button variant={action === 'upload' ? 'default' : 'outline'} disabled={busy} onClick={() => fileInput.current?.click()}><Upload data-icon="inline-start" />{t('lore.library.uploadCover')}</Button>
        <Button variant="outline" disabled={busy || !imageConfigured || !item.enabled} onClick={() => setGenerateOpen(true)}><Sparkles data-icon="inline-start" />{t(currentCoverURL ? 'lore.library.regenerate' : 'lore.library.generateCover')}</Button>
        <input ref={fileInput} type="file" accept="image/png,image/jpeg,image/webp,image/gif" className="hidden" aria-label={t('lore.library.uploadCover')} disabled={busy}
          onChange={e => { const f = e.target.files?.[0]; e.target.value = ''; if (f) void upload(f) }} />
      </div>
      {selected && (
        <div className="flex max-h-64 justify-center overflow-hidden rounded-lg bg-muted">
          <MaterialImage key={loreMaterialURL(projectId, selected)} src={loreMaterialURL(projectId, selected)} alt={selected.name} className="max-h-64 max-w-full object-contain" />
        </div>
      )}
      {images.length ? (
        <div className="grid grid-cols-[repeat(auto-fill,minmax(min(100%,140px),1fr))] gap-3">
          {images.map(image => {
            const src = loreMaterialURL(projectId, image)
            return (
              <button type="button" key={image.id} disabled={busy} aria-label={t('lore.library.selectImage', { name: image.name })} aria-pressed={selectedID === image.id}
                onClick={() => setSelectedID(image.id)}
                className={cn('flex min-w-0 flex-col gap-2 overflow-hidden rounded-lg border p-2 text-left focus-visible:ring-2 focus-visible:ring-ring', selectedID === image.id && 'ring-2 ring-ring')}>
                <div className="aspect-square overflow-hidden rounded bg-muted"><MaterialImage key={src} src={src} alt="" className="size-full object-cover" /></div>
                <span className="flex min-w-0 items-center gap-1 text-xs">{currentCoverURL === src && <Check className="size-3.5 shrink-0" />}<span className="truncate">{image.name}</span></span>
              </button>
            )
          })}
        </div>
      ) : (
        <Empty><EmptyHeader><EmptyMedia variant="icon"><ImagePlus /></EmptyMedia><EmptyTitle>{t('lore.library.noCover')}</EmptyTitle><EmptyDescription>{t('lore.library.coverEmpty')}</EmptyDescription></EmptyHeader></Empty>
      )}
    </MediaDialogShell>
  )
}
