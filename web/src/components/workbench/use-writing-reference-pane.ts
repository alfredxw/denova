import { useCallback, useEffect, useRef, useState, type Dispatch, type SetStateAction } from 'react'
import type { LoreItem, WorkspaceSummary } from '@/lib/api'
import type { ProjectFileDocument } from '@/lib/api-client/project-files'
import { MISSING_WORKSPACE_REVISION } from '@/lib/api-client/workspace'
import {
  EMPTY_REFERENCE_PANE_STATE, closeReferencePane, currentReferenceTarget, navigateReferenceHistory,
  openReferenceTarget, persistReferencePanePreference, readReferencePanePreference,
  resolveDefaultReferenceTarget, rewriteReferencePanePaths, shouldAutoCollapseOutlineForSplit,
  type ReferenceFileLoadStatus, type WritingReferencePaneState, type WritingReferenceTarget,
} from './reference-pane-state'

export interface UseWritingReferencePaneOptions {
  projectId: string; state: WritingReferencePaneState; setState: Dispatch<SetStateAction<WritingReferencePaneState>>
  summary: WorkspaceSummary | null; selectedFile: string | null; loreItems: readonly LoreItem[]
  fileDocuments: ReadonlyMap<string, ProjectFileDocument>
  ensureFileDocument: (path: string) => Promise<'loaded' | 'missing' | 'unavailable'>
  selectPrimaryFile: (path: string) => Promise<boolean>
  outlineVisible: boolean; setOutlineVisible: Dispatch<SetStateAction<boolean>>
}

/** Coordinates writing split-reference pane persistence, background loading, and narrow-screen outline yield. */
export function useWritingReferencePane({
  projectId, state, setState, summary, selectedFile, loreItems,
  fileDocuments, ensureFileDocument, selectPrimaryFile, outlineVisible, setOutlineVisible,
}: UseWritingReferencePaneOptions) {
  const [fileLoadStatus, setFileLoadStatus] = useState<ReferenceFileLoadStatus>('idle')
  const [reloadNonce, setReloadNonce] = useState(0)
  const autoCollapsedRef = useRef(false)
  const centerWidthGetterRef = useRef<(() => number) | null>(null)
  const hydratedProjectRef = useRef('')
  const loadRequestRef = useRef(0)
  const latestRef = useRef({ state, outlineVisible })
  latestRef.current = { state, outlineVisible }

  useEffect(() => {
    autoCollapsedRef.current = false
    loadRequestRef.current += 1
    setFileLoadStatus('idle')
    hydratedProjectRef.current = projectId
    setState(projectId ? readReferencePanePreference(projectId) : EMPTY_REFERENCE_PANE_STATE)
  }, [projectId, setState])

  useEffect(() => {
    if (projectId && hydratedProjectRef.current === projectId) persistReferencePanePreference(projectId, state)
  }, [projectId, state])

  const activeTarget = state.open ? currentReferenceTarget(state) : null
  const activeFilePath = activeTarget?.kind === 'file' ? activeTarget.path : ''
  const cachedDoc = activeFilePath ? fileDocuments.get(activeFilePath) : undefined
  const cachedMissing = Boolean(cachedDoc?.project_id === projectId && cachedDoc.revision === MISSING_WORKSPACE_REVISION)
  const hasValidCached = Boolean(cachedDoc?.project_id === projectId && !cachedMissing)

  useEffect(() => {
    if (!projectId || !activeFilePath) { setFileLoadStatus('idle'); return }
    if (cachedMissing) { setFileLoadStatus('missing'); return }
    const reqId = ++loadRequestRef.current
    if (!hasValidCached) setFileLoadStatus('loading')
    let cancelled = false
    void ensureFileDocument(activeFilePath).then((res) => {
      if (!cancelled && reqId === loadRequestRef.current) setFileLoadStatus(res === 'loaded' ? 'ready' : res === 'missing' ? 'missing' : 'error')
    })
    return () => { cancelled = true }
  }, [activeFilePath, cachedMissing, ensureFileDocument, hasValidCached, projectId, reloadNonce])

  const maybeAutoCollapseOutline = useCallback(() => {
    if (typeof window === 'undefined' || window.innerWidth < 768) return
    if (shouldAutoCollapseOutlineForSplit({ centerWidthPx: centerWidthGetterRef.current?.() ?? 0, outlineVisible: latestRef.current.outlineVisible })) {
      autoCollapsedRef.current = true
      setOutlineVisible(false)
    }
  }, [setOutlineVisible])

  const openTarget = useCallback((target: WritingReferenceTarget) => {
    const wasOpen = latestRef.current.state.open
    setState((cur) => openReferenceTarget(cur, target))
    if (!wasOpen) maybeAutoCollapseOutline()
  }, [maybeAutoCollapseOutline, setState])

  const closePane = useCallback(() => {
    if (!latestRef.current.state.open) return
    setState(closeReferencePane)
    if (autoCollapsedRef.current) { autoCollapsedRef.current = false; if (!latestRef.current.outlineVisible) setOutlineVisible(true) }
  }, [setOutlineVisible, setState])

  const togglePane = useCallback(() => {
    const current = latestRef.current.state
    if (current.open) { closePane(); return }
    const defaultTarget = currentReferenceTarget(current) ? null : resolveDefaultReferenceTarget({ summary, selectedFile, loreItems })
    setState((prev) => (defaultTarget ? openReferenceTarget(prev, defaultTarget) : { ...prev, open: true }))
    maybeAutoCollapseOutline()
  }, [closePane, loreItems, maybeAutoCollapseOutline, selectedFile, setState, summary])

  const swapWithPrimary = useCallback(async (target: WritingReferenceTarget) => {
    if (target.kind !== 'file' || !(await selectPrimaryFile(target.path))) return
    if (selectedFile && selectedFile !== target.path) setState((cur) => openReferenceTarget(cur, { kind: 'file', path: selectedFile }))
  }, [selectPrimaryFile, selectedFile, setState])

  return {
    fileLoadStatus: (!activeFilePath ? 'idle' : cachedMissing || fileLoadStatus === 'missing' ? 'missing' : hasValidCached ? 'ready' : fileLoadStatus) as ReferenceFileLoadStatus,
    togglePane, openTarget, closePane, swapWithPrimary,
    navigateHistory: useCallback((direction: -1 | 1) => setState((cur) => navigateReferenceHistory(cur, direction)), [setState]),
    retryFileLoad: useCallback((_path: string) => { setFileLoadStatus('loading'); setReloadNonce((v) => v + 1) }, []),
    registerCenterWidthGetter: useCallback((getter: (() => number) | null) => { centerWidthGetterRef.current = getter }, []),
    clearAutoCollapsedOutline: useCallback(() => { autoCollapsedRef.current = false }, []),
    rewritePaths: useCallback((from: string, to: string) => setState((cur) => rewriteReferencePanePaths(cur, from, to)), [setState]),
    handleDeletedPath: useCallback((deletedPath: string) => {
      const cur = currentReferenceTarget(latestRef.current.state)
      if (cur?.kind === 'file' && (cur.path === deletedPath || cur.path.startsWith(`${deletedPath}/`))) setFileLoadStatus('missing')
    }, []),
  }
}
