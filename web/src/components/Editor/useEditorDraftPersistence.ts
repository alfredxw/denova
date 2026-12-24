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
type SaveIntent = 'auto' | 'manual' | 'resolve-conflict'
type SaveRequest = {
  workspace: string
  fileName: string
  mode: SaveMode
  intent: SaveIntent
  expectedExternalRevision?: string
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
  externalRevision: string
  promise: Promise<PreservedAutosaveConflict> | null
  retry: () => Promise<PreservedAutosaveConflict>
}

export type ExternalContentConflict = {
  workspace: string
  fileName: string
  baseContent: string
  baseRevision: string
  localContent: string
  externalContent: string
  externalRevision: string
  mergedContent: string
  recoveryID?: string
  recoveryPath?: string
}

interface UseEditorDraftPersistenceOptions {
  active?: boolean
  workspace: string
  fileName: string | null
  content: string
  revision: string
  editor: EditorDraftAdapter | null
  editorContainerRef?: RefObject<HTMLDivElement | null>
  onSave: (fileName: string, content: string, baseRevision: string) => Promise<boolean | { revision?: string }>
  saveSignal?: number
  autoSaveEnabled: boolean
  autoSaveDelayMs?: number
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

function focusConflictBanner(container?: HTMLDivElement | null) {
  const scope = container?.parentElement ?? document
  const banner = scope.querySelector<HTMLElement>('[data-editor-conflict-banner="true"]')
  banner?.scrollIntoView?.({ block: 'nearest' })
  banner?.focus?.()
}

/** Single-document editor persistence controller with seamless 3-way rebase and frozen conflict state. */
export function useEditorDraftPersistence(options: UseEditorDraftPersistenceOptions) {
  const {
    active = true, workspace, fileName, content, revision, editor, editorContainerRef,
    saveSignal = 0, autoSaveEnabled, autoSaveDelayMs, onFlushHandlerChange,
  } = options
  const { t } = useTranslation()
  const [saveStatus, setSaveStatus] = useState<SaveStatus | null>(null)
  const [saveError, setSaveError] = useState<string | null>(null)
  const [dirty, setDirty] = useState(false)
  const [externalConflict, setExternalConflict] = useState<ExternalContentConflict | null>(null)
  const [externalConflictSaving, setExternalConflictSaving] = useState(false)

  const optsRef = useRef({ ...options, t })
  optsRef.current = { ...options, t }
  const stateRef = useRef({
    workspace,
    fileName,
    /**
     * Common ancestor + latest clean disk baseline.
     * While conflict !== null, synced stays frozen at the pre-conflict common ancestor (R1)
     * and conflict.externalContent / conflict.externalRevision tracks the latest disk revision (R2 -> R3 -> ...).
     */
    synced: { workspace, fileName: null as string | null, content: '', revision: '' },
    dirty: false,
    reconcileEpoch: 0,
    seenExternalRevisions: new Set<string>(),
    inFlight: null as { workspace: string; fileName: string; text: string; epoch: number } | null,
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
  const latestExternalContent = () => stateRef.current.conflict?.externalContent ?? stateRef.current.synced.content
  const latestExternalRevision = () => stateRef.current.conflict?.externalRevision ?? stateRef.current.synced.revision

  const setDirtyFlag = useCallback((next: boolean) => {
    stateRef.current.dirty = next
    setDirty(next)
  }, [])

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
    stateRef.current.seenExternalRevisions.clear()
    updateConflict(null)
    if (clearSaving) setExternalConflictSaving(false)
  }, [clearTimers, updateConflict])

  const createConflictRecovery = useCallback((
    conflict: ExternalContentConflict,
    conflictPaths: string[][] = [[]],
    startImmediately = true,
  ): ConflictRecovery => {
    const key = docKey(conflict.workspace, conflict.fileName)
    const targetRevision = conflict.externalRevision
    const retry = (): Promise<PreservedAutosaveConflict> => {
      const liveMerged = editor?.isAvailable() && isCurrent(conflict.workspace, conflict.fileName)
        ? editor.readText(conflict.fileName)
        : conflict.mergedContent
      const promise = preserveRebaseConflict({
        resource: 'workspace_file',
        scope: conflict.workspace || 'editor',
        id: conflict.fileName,
        baseline: { revision: conflict.baseRevision, value: conflict.baseContent },
        local: { revision: conflict.baseRevision, value: conflict.localContent },
        external: { revision: targetRevision, value: conflict.externalContent },
      }, liveMerged, conflictPaths)
      stateRef.current.recovery = { key, externalRevision: targetRevision, promise, retry }
      void promise.then((saved) => {
        const cur = stateRef.current.conflict
        if (cur && docKey(cur.workspace, cur.fileName) === key && cur.externalRevision === targetRevision) {
          updateConflict({ ...cur, recoveryID: saved.id, recoveryPath: saved.path })
        }
      }).catch((error) => {
        if (stateRef.current.recovery?.key === key && stateRef.current.recovery.promise === promise) {
          stateRef.current.recovery = { key, externalRevision: targetRevision, promise: null, retry }
        }
        console.error('[useEditorDraftPersistence.ts] failed to preserve concurrent editor versions', { workspace: conflict.workspace, path: conflict.fileName, error })
        if (isCurrent(conflict.workspace, conflict.fileName)) {
          clearTimers()
          setSaveStatus('error')
          setSaveError(error instanceof Error ? error.message : String(error))
          toast.error(withErrorLogID(optsRef.current.t('editor.externalConflict.archiveFailed'), error))
        }
      })
      return promise
    }
    if (startImmediately) {
      void retry()
      return stateRef.current.recovery!
    }
    const deferred: ConflictRecovery = { key, externalRevision: targetRevision, promise: null, retry }
    stateRef.current.recovery = deferred
    return deferred
  }, [clearTimers, editor, updateConflict])

  const reconcileExternalSnapshot = useCallback((
    ws: string,
    file: string,
    externalContent: string,
    externalRevision: string,
  ): { kind: 'clean' | 'conflict' | 'noop' } | { kind: 'merged'; content: string; dirty: boolean } => {
    const s = stateRef.current
    if (!editor?.isAvailable() || !isCurrent(ws, file)) return { kind: 'clean' }

    if (externalRevision === MISSING_WORKSPACE_REVISION) {
      clearTimers(true)
      s.cancelQueue()
      if (s.conflict) {
        if (s.conflict.externalRevision !== MISSING_WORKSPACE_REVISION) {
          s.reconcileEpoch += 1
          updateConflict({ ...s.conflict, externalRevision: MISSING_WORKSPACE_REVISION })
        }
        return { kind: 'conflict' }
      }
      if (s.synced.revision !== MISSING_WORKSPACE_REVISION) {
        s.synced = { ...s.synced, revision: MISSING_WORKSPACE_REVISION }
        s.reconcileEpoch += 1
      }
      return { kind: 'noop' }
    }

    // Active conflict is frozen: never advance common ancestor s.synced, never clear the banner
    // on subsequent non-overlapping external edits, and never re-arm autosave automatically.
    if (s.conflict) {
      if (externalRevision && s.seenExternalRevisions.has(externalRevision)) return { kind: 'conflict' }
      if (externalRevision === s.conflict.externalRevision && externalContent === s.conflict.externalContent) return { kind: 'conflict' }
      const liveText = editor.readText(file)
      if (liveText === externalContent) {
        s.synced = { ...s.synced, content: externalContent, revision: externalRevision }
        s.reconcileEpoch += 1
        setDirtyFlag(false)
        setSaveError(null)
        clearConflictState(true)
        setSaveStatus(null)
        return { kind: 'clean' }
      }
      if (externalRevision) s.seenExternalRevisions.add(externalRevision)
      s.reconcileEpoch += 1
      clearTimers(true)
      s.cancelQueue()
      setSaveStatus('dirty')
      const updatedConflict: ExternalContentConflict = {
        ...s.conflict,
        externalContent,
        externalRevision,
        mergedContent: liveText,
        recoveryID: undefined,
        recoveryPath: undefined,
      }
      updateConflict(updatedConflict)
      createConflictRecovery(updatedConflict, [[]], false)
      return { kind: 'conflict' }
    }

    if (!s.dirty) {
      const changed = s.synced.content !== externalContent
      const revChanged = s.synced.revision !== externalRevision
      if (!changed && !revChanged) return { kind: 'noop' }
      s.synced = { ...s.synced, content: externalContent, revision: externalRevision }
      s.reconcileEpoch += 1
      setSaveError(null)
      if (changed) optsRef.current.applyExternalContent(file, externalContent, { resetHistory: true, preserveSelection: true })
      return { kind: 'clean' }
    }

    // Idempotency fence: if we already reconciled this exact external revision, do not re-run diff3.
    if (
      (externalRevision && externalRevision === s.synced.revision)
      || (!externalRevision && externalContent === s.synced.content)
    ) {
      return { kind: 'noop' }
    }

    const { content: baseContent, revision: baseRevision } = s.synced
    const localContent = editor.readText(file)
    const merged = rebaseTextWithConflicts(baseContent, localContent, externalContent)
    if (merged.conflicts.length > 0) {
      // Keep s.synced frozen at the pre-conflict common ancestor (baseContent / baseRevision).
      s.reconcileEpoch += 1
      s.seenExternalRevisions.clear()
      if (baseRevision) s.seenExternalRevisions.add(baseRevision)
      if (externalRevision) s.seenExternalRevisions.add(externalRevision)
      setDirtyFlag(true)
      if (merged.value !== localContent) {
        optsRef.current.applyExternalContent(file, merged.value, { resetHistory: false, preserveSelection: true })
      }
      const conflict: ExternalContentConflict = {
        workspace: ws,
        fileName: file,
        baseContent,
        baseRevision,
        localContent,
        externalContent,
        externalRevision,
        mergedContent: merged.value,
      }
      clearTimers(true)
      s.cancelQueue()
      setSaveStatus('dirty')
      setSaveError(null)
      updateConflict(conflict)
      setExternalConflictSaving(false)
      optsRef.current.onExternalConflict?.({ fileName: file, localContent, externalContent })
      createConflictRecovery(conflict, merged.conflicts.map((c) => c.path), true)
      return { kind: 'conflict' }
    }

    s.synced = { ...s.synced, content: externalContent, revision: externalRevision }
    s.reconcileEpoch += 1
    const stillDirty = merged.value !== externalContent
    setDirtyFlag(stillDirty)
    setSaveError(null)
    if (merged.value !== localContent) {
      optsRef.current.applyExternalContent(file, merged.value, { resetHistory: false, preserveSelection: true })
    }
    if (!stillDirty) {
      clearTimers(true)
      setSaveStatus(null)
    }
    return { kind: 'merged', content: merged.value, dirty: stillDirty }
  }, [clearConflictState, clearTimers, createConflictRecovery, editor, setDirtyFlag, updateConflict])

  const delayMs = typeof autoSaveDelayMs === 'number' && Number.isFinite(autoSaveDelayMs) && autoSaveDelayMs >= 0 ? Math.floor(autoSaveDelayMs) : DEFAULT_AUTO_SAVE_DELAY_MS

  const buildRequest = useCallback((mode: SaveMode, intent: SaveIntent, force = mode === 'manual'): SaveRequest | null => {
    const s = stateRef.current
    if (!s.fileName) return null
    const key = docKey(s.workspace, s.fileName)
    let recovery: Promise<PreservedAutosaveConflict> | undefined
    let expectedExternalRevision: string | undefined
    if (intent === 'resolve-conflict' && s.conflict) {
      expectedExternalRevision = s.conflict.externalRevision
      const existing = s.recovery
      if (existing && existing.key === key && existing.externalRevision === expectedExternalRevision) {
        recovery = existing.promise ?? existing.retry()
      } else {
        recovery = createConflictRecovery(s.conflict, [[]], false).retry()
      }
    }
    return { workspace: s.workspace, fileName: s.fileName, mode, intent, expectedExternalRevision, force, recovery }
  }, [createConflictRecovery])

  const { cancel, edit, flush, getSnapshot, hasWork, reload } = useAutoSaveQueue<SaveRequest, SaveResult>({
    scopeKey: docKey(workspace, fileName ?? ''),
    delayMs,
    save: async ({ value: req }) => {
      const s = stateRef.current
      const unchanged = (text = latestExternalContent()): SaveResult => ({ workspace: req.workspace, fileName: req.fileName, text, mode: req.mode, unchanged: true })
      const paused = (text = ''): SaveResult => ({ workspace: req.workspace, fileName: req.fileName, text, mode: req.mode, conflictPaused: true })

      // Never allow auto or plain manual saves to bypass an active conflict.
      if (s.conflict && req.intent !== 'resolve-conflict') return paused()
      if (req.intent === 'resolve-conflict' && (!s.conflict || s.conflict.externalRevision !== req.expectedExternalRevision)) return paused()

      if (req.recovery) await req.recovery
      if (!editor?.isAvailable() || !isCurrent(req.workspace, req.fileName)) return unchanged()
      if (s.conflict && req.intent !== 'resolve-conflict') return paused()
      // If disk advanced to a newer revision (e.g. R3) while awaiting conflict archive for R2, stay paused.
      if (req.intent === 'resolve-conflict' && (!s.conflict || s.conflict.externalRevision !== req.expectedExternalRevision)) return paused()

      let textToSave = editor.readText(req.fileName)
      if (!req.force && !s.conflict && textToSave === s.synced.content) return unchanged(textToSave)
      clearTimers(true)
      setSaveError(null)
      setSaveStatus(req.mode === 'auto' ? 'auto-saving' : 'manual-saving')

      const maxAttempts = req.intent === 'resolve-conflict' ? 1 : MAX_CONFLICT_RECONCILE_ATTEMPTS
      for (let attempt = 0; attempt < maxAttempts; attempt += 1) {
        const epochAtStart = s.reconcileEpoch
        const baseRevision = req.intent === 'resolve-conflict'
          ? (req.expectedExternalRevision ?? s.synced.revision)
          : s.synced.revision
        const inFlight = { workspace: req.workspace, fileName: req.fileName, text: textToSave, epoch: epochAtStart }
        s.inFlight = inFlight
        try {
          const response = await optsRef.current.onSave(req.fileName, textToSave, baseRevision)
          if (s.inFlight === inFlight) s.inFlight = null
          if (response === false) throw new Error(optsRef.current.t('editor.saveFailed'))
          const savedRevision = typeof response === 'object' && response?.revision ? response.revision : baseRevision
          if (isCurrent(req.workspace, req.fileName)) {
            s.synced = { workspace: req.workspace, fileName: req.fileName, content: textToSave, revision: savedRevision }
            s.reconcileEpoch += 1
            if (req.intent === 'resolve-conflict') clearConflictState(true)
          }
          return { workspace: req.workspace, fileName: req.fileName, text: textToSave, mode: req.mode }
        } catch (error) {
          if (s.inFlight === inFlight) s.inFlight = null
          if (error instanceof WorkspaceFileRevisionConflictError && error.latest.workspace === req.workspace && isCurrent(req.workspace, req.fileName)) {
            const reconciled = reconcileExternalSnapshot(req.workspace, req.fileName, error.latest.content, error.latest.revision)
            if (reconciled.kind === 'conflict' || s.conflict !== null) return paused(textToSave)
            if (reconciled.kind === 'clean' || (reconciled.kind === 'merged' && !reconciled.dirty)) return unchanged(error.latest.content)
            if (attempt + 1 < maxAttempts) {
              if (reconciled.kind === 'merged') {
                textToSave = reconciled.content
                continue
              }
              // Non-overlapping external update already reconciled via props while save was in-flight.
              if (reconciled.kind === 'noop' && s.reconcileEpoch !== epochAtStart && s.synced.revision !== baseRevision) {
                textToSave = editor.readText(req.fileName)
                if (textToSave === s.synced.content) return unchanged(textToSave)
                continue
              }
            }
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
      setSaveError(null)
      const submittedIsCurrent = !editor?.isAvailable() || editor.readText(result.fileName) === result.text
      setDirtyFlag(!submittedIsCurrent)
      if (!submittedIsCurrent) {
        setSaveStatus('dirty')
        if (optsRef.current.autoSaveEnabled && !s.conflict && s.synced.revision !== MISSING_WORKSPACE_REVISION) {
          const next = buildRequest('auto', 'auto', false)
          if (next) { s.pendingMode = 'auto'; edit(next) }
        }
        return
      }
      if (result.unchanged) { setSaveStatus(null); return }
      const status: SaveStatus = result.mode === 'auto' ? 'auto-saved' : 'manual-saved'
      setSaveStatus(status)
      s.statusTimer = window.setTimeout(() => { setSaveStatus((cur) => cur === status ? null : cur); s.statusTimer = null }, result.mode === 'auto' ? 1400 : 2000)
    },
    onError: ({ value: req }, error) => {
      const s = stateRef.current
      console.error('[useEditorDraftPersistence.ts] editor save failed', { workspace: req.workspace, path: req.fileName, baseRevision: latestExternalRevision(), mode: req.mode, error })
      if (!isCurrent(req.workspace, req.fileName)) return
      clearTimers()
      setSaveStatus('error')
      setSaveError(error instanceof Error ? error.message : String(error))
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

  const triggerRecoveryRetry = useCallback(() => {
    const s = stateRef.current
    if (!s.retry.active) return
    if (!optsRef.current.autoSaveEnabled || !s.dirty || s.conflict || s.synced.revision === MISSING_WORKSPACE_REVISION) { clearTimers(true); return }
    const req = buildRequest('auto', 'auto', false)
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
    if (!editor?.isAvailable()) {
      if (fileName === null && stateRef.current.synced.fileName !== null) {
        const s = stateRef.current
        s.synced = { workspace, fileName: null, content: '', revision: '' }
        s.workspace = workspace; s.fileName = null; s.reconcileEpoch += 1; s.inFlight = null
        setDirtyFlag(false); clearPending(); clearConflictState(true); setSaveStatus(null); setSaveError(null)
      }
      return
    }
    const s = stateRef.current
    const prevSynced = s.synced
    const prevExtContent = s.conflict?.externalContent ?? prevSynced.content
    const prevExtRevision = s.conflict?.externalRevision ?? prevSynced.revision
    const fileChanged = prevSynced.fileName !== fileName || prevSynced.workspace !== workspace
    const contentChanged = prevExtContent !== content
    const revisionChanged = prevExtRevision !== revision
    if (!fileChanged && !contentChanged && !revisionChanged) return

    if (prevSynced.workspace !== workspace) { clearConflictState(true); setSaveStatus(null); setSaveError(null); s.inFlight = null }
    if (!fileChanged && revision === MISSING_WORKSPACE_REVISION) {
      clearTimers(true); clearPending()
      reconcileExternalSnapshot(workspace, fileName || '', content, revision)
      return
    }

    if (!fileChanged && !s.conflict && s.inFlight?.workspace === workspace && s.inFlight.fileName === fileName && s.inFlight.text === content) {
      s.synced = { workspace, fileName, content, revision: revision || prevSynced.revision }
      s.reconcileEpoch += 1
      if (editor.readText(fileName) === content) setDirtyFlag(false)
      s.workspace = workspace; s.fileName = fileName
      return
    }
    if (!fileChanged && !s.conflict && !contentChanged && revision !== MISSING_WORKSPACE_REVISION) {
      s.synced = { ...prevSynced, revision }; s.reconcileEpoch += 1; s.workspace = workspace; s.fileName = fileName; return
    }
    if (!fileChanged && (s.dirty || s.conflict !== null)) {
      s.workspace = workspace; s.fileName = fileName
      const reconciled = reconcileExternalSnapshot(workspace, fileName || '', content, revision)
      if (reconciled.kind === 'merged' && reconciled.dirty && !stateRef.current.conflict && optsRef.current.autoSaveEnabled && fileName && revision !== MISSING_WORKSPACE_REVISION) {
        const next = buildRequest('auto', 'auto', false)
        if (next) { s.pendingMode = 'auto'; if (!reload(next)) edit(next) }
      }
      return
    }

    if (fileChanged && prevSynced.fileName && prevSynced.workspace === workspace && s.dirty && !s.conflict && prevSynced.revision !== MISSING_WORKSPACE_REVISION) {
      fallbackSave(prevSynced.workspace, prevSynced.fileName, prevSynced.revision, 'fallback save on direct file swap failed')
    }
    const scrollEl = editorContainerRef?.current
    if (fileChanged && prevSynced.fileName) s.scrollPositions.set(docKey(prevSynced.workspace, prevSynced.fileName), scrollEl?.scrollTop ?? 0)
    if (fileChanged && scrollEl) scrollEl.style.visibility = 'hidden'

    s.synced = { workspace, fileName, content, revision }
    s.workspace = workspace; s.fileName = fileName; s.reconcileEpoch += 1
    setDirtyFlag(false)
    setSaveError(null)
    clearConflictState(true)
    if (fileChanged) setSaveStatus(null)
    optsRef.current.applyExternalContent(fileName, content, { resetHistory: fileChanged ? prevSynced.fileName !== null : contentChanged, preserveSelection: !fileChanged })
    if (fileChanged && scrollEl) {
      const savedTop = fileName ? s.scrollPositions.get(docKey(workspace, fileName)) : undefined
      requestAnimationFrame(() => { scrollEl.scrollTop = savedTop ?? 0; scrollEl.style.visibility = '' })
    }
  }, [buildRequest, clearConflictState, clearPending, clearTimers, content, edit, editor, editorContainerRef, fallbackSave, fileName, reconcileExternalSnapshot, reload, revision, setDirtyFlag, workspace])

  useEffect(() => () => clearTimers(true), [clearTimers])
  useEffect(() => {
    if (autoSaveEnabled) return
    clearTimers(true)
    if (stateRef.current.pendingMode === 'auto') clearPending()
  }, [autoSaveEnabled, clearPending, clearTimers])

  const saveEditorContent = useCallback(async (mode: SaveMode, intent: SaveIntent = mode): Promise<boolean> => {
    const s = stateRef.current
    if (s.conflict && intent !== 'resolve-conflict') {
      focusConflictBanner(editorContainerRef?.current)
      return false
    }
    const req = buildRequest(mode, intent, mode === 'manual')
    if (!editor?.isAvailable() || !req) return true
    s.pendingMode = mode; edit(req); await flush()
    return !stateRef.current.conflict && getSnapshot().status !== 'error'
  }, [buildRequest, edit, editor, editorContainerRef, flush, getSnapshot])

  const flushCurrentDraft = useCallback<EditorFlushHandler>(async () => {
    const s = stateRef.current
    if (s.conflict) return false
    if (!s.dirty && !s.retry.active) {
      if (!hasWork()) return true
      await flush(); return !s.conflict && getSnapshot().status !== 'error'
    }
    return saveEditorContent('manual', 'manual')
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
      flushOnHide: async () => (!optsRef.current.autoSaveEnabled ? true : !canFlush() ? false : hasPending() ? saveEditorContent('auto', 'auto') : true),
      discard: () => {
        const latestContent = latestExternalContent()
        const latestRevision = latestExternalRevision()
        s.synced = { ...s.synced, content: latestContent, revision: latestRevision }
        s.reconcileEpoch += 1
        setDirtyFlag(false); clearPending(); clearConflictState(true); setSaveStatus(null); setSaveError(null)
        if (editor?.isAvailable() && s.fileName) {
          optsRef.current.applyExternalContent(s.fileName, latestContent, { resetHistory: true, preserveSelection: true })
        }
      },
    })
  }, [clearConflictState, clearPending, editor, fileName, flushCurrentDraft, hasWork, saveEditorContent, setDirtyFlag, workspace])

  useEffect(() => () => {
    const s = stateRef.current
    if (!s.fileName || !s.dirty || s.conflict || s.synced.revision === MISSING_WORKSPACE_REVISION) return
    s.dirty = false
    fallbackSave(s.workspace, s.fileName, s.synced.revision, 'unmount fallback save failed')
  }, [fallbackSave])

  const saveManual = useCallback(async () => saveEditorContent('manual', 'manual'), [saveEditorContent])
  const handleSave = useCallback(async () => { await saveManual() }, [saveManual])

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
      setDirtyFlag(true); clearTimers(true); setSaveStatus('dirty'); setSaveError(null)
      if (!optsRef.current.autoSaveEnabled || s.synced.revision === MISSING_WORKSPACE_REVISION) return
      if (s.conflict?.workspace === s.workspace && s.conflict.fileName === s.fileName) return
      const req = buildRequest('auto', 'auto', false)
      if (req) { s.pendingMode = 'auto'; edit(req) }
    })
  }, [buildRequest, clearTimers, edit, editor, setDirtyFlag])

  const loadExternalVersion = useCallback(() => {
    const s = stateRef.current, conflict = s.conflict
    if (!conflict || !editor?.isAvailable() || !isCurrent(conflict.workspace, conflict.fileName)) return
    s.synced = {
      workspace: conflict.workspace,
      fileName: conflict.fileName,
      content: conflict.externalContent,
      revision: conflict.externalRevision,
    }
    s.reconcileEpoch += 1
    setDirtyFlag(false)
    clearPending()
    clearConflictState(true)
    setSaveStatus(null)
    setSaveError(null)
    optsRef.current.applyExternalContent(conflict.fileName, conflict.externalContent, { resetHistory: true, preserveSelection: true })
  }, [clearConflictState, clearPending, editor, setDirtyFlag])

  const keepLocalVersion = useCallback(async () => {
    if (!stateRef.current.conflict || externalConflictSaving) return
    setExternalConflictSaving(true)
    try {
      await saveEditorContent('manual', 'resolve-conflict')
    } finally {
      setExternalConflictSaving(false)
    }
  }, [externalConflictSaving, saveEditorContent])

  return {
    dirty,
    saveStatus,
    saveError,
    externalConflict,
    externalConflictSaving,
    handleSave,
    saveManual,
    flushCurrentDraft,
    loadExternalVersion,
    keepLocalVersion,
  }
}
