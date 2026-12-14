import { useCallback, useEffect, useLayoutEffect, useRef, useState, type RefObject } from 'react'
import { toast } from '@/lib/toast'
import { useTranslation } from 'react-i18next'

import type { PreservedAutosaveConflict } from '@/lib/api-client/autosave-conflicts'
import { APIError, withErrorLogID } from '@/lib/api-client'
import { rebaseTextWithConflicts } from '@/lib/three-way-rebase'
import { registerDirtyDraftGuard } from '@/lib/autosave/dirty-draft-guard'
import { SaveLaneBlockedError } from '@/lib/autosave/save-lane'
import { WorkspaceFileRevisionConflictError } from '@/lib/autosave/workspace-file-revision-conflict'
import { useSaveLane } from '@/hooks/use-save-lane'
import { MISSING_WORKSPACE_REVISION } from '@/lib/api-client/workspace'
import type { SaveStatus } from './EditorSaveStatus'
import { preserveEditorConflict } from './editorConflictRecovery'

export type EditorFlushHandler = () => Promise<boolean>

/** Minimal document-editor contract required by the shared draft save lane. */
export interface EditorDraftAdapter {
  isAvailable: () => boolean
  readText: (fileName: string | null) => string
  subscribe: (onUpdate: () => void) => () => void
}

type EditorSaveResponse = boolean | { revision?: string }
type SaveMode = 'manual' | 'auto'

type SaveRequest = {
  workspace: string
  fileName: string
  mode: SaveMode
  force?: boolean
  recovery?: Promise<PreservedAutosaveConflict>
}

type SaveResult = {
  workspace: string
  fileName: string
  text: string
  mode: SaveMode
  conflictPaused?: boolean
  unchanged?: boolean
}

type ConflictRecovery = {
  key: string
  promise: Promise<PreservedAutosaveConflict> | null
  retry: () => Promise<PreservedAutosaveConflict>
}

export type ExternalContentConflict = {
  workspace: string
  fileName: string
  localContent: string
  externalContent: string
  mergedContent: string
  recoveryID?: string
  recoveryPath?: string
}

interface UseEditorDraftPersistenceOptions {
  /** Inactive retained editors keep autosaving but do not own navigation or Save commands. */
  active?: boolean
  workspace: string
  fileName: string | null
  content: string
  revision: string
  editor: EditorDraftAdapter | null
  editorContainerRef: RefObject<HTMLDivElement | null>
  onSave: (fileName: string, content: string, baseRevision: string) => Promise<EditorSaveResponse>
  saveSignal: number
  autoSaveEnabled: boolean
  autoSaveDelayMs?: number
  applyExternalContent: (
    fileName: string | null,
    content: string,
    options: { resetHistory: boolean; preserveSelection: boolean },
  ) => void
  onExternalConflict?: (conflict: { fileName: string; localContent: string; externalContent: string }) => void
  onFlushHandlerChange?: (handler: EditorFlushHandler | null) => void
}

interface EditorDraftPersistence {
  saveStatus: SaveStatus | null
  externalConflict: ExternalContentConflict | null
  externalConflictSaving: boolean
  handleSave: () => Promise<void>
  flushCurrentDraft: EditorFlushHandler
  loadExternalVersion: () => void
  keepLocalVersion: () => Promise<void>
}

const DEFAULT_AUTO_SAVE_DELAY_MS = 1500
const MAX_CONFLICT_RECONCILE_ATTEMPTS = 3
const AUTO_RETRY_DELAYS_MS = [2000, 4000, 8000, 16000, 30000] as const

const documentSaveKey = (workspace: string, fileName: string) => `${workspace}\u0000${fileName}`

function normalizeAutoSaveDelayMs(value: number | undefined): number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0
    ? Math.floor(value)
    : DEFAULT_AUTO_SAVE_DELAY_MS
}

function isRecoverableSaveError(error: unknown): boolean {
  if (error instanceof WorkspaceFileRevisionConflictError || error instanceof SaveLaneBlockedError) return false
  if (error instanceof DOMException && error.name === 'AbortError') return false
  if (error instanceof APIError) {
    return error.status === 0 || error.status === 408 || error.status === 429 || error.status >= 500
  }
  return true
}

/**
 * Single-document editor-first persistence controller.
 *
 * The live editor buffer is the sole source of draft truth. External reloads
 * and 409 CAS conflicts converge through reconcileExternalSnapshot so merged
 * content is always written to the editor before any follow-up save.
 */
export function useEditorDraftPersistence({
  active = true,
  workspace,
  fileName,
  content,
  revision,
  editor,
  editorContainerRef,
  onSave,
  saveSignal,
  autoSaveEnabled,
  autoSaveDelayMs,
  applyExternalContent,
  onExternalConflict,
  onFlushHandlerChange,
}: UseEditorDraftPersistenceOptions): EditorDraftPersistence {
  const { t } = useTranslation()
  const [saveStatus, setSaveStatus] = useState<SaveStatus | null>(null)
  const [externalConflict, setExternalConflict] = useState<ExternalContentConflict | null>(null)
  const [externalConflictSaving, setExternalConflictSaving] = useState(false)

  const statusTimerRef = useRef<number | null>(null)
  const retryRef = useRef<{ timer: number | null; attempt: number; active: boolean }>({ timer: null, attempt: 0, active: false })
  const currentRef = useRef({ workspace, fileName })
  const syncedRef = useRef({ workspace, fileName: null as string | null, content: '', revision: '' })
  const dirtyRef = useRef(false)
  const inFlightRef = useRef<{ workspace: string; fileName: string; text: string } | null>(null)
  const pendingModeRef = useRef<SaveMode | null>(null)
  const conflictRef = useRef<ExternalContentConflict | null>(null)
  const recoveryRef = useRef<ConflictRecovery | null>(null)
  const filePositionsRef = useRef(new Map<string, { scrollTop: number }>())
  const lastSaveSignalRef = useRef(saveSignal)
  const cancelLaneRef = useRef<() => void>(() => {})
  const scheduleRetryRef = useRef<() => void>(() => {})
  const callbacksRef = useRef({ onSave, autoSaveEnabled, applyExternalContent, onExternalConflict, t })
  callbacksRef.current = { onSave, autoSaveEnabled, applyExternalContent, onExternalConflict, t }

  const isCurrentDocument = (ws: string, file: string | null) =>
    currentRef.current.workspace === ws && currentRef.current.fileName === file

  const clearStatusTimer = useCallback(() => {
    if (statusTimerRef.current !== null) {
      window.clearTimeout(statusTimerRef.current)
      statusTimerRef.current = null
    }
  }, [])

  const scheduleStatusClear = useCallback((status: SaveStatus, delay: number) => {
    clearStatusTimer()
    statusTimerRef.current = window.setTimeout(() => {
      setSaveStatus(current => current === status ? null : current)
      statusTimerRef.current = null
    }, delay)
  }, [clearStatusTimer])

  const clearRetry = useCallback(() => {
    if (retryRef.current.timer !== null) window.clearTimeout(retryRef.current.timer)
    retryRef.current = { timer: null, attempt: 0, active: false }
  }, [])

  const updateConflict = useCallback((next: ExternalContentConflict | null) => {
    conflictRef.current = next
    setExternalConflict(next)
  }, [])

  const archiveConflict = useCallback((
    conflict: ExternalContentConflict,
    baseContent: string,
    baseRevision: string,
    externalRevision: string,
    conflictPaths: string[][] = [[]],
  ) => {
    const key = documentSaveKey(conflict.workspace, conflict.fileName)
    const retry = (): Promise<PreservedAutosaveConflict> => {
      const promise = preserveEditorConflict({
        workspace: conflict.workspace,
        fileName: conflict.fileName,
        baseContent,
        baseRevision,
        localContent: conflict.localContent,
        externalContent: conflict.externalContent,
        externalRevision,
        mergedContent: conflict.mergedContent,
        conflictPaths,
      })
      recoveryRef.current = { key, promise, retry }
      void promise.then((saved) => {
        const current = conflictRef.current
        if (!current || documentSaveKey(current.workspace, current.fileName) !== key) return
        updateConflict({ ...current, recoveryID: saved.id, recoveryPath: saved.path })
      }).catch((error) => {
        if (recoveryRef.current?.key === key && recoveryRef.current.promise === promise) {
          recoveryRef.current = { key, promise: null, retry }
        }
        console.error('[useEditorDraftPersistence.ts] failed to preserve concurrent editor versions', {
          workspace: conflict.workspace, path: conflict.fileName, error,
        })
        if (isCurrentDocument(conflict.workspace, conflict.fileName)) {
          clearStatusTimer()
          setSaveStatus('error')
          toast.error(withErrorLogID(callbacksRef.current.t('editor.externalConflict.archiveFailed'), error))
        }
      })
      return promise
    }
    return retry()
  }, [clearStatusTimer, updateConflict])

  /** Single entry point for both prop-driven external updates and 409 CAS reloads. */
  const reconcileExternalSnapshot = useCallback((
    targetWorkspace: string,
    targetFile: string,
    externalContent: string,
    externalRevision: string,
  ): { kind: 'clean' | 'conflict' } | { kind: 'merged'; content: string; dirty: boolean } => {
    if (!editor?.isAvailable() || !isCurrentDocument(targetWorkspace, targetFile)) return { kind: 'clean' }

    if (!dirtyRef.current) {
      const contentChanged = syncedRef.current.content !== externalContent
      syncedRef.current = { ...syncedRef.current, content: externalContent, revision: externalRevision }
      clearRetry()
      recoveryRef.current = null
      updateConflict(null)
      if (contentChanged) {
        callbacksRef.current.applyExternalContent(targetFile, externalContent, { resetHistory: true, preserveSelection: true })
      }
      return { kind: 'clean' }
    }

    const { content: baseContent, revision: baseRevision } = syncedRef.current
    const localContent = editor.readText(targetFile)
    const merged = rebaseTextWithConflicts(baseContent, localContent, externalContent)
    syncedRef.current = { ...syncedRef.current, content: externalContent, revision: externalRevision }
    dirtyRef.current = merged.value !== externalContent

    if (merged.value !== localContent) {
      callbacksRef.current.applyExternalContent(targetFile, merged.value, { resetHistory: false, preserveSelection: true })
    }

    if (merged.conflicts.length > 0) {
      const conflict: ExternalContentConflict = {
        workspace: targetWorkspace,
        fileName: targetFile,
        localContent,
        externalContent,
        mergedContent: merged.value,
      }
      clearRetry()
      cancelLaneRef.current()
      clearStatusTimer()
      setSaveStatus('dirty')
      updateConflict(conflict)
      setExternalConflictSaving(false)
      callbacksRef.current.onExternalConflict?.({ fileName: targetFile, localContent, externalContent })
      void archiveConflict(conflict, baseContent, baseRevision, externalRevision, merged.conflicts.map(c => c.path))
      return { kind: 'conflict' }
    }

    clearRetry()
    recoveryRef.current = null
    updateConflict(null)
    return { kind: 'merged', content: merged.value, dirty: dirtyRef.current }
  }, [archiveConflict, clearRetry, clearStatusTimer, editor, updateConflict])

  const lane = useSaveLane<SaveRequest, SaveResult>({
    scopeKey: documentSaveKey(workspace, fileName ?? ''),
    delayMs: normalizeAutoSaveDelayMs(autoSaveDelayMs),
    save: async ({ value: request }) => {
      const unchanged = (text = syncedRef.current.content): SaveResult => ({
        workspace: request.workspace, fileName: request.fileName, text, mode: request.mode, unchanged: true,
      })
      if (request.recovery) await request.recovery
      if (!editor?.isAvailable() || !isCurrentDocument(request.workspace, request.fileName)) return unchanged()

      // Read the live editor buffer at send time so older queued saves can never
      // overwrite freshly rebased content or newer edits.
      let textToSave = editor.readText(request.fileName)
      if (!request.force && textToSave === syncedRef.current.content) return unchanged(textToSave)

      clearRetry()
      clearStatusTimer()
      setSaveStatus(request.mode === 'auto' ? 'auto-saving' : 'manual-saving')

      for (let attempt = 0; attempt < MAX_CONFLICT_RECONCILE_ATTEMPTS; attempt += 1) {
        const baseRevision = syncedRef.current.revision
        const inFlight = { workspace: request.workspace, fileName: request.fileName, text: textToSave }
        inFlightRef.current = inFlight
        try {
          const response = await callbacksRef.current.onSave(request.fileName, textToSave, baseRevision)
          if (inFlightRef.current === inFlight) inFlightRef.current = null
          if (response === false) throw new Error(callbacksRef.current.t('editor.saveFailed'))
          const savedRevision = typeof response === 'object' && response?.revision ? response.revision : baseRevision
          if (isCurrentDocument(request.workspace, request.fileName)) {
            syncedRef.current = { ...syncedRef.current, content: textToSave, revision: savedRevision }
          }
          return { workspace: request.workspace, fileName: request.fileName, text: textToSave, mode: request.mode }
        } catch (error) {
          if (inFlightRef.current === inFlight) inFlightRef.current = null
          if (
            error instanceof WorkspaceFileRevisionConflictError
            && error.latest.workspace === request.workspace
            && isCurrentDocument(request.workspace, request.fileName)
            && attempt + 1 < MAX_CONFLICT_RECONCILE_ATTEMPTS
          ) {
            const reconciled = reconcileExternalSnapshot(
              request.workspace, request.fileName, error.latest.content, error.latest.revision,
            )
            if (reconciled.kind === 'conflict') {
              return { workspace: request.workspace, fileName: request.fileName, text: textToSave, mode: request.mode, conflictPaused: true }
            }
            if (reconciled.kind !== 'merged' || !reconciled.dirty) return unchanged(error.latest.content)
            textToSave = reconciled.content
            continue
          }
          throw error
        }
      }
      throw new Error(callbacksRef.current.t('editor.saveFailed'))
    },
    onSaved: (_queued, result) => {
      if (!isCurrentDocument(result.workspace, result.fileName) || result.conflictPaused) return
      clearRetry()
      const submittedIsCurrent = !editor?.isAvailable() || editor.readText(result.fileName) === result.text
      dirtyRef.current = !submittedIsCurrent
      if (!submittedIsCurrent) {
        clearStatusTimer()
        setSaveStatus('dirty')
        return
      }
      const conflict = conflictRef.current
      if (conflict && conflict.workspace === result.workspace && conflict.fileName === result.fileName) {
        recoveryRef.current = null
        updateConflict(null)
        setExternalConflictSaving(false)
      }
      if (result.unchanged) {
        clearStatusTimer()
        setSaveStatus(null)
        return
      }
      const status: SaveStatus = result.mode === 'auto' ? 'auto-saved' : 'manual-saved'
      setSaveStatus(status)
      scheduleStatusClear(status, result.mode === 'auto' ? 1400 : 2000)
    },
    onError: ({ value: request }, error) => {
      console.error('[useEditorDraftPersistence.ts] editor save failed', {
        workspace: request.workspace, path: request.fileName, baseRevision: syncedRef.current.revision, mode: request.mode, error,
      })
      if (!isCurrentDocument(request.workspace, request.fileName)) return
      clearStatusTimer()
      // Keep error visible until a subsequent edit or retry succeeds.
      setSaveStatus('error')
      if (request.mode === 'manual') toast.error(withErrorLogID(callbacksRef.current.t('editor.saveFailed'), error))
      if (
        callbacksRef.current.autoSaveEnabled
        && isRecoverableSaveError(error)
        && !conflictRef.current
        && syncedRef.current.revision !== MISSING_WORKSPACE_REVISION
      ) {
        retryRef.current.active = true
        scheduleRetryRef.current()
      }
    },
  })

  const { cancel: cancelLane, edit: editLane, flush, getSnapshot, hasWork, reload: reloadLane } = lane
  const clearPendingLane = useCallback(() => {
    pendingModeRef.current = null
    cancelLane()
  }, [cancelLane])
  cancelLaneRef.current = clearPendingLane

  const buildRequest = useCallback((mode: SaveMode, force = mode === 'manual'): SaveRequest | null => {
    const { workspace: ws, fileName: file } = currentRef.current
    if (!file) return null
    const key = documentSaveKey(ws, file)
    const recovery = recoveryRef.current?.key === key
      ? (recoveryRef.current.promise ?? recoveryRef.current.retry())
      : undefined
    return { workspace: ws, fileName: file, mode, force, recovery }
  }, [])

  const triggerRecoveryRetry = useCallback(() => {
    if (!retryRef.current.active) return
    if (!callbacksRef.current.autoSaveEnabled || !dirtyRef.current || conflictRef.current || syncedRef.current.revision === MISSING_WORKSPACE_REVISION) {
      clearRetry()
      return
    }
    const request = buildRequest('auto', false)
    if (!request) return
    pendingModeRef.current = 'auto'
    editLane(request)
    void flush()
  }, [buildRequest, clearRetry, editLane, flush])

  scheduleRetryRef.current = () => {
    if (retryRef.current.timer !== null || retryRef.current.attempt >= AUTO_RETRY_DELAYS_MS.length) return
    const delay = AUTO_RETRY_DELAYS_MS[retryRef.current.attempt++]
    retryRef.current.timer = window.setTimeout(() => {
      retryRef.current.timer = null
      triggerRecoveryRetry()
    }, delay)
  }

  useEffect(() => {
    const retryOnRecovery = () => {
      if (!retryRef.current.active) return
      if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return
      if (retryRef.current.timer !== null) {
        window.clearTimeout(retryRef.current.timer)
        retryRef.current.timer = null
      }
      retryRef.current.attempt = 0
      triggerRecoveryRetry()
    }
    window.addEventListener('online', retryOnRecovery)
    document.addEventListener('visibilitychange', retryOnRecovery)
    return () => {
      window.removeEventListener('online', retryOnRecovery)
      document.removeEventListener('visibilitychange', retryOnRecovery)
    }
  }, [triggerRecoveryRetry])

  // Synchronize canonical props with the active editor.
  useLayoutEffect(() => {
    if (!editor?.isAvailable()) return

    const prev = syncedRef.current
    const fileChanged = prev.fileName !== fileName || prev.workspace !== workspace
    const contentChanged = prev.content !== content
    const revisionChanged = prev.revision !== revision
    if (!fileChanged && !contentChanged && !revisionChanged) return

    if (prev.workspace !== workspace) {
      clearRetry()
      clearStatusTimer()
      setSaveStatus(null)
      inFlightRef.current = null
      recoveryRef.current = null
      updateConflict(null)
      setExternalConflictSaving(false)
    }

    if (!fileChanged && revision === MISSING_WORKSPACE_REVISION) {
      clearRetry()
      clearPendingLane()
    }

    // Recognize our own in-flight snapshot published early by the parent owner.
    const inFlight = inFlightRef.current
    if (!fileChanged && inFlight && inFlight.workspace === workspace && inFlight.fileName === fileName && inFlight.text === content) {
      syncedRef.current = { workspace, fileName, content, revision: revision || prev.revision }
      if (editor.readText(fileName) === content) dirtyRef.current = false
      currentRef.current = { workspace, fileName }
      return
    }

    if (!fileChanged && !contentChanged && revision !== MISSING_WORKSPACE_REVISION) {
      syncedRef.current = { ...prev, revision }
      currentRef.current = { workspace, fileName }
      return
    }

    if (!fileChanged && dirtyRef.current) {
      currentRef.current = { workspace, fileName }
      const reconciled = reconcileExternalSnapshot(workspace, fileName || '', content, revision)
      if (reconciled.kind === 'merged' && reconciled.dirty && callbacksRef.current.autoSaveEnabled && fileName && revision !== MISSING_WORKSPACE_REVISION) {
        const next = buildRequest('auto', false)
        if (next) {
          pendingModeRef.current = 'auto'
          if (!reloadLane(next)) editLane(next)
        }
      }
      return
    }

    // Best-effort fallback if a caller swaps fileName directly in the same workspace while dirty.
    if (fileChanged && prev.fileName && prev.workspace === workspace && dirtyRef.current && !conflictRef.current) {
      const oldText = editor.readText(prev.fileName)
      const sameInFlight = inFlightRef.current?.workspace === prev.workspace
        && inFlightRef.current?.fileName === prev.fileName
        && inFlightRef.current?.text === oldText
      if (!sameInFlight) {
        void Promise.resolve(callbacksRef.current.onSave(prev.fileName, oldText, prev.revision)).catch((error) => {
          console.error('[useEditorDraftPersistence.ts] fallback save on direct file swap failed', {
            workspace: prev.workspace, path: prev.fileName, error,
          })
        })
      }
    }

    const scrollEl = editorContainerRef.current
    if (fileChanged && prev.fileName) {
      filePositionsRef.current.set(documentSaveKey(prev.workspace, prev.fileName), { scrollTop: scrollEl?.scrollTop ?? 0 })
    }
    if (fileChanged && scrollEl) scrollEl.style.visibility = 'hidden'

    syncedRef.current = { workspace, fileName, content, revision }
    currentRef.current = { workspace, fileName }
    dirtyRef.current = false
    clearRetry()
    recoveryRef.current = null
    updateConflict(null)
    setExternalConflictSaving(false)
    if (fileChanged) {
      clearStatusTimer()
      setSaveStatus(null)
    }
    applyExternalContent(fileName, content, {
      resetHistory: fileChanged ? prev.fileName !== null : contentChanged,
      preserveSelection: !fileChanged,
    })

    if (fileChanged && scrollEl) {
      const saved = fileName ? filePositionsRef.current.get(documentSaveKey(workspace, fileName)) : null
      requestAnimationFrame(() => {
        scrollEl.scrollTop = saved?.scrollTop ?? 0
        scrollEl.style.visibility = ''
      })
    }
  }, [applyExternalContent, buildRequest, clearPendingLane, clearRetry, clearStatusTimer, content, editLane, editor, editorContainerRef, fileName, reconcileExternalSnapshot, reloadLane, revision, updateConflict, workspace])

  useEffect(() => () => { clearStatusTimer(); clearRetry() }, [clearRetry, clearStatusTimer])

  useEffect(() => {
    if (autoSaveEnabled) return
    clearRetry()
    if (pendingModeRef.current === 'auto') clearPendingLane()
  }, [autoSaveEnabled, clearPendingLane, clearRetry])

  const saveEditorContent = useCallback(async (mode: SaveMode): Promise<boolean> => {
    const request = buildRequest(mode, mode === 'manual')
    if (!editor?.isAvailable() || !request) return true
    pendingModeRef.current = mode
    editLane(request)
    await flush()
    return !conflictRef.current && getSnapshot().status !== 'error'
  }, [buildRequest, editLane, editor, flush, getSnapshot])

  const flushCurrentDraft = useCallback<EditorFlushHandler>(async () => {
    if (conflictRef.current) return false
    if (!dirtyRef.current && !retryRef.current.active) {
      if (!hasWork()) return true
      await flush()
      return !conflictRef.current && getSnapshot().status !== 'error'
    }
    return saveEditorContent('manual')
  }, [flush, getSnapshot, hasWork, saveEditorContent])

  useLayoutEffect(() => {
    if (!active) return
    onFlushHandlerChange?.(flushCurrentDraft)
    return () => onFlushHandlerChange?.(null)
  }, [active, flushCurrentDraft, onFlushHandlerChange])

  useEffect(() => {
    if (!fileName) return
    return registerDirtyDraftGuard({
      workspace,
      fileName,
      hasUnsavedChanges: () => Boolean(
        currentRef.current.fileName
        && (dirtyRef.current || hasWork() || retryRef.current.active || conflictRef.current),
      ),
      flush: async () => {
        if (conflictRef.current || syncedRef.current.revision === MISSING_WORKSPACE_REVISION) return false
        if (!dirtyRef.current && !retryRef.current.active && !hasWork()) return true
        return flushCurrentDraft()
      },
      flushOnHide: async () => {
        if (!callbacksRef.current.autoSaveEnabled) return true
        if (conflictRef.current || syncedRef.current.revision === MISSING_WORKSPACE_REVISION) return false
        if (!dirtyRef.current && !retryRef.current.active && !hasWork()) return true
        return saveEditorContent('auto')
      },
    })
  }, [fileName, flushCurrentDraft, hasWork, saveEditorContent, workspace])

  // Last-resort unmount save bypasses useSaveLane so earlier hook cleanup cannot drop it.
  useEffect(() => () => {
    const { workspace: ws, fileName: file } = currentRef.current
    if (!editor?.isAvailable() || !file || !dirtyRef.current || conflictRef.current) return
    const text = editor.readText(file)
    const sameInFlight = inFlightRef.current?.workspace === ws
      && inFlightRef.current?.fileName === file
      && inFlightRef.current?.text === text
    dirtyRef.current = false
    if (sameInFlight) return
    void Promise.resolve(callbacksRef.current.onSave(file, text, syncedRef.current.revision)).catch((error) => {
      console.error('[useEditorDraftPersistence.ts] unmount fallback save failed', { workspace: ws, path: file, error })
    })
  }, [editor])

  const handleSave = useCallback(async () => { await saveEditorContent('manual') }, [saveEditorContent])

  useEffect(() => {
    if (saveSignal === lastSaveSignalRef.current) return
    lastSaveSignalRef.current = saveSignal
    if (active) void handleSave()
  }, [active, handleSave, saveSignal])

  useEffect(() => {
    if (!editor) return
    return editor.subscribe(() => {
      const targetFile = currentRef.current.fileName
      if (!targetFile) return
      dirtyRef.current = true
      clearRetry()
      clearStatusTimer()
      setSaveStatus('dirty')
      if (!callbacksRef.current.autoSaveEnabled) return
      if (syncedRef.current.revision === MISSING_WORKSPACE_REVISION) return
      const conflict = conflictRef.current
      if (conflict?.workspace === currentRef.current.workspace && conflict.fileName === targetFile) return
      const request = buildRequest('auto', false)
      if (request) {
        pendingModeRef.current = 'auto'
        editLane(request)
      }
    })
  }, [buildRequest, clearRetry, clearStatusTimer, editLane, editor])

  const loadExternalVersion = useCallback(() => {
    const conflict = conflictRef.current
    if (!conflict || !editor?.isAvailable() || !isCurrentDocument(conflict.workspace, conflict.fileName)) return
    dirtyRef.current = false
    clearRetry()
    recoveryRef.current = null
    clearPendingLane()
    updateConflict(null)
    setExternalConflictSaving(false)
    clearStatusTimer()
    setSaveStatus(null)
    applyExternalContent(conflict.fileName, conflict.externalContent, { resetHistory: true, preserveSelection: true })
  }, [applyExternalContent, clearPendingLane, clearRetry, clearStatusTimer, editor, updateConflict])

  const keepLocalVersion = useCallback(async () => {
    if (!conflictRef.current || externalConflictSaving) return
    setExternalConflictSaving(true)
    await saveEditorContent('manual')
    setExternalConflictSaving(false)
  }, [externalConflictSaving, saveEditorContent])

  return {
    saveStatus,
    externalConflict,
    externalConflictSaving,
    handleSave,
    flushCurrentDraft,
    loadExternalVersion,
    keepLocalVersion,
  }
}
