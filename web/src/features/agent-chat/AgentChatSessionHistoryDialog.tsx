import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Bot, Clock3, Download, Edit3, Folder, LoaderCircle, MessageCircle, MoreHorizontal, PanelLeftClose, PanelLeftOpen, Search, Trash2 } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { HighlightedText } from '@/components/common/HighlightedText'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { formatDateTime } from '@/i18n'
import { toast } from '@/lib/toast'
import { exportAgentChatMarkdown, getAgentChatHistory, type AgentChatHistoryItem, type AgentChatProject } from './api'

const HISTORY_PAGE_SIZE = 80
const HISTORY_SEARCH_DELAY_MS = 100
const HISTORY_SEARCH_MAX_LENGTH = 200
const historyItemKey = (item: AgentChatHistoryItem) => `${item.project_id}\u0000${item.session.id}`

interface AgentChatSessionHistoryDialogProps {
  open: boolean
  projects: readonly AgentChatProject[]
  currentProjectId: string
  initialProjectId?: string
  onOpenChange: (open: boolean) => void
  onOpenSession: (item: AgentChatHistoryItem) => void
  onRenameSession: (item: AgentChatHistoryItem, title: string) => void | Promise<void>
  onDeleteSession: (item: AgentChatHistoryItem) => void | Promise<void>
}

/** Bounded, searchable durable history kept separate from the live activity navigator. */
export function AgentChatSessionHistoryDialog({
  open, projects, currentProjectId, initialProjectId, onOpenChange, onOpenSession, onRenameSession, onDeleteSession,
}: AgentChatSessionHistoryDialogProps) {
  const { t } = useTranslation()
  const [query, setQuery] = useState('')
  const [debouncedQuery, setDebouncedQuery] = useState('')
  const [selectedProjectId, setSelectedProjectId] = useState(initialProjectId || currentProjectId)
  const [projectsCollapsed, setProjectsCollapsed] = useState(false)
  const [items, setItems] = useState<AgentChatHistoryItem[]>([])
  const [total, setTotal] = useState(0)
  const [hasMore, setHasMore] = useState(false)
  const [loading, setLoading] = useState(false)
  const [loadingMore, setLoadingMore] = useState(false)
  const [exporting, setExporting] = useState(false)
  const [error, setError] = useState('')
  const [reloadVersion, setReloadVersion] = useState(0)
  const [editing, setEditing] = useState<AgentChatHistoryItem | null>(null)
  const [draftTitle, setDraftTitle] = useState('')
  const [pendingDelete, setPendingDelete] = useState<AgentChatHistoryItem | null>(null)
  const requestSeqRef = useRef(0)
  const wasOpenRef = useRef(false)
  const editingRef = useRef<AgentChatHistoryItem | null>(null)
  const renameSubmittingRef = useRef(false)

  const orderedProjects = (() => {
    const list = [...projects]
    const idx = list.findIndex((p) => p.id === currentProjectId)
    if (idx > 0) list.unshift(...list.splice(idx, 1))
    return list
  })()
  const selectedProject = orderedProjects.find((p) => p.id === selectedProjectId) ?? null

  useEffect(() => {
    const opening = open && !wasOpenRef.current
    wasOpenRef.current = open
    if (!open) return
    if (!opening && projects.some((p) => p.id === selectedProjectId)) return
    const next = projects.find((p) => p.id === initialProjectId) ?? projects.find((p) => p.id === currentProjectId) ?? projects[0]
    setSelectedProjectId(next?.id ?? '')
  }, [currentProjectId, initialProjectId, open, projects, selectedProjectId])

  useEffect(() => {
    if (!open) return
    const timer = window.setTimeout(() => setDebouncedQuery(query), HISTORY_SEARCH_DELAY_MS)
    return () => window.clearTimeout(timer)
  }, [open, query])

  useEffect(() => {
    if (open) return
    editingRef.current = null; renameSubmittingRef.current = false
    setEditing(null); setDraftTitle(''); setPendingDelete(null)
  }, [open])

  const fetchPage = async (offset: number, signal?: AbortSignal) => {
    const seq = ++requestSeqRef.current
    const append = offset > 0
    if (append) setLoadingMore(true)
    else { setLoading(true); setItems([]); setTotal(0); setHasMore(false) }
    setError('')
    try {
      const page = await getAgentChatHistory({ query: debouncedQuery, projectId: selectedProjectId, offset: append ? offset : undefined, limit: HISTORY_PAGE_SIZE, signal })
      if (requestSeqRef.current !== seq) return
      setItems((cur) => (append ? [...cur, ...page.items] : page.items))
      setTotal(page.total)
      setHasMore(page.has_more)
    } catch (err) {
      if (signal?.aborted || requestSeqRef.current !== seq) return
      console.error('[AgentChatSessionHistoryDialog] loading history failed', { offset, queryLength: debouncedQuery.length, error: err })
      if (!append) setItems([])
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      if (requestSeqRef.current === seq) { if (append) setLoadingMore(false); else setLoading(false) }
    }
  }

  useEffect(() => {
    if (!open || !selectedProjectId) { setItems([]); setTotal(0); setHasMore(false); setLoading(false); return }
    const controller = new AbortController()
    void fetchPage(0, controller.signal)
    return () => controller.abort()
  }, [debouncedQuery, open, reloadVersion, selectedProjectId])

  const cancelRename = () => { editingRef.current = null; setEditing(null); setDraftTitle('') }
  const beginRename = (item: AgentChatHistoryItem) => { setError(''); editingRef.current = item; setEditing(item); setDraftTitle(item.session.title || '') }

  const submitRename = async () => {
    const item = editingRef.current
    if (!item || renameSubmittingRef.current) return
    const title = draftTitle.trim()
    if (!title || title === item.session.title) { cancelRename(); return }
    renameSubmittingRef.current = true; setError('')
    try {
      await onRenameSession(item, title)
      cancelRename()
      setReloadVersion((v) => v + 1)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally { renameSubmittingRef.current = false }
  }

  const exportSession = async (item: AgentChatHistoryItem) => {
    if (exporting) return
    setExporting(true)
    try { await exportAgentChatMarkdown(item.project_id, item.session.id) }
    catch (err) {
      console.error('[AgentChatSessionHistoryDialog] exporting conversation failed', { projectId: item.project_id, sessionId: item.session.id, error: err })
      toast.error(t('agentChat.history.exportFailed'), { description: err instanceof Error ? err.message : String(err) })
    } finally { setExporting(false) }
  }

  const selectProject = (id: string) => { if (id !== selectedProjectId) { cancelRename(); setSelectedProjectId(id) } }

  return (
    <>
      <Dialog open={open} onOpenChange={onOpenChange}>
        <DialogContent className="nova-panel flex h-[min(72dvh,620px)] w-[min(780px,calc(100vw-2rem))] max-w-[min(780px,calc(100vw-2rem))] flex-col gap-0 overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] p-0 text-[var(--nova-text)] shadow-[var(--nova-shadow)]">
          <DialogHeader className="shrink-0 gap-1 border-b border-[var(--nova-border)] px-4 py-3 pr-12 text-left">
            <DialogTitle className="flex items-center gap-2 text-sm">
              <Clock3 className="size-4 text-[var(--nova-text-muted)]" />{t('agentChat.history.title')}
            </DialogTitle>
            <DialogDescription className="text-[11px] text-[var(--nova-text-faint)]">{t('agentChat.history.description')}</DialogDescription>
          </DialogHeader>

          <div className="flex min-h-0 flex-1">
            {!projectsCollapsed ? (
              <aside className="hidden w-44 shrink-0 flex-col border-r border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)] sm:flex">
                <div className="flex h-10 shrink-0 items-center border-b border-[var(--nova-border-soft)] px-2">
                  <span className="min-w-0 flex-1 truncate text-[10px] font-medium text-[var(--nova-text-muted)]">{t('agentChat.history.projects')}</span>
                  <Button type="button" variant="ghost" size="icon-xs" className="shrink-0" onClick={() => setProjectsCollapsed(true)} aria-label={t('agentChat.history.hideProjects')}>
                    <PanelLeftClose />
                  </Button>
                </div>
                <nav aria-label={t('agentChat.history.projects')} className="min-h-0 flex-1 space-y-0.5 overflow-y-auto p-1.5">
                  {orderedProjects.map((project) => {
                    const selected = project.id === selectedProjectId
                    const name = project.name || project.path
                    const Icon = project.type === 'general' || project.type === 'agents' ? Bot : Folder
                    return (
                      <button
                        key={project.id}
                        type="button"
                        onClick={() => selectProject(project.id)}
                        aria-current={selected ? 'true' : undefined}
                        aria-label={t('agentChat.history.projectSessionCount', { name, count: project.total })}
                        className={`relative flex w-full min-w-0 items-center gap-1.5 rounded-[var(--nova-radius)] px-2 py-1.5 text-left outline-none transition-colors focus-visible:ring-1 focus-visible:ring-[var(--nova-accent)] ${selected ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'}`}
                      >
                        <span aria-hidden="true" className={`absolute bottom-1.5 left-0 top-1.5 w-0.5 rounded-full ${selected ? 'bg-[var(--nova-text)]' : 'bg-transparent'}`} />
                        <Icon aria-hidden="true" className="size-3.5 shrink-0 text-[var(--nova-text-faint)]" />
                        <span className="min-w-0 flex-1 truncate text-[11px]">{name}</span>
                        {project.id === currentProjectId ? <span aria-label={t('agentChat.history.currentProject')} className="size-1.5 shrink-0 rounded-full bg-[var(--nova-text-muted)]" /> : null}
                        <span className="shrink-0 text-[9px] tabular-nums text-[var(--nova-text-faint)]">{project.total}</span>
                      </button>
                    )
                  })}
                </nav>
              </aside>
            ) : null}

            <section className="flex min-w-0 flex-1 flex-col">
              <div className="flex shrink-0 items-center gap-2 border-b border-[var(--nova-border-soft)] p-2">
                <div className="hidden min-w-0 flex-1 items-center gap-1.5 sm:flex">
                  {projectsCollapsed ? (
                    <Button type="button" variant="ghost" size="icon-xs" className="shrink-0" onClick={() => setProjectsCollapsed(false)} aria-label={t('agentChat.history.showProjects')}>
                      <PanelLeftOpen />
                    </Button>
                  ) : null}
                  <Folder aria-hidden="true" className="size-3.5 shrink-0 text-[var(--nova-text-muted)]" />
                  <span className="truncate text-xs font-medium text-[var(--nova-text)]">
                    {selectedProject?.name || selectedProject?.path || t('agentChat.history.selectProject')}
                  </span>
                  {selectedProject?.id === currentProjectId ? (
                    <span className="shrink-0 rounded-full bg-[var(--nova-active)] px-1.5 py-0.5 text-[9px] text-[var(--nova-text-muted)]">{t('agentChat.history.currentProject')}</span>
                  ) : null}
                </div>
                <div className="min-w-0 flex-1 sm:hidden">
                  <Select value={selectedProjectId} onValueChange={selectProject} disabled={orderedProjects.length === 0}>
                    <SelectTrigger size="sm" className="h-8 w-full bg-[var(--nova-surface-2)] text-xs" aria-label={t('agentChat.history.selectProject')}>
                      <SelectValue placeholder={t('agentChat.history.selectProject')} />
                    </SelectTrigger>
                    <SelectContent>
                      {orderedProjects.map((p) => <SelectItem key={p.id} value={p.id}>{p.name || p.path} · {p.total}</SelectItem>)}
                    </SelectContent>
                  </Select>
                </div>
                <div className="relative min-w-0 flex-[1.35] sm:max-w-72">
                  <Search className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-[var(--nova-text-faint)]" />
                  <Input
                    autoFocus value={query} onChange={(e) => setQuery(e.target.value)} maxLength={HISTORY_SEARCH_MAX_LENGTH}
                    placeholder={t('agentChat.history.searchPlaceholder')} aria-label={t('agentChat.history.searchLabel')}
                    className="h-8 border-[var(--nova-border)] bg-[var(--nova-surface-2)] pl-8 text-xs"
                  />
                </div>
              </div>

              <div className="min-h-0 flex-1 overflow-y-auto p-1.5">
                {error ? <InlineErrorNotice className="mb-2" title={t('agentChat.history.loadFailed')} message={error} /> : null}
                {loading ? (
                  <div role="status" className="flex h-28 items-center justify-center gap-2 text-xs text-[var(--nova-text-faint)]">
                    <LoaderCircle className="size-4 animate-spin" />{t('router.loading')}
                  </div>
                ) : !selectedProject ? (
                  <div className="flex h-28 flex-col items-center justify-center gap-2 px-6 text-center text-xs text-[var(--nova-text-faint)]">
                    <Folder className="size-5" />{t('agentChat.history.noProjects')}
                  </div>
                ) : items.length === 0 ? (
                  <div className="flex h-28 flex-col items-center justify-center gap-2 px-6 text-center text-xs text-[var(--nova-text-faint)]">
                    <MessageCircle className="size-5" />{t(query.trim() ? 'agentChat.history.noResults' : 'agentChat.history.emptyProject')}
                  </div>
                ) : (
                  <div className="space-y-0.5">
                    {items.map((item) => {
                      const key = historyItemKey(item)
                      const title = item.session.title || t('chat.untitledSession')
                      const timestamp = item.session.updated_at || item.session.created_at
                      if (editing && historyItemKey(editing) === key) {
                        return (
                          <div key={key} className="flex items-center gap-2 rounded-[var(--nova-radius)] bg-[var(--nova-active)] px-2 py-1">
                            <MessageCircle className="size-3.5 shrink-0 text-[var(--nova-text-faint)]" />
                            <Input
                              autoFocus value={draftTitle} onChange={(e) => setDraftTitle(e.target.value)}
                              onBlur={() => { void submitRename() }}
                              onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); void submitRename() } if (e.key === 'Escape') { e.preventDefault(); cancelRename() } }}
                              aria-label={t('chat.sessionTitle')} className="h-7 min-w-0 flex-1 text-xs"
                            />
                          </div>
                        )
                      }
                      return (
                        <div key={key} className="group flex min-w-0 items-center gap-0.5 rounded-[var(--nova-radius)] pr-0.5 hover:bg-[var(--nova-hover)]">
                          <button type="button" onClick={() => { onOpenSession(item); onOpenChange(false) }} aria-label={t('agentChat.history.openSession', { title })} className="flex min-h-8 min-w-0 flex-1 flex-col gap-1 rounded-[var(--nova-radius)] px-2 py-1.5 text-left outline-none focus-visible:ring-1 focus-visible:ring-[var(--nova-accent)]">
                            <span className="flex w-full min-w-0 items-center gap-2">
                              <MessageCircle className={`size-3.5 shrink-0 ${item.session.running ? 'text-[var(--nova-success)]' : 'text-[var(--nova-text-faint)]'}`} />
                              <span className="min-w-0 flex-1 truncate text-xs text-[var(--nova-text)]">{title}</span>
                              {item.session.running ? (
                                <span className="inline-flex shrink-0 items-center gap-1 text-[9px] text-[var(--nova-success)]">
                                  <span aria-hidden="true" className="size-1.5 animate-pulse rounded-full bg-current" />{t('agentChat.sidebar.status.running')}
                                </span>
                              ) : null}
                              <time dateTime={timestamp} className="shrink-0 text-[10px] tabular-nums text-[var(--nova-text-faint)]">{formatDateTime(timestamp)}</time>
                              <span className="hidden shrink-0 text-[10px] tabular-nums text-[var(--nova-text-faint)] sm:inline">{t('agentChat.history.messageCount', { count: item.session.message_count })}</span>
                            </span>
                            {item.excerpt ? <span className="w-full truncate pl-5.5 text-xs text-[var(--nova-text-muted)]"><HighlightedText text={item.excerpt} query={debouncedQuery} /></span> : null}
                          </button>
                          <DropdownMenu>
                            <DropdownMenuTrigger asChild>
                              <Button type="button" variant="ghost" size="icon-xs" className="shrink-0 transition-opacity group-hover:opacity-100 data-[state=open]:opacity-100 focus-visible:opacity-100 sm:opacity-0" aria-label={t('agentChat.sidebar.sessionActions', { title })}>
                                <MoreHorizontal />
                              </Button>
                            </DropdownMenuTrigger>
                            <DropdownMenuContent align="end" className="min-w-36">
                              <DropdownMenuGroup>
                                <DropdownMenuItem onSelect={() => beginRename(item)}><Edit3 />{t('common.rename')}</DropdownMenuItem>
                                <DropdownMenuItem disabled={exporting} onSelect={() => { void exportSession(item) }}>
                                  {exporting ? <LoaderCircle className="animate-spin" /> : <Download />}
                                  {t(exporting ? 'agentChat.history.exporting' : 'agentChat.history.exportMarkdown')}
                                </DropdownMenuItem>
                                <DropdownMenuSeparator />
                                <DropdownMenuItem variant="destructive" disabled={item.session.running} onSelect={() => setPendingDelete(item)}><Trash2 />{t('common.delete')}</DropdownMenuItem>
                              </DropdownMenuGroup>
                            </DropdownMenuContent>
                          </DropdownMenu>
                        </div>
                      )
                    })}
                    {hasMore ? (
                      <div className="flex justify-center py-2">
                        <Button type="button" variant="ghost" size="xs" disabled={loadingMore} onClick={() => { if (!loadingMore && hasMore) void fetchPage(items.length) }}>
                          {loadingMore ? <LoaderCircle className="animate-spin" /> : null}{t('agentChat.history.loadMore')}
                        </Button>
                      </div>
                    ) : null}
                  </div>
                )}
              </div>

              <div className="flex h-8 shrink-0 items-center border-t border-[var(--nova-border-soft)] px-3 text-[10px] text-[var(--nova-text-faint)]">
                {selectedProject ? t('agentChat.history.count', { shown: items.length, total }) : null}
              </div>
            </section>
          </div>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={Boolean(pendingDelete)}
        onOpenChange={(nextOpen) => { if (!nextOpen) setPendingDelete(null) }}
        title={t('agentChat.sidebar.deleteTitle')}
        description={t('agentChat.sidebar.deleteDescription', { title: pendingDelete?.session.title || t('chat.untitledSession') })}
        tone="danger"
        confirmLabel={t('common.delete')}
        onConfirm={async () => {
          if (!pendingDelete) return
          await onDeleteSession(pendingDelete)
          setPendingDelete(null)
          setReloadVersion((v) => v + 1)
        }}
      />
    </>
  )
}
