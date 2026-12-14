import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ReviewThreadFile, WorkspaceChangeComment } from './types'
import { prefetchProjectChangeReviewThread, useProjectChangeGroups, useProjectChangeReviewThread } from './use-change-review'
import { resolveCommentThreads, reviewAnchorFromLineSelection, reviewCommentTarget, Utf8OffsetIndex } from './review/use-review-diff-annotations'

const apiMocks = vi.hoisted(() => ({ listSnapshots: vi.fn(), getVersionDiff: vi.fn(), listProjectComments: vi.fn() }))
vi.mock('@/lib/api-client/versions', () => ({ listSnapshots: apiMocks.listSnapshots, getVersionDiff: apiMocks.getVersionDiff, dismissSnapshot: vi.fn(), undoTurnSnapshot: vi.fn() }))
vi.mock('@/lib/api-client/comments', () => ({ listProjectComments: apiMocks.listProjectComments, createProjectComment: vi.fn(), updateProjectComment: vi.fn(), deleteProjectComment: vi.fn() }))

const emitChange = (detail: Record<string, unknown>) => window.dispatchEvent(new CustomEvent('nova:workspace-change', { detail }))
const Harness = ({ projectId }: { projectId: string }) => { useProjectChangeGroups(projectId); return null }
const ThreadHarness = ({ projectId, threadID }: { projectId: string; threadID: string }) => { useProjectChangeReviewThread(projectId, threadID); return null }
const reviewFile = (): ReviewThreadFile => ({
  path: 'chapters/ch01.md', before_content: 'old\n', after_content: 'first\n第二行\nthird\n',
  base_revision: 'before-revision', revision: 'after-revision',
  base_group_id: 'group-1', base_change_set_id: 'set-1', latest_group_id: 'group-2', latest_change_set_id: 'set-2',
  group_ids: ['group-1', 'group-2'], change_set_ids: ['set-1', 'set-2'], pending_edit_ids: ['edit-1'],
  review_status: 'pending', apply_state: 'applied', continuity: 'continuous',
})

describe('changes review queries, annotations, and UTF-8 byte indexing', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    apiMocks.listSnapshots.mockResolvedValue([{ id: 'run-1', run_id: 'run-1', created_at: '', changed_paths: ['chapters/ch01.md'] }])
    apiMocks.getVersionDiff.mockResolvedValue({ version: { id: 'run-1', run_id: 'run-1', created_at: '', changed_paths: ['chapters/ch01.md'] }, files: [{ path: 'chapters/ch01.md', original: '', modified: '' }] })
    apiMocks.listProjectComments.mockResolvedValue({ workspace: '', comments: [] })
  })

  it('scopes watcher invalidations to affected project paths and shares prefetched threads across consumers', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<QueryClientProvider client={client}><Harness projectId="project-current" /></QueryClientProvider>)
    await waitFor(() => expect(apiMocks.listSnapshots).toHaveBeenCalledTimes(1))
    emitChange({ paths: ['chapters/ch01.md'] })
    emitChange({ project_id: 'project-old', paths: ['chapters/ch01.md'] })
    emitChange({ project_id: 'project-current', source: 'watcher', paths: ['interactive/story/story-1.jsonl'] })
    await Promise.resolve()
    expect(apiMocks.listSnapshots).toHaveBeenCalledTimes(1)
    emitChange({ project_id: 'project-current', source: 'watcher', paths: ['chapters/ch01.md'] })
    await waitFor(() => expect(apiMocks.listSnapshots).toHaveBeenCalledTimes(2))

    const c2 = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const inv = vi.spyOn(c2, 'invalidateQueries')
    await prefetchProjectChangeReviewThread(c2, 'project-current', 'run-1')
    render(<QueryClientProvider client={c2}><Harness projectId="project-current" /><Harness projectId="project-current" /><ThreadHarness projectId="project-current" threadID="run-1" /></QueryClientProvider>)
    await waitFor(() => expect(apiMocks.listSnapshots).toHaveBeenCalledTimes(3))
    expect(apiMocks.getVersionDiff).toHaveBeenCalledTimes(1)
    emitChange({ project_id: 'project-current', action: 'snapshot_updated' })
    await waitFor(() => expect(apiMocks.getVersionDiff).toHaveBeenCalledTimes(2))
    expect(inv).toHaveBeenCalledTimes(1)
  })

  it('anchors selections to UTF-8 byte ranges, relocates unique quotes, and indexes CJK/emoji/CRLF accurately', () => {
    const file = reviewFile()
    expect(reviewCommentTarget(file, 'before')).toEqual({ group_id: 'group-1', change_set_id: 'set-1', path: 'chapters/ch01.md' })
    expect(reviewCommentTarget(file, 'after')).toEqual({ group_id: 'group-2', change_set_id: 'set-2', path: 'chapters/ch01.md' })
    expect(reviewAnchorFromLineSelection(file, { start: 2, end: 3, side: 'additions' })).toMatchObject({ side: 'after', lineNumber: 3, anchor: { side: 'after', encoding: 'utf8-bytes-v1', quote: '第二行\nthird', start: 6, end: 21 } })
    expect(reviewAnchorFromLineSelection(file, { start: 1, end: 3, side: 'deletions', endSide: 'additions' })).toMatchObject({ side: 'before', lineNumber: 1, anchor: { quote: 'old' } })

    const comment: WorkspaceChangeComment = { id: 'c1', group_id: 'g2', change_set_id: 's2', body: 'Check', anchor: { side: 'after', encoding: 'utf8-bytes-v1', revision: 'old', start: 0, end: 5, quote: 'third' } }
    expect(resolveCommentThreads(file, [comment])).toMatchObject({ threads: [{ side: 'after', comments: [{ id: 'c1' }] }], outdated: [] })
    expect(resolveCommentThreads({ ...file, after_content: 'third\nthird\n' }, [comment])).toMatchObject({ threads: [], outdated: [{ id: 'c1' }] })

    const idx = new Utf8OffsetIndex('A中😀\r\n尾\n')
    expect([idx.byteLength, idx.lineCount]).toEqual([14, 3])
    expect([0, 1, 4, 8, 9, 10, 14].map((o) => idx.positionAtByteOffset(o))).toEqual([
      { lineNumber: 1, column: 1 }, { lineNumber: 1, column: 2 }, { lineNumber: 1, column: 3 },
      { lineNumber: 1, column: 5 }, { lineNumber: 1, column: 5 }, { lineNumber: 2, column: 1 }, { lineNumber: 3, column: 1 },
    ])
    expect([[1, 2], [1, 3], [1, 4], [1, 5], [2, 1], [3, 1]].map(([lineNumber, column]) => idx.byteOffsetAtPosition({ lineNumber, column }))).toEqual([1, 4, 4, 8, 10, 14])
    const multi = new Utf8OffsetIndex('前😀后')
    expect([multi.sliceBytes(0, 3), multi.sliceBytes(3, 7), multi.sliceBytes(7, 10)]).toEqual(['前', '😀', '后'])
    expect([multi.byteOffsetAtUtf16Offset(2), multi.utf16OffsetAtByteOffset(6)]).toEqual([3, 1])
    const empty = new Utf8OffsetIndex('')
    expect([empty.byteLength, empty.lineCount, empty.byteOffsetAtPosition({ lineNumber: 99, column: 99 }), empty.sliceBytes(-10, 100)]).toEqual([0, 1, 0, ''])
  })
})
