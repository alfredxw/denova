import { useState, useEffect, useCallback, useRef } from 'react'
import {
  getBookshelf, getCurrentWorkspace, getProjectBookSummary, getProjectBookTree,
  readProjectFile, saveProjectFile, APIError,
  type BookRecord, type BookSortMode, type ManuscriptMutationResult, type WorkspaceSummary,
} from '@/lib/api'
import { isManuscriptPathWithin, remapManuscriptPath } from '@/components/workbench/outline/manuscript-paths'
import type { WorkspaceChangeEvent, WorkspaceChangeImpact, WorkspaceFileChange } from '@/features/changes/types'
import { WorkspaceFileRevisionConflictError } from '@/hooks/useAutoSave'
import { workspaceFileKind } from '@/lib/workspace-file-kind'
import { MISSING_WORKSPACE_REVISION } from '@/lib/api-client/workspace'
import { applyProjectFileOperations, type ProjectFileDocument, type ProjectFileOperation } from '@/lib/api-client/project-files'
import { useProjectFileEvents } from './useProjectFileEvents'

export interface FileNode {
  name: string
  type: 'file' | 'dir'
  children?: FileNode[]
}

interface WorkspaceRefreshOptions {
  showLoading?: boolean
  clearOnError?: boolean
}

type SelectFileResult = 'selected' | 'missing' | 'unavailable'

const pathContainsFile = (path: string, file: string) => path === file || file.startsWith(`${path}/`)
const imageDoc = (projectId: string, path: string, revision = ''): ProjectFileDocument => ({
  project_id: projectId, path, revision, kind: 'image', mime_type: 'application/octet-stream', size: 0, editable: false,
})

/** Workspace directory tree, document cache, save, and file-event synchronization hook. */
export function useWorkspace(options: { autoRefreshEnabled?: boolean; retainedFilePaths?: readonly string[] } = {}) {
  const autoRefreshEnabled = options.autoRefreshEnabled ?? true
  const [tree, setTree] = useState<FileNode[]>([])
  const [loading, setLoading] = useState(true)
  const [selectedFile, setSelectedFile] = useState<string | null>(null)
  const [fileDocument, setFileDocumentState] = useState<ProjectFileDocument | null>(null)
  const [fileDocuments, setFileDocuments] = useState<ReadonlyMap<string, ProjectFileDocument>>(() => new Map())
  const [{ workspace, projectId }, setWorkspaceIdentityState] = useState({ workspace: '', projectId: '' })
  const [workspaceLoaded, setWorkspaceLoaded] = useState(false)
  const [summary, setSummary] = useState<WorkspaceSummary | null>(null)
  const [books, setBooks] = useState<BookRecord[]>([])
  const [booksLoaded, setBooksLoaded] = useState(false)
  const [bookSortMode, setBookSortMode] = useState<BookSortMode>('recent')

  const fileDocumentsRef = useRef(fileDocuments)
  const selectedFileRef = useRef<string | null>(null); selectedFileRef.current = selectedFile
  const workspaceRef = useRef(workspace); workspaceRef.current = workspace
  const projectIdRef = useRef(projectId); projectIdRef.current = projectId
  const workspaceEpochRef = useRef(0)
  const workspaceRequestRef = useRef(0)
  const initialLoadStartedRef = useRef(false)
  const treeRequestRef = useRef(0)
  const summaryRequestRef = useRef(0)
  const booksRequestRef = useRef(0)
  const bgSummaryRefreshRef = useRef<Promise<void> | null>(null)
  const bgSummaryQueuedRef = useRef(false)
  const fileVersionsRef = useRef<Map<string, { revision: string; projectId: string; generation: number }>>(new Map())
  const deferredDepthRef = useRef(0)
  const deferredEventsRef = useRef<WorkspaceChangeEvent[]>([])
  const fileReadGensRef = useRef<Map<string, number>>(new Map())
  const selectRequestRef = useRef(0)
  const previewVersionRef = useRef(0)

  const cacheFileDocument = useCallback((next: ProjectFileDocument) => {
    const prev = fileDocumentsRef.current.get(next.path)
    if (prev && prev.project_id === next.project_id && prev.revision === next.revision && prev.content === next.content
      && prev.kind === next.kind && prev.mime_type === next.mime_type && prev.size === next.size && prev.editable === next.editable) {
      return prev
    }
    const docs = new Map(fileDocumentsRef.current).set(next.path, next)
    fileDocumentsRef.current = docs
    setFileDocuments(docs)
    return next
  }, [])

  const setFileDocument = useCallback((next: ProjectFileDocument | null) => {
    setFileDocumentState(next ? cacheFileDocument(next) : null)
  }, [cacheFileDocument])

  const publishDocument = useCallback((path: string, doc: ProjectFileDocument) => {
    if (selectedFileRef.current === path) setFileDocument(doc)
    else cacheFileDocument(doc)
  }, [cacheFileDocument, setFileDocument])

  const clearDocumentCache = useCallback((clearSnapshot: boolean, nextLoading?: boolean) => {
    treeRequestRef.current += 1
    summaryRequestRef.current += 1
    selectRequestRef.current += 1
    fileVersionsRef.current.clear()
    fileDocumentsRef.current = new Map()
    setFileDocuments(fileDocumentsRef.current)
    fileReadGensRef.current.clear()
    setSelectedFile(null)
    setFileDocumentState(null)
    if (clearSnapshot) {
      bgSummaryRefreshRef.current = null
      bgSummaryQueuedRef.current = false
      previewVersionRef.current = 0
      setTree([])
      setSummary(null)
      if (nextLoading !== undefined) setLoading(nextLoading)
    }
  }, [])

  useEffect(() => {
    const retained = new Set(options.retainedFilePaths)
    if (selectedFileRef.current) retained.add(selectedFileRef.current)
    const docs = fileDocumentsRef.current
    if ([...docs.keys()].every((p) => retained.has(p))) return
    fileDocumentsRef.current = new Map([...docs].filter(([p]) => retained.has(p)))
    setFileDocuments(fileDocumentsRef.current)
  }, [fileDocuments, options.retainedFilePaths, selectedFile])

  const setWorkspaceIdentity = useCallback((nextWorkspace: string, nextProjectId: string) => {
    const normalizedId = nextWorkspace ? nextProjectId.trim() : ''
    if (workspaceRef.current === nextWorkspace && projectIdRef.current === normalizedId) return
    const changed = workspaceRef.current !== nextWorkspace
    workspaceRef.current = nextWorkspace
    projectIdRef.current = normalizedId
    if (changed) {
      workspaceEpochRef.current += 1
      clearDocumentCache(true, Boolean(nextWorkspace))
    }
    setWorkspaceIdentityState({ workspace: nextWorkspace, projectId: normalizedId })
  }, [clearDocumentCache])

  const recordFileVersion = useCallback((targetProjectId: string, path: string, revision: string) => {
    const prev = fileVersionsRef.current.get(path)
    fileVersionsRef.current.set(path, { revision, projectId: targetProjectId, generation: prev?.projectId === targetProjectId ? prev.generation + 1 : 1 })
  }, [])

  const beginFileRead = useCallback((targetProjectId: string, path: string) => {
    const key = `${targetProjectId}\u0000${path}`
    const generation = (fileReadGensRef.current.get(key) ?? 0) + 1
    fileReadGensRef.current.set(key, generation)
    return { key, generation }
  }, [])

  const isLatestFileRead = useCallback((key: string, generation: number) => fileReadGensRef.current.get(key) === generation, [])

  const fetchWorkspace = useCallback(async () => {
    const id = ++workspaceRequestRef.current
    const epoch = workspaceEpochRef.current
    try {
      const data = await getCurrentWorkspace()
      if (id !== workspaceRequestRef.current || epoch !== workspaceEpochRef.current) return
      setWorkspaceIdentity(data.workspace || '', data.project_id || '')
      setWorkspaceLoaded(true)
    } catch (e) {
      if (id !== workspaceRequestRef.current || epoch !== workspaceEpochRef.current) return
      console.error('[useWorkspace] failed to load the active workspace', e)
      setWorkspaceIdentity('', '')
      setWorkspaceLoaded(true)
    }
  }, [setWorkspaceIdentity])

  const fetchBookSnapshot = useCallback(async (opts: WorkspaceRefreshOptions = {}, projection: 'tree' | 'summary' | 'all' = 'all') => {
    const showLoading = opts.showLoading ?? true
    const clearOnError = opts.clearOnError ?? true
    const targetProjectId = projectId
    const epoch = workspaceEpochRef.current
    const treeReq = projection === 'summary' ? treeRequestRef.current : ++treeRequestRef.current
    const summaryReq = projection === 'tree' ? summaryRequestRef.current : ++summaryRequestRef.current
    if (!targetProjectId) {
      if (projection !== 'summary') { setTree([]); setLoading(false) }
      if (projection !== 'tree') setSummary(null)
      return
    }
    if (showLoading && projection !== 'summary') setLoading(true)
    const isCurrent = () => epoch === workspaceEpochRef.current && projectIdRef.current === targetProjectId
      && (projection === 'summary' || treeRequestRef.current === treeReq)
      && (projection === 'tree' || summaryRequestRef.current === summaryReq)
    try {
      const [nextTree, nextSummary] = await Promise.all([
        projection === 'summary' ? Promise.resolve<FileNode[] | null>(null) : getProjectBookTree(targetProjectId) as Promise<FileNode[]>,
        projection === 'tree' ? Promise.resolve<WorkspaceSummary | null>(null) : getProjectBookSummary(targetProjectId),
      ])
      if (!isCurrent()) return
      if (nextTree) setTree(nextTree)
      if (nextSummary) setSummary(nextSummary)
    } catch (e) {
      if (!isCurrent()) return
      console.error('[useWorkspace] loading Project Book snapshot failed', { projectId: targetProjectId, projection, error: e })
      if (clearOnError && projection !== 'summary') setTree([])
      if (clearOnError && projection !== 'tree') setSummary(null)
    } finally {
      if (showLoading && projection !== 'summary' && isCurrent()) setLoading(false)
    }
  }, [projectId])

  const fetchSummary = useCallback((opts: WorkspaceRefreshOptions = {}) => fetchBookSnapshot(opts, 'summary'), [fetchBookSnapshot])

  const queueSummaryRefreshAfterSave = useCallback(() => {
    if (bgSummaryRefreshRef.current) { bgSummaryQueuedRef.current = true; return }
    const run = () => {
      bgSummaryQueuedRef.current = false
      const req = fetchSummary({ clearOnError: false })
      bgSummaryRefreshRef.current = req
      void req.finally(() => {
        if (bgSummaryRefreshRef.current !== req) return
        bgSummaryRefreshRef.current = null
        if (bgSummaryQueuedRef.current) run()
      })
    }
    run()
  }, [fetchSummary])

  const fetchBooks = useCallback(async () => {
    const id = ++booksRequestRef.current
    try {
      const bookshelf = await getBookshelf()
      if (id !== booksRequestRef.current) return
      setBooks(bookshelf.books)
      setBookSortMode(bookshelf.sort_mode)
    } catch (e) {
      if (id !== booksRequestRef.current) return
      console.error('[useWorkspace] failed to load the bookshelf', e)
      setBooks([]); setBookSortMode('recent')
    } finally {
      if (id === booksRequestRef.current) setBooksLoaded(true)
    }
  }, [])

  useEffect(() => {
    if (initialLoadStartedRef.current) return
    initialLoadStartedRef.current = true
    void Promise.all([fetchWorkspace(), fetchBooks()])
  }, [fetchWorkspace, fetchBooks])

  useEffect(() => {
    if (!workspaceLoaded) return
    if (!workspace) { clearDocumentCache(true, false); return }
    if (projectId) void fetchBookSnapshot()
  }, [clearDocumentCache, fetchBookSnapshot, projectId, workspace, workspaceLoaded])

  const clearSelectedFile = useCallback(() => {
    selectRequestRef.current += 1
    selectedFileRef.current = null
    setSelectedFile(null)
    setFileDocumentState(null)
  }, [])

  const refreshSelectedFile = useCallback(async function refreshOpenFile(targetProjectId: string, currentFile: string, deleted = false): Promise<void> {
    const readReq = beginFileRead(targetProjectId, currentFile)
    const initialRev = fileDocumentsRef.current.get(currentFile)?.revision
    const isTarget = () => isLatestFileRead(readReq.key, readReq.generation) && projectIdRef.current === targetProjectId
      && (selectedFileRef.current === currentFile || fileDocumentsRef.current.has(currentFile))

    if (deleted) {
      if (!isTarget()) return
      const curDoc = fileDocumentsRef.current.get(currentFile)
      if (curDoc) publishDocument(currentFile, { ...curDoc, revision: MISSING_WORKSPACE_REVISION })
      recordFileVersion(targetProjectId, currentFile, MISSING_WORKSPACE_REVISION)
      return
    }
    if (workspaceFileKind(currentFile) === 'image') {
      if (!isTarget()) return
      const rev = `watch:${++previewVersionRef.current}`
      const curDoc = fileDocumentsRef.current.get(currentFile)
      publishDocument(currentFile, curDoc ? { ...curDoc, revision: rev } : imageDoc(targetProjectId, currentFile, rev))
      return
    }
    try {
      const data = await readProjectFile(targetProjectId, currentFile)
      if (!isTarget() || data.project_id !== targetProjectId) return
      const curRev = fileDocumentsRef.current.get(currentFile)?.revision
      if (curRev !== initialRev && data.revision !== curRev) return refreshOpenFile(targetProjectId, currentFile)
      publishDocument(currentFile, data)
      recordFileVersion(data.project_id, currentFile, data.revision || '')
    } catch (error) {
      if (!isTarget()) return
      if (error instanceof APIError && error.status === 404) {
        const curDoc = fileDocumentsRef.current.get(currentFile)
        if (curDoc) publishDocument(currentFile, { ...curDoc, revision: MISSING_WORKSPACE_REVISION })
        recordFileVersion(targetProjectId, currentFile, MISSING_WORKSPACE_REVISION)
        return
      }
      console.error('[useWorkspace] failed to refresh selected workspace file', { projectId: targetProjectId, path: currentFile, error })
    }
  }, [beginFileRead, isLatestFileRead, publishDocument, recordFileVersion])

  useEffect(() => {
    if (!autoRefreshEnabled || !workspaceLoaded || !workspace || loading) return
    let cancelled = false
    let inFlight: Promise<void> | null = null
    const refreshOnWakeup = () => {
      if (cancelled || document.visibilityState !== 'visible' || inFlight) return
      const pid = projectIdRef.current
      const openFiles = pid ? [...fileDocumentsRef.current.keys()].map((p) => refreshSelectedFile(pid, p)) : []
      inFlight = Promise.all([fetchBookSnapshot({ showLoading: false, clearOnError: false }), ...openFiles])
        .then(() => undefined)
        .finally(() => { inFlight = null })
    }
    const onVisibility = () => { if (document.visibilityState === 'visible') refreshOnWakeup() }
    window.addEventListener('focus', refreshOnWakeup)
    document.addEventListener('visibilitychange', onVisibility)
    return () => { cancelled = true; window.removeEventListener('focus', refreshOnWakeup); document.removeEventListener('visibilitychange', onVisibility) }
  }, [autoRefreshEnabled, fetchBookSnapshot, loading, projectId, refreshSelectedFile, workspace, workspaceLoaded])

  const readUncachedFile = useCallback(async (targetProjectId: string, path: string, isStillValid?: () => boolean): Promise<{ status: 'loaded'; data: ProjectFileDocument } | { status: 'missing' | 'unavailable' }> => {
    const { key, generation } = beginFileRead(targetProjectId, path)
    try {
      const data = await readProjectFile(targetProjectId, path)
      if ((isStillValid && !isStillValid()) || !isLatestFileRead(key, generation) || projectIdRef.current !== targetProjectId || data.project_id !== targetProjectId) {
        return { status: 'unavailable' }
      }
      recordFileVersion(data.project_id, path, data.revision || '')
      return { status: 'loaded', data }
    } catch (error) {
      if (error instanceof APIError && error.status === 404) return { status: 'missing' }
      console.error('[useWorkspace] failed to read project file', { projectId: targetProjectId, path, error })
      return { status: 'unavailable' }
    }
  }, [beginFileRead, isLatestFileRead, recordFileVersion])

  const ensureFileDocument = useCallback(async (path: string): Promise<'loaded' | 'missing' | 'unavailable'> => {
    const pid = projectIdRef.current
    if (!pid || !path) return 'unavailable'
    if (fileDocumentsRef.current.get(path)?.project_id === pid) { void refreshSelectedFile(pid, path); return 'loaded' }
    if (workspaceFileKind(path) === 'image') { cacheFileDocument(imageDoc(pid, path)); return 'loaded' }
    const result = await readUncachedFile(pid, path)
    if (result.status !== 'loaded') return result.status
    cacheFileDocument(result.data)
    return 'loaded'
  }, [cacheFileDocument, readUncachedFile, refreshSelectedFile])

  const selectFile = useCallback(async (path: string): Promise<SelectFileResult> => {
    if (selectedFileRef.current === path) return 'selected'
    const pid = projectIdRef.current
    const reqId = ++selectRequestRef.current
    const commit = (doc: ProjectFileDocument) => { selectedFileRef.current = path; setSelectedFile(path); setFileDocument(doc) }
    const cached = fileDocumentsRef.current.get(path)
    if (cached?.project_id === pid) { commit(cached); void refreshSelectedFile(pid, path); return 'selected' }
    if (workspaceFileKind(path) === 'image') { commit(imageDoc(pid, path)); return 'selected' }
    if (!pid) return 'unavailable'
    const result = await readUncachedFile(pid, path, () => reqId === selectRequestRef.current)
    if (result.status !== 'loaded') return result.status
    commit(result.data)
    return 'selected'
  }, [readUncachedFile, refreshSelectedFile, setFileDocument])

  const refreshAfterAgentFileChange = useCallback(async (changedPath?: string, impact: WorkspaceChangeImpact = 'structure') => {
    if (!projectId) return
    const selectedRefresh = [...fileDocumentsRef.current.keys()]
      .filter((p) => !changedPath || changedPath === p || changedPath.endsWith(`/${p}`))
      .map((p) => refreshSelectedFile(projectId, p))
    await Promise.all([fetchBookSnapshot({}, impact === 'structure' ? 'all' : 'summary'), ...selectedRefresh])
  }, [fetchBookSnapshot, projectId, refreshSelectedFile])

  const refreshAfterWorkspaceFileEvent = useCallback(async (event: WorkspaceChangeEvent) => {
    const pid = projectIdRef.current
    if (!workspaceRef.current || !pid || event.project_id !== pid) return
    if (deferredDepthRef.current > 0) { deferredEventsRef.current.push(event); return }
    const changes = event.changes ?? []
    const refreshes: Promise<void>[] = []
    const structureChanged = event.resync || changes.some((c) => c.type === 'added' || c.type === 'deleted')
    const summaryChanged = event.resync || changes.some(workspaceChangeAffectsSummary)
    if (structureChanged || summaryChanged) {
      refreshes.push(fetchBookSnapshot({ showLoading: false, clearOnError: false }, structureChanged && summaryChanged ? 'all' : structureChanged ? 'tree' : 'summary'))
    }
    for (const currentFile of fileDocumentsRef.current.keys()) {
      let latest: 'present' | 'deleted' | null = null
      for (let i = changes.length - 1; i >= 0; i -= 1) {
        const ch = changes[i]
        if (ch.type === 'deleted' && pathContainsFile(ch.path, currentFile)) { latest = 'deleted'; break }
        if (ch.path === currentFile && ch.type !== 'deleted') { latest = 'present'; break }
      }
      if (event.resync || latest === 'present') refreshes.push(refreshSelectedFile(pid, currentFile))
      else if (latest === 'deleted') refreshes.push(refreshSelectedFile(pid, currentFile, true))
    }
    await Promise.all(refreshes)
  }, [fetchBookSnapshot, refreshSelectedFile])

  const runWithDeferredFileEvents = useCallback(async <T,>(action: () => Promise<T>): Promise<T> => {
    deferredDepthRef.current += 1
    try { return await action() }
    finally {
      deferredDepthRef.current -= 1
      if (deferredDepthRef.current === 0 && deferredEventsRef.current.length > 0) {
        const queued = deferredEventsRef.current
        deferredEventsRef.current = []
        for (const event of queued) void refreshAfterWorkspaceFileEvent(event)
      }
    }
  }, [refreshAfterWorkspaceFileEvent])

  useProjectFileEvents(projectId, refreshAfterWorkspaceFileEvent)

  const saveFileDraft = useCallback(async (path: string, content: string, draftBaseRevision: string) => {
    if (!projectId || !path) throw new Error('project ID and path are required to save an editor draft')
    const targetProjectId = fileVersionsRef.current.get(path)?.projectId || projectId
    let result: Awaited<ReturnType<typeof saveProjectFile>>
    try {
      result = await saveProjectFile(targetProjectId, path, content, draftBaseRevision)
    } catch (error) {
      if (error instanceof APIError && error.code === 'revision_conflict') {
        try {
          const latest = await readProjectFile(targetProjectId, path)
          if (latest.project_id !== targetProjectId) throw error
          if (projectIdRef.current === targetProjectId && fileDocumentsRef.current.has(path)) {
            publishDocument(path, latest)
            recordFileVersion(targetProjectId, path, latest.revision || '')
          }
          throw new WorkspaceFileRevisionConflictError(error, { workspace: targetProjectId, content: latest.content || '', revision: latest.revision || '' })
        } catch (reloadError) {
          if (reloadError instanceof WorkspaceFileRevisionConflictError) throw reloadError
          console.error('[useWorkspace] failed to reload editor file after revision conflict', { path, targetProjectId, reloadError })
        }
      }
      throw error
    }
    if (result.revision && projectIdRef.current === targetProjectId) {
      const curVer = fileVersionsRef.current.get(path)
      if (curVer?.projectId === targetProjectId && curVer.revision === draftBaseRevision) recordFileVersion(targetProjectId, path, result.revision)
      const curDoc = fileDocumentsRef.current.get(path)
      if (curDoc?.revision === draftBaseRevision) {
        publishDocument(path, { ...curDoc, content, revision: result.revision, size: new TextEncoder().encode(content).byteLength })
      }
    }
    queueSummaryRefreshAfterSave()
    return result
  }, [projectId, publishDocument, queueSummaryRefreshAfterSave, recordFileVersion])

  const refreshAll = useCallback(async () => {
    clearDocumentCache(false)
    await Promise.all([fetchWorkspace(), fetchBooks()])
    if (projectIdRef.current === projectId) await fetchBookSnapshot()
  }, [clearDocumentCache, fetchBookSnapshot, fetchBooks, fetchWorkspace, projectId])

  const applyOp = useCallback(async (operation: ProjectFileOperation) => {
    if (!projectId) throw new Error('A stable project identity is required for workspace file operations')
    const [result] = await applyProjectFileOperations(projectId, [operation])
    if (!result?.ok) throw new Error(result?.error || 'Project file operation failed')
    return result
  }, [projectId])

  const remapSelectedAfterMove = useCallback(async (from: string, to: string) => {
    const nextPath = selectedFile === from ? to : selectedFile?.startsWith(`${from}/`) ? `${to}/${selectedFile.slice(from.length + 1)}` : null
    if (nextPath) { setSelectedFile(nextPath); await selectFile(nextPath) }
    await fetchBookSnapshot()
  }, [fetchBookSnapshot, selectFile, selectedFile])

  const createItem = useCallback(async (path: string, type: 'file' | 'dir') => { await applyOp({ kind: 'create', path, type, content: '' }); await fetchBookSnapshot() }, [applyOp, fetchBookSnapshot])
  const copyItem = useCallback(async (from: string, to: string) => { await applyOp({ kind: 'copy', path: from, to }); await fetchBookSnapshot() }, [applyOp, fetchBookSnapshot])
  const deleteItem = useCallback(async (path: string) => {
    await applyOp({ kind: 'delete', path })
    if (selectedFile && pathContainsFile(path, selectedFile)) { setSelectedFile(null); setFileDocumentState(null) }
    await fetchBookSnapshot()
  }, [applyOp, fetchBookSnapshot, selectedFile])
  const renameItem = useCallback(async (path: string, newName: string) => {
    const res = await applyOp({ kind: 'rename', path, new_name: newName })
    await remapSelectedAfterMove(path, res.path || path)
  }, [applyOp, remapSelectedAfterMove])
  const moveItem = useCallback(async (from: string, to: string) => {
    const res = await applyOp({ kind: 'move', path: from, to })
    await remapSelectedAfterMove(from, res.path || to)
  }, [applyOp, remapSelectedAfterMove])

  const applyManuscriptMutation = useCallback(async ({ deleted_path: deletedPath, renames }: Pick<ManuscriptMutationResult, 'deleted_path' | 'renames'>) => {
    const headingUpdated = new Set(renames.filter((r) => r.heading_updated).map((r) => r.from))
    const keep = (p: string) => (!deletedPath || !isManuscriptPathWithin(deletedPath, p)) && !headingUpdated.has(p)
    const nextDocs = new Map<string, ProjectFileDocument>()
    for (const [p, doc] of fileDocumentsRef.current) if (keep(p)) { const m = remapManuscriptPath(p, renames); nextDocs.set(m, m === p ? doc : { ...doc, path: m }) }
    fileDocumentsRef.current = nextDocs
    setFileDocuments(nextDocs)
    const nextVers = new Map<string, { revision: string; projectId: string; generation: number }>()
    for (const [p, v] of fileVersionsRef.current) if (keep(p)) nextVers.set(remapManuscriptPath(p, renames), v)
    fileVersionsRef.current = nextVers

    const curSelected = selectedFileRef.current
    if (curSelected) {
      if (deletedPath && isManuscriptPathWithin(deletedPath, curSelected)) {
        selectedFileRef.current = null; setSelectedFile(null); setFileDocumentState(null)
      } else {
        const mapped = remapManuscriptPath(curSelected, renames)
        const cached = !headingUpdated.has(curSelected) ? nextDocs.get(mapped) : undefined
        if (mapped !== curSelected || headingUpdated.has(curSelected)) {
          if (cached) { selectedFileRef.current = mapped; setSelectedFile(mapped); setFileDocumentState(cached) }
          else { selectedFileRef.current = null; setSelectedFile(mapped); await selectFile(mapped) }
        }
      }
    }
    await fetchBookSnapshot()
  }, [fetchBookSnapshot, selectFile])

  const refresh = useCallback(async () => { if (!workspace) clearDocumentCache(true, false); else await fetchBookSnapshot() }, [clearDocumentCache, fetchBookSnapshot, workspace])

  return {
    tree, loading, selectedFile, fileDocument, fileDocuments, workspace, projectId, workspaceLoaded, summary, books, booksLoaded, bookSortMode,
    selectFile, ensureFileDocument, clearSelectedFile, saveFileDraft, createItem, deleteItem, renameItem, copyItem, moveItem,
    applyManuscriptMutation, runWithDeferredFileEvents, refresh, refreshSummary: fetchSummary, refreshAfterAgentFileChange, refreshAll, refreshBooks: fetchBooks,
  }
}

export function workspaceChangeAffectsSummary(change: WorkspaceFileChange): boolean {
  const path = change.path.replace(/^\.\//, '').replace(/\/+$/, '')
  return path === 'book.json' || path === 'ideas.md' || path === 'chapters' || path.startsWith('chapters/')
    || path === 'setting' || path === 'setting/outline.md' || path === 'setting/chapter-groups' || path.startsWith('setting/chapter-groups/')
}
