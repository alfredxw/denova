import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { apiRoute, installApiMock, jsonResponse } from '@/test/api-mock'
import { TestQueryClientProvider } from '@/test/query-client'
import type { ProjectFileExplorerNode } from './model'
import { buildProjectFileDuplicatePlan, buildProjectFilePastePlan, nextProjectFileDuplicatePath } from './operations'
import { useProjectExplorer } from './use-project-explorer'

const makeNode = (path: string, type: 'file' | 'dir', children?: ProjectFileExplorerNode[]): ProjectFileExplorerNode => ({
  id: path, path, name: path.slice(path.lastIndexOf('/') + 1), type, ignored: false, symlink: false, loaded: type === 'dir', loading: false, children,
})
type EntrySpec = { name: string; path: string; type: 'file' | 'dir' }
const dirPage = (path: string, entries: EntrySpec[], revision = `rev-${path || 'root'}`) => ({ path, revision, entries, children_state: 'complete' })
const emptyStatus = { has_versions: false, clean: true, changes: [], auto: { timed_enabled: false, timed_interval_minutes: 10, retention: 100 } }

describe('project explorer operations and normalized cache', () => {
  let apiMock: ReturnType<typeof installApiMock>
  beforeEach(() => { apiMock = installApiMock(apiRoute.get('/api/projects/project-one/snapshots/status', () => jsonResponse(emptyStatus))) })
  afterEach(() => vi.unstubAllGlobals())

  it('generates collision-free copy/duplicate names and blocks moving a directory into itself', () => {
    expect(buildProjectFilePastePlan([makeNode('notes.md', 'file'), makeNode('notes copy.md', 'file')], { mode: 'copy', paths: ['notes.md'] }, '')).toEqual([{ source: 'notes.md', destination: 'notes copy 2.md' }])
    expect(buildProjectFilePastePlan([makeNode('src', 'dir', [makeNode('src/nested', 'dir', [])])], { mode: 'cut', paths: ['src'] }, 'src/nested')).toEqual([])
    expect(buildProjectFileDuplicatePlan([makeNode('docs', 'dir', [makeNode('docs/guide.md', 'file'), makeNode('docs/guide copy.md', 'file')]), makeNode('src', 'dir', [])], ['docs/guide.md', 'src'])).toEqual([
      { source: 'src', destination: 'src copy' }, { source: 'docs/guide.md', destination: 'docs/guide copy 2.md' },
    ])
    expect(nextProjectFileDuplicatePath(['chapters/chapter.md', 'chapters/chapter copy.md'], 'chapters/chapter.md')).toBe('chapters/chapter copy 2.md')
  })

  it('loads nested trees in one recursive bootstrap, filters git statuses, and caches branches across switches', async () => {
    const requestBodies: unknown[] = []
    apiMock.use(
      apiRoute.get('/api/projects/project-one/snapshots/status', () => jsonResponse({ ...emptyStatus, has_versions: true, clean: false, changes: [{ path: 'a/nested/one.md', status: 'modified' }, { path: 'bad.md', status: 'unsupported' }] })),
      apiRoute.post('/api/projects/project-one/files/resolve', async ({ request }) => {
        requestBodies.push(await request.json())
        return jsonResponse({ project_id: 'project-one', results: [{ path: '', ok: true, directories: [dirPage('', [{ name: 'a', path: 'a', type: 'dir' }]), dirPage('a', [{ name: 'nested', path: 'a/nested', type: 'dir' }]), dirPage('a/nested', [{ name: 'one.md', path: 'a/nested/one.md', type: 'file' }])] }] })
      }),
    )
    const { result, unmount } = renderHook(() => useProjectExplorer({ projectId: 'project-one', expandedPaths: ['a', 'a/nested'], selectedPath: 'a/nested/one.md' }), { wrapper: TestQueryClientProvider })
    await waitFor(() => expect(result.current.nodes[0]?.children?.[0]?.children?.[0]?.path).toBe('a/nested/one.md'))
    await waitFor(() => expect(result.current.gitStatus).toEqual([{ path: 'a/nested/one.md', status: 'modified' }]))
    await act(() => result.current.loadDirectory('a/nested'))
    expect(requestBodies).toEqual([{ targets: [{ path: '' }], include_ignored: true, recursive: true }])
    unmount()

    const resolved: string[][] = []
    const entriesFor = (p: string): EntrySpec[] => p === '' ? [{ name: 'a', path: 'a', type: 'dir' }, { name: 'b', path: 'b', type: 'dir' }]
      : p === 'a' ? [{ name: 'one.md', path: 'a/one.md', type: 'file' }, { name: 'two.md', path: 'a/two.md', type: 'file' }]
      : [{ name: 'three.md', path: 'b/three.md', type: 'file' }]
    apiMock.use(apiRoute.post('/api/projects/project-one/files/resolve', async ({ request }) => {
      const body = await request.json() as { targets: Array<{ path: string }> }
      resolved.push(body.targets.map((t) => t.path))
      return jsonResponse({ project_id: 'project-one', results: body.targets.map((t) => ({ path: t.path, ok: true, directories: [dirPage(t.path, entriesFor(t.path))] })) })
    }))
    const h2 = renderHook(({ selectedPath }: { selectedPath: string }) => useProjectExplorer({ projectId: 'project-one', expandedPaths: ['a'], selectedPath }), { initialProps: { selectedPath: 'a/one.md' }, wrapper: TestQueryClientProvider })
    await waitFor(() => expect(h2.result.current.loading).toBe(false))
    h2.rerender({ selectedPath: 'a/two.md' })
    await waitFor(() => expect(h2.result.current.nodes[0]?.children?.[1]?.path).toBe('a/two.md'))
    expect(resolved).toEqual([[''], ['a']])
    h2.rerender({ selectedPath: 'b/three.md' })
    await waitFor(() => expect(resolved).toEqual([[''], ['a'], ['b']]))
  })

  it('refreshes mutation parents, evicts stale branches, and resolves created intermediate folders', async () => {
    let created = false, removed = false
    const resolved: string[][] = []
    apiMock.use(
      apiRoute.post('/api/projects/project-one/files/resolve', async ({ request }) => {
        const body = await request.json() as { targets: Array<{ path: string }> }
        resolved.push(body.targets.map((t) => t.path))
        return jsonResponse({
          project_id: 'project-one',
          results: body.targets.map((t) => removed && t.path === 'drafts'
            ? { path: t.path, ok: false, code: 'not_found', error: 'Gone' }
            : { path: t.path, ok: true, directories: [dirPage(t.path,
              t.path === '' ? [{ name: 'drafts', path: 'drafts', type: 'dir' }, ...(created ? [{ name: 'nested', path: 'nested', type: 'dir' as const }] : [])]
                : t.path === 'drafts' ? [{ name: 'old.md', path: 'drafts/old.md', type: 'file' }]
                : t.path === 'nested' ? [{ name: 'deep', path: 'nested/deep', type: 'dir' }]
                : [{ name: 'story.md', path: 'nested/deep/story.md', type: 'file' }], `${created ? 'a' : 'b'}-${t.path}`)] }),
        })
      }),
      apiRoute.post('/api/projects/project-one/files/operations', () => { created = true; return jsonResponse({ project_id: 'project-one', results: [{ kind: 'create', ok: true, path: 'nested/deep/story.md' }] }) }),
    )
    const { result } = renderHook(() => useProjectExplorer({ projectId: 'project-one', expandedPaths: ['drafts'], selectedPath: null }), { wrapper: TestQueryClientProvider })
    await waitFor(() => expect(result.current.nodes[0]?.loaded).toBe(true))
    removed = true
    await act(() => result.current.refresh())
    await waitFor(() => expect(result.current.nodes[0]?.loaded).toBe(false))
    expect(result.current.error).toBeNull()
    await act(() => result.current.createItem('nested/deep/story.md', 'file'))
    await waitFor(() => expect(result.current.nodes.find((n) => n.path === 'nested')?.children?.[0]?.children?.[0]?.path).toBe('nested/deep/story.md'))
    expect(resolved.at(-1)).toEqual(['nested', 'nested/deep'])
  })

  it('refreshes loaded directories when structural workspace change events arrive for the active project', async () => {
    let restored = false
    apiMock.use(
      apiRoute.post('/api/projects/project-one/files/resolve', async ({ request }) => {
        const body = await request.json() as { targets: Array<{ path: string }> }
        const entries: EntrySpec[] = restored
          ? [{ name: 'restored.md', path: 'restored.md', type: 'file' }]
          : [{ name: 'stale.md', path: 'stale.md', type: 'file' }]
        return jsonResponse({ project_id: 'project-one', results: body.targets.map((t) => ({ path: t.path, ok: true, directories: [dirPage(t.path, entries, restored ? 'r2' : 'r1')] })) })
      }),
    )
    const { result } = renderHook(() => useProjectExplorer({ projectId: 'project-one', expandedPaths: [], selectedPath: null }), { wrapper: TestQueryClientProvider })
    await waitFor(() => expect(result.current.nodes.map((n) => n.path)).toEqual(['stale.md']))
    restored = true
    act(() => { window.dispatchEvent(new CustomEvent('nova:workspace-change', { detail: { project_id: 'other-project', changes: [{ path: 'restored.md', type: 'added' }] } })) })
    expect(result.current.nodes.map((n) => n.path)).toEqual(['stale.md'])
    act(() => { window.dispatchEvent(new CustomEvent('nova:workspace-change', { detail: { project_id: 'project-one', changes: [{ path: 'restored.md', type: 'added' }] } })) })
    await waitFor(() => expect(result.current.nodes.map((n) => n.path)).toEqual(['restored.md']))
  })
})
