import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { GitStatus, GitStatusEntry } from '@pierre/trees'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { isProjectChangeForProject, type WorkspaceChangeEvent } from '@/features/changes/types'
import { getVersionStatus, versionQueryKeys } from '@/lib/api-client/versions'
import { applyProjectFileOperations, resolveProjectFileTree, type ProjectFileEntryType, type ProjectFileOperation, type ProjectFileTreeResolveResult, type ProjectFileTreeResolveTarget } from '@/lib/api-client/project-files'
import { buildProjectFileExplorerNodes, mergeProjectDirectories, type CachedProjectDirectory, type ProjectFileExplorerNode } from './model'
import { projectParentPath } from './operations'

export type { ProjectFileExplorerNode } from './model'

const GIT_STATUSES = new Set<GitStatus>(['added', 'deleted', 'ignored', 'modified', 'renamed', 'untracked'])

export interface ProjectExplorerState {
  nodes: ProjectFileExplorerNode[]; gitStatus: GitStatusEntry[]; loading: boolean; loadingPaths: ReadonlySet<string>; error: string | null
  loadDirectory: (path: string) => Promise<void>; loadMore: (path: string) => Promise<void>; refresh: () => Promise<void>
  createItem: (path: string, type: ProjectFileEntryType) => Promise<void>; deleteItem: (path: string) => Promise<void>
  renameItem: (path: string, newName: string) => Promise<string>; copyItem: (from: string, to: string) => Promise<void>; moveItem: (from: string, to: string) => Promise<void>
}

const ancestorDirs = (path: string | null) => {
  if (!path) return []
  const parts = path.split('/').filter(Boolean)
  return parts.slice(0, -1).map((_, i) => parts.slice(0, i + 1).join('/'))
}
const removeBranches = (cur: ReadonlyMap<string, CachedProjectDirectory>, prefixes: readonly string[]) => {
  const next = new Map(cur)
  for (const path of next.keys()) if (prefixes.some((p) => path === p || path.startsWith(`${p}/`))) next.delete(path)
  return next
}
const throwIfFailed = (results: readonly ProjectFileTreeResolveResult[], path: string) => {
  const failed = results.find((r) => r.path === path && !r.ok)
  if (failed) throw new Error(failed.error || 'Project directory resolution failed')
}

/** Normalized directory cache that resolves branches in batches and invalidates only affected parents. */
export function useProjectExplorer({ projectId, expandedPaths, selectedPath }: { projectId: string; expandedPaths: readonly string[]; selectedPath: string | null }): ProjectExplorerState {
  const queryClient = useQueryClient()
  const statusQuery = useQuery({ queryKey: versionQueryKeys.status(projectId), queryFn: () => getVersionStatus(projectId), enabled: Boolean(projectId) })
  const [directories, setDirectories] = useState<ReadonlyMap<string, CachedProjectDirectory>>(() => new Map())
  const directoriesRef = useRef(directories); directoriesRef.current = directories
  const [loadingPaths, setLoadingPaths] = useState<ReadonlySet<string>>(() => new Set())
  const [error, setError] = useState<string | null>(null)
  const sourceVersionRef = useRef(0), selectionHintRef = useRef(selectedPath)
  const reqVersionsRef = useRef(new Map<string, number>()), loadingCountsRef = useRef(new Map<string, number>())

  const updateDirs = useCallback((updater: (cur: ReadonlyMap<string, CachedProjectDirectory>) => ReadonlyMap<string, CachedProjectDirectory>) => {
    setDirectories((cur) => { const next = updater(cur); directoriesRef.current = next; return next })
  }, [])

  const resolveTargets = useCallback(async (targets: readonly ProjectFileTreeResolveTarget[], opts: { appendPath?: string; surfaceErrors?: boolean; recursive?: boolean } = {}): Promise<ProjectFileTreeResolveResult[]> => {
    const unique = [...new Map(targets.map((t) => [t.path, t])).values()]
    if (!unique.length) return []
    const version = sourceVersionRef.current, reqVersions = new Map<string, number>(), paths = unique.map((t) => t.path)
    for (const p of paths) {
      const v = (reqVersionsRef.current.get(p) ?? 0) + 1
      reqVersionsRef.current.set(p, v); reqVersions.set(p, v)
      loadingCountsRef.current.set(p, (loadingCountsRef.current.get(p) ?? 0) + 1)
    }
    setLoadingPaths(new Set(loadingCountsRef.current.keys()))
    try {
      const chunks: ProjectFileTreeResolveTarget[][] = []
      for (let i = 0; i < unique.length; i += 256) chunks.push(unique.slice(i, i + 256))
      const responses = await Promise.all(chunks.map((chunk) => resolveProjectFileTree(projectId, { targets: chunk, include_ignored: true, recursive: opts.recursive === true })))
      if (sourceVersionRef.current !== version) return []
      const results = responses.flatMap((r) => r.results).filter((r) => reqVersionsRef.current.get(r.path) === reqVersions.get(r.path))
      updateDirs((cur) => mergeProjectDirectories(cur, results, opts.appendPath))
      if (opts.surfaceErrors !== false) setError(results.find((r) => !r.ok && r.code !== 'cursor_stale')?.error ?? null)
      return results
    } catch (cause) {
      if (sourceVersionRef.current === version) setError(cause instanceof Error ? cause.message : String(cause))
      throw cause
    } finally {
      if (sourceVersionRef.current === version) {
        for (const p of paths) { const rem = (loadingCountsRef.current.get(p) ?? 1) - 1; if (rem > 0) loadingCountsRef.current.set(p, rem); else loadingCountsRef.current.delete(p) }
        setLoadingPaths(new Set(loadingCountsRef.current.keys()))
      }
    }
  }, [projectId, updateDirs])

  useEffect(() => {
    sourceVersionRef.current += 1; selectionHintRef.current = selectedPath
    reqVersionsRef.current.clear(); loadingCountsRef.current.clear()
    updateDirs(() => new Map()); setLoadingPaths(new Set()); setError(null)
    const hints = [...new Set([...expandedPaths, ...ancestorDirs(selectedPath)])].filter(Boolean).map((path) => ({ path }))
    void resolveTargets([{ path: '' }], { surfaceErrors: false, recursive: true }).then(async (results) => {
      const root = results.find((r) => r.path === '')
      if (root && !root.ok) setError(root.error ?? null)
      if (!root?.ok || !hints.length) return
      const resolved = new Set(results.flatMap((r) => r.ok ? r.directories.map((d) => d.path) : []))
      const missing = hints.filter((t) => !resolved.has(t.path))
      if (missing.length) await resolveTargets(missing, { surfaceErrors: false, recursive: true })
    }).catch((cause) => console.error('[use-project-explorer] loading project tree failed', { projectId, cause }))
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [projectId, resolveTargets, updateDirs])

  useEffect(() => {
    if (selectionHintRef.current === selectedPath) return
    selectionHintRef.current = selectedPath
    const targets = ancestorDirs(selectedPath).filter((p) => !directoriesRef.current.has(p)).map((path) => ({ path }))
    if (targets.length) void resolveTargets(targets, { surfaceErrors: false, recursive: true }).catch((cause) => console.error('[use-project-explorer] resolving selected file ancestors failed', { projectId, selectedPath, cause }))
  }, [projectId, resolveTargets, selectedPath])

  const refreshGit = useCallback(() => queryClient.invalidateQueries({ queryKey: versionQueryKeys.status(projectId), exact: true }), [projectId, queryClient])
  const refreshDirs = useCallback(async (paths: readonly string[]) => {
    const results = await resolveTargets([...new Set(paths)].map((path) => ({ path })))
    const failed = results.filter((r) => !r.ok)
    if (failed.length) { updateDirs((c) => removeBranches(c, failed.map((r) => r.path))); throw new Error(failed[0].error || 'Project directory refresh failed') }
  }, [resolveTargets, updateDirs])

  const loadDirectory = useCallback(async (path: string) => { if (!directoriesRef.current.has(path)) throwIfFailed(await resolveTargets([{ path }], { recursive: true }), path) }, [resolveTargets])
  const loadMore = useCallback(async (path: string) => {
    const cursor = directoriesRef.current.get(path)?.continuation
    if (!cursor) return
    const results = await resolveTargets([{ path, cursor }], { appendPath: path, recursive: true })
    if (results.find((i) => i.path === path)?.code === 'cursor_stale') await refreshDirs([path])
    else throwIfFailed(results, path)
  }, [refreshDirs, resolveTargets])

  const refresh = useCallback(async () => {
    const results = await resolveTargets([...new Set(['', ...directoriesRef.current.keys()])].map((path) => ({ path })), { surfaceErrors: false })
    const failedBranches = results.filter((r) => r.path !== '' && !r.ok).map((r) => r.path)
    if (failedBranches.length) updateDirs((c) => removeBranches(c, failedBranches))
    const root = results.find((r) => r.path === '')
    setError(root && !root.ok ? root.error ?? null : null)
    throwIfFailed(results, '')
    await refreshGit()
  }, [refreshGit, resolveTargets, updateDirs])

  useEffect(() => {
    if (!projectId) return
    const onWorkspaceChange = (e: Event) => {
      const detail = (e as CustomEvent<WorkspaceChangeEvent>).detail
      if (!isProjectChangeForProject(detail, projectId)) return
      const changes = detail.changes ?? []
      const structureChanged = Boolean(detail.resync) || changes.some((c) => c.type === 'added' || c.type === 'deleted')
      if (structureChanged && directoriesRef.current.has('')) {
        void refresh().catch((cause) => console.error('[use-project-explorer] synchronizing project tree after workspace change failed', { projectId, cause }))
      } else if (changes.length > 0) {
        void refreshGit()
      }
    }
    window.addEventListener('nova:workspace-change', onWorkspaceChange)
    return () => window.removeEventListener('nova:workspace-change', onWorkspaceChange)
  }, [projectId, refresh, refreshGit])

  const applyOp = useCallback(async (op: ProjectFileOperation, parents: readonly string[], evicted: readonly string[] = []) => {
    const [res] = await applyProjectFileOperations(projectId, [op])
    if (!res?.ok) throw new Error(res?.error || 'Project file operation failed')
    if (evicted.length) updateDirs((c) => removeBranches(c, evicted))
    await refreshDirs(parents); await refreshGit()
    return res.path || op.path
  }, [projectId, refreshDirs, refreshGit, updateDirs])

  const createItem = useCallback(async (path: string, type: ProjectFileEntryType) => {
    const parts = projectParentPath(path).split('/').filter(Boolean)
    const hierarchy = ['', ...parts.map((_, i) => parts.slice(0, i + 1).join('/'))]
    const parent = hierarchy.findLast((p) => directoriesRef.current.has(p)) ?? ''
    await applyOp({ kind: 'create', path, type }, [parent])
    const unresolved = hierarchy.filter((p) => p !== parent && !directoriesRef.current.has(p))
    if (unresolved.length) {
      const fail = (await resolveTargets(unresolved.map((p) => ({ path: p })), { recursive: true })).find((r) => !r.ok)
      if (fail) throw new Error(fail.error || 'Created project directory could not be resolved')
    }
  }, [applyOp, resolveTargets])

  const deleteItem = useCallback(async (path: string) => { await applyOp({ kind: 'delete', path }, [projectParentPath(path)], [path]) }, [applyOp])
  const renameItem = useCallback((path: string, newName: string) => applyOp({ kind: 'rename', path, new_name: newName }, [projectParentPath(path)], [path]), [applyOp])
  const copyItem = useCallback(async (from: string, to: string) => { await applyOp({ kind: 'copy', path: from, to }, [projectParentPath(to)]) }, [applyOp])
  const moveItem = useCallback(async (from: string, to: string) => { await applyOp({ kind: 'move', path: from, to }, [projectParentPath(from), projectParentPath(to)], [from]) }, [applyOp])

  const nodes = useMemo(() => buildProjectFileExplorerNodes('', directories, loadingPaths), [directories, loadingPaths])
  const gitStatus = useMemo<GitStatusEntry[]>(() => (statusQuery.data?.changes ?? []).flatMap((c) => GIT_STATUSES.has(c.status as GitStatus) ? [{ path: c.path, status: c.status as GitStatus }] : []), [statusQuery.data?.changes])

  return { nodes, gitStatus, loading: loadingPaths.has('') && !directories.has(''), loadingPaths, error, loadDirectory, loadMore, refresh, createItem, deleteItem, renameItem, copyItem, moveItem }
}
