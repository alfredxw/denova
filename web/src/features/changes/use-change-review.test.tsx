import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { prefetchProjectChangeReviewThread, useProjectChangeGroups, useProjectChangeReviewThread } from './use-change-review'

const apiMocks = vi.hoisted(() => ({
  listProjectChangeGroups: vi.fn(),
  getProjectChangeReviewThread: vi.fn(),
}))

vi.mock('./api', () => ({
  ...apiMocks,
}))

describe('useProjectChangeGroups', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    apiMocks.listProjectChangeGroups.mockResolvedValue([
      { id: 'run-1', created_at: '', review_status: 'pending', apply_state: 'applied', paths: ['chapters/ch01.md'] },
    ])
    apiMocks.getProjectChangeReviewThread.mockResolvedValue({
      id: 'run-1',
      latest_group_id: 'run-1',
      groups: [],
      comments: [],
      files: [{ path: 'chapters/ch01.md' }],
    })
  })

  it('refreshes only active Project queries affected by watcher paths', async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={queryClient}>
        <Harness projectId="project-current" />
      </QueryClientProvider>,
    )
    await waitFor(() => expect(apiMocks.listProjectChangeGroups).toHaveBeenCalledTimes(1))
    expect(apiMocks.listProjectChangeGroups).toHaveBeenLastCalledWith('project-current', {})

    window.dispatchEvent(new CustomEvent('nova:workspace-change', { detail: { paths: ['chapters/ch01.md'] } }))
    window.dispatchEvent(new CustomEvent('nova:workspace-change', { detail: { project_id: 'project-old', paths: ['chapters/ch01.md'] } }))
    await Promise.resolve()
    expect(apiMocks.listProjectChangeGroups).toHaveBeenCalledTimes(1)

    window.dispatchEvent(new CustomEvent('nova:workspace-change', {
      detail: { project_id: 'project-current', source: 'watcher', paths: ['interactive/story/story-1.jsonl'] },
    }))
    await Promise.resolve()
    expect(apiMocks.listProjectChangeGroups).toHaveBeenCalledTimes(1)

    window.dispatchEvent(new CustomEvent('nova:workspace-change', {
      detail: { project_id: 'project-current', source: 'watcher', paths: ['chapters/ch01.md'] },
    }))
    await waitFor(() => expect(apiMocks.listProjectChangeGroups).toHaveBeenCalledTimes(2))
  })

  it('shares one global event invalidation across multiple hook consumers', async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')
    render(
      <QueryClientProvider client={queryClient}>
        <Harness projectId="project-current" />
        <Harness projectId="project-current" />
      </QueryClientProvider>,
    )
    await waitFor(() => expect(apiMocks.listProjectChangeGroups).toHaveBeenCalledTimes(1))

    window.dispatchEvent(new CustomEvent('nova:workspace-change', {
      detail: { project_id: 'project-current', action: 'snapshot_updated' },
    }))

    await waitFor(() => expect(apiMocks.listProjectChangeGroups).toHaveBeenCalledTimes(2))
    expect(invalidateSpy).toHaveBeenCalledTimes(1)
  })

  it('loads a snapshot review thread and shares the workspace-scoped event subscription', async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={queryClient}>
        <ThreadHarness projectId="project-current" threadID="run-1" />
      </QueryClientProvider>,
    )
    await waitFor(() => expect(apiMocks.getProjectChangeReviewThread).toHaveBeenCalledWith('project-current', 'run-1', undefined))

    window.dispatchEvent(new CustomEvent('nova:workspace-change', {
      detail: { project_id: 'project-current', action: 'snapshot_updated' },
    }))
    await waitFor(() => expect(apiMocks.getProjectChangeReviewThread).toHaveBeenCalledTimes(2))
  })

  it('reuses a prefetched review thread when the review surface mounts', async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    await prefetchProjectChangeReviewThread(queryClient, 'project-current', 'run-1')

    render(
      <QueryClientProvider client={queryClient}>
        <ThreadHarness projectId="project-current" threadID="run-1" />
      </QueryClientProvider>,
    )

    await waitFor(() => expect(apiMocks.getProjectChangeReviewThread).toHaveBeenCalledTimes(1))
    expect(apiMocks.getProjectChangeReviewThread).toHaveBeenCalledWith('project-current', 'run-1', undefined)
  })
})

function Harness({ projectId }: { projectId: string }) {
  useProjectChangeGroups(projectId)
  return null
}

function ThreadHarness({ projectId, threadID }: { projectId: string; threadID: string }) {
  useProjectChangeReviewThread(projectId, threadID)
  return null
}
