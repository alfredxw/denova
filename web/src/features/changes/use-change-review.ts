import { useEffect } from 'react'
import { useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'
import { getProjectChangeReviewThread, listProjectChangeGroups, type ListProjectChangeGroupsOptions } from './api'
import { workspaceChangePaths, type WorkspaceChangeEvent } from './types'

export const projectChangeKeys = {
  all: ['project-change-groups'] as const,
  lists: () => [...projectChangeKeys.all, 'list'] as const,
  list: (projectId: string, options: ListProjectChangeGroupsOptions) => [...projectChangeKeys.lists(), projectId, options] as const,
  reviewThreads: () => [...projectChangeKeys.all, 'thread'] as const,
  reviewThread: (projectId: string, id: string, baseId = '') => [...projectChangeKeys.reviewThreads(), projectId, id, baseId] as const,
}

const reviewThreadOptions = (projectId: string, id: string, baseId = '') => ({
  queryKey: projectChangeKeys.reviewThread(projectId, id, baseId),
  queryFn: () => getProjectChangeReviewThread(projectId, id, baseId || undefined),
  staleTime: 5_000,
})

/** Warms the same cache entry consumed by the full review surface. */
export function prefetchProjectChangeReviewThread(queryClient: QueryClient, projectId: string, id: string) {
  return projectId && id ? queryClient.prefetchQuery(reviewThreadOptions(projectId, id)) : Promise.resolve()
}

const subscriptions = new WeakMap<QueryClient, { consumers: number; listener: (event: Event) => void }>()
const normPath = (path: string) => path.trim().replaceAll('\\', '/').replace(/^\.\//, '').replace(/\/+$/, '')

export function invalidateProjectChangeQueries(queryClient: QueryClient, projectId: string, event?: WorkspaceChangeEvent) {
  if (!projectId) return Promise.resolve()
  const eventPaths = event ? workspaceChangePaths(event).map(normPath).filter(Boolean) : []
  const pathScoped = event?.source === 'watcher' && !event.resync && eventPaths.length > 0
  return queryClient.invalidateQueries({
    predicate: (query) => {
      if (query.queryKey[0] !== projectChangeKeys.all[0] || query.queryKey[2] !== projectId) return false
      if (!pathScoped) return true
      return cachedProjectChangePaths(query.state.data).some((cached) =>
        eventPaths.some((ev) => cached === ev || cached.startsWith(`${ev}/`) || ev.startsWith(`${cached}/`)),
      )
    },
  })
}

function cachedProjectChangePaths(data: unknown): string[] {
  const paths = new Set<string>()
  const add = (value: unknown) => { const p = typeof value === 'string' ? normPath(value) : ''; if (p) paths.add(p) }
  const visit = (value: unknown, depth: number) => {
    if (depth > 4 || value == null) return
    if (Array.isArray(value)) { value.forEach((item) => visit(item, depth + 1)); return }
    if (typeof value !== 'object') return
    const rec = value as Record<string, unknown>
    add(rec.path)
    if (Array.isArray(rec.paths)) rec.paths.forEach(add)
    visit(rec.files, depth + 1)
    visit(rec.groups, depth + 1)
  }
  visit(data, 0)
  return [...paths]
}

function subscribeWorkspaceChangeEvents(queryClient: QueryClient) {
  let sub = subscriptions.get(queryClient)
  if (!sub) {
    sub = {
      consumers: 0,
      listener: (rawEvent) => {
        const detail = (rawEvent as CustomEvent<WorkspaceChangeEvent>).detail
        if (detail?.project_id) void invalidateProjectChangeQueries(queryClient, detail.project_id, detail)
      },
    }
    subscriptions.set(queryClient, sub)
    window.addEventListener('nova:workspace-change', sub.listener)
  }
  sub.consumers += 1
  return () => {
    sub.consumers -= 1
    if (sub.consumers > 0) return
    window.removeEventListener('nova:workspace-change', sub.listener)
    subscriptions.delete(queryClient)
  }
}

export function useProjectChangeGroups(projectId: string, options: ListProjectChangeGroupsOptions = {}) {
  const queryClient = useQueryClient()
  useEffect(() => subscribeWorkspaceChangeEvents(queryClient), [queryClient])
  return useQuery({ queryKey: projectChangeKeys.list(projectId, options), queryFn: () => listProjectChangeGroups(projectId, options), enabled: Boolean(projectId), staleTime: 10_000 })
}

export function useProjectChangeReviewThread(projectId: string, id: string, baseId = '') {
  const queryClient = useQueryClient()
  useEffect(() => subscribeWorkspaceChangeEvents(queryClient), [queryClient])
  return useQuery({ ...reviewThreadOptions(projectId, id, baseId), enabled: Boolean(projectId && id) })
}
