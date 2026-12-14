import { useEffect, useRef, useState, type ReactNode } from 'react'
import { ExternalLink } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { ButtonGroup } from '@/components/ui/button-group'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldDescription, FieldGroup, FieldLabel, FieldLegend, FieldSet } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { useBookCreation } from '@/components/workbench/book-creation'
import { CompatibilityReport } from '@/components/workbench/CharacterCardImportDialog'
import { GameDefaultsSelection, type GameDefaultOption } from '@/features/interactive/components/GameDefaultsSelection'
import { gameDefaultFields, type GameCreationDefaults, type GameDefaultField } from '@/features/interactive/game-creation-defaults'
import { notifyLoreUpdated } from '@/features/lore/events'
import type { CatalogEntry } from '@/features/platform/api'
import { importExtensionSource } from '@/features/platform/extension-navigation'
import { fetchProjectSettings, invalidateSettingsCache } from '@/features/settings/api'
import { createBook } from '@/lib/api'
import { randomUUID } from '@/lib/uuid'
import {
  dependencySelection, discardPreview, downloadBlob, downloadExport, exchange, isCollectionKind,
  previewSource, useDialogAction, useMarketBooks, type ExportDefinition, type ExportPlan,
  type ExportResource, type Installation, type LocalRef, type PackagePreview, type Plan, type PlanRequest,
  type Preview, type Source, type UpdateItem,
} from './api'
import { ExportResourcePicker, ImportResourcePicker, MarketSelect } from './ResourcePicker'

export type ResourceInput = { kind: 'github' | 'https_zip'; url: string; ref?: string; path?: string } | { kind: 'file'; file?: File } | { kind: 'directory'; directory: string }
export interface ImportDialogProps {
  source?: Source; initialInput?: ResourceInput; preview?: Preview; installation?: Installation; projectID?: string
  initialScope?: string; installedExtensions?: CatalogEntry[]; onClose: () => void; onInstalled: (installation: Installation) => void | Promise<void>
}

const initialSelectedFor = (c?: PackagePreview, inst?: Installation) => c?.resources.filter((r) => r.kind !== 'project.creator' && (!inst || inst.bindings.some((b) => b.resource_id === r.id))).map((r) => r.id) || []
const exportKey = (v: ExportResource) => JSON.stringify(v.local)
const CheckRow = ({ id, label, checked, disabled, onChange }: { id: string; label: string; checked: boolean; disabled?: boolean; onChange: (c: boolean) => void }) =>
  <Field orientation="horizontal"><Checkbox id={id} disabled={disabled} checked={checked} onCheckedChange={(c) => onChange(c === true)} /><FieldLabel htmlFor={id}>{label}</FieldLabel></Field>
const TextField = ({ id, label, value, onChange, placeholder, disabled, type, description }: { id: string; label: string; value: string; onChange: (v: string) => void; placeholder?: string; disabled?: boolean; type?: string; description?: string }) =>
  <Field data-disabled={disabled || undefined}><FieldLabel htmlFor={id}>{label}</FieldLabel><Input id={id} type={type} value={value} disabled={disabled} placeholder={placeholder} onChange={(e) => onChange(e.target.value)} />{description && <FieldDescription>{description}</FieldDescription>}</Field>
const SelectField = ({ id, label, description, disabled, children, ...props }: { id?: string; label: string; description?: string; disabled?: boolean; children?: ReactNode } & Omit<Parameters<typeof MarketSelect>[0], 'id' | 'disabled'>) =>
  <Field data-disabled={disabled || undefined}><FieldLabel htmlFor={id}>{label}</FieldLabel><MarketSelect id={id} disabled={disabled} {...props} />{description && <FieldDescription>{description}</FieldDescription>}{children}</Field>
function MarketDialog({ title, description, error, className = 'max-h-[90dvh] overflow-y-auto', lockOutside, onClose, cancelDisabled, cancelLabel, onCancel, primary, children }: {
  title: string; description: string; error: string; className?: string; lockOutside?: boolean; onClose: () => void; cancelDisabled?: boolean; cancelLabel: string; onCancel: () => void
  primary?: { label: string; disabled: boolean; onClick: () => void }; children: ReactNode
}) {
  return <Dialog open onOpenChange={(open) => { if (!open) onClose() }}>
    <DialogContent className={className} onInteractOutside={lockOutside ? (e) => e.preventDefault() : undefined}>
      <DialogHeader><DialogTitle>{title}</DialogTitle><DialogDescription>{description}</DialogDescription></DialogHeader>
      {children}
      {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
      <DialogFooter>
        <Button variant="outline" disabled={cancelDisabled} onClick={onCancel}>{cancelLabel}</Button>
        {primary && <Button disabled={primary.disabled} onClick={primary.onClick}>{primary.label}</Button>}
      </DialogFooter>
    </DialogContent>
  </Dialog>
}

function packageDefaultOptions(c: PackagePreview, resources: string[]): GameDefaultOption[] {
  const defs = c.game_defaults
  if (!defs) return []
  return gameDefaultFields.filter((f) => defs[f] !== undefined).map((field) => {
    const val = defs[field], ids = field === 'default_background' ? [defs.default_background!.resource_id] : Array.isArray(val) ? val : [val as string]
    return { field, name: ids.map((id) => c.resources.find((r) => r.id === id)?.name || id).join(' · '), available: ids.every((id) => resources.includes(id)) }
  })
}

function ImportGameDefaults({ candidate, resources, projectID, newBook, selected, onChange }: {
  candidate: PackagePreview; resources: string[]; projectID: string; newBook: boolean; selected: GameDefaultField[]; onChange: (f: GameDefaultField[]) => void
}) {
  const { t } = useTranslation()
  const [current, setCurrent] = useState<{ projectID: string; defaults?: GameCreationDefaults }>()
  const [failed, setFailed] = useState(false)
  useEffect(() => {
    if (newBook || !projectID) return
    let cancelled = false; setFailed(false)
    void fetchProjectSettings(projectID).then((s) => { if (!cancelled) setCurrent({ projectID, defaults: s.workspace?.game_creation_defaults }) })
      .catch((e) => { console.error('[game-defaults] failed to load book defaults', e); if (!cancelled) setFailed(true) })
    return () => { cancelled = true }
  }, [newBook, projectID])
  const ready = newBook || (!!projectID && current?.projectID === projectID)
  const options = packageDefaultOptions(candidate, resources).map((o) => ({ ...o, previous: !newBook && current?.projectID === projectID && current.defaults?.[o.field] !== undefined ? t('gameDefaults.configured') : undefined }))
  return <section className="space-y-3 rounded-xl border p-4" aria-label={t('gameDefaults.packageTitle')}>
    <CheckRow id="adopt-game-defaults" label={t('gameDefaults.adopt')} disabled={!ready} checked={selected.length > 0} onChange={(c) => onChange(c ? options.filter((o) => o.available && o.previous === undefined).map((o) => o.field) : [])} />
    <FieldDescription>{t('gameDefaults.help')}</FieldDescription>
    {failed && <p role="alert" className="text-sm text-destructive">{t('gameDefaults.loadFailed')}</p>}
    <GameDefaultsSelection options={options} selected={selected} onChange={onChange} disabled={!ready} />
  </section>
}

function UpdateReview({ items, resolutions, busy, onResolve }: { items: UpdateItem[]; resolutions: NonNullable<PlanRequest['resolutions']>; busy: boolean; onResolve: (items: UpdateItem[], choice: string) => void }) {
  const { t } = useTranslation()
  const conflicts = items.filter((i) => i.conflict)
  const choices = conflicts.map((i) => resolutions[i.resource_id]?.[i.member_id || ''] || '')
  return <section className="flex min-w-0 flex-col gap-3" aria-label={t('market.update.review')}>
    <p className="text-sm text-muted-foreground">{t('market.update.help')}</p>
    {conflicts.length > 0 && <div className="space-y-2">
      <p role="status" className="text-sm text-muted-foreground">{t('market.update.conflictSummary', { count: conflicts.length, replaceCount: choices.filter((c) => c === 'remote').length, keepCount: choices.filter((c) => c === 'keep').length, pendingCount: choices.filter((c) => c === '').length })}</p>
      <ButtonGroup aria-label={t('market.update.resolveAll')} className="w-full">{([['remote', 'market.update.replaceAll'], ['keep', 'market.update.keepAll'], ['', 'market.update.pendingAll']] as const).map(([c, key]) => <Button key={key} variant="outline" className="h-auto min-h-8 flex-1 whitespace-normal" disabled={busy} onClick={() => onResolve(conflicts, c)}>{t(key)}</Button>)}</ButtonGroup>
    </div>}
    <ul className="divide-y rounded-lg border">{items.map((item) => {
      const res = resolutions[item.resource_id]?.[item.member_id || ''] || ''
      const state = item.conflict ? res === 'remote' ? 'update' : res === 'keep' ? 'keep' : 'conflict' : item.state
      return <li key={JSON.stringify([item.resource_id, item.member_id])} className="flex min-w-0 flex-col gap-2 p-3">
        <div className="flex min-w-0 flex-wrap items-center justify-between gap-2"><span className="min-w-0 break-words [overflow-wrap:anywhere]">{item.name}</span><Badge variant="outline">{t(`market.update.states.${state}`)}</Badge></div>
        {item.conflict && <Field><MarketSelect value={res || 'pending'} disabled={busy} id={`resolution-${item.resource_id}-${item.member_id || ''}`} ariaLabel={t('market.update.resolve', { name: item.name })} onChange={(v) => onResolve([item], v === 'pending' ? '' : v)} options={[{ value: 'pending', label: t('market.update.pending') }, { value: 'keep', label: t('market.update.keep') }, { value: 'remote', label: t('market.update.remote') }]} /></Field>}
      </li>
    })}</ul>
  </section>
}

export function ImportDialog({
  source, initialInput, preview: initialPreview, installation, projectID: defaultProject,
  initialScope = 'user', installedExtensions = [], onClose, onInstalled,
}: ImportDialogProps) {
  const { t } = useTranslation()
  const bookCreation = useBookCreation()
  const initialCandidate = initialPreview?.candidates.find((c) => !installation || c.package.id === installation.package.id)
  const [preview, setPreview] = useState(initialPreview), [candidateID, setCandidateID] = useState(initialCandidate?.candidate_id || ''), [selected, setSelected] = useState(() => initialSelectedFor(initialCandidate, installation))
  const [plan, setPlan] = useState<Plan>(), [planRequest, setPlanRequest] = useState<PlanRequest>(), [resolutions, setResolutions] = useState<Record<string, Record<string, string>>>({})
  const [input, setInput] = useState<ResourceInput>(initialInput ?? (source && source.kind !== 'file' ? { ...source, url: source.url || '' } : installation ? { kind: 'file' } : { kind: 'github', url: '' }))
  const [projectID, setProjectID] = useState(installation?.project_id || defaultProject || ''), [bookDest, setBookDest] = useState<'new' | 'existing'>('existing'), [bookTitle, setBookTitle] = useState(''), [createdProjectID, setCreatedProjectID] = useState('')
  const [scope, setScope] = useState(initialScope), [grants, setGrants] = useState<Record<string, string[]>>({}), [names, setNames] = useState<Record<string, string>>({})
  const [sharedResources, setSharedResources] = useState<'reuse' | 'copy'>('reuse'), [replace, setReplace] = useState(false), [defaultsSel, setDefaultsSel] = useState<GameDefaultField[] | null>(null)
  const { busy, error, setError, alive, run } = useDialogAction(!!source && !initialInput && !initialPreview, '[market] import operation failed')
  const [books, setBooks] = useMarketBooks(setError)
  const pending = useRef<Promise<void> | undefined>(undefined), downloadedPreview = useRef<Preview | undefined>(undefined)

  const needsPlanReview = plan?.updates?.some((i) => i.conflict && (resolutions[i.resource_id]?.[i.member_id || ''] || '') !== (i.resolution || '')) ?? false
  const candidate = preview?.candidates.find((c) => c.candidate_id === candidateID)
  const requested = dependencySelection(candidate?.resources || [], selected)
  const canCreateBook = !installation && candidate?.resources.some((r) => ['lore.collection', 'project.creator'].includes(r.kind) && requested.includes(r.id))
  const creatingBook = canCreateBook && bookDest === 'new'
  const availableResources = candidate?.resources.filter((r) => !preview?.character || r.kind !== 'project.cover' || creatingBook || (!!createdProjectID && projectID === createdProjectID)) || []
  const chosen = requested.filter((id) => availableResources.some((r) => r.id === id))
  const resources = availableResources.filter((r) => chosen.includes(r.id))
  const defaultOptions = candidate ? packageDefaultOptions(candidate, chosen) : []
  const defaultFields = (defaultsSel ?? (creatingBook ? defaultOptions.filter((o) => o.available).map((o) => o.field) : [])).filter((f) => defaultOptions.some((o) => o.field === f && o.available))
  const needsProject = resources.some((r) => ['lore.collection', 'game.openings', 'project.cover', 'project.creator'].includes(r.kind)) || (resources.some((r) => r.kind === 'skill') && scope === 'workspace') || defaultFields.length > 0

  const permissionGrants = (r: Preview['candidates'][number]['resources'][number]) => {
    const ext = installation && r.extension ? installedExtensions.find((i) => !i.removed && i.kind === r.extension?.kind && i.id === r.extension.manifest.id) : undefined
    const rel = ext?.releases.find((i) => i.ref.releaseId === ext.currentRelease), perms = r.extension?.manifest.permissions
    return [...new Set([...(perms?.required ?? []), ...(grants[r.id] ?? rel?.grants ?? ext?.grants ?? []).filter((p) => perms?.optional?.includes(p))])]
  }
  const sourceReady = input.kind === 'file' ? input.file : input.kind === 'directory' ? input.directory.trim() : input.url.trim()
  const srcRef = source || installation?.source
  const downloadURL = srcRef?.kind === 'github' && srcRef.url ? `${srcRef.url.replace(/\/$/, '')}/archive/${encodeURIComponent(srcRef.ref || 'HEAD')}.zip` : srcRef?.kind === 'https_zip' ? srcRef.url : undefined

  const loadPreview = () => pending.current ?? (pending.current = (async () => {
    const result = await previewSource(input.kind === 'file' ? input.file! : input)
    if (!alive.current) { discardPreview(result); return }
    downloadedPreview.current = result; setPreview(result)
    const picked = result.candidates.find((i) => installation ? i.package.id === installation.package.id : i.candidate_id === (source?.path || '.')) ?? result.candidates[0]
    setCandidateID(picked.candidate_id); setSelected(initialSelectedFor(picked, installation))
  })().finally(() => { pending.current = undefined }))

  useEffect(() => {
    if (source && !initialInput && !initialPreview) void run(loadPreview)
    return () => { if (downloadedPreview.current) { discardPreview(downloadedPreview.current); downloadedPreview.current = undefined } }
  }, [])

  const close = () => { if (busy && preview) return; if (preview) { discardPreview(preview); downloadedPreview.current = undefined } onClose() }

  const handleSubmit = () => void run(async () => {
    if (!preview) { await loadPreview(); return }
    if (!plan) {
      let targetProject = projectID
      if (creatingBook) {
        if (!(await bookCreation.beforeCreate())) return
        const created = await createBook(bookTitle.trim())
        targetProject = created.project_id
        setDefaultsSel(defaultFields); setProjectID(targetProject); setCreatedProjectID(targetProject); setBookDest('existing')
        setBooks((cur) => [...cur, { project_id: targetProject, path: created.workspace, name: created.book_meta.title, author: created.book_meta.author || '', last_opened_at: '' }])
        await bookCreation.onCreated(created.workspace)
      }
      const req: PlanRequest = {
        preview_id: preview.preview_id, candidate_id: candidateID, resources: selected.filter((id) => chosen.includes(id)),
        project_id: targetProject, skill_scope: scope, installation_id: installation?.installation_id,
        grants: Object.fromEntries(resources.filter((r) => r.extension).map((r) => [r.id, permissionGrants(r)])),
        names, shared_resources: sharedResources, replace_modified: replace, update_mode: installation?.update_mode || 'manual',
        ...(defaultFields.length ? { game_defaults_fields: defaultFields } : {}),
      }
      setPlanRequest(req); setResolutions({}); setPlan(await exchange<Plan>('/plans', req)); return
    }
    if (needsPlanReview) { setPlan(await exchange<Plan>('/plans', { ...planRequest, resolutions })); return }
    const installed = await exchange<Installation>(`/plans/${plan.plan_id}/apply`, {})
    if (plan.game_defaults_applied && installed.project_id) invalidateSettingsCache(installed.project_id)
    for (const pid of new Set(installed.bindings.filter((b) => b.local.kind === 'lore.collection').map((b) => b.local.project_id || installed.project_id).filter((id): id is string => Boolean(id)))) notifyLoreUpdated({ projectId: pid, source: 'resource-import' })
    await onInstalled(installed); toast.success(t('market.import.done'))
    if (preview) { discardPreview(preview); downloadedPreview.current = undefined }
    onClose()
  })

  const submitLabel = t(busy ? (!preview && (input.kind === 'github' || input.kind === 'https_zip') ? 'market.import.downloading' : 'market.working') : plan ? (needsPlanReview ? 'market.import.refreshPlan' : installation ? 'market.update.apply' : resources.every((r) => r.kind.startsWith('extension.')) ? 'market.import.installExtensions' : 'market.import.install') : preview ? (creatingBook ? 'market.import.createAndReview' : 'market.import.review') : (input.kind === 'file' || input.kind === 'directory' ? 'market.import.previewLocal' : 'market.import.preview'))
  const submitDisabled = busy || (!!plan?.game_defaults_unavailable?.length && !needsPlanReview) || (!preview && !sourceReady) || (!!preview && !plan && (!chosen.length || (needsProject && (creatingBook ? !bookTitle.trim() : !projectID))))

  return (
    <MarketDialog
      className="max-h-[min(90dvh,56rem)] overflow-y-auto" lockOutside={busy && !!preview} error={error} onClose={close}
      title={t(plan ? 'market.import.confirmTitle' : installation ? 'market.update.review' : 'market.import.title')}
      description={t(plan ? 'market.import.confirmHelp' : installation ? 'market.update.sourceHelp' : source && input.kind !== 'file' ? 'market.contents.selectHelp' : 'market.import.help')}
      cancelDisabled={busy && !!preview} cancelLabel={t(plan ? 'market.back' : 'common.cancel')} onCancel={plan ? () => setPlan(undefined) : close}
      primary={{ label: submitLabel, disabled: submitDisabled, onClick: handleSubmit }}
    >
        {preview?.character && <CompatibilityReport preview={preview.character} />}
        {!preview && <FieldGroup>
          <FieldSet>
            <FieldLegend id="resource-source-kind" variant="label">{t('market.import.source')}</FieldLegend>
            <ToggleGroup type="single" variant="outline" className="w-full flex-wrap justify-start" aria-labelledby="resource-source-kind" value={input.kind} disabled={busy} onValueChange={(kind) => {
              setError('')
              if (kind === 'github' || kind === 'https_zip') setInput(srcRef?.kind === kind ? { ...srcRef, kind, url: srcRef.url || '' } : { kind, url: '' })
              else if (kind === 'file') setInput({ kind })
              else if (kind === 'directory') setInput({ kind, directory: '' })
            }}>
              <ToggleGroupItem value="github">GitHub</ToggleGroupItem><ToggleGroupItem value="https_zip">{t('market.import.url')}</ToggleGroupItem>
              <ToggleGroupItem value="file">{t('market.import.file')}</ToggleGroupItem><ToggleGroupItem value="directory">{t('market.import.directory')}</ToggleGroupItem>
            </ToggleGroup>
          </FieldSet>
          {input.kind === 'file' ? <Field key="file">
            <FieldLabel htmlFor="market-file">{t('market.import.file')}</FieldLabel>
            <Input id="market-file" type="file" accept=".zip,.png,.json" disabled={busy} onChange={(e) => { setInput({ kind: 'file', file: e.target.files?.[0] }); setError('') }} />
            <div className="flex min-w-0 flex-col gap-2 text-sm text-muted-foreground">
              <p>{t('market.import.fileHelp')}</p>
              {downloadURL && <><Button asChild variant="outline" className="h-auto min-h-9 w-fit max-w-full whitespace-normal"><a href={downloadURL} target="_blank" rel="noreferrer"><ExternalLink data-icon="inline-start" />{t('market.import.downloadZip')}</a></Button>{srcRef?.path && srcRef.path !== '.' && <p className="[overflow-wrap:anywhere]">{t('market.import.archivePath', { path: srcRef.path })}</p>}</>}
            </div>
          </Field> : input.kind === 'directory' ? (
            <TextField id="package-directory" label={t('platform.directory')} value={input.directory} disabled={busy} description={t('market.import.directoryHelp')} onChange={(directory) => { setInput({ ...input, directory }); setError('') }} />
          ) : <>
            <TextField id="market-url" type="url" label={t(input.kind === 'github' ? 'platform.github.repository' : 'market.import.url')} value={input.url} disabled={busy} placeholder={input.kind === 'github' ? 'https://github.com/owner/repository' : 'https://example.com/package.zip'} onChange={(url) => { setInput({ ...input, url }); setError('') }} />
            {input.kind === 'github' && <details>
              <summary className="cursor-pointer text-sm text-muted-foreground">{t('market.import.advanced')}</summary>
              <FieldGroup className="mt-3">
                <TextField id="market-ref" label={t('market.import.ref')} value={input.ref ?? ''} disabled={busy} placeholder={t('platform.github.defaultBranch')} onChange={(ref) => setInput({ ...input, ref })} />
                <TextField id="market-path" label={t('market.import.path')} value={input.path ?? ''} disabled={busy} placeholder={t('platform.github.root')} onChange={(path) => setInput({ ...input, path })} />
                <FieldDescription>{t('platform.github.buildHelp')}</FieldDescription>
                <Button variant="outline" disabled={busy || !input.url.trim()} onClick={() => void run(async () => { await importExtensionSource({ url: input.url.trim(), ref: input.ref?.trim() || '', path: input.path?.trim() || '' }); onClose() })}>{t('platform.github.importSource')}</Button>
              </FieldGroup>
            </details>}
          </>}
        </FieldGroup>}
        {preview && !plan && <FieldGroup>
          {preview.candidates.length > 1 && <SelectField label={t('market.import.package')} value={candidateID} options={preview.candidates.map((c) => ({ value: c.candidate_id, label: c.package.name }))} onChange={(id) => { setCandidateID(id); setReplace(false); setDefaultsSel(null); setGrants({}); setNames({}); setSelected(preview.candidates.find((c) => c.candidate_id === id)?.resources.filter((r) => r.kind !== 'project.creator').map((r) => r.id) || []) }} />}
          {candidate && <ImportResourcePicker previewID={preview.preview_id} candidate={{ ...candidate, resources: availableResources }} selected={selected} onChange={(ids) => { setSelected(ids); setReplace(false) }} />}
          {!installation && resources.some((r) => r.kind.startsWith('preset.') || r.kind === 'style.reference' || (r.kind === 'skill' && scope === 'user')) && <SelectField id="market-shared-resources" label={t('market.import.sharedResources')} description={t('market.import.sharedHelp')} value={sharedResources} onChange={(v) => setSharedResources(v as 'reuse' | 'copy')} options={[{ value: 'reuse', label: t('market.import.reuseShared') }, { value: 'copy', label: t('market.import.copyShared') }]} />}
          <div className="space-y-3">{resources.filter((r) => r.kind === 'skill' || r.extension).map((r) => (
            <div key={r.id} className="space-y-3 rounded-lg border p-3">
              <p className="text-sm font-medium">{r.name}</p>
              {r.kind === 'skill' && !installation && <TextField id={`name-${r.id}`} label={t('market.import.localName')} value={names[r.id] ?? r.name} onChange={(v) => setNames((cur) => ({ ...cur, [r.id]: v }))} />}
              {!!r.extension?.manifest.permissions.required.length && <section className="flex flex-col gap-2 rounded-md bg-muted p-3" aria-label={t('market.import.requiredPermissions')}>
                <p className="text-sm font-medium">{t('market.import.requiredPermissions')}</p><p className="text-xs text-muted-foreground">{t('market.import.requiredPermissionsHelp')}</p>
                <ul className="flex list-disc flex-col gap-1 pl-5 text-sm break-words">{r.extension.manifest.permissions.required.map((p) => <li key={p}>{t(`platform.permission.${p}`)}</li>)}</ul>
              </section>}
              {!!r.extension?.manifest.permissions.optional?.length && <FieldSet>
                <FieldLegend variant="label">{t('market.import.optionalPermissions')}</FieldLegend>
                {r.extension.manifest.permissions.optional.map((p) => <CheckRow key={p} id={`permission-${r.id}-${p}`} label={t(`platform.permission.${p}`)} checked={permissionGrants(r).includes(p)} onChange={(c) => setGrants((cur) => { const prev = cur[r.id] ?? permissionGrants(r); return { ...cur, [r.id]: c ? [...prev, p] : prev.filter((x) => x !== p) } })} />)}
              </FieldSet>}
            </div>
          ))}</div>
          {resources.some((r) => r.kind === 'skill') && !installation && <SelectField label={t('market.import.scope')} value={scope} onChange={setScope} options={[{ value: 'user', label: t('market.import.global') }, { value: 'workspace', label: t('market.import.project') }]} />}
          {canCreateBook && <FieldSet>
            <FieldLegend id="market-import-mode" variant="label">{t('market.import.bookDestination')}</FieldLegend>
            <RadioGroup aria-labelledby="market-import-mode" value={bookDest} disabled={busy} onValueChange={(v) => { if (v === 'new' || v === 'existing') { setBookDest(v); setDefaultsSel(null); setReplace(false) } }}>
              <Field orientation="horizontal" data-disabled={busy}><RadioGroupItem id="market-new-book" value="new" /><FieldLabel htmlFor="market-new-book">{t('market.import.newBook')}</FieldLabel></Field>
              <Field orientation="horizontal" data-disabled={busy}><RadioGroupItem id="market-existing-book" value="existing" /><FieldLabel htmlFor="market-existing-book">{t('market.import.existingBook')}</FieldLabel></Field>
            </RadioGroup>
          </FieldSet>}
          {(needsProject || defaultOptions.length > 0) && !creatingBook && <SelectField id="market-target-book" label={t('market.import.project')} value={projectID} placeholder={t('market.import.selectProject')} disabled={busy || !!installation} className="w-full min-w-0" onChange={(id) => { setProjectID(id); setDefaultsSel(null); setReplace(false) }} options={books.filter((b) => b.project_id).map((b) => ({ value: b.project_id!, label: b.name }))} />}
          {creatingBook && <TextField id="market-book-title" label={t('market.import.bookTitle')} value={bookTitle} disabled={busy} description={t('market.import.newBookHelp')} onChange={setBookTitle} />}
          {candidate && defaultOptions.length > 0 && <ImportGameDefaults candidate={candidate} resources={chosen} projectID={projectID} newBook={!!creatingBook} selected={defaultFields} onChange={setDefaultsSel} />}
          {!installation && resources.some((r) => r.kind === 'project.cover' || r.kind === 'project.creator') && <CheckRow id="replace-modified" label={t(resources.some((r) => r.kind === 'project.creator') ? 'market.import.replaceCreator' : 'market.import.replaceModified')} checked={replace} onChange={setReplace} />}
        </FieldGroup>}
        {plan && <div className="space-y-3">
          <h3 className="font-medium">{plan.installation.package.name}</h3>
          {installation && plan.updates ? <UpdateReview items={plan.updates} resolutions={resolutions} busy={busy} onResolve={(items, choice) => setResolutions((cur) => { const next = structuredClone(cur); for (const item of items) { next[item.resource_id] ??= {}; next[item.resource_id][item.member_id || ''] = choice } return next })} />
            : <ul className="divide-y rounded-lg border">{plan.items.map((item) => <li key={item.resource_id} className="flex flex-wrap justify-between gap-2 p-3"><span className="break-words">{item.local.kind === 'skill' ? item.local.id : item.name || item.local.id}</span><span className="text-xs text-muted-foreground">{t(`market.actions.${item.action}`)} · {t(`market.kinds.${item.local.kind}`)}</span></li>)}</ul>}
          {needsPlanReview && <p role="status" className="text-sm text-muted-foreground">{t('market.update.choicesChanged')}</p>}
          <p className="text-xs text-muted-foreground break-all">{preview?.source.commit ? t('market.import.commit', { commit: preview.source.commit }) : preview?.source.url || preview?.source.filename}</p>
        </div>}
        {!!plan?.game_defaults_unavailable?.length && <p role="status" className="text-sm text-muted-foreground">{t('gameDefaults.importUnavailable', { fields: plan.game_defaults_unavailable.map((f) => t(`gameDefaults.fields.${f}`)).join(' · ') })}</p>}
        {plan?.game_defaults_applied && <section className="space-y-2 rounded-lg border p-3">
          <p className="text-sm font-medium">{t('gameDefaults.adopt')}</p><p className="text-xs text-muted-foreground">{t('gameDefaults.help')}</p>
          {defaultOptions.filter((o) => plan.game_defaults_applied?.[o.field] !== undefined).map((o) => <p key={o.field} className="text-sm break-words">{t(`gameDefaults.fields.${o.field}`)} · {o.name}{plan.game_defaults_before?.[o.field] !== undefined && <span className="ml-2 text-xs text-muted-foreground">{t('gameDefaults.replaceExisting')}</span>}</p>)}
        </section>}
    </MarketDialog>
  )
}

export function ExportDialog({ projectID: defaultProject, initialResources, installation, onClose }: { projectID?: string; initialResources?: LocalRef[]; installation?: Installation; onClose: () => void }) {
  const { t, i18n } = useTranslation()
  const [projectID, setProjectID] = useState(defaultProject || installation?.project_id || ''), [choices, setChoices] = useState<ExportResource[]>([]), [selected, setSelected] = useState<string[]>([])
  const [name, setName] = useState(installation?.package.name || ''), [id, setID] = useState(installation?.package.id || randomUUID()), [native, setNative] = useState(false)
  const [definitions, setDefinitions] = useState<ExportDefinition[]>([]), [definitionID, setDefinitionID] = useState(''), [saveDef, setSaveDef] = useState(false)
  const [plan, setPlan] = useState<ExportPlan>(), [requestedRefs, setRequestedRefs] = useState(initialResources || installation?.bindings.map((b) => b.local))
  const { busy, setBusy, error, setError, run } = useDialogAction(true)
  const [books] = useMarketBooks(setError)

  useEffect(() => {
    let active = true
    void exchange<ExportDefinition[]>('/export-definitions').then((items) => { if (active) setDefinitions(items) }).catch(() => { if (active) setError(t('market.errors.operationFailed')) })
    return () => { active = false }
  }, [setError, t])

  useEffect(() => {
    let alive = true; setBusy(true); setError('')
    void exchange<ExportResource[]>(`/export-resources${projectID ? `?project_id=${encodeURIComponent(projectID)}` : ''}`).then((result) => {
      if (!alive) return
      const filtered = result.filter((r) => { if (!isCollectionKind(r.local.kind)) return true; const cols = requestedRefs?.filter((ref) => ref.kind === r.local.kind); return cols?.length ? cols.some((ref) => ref.id === r.local.id && ref.project_id === r.local.project_id) : r.local.id === 'all' })
      setChoices(filtered)
      if (requestedRefs) setSelected(filtered.filter((r) => requestedRefs.some((ref) => ref.kind === r.local.kind && ref.scope === r.local.scope && ref.id === r.local.id && ref.project_id === r.local.project_id)).map(exportKey))
    }).catch(() => { if (alive) setError(t('market.errors.operationFailed')) }).finally(() => { if (alive) setBusy(false) })
    return () => { alive = false }
  }, [projectID, requestedRefs, setBusy, setError, t])

  const resources = choices.filter((r) => selected.includes(exportKey(r)))
  const nativeAllowed = resources.length === 1 && (resources[0].local.kind === 'skill' || resources[0].local.kind.startsWith('extension.'))

  const handleSubmit = () => void run(async () => {
    if (plan) { await downloadExport(plan); toast.success(t('market.export.done')); onClose(); return }
    const req = { resources: resources.map((r) => r.local), package: { ...(definitions.find((i) => i.package.id === definitionID)?.package || installation?.package || { locale: i18n.resolvedLanguage || i18n.language }), id, name }, native: nativeAllowed && native, installation_id: installation?.installation_id }
    const preview = await exchange<ExportPlan>('/exports', req)
    if (saveDef) {
      const existing = definitions.find((i) => i.package.id === definitionID && i.package.id === id)
      const saved = await exchange<ExportDefinition>('/export-definitions', { ...req, revision: existing?.revision }, 'PUT')
      setDefinitions((items) => [...items.filter((i) => i.package.id !== id), saved]); setDefinitionID(id)
    }
    setPlan(preview)
  })

  return (
    <MarketDialog
      title={t('market.export.title')} description={t('market.export.help')} error={error} onClose={() => { if (!busy) onClose() }}
      cancelDisabled={busy} cancelLabel={t(plan ? 'market.back' : 'common.cancel')} onCancel={plan ? () => setPlan(undefined) : onClose}
      primary={{ label: t(busy ? 'market.working' : plan ? 'market.export.download' : 'market.export.review'), disabled: busy || !resources.length || !name.trim() || !/^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/.test(id), onClick: handleSubmit }}
    >
      {!plan ? <FieldGroup>
        {definitions.length > 0 && <Field><FieldLabel>{t('market.export.saved')}</FieldLabel><div className="flex gap-2">
          <MarketSelect value={definitionID || 'new'} className="min-w-0 flex-1" options={[{ value: 'new', label: t('market.export.new') }, ...definitions.map((d) => ({ value: d.package.id, label: d.package.name }))]} onChange={(v) => {
            setDefinitionID(v === 'new' ? '' : v)
            const def = definitions.find((i) => i.package.id === v); if (!def) return
            setID(def.package.id); setName(def.package.name); setNative(!!def.native); setProjectID(def.resources.find((r) => r.project_id)?.project_id || ''); setRequestedRefs(def.resources); setSaveDef(true)
          }} />
          {definitionID && <Button variant="outline" disabled={busy} onClick={() => {
            const def = definitions.find((i) => i.package.id === definitionID); if (!def) return
            void run(async () => { await exchange(`/export-definitions/${encodeURIComponent(definitionID)}?revision=${encodeURIComponent(def.revision)}`, undefined, 'DELETE'); setDefinitions((items) => items.filter((i) => i.package.id !== definitionID)); setDefinitionID(''); setSaveDef(false) })
          }}>{t('common.delete')}</Button>}
        </div></Field>}
        {!installation && !initialResources && <SelectField label={t('market.import.project')} value={projectID || 'global'} options={[{ value: 'global', label: t('market.import.global') }, ...books.map((b) => ({ value: b.project_id, label: b.name }))]} onChange={(v) => { setProjectID(v === 'global' ? '' : v); setRequestedRefs(undefined); setSelected([]) }} />}
        <TextField id="export-name" label={t('market.export.name')} value={name} onChange={setName} />
        <TextField id="export-id" label={t('market.export.id')} value={id} onChange={setID} />
        <ExportResourcePicker choices={choices} selected={resources} busy={busy} onCheckedChange={(items, c) => { const keys = items.map(exportKey); setSelected((cur) => c ? [...new Set([...cur, ...keys])] : cur.filter((v) => !keys.includes(v))) }} />
        {nativeAllowed && <CheckRow id="native-export" label={t('market.export.native')} checked={native} onChange={setNative} />}
        <CheckRow id="save-export-definition" label={t('market.export.save')} checked={saveDef} onChange={setSaveDef} />
      </FieldGroup> : <div className="space-y-3">
        <p className="text-sm">{t('market.export.summary', { count: plan.resources.length || resources.length, files: plan.files, size: Math.ceil(plan.bytes / 1024) })}</p>
        <ul className="max-h-72 divide-y overflow-auto rounded-lg border">{plan.resources.map((r) => <li key={r.id} className="p-3 text-sm break-all">{t(`market.kinds.${r.kind}`)}<div className="text-xs text-muted-foreground">{r.path}</div></li>)}</ul>
        <p className="text-xs text-muted-foreground">{t('market.export.frozen')}</p>
      </div>}
    </MarketDialog>
  )
}

type Backup = { backup_id: string; state: string; created_at: string; files: number }
export function BackupDialog({ installation, onClose, onChanged }: { installation: Installation; onClose: () => void; onChanged: () => Promise<void> }) {
  const { t, i18n } = useTranslation()
  const [backups, setBackups] = useState<Backup[]>([]), [plan, setPlan] = useState<Plan>()
  const { busy, error, setError, run } = useDialogAction(false)
  useEffect(() => {
    let alive = true
    void exchange<Backup[]>(`/installations/${installation.installation_id}/backups`).then((items) => { if (alive) setBackups(items) }).catch(() => { if (alive) setError(t('market.errors.operationFailed')) })
    return () => { alive = false }
  }, [installation.installation_id, setError, t])

  return (
    <MarketDialog
      title={t('market.backups.title')} description={t(plan ? 'market.backups.confirm' : 'market.backups.help')} error={error}
      onClose={() => { if (!busy) onClose() }} cancelDisabled={busy} cancelLabel={t(plan ? 'market.back' : 'common.cancel')} onCancel={plan ? () => setPlan(undefined) : onClose}
      primary={plan ? { label: t(busy ? 'market.working' : 'market.backups.restore'), disabled: busy, onClick: () => void run(async () => { await exchange(`/plans/${plan.plan_id}/apply`, {}); await onChanged(); toast.success(t('market.backups.done')); onClose() }) } : undefined}
    >
      {plan ? <ul className="space-y-2">{plan.items.map((i) => <li key={i.resource_id} className="break-words text-sm">{i.name} · {t(`market.kinds.${i.local.kind}`)}</li>)}</ul> : (
        <div className="divide-y rounded-lg border">
          {backups.map((b) => <div key={b.backup_id} className="flex flex-wrap items-center justify-between gap-3 p-3">
            <span className="text-sm">{new Date(b.created_at).toLocaleString(i18n.language)}<span className="block text-xs text-muted-foreground">{t('market.backups.files', { count: b.files })}</span></span>
            <div className="flex flex-wrap gap-2">
              <Button variant="outline" disabled={busy} onClick={() => void run(() => downloadBlob(`/api/resource-exchange/backups/${b.backup_id}/download`, `denova-backup-${b.backup_id}.zip`))}>{t('market.backups.download')}</Button>
              {b.state === 'committed' && <Button variant="outline" disabled={busy} onClick={() => void run(async () => setPlan(await exchange<Plan>(`/backups/${b.backup_id}/restore-plan`, {})))}>{t('market.backups.review')}</Button>}
            </div>
          </div>)}
          {!backups.length && <p className="p-3 text-sm text-muted-foreground">{t('market.backups.empty')}</p>}
        </div>
      )}
    </MarketDialog>
  )
}
