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

export interface WorkspaceFileConflictSnapshot {
  workspace: string
  content: string
  revision: string
}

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

/** Coordinates browser lifecycle protection (beforeunload / visibilitychange / pagehide) across mounted editors. */
export interface DirtyDraftGuard {
  workspace: string
  fileName: string
  hasUnsavedChanges: () => boolean
  flush: () => Promise<boolean>
  flushOnHide?: () => Promise<boolean>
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
    event.preventDefault()
    event.returnValue = ''
    return
  }
}

function handleVisibilityChange() {
  if (typeof document !== 'undefined' && document.visibilityState === 'hidden') flushDirtyGuardsOnHide()
}

export function registerDirtyDraftGuard(guard: DirtyDraftGuard): () => void {
  dirtyGuards.add(guard)
  if (!dirtyListenersInstalled && typeof window !== 'undefined' && typeof document !== 'undefined') {
    dirtyListenersInstalled = true
    window.addEventListener('beforeunload', handleBeforeUnload)
    document.addEventListener('visibilitychange', handleVisibilityChange)
    window.addEventListener('pagehide', flushDirtyGuardsOnHide)
  }
  return () => {
    dirtyGuards.delete(guard)
    if (dirtyListenersInstalled && dirtyGuards.size === 0 && typeof window !== 'undefined' && typeof document !== 'undefined') {
      dirtyListenersInstalled = false
      window.removeEventListener('beforeunload', handleBeforeUnload)
      document.removeEventListener('visibilitychange', handleVisibilityChange)
      window.removeEventListener('pagehide', flushDirtyGuardsOnHide)
    }
  }
}

export async function flushRegisteredDirtyDrafts(predicate?: (guard: DirtyDraftGuard) => boolean): Promise<boolean> {
  const targets = [...dirtyGuards].filter(g => (!predicate || predicate(g)) && g.hasUnsavedChanges())
  if (targets.length === 0) return true
  const results = await Promise.all(targets.map(async (guard) => {
    try { return await guard.flush() } catch (error) {
      console.error('[useAutoSave] explicit dirty draft flush failed', { workspace: guard.workspace, fileName: guard.fileName, error })
      return false
    }
  }))
  return results.every(Boolean)
}

export interface AutoSaveQueueRequest<T> {
  scopeKey: string
  value: T
}

export interface AutoSaveQueueSnapshot {
  scopeKey: string | null
  status: AutoSaveQueueStatus
  error: unknown | null
}

export interface AutoSaveQueue<T, TResult = void> {
  reset: (scopeKey: string) => void
  setDelayMs: (delayMs: number) => void
  edit: (value: T) => void
  /** Replaces dirty work after an external reload without moving the user's after-delay deadline. */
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

/** Keyed debounce + serialized write queue that coalesces waiting snapshots to the latest value. */
export function createAutoSaveQueue<T, TResult = void>(options: {
  delayMs: number
  save: (request: AutoSaveQueueRequest<T>) => Promise<TResult>
  onSaved?: (request: AutoSaveQueueRequest<T>, result: TResult) => void
  onError?: (request: AutoSaveQueueRequest<T>, error: unknown) => void
}): AutoSaveQueue<T, TResult> {
  let delayMs = normalizeDelayMs(options.delayMs)
  let scopeKey: string | null = null
  let generation = 0
  let timer: ReturnType<typeof setTimeout> | null = null
  let pending: { generation: number; request: AutoSaveQueueRequest<T> } | null = null
  let pendingReady = false
  let inFlight: { generation: number; request: AutoSaveQueueRequest<T> } | null = null
  let blocked = false
  let disposed = false
  let snapshot: AutoSaveQueueSnapshot = { scopeKey: null, status: 'saved', error: null }
  const listeners = new Set<() => void>()
  const idleWaiters = new Set<(result: TResult | null) => void>()
  let flushResult: TResult | null = null

  const publish = (status: AutoSaveQueueStatus, error: unknown | null = null) => {
    if (snapshot.scopeKey === scopeKey && snapshot.status === status && Object.is(snapshot.error, error)) return
    snapshot = { scopeKey, status, error }
    listeners.forEach(fn => fn())
  }
  const clearDelay = () => { if (timer !== null) { clearTimeout(timer); timer = null } }
  const settleIfQuiescent = () => {
    if (inFlight !== null || (pending !== null && pendingReady)) return
    const result = flushResult
    flushResult = null
    idleWaiters.forEach(resolve => resolve(result))
    idleWaiters.clear()
  }
  const abandonWaiters = () => {
    flushResult = null
    idleWaiters.forEach(resolve => resolve(null))
    idleWaiters.clear()
  }
  const isCurrent = (item: { generation: number }) => item.generation === generation
  const isCurrentSaving = () => inFlight?.generation === generation

  const drain = () => {
    if (blocked || inFlight !== null || !pendingReady || pending === null) return
    const queued = pending
    pending = null
    pendingReady = false
    inFlight = queued
    if (isCurrent(queued)) publish('saving')

    let promise: Promise<TResult>
    try { promise = options.save(queued.request) } catch (error) { promise = Promise.reject(error) }

    void promise.then(
      result => {
        inFlight = null
        let observerError: unknown | null = null
        if (isCurrent(queued)) {
          try { options.onSaved?.(queued.request, result) } catch (error) {
            observerError = error
            console.error('[useAutoSave] onSaved observer failed after persistence completed', error)
          }
          if (isCurrent(queued)) {
            if (idleWaiters.size > 0) flushResult = result
            if (observerError !== null) publish('error', observerError)
            else if (blocked) publish('blocked', snapshot.error)
            else if (pending !== null) publish('pending')
            else publish('saved')
          }
        }
        drain()
        settleIfQuiescent()
      },
      error => {
        inFlight = null
        if (isCurrent(queued)) {
          try { options.onError?.(queued.request, error) } catch (observerError) {
            console.error('[useAutoSave] onError observer failed while retaining request', observerError)
          }
          if (pending === null) {
            pending = queued
            pendingReady = false
            publish(blocked ? 'blocked' : 'error', error)
          } else {
            publish(blocked ? 'blocked' : 'pending', blocked ? snapshot.error : null)
          }
        }
        drain()
        settleIfQuiescent()
      },
    )
  }

  const armDelay = () => {
    clearDelay()
    pendingReady = false
    if (blocked || pending === null) return
    timer = setTimeout(() => { timer = null; pendingReady = true; drain() }, delayMs)
  }

  const queue: AutoSaveQueue<T, TResult> = {
    reset(nextScope) {
      if (disposed) throw new Error('Cannot reset a disposed autosave queue')
      generation += 1
      abandonWaiters()
      clearDelay()
      pending = null
      pendingReady = false
      blocked = false
      scopeKey = nextScope
      publish('saved')
      settleIfQuiescent()
    },
    setDelayMs(next) {
      if (disposed) throw new Error('Cannot configure a disposed autosave queue')
      delayMs = normalizeDelayMs(next)
      if (timer !== null && pending !== null) armDelay()
    },
    edit(value) {
      if (disposed) throw new Error('Cannot edit a disposed autosave queue')
      if (scopeKey === null) throw new Error('Autosave queue must be reset to a scope before editing')
      pending = { generation, request: { scopeKey, value } }
      if (blocked) { clearDelay(); pendingReady = false; publish('blocked', snapshot.error); return }
      if (!isCurrentSaving()) publish('pending')
      if (idleWaiters.size > 0) { clearDelay(); pendingReady = true; drain() } else armDelay()
    },
    reload(value) {
      if (disposed) throw new Error('Cannot reload a disposed autosave queue')
      if (scopeKey === null) throw new Error('Autosave queue must be reset to a scope before reloading')
      if (pending === null && inFlight === null) return false
      pending = { generation, request: { scopeKey, value } }
      if (blocked) { pendingReady = false; publish('blocked', snapshot.error); return true }
      if (timer !== null) { publish(isCurrentSaving() ? 'saving' : 'pending'); return true }
      pendingReady = true
      publish(isCurrentSaving() ? 'saving' : 'pending')
      drain()
      return true
    },
    cancel() {
      if (disposed) return
      clearDelay()
      pending = null
      pendingReady = false
      if (!isCurrentSaving()) publish('saved')
      settleIfQuiescent()
    },
    flush() {
      if (disposed) return Promise.resolve(null)
      if (blocked) return Promise.reject(new AutoSaveBlockedError(snapshot.error))
      clearDelay()
      if (pending !== null) pendingReady = true
      if (inFlight === null && pending === null) return Promise.resolve(null)
      const promise = new Promise<TResult | null>(resolve => idleWaiters.add(resolve))
      drain()
      settleIfQuiescent()
      return promise
    },
    block(reason = null) {
      blocked = true
      clearDelay()
      pendingReady = false
      publish('blocked', reason)
      settleIfQuiescent()
    },
    unblock() {
      if (!blocked) return
      blocked = false
      if (pending === null) { publish(isCurrentSaving() ? 'saving' : 'saved'); return }
      publish(isCurrentSaving() ? 'saving' : 'pending')
      armDelay()
    },
    async dispose(mode = 'discard') {
      if (disposed) return null
      const result = mode === 'flush' ? await queue.flush() : null
      disposed = true
      generation += 1
      clearDelay()
      pending = null
      pendingReady = false
      blocked = false
      abandonWaiters()
      listeners.clear()
      return result
    },
    hasWork: () => inFlight !== null || pending !== null,
    getSnapshot: () => snapshot,
    subscribe: listener => { listeners.add(listener); return () => listeners.delete(listener) },
  }
  return queue
}

/** React binding over the debounced serialized autosave queue (used directly by document & settings controllers). */
export function useAutoSaveQueue<T, TResult = void>(options: {
  scopeKey: string
  delayMs: number
  save: (request: AutoSaveQueueRequest<T>) => Promise<TResult>
  onSaved?: (request: AutoSaveQueueRequest<T>, result: TResult) => void
  onError?: (request: AutoSaveQueueRequest<T>, error: unknown) => void
}) {
  const callbacksRef = useRef(options)
  const activeRef = useRef(true)
  callbacksRef.current = options

  const queueRef = useRef<AutoSaveQueue<T, TResult> | null>(null)
  if (queueRef.current === null) {
    queueRef.current = createAutoSaveQueue<T, TResult>({
      delayMs: options.delayMs,
      save: req => callbacksRef.current.save(req),
      onSaved: (req, res) => { if (activeRef.current) callbacksRef.current.onSaved?.(req, res) },
      onError: (req, err) => { if (activeRef.current) callbacksRef.current.onError?.(req, err) },
    })
  }
  const queue = queueRef.current

  useLayoutEffect(() => { queue.setDelayMs(options.delayMs) }, [options.delayMs, queue])
  useLayoutEffect(() => { queue.reset(options.scopeKey) }, [options.scopeKey, queue])
  useEffect(() => {
    activeRef.current = true
    return () => { activeRef.current = false; queue.reset('__inactive__') }
  }, [queue])

  const snapshot = useSyncExternalStore(queue.subscribe, queue.getSnapshot, queue.getSnapshot)
  return { ...snapshot, ...queue }
}

const DEFAULT_AUTOSAVE_DELAY_MS = 1200
const MAX_SAVE_ATTEMPTS = 3

export interface AutoSaveConflictContext<Draft, Payload> {
  error: unknown
  baseline: Draft | null
  draft: Draft
  payload: Payload
  baseRevision: string
}

export interface AutoSaveConflictResolution<Payload> {
  payload: Payload
  baseRevision?: string
}

/** Declarative seamless 3-way rebase strategy applied automatically on HTTP 409/412 revision conflicts. */
export interface AutoSaveRebaseConfig<Draft> {
  kind: 'text' | 'json'
  resource: string
  scope: string | ((draft: Draft) => string)
  loadLatest: (draft: Draft) => Promise<{ value: Draft; revision?: string } | null>
  selectText?: (draft: Draft) => string
  applyText?: (draft: Draft, text: string, latest: Draft) => Draft
}

export interface AutoSaveOptions<
  Draft extends { id: string; updated_at?: string; revision?: string },
  Payload = Draft,
  Saved extends { updated_at?: string; revision?: string } = Draft,
> {
  draft: Draft | null
  active: boolean
  scopeKey?: string
  valid?: boolean
  delayMs?: number
  baseline?: Draft | null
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

  const optsRef = useRef(options)
  optsRef.current = options
  const stateRef = useRef({
    scopeKey: '',
    generation: 0,
    advanceVersion: 0,
    externalBarrier: false,
    resourceId: '',
    baseRevision: '',
    baseline: null as Draft | null,
    savedSignature: '',
    observedEditKey: '',
    observedRevision: '',
  })

  const readRevision = (value: Draft | Saved) =>
    (optsRef.current.getRevision ?? defaultRevision)(value) || ''
  const buildPayload = (value: Draft): Payload =>
    optsRef.current.makePayload ? optsRef.current.makePayload(value) : (value as unknown as Payload)

  type Request = {
    draft: Draft
    mode: AutoSaveMode
    generation: number
    advanceVersion: number
    baseline: Draft | null
    baseRevision: string
  }
  type Result = { saved: Saved; submittedDraft: Draft; savedBaseline: Draft; mode: AutoSaveMode }

  const queue = useAutoSaveQueue<Request, Result | null>({
    scopeKey,
    delayMs,
    save: async ({ value: req }) => {
      const opts = optsRef.current
      const s = stateRef.current
      let currentDraft = req.draft
      const payload = buildPayload(currentDraft)
      if (s.resourceId === currentDraft.id && opts.signature(payload) === s.savedSignature) return null

      const canAdvance = req.generation === s.generation
        && req.advanceVersion === s.advanceVersion
        && s.resourceId === currentDraft.id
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
            const resolved = await opts.resolveConflict({
              error, baseline: queuedBaseline, draft: currentDraft, payload: attemptPayload, baseRevision: attemptRev || '',
            })
            if (!resolved) throw error
            attemptPayload = resolved.payload
            attemptRev = resolved.baseRevision
            continue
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
            currentDraft = opts.rebase.applyText
              ? opts.rebase.applyText(currentDraft, merged, latest.value)
              : { ...currentDraft, content: merged, updated_at: latest.revision } as Draft
          } else {
            currentDraft = await rebaseJSONWithRecovery({
              resource: opts.rebase.resource, scope, id: currentDraft.id,
              baseline: { revision: baseRev, value: queuedBaseline ?? latest.value },
              local: { revision: localRev, value: currentDraft },
              external: { revision: latest.revision, value: latest.value },
            })
          }
          queuedBaseline = latest.value
          attemptPayload = buildPayload(currentDraft)
          attemptRev = latest.revision
        }
      }

      const savedBaseline = opts.baselineFromSaved
        ? opts.baselineFromSaved(saved, req.draft)
        : { ...req.draft, ...saved, updated_at: saved.updated_at || req.draft.updated_at } as Draft
      return { saved, savedBaseline, submittedDraft: req.draft, mode: req.mode }
    },
    onSaved: ({ value: req }, result) => {
      if (!result) return
      const s = stateRef.current
      if (req.generation !== s.generation || s.resourceId !== result.submittedDraft.id) return
      s.baseRevision = readRevision(result.saved)
      s.baseline = result.savedBaseline
      const nextSig = optsRef.current.signature(result.savedBaseline)
      const submittedSig = optsRef.current.signature(buildPayload(result.submittedDraft))
      s.savedSignature = nextSig
      if (nextSig !== submittedSig) s.advanceVersion += 1
      optsRef.current.onSaved?.(result.saved, result.mode, result.submittedDraft)
    },
    onError: ({ value: req }, error) => {
      if (req.mode === 'auto') optsRef.current.onAutoSaveError?.(error)
    },
  })

  const { block, cancel, edit, flush, getSnapshot, hasWork, reload, reset, unblock } = queue

  const makeRequest = useCallback((nextDraft: Draft, mode: AutoSaveMode): Request => ({
    draft: nextDraft,
    mode,
    generation: stateRef.current.generation,
    advanceVersion: stateRef.current.advanceVersion,
    baseline: stateRef.current.baseline,
    baseRevision: stateRef.current.baseRevision,
  }), [])

  const resetBaseline = useCallback((nextDraft: Draft | null) => {
    const opts = optsRef.current
    const s = stateRef.current
    const currentScope = opts.scopeKey ?? ''
    const nextId = nextDraft?.id || ''
    const nextRev = nextDraft ? readRevision(nextDraft) : ''
    const nextSig = nextDraft ? opts.signature(nextDraft) : ''
    const sameResource = s.resourceId === nextId && s.scopeKey === currentScope
    const acknowledgedOwnSave = sameResource && Boolean(nextRev) && nextRev === s.baseRevision
    if (sameResource && !acknowledgedOwnSave) s.generation += 1
    const hadWork = hasWork()
    s.resourceId = nextId
    s.scopeKey = currentScope
    s.baseRevision = nextRev
    s.baseline = nextDraft
    s.savedSignature = nextSig

    const current = opts.draft
    const currentRev = current ? readRevision(current) : ''
    const matchesRev = !nextRev || currentRev === nextRev
    if (sameResource && !acknowledgedOwnSave && !matchesRev) s.externalBarrier = true
    else if (matchesRev) s.externalBarrier = false

    const hasNewer = Boolean(current && current.id === nextId && opts.signature(buildPayload(current)) !== nextSig)
    s.observedEditKey = current ? `${currentScope}\u0000${current.id}\u0000${currentRev}\u0000${opts.signature(buildPayload(current))}` : ''
    s.observedRevision = currentRev

    if (!sameResource) reset(currentScope)
    if (!opts.active) { cancel(); s.observedEditKey = ''; s.observedRevision = ''; return }
    if (opts.valid === false) { cancel(); block(); s.observedEditKey = ''; s.observedRevision = ''; return }
    if (!hasNewer || !current) { cancel(); return }
    if (sameResource && !acknowledgedOwnSave && !matchesRev) return
    if (!sameResource || !hadWork) { edit(makeRequest(current, 'auto')); return }
    if (!acknowledgedOwnSave) reload(makeRequest(current, 'auto'))
  }, [block, cancel, edit, hasWork, makeRequest, reload, reset])

  useEffect(() => {
    if (baseline !== undefined) resetBaseline(baseline)
  }, [baseline, resetBaseline])

  const resultOrThrow = useCallback(async (promise: Promise<Result | null>): Promise<Saved | null> => {
    const result = await promise
    const snap = getSnapshot()
    if (snap.status === 'error') throw snap.error
    return result?.saved ?? null
  }, [getSnapshot])

  const isBaselineAcknowledged = useCallback((nextDraft: Draft | null) => {
    if (!nextDraft) return false
    const s = stateRef.current
    const nextRev = readRevision(nextDraft)
    return s.scopeKey === (optsRef.current.scopeKey ?? '')
      && s.resourceId === nextDraft.id
      && Boolean(nextRev)
      && nextRev === s.baseRevision
      && optsRef.current.signature(nextDraft) === s.savedSignature
  }, [])

  const saveNow = useCallback((mode: AutoSaveMode) => {
    const opts = optsRef.current
    const s = stateRef.current
    const snapshot = opts.draft
    if (!snapshot) return Promise.resolve(null)
    if (opts.valid === false) {
      const error = new AutoSaveBlockedError()
      block(error)
      return Promise.reject(error)
    }
    const snapRev = readRevision(snapshot)
    if (s.externalBarrier && s.resourceId === snapshot.id && snapRev && s.baseRevision && snapRev !== s.baseRevision) {
      return hasWork() ? resultOrThrow(flush()) : Promise.reject(new AutoSaveBlockedError('external-rebase-pending'))
    }
    if (s.resourceId === snapshot.id && opts.signature(buildPayload(snapshot)) === s.savedSignature) {
      cancel()
      return Promise.resolve(null)
    }
    unblock()
    edit(makeRequest(snapshot, mode))
    return resultOrThrow(flush())
  }, [block, cancel, edit, flush, hasWork, makeRequest, resultOrThrow, unblock])

  const flushPending = useCallback(() => {
    const opts = optsRef.current
    const s = stateRef.current
    const dirty = Boolean(opts.draft && opts.draft.id === s.resourceId && opts.signature(buildPayload(opts.draft)) !== s.savedSignature)
    if (opts.valid === false && dirty) {
      const error = new AutoSaveBlockedError()
      block(error)
      const promise = Promise.reject(error) as Promise<Saved | null>
      promise.catch(cause => optsRef.current.onFlushError?.(cause))
      return promise
    }
    if (!hasWork()) return null
    const promise = resultOrThrow(flush())
    promise.catch(error => optsRef.current.onFlushError?.(error))
    return promise
  }, [block, flush, hasWork, resultOrThrow])

  useEffect(() => {
    const s = stateRef.current
    if (!active || !draft) { s.observedEditKey = ''; s.observedRevision = ''; cancel(); return }
    if (!valid) { block(); return }
    unblock()
    const sig = optsRef.current.signature(buildPayload(draft))
    const rev = readRevision(draft)
    const revChanged = s.observedRevision !== rev
    const editKey = `${scopeKey}\u0000${draft.id}\u0000${rev}\u0000${sig}`
    if (s.resourceId === draft.id && sig === s.savedSignature) {
      s.observedEditKey = editKey
      s.observedRevision = rev
      cancel()
      return
    }
    if (s.observedEditKey === editKey) return
    s.observedEditKey = editKey
    s.observedRevision = rev
    if (s.resourceId === draft.id && rev && s.baseRevision && rev !== s.baseRevision) return
    s.externalBarrier = false
    const req = makeRequest(draft, 'auto')
    if (hasWork() && s.resourceId === draft.id && rev && revChanged) reload(req)
    else edit(req)
  }, [active, block, cancel, draft, edit, hasWork, makeRequest, reload, scopeKey, unblock, valid])

  const error = queue.error instanceof Error
    ? queue.error.message
    : queue.error === null ? null : String(queue.error)

  return {
    cancelPending: cancel,
    flushPending,
    isBaselineAcknowledged,
    resetBaseline,
    saveNow,
    status: queue.status,
    error,
    retry: () => saveNow('manual'),
  }
}

function defaultRevision(value: { revision?: string; updated_at?: string }): string | undefined {
  return value.revision || value.updated_at
}

function normalizeDelayMs(value: number): number {
  if (!Number.isFinite(value) || value < 0) throw new Error('Autosave delay must be a non-negative finite number')
  return Math.floor(value)
}
