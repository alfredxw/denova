import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { BookPlus, Bot, ChevronRight, Clock3, Download, Edit3, Folder, FolderOpen, FolderPlus, Loader2, LoaderCircle, MessageCircle, MoreHorizontal, PanelLeftClose, PanelLeftOpen, Search, Trash2 } from 'lucide-react'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { HighlightedText } from '@/components/common/HighlightedText'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { BookFormDialog } from '@/components/Home/BookFormDialog'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import type { ImagePreset } from '@/features/interactive/types'
import { formatDateTime } from '@/i18n'
import type { BookRecord } from '@/lib/api'
import { toast } from '@/lib/toast'
import { exportAgentChatMarkdown, getAgentChatHistory, type AgentChatHistoryItem, type AgentChatProject } from './api'
import { CreateProjectDirectoryDialog } from './CreateProjectDirectoryDialog'

const EMPTY_PAGE = { items: [] as AgentChatHistoryItem[], total: 0, hasMore: false }
const historyKey = (i: AgentChatHistoryItem) => `${i.project_id}\u0000${i.session.id}`

/** Separates the Project entry decision from the existing, full-featured Book creation flow. */
export function AgentChatAddProjectDialog({ open, novaDir, imagePresets, defaultImagePresetId, onOpenChange, onOpenDirectory, onBeforeCreateBook, onBookCreated, onBooksChange }: {
  open: boolean; novaDir: string; imagePresets: ImagePreset[]; defaultImagePresetId: string
  onOpenChange: (open: boolean) => void; onOpenDirectory: () => void | Promise<void>
  onBeforeCreateBook?: () => Promise<boolean>; onBookCreated?: (ws: string, projectId: string) => void | Promise<void>; onBooksChange: () => void | Promise<void>
}) {
  const { t } = useTranslation()
  const [step, setStep] = useState<'choose' | 'book' | 'directory'>('choose')
  const [preparing, setPreparing] = useState(false)
  const [covers, setCovers] = useState<Record<string, string>>({})
  const presetOptions = useMemo(() => {
    const valid = imagePresets.filter((p) => !p.invalid)
    return valid.length ? valid : [{ id: defaultImagePresetId || 'game-cg', name: t('home.coverDefaultPreset') } as ImagePreset]
  }, [defaultImagePresetId, imagePresets, t])
  useEffect(() => { if (!open) { setStep('choose'); setPreparing(false) } }, [open])

  const startBook = async () => {
    if (preparing) return
    setPreparing(true)
    try { if (!onBeforeCreateBook || (await onBeforeCreateBook())) setStep('book') }
    catch (error) { console.error('[AgentChatAddProjectDialog] preparing Book creation failed', { error }) }
    finally { setPreparing(false) }
  }

  const choices = [
    { Icon: FolderPlus, title: t('platform.createDirectory'), desc: t('platform.createDirectoryChoice'), onClick: () => setStep('directory') },
    { Icon: FolderOpen, title: t('agentChat.project.openDirectory'), desc: t('agentChat.project.openDirectoryDescription'), onClick: () => { onOpenChange(false); void onOpenDirectory() } },
    { Icon: BookPlus, title: t('agentChat.project.createBook'), desc: t('agentChat.project.createBookDescription'), pending: preparing, onClick: () => { void startBook() } },
  ]

  return (
    <>
      <Dialog open={open && step === 'choose'} onOpenChange={onOpenChange}>
        <DialogContent className="nova-panel w-[min(440px,calc(100vw-2rem))] gap-0 overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] p-0 text-[var(--nova-text)] shadow-[var(--nova-shadow)] sm:max-w-[440px]">
          <DialogHeader className="border-b border-[var(--nova-border)] px-4 py-3.5 text-left">
            <DialogTitle className="text-sm font-semibold">{t('agentChat.project.add')}</DialogTitle>
            <DialogDescription className="text-xs leading-5 text-[var(--nova-text-faint)]">{t('agentChat.project.addDescription')}</DialogDescription>
          </DialogHeader>
          <div className="grid gap-2 p-3">
            {choices.map(({ Icon, title, desc, pending, onClick }) => (
              <button key={title} type="button" disabled={preparing} onClick={onClick}
                className="group flex min-w-0 items-center gap-3 rounded-[var(--nova-radius)] border border-transparent bg-[var(--nova-surface-2)] px-3 py-3 text-left transition-colors hover:border-[var(--nova-border)] hover:bg-[var(--nova-hover)] focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-[var(--nova-field-focus-border)] disabled:pointer-events-none disabled:opacity-60">
                <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-[var(--nova-radius)] bg-[var(--nova-surface-3)] text-[var(--nova-text-muted)]">{pending ? <Loader2 className="h-4 w-4 animate-spin" /> : <Icon className="h-4 w-4" />}</span>
                <span className="min-w-0 flex-1"><span className="block text-sm font-medium text-[var(--nova-text)]">{title}</span><span className="mt-0.5 block text-xs leading-5 text-[var(--nova-text-faint)]">{desc}</span></span>
                <ChevronRight className="h-4 w-4 shrink-0 text-[var(--nova-text-faint)] transition-transform group-hover:translate-x-0.5 group-hover:text-[var(--nova-text-muted)]" />
              </button>
            ))}
          </div>
        </DialogContent>
      </Dialog>
      <CreateProjectDirectoryDialog open={open && step === 'directory'} onOpenChange={onOpenChange} />
      <BookFormDialog open={open && step === 'book'} mode="create" book={null} novaDir={novaDir} imagePresetOptions={presetOptions} defaultImagePresetId={defaultImagePresetId}
        onOpenChange={onOpenChange} onBooksChange={onBooksChange} coverVersion={(b: Pick<BookRecord, 'path' | 'cover_updated_at'>) => covers[b.path] || b.cover_updated_at || ''}
        onCreated={(res) => onBookCreated?.(res.workspace, res.project_id)} onCoverUpdated={(path, v) => setCovers((c) => ({ ...c, [path]: v }))} />
    </>
  )
}

/** Bounded, searchable durable history kept separate from the live activity navigator. */
export function AgentChatSessionHistoryDialog({ open, projects, currentProjectId, initialProjectId, onOpenChange, onOpenSession, onRenameSession, onDeleteSession }: {
  open: boolean; projects: readonly AgentChatProject[]; currentProjectId: string; initialProjectId?: string
  onOpenChange: (open: boolean) => void; onOpenSession: (item: AgentChatHistoryItem) => void
  onRenameSession: (item: AgentChatHistoryItem, title: string) => void | Promise<void>; onDeleteSession: (item: AgentChatHistoryItem) => void | Promise<void>
}) {
  const { t } = useTranslation()
  const [query, setQuery] = useState(''); const [debouncedQuery, setDebouncedQuery] = useState('')
  const [selectedProjectId, setSelectedProjectId] = useState(initialProjectId || currentProjectId)
  const [collapsed, setCollapsed] = useState(false); const [page, setPage] = useState(EMPTY_PAGE)
  const [busy, setBusy] = useState({ loading: false, loadingMore: false, exporting: false })
  const [error, setError] = useState(''); const [reloadVersion, setReloadVersion] = useState(0)
  const [editing, setEditing] = useState<{ item: AgentChatHistoryItem; draft: string } | null>(null)
  const [pendingDelete, setPendingDelete] = useState<AgentChatHistoryItem | null>(null)
  const refs = useRef({ seq: 0, wasOpen: false, editing: null as AgentChatHistoryItem | null, renaming: false })

  const ordered = useMemo(() => { const list = [...projects]; const idx = list.findIndex((p) => p.id === currentProjectId); if (idx > 0) list.unshift(...list.splice(idx, 1)); return list }, [currentProjectId, projects])
  const selectedProject = ordered.find((p) => p.id === selectedProjectId) ?? null

  useEffect(() => {
    const opening = open && !refs.current.wasOpen; refs.current.wasOpen = open
    if (!open) { refs.current.editing = null; refs.current.renaming = false; setEditing(null); setPendingDelete(null); return }
    if (!opening && projects.some((p) => p.id === selectedProjectId)) return
    setSelectedProjectId((projects.find((p) => p.id === initialProjectId) ?? projects.find((p) => p.id === currentProjectId) ?? projects[0])?.id ?? '')
  }, [currentProjectId, initialProjectId, open, projects, selectedProjectId])

  useEffect(() => { if (!open) return; const id = window.setTimeout(() => setDebouncedQuery(query), 100); return () => window.clearTimeout(id) }, [open, query])

  const fetchPage = async (offset: number, signal?: AbortSignal) => {
    const seq = ++refs.current.seq; const append = offset > 0
    setBusy((b) => ({ ...b, loading: !append, loadingMore: append })); setError('')
    if (!append) setPage(EMPTY_PAGE)
    try {
      const res = await getAgentChatHistory({ query: debouncedQuery, projectId: selectedProjectId, offset: append ? offset : undefined, limit: 80, signal })
      if (refs.current.seq === seq) setPage((cur) => ({ items: append ? [...cur.items, ...res.items] : res.items, total: res.total, hasMore: res.has_more }))
    } catch (err) {
      if (signal?.aborted || refs.current.seq !== seq) return
      console.error('[AgentChatSessionHistoryDialog] loading history failed', { offset, queryLength: debouncedQuery.length, error: err })
      if (!append) setPage(EMPTY_PAGE); setError(err instanceof Error ? err.message : String(err))
    } finally { if (refs.current.seq === seq) setBusy((b) => ({ ...b, loading: false, loadingMore: false })) }
  }

  useEffect(() => {
    if (!open || !selectedProjectId) { setPage(EMPTY_PAGE); setBusy((b) => ({ ...b, loading: false })); return }
    const ctrl = new AbortController(); void fetchPage(0, ctrl.signal); return () => ctrl.abort()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [debouncedQuery, open, reloadVersion, selectedProjectId])

  const cancelRename = () => { refs.current.editing = null; setEditing(null) }
  const submitRename = async () => {
    const item = refs.current.editing; const title = editing?.draft.trim() ?? ''
    if (!item || refs.current.renaming) return
    if (!title || title === item.session.title) { cancelRename(); return }
    refs.current.renaming = true; setError('')
    try { await onRenameSession(item, title); cancelRename(); setReloadVersion((v) => v + 1) }
    catch (err) { setError(err instanceof Error ? err.message : String(err)) } finally { refs.current.renaming = false }
  }
  const exportSession = async (item: AgentChatHistoryItem) => {
    if (busy.exporting) return
    setBusy((b) => ({ ...b, exporting: true }))
    try { await exportAgentChatMarkdown(item.project_id, item.session.id) }
    catch (err) { console.error('[AgentChatSessionHistoryDialog] exporting failed', { projectId: item.project_id, sessionId: item.session.id, error: err }); toast.error(t('agentChat.history.exportFailed'), { description: err instanceof Error ? err.message : String(err) }) }
    finally { setBusy((b) => ({ ...b, exporting: false })) }
  }
  const selectProject = (id: string) => { if (id !== selectedProjectId) { cancelRename(); setSelectedProjectId(id) } }

  return (
    <>
      <Dialog open={open} onOpenChange={onOpenChange}>
        <DialogContent className="nova-panel flex h-[min(72dvh,620px)] w-[min(780px,calc(100vw-2rem))] max-w-[min(780px,calc(100vw-2rem))] flex-col gap-0 overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] p-0 text-[var(--nova-text)] shadow-[var(--nova-shadow)]">
          <DialogHeader className="shrink-0 gap-1 border-b border-[var(--nova-border)] px-4 py-3 pr-12 text-left">
            <DialogTitle className="flex items-center gap-2 text-sm"><Clock3 className="size-4 text-[var(--nova-text-muted)]" />{t('agentChat.history.title')}</DialogTitle>
            <DialogDescription className="text-[11px] text-[var(--nova-text-faint)]">{t('agentChat.history.description')}</DialogDescription>
          </DialogHeader>
          <div className="flex min-h-0 flex-1">
            {!collapsed ? (
              <aside className="hidden w-44 shrink-0 flex-col border-r border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)] sm:flex">
                <div className="flex h-10 shrink-0 items-center border-b border-[var(--nova-border-soft)] px-2">
                  <span className="min-w-0 flex-1 truncate text-[10px] font-medium text-[var(--nova-text-muted)]">{t('agentChat.history.projects')}</span>
                  <Button type="button" variant="ghost" size="icon-xs" className="shrink-0" onClick={() => setCollapsed(true)} aria-label={t('agentChat.history.hideProjects')}><PanelLeftClose /></Button>
                </div>
                <nav aria-label={t('agentChat.history.projects')} className="min-h-0 flex-1 space-y-0.5 overflow-y-auto p-1.5">
                  {ordered.map((p) => {
                    const selected = p.id === selectedProjectId; const name = p.name || p.path; const Icon = p.type === 'general' || p.type === 'agents' ? Bot : Folder
                    return (
                      <button key={p.id} type="button" onClick={() => selectProject(p.id)} aria-current={selected ? 'true' : undefined} aria-label={t('agentChat.history.projectSessionCount', { name, count: p.total })}
                        className={`relative flex w-full min-w-0 items-center gap-1.5 rounded-[var(--nova-radius)] px-2 py-1.5 text-left outline-none transition-colors focus-visible:ring-1 focus-visible:ring-[var(--nova-accent)] ${selected ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'}`}>
                        <span aria-hidden="true" className={`absolute bottom-1.5 left-0 top-1.5 w-0.5 rounded-full ${selected ? 'bg-[var(--nova-text)]' : 'bg-transparent'}`} />
                        <Icon aria-hidden="true" className="size-3.5 shrink-0 text-[var(--nova-text-faint)]" />
                        <span className="min-w-0 flex-1 truncate text-[11px]">{name}</span>
                        {p.id === currentProjectId ? <span aria-label={t('agentChat.history.currentProject')} className="size-1.5 shrink-0 rounded-full bg-[var(--nova-text-muted)]" /> : null}
                        <span className="shrink-0 text-[9px] tabular-nums text-[var(--nova-text-faint)]">{p.total}</span>
                      </button>
                    )
                  })}
                </nav>
              </aside>
            ) : null}

            <section className="flex min-w-0 flex-1 flex-col">
              <div className="flex shrink-0 items-center gap-2 border-b border-[var(--nova-border-soft)] p-2">
                <div className="hidden min-w-0 flex-1 items-center gap-1.5 sm:flex">
                  {collapsed ? <Button type="button" variant="ghost" size="icon-xs" className="shrink-0" onClick={() => setCollapsed(false)} aria-label={t('agentChat.history.showProjects')}><PanelLeftOpen /></Button> : null}
                  <Folder aria-hidden="true" className="size-3.5 shrink-0 text-[var(--nova-text-muted)]" />
                  <span className="truncate text-xs font-medium text-[var(--nova-text)]">{selectedProject?.name || selectedProject?.path || t('agentChat.history.selectProject')}</span>
                  {selectedProject?.id === currentProjectId ? <span className="shrink-0 rounded-full bg-[var(--nova-active)] px-1.5 py-0.5 text-[9px] text-[var(--nova-text-muted)]">{t('agentChat.history.currentProject')}</span> : null}
                </div>
                <div className="min-w-0 flex-1 sm:hidden">
                  <Select value={selectedProjectId} onValueChange={selectProject} disabled={!ordered.length}>
                    <SelectTrigger size="sm" className="h-8 w-full bg-[var(--nova-surface-2)] text-xs" aria-label={t('agentChat.history.selectProject')}><SelectValue placeholder={t('agentChat.history.selectProject')} /></SelectTrigger>
                    <SelectContent>{ordered.map((p) => <SelectItem key={p.id} value={p.id}>{p.name || p.path} · {p.total}</SelectItem>)}</SelectContent>
                  </Select>
                </div>
                <div className="relative min-w-0 flex-[1.35] sm:max-w-72">
                  <Search className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-[var(--nova-text-faint)]" />
                  <Input autoFocus value={query} onChange={(e) => setQuery(e.target.value)} maxLength={200} placeholder={t('agentChat.history.searchPlaceholder')} aria-label={t('agentChat.history.searchLabel')} className="h-8 border-[var(--nova-border)] bg-[var(--nova-surface-2)] pl-8 text-xs" />
                </div>
              </div>

              <div className="min-h-0 flex-1 overflow-y-auto p-1.5">
                {error ? <InlineErrorNotice className="mb-2" title={t('agentChat.history.loadFailed')} message={error} /> : null}
                {busy.loading ? <div role="status" className="flex h-28 items-center justify-center gap-2 text-xs text-[var(--nova-text-faint)]"><LoaderCircle className="size-4 animate-spin" />{t('router.loading')}</div>
                  : !selectedProject || !page.items.length ? <div className="flex h-28 flex-col items-center justify-center gap-2 px-6 text-center text-xs text-[var(--nova-text-faint)]">{!selectedProject ? <><Folder className="size-5" />{t('agentChat.history.noProjects')}</> : <><MessageCircle className="size-5" />{t(query.trim() ? 'agentChat.history.noResults' : 'agentChat.history.emptyProject')}</>}</div>
                  : (
                    <div className="space-y-0.5">
                      {page.items.map((item) => {
                        const key = historyKey(item); const title = item.session.title || t('chat.untitledSession'); const ts = item.session.updated_at || item.session.created_at
                        if (editing && historyKey(editing.item) === key) {
                          return (
                            <div key={key} className="flex items-center gap-2 rounded-[var(--nova-radius)] bg-[var(--nova-active)] px-2 py-1">
                              <MessageCircle className="size-3.5 shrink-0 text-[var(--nova-text-faint)]" />
                              <Input autoFocus value={editing.draft} onChange={(e) => setEditing({ item, draft: e.target.value })} onBlur={() => { void submitRename() }} aria-label={t('chat.sessionTitle')} className="h-7 min-w-0 flex-1 text-xs"
                                onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); void submitRename() } if (e.key === 'Escape') { e.preventDefault(); cancelRename() } }} />
                            </div>
                          )
                        }
                        return (
                          <div key={key} className="group flex min-w-0 items-center gap-0.5 rounded-[var(--nova-radius)] pr-0.5 hover:bg-[var(--nova-hover)]">
                            <button type="button" onClick={() => { onOpenSession(item); onOpenChange(false) }} aria-label={t('agentChat.history.openSession', { title })}
                              className="flex min-h-8 min-w-0 flex-1 flex-col gap-1 rounded-[var(--nova-radius)] px-2 py-1.5 text-left outline-none focus-visible:ring-1 focus-visible:ring-[var(--nova-accent)]">
                              <span className="flex w-full min-w-0 items-center gap-2">
                                <MessageCircle className={`size-3.5 shrink-0 ${item.session.running ? 'text-[var(--nova-success)]' : 'text-[var(--nova-text-faint)]'}`} />
                                <span className="min-w-0 flex-1 truncate text-xs text-[var(--nova-text)]">{title}</span>
                                {item.session.running ? <span className="inline-flex shrink-0 items-center gap-1 text-[9px] text-[var(--nova-success)]"><span aria-hidden="true" className="size-1.5 animate-pulse rounded-full bg-current" />{t('agentChat.sidebar.status.running')}</span> : null}
                                <time dateTime={ts} className="shrink-0 text-[10px] tabular-nums text-[var(--nova-text-faint)]">{formatDateTime(ts)}</time>
                                <span className="hidden shrink-0 text-[10px] tabular-nums text-[var(--nova-text-faint)] sm:inline">{t('agentChat.history.messageCount', { count: item.session.message_count })}</span>
                              </span>
                              {item.excerpt ? <span className="w-full truncate pl-5.5 text-xs text-[var(--nova-text-muted)]"><HighlightedText text={item.excerpt} query={debouncedQuery} /></span> : null}
                            </button>
                            <DropdownMenu>
                              <DropdownMenuTrigger asChild><Button type="button" variant="ghost" size="icon-xs" className="shrink-0 transition-opacity group-hover:opacity-100 data-[state=open]:opacity-100 focus-visible:opacity-100 sm:opacity-0" aria-label={t('agentChat.sidebar.sessionActions', { title })}><MoreHorizontal /></Button></DropdownMenuTrigger>
                              <DropdownMenuContent align="end" className="min-w-36">
                                <DropdownMenuGroup>
                                  <DropdownMenuItem onSelect={() => { setError(''); refs.current.editing = item; setEditing({ item, draft: item.session.title || '' }) }}><Edit3 />{t('common.rename')}</DropdownMenuItem>
                                  <DropdownMenuItem disabled={busy.exporting} onSelect={() => { void exportSession(item) }}>{busy.exporting ? <LoaderCircle className="animate-spin" /> : <Download />}{t(busy.exporting ? 'agentChat.history.exporting' : 'agentChat.history.exportMarkdown')}</DropdownMenuItem>
                                  <DropdownMenuSeparator />
                                  <DropdownMenuItem variant="destructive" disabled={item.session.running} onSelect={() => setPendingDelete(item)}><Trash2 />{t('common.delete')}</DropdownMenuItem>
                                </DropdownMenuGroup>
                              </DropdownMenuContent>
                            </DropdownMenu>
                          </div>
                        )
                      })}
                      {page.hasMore ? <div className="flex justify-center py-2"><Button type="button" variant="ghost" size="xs" disabled={busy.loadingMore} onClick={() => { if (!busy.loadingMore && page.hasMore) void fetchPage(page.items.length) }}>{busy.loadingMore ? <LoaderCircle className="animate-spin" /> : null}{t('agentChat.history.loadMore')}</Button></div> : null}
                    </div>
                  )}
              </div>
              <div className="flex h-8 shrink-0 items-center border-t border-[var(--nova-border-soft)] px-3 text-[10px] text-[var(--nova-text-faint)]">{selectedProject ? t('agentChat.history.count', { shown: page.items.length, total: page.total }) : null}</div>
            </section>
          </div>
        </DialogContent>
      </Dialog>
      <ConfirmDialog open={Boolean(pendingDelete)} onOpenChange={(v) => { if (!v) setPendingDelete(null) }} title={t('agentChat.sidebar.deleteTitle')} tone="danger" confirmLabel={t('common.delete')}
        description={t('agentChat.sidebar.deleteDescription', { title: pendingDelete?.session.title || t('chat.untitledSession') })}
        onConfirm={async () => { if (!pendingDelete) return; await onDeleteSession(pendingDelete); setPendingDelete(null); setReloadVersion((v) => v + 1) }} />
    </>
  )
}

export function RenameDialog({ open, initialValue, title, description, label, requiredMessage, inputId, confirmLabel, onOpenChange, onRename }: {
  open: boolean; initialValue: string; title: string; description: string; label?: string; requiredMessage?: string; inputId?: string; confirmLabel?: string
  onOpenChange: (open: boolean) => void; onRename: (name: string) => void | Promise<void>
}) {
  const { t } = useTranslation()
  const [name, setName] = useState(''); const [submitting, setSubmitting] = useState(false); const [error, setError] = useState('')
  useEffect(() => { if (open) { setName(initialValue); setSubmitting(false); setError('') } }, [initialValue, open])
  const submit = async (event: FormEvent) => {
    event.preventDefault()
    if (!open || submitting) return
    const next = name.trim()
    if (requiredMessage && !next) { setError(requiredMessage); return }
    setSubmitting(true); setError('')
    try { await onRename(requiredMessage ? next : name); onOpenChange(false) }
    catch (err) { setError(err instanceof Error ? err.message : String(err)) } finally { setSubmitting(false) }
  }
  return (
    <Dialog open={open} onOpenChange={(next) => { if (!submitting) onOpenChange(next) }}>
      <DialogContent className="border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text)] sm:max-w-md">
        <form onSubmit={(e) => { void submit(e) }}>
          <DialogHeader><DialogTitle>{title}</DialogTitle><DialogDescription className="text-[var(--nova-text-muted)]">{description}</DialogDescription></DialogHeader>
          <div className="grid gap-2 py-4">
            {label ? <Label htmlFor={inputId}>{label}</Label> : null}
            <Input id={inputId} autoFocus value={name} aria-label={label ? undefined : title} onChange={(e) => setName(e.target.value)} spellCheck={false} />
            {error ? <p role="alert" className="text-xs text-[var(--nova-danger)]">{error}</p> : null}
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" disabled={submitting} onClick={() => onOpenChange(false)}>{t('common.cancel')}</Button>
            <Button type="submit" disabled={submitting}>{confirmLabel ?? t('common.save')}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
