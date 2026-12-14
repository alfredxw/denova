import { useCallback, useEffect, useMemo, useState } from 'react'
import { reorderAgentChatProjects, type AgentChatProject } from './api'

export const AGENT_CHAT_SIDEBAR_SORT_MODES = ['updated', 'opened', 'manual'] as const
export type AgentChatSidebarSortMode = (typeof AGENT_CHAT_SIDEBAR_SORT_MODES)[number]

export interface AgentChatSidebarPreferences {
  sortMode: AgentChatSidebarSortMode
  pinnedProjects: string[]
  manualProjectOrder: string[]
  projectOpenedAt: Record<string, number>
}

const STORAGE_KEY = 'nova.agentchat.sidebarPreferences.v1'
const DEFAULT_PREFERENCES: AgentChatSidebarPreferences = { sortMode: 'updated', pinnedProjects: [], manualProjectOrder: [], projectOpenedAt: {} }

const isSortMode = (v: unknown): v is AgentChatSidebarSortMode => typeof v === 'string' && (AGENT_CHAT_SIDEBAR_SORT_MODES as readonly string[]).includes(v)
const uniqueStrings = (v: unknown): string[] => (Array.isArray(v) ? [...new Set(v.filter((x): x is string => typeof x === 'string' && Boolean(x)))] : [])
const projectUpdatedAt = (project: AgentChatProject) =>
  project.sessions.reduce((latest, s) => { const t = Date.parse(s.updated_at || s.created_at); return Number.isFinite(t) ? Math.max(latest, t) : latest }, 0)

function readPreferences(): AgentChatSidebarPreferences {
  if (typeof window === 'undefined') return DEFAULT_PREFERENCES
  try {
    const raw = window.localStorage.getItem(STORAGE_KEY)
    if (!raw) return DEFAULT_PREFERENCES
    const v = JSON.parse(raw) as Record<string, unknown>
    const opened = v.projectOpenedAt && typeof v.projectOpenedAt === 'object'
      ? Object.fromEntries(Object.entries(v.projectOpenedAt).flatMap(([k, n]) => (k && typeof n === 'number' && Number.isFinite(n) && n > 0 ? [[k, n]] : [])))
      : {}
    return {
      sortMode: isSortMode(v.sortMode) ? v.sortMode : 'updated',
      pinnedProjects: uniqueStrings(v.pinnedProjects),
      manualProjectOrder: uniqueStrings(v.manualProjectOrder),
      projectOpenedAt: opened,
    }
  } catch (error) {
    console.warn('[sidebar-preferences] parsing failed', { error })
    return DEFAULT_PREFERENCES
  }
}

function normalizePreferences(prefs: AgentChatSidebarPreferences, projects: AgentChatProject[]): AgentChatSidebarPreferences {
  const ids = projects.map((p) => p.id)
  const idSet = new Set(ids)
  const toID = (v: string) => projects.find((p) => p.id === v || p.path === v)?.id ?? ''
  const manual = [...new Set(prefs.manualProjectOrder.map(toID).filter((id) => idSet.has(id)))]
  if (manual.length) {
    const included = new Set(manual)
    for (const id of ids) if (!included.has(id)) manual.push(id)
  }
  return {
    ...prefs,
    pinnedProjects: [...new Set(prefs.pinnedProjects.map(toID).filter((id) => idSet.has(id)))],
    manualProjectOrder: manual,
    projectOpenedAt: Object.fromEntries(Object.entries(prefs.projectOpenedAt).flatMap(([k, v]) => { const id = toID(k); return id ? [[id, v]] : [] })),
  }
}

export function orderAgentChatProjects(projects: AgentChatProject[], prefs: AgentChatSidebarPreferences): AgentChatProject[] {
  const pinned = new Set(prefs.pinnedProjects)
  const manualRank = new Map(prefs.manualProjectOrder.map((id, i) => [id, i]))
  const fallbackRank = prefs.manualProjectOrder.length + projects.length
  const primary = prefs.sortMode === 'manual'
    ? (p: AgentChatProject) => fallbackRank - (manualRank.get(p.id) ?? fallbackRank)
    : prefs.sortMode === 'opened'
      ? (p: AgentChatProject) => prefs.projectOpenedAt[p.id] || 0
      : projectUpdatedAt
  const secondary = prefs.sortMode === 'opened' ? projectUpdatedAt : () => 0
  return projects
    .map((item, index) => ({ item, index }))
    .sort((a, b) => Number(pinned.has(b.item.id)) - Number(pinned.has(a.item.id)) || primary(b.item) - primary(a.item) || secondary(b.item) - secondary(a.item) || a.index - b.index)
    .map(({ item }) => item)
}

export function reorderKnownItems(stored: string[], visible: string[], active: string, over: string): string[] {
  const from = visible.indexOf(active)
  const to = visible.indexOf(over)
  if (from === -1 || to === -1 || from === to) return stored.length ? stored : visible
  const moved = [...visible]
  moved.splice(to, 0, ...moved.splice(from, 1))
  if (!stored.length) return moved
  const visibleSet = new Set(visible)
  let i = 0
  const next = stored.map((id) => (visibleSet.has(id) ? moved[i++] : id))
  while (i < moved.length) next.push(moved[i++])
  return [...new Set(next)]
}

/** Owns project navigation preferences; activity ordering remains a pure workbench projection. */
export function useAgentChatSidebarPreferences(projects: AgentChatProject[]) {
  const [prefs, setPrefs] = useState<AgentChatSidebarPreferences>(readPreferences)

  useEffect(() => { setPrefs((cur) => normalizePreferences(cur, projects)) }, [projects])
  useEffect(() => {
    if (typeof window === 'undefined') return
    try { window.localStorage.setItem(STORAGE_KEY, JSON.stringify(prefs)) }
    catch (error) { console.warn('[sidebar-preferences] persisting failed', { error }) }
  }, [prefs])

  const orderedProjects = useMemo(() => orderAgentChatProjects(projects, prefs), [prefs, projects])
  const setSortMode = useCallback((sortMode: AgentChatSidebarSortMode) => {
    setPrefs((cur) => normalizePreferences(
      sortMode === 'manual' && !cur.manualProjectOrder.length
        ? { ...cur, sortMode, manualProjectOrder: orderAgentChatProjects(projects, cur).map((p) => p.id) }
        : { ...cur, sortMode },
      projects,
    ))
  }, [projects])
  const recordProjectOpened = useCallback((id: string) => setPrefs((cur) => ({ ...cur, projectOpenedAt: { ...cur.projectOpenedAt, [id]: Date.now() } })), [])
  const toggleProjectPinned = useCallback((id: string) => setPrefs((cur) => ({ ...cur, pinnedProjects: cur.pinnedProjects.includes(id) ? cur.pinnedProjects.filter((v) => v !== id) : [id, ...cur.pinnedProjects] })), [])
  const moveProject = useCallback((activeID: string, overID: string) => {
    setPrefs((cur) => {
      if (cur.sortMode !== 'manual') return cur
      const next = reorderKnownItems(cur.manualProjectOrder, orderAgentChatProjects(projects, cur).map((p) => p.id), activeID, overID)
      void reorderAgentChatProjects(next).catch((error) => console.error('[sidebar-preferences] persisting project order failed', { error }))
      return { ...cur, manualProjectOrder: next }
    })
  }, [projects])

  return {
    sortMode: prefs.sortMode, orderedProjects, setSortMode, recordProjectOpened,
    isProjectPinned: (id: string) => prefs.pinnedProjects.includes(id), toggleProjectPinned, moveProject,
  }
}
