import { useCallback, useEffect, useState } from 'react'

export function useMultiFileDiffNavigation({ identity, paths, preferredPath }: { identity: string; paths: readonly string[]; preferredPath?: string | null }) {
  const [activePath, setActivePath] = useState('')
  const [collapsedPaths, setCollapsedPaths] = useState<ReadonlySet<string>>(() => new Set())
  const [navigatorVisible, setNavigatorVisible] = useState(true)

  useEffect(() => { setActivePath(''); setCollapsedPaths(new Set()); setNavigatorVisible(true) }, [identity])
  useEffect(() => {
    if (!paths.length) { setActivePath(''); setCollapsedPaths((c) => (c.size ? new Set() : c)); return }
    setActivePath((c) => (paths.includes(c) ? c : (preferredPath && paths.includes(preferredPath) ? preferredPath : paths[0])))
    const available = new Set(paths)
    setCollapsedPaths((c) => { const next = new Set([...c].filter((p) => available.has(p))); return next.size === c.size ? c : next })
  }, [paths, preferredPath])

  const allDiffsCollapsed = paths.length > 0 && paths.every((p) => collapsedPaths.has(p))
  const toggleFile = useCallback((path: string) => {
    setActivePath(path)
    setCollapsedPaths((c) => { const n = new Set(c); if (n.has(path)) n.delete(path); else n.add(path); return n })
  }, [])
  const toggleAllDiffs = useCallback(() => setCollapsedPaths(allDiffsCollapsed ? new Set() : new Set(paths)), [allDiffsCollapsed, paths])
  const selectFile = useCallback((path: string) => {
    setActivePath(path)
    setCollapsedPaths((c) => { if (!c.has(path)) return c; const n = new Set(c); n.delete(path); return n })
  }, [])

  return { activePath, collapsedPaths, allDiffsCollapsed, navigatorVisible, setActivePath, setNavigatorVisible, toggleFile, toggleAllDiffs, selectFile }
}

export type MultiFileDiffNavigation = ReturnType<typeof useMultiFileDiffNavigation>
