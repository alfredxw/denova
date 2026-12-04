import { useCallback, useEffect, useRef, useState, type Dispatch, type SetStateAction } from 'react'
import type { LoreItem, WorkspaceSummary } from '@/lib/api'
import type { ProjectFileDocument } from '@/lib/api-client/project-files'
import { MISSING_WORKSPACE_REVISION } from '@/lib/api-client/workspace'
import {
  EMPTY_REFERENCE_PANE_STATE,
  closeReferencePane as closeReferencePaneState,
  currentReferenceTarget,
  navigateReferenceHistory as stepReferenceHistory,
  openReferenceTarget as pushReferenceTarget,
  persistReferencePanePreference,
  readReferencePanePreference,
  resolveDefaultReferenceTarget,
  rewriteReferencePanePaths,
  shouldAutoCollapseOutlineForSplit,
  type WritingReferencePaneState,
  type WritingReferenceTarget,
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
  projectId,
  state,
  setState,
  summary,
  selectedFile,
  loreItems,
  fileDocuments,
  ensureFileDocument,
  selectPrimaryFile,
  outlineVisible,
  setOutlineVisible,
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

  // Hydrate per-project preference whenever the active book changes.
  useEffect(() => {
    autoCollapsedOutlineRef.current = false
    loadRequestRef.current += 1
    setFileLoadStatus('idle')
    if (!projectId) {
      hydratedProjectRef.current = ''
      setState(EMPTY_REFERENCE_PANE_STATE)
      return
    }
    hydratedProjectRef.current = projectId
    setState(readReferencePanePreference(projectId))
  }, [projectId, setState])

  // Persist open state and active target once hydrated for the current project.
  useEffect(() => {
    if (!projectId || hydratedProjectRef.current !== projectId) return
    persistReferencePanePreference(projectId, state)
  }, [projectId, state])

  const activeTarget = state.open ? currentReferenceTarget(state) : null
  const activeFilePath = activeTarget?.kind === 'file' ? activeTarget.path : ''
  const cachedDocument = activeFilePath ? fileDocuments.get(activeFilePath) : undefined
  const cachedMissing = Boolean(cachedDocument && cachedDocument.project_id === projectId && cachedDocument.revision === MISSING_WORKSPACE_REVISION)
  const hasValidCachedDocument = Boolean(cachedDocument && cachedDocument.project_id === projectId && !cachedMissing)

  useEffect(() => {
    if (!projectId || !activeFilePath) {
      setFileLoadStatus('idle')
      return
    }
    if (cachedMissing) {
      setFileLoadStatus('missing')
      return
    }
    const requestId = ++loadRequestRef.current
    if (!hasValidCachedDocument) setFileLoadStatus('loading')
    let cancelled = false
    void ensureFileDocument(activeFilePath).then((result) => {
      if (cancelled || requestId !== loadRequestRef.current) return
      if (result === 'loaded') setFileLoadStatus('ready')
      else if (result === 'missing') setFileLoadStatus('missing')
      else setFileLoadStatus('error')
    })
    return () => {
      cancelled = true
    }
  }, [activeFilePath, cachedMissing, ensureFileDocument, hasValidCachedDocument, projectId, reloadNonce])

  const effectiveFileLoadStatus: ReferenceFileLoadStatus = !activeFilePath
    ? 'idle'
    : cachedMissing || fileLoadStatus === 'missing'
      ? 'missing'
      : hasValidCachedDocument
        ? 'ready'
        : fileLoadStatus

  const maybeAutoCollapseOutline = useCallback(() => {
    if (typeof window === 'undefined' || window.innerWidth < MOBILE_BREAKPOINT_PX) return
    const centerWidthPx = centerWidthGetterRef.current?.() ?? 0
    if (shouldAutoCollapseOutlineForSplit({ centerWidthPx, outlineVisible: outlineVisibleRef.current })) {
      autoCollapsedOutlineRef.current = true
      setOutlineVisible(false)
    }
  }, [setOutlineVisible])

  const maybeRestoreAutoCollapsedOutline = useCallback(() => {
    if (!autoCollapsedOutlineRef.current) return
    autoCollapsedOutlineRef.current = false
    if (!outlineVisibleRef.current) {
      setOutlineVisible(true)
    }
  }, [setOutlineVisible])

  const openTarget = useCallback((target: WritingReferenceTarget) => {
    const wasOpen = stateRef.current.open
    setState((current) => pushReferenceTarget(current, target))
    if (!wasOpen) maybeAutoCollapseOutline()
  }, [maybeAutoCollapseOutline, setState])

  const closePane = useCallback(() => {
    if (!stateRef.current.open) return
    setState((current) => closeReferencePaneState(current))
    maybeRestoreAutoCollapsedOutline()
  }, [maybeRestoreAutoCollapsedOutline, setState])

  const togglePane = useCallback(() => {
    const current = stateRef.current
    if (current.open) {
      closePane()
      return
    }
    const existing = currentReferenceTarget(current)
    if (existing) {
      setState((prev) => ({ ...prev, open: true }))
      maybeAutoCollapseOutline()
      return
    }
    const defaultTarget = resolveDefaultReferenceTarget({ summary, selectedFile, loreItems })
    if (defaultTarget) {
      setState((prev) => pushReferenceTarget(prev, defaultTarget))
    } else {
      setState((prev) => ({ ...prev, open: true }))
    }
    maybeAutoCollapseOutline()
  }, [closePane, loreItems, maybeAutoCollapseOutline, selectedFile, setState, summary])

  const navigateHistory = useCallback((direction: -1 | 1) => {
    setState((current) => stepReferenceHistory(current, direction))
  }, [setState])

  const swapWithPrimary = useCallback(async (target: WritingReferenceTarget) => {
    if (target.kind !== 'file') return
    const previousPrimary = selectedFile
    const switched = await selectPrimaryFile(target.path)
    if (!switched) return
    if (previousPrimary && previousPrimary !== target.path) {
      setState((current) => pushReferenceTarget(current, { kind: 'file', path: previousPrimary }))
    }
  }, [selectPrimaryFile, selectedFile, setState])

  const retryFileLoad = useCallback((_path: string) => {
    setFileLoadStatus('loading')
    setReloadNonce((value) => value + 1)
  }, [])

  const registerCenterWidthGetter = useCallback((getter: (() => number) | null) => {
    centerWidthGetterRef.current = getter
  }, [])

  const clearAutoCollapsedOutline = useCallback(() => {
    autoCollapsedOutlineRef.current = false
  }, [])

  const rewritePaths = useCallback((from: string, to: string) => {
    setState((current) => rewriteReferencePanePaths(current, from, to))
  }, [setState])

  const handleDeletedPath = useCallback((deletedPath: string) => {
    const current = currentReferenceTarget(stateRef.current)
    if (current?.kind === 'file' && (current.path === deletedPath || current.path.startsWith(`${deletedPath}/`))) {
      setFileLoadStatus('missing')
    }
  }, [])

  return {
    fileLoadStatus: effectiveFileLoadStatus,
    togglePane,
    openTarget,
    navigateHistory,
    closePane,
    swapWithPrimary,
    retryFileLoad,
    registerCenterWidthGetter,
    clearAutoCollapsedOutline,
    rewritePaths,
    handleDeletedPath,
  }
}
