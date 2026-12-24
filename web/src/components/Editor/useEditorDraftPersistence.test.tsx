import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { APIError } from '@/lib/api-client'
import * as conflictAPI from '@/lib/api-client/autosave-conflicts'
import { prepareDesktopQuit, prepareProjectDraftsForRestore, WorkspaceFileRevisionConflictError } from '@/hooks/useAutoSave'
import { useEditorDraftPersistence, type EditorDraftAdapter } from './useEditorDraftPersistence'

function deferred<T = void>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function createFakeEditor(initial: string) {
  let text = initial
  const listeners = new Set<() => void>()
  const adapter: EditorDraftAdapter = {
    isAvailable: () => true,
    readText: () => text,
    subscribe: (onUpdate) => {
      listeners.add(onUpdate)
      return () => listeners.delete(onUpdate)
    },
  }
  return {
    adapter,
    getText: () => text,
    type(next: string) {
      text = next
      listeners.forEach((fn) => fn())
    },
    applyExternal: vi.fn((_fileName: string | null, next: string) => {
      text = next
    }),
  }
}

describe('useEditorDraftPersistence conflict state machine', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    vi.useRealTimers()
  })

  it('keeps the conflict banner frozen across subsequent non-overlapping external edits and loads the latest revision', async () => {
    vi.useFakeTimers()
    const preserveSpy = vi.spyOn(conflictAPI, 'preserveAutosaveConflict').mockResolvedValue({
      id: 'rec-r2',
      path: '.denova/conflicts/rec-r2.json',
      storage: 'server',
    })
    const base = 'Line 1 base\nLine 2\nLine 3\nLine 4\nLine 5 base\n'
    const local = 'Line 1 user\nLine 2\nLine 3\nLine 4\nLine 5 base\n'
    const ai1 = 'Line 1 ai\nLine 2\nLine 3\nLine 4\nLine 5 base\n'
    const ai2 = 'Line 1 ai\nLine 2\nLine 3\nLine 4\nLine 5 ai-second\n'
    const ai3 = 'Line 1 ai\nLine 2\nLine 3\nLine 4\nLine 5 ai-third\n'

    const editor = createFakeEditor(base)
    const onSave = vi.fn().mockResolvedValue({ revision: 'saved' })
    const hook = renderHook(
      ({ content, revision }) => useEditorDraftPersistence({
        workspace: 'proj-1',
        fileName: 'chapters/ch1.md',
        content,
        revision,
        editor: editor.adapter,
        onSave,
        autoSaveEnabled: true,
        autoSaveDelayMs: 1500,
        applyExternalContent: editor.applyExternal,
      }),
      { initialProps: { content: base, revision: 'r1' } },
    )

    act(() => { editor.type(local) })

    // AI edit #1 overlaps Line 1 -> conflict banner opens and autosave pauses.
    hook.rerender({ content: ai1, revision: 'r2' })
    await act(async () => { await Promise.resolve() })
    expect(hook.result.current.externalConflict).toMatchObject({
      baseRevision: 'r1',
      externalRevision: 'r2',
      externalContent: ai1,
      recoveryID: 'rec-r2',
    })
    expect(preserveSpy).toHaveBeenCalledTimes(1)

    // AI edit #2 and #3 touch non-overlapping Line 5 -> conflict must NOT auto-clear or re-arm autosave.
    hook.rerender({ content: ai2, revision: 'r3' })
    hook.rerender({ content: ai3, revision: 'r4' })
    await act(async () => { await vi.advanceTimersByTimeAsync(5000) })

    expect(onSave).not.toHaveBeenCalled()
    expect(hook.result.current.externalConflict).toMatchObject({
      baseRevision: 'r1',
      baseContent: base,
      externalRevision: 'r4',
      externalContent: ai3,
    })
    // No toast/archive spam on intermediate R3/R4 updates while conflict stays unresolved.
    expect(preserveSpy).toHaveBeenCalledTimes(1)

    // Manual Cmd+S and flush must not silently overwrite disk while conflict is open.
    await act(async () => {
      await hook.result.current.handleSave()
      expect(await hook.result.current.flushCurrentDraft()).toBe(false)
    })
    expect(onSave).not.toHaveBeenCalled()

    // Loading workspace version snaps to the latest disk revision (R4), not stale R2.
    act(() => { hook.result.current.loadExternalVersion() })
    expect(hook.result.current.externalConflict).toBeNull()
    expect(editor.getText()).toBe(ai3)
    expect(hook.result.current.dirty).toBe(false)
  })

  it('prevents an in-flight 409 save from clearing a conflict already opened by SSE and overwriting disk', async () => {
    vi.useFakeTimers()
    const archive = deferred<conflictAPI.PreservedAutosaveConflict>()
    const preserveSpy = vi.spyOn(conflictAPI, 'preserveAutosaveConflict').mockReturnValue(archive.promise)

    const base = 'Paragraph 1\nParagraph 2\n'
    const local = 'Paragraph 1 local\nParagraph 2\n'
    const ai = 'Paragraph 1 ai\nParagraph 2\n'

    const inFlightSave = deferred<boolean | { revision?: string }>()
    const onSave = vi.fn().mockImplementationOnce(() => inFlightSave.promise).mockResolvedValue({ revision: 'r3' })
    const editor = createFakeEditor(base)

    const hook = renderHook(
      ({ content, revision }) => useEditorDraftPersistence({
        workspace: 'proj-1',
        fileName: 'chapters/ch1.md',
        content,
        revision,
        editor: editor.adapter,
        onSave,
        autoSaveEnabled: true,
        autoSaveDelayMs: 100,
        applyExternalContent: editor.applyExternal,
      }),
      { initialProps: { content: base, revision: 'r1' } },
    )

    // User edits and autosave fires PUT(baseRevision='r1').
    act(() => { editor.type(local) })
    await act(async () => { await vi.advanceTimersByTimeAsync(100) })
    expect(onSave).toHaveBeenCalledTimes(1)
    expect(onSave).toHaveBeenCalledWith('chapters/ch1.md', local, 'r1')

    // While PUT+GET is still in flight, filewatch SSE delivers R2 and opens conflict banner.
    hook.rerender({ content: ai, revision: 'r2' })
    expect(hook.result.current.externalConflict).toMatchObject({
      baseRevision: 'r1',
      externalRevision: 'r2',
      externalContent: ai,
    })
    expect(preserveSpy).toHaveBeenCalledTimes(1)

    // Now the in-flight save finishes its 409+GET with the same R2.
    await act(async () => {
      inFlightSave.reject(new WorkspaceFileRevisionConflictError(
        new APIError('conflict', { status: 409, code: 'revision_conflict' }),
        { workspace: 'proj-1', content: ai, revision: 'r2' },
      ))
      await Promise.resolve()
    })

    // Must NOT clear the conflict banner, must NOT drop archive recovery, and must NOT retry PUT(r2).
    expect(onSave).toHaveBeenCalledTimes(1)
    expect(hook.result.current.externalConflict).toMatchObject({
      baseRevision: 'r1',
      externalRevision: 'r2',
    })

    await act(async () => {
      archive.resolve({ id: 'rec-race', path: '.denova/conflicts/rec-race.json', storage: 'server' })
      await archive.promise
      await vi.advanceTimersByTimeAsync(5000)
    })
    expect(onSave).toHaveBeenCalledTimes(1)
    expect(hook.result.current.externalConflict?.recoveryID).toBe('rec-race')
  })

  it('ignores out-of-order stale 409 revisions after a newer revision already arrived', async () => {
    vi.spyOn(conflictAPI, 'preserveAutosaveConflict').mockResolvedValue({
      id: 'rec-1',
      path: '.denova/conflicts/rec-1.json',
      storage: 'server',
    })
    const base = 'Line 1\nLine 2\n'
    const local = 'Line 1 local\nLine 2\n'
    const r2 = 'Line 1 ai2\nLine 2\n'
    const r3 = 'Line 1 ai2\nLine 2 ai3\n'

    const inFlight = deferred<boolean | { revision?: string }>()
    const onSave = vi.fn().mockImplementationOnce(() => inFlight.promise)
    const editor = createFakeEditor(base)

    const hook = renderHook(
      ({ content, revision }) => useEditorDraftPersistence({
        workspace: 'proj-1',
        fileName: 'chapters/ch1.md',
        content,
        revision,
        editor: editor.adapter,
        onSave,
        autoSaveEnabled: false,
        applyExternalContent: editor.applyExternal,
      }),
      { initialProps: { content: base, revision: 'r1' } },
    )

    act(() => { editor.type(local) })
    let savePromise!: Promise<void>
    act(() => { savePromise = hook.result.current.handleSave() })
    // SSE delivers R2 then R3 before the in-flight save's stale R2 rejection arrives.
    hook.rerender({ content: r2, revision: 'r2' })
    hook.rerender({ content: r3, revision: 'r3' })

    await act(async () => {
      inFlight.reject(new WorkspaceFileRevisionConflictError(
        new APIError('conflict', { status: 409, code: 'revision_conflict' }),
        { workspace: 'proj-1', content: r2, revision: 'r2' },
      ))
      await savePromise
    })

    expect(onSave).toHaveBeenCalledTimes(1)
    expect(hook.result.current.externalConflict).toMatchObject({
      baseRevision: 'r1',
      externalRevision: 'r3',
      externalContent: r3,
    })
  })

  it('awaits fresh archival on keepLocalVersion, guards against mid-archive external advances, and stays paused on 409', async () => {
    const firstArchive = deferred<conflictAPI.PreservedAutosaveConflict>()
    const secondArchive = deferred<conflictAPI.PreservedAutosaveConflict>()
    const thirdArchive = deferred<conflictAPI.PreservedAutosaveConflict>()
    const preserveSpy = vi.spyOn(conflictAPI, 'preserveAutosaveConflict')
      .mockReturnValueOnce(firstArchive.promise)
      .mockReturnValueOnce(secondArchive.promise)
      .mockReturnValueOnce(thirdArchive.promise)

    const base = 'A\nB\nC\n'
    const local = 'A-local\nB\nC\n'
    const r2 = 'A-ai2\nB\nC\n'
    const r3 = 'A-ai2\nB\nC-ai3\n'
    const r4 = 'A-ai2\nB\nC-ai4\n'
    const r5 = 'A-ai2\nB\nC-ai5\n'

    const onSave = vi.fn()
      .mockRejectedValueOnce(new WorkspaceFileRevisionConflictError(
        new APIError('conflict', { status: 409, code: 'revision_conflict' }),
        { workspace: 'proj-1', content: r5, revision: 'r5' },
      ))
      .mockResolvedValueOnce({ revision: 'r6' })

    const editor = createFakeEditor(base)
    const hook = renderHook(
      ({ content, revision }) => useEditorDraftPersistence({
        workspace: 'proj-1',
        fileName: 'chapters/ch1.md',
        content,
        revision,
        editor: editor.adapter,
        onSave,
        autoSaveEnabled: true,
        autoSaveDelayMs: 100,
        applyExternalContent: editor.applyExternal,
      }),
      { initialProps: { content: base, revision: 'r1' } },
    )

    act(() => { editor.type(local) })
    hook.rerender({ content: r2, revision: 'r2' })
    firstArchive.resolve({ id: 'rec-2', path: '.denova/conflicts/rec-2.json', storage: 'server' })
    await act(async () => { await firstArchive.promise })

    // External advances to R3 while conflict is open.
    hook.rerender({ content: r3, revision: 'r3' })
    expect(preserveSpy).toHaveBeenCalledTimes(1)

    // User clicks "Keep merged result" for R3; while archiving R3, R4 arrives -> must abort overwrite and pause at R4.
    let keepPromise!: Promise<void>
    act(() => { keepPromise = hook.result.current.keepLocalVersion() })
    expect(preserveSpy).toHaveBeenCalledTimes(2)
    expect(preserveSpy).toHaveBeenLastCalledWith(expect.objectContaining({
      base: { revision: 'r1', value: base },
      external: { revision: 'r3', value: r3 },
    }))
    hook.rerender({ content: r4, revision: 'r4' })
    secondArchive.resolve({ id: 'rec-3', path: '.denova/conflicts/rec-3.json', storage: 'server' })
    await act(async () => { await keepPromise })
    expect(onSave).not.toHaveBeenCalled()
    expect(hook.result.current.externalConflict?.externalRevision).toBe('r4')

    // User clicks "Keep merged result" for R4; archive completes, PUT(r4) hits 409(r5) -> stays in conflict at R5 without silent retry.
    thirdArchive.resolve({ id: 'rec-4', path: '.denova/conflicts/rec-4.json', storage: 'server' })
    await act(async () => { await hook.result.current.keepLocalVersion() })
    expect(onSave).toHaveBeenCalledTimes(1)
    expect(onSave).toHaveBeenLastCalledWith('chapters/ch1.md', local, 'r4')
    expect(hook.result.current.externalConflict).toMatchObject({
      baseRevision: 'r1',
      externalRevision: 'r5',
      externalContent: r5,
    })

    // Confirming again against R5 succeeds and clears the conflict cleanly.
    preserveSpy.mockResolvedValueOnce({ id: 'rec-5', path: '.denova/conflicts/rec-5.json', storage: 'server' })
    await act(async () => { await hook.result.current.keepLocalVersion() })
    expect(onSave).toHaveBeenCalledTimes(2)
    expect(onSave).toHaveBeenLastCalledWith('chapters/ch1.md', local, 'r5')
    expect(hook.result.current.externalConflict).toBeNull()
    expect(hook.result.current.dirty).toBe(false)
  })

  it('seamlessly rebases and saves non-overlapping edits even when SSE races ahead of a 409 save', async () => {
    vi.useFakeTimers()
    const preserveSpy = vi.spyOn(conflictAPI, 'preserveAutosaveConflict')
    const base = 'Top\nMiddle\nBottom\n'
    const local = 'Top-local\nMiddle\nBottom\n'
    const external = 'Top\nMiddle\nBottom-ai\n'
    const merged = 'Top-local\nMiddle\nBottom-ai\n'

    const firstAttempt = deferred<boolean | { revision?: string }>()
    const onSave = vi.fn()
      .mockImplementationOnce(() => firstAttempt.promise)
      .mockResolvedValueOnce({ revision: 'r3' })

    const editor = createFakeEditor(base)
    const hook = renderHook(
      ({ content, revision }) => useEditorDraftPersistence({
        workspace: 'proj-1',
        fileName: 'chapters/ch1.md',
        content,
        revision,
        editor: editor.adapter,
        onSave,
        autoSaveEnabled: true,
        autoSaveDelayMs: 100,
        applyExternalContent: editor.applyExternal,
      }),
      { initialProps: { content: base, revision: 'r1' } },
    )

    act(() => { editor.type(local) })
    await act(async () => { await vi.advanceTimersByTimeAsync(100) })
    expect(onSave).toHaveBeenCalledWith('chapters/ch1.md', local, 'r1')

    // Non-overlapping R2 arrives via SSE while PUT(r1) is in flight.
    hook.rerender({ content: external, revision: 'r2' })
    expect(editor.getText()).toBe(merged)
    expect(hook.result.current.externalConflict).toBeNull()

    // In-flight PUT(r1) rejects with 409(r2) -> retries once with merged content and baseRevision='r2'.
    await act(async () => {
      firstAttempt.reject(new WorkspaceFileRevisionConflictError(
        new APIError('conflict', { status: 409, code: 'revision_conflict' }),
        { workspace: 'proj-1', content: external, revision: 'r2' },
      ))
      await Promise.resolve()
    })
    await act(async () => { await Promise.resolve() })

    expect(preserveSpy).not.toHaveBeenCalled()
    expect(onSave).toHaveBeenCalledTimes(2)
    expect(onSave).toHaveBeenLastCalledWith('chapters/ch1.md', merged, 'r2')
    expect(hook.result.current.externalConflict).toBeNull()
    expect(hook.result.current.dirty).toBe(false)
  })

  it('reports conflict to quit/restore guards and discards to the latest external revision', async () => {
    vi.spyOn(conflictAPI, 'preserveAutosaveConflict').mockResolvedValue({
      id: 'rec-guard',
      path: '.denova/conflicts/rec-guard.json',
      storage: 'server',
    })
    const base = 'Line 1\nLine 2\n'
    const local = 'Line 1 local\nLine 2\n'
    const r2 = 'Line 1 ai2\nLine 2\n'
    const r3 = 'Line 1 ai2\nLine 2 ai3\n'

    const editor = createFakeEditor(base)
    const hook = renderHook(
      ({ content, revision }) => useEditorDraftPersistence({
        workspace: 'proj-1',
        fileName: 'chapters/ch1.md',
        content,
        revision,
        editor: editor.adapter,
        onSave: vi.fn(),
        autoSaveEnabled: true,
        applyExternalContent: editor.applyExternal,
      }),
      { initialProps: { content: base, revision: 'r1' } },
    )

    act(() => { editor.type(local) })
    hook.rerender({ content: r2, revision: 'r2' })
    hook.rerender({ content: r3, revision: 'r3' })

    expect(await prepareDesktopQuit('auto')).toMatchObject({ status: 'conflict', items: ['chapters/ch1.md'] })
    expect(await prepareProjectDraftsForRestore('proj-1', ['chapters/ch1.md'], 'auto')).toMatchObject({
      status: 'conflict',
      items: ['chapters/ch1.md'],
    })

    await act(async () => {
      expect(await prepareProjectDraftsForRestore('proj-1', ['chapters/ch1.md'], 'discard')).toMatchObject({
        status: 'flushed',
        dirtyCount: 0,
      })
    })
    expect(hook.result.current.externalConflict).toBeNull()
    expect(editor.getText()).toBe(r3)
  })
})
