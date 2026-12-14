import { WRITING_AGENT_INIT_EVENT } from '@/features/onboarding/events'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Bot, LoaderCircle, Plus } from 'lucide-react'
import { nanoid } from 'nanoid'
import { useTranslation } from 'react-i18next'
import { formatDateTime } from '@/i18n'
import { cn } from '@/lib/utils'
import { toast } from '@/lib/toast'
import { Button } from '@/components/ui/button'
import type { AgentPanelProps, AgentPanelView } from '@/components/Chat/AgentPanel'
import { formatCompactSessionTime, useSessionTimeNow } from '@/components/Chat/session-time'
import { SessionRailToggle } from '@/components/Chat/SessionRailToggle'
import type { SessionSummary } from '@/lib/api'
import {
  AgentChatConversationTab,
  type AgentChatConversationHost,
  type AgentChatPendingAction,
  type AgentChatConversationState,
} from './AgentChatConversationTab'
import {
  createAgentChatSession, deleteAgentChatSession, AGENT_CHAT_PROJECT_UPDATED_EVENT,
  getAgentChatProjects, renameAgentChatSession, type AgentChatSession, type AgentChatProjectType,
} from './api'
import { readAgentChatActiveSession, writeAgentChatActiveSession } from './session-preferences'
import { draftSessionTitle } from './tab-state'

export const WRITING_SESSION_RAIL_STORAGE_KEY = 'nova.writingAgent.sessionRailVisible.v1'

type RequiredWorkspaceProps = Pick<AgentPanelProps,
  | 'projectId' | 'workspace' | 'composerSettings' | 'tellers' | 'selectedFile'
  | 'references' | 'loreReferences' | 'loreReferenceLabels' | 'loreSuggestions'
  | 'styleScenes' | 'textSelections' | 'fileSuggestions'
  | 'onReferenceRemove' | 'onLoreReferenceRemove' | 'onStyleSceneRemove' | 'onTextSelectionRemove'
>

export type WritingAgentWorkspaceProps = RequiredWorkspaceProps & Partial<AgentPanelProps> & {
  projectType?: AgentChatProjectType
  activeSessionPreferenceScope?: string
  pendingAction?: AgentChatPendingAction | null
  onPendingActionConsumed?: (id: string) => void
  messageTransform?: (message: string) => string
  onSettled?: () => void
  onConversationStateChange?: (state: AgentChatConversationState) => void
}

type WorkspaceSession = AgentChatSession & { draft?: boolean; pendingTitle?: string }

const sortSessions = (sessions: WorkspaceSession[]) =>
  [...sessions].sort((a, b) => Date.parse(b.updated_at || b.created_at || '') - Date.parse(a.updated_at || a.created_at || ''))

const firstAvailableSession = (sessions: WorkspaceSession[], ...preferredIds: Array<string | undefined>) =>
  preferredIds.find((id) => id && sessions.some((s) => s.id === id)) || sessions.find((s) => s.active)?.id || sessions[0]?.id || ''

const errorMessage = (error: unknown) => (error instanceof Error ? error.message : String(error))

/**
 * Project-scoped Writing Agent host. Every mounted conversation owns an immutable transport,
 * so changing the visible session never aborts a background run in the same Book.
 */
export function WritingAgentWorkspace(props: WritingAgentWorkspaceProps) {
  const { t } = useTranslation()
  const scope = props.activeSessionPreferenceScope ?? ''
  const [sessions, setSessions] = useState<WorkspaceSession[]>([])
  const [activeSessionId, setActiveSessionId] = useState('')
  const [mountedSessionIds, setMountedSessionIds] = useState<string[]>([])
  const [view, setView] = useState<AgentPanelView>('chat')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [sessionPending, setSessionPending] = useState(false)
  const [internalRailVisible, setInternalRailVisible] = useState(readWritingSessionRailVisibility)
  const railVisible = props.sessionRailVisible ?? internalRailVisible
  const pendingWritingInit = useRef<{ projectId: string; detail: { prompt?: string; autoSend?: boolean } } | null>(null)
  const sessionsRef = useRef(sessions)
  sessionsRef.current = sessions

  useEffect(() => {
    if (scope || props.active === false) return
    const retain = (event: Event) => { if (loading) pendingWritingInit.current = { projectId: props.projectId, detail: (event as CustomEvent).detail } }
    window.addEventListener(WRITING_AGENT_INIT_EVENT, retain)
    return () => window.removeEventListener(WRITING_AGENT_INIT_EVENT, retain)
  }, [scope, loading, props.active, props.projectId])

  useEffect(() => {
    if (loading || !activeSessionId || props.active === false) return
    const pending = pendingWritingInit.current
    if (!pending || pending.projectId !== props.projectId) return
    pendingWritingInit.current = null
    window.dispatchEvent(new CustomEvent(WRITING_AGENT_INIT_EVENT, { detail: pending.detail }))
  }, [activeSessionId, loading, props.active, props.projectId])

  const storeActiveSession = useCallback((id: string) => writeAgentChatActiveSession(props.projectId, id, scope), [scope, props.projectId])

  const commitSessions = useCallback((next: WorkspaceSession[]) => {
    sessionsRef.current = next
    setSessions(next)
  }, [])

  const activateSession = useCallback((id: string) => {
    setActiveSessionId(id)
    setMountedSessionIds((cur) => (cur.includes(id) ? cur : [...cur, id]))
    setView('chat')
    storeActiveSession(id)
  }, [storeActiveSession])

  const selectSession = useCallback((sessionId: string) => {
    if (sessionId && sessionsRef.current.some((s) => s.id === sessionId)) activateSession(sessionId)
  }, [activateSession])

  const refreshSessions = useCallback(async () => {
    const project = (await getAgentChatProjects(props.projectId)).find((c) => c.id === props.projectId)
    if (!project) throw new Error(`Writing Agent Project is unavailable: ${props.projectId}`)
    const persistedIDs = new Set(project.sessions.map((s) => s.id))
    const pending = sessionsRef.current.filter((s) => (s.draft || s.pendingTitle !== undefined) && !persistedIDs.has(s.id))
    const nextSessions = sortSessions([...pending, ...project.sessions])
    commitSessions(nextSessions)
    const stored = readAgentChatActiveSession(props.projectId, scope)
    setActiveSessionId((current) => {
      const next = firstAvailableSession(nextSessions, current, stored, props.activeSessionId)
      if (next) storeActiveSession(next)
      return next
    })
    setMountedSessionIds((current) => {
      const available = new Set(nextSessions.map((s) => s.id))
      const selected = firstAvailableSession(nextSessions, activeSessionId, stored, props.activeSessionId)
      return [...new Set([...current.filter((id) => available.has(id)), ...nextSessions.filter((s) => s.running).map((s) => s.id), selected].filter(Boolean))]
    })
    setError('')
    return nextSessions
  }, [activeSessionId, commitSessions, props.activeSessionId, props.projectId, scope, storeActiveSession])

  const createDraftSession = useCallback((title = '') => {
    const existing = sessionsRef.current.find((s) => s.draft)
    if (existing) { selectSession(existing.id); return existing }
    const now = new Date().toISOString()
    const draft: WorkspaceSession = { id: `s-${nanoid()}`, title: title.trim() || t('chat.newSession'), created_at: now, updated_at: now, message_count: 0, running: false, active: false, draft: true }
    commitSessions(sortSessions([draft, ...sessionsRef.current]))
    activateSession(draft.id)
    return draft
  }, [activateSession, commitSessions, selectSession, t])

  useEffect(() => {
    let cancelled = false
    setLoading(true); setError(''); commitSessions([]); setActiveSessionId(''); setMountedSessionIds([])
    if (!props.projectId.trim()) return () => { cancelled = true }
    void refreshSessions()
      .then((next) => { if (!cancelled && next.length === 0) createDraftSession() })
      .catch((err) => {
        if (cancelled) return
        console.error(`[WritingAgentWorkspace] loading Book conversations failed project_id=${props.projectId} error=${errorMessage(err)}`, err)
        setError(errorMessage(err))
      })
      .finally(() => { if (!cancelled) setLoading(false) })
    return () => { cancelled = true }
  }, [scope, props.projectId]) // Reset mounted transports when project or surface scope changes.

  useEffect(() => {
    const onUpdated = (event: Event) => {
      if ((event as CustomEvent<{ projectId?: string }>).detail?.projectId !== props.projectId) return
      void refreshSessions().catch((err) => console.error(`[WritingAgentWorkspace] refreshing updated conversation failed project_id=${props.projectId} error=${errorMessage(err)}`, err))
    }
    window.addEventListener(AGENT_CHAT_PROJECT_UPDATED_EVENT, onUpdated)
    return () => window.removeEventListener(AGENT_CHAT_PROJECT_UPDATED_EVENT, onUpdated)
  }, [props.projectId, refreshSessions])

  const createSession = useCallback(async (title?: string, customAgentId?: string) => {
    if (sessionPending) return
    if (customAgentId === undefined) { createDraftSession(title); return }
    setSessionPending(true)
    try {
      const created = await createAgentChatSession(props.projectId, title ?? '', customAgentId)
      commitSessions(sortSessions([created, ...sessionsRef.current.filter((s) => s.id !== created.id && !(s.draft && s.id === activeSessionId))]))
      activateSession(created.id)
    } catch (err) {
      console.error(`[WritingAgentWorkspace] creating Book conversation failed project_id=${props.projectId} error=${errorMessage(err)}`, err)
      toast.error(t('chat.sessionRail.createFailed'), { description: errorMessage(err) })
    } finally { setSessionPending(false) }
  }, [activateSession, activeSessionId, commitSessions, createDraftSession, props.projectId, sessionPending, t])

  const openBranchedSession = useCallback((branched: AgentChatSession) => {
    commitSessions(sortSessions([branched, ...sessionsRef.current.filter((s) => s.id !== branched.id)]))
    activateSession(branched.id)
  }, [activateSession, commitSessions])

  const renameSession = useCallback(async (sessionId: string, title: string) => {
    const target = sessionsRef.current.find((s) => s.id === sessionId)
    if (!target?.draft) await renameAgentChatSession(props.projectId, sessionId, title)
    commitSessions(sessionsRef.current.map((s) => (s.id === sessionId ? { ...s, title } : s)))
  }, [commitSessions, props.projectId])

  const deleteSession = useCallback(async (sessionId: string) => {
    const target = sessionsRef.current.find((s) => s.id === sessionId)
    if (!target || target.running || sessionsRef.current.length <= 1) return
    if (!target.draft) await deleteAgentChatSession(props.projectId, sessionId)
    const remaining = sessionsRef.current.filter((s) => s.id !== sessionId)
    commitSessions(remaining)
    setMountedSessionIds((cur) => cur.filter((id) => id !== sessionId))
    if (activeSessionId === sessionId) {
      const next = remaining[0]?.id || ''
      setActiveSessionId(next)
      if (next) storeActiveSession(next)
    }
  }, [activeSessionId, commitSessions, props.projectId, storeActiveSession])

  const commitDraftSession = useCallback((sessionId: string, message: string) => {
    const title = draftSessionTitle(message)
    commitSessions(sessionsRef.current.map((s) => (
      s.id === sessionId ? { ...s, draft: undefined, title: title || s.title, pendingTitle: title, updated_at: new Date().toISOString(), message_count: Math.max(s.message_count, 1) } : s
    )))
    storeActiveSession(sessionId)
  }, [commitSessions, storeActiveSession])

  const handleRunningChange = useCallback((_projectId: string, sessionId: string, running: boolean | null) => {
    if (running === null) return
    const settled = Boolean(sessionsRef.current.find((s) => s.id === sessionId)?.running && !running)
    commitSessions(sessionsRef.current.map((s) => (s.id === sessionId ? { ...s, running } : s)))
    if (settled) {
      props.onSettled?.()
      void refreshSessions().catch((err) => console.error(`[WritingAgentWorkspace] refreshing settled conversation failed project_id=${props.projectId} session_id=${sessionId} error=${errorMessage(err)}`, err))
    }
  }, [commitSessions, props.onSettled, props.projectId, refreshSessions])

  const setSessionRailVisible = useCallback((visible: boolean) => {
    if (props.onSessionRailVisibleChange) { props.onSessionRailVisibleChange(visible); return }
    setInternalRailVisible(visible)
    writeWritingSessionRailVisibility(visible)
  }, [props.onSessionRailVisibleChange])

  const retrySessions = useCallback(async () => {
    setLoading(true); setError('')
    try { await refreshSessions() }
    catch (err) { console.error(`[WritingAgentWorkspace] retrying Book conversations failed project_id=${props.projectId} error=${errorMessage(err)}`, err); setError(errorMessage(err)) }
    finally { setLoading(false) }
  }, [props.projectId, refreshSessions])

  const host = useMemo<AgentChatConversationHost>(() => ({
    chrome: props.chrome ?? 'panel', view, onViewChange: setView, sessions,
    sessionTransitionPending: sessionPending, sessionActionsDisabled: sessionPending,
    sessionRailVisible: railVisible, onSessionRailVisibleChange: setSessionRailVisible,
    onSwitchSession: selectSession, onRenameSession: renameSession, onDeleteSession: deleteSession,
    quickPromptScope: props.quickPromptScope, composerDraftScope: props.composerDraftScope,
    currentChapter: props.currentChapter, selectedFile: props.selectedFile, ideContext: props.ideContext,
    fileSuggestions: props.fileSuggestions, loreReferenceLabels: props.loreReferenceLabels,
    loreSuggestions: props.loreSuggestions, onInsertIllustration: props.onInsertIllustration,
    activeSubAgentSession: props.activeSubAgentSession, onSubAgentSessionOpen: props.onSubAgentSessionOpen,
    composerContext: {
      references: props.references, loreReferences: props.loreReferences, styleScenes: props.styleScenes, textSelections: props.textSelections,
      onReferenceConsumed: props.onReferenceRemove, onLoreReferenceConsumed: props.onLoreReferenceRemove,
      onStyleSceneConsumed: props.onStyleSceneRemove, onTextSelectionConsumed: props.onTextSelectionRemove,
    },
  }), [
    deleteSession, props.activeSubAgentSession, props.chrome, props.composerDraftScope, props.currentChapter,
    props.fileSuggestions, props.ideContext, props.loreReferenceLabels, props.loreReferences, props.loreSuggestions,
    props.onInsertIllustration, props.onLoreReferenceRemove, props.onReferenceRemove, props.onStyleSceneRemove,
    props.onSubAgentSessionOpen, props.onTextSelectionRemove, props.quickPromptScope, props.references,
    props.selectedFile, props.styleScenes, props.textSelections, railVisible, renameSession, selectSession,
    sessionPending, sessions, setSessionRailVisible, view,
  ])

  const mountedSessions = mountedSessionIds.map((id) => sessions.find((s) => s.id === id)).filter((s): s is WorkspaceSession => Boolean(s))
  useEffect(() => { if (!activeSessionId) props.onConversationStateChange?.({ sessionId: '', messages: [], isStreaming: false }) }, [activeSessionId, props.onConversationStateChange])

  return (
    <div className="flex h-full min-h-0 min-w-0 bg-[var(--nova-bg)]">
      <div className="relative min-h-0 min-w-0 flex-1">
        {loading ? (
          <div role="status" className="flex h-full items-center justify-center gap-2 text-xs text-[var(--nova-text-faint)]">
            <LoaderCircle className="size-4 animate-spin" />{t('router.loading')}
          </div>
        ) : error ? (
          <div className="flex h-full flex-col items-center justify-center gap-3 px-6 text-center">
            <Bot className="size-5 text-[var(--nova-text-muted)]" />
            <div className="text-xs text-[var(--nova-text)]">{t('chat.sessionRail.loadFailed')}</div>
            <div className="max-w-72 break-words text-[10px] text-[var(--nova-text-faint)]">{error}</div>
            <Button type="button" variant="outline" size="xs" onClick={() => void retrySessions()}>{t('common.retry')}</Button>
          </div>
        ) : mountedSessions.length === 0 ? (
          <div className="flex h-full flex-col items-center justify-center gap-3 px-6 text-center">
            <Bot className="size-5 text-[var(--nova-text-muted)]" />
            <div className="text-xs text-[var(--nova-text-faint)]">{t('chat.noSession')}</div>
            <Button type="button" variant="outline" size="sm" onClick={() => void createSession()} disabled={sessionPending}>
              <Plus data-icon="inline-start" />{t('chat.newSession')}
            </Button>
          </div>
        ) : mountedSessions.map((session) => {
          const active = session.id === activeSessionId
          return (
            <section key={session.id} hidden={!active} aria-hidden={!active} className="absolute inset-0 min-h-0 min-w-0">
              <AgentChatConversationTab
                page={props.page} onCreateSession={createSession} onBranchSession={openBranchedSession}
                projectId={props.projectId} projectType={props.projectType ?? 'book'} workspace={props.workspace}
                sessionId={session.id} syncRevision={`${session.updated_at}:${session.message_count}:${session.running ? 'running' : 'idle'}`}
                draft={session.draft} active={props.active !== false && active} composerSettings={props.composerSettings}
                tellers={props.tellers} imagePresets={props.imagePresets || []}
                reviewFeedback={active ? props.reviewFeedback : null}
                onReviewFeedbackOpen={active ? props.onReviewFeedbackOpen : undefined}
                onReviewFeedbackRemove={active ? props.onReviewFeedbackRemove : undefined}
                onReviewFeedbackSubmitted={active ? props.onReviewFeedbackSubmitted : undefined}
                onReviewFeedbackSubmissionFailed={active ? props.onReviewFeedbackSubmissionFailed : undefined}
                onOpenChangeReview={props.onOpenChangeReview}
                onWorkspaceChanged={(_workspace, paths) => props.onWorkspaceChanged?.(paths)}
                onRunningChange={handleRunningChange}
                onDraftCommitted={(message) => commitDraftSession(session.id, message)}
                onConversationStateChange={active ? props.onConversationStateChange : undefined}
                pendingAction={active ? props.pendingAction : null}
                onPendingActionConsumed={active ? props.onPendingActionConsumed : undefined}
                messageTransform={props.messageTransform} host={host}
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
  sessions: SessionSummary[]; activeSessionId: string; onSwitch: (sessionId: string) => void | Promise<void>; onVisibleChange: (visible: boolean) => void
}) {
  const { t } = useTranslation()
  const now = useSessionTimeNow()
  return (
    <nav aria-label={t('chat.sessionRail.label')} className="flex h-full w-44 max-w-full shrink-0 flex-col overflow-hidden border-l border-[var(--nova-border)] bg-[var(--nova-surface-2)] max-lg:hidden">
      <div className="flex h-9 shrink-0 items-center gap-2 border-b border-[var(--nova-border)] px-2">
        <span className="min-w-0 flex-1 truncate text-[11px] font-medium text-[var(--nova-text-muted)]">{t('chat.view.sessions')}</span>
        <SessionRailToggle visible onVisibleChange={onVisibleChange} />
      </div>
      <div className="min-h-0 min-w-0 flex-1 overflow-x-hidden overflow-y-auto">
        <div className="flex w-full min-w-0 flex-col gap-0.5 p-1.5">
          {sessions.map((session) => {
            const title = session.title || t('chat.untitledSession')
            const active = session.id === activeSessionId
            const timestamp = session.updated_at || session.created_at
            return (
              <button
                key={session.id}
                type="button"
                onClick={() => void onSwitch(session.id)}
                aria-current={active ? 'page' : undefined}
                aria-label={t('chat.sessionRail.switchWithStatus', { title, status: t(session.running ? 'chat.sessionRail.running' : 'chat.sessionRail.idle') })}
                data-running={session.running ? 'true' : 'false'}
                title={title}
                className={cn(
                  'grid h-8 w-full min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-2 overflow-hidden rounded-[var(--nova-radius)] px-2 text-left text-xs outline-none transition-colors focus-visible:ring-2 focus-visible:ring-[var(--nova-accent)]',
                  active ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]',
                )}
              >
                <span className="min-w-0 truncate">{title}</span>
                <time dateTime={timestamp} title={formatDateTime(timestamp)} className="text-[10px] tabular-nums text-[var(--nova-text-faint)]">
                  {formatCompactSessionTime(timestamp, now)}
                </time>
              </button>
            )
          })}
        </div>
      </div>
    </nav>
  )
}

export function readWritingSessionRailVisibility() {
  return typeof window !== 'undefined' && window.localStorage.getItem(WRITING_SESSION_RAIL_STORAGE_KEY) === 'true'
}

export function writeWritingSessionRailVisibility(visible: boolean) {
  if (typeof window !== 'undefined') window.localStorage.setItem(WRITING_SESSION_RAIL_STORAGE_KEY, String(visible))
}
