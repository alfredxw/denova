import { useState, useEffect, useCallback, useRef } from 'react'
import { isManuscriptPathWithin, remapManuscriptPath } from '@/components/workbench/outline/manuscript-paths'
import type { WorkspaceChangeEvent, WorkspaceChangeImpact, WorkspaceFileChange } from '@/features/changes/types'
import { WorkspaceFileRevisionConflictError } from '@/hooks/useAutoSave'
import { APIError, getBookshelf, getCurrentWorkspace, getProjectBookSummary, getProjectBookTree, readProjectFile, saveProjectFile, type BookRecord, type BookSortMode, type ManuscriptMutationResult, type WorkspaceSummary } from '@/lib/api'
import { applyProjectFileOperations, type ProjectFileDocument, type ProjectFileOperation } from '@/lib/api-client/project-files'
import { MISSING_WORKSPACE_REVISION } from '@/lib/api-client/workspace'
import { workspaceFileKind } from '@/lib/workspace-file-kind'
import { useProjectFileEvents } from './useProjectFileEvents'

export interface FileNode { name: string; type: 'file' | 'dir'; children?: FileNode[] }
type SelectFileResult = 'selected' | 'missing' | 'unavailable'
const pathContainsFile = (path: string, file: string) => path === file || file.startsWith(`${path}/`)
const imageDoc = (projectId: string, path: string, revision = ''): ProjectFileDocument => ({
  project_id: projectId, path, revision, kind: 'image', mime_type: 'application/octet-stream', size: 0, editable: false,
})

const WAKEUP_REFRESH_COOLDOWN_MS = 30_000
const TAB_REVALIDATE_COOLDOWN_MS = 10_000
const SELF_SAVE_ECHO_WINDOW_MS = 1_500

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

  const r = useRef({
    fileDocuments, selectedFile: null as string | null, workspace, projectId,
    epoch: 0, workspaceReq: 0, initialStarted: false, treeReq: 0, summaryReq: 0, booksReq: 0,
    bgSummaryRefresh: null as Promise<void> | null, bgSummaryQueued: false,
    fileVersions: new Map<string, { revision: string; projectId: string; generation: number }>(),
    fileSyncedAt: new Map<string, number>(),
    recentSelfSaves: new Map<string, { projectId: string; revision: string; savedAt: number }>(),
    lastWakeupAt: 0,
    deferredDepth: 0, deferredEvents: [] as WorkspaceChangeEvent[],
    fileReadGens: new Map<string, number>(), selectReq: 0, previewVersion: 0,
  }).current
  r.selectedFile = selectedFile; r.workspace = workspace; r.projectId = projectId

  const cacheFileDocument = useCallback((next: ProjectFileDocument) => {
    const prev = r.fileDocuments.get(next.path)
    if (prev && prev.project_id === next.project_id && prev.revision === next.revision && prev.content === next.content
      && prev.kind === next.kind && prev.mime_type === next.mime_type && prev.size === next.size && prev.editable === next.editable) return prev
    const docs = new Map(r.fileDocuments).set(next.path, next)
    r.fileDocuments = docs; setFileDocuments(docs)
    return next
  }, [r])

  const setFileDocument = useCallback((next: ProjectFileDocument | null) => setFileDocumentState(next ? cacheFileDocument(next) : null), [cacheFileDocument])
  const publishDocument = useCallback((path: string, doc: ProjectFileDocument) => {
    if (r.selectedFile === path) setFileDocument(doc)
    else cacheFileDocument(doc)
  }, [cacheFileDocument, r, setFileDocument])

  const clearDocumentCache = useCallback((clearSnapshot: boolean, nextLoading?: boolean) => {
    r.treeReq += 1; r.summaryReq += 1; r.selectReq += 1
    r.fileVersions.clear(); r.fileReadGens.clear(); r.fileSyncedAt.clear(); r.recentSelfSaves.clear()
    r.fileDocuments = new Map(); setFileDocuments(r.fileDocuments)
    setSelectedFile(null); setFileDocumentState(null)
    if (clearSnapshot) {
      r.bgSummaryRefresh = null; r.bgSummaryQueued = false; r.previewVersion = 0
      setTree([]); setSummary(null)
      if (nextLoading !== undefined) setLoading(nextLoading)
    }
  }, [r])

  useEffect(() => {
    const retained = new Set(options.retainedFilePaths)
    if (r.selectedFile) retained.add(r.selectedFile)
    if ([...r.fileDocuments.keys()].every((p) => retained.has(p))) return
    r.fileDocuments = new Map([...r.fileDocuments].filter(([p]) => retained.has(p)))
    setFileDocuments(r.fileDocuments)
  }, [fileDocuments, options.retainedFilePaths, r, selectedFile])

  const setWorkspaceIdentity = useCallback((nextWorkspace: string, nextProjectId: string) => {
    const normalizedId = nextWorkspace ? nextProjectId.trim() : ''
    if (r.workspace === nextWorkspace && r.projectId === normalizedId) return
    const changed = r.workspace !== nextWorkspace
    r.workspace = nextWorkspace; r.projectId = normalizedId
    if (changed) { r.epoch += 1; clearDocumentCache(true, Boolean(nextWorkspace)) }
    setWorkspaceIdentityState({ workspace: nextWorkspace, projectId: normalizedId })
  }, [clearDocumentCache, r])

  const recordFileVersion = useCallback((targetProjectId: string, path: string, revision: string) => {
    const prev = r.fileVersions.get(path)
    r.fileVersions.set(path, { revision, projectId: targetProjectId, generation: prev?.projectId === targetProjectId ? prev.generation + 1 : 1 })
  }, [r])

  const beginFileRead = useCallback((targetProjectId: string, path: string) => {
    const key = `${targetProjectId}\u0000${path}`
    const generation = (r.fileReadGens.get(key) ?? 0) + 1
    r.fileReadGens.set(key, generation)
    return { key, generation }
  }, [r])

  const fetchWorkspace = useCallback(async () => {
    const id = ++r.workspaceReq, epoch = r.epoch
    try {
      const data = await getCurrentWorkspace()
      if (id !== r.workspaceReq || epoch !== r.epoch) return
      setWorkspaceIdentity(data.workspace || '', data.project_id || ''); setWorkspaceLoaded(true)
    } catch (e) {
      if (id !== r.workspaceReq || epoch !== r.epoch) return
      console.error('[useWorkspace] failed to load the active workspace', e)
      setWorkspaceIdentity('', ''); setWorkspaceLoaded(true)
    }
  }, [r, setWorkspaceIdentity])

  const fetchBookSnapshot = useCallback(async (opts: { showLoading?: boolean; clearOnError?: boolean } = {}, projection: 'tree' | 'summary' | 'all' = 'all') => {
    const showLoading = opts.showLoading ?? true, clearOnError = opts.clearOnError ?? true
    const targetProjectId = projectId, epoch = r.epoch
    const treeReq = projection === 'summary' ? r.treeReq : ++r.treeReq
    const summaryReq = projection === 'tree' ? r.summaryReq : ++r.summaryReq
    if (!targetProjectId) {
      if (projection !== 'summary') { setTree([]); setLoading(false) }
      if (projection !== 'tree') setSummary(null)
      return
    }
    if (showLoading && projection !== 'summary') setLoading(true)
    const isCurrent = () => epoch === r.epoch && r.projectId === targetProjectId
      && (projection === 'summary' || r.treeReq === treeReq) && (projection === 'tree' || r.summaryReq === summaryReq)
    try {
      const [nextTree, nextSummary] = await Promise.all([
        projection === 'summary' ? Promise.resolve<FileNode[] | null>(null) : (getProjectBookTree(targetProjectId) as Promise<FileNode[]>),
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
  }, [projectId, r])

  const fetchSummary = useCallback((opts: { showLoading?: boolean; clearOnError?: boolean } = {}) => fetchBookSnapshot(opts, 'summary'), [fetchBookSnapshot])

  const queueSummaryRefreshAfterSave = useCallback(() => {
    if (r.bgSummaryRefresh) { r.bgSummaryQueued = true; return }
    const run = () => {
      r.bgSummaryQueued = false
      const req = fetchSummary({ clearOnError: false })
      r.bgSummaryRefresh = req
      void req.finally(() => { if (r.bgSummaryRefresh === req) { r.bgSummaryRefresh = null; if (r.bgSummaryQueued) run() } })
    }
    run()
  }, [fetchSummary, r])

  const fetchBooks = useCallback(async () => {
    const id = ++r.booksReq
    try {
      const bookshelf = await getBookshelf()
      if (id !== r.booksReq) return
      setBooks(bookshelf.books); setBookSortMode(bookshelf.sort_mode)
    } catch (e) {
      if (id !== r.booksReq) return
      console.error('[useWorkspace] failed to load the bookshelf', e)
      setBooks([]); setBookSortMode('recent')
    } finally { if (id === r.booksReq) setBooksLoaded(true) }
  }, [r])

  useEffect(() => { if (!r.initialStarted) { r.initialStarted = true; void Promise.all([fetchWorkspace(), fetchBooks()]) } }, [fetchBooks, fetchWorkspace, r])
  useEffect(() => {
    if (!workspaceLoaded) return
    if (!workspace) { clearDocumentCache(true, false); return }
    if (projectId) void fetchBookSnapshot()
  }, [clearDocumentCache, fetchBookSnapshot, projectId, workspace, workspaceLoaded])

  const clearSelectedFile = useCallback(() => { r.selectReq += 1; r.selectedFile = null; setSelectedFile(null); setFileDocumentState(null) }, [r])

  const refreshSelectedFile = useCallback(async function refreshOpenFile(targetProjectId: string, currentFile: string, deleted = false): Promise<void> {
    const readReq = beginFileRead(targetProjectId, currentFile)
    const initialRev = r.fileDocuments.get(currentFile)?.revision
    const isTarget = () => r.fileReadGens.get(readReq.key) === readReq.generation && r.projectId === targetProjectId
      && (r.selectedFile === currentFile || r.fileDocuments.has(currentFile))
    const markMissing = () => {
      const curDoc = r.fileDocuments.get(currentFile)
      if (curDoc) publishDocument(currentFile, { ...curDoc, revision: MISSING_WORKSPACE_REVISION })
      recordFileVersion(targetProjectId, currentFile, MISSING_WORKSPACE_REVISION)
    }
    if (deleted) { if (isTarget()) markMissing(); return }
    if (workspaceFileKind(currentFile) === 'image') {
      if (!isTarget()) return
      const rev = `watch:${++r.previewVersion}`, curDoc = r.fileDocuments.get(currentFile)
      publishDocument(currentFile, curDoc ? { ...curDoc, revision: rev } : imageDoc(targetProjectId, currentFile, rev))
      return
    }
    try {
      const data = await readProjectFile(targetProjectId, currentFile)
      if (!isTarget() || data.project_id !== targetProjectId) return
      const curRev = r.fileDocuments.get(currentFile)?.revision
      if (curRev !== initialRev && data.revision !== curRev) return refreshOpenFile(targetProjectId, currentFile)
      r.fileSyncedAt.set(currentFile, Date.now())
      publishDocument(currentFile, data); recordFileVersion(data.project_id, currentFile, data.revision || '')
    } catch (error) {
      if (!isTarget()) return
      if (error instanceof APIError && error.status === 404) { markMissing(); return }
      console.error('[useWorkspace] failed to refresh selected workspace file', { projectId: targetProjectId, path: currentFile, error })
    }
  }, [beginFileRead, publishDocument, r, recordFileVersion])

  useEffect(() => {
    if (!autoRefreshEnabled || !workspaceLoaded || !workspace || loading) return
    let cancelled = false, inFlight: Promise<void> | null = null
    const wakeup = () => {
      if (cancelled || document.visibilityState !== 'visible' || inFlight) return
      const now = Date.now()
      if (now - r.lastWakeupAt < WAKEUP_REFRESH_COOLDOWN_MS) return
      r.lastWakeupAt = now
      const pid = r.projectId
      const activeFile = pid && r.selectedFile && r.fileDocuments.has(r.selectedFile) ? [refreshSelectedFile(pid, r.selectedFile)] : []
      inFlight = Promise.all([fetchBookSnapshot({ showLoading: false, clearOnError: false }), ...activeFile]).then(() => undefined).finally(() => { inFlight = null })
    }
    const onVis = () => { if (document.visibilityState === 'visible') wakeup() }
    window.addEventListener('focus', wakeup); document.addEventListener('visibilitychange', onVis)
    return () => { cancelled = true; window.removeEventListener('focus', wakeup); document.removeEventListener('visibilitychange', onVis) }
  }, [autoRefreshEnabled, fetchBookSnapshot, loading, projectId, r, refreshSelectedFile, workspace, workspaceLoaded])

  const readUncachedFile = useCallback(async (targetProjectId: string, path: string, isStillValid?: () => boolean): Promise<{ status: 'loaded'; data: ProjectFileDocument } | { status: 'missing' | 'unavailable' }> => {
    const { key, generation } = beginFileRead(targetProjectId, path)
    try {
      const data = await readProjectFile(targetProjectId, path)
      if ((isStillValid && !isStillValid()) || r.fileReadGens.get(key) !== generation || r.projectId !== targetProjectId || data.project_id !== targetProjectId) return { status: 'unavailable' }
      r.fileSyncedAt.set(path, Date.now())
      recordFileVersion(data.project_id, path, data.revision || '')
      return { status: 'loaded', data }
    } catch (error) {
      if (error instanceof APIError && error.status === 404) return { status: 'missing' }
      console.error('[useWorkspace] failed to read project file', { projectId: targetProjectId, path, error })
      return { status: 'unavailable' }
    }
  }, [beginFileRead, r, recordFileVersion])

  const ensureFileDocument = useCallback(async (path: string): Promise<'loaded' | 'missing' | 'unavailable'> => {
    const pid = r.projectId
    if (!pid || !path) return 'unavailable'
    if (r.fileDocuments.get(path)?.project_id === pid) {
      if (Date.now() - (r.fileSyncedAt.get(path) ?? 0) >= TAB_REVALIDATE_COOLDOWN_MS) void refreshSelectedFile(pid, path)
      return 'loaded'
    }
    if (workspaceFileKind(path) === 'image') { cacheFileDocument(imageDoc(pid, path)); return 'loaded' }
    const result = await readUncachedFile(pid, path)
    if (result.status !== 'loaded') return result.status
    cacheFileDocument(result.data)
    return 'loaded'
  }, [cacheFileDocument, r, readUncachedFile, refreshSelectedFile])

  const selectFile = useCallback(async (path: string): Promise<SelectFileResult> => {
    if (r.selectedFile === path) return 'selected'
    const pid = r.projectId, reqId = ++r.selectReq
    const commit = (doc: ProjectFileDocument) => { r.selectedFile = path; setSelectedFile(path); setFileDocument(doc) }
    const cached = r.fileDocuments.get(path)
    if (cached?.project_id === pid) {
      commit(cached)
      if (Date.now() - (r.fileSyncedAt.get(path) ?? 0) >= TAB_REVALIDATE_COOLDOWN_MS) void refreshSelectedFile(pid, path)
      return 'selected'
    }
    if (workspaceFileKind(path) === 'image') { commit(imageDoc(pid, path)); return 'selected' }
    if (!pid) return 'unavailable'
    const result = await readUncachedFile(pid, path, () => reqId === r.selectReq)
    if (result.status !== 'loaded') return result.status
    commit(result.data)
    return 'selected'
  }, [r, readUncachedFile, refreshSelectedFile, setFileDocument])

  const refreshAfterWorkspaceFileEvent = useCallback(async (event: WorkspaceChangeEvent) => {
    const pid = r.projectId
    if (!r.workspace || !pid || event.project_id !== pid) return
    if (r.deferredDepth > 0) { r.deferredEvents.push(event); return }
    const now = Date.now()
    for (const [savedPath, entry] of r.recentSelfSaves) {
      if (now - entry.savedAt > SELF_SAVE_ECHO_WINDOW_MS) r.recentSelfSaves.delete(savedPath)
    }
    const changes = event.changes ?? [], refreshes: Promise<void>[] = []
    const consumedSelfSaves = new Set<string>()
    const isConsumedSelfEcho = (ch: WorkspaceFileChange) => {
      if (event.resync || ch.type === 'added' || ch.type === 'deleted') return false
      const entry = r.recentSelfSaves.get(ch.path)
      if (!entry || entry.projectId !== pid || now - entry.savedAt > SELF_SAVE_ECHO_WINDOW_MS) return false
      if (r.fileDocuments.get(ch.path)?.revision !== entry.revision) return false
      consumedSelfSaves.add(ch.path)
      return true
    }
    const externalChanges = changes.filter((ch) => !isConsumedSelfEcho(ch))
    for (const savedPath of consumedSelfSaves) r.recentSelfSaves.delete(savedPath)
    const structureChanged = event.resync || externalChanges.some((c) => c.type === 'added' || c.type === 'deleted')
    const summaryChanged = event.resync || externalChanges.some(workspaceChangeAffectsSummary)
    if (structureChanged || summaryChanged) refreshes.push(fetchBookSnapshot({ showLoading: false, clearOnError: false }, structureChanged && summaryChanged ? 'all' : structureChanged ? 'tree' : 'summary'))
    for (const currentFile of r.fileDocuments.keys()) {
      let latest: 'present' | 'deleted' | null = null
      for (let i = externalChanges.length - 1; i >= 0; i -= 1) {
        const ch = externalChanges[i]
        if (ch.type === 'deleted' && pathContainsFile(ch.path, currentFile)) { latest = 'deleted'; break }
        if (ch.path === currentFile && ch.type !== 'deleted') { latest = 'present'; break }
      }
      if (event.resync || latest === 'present') refreshes.push(refreshSelectedFile(pid, currentFile))
      else if (latest === 'deleted') refreshes.push(refreshSelectedFile(pid, currentFile, true))
    }
    if (refreshes.length > 0) await Promise.all(refreshes)
  }, [fetchBookSnapshot, r, refreshSelectedFile])

  useProjectFileEvents(projectId, refreshAfterWorkspaceFileEvent)

  const saveFileDraft = useCallback(async (path: string, content: string, draftBaseRevision: string) => {
    if (!projectId || !path) throw new Error('project ID and path are required to save an editor draft')
    const targetProjectId = r.fileVersions.get(path)?.projectId || projectId
    let result: Awaited<ReturnType<typeof saveProjectFile>>
    try {
      result = await saveProjectFile(targetProjectId, path, content, draftBaseRevision)
    } catch (error) {
      if (error instanceof APIError && error.code === 'revision_conflict') {
        try {
          const latest = await readProjectFile(targetProjectId, path)
          if (latest.project_id !== targetProjectId) throw error
          if (r.projectId === targetProjectId && r.fileDocuments.has(path)) { publishDocument(path, latest); recordFileVersion(targetProjectId, path, latest.revision || '') }
          throw new WorkspaceFileRevisionConflictError(error, { workspace: targetProjectId, content: latest.content || '', revision: latest.revision || '' })
        } catch (reloadError) {
          if (reloadError instanceof WorkspaceFileRevisionConflictError) throw reloadError
          console.error('[useWorkspace] failed to reload editor file after revision conflict', { path, targetProjectId, reloadError })
        }
      }
      throw error
    }
    if (result.revision && r.projectId === targetProjectId) {
      const now = Date.now()
      r.fileSyncedAt.set(path, now)
      r.recentSelfSaves.set(path, { projectId: targetProjectId, revision: result.revision, savedAt: now })
      const curVer = r.fileVersions.get(path)
      if (curVer?.projectId === targetProjectId && curVer.revision === draftBaseRevision) recordFileVersion(targetProjectId, path, result.revision)
      const curDoc = r.fileDocuments.get(path)
      if (curDoc?.revision === draftBaseRevision) publishDocument(path, { ...curDoc, content, revision: result.revision, size: new TextEncoder().encode(content).byteLength })
    }
    if (workspaceChangeAffectsSummary({ path, type: 'updated' })) {
      queueSummaryRefreshAfterSave()
    }
    return result
  }, [projectId, publishDocument, queueSummaryRefreshAfterSave, r, recordFileVersion])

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

  return {
    tree, loading, selectedFile, fileDocument, fileDocuments, workspace, projectId, workspaceLoaded, summary, books, booksLoaded, bookSortMode,
    selectFile, ensureFileDocument, clearSelectedFile, saveFileDraft, refreshSummary: fetchSummary, refreshBooks: fetchBooks,
    createItem: useCallback(async (path: string, type: 'file' | 'dir') => { await applyOp({ kind: 'create', path, type, content: '' }); await fetchBookSnapshot() }, [applyOp, fetchBookSnapshot]),
    copyItem: useCallback(async (from: string, to: string) => { await applyOp({ kind: 'copy', path: from, to }); await fetchBookSnapshot() }, [applyOp, fetchBookSnapshot]),
    deleteItem: useCallback(async (path: string) => {
      await applyOp({ kind: 'delete', path })
      if (selectedFile && pathContainsFile(path, selectedFile)) { setSelectedFile(null); setFileDocumentState(null) }
      await fetchBookSnapshot()
    }, [applyOp, fetchBookSnapshot, selectedFile]),
    renameItem: useCallback(async (path: string, newName: string) => { const res = await applyOp({ kind: 'rename', path, new_name: newName }); await remapSelectedAfterMove(path, res.path || path) }, [applyOp, remapSelectedAfterMove]),
    moveItem: useCallback(async (from: string, to: string) => { const res = await applyOp({ kind: 'move', path: from, to }); await remapSelectedAfterMove(from, res.path || to) }, [applyOp, remapSelectedAfterMove]),
    applyManuscriptMutation: useCallback(async ({ deleted_path: deletedPath, renames }: Pick<ManuscriptMutationResult, 'deleted_path' | 'renames'>) => {
      const headingUpdated = new Set(renames.filter((x) => x.heading_updated).map((x) => x.from))
      const keep = (p: string) => (!deletedPath || !isManuscriptPathWithin(deletedPath, p)) && !headingUpdated.has(p)
      const nextDocs = new Map<string, ProjectFileDocument>()
      for (const [p, doc] of r.fileDocuments) if (keep(p)) { const m = remapManuscriptPath(p, renames); nextDocs.set(m, m === p ? doc : { ...doc, path: m }) }
      r.fileDocuments = nextDocs; setFileDocuments(nextDocs)
      const nextVers = new Map<string, { revision: string; projectId: string; generation: number }>()
      for (const [p, v] of r.fileVersions) if (keep(p)) nextVers.set(remapManuscriptPath(p, renames), v)
      r.fileVersions = nextVers
      const cur = r.selectedFile
      if (cur) {
        if (deletedPath && isManuscriptPathWithin(deletedPath, cur)) { r.selectedFile = null; setSelectedFile(null); setFileDocumentState(null) }
        else {
          const mapped = remapManuscriptPath(cur, renames)
          const cached = !headingUpdated.has(cur) ? nextDocs.get(mapped) : undefined
          if (mapped !== cur || headingUpdated.has(cur)) {
            if (cached) { r.selectedFile = mapped; setSelectedFile(mapped); setFileDocumentState(cached) }
            else { r.selectedFile = null; setSelectedFile(mapped); await selectFile(mapped) }
          }
        }
      }
      await fetchBookSnapshot()
    }, [fetchBookSnapshot, r, selectFile]),
    runWithDeferredFileEvents: useCallback(async <T,>(action: () => Promise<T>): Promise<T> => {
      r.deferredDepth += 1
      try { return await action() } finally {
        r.deferredDepth -= 1
        if (r.deferredDepth === 0 && r.deferredEvents.length > 0) {
          const queued = r.deferredEvents; r.deferredEvents = []
          for (const event of queued) void refreshAfterWorkspaceFileEvent(event)
        }
      }
    }, [r, refreshAfterWorkspaceFileEvent]),
    refresh: useCallback(async () => { if (!workspace) clearDocumentCache(true, false); else await fetchBookSnapshot() }, [clearDocumentCache, fetchBookSnapshot, workspace]),
    refreshAfterAgentFileChange: useCallback(async (changedPath?: string, impact: WorkspaceChangeImpact = 'structure') => {
      if (!projectId) return
      const openRefreshes = [...r.fileDocuments.keys()].filter((p) => !changedPath || changedPath === p || changedPath.endsWith(`/${p}`)).map((p) => refreshSelectedFile(projectId, p))
      await Promise.all([fetchBookSnapshot({ showLoading: false, clearOnError: false }, impact === 'structure' ? 'all' : 'summary'), ...openRefreshes])
    }, [fetchBookSnapshot, projectId, r, refreshSelectedFile]),
    refreshAll: useCallback(async () => {
      clearDocumentCache(false)
      await Promise.all([fetchWorkspace(), fetchBooks()])
      if (r.projectId === projectId) await fetchBookSnapshot()
    }, [clearDocumentCache, fetchBookSnapshot, fetchBooks, fetchWorkspace, projectId, r]),
  }
}

export function workspaceChangeAffectsSummary(change: WorkspaceFileChange): boolean {
  const path = change.path.replace(/^\.\//, '').replace(/\/+$/, '')
  return path === 'book.json' || path === 'ideas.md' || path === 'chapters' || path.startsWith('chapters/')
    || path === 'setting' || path === 'setting/outline.md' || path === 'setting/chapter-groups' || path.startsWith('setting/chapter-groups/')
}
