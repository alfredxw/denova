import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { APIError } from '@/lib/api-client'
import * as conflictAPI from '@/lib/api-client/autosave-conflicts'
import { AUTOSAVE_CONFLICT_PRESERVED_EVENT } from '@/lib/three-way-rebase'
import {
  AutoSaveBlockedError,
  createAutoSaveQueue,
  flushRegisteredDirtyDrafts,
  registerDirtyDraftGuard,
  useAutoSave,
} from './useAutoSave'

function deferred<T = void>() {
  let resolve!: (value: T) => void
  let reject!: (error: unknown) => void
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

describe('createAutoSaveQueue', () => {
  afterEach(() => { vi.useRealTimers() })

  it('debounces edits, coalesces bursts, and serializes writes', async () => {
    vi.useFakeTimers()
    const first = deferred()
    const second = deferred()
    const save = vi.fn().mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise)
    const queue = createAutoSaveQueue<string>({ delayMs: 100, save })

    queue.reset('doc:1')
    queue.edit('v1')
    await vi.advanceTimersByTimeAsync(60)
    queue.edit('v2')
    await vi.advanceTimersByTimeAsync(99)
    expect(save).not.toHaveBeenCalled()

    await vi.advanceTimersByTimeAsync(1)
    expect(save).toHaveBeenCalledTimes(1)
    expect(save).toHaveBeenCalledWith({ scopeKey: 'doc:1', value: 'v2' })
    expect(queue.getSnapshot().status).toBe('saving')

    queue.edit('v3')
    queue.edit('v4')
    await vi.advanceTimersByTimeAsync(100)
    expect(save).toHaveBeenCalledTimes(1)

    first.resolve()
    await vi.waitFor(() => expect(save).toHaveBeenCalledTimes(2))
    expect(save).toHaveBeenLastCalledWith({ scopeKey: 'doc:1', value: 'v4' })

    second.resolve()
    await vi.waitFor(() => expect(queue.getSnapshot().status).toBe('saved'))
  })

  it('preserves pending delay on reload and rejects flush while blocked', async () => {
    vi.useFakeTimers()
    const save = vi.fn().mockResolvedValue(undefined)
    const queue = createAutoSaveQueue<string>({ delayMs: 100, save })
    queue.reset('doc:1')
    queue.edit('local-r1')
    await vi.advanceTimersByTimeAsync(75)
    expect(queue.reload('rebased-r2')).toBe(true)
    await vi.advanceTimersByTimeAsync(24)
    expect(save).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1)
    expect(save).toHaveBeenCalledWith({ scopeKey: 'doc:1', value: 'rebased-r2' })

    queue.block('invalid')
    await expect(queue.flush()).rejects.toBeInstanceOf(AutoSaveBlockedError)
    queue.unblock()
    expect(queue.getSnapshot().status).toBe('saved')
  })

  it('isolates in-flight completions after scope reset', async () => {
    const first = deferred()
    const onSaved = vi.fn()
    const queue = createAutoSaveQueue<string>({ delayMs: 0, save: () => first.promise, onSaved })
    queue.reset('doc:old')
    queue.edit('old-draft')
    const flushOld = queue.flush()
    queue.reset('doc:new')
    expect(queue.hasWork()).toBe(true)
    first.resolve()
    await flushOld
    await vi.waitFor(() => expect(queue.hasWork()).toBe(false))
    expect(onSaved).not.toHaveBeenCalled()
  })
})

describe('useAutoSave with built-in seamless 3-way rebase', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    vi.useRealTimers()
  })

  it('seamlessly rebases non-overlapping text edits on HTTP 409 revision conflict without interruption', async () => {
    const conflict = new APIError('Revision mismatch', { status: 409, code: 'revision_conflict' })
    type Doc = { id: string; content: string; updated_at: string }
    const base: Doc = { id: 'ch1.md', content: 'line 1\nline 2\nline 3', updated_at: 'r1' }
    const edited: Doc = { id: 'ch1.md', content: 'line 1\nline 2\nline 3 local', updated_at: 'r1' }
    const external: Doc = { id: 'ch1.md', content: 'line 1 external\nline 2\nline 3', updated_at: 'r2' }

    const preserveSpy = vi.spyOn(conflictAPI, 'preserveAutosaveConflict')
    const save = vi.fn()
      .mockRejectedValueOnce(conflict)
      .mockImplementationOnce(async (_id: string, payload: Doc, rev?: string) => ({ ...payload, updated_at: `${rev}-saved` }))
    const onSaved = vi.fn()

    const { result, rerender } = renderHook(
      ({ draft }) => useAutoSave<Doc>({
        draft,
        baseline: base,
        active: true,
        scopeKey: 'proj-1',
        delayMs: 50,
        signature: (d) => d.content ?? '',
        save,
        rebase: {
          kind: 'text',
          resource: 'project_file',
          scope: 'proj-1',
          loadLatest: async () => ({ value: external, revision: external.updated_at }),
        },
        onSaved,
      }),
      { initialProps: { draft: base } },
    )

    rerender({ draft: edited })
    const saved = await act(() => result.current.saveNow('manual'))

    expect(save).toHaveBeenCalledTimes(2)
    expect(save).toHaveBeenNthCalledWith(1, 'ch1.md', edited, 'r1')
    expect(save).toHaveBeenNthCalledWith(
      2,
      'ch1.md',
      expect.objectContaining({ content: 'line 1 external\nline 2\nline 3 local' }),
      'r2',
    )
    expect(saved?.content).toBe('line 1 external\nline 2\nline 3 local')
    expect(preserveSpy).not.toHaveBeenCalled()
    expect(onSaved).toHaveBeenCalledTimes(1)
  })

  it('rebases JSON resources on 409 and durably archives true overlapping edits', async () => {
    const conflict = new APIError('Revision mismatch', { status: 409, code: 'revision_conflict' })
    type Preset = { id: string; revision: string; name: string; notes: string }
    const base: Preset = { id: 'p1', revision: 'r1', name: 'Original', notes: 'Base notes' }
    const edited: Preset = { id: 'p1', revision: 'r1', name: 'Local Name', notes: 'Base notes' }
    const external: Preset = { id: 'p1', revision: 'r2', name: 'External Name', notes: 'External notes' }

    const preserveSpy = vi.spyOn(conflictAPI, 'preserveAutosaveConflict').mockResolvedValue({
      id: 'rec-1', path: '.denova/conflicts/rec-1.json', storage: 'server',
    })
    const events: CustomEvent[] = []
    const listener = (e: Event) => events.push(e as CustomEvent)
    window.addEventListener(AUTOSAVE_CONFLICT_PRESERVED_EVENT, listener)

    const save = vi.fn()
      .mockRejectedValueOnce(conflict)
      .mockImplementationOnce(async (_id: string, payload: Preset) => ({ ...payload, revision: 'r3' }))

    const { result, rerender } = renderHook(
      ({ draft }) => useAutoSave<Preset>({
        draft,
        baseline: base,
        active: true,
        scopeKey: 'presets',
        delayMs: 50,
        signature: (d) => JSON.stringify({ name: d.name, notes: d.notes }),
        save,
        rebase: {
          kind: 'json',
          resource: 'interactive_teller',
          scope: 'presets',
          loadLatest: async () => ({ value: external, revision: external.revision }),
        },
      }),
      { initialProps: { draft: base } },
    )

    rerender({ draft: edited })
    const saved = await act(() => result.current.saveNow('manual'))

    // Non-overlapping field (`notes`) comes from external; overlapping field (`name`) prefers local + archives conflict.
    expect(saved).toMatchObject({ name: 'Local Name', notes: 'External notes', revision: 'r3' })
    expect(preserveSpy).toHaveBeenCalledTimes(1)
    expect(events).toHaveLength(1)
    expect(events[0]?.detail).toMatchObject({ id: 'rec-1', resource: 'interactive_teller', resourceID: 'p1' })

    window.removeEventListener(AUTOSAVE_CONFLICT_PRESERVED_EVENT, listener)
  })
})

describe('dirty draft guard', () => {
  it('flushes matching dirty guards and unregisters cleanly', async () => {
    const flushA = vi.fn().mockResolvedValue(true)
    const flushB = vi.fn().mockResolvedValue(true)
    const offA = registerDirtyDraftGuard({ workspace: 'ws1', fileName: 'a.md', hasUnsavedChanges: () => true, flush: flushA })
    const offB = registerDirtyDraftGuard({ workspace: 'ws2', fileName: 'b.md', hasUnsavedChanges: () => false, flush: flushB })

    expect(await flushRegisteredDirtyDrafts(g => g.workspace === 'ws1')).toBe(true)
    expect(flushA).toHaveBeenCalledTimes(1)
    expect(flushB).not.toHaveBeenCalled()

    offA()
    offB()
    expect(await flushRegisteredDirtyDrafts()).toBe(true)
    expect(flushA).toHaveBeenCalledTimes(1)
  })
})
