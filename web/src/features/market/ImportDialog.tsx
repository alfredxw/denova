import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldDescription, FieldGroup, FieldLabel, FieldLegend, FieldSet } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { useBookCreation } from '@/components/workbench/book-creation'
import { CompatibilityReport } from '@/components/workbench/CharacterCardImportDialog'
import { createBook } from '@/lib/api'
import { notifyLoreUpdated } from '@/features/lore/events'
import type { CatalogEntry } from '@/features/platform/api'
import { invalidateSettingsCache } from '@/features/settings/api'
import type { GameDefaultField } from '@/features/interactive/game-creation-defaults'
import { ImportGameDefaults, packageDefaultOptions } from './ImportGameDefaults'
import { ImportSourceFields, type ResourceInput } from './ImportSourceFields'
import { ImportResourcePicker } from './ResourcePicker'
import { UpdateReview } from './UpdateReview'
import {
  dependencySelection, discardPreview, exchange, previewSource, useDialogAction, useMarketBooks,
  type Installation, type PackagePreview, type Plan, type PlanRequest, type Preview, type Source,
} from './api'

export interface ImportDialogProps {
  source?: Source
  // An explicit picker choice skips automatic downloading of the supplied source.
  initialInput?: ResourceInput
  preview?: Preview
  installation?: Installation
  projectID?: string
  initialScope?: string
  installedExtensions?: CatalogEntry[]
  onClose: () => void
  onInstalled: (installation: Installation) => void | Promise<void>
}

const initialSelectedFor = (candidate?: PackagePreview, installation?: Installation) =>
  candidate?.resources.filter((r) => r.kind !== 'project.creator' && (!installation || installation.bindings.some((b) => b.resource_id === r.id))).map((r) => r.id) || []

export function ImportDialog({
  source, initialInput, preview: initialPreview, installation, projectID: defaultProject,
  initialScope = 'user', installedExtensions = [], onClose, onInstalled,
}: ImportDialogProps) {
  const { t } = useTranslation()
  const bookCreation = useBookCreation()
  const initialCandidate = initialPreview?.candidates.find((c) => !installation || c.package.id === installation.package.id)
  const [preview, setPreview] = useState(initialPreview)
  const [candidateID, setCandidateID] = useState(initialCandidate?.candidate_id || '')
  const [selected, setSelected] = useState(() => initialSelectedFor(initialCandidate, installation))
  const [plan, setPlan] = useState<Plan>()
  const [planRequest, setPlanRequest] = useState<PlanRequest>()
  const [resolutions, setResolutions] = useState<Record<string, Record<string, string>>>({})
  const [input, setInput] = useState<ResourceInput>(initialInput ?? (source && source.kind !== 'file' ? { ...source, url: source.url || '' } : installation ? { kind: 'file' } : { kind: 'github', url: '' }))
  const [projectID, setProjectID] = useState(installation?.project_id || defaultProject || '')
  const [bookDestination, setBookDestination] = useState<'new' | 'existing'>('existing')
  const [bookTitle, setBookTitle] = useState('')
  const [createdProjectID, setCreatedProjectID] = useState('')
  const [scope, setScope] = useState(initialScope)
  const [grants, setGrants] = useState<Record<string, string[]>>({})
  const [names, setNames] = useState<Record<string, string>>({})
  const [sharedResources, setSharedResources] = useState<'reuse' | 'copy'>('reuse')
  const [replace, setReplace] = useState(false)
  const [defaultsSelection, setDefaultsSelection] = useState<GameDefaultField[] | null>(null)
  const { busy, error, setError, alive, run } = useDialogAction(!!source && !initialInput && !initialPreview, '[market] import operation failed')
  const [books, setBooks] = useMarketBooks(setError)
  const pending = useRef<Promise<void> | undefined>(undefined)
  const downloadedPreview = useRef<Preview | undefined>(undefined)

  const needsPlanReview = plan?.updates?.some((item) => item.conflict && (resolutions[item.resource_id]?.[item.member_id || ''] || '') !== (item.resolution || '')) ?? false
  const candidate = preview?.candidates.find((c) => c.candidate_id === candidateID)
  const requested = dependencySelection(candidate?.resources || [], selected)
  const canCreateBook = !installation && candidate?.resources.some((r) => ['lore.collection', 'project.creator'].includes(r.kind) && requested.includes(r.id))
  const creatingBook = canCreateBook && bookDestination === 'new'
  // Retain the new-book cover policy when retrying a failed plan for that book.
  const includeCharacterBookCover = creatingBook || (!!createdProjectID && projectID === createdProjectID)
  const availableResources = candidate?.resources.filter((r) => !preview?.character || r.kind !== 'project.cover' || includeCharacterBookCover) || []
  const chosen = requested.filter((id) => availableResources.some((r) => r.id === id))
  const resources = availableResources.filter((r) => chosen.includes(r.id))
  const defaultOptions = candidate ? packageDefaultOptions(candidate, chosen) : []
  const defaultFields = (defaultsSelection ?? (creatingBook ? defaultOptions.filter((o) => o.available).map((o) => o.field) : []))
    .filter((field) => defaultOptions.some((o) => o.field === field && o.available))
  const needsProject = resources.some((r) => ['lore.collection', 'game.openings', 'project.cover', 'project.creator'].includes(r.kind))
    || (resources.some((r) => r.kind === 'skill') && scope === 'workspace') || defaultFields.length > 0

  const permissionGrants = (resource: Preview['candidates'][number]['resources'][number]) => {
    const ext = installation && resource.extension
      ? installedExtensions.find((item) => !item.removed && item.kind === resource.extension?.kind && item.id === resource.extension.manifest.id)
      : undefined
    const release = ext?.releases.find((item) => item.ref.releaseId === ext.currentRelease)
    const permissions = resource.extension?.manifest.permissions
    // Confirming installation grants required capabilities; only optional grants are editable.
    return [...new Set([
      ...(permissions?.required ?? []),
      ...(grants[resource.id] ?? release?.grants ?? ext?.grants ?? []).filter((p) => permissions?.optional?.includes(p)),
    ])]
  }
  const sourceReady = input.kind === 'file' ? input.file : input.kind === 'directory' ? input.directory.trim() : input.url.trim()

  const loadPreview = () => {
    if (pending.current) return pending.current
    pending.current = (async () => {
      const result = await previewSource(input.kind === 'file' ? input.file! : input)
      if (!alive.current) { discardPreview(result); return }
      downloadedPreview.current = result
      setPreview(result)
      const picked = result.candidates.find((item) => installation ? item.package.id === installation.package.id : item.candidate_id === (source?.path || '.')) ?? result.candidates[0]
      setCandidateID(picked.candidate_id)
      setSelected(initialSelectedFor(picked, installation))
    })().finally(() => { pending.current = undefined })
    return pending.current
  }

  useEffect(() => {
    // A supplied source means the user already chose Get. Keep its download
    // in the import flow and reuse the request during StrictMode effect replay.
    if (source && !initialInput && !initialPreview) void run(loadPreview)
    return () => {
      if (downloadedPreview.current) { discardPreview(downloadedPreview.current); downloadedPreview.current = undefined }
    }
  }, [])

  const close = () => {
    if (busy && preview) return
    if (preview) { discardPreview(preview); downloadedPreview.current = undefined }
    onClose()
  }

  const handleSubmit = () => void run(async () => {
    if (!preview) { await loadPreview(); return }
    if (!plan) {
      let targetProject = projectID
      if (creatingBook) {
        if (!(await bookCreation.beforeCreate())) return
        const created = await createBook(bookTitle.trim())
        targetProject = created.project_id
        setDefaultsSelection(defaultFields)
        // Retain the created target even if planning fails, so retry never creates it twice.
        setProjectID(targetProject); setCreatedProjectID(targetProject); setBookDestination('existing')
        setBooks((current) => [...current, { project_id: targetProject, path: created.workspace, name: created.book_meta.title, author: created.book_meta.author || '', last_opened_at: '' }])
        // Creation already selects the book on the server, even if planning later fails.
        await bookCreation.onCreated(created.workspace)
      }
      const request: PlanRequest = {
        preview_id: preview.preview_id, candidate_id: candidateID,
        resources: selected.filter((id) => chosen.includes(id)),
        project_id: targetProject, skill_scope: scope, installation_id: installation?.installation_id,
        grants: Object.fromEntries(resources.filter((r) => r.extension).map((r) => [r.id, permissionGrants(r)])),
        names, shared_resources: sharedResources, replace_modified: replace,
        update_mode: installation?.update_mode || 'manual',
        ...(defaultFields.length ? { game_defaults_fields: defaultFields } : {}),
      }
      const reviewed = await exchange<Plan>('/plans', request)
      setPlanRequest(request); setResolutions({}); setPlan(reviewed)
      return
    }
    if (needsPlanReview) {
      setPlan(await exchange<Plan>('/plans', { ...planRequest, resolutions }))
      return
    }
    const installed = await exchange<Installation>(`/plans/${plan.plan_id}/apply`, {})
    if (plan.game_defaults_applied && installed.project_id) invalidateSettingsCache(installed.project_id)
    // New books are opened before import; invalidate their initially empty catalog.
    const loreProjects = new Set(installed.bindings.filter((b) => b.local.kind === 'lore.collection').map((b) => b.local.project_id || installed.project_id).filter((id): id is string => Boolean(id)))
    for (const projectId of loreProjects) notifyLoreUpdated({ projectId, source: 'resource-import' })
    await onInstalled(installed)
    toast.success(t('market.import.done'))
    if (preview) { discardPreview(preview); downloadedPreview.current = undefined }
    onClose()
  })

  return (
    <Dialog open onOpenChange={(open) => { if (!open) close() }}>
      <DialogContent className="max-h-[min(90dvh,56rem)] overflow-y-auto" onInteractOutside={(e) => { if (busy && preview) e.preventDefault() }}>
        <DialogHeader>
          <DialogTitle>{t(plan ? 'market.import.confirmTitle' : installation ? 'market.update.review' : 'market.import.title')}</DialogTitle>
          <DialogDescription>{t(plan ? 'market.import.confirmHelp' : installation ? 'market.update.sourceHelp' : source && input.kind !== 'file' ? 'market.contents.selectHelp' : 'market.import.help')}</DialogDescription>
        </DialogHeader>
        {preview?.character && <CompatibilityReport preview={preview.character} />}
        {!preview && <ImportSourceFields value={input} onChange={(value) => { setInput(value); setError('') }} source={source || installation?.source} busy={busy} run={run} onImportedSource={onClose} />}
        {preview && !plan && (
          <FieldGroup>
            {preview.candidates.length > 1 && (
              <Field>
                <FieldLabel>{t('market.import.package')}</FieldLabel>
                <Select value={candidateID} onValueChange={(id) => {
                  setCandidateID(id); setReplace(false); setDefaultsSelection(null); setGrants({}); setNames({})
                  setSelected(preview.candidates.find((c) => c.candidate_id === id)?.resources.filter((r) => r.kind !== 'project.creator').map((r) => r.id) || [])
                }}>
                  <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
                  <SelectContent>{preview.candidates.map((c) => <SelectItem key={c.candidate_id} value={c.candidate_id}>{c.package.name}</SelectItem>)}</SelectContent>
                </Select>
              </Field>
            )}
            {candidate && <ImportResourcePicker previewID={preview.preview_id} candidate={{ ...candidate, resources: availableResources }} selected={selected} onChange={(ids) => { setSelected(ids); setReplace(false) }} />}
            {!installation && resources.some((r) => r.kind.startsWith('preset.') || r.kind === 'style.reference' || (r.kind === 'skill' && scope === 'user')) && (
              <Field>
                <FieldLabel htmlFor="market-shared-resources">{t('market.import.sharedResources')}</FieldLabel>
                <Select value={sharedResources} onValueChange={(v) => setSharedResources(v as typeof sharedResources)}>
                  <SelectTrigger id="market-shared-resources" className="w-full"><SelectValue /></SelectTrigger>
                  <SelectContent>
                    <SelectItem value="reuse">{t('market.import.reuseShared')}</SelectItem>
                    <SelectItem value="copy">{t('market.import.copyShared')}</SelectItem>
                  </SelectContent>
                </Select>
                <FieldDescription>{t('market.import.sharedHelp')}</FieldDescription>
              </Field>
            )}
            <div className="space-y-3">
              {resources.filter((r) => r.kind === 'skill' || r.extension).map((resource) => (
                <div key={resource.id} className="space-y-3 rounded-lg border p-3">
                  <p className="text-sm font-medium">{resource.name}</p>
                  {resource.kind === 'skill' && !installation && (
                    <Field>
                      <FieldLabel htmlFor={`name-${resource.id}`}>{t('market.import.localName')}</FieldLabel>
                      <Input id={`name-${resource.id}`} value={names[resource.id] ?? resource.name} onChange={(e) => setNames((cur) => ({ ...cur, [resource.id]: e.target.value }))} />
                    </Field>
                  )}
                  {!!resource.extension?.manifest.permissions.required.length && (
                    <section className="flex flex-col gap-2 rounded-md bg-muted p-3" aria-label={t('market.import.requiredPermissions')}>
                      <p className="text-sm font-medium">{t('market.import.requiredPermissions')}</p>
                      <p className="text-xs text-muted-foreground">{t('market.import.requiredPermissionsHelp')}</p>
                      <ul className="flex list-disc flex-col gap-1 pl-5 text-sm break-words">
                        {resource.extension.manifest.permissions.required.map((p) => <li key={p}>{t(`platform.permission.${p}`)}</li>)}
                      </ul>
                    </section>
                  )}
                  {!!resource.extension?.manifest.permissions.optional?.length && (
                    <FieldSet>
                      <FieldLegend variant="label">{t('market.import.optionalPermissions')}</FieldLegend>
                      {resource.extension.manifest.permissions.optional.map((permission) => (
                        <Field key={permission} orientation="horizontal">
                          <Checkbox
                            id={`permission-${resource.id}-${permission}`}
                            checked={permissionGrants(resource).includes(permission)}
                            onCheckedChange={(checked) => setGrants((cur) => {
                              const prev = cur[resource.id] ?? permissionGrants(resource)
                              return { ...cur, [resource.id]: checked ? [...prev, permission] : prev.filter((p) => p !== permission) }
                            })}
                          />
                          <FieldLabel htmlFor={`permission-${resource.id}-${permission}`}>{t(`platform.permission.${permission}`)}</FieldLabel>
                        </Field>
                      ))}
                    </FieldSet>
                  )}
                </div>
              ))}
            </div>
            {resources.some((r) => r.kind === 'skill') && !installation && (
              <Field>
                <FieldLabel>{t('market.import.scope')}</FieldLabel>
                <Select value={scope} onValueChange={setScope}>
                  <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
                  <SelectContent>
                    <SelectItem value="user">{t('market.import.global')}</SelectItem>
                    <SelectItem value="workspace">{t('market.import.project')}</SelectItem>
                  </SelectContent>
                </Select>
              </Field>
            )}
            {canCreateBook && (
              <FieldSet>
                <FieldLegend id="market-import-mode" variant="label">{t('market.import.bookDestination')}</FieldLegend>
                <RadioGroup aria-labelledby="market-import-mode" value={bookDestination} disabled={busy} onValueChange={(v) => { if (v === 'new' || v === 'existing') { setBookDestination(v); setDefaultsSelection(null); setReplace(false) } }}>
                  <Field orientation="horizontal" data-disabled={busy}><RadioGroupItem id="market-new-book" value="new" /><FieldLabel htmlFor="market-new-book">{t('market.import.newBook')}</FieldLabel></Field>
                  <Field orientation="horizontal" data-disabled={busy}><RadioGroupItem id="market-existing-book" value="existing" /><FieldLabel htmlFor="market-existing-book">{t('market.import.existingBook')}</FieldLabel></Field>
                </RadioGroup>
              </FieldSet>
            )}
            {(needsProject || defaultOptions.length > 0) && !creatingBook && (
              <Field data-disabled={busy || !!installation}>
                <FieldLabel htmlFor="market-target-book">{t('market.import.project')}</FieldLabel>
                <Select value={projectID} onValueChange={(id) => { setProjectID(id); setDefaultsSelection(null); setReplace(false) }} disabled={busy || !!installation}>
                  <SelectTrigger id="market-target-book" className="w-full min-w-0"><SelectValue placeholder={t('market.import.selectProject')} /></SelectTrigger>
                  <SelectContent><SelectGroup>{books.filter((b) => b.project_id).map((b) => <SelectItem key={b.project_id} value={b.project_id!}>{b.name}</SelectItem>)}</SelectGroup></SelectContent>
                </Select>
              </Field>
            )}
            {creatingBook && (
              <Field data-disabled={busy}>
                <FieldLabel htmlFor="market-book-title">{t('market.import.bookTitle')}</FieldLabel>
                <Input id="market-book-title" value={bookTitle} disabled={busy} onChange={(e) => setBookTitle(e.target.value)} />
                <FieldDescription>{t('market.import.newBookHelp')}</FieldDescription>
              </Field>
            )}
            {candidate && defaultOptions.length > 0 && <ImportGameDefaults candidate={candidate} resources={chosen} projectID={projectID} newBook={!!creatingBook} selected={defaultFields} onChange={setDefaultsSelection} />}
            {!installation && resources.some((r) => r.kind === 'project.cover' || r.kind === 'project.creator') && (
              <Field orientation="horizontal">
                <Checkbox id="replace-modified" checked={replace} onCheckedChange={(checked) => setReplace(checked === true)} />
                <FieldLabel htmlFor="replace-modified">{t(resources.some((r) => r.kind === 'project.creator') ? 'market.import.replaceCreator' : 'market.import.replaceModified')}</FieldLabel>
              </Field>
            )}
          </FieldGroup>
        )}
        {plan && (
          <div className="space-y-3">
            <h3 className="font-medium">{plan.installation.package.name}</h3>
            {installation && plan.updates ? (
              <UpdateReview items={plan.updates} resolutions={resolutions} busy={busy} onResolve={(items, choice) => setResolutions((cur) => {
                const next = structuredClone(cur)
                for (const item of items) { next[item.resource_id] ??= {}; next[item.resource_id][item.member_id || ''] = choice }
                return next
              })} />
            ) : (
              <ul className="divide-y rounded-lg border">
                {plan.items.map((item) => (
                  <li key={item.resource_id} className="flex flex-wrap justify-between gap-2 p-3">
                    <span className="break-words">{item.local.kind === 'skill' ? item.local.id : item.name || item.local.id}</span>
                    <span className="text-xs text-muted-foreground">{t(`market.actions.${item.action}`)} · {t(`market.kinds.${item.local.kind}`)}</span>
                  </li>
                ))}
              </ul>
            )}
            {needsPlanReview && <p role="status" className="text-sm text-muted-foreground">{t('market.update.choicesChanged')}</p>}
            <p className="text-xs text-muted-foreground break-all">{preview?.source.commit ? t('market.import.commit', { commit: preview.source.commit }) : preview?.source.url || preview?.source.filename}</p>
          </div>
        )}
        {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        {!!plan?.game_defaults_unavailable?.length && (
          <p role="status" className="text-sm text-muted-foreground">
            {t('gameDefaults.importUnavailable', { fields: plan.game_defaults_unavailable.map((f) => t(`gameDefaults.fields.${f}`)).join(' · ') })}
          </p>
        )}
        {plan?.game_defaults_applied && (
          <section className="space-y-2 rounded-lg border p-3">
            <p className="text-sm font-medium">{t('gameDefaults.adopt')}</p>
            <p className="text-xs text-muted-foreground">{t('gameDefaults.help')}</p>
            {defaultOptions.filter((o) => plan.game_defaults_applied?.[o.field] !== undefined).map((o) => (
              <p key={o.field} className="text-sm break-words">
                {t(`gameDefaults.fields.${o.field}`)} · {o.name}
                {plan.game_defaults_before?.[o.field] !== undefined && <span className="ml-2 text-xs text-muted-foreground">{t('gameDefaults.replaceExisting')}</span>}
              </p>
            ))}
          </section>
        )}
        <DialogFooter>
          <Button variant="outline" disabled={busy && !!preview} onClick={plan ? () => setPlan(undefined) : close}>{t(plan ? 'market.back' : 'common.cancel')}</Button>
          <Button
            disabled={busy || (!!plan?.game_defaults_unavailable?.length && !needsPlanReview) || (!preview && !sourceReady) || (!!preview && !plan && (!chosen.length || (needsProject && (creatingBook ? !bookTitle.trim() : !projectID))))}
            onClick={handleSubmit}
          >
            {t(
              busy
                ? !preview && (input.kind === 'github' || input.kind === 'https_zip') ? 'market.import.downloading' : 'market.working'
                : plan
                  ? needsPlanReview ? 'market.import.refreshPlan' : installation ? 'market.update.apply' : resources.every((r) => r.kind.startsWith('extension.')) ? 'market.import.installExtensions' : 'market.import.install'
                  : preview
                    ? creatingBook ? 'market.import.createAndReview' : 'market.import.review'
                    : input.kind === 'file' || input.kind === 'directory' ? 'market.import.previewLocal' : 'market.import.preview',
            )}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
