import { useCallback, useEffect, useState } from 'react'

export interface ProjectExplorerPreferences {
  expandedPaths: string[]
  treeVisible: boolean
}

const MAX_EXPANDED_PATHS = 192
const preferencesKey = (projectId: string) => `nova.project-explorer.preferences.v1:${projectId}`
const normalizeExpandedPaths = (value: unknown): string[] =>
  Array.isArray(value) ? [...new Set(value.filter((p): p is string => typeof p === 'string' && Boolean(p)))].slice(-MAX_EXPANDED_PATHS) : []

export function readProjectExplorerPreferences(projectId: string, initialExpandedPaths: readonly string[] = []): ProjectExplorerPreferences {
  const fallback: ProjectExplorerPreferences = { expandedPaths: normalizeExpandedPaths(initialExpandedPaths), treeVisible: true }
  try {
    const raw = window.localStorage.getItem(preferencesKey(projectId))
    if (!raw) return fallback
    const parsed = JSON.parse(raw) as Partial<ProjectExplorerPreferences>
    return { expandedPaths: normalizeExpandedPaths(parsed.expandedPaths), treeVisible: parsed.treeVisible !== false }
  } catch {
    return fallback
  }
}

export function persistProjectExplorerPreferences(projectId: string, preferences: ProjectExplorerPreferences) {
  try {
    window.localStorage.setItem(preferencesKey(projectId), JSON.stringify({
      expandedPaths: normalizeExpandedPaths(preferences.expandedPaths),
      treeVisible: preferences.treeVisible,
    }))
  } catch { /* ignore storage errors in restricted webviews */ }
}

/** Owns project-scoped Explorer layout state for every surface using the shared tree. */
export function useProjectExplorerPreferences(projectId: string, initialExpandedPaths: readonly string[] = []) {
  const [preferences, setPreferences] = useState<ProjectExplorerPreferences>(() => readProjectExplorerPreferences(projectId, initialExpandedPaths))

  useEffect(() => { persistProjectExplorerPreferences(projectId, preferences) }, [preferences, projectId])

  const setTreeVisible = useCallback((treeVisible: boolean) => setPreferences((c) => ({ ...c, treeVisible })), [])
  const setDirectoryExpanded = useCallback((path: string, expanded: boolean) => {
    setPreferences((c) => {
      const paths = new Set(c.expandedPaths)
      if (expanded) paths.add(path); else paths.delete(path)
      return { ...c, expandedPaths: [...paths] }
    })
  }, [])
  const collapseAll = useCallback(() => setPreferences((c) => ({ ...c, expandedPaths: [] })), [])
  const removeBranch = useCallback((branch: string) => {
    setPreferences((c) => ({ ...c, expandedPaths: c.expandedPaths.filter((p) => p !== branch && !p.startsWith(`${branch}/`)) }))
  }, [])
  const relocateBranch = useCallback((from: string, to: string) => {
    setPreferences((c) => ({
      ...c,
      expandedPaths: c.expandedPaths.map((p) => (p === from ? to : p.startsWith(`${from}/`) ? `${to}${p.slice(from.length)}` : p)),
    }))
  }, [])

  return { preferences, setTreeVisible, setDirectoryExpanded, collapseAll, removeBranch, relocateBranch }
}
