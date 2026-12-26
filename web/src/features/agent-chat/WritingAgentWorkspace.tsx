import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Bot, LoaderCircle, Plus } from 'lucide-react'
import { nanoid } from 'nanoid'
import { useTranslation } from 'react-i18next'
import type { AgentPanelProps, AgentPanelView } from '@/components/Chat/AgentPanel'
import { formatCompactSessionTime, useSessionTimeNow } from '@/components/Chat/session-time'
import { SessionRailToggle } from '@/components/Chat/SessionRailToggle'
import { Button } from '@/components/ui/button'
import { WRITING_AGENT_INIT_EVENT } from '@/features/onboarding/events'
import { formatDateTime } from '@/i18n'
import { toast } from '@/lib/toast'
import { cn } from '@/lib/utils'
import { AgentChatConversationTab, type AgentChatConversationHost, type AgentChatConversationState, type AgentChatPendingAction } from './AgentChatConversationTab'
import { AGENT_CHAT_PROJECT_UPDATED_EVENT, createAgentChatSession, deleteAgentChatSession, getAgentChatProjects, renameAgentChatSession, type AgentChatProjectType, type AgentChatSession } from './api'
import { readAgentChatActiveSession, writeAgentChatActiveSession } from './session-preferences'
import { draftSessionTitle } from './tab-state'

export const WRITING_SESSION_RAIL_STORAGE_KEY = 'nova.writingAgent.sessionRailVisible.v1'

type RequiredWorkspaceProps = Pick<AgentPanelProps,
  | 'projectId' | 'workspace' | 'composerSettings' | 'tellers' | 'selectedFile' | 'references' | 'loreReferences'
  | 'loreReferenceLabels' | 'loreSuggestions' | 'styleScenes' | 'textSelections' | 'fileSuggestions'
  | 'onReferenceRemove' | 'onLoreReferenceRemove' | 'onStyleSceneRemove' | 'onTextSelectionRemove'
>
export type WritingAgentWorkspaceProps = RequiredWorkspaceProps & Partial<AgentPanelProps> & {
  projectType?: AgentChatProjectType; activeSessionPreferenceScope?: string
  pendingAction?: AgentChatPendingAction | null; onPendingActionConsumed?: (id: string) => void
  messageTransform?: (message: string) => string; onSettled?: () => void
  onConversationStateChange?: (state: AgentChatConversationState) => void
}

type WorkspaceSession = AgentChatSession & { draft?: boolean; pendingTitle?: string }

const sortSessions = (list: WorkspaceSession[]) => [...list].sort((a, b) => Date.parse(b.updated_at || b.created_at || '') - Date.parse(a.updated_at || a.created_at || ''))
const firstAvailable = (list: WorkspaceSession[], ...ids: Array<string | undefined>) => ids.find((id) => id && list.some((s) => s.id === id)) || list.find((s) => s.active)?.id || list[0]?.id || ''
const errText = (err: unknown) => (err instanceof Error ? err.message : String(err))

/** Project-scoped Writing Agent host. Mounted conversations keep immutable transports across switches. */
export function WritingAgentWorkspace(props: WritingAgentWorkspaceProps) {
  const { t } = useTranslation()
  const scope = props.activeSessionPreferenceScope ?? ''
  const [sessions, setSessions] = useState<WorkspaceSession[]>([])
  const [activeSessionId, setActiveSessionId] = useState('')
  const [mountedIds, setMountedIds] = useState<string[]>([])
  const [view, setView] = useState<AgentPanelView>('chat')
  const [status, setStatus] = useState({ loading: true, error: '', pending: false })
  const [internalRailVisible, setInternalRailVisible] = useState(readWritingSessionRailVisibility)
  const railVisible = props.sessionRailVisible ?? internalRailVisible
  const pendingInitRef = useRef<{ projectId: string; detail: { prompt?: string; autoSend?: boolean } } | null>(null)
  const stateRef = useRef({ sessions, activeSessionId }); stateRef.current = { sessions, activeSessionId }

  useEffect(() => {
    if (scope || props.active === false) return
    const retain = (e: Event) => { if (status.loading) pendingInitRef.current = { projectId: props.projectId, detail: (e as CustomEvent).detail } }
    window.addEventListener(WRITING_AGENT_INIT_EVENT, retain)
    return () => window.removeEventListener(WRITING_AGENT_INIT_EVENT, retain)
  }, [scope, status.loading, props.active, props.projectId])

  useEffect(() => {
    const p = pendingInitRef.current
    if (status.loading || !activeSessionId || props.active === false || !p || p.projectId !== props.projectId) return
    pendingInitRef.current = null
    window.dispatchEvent(new CustomEvent(WRITING_AGENT_INIT_EVENT, { detail: p.detail }))
  }, [activeSessionId, status.loading, props.active, props.projectId])

  const commitSessions = useCallback((next: WorkspaceSession[]) => { stateRef.current.sessions = next; setSessions(next) }, [])
  const activateSession = useCallback((id: string) => {
    setActiveSessionId(id); setMountedIds((c) => (c.includes(id) ? c : [...c, id])); setView('chat')
    writeAgentChatActiveSession(props.projectId, id, scope)
  }, [props.projectId, scope])

  const refreshSessions = useCallback(async () => {
    const project = (await getAgentChatProjects(props.projectId)).find((c) => c.id === props.projectId)
    if (!project) throw new Error(`Writing Agent Project is unavailable: ${props.projectId}`)
    const persisted = new Set(project.sessions.map((s) => s.id))
    const next = sortSessions([...stateRef.current.sessions.filter((s) => (s.draft || s.pendingTitle !== undefined) && !persisted.has(s.id)), ...project.sessions])
    commitSessions(next)
    const selected = firstAvailable(next, stateRef.current.activeSessionId, readAgentChatActiveSession(props.projectId, scope), props.activeSessionId)
    if (selected) writeAgentChatActiveSession(props.projectId, selected, scope)
    setActiveSessionId(selected)
    setMountedIds((cur) => {
      const avail = new Set(next.map((s) => s.id))
      return [...new Set([...cur.filter((id) => avail.has(id)), ...next.filter((s) => s.running).map((s) => s.id), selected].filter(Boolean))]
    })
    setStatus((s) => ({ ...s, error: '' }))
    return next
  }, [commitSessions, props.activeSessionId, props.projectId, scope])

  const createDraftSession = useCallback((title = '') => {
    const existing = stateRef.current.sessions.find((s) => s.draft)
    if (existing) { activateSession(existing.id); return }
    const now = new Date().toISOString()
    const draft: WorkspaceSession = { id: `s-${nanoid()}`, title: title.trim() || t('chat.newSession'), created_at: now, updated_at: now, message_count: 0, running: false, active: false, draft: true }
    commitSessions(sortSessions([draft, ...stateRef.current.sessions])); activateSession(draft.id)
  }, [activateSession, commitSessions, t])

  useEffect(() => {
    let cancelled = false
    setStatus((s) => ({ ...s, loading: true, error: '' })); commitSessions([]); setActiveSessionId(''); setMountedIds([])
    if (!props.projectId.trim()) return () => { cancelled = true }
    void refreshSessions()
      .then((next) => { if (!cancelled && !next.length) createDraftSession() })
      .catch((err) => { if (!cancelled) { console.error(`[WritingAgentWorkspace] loading failed project_id=${props.projectId}`, err); setStatus((s) => ({ ...s, error: errText(err) })) } })
      .finally(() => { if (!cancelled) setStatus((s) => ({ ...s, loading: false })) })
    return () => { cancelled = true }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [scope, props.projectId])

  useEffect(() => {
    const onUpdated = (e: Event) => {
      if ((e as CustomEvent<{ projectId?: string }>).detail?.projectId === props.projectId) {
        void refreshSessions().catch((err) => console.error(`[WritingAgentWorkspace] refresh failed project_id=${props.projectId}`, err))
      }
    }
    window.addEventListener(AGENT_CHAT_PROJECT_UPDATED_EVENT, onUpdated)
    return () => window.removeEventListener(AGENT_CHAT_PROJECT_UPDATED_EVENT, onUpdated)
  }, [props.projectId, refreshSessions])

  useEffect(() => { if (!activeSessionId) props.onConversationStateChange?.({ sessionId: '', messages: [], isStreaming: false }) }, [activeSessionId, props.onConversationStateChange])

  const handleRunningChange = useCallback((_pid: string, sid: string, running: boolean | null) => {
    if (running === null) return
    const settled = Boolean(stateRef.current.sessions.find((s) => s.id === sid)?.running && !running)
    commitSessions(stateRef.current.sessions.map((s) => (s.id === sid ? { ...s, running } : s)))
    if (settled) { props.onSettled?.(); void refreshSessions().catch((err) => console.error(`[WritingAgentWorkspace] settled refresh failed project_id=${props.projectId} session_id=${sid}`, err)) }
  }, [commitSessions, props.onSettled, props.projectId, refreshSessions])

  const selectSession = useCallback((id: string) => { if (id && stateRef.current.sessions.some((s) => s.id === id)) activateSession(id) }, [activateSession])
  const onSessionRailVisibleChangeProp = props.onSessionRailVisibleChange
  const setSessionRailVisible = useCallback((v: boolean) => { if (onSessionRailVisibleChangeProp) onSessionRailVisibleChangeProp(v); else { setInternalRailVisible(v); writeWritingSessionRailVisibility(v) } }, [onSessionRailVisibleChangeProp])
  const pendingStatusRef = useRef(status.pending); pendingStatusRef.current = status.pending
  const createSession = useCallback(async (title?: string, customAgentId?: string) => {
    if (pendingStatusRef.current) return
    if (customAgentId === undefined) { createDraftSession(title); return }
    setStatus((s) => ({ ...s, pending: true }))
    try {
      const created = await createAgentChatSession(props.projectId, title ?? '', customAgentId)
      commitSessions(sortSessions([created, ...stateRef.current.sessions.filter((s) => s.id !== created.id && !(s.draft && s.id === stateRef.current.activeSessionId))]))
      activateSession(created.id)
    } catch (err) { console.error(`[WritingAgentWorkspace] creating conversation failed project_id=${props.projectId}`, err); toast.error(t('chat.sessionRail.createFailed'), { description: errText(err) }) }
    finally { setStatus((s) => ({ ...s, pending: false })) }
  }, [activateSession, commitSessions, createDraftSession, props.projectId, t])

  const handleRenameSession = useCallback(async (sid: string, title: string) => {
    if (!stateRef.current.sessions.find((s) => s.id === sid)?.draft) await renameAgentChatSession(props.projectId, sid, title)
    commitSessions(stateRef.current.sessions.map((s) => (s.id === sid ? { ...s, title } : s)))
  }, [commitSessions, props.projectId])

  const handleDeleteSession = useCallback(async (sid: string) => {
    const target = stateRef.current.sessions.find((s) => s.id === sid)
    if (!target || target.running || stateRef.current.sessions.length <= 1) return
    if (!target.draft) await deleteAgentChatSession(props.projectId, sid)
    const rest = stateRef.current.sessions.filter((s) => s.id !== sid)
    commitSessions(rest); setMountedIds((c) => c.filter((id) => id !== sid))
    if (stateRef.current.activeSessionId === sid) { const next = rest[0]?.id || ''; setActiveSessionId(next); if (next) writeAgentChatActiveSession(props.projectId, next, scope) }
  }, [commitSessions, props.projectId, scope])

  const handleBranchSession = useCallback((b: AgentChatSession) => {
    commitSessions(sortSessions([b, ...stateRef.current.sessions.filter((s) => s.id !== b.id)]))
    activateSession(b.id)
  }, [activateSession, commitSessions])

  const onWorkspaceChangedProp = props.onWorkspaceChanged
  const handleWorkspaceChanged = useCallback((_ws: string, paths: string[]) => onWorkspaceChangedProp?.(paths), [onWorkspaceChangedProp])

  const commitDraftForSession = useCallback((sid: string, msg: string) => {
    const title = draftSessionTitle(msg)
    commitSessions(stateRef.current.sessions.map((s) => (s.id === sid ? { ...s, draft: undefined, title: title || s.title, pendingTitle: title, updated_at: new Date().toISOString(), message_count: Math.max(s.message_count, 1) } : s)))
    writeAgentChatActiveSession(props.projectId, sid, scope)
  }, [commitSessions, props.projectId, scope])

  const composerContext = useMemo(() => ({
    references: props.references, loreReferences: props.loreReferences, styleScenes: props.styleScenes, textSelections: props.textSelections,
    onReferenceConsumed: props.onReferenceRemove, onLoreReferenceConsumed: props.onLoreReferenceRemove, onStyleSceneConsumed: props.onStyleSceneRemove, onTextSelectionConsumed: props.onTextSelectionRemove,
  }), [props.loreReferences, props.onLoreReferenceRemove, props.onReferenceRemove, props.onStyleSceneRemove, props.onTextSelectionRemove, props.references, props.styleScenes, props.textSelections])

  const host = useMemo<AgentChatConversationHost>(() => ({
    chrome: props.chrome ?? 'panel', view, onViewChange: setView, sessions, sessionTransitionPending: status.pending, sessionActionsDisabled: status.pending,
    sessionRailVisible: railVisible, onSessionRailVisibleChange: setSessionRailVisible, onSwitchSession: selectSession,
    onRenameSession: handleRenameSession, onDeleteSession: handleDeleteSession,
    quickPromptScope: props.quickPromptScope, composerDraftScope: props.composerDraftScope, currentChapter: props.currentChapter, selectedFile: props.selectedFile,
    ideContext: props.ideContext, fileSuggestions: props.fileSuggestions, loreReferenceLabels: props.loreReferenceLabels, loreSuggestions: props.loreSuggestions,
    onInsertIllustration: props.onInsertIllustration, activeSubAgentSession: props.activeSubAgentSession, onSubAgentSessionOpen: props.onSubAgentSessionOpen,
    composerContext,
  }), [composerContext, handleDeleteSession, handleRenameSession, props.activeSubAgentSession, props.chrome, props.composerDraftScope, props.currentChapter, props.fileSuggestions, props.ideContext, props.loreReferenceLabels, props.loreSuggestions, props.onInsertIllustration, props.onSubAgentSessionOpen, props.quickPromptScope, props.selectedFile, railVisible, selectSession, sessions, setSessionRailVisible, status.pending, view])
  const emptyImagePresets = useMemo(() => [], [])

  const mountedSessions = mountedIds.map((id) => sessions.find((s) => s.id === id)).filter((s): s is WorkspaceSession => Boolean(s))
  const retry = async () => {
    setStatus((s) => ({ ...s, loading: true, error: '' }))
    try { await refreshSessions() }
    catch (err) { console.error(`[WritingAgentWorkspace] retry failed project_id=${props.projectId}`, err); setStatus((s) => ({ ...s, error: errText(err) })) }
    finally { setStatus((s) => ({ ...s, loading: false })) }
  }

  return (
    <div className="flex h-full min-h-0 min-w-0 bg-[var(--nova-bg)]">
      <div className="relative min-h-0 min-w-0 flex-1">
        {status.loading ? (
          <div role="status" className="flex h-full items-center justify-center gap-2 text-xs text-[var(--nova-text-faint)]"><LoaderCircle className="size-4 animate-spin" />{t('router.loading')}</div>
        ) : status.error || !mountedSessions.length ? (
          <div className="flex h-full flex-col items-center justify-center gap-3 px-6 text-center">
            <Bot className="size-5 text-[var(--nova-text-muted)]" />
            {status.error ? (
              <>
                <div className="text-xs text-[var(--nova-text)]">{t('chat.sessionRail.loadFailed')}</div>
                <div className="max-w-72 break-words text-[10px] text-[var(--nova-text-faint)]">{status.error}</div>
                <Button type="button" variant="outline" size="xs" onClick={() => void retry()}>{t('common.retry')}</Button>
              </>
            ) : (
              <>
                <div className="text-xs text-[var(--nova-text-faint)]">{t('chat.noSession')}</div>
                <Button type="button" variant="outline" size="sm" onClick={() => void createSession()} disabled={status.pending}><Plus data-icon="inline-start" />{t('chat.newSession')}</Button>
              </>
            )}
          </div>
        ) : mountedSessions.map((session) => {
          const active = session.id === activeSessionId
          return (
            <section key={session.id} hidden={!active} aria-hidden={!active} className="absolute inset-0 min-h-0 min-w-0">
              <AgentChatConversationTab
                page={props.page} projectId={props.projectId} projectType={props.projectType ?? 'book'} workspace={props.workspace} sessionId={session.id}
                syncRevision={`${session.updated_at}:${session.message_count}:${session.running ? 'running' : 'idle'}`} draft={session.draft} active={props.active !== false && active}
                composerSettings={props.composerSettings} tellers={props.tellers} imagePresets={props.imagePresets || emptyImagePresets} onCreateSession={createSession}
                onBranchSession={handleBranchSession}
                reviewFeedback={active ? props.reviewFeedback : null} onReviewFeedbackOpen={active ? props.onReviewFeedbackOpen : undefined}
                onReviewFeedbackRemove={active ? props.onReviewFeedbackRemove : undefined} onReviewFeedbackSubmitted={active ? props.onReviewFeedbackSubmitted : undefined}
                onReviewFeedbackSubmissionFailed={active ? props.onReviewFeedbackSubmissionFailed : undefined} onOpenChangeReview={props.onOpenChangeReview}
                onWorkspaceChanged={handleWorkspaceChanged} onRunningChange={handleRunningChange}
                onDraftCommitted={session.draft ? (msg) => commitDraftForSession(session.id, msg) : undefined}
                onConversationStateChange={active ? props.onConversationStateChange : undefined} pendingAction={active ? props.pendingAction : null}
                onPendingActionConsumed={active ? props.onPendingActionConsumed : undefined} messageTransform={props.messageTransform} host={host}
              />
            </section>
          )
        })}
      </div>
      {railVisible ? <WritingSessionRail sessions={sessions} activeSessionId={activeSessionId} onSwitch={selectSession} onVisibleChange={setSessionRailVisible} /> : null}
    </div>
  )
}

function WritingSessionRail({ sessions, activeSessionId, onSwitch, onVisibleChange }: {
  sessions: WorkspaceSession[]; activeSessionId: string; onSwitch: (id: string) => void; onVisibleChange: (v: boolean) => void
}) {
  const { t } = useTranslation()
  const now = useSessionTimeNow()
  return (
    <nav aria-label={t('chat.sessionRail.label')} className="flex h-full w-44 max-w-full shrink-0 flex-col overflow-hidden border-l border-[var(--nova-border)] bg-[var(--nova-surface-2)] max-lg:hidden">
      <div className="flex h-9 shrink-0 items-center gap-2 border-b border-[var(--nova-border)] px-2">
        <span className="min-w-0 flex-1 truncate text-[11px] font-medium text-[var(--nova-text-muted)]">{t('chat.view.sessions')}</span>
        <SessionRailToggle visible onVisibleChange={onVisibleChange} />
      </div>
      <div className="min-h-0 min-w-0 flex-1 overflow-x-hidden overflow-y-auto p-1.5">
        <div className="flex w-full min-w-0 flex-col gap-0.5">
          {sessions.map((s) => {
            const title = s.title || t('chat.untitledSession')
            const ts = s.updated_at || s.created_at
            return (
              <button key={s.id} type="button" onClick={() => onSwitch(s.id)} aria-current={s.id === activeSessionId ? 'page' : undefined}
                aria-label={t('chat.sessionRail.switchWithStatus', { title, status: t(s.running ? 'chat.sessionRail.running' : 'chat.sessionRail.idle') })}
                data-running={s.running ? 'true' : 'false'} title={title}
                className={cn(
                  'grid h-8 w-full min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-2 overflow-hidden rounded-[var(--nova-radius)] px-2 text-left text-xs outline-none transition-colors focus-visible:ring-2 focus-visible:ring-[var(--nova-accent)]',
                  s.id === activeSessionId ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]',
                )}>
                <span className="min-w-0 truncate">{title}</span>
                <time dateTime={ts} title={formatDateTime(ts)} className="text-[10px] tabular-nums text-[var(--nova-text-faint)]">{formatCompactSessionTime(ts, now)}</time>
              </button>
            )
          })}
        </div>
      </div>
    </nav>
  )
}

export const readWritingSessionRailVisibility = () => typeof window !== 'undefined' && window.localStorage.getItem(WRITING_SESSION_RAIL_STORAGE_KEY) === 'true'
export const writeWritingSessionRailVisibility = (visible: boolean) => { if (typeof window !== 'undefined') window.localStorage.setItem(WRITING_SESSION_RAIL_STORAGE_KEY, String(visible)) }
