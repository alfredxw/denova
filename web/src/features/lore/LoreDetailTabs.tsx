import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from 'react'
import { useInfiniteQuery, useQuery } from '@tanstack/react-query'
import { ArrowLeft, ArrowUpRight, AudioLines, ChevronDown, FileText, Gamepad2, ImagePlus, Info, MoreHorizontal, Plus, Search, Upload } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { useToolNavigation } from '@/components/Chat/tool-navigation'
import { EmptyState } from '@/components/common/EmptyState'
import { HighlightedText } from '@/components/common/HighlightedText'
import { LoadingState } from '@/components/common/LoadingState'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { Attachment, AttachmentAction, AttachmentActions, AttachmentContent, AttachmentDescription, AttachmentMedia, AttachmentTitle, AttachmentTrigger } from '@/components/ui/attachment'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { Field, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { Progress } from '@/components/ui/progress'
import { Skeleton } from '@/components/ui/skeleton'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { useImageModelConfigured } from '@/features/settings/use-image-model-configured'
import { useSpeechSettings } from '@/features/speech/hooks'
import { speechConfigError } from '@/features/speech/player'
import {
  createAgentCommandID, generateLoreItemImage, generateLoreItemSpeech, getLoreAssets, loreImageURL, loreMaterialURL, mutateLoreMaterial, searchWorkspace, uploadLoreItemMaterial,
  type LoreAsset, type LoreItem, type LoreMaterial, type LoreMaterialMutation, type WorkspaceSearchResult,
} from '@/lib/api'
import { withErrorLogID } from '@/lib/api-client/client'
import { workspaceFileName } from '@/lib/workspace-path'
import { LoreSelect } from './LoreFilters'
import { LoreMaterialDialog, LoreMaterialGenerateDialog, LoreMaterialRemoteDialog, LoreMaterialSpeechDialog, MaterialAudio, useLoreMaterialRunner } from './LoreMediaDialogs'
import { MaterialImage } from './MaterialImage'
import { findNarrativeMentions, getMentionBranches, getMentionStories, readNarrativeSource, type NarrativeMention } from './mentions-api'

const FILE_MATCH_LIMIT = 100

/** Both editors share detail tabs; media responses never replace text being edited in flight. */
export function LoreDetailTabs({ projectId, item, onChange, onInspectMaterial, children }: {
  projectId: string; item: LoreItem; onChange: (item: LoreItem) => void; onInspectMaterial?: (material: LoreMaterial) => void; children: ReactNode
}) {
  const { t } = useTranslation(), current = useRef(item); current.current = item
  const applyMedia = (saved: LoreItem) => { if (saved.id === current.current.id) onChange({ ...current.current, image: saved.image, materials: saved.materials, resolved_materials: saved.resolved_materials }) }
  return (
    <Tabs key={item.id} defaultValue="setting" className="flex min-h-0 min-w-0 flex-1 flex-col gap-0">
      <div className="flex shrink-0 flex-wrap items-center gap-3 border-b px-3 py-1">
        {item.image && <img referrerPolicy="no-referrer" src={loreImageURL(projectId, item)} alt="" className="size-8 rounded object-cover" />}
        <TabsList variant="line" className="max-w-full flex-wrap justify-start gap-x-3 gap-y-2 group-data-horizontal/tabs:h-auto">
          <TabsTrigger value="setting" className="flex-none">{t('lore.materials.settingTab')}</TabsTrigger>
          <TabsTrigger value="materials" className="flex-none">{t('lore.materials.tab', { count: item.resolved_materials?.length ?? 0 })}</TabsTrigger>
          <TabsTrigger value="mentions" className="flex-none">{t('lore.mentions.tab')}</TabsTrigger>
        </TabsList>
      </div>
      <TabsContent value="setting" className="flex min-h-0 flex-1 flex-col">{children}</TabsContent>
      <TabsContent value="mentions" className="flex min-h-0 flex-1 flex-col"><LoreMentions key={`${projectId}:${item.id}`} projectId={projectId} item={item} /></TabsContent>
      <TabsContent value="materials" className="min-h-0 flex-1 overflow-y-auto"><LoreMaterialsPanel key={`${projectId}:${item.id}`} projectId={projectId} item={item} onChanged={applyMedia} onInspectMaterial={onInspectMaterial} /></TabsContent>
    </Tabs>
  )
}

function LoreMaterialsPanel({ projectId, item, onChanged, onInspectMaterial }: { projectId: string; item: LoreItem; onChanged: (item: LoreItem) => void; onInspectMaterial?: (material: LoreMaterial) => void }) {
  const { t } = useTranslation(), imageConfigured = useImageModelConfigured(projectId), speechConfigured = !speechConfigError(useSpeechSettings().settings)
  const [query, setQuery] = useState(''), [filter, setFilter] = useState('all'), [selected, setSelected] = useState<string | null>(null)
  const [modal, setModal] = useState<'image' | 'speech' | 'remote' | 'picker' | null>(null)
  const [assets, setAssets] = useState<LoreAsset[] | null>(null), [assetsError, setAssetsError] = useState(''), [pickerQuery, setPickerQuery] = useState('')
  const [uploadProgress, setUploadProgress] = useState<{ done: number; total: number } | null>(null), [failed, setFailed] = useState<Array<{ file: File; error: string }>>([])
  const input = useRef<HTMLInputElement>(null), { busy, setBusy, alive, running, accept, perform } = useLoreMaterialRunner(projectId, item.id, onChanged)
  const materials = item.resolved_materials ?? [], selectedMaterial = materials.find(m => m.id === selected)
  const isCover = (m: LoreMaterial) => (item.materials ? m.id === item.materials.cover_asset_id : m.path === item.image?.image_path)
  const runItemOp = (op: () => Promise<LoreItem>) => perform(async () => { accept(await op()) })
  const mutate = (mutation: LoreMaterialMutation) => runItemOp(() => mutateLoreMaterial(projectId, item.id, mutation))

  const upload = async (files: File[]) => {
    if (!files.length || running.current) return
    running.current = true; setBusy(true); setFailed([])
    const errors: Array<{ file: File; error: string }> = []
    for (let done = 0; done < files.length; done++) {
      if (alive.current) setUploadProgress({ done, total: files.length })
      try { accept(await uploadLoreItemMaterial(projectId, item.id, files[done])) } catch (err) { errors.push({ file: files[done], error: err instanceof Error ? err.message : t('lore.materials.failed') }) }
    }
    running.current = false; if (alive.current) { setFailed(errors); setUploadProgress(null); setBusy(false) }
    toast[errors.length ? 'error' : 'success'](errors.length ? t('lore.materials.uploadSummary', { success: files.length - errors.length, failed: errors.length }) : t('lore.materials.uploaded', { count: files.length }))
  }
  const loadAssets = async () => { setAssets(null); setAssetsError(''); try { const res = await getLoreAssets(projectId); if (alive.current) setAssets(res) } catch (err) { if (alive.current) setAssetsError(err instanceof Error ? err.message : t('lore.materials.failed')) } }

  const filtered = materials.filter(m => [m.name, m.description ?? '', m.original_name].join('\n').toLowerCase().includes(query.toLowerCase()))
  const pickerAssets = (assets ?? []).filter(a => !materials.some(m => m.id === a.id) && a.original_name.toLowerCase().includes(pickerQuery.toLowerCase()))
  const addActions = [
    { key: 'upload', label: t('lore.materials.upload'), icon: Upload, run: () => input.current?.click(), inEmpty: true },
    { key: 'remote', label: t('lore.materials.fromWeb'), run: () => setModal('remote'), inEmpty: true },
    { key: 'picker', label: t('lore.materials.chooseExisting'), run: () => { setModal('picker'); void loadAssets() }, inEmpty: false },
    ...(imageConfigured ? [{ key: 'image', label: t('lore.materials.generate'), icon: ImagePlus, run: () => setModal('image'), inEmpty: true }] : []),
    ...(speechConfigured ? [{ key: 'speech', label: t('lore.materials.generateSpeech'), icon: AudioLines, run: () => setModal('speech'), inEmpty: true }] : []),
  ]
  const searchBox = (val: string, onChange: (v: string) => void, cls?: string) => (
    <InputGroup className={cls}><InputGroupAddon><Search /></InputGroupAddon><InputGroupInput value={val} onChange={e => onChange(e.target.value)} aria-label={t('lore.materials.search')} placeholder={t('lore.materials.search')} /></InputGroup>
  )

  return (
    <div className="flex min-w-0 flex-col gap-4 p-3 sm:p-4">
      <div className="flex flex-wrap items-center gap-2">
        {searchBox(query, setQuery, 'min-w-40 flex-1')}
        <DropdownMenu><DropdownMenuTrigger asChild><Button disabled={busy}><Plus data-icon="inline-start" />{t('lore.materials.add')}</Button></DropdownMenuTrigger><DropdownMenuContent align="end"><DropdownMenuGroup>{addActions.map(a => <DropdownMenuItem key={a.key} onSelect={a.run}>{a.label}</DropdownMenuItem>)}</DropdownMenuGroup></DropdownMenuContent></DropdownMenu>
        <input ref={input} className="hidden" type="file" accept="image/png,image/jpeg,image/webp,image/gif,audio/mpeg,audio/wav,.mp3,.wav" multiple aria-label={t('lore.materials.upload')} onChange={e => { const files = Array.from(e.currentTarget.files ?? []); e.currentTarget.value = ''; void upload(files) }} />
      </div>
      <ToggleGroup type="single" value={filter} onValueChange={v => { if (v) setFilter(v) }} variant="outline" aria-label={t('lore.materials.filter')}>
        {([['all', 'lore.materials.all'], ['image', 'lore.materials.images'], ['audio', 'lore.materials.audio']] as const).map(([v, k]) => <ToggleGroupItem key={v} value={v}>{t(k)}</ToggleGroupItem>)}
      </ToggleGroup>
      {uploadProgress && <div role="status" className="flex flex-col gap-2"><span className="text-sm">{t('lore.materials.uploadProgress', uploadProgress)}</span><Progress value={(uploadProgress.done / uploadProgress.total) * 100} /></div>}
      {failed.map(({ file, error }, idx) => <Attachment key={`${file.name}:${idx}`} state="error" className="w-full"><AttachmentMedia><Upload /></AttachmentMedia><AttachmentContent><AttachmentTitle>{file.name}</AttachmentTitle><AttachmentDescription>{error}</AttachmentDescription></AttachmentContent><AttachmentActions><Button size="sm" variant="outline" disabled={busy} onClick={() => void upload(failed.map(e => e.file))}>{t('lore.materials.retryFailed')}</Button></AttachmentActions></Attachment>)}
      {(['image', 'audio'] as const).map(kind => {
        if (filter !== 'all' && filter !== kind) return null
        const group = filtered.filter(m => m.mime_type.startsWith(`${kind}/`)); if (!group.length) return null
        const heading = t(kind === 'image' ? 'lore.materials.images' : 'lore.materials.audio')
        return (
          <section key={kind} className="flex min-w-0 flex-col gap-2" aria-label={heading}>
            <h3 className="text-sm font-medium">{heading} · {group.length}</h3>
            <div className={kind === 'image' ? 'grid grid-cols-[repeat(auto-fill,minmax(min(100%,10rem),1fr))] gap-3' : 'flex flex-col gap-2'}>{group.map(m => <MaterialCard key={m.id} projectId={projectId} material={m} cover={isCover(m)} disabled={busy} onOpen={() => setSelected(m.id)} onMutate={mutate} />)}</div>
          </section>
        )
      })}
      {!filtered.some(m => filter === 'all' || m.mime_type.startsWith(`${filter}/`)) && (
        <Empty>
          <EmptyHeader><EmptyTitle>{t(materials.length ? 'lore.materials.noMatches' : 'lore.materials.empty')}</EmptyTitle><EmptyDescription>{t('lore.materials.emptyHint')}</EmptyDescription></EmptyHeader>
          <div className="flex flex-wrap justify-center gap-2">{addActions.filter(a => a.inEmpty).map(a => <Button key={a.key} variant="outline" disabled={busy} onClick={a.run}>{a.icon && <a.icon data-icon="inline-start" />}{a.label}</Button>)}</div>
        </Empty>
      )}
      {modal === 'remote' && <LoreMaterialRemoteDialog busy={busy} onClose={() => setModal(null)} onSave={mutate} />}
      {selectedMaterial && <LoreMaterialDialog key={selectedMaterial.id} projectId={projectId} itemName={item.name} material={selectedMaterial} cover={isCover(selectedMaterial)} busy={busy} onClose={() => setSelected(null)} onMutate={mutate} onInspect={onInspectMaterial} />}
      {modal === 'image' && <LoreMaterialGenerateDialog busy={busy} onClose={() => setModal(null)} onGenerate={req => runItemOp(() => generateLoreItemImage(projectId, item.id, { ...req, command_id: req.mode === 'agent' ? createAgentCommandID() : undefined }))} />}
      {modal === 'speech' && <LoreMaterialSpeechDialog itemName={item.name} busy={busy} onClose={() => setModal(null)} onGenerate={req => runItemOp(() => generateLoreItemSpeech(projectId, item.id, req))} />}
      <Dialog open={modal === 'picker'} onOpenChange={open => { if (!open) setModal(null) }}>
        <DialogContent className="max-h-[85dvh] overflow-y-auto sm:max-w-2xl">
          <DialogHeader><DialogTitle>{t('lore.materials.chooseExisting')}</DialogTitle><DialogDescription>{t('lore.materials.chooseHint')}</DialogDescription></DialogHeader>
          {searchBox(pickerQuery, setPickerQuery)}
          {assetsError ? <div role="alert"><p>{assetsError}</p><Button variant="outline" onClick={() => void loadAssets()}>{t('common.retry')}</Button></div> : !assets ? <Skeleton className="h-32 w-full" /> : (
            <div className="grid grid-cols-[repeat(auto-fill,minmax(min(100%,9rem),1fr))] gap-2">
              {pickerAssets.map(a => <MaterialCard key={a.id} projectId={projectId} material={{ ...a, name: a.original_name }} disabled={busy} onOpen={() => void mutate({ op: 'link', asset_id: a.id }).then(ok => { if (ok) setModal(null) })} />)}
              {!pickerAssets.length && <Empty className="col-span-full"><EmptyHeader><EmptyTitle>{t('lore.materials.noMatches')}</EmptyTitle></EmptyHeader></Empty>}
            </div>
          )}
        </DialogContent>
      </Dialog>
    </div>
  )
}

function MaterialCard({ projectId, material, cover, disabled, onOpen, onMutate }: { projectId: string; material: LoreMaterial; cover?: boolean; disabled?: boolean; onOpen: () => void; onMutate?: (m: LoreMaterialMutation) => Promise<boolean> }) {
  const { t } = useTranslation(), image = material.mime_type.startsWith('image/'), url = loreMaterialURL(projectId, material)
  return (
    <Attachment orientation={image ? 'vertical' : 'horizontal'} className="w-full has-data-[slot=attachment-content]:w-full" aria-label={material.name}>
      <AttachmentMedia variant={image ? 'image' : 'icon'}>{image ? <MaterialImage key={url} src={url} alt="" /> : <AudioLines />}</AttachmentMedia>
      <AttachmentContent><AttachmentTitle>{material.name}</AttachmentTitle><AttachmentDescription>{material.description || material.original_name}</AttachmentDescription>{material.url && <Badge variant="outline">{t('lore.materials.webSource')}</Badge>}{cover && <Badge variant="secondary">{t('lore.materials.cover')}</Badge>}</AttachmentContent>
      <AttachmentTrigger aria-label={t('lore.materials.open', { name: material.name })} disabled={disabled} onClick={onOpen} />
      {onMutate && <AttachmentActions><DropdownMenu><DropdownMenuTrigger asChild><AttachmentAction aria-label={t('lore.materials.actions', { name: material.name })} disabled={disabled}><MoreHorizontal /></AttachmentAction></DropdownMenuTrigger><DropdownMenuContent><DropdownMenuGroup><DropdownMenuItem onSelect={onOpen}>{t('lore.materials.details')}</DropdownMenuItem>{material.url && <DropdownMenuItem onSelect={() => void onMutate({ op: 'localize', asset_id: material.id })}>{t('lore.materials.saveLocally')}</DropdownMenuItem>}{image && <DropdownMenuItem onSelect={() => void onMutate({ op: 'cover', asset_id: cover ? '' : material.id })}>{t(cover ? 'lore.materials.clearCover' : 'lore.materials.setCover')}</DropdownMenuItem>}<DropdownMenuItem onSelect={() => void onMutate({ op: 'remove', asset_id: material.id })}>{t('lore.materials.remove')}</DropdownMenuItem></DropdownMenuGroup></DropdownMenuContent></DropdownMenu></AttachmentActions>}
      {!image && onMutate && <AttachmentActions className="w-full"><MaterialAudio src={url} name={material.name} /></AttachmentActions>}
    </Attachment>
  )
}

/** Object-scoped text evidence; queries and previews never mutate Lore or Game selection. */
function LoreMentions({ projectId, item }: { projectId: string; item: LoreItem }) {
  const { t, i18n } = useTranslation(), navigation = useToolNavigation(), inputId = useId()
  const [scope, setScope] = useState<'files' | 'game'>('files'), [query, setQuery] = useState(item.name), [submitted, setSubmitted] = useState('')
  const [storySelection, setStorySelection] = useState(''), [branchSelection, setBranchSelection] = useState<{ story: string; branch: string } | null>(null), [source, setSource] = useState<NarrativeMention | null>(null)
  const pane = useRef<HTMLElement>(null), backButton = useRef<HTMLButtonElement>(null), returnTarget = useRef<HTMLButtonElement | null>(null), returnScroll = useRef(0), articleRef = useRef<HTMLElement>(null)

  const storiesQ = useQuery({ queryKey: ['lore-mention-stories', projectId], queryFn: ({ signal }) => getMentionStories(projectId, signal), enabled: scope === 'game', retry: false })
  const stories = storiesQ.data?.stories ?? [], storyId = stories.find(s => s.id === storySelection)?.id || stories.find(s => s.id === storiesQ.data?.current_story_id)?.id || stories[0]?.id || ''
  const branchesQ = useQuery({ queryKey: ['lore-mention-branches', projectId, storyId], queryFn: ({ signal }) => getMentionBranches(projectId, storyId, signal), enabled: scope === 'game' && Boolean(storyId), retry: false })
  const branches = branchesQ.data ?? [], branchId = branches.find(b => branchSelection?.story === storyId && b.id === branchSelection.branch)?.id || branches.find(b => b.current)?.id || branches[0]?.id || ''
  const filesQ = useQuery({ queryKey: ['lore-mention-files', projectId, submitted], queryFn: ({ signal }) => searchWorkspace(projectId, submitted, FILE_MATCH_LIMIT, { textMentions: true, signal }), enabled: scope === 'files' && Boolean(submitted), retry: false })
  const narrativeQ = useInfiniteQuery({ queryKey: ['lore-mention-narrative', projectId, storyId, branchId, submitted], initialPageParam: '', queryFn: ({ signal, pageParam }) => findNarrativeMentions(projectId, storyId, branchId, submitted, pageParam, signal), getNextPageParam: p => (p.has_more ? p.before_cursor : undefined), enabled: scope === 'game' && Boolean(storyId && branchId && submitted), retry: false })
  const sourceQ = useQuery({ queryKey: ['lore-narrative-source', projectId, storyId, branchId, source?.turn_id, source?.source_revision], queryFn: ({ signal }) => readNarrativeSource(projectId, storyId, branchId, source!.turn_id, source!.source_revision, signal), enabled: Boolean(source), retry: false, gcTime: 0 })

  useEffect(() => { articleRef.current?.querySelector('mark')?.scrollIntoView({ block: 'center' }) }, [sourceQ.data])
  useEffect(() => { setSource(null); returnScroll.current = 0 }, [projectId, storyId, branchId])
  useEffect(() => { if (source) { pane.current?.scrollTo({ top: 0 }); backButton.current?.focus({ preventScroll: true }) } else { pane.current?.scrollTo({ top: returnScroll.current }); returnTarget.current?.focus({ preventScroll: true }) } }, [source])

  const fileGroups = useMemo(() => { const g = new Map<string, WorkspaceSearchResult[]>(); for (const hit of filesQ.data ?? []) g.set(hit.path, [...(g.get(hit.path) ?? []), hit]); return [...g] }, [filesQ.data])
  const narrativeHits = narrativeQ.data?.pages.flatMap(p => p.hits) ?? [], scannedTurns = narrativeQ.data?.pages.reduce((c, p) => c + p.scanned_turns, 0) ?? 0
  const metaLoading = scope === 'game' && (storiesQ.isPending || Boolean(storyId && branchesQ.isPending)), activeQ = scope === 'files' ? filesQ : narrativeQ
  const error = scope === 'game' ? storiesQ.error || branchesQ.error || narrativeQ.error : filesQ.error, loading = Boolean(submitted) && (metaLoading || activeQ.isFetching), hasResults = scope === 'files' ? fileGroups.length > 0 : narrativeHits.length > 0

  const find = () => {
    setSource(null); const next = query.trim(); setSubmitted(next)
    if (next && next === submitted) {
      if (scope === 'game' && (storiesQ.isError || !storyId)) void storiesQ.refetch()
      else if (scope === 'game' && (branchesQ.isError || !branchId)) void branchesQ.refetch()
      else void activeQ.refetch()
    }
    console.info('[lore-mentions] finding text mentions', { projectId, itemId: item.id, scope, storyId, branchId })
  }
  const formatTime = (ts: string) => new Date(ts).toLocaleString(i18n.language)
  const retryErr = (key: string, err: unknown, onRetry: () => void, cls = 'flex flex-col items-start gap-2') => <div className={cls}><InlineErrorNotice message={withErrorLogID(t(key), err)} /><Button variant="outline" size="sm" onClick={onRetry}>{t('common.retry')}</Button></div>
  const renderLine = (key: string | number, line: number, preview: string, action?: ReactNode) => (
    <div key={key} className="flex flex-col gap-2 border-l-2 border-border py-2 pl-3"><div className="text-xs text-muted-foreground">{t('lore.mentions.line', { line })}</div><p className="whitespace-pre-wrap break-words text-sm leading-relaxed"><HighlightedText text={preview} query={submitted} /></p>{action}</div>
  )
  const mentionGroup = (key: string, title: string, meta: string, preview: string, count: number, body: ReactNode) => (
    <Collapsible key={key} className="border-b border-border" data-testid="lore-mention-group">
      <CollapsibleTrigger asChild>
        <Button variant="ghost" className="group h-auto w-full flex-col items-stretch gap-1 rounded-none px-0 py-4 text-left whitespace-normal">
          <span className="flex items-start gap-2"><span className="line-clamp-2 min-w-0 flex-1 break-words font-medium" title={title}>{title}</span><span className="shrink-0 text-xs text-muted-foreground">{t('lore.mentions.matches', { count })}</span><ChevronDown data-icon="inline-end" className="transition-transform group-data-[state=closed]:-rotate-90" /></span>
          <span className="break-all text-xs font-normal text-muted-foreground">{meta}</span>
          <span className="mt-1 whitespace-pre-wrap break-words font-normal leading-relaxed text-muted-foreground"><HighlightedText text={preview} query={submitted} /></span>
        </Button>
      </CollapsibleTrigger>
      <CollapsibleContent className="flex flex-col gap-3 pb-4 pl-2">{body}</CollapsibleContent>
    </Collapsible>
  )

  return (
    <section ref={pane} className="min-h-0 min-w-0 flex-1 overflow-y-auto p-4" aria-label={t('lore.mentions.tab')} data-testid="lore-mentions" onKeyDown={e => { if (e.key === 'Escape' && source) { e.preventDefault(); setSource(null) } }}>
      <div hidden={Boolean(source)}>
        <form onSubmit={e => { e.preventDefault(); find() }} className="flex items-end gap-2">
          <Field className="min-w-0 flex-1"><FieldLabel htmlFor={inputId}>{t('lore.mentions.query')}</FieldLabel><Input id={inputId} value={query} maxLength={1024} onChange={e => { setQuery(e.target.value); setSubmitted(''); setSource(null) }} /></Field>
          <Button type="submit" disabled={!query.trim()}><Search data-icon="inline-start" />{t('lore.mentions.find')}</Button>
        </form>
        <div className="my-4 flex min-w-0 flex-wrap items-center gap-3">
          <ToggleGroup type="single" value={scope} variant="outline" spacing={0} aria-label={t('lore.mentions.scope')} onValueChange={v => { if (v === 'files' || v === 'game') { setScope(v); setSource(null); returnScroll.current = 0 } }}>
            <ToggleGroupItem value="files"><FileText data-icon="inline-start" />{t('lore.mentions.files')}</ToggleGroupItem><ToggleGroupItem value="game"><Gamepad2 data-icon="inline-start" />{t('lore.mentions.game')}</ToggleGroupItem>
          </ToggleGroup>
          {scope === 'files' ? <span className="text-xs text-muted-foreground">{t('lore.mentions.projectScope')}</span> : <>
            {stories.length > 1 ? <LoreSelect label={t('lore.mentions.story')} value={storyId} triggerClassName="min-w-0 max-w-full" onValueChange={v => { setStorySelection(v); setBranchSelection(null); setSource(null) }} options={stories.map(s => ({ value: s.id, label: s.title }))} /> : <span className="min-w-0 break-words text-xs text-muted-foreground">{stories[0]?.title}</span>}
            {branches.length > 0 && <div className="flex min-w-0 max-w-full items-center gap-2"><span className="shrink-0 text-xs text-muted-foreground">{t('lore.mentions.branch')}</span><LoreSelect label={t('lore.mentions.branch')} value={branchId} triggerClassName="min-w-0 max-w-full" onValueChange={v => { setBranchSelection({ story: storyId, branch: v }); setSource(null) }} options={branches.map(b => ({ value: b.id, label: b.title || b.id }))} /></div>}
          </>}
        </div>
        <p className="mb-4 flex items-start gap-2 text-xs leading-relaxed text-muted-foreground"><Info className="mt-0.5 size-3.5 shrink-0" />{t(scope === 'files' ? 'lore.mentions.fileHint' : 'lore.mentions.gameHint')}</p>
        {loading && <LoadingState variant="inline" label={t('lore.mentions.loading')} />}
        {error && retryErr('lore.mentions.failed', error, find, 'my-3 flex flex-col items-start gap-2')}
        <div aria-live="polite" className="my-3 text-xs text-muted-foreground">{submitted && !metaLoading && activeQ.data && t(scope === 'files' ? 'lore.mentions.fileCount' : 'lore.mentions.turnCount', { count: scope === 'files' ? filesQ.data?.length ?? 0 : scannedTurns, sources: scope === 'files' ? fileGroups.length : narrativeHits.length })}</div>
        {!loading && !error && !hasResults && <EmptyState icon={Search} title={t(!submitted ? 'lore.mentions.idle' : scope === 'game' && !storyId ? 'lore.mentions.noStories' : 'lore.mentions.empty')} description={t(!submitted ? 'lore.mentions.idleHint' : scope === 'game' && narrativeQ.hasNextPage ? 'lore.mentions.moreHint' : 'lore.mentions.emptyHint')} />}
        {submitted && scope === 'files' && fileGroups.map(([path, hits]) => mentionGroup(`${submitted}:${path}`, workspaceFileName(path), path, hits[0].preview, hits.length, hits.map((h, i) => renderLine(`${h.line}:${h.column}:${i}`, h.line, h.preview, <Button variant="outline" size="sm" className="self-start" disabled={!navigation} onClick={() => navigation?.open({ kind: 'workspace_file', path, search: { query: submitted, line: h.line } })}>{t('lore.mentions.openFile')}<ArrowUpRight data-icon="inline-end" /></Button>))))}
        {submitted && scope === 'game' && narrativeHits.map(hit => mentionGroup(hit.turn_id, t('lore.mentions.turnAt', { time: formatTime(hit.timestamp) }), branches.find(b => b.id === branchId)?.title || branchId, hit.matches[0].preview, hit.matches.length, <>{hit.matches.map((m, i) => renderLine(i, m.line, m.preview))}{hit.truncated && <p className="text-xs text-muted-foreground">{t('lore.mentions.turnLimit')}</p>}<Button variant="outline" size="sm" className="self-start" onClick={e => { returnTarget.current = e.currentTarget; returnScroll.current = pane.current?.scrollTop ?? 0; setSource(hit) }}>{t('lore.mentions.openTurn')}<ArrowUpRight data-icon="inline-end" /></Button></>))}
        {scope === 'files' && filesQ.data?.length === FILE_MATCH_LIMIT && <p role="status" className="mt-4 text-xs text-muted-foreground">{t('lore.mentions.fileLimit', { count: FILE_MATCH_LIMIT })}</p>}
        {scope === 'game' && submitted && narrativeQ.hasNextPage && <Button className="mt-4" variant="outline" disabled={narrativeQ.isFetching} onClick={() => void narrativeQ.fetchNextPage()}>{t('lore.mentions.more')}</Button>}
      </div>
      {source && (
        <div className="flex min-w-0 flex-col gap-4">
          <div className="sticky -top-4 -mx-4 z-10 flex flex-wrap items-center justify-between gap-3 bg-background px-4 py-2"><Button ref={backButton} variant="ghost" size="sm" onClick={() => setSource(null)}><ArrowLeft data-icon="inline-start" />{t('lore.mentions.back')}</Button><span className="text-xs text-muted-foreground">{t('lore.mentions.readOnly')}</span></div>
          <h3 className="text-sm font-medium">{t('lore.mentions.turnAt', { time: formatTime(source.timestamp) })}</h3>
          <p className="text-xs text-muted-foreground">{t('lore.mentions.readOnlyHint')}</p>
          {sourceQ.isPending && <LoadingState variant="panel" label={t('lore.mentions.loading')} />}
          {sourceQ.error && retryErr('lore.mentions.sourceFailed', sourceQ.error, () => { void sourceQ.refetch() })}
          {sourceQ.data && !sourceQ.error && <article ref={articleRef} data-testid="lore-mention-source" className="whitespace-pre-wrap break-words text-sm leading-8"><HighlightedText text={sourceQ.data.narrative} query={submitted} /></article>}
        </div>
      )}
    </section>
  )
}
