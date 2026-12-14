import { useEffect, useId, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowLeft, ChevronDown, Download, FolderOpen, Gamepad2, Info, LockKeyhole, MoreHorizontal, Play, Puzzle, Search, Square, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { Field, FieldGroup, FieldLabel } from '@/components/ui/field'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { Separator } from '@/components/ui/separator'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import { AGENT_CHAT_PROJECT_UPDATED_EVENT } from '@/features/agent-chat/api'
import type { Installation } from '@/features/market/api'
import { openResourceDestination, useResourceNavigation } from '@/features/market/resource-navigation'
import { APIError } from '@/lib/api-client/client'
import { cn } from '@/lib/utils'
import { useWorkspaceStore } from '@/stores/workspace-store'
import { localized, management, platformError, platformLocale, type CatalogEntry, type ConfigurationDocument, type ConfigurationProblem, type DevelopmentSource, type Manifest, type PackageKind, type Release, type RuntimeSnapshot } from './api'
import { ConfigurationForm, configurationOverrides } from './ConfigurationForm'
import { importExtensionSource, openExtensionSource, startExtensionGame } from './extension-navigation'
import { InstalledExtensionToggle } from './InstalledExtensionToggle'
import { PluginActionsButton } from './PluginWorkspace'

export interface ExtensionEntry { key: string; kind: PackageKind; sources: DevelopmentSource[]; installed: CatalogEntry; manifest?: Manifest }

/** Installed releases own the directory; source Projects are optional navigation links. */
export function extensionEntries(sources: DevelopmentSource[], catalog: CatalogEntry[]): ExtensionEntry[] {
  return catalog.filter((item) => !item.removed).map((installed) => ({
    key: `installed:${installed.kind}:${installed.id}`, kind: installed.kind, installed,
    manifest: installed.releases.find((r) => r.ref.releaseId === installed.currentRelease)?.manifest,
    sources: sources.filter((s) => s.kind === installed.kind && s.manifest?.id === installed.id),
  }))
}

/** Installed editors survive navigation while dirty; runtime polling only runs on this destination. */
export function InstalledExtensions({ visible, catalog, error, installations, dirtyEntries, onDirtyChange, onRefresh, onUpdate, blockedReason }: {
  visible: boolean; catalog?: CatalogEntry[]; error: unknown; installations: Installation[]
  dirtyEntries: ReadonlySet<string>; onDirtyChange: (key: string, dirty: boolean) => void
  onRefresh: () => Promise<void>; onUpdate: (installation: Installation) => Promise<void>; blockedReason?: string
}) {
  const { t, i18n } = useTranslation()
  const [search, setSearch] = useState('')
  const destination = useResourceNavigation((s) => s.destination)
  const selected = destination.section === 'extensions' ? destination.extensionKey : undefined
  const sources = useQuery({ queryKey: ['platform', 'development'], queryFn: () => management<DevelopmentSource[]>('/development'), enabled: visible })
  const runtimes = useQuery({ queryKey: ['platform', 'runtimes'], queryFn: () => management<RuntimeSnapshot[]>('/runtimes'), enabled: visible, refetchInterval: visible ? 3000 : false })
  const entries = extensionEntries(sources.data ?? [], catalog ?? [])
  const current = entries.find((e) => e.key === selected)

  useEffect(() => {
    if (!visible) return
    const refresh = () => { void onRefresh() }
    window.addEventListener(AGENT_CHAT_PROJECT_UPDATED_EVENT, refresh)
    return () => window.removeEventListener(AGENT_CHAT_PROJECT_UPDATED_EVENT, refresh)
  }, [visible, onRefresh])

  useEffect(() => {
    if (!catalog) return
    for (const key of dirtyEntries) if (!catalog.some((item) => !item.removed && `installed:${item.kind}:${item.id}` === key)) onDirtyChange(key, false)
  }, [catalog, dirtyEntries, onDirtyChange])

  const words = search.trim().toLocaleLowerCase().split(/\s+/).filter(Boolean)
  const filtered = entries.filter((entry) => {
    const text = [localized(entry.manifest?.name, i18n.language), localized(entry.manifest?.description, i18n.language), entry.installed.id].join(' ').toLocaleLowerCase()
    return words.every((w) => text.includes(w))
  })

  return (
    <>
      {error ? <p role="alert" className="p-4 text-sm text-destructive">{platformError(error)}</p> : null}
      {!catalog ? (!error && <div role="status" aria-label={t('common.loading')} className="flex flex-col gap-4 p-4"><Skeleton className="h-20" /><Skeleton className="h-40" /></div>) : (
        <>
          {!current && (
            <div className="mx-auto flex max-w-[1600px] flex-col gap-4 p-4 lg:p-5">
              <h1 className="text-base font-semibold">{t('market.extensions')}</h1>
              {entries.length ? (
                <>
                  <InputGroup><InputGroupInput aria-label={t('platform.searchExtensions')} placeholder={t('platform.searchExtensions')} value={search} onChange={(e) => setSearch(e.target.value)} /><InputGroupAddon><Search /></InputGroupAddon></InputGroup>
                  {words.length > 0 && !filtered.length ? (
                    <Empty><EmptyHeader><EmptyMedia variant="icon"><Search /></EmptyMedia><EmptyTitle>{t('platform.extensions.noResults')}</EmptyTitle><EmptyDescription>{t('platform.extensions.noResultsHelp')}</EmptyDescription></EmptyHeader><Button variant="outline" onClick={() => setSearch('')}>{t('platform.extensions.clearSearch')}</Button></Empty>
                  ) : (['plugin', 'game'] as const).map((kind) => {
                    const items = filtered.filter((e) => e.kind === kind), Icon = kind === 'game' ? Gamepad2 : Puzzle
                    return (
                      <Collapsible key={kind} defaultOpen className="flex flex-col gap-3">
                        <CollapsibleTrigger className="flex w-full items-center gap-2 py-2 text-sm font-medium [&[data-state=closed]>svg:last-child]:-rotate-90">
                          <Icon className="size-4" /><span>{t(`platform.type.${kind}`)}</span><Badge variant="secondary">{items.length}</Badge><ChevronDown className="ml-auto size-4" />
                        </CollapsibleTrigger>
                        <CollapsibleContent>
                          <ul className="grid grid-cols-[repeat(auto-fill,minmax(min(100%,18rem),1fr))] gap-3">
                            {items.map((entry) => {
                              const name = localized(entry.manifest?.name, i18n.language) || entry.installed.id
                              return (
                                <li key={entry.key} className="min-w-0">
                                  <Card size="sm" data-testid="installed-extension-card" className="relative h-full min-w-0 transition-shadow hover:ring-foreground/25 focus-within:ring-2 focus-within:ring-ring">
                                    <CardHeader className="min-w-0 gap-2">
                                      <CardTitle className="flex min-w-0 items-center gap-2"><Icon className="size-4 shrink-0 text-muted-foreground" />
                                        <button className="min-w-0 flex-1 truncate text-left after:absolute after:inset-0 focus:outline-none" title={name} onClick={() => openResourceDestination({ section: 'extensions', extensionKey: entry.key })}>{name}</button>
                                      </CardTitle>
                                      <CardDescription className="line-clamp-2 h-10 break-words">{localized(entry.manifest?.description, i18n.language) || t(`platform.extensions.${kind}Help`)}</CardDescription>
                                    </CardHeader>
                                    <CardContent className="flex min-w-0 items-center gap-2 text-xs text-muted-foreground"><Badge variant="secondary">{t(`platform.type.${kind}`)}</Badge><span className="truncate" title={entry.installed.id}>{entry.installed.id}</span></CardContent>
                                    <CardFooter className="mt-auto justify-between gap-2 py-2 text-xs text-muted-foreground">
                                      <span className="min-w-0 truncate">{entry.manifest && `v${entry.manifest.version}`}</span>
                                      <div className="relative z-10"><InstalledExtensionToggle item={entry.installed} onChanged={onRefresh} /></div>
                                    </CardFooter>
                                  </Card>
                                </li>
                              )
                            })}
                          </ul>
                          {!items.length && <p className="p-3 text-sm text-muted-foreground">{t('platform.directoryEmpty')}</p>}
                        </CollapsibleContent>
                      </Collapsible>
                    )
                  })}
                </>
              ) : (
                <Empty><EmptyHeader><EmptyMedia variant="icon"><Puzzle /></EmptyMedia><EmptyTitle>{t('platform.extensions.empty')}</EmptyTitle><EmptyDescription>{t('platform.extensions.emptyDescription')}</EmptyDescription></EmptyHeader><Button onClick={() => openResourceDestination({ section: 'discover' })}>{t('market.discover')}</Button></Empty>
              )}
            </div>
          )}
          {current && <Button variant="ghost" className="ml-4 mt-3" onClick={() => openResourceDestination({ section: 'extensions' })}><ArrowLeft data-icon="inline-start" />{t('market.back')}</Button>}
          {entries.filter((e) => e.key === current?.key || dirtyEntries.has(e.key)).map((entry) => (
            <div key={entry.key} hidden={entry.key !== current?.key}>
              <ExtensionDetails entry={entry} runtimes={runtimes.data ?? []} active={visible && entry.key === current?.key} dirty={dirtyEntries.has(entry.key)}
                onDirtyChange={(dirty) => onDirtyChange(entry.key, dirty)} onRefresh={onRefresh} onUpdate={onUpdate} blockedReason={blockedReason}
                owner={installations.find((item) => item.tracking === 'tracked' && item.bindings.some((b) => b.ownership === 'owned' && b.local.kind === `extension.${entry.kind}` && b.local.id === entry.installed.id))} />
            </div>
          ))}
        </>
      )}
    </>
  )
}

function ExtensionDetails({ entry, runtimes, active, dirty, onDirtyChange, onRefresh, owner, onUpdate, blockedReason }: {
  entry: ExtensionEntry; runtimes: RuntimeSnapshot[]; active: boolean; dirty: boolean
  onDirtyChange: (dirty: boolean) => void; onRefresh: () => Promise<void>
  owner?: Installation; onUpdate: (installation: Installation) => Promise<void>; blockedReason?: string
}) {
  const { t, i18n } = useTranslation()
  const { installed: item, manifest, sources } = entry
  const [confirm, setConfirm] = useState(false), [busy, setBusy] = useState(false), [sourceError, setSourceError] = useState(''), [failedCover, setFailedCover] = useState('')
  const current = item.releases.find((r) => r.ref.releaseId === item.currentRelease)
  const activeRuntimes = runtimes.filter((r) => r.context.environment === 'installed' && r.context.source.package.kind === item.kind && r.context.source.package.id === item.id)
  const name = localized(manifest?.name, i18n.language) || item.id
  const Icon = item.kind === 'game' ? Gamepad2 : Puzzle
  const cover = item.kind === 'game' && manifest?.game?.cover && current ? `/api/platform/manage/packages/game/${encodeURIComponent(item.id)}/cover?releaseId=${encodeURIComponent(current.ref.releaseId)}` : ''
  const showCover = Boolean(cover && failedCover !== cover)
  const hasSidebar = Boolean(owner || activeRuntimes.length || manifest?.requires?.length || item.source)

  const run = async (action: () => Promise<void>) => {
    setBusy(true)
    try { await action() } catch (cause) { console.error('[extensions] installed package operation failed', { kind: item.kind, packageId: item.id, cause }); toast.error(platformError(cause)) } finally { setBusy(false) }
  }

  return (
    <article data-testid="installed-extension-detail" className="@container/extension mx-auto flex w-full max-w-[1600px] flex-col gap-4 p-4 lg:p-5">
      <Card size="sm" className="gap-3">
        <CardHeader className="flex min-w-0 flex-row items-start gap-3">
          {showCover && <img src={cover} alt={t('platform.extensions.cover', { name })} className="aspect-[3/4] w-[clamp(4rem,12cqw,6rem)] shrink-0 rounded-lg border object-cover" onError={() => { console.error('[extensions] loading game cover failed', { packageId: item.id, releaseId: current?.ref.releaseId }); setFailedCover(cover) }} />}
          <div className="flex min-w-0 flex-1 flex-col gap-2">
            <div className="flex flex-wrap items-start gap-3">
              <div className="flex min-w-[min(100%,12rem)] flex-1 items-center gap-2">
                {!showCover && <Icon className="size-5 shrink-0 text-muted-foreground" aria-hidden="true" />}
                <CardTitle><h1 className="text-lg font-semibold tracking-tight [overflow-wrap:anywhere]">{name}</h1></CardTitle>
              </div>
              <div className="ml-auto flex items-center gap-2">
                <InstalledExtensionToggle item={item} onChanged={onRefresh} disabled={busy} />
                <DropdownMenu>
                  <DropdownMenuTrigger asChild><Button variant="ghost" size="icon-sm" disabled={busy} aria-label={t('platform.extensions.manageNamed', { name })}><MoreHorizontal /></Button></DropdownMenuTrigger>
                  <DropdownMenuContent align="end"><DropdownMenuGroup><DropdownMenuItem variant="destructive" onSelect={() => setConfirm(true)}><Trash2 />{t('platform.uninstall')}</DropdownMenuItem></DropdownMenuGroup></DropdownMenuContent>
                </DropdownMenu>
              </div>
            </div>
            <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground"><Badge variant="secondary">{t(`platform.type.${item.kind}`)}</Badge>{manifest && <span>v{manifest.version}</span>}<span className="select-text [overflow-wrap:anywhere]">{item.id}</span></div>
            <CardDescription className="whitespace-pre-wrap text-sm leading-relaxed [overflow-wrap:anywhere]">{localized(manifest?.description, i18n.language) || t(`platform.extensions.${item.kind}Help`)}</CardDescription>
          </div>
        </CardHeader>
        {(item.unavailableReason || (item.kind === 'plugin' && manifest?.contributes?.tools?.length)) && (
          <CardContent className="flex flex-col gap-2">
            {item.unavailableReason && <InlineErrorNotice message={t(item.unavailableReason)} />}
            {item.kind === 'plugin' && Boolean(manifest?.contributes?.tools?.length) && <p className="text-xs leading-relaxed text-muted-foreground">{t('platform.extensions.pluginToolsHelp')}</p>}
          </CardContent>
        )}
        <CardFooter className="flex-wrap gap-2 py-2">
          <div className="flex flex-wrap items-center gap-2">
            {item.kind === 'plugin' && <PluginActionsButton pluginId={item.id} label={t('platform.plugins.open')} />}
            {item.kind === 'game' && <Button size="sm" disabled={busy || !item.enabled || Boolean(item.unavailableReason) || !current} onClick={() => startExtensionGame(item.id)}><Play data-icon="inline-start" />{t('platform.extensions.startGame')}</Button>}
            {sources.length === 1 && <Button variant="outline" size="sm" disabled={busy} onClick={() => void run(() => openExtensionSource(sources[0]))}><FolderOpen data-icon="inline-start" />{t('platform.openSource')}</Button>}
            {sources.length > 1 && (
              <DropdownMenu>
                <DropdownMenuTrigger asChild><Button variant="outline" size="sm" disabled={busy}><FolderOpen data-icon="inline-start" />{t('platform.openSource')}<ChevronDown data-icon="inline-end" /></Button></DropdownMenuTrigger>
                <DropdownMenuContent align="start" className="max-w-[min(22rem,90vw)]"><DropdownMenuGroup>{sources.map((s) => <DropdownMenuItem key={s.developmentId} className="break-all" onSelect={() => void run(() => openExtensionSource(s))}>{s.projectName} · {s.relativePath}</DropdownMenuItem>)}</DropdownMenuGroup></DropdownMenuContent>
              </DropdownMenu>
            )}
            {sources.length === 0 && <Button variant="outline" size="sm" title={t('platform.extensions.noSourceHelp')} onClick={() => useWorkspaceStore.getState().setMode('agentchat')}><FolderOpen data-icon="inline-start" />{t('platform.openWorkbench')}</Button>}
            {current && <Button variant="outline" size="sm" asChild><a href={`/api/platform/manage/packages/${item.kind}/${encodeURIComponent(item.id)}/archive?releaseId=${encodeURIComponent(current.ref.releaseId)}`}><Download data-icon="inline-start" />{t('platform.exportPackage')}</a></Button>}
          </div>
          {item.kind === 'game' && <p className="text-xs text-muted-foreground">{t('platform.extensions.startGameHelp')}</p>}
        </CardFooter>
      </Card>
      <div className={cn('grid min-w-0 items-start gap-4', hasSidebar && '@4xl/extension:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]')}>
        {current && (
          <Card size="sm" className="min-w-0"><CardContent><section aria-label={t('platform.usageSettings')}>
            <InstalledExtensionSettings key={current.ref.releaseId} item={item} release={current} active={active} onDirtyChange={onDirtyChange} onSaved={() => { void onRefresh(); toast.success(t('platform.settingsSaved')) }} />
          </section></CardContent></Card>
        )}
        {hasSidebar && (
          <div className="flex min-w-0 flex-col gap-4">
            {owner && (
              <Card size="sm"><CardHeader><CardTitle>{t('market.acquired.source')}</CardTitle></CardHeader><CardContent>
                <section className="flex min-w-0 flex-col gap-2" aria-label={t('market.acquired.source')}>
                  <div className="flex flex-wrap items-center gap-2"><span className="text-sm text-muted-foreground">{t('market.providedBy')}</span><Button variant="link" className="h-auto max-w-full whitespace-normal p-0 text-left [overflow-wrap:anywhere]" onClick={() => openResourceDestination({ section: 'acquired', installationID: owner.installation_id })}>{owner.package.name}</Button></div>
                  <p className="text-xs text-muted-foreground [overflow-wrap:anywhere]">{owner.source.url ? <a href={owner.source.url} target="_blank" rel="noreferrer" className="underline underline-offset-4">{owner.source.url}</a> : owner.source.filename}{owner.source.ref && ` · ${owner.source.ref}`}{owner.source.path && ` · ${owner.source.path}`}</p>
                  {owner.source.commit && <p className="text-xs text-muted-foreground [overflow-wrap:anywhere]">{t('market.import.commit', { commit: owner.source.commit.slice(0, 12) })}</p>}
                  {owner.bindings.length > 1 && <p className="text-xs text-muted-foreground">{t('market.bundleUpdateHelp')}</p>}
                  <div><Button variant="outline" size="sm" disabled={busy || Boolean(blockedReason)} onClick={() => {
                    setBusy(true); setSourceError('')
                    void onUpdate(owner).catch((cause) => { console.error('[resources] checking extension owner failed', { installationID: owner.installation_id, cause }); setSourceError(platformError(cause)) }).finally(() => setBusy(false))
                  }}>{t(busy ? 'market.working' : owner.source.kind === 'file' ? 'market.update.fromFile' : 'market.update.installed')}</Button></div>
                  {sourceError && <InlineErrorNotice message={sourceError} />}
                </section>
              </CardContent></Card>
            )}
            {activeRuntimes.length > 0 && (
              <Card size="sm"><CardHeader><CardTitle><h2>{t('platform.runningCount', { count: activeRuntimes.length })}</h2></CardTitle><CardDescription className="text-xs">{t('platform.extensions.runningHelp')}</CardDescription></CardHeader>
                <CardFooter className="py-2"><Button variant="outline" size="sm" disabled={busy} onClick={() => void run(async () => {
                  const results = await Promise.allSettled(activeRuntimes.map((r) => management(`/runtimes/${r.id}/stop`, 'POST', {})))
                  await onRefresh()
                  const failure = results.find((r) => r.status === 'rejected')
                  if (failure?.status === 'rejected') throw failure.reason
                })}><Square data-icon="inline-start" />{t('platform.stopRunning')}</Button></CardFooter>
              </Card>
            )}
            {Boolean(manifest?.requires?.length) && (
              <Card size="sm"><CardHeader><CardTitle><h2>{t('platform.dependency')}</h2></CardTitle></CardHeader><CardContent>
                <ul className="divide-y">{manifest?.requires?.map((dep) => <li key={dep.pluginId} className="flex flex-wrap items-center justify-between gap-2 py-2 text-xs"><span className="[overflow-wrap:anywhere]">{dep.pluginId}</span><Badge variant="outline">{dep.versionRange}</Badge></li>)}</ul>
              </CardContent></Card>
            )}
            {item.source && (
              <Card size="sm"><CardContent><details>
                <summary className="cursor-pointer text-sm text-muted-foreground">{t('market.development')}</summary>
                <div className="mt-3 flex flex-col gap-3"><p className="text-sm text-muted-foreground">{t('platform.github.buildHelp')}</p><div><Button variant="outline" size="sm" disabled={busy || dirty} onClick={() => void run(() => importExtensionSource(item.source!))}>{t('platform.github.importSource')}</Button></div></div>
              </details></CardContent></Card>
            )}
          </div>
        )}
      </div>
      <Dialog open={confirm} onOpenChange={(v) => { if (!busy) setConfirm(v) }}>
        <DialogContent>
          <DialogHeader><DialogTitle>{t('platform.uninstall')}</DialogTitle><DialogDescription>{t('platform.uninstallDescription')}</DialogDescription></DialogHeader>
          <DialogFooter>
            <Button variant="outline" disabled={busy} onClick={() => setConfirm(false)}>{t('common.cancel')}</Button>
            <Button variant="destructive" disabled={busy} onClick={() => void run(async () => { await management(`/packages/${item.kind}/${item.id}`, 'PATCH', { enabled: false, removed: true }); setConfirm(false); onDirtyChange(false); await onRefresh() })}>{t('platform.uninstall')}</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </article>
  )
}

export function ExtensionConfiguration({ kind, packageId, releaseId, active = true, onDirtyChange, onSaved }: {
  kind: PackageKind; packageId: string; releaseId: string; active?: boolean; onDirtyChange?: (dirty: boolean) => void; onSaved: () => void
}) {
  const { t, i18n } = useTranslation()
  const client = useQueryClient()
  const endpoint = `/packages/${kind}/${packageId}/settings`, locale = platformLocale(i18n.language)
  const queryKey = ['platform', 'settings', kind, packageId, releaseId, locale]
  const query = useQuery({
    queryKey, queryFn: () => management<ConfigurationDocument>(`${endpoint}?releaseId=${releaseId}&locale=${locale}`),
    enabled: active, placeholderData: (prev) => (prev?.releaseId === releaseId ? prev : undefined), staleTime: 0, refetchOnWindowFocus: false,
  })
  return (
    <section aria-label={t(`platform.settings.${kind}`)} className="flex min-w-0 flex-col gap-3">
      {query.isPending ? <><h2 className="text-sm font-semibold">{t(`platform.settings.${kind}`)}</h2><p role="status">{t('common.loading')}</p></>
        : !query.data ? <InlineErrorNotice message={platformError(query.error)} /> : <>
          {query.error && <InlineErrorNotice message={platformError(query.error)} />}
          <ConfigurationEditor key={releaseId} kind={kind} initial={query.data} endpoint={endpoint} locale={locale} onDirtyChange={onDirtyChange} onSaved={(saved) => { client.setQueryData(queryKey, saved); onSaved() }} />
        </>}
    </section>
  )
}

function ConfigurationEditor({ kind, initial, endpoint, locale, onDirtyChange, onSaved }: {
  kind: PackageKind; initial: ConfigurationDocument; endpoint: string; locale: string; onDirtyChange?: (dirty: boolean) => void; onSaved: (saved: ConfigurationDocument) => void
}) {
  const { t } = useTranslation()
  const [baseline, setBaseline] = useState(initial), observed = useRef(initial)
  const [values, setValues] = useState(initial.values), [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState<ConfigurationProblem | undefined>(initial.problem), [error, setError] = useState('')
  const dirty = Boolean(baseline.problem) || JSON.stringify(values) !== JSON.stringify(baseline.values)
  useEffect(() => onDirtyChange?.(dirty || busy), [busy, dirty, onDirtyChange])
  useEffect(() => {
    if (observed.current === initial) return
    observed.current = initial
    if (!dirty && !busy) { setBaseline(initial); setValues(initial.values); setProblem(initial.problem) }
  }, [busy, dirty, initial])

  const submit = async () => {
    setBusy(true); setError(''); setProblem(undefined)
    try {
      const result = await management<ConfigurationDocument>(`${endpoint}?locale=${locale}`, 'PUT', {
        releaseId: baseline.releaseId, expectedRevision: baseline.revision, overrides: configurationOverrides(values, baseline.form?.defaults ?? {}),
      })
      setValues(result.values); setBaseline(result); onSaved(result)
    } catch (cause) {
      console.error('[extensions] configuration operation failed', { endpoint, cause })
      if (cause instanceof APIError && typeof cause.payload.messageKey === 'string') setProblem(cause.payload as unknown as ConfigurationProblem)
      else setError(platformError(cause))
    } finally { setBusy(false) }
  }

  const heading = <h2 className="text-sm font-semibold">{t(`platform.settings.${kind}`)}</h2>
  if (!initial.form && !initial.problem) return <>{heading}<p className="text-sm text-muted-foreground">{t('platform.settings.empty')}</p></>
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        {heading}
        <div className="ml-auto flex flex-wrap items-center gap-2">
          <p className="mr-1 text-xs text-muted-foreground" title={t('platform.settings.help')}>{t(kind === 'plugin' ? 'platform.settings.effectiveNextTask' : 'platform.settings.effectiveNextStart')}</p>
          {dirty && <Button variant="ghost" size="sm" disabled={busy} onClick={() => { setValues(baseline.values); setProblem(baseline.problem); setError('') }}>{t('common.cancel')}</Button>}
          <Button variant="outline" size="sm" disabled={busy || !dirty} onClick={() => void submit()}>{t('platform.settings.save')}</Button>
          <Button variant="ghost" size="sm" disabled={busy} onClick={() => { setValues(initial.form?.defaults ?? {}); setError('') }}>{t('platform.settings.restoreDefaults')}</Button>
        </div>
      </div>
      {initial.form && <ConfigurationForm definition={initial.form} values={values} disabled={busy} onChange={setValues} />}
      {problem && <InlineErrorNotice message={[t(problem.messageKey), ...(problem.fields ?? []).map((f) => `${f.path?.join('.') || t('platform.settings.form')}: ${t('platform.settings.invalidValue')}`)].filter(Boolean).join(' ')} />}
      {error && <InlineErrorNotice message={error} />}
      {dirty && <p role="status" className="text-xs text-muted-foreground">{t('platform.settings.unsaved')}</p>}
    </div>
  )
}

/** Consumer settings belong to the extension; permissions remain host policy. */
export function InstalledExtensionSettings({ item, release, active, onDirtyChange, onSaved }: {
  item: CatalogEntry; release: Release; active: boolean; onDirtyChange: (dirty: boolean) => void; onSaved: () => void
}) {
  const [settingsDirty, setSettingsDirty] = useState(false), [permissionsDirty, setPermissionsDirty] = useState(false)
  useEffect(() => onDirtyChange(settingsDirty || permissionsDirty), [onDirtyChange, permissionsDirty, settingsDirty])
  return (
    <div className="flex min-w-0 flex-col gap-4">
      <ExtensionConfiguration kind={item.kind} packageId={item.id} releaseId={release.ref.releaseId} active={active} onDirtyChange={setSettingsDirty} onSaved={onSaved} />
      <Separator />
      <InstalledPermissions item={item} release={release} onDirtyChange={setPermissionsDirty} onSaved={onSaved} />
    </div>
  )
}

const EMPTY_GRANTS: string[] = []

function InstalledPermissions({ item, release, onDirtyChange, onSaved }: { item: CatalogEntry; release: Release; onDirtyChange: (dirty: boolean) => void; onSaved: () => void }) {
  const { t } = useTranslation()
  const id = useId()
  const initialGrants = release.grants ?? item.grants ?? EMPTY_GRANTS
  const [grants, setGrants] = useState(initialGrants), [baseline, setBaseline] = useState(initialGrants), observed = useRef(initialGrants)
  const [busy, setBusy] = useState(false), [error, setError] = useState('')
  const { required = [], optional = [] } = release.manifest.permissions ?? {}
  const dirty = JSON.stringify([...grants].sort()) !== JSON.stringify([...baseline].sort())
  useEffect(() => onDirtyChange(dirty || busy), [busy, dirty, onDirtyChange])
  useEffect(() => {
    if (observed.current === initialGrants) return
    observed.current = initialGrants
    if (!dirty && !busy) { setBaseline(initialGrants); setGrants(initialGrants) }
  }, [busy, dirty, initialGrants])

  const save = async () => {
    setBusy(true); setError('')
    try { await management(`/packages/${item.kind}/${item.id}/permissions`, 'PUT', { releaseId: release.ref.releaseId, grants }); setBaseline(grants); onSaved() }
    catch (cause) { console.error('[extensions] saving installed settings failed', { kind: item.kind, packageId: item.id, cause }); setError(platformError(cause)) }
    finally { setBusy(false) }
  }

  return (
    <section aria-label={t('platform.settings.permissions')} className="flex min-w-0 flex-col gap-3">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <h2 className="text-sm font-semibold">{t('platform.settings.permissions')}</h2>
        {required.length + optional.length > 0 && (
          <p className={`flex min-w-0 flex-1 items-start gap-1.5 text-xs leading-relaxed ${optional.length ? 'text-amber-700 dark:text-amber-400' : 'text-muted-foreground'}`}>
            <Info className="mt-0.5 size-3.5 shrink-0" aria-hidden="true" />{t(optional.length ? 'platform.settings.permissionsHelp' : 'platform.settings.requiredHelp')}
          </p>
        )}
        {optional.length > 0 && (
          <div className="ml-auto flex items-center gap-2">
            {dirty && <Button variant="ghost" size="sm" disabled={busy} onClick={() => { setGrants(baseline); setError('') }}>{t('common.cancel')}</Button>}
            <Button variant="outline" size="sm" disabled={busy || !dirty} onClick={() => void save()}>{t('platform.settings.savePermissions')}</Button>
          </div>
        )}
      </div>
      <FieldGroup className="gap-0 divide-y">
        {[...required, ...optional].map((permission) => {
          const isRequired = required.includes(permission)
          return (
            <Field key={permission} orientation="horizontal" className="min-h-10 gap-3 py-2">
              <FieldLabel htmlFor={id + permission} className="min-w-0 flex-1 flex-wrap [overflow-wrap:anywhere]">
                {t(`platform.permission.${permission}`)}{isRequired && <Badge variant="secondary"><LockKeyhole data-icon="inline-start" />{t('platform.required')}</Badge>}
              </FieldLabel>
              <Switch id={id + permission} aria-label={`${t(`platform.permission.${permission}`)}${isRequired ? ` (${t('platform.required')})` : ''}`}
                checked={grants.includes(permission)} disabled={busy || isRequired}
                onCheckedChange={(checked) => setGrants((cur) => (checked ? [...cur, permission] : cur.filter((v) => v !== permission)))} />
            </Field>
          )
        })}
        {required.length + optional.length === 0 && <p className="text-sm text-muted-foreground">{t('platform.settings.noPermissions')}</p>}
      </FieldGroup>
      {error && <InlineErrorNotice message={error} />}
      {dirty && <p role="status" className="text-xs text-muted-foreground">{t('platform.settings.unsaved')}</p>}
    </section>
  )
}
