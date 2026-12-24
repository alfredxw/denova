import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { APIError } from '@/lib/api-client'
import * as conflictAPI from '@/lib/api-client/autosave-conflicts'
import * as projectFilesAPI from '@/lib/api-client/project-files'
import { useProjectFileEditor } from './use-project-file-editor'

function makeTextDoc(path: string, content: string, revision: string): projectFilesAPI.ProjectFileDocument {
  return {
    project_id: 'proj-1',
    path,
    content,
    revision,
    kind: 'text',
    mime_type: 'text/plain',
    size: content.length,
    editable: true,
  }
}

describe('useProjectFileEditor unified conflict handling', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    vi.useRealTimers()
  })

  it('pauses autosave on overlapping external edits, survives follow-up non-overlapping edits, and resolves via loadExternal or keepLocal', async () => {
    vi.useFakeTimers()
    const base = 'const a = 1\nconst b = 2\nconst c = 3\n'
    const local = 'const a = 100\nconst b = 2\nconst c = 3\n'
    const ai1 = 'const a = 200\nconst b = 2\nconst c = 3\n'
    const ai2 = 'const a = 200\nconst b = 2\nconst c = 300\n'

    const readSpy = vi.spyOn(projectFilesAPI, 'readProjectFile')
      .mockResolvedValueOnce(makeTextDoc('src/app.ts', base, 'r1'))
      .mockResolvedValueOnce(makeTextDoc('src/app.ts', ai1, 'r2'))
      .mockResolvedValueOnce(makeTextDoc('src/app.ts', ai2, 'r3'))
    const saveSpy = vi.spyOn(projectFilesAPI, 'saveProjectFile').mockResolvedValue({
      project_id: 'proj-1',
      path: 'src/app.ts',
      revision: 'r4',
      changed: true,
    })
    const preserveSpy = vi.spyOn(conflictAPI, 'preserveAutosaveConflict').mockResolvedValue({
      id: 'rec-files',
      path: '.denova/conflicts/rec-files.json',
      storage: 'server',
    })

    const hook = renderHook(() => useProjectFileEditor({
      projectId: 'proj-1',
      selectedPath: 'src/app.ts',
      autoSaveEnabled: true,
      autoSaveDelayMs: 500,
    }))

    await act(async () => { await Promise.resolve() })
    expect(hook.result.current.draft).toBe(base)
    expect(hook.result.current.status).toBe('saved')

    // User edits line 1; AI edits line 1 externally and FilesTab reloads.
    act(() => { hook.result.current.setDraft(local) })
    await act(async () => { await hook.result.current.reload() })

    expect(hook.result.current.externalConflict).toMatchObject({
      baseRevision: 'r1',
      externalRevision: 'r2',
      externalContent: ai1,
    })
    expect(hook.result.current.status).toBe('blocked')
    expect(preserveSpy).toHaveBeenCalledTimes(1)

    // AI makes a second non-overlapping edit to line 3 -> conflict stays blocked, autosave does not fire.
    await act(async () => { await hook.result.current.reload() })
    await act(async () => { await vi.advanceTimersByTimeAsync(2000) })

    expect(saveSpy).not.toHaveBeenCalled()
    expect(hook.result.current.externalConflict).toMatchObject({
      baseRevision: 'r1',
      externalRevision: 'r3',
      externalContent: ai2,
    })
    expect(await act(() => hook.result.current.flush(true))).toBe(false)
    expect(saveSpy).not.toHaveBeenCalled()

    // Explicit keepLocalVersion archives R3 and saves against baseRevision='r3'.
    await act(async () => { await hook.result.current.keepLocalVersion() })
    expect(preserveSpy).toHaveBeenCalledTimes(2)
    expect(saveSpy).toHaveBeenCalledTimes(1)
    expect(saveSpy).toHaveBeenCalledWith('proj-1', 'src/app.ts', local, 'r3')
    expect(hook.result.current.externalConflict).toBeNull()
    expect(hook.result.current.status).toBe('saved')
    expect(readSpy).toHaveBeenCalledTimes(3)
  })

  it('opens conflict banner on 409 revision_conflict and loads latest external content when user chooses loadExternalVersion', async () => {
    const base = 'line 1\nline 2\n'
    const local = 'line 1 local\nline 2\n'
    const external = 'line 1 external\nline 2\n'

    vi.spyOn(projectFilesAPI, 'readProjectFile')
      .mockResolvedValueOnce(makeTextDoc('README.md', base, 'r1'))
      .mockResolvedValueOnce(makeTextDoc('README.md', external, 'r2'))
    vi.spyOn(projectFilesAPI, 'saveProjectFile')
      .mockRejectedValueOnce(new APIError('conflict', { status: 409, code: 'revision_conflict' }))
    vi.spyOn(conflictAPI, 'preserveAutosaveConflict').mockResolvedValue({
      id: 'rec-409',
      path: '.denova/conflicts/rec-409.json',
      storage: 'server',
    })

    const hook = renderHook(() => useProjectFileEditor({
      projectId: 'proj-1',
      selectedPath: 'README.md',
      autoSaveEnabled: false,
      autoSaveDelayMs: 500,
    }))

    await act(async () => { await Promise.resolve() })
    act(() => { hook.result.current.setDraft(local) })
    const ok = await act(() => hook.result.current.flush(true))
    expect(ok).toBe(false)
    expect(hook.result.current.externalConflict).toMatchObject({
      baseRevision: 'r1',
      externalRevision: 'r2',
      externalContent: external,
    })
    expect(hook.result.current.status).toBe('blocked')

    const prevSyncVersion = hook.result.current.externalSyncVersion
    act(() => { hook.result.current.loadExternalVersion() })
    expect(hook.result.current.externalConflict).toBeNull()
    expect(hook.result.current.draft).toBe(external)
    expect(hook.result.current.externalSyncVersion).toBeGreaterThan(prevSyncVersion)
    expect(hook.result.current.status).toBe('saved')
  })

  it('seamlessly rebases non-overlapping external changes on reload and saves merged result', async () => {
    vi.useFakeTimers()
    const base = 'header\nbody\nfooter\n'
    const local = 'header local\nbody\nfooter\n'
    const external = 'header\nbody\nfooter ai\n'
    const merged = 'header local\nbody\nfooter ai\n'

    vi.spyOn(projectFilesAPI, 'readProjectFile')
      .mockResolvedValueOnce(makeTextDoc('notes.md', base, 'r1'))
      .mockResolvedValueOnce(makeTextDoc('notes.md', external, 'r2'))
    const saveSpy = vi.spyOn(projectFilesAPI, 'saveProjectFile').mockResolvedValue({
      project_id: 'proj-1',
      path: 'notes.md',
      revision: 'r3',
      changed: true,
    })
    const preserveSpy = vi.spyOn(conflictAPI, 'preserveAutosaveConflict')

    const hook = renderHook(() => useProjectFileEditor({
      projectId: 'proj-1',
      selectedPath: 'notes.md',
      autoSaveEnabled: true,
      autoSaveDelayMs: 200,
    }))

    await act(async () => { await Promise.resolve() })
    act(() => { hook.result.current.setDraft(local) })
    await act(async () => { await hook.result.current.reload() })

    expect(hook.result.current.externalConflict).toBeNull()
    expect(hook.result.current.draft).toBe(merged)

    await act(async () => { await vi.advanceTimersByTimeAsync(200) })
    expect(preserveSpy).not.toHaveBeenCalled()
    expect(saveSpy).toHaveBeenCalledTimes(1)
    expect(saveSpy).toHaveBeenCalledWith('proj-1', 'notes.md', merged, 'r2')
    expect(hook.result.current.status).toBe('saved')
  })
})
