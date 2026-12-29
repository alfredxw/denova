import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import { GLOBAL_SETTINGS_TARGET, subscribeSettingsTarget } from '@/features/settings/query'
import { toast } from '@/lib/toast'
import type { AgentChatPendingAction } from './AgentChatConversationTab'
import { AGENT_CHAT_PROJECT_UPDATED_EVENT, createAgentChatSession, deleteAgentChatSession, getAgentChatActivity, getAgentChatProjects, renameAgentChatSession, type AgentChatHistoryItem, type AgentChatProject, type AgentChatSession } from './api'
import { clearConversationState } from './conversation-state-store'
import { AGENT_CHAT_SESSION_NAVIGATION_EVENT, completeAgentChatSessionNavigation, pendingAgentChatSessionNavigation, type AgentChatSessionNavigationTarget } from './session-navigation'
import {
  appendTab, createTabId, emptyProjectTabState, moveTab, nextActiveTabId, persistWorkbenchState,
  projectSidebarActivities, readStoredWorkbenchState, reconcileWorkbenchProjects, sessionKey, setTabPinned,
  setTabTitle, setTerminalTabTitle, tabKey, tabsInGroup, type AgentChatProjectTabState,
  type AgentChatSidebarActivity, type AgentChatWorkbenchState,
} from './tab-state'
import { closeTerminalSession, getTerminalRuntimeStatus, type TerminalSessionInfo } from './terminal/api'
import { terminalTabLabel, type AgentChatTerminalStatus } from './terminal/api'
import { AGENT_CHAT_GROUP_IDS, agentChatPageIdsForProjectType, type AgentChatGroupId, type AgentChatPageId, type AgentChatTab, type TerminalCommandProfile, type TerminalProfileId } from './types'

const terminalTabSessions = (wb: AgentChatWorkbenchState) => new Map(
  Object.values(wb.projects).flatMap((s) => s.tabs.filter((t) => t.kind === 'terminal').map((t) => [t.id, t.terminalSessionId] as const)),
)
const openAgentBindings = (wb: AgentChatWorkbenchState) => new Set(
  Object.entries(wb.projects).flatMap(([pid, s]) => s.tabs.filter((t) => t.kind === 'agent').map((t) => sessionKey(pid, t.sessionId))),
)

const WORKBENCH_FOCUS_REFRESH_COOLDOWN_MS = 30_000

/** Owns AgentChat projects, persisted tab layout, draft flushing, terminal PTY lifecycle, and session navigation. */
export function useAgentChatWorkbench(onFlushHandlerChange?: (handler: EditorFlushHandler | null) => void, active = true) {
  const { t } = useTranslation()
  const [projects, setProjects] = useState<AgentChatProject[]>([])
  const [projectsLoading, setProjectsLoading] = useState(true)
  const [projectsError, setProjectsError] = useState('')
  const [workbench, setWorkbench] = useState(readStoredWorkbenchState)
  const [mountedTabKeys, setMountedTabKeys] = useState<ReadonlySet<string>>(() => new Set())
  const [liveRunning, setLiveRunning] = useState<ReadonlySet<string>>(() => new Set())
  const [terminalStatuses, setTerminalStatuses] = useState<ReadonlyMap<string, AgentChatTerminalStatus>>(() => new Map())
  const [terminalCommands, setTerminalCommands] = useState<TerminalCommandProfile[]>([])
  const [syncSignals, setSyncSignals] = useState<ReadonlyMap<string, number>>(() => new Map())
  const [pendingActions, setPendingActions] = useState<ReadonlyMap<string, AgentChatPendingAction>>(() => new Map())

  const wbRef = useRef(workbench); wbRef.current = workbench
  const projectsRef = useRef(projects); projectsRef.current = projects
  const mountedRef = useRef(mountedTabKeys); mountedRef.current = mountedTabKeys
  const liveRef = useRef<ReadonlySet<string>>(new Set())
  const flushRef = useRef(new Map<string, EditorFlushHandler>())
  const life = useRef({ mounted: false, refreshSeq: 0, lastRefreshAt: 0, reconciled: false, closedTerms: new Set<string>(), prevTerms: new Map<string, string | undefined>(), releasing: new Set<string>() })

  const updateProject = useCallback((projectID: string, updater: (s: AgentChatProjectTabState) => AgentChatProjectTabState | null, opts?: { activate?: boolean; create?: boolean }) => {
    setWorkbench((cur) => {
      const existing = cur.projects[projectID]
      if (!existing && !opts?.create) return cur
      const state = existing ?? emptyProjectTabState()
      const next = updater(state)
      if (!next || (next === state && (!opts?.activate || cur.activeProjectId === projectID))) return cur
      return { activeProjectId: opts?.activate ? projectID : cur.activeProjectId, projects: { ...cur.projects, [projectID]: next } }
    })
  }, [])
  const patchProjectTabs = useCallback((projectID: string, mapTab: (tab: AgentChatTab) => AgentChatTab) => updateProject(projectID, (s) => ({ ...s, tabs: s.tabs.map(mapTab) })), [updateProject])

  const applyReconciledProjects = useCallback((next: AgentChatProject[]) => {
    setProjects(next)
    setWorkbench((cur) => { const rec = reconcileWorkbenchProjects(cur, next); return { ...rec, activeProjectId: rec.activeProjectId || next.find((p) => p.current)?.id || next[0]?.id || '' } })
  }, [])

  const refreshProjects = useCallback(async (): Promise<AgentChatProject[] | null> => {
    const seq = ++life.current.refreshSeq
    try {
      const next = await getAgentChatProjects()
      if (life.current.refreshSeq !== seq) return null
      applyReconciledProjects(next); setProjectsError('')
      const open = openAgentBindings(wbRef.current)
      const retained = new Set([...liveRef.current].filter((k) => open.has(k)))
      if (retained.size !== liveRef.current.size) { liveRef.current = retained; setLiveRunning(retained) }
      return next
    } catch (error) {
      if (life.current.refreshSeq !== seq) return null
      console.error('[AgentChatView] loading projects failed', { error })
      setProjectsError(error instanceof Error ? error.message : String(error))
      return null
    } finally { if (life.current.refreshSeq === seq) setProjectsLoading(false) }
  }, [applyReconciledProjects])

  const releaseTerminal = useCallback((sessionId: string, context: Record<string, unknown>) => {
    if (life.current.releasing.has(sessionId)) return
    life.current.releasing.add(sessionId)
    void closeTerminalSession(sessionId).catch((error) => console.warn('[useAgentChatWorkbench] releasing terminal session failed', { ...context, sessionId, error }))
      .finally(() => { life.current.releasing.delete(sessionId) })
  }, [])

  useEffect(() => {
    life.current.mounted = true
    return () => { life.current.mounted = false }
  }, [])

  useEffect(() => {
    const onProjectUpdated = () => {
      life.current.lastRefreshAt = 0
      if (active) {
        life.current.lastRefreshAt = Date.now()
        void refreshProjects()
      }
    }
    window.addEventListener(AGENT_CHAT_PROJECT_UPDATED_EVENT, onProjectUpdated)
    return () => window.removeEventListener(AGENT_CHAT_PROJECT_UPDATED_EVENT, onProjectUpdated)
  }, [active, refreshProjects])

  useEffect(() => {
    if (!active) return
    const now = Date.now()
    if (life.current.lastRefreshAt === 0 || now - life.current.lastRefreshAt >= WORKBENCH_FOCUS_REFRESH_COOLDOWN_MS) {
      life.current.lastRefreshAt = now
      void refreshProjects()
    }
    const onVisible = () => {
      if (document.visibilityState !== 'visible') return
      const ts = Date.now()
      if (ts - life.current.lastRefreshAt < WORKBENCH_FOCUS_REFRESH_COOLDOWN_MS) return
      life.current.lastRefreshAt = ts
      void refreshProjects()
    }
    window.addEventListener('focus', onVisible); document.addEventListener('visibilitychange', onVisible)
    return () => { window.removeEventListener('focus', onVisible); document.removeEventListener('visibilitychange', onVisible) }
  }, [active, refreshProjects])

  useEffect(() => {
    if (!projectsLoading) persistWorkbenchState(workbench)
    const current = terminalTabSessions(workbench)
    for (const [tabId, sid] of life.current.prevTerms) if (!current.has(tabId)) { life.current.closedTerms.add(tabId); if (sid) releaseTerminal(sid, { tabId, reason: 'owner_removed' }) }
    life.current.prevTerms = current
  }, [projectsLoading, releaseTerminal, workbench])

  useEffect(() => {
    if (projectsLoading || life.current.reconciled) return
    life.current.reconciled = true
    void getTerminalRuntimeStatus().then((runtime) => {
      const tabs = terminalTabSessions(readStoredWorkbenchState())
      const owned = new Set([...tabs.values()].filter((id): id is string => Boolean(id)))
      const orphaned = runtime.sessions.filter((s) => s.attached === 0 && !owned.has(s.id) && !tabs.has(s.owner_tab_id))
      if (orphaned.length) console.info('[useAgentChatWorkbench] releasing orphaned terminal sessions', { count: orphaned.length, sessionIds: orphaned.map((s) => s.id) })
      for (const s of orphaned) releaseTerminal(s.id, { ownerTabId: s.owner_tab_id, reason: 'startup_reconciliation' })
    }).catch((error) => console.warn('[useAgentChatWorkbench] terminal reconciliation failed', { error }))
  }, [projectsLoading, releaseTerminal])

  useEffect(() => {
    const load = () => { void getTerminalRuntimeStatus().then((r) => setTerminalCommands(r.commands ?? [])).catch((error) => console.warn('[useAgentChatWorkbench] loading terminal commands failed', { error })) }
    load(); return subscribeSettingsTarget(GLOBAL_SETTINGS_TARGET, load)
  }, [])

  useEffect(() => {
    if (projectsLoading) return
    const cur = mountedRef.current
    const missing: string[] = []
    const collect = (pid: string, tid: string) => { const k = tabKey(pid, tid); if (!cur.has(k) && !missing.includes(k)) missing.push(k) }
    const active = workbench.projects[workbench.activeProjectId]
    if (active?.activeTabIds.primary) collect(workbench.activeProjectId, active.activeTabIds.primary)
    if (active?.secondaryVisible && active.activeTabIds.secondary) collect(workbench.activeProjectId, active.activeTabIds.secondary)
    for (const p of projects) {
      const running = new Set(p.sessions.filter((s) => s.running).map((s) => s.id))
      if (running.size) for (const tab of workbench.projects[p.id]?.tabs ?? []) if (tab.kind === 'agent' && running.has(tab.sessionId)) collect(p.id, tab.id)
    }
    if (missing.length) setMountedTabKeys((prev) => (missing.every((k) => prev.has(k)) ? prev : new Set([...prev, ...missing])))
  }, [projects, projectsLoading, workbench.activeProjectId, workbench.projects])

  const registerTabFlushHandler = useCallback((pid: string, tid: string, h: EditorFlushHandler | null) => {
    const k = tabKey(pid, tid); if (h) flushRef.current.set(k, h); else flushRef.current.delete(k)
  }, [])
  const flushTabDrafts = useCallback(async (keys?: ReadonlySet<string>): Promise<boolean> => {
    for (const [k, flush] of flushRef.current) if (!keys || keys.has(k)) { try { if (!(await flush())) return false } catch (error) { console.error('[AgentChatView] flushing tab draft failed', { key: k, error }); return false } }
    return true
  }, [])
  const flushProjectDrafts = useCallback((pid: string) => flushTabDrafts(new Set((wbRef.current.projects[pid]?.tabs ?? []).map((tab) => tabKey(pid, tab.id)))), [flushTabDrafts])
  useEffect(() => { onFlushHandlerChange?.(flushTabDrafts); return () => onFlushHandlerChange?.(null) }, [flushTabDrafts, onFlushHandlerChange])

  const openTab = useCallback((tab: AgentChatTab) => {
    const mountedID = appendTab((wbRef.current.projects[tab.projectId] ?? emptyProjectTabState()).tabs, tab).activeId
    updateProject(tab.projectId, (state) => {
      const appended = appendTab(state.tabs, tab)
      const group = appended.tabs.find((i) => i.id === appended.activeId)?.group ?? tab.group
      const prevGroup = state.tabs.find((i) => i.id === appended.activeId)?.group ?? group
      const activeTabIds = { ...state.activeTabIds, [group]: appended.activeId }
      if (prevGroup !== group && activeTabIds[prevGroup] === appended.activeId) activeTabIds[prevGroup] = nextActiveTabId(tabsInGroup(state.tabs, prevGroup), appended.activeId, appended.activeId)
      return { ...state, tabs: appended.tabs, activeTabIds, focusedGroup: group, secondaryVisible: group === 'secondary' || state.secondaryVisible }
    }, { activate: true, create: true })
    const k = tabKey(tab.projectId, mountedID)
    setMountedTabKeys((cur) => (cur.has(k) ? cur : new Set(cur).add(k)))
  }, [updateProject])

  const closeTabs = useCallback(async (projectID: string, tabIDs: string[]): Promise<boolean> => {
    if (!tabIDs.length) return true
    const closing = new Set(tabIDs)
    for (const tab of wbRef.current.projects[projectID]?.tabs ?? []) if (tab.kind === 'subagent' && closing.has(tab.parentTabId)) closing.add(tab.id)
    const closingKeys = new Set([...closing].map((id) => tabKey(projectID, id)))
    if (!(await flushTabDrafts(closingKeys))) return false
    const doomed = wbRef.current.projects[projectID]?.tabs.filter((tab) => closing.has(tab.id)) ?? []
    if (!doomed.length) return true
    for (const tab of doomed) if (tab.kind === 'terminal') { life.current.closedTerms.add(tab.id); if (tab.terminalSessionId) releaseTerminal(tab.terminalSessionId, { tabId: tab.id, reason: 'tab_closed' }) }
    updateProject(projectID, (state) => {
      const activeTabIds = { ...state.activeTabIds }
      for (const g of AGENT_CHAT_GROUP_IDS) { const aid = activeTabIds[g]; if (aid && closing.has(aid)) activeTabIds[g] = nextActiveTabId(tabsInGroup(state.tabs, g).filter((tab) => tab.id === aid || !closing.has(tab.id)), aid, aid) }
      const tabs = state.tabs.filter((tab) => !closing.has(tab.id))
      const secondaryVisible = state.secondaryVisible && tabsInGroup(tabs, 'secondary').length > 0
      return { ...state, tabs, activeTabIds, focusedGroup: secondaryVisible ? state.focusedGroup : 'primary', secondaryVisible }
    })
    closingKeys.forEach((k) => { flushRef.current.delete(k); clearConversationState(k) })
    setMountedTabKeys((cur) => new Set([...cur].filter((k) => !closingKeys.has(k))))
    return true
  }, [flushTabDrafts, releaseTerminal, updateProject])

  const activateTab = useCallback((projectID: string, group: AgentChatGroupId, tabID: string) => {
    updateProject(projectID, (s) => ({ ...s, activeTabIds: { ...s.activeTabIds, [group]: tabID }, focusedGroup: group, secondaryVisible: group === 'secondary' || s.secondaryVisible }), { activate: true, create: true })
    const k = tabKey(projectID, tabID)
    setMountedTabKeys((cur) => (cur.has(k) ? cur : new Set(cur).add(k)))
  }, [updateProject])

  const relocateTab = useCallback((projectID: string, sourceID: string, group: AgentChatGroupId, beforeID: string | null) => {
    updateProject(projectID, (s) => {
      const src = s.tabs.find((tab) => tab.id === sourceID)
      if (!src) return null
      const tabs = moveTab(s.tabs, sourceID, group, beforeID)
      return {
        ...s, tabs, focusedGroup: group, secondaryVisible: group === 'secondary' || (s.secondaryVisible && tabsInGroup(tabs, 'secondary').length > 0),
        activeTabIds: src.group === group ? s.activeTabIds : { ...s.activeTabIds, [src.group]: s.activeTabIds[src.group] === sourceID ? nextActiveTabId(tabsInGroup(s.tabs, src.group), sourceID, sourceID) : s.activeTabIds[src.group], [group]: sourceID },
      }
    })
  }, [updateProject])

  const openSessionTab = useCallback((p: AgentChatProject, s: AgentChatSession, group: AgentChatGroupId = 'primary') => openTab({ kind: 'agent', id: createTabId('agent'), projectId: p.id, workspace: p.path, group, sessionId: s.id }), [openTab])
  const openDraftSession = useCallback((p: AgentChatProject, group: AgentChatGroupId = 'primary') => { const id = createTabId('agent'); openTab({ kind: 'agent', id, projectId: p.id, workspace: p.path, group, sessionId: `s-${id}`, draft: true }) }, [openTab])
  const openProjectPage = useCallback((p: AgentChatProject, group: AgentChatGroupId, pageId: AgentChatPageId) => { if (agentChatPageIdsForProjectType(p.type).includes(pageId)) openTab({ kind: 'page', id: createTabId('page'), projectId: p.id, workspace: p.path, group, pageId }) }, [openTab])
  const openProjectFiles = useCallback((p: AgentChatProject, group: AgentChatGroupId, selectedPath?: string) => openTab({ kind: 'files', id: createTabId('files'), projectId: p.id, workspace: p.path, group, selectedPath }), [openTab])
  const openOrActivateSession = useCallback((p: AgentChatProject, s: AgentChatSession) => {
    const existing = wbRef.current.projects[p.id]?.tabs.find((tab) => tab.kind === 'agent' && tab.sessionId === s.id)
    if (existing) activateTab(p.id, existing.group, existing.id); else openSessionTab(p, s)
  }, [activateTab, openSessionTab])

  useEffect(() => {
    if (projectsLoading || pendingAgentChatSessionNavigation()) return
    const p = projectsRef.current.find((c) => c.id === workbench.activeProjectId)
    if (p && p.status === 'available' && !wbRef.current.projects[p.id]?.tabs.length) { console.info('[agent-chat] Opening default conversation draft', { projectId: p.id }); openDraftSession(p) }
  }, [openDraftSession, projectsLoading, workbench.activeProjectId])

  const sessionTitles = useMemo(() => new Map(projects.flatMap((p) => p.sessions.map((s) => [sessionKey(p.id, s.id), s.title] as const))), [projects])
  const tabTitle = useCallback((tab: AgentChatTab) => tab.customTitle || (
    tab.kind === 'agent' ? sessionTitles.get(sessionKey(tab.projectId, tab.sessionId)) || tab.pendingTitle || t('chat.untitledSession')
      : tab.kind === 'subagent' ? tab.title : tab.kind === 'terminal' ? terminalTabLabel(tab, t)
      : tab.kind === 'files' ? t('files.title') : tab.kind === 'page' ? t(`agentChat.page.${tab.pageId}`) : t('agentChat.review.tab')
  ), [sessionTitles, t])

  const isSessionRunning = useCallback((p: AgentChatProject, s: AgentChatSession) => s.running || liveRunning.has(sessionKey(p.id, s.id)), [liveRunning])
  const openBindings = useMemo(() => openAgentBindings(workbench), [workbench])
  const detachedRunning = useMemo(() => {
    const set = new Set([...liveRunning].filter((k) => !openBindings.has(k)))
    for (const p of projects) for (const s of p.sessions) { const k = sessionKey(p.id, s.id); if (isSessionRunning(p, s) && !openBindings.has(k)) set.add(k) }
    return set
  }, [isSessionRunning, liveRunning, openBindings, projects])

  useEffect(() => {
    if (!active || !detachedRunning.size) return
    let stopped = false; let pending = false
    const id = window.setInterval(() => {
      if (pending) return
      pending = true
      void getAgentChatActivity().then((bindings) => {
        if (stopped) return
        const cur = new Set(bindings.map((b) => sessionKey(b.project_id, b.session_id)).filter((k) => !openBindings.has(k)))
        if (cur.size !== detachedRunning.size || [...cur].some((k) => !detachedRunning.has(k))) return refreshProjects()
      }).catch((error) => console.warn('[useAgentChatWorkbench] refreshing detached activity failed', { error })).finally(() => { pending = false })
    }, 2_000)
    return () => { stopped = true; window.clearInterval(id) }
  }, [active, detachedRunning, openBindings, refreshProjects])

  const activitiesByProject = useMemo(() => new Map<string, readonly AgentChatSidebarActivity[]>(projects.map((project) => {
    const state = workbench.projects[project.id] ?? emptyProjectTabState()
    const runningSessionIds = new Set(project.sessions.filter((s) => isSessionRunning(project, s)).map((s) => s.id))
    for (const tab of state.tabs) if (tab.kind === 'agent' && liveRunning.has(sessionKey(project.id, tab.sessionId))) runningSessionIds.add(tab.sessionId)
    return [project.id, projectSidebarActivities({ project, state, activeProjectId: workbench.activeProjectId, runningSessionIds, terminalStatuses, tabTitle })]
  })), [isSessionRunning, liveRunning, projects, tabTitle, terminalStatuses, workbench])

  const navRef = useRef({ openOrActivateSession, openProjectFiles }); navRef.current = { openOrActivateSession, openProjectFiles }
  useEffect(() => {
    let cancelled = false
    const openTarget = async (target: AgentChatSessionNavigationTarget | null) => {
      if (!target?.projectId || !target.sessionId) return
      const snapshot = await refreshProjects()
      if (cancelled || !snapshot || pendingAgentChatSessionNavigation() !== target) return
      const project = snapshot.find((c) => c.id === target.projectId); const session = project?.sessions.find((c) => c.id === target.sessionId)
      if (!project || !session) { console.warn('[useAgentChatWorkbench] requested conversation missing', target); return }
      navRef.current.openOrActivateSession(project, session)
      const key = sessionKey(project.id, session.id); const msg = target.initialInstruction?.trim()
      if (msg) setPendingActions((cur) => new Map(cur).set(key, { id: session.id, message: msg, displayMessage: msg }))
      if (target.sourcePath) navRef.current.openProjectFiles(project, 'secondary', target.sourcePath)
      setSyncSignals((cur) => new Map(cur).set(key, (cur.get(key) ?? 0) + 1))
      completeAgentChatSessionNavigation(target)
    }
    const receive = () => { void openTarget(pendingAgentChatSessionNavigation()) }
    window.addEventListener(AGENT_CHAT_SESSION_NAVIGATION_EVENT, receive); receive()
    return () => { cancelled = true; window.removeEventListener(AGENT_CHAT_SESSION_NAVIGATION_EVENT, receive) }
  }, [refreshProjects])

  const handleRunningChange = useCallback((projectID: string, sessionId: string, running: boolean | null) => {
    const key = sessionKey(projectID, sessionId); const cur = liveRef.current; const was = cur.has(key)
    if (running === null) { if (was) void refreshProjects(); return }
    const next = new Set(cur); if (running) next.add(key); else next.delete(key)
    if (next.size !== cur.size || [...next].some((item) => !cur.has(item))) { liveRef.current = next; setLiveRunning(next) }
    if (!running && was) void refreshProjects()
  }, [refreshProjects])

  const handleTerminalStatusChange = useCallback((tabID: string, status: AgentChatTerminalStatus | null) => {
    setTerminalStatuses((cur) => {
      if ((status === null && !cur.has(tabID)) || (status !== null && cur.get(tabID) === status)) return cur
      const next = new Map(cur); if (status === null) next.delete(tabID); else next.set(tabID, status); return next
    })
  }, [])

  return {
    projects, projectsRef, setProjects, projectsLoading, projectsError, workbench, workbenchRef: wbRef, mountedTabKeys,
    terminalCommands, activitiesByProject, syncSignals, pendingActions, tabTitle, isSessionRunning,
    refreshProjects, applyReconciledProjects, patchProjectTabs, registerTabFlushHandler, flushProjectDrafts,
    openTab, closeTabs, activateTab, relocateTab, openSessionTab, openDraftSession, openProjectPage, openProjectFiles,
    openOrActivateSession, handleRunningChange, handleTerminalStatusChange, bumpRefreshSeq: () => { life.current.refreshSeq += 1 },
    selectProject: (id: string) => setWorkbench((cur) => cur.activeProjectId === id ? cur : { activeProjectId: id, projects: cur.projects[id] ? cur.projects : { ...cur.projects, [id]: emptyProjectTabState() } }),
    focusGroup: (id: string, g: AgentChatGroupId) => updateProject(id, (s) => (s.focusedGroup === g ? s : { ...s, focusedGroup: g }), { activate: true, create: true }),
    showSecondaryPane: (id: string) => updateProject(id, (s) => (s.secondaryVisible || !tabsInGroup(s.tabs, 'secondary').length ? null : { ...s, secondaryVisible: true })),
    hideSecondaryPane: (id: string) => updateProject(id, (s) => (!s.secondaryVisible ? null : { ...s, secondaryVisible: false, focusedGroup: 'primary' })),
    renameTab: (id: string, tid: string, title: string) => updateProject(id, (s) => ({ ...s, tabs: setTabTitle(s.tabs, tid, title) })),
    togglePinTab: (id: string, tid: string) => updateProject(id, (s) => ({ ...s, tabs: setTabPinned(s.tabs, tid, !s.tabs.find((tab) => tab.id === tid)?.pinned) })),
    openTerminal: (p: AgentChatProject, g: AgentChatGroupId, profileId: TerminalProfileId, profileName?: string) =>
      openTab({ kind: 'terminal', id: createTabId('terminal'), projectId: p.id, workspace: p.path, group: g, profileId, profileName, title: profileId === 'shell' ? '' : profileName || profileId }),
    openConfiguredSession: async (p: AgentChatProject, customAgentId: string, group: AgentChatGroupId = 'primary') => {
      try { const session = await createAgentChatSession(p.id, '', customAgentId); await refreshProjects(); openSessionTab(p, session, group) }
      catch (error) { console.error('[AgentChatView] creating configured conversation failed', { projectID: p.id, customAgentID: customAgentId, error }); toast.error(t('chat.sessionRail.createFailed'), { description: error instanceof Error ? error.message : String(error) }) }
    },
    bindTerminalSession: (pid: string, tid: string, session: TerminalSessionInfo) => {
      if (life.current.closedTerms.has(tid) || !wbRef.current.projects[pid]?.tabs.some((tab) => tab.kind === 'terminal' && tab.id === tid)) return false
      if (life.current.mounted) patchProjectTabs(pid, (tab) => (tab.id === tid && tab.kind === 'terminal' ? { ...tab, terminalSessionId: session.id, title: tab.title || session.title } : tab))
      return true
    },
    updateTerminalTitle: (pid: string, tid: string, title: string) => updateProject(pid, (s) => { const tabs = setTerminalTabTitle(s.tabs, tid, title); return tabs.every((tab, i) => tab === s.tabs[i]) ? null : { ...s, tabs } }),
    openSidebarActivity: (p: AgentChatProject, a: AgentChatSidebarActivity) => {
      if (a.tabId && a.group) { activateTab(p.id, a.group, a.tabId); return }
      const session = a.kind === 'agent' && a.sessionId ? p.sessions.find((c) => c.id === a.sessionId) : undefined
      if (session) openSessionTab(p, session)
      else if (a.kind === 'agent' && a.sessionId) { console.warn('[useAgentChatWorkbench] detached activity session missing', { workspace: p.path, sessionId: a.sessionId }); void refreshProjects() }
    },
    openHistorySession: (item: AgentChatHistoryItem) => {
      const p = projectsRef.current.find((c) => c.id === item.project_id)
      if (p) openOrActivateSession(p, item.session)
      else { console.warn('[useAgentChatWorkbench] history project no longer registered', { projectId: item.project_id, sessionId: item.session.id }); void refreshProjects() }
    },
    consumePendingAction: (key: string) => setPendingActions((cur) => { const next = new Map(cur); next.delete(key); return next }),
    renameSession: async (pid: string, s: AgentChatSession, title: string) => {
      try { await renameAgentChatSession(pid, s.id, title); await refreshProjects() }
      catch (error) { console.error('[AgentChatView] renaming session failed', { sessionId: s.id, error }); throw error }
    },
    deleteSession: async (pid: string, s: AgentChatSession) => {
      try { await deleteAgentChatSession(pid, s.id); await closeTabs(pid, wbRef.current.projects[pid]?.tabs.filter((tab) => tab.kind === 'agent' && tab.sessionId === s.id).map((tab) => tab.id) || []); await refreshProjects() }
      catch (error) { console.error('[AgentChatView] deleting session failed', { sessionId: s.id, error }); throw error }
    },
  }
}
