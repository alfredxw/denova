import { useMemo, useState } from 'react'
import { Check, ChevronDown, Edit3, LogIn, MessageCircle, MessageCircleMore, Plus, Search, Trash2, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from '@/components/ui/command'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Separator } from '@/components/ui/separator'
import { formatDateTime } from '@/i18n'
import type { SessionSummary } from '@/lib/api'
import { cn } from '@/lib/utils'
import { formatCompactSessionTime, useSessionTimeNow } from './session-time'

const sessionTimestamp = (s: SessionSummary) => { const ts = Date.parse(s.updated_at || s.created_at || ''); return Number.isNaN(ts) ? 0 : ts }

/** Search-first access to recent conversations without replacing the current chat. */
export function SessionHistoryPopover({ sessions, activeSessionId, active = false, disabled = false, onSwitch, onManage }: {
  sessions: SessionSummary[]; activeSessionId: string; active?: boolean; disabled?: boolean; onSwitch: (id: string) => void | Promise<void>; onManage: () => void
}) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const [switchingId, setSwitchingId] = useState('')
  const now = useSessionTimeNow(open)
  const orderedSessions = useMemo(() => [...sessions].sort((a, b) => sessionTimestamp(b) - sessionTimestamp(a)), [sessions])

  const switchSession = async (sessionId: string) => {
    if (!sessionId || switchingId) return
    setOpen(false)
    if (sessionId === activeSessionId) return
    setSwitchingId(sessionId)
    try { await onSwitch(sessionId) } catch (error) { console.error('[SessionHistoryPopover] failed to switch chat session', { sessionID: sessionId, error }) } finally { setSwitchingId('') }
  }

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button type="button" aria-label={t('chat.sessionHistory.open')} className={cn('flex h-6 items-center gap-1 rounded-[6px] px-2 text-[11px] outline-none transition-colors focus-visible:ring-2 focus-visible:ring-[var(--nova-accent)]', active || open ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-faint)] hover:text-[var(--nova-text-muted)]')}>
          {t('chat.view.sessions')}<ChevronDown aria-hidden="true" className="size-3" />
        </button>
      </PopoverTrigger>
      <PopoverContent align="start" sideOffset={5} className="w-[min(22rem,calc(100vw-1rem))] gap-0 p-0 data-closed:hidden">
        <Command label={t('chat.searchSession')}>
          <CommandInput autoFocus placeholder={t('chat.searchSessionPlaceholder')} aria-label={t('chat.searchSession')} />
          <CommandList className="max-h-[min(24rem,50vh)]">
            <CommandEmpty>{t('chat.noMatchedSession')}</CommandEmpty>
            <CommandGroup heading={t('chat.sessionHistory.all')}>
              {orderedSessions.map((session) => {
                const title = session.title || t('chat.untitledSession')
                const ts = session.updated_at || session.created_at
                return (
                  <CommandItem key={session.id} value={session.id} keywords={[title]} disabled={disabled || Boolean(switchingId)} data-checked={session.id === activeSessionId ? 'true' : undefined} onSelect={() => void switchSession(session.id)} aria-label={t('chat.sessionRail.switch', { title })} className="h-9">
                    <span aria-hidden="true" className={cn('size-1.5 shrink-0 rounded-full', session.running ? 'bg-[var(--nova-success)]' : 'bg-transparent')} />
                    <span className="min-w-0 flex-1 truncate">{title}</span>
                    <time dateTime={ts} title={formatDateTime(ts)} className="shrink-0 text-xs tabular-nums text-muted-foreground">{formatCompactSessionTime(ts, now)}</time>
                  </CommandItem>
                )
              })}
            </CommandGroup>
          </CommandList>
        </Command>
        <Separator />
        <div className="p-1">
          <Button type="button" variant="ghost" size="sm" className="w-full justify-start" onClick={() => { setOpen(false); onManage() }}>
            <MessageCircleMore data-icon="inline-start" />{t('chat.sessionRail.manage')}
          </Button>
        </div>
      </PopoverContent>
    </Popover>
  )
}

/** Full session management surface for search, switching, rename and deletion. */
export function SessionManagementPanel({ sessions, activeSessionId, disabled = false, onCreate, onSwitch, onRename, onDelete, onEnterChat }: {
  sessions: SessionSummary[]; activeSessionId: string; disabled?: boolean
  onCreate: (title?: string) => void | Promise<void>; onSwitch: (id: string) => void | Promise<void>
  onRename: (id: string, title: string) => void | Promise<void>; onDelete: (id: string) => void | Promise<void>; onEnterChat: () => void
}) {
  const { t } = useTranslation()
  const [query, setQuery] = useState('')
  const [editingId, setEditingId] = useState('')
  const [draftTitle, setDraftTitle] = useState('')
  const [switchingId, setSwitchingId] = useState('')
  const sessionTitle = (s: SessionSummary) => s.title || t('chat.untitledSession')

  const filteredSessions = useMemo(() => {
    const kw = query.trim().toLowerCase()
    const sorted = [...sessions].sort((a, b) => sessionTimestamp(b) - sessionTimestamp(a))
    return kw ? sorted.filter((s) => (s.title || t('chat.untitledSession')).toLowerCase().includes(kw)) : sorted
  }, [query, sessions, t])

  const displayedActiveId = switchingId || activeSessionId || sessions.find((s) => s.active)?.id || sessions[0]?.id || ''
  const activeSession = sessions.find((s) => s.id === displayedActiveId) || sessions.find((s) => s.active) || sessions[0]
  const cancelRename = () => { setEditingId(''); setDraftTitle('') }
  const submitRename = async (id: string) => { const title = draftTitle.trim(); if (title) await onRename(id, title); cancelRename() }
  const switchToSession = async (id: string): Promise<boolean> => {
    if (!id || switchingId) return false
    if (id === displayedActiveId) return true
    setSwitchingId(id)
    try { await onSwitch(id); return true } catch (error) { console.error('[SessionManagementPanel] failed to switch chat session', { sessionID: id, error }); return false } finally { setSwitchingId('') }
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-[var(--nova-bg)]">
      <div className="border-b border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-3">
        <div className="flex items-center gap-2">
          <div className="relative min-w-0 flex-1">
            <Search className="pointer-events-none absolute left-2 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-[var(--nova-text-faint)]" />
            <input value={query} onChange={(e) => setQuery(e.target.value)} className="nova-field h-8 w-full rounded border pl-7 pr-2 text-xs outline-none" placeholder={t('chat.searchSessionPlaceholder')} aria-label={t('chat.searchSession')} />
          </div>
          <button type="button" disabled={disabled} onClick={() => { if (!disabled) void Promise.resolve(onCreate()).then(onEnterChat) }} className="nova-nav-item flex h-8 shrink-0 items-center gap-1.5 border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2.5 text-xs disabled:cursor-not-allowed disabled:opacity-45"><Plus className="h-3.5 w-3.5" />{t('chat.new')}</button>
        </div>
        <div className="mt-2 flex items-center gap-2 text-[11px] text-[var(--nova-text-faint)]">
          <span className="shrink-0 whitespace-nowrap">{t('chat.sessionRatio', { filtered: filteredSessions.length, total: sessions.length })}</span>
          <span className="min-w-0 flex-1 truncate text-right">{t('chat.currentSession', { title: activeSession ? sessionTitle(activeSession) : t('chat.noSession') })}</span>
        </div>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto p-2">
        {!filteredSessions.length ? (
          <div className="flex h-full items-center justify-center px-4 text-center text-xs text-[var(--nova-text-faint)]">{t('chat.noMatchedSession')}</div>
        ) : (
          <div className="flex flex-col gap-1.5">
            {filteredSessions.map((session) => {
              const active = session.id === displayedActiveId, editing = editingId === session.id, title = sessionTitle(session)
              const metadata = (
                <span className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-[11px] font-normal text-[var(--nova-text-faint)]">
                  <span>{t('common.messages', { count: session.message_count })}</span>
                  <span>{formatDateTime(session.updated_at || session.created_at) || t('chat.unknownTime')}</span>
                  {session.running && <span className="text-[var(--nova-success)]">{t('chat.sessionRail.running')}</span>}
                  {active && <span className="rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 text-[var(--nova-text-muted)]">{t('common.current')}</span>}
                </span>
              )
              return (
                <div key={session.id} className={`rounded-[var(--nova-radius)] border px-2.5 py-2 ${active ? 'border-[var(--nova-border)] bg-[var(--nova-active)]' : 'border-transparent bg-[var(--nova-surface)] hover:border-[var(--nova-border)]'}`}>
                  <div className="flex min-w-0 items-start gap-2">
                    {editing ? (
                      <div className="flex min-w-0 flex-1 items-start gap-2">
                        <MessageCircle className={`mt-0.5 h-3.5 w-3.5 shrink-0 ${active ? 'text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)]'}`} />
                        <div className="min-w-0 flex-1">
                          <input autoFocus value={draftTitle} onChange={(e) => setDraftTitle(e.target.value)} onKeyDown={(e) => { if (e.key === 'Enter') void submitRename(session.id); if (e.key === 'Escape') cancelRename() }} className="nova-field h-7 w-full rounded border px-2 text-xs outline-none" aria-label={t('chat.sessionTitle')} />
                          {metadata}
                        </div>
                      </div>
                    ) : (
                      <button type="button" onClick={() => void switchToSession(session.id)} aria-current={active ? 'true' : undefined} className="flex min-w-0 flex-1 items-start gap-2 rounded-sm text-left outline-none focus-visible:ring-2 focus-visible:ring-[var(--nova-accent)]">
                        <MessageCircle className={`mt-0.5 h-3.5 w-3.5 shrink-0 ${active ? 'text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)]'}`} />
                        <span className="min-w-0 flex-1"><span className="block truncate text-xs font-medium text-[var(--nova-text)]">{title}</span>{metadata}</span>
                      </button>
                    )}
                    <div className="flex shrink-0 items-center gap-0.5">
                      {editing ? (
                        <>
                          <button type="button" onClick={() => void submitRename(session.id)} className="nova-nav-item rounded p-1" aria-label={t('chat.saveSession', { title })}><Check className="h-3.5 w-3.5" /></button>
                          <button type="button" onClick={cancelRename} className="nova-nav-item rounded p-1" aria-label={t('chat.cancelRename')}><X className="h-3.5 w-3.5" /></button>
                        </>
                      ) : (
                        <>
                          <button type="button" disabled={disabled} onClick={() => void switchToSession(session.id).then((ok) => { if (ok) onEnterChat() })} className="nova-nav-item rounded p-1 disabled:cursor-not-allowed disabled:opacity-40" aria-label={t('chat.enterSession', { title })}><LogIn className="h-3.5 w-3.5" /></button>
                          <button type="button" disabled={disabled} onClick={() => { setEditingId(session.id); setDraftTitle(title) }} className="nova-nav-item rounded p-1 disabled:cursor-not-allowed disabled:opacity-40" aria-label={`${t('chat.renameSession')} ${title}`}><Edit3 className="h-3.5 w-3.5" /></button>
                          <button type="button" disabled={disabled || session.running || sessions.length <= 1} onClick={() => { if (!disabled && sessions.length > 1) void onDelete(session.id) }} className="nova-nav-item rounded p-1 hover:bg-[var(--nova-danger-bg)] hover:text-[var(--nova-danger)] disabled:cursor-not-allowed disabled:opacity-30" aria-label={`${t('chat.deleteSession')} ${title}`}><Trash2 className="h-3.5 w-3.5" /></button>
                        </>
                      )}
                    </div>
                  </div>
                </div>
              )
            })}
          </div>
        )}
      </div>
    </div>
  )
}
