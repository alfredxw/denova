import { useRef, useState } from 'react'
import { AudioLines, ImagePlus, MoreHorizontal, Plus, Search, Upload } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { Attachment, AttachmentAction, AttachmentActions, AttachmentContent, AttachmentDescription, AttachmentMedia, AttachmentTitle, AttachmentTrigger } from '@/components/ui/attachment'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { Progress } from '@/components/ui/progress'
import { Skeleton } from '@/components/ui/skeleton'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { useImageModelConfigured } from '@/features/settings/use-image-model-configured'
import { useSpeechSettings } from '@/features/speech/hooks'
import { speechConfigError } from '@/features/speech/player'
import {
  createAgentCommandID, generateLoreItemImage, generateLoreItemSpeech, getLoreAssets,
  loreMaterialURL, mutateLoreMaterial, uploadLoreItemMaterial,
  type LoreAsset, type LoreItem, type LoreMaterial, type LoreMaterialMutation,
} from '@/lib/api'
import {
  LoreMaterialDialog, LoreMaterialGenerateDialog, LoreMaterialRemoteDialog,
  LoreMaterialSpeechDialog, MaterialAudio, useLoreMaterialRunner,
} from './LoreMediaDialogs'
import { MaterialImage } from './MaterialImage'

export function LoreMaterialsPanel({ projectId, item, onChanged, onInspectMaterial }: {
  projectId: string; item: LoreItem; onChanged: (item: LoreItem) => void; onInspectMaterial?: (material: LoreMaterial) => void
}) {
  const { t } = useTranslation()
  const imageConfigured = useImageModelConfigured(projectId)
  const { settings: speechSettings } = useSpeechSettings()
  const speechConfigured = !speechConfigError(speechSettings)
  const [query, setQuery] = useState('')
  const [filter, setFilter] = useState('all')
  const [selected, setSelected] = useState<string | null>(null)
  const [generateOpen, setGenerateOpen] = useState<'image' | 'speech' | null>(null)
  const [pickerOpen, setPickerOpen] = useState(false)
  const [remoteOpen, setRemoteOpen] = useState(false)
  const [assets, setAssets] = useState<LoreAsset[] | null>(null)
  const [assetsError, setAssetsError] = useState('')
  const [pickerQuery, setPickerQuery] = useState('')
  const [uploadProgress, setUploadProgress] = useState<{ done: number; total: number } | null>(null)
  const [failed, setFailed] = useState<Array<{ file: File; error: string }>>([])
  const input = useRef<HTMLInputElement>(null)
  const { busy, setBusy, alive, running, accept, perform } = useLoreMaterialRunner(projectId, item.id, onChanged)
  const materials = item.resolved_materials ?? []
  const selectedMaterial = materials.find(m => m.id === selected)
  const isCover = (m: LoreMaterial) => item.materials ? m.id === item.materials.cover_asset_id : m.path === item.image?.image_path
  const runItemOp = (op: () => Promise<LoreItem>) => perform(async () => { accept(await op()) })
  const mutate = (mutation: LoreMaterialMutation) => runItemOp(() => mutateLoreMaterial(projectId, item.id, mutation))

  const upload = async (files: File[]) => {
    if (!files.length || running.current) return
    running.current = true; setBusy(true); setFailed([])
    const errors: Array<{ file: File; error: string }> = []
    for (let done = 0; done < files.length; done++) {
      if (alive.current) setUploadProgress({ done, total: files.length })
      try { accept(await uploadLoreItemMaterial(projectId, item.id, files[done])) }
      catch (error) { errors.push({ file: files[done], error: error instanceof Error ? error.message : t('lore.materials.failed') }) }
    }
    running.current = false
    if (alive.current) { setFailed(errors); setUploadProgress(null); setBusy(false) }
    if (errors.length) toast.error(t('lore.materials.uploadSummary', { success: files.length - errors.length, failed: errors.length }))
    else toast.success(t('lore.materials.uploaded', { count: files.length }))
  }

  const loadAssets = async () => {
    setAssets(null); setAssetsError('')
    try { const result = await getLoreAssets(projectId); if (alive.current) setAssets(result) }
    catch (error) { if (alive.current) setAssetsError(error instanceof Error ? error.message : t('lore.materials.failed')) }
  }

  const filtered = materials.filter(m => [m.name, m.description ?? '', m.original_name].join('\n').toLowerCase().includes(query.toLowerCase()))
  const pickerAssets = (assets ?? []).filter(a => !materials.some(m => m.id === a.id) && a.original_name.toLowerCase().includes(pickerQuery.toLowerCase()))

  return (
    <div className="flex min-w-0 flex-col gap-4 p-3 sm:p-4">
      <div className="flex flex-wrap items-center gap-2">
        <InputGroup className="min-w-40 flex-1">
          <InputGroupAddon><Search /></InputGroupAddon>
          <InputGroupInput value={query} onChange={e => setQuery(e.target.value)} aria-label={t('lore.materials.search')} placeholder={t('lore.materials.search')} />
        </InputGroup>
        <DropdownMenu>
          <DropdownMenuTrigger asChild><Button disabled={busy}><Plus data-icon="inline-start" />{t('lore.materials.add')}</Button></DropdownMenuTrigger>
          <DropdownMenuContent align="end"><DropdownMenuGroup>
            <DropdownMenuItem onSelect={() => input.current?.click()}>{t('lore.materials.upload')}</DropdownMenuItem>
            <DropdownMenuItem onSelect={() => setRemoteOpen(true)}>{t('lore.materials.fromWeb')}</DropdownMenuItem>
            <DropdownMenuItem onSelect={() => { setPickerOpen(true); void loadAssets() }}>{t('lore.materials.chooseExisting')}</DropdownMenuItem>
            {imageConfigured && <DropdownMenuItem onSelect={() => setGenerateOpen('image')}>{t('lore.materials.generate')}</DropdownMenuItem>}
            {speechConfigured && <DropdownMenuItem onSelect={() => setGenerateOpen('speech')}>{t('lore.materials.generateSpeech')}</DropdownMenuItem>}
          </DropdownMenuGroup></DropdownMenuContent>
        </DropdownMenu>
        <input ref={input} className="hidden" type="file" accept="image/png,image/jpeg,image/webp,image/gif,audio/mpeg,audio/wav,.mp3,.wav" multiple aria-label={t('lore.materials.upload')}
          onChange={e => { const files = Array.from(e.currentTarget.files ?? []); e.currentTarget.value = ''; void upload(files) }} />
      </div>
      <ToggleGroup type="single" value={filter} onValueChange={v => { if (v) setFilter(v) }} variant="outline" aria-label={t('lore.materials.filter')}>
        <ToggleGroupItem value="all">{t('lore.materials.all')}</ToggleGroupItem>
        <ToggleGroupItem value="image">{t('lore.materials.images')}</ToggleGroupItem>
        <ToggleGroupItem value="audio">{t('lore.materials.audio')}</ToggleGroupItem>
      </ToggleGroup>
      {uploadProgress && (
        <div role="status" className="flex flex-col gap-2">
          <span className="text-sm">{t('lore.materials.uploadProgress', uploadProgress)}</span>
          <Progress value={(uploadProgress.done / uploadProgress.total) * 100} />
        </div>
      )}
      {failed.map(({ file, error }, index) => (
        <Attachment key={`${file.name}:${index}`} state="error" className="w-full">
          <AttachmentMedia><Upload /></AttachmentMedia>
          <AttachmentContent><AttachmentTitle>{file.name}</AttachmentTitle><AttachmentDescription>{error}</AttachmentDescription></AttachmentContent>
          <AttachmentActions>
            <Button size="sm" variant="outline" disabled={busy} onClick={() => void upload(failed.map(entry => entry.file))}>{t('lore.materials.retryFailed')}</Button>
          </AttachmentActions>
        </Attachment>
      ))}
      {(['image', 'audio'] as const).map(kind => {
        if (filter !== 'all' && filter !== kind) return null
        const group = filtered.filter(m => m.mime_type.startsWith(`${kind}/`))
        if (!group.length) return null
        const heading = t(kind === 'image' ? 'lore.materials.images' : 'lore.materials.audio')
        return (
          <section key={kind} className="flex min-w-0 flex-col gap-2" aria-label={heading}>
            <h3 className="text-sm font-medium">{heading} · {group.length}</h3>
            <div className={kind === 'image' ? 'grid grid-cols-[repeat(auto-fill,minmax(min(100%,10rem),1fr))] gap-3' : 'flex flex-col gap-2'}>
              {group.map(material => <MaterialCard key={material.id} projectId={projectId} material={material} cover={isCover(material)} disabled={busy} onOpen={() => setSelected(material.id)} onMutate={mutate} />)}
            </div>
          </section>
        )
      })}
      {!filtered.some(m => filter === 'all' || m.mime_type.startsWith(`${filter}/`)) && (
        <Empty>
          <EmptyHeader>
            <EmptyTitle>{t(materials.length ? 'lore.materials.noMatches' : 'lore.materials.empty')}</EmptyTitle>
            <EmptyDescription>{t('lore.materials.emptyHint')}</EmptyDescription>
          </EmptyHeader>
          <div className="flex flex-wrap justify-center gap-2">
            <Button variant="outline" disabled={busy} onClick={() => input.current?.click()}><Upload data-icon="inline-start" />{t('lore.materials.upload')}</Button>
            <Button variant="outline" disabled={busy} onClick={() => setRemoteOpen(true)}>{t('lore.materials.fromWeb')}</Button>
            {imageConfigured && <Button variant="outline" disabled={busy} onClick={() => setGenerateOpen('image')}><ImagePlus data-icon="inline-start" />{t('lore.materials.generate')}</Button>}
            {speechConfigured && <Button variant="outline" disabled={busy} onClick={() => setGenerateOpen('speech')}><AudioLines data-icon="inline-start" />{t('lore.materials.generateSpeech')}</Button>}
          </div>
        </Empty>
      )}
      {remoteOpen && <LoreMaterialRemoteDialog busy={busy} onClose={() => setRemoteOpen(false)} onSave={mutate} />}
      {selectedMaterial && (
        <LoreMaterialDialog key={selectedMaterial.id} projectId={projectId} itemName={item.name} material={selectedMaterial}
          cover={isCover(selectedMaterial)} busy={busy} onClose={() => setSelected(null)} onMutate={mutate} onInspect={onInspectMaterial} />
      )}
      {generateOpen === 'image' && (
        <LoreMaterialGenerateDialog busy={busy} onClose={() => setGenerateOpen(null)}
          onGenerate={req => runItemOp(() => generateLoreItemImage(projectId, item.id, { ...req, command_id: req.mode === 'agent' ? createAgentCommandID() : undefined }))} />
      )}
      {generateOpen === 'speech' && (
        <LoreMaterialSpeechDialog itemName={item.name} busy={busy} onClose={() => setGenerateOpen(null)}
          onGenerate={req => runItemOp(() => generateLoreItemSpeech(projectId, item.id, req))} />
      )}
      <Dialog open={pickerOpen} onOpenChange={setPickerOpen}>
        <DialogContent className="max-h-[85dvh] overflow-y-auto sm:max-w-2xl">
          <DialogHeader><DialogTitle>{t('lore.materials.chooseExisting')}</DialogTitle><DialogDescription>{t('lore.materials.chooseHint')}</DialogDescription></DialogHeader>
          <InputGroup>
            <InputGroupAddon><Search /></InputGroupAddon>
            <InputGroupInput value={pickerQuery} onChange={e => setPickerQuery(e.target.value)} aria-label={t('lore.materials.search')} placeholder={t('lore.materials.search')} />
          </InputGroup>
          {assetsError ? (
            <div role="alert"><p>{assetsError}</p><Button variant="outline" onClick={() => void loadAssets()}>{t('common.retry')}</Button></div>
          ) : !assets ? <Skeleton className="h-32 w-full" /> : (
            <div className="grid grid-cols-[repeat(auto-fill,minmax(min(100%,9rem),1fr))] gap-2">
              {pickerAssets.map(asset => (
                <MaterialCard key={asset.id} projectId={projectId} material={{ ...asset, name: asset.original_name }} disabled={busy}
                  onOpen={() => void mutate({ op: 'link', asset_id: asset.id }).then(ok => { if (ok) setPickerOpen(false) })} />
              ))}
              {!pickerAssets.length && <Empty className="col-span-full"><EmptyHeader><EmptyTitle>{t('lore.materials.noMatches')}</EmptyTitle></EmptyHeader></Empty>}
            </div>
          )}
        </DialogContent>
      </Dialog>
    </div>
  )
}

function MaterialCard({ projectId, material, cover, disabled, onOpen, onMutate }: {
  projectId: string; material: LoreMaterial; cover?: boolean; disabled?: boolean; onOpen: () => void; onMutate?: (mutation: LoreMaterialMutation) => Promise<boolean>
}) {
  const { t } = useTranslation()
  const image = material.mime_type.startsWith('image/')
  const url = loreMaterialURL(projectId, material)
  return (
    <Attachment orientation={image ? 'vertical' : 'horizontal'} className="w-full has-data-[slot=attachment-content]:w-full" aria-label={material.name}>
      <AttachmentMedia variant={image ? 'image' : 'icon'}>
        {image ? <MaterialImage key={url} src={url} alt="" /> : <AudioLines />}
      </AttachmentMedia>
      <AttachmentContent>
        <AttachmentTitle>{material.name}</AttachmentTitle>
        <AttachmentDescription>{material.description || material.original_name}</AttachmentDescription>
        {material.url && <Badge variant="outline">{t('lore.materials.webSource')}</Badge>}
        {cover && <Badge variant="secondary">{t('lore.materials.cover')}</Badge>}
      </AttachmentContent>
      <AttachmentTrigger aria-label={t('lore.materials.open', { name: material.name })} disabled={disabled} onClick={onOpen} />
      {onMutate && (
        <AttachmentActions>
          <DropdownMenu>
            <DropdownMenuTrigger asChild><AttachmentAction aria-label={t('lore.materials.actions', { name: material.name })} disabled={disabled}><MoreHorizontal /></AttachmentAction></DropdownMenuTrigger>
            <DropdownMenuContent><DropdownMenuGroup>
              <DropdownMenuItem onSelect={onOpen}>{t('lore.materials.details')}</DropdownMenuItem>
              {material.url && <DropdownMenuItem onSelect={() => void onMutate({ op: 'localize', asset_id: material.id })}>{t('lore.materials.saveLocally')}</DropdownMenuItem>}
              {image && <DropdownMenuItem onSelect={() => void onMutate({ op: 'cover', asset_id: cover ? '' : material.id })}>{t(cover ? 'lore.materials.clearCover' : 'lore.materials.setCover')}</DropdownMenuItem>}
              <DropdownMenuItem onSelect={() => void onMutate({ op: 'remove', asset_id: material.id })}>{t('lore.materials.remove')}</DropdownMenuItem>
            </DropdownMenuGroup></DropdownMenuContent>
          </DropdownMenu>
        </AttachmentActions>
      )}
      {!image && onMutate && <AttachmentActions className="w-full"><MaterialAudio src={url} name={material.name} /></AttachmentActions>}
    </Attachment>
  )
}
