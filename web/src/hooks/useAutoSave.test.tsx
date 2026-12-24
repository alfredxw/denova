import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { APIError } from '@/lib/api-client'
import * as conflictAPI from '@/lib/api-client/autosave-conflicts'
import { AUTOSAVE_CONFLICT_PRESERVED_EVENT } from '@/lib/three-way-rebase'
import { AutoSaveBlockedError, createAutoSaveQueue, flushRegisteredDirtyDrafts, prepareDesktopQuit, prepareProjectDraftsForRestore, registerDirtyDraftGuard, useAutoSave } from './useAutoSave'
import { installDesktopQuitHandshake, type DesktopBridge } from '@/lib/desktop'

function deferred<T = void>() {
  let resolve!: (v: T) => void
  const promise = new Promise<T>((r) => { resolve = r })
  return { promise, resolve }
}

describe('createAutoSaveQueue & dirty draft guards', () => {
  afterEach(() => vi.useRealTimers())

  it('debounces, coalesces, serializes writes, preserves reload deadlines, blocks flush, and isolates resets', async () => {
    vi.useFakeTimers()
    const first = deferred(), second = deferred()
    const save = vi.fn().mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise)
    const queue = createAutoSaveQueue<string>({ delayMs: 100, save })
    queue.reset('doc:1'); queue.edit('v1')
    await vi.advanceTimersByTimeAsync(60); queue.edit('v2')
    await vi.advanceTimersByTimeAsync(99); expect(save).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1)
    expect(save).toHaveBeenCalledWith({ scopeKey: 'doc:1', value: 'v2' })
    expect(queue.getSnapshot().status).toBe('saving')

    queue.edit('v3'); queue.edit('v4')
    await vi.advanceTimersByTimeAsync(100); expect(save).toHaveBeenCalledTimes(1)
    first.resolve(); await vi.waitFor(() => expect(save).toHaveBeenCalledTimes(2))
    expect(save).toHaveBeenLastCalledWith({ scopeKey: 'doc:1', value: 'v4' })
    second.resolve(); await vi.waitFor(() => expect(queue.getSnapshot().status).toBe('saved'))

    const save2 = vi.fn().mockResolvedValue(undefined)
    const q2 = createAutoSaveQueue<string>({ delayMs: 100, save: save2 })
    q2.reset('doc:1'); q2.edit('local-r1')
    await vi.advanceTimersByTimeAsync(75); expect(q2.reload('rebased-r2')).toBe(true)
    await vi.advanceTimersByTimeAsync(24); expect(save2).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1); expect(save2).toHaveBeenCalledWith({ scopeKey: 'doc:1', value: 'rebased-r2' })
    q2.block('invalid'); await expect(q2.flush()).rejects.toBeInstanceOf(AutoSaveBlockedError)
    q2.unblock(); expect(q2.getSnapshot().status).toBe('saved')

    vi.useRealTimers()
    const inflight = deferred(), onSaved = vi.fn()
    const q3 = createAutoSaveQueue<string>({ delayMs: 0, save: () => inflight.promise, onSaved })
    q3.reset('doc:old'); q3.edit('old'); const fl = q3.flush()
    q3.reset('doc:new'); expect(q3.hasWork()).toBe(true)
    inflight.resolve(); await fl; await vi.waitFor(() => expect(q3.hasWork()).toBe(false))
    expect(onSaved).not.toHaveBeenCalled()

    const flushA = vi.fn().mockResolvedValue(true), flushB = vi.fn().mockResolvedValue(true)
    const offA = registerDirtyDraftGuard({ workspace: 'ws1', fileName: 'a.md', hasUnsavedChanges: () => true, flush: flushA })
    const offB = registerDirtyDraftGuard({ workspace: 'ws2', fileName: 'b.md', hasUnsavedChanges: () => false, flush: flushB })
    expect(await flushRegisteredDirtyDrafts((g) => g.workspace === 'ws1')).toBe(true)
    expect(flushA).toHaveBeenCalledTimes(1); expect(flushB).not.toHaveBeenCalled()
    offA(); offB()
    expect(await flushRegisteredDirtyDrafts()).toBe(true); expect(flushA).toHaveBeenCalledTimes(1)
  })

  it('classifies auto, manual, conflict, and failed drafts during prepareDesktopQuit and installs desktop handshake', async () => {
    expect(await prepareDesktopQuit('auto')).toEqual({ status: 'clean', dirtyCount: 0, flushedCount: 0, items: [] })

    let autoDirty = true
    let manualDirty = true
    const flushAuto = vi.fn(async () => { autoDirty = false; return true })
    const flushManual = vi.fn(async () => { manualDirty = false; return true })
    const offAuto = registerDirtyDraftGuard({
      workspace: 'proj-1', fileName: 'chapters/auto.md',
      hasUnsavedChanges: () => autoDirty,
      quitState: () => (autoDirty ? 'auto' : 'clean'),
      flush: flushAuto,
    })
    const offManual = registerDirtyDraftGuard({
      workspace: 'proj-1', fileName: 'chapters/manual.md',
      hasUnsavedChanges: () => manualDirty,
      quitState: () => (manualDirty ? 'manual' : 'clean'),
      flush: flushManual,
    })

    // Auto pass flushes auto-saved drafts while reporting remaining manual-save drafts.
    expect(await prepareDesktopQuit('auto')).toEqual({
      status: 'unsaved_manual', dirtyCount: 1, flushedCount: 1, items: ['chapters/manual.md'],
    })
    expect(flushAuto).toHaveBeenCalledTimes(1)
    expect(flushManual).not.toHaveBeenCalled()

    // Force pass (user chose "Save and quit") flushes manual-save drafts too.
    expect(await prepareDesktopQuit('force')).toEqual({
      status: 'flushed', dirtyCount: 0, flushedCount: 1, items: [],
    })
    expect(flushManual).toHaveBeenCalledTimes(1)
    offAuto(); offManual()

    // Conflict takes priority over failed and manual guards.
    const offConflict = registerDirtyDraftGuard({
      workspace: 'proj-1', fileName: 'chapters/conflict.md',
      hasUnsavedChanges: () => true,
      quitState: () => 'conflict',
      flush: vi.fn().mockResolvedValue(false),
    })
    const offFailed = registerDirtyDraftGuard({
      workspace: 'proj-1', fileName: 'setting/lore/items.json',
      hasUnsavedChanges: () => true,
      flush: vi.fn().mockResolvedValue(false),
    })
    expect(await prepareDesktopQuit('auto')).toEqual({
      status: 'conflict', dirtyCount: 2, flushedCount: 0, items: ['chapters/conflict.md'],
    })
    offConflict()
    expect(await prepareDesktopQuit('auto')).toEqual({
      status: 'failed', dirtyCount: 1, flushedCount: 0, items: ['setting/lore/items.json'],
    })
    offFailed()

    // Desktop handshake installs window.__denovaPrepareQuit only when denovaDesktop bridge exists.
    delete window.__denovaPrepareQuit
    delete window.denovaDesktop
    installDesktopQuitHandshake()
    expect(window.__denovaPrepareQuit).toBeUndefined()

    window.denovaDesktop = { platform: 'darwin', backendOrigin: 'http://127.0.0.1:0' } as DesktopBridge
    try {
      installDesktopQuitHandshake()
      expect(typeof window.__denovaPrepareQuit).toBe('function')
      expect(await window.__denovaPrepareQuit!('auto')).toEqual({ status: 'clean', dirtyCount: 0, flushedCount: 0, items: [] })
    } finally {
      delete window.__denovaPrepareQuit
      delete window.denovaDesktop
    }
  })

  it('scopes, flushes, and discards project workspace drafts during prepareProjectDraftsForRestore', async () => {
    let autoDirty = true, manualDirty = true, conflictDirty = true, otherDirty = true
    const flushAuto = vi.fn(async () => { autoDirty = false; return true })
    const flushManual = vi.fn(async () => { manualDirty = false; return true })
    const flushOther = vi.fn(async () => { otherDirty = false; return true })
    const flushSettings = vi.fn(async () => true)
    const discardManual = vi.fn(() => { manualDirty = false })
    const discardConflict = vi.fn(() => { conflictDirty = false })

    const offs = [
      registerDirtyDraftGuard({ workspace: 'proj-1', fileName: 'chapters/auto.md', hasUnsavedChanges: () => autoDirty, quitState: () => (autoDirty ? 'auto' : 'clean'), flush: flushAuto }),
      registerDirtyDraftGuard({ workspace: 'proj-1', fileName: 'chapters/manual.md', hasUnsavedChanges: () => manualDirty, quitState: () => (manualDirty ? 'manual' : 'clean'), flush: flushManual, discard: discardManual }),
      registerDirtyDraftGuard({ workspace: 'proj-1', fileName: 'chapters/conflict.md', hasUnsavedChanges: () => conflictDirty, quitState: () => (conflictDirty ? 'conflict' : 'clean'), flush: vi.fn().mockResolvedValue(false), discard: discardConflict }),
      registerDirtyDraftGuard({ workspace: 'proj-1', fileName: 'settings:project', hasUnsavedChanges: () => true, quitState: () => 'auto', flush: flushSettings }),
      registerDirtyDraftGuard({ workspace: 'proj-2', fileName: 'chapters/other.md', hasUnsavedChanges: () => otherDirty, quitState: () => (otherDirty ? 'auto' : 'clean'), flush: flushOther }),
    ]
    try {
      // Selective path restore only inspects the requested path.
      expect(await prepareProjectDraftsForRestore('proj-1', ['chapters/auto.md'], 'auto')).toEqual({
        status: 'flushed', dirtyCount: 0, flushedCount: 1, items: [],
      })
      expect(flushAuto).toHaveBeenCalledTimes(1)
      expect(flushManual).not.toHaveBeenCalled()
      expect(flushOther).not.toHaveBeenCalled()
      expect(flushSettings).not.toHaveBeenCalled()

      // Full-project restore reports remaining conflict + manual guards without touching other projects or settings.
      expect(await prepareProjectDraftsForRestore('proj-1', undefined, 'auto')).toEqual({
        status: 'conflict', dirtyCount: 2, flushedCount: 0, items: ['chapters/conflict.md'],
      })

      // Discard clears dirty & conflict guards synchronously so hidden editors will not rebase over restored files.
      expect(await prepareProjectDraftsForRestore('proj-1', undefined, 'discard')).toEqual({
        status: 'flushed', dirtyCount: 0, flushedCount: 2, items: [],
      })
      expect(discardManual).toHaveBeenCalledTimes(1)
      expect(discardConflict).toHaveBeenCalledTimes(1)
      expect(otherDirty).toBe(true)

      // Force flushes manual drafts when user chooses Save & Restore.
      manualDirty = true
      expect(await prepareProjectDraftsForRestore('proj-1', ['chapters/manual.md'], 'force')).toEqual({
        status: 'flushed', dirtyCount: 0, flushedCount: 1, items: [],
      })
      expect(flushManual).toHaveBeenCalledTimes(1)
    } finally {
      for (const off of offs) off()
    }
  })
})

describe('useAutoSave with built-in seamless 3-way rebase', () => {
  afterEach(() => { vi.restoreAllMocks(); vi.useRealTimers() })

  it('seamlessly rebases non-overlapping text edits on 409 and archives overlapping JSON conflicts', async () => {
    const conflict = new APIError('Revision mismatch', { status: 409, code: 'revision_conflict' })
    type Doc = { id: string; content: string; updated_at: string }
    const base: Doc = { id: 'ch1.md', content: 'line 1\nline 2\nline 3', updated_at: 'r1' }
    const edited: Doc = { id: 'ch1.md', content: 'line 1\nline 2\nline 3 local', updated_at: 'r1' }
    const external: Doc = { id: 'ch1.md', content: 'line 1 external\nline 2\nline 3', updated_at: 'r2' }

    const preserveSpy = vi.spyOn(conflictAPI, 'preserveAutosaveConflict')
    const saveText = vi.fn().mockRejectedValueOnce(conflict).mockImplementationOnce(async (_id: string, p: Doc, rev?: string) => ({ ...p, updated_at: `${rev}-saved` }))
    const onSaved = vi.fn()
    const textHook = renderHook(({ draft }) => useAutoSave<Doc>({
      draft, baseline: base, active: true, scopeKey: 'proj-1', delayMs: 50, signature: (d) => d.content ?? '', save: saveText,
      rebase: { kind: 'text', resource: 'project_file', scope: 'proj-1', loadLatest: async () => ({ value: external, revision: external.updated_at }) }, onSaved,
    }), { initialProps: { draft: base } })
    textHook.rerender({ draft: edited })
    const savedDoc = await act(() => textHook.result.current.saveNow('manual'))
    expect(savedDoc?.content).toBe('line 1 external\nline 2\nline 3 local')
    expect(saveText).toHaveBeenCalledTimes(2); expect(preserveSpy).not.toHaveBeenCalled(); expect(onSaved).toHaveBeenCalledTimes(1)

    type Preset = { id: string; revision: string; name: string; notes: string }
    const pBase: Preset = { id: 'p1', revision: 'r1', name: 'Original', notes: 'Base notes' }
    const pEdited: Preset = { id: 'p1', revision: 'r1', name: 'Local Name', notes: 'Base notes' }
    const pExt: Preset = { id: 'p1', revision: 'r2', name: 'External Name', notes: 'External notes' }
    preserveSpy.mockResolvedValue({ id: 'rec-1', path: '.denova/conflicts/rec-1.json', storage: 'server' })
    const events: CustomEvent[] = []
    const onEvent = (e: Event) => events.push(e as CustomEvent)
    window.addEventListener(AUTOSAVE_CONFLICT_PRESERVED_EVENT, onEvent)
    try {
      const saveJson = vi.fn().mockRejectedValueOnce(conflict).mockImplementationOnce(async (_id: string, p: Preset) => ({ ...p, revision: 'r3' }))
      const jsonHook = renderHook(({ draft }) => useAutoSave<Preset>({
        draft, baseline: pBase, active: true, scopeKey: 'presets', delayMs: 50, signature: (d) => JSON.stringify({ name: d.name, notes: d.notes }), save: saveJson,
        rebase: { kind: 'json', resource: 'interactive_teller', scope: 'presets', loadLatest: async () => ({ value: pExt, revision: pExt.revision }) },
      }), { initialProps: { draft: pBase } })
      jsonHook.rerender({ draft: pEdited })
      const savedPreset = await act(() => jsonHook.result.current.saveNow('manual'))
      expect(savedPreset).toMatchObject({ name: 'Local Name', notes: 'External notes', revision: 'r3' })
      expect(preserveSpy).toHaveBeenCalledTimes(1)
      expect(events[0]?.detail).toMatchObject({ id: 'rec-1', resource: 'interactive_teller', resourceID: 'p1' })
    } finally {
      window.removeEventListener(AUTOSAVE_CONFLICT_PRESERVED_EVENT, onEvent)
    }
  })
})
