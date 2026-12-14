/**
 * Coordinates browser lifecycle protection (beforeunload / visibilitychange /
 * pagehide) and explicit cross-tab flushes across mounted document editors.
 */
export interface DirtyDraftGuard {
  workspace: string
  fileName: string
  hasUnsavedChanges: () => boolean
  flush: () => Promise<boolean>
  flushOnHide?: () => Promise<boolean>
}

const guards = new Set<DirtyDraftGuard>()
let listenersInstalled = false

function handleBeforeUnload(event: BeforeUnloadEvent) {
  for (const guard of guards) {
    if (!guard.hasUnsavedChanges()) continue
    event.preventDefault()
    event.returnValue = ''
    return
  }
}

function flushDirtyGuardsOnHide() {
  for (const guard of guards) {
    if (!guard.hasUnsavedChanges()) continue
    const run = guard.flushOnHide ?? guard.flush
    void Promise.resolve(run()).catch((error) => {
      console.warn('[autosave/dirty-draft-guard.ts] background hide flush failed', {
        workspace: guard.workspace,
        fileName: guard.fileName,
        error,
      })
    })
  }
}

function handleVisibilityChange() {
  if (typeof document !== 'undefined' && document.visibilityState === 'hidden') {
    flushDirtyGuardsOnHide()
  }
}

function handlePageHide() {
  flushDirtyGuardsOnHide()
}

function ensureGlobalListeners() {
  if (listenersInstalled || typeof window === 'undefined' || typeof document === 'undefined') return
  listenersInstalled = true
  window.addEventListener('beforeunload', handleBeforeUnload)
  document.addEventListener('visibilitychange', handleVisibilityChange)
  window.addEventListener('pagehide', handlePageHide)
}

function removeGlobalListenersIfUnused() {
  if (!listenersInstalled || guards.size > 0 || typeof window === 'undefined' || typeof document === 'undefined') return
  listenersInstalled = false
  window.removeEventListener('beforeunload', handleBeforeUnload)
  document.removeEventListener('visibilitychange', handleVisibilityChange)
  window.removeEventListener('pagehide', handlePageHide)
}

export function registerDirtyDraftGuard(guard: DirtyDraftGuard): () => void {
  guards.add(guard)
  ensureGlobalListeners()
  return () => {
    guards.delete(guard)
    removeGlobalListenersIfUnused()
  }
}

export async function flushRegisteredDirtyDrafts(
  predicate?: (guard: DirtyDraftGuard) => boolean,
): Promise<boolean> {
  const targets = [...guards].filter(guard => (!predicate || predicate(guard)) && guard.hasUnsavedChanges())
  if (targets.length === 0) return true
  const results = await Promise.all(targets.map(async (guard) => {
    try {
      return await guard.flush()
    } catch (error) {
      console.error('[autosave/dirty-draft-guard.ts] explicit dirty draft flush failed', {
        workspace: guard.workspace,
        fileName: guard.fileName,
        error,
      })
      return false
    }
  }))
  return results.every(Boolean)
}
