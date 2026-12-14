import { act, renderHook, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useDocumentReview } from './use-document-review'

const apiMocks = vi.hoisted(() => ({ listProjectComments: vi.fn(), createProjectComment: vi.fn(), updateProjectComment: vi.fn(), deleteProjectComment: vi.fn() }))
vi.mock('@/lib/api-client/comments', () => apiMocks)

const anchor = { kind: 'text-range' as const, encoding: 'utf8-bytes-v1' as const, revision: 'sha256:body', start: 0, end: 6, quote: '正文', display_quote: '正文' }
const unified = { id: 'comment-1', target: { kind: 'lore' as const, lore_id: 'hero', field: 'content' }, body: '修改这里', anchor: { ...anchor, content_sha256: 'sha256:body' }, created_at: '', updated_at: '' }
const expected = { id: 'comment-1', thread_id: 'document-review', target: { kind: 'lore_item' as const, id: 'hero', field: 'content' as const }, body: '修改这里', anchor, created_at: '', updated_at: '' }

describe('useDocumentReview', () => {
  beforeEach(() => { vi.clearAllMocks(); apiMocks.listProjectComments.mockResolvedValue({ workspace: '/book', comments: [] }) })

  it('hides a submitted lore comment from both the Agent queue and editor, then restores failed submissions', async () => {
    apiMocks.createProjectComment.mockResolvedValue({ workspace: '/book', comment: unified, comments: [unified] })
    const showAgent = vi.fn()
    const { result } = renderHook(() => useDocumentReview({ projectId: 'book-1', agentVisible: false, onShowAgent: showAgent }))
    await waitFor(() => expect(apiMocks.listProjectComments).toHaveBeenCalledWith('book-1'))
    await act(async () => { await result.current.addComment({ target: expected.target, body: expected.body, anchor }) })
    expect(showAgent).toHaveBeenCalledTimes(1)
    expect(result.current.feedback).toMatchObject({ source: 'document', reviewThreadId: 'document-review', comments: [{ id: 'comment-1' }] })
    expect(result.current.visibleComments).toEqual([expected])

    const selection = result.current.feedback!
    act(() => result.current.submitFeedback(selection))
    expect(result.current.feedback).toBeNull()
    expect(result.current.visibleComments).toEqual([])
    expect(result.current.thread.comments).toEqual([expected])
    act(() => result.current.restoreFeedback(selection))
    expect(result.current.feedback?.comments[0].id).toBe('comment-1')
    expect(result.current.visibleComments).toEqual([expected])
  })

  it('removes consumed comments from both the Agent queue and lore editor for the active Project', async () => {
    apiMocks.listProjectComments.mockResolvedValueOnce({ workspace: '/book', comments: [unified] }).mockResolvedValueOnce({ workspace: '/book', comments: [] })
    const { result } = renderHook(() => useDocumentReview({ projectId: 'book-1', agentVisible: true, onShowAgent: vi.fn() }))
    await waitFor(() => expect(result.current.feedback?.comments).toEqual([expected]))
    expect(result.current.visibleComments).toEqual([expected])
    act(() => { window.dispatchEvent(new CustomEvent('nova:workspace-change', { detail: { project_id: 'book-2', workspace: '/another-book', action: 'review_feedback_consumed' } })) })
    expect(apiMocks.listProjectComments).toHaveBeenCalledTimes(1)
    act(() => { window.dispatchEvent(new CustomEvent('nova:workspace-change', { detail: { project_id: 'book-1', workspace: '/book', action: 'review_feedback_consumed' } })) })
    await waitFor(() => expect(result.current.feedback).toBeNull())
    expect(result.current.visibleComments).toEqual([])
    expect(apiMocks.listProjectComments).toHaveBeenCalledTimes(2)
  })
})
