import { useCallback, useEffect, useLayoutEffect, useRef, useState, type RefObject } from 'react'
import { toast } from '@/lib/toast'
import { useTranslation } from 'react-i18next'
import type { PreservedAutosaveConflict } from '@/lib/api-client/autosave-conflicts'
import { APIError, withErrorLogID } from '@/lib/api-client'
import { MISSING_WORKSPACE_REVISION } from '@/lib/api-client/workspace'
import { preserveRebaseConflict, rebaseTextWithConflicts } from '@/lib/three-way-rebase'
import { AutoSaveBlockedError, registerDirtyDraftGuard, useAutoSaveQueue, WorkspaceFileRevisionConflictError } from '@/hooks/useAutoSave'
import type { SaveStatus } from './EditorSettingsPanel'

export type EditorFlushHandler = () => Promise<boolean>

/** Minimal document-editor contract required by the shared draft save queue. */
export interface EditorDraftAdapter {
  isAvailable: () => boolean
  readText: (fileName: string | null) => string
  subscribe: (onUpdate: () => void) => () => void
}

type SaveMode = 'manual' | 'auto'
type SaveRequest = { workspace: string; fileName: string; mode: SaveMode; force?: boolean; recovery?: Promise<PreservedAutosaveConflict> }
type SaveResult = { workspace: string; fileName: string; text: string; mode: SaveMode; conflictPaused?: boolean; unchanged?: boolean }
type ConflictRecovery = { key: string; promise: Promise<PreservedAutosaveConflict> | null; retry: () => Promise<PreservedAutosaveConflict> }

export type ExternalContentConflict = {
  workspace: string; fileName: string; localContent: string; externalContent: string; mergedContent: string; recoveryID?: string; recoveryPath?: string
}

interface UseEditorDraftPersistenceOptions {
  active?: boolean; workspace: string; fileName: string | null; content: string; revision: string; editor: EditorDraftAdapter | null
  editorContainerRef: RefObject<HTMLDivElement | null>
  onSave: (fileName: string, content: string, baseRevision: string) => Promise<boolean | { revision?: string }>
  saveSignal: number; autoSaveEnabled: boolean; autoSaveDelayMs?: number
  applyExternalContent: (fileName: string | null, content: string, options: { resetHistory: boolean; preserveSelection: boolean }) => void
  onExternalConflict?: (conflict: { fileName: string; localContent: string; externalContent: string }) => void
  onFlushHandlerChange?: (handler: EditorFlushHandler | null) => void
}

const DEFAULT_AUTO_SAVE_DELAY_MS = 1500
const MAX_CONFLICT_RECONCILE_ATTEMPTS = 3
const AUTO_RETRY_DELAYS_MS = [2000, 4000, 8000, 16000, 30000] as const
const docKey = (ws: string, file: string) => `${ws}\u0000${file}`

function isRecoverableSaveError(error: unknown): boolean {
  if (error instanceof WorkspaceFileRevisionConflictError || error instanceof AutoSaveBlockedError) return false
  if (error instanceof DOMException && error.name === 'AbortError') return false
  return error instanceof APIError ? (error.status === 0 || error.status === 408 || error.status === 429 || error.status >= 500) : true
}

/** Single-document editor persistence controller with seamless 3-way rebase and durable conflict archival. */
export function useEditorDraftPersistence(options: UseEditorDraftPersistenceOptions) {
  const { active = true, workspace, fileName, content, revision, editor, editorContainerRef, saveSignal, autoSaveEnabled, autoSaveDelayMs, onFlushHandlerChange } = options
  const { t } = useTranslation()
  const [saveStatus, setSaveStatus] = useState<SaveStatus | null>(null)
  const [externalConflict, setExternalConflict] = useState<ExternalContentConflict | null>(null)
  const [externalConflictSaving, setExternalConflictSaving] = useState(false)

  const optsRef = useRef({ ...options, t })
  optsRef.current = { ...options, t }
  const stateRef = useRef({
    workspace, fileName,
    synced: { workspace, fileName: null as string | null, content: '', revision: '' },
    dirty: false,
    inFlight: null as { workspace: string; fileName: string; text: string } | null,
    pendingMode: null as SaveMode | null,
    conflict: null as ExternalContentConflict | null,
    recovery: null as ConflictRecovery | null,
    statusTimer: null as number | null,
    retry: { timer: null as number | null, attempt: 0, active: false },
    scrollPositions: new Map<string, number>(),
    lastSaveSignal: saveSignal,
    cancelQueue: () => {},
    triggerRetry: () => {},
  })

  const isCurrent = (ws: string, file: string | null) => stateRef.current.workspace === ws && stateRef.current.fileName === file

  const clearTimers = useCallback((clearRetry = false) => {
    const s = stateRef.current
    if (s.statusTimer !== null) { window.clearTimeout(s.statusTimer); s.statusTimer = null }
    if (clearRetry) {
      if (s.retry.timer !== null) window.clearTimeout(s.retry.timer)
      s.retry = { timer: null, attempt: 0, active: false }
    }
  }, [])

  const updateConflict = useCallback((next: ExternalContentConflict | null) => {
    stateRef.current.conflict = next
    setExternalConflict(next)
  }, [])

  const clearConflictState = useCallback((clearSaving = false) => {
    clearTimers(true)
    stateRef.current.recovery = null
    updateConflict(null)
    if (clearSaving) setExternalConflictSaving(false)
  }, [clearTimers, updateConflict])

  const archiveConflict = useCallback((
    conflict: ExternalContentConflict, baseContent: string, baseRevision: string, externalRevision: string, conflictPaths: string[][] = [[]],
  ) => {
    const key = docKey(conflict.workspace, conflict.fileName)
    const retry = (): Promise<PreservedAutosaveConflict> => {
      const promise = preserveRebaseConflict({
        resource: 'workspace_file', scope: conflict.workspace || 'editor', id: conflict.fileName,
        baseline: { revision: baseRevision, value: baseContent },
        local: { revision: baseRevision, value: conflict.localContent },
        external: { revision: externalRevision, value: conflict.externalContent },
      }, conflict.mergedContent, conflictPaths)
      stateRef.current.recovery = { key, promise, retry }
      void promise.then((saved) => {
        const cur = stateRef.current.conflict
        if (cur && docKey(cur.workspace, cur.fileName) === key) updateConflict({ ...cur, recoveryID: saved.id, recoveryPath: saved.path })
      }).catch((error) => {
        if (stateRef.current.recovery?.key === key && stateRef.current.recovery.promise === promise) stateRef.current.recovery = { key, promise: null, retry }
        console.error('[useEditorDraftPersistence.ts] failed to preserve concurrent editor versions', { workspace: conflict.workspace, path: conflict.fileName, error })
        if (isCurrent(conflict.workspace, conflict.fileName)) {
          clearTimers(); setSaveStatus('error')
          toast.error(withErrorLogID(optsRef.current.t('editor.externalConflict.archiveFailed'), error))
        }
      })
      return promise
    }
    return retry()
  }, [clearTimers, updateConflict])

  const reconcileExternalSnapshot = useCallback((
    ws: string, file: string, externalContent: string, externalRevision: string,
  ): { kind: 'clean' | 'conflict' } | { kind: 'merged'; content: string; dirty: boolean } => {
    const s = stateRef.current
    if (!editor?.isAvailable() || !isCurrent(ws, file)) return { kind: 'clean' }
    if (!s.dirty) {
      const changed = s.synced.content !== externalContent
      s.synced = { ...s.synced, content: externalContent, revision: externalRevision }
      clearConflictState()
      if (changed) optsRef.current.applyExternalContent(file, externalContent, { resetHistory: true, preserveSelection: true })
      return { kind: 'clean' }
    }
    const { content: baseContent, revision: baseRevision } = s.synced
    const localContent = editor.readText(file)
    const merged = rebaseTextWithConflicts(baseContent, localContent, externalContent)
    s.synced = { ...s.synced, content: externalContent, revision: externalRevision }
    s.dirty = merged.value !== externalContent
    if (merged.value !== localContent) optsRef.current.applyExternalContent(file, merged.value, { resetHistory: false, preserveSelection: true })
    if (merged.conflicts.length > 0) {
      const conflict: ExternalContentConflict = { workspace: ws, fileName: file, localContent, externalContent, mergedContent: merged.value }
      clearTimers(true); s.cancelQueue(); setSaveStatus('dirty'); updateConflict(conflict); setExternalConflictSaving(false)
      optsRef.current.onExternalConflict?.({ fileName: file, localContent, externalContent })
      void archiveConflict(conflict, baseContent, baseRevision, externalRevision, merged.conflicts.map((c) => c.path))
      return { kind: 'conflict' }
    }
    clearConflictState()
    return { kind: 'merged', content: merged.value, dirty: s.dirty }
  }, [archiveConflict, clearConflictState, clearTimers, editor, updateConflict])

  const delayMs = typeof autoSaveDelayMs === 'number' && Number.isFinite(autoSaveDelayMs) && autoSaveDelayMs >= 0 ? Math.floor(autoSaveDelayMs) : DEFAULT_AUTO_SAVE_DELAY_MS

  const { cancel, edit, flush, getSnapshot, hasWork, reload } = useAutoSaveQueue<SaveRequest, SaveResult>({
    scopeKey: docKey(workspace, fileName ?? ''),
    delayMs,
    save: async ({ value: req }) => {
      const s = stateRef.current
      const unchanged = (text = s.synced.content): SaveResult => ({ workspace: req.workspace, fileName: req.fileName, text, mode: req.mode, unchanged: true })
      if (req.recovery) await req.recovery
      if (!editor?.isAvailable() || !isCurrent(req.workspace, req.fileName)) return unchanged()
      let textToSave = editor.readText(req.fileName)
      if (!req.force && textToSave === s.synced.content) return unchanged(textToSave)
      clearTimers(true); setSaveStatus(req.mode === 'auto' ? 'auto-saving' : 'manual-saving')

      for (let attempt = 0; attempt < MAX_CONFLICT_RECONCILE_ATTEMPTS; attempt += 1) {
        const baseRevision = s.synced.revision
        const inFlight = { workspace: req.workspace, fileName: req.fileName, text: textToSave }
        s.inFlight = inFlight
        try {
          const response = await optsRef.current.onSave(req.fileName, textToSave, baseRevision)
          if (s.inFlight === inFlight) s.inFlight = null
          if (response === false) throw new Error(optsRef.current.t('editor.saveFailed'))
          const savedRevision = typeof response === 'object' && response?.revision ? response.revision : baseRevision
          if (isCurrent(req.workspace, req.fileName)) s.synced = { ...s.synced, content: textToSave, revision: savedRevision }
          return { workspace: req.workspace, fileName: req.fileName, text: textToSave, mode: req.mode }
        } catch (error) {
          if (s.inFlight === inFlight) s.inFlight = null
          if (error instanceof WorkspaceFileRevisionConflictError && error.latest.workspace === req.workspace && isCurrent(req.workspace, req.fileName) && attempt + 1 < MAX_CONFLICT_RECONCILE_ATTEMPTS) {
            const reconciled = reconcileExternalSnapshot(req.workspace, req.fileName, error.latest.content, error.latest.revision)
            if (reconciled.kind === 'conflict') return { workspace: req.workspace, fileName: req.fileName, text: textToSave, mode: req.mode, conflictPaused: true }
            if (reconciled.kind !== 'merged' || !reconciled.dirty) return unchanged(error.latest.content)
            textToSave = reconciled.content
            continue
          }
          throw error
        }
      }
      throw new Error(optsRef.current.t('editor.saveFailed'))
    },
    onSaved: (_queued, result) => {
      const s = stateRef.current
      if (!isCurrent(result.workspace, result.fileName) || result.conflictPaused) return
      clearTimers(true)
      const submittedIsCurrent = !editor?.isAvailable() || editor.readText(result.fileName) === result.text
      s.dirty = !submittedIsCurrent
      if (!submittedIsCurrent) { setSaveStatus('dirty'); return }
      if (s.conflict?.workspace === result.workspace && s.conflict.fileName === result.fileName) clearConflictState(true)
      if (result.unchanged) { setSaveStatus(null); return }
      const status: SaveStatus = result.mode === 'auto' ? 'auto-saved' : 'manual-saved'
      setSaveStatus(status)
      s.statusTimer = window.setTimeout(() => { setSaveStatus((cur) => cur === status ? null : cur); s.statusTimer = null }, result.mode === 'auto' ? 1400 : 2000)
    },
    onError: ({ value: req }, error) => {
      const s = stateRef.current
      console.error('[useEditorDraftPersistence.ts] editor save failed', { workspace: req.workspace, path: req.fileName, baseRevision: s.synced.revision, mode: req.mode, error })
      if (!isCurrent(req.workspace, req.fileName)) return
      clearTimers(); setSaveStatus('error')
      if (req.mode === 'manual') toast.error(withErrorLogID(optsRef.current.t('editor.saveFailed'), error))
      if (optsRef.current.autoSaveEnabled && isRecoverableSaveError(error) && !s.conflict && s.synced.revision !== MISSING_WORKSPACE_REVISION) {
        s.retry.active = true
        if (s.retry.timer === null && s.retry.attempt < AUTO_RETRY_DELAYS_MS.length) {
          s.retry.timer = window.setTimeout(() => { s.retry.timer = null; s.triggerRetry() }, AUTO_RETRY_DELAYS_MS[s.retry.attempt++])
        }
      }
    },
  })

  const clearPending = useCallback(() => { stateRef.current.pendingMode = null; cancel() }, [cancel])
  stateRef.current.cancelQueue = clearPending

  const buildRequest = useCallback((mode: SaveMode, force = mode === 'manual'): SaveRequest | null => {
    const s = stateRef.current
    if (!s.fileName) return null
    const key = docKey(s.workspace, s.fileName)
    return { workspace: s.workspace, fileName: s.fileName, mode, force, recovery: s.recovery?.key === key ? (s.recovery.promise ?? s.recovery.retry()) : undefined }
  }, [])

  const triggerRecoveryRetry = useCallback(() => {
    const s = stateRef.current
    if (!s.retry.active) return
    if (!optsRef.current.autoSaveEnabled || !s.dirty || s.conflict || s.synced.revision === MISSING_WORKSPACE_REVISION) { clearTimers(true); return }
    const req = buildRequest('auto', false)
    if (req) { s.pendingMode = 'auto'; edit(req); void flush() }
  }, [buildRequest, clearTimers, edit, flush])
  stateRef.current.triggerRetry = triggerRecoveryRetry

  const fallbackSave = useCallback((ws: string, file: string, rev: string, label: string) => {
    const s = stateRef.current
    if (!editor?.isAvailable()) return
    const text = editor.readText(file)
    if (s.inFlight?.workspace === ws && s.inFlight.fileName === file && s.inFlight.text === text) return
    void Promise.resolve(optsRef.current.onSave(file, text, rev)).catch((error) => {
      console.error(`[useEditorDraftPersistence.ts] ${label}`, { workspace: ws, path: file, error })
    })
  }, [editor])

  useEffect(() => {
    const retryOnRecovery = () => {
      const s = stateRef.current
      if (!s.retry.active || (typeof document !== 'undefined' && document.visibilityState === 'hidden')) return
      if (s.retry.timer !== null) { window.clearTimeout(s.retry.timer); s.retry.timer = null }
      s.retry.attempt = 0; triggerRecoveryRetry()
    }
    window.addEventListener('online', retryOnRecovery); document.addEventListener('visibilitychange', retryOnRecovery)
    return () => { window.removeEventListener('online', retryOnRecovery); document.removeEventListener('visibilitychange', retryOnRecovery) }
  }, [triggerRecoveryRetry])

  // Synchronize canonical props with the live editor buffer.
  useLayoutEffect(() => {
    if (!editor?.isAvailable()) return
    const s = stateRef.current, prev = s.synced
    const fileChanged = prev.fileName !== fileName || prev.workspace !== workspace
    const contentChanged = prev.content !== content, revisionChanged = prev.revision !== revision
    if (!fileChanged && !contentChanged && !revisionChanged) return

    if (prev.workspace !== workspace) { clearConflictState(true); setSaveStatus(null); s.inFlight = null }
    if (!fileChanged && revision === MISSING_WORKSPACE_REVISION) { clearTimers(true); clearPending() }

    if (!fileChanged && s.inFlight?.workspace === workspace && s.inFlight.fileName === fileName && s.inFlight.text === content) {
      s.synced = { workspace, fileName, content, revision: revision || prev.revision }
      if (editor.readText(fileName) === content) s.dirty = false
      s.workspace = workspace; s.fileName = fileName
      return
    }
    if (!fileChanged && !contentChanged && revision !== MISSING_WORKSPACE_REVISION) {
      s.synced = { ...prev, revision }; s.workspace = workspace; s.fileName = fileName; return
    }
    if (!fileChanged && s.dirty) {
      s.workspace = workspace; s.fileName = fileName
      const reconciled = reconcileExternalSnapshot(workspace, fileName || '', content, revision)
      if (reconciled.kind === 'merged' && reconciled.dirty && optsRef.current.autoSaveEnabled && fileName && revision !== MISSING_WORKSPACE_REVISION) {
        const next = buildRequest('auto', false)
        if (next) { s.pendingMode = 'auto'; if (!reload(next)) edit(next) }
      }
      return
    }

    if (fileChanged && prev.fileName && prev.workspace === workspace && s.dirty && !s.conflict) {
      fallbackSave(prev.workspace, prev.fileName, prev.revision, 'fallback save on direct file swap failed')
    }
    const scrollEl = editorContainerRef.current
    if (fileChanged && prev.fileName) s.scrollPositions.set(docKey(prev.workspace, prev.fileName), scrollEl?.scrollTop ?? 0)
    if (fileChanged && scrollEl) scrollEl.style.visibility = 'hidden'

    s.synced = { workspace, fileName, content, revision }; s.workspace = workspace; s.fileName = fileName; s.dirty = false
    clearConflictState(true)
    if (fileChanged) setSaveStatus(null)
    optsRef.current.applyExternalContent(fileName, content, { resetHistory: fileChanged ? prev.fileName !== null : contentChanged, preserveSelection: !fileChanged })
    if (fileChanged && scrollEl) {
      const savedTop = fileName ? s.scrollPositions.get(docKey(workspace, fileName)) : undefined
      requestAnimationFrame(() => { scrollEl.scrollTop = savedTop ?? 0; scrollEl.style.visibility = '' })
    }
  }, [buildRequest, clearConflictState, clearPending, clearTimers, content, edit, editor, editorContainerRef, fallbackSave, fileName, reconcileExternalSnapshot, reload, revision, workspace])

  useEffect(() => () => clearTimers(true), [clearTimers])
  useEffect(() => {
    if (autoSaveEnabled) return
    clearTimers(true)
    if (stateRef.current.pendingMode === 'auto') clearPending()
  }, [autoSaveEnabled, clearPending, clearTimers])

  const saveEditorContent = useCallback(async (mode: SaveMode): Promise<boolean> => {
    const req = buildRequest(mode, mode === 'manual')
    if (!editor?.isAvailable() || !req) return true
    stateRef.current.pendingMode = mode; edit(req); await flush()
    return !stateRef.current.conflict && getSnapshot().status !== 'error'
  }, [buildRequest, edit, editor, flush, getSnapshot])

  const flushCurrentDraft = useCallback<EditorFlushHandler>(async () => {
    const s = stateRef.current
    if (s.conflict) return false
    if (!s.dirty && !s.retry.active) {
      if (!hasWork()) return true
      await flush(); return !s.conflict && getSnapshot().status !== 'error'
    }
    return saveEditorContent('manual')
  }, [flush, getSnapshot, hasWork, saveEditorContent])

  useLayoutEffect(() => { if (!active) return; onFlushHandlerChange?.(flushCurrentDraft); return () => onFlushHandlerChange?.(null) }, [active, flushCurrentDraft, onFlushHandlerChange])

  useEffect(() => {
    if (!fileName) return
    const s = stateRef.current
    const canFlush = () => !s.conflict && s.synced.revision !== MISSING_WORKSPACE_REVISION
    const hasPending = () => Boolean(s.dirty || s.retry.active || hasWork())
    return registerDirtyDraftGuard({
      workspace, fileName,
      hasUnsavedChanges: () => Boolean(s.fileName && (hasPending() || s.conflict)),
      quitState: () => {
        if (!s.fileName) return 'clean'
        if (s.conflict) return 'conflict'
        if (!hasPending()) return 'clean'
        return optsRef.current.autoSaveEnabled ? 'auto' : 'manual'
      },
      flush: async () => (!canFlush() ? false : hasPending() ? flushCurrentDraft() : true),
      flushOnHide: async () => (!optsRef.current.autoSaveEnabled ? true : !canFlush() ? false : hasPending() ? saveEditorContent('auto') : true),
      discard: () => {
        s.dirty = false; clearPending(); clearConflictState(true); setSaveStatus(null)
        if (editor?.isAvailable() && s.fileName) {
          optsRef.current.applyExternalContent(s.fileName, s.synced.content, { resetHistory: true, preserveSelection: true })
        }
      },
    })
  }, [clearConflictState, clearPending, editor, fileName, flushCurrentDraft, hasWork, saveEditorContent, workspace])

  useEffect(() => () => {
    const s = stateRef.current
    if (!s.fileName || !s.dirty || s.conflict) return
    s.dirty = false
    fallbackSave(s.workspace, s.fileName, s.synced.revision, 'unmount fallback save failed')
  }, [fallbackSave])

  const handleSave = useCallback(async () => { await saveEditorContent('manual') }, [saveEditorContent])

  useEffect(() => {
    if (saveSignal === stateRef.current.lastSaveSignal) return
    stateRef.current.lastSaveSignal = saveSignal
    if (active) void handleSave()
  }, [active, handleSave, saveSignal])

  useEffect(() => {
    if (!editor) return
    return editor.subscribe(() => {
      const s = stateRef.current
      if (!s.fileName) return
      s.dirty = true; clearTimers(true); setSaveStatus('dirty')
      if (!optsRef.current.autoSaveEnabled || s.synced.revision === MISSING_WORKSPACE_REVISION) return
      if (s.conflict?.workspace === s.workspace && s.conflict.fileName === s.fileName) return
      const req = buildRequest('auto', false)
      if (req) { s.pendingMode = 'auto'; edit(req) }
    })
  }, [buildRequest, clearTimers, edit, editor])

  const loadExternalVersion = useCallback(() => {
    const s = stateRef.current, conflict = s.conflict
    if (!conflict || !editor?.isAvailable() || !isCurrent(conflict.workspace, conflict.fileName)) return
    s.dirty = false; clearPending(); clearConflictState(true); setSaveStatus(null)
    optsRef.current.applyExternalContent(conflict.fileName, conflict.externalContent, { resetHistory: true, preserveSelection: true })
  }, [clearConflictState, clearPending, editor])

  const keepLocalVersion = useCallback(async () => {
    if (!stateRef.current.conflict || externalConflictSaving) return
    setExternalConflictSaving(true)
    await saveEditorContent('manual')
    setExternalConflictSaving(false)
  }, [externalConflictSaving, saveEditorContent])

  return { saveStatus, externalConflict, externalConflictSaving, handleSave, flushCurrentDraft, loadExternalVersion, keepLocalVersion }
}
