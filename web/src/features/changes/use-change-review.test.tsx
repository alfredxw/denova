import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { prefetchProjectChangeReviewThread, useProjectChangeGroups, useProjectChangeReviewThread } from './use-change-review'

const apiMocks = vi.hoisted(() => ({ listProjectChangeGroups: vi.fn(), getProjectChangeReviewThread: vi.fn() }))
vi.mock('./api', () => ({ ...apiMocks }))

const emitChange = (detail: Record<string, unknown>) => window.dispatchEvent(new CustomEvent('nova:workspace-change', { detail }))
const Harness = ({ projectId }: { projectId: string }) => { useProjectChangeGroups(projectId); return null }
const ThreadHarness = ({ projectId, threadID }: { projectId: string; threadID: string }) => { useProjectChangeReviewThread(projectId, threadID); return null }

describe('useProjectChangeGroups', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    apiMocks.listProjectChangeGroups.mockResolvedValue([{ id: 'run-1', created_at: '', review_status: 'pending', apply_state: 'applied', paths: ['chapters/ch01.md'] }])
    apiMocks.getProjectChangeReviewThread.mockResolvedValue({ id: 'run-1', latest_group_id: 'run-1', groups: [], comments: [], files: [{ path: 'chapters/ch01.md' }] })
  })

  it('refreshes only active Project queries affected by watcher paths', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<QueryClientProvider client={client}><Harness projectId="project-current" /></QueryClientProvider>)
    await waitFor(() => expect(apiMocks.listProjectChangeGroups).toHaveBeenCalledTimes(1))
    expect(apiMocks.listProjectChangeGroups).toHaveBeenLastCalledWith('project-current', {})

    emitChange({ paths: ['chapters/ch01.md'] })
    emitChange({ project_id: 'project-old', paths: ['chapters/ch01.md'] })
    emitChange({ project_id: 'project-current', source: 'watcher', paths: ['interactive/story/story-1.jsonl'] })
    await Promise.resolve()
    expect(apiMocks.listProjectChangeGroups).toHaveBeenCalledTimes(1)

    emitChange({ project_id: 'project-current', source: 'watcher', paths: ['chapters/ch01.md'] })
    await waitFor(() => expect(apiMocks.listProjectChangeGroups).toHaveBeenCalledTimes(2))
  })

  it('shares one global event invalidation across consumers and reuses prefetched threads', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const invalidateSpy = vi.spyOn(client, 'invalidateQueries')
    await prefetchProjectChangeReviewThread(client, 'project-current', 'run-1')
    render(
      <QueryClientProvider client={client}>
        <Harness projectId="project-current" />
        <Harness projectId="project-current" />
        <ThreadHarness projectId="project-current" threadID="run-1" />
      </QueryClientProvider>,
    )
    await waitFor(() => expect(apiMocks.listProjectChangeGroups).toHaveBeenCalledTimes(1))
    expect(apiMocks.getProjectChangeReviewThread).toHaveBeenCalledTimes(1)
    expect(apiMocks.getProjectChangeReviewThread).toHaveBeenCalledWith('project-current', 'run-1', undefined)

    emitChange({ project_id: 'project-current', action: 'snapshot_updated' })
    await waitFor(() => expect(apiMocks.listProjectChangeGroups).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(apiMocks.getProjectChangeReviewThread).toHaveBeenCalledTimes(2))
    expect(invalidateSpy).toHaveBeenCalledTimes(1)
  })
})
