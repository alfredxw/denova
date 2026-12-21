import { useCallback, useEffect, useLayoutEffect, useRef, useSyncExternalStore } from 'react'
import type { AutosaveStatus } from '@/components/forms/autosave-status'
import { isRevisionConflict } from '@/lib/revision-conflict'
import { rebaseJSONWithRecovery, rebaseTextWithRecovery } from '@/lib/three-way-rebase'

export type AutoSaveMode = 'manual' | 'auto'
export type AutoSaveQueueStatus = AutosaveStatus

export class AutoSaveBlockedError extends Error {
  readonly reason: unknown
  constructor(reason: unknown = null) {
    super('Autosave is blocked until the draft becomes valid')
    this.name = 'AutoSaveBlockedError'
    this.reason = reason
  }
}

export interface WorkspaceFileConflictSnapshot { workspace: string; content: string; revision: string }

/** Carries the canonical file snapshot loaded after a workspace CAS failure for seamless editor rebase. */
export class WorkspaceFileRevisionConflictError extends Error {
  readonly latest: WorkspaceFileConflictSnapshot
  readonly originalError: unknown
  constructor(originalError: unknown, latest: WorkspaceFileConflictSnapshot) {
    super(originalError instanceof Error ? originalError.message : 'Workspace file revision conflict')
    this.name = 'WorkspaceFileRevisionConflictError'
    this.latest = latest
    this.originalError = originalError
  }
}

/** Classifies a dirty draft during desktop quit: auto flushes silently, manual prompts, conflict requires user review. */
export type DirtyDraftQuitState = 'clean' | 'auto' | 'manual' | 'conflict'

export interface DesktopQuitFlushResult {
  status: 'clean' | 'flushed' | 'unsaved_manual' | 'conflict' | 'failed'
  dirtyCount: number
  flushedCount: number
  items: string[]
}

/** Coordinates browser lifecycle protection (beforeunload / visibilitychange / pagehide) and desktop quit flush across mounted editors. */
export interface DirtyDraftGuard {
  workspace: string; fileName: string; hasUnsavedChanges: () => boolean
  quitState?: () => DirtyDraftQuitState
  flush: () => Promise<boolean>; flushOnHide?: () => Promise<boolean>
  discard?: () => void
}

const dirtyGuards = new Set<DirtyDraftGuard>()
let dirtyListenersInstalled = false

function flushDirtyGuardsOnHide() {
  for (const guard of dirtyGuards) {
    if (!guard.hasUnsavedChanges()) continue
    void Promise.resolve((guard.flushOnHide ?? guard.flush)()).catch((error) => {
      console.warn('[useAutoSave] background hide flush failed', { workspace: guard.workspace, fileName: guard.fileName, error })
    })
  }
}
function handleBeforeUnload(event: BeforeUnloadEvent) {
  for (const guard of dirtyGuards) {
    if (!guard.hasUnsavedChanges()) continue
    event.preventDefault(); event.returnValue = ''; return
  }
}
const handleVisibilityChange = () => { if (typeof document !== 'undefined' && document.visibilityState === 'hidden') flushDirtyGuardsOnHide() }

export function registerDirtyDraftGuard(guard: DirtyDraftGuard): () => void {
  dirtyGuards.add(guard)
  const hasDOM = typeof window !== 'undefined' && typeof document !== 'undefined'
  if (!dirtyListenersInstalled && hasDOM) {
    dirtyListenersInstalled = true
    window.addEventListener('beforeunload', handleBeforeUnload)
    document.addEventListener('visibilitychange', handleVisibilityChange)
    window.addEventListener('pagehide', flushDirtyGuardsOnHide)
  }
  return () => {
    dirtyGuards.delete(guard)
    if (dirtyListenersInstalled && dirtyGuards.size === 0 && hasDOM) {
      dirtyListenersInstalled = false
      window.removeEventListener('beforeunload', handleBeforeUnload)
      document.removeEventListener('visibilitychange', handleVisibilityChange)
      window.removeEventListener('pagehide', flushDirtyGuardsOnHide)
    }
  }
}

export async function flushRegisteredDirtyDrafts(predicate?: (guard: DirtyDraftGuard) => boolean): Promise<boolean> {
  const targets = [...dirtyGuards].filter((g) => (!predicate || predicate(g)) && g.hasUnsavedChanges())
  if (!targets.length) return true
  const results = await Promise.all(targets.map(async (guard) => {
    try { return await guard.flush() } catch (error) {
      console.error('[useAutoSave] explicit dirty draft flush failed', { workspace: guard.workspace, fileName: guard.fileName, error })
      return false
    }
  }))
  return results.every(Boolean)
}

function classifyQuitGuard(guard: DirtyDraftGuard): DirtyDraftQuitState {
  if (guard.quitState) return guard.quitState()
  return guard.hasUnsavedChanges() ? 'auto' : 'clean'
}

async function prepareDirtyDrafts(
  mode: 'auto' | 'force' | 'discard',
  predicate?: (guard: DirtyDraftGuard) => boolean,
): Promise<DesktopQuitFlushResult> {
  const snapshot = [...dirtyGuards].filter((guard) => !predicate || predicate(guard))
  const toFlush: DirtyDraftGuard[] = []
  const toDiscard: DirtyDraftGuard[] = []
  const manualItems: string[] = []
  const conflictItems: string[] = []
  const failedItems: string[] = []

  for (const guard of snapshot) {
    const state = classifyQuitGuard(guard)
    if (state === 'clean') continue
    if (mode === 'discard') {
      toDiscard.push(guard)
      continue
    }
    switch (state) {
      case 'conflict':
        conflictItems.push(guard.fileName)
        break
      case 'manual':
        if (mode === 'force') toFlush.push(guard)
        else manualItems.push(guard.fileName)
        break
      case 'auto':
        toFlush.push(guard)
        break
    }
  }

  let flushedCount = 0
  for (const guard of toDiscard) {
    if (!guard.discard) {
      failedItems.push(guard.fileName)
      continue
    }
    try {
      guard.discard()
      flushedCount += 1
    } catch (error) {
      console.error('[useAutoSave] dirty draft discard failed', { workspace: guard.workspace, fileName: guard.fileName, error })
      failedItems.push(guard.fileName)
    }
  }

  await Promise.all(toFlush.map(async (guard) => {
    try {
      const ok = await guard.flush()
      if (ok) {
        flushedCount += 1
        return
      }
      if (classifyQuitGuard(guard) === 'conflict') conflictItems.push(guard.fileName)
      else failedItems.push(guard.fileName)
    } catch (error) {
      console.error('[useAutoSave] desktop quit flush failed', { workspace: guard.workspace, fileName: guard.fileName, error })
      if (classifyQuitGuard(guard) === 'conflict') conflictItems.push(guard.fileName)
      else failedItems.push(guard.fileName)
    }
  }))

  const dirtyCount = conflictItems.length + failedItems.length + manualItems.length
  if (conflictItems.length > 0) return { status: 'conflict', dirtyCount, flushedCount, items: conflictItems }
  if (failedItems.length > 0) return { status: 'failed', dirtyCount, flushedCount, items: failedItems }
  if (manualItems.length > 0) return { status: 'unsaved_manual', dirtyCount, flushedCount, items: manualItems }
  if (flushedCount > 0) return { status: 'flushed', dirtyCount: 0, flushedCount, items: [] }
  return { status: 'clean', dirtyCount: 0, flushedCount: 0, items: [] }
}

/**
 * Prepares mounted editors and settings queues for desktop application exit.
 * In 'auto' mode, auto-saved drafts flush silently while manual-save drafts and
 * unresolved conflicts are reported so the shell can prompt the user.
 * In 'force' mode (after user chooses "Save & Quit"), manual-save drafts flush too.
 */
export function prepareDesktopQuit(mode: 'auto' | 'force' = 'auto'): Promise<DesktopQuitFlushResult> {
  return prepareDirtyDrafts(mode)
}

/**
 * Reconciles mounted workspace editors for one Project before version snapshot or restore.
 * Flushes auto-saved drafts into disk (so pre-restore backups include them), reports manual
 * or conflicted drafts for confirmation, or discards them so hidden editors cannot rebase
 * stale text back over restored files.
 */
export function prepareProjectDraftsForRestore(
  projectId: string,
  paths?: readonly string[],
  mode: 'auto' | 'force' | 'discard' = 'auto',
): Promise<DesktopQuitFlushResult> {
  if (!projectId) return Promise.resolve({ status: 'clean', dirtyCount: 0, flushedCount: 0, items: [] })
  const scoped = paths && paths.length > 0 ? new Set(paths) : null
  return prepareDirtyDrafts(mode, (guard) =>
    guard.workspace === projectId
    && !guard.fileName.startsWith('settings:')
    && (!scoped || scoped.has(guard.fileName)),
  )
}

export interface AutoSaveQueueRequest<T> { scopeKey: string; value: T }
export interface AutoSaveQueueSnapshot { scopeKey: string | null; status: AutoSaveQueueStatus; error: unknown | null }
export interface AutoSaveQueue<T, TResult = void> {
  reset: (scopeKey: string) => void
  setDelayMs: (delayMs: number) => void
  edit: (value: T) => void
  reload: (value: T) => boolean
  cancel: () => void
  flush: () => Promise<TResult | null>
  block: (reason?: unknown) => void
  unblock: () => void
  dispose: (mode?: 'flush' | 'discard') => Promise<TResult | null>
  hasWork: () => boolean
  getSnapshot: () => AutoSaveQueueSnapshot
  subscribe: (listener: () => void) => () => void
}

const normalizeDelayMs = (v: number): number => {
  if (!Number.isFinite(v) || v < 0) throw new Error('Autosave delay must be a non-negative finite number')
  return Math.floor(v)
}

/** Keyed debounce + serialized write queue that coalesces waiting snapshots to the latest value. */
export function createAutoSaveQueue<T, TResult = void>(options: {
  delayMs: number
  save: (request: AutoSaveQueueRequest<T>) => Promise<TResult>
  onSaved?: (request: AutoSaveQueueRequest<T>, result: TResult) => void
  onError?: (request: AutoSaveQueueRequest<T>, error: unknown) => void
}): AutoSaveQueue<T, TResult> {
  let delayMs = normalizeDelayMs(options.delayMs), scopeKey: string | null = null, generation = 0
  let timer: ReturnType<typeof setTimeout> | null = null
  let pending: { generation: number; request: AutoSaveQueueRequest<T> } | null = null
  let inFlight: { generation: number; request: AutoSaveQueueRequest<T> } | null = null
  let pendingReady = false, blocked = false, disposed = false
  let snapshot: AutoSaveQueueSnapshot = { scopeKey: null, status: 'saved', error: null }
  let flushResult: TResult | null = null
  const listeners = new Set<() => void>()
  const idleWaiters = new Set<(result: TResult | null) => void>()

  const publish = (status: AutoSaveQueueStatus, error: unknown | null = null) => {
    if (snapshot.scopeKey === scopeKey && snapshot.status === status && Object.is(snapshot.error, error)) return
    snapshot = { scopeKey, status, error }
    listeners.forEach((fn) => fn())
  }
  const clearDelay = () => { if (timer !== null) { clearTimeout(timer); timer = null } }
  const resolveWaiters = (value: TResult | null) => { flushResult = null; idleWaiters.forEach((r) => r(value)); idleWaiters.clear() }
  const settleIfQuiescent = () => { if (inFlight === null && (pending === null || !pendingReady)) resolveWaiters(flushResult) }
  const isCurrent = (item: { generation: number }) => item.generation === generation
  const isCurrentSaving = () => inFlight?.generation === generation
  const armDelay = () => {
    clearDelay(); pendingReady = false
    if (!blocked && pending !== null) timer = setTimeout(() => { timer = null; pendingReady = true; drain() }, delayMs)
  }

  const drain = () => {
    if (blocked || inFlight !== null || !pendingReady || pending === null) return
    const queued = pending; pending = null; pendingReady = false; inFlight = queued
    if (isCurrent(queued)) publish('saving')
    let promise: Promise<TResult>
    try { promise = options.save(queued.request) } catch (error) { promise = Promise.reject(error) }
    void promise.then(
      (result) => {
        inFlight = null
        if (isCurrent(queued)) {
          let observerError: unknown | null = null
          try { options.onSaved?.(queued.request, result) } catch (err) { observerError = err; console.error('[useAutoSave] onSaved observer failed after persistence completed', err) }
          if (isCurrent(queued)) {
            if (idleWaiters.size > 0) flushResult = result
            publish(observerError !== null ? 'error' : blocked ? 'blocked' : pending !== null ? 'pending' : 'saved', observerError ?? (blocked ? snapshot.error : null))
          }
        }
        drain(); settleIfQuiescent()
      },
      (error) => {
        inFlight = null
        if (isCurrent(queued)) {
          try { options.onError?.(queued.request, error) } catch (err) { console.error('[useAutoSave] onError observer failed while retaining request', err) }
          if (pending === null) { pending = queued; pendingReady = false; publish(blocked ? 'blocked' : 'error', error) }
          else publish(blocked ? 'blocked' : 'pending', blocked ? snapshot.error : null)
        }
        drain(); settleIfQuiescent()
      },
    )
  }

  const assertActive = (verb: string) => { if (disposed) throw new Error(`Cannot ${verb} a disposed autosave queue`) }
  const queue: AutoSaveQueue<T, TResult> = {
    reset(nextScope) {
      assertActive('reset'); generation += 1; resolveWaiters(null); clearDelay()
      pending = null; pendingReady = false; blocked = false; scopeKey = nextScope
      publish('saved'); settleIfQuiescent()
    },
    setDelayMs(next) { assertActive('configure'); delayMs = normalizeDelayMs(next); if (timer !== null && pending !== null) armDelay() },
    edit(value) {
      assertActive('edit')
      if (scopeKey === null) throw new Error('Autosave queue must be reset to a scope before editing')
      pending = { generation, request: { scopeKey, value } }
      if (blocked) { clearDelay(); pendingReady = false; publish('blocked', snapshot.error); return }
      if (!isCurrentSaving()) publish('pending')
      if (idleWaiters.size > 0) { clearDelay(); pendingReady = true; drain() } else armDelay()
    },
    reload(value) {
      assertActive('reload')
      if (scopeKey === null) throw new Error('Autosave queue must be reset to a scope before reloading')
      if (pending === null && inFlight === null) return false
      pending = { generation, request: { scopeKey, value } }
      if (blocked) { pendingReady = false; publish('blocked', snapshot.error); return true }
      publish(isCurrentSaving() ? 'saving' : 'pending')
      if (timer === null) { pendingReady = true; drain() }
      return true
    },
    cancel() {
      if (disposed) return
      clearDelay(); pending = null; pendingReady = false
      if (!isCurrentSaving()) publish('saved')
      settleIfQuiescent()
    },
    flush() {
      if (disposed) return Promise.resolve(null)
      if (blocked) return Promise.reject(new AutoSaveBlockedError(snapshot.error))
      clearDelay()
      if (pending !== null) pendingReady = true
      if (inFlight === null && pending === null) return Promise.resolve(null)
      const promise = new Promise<TResult | null>((resolve) => idleWaiters.add(resolve))
      drain(); settleIfQuiescent()
      return promise
    },
    block(reason = null) { blocked = true; clearDelay(); pendingReady = false; publish('blocked', reason); settleIfQuiescent() },
    unblock() {
      if (!blocked) return
      blocked = false
      if (pending === null) { publish(isCurrentSaving() ? 'saving' : 'saved'); return }
      publish(isCurrentSaving() ? 'saving' : 'pending'); armDelay()
    },
    async dispose(mode = 'discard') {
      if (disposed) return null
      const result = mode === 'flush' ? await queue.flush() : null
      disposed = true; generation += 1; clearDelay(); pending = null; pendingReady = false; blocked = false
      resolveWaiters(null); listeners.clear()
      return result
    },
    hasWork: () => inFlight !== null || pending !== null,
    getSnapshot: () => snapshot,
    subscribe: (fn) => { listeners.add(fn); return () => listeners.delete(fn) },
  }
  return queue
}

/** React binding over the debounced serialized autosave queue. */
export function useAutoSaveQueue<T, TResult = void>(options: {
  scopeKey: string; delayMs: number
  save: (request: AutoSaveQueueRequest<T>) => Promise<TResult>
  onSaved?: (request: AutoSaveQueueRequest<T>, result: TResult) => void
  onError?: (request: AutoSaveQueueRequest<T>, error: unknown) => void
}) {
  const callbacksRef = useRef(options); callbacksRef.current = options
  const activeRef = useRef(true)
  const queueRef = useRef<AutoSaveQueue<T, TResult> | null>(null)
  queueRef.current ??= createAutoSaveQueue<T, TResult>({
    delayMs: options.delayMs,
    save: (req) => callbacksRef.current.save(req),
    onSaved: (req, res) => { if (activeRef.current) callbacksRef.current.onSaved?.(req, res) },
    onError: (req, err) => { if (activeRef.current) callbacksRef.current.onError?.(req, err) },
  })
  const queue = queueRef.current
  useLayoutEffect(() => { queue.setDelayMs(options.delayMs) }, [options.delayMs, queue])
  useLayoutEffect(() => { queue.reset(options.scopeKey) }, [options.scopeKey, queue])
  useEffect(() => { activeRef.current = true; return () => { activeRef.current = false; queue.reset('__inactive__') } }, [queue])
  const snapshot = useSyncExternalStore(queue.subscribe, queue.getSnapshot, queue.getSnapshot)
  return { ...snapshot, ...queue }
}

const DEFAULT_AUTOSAVE_DELAY_MS = 1200
const MAX_SAVE_ATTEMPTS = 3

export interface AutoSaveConflictContext<Draft, Payload> { error: unknown; baseline: Draft | null; draft: Draft; payload: Payload; baseRevision: string }
export interface AutoSaveConflictResolution<Payload> { payload: Payload; baseRevision?: string }

/** Declarative seamless 3-way rebase strategy applied automatically on HTTP 409/412 revision conflicts. */
export interface AutoSaveRebaseConfig<Draft> {
  kind: 'text' | 'json'; resource: string; scope: string | ((draft: Draft) => string)
  loadLatest: (draft: Draft) => Promise<{ value: Draft; revision?: string } | null>
  selectText?: (draft: Draft) => string
  applyText?: (draft: Draft, text: string, latest: Draft) => Draft
}

export interface AutoSaveOptions<
  Draft extends { id: string; updated_at?: string; revision?: string },
  Payload = Draft,
  Saved extends { updated_at?: string; revision?: string } = Draft,
> {
  draft: Draft | null; active: boolean; scopeKey?: string; valid?: boolean; delayMs?: number; baseline?: Draft | null
  makePayload?: (draft: Draft) => Payload
  signature: (value: Partial<Draft> | Payload | Saved) => string
  getRevision?: (value: Draft | Saved) => string | undefined
  save: (id: string, payload: Payload, baseRevision?: string) => Promise<Saved>
  rebase?: AutoSaveRebaseConfig<Draft>
  resolveConflict?: (context: AutoSaveConflictContext<Draft, Payload>) => Promise<AutoSaveConflictResolution<Payload> | null>
  baselineFromSaved?: (saved: Saved, submitted: Draft) => Draft
  onSaved?: (saved: Saved, mode: AutoSaveMode, previousDraft: Draft) => void
  onAutoSaveError?: (error: unknown) => void
  onFlushError?: (error: unknown) => void
}

/** Unified revision-aware autosave hook with built-in seamless 3-way rebase conflict resolution. */
export function useAutoSave<
  Draft extends { id: string; updated_at?: string; revision?: string },
  Payload = Draft,
  Saved extends { updated_at?: string; revision?: string } = Draft,
>(options: AutoSaveOptions<Draft, Payload, Saved>) {
  const { draft, active, scopeKey = '', valid = true, delayMs = DEFAULT_AUTOSAVE_DELAY_MS, baseline } = options
  const optsRef = useRef(options); optsRef.current = options
  const stateRef = useRef({
    scopeKey: '', generation: 0, advanceVersion: 0, externalBarrier: false, resourceId: '',
    baseRevision: '', baseline: null as Draft | null, savedSignature: '', observedEditKey: '', observedRevision: '',
  })

  const readRevision = (v: Draft | Saved) => (optsRef.current.getRevision ? optsRef.current.getRevision(v) : v.revision || v.updated_at) || ''
  const buildPayload = (v: Draft): Payload => (optsRef.current.makePayload ? optsRef.current.makePayload(v) : (v as unknown as Payload))

  type Req = { draft: Draft; mode: AutoSaveMode; generation: number; advanceVersion: number; baseline: Draft | null; baseRevision: string }
  type Res = { saved: Saved; submittedDraft: Draft; savedBaseline: Draft; mode: AutoSaveMode }

  const queue = useAutoSaveQueue<Req, Res | null>({
    scopeKey, delayMs,
    save: async ({ value: req }) => {
      const opts = optsRef.current, s = stateRef.current
      let currentDraft = req.draft
      const payload = buildPayload(currentDraft)
      if (s.resourceId === currentDraft.id && opts.signature(payload) === s.savedSignature) return null

      const canAdvance = req.generation === s.generation && req.advanceVersion === s.advanceVersion && s.resourceId === currentDraft.id
      let queuedBaseline = canAdvance ? s.baseline : req.baseline
      let attemptPayload = payload
      let attemptRev: string | undefined = (canAdvance ? s.baseRevision : req.baseRevision) || undefined
      let saved: Saved

      for (let attempt = 1; ; attempt += 1) {
        try {
          saved = await opts.save(currentDraft.id, attemptPayload, attemptRev)
          break
        } catch (error) {
          if (attempt >= MAX_SAVE_ATTEMPTS) throw error
          if (opts.resolveConflict) {
            const resolved = await opts.resolveConflict({ error, baseline: queuedBaseline, draft: currentDraft, payload: attemptPayload, baseRevision: attemptRev || '' })
            if (!resolved) throw error
            attemptPayload = resolved.payload; attemptRev = resolved.baseRevision; continue
          }
          if (!opts.rebase || !isRevisionConflict(error)) throw error
          const latest = await opts.rebase.loadLatest(currentDraft)
          if (!latest) throw error
          const scope = typeof opts.rebase.scope === 'function' ? opts.rebase.scope(currentDraft) : opts.rebase.scope
          const baseRev = (queuedBaseline ? readRevision(queuedBaseline) : '') || attemptRev || latest.revision
          const localRev = readRevision(currentDraft) || attemptRev
          if (opts.rebase.kind === 'text') {
            const readText = opts.rebase.selectText ?? ((d: Draft) => String((d as { content?: string }).content ?? ''))
            const extText = readText(latest.value)
            const merged = await rebaseTextWithRecovery({
              resource: opts.rebase.resource, scope, id: currentDraft.id,
              baseline: { revision: baseRev, value: queuedBaseline ? readText(queuedBaseline) : extText },
              local: { revision: localRev, value: readText(currentDraft) },
              external: { revision: latest.revision, value: extText },
            })
            currentDraft = opts.rebase.applyText ? opts.rebase.applyText(currentDraft, merged, latest.value) : ({ ...currentDraft, content: merged, updated_at: latest.revision } as Draft)
          } else {
            currentDraft = await rebaseJSONWithRecovery({
              resource: opts.rebase.resource, scope, id: currentDraft.id,
              baseline: { revision: baseRev, value: queuedBaseline ?? latest.value },
              local: { revision: localRev, value: currentDraft },
              external: { revision: latest.revision, value: latest.value },
            })
          }
          queuedBaseline = latest.value; attemptPayload = buildPayload(currentDraft); attemptRev = latest.revision
        }
      }
      const savedBaseline = opts.baselineFromSaved ? opts.baselineFromSaved(saved, req.draft) : ({ ...req.draft, ...saved, updated_at: saved.updated_at || req.draft.updated_at } as Draft)
      return { saved, savedBaseline, submittedDraft: req.draft, mode: req.mode }
    },
    onSaved: ({ value: req }, result) => {
      if (!result) return
      const s = stateRef.current
      if (req.generation !== s.generation || s.resourceId !== result.submittedDraft.id) return
      s.baseRevision = readRevision(result.saved); s.baseline = result.savedBaseline
      const nextSig = optsRef.current.signature(result.savedBaseline)
      s.savedSignature = nextSig
      if (nextSig !== optsRef.current.signature(buildPayload(result.submittedDraft))) s.advanceVersion += 1
      optsRef.current.onSaved?.(result.saved, result.mode, result.submittedDraft)
    },
    onError: ({ value: req }, error) => { if (req.mode === 'auto') optsRef.current.onAutoSaveError?.(error) },
  })

  const { block, cancel, edit, flush, getSnapshot, hasWork, reload, reset, unblock } = queue
  const makeRequest = useCallback((nextDraft: Draft, mode: AutoSaveMode): Req => ({
    draft: nextDraft, mode, generation: stateRef.current.generation, advanceVersion: stateRef.current.advanceVersion,
    baseline: stateRef.current.baseline, baseRevision: stateRef.current.baseRevision,
  }), [])

  const resetBaseline = useCallback((nextDraft: Draft | null) => {
    const opts = optsRef.current, s = stateRef.current, currentScope = opts.scopeKey ?? ''
    const nextId = nextDraft?.id || '', nextRev = nextDraft ? readRevision(nextDraft) : '', nextSig = nextDraft ? opts.signature(nextDraft) : ''
    const sameResource = s.resourceId === nextId && s.scopeKey === currentScope
    const acknowledgedOwnSave = sameResource && Boolean(nextRev) && nextRev === s.baseRevision
    if (sameResource && !acknowledgedOwnSave) s.generation += 1
    const hadWork = hasWork()
    Object.assign(s, { resourceId: nextId, scopeKey: currentScope, baseRevision: nextRev, baseline: nextDraft, savedSignature: nextSig })

    const current = opts.draft, currentRev = current ? readRevision(current) : '', matchesRev = !nextRev || currentRev === nextRev
    if (sameResource && !acknowledgedOwnSave && !matchesRev) s.externalBarrier = true
    else if (matchesRev) s.externalBarrier = false

    const hasNewer = Boolean(current && current.id === nextId && opts.signature(buildPayload(current)) !== nextSig)
    s.observedEditKey = current ? `${currentScope}\u0000${current.id}\u0000${currentRev}\u0000${opts.signature(buildPayload(current))}` : ''
    s.observedRevision = currentRev

    if (!sameResource) reset(currentScope)
    if (!opts.active) { cancel(); s.observedEditKey = ''; s.observedRevision = ''; return }
    if (opts.valid === false) { cancel(); block(); s.observedEditKey = ''; s.observedRevision = ''; return }
    if (!hasNewer || !current || (sameResource && !acknowledgedOwnSave && !matchesRev)) { if (!hasNewer || !current) cancel(); return }
    if (!sameResource || !hadWork) edit(makeRequest(current, 'auto'))
    else if (!acknowledgedOwnSave) reload(makeRequest(current, 'auto'))
  }, [block, cancel, edit, hasWork, makeRequest, reload, reset])

  useEffect(() => { if (baseline !== undefined) resetBaseline(baseline) }, [baseline, resetBaseline])

  const resultOrThrow = useCallback(async (promise: Promise<Res | null>): Promise<Saved | null> => {
    const result = await promise
    const snap = getSnapshot()
    if (snap.status === 'error') throw snap.error
    return result?.saved ?? null
  }, [getSnapshot])

  const isBaselineAcknowledged = useCallback((nextDraft: Draft | null) => {
    if (!nextDraft) return false
    const s = stateRef.current, nextRev = readRevision(nextDraft)
    return s.scopeKey === (optsRef.current.scopeKey ?? '') && s.resourceId === nextDraft.id
      && Boolean(nextRev) && nextRev === s.baseRevision && optsRef.current.signature(nextDraft) === s.savedSignature
  }, [])

  const saveNow = useCallback((mode: AutoSaveMode) => {
    const opts = optsRef.current, s = stateRef.current, snap = opts.draft
    if (!snap) return Promise.resolve(null)
    if (opts.valid === false) { const err = new AutoSaveBlockedError(); block(err); return Promise.reject(err) }
    const snapRev = readRevision(snap)
    if (s.externalBarrier && s.resourceId === snap.id && snapRev && s.baseRevision && snapRev !== s.baseRevision) {
      return hasWork() ? resultOrThrow(flush()) : Promise.reject(new AutoSaveBlockedError('external-rebase-pending'))
    }
    if (s.resourceId === snap.id && opts.signature(buildPayload(snap)) === s.savedSignature) { cancel(); return Promise.resolve(null) }
    unblock(); edit(makeRequest(snap, mode))
    return resultOrThrow(flush())
  }, [block, cancel, edit, flush, hasWork, makeRequest, resultOrThrow, unblock])

  const flushPending = useCallback(() => {
    const opts = optsRef.current, s = stateRef.current
    const dirty = Boolean(opts.draft && opts.draft.id === s.resourceId && opts.signature(buildPayload(opts.draft)) !== s.savedSignature)
    if (opts.valid === false && dirty) {
      const err = new AutoSaveBlockedError(); block(err)
      const p = Promise.reject(err) as Promise<Saved | null>
      p.catch((cause) => optsRef.current.onFlushError?.(cause))
      return p
    }
    if (!hasWork()) return null
    const p = resultOrThrow(flush())
    p.catch((err) => optsRef.current.onFlushError?.(err))
    return p
  }, [block, flush, hasWork, resultOrThrow])

  useEffect(() => {
    const s = stateRef.current
    if (!active || !draft) { s.observedEditKey = ''; s.observedRevision = ''; cancel(); return }
    if (!valid) { block(); return }
    unblock()
    const sig = optsRef.current.signature(buildPayload(draft)), rev = readRevision(draft)
    const revChanged = s.observedRevision !== rev
    const editKey = `${scopeKey}\u0000${draft.id}\u0000${rev}\u0000${sig}`
    if (s.resourceId === draft.id && sig === s.savedSignature) { s.observedEditKey = editKey; s.observedRevision = rev; cancel(); return }
    if (s.observedEditKey === editKey) return
    s.observedEditKey = editKey; s.observedRevision = rev
    if (s.resourceId === draft.id && rev && s.baseRevision && rev !== s.baseRevision) return
    s.externalBarrier = false
    const req = makeRequest(draft, 'auto')
    if (hasWork() && s.resourceId === draft.id && rev && revChanged) reload(req)
    else edit(req)
  }, [active, block, cancel, draft, edit, hasWork, makeRequest, reload, scopeKey, unblock, valid])

  const hasUnsavedChanges = useCallback(() => {
    if (hasWork()) return true
    const opts = optsRef.current, s = stateRef.current
    if (!opts.active || !opts.draft) return false
    return opts.draft.id === s.resourceId && opts.signature(buildPayload(opts.draft)) !== s.savedSignature
  }, [hasWork])

  const error = queue.error instanceof Error ? queue.error.message : queue.error === null ? null : String(queue.error)
  return { cancelPending: cancel, flushPending, hasUnsavedChanges, isBaselineAcknowledged, resetBaseline, saveNow, status: queue.status, error, retry: () => saveNow('manual') }
}
