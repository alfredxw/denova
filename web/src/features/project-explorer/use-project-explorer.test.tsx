import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { apiRoute, installApiMock, jsonResponse } from '@/test/api-mock'
import { TestQueryClientProvider } from '@/test/query-client'
import { useProjectExplorer } from './use-project-explorer'

type EntrySpec = { name: string; path: string; type: 'file' | 'dir' }
const dirPage = (path: string, entries: EntrySpec[], revision = `rev-${path || 'root'}`) => ({ path, revision, entries, children_state: 'complete' })

let apiMock: ReturnType<typeof installApiMock>

describe('useProjectExplorer', () => {
  beforeEach(() => {
    apiMock = installApiMock(
      apiRoute.get('/api/projects/project-one/snapshots/status', () => jsonResponse({
        has_versions: false, clean: true, changes: [], auto: { timed_enabled: false, timed_interval_minutes: 10, retention: 100 },
      })),
    )
  })
  afterEach(() => vi.unstubAllGlobals())

  it('loads an ordinary nested tree in one recursive bootstrap request', async () => {
    const requestBodies: unknown[] = []
    apiMock.use(
      apiRoute.get('/api/projects/project-one/snapshots/status', () => jsonResponse({
        has_versions: true, clean: false,
        changes: [{ path: 'a/nested/one.md', status: 'modified' }, { path: 'unsupported.md', status: 'unsupported' }],
        auto: { timed_enabled: false, timed_interval_minutes: 10, retention: 100 },
      })),
      apiRoute.post('/api/projects/project-one/files/resolve', async ({ request }) => {
        requestBodies.push(await request.json())
        return jsonResponse({
          project_id: 'project-one',
          results: [{ path: '', ok: true, directories: [
            dirPage('', [{ name: 'a', path: 'a', type: 'dir' }]),
            dirPage('a', [{ name: 'nested', path: 'a/nested', type: 'dir' }]),
            dirPage('a/nested', [{ name: 'one.md', path: 'a/nested/one.md', type: 'file' }]),
          ] }],
        })
      }),
    )
    const { result } = renderHook(() => useProjectExplorer({ projectId: 'project-one', expandedPaths: ['a', 'a/nested'], selectedPath: 'a/nested/one.md' }), { wrapper: TestQueryClientProvider })
    await waitFor(() => expect(result.current.nodes[0]?.children?.[0]?.children?.[0]?.path).toBe('a/nested/one.md'))
    await waitFor(() => expect(result.current.gitStatus).toEqual([{ path: 'a/nested/one.md', status: 'modified' }]))
    await act(() => result.current.loadDirectory('a/nested'))
    expect(requestBodies).toEqual([{ targets: [{ path: '' }], include_ignored: true, recursive: true }])
  })

  it('batches bootstrap resolution and refreshes only mutation parents', async () => {
    const resolvedTargets: string[][] = [], includeIgnoredValues: unknown[] = []
    apiMock.use(
      apiRoute.post('/api/projects/project-one/files/resolve', async ({ request }) => {
        const body = await request.json() as { targets: Array<{ path: string }>; include_ignored?: boolean }
        resolvedTargets.push(body.targets.map((t) => t.path))
        includeIgnoredValues.push(body.include_ignored)
        return jsonResponse({
          project_id: 'project-one',
          results: body.targets.map((t) => ({ path: t.path, ok: true, directories: [dirPage(t.path, t.path === '' ? [{ name: 'a', path: 'a', type: 'dir' }, { name: 'b', path: 'b', type: 'dir' }] : [])] })),
        })
      }),
      apiRoute.post('/api/projects/project-one/files/operations', () => jsonResponse({ project_id: 'project-one', results: [{ kind: 'create', ok: true, path: 'a/new.ts' }] })),
    )
    const { result } = renderHook(() => useProjectExplorer({ projectId: 'project-one', expandedPaths: ['a'], selectedPath: 'b/current.ts' }), { wrapper: TestQueryClientProvider })
    await waitFor(() => expect(result.current.loading).toBe(false))
    await act(() => result.current.createItem('a/new.ts', 'file'))
    expect(resolvedTargets).toEqual([[''], ['a', 'b'], ['a']])
    expect(includeIgnoredValues).toEqual([true, true, true])
  })

  it('keeps loaded branches cached across file switches and resolves only missing ancestors', async () => {
    const resolvedTargets: string[][] = []
    const entriesFor = (p: string): EntrySpec[] => p === '' ? [{ name: 'a', path: 'a', type: 'dir' }, { name: 'b', path: 'b', type: 'dir' }]
      : p === 'a' ? [{ name: 'one.md', path: 'a/one.md', type: 'file' }, { name: 'two.md', path: 'a/two.md', type: 'file' }]
      : [{ name: 'three.md', path: 'b/three.md', type: 'file' }]
    apiMock.use(apiRoute.post('/api/projects/project-one/files/resolve', async ({ request }) => {
      const body = await request.json() as { targets: Array<{ path: string }> }
      resolvedTargets.push(body.targets.map((t) => t.path))
      return jsonResponse({ project_id: 'project-one', results: body.targets.map((t) => ({ path: t.path, ok: true, directories: [dirPage(t.path, entriesFor(t.path))] })) })
    }))
    const { rerender, result } = renderHook(({ selectedPath }: { selectedPath: string }) => useProjectExplorer({ projectId: 'project-one', expandedPaths: ['a'], selectedPath }), { initialProps: { selectedPath: 'a/one.md' }, wrapper: TestQueryClientProvider })
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(resolvedTargets).toEqual([[''], ['a']])
    rerender({ selectedPath: 'a/two.md' })
    await waitFor(() => expect(result.current.nodes[0]?.children?.[1]?.path).toBe('a/two.md'))
    expect(resolvedTargets).toEqual([[''], ['a']])
    rerender({ selectedPath: 'b/three.md' })
    await waitFor(() => expect(resolvedTargets).toEqual([[''], ['a'], ['b']]))
  })

  it('evicts a stale loaded branch without failing an otherwise successful refresh', async () => {
    let branchRemoved = false
    apiMock.use(apiRoute.post('/api/projects/project-one/files/resolve', async ({ request }) => {
      const body = await request.json() as { targets: Array<{ path: string }> }
      return jsonResponse({
        project_id: 'project-one',
        results: body.targets.map((t) => branchRemoved && t.path === 'drafts'
          ? { path: t.path, ok: false, code: 'not_found', error: 'Directory no longer exists' }
          : { path: t.path, ok: true, directories: [dirPage(t.path, t.path === '' ? [{ name: 'drafts', path: 'drafts', type: 'dir' }] : [{ name: 'old.md', path: 'drafts/old.md', type: 'file' }])] }),
      })
    }))
    const { result } = renderHook(() => useProjectExplorer({ projectId: 'project-one', expandedPaths: ['drafts'], selectedPath: null }), { wrapper: TestQueryClientProvider })
    await waitFor(() => expect(result.current.nodes[0]?.loaded).toBe(true))
    branchRemoved = true
    await act(() => result.current.refresh())
    await waitFor(() => expect(result.current.nodes[0]?.loaded).toBe(false))
    expect(result.current.error).toBeNull()
  })

  it('resolves intermediate folders created from one inline path', async () => {
    let created = false
    const resolvedTargets: string[][] = []
    apiMock.use(
      apiRoute.post('/api/projects/project-one/files/resolve', async ({ request }) => {
        const body = await request.json() as { targets: Array<{ path: string }> }
        resolvedTargets.push(body.targets.map((t) => t.path))
        const entriesFor = (p: string): EntrySpec[] => !created ? [] : p === '' ? [{ name: 'nested', path: 'nested', type: 'dir' }] : p === 'nested' ? [{ name: 'deep', path: 'nested/deep', type: 'dir' }] : [{ name: 'story.md', path: 'nested/deep/story.md', type: 'file' }]
        return jsonResponse({ project_id: 'project-one', results: body.targets.map((t) => ({ path: t.path, ok: true, directories: [dirPage(t.path, entriesFor(t.path), `${created ? 'after' : 'before'}-${t.path}`)] })) })
      }),
      apiRoute.post('/api/projects/project-one/files/operations', () => { created = true; return jsonResponse({ project_id: 'project-one', results: [{ kind: 'create', ok: true, path: 'nested/deep/story.md' }] }) }),
    )
    const { result } = renderHook(() => useProjectExplorer({ projectId: 'project-one', expandedPaths: [], selectedPath: null }), { wrapper: TestQueryClientProvider })
    await waitFor(() => expect(result.current.loading).toBe(false))
    await act(() => result.current.createItem('nested/deep/story.md', 'file'))
    await waitFor(() => expect(result.current.nodes[0]?.children?.[0]?.children?.[0]?.path).toBe('nested/deep/story.md'))
    expect(resolvedTargets).toEqual([[''], [''], ['nested', 'nested/deep']])
  })
})
