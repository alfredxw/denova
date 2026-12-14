import { useCallback, useEffect, useRef, useState, type Dispatch, type SetStateAction } from 'react'
import type { LoreItem, WorkspaceSummary } from '@/lib/api'
import type { ProjectFileDocument } from '@/lib/api-client/project-files'
import { MISSING_WORKSPACE_REVISION } from '@/lib/api-client/workspace'
import {
  EMPTY_REFERENCE_PANE_STATE, closeReferencePane, currentReferenceTarget, navigateReferenceHistory,
  openReferenceTarget, persistReferencePanePreference, readReferencePanePreference,
  resolveDefaultReferenceTarget, rewriteReferencePanePaths, shouldAutoCollapseOutlineForSplit,
  type WritingReferencePaneState, type WritingReferenceTarget,
} from './reference-pane-state'
import type { ReferenceFileLoadStatus } from './WritingReferencePane'

const MOBILE_BREAKPOINT_PX = 768

export interface UseWritingReferencePaneOptions {
  projectId: string
  state: WritingReferencePaneState
  setState: Dispatch<SetStateAction<WritingReferencePaneState>>
  summary: WorkspaceSummary | null
  selectedFile: string | null
  loreItems: readonly LoreItem[]
  fileDocuments: ReadonlyMap<string, ProjectFileDocument>
  ensureFileDocument: (path: string) => Promise<'loaded' | 'missing' | 'unavailable'>
  selectPrimaryFile: (path: string) => Promise<boolean>
  outlineVisible: boolean
  setOutlineVisible: Dispatch<SetStateAction<boolean>>
}

/** Coordinates writing split-reference pane persistence, background loading, and narrow-screen outline yield. */
export function useWritingReferencePane({
  projectId, state, setState, summary, selectedFile, loreItems,
  fileDocuments, ensureFileDocument, selectPrimaryFile, outlineVisible, setOutlineVisible,
}: UseWritingReferencePaneOptions) {
  const [fileLoadStatus, setFileLoadStatus] = useState<ReferenceFileLoadStatus>('idle')
  const [reloadNonce, setReloadNonce] = useState(0)
  const autoCollapsedOutlineRef = useRef(false)
  const centerWidthGetterRef = useRef<(() => number) | null>(null)
  const hydratedProjectRef = useRef('')
  const loadRequestRef = useRef(0)
  const stateRef = useRef(state)
  stateRef.current = state
  const outlineVisibleRef = useRef(outlineVisible)
  outlineVisibleRef.current = outlineVisible

  useEffect(() => {
    autoCollapsedOutlineRef.current = false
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
  const cachedMissing = Boolean(cachedDoc && cachedDoc.project_id === projectId && cachedDoc.revision === MISSING_WORKSPACE_REVISION)
  const hasValidCached = Boolean(cachedDoc && cachedDoc.project_id === projectId && !cachedMissing)

  useEffect(() => {
    if (!projectId || !activeFilePath) { setFileLoadStatus('idle'); return }
    if (cachedMissing) { setFileLoadStatus('missing'); return }
    const requestId = ++loadRequestRef.current
    if (!hasValidCached) setFileLoadStatus('loading')
    let cancelled = false
    void ensureFileDocument(activeFilePath).then((result) => {
      if (cancelled || requestId !== loadRequestRef.current) return
      setFileLoadStatus(result === 'loaded' ? 'ready' : result === 'missing' ? 'missing' : 'error')
    })
    return () => { cancelled = true }
  }, [activeFilePath, cachedMissing, ensureFileDocument, hasValidCached, projectId, reloadNonce])

  const effectiveFileLoadStatus: ReferenceFileLoadStatus = !activeFilePath
    ? 'idle'
    : cachedMissing || fileLoadStatus === 'missing' ? 'missing' : hasValidCached ? 'ready' : fileLoadStatus

  const maybeAutoCollapseOutline = useCallback(() => {
    if (typeof window === 'undefined' || window.innerWidth < MOBILE_BREAKPOINT_PX) return
    if (shouldAutoCollapseOutlineForSplit({ centerWidthPx: centerWidthGetterRef.current?.() ?? 0, outlineVisible: outlineVisibleRef.current })) {
      autoCollapsedOutlineRef.current = true
      setOutlineVisible(false)
    }
  }, [setOutlineVisible])

  const openTarget = useCallback((target: WritingReferenceTarget) => {
    const wasOpen = stateRef.current.open
    setState((cur) => openReferenceTarget(cur, target))
    if (!wasOpen) maybeAutoCollapseOutline()
  }, [maybeAutoCollapseOutline, setState])

  const closePane = useCallback(() => {
    if (!stateRef.current.open) return
    setState((cur) => closeReferencePane(cur))
    if (autoCollapsedOutlineRef.current) {
      autoCollapsedOutlineRef.current = false
      if (!outlineVisibleRef.current) setOutlineVisible(true)
    }
  }, [setOutlineVisible, setState])

  const togglePane = useCallback(() => {
    const current = stateRef.current
    if (current.open) { closePane(); return }
    const defaultTarget = currentReferenceTarget(current) ? null : resolveDefaultReferenceTarget({ summary, selectedFile, loreItems })
    setState((prev) => (defaultTarget ? openReferenceTarget(prev, defaultTarget) : { ...prev, open: true }))
    maybeAutoCollapseOutline()
  }, [closePane, loreItems, maybeAutoCollapseOutline, selectedFile, setState, summary])

  const navigateHistory = useCallback((direction: -1 | 1) => setState((cur) => navigateReferenceHistory(cur, direction)), [setState])

  const swapWithPrimary = useCallback(async (target: WritingReferenceTarget) => {
    if (target.kind !== 'file') return
    const previousPrimary = selectedFile
    if (!(await selectPrimaryFile(target.path))) return
    if (previousPrimary && previousPrimary !== target.path) setState((cur) => openReferenceTarget(cur, { kind: 'file', path: previousPrimary }))
  }, [selectPrimaryFile, selectedFile, setState])

  const retryFileLoad = useCallback((_path: string) => { setFileLoadStatus('loading'); setReloadNonce((v) => v + 1) }, [])
  const registerCenterWidthGetter = useCallback((getter: (() => number) | null) => { centerWidthGetterRef.current = getter }, [])
  const clearAutoCollapsedOutline = useCallback(() => { autoCollapsedOutlineRef.current = false }, [])
  const rewritePaths = useCallback((from: string, to: string) => setState((cur) => rewriteReferencePanePaths(cur, from, to)), [setState])
  const handleDeletedPath = useCallback((deletedPath: string) => {
    const cur = currentReferenceTarget(stateRef.current)
    if (cur?.kind === 'file' && (cur.path === deletedPath || cur.path.startsWith(`${deletedPath}/`))) setFileLoadStatus('missing')
  }, [])

  return {
    fileLoadStatus: effectiveFileLoadStatus, togglePane, openTarget, navigateHistory, closePane,
    swapWithPrimary, retryFileLoad, registerCenterWidthGetter, clearAutoCollapsedOutline, rewritePaths, handleDeletedPath,
  }
}
