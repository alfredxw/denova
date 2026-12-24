import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode, type RefObject } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ArchiveRestore, ArrowLeft, ArrowUpRight, BookOpen, Check, Compass, Download, ExternalLink, FileArchive,
  Gamepad2, GitBranch, LayoutGrid, Library, Link2, List, MoreHorizontal, Package, Palette, Plug, Puzzle,
  RefreshCw, Search, Settings2, SlidersHorizontal, Sparkles, Unlink, Upload,
} from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { FeaturePageShell } from '@/components/layout/feature-page-shell'
import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import { ResourceWorkspace } from '@/components/layout/resource-workspace'
import { SidebarVisibilityToggle } from '@/components/layout/sidebar-visibility-toggle'
import { EmbeddedSidebar } from '@/components/navigation/embedded-sidebar'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { Field, FieldGroup, FieldLabel } from '@/components/ui/field'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { Separator } from '@/components/ui/separator'
import { SidebarContent, SidebarFooter, SidebarGroup, SidebarGroupContent, SidebarGroupLabel, SidebarMenu, SidebarMenuBadge, SidebarMenuButton, SidebarMenuItem, SidebarSeparator } from '@/components/ui/sidebar'
import { Skeleton } from '@/components/ui/skeleton'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { CreateProjectDirectoryDialog } from '@/features/agent-chat/CreateProjectDirectoryDialog'
import { GameDefaultsDialog } from '@/features/interactive/components/GameDefaultsDialog'
import { requestSettingsSection } from '@/features/onboarding/events'
import { localized as localizedPlatform, management, type CatalogEntry, type PackageKind } from '@/features/platform/api'
import { openInstalledExtension } from '@/features/platform/extension-navigation'
import { InstalledExtensions } from '@/features/platform/InstalledExtensions'
import { InstalledExtensionToggle } from '@/features/platform/InstalledExtensionToggle'
import { useLocalAccess } from '@/features/remote-access/api'
import { GLOBAL_SETTINGS_TARGET, settingsQueryOptions } from '@/features/settings/query'
import { getBooks } from '@/lib/api'
import { cn } from '@/lib/utils'
import {
  discardPreview, exchange, getCatalog, installationTargetName, isUpdateAvailable, localized, packageText,
  submissionURL, useDialogAction, useMarketBooks, type Catalog, type Installation, type MarketEntry, type Preview, type Source,
} from './api'
import { BackupDialog, ExportDialog, ImportDialog, type ImportDialogProps, type ResourceInput } from './MarketDialogs'
import { openResourceDestination, useResourceNavigation } from './resource-navigation'
import { MarketSelect } from './ResourcePicker'

type MarketSection = 'discover' | 'acquired' | 'extensions' | 'updates'
type MarketCategory = 'all' | 'presets' | 'styles' | 'skills' | 'content' | 'plugins' | 'games'

const CATEGORIES = [
  { id: 'presets', icon: SlidersHorizontal }, { id: 'styles', icon: Palette }, { id: 'skills', icon: Sparkles },
  { id: 'content', icon: BookOpen }, { id: 'plugins', icon: Plug }, { id: 'games', icon: Gamepad2 },
] as const

const CARD_INTERACTIVE_CLS = 'relative min-w-0 transition-shadow hover:ring-foreground/25 focus-within:ring-2 focus-within:ring-ring'

function matchesCategory(entry: MarketEntry, category: MarketCategory): boolean {
  if (category === 'all') return true
  if (category === 'presets') return entry.kinds.some((k) => k.startsWith('preset.'))
  if (category === 'styles') return entry.kinds.includes('style.reference')
  if (category === 'skills') return entry.kinds.includes('skill')
  if (category === 'content') return entry.kinds.some((k) => ['lore.collection', 'game.openings', 'project.cover', 'project.creator'].includes(k))
  return entry.kinds.includes(category === 'plugins' ? 'extension.plugin' : 'extension.game')
}

function DetailShell({ testId, onBack, headingRef, title, subtitle, headerExtra, children, after }: {
  testId: string; onBack: () => void; headingRef?: RefObject<HTMLHeadingElement | null>; title: string; subtitle: ReactNode; headerExtra?: ReactNode; children: ReactNode; after?: ReactNode
}) {
  const { t } = useTranslation()
  return <div className="h-full min-h-0 overflow-auto @container" data-testid={testId}>
    <article className="mx-auto flex max-w-6xl flex-col gap-6 p-4 @xl:p-6 @4xl:p-8">
      <Button variant="ghost" className="-ml-3 self-start" onClick={onBack}><ArrowLeft data-icon="inline-start" />{t('market.back')}</Button>
      <header className="flex min-w-0 flex-col gap-4">
        <div className="flex items-start gap-3">
          <div className="flex size-11 shrink-0 items-center justify-center rounded-lg border bg-muted/30"><Package className="size-5 text-muted-foreground" /></div>
          <div className="flex min-w-0 flex-1 flex-col gap-2">
            <h1 ref={headingRef} tabIndex={headingRef ? -1 : undefined} className="text-2xl font-semibold tracking-tight outline-none [overflow-wrap:anywhere]">{title}</h1>
            {subtitle}
          </div>
        </div>
        {headerExtra}
      </header>
      {children}
    </article>
    {after}
  </div>
}

export function MarketEntryDetail({ detail, acquired, onBack, onImport, onManage, updates }: {
  updates?: ReactNode; detail: MarketEntry; acquired: number; onBack: () => void; onImport: (source: Source, initialInput?: ResourceInput) => void; onManage: () => void
}) {
  const { t, i18n } = useTranslation()
  return (
    <DetailShell testId="market-entry-detail" onBack={onBack} title={localized(detail.name, i18n.language)}
      subtitle={<>
        <p className="text-sm text-muted-foreground [overflow-wrap:anywhere]">{detail.author} · {new Date(`${detail.updated_at}T00:00:00`).toLocaleDateString(i18n.language)}</p>
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs leading-relaxed text-muted-foreground [overflow-wrap:anywhere]">
          <a className="inline-flex min-w-0 items-center gap-1 underline-offset-4 hover:underline" href={detail.source.url} target="_blank" rel="noreferrer"><span className="min-w-0 [overflow-wrap:anywhere]">{detail.source.url?.replace(/^https:\/\//, '')}</span><ExternalLink className="size-3 shrink-0" /></a>
          {detail.source.ref && <span>· {detail.source.ref}</span>}
          {detail.source.path && <span className="min-w-0 font-mono">· {detail.source.path}</span>}
        </div>
      </>}
      headerExtra={<>
        <p className="max-w-3xl whitespace-pre-wrap leading-relaxed [overflow-wrap:anywhere]">{localized(detail.description, i18n.language)}</p>
        <div className="flex flex-wrap gap-2">{detail.discovery === 'github_topic' && <Badge variant="outline">{t('market.discovery.githubTopic')}</Badge>}{detail.tags.map((tg) => <Badge key={tg} variant="outline">{t(`market.tag.${tg}`, { defaultValue: tg })}</Badge>)}</div>
        {detail.discovery === 'github_topic' && <p className="text-sm text-muted-foreground">{t('market.discovery.githubTopicHelp')}</p>}
      </>}
    >
      <div className="grid min-w-0 items-start gap-6 border-t pt-6 @4xl:grid-cols-[minmax(0,1fr)_17rem] @4xl:gap-8">
        <aside className="space-y-3 @4xl:space-y-4 @4xl:rounded-xl @4xl:border @4xl:bg-muted/20 @4xl:p-4 @4xl:sticky @4xl:top-6 @4xl:col-start-2 @4xl:row-start-1">
          <div className="hidden space-y-2 @4xl:block"><h2 className="text-sm font-semibold">{t('market.contents.get')}</h2><p className="text-xs leading-relaxed text-muted-foreground">{t('market.contents.selectHelp')}</p></div>
          {updates}
          <Button variant={acquired > 0 ? 'outline' : 'default'} className="h-auto min-h-9 w-full whitespace-normal" onClick={() => onImport(detail.source)}><Download data-icon="inline-start" />{t(acquired > 0 ? 'market.update.importElsewhere' : 'market.contents.get')}</Button>
          <Button variant="outline" className="h-auto min-h-9 w-full whitespace-normal" onClick={() => onImport(detail.source, { kind: 'file' })}>{t('market.import.fromFile')}</Button>
          {acquired > 0 && <Button variant="outline" className="w-full" onClick={onManage}>{t('market.contents.acquired', { count: acquired })}</Button>}
          {detail.compatibility && <div className="space-y-2 @4xl:border-t @4xl:pt-4"><h3 className="hidden text-xs font-medium @4xl:block">{t('market.contents.compatibility')}</h3><p className="whitespace-pre-wrap text-xs leading-relaxed text-muted-foreground">{localized(detail.compatibility, i18n.language)}</p></div>}
        </aside>
        <div className="min-w-0 space-y-7 @4xl:col-start-1 @4xl:row-start-1">
          <section className="min-w-0 space-y-4" aria-label={t('market.contents.title')}>
            <div className="space-y-1"><h2 className="font-semibold">{t('market.contents.title')}</h2><p className="text-sm text-muted-foreground">{t('market.contents.help')}</p></div>
            <ul className="flex flex-wrap gap-2">{detail.kinds.map((k) => <li key={k}><Badge variant="secondary">{t(`market.kinds.${k}`)}</Badge></li>)}</ul>
          </section>
          {detail.usage && <section className="space-y-3 border-t pt-6"><h2 className="font-semibold">{t('market.contents.usage')}</h2><p className="whitespace-pre-wrap text-sm leading-7 text-muted-foreground [overflow-wrap:anywhere]">{localized(detail.usage, i18n.language)}</p></section>}
        </div>
      </div>
    </DetailShell>
  )
}

function MarketInstallationUpdates({ installations, projectID, onImport, onChanged, blockedReason }: {
  projectID?: string; installations: Installation[]; blockedReason?: string; onImport: (p: Omit<ImportDialogProps, 'onClose' | 'onInstalled'>) => void; onChanged: () => Promise<void>
}) {
  const { t } = useTranslation()
  const [selected, setSelected] = useState(installations.find((i) => i.project_id === projectID)?.installation_id || installations[0]?.installation_id || '')
  const [books] = useMarketBooks(undefined, installations.length > 0)
  const { busy, error, run } = useDialogAction(false, '[market] check installed package failed')
  const inst = installations.find((i) => i.installation_id === selected) || installations.find((i) => i.project_id === projectID) || installations[0]
  if (!installations.length) return null
  return <div className="flex min-w-0 flex-col gap-3">
    <Field><FieldLabel htmlFor="market-update-target">{t('market.update.target')}</FieldLabel><MarketSelect id="market-update-target" value={inst?.installation_id} onChange={setSelected} disabled={busy} options={installations.map((i) => ({ value: i.installation_id, label: `${installationTargetName(i, books, t('market.import.global'))} · ${i.package.name}` }))} /></Field>
    <Button disabled={busy || !inst || !!blockedReason} onClick={() => inst && void run(async () => { const preview = await exchange<Preview>(`/installations/${inst.installation_id}/check`, {}); await onChanged(); onImport({ preview, installation: inst }) })}>{t(busy ? 'market.working' : 'market.update.installed')}</Button>
    <Button variant="outline" className="h-auto min-h-9 whitespace-normal" disabled={busy || !inst || !!blockedReason} onClick={() => onImport({ installation: inst })}>{t('market.update.fromFile')}</Button>
    {error && <p role="alert" className="text-sm text-destructive break-words">{error}</p>}
  </div>
}

function ResourceDiscovery({ catalog, loading, error, category, setCategory, installations, onOpen, onRefresh, registryURL }: {
  catalog?: Catalog; registryURL?: string; loading: boolean; error?: string; category: MarketCategory
  setCategory: (c: MarketCategory) => void; installations: Installation[]; onOpen: (e: MarketEntry) => void; onRefresh: () => void
}) {
  const { t, i18n } = useTranslation()
  const registry = registryURL ? new URL(registryURL) : undefined
  const registryName = registry?.pathname.split('/').filter(Boolean).at(-2) || registry?.hostname
  const [query, setQuery] = useState(''), [tag, setTag] = useState('all'), [sort, setSort] = useState('featured'), [view, setView] = useState('grid'), [page, setPage] = useState(1)
  const tags = [...new Set(catalog?.entries.flatMap((e) => e.tags) || [])].sort()
  const filtered = useMemo(() => (catalog?.entries || [])
    .filter((e) => matchesCategory(e, category) && (tag === 'all' || e.tags.includes(tag)) && `${localized(e.name, i18n.language)} ${localized(e.description, i18n.language)} ${e.author}`.toLocaleLowerCase().includes(query.trim().toLocaleLowerCase()))
    .sort((a, b) => sort === 'featured' && a.featured !== b.featured ? Number(!!b.featured) - Number(!!a.featured) : b.updated_at.localeCompare(a.updated_at) || a.id.localeCompare(b.id)),
  [catalog, category, tag, query, sort, i18n.language])
  useEffect(() => { setPage(1) }, [query, category, tag, sort])

  return <div className="mx-auto flex max-w-[1600px] flex-col gap-4 p-4 lg:p-5">
    <div className="flex flex-wrap items-center gap-2 border-b pb-3">
      <h1 className="text-base font-semibold">{t(category === 'all' ? 'market.discover' : `market.category.${category}`)}</h1>
      <Badge variant="secondary">{t('market.results', { count: filtered.length })}</Badge>
      {registryName && <Button variant="ghost" size="sm" className="min-w-0 max-w-full shrink" title={t('market.registrySettings')} onClick={() => requestSettingsSection('market')}><span className="truncate">{registryName}</span><Settings2 data-icon="inline-end" /></Button>}
      <Button variant="ghost" size="icon-sm" className="ml-auto" disabled={loading} aria-label={t('market.refresh')} onClick={onRefresh}><RefreshCw className={loading ? 'animate-spin' : ''} /></Button>
    </div>
    {(error || catalog?.stale) && <p role="status" className="text-sm text-muted-foreground">{error ? t(error) : t('market.stale', { time: catalog?.fetched_at ? new Date(catalog.fetched_at).toLocaleString(i18n.language) : '' })}</p>}
    <div className="flex flex-wrap items-center gap-2">
      <InputGroup className="min-w-48 flex-1"><InputGroupAddon><Search /></InputGroupAddon><InputGroupInput aria-label={t('market.search')} placeholder={t('market.search')} value={query} onChange={(e) => setQuery(e.target.value)} /></InputGroup>
      <MarketSelect value={sort} onChange={setSort} ariaLabel={t('market.sort')} className="" options={[{ value: 'featured', label: t('market.featured') }, { value: 'recent', label: t('market.recent') }]} />
      <ToggleGroup type="single" variant="outline" value={view} onValueChange={(v) => { if (v) setView(v) }}>
        <ToggleGroupItem value="grid" aria-label={t('market.grid')}><LayoutGrid /></ToggleGroupItem>
        <ToggleGroupItem value="list" aria-label={t('market.list')}><List /></ToggleGroupItem>
      </ToggleGroup>
    </div>
    {tags.length > 0 && <div className="overflow-x-auto pb-1"><ToggleGroup type="single" size="sm" spacing={1} value={tag} aria-label={t('market.tags')} className="w-max" onValueChange={(v) => setTag(v || 'all')}>
      {['all', ...tags].map((v) => <ToggleGroupItem key={v} value={v} className="rounded-full px-3 text-xs">{v === 'all' ? t('market.allTags') : t(`market.tag.${v}`, { defaultValue: v })}</ToggleGroupItem>)}
    </ToggleGroup></div>}
    {loading && !catalog ? <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">{[0, 1, 2].map((i) => <Skeleton key={i} className="h-48 rounded-xl" />)}</div>
      : filtered.length === 0 ? <Empty><EmptyHeader><EmptyMedia variant="icon"><Package /></EmptyMedia><EmptyTitle>{t('market.empty')}</EmptyTitle><EmptyDescription>{t(error ? 'market.errors.catalogUnavailable' : 'market.emptyHelp')}</EmptyDescription></EmptyHeader><Button variant="outline" onClick={() => { setQuery(''); setCategory('all'); setTag('all') }}>{t('market.clear')}</Button></Empty>
        : <>
          <div className={cn('grid gap-3', view === 'grid' ? 'grid-cols-[repeat(auto-fill,minmax(min(100%,24rem),1fr))]' : 'grid-cols-1')}>
            {filtered.slice((page - 1) * 50, page * 50).map((entry) => {
              const Icon = entry.kinds.includes('extension.game') ? Gamepad2 : entry.kinds.includes('extension.plugin') ? Plug : entry.kinds.includes('skill') ? Sparkles : entry.kinds.some((k) => k.startsWith('preset.')) ? SlidersHorizontal : entry.kinds.includes('lore.collection') ? BookOpen : Package
              const title = localized(entry.name, i18n.language)
              const acquired = installations.some((i) => i.tracking === 'tracked' && i.source.kind === entry.source.kind && i.source.url === entry.source.url && (i.source.path || '') === (entry.source.path || ''))
              return <Card key={entry.id} size="sm" data-testid="market-resource-card" className={cn(CARD_INTERACTIVE_CLS, 'h-full', view === 'list' && 'sm:gap-2')}>
                <CardHeader className="flex min-w-0 flex-row items-center gap-3">
                  <div className="flex size-9 shrink-0 items-center justify-center rounded-lg bg-muted text-muted-foreground"><Icon className="size-5" /></div>
                  <div className="flex min-w-0 flex-1 flex-col gap-1">
                    <CardTitle className="flex min-w-0 items-center gap-2"><button className="min-w-0 truncate text-left after:absolute after:inset-0 focus:outline-none" title={title} onClick={() => onOpen(entry)}>{title}</button>{acquired && <Badge variant="secondary"><Check data-icon="inline-start" />{t('market.installed')}</Badge>}</CardTitle>
                    <span className="flex min-w-0 items-center gap-1.5 text-xs text-muted-foreground"><GitBranch className="size-3 shrink-0" /><span className="truncate" title={entry.author}>{entry.author}</span></span>
                  </div>
                </CardHeader>
                <CardContent className="min-w-0"><CardDescription className={cn('line-clamp-2 min-h-10 [overflow-wrap:anywhere]', view === 'list' && 'sm:line-clamp-1 sm:min-h-5')}>{localized(entry.description, i18n.language)}</CardDescription></CardContent>
                <CardFooter className="mt-auto min-w-0 flex-wrap gap-1.5 border-0 bg-transparent pt-0">
                  <Badge variant="secondary" title={entry.kinds.map((k) => t(`market.kinds.${k}`)).join(' · ')}>{t(`market.kinds.${entry.kinds[0]}`)}{entry.kinds.length > 1 && <span className="text-muted-foreground">+{entry.kinds.length - 1}</span>}</Badge>
                  {entry.discovery === 'github_topic' && <Badge variant="outline">{t('market.discovery.githubTopic')}</Badge>}
                  {entry.tags.slice(0, 2).map((tg) => { const l = t(`market.tag.${tg}`, { defaultValue: tg }); return <Badge variant="outline" key={tg} className="max-w-full" title={l}><span className="truncate">{l}</span></Badge> })}
                  <time className="ml-auto shrink-0 text-xs tabular-nums text-muted-foreground" dateTime={entry.updated_at}>{new Date(`${entry.updated_at}T00:00:00`).toLocaleDateString(i18n.language)}</time>
                </CardFooter>
              </Card>
            })}
          </div>
          {filtered.length > 50 && <div className="flex items-center justify-center gap-3"><Button variant="outline" disabled={page === 1} onClick={() => setPage(page - 1)}>{t('market.previous')}</Button><span className="text-sm">{page} / {Math.ceil(filtered.length / 50)}</span><Button variant="outline" disabled={page * 50 >= filtered.length} onClick={() => setPage(page + 1)}>{t('market.next')}</Button></div>}
        </>}
  </div>
}

function InstalledPackageDetail({ installation: item, extensions, blockedReason, onBack, onChanged, onCheckUpdate, onImport, onExport }: {
  installation: Installation; extensions: CatalogEntry[]; blockedReason?: string; onBack: () => void; onChanged: () => Promise<void>
  onCheckUpdate: (i: Installation) => Promise<void>; onImport: (p: Omit<ImportDialogProps, 'onClose' | 'onInstalled'>) => void; onExport: (p: { installation: Installation }) => void
}) {
  const { t, i18n } = useTranslation()
  const heading = useRef<HTMLHeadingElement>(null)
  const [pending, setPending] = useState(false), [dialog, setDialog] = useState<'backup' | 'defaults'>()
  const books = useQuery({ queryKey: ['resources', 'books'], queryFn: getBooks, enabled: !!item.project_id })
  const { name, description, usage, compatibility } = packageText(item.package, i18n.language), canCheckUpdate = item.tracking === 'tracked' && item.source.kind !== 'file'
  const targetName = installationTargetName(item, books.data, t('market.import.global'))
  useLayoutEffect(() => { heading.current?.focus({ preventScroll: true }) }, [item.installation_id])

  const run = async (operation: string, action: () => Promise<void>) => {
    setPending(true)
    try { await action() } catch (error) { console.error('[market] installed package action failed', { operation, installationID: item.installation_id, error }); toast.error(error instanceof Error ? error.message : t('market.errors.operationFailed')) } finally { setPending(false) }
  }
  const policyOpts = [
    { value: 'manual', label: t('market.policy.manual') }, { value: 'notify', label: t('market.policy.notify') },
    ...(item.bindings.every((b) => b.local.kind === 'skill' || b.local.kind === 'style.reference' || b.local.kind.startsWith('preset.')) ? [{ value: 'auto_apply', label: t('market.policy.auto_apply') }] : []),
  ]

  return (
    <DetailShell testId="market-installation-detail" onBack={onBack} headingRef={heading} title={name}
      subtitle={<div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-muted-foreground"><span className="[overflow-wrap:anywhere]">{t('market.acquired.installedIn')}: {targetName}</span>{item.package.version && <span className="[overflow-wrap:anywhere]">v{item.package.version}</span>}{item.package.author && <span className="[overflow-wrap:anywhere]">{item.package.author}</span>}</div>}
      headerExtra={<>
        {description && <p className="max-w-3xl whitespace-pre-wrap leading-relaxed [overflow-wrap:anywhere]">{description}</p>}
        <div className="flex flex-wrap gap-2">
          <Badge variant="secondary">{t(`market.states.${item.tracking === 'detached' ? 'detached' : item.local_state || 'unchanged'}`)}</Badge>
          {isUpdateAvailable(item) && <Badge><RefreshCw data-icon="inline-start" />{t('market.updateAvailable')}</Badge>}
          {item.tracking === 'tracked' && (item.remote_state === 'check_failed' || item.remote_state === 'identity_changed') && <Badge variant="outline">{t(`market.states.${item.remote_state}`)}</Badge>}
        </div>
        <div className="flex flex-wrap gap-2">
          {canCheckUpdate && <Button disabled={pending || !!blockedReason} onClick={() => void run('check-update', () => onCheckUpdate(item))}><RefreshCw data-icon="inline-start" />{t('market.checkUpdate')}</Button>}
          {item.tracking === 'tracked' && <Button variant={canCheckUpdate ? 'outline' : 'default'} disabled={pending || !!blockedReason} onClick={() => onImport({ installation: item })}><Upload data-icon="inline-start" />{t('market.update.fromFile')}</Button>}
          <DropdownMenu>
            <DropdownMenuTrigger asChild><Button variant="outline" disabled={pending}><MoreHorizontal data-icon="inline-start" />{t('market.acquired.actions')}</Button></DropdownMenuTrigger>
            <DropdownMenuContent align="start" className="w-auto max-w-[calc(100vw-2rem)]">
              <DropdownMenuGroup>
                <DropdownMenuItem disabled={!!blockedReason} onSelect={() => onExport({ installation: item })}><Upload />{t('market.export.title')}</DropdownMenuItem>
                <DropdownMenuItem disabled={!!blockedReason} onSelect={() => setDialog('backup')}><ArchiveRestore />{t('market.backups.title')}</DropdownMenuItem>
                {item.game_defaults && Object.keys(item.game_defaults).length > 0 && <DropdownMenuItem onSelect={() => setDialog('defaults')}><Settings2 />{t('gameDefaults.adopt')}</DropdownMenuItem>}
              </DropdownMenuGroup>
              {item.tracking === 'tracked' && <><DropdownMenuSeparator /><DropdownMenuGroup><DropdownMenuItem onSelect={() => void run('detach-source', async () => { await exchange(`/installations/${item.installation_id}/detach`, {}); await onChanged(); toast.success(t('market.detached')) })}><Unlink />{t('market.detach')}</DropdownMenuItem></DropdownMenuGroup></>}
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
      </>}
      after={<>
        {dialog === 'backup' && <BackupDialog installation={item} onClose={() => setDialog(undefined)} onChanged={onChanged} />}
        {dialog === 'defaults' && item.game_defaults && <GameDefaultsDialog defaults={item.game_defaults} projectID={item.project_id} onClose={() => setDialog(undefined)} />}
      </>}
    >
      <Separator />
      <div className="grid min-w-0 items-start gap-6 @4xl:grid-cols-[minmax(0,1fr)_minmax(0,18rem)] @4xl:gap-8">
        <div className="flex min-w-0 flex-col gap-6">
          <section className="flex min-w-0 flex-col gap-3" aria-label={t('market.contents.title')}>
            <div className="flex flex-wrap items-center gap-2"><h2 className="font-semibold">{t('market.contents.title')}</h2><Badge variant="secondary">{t('market.acquired.resourceCount', { count: item.bindings.length })}</Badge></div>
            <ul className="min-w-0 divide-y">{item.bindings.map((b) => {
              const ext = extensions.find((e) => !e.removed && `extension.${e.kind}` === b.local.kind && e.id === b.local.id)
              const manifest = ext?.releases.find((r) => r.ref.releaseId === ext.currentRelease)?.manifest
              return <li key={b.resource_id} className="flex min-w-0 flex-wrap items-center gap-3 py-3">
                <div className="flex min-w-0 flex-1 flex-col items-start gap-2">
                  <span className="text-sm [overflow-wrap:anywhere]">{localizedPlatform(manifest?.name, i18n.language) || t(`market.kinds.${b.local.kind}`)}</span>
                  <span className="text-xs font-mono text-muted-foreground [overflow-wrap:anywhere]">{b.local.id}</span>
                  {(ext || b.upstream_removed || b.ownership === 'reference') && <div className="flex flex-wrap gap-1.5">
                    {ext && <Badge variant="secondary">{t(`market.kinds.${b.local.kind}`)}</Badge>}
                    {b.upstream_removed && <Badge variant="outline" className="h-auto whitespace-normal">{t('market.states.upstream_removed')}</Badge>}
                    {b.ownership === 'reference' && <Badge variant="outline" className="h-auto whitespace-normal">{t('market.actions.reference')}</Badge>}
                  </div>}
                </div>
                {ext && <div className="flex items-center gap-2"><InstalledExtensionToggle item={ext} onChanged={onChanged} disabled={pending} /><Button size="sm" variant="outline" onClick={() => openInstalledExtension(ext.kind, ext.id)}>{t('market.manageExtension')}</Button></div>}
              </li>
            })}</ul>
          </section>
          {usage && <section className="flex flex-col gap-3"><Separator /><h2 className="font-semibold">{t('market.contents.usage')}</h2><p className="whitespace-pre-wrap text-sm leading-7 text-muted-foreground [overflow-wrap:anywhere]">{usage}</p></section>}
        </div>
        <aside className="flex min-w-0 flex-col gap-4 rounded-xl border bg-muted/20 p-4 @4xl:sticky @4xl:top-6">
          <h2 className="flex items-center gap-2 text-sm font-semibold">{item.source.kind === 'file' ? <FileArchive className="size-4" /> : <Link2 className="size-4" />}{t('market.acquired.source')}</h2>
          <p className="text-sm text-muted-foreground [overflow-wrap:anywhere]">{item.source.url || item.source.filename}</p>
          {(item.source.ref || item.source.path) && <p className="text-xs text-muted-foreground [overflow-wrap:anywhere]">{[item.source.ref, item.source.path].filter(Boolean).join(' · ')}</p>}
          {item.source.commit && <p className="text-xs text-muted-foreground [overflow-wrap:anywhere]">{t('market.import.commit', { commit: item.source.commit.slice(0, 12) })}</p>}
          {canCheckUpdate && <><Separator /><FieldGroup><Field><FieldLabel htmlFor="market-installation-policy">{t('market.updatePolicy')}</FieldLabel><MarketSelect id="market-installation-policy" value={item.update_mode} disabled={pending} className="w-full min-w-0 [&_[data-slot=select-value]]:truncate" options={policyOpts} onChange={(mode) => void run('change-update-policy', async () => { await exchange(`/installations/${item.installation_id}/policy`, { update_mode: mode }); await onChanged() })} /></Field></FieldGroup></>}
          {compatibility && <><Separator /><h2 className="text-sm font-semibold">{t('market.contents.compatibility')}</h2><p className="whitespace-pre-wrap text-sm text-muted-foreground [overflow-wrap:anywhere]">{compatibility}</p></>}
        </aside>
      </div>
    </DetailShell>
  )
}

/** One acquisition workspace; installation ownership and extension runtime state stay in their domain stores. */
export function ResourceCenterView({ projectID, visible }: { projectID?: string; visible: boolean }) {
  const { t, i18n } = useTranslation()
  const client = useQueryClient()
  const local = useLocalAccess()
  const destination = useResourceNavigation((s) => s.destination)
  const section = destination.section
  const settings = useQuery({ ...settingsQueryOptions(GLOBAL_SETTINGS_TARGET), enabled: visible })
  const registryURL = settings.data?.effective.market?.registry_url
  const catalogKey = ['resource-market', registryURL]
  const catalog = useQuery({ queryKey: catalogKey, queryFn: () => getCatalog(), enabled: visible && settings.isSuccess, retry: false })
  const installed = useQuery({ queryKey: ['resources', 'installations'], queryFn: () => exchange<Installation[]>('/installations'), enabled: visible })
  const extensions = useQuery({ queryKey: ['platform', 'catalog'], queryFn: () => management<CatalogEntry[]>('/catalog'), enabled: visible && local })
  const installations = installed.data ?? []
  const books = useQuery({ queryKey: ['resources', 'books'], queryFn: getBooks, enabled: visible && installations.some((i) => !!i.project_id) })
  const updates = installations.filter(isUpdateAvailable)
  const selectedInstallation = section === 'acquired' || section === 'updates' ? installations.find((i) => i.installation_id === destination.installationID) : undefined
  const installationList = useRef<HTMLDivElement>(null), listHeading = useRef<HTMLHeadingElement>(null)
  const listReturn = useRef<{ section: 'acquired' | 'updates'; scrollTop: number; trigger?: HTMLButtonElement }>(undefined)
  useLayoutEffect(() => {
    if (selectedInstallation || !listReturn.current) return
    const saved = listReturn.current; listReturn.current = undefined
    if (saved.section !== section) return
    installationList.current?.scrollTo({ top: saved.scrollTop })
    ;(saved.trigger?.isConnected ? saved.trigger : listHeading.current)?.focus({ preventScroll: true })
  }, [selectedInstallation, section])

  const [sidebarVisible, setSidebarVisible] = useState(true), [category, setCategory] = useState<MarketCategory>('all'), [detail, setDetail] = useState<MarketEntry>()
  const [importing, setImporting] = useState<Omit<ImportDialogProps, 'onClose' | 'onInstalled'>>(), [exporting, setExporting] = useState<{ installation?: Installation }>(), [creationKind, setCreationKind] = useState<PackageKind>()
  const [checking, setChecking] = useState(false), [dirtyExtensions, setDirtyExtensions] = useState<ReadonlySet<string>>(() => new Set())
  const blockedReason = !local ? t('remoteAccess.localOnly') : dirtyExtensions.size ? t('market.unsavedExtensions') : undefined

  const updateDirty = useCallback((key: string, dirty: boolean) => setDirtyExtensions((prev) => { if (prev.has(key) === dirty) return prev; const next = new Set(prev); if (dirty) next.add(key); else next.delete(key); return next }), [])
  const refreshResources = useCallback(async () => {
    await Promise.all([client.invalidateQueries({ queryKey: ['resources', 'installations'] }), client.invalidateQueries({ queryKey: ['platform'], predicate: (q) => q.queryKey[1] !== 'settings' })])
  }, [client])

  useEffect(() => { if (visible) void refreshResources() }, [visible, refreshResources])
  useEffect(() => { setDetail(undefined) }, [destination, registryURL])
  useEffect(() => {
    if (!dirtyExtensions.size) return
    const prevent = (e: BeforeUnloadEvent) => { e.preventDefault(); e.returnValue = '' }
    window.addEventListener('beforeunload', prevent)
    return () => window.removeEventListener('beforeunload', prevent)
  }, [dirtyExtensions.size])

  const openImport = (props: Omit<ImportDialogProps, 'onClose' | 'onInstalled'>) => { if (blockedReason) { toast.info(blockedReason); return } setImporting(props) }
  const checkUpdate = async (inst: Installation) => {
    if (blockedReason) { toast.info(blockedReason); return }
    if (inst.source.kind === 'file') { setImporting({ installation: inst }); return }
    const preview = await exchange<Preview>(`/installations/${inst.installation_id}/check`, {})
    await refreshResources(); setImporting({ preview, installation: inst })
  }
  const checkAllUpdates = async () => {
    setChecking(true)
    try {
      const results = await Promise.allSettled(installations.filter((i) => i.tracking === 'tracked' && i.source.kind !== 'file').map(async (i) => discardPreview(await exchange<Preview>(`/installations/${i.installation_id}/check`, {}))))
      await refreshResources()
      const failures = results.filter((r) => r.status === 'rejected')
      if (failures.length) { console.error('[resources] checking installed sources failed', { failures }); toast.error(t('market.checkFailedCount', { count: failures.length })) }
    } finally { setChecking(false) }
  }
  const matching = detail ? installations.filter((i) => i.tracking === 'tracked' && i.package.id === detail.id && i.source.kind === detail.source.kind && i.source.url === detail.source.url && (i.source.ref || '') === (detail.source.ref || '') && (i.source.path || '') === (detail.source.path || '')) : []
  const entries = catalog.data?.entries ?? []
  const selectNav = (s: MarketSection, cat: MarketCategory = 'all') => { setCategory(cat); openResourceDestination({ section: s }); closeMobilePanes() }
  const navGroup = (label: string, items: Array<{ key: string; active: boolean; icon: typeof Compass; text: string; count: number; onClick: () => void }>) => (
    <SidebarGroup role="group" aria-label={label}><SidebarGroupLabel>{label}</SidebarGroupLabel><SidebarGroupContent><SidebarMenu>{items.map(({ key, active, icon: Icon, text, count, onClick }) => (
      <SidebarMenuItem key={key}><SidebarMenuButton isActive={active} aria-current={active ? 'page' : undefined} onClick={onClick}><Icon /><span>{text}</span></SidebarMenuButton><SidebarMenuBadge>{count}</SidebarMenuBadge></SidebarMenuItem>
    ))}</SidebarMenu></SidebarGroupContent></SidebarGroup>
  )
  const listedInstallations = section === 'updates' ? updates : installations

  return <div className="flex h-full min-h-0 flex-col" data-testid="resource-market">
    <FeaturePageShell icon={Package} title={t('market.title')} mobileHeader="toolbar"
      leadingContent={<SidebarVisibilityToggle visible={sidebarVisible} onToggle={() => setSidebarVisible((v) => !v)} />}
      actions={<>
        <Button size="sm" onClick={() => openImport({})} disabled={!!blockedReason}><Download data-icon="inline-start" />{t('market.import.title')}</Button>
        <Button size="sm" variant="outline" disabled={!local} onClick={() => setExporting({})}><Upload data-icon="inline-start" />{t('market.export.title')}</Button>
        <DropdownMenu>
          <DropdownMenuTrigger asChild><Button variant="ghost" size="icon-sm" disabled={!local} aria-label={t('market.development')}><MoreHorizontal /></Button></DropdownMenuTrigger>
          <DropdownMenuContent align="end"><DropdownMenuGroup>
            <DropdownMenuItem onSelect={() => setCreationKind('plugin')}><Puzzle />{t('platform.create.plugin')}</DropdownMenuItem>
            <DropdownMenuItem onSelect={() => setCreationKind('game')}><Gamepad2 />{t('platform.create.game')}</DropdownMenuItem>
          </DropdownMenuGroup></DropdownMenuContent>
        </DropdownMenu>
      </>}
    >
      {blockedReason && <div role="status" className="flex flex-wrap items-center gap-2 border-b px-4 py-2 text-sm"><span>{blockedReason}</span>{local && <Button size="sm" variant="link" onClick={() => openResourceDestination({ section: 'extensions', extensionKey: [...dirtyExtensions][0] })}>{t('market.reviewSettings')}</Button>}</div>}
      <ResourceWorkspace title={t('market.title')} className="flex-1" mainClassName="min-h-0 min-w-0"
        left={{ id: 'market-navigation', title: t('market.navigation'), side: 'left', icon: <Package />, desktopVisible: sidebarVisible, desktopClassName: 'min-h-0 border-r', mobileClassName: 'w-[min(90vw,320px)]', content: (
          <EmbeddedSidebar className="nova-sidebar"><nav aria-label={t('market.navigation')} className="flex h-full min-h-0 flex-col">
            <SidebarContent>
              {navGroup(t('market.discovery.title'), [
                { key: 'all', active: section === 'discover' && category === 'all', icon: Compass, text: t('market.allResources'), count: entries.length, onClick: () => selectNav('discover') },
                ...CATEGORIES.map(({ id, icon }) => ({ key: id, active: section === 'discover' && category === id, icon, text: t(`market.category.${id}`), count: entries.filter((e) => matchesCategory(e, id)).length, onClick: () => selectNav('discover', id) })),
              ])}
              <SidebarSeparator />
              {navGroup(t('market.installed'), [
                { key: 'acquired', active: section === 'acquired', icon: Library, text: t('market.acquired'), count: installations.length, onClick: () => selectNav('acquired') },
                { key: 'extensions', active: section === 'extensions', icon: Puzzle, text: t('market.extensions'), count: extensions.data?.filter((i) => !i.removed).length ?? 0, onClick: () => selectNav('extensions') },
                { key: 'updates', active: section === 'updates', icon: RefreshCw, text: t('market.updates'), count: updates.length, onClick: () => selectNav('updates') },
              ])}
            </SidebarContent>
            {!!settings.data && registryURL === settings.data.default.market?.registry_url && <><SidebarSeparator /><SidebarFooter><SidebarMenu><SidebarMenuItem><SidebarMenuButton asChild><a href={submissionURL} target="_blank" rel="noreferrer"><Package /><span>{t('market.submit')}</span><ArrowUpRight className="ml-auto" /></a></SidebarMenuButton></SidebarMenuItem></SidebarMenu></SidebarFooter></>}
          </nav></EmbeddedSidebar>
        ) }}
        leftResize={{ layoutKey: 'nova-market-navigation-layout', label: t('layout.resize.sidebar'), defaultSize: '216px', minSize: '184px', maxSize: '30%' }}
      >
        <div hidden={section !== 'discover' || !!detail} className="h-full overflow-auto">
          <ResourceDiscovery registryURL={registryURL} key={registryURL} category={category} setCategory={setCategory} catalog={catalog.data} loading={catalog.isFetching} error={catalog.error ? 'market.errors.catalogUnavailable' : undefined} installations={installations} onOpen={setDetail}
            onRefresh={() => { void client.fetchQuery({ queryKey: catalogKey, queryFn: () => getCatalog(local), staleTime: 0 }).catch((e) => console.error('[resources] catalog refresh failed', e)) }} />
        </div>
        {section === 'discover' && detail && <MarketEntryDetail detail={detail} acquired={matching.length} onBack={() => setDetail(undefined)} onImport={(source, initialInput) => openImport({ source, initialInput })} onManage={() => openResourceDestination({ section: 'acquired', installationID: matching[0]?.installation_id })} updates={<MarketInstallationUpdates installations={matching} projectID={projectID} onImport={openImport} onChanged={refreshResources} blockedReason={blockedReason} />} />}
        {(section === 'acquired' || section === 'updates') && <div ref={installationList} hidden={!!selectedInstallation} className="h-full overflow-auto" data-testid="market-installation-list">
          <div className="mx-auto flex max-w-[1600px] flex-col gap-4 p-4 lg:p-5">
            <div className="flex flex-wrap items-center gap-2">
              <h1 ref={listHeading} tabIndex={-1} className="text-base font-semibold outline-none">{t(`market.${section}`)}</h1>
              <Badge variant="secondary">{t('market.results', { count: listedInstallations.length })}</Badge>
              <Button variant="outline" size="sm" className="ml-auto" disabled={checking || installed.isPending || !!blockedReason} onClick={() => void checkAllUpdates()}><RefreshCw className={checking ? 'animate-spin' : ''} data-icon="inline-start" />{t('market.checkUpdates')}</Button>
            </div>
            {installed.error && <p role="alert" className="text-sm text-destructive">{t('market.errors.operationFailed')}</p>}
            {installed.isPending ? <p role="status">{t('common.loading')}</p> : !listedInstallations.length ? (
              <Empty><EmptyHeader><EmptyMedia variant="icon">{section === 'updates' ? <RefreshCw /> : <Download />}</EmptyMedia><EmptyTitle>{t(section === 'updates' ? 'market.updatesEmpty' : 'market.acquiredEmpty')}</EmptyTitle><EmptyDescription>{t(section === 'updates' ? 'market.updatesHelp' : 'market.acquiredHelp')}</EmptyDescription></EmptyHeader>{section !== 'updates' && <Button onClick={() => openResourceDestination({ section: 'discover' })}>{t('market.discover')}</Button>}</Empty>
            ) : <div className="grid min-w-0 auto-rows-fr grid-cols-[repeat(auto-fill,minmax(min(100%,18rem),1fr))] gap-3">
              {listedInstallations.map((item) => {
                const { name, description } = packageText(item.package, i18n.language), kinds = [...new Set(item.bindings.map((b) => b.local.kind))]
                const targetName = installationTargetName(item, books.data, t('market.import.global')), updatable = isUpdateAvailable(item)
                const state = item.tracking === 'detached' ? 'detached' : item.remote_state === 'check_failed' || item.remote_state === 'identity_changed' ? item.remote_state : item.local_state || 'unchanged'
                return <Card key={item.installation_id} size="sm" data-testid="market-installation-card" className={CARD_INTERACTIVE_CLS}>
                  <CardHeader className="min-w-0 gap-2">
                    <CardTitle className="flex min-w-0 items-start gap-2"><Package className="mt-0.5 size-4 shrink-0 text-muted-foreground" /><button title={name} className="min-w-0 flex-1 text-left after:absolute after:inset-0 focus:outline-none" onClick={(e) => { listReturn.current = { section, trigger: e.currentTarget, scrollTop: installationList.current?.scrollTop ?? 0 }; openResourceDestination({ section, installationID: item.installation_id }) }}><span className="line-clamp-2 min-h-10 [overflow-wrap:anywhere]">{name}</span></button></CardTitle>
                    <CardDescription className="line-clamp-2 h-10 [overflow-wrap:anywhere]">{description || kinds.map((k) => t(`market.kinds.${k}`)).join(' · ')}</CardDescription>
                  </CardHeader>
                  <CardContent className="flex min-w-0 flex-col items-start gap-2">
                    <Badge variant={updatable ? 'default' : 'secondary'} className="max-w-full">{updatable && <RefreshCw data-icon="inline-start" />}<span className="truncate">{t(updatable ? 'market.updateAvailable' : `market.states.${state}`)}</span></Badge>
                    <div className="flex h-5 min-w-0 max-w-full items-center gap-1.5">{kinds.length > 0 && <Badge variant="outline" className="min-w-0"><span className="truncate">{t(`market.kinds.${kinds[0]}`)}</span></Badge>}{kinds.length > 1 && <Badge variant="outline" className="shrink-0">+{kinds.length - 1}</Badge>}</div>
                  </CardContent>
                  <CardFooter className="mt-auto min-w-0 gap-2 px-3 py-2 text-xs text-muted-foreground"><span className="min-w-0 flex-1 truncate" title={targetName}>{targetName}</span><span className="shrink-0">{t('market.acquired.resourceCount', { count: item.bindings.length })}</span>{item.package.version && <span className="max-w-24 truncate" title={item.package.version}>v{item.package.version}</span>}</CardFooter>
                </Card>
              })}
            </div>}
          </div>
        </div>}
        {(section === 'acquired' || section === 'updates') && selectedInstallation && <InstalledPackageDetail key={selectedInstallation.installation_id} installation={selectedInstallation} extensions={extensions.data ?? []} blockedReason={blockedReason} onBack={() => { listReturn.current ??= { section, scrollTop: 0 }; openResourceDestination({ section }) }} onChanged={refreshResources} onCheckUpdate={checkUpdate} onImport={openImport} onExport={setExporting} />}
        <div hidden={section !== 'extensions'} className="h-full overflow-auto">
          {local && <InstalledExtensions visible={visible && section === 'extensions'} catalog={extensions.data} error={extensions.error} installations={installations} dirtyEntries={dirtyExtensions} onDirtyChange={updateDirty} onRefresh={refreshResources} onUpdate={checkUpdate} blockedReason={blockedReason} />}
        </div>
      </ResourceWorkspace>
    </FeaturePageShell>
    {importing && <ImportDialog {...importing} installedExtensions={extensions.data ?? []} onClose={() => setImporting(undefined)} onInstalled={async (inst) => {
      await refreshResources()
      const b = inst.bindings.length === 1 ? inst.bindings[0] : undefined
      if (importing.installation?.installation_id === inst.installation_id && (section === 'acquired' || section === 'updates')) openResourceDestination({ section, installationID: inst.installation_id })
      else if (b?.local.kind === 'extension.plugin' || b?.local.kind === 'extension.game') openInstalledExtension(b.local.kind === 'extension.game' ? 'game' : 'plugin', b.local.id)
      else openResourceDestination({ section: 'acquired', installationID: inst.installation_id })
    }} />}
    {exporting && <ExportDialog {...exporting} projectID={exporting.installation?.project_id ?? projectID} onClose={() => setExporting(undefined)} />}
    {creationKind && <CreateProjectDirectoryDialog extension initialKind={creationKind} open onOpenChange={(open) => { if (!open) setCreationKind(undefined) }} />}
  </div>
}
