import { useCallback, useEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'
import type { TFunction } from 'i18next'
import { APIError, withErrorLogID } from '@/lib/api-client/client'
import { createProjectComment, deleteProjectComment, listProjectComments, updateProjectComment, type UnifiedComment } from '@/lib/api-client/comments'
import { prepareProjectDraftsForRestore } from '@/hooks/useAutoSave'
import { dismissSnapshot, getVersionDiff, listSnapshots, undoTurnSnapshot } from '@/lib/api-client/versions'
import type { VersionEntry, VersionFileDiff } from '@/lib/api-client/types'
import type { ReviewFeedbackSelection } from './agent/ReviewFeedbackTray'
import {
  workspaceChangePaths, type CreateWorkspaceChangeCommentRequest, type ReviewThread, type ReviewThreadFile,
  type WorkspaceChangeComment, type WorkspaceChangeEvent, type WorkspaceChangeGroupSummary, type WorkspaceChangeMutationResult,
} from './types'

export interface ChangeReviewScopeRequest { id: number; threadID: string; groupID: string }
export interface ListProjectChangeGroupsOptions { status?: string; path?: string; runID?: string; sessionID?: string; reviewThreadID?: string }

export function workspaceChangeErrorMessage(t: TFunction, reason: unknown, fallbackKey: 'changes.operationFailed' | 'changes.loadFailed' = 'changes.operationFailed'): string {
  return withErrorLogID(reason instanceof APIError && reason.code ? t(`changes.error.${reason.code}`, { defaultValue: t(fallbackKey) }) : t(fallbackKey), reason)
}
export function logWorkspaceChangeError(scope: string, reason: unknown): void {
  console.warn(scope, reason instanceof APIError ? { status: reason.status, code: reason.code, details: reason.details, error: reason } : { error: reason })
}

function entryToGroupSummary(entry: VersionEntry): WorkspaceChangeGroupSummary {
  const id = entry.run_id || entry.id, paths = entry.changed_paths ?? entry.files?.map((f) => f.path) ?? [], dismissed = entry.dismissed === true
  return {
    id, origin: 'agent', review_thread_id: id, run_id: entry.run_id || id, session_id: entry.session_id,
    created_at: entry.created_at, review_status: dismissed ? 'accepted' : 'pending', apply_state: 'applied',
    change_set_count: paths.length, paths, files: entry.files, base_id: entry.base_id, dismissed,
    agent_touched_paths: entry.agent_touched_paths, can_undo: Boolean(entry.base_id) && paths.length > 0,
    can_redo: false, pending_edit_count: dismissed ? 0 : paths.length,
  }
}

const fileDiffToReviewFile = (snapshotId: string, file: VersionFileDiff): ReviewThreadFile => ({
  path: file.path, before_content: file.original ?? '', after_content: file.modified ?? '',
  before_exists: !file.missing_in_original, after_exists: !file.missing_in_modified,
  base_revision: file.before_sha256 ?? '', revision: file.after_sha256 ?? '', additions: file.additions, deletions: file.deletions,
  base_group_id: snapshotId, base_change_set_id: file.path, latest_group_id: snapshotId, latest_change_set_id: file.path,
  group_ids: [snapshotId], change_set_ids: [file.path], pending_edit_ids: [], review_status: 'pending', apply_state: 'applied', continuity: 'continuous',
})

const fromUnifiedDiffComment = (item: UnifiedComment, workspace = ''): WorkspaceChangeComment => ({
  workspace: workspace || undefined, id: item.id, group_id: item.target.snapshot_id || '', change_set_id: item.target.path || '',
  body: item.body, review_path: item.target.path || undefined, review_line: item.anchor.start_line || undefined,
  anchor: {
    kind: item.anchor.kind || 'text-range', side: item.target.side || 'after', encoding: 'utf8-bytes-v1',
    revision: item.anchor.content_sha256 || '', start: item.anchor.start, end: item.anchor.end,
    quote: item.anchor.quote, prefix: item.anchor.prefix, suffix: item.anchor.suffix,
  },
  created_at: item.created_at, updated_at: item.updated_at,
})

export async function listProjectChangeGroups(projectId: string, options: ListProjectChangeGroupsOptions = {}): Promise<WorkspaceChangeGroupSummary[]> {
  return (await listSnapshots(projectId, { source: 'turn', sessionId: options.sessionID, limit: 50 }))
    .map(entryToGroupSummary)
    .filter((s) => (!options.runID || s.run_id === options.runID || s.id === options.runID) && (options.status !== 'pending' || !s.dismissed) && (!options.path || (s.paths ?? []).includes(options.path)))
}

export async function getProjectChangeReviewThread(projectId: string, id: string, baseId?: string): Promise<ReviewThread> {
  const [diff, commentData] = await Promise.all([
    getVersionDiff(projectId, id, undefined, baseId ? 'range' : 'parent', 'all', baseId),
    listProjectComments(projectId, { kind: 'diff', snapshotId: id }),
  ])
  const entry = diff.version, snapshotId = entry.run_id || entry.id || id, summary = entryToGroupSummary(entry)
  const comments = commentData.comments.map((c) => fromUnifiedDiffComment(c, commentData.workspace))
  summary.comment_count = comments.length
  return {
    id: snapshotId, latest_group_id: snapshotId, groups: [summary], files: (diff.files ?? []).map((f) => fileDiffToReviewFile(snapshotId, f)),
    comments, created_at: entry.created_at, updated_at: entry.created_at, review_status: summary.review_status,
    apply_state: 'applied', pending_edit_count: summary.pending_edit_count, comment_count: comments.length,
  }
}

export async function dismissProjectChangeGroup(projectId: string, id: string): Promise<WorkspaceChangeMutationResult> {
  await dismissSnapshot(projectId, id); return { project_id: projectId, affected_paths: [] }
}
export async function undoProjectChangeGroup(projectId: string, id: string, paths?: string[]): Promise<WorkspaceChangeMutationResult> {
  const prep = await prepareProjectDraftsForRestore(projectId, paths, 'auto')
  if (prep.status === 'conflict' || prep.status === 'failed') {
    throw new Error(`Unsaved editor conflict prevents undoing changes: ${prep.items.join(', ')}`)
  }
  const result = await undoTurnSnapshot(projectId, id, paths)
  return { project_id: projectId, affected_paths: result.restored_paths ?? [], message: result.message }
}
export async function createProjectChangeComment(projectId: string, req: CreateWorkspaceChangeCommentRequest): Promise<WorkspaceChangeComment> {
  const data = await createProjectComment(projectId, {
    target: { kind: 'diff', snapshot_id: req.group_id, path: req.path || req.change_set_id || '', side: req.anchor?.side === 'before' ? 'before' : 'after' },
    body: req.body,
    anchor: {
      kind: req.anchor?.kind || 'text-range', encoding: 'utf8-bytes-v1',
      content_sha256: req.anchor?.revision?.startsWith('sha256:') ? req.anchor.revision : undefined,
      start: req.anchor?.start ?? 0, end: req.anchor?.end ?? 0,
      quote: req.anchor?.quote, prefix: req.anchor?.prefix, suffix: req.anchor?.suffix, display_quote: req.anchor?.quote,
    },
  })
  return fromUnifiedDiffComment(data.comment, data.workspace)
}
export const updateProjectChangeComment = async (projectId: string, id: string, body: string) => {
  const d = await updateProjectComment(projectId, id, body); return fromUnifiedDiffComment(d.comment, d.workspace)
}
export const deleteProjectChangeComment = async (projectId: string, id: string) => {
  const d = await deleteProjectComment(projectId, id); return fromUnifiedDiffComment(d.comment, d.workspace)
}

export const projectChangeKeys = {
  all: ['project-change-groups'] as const,
  lists: () => ['project-change-groups', 'list'] as const,
  list: (projectId: string, options: ListProjectChangeGroupsOptions) => ['project-change-groups', 'list', projectId, options] as const,
  reviewThreads: () => ['project-change-groups', 'thread'] as const,
  reviewThread: (projectId: string, id: string, baseId = '') => ['project-change-groups', 'thread', projectId, id, baseId] as const,
}

const reviewThreadOptions = (projectId: string, id: string, baseId = '') => ({
  queryKey: projectChangeKeys.reviewThread(projectId, id, baseId),
  queryFn: () => getProjectChangeReviewThread(projectId, id, baseId || undefined),
  staleTime: 5_000,
})
export const prefetchProjectChangeReviewThread = (queryClient: QueryClient, projectId: string, id: string) =>
  (projectId && id ? queryClient.prefetchQuery(reviewThreadOptions(projectId, id)) : Promise.resolve())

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
      const paths = new Set<string>()
      const visit = (v: unknown, d: number) => {
        if (d > 4 || v == null) return
        if (Array.isArray(v)) { v.forEach((i) => visit(i, d + 1)); return }
        if (typeof v !== 'object') return
        const rec = v as Record<string, unknown>, add = (x: unknown) => { const p = typeof x === 'string' ? normPath(x) : ''; if (p) paths.add(p) }
        add(rec.path); if (Array.isArray(rec.paths)) rec.paths.forEach(add)
        visit(rec.files, d + 1); visit(rec.groups, d + 1)
      }
      visit(query.state.data, 0)
      return [...paths].some((c) => eventPaths.some((ev) => c === ev || c.startsWith(`${ev}/`) || ev.startsWith(`${c}/`)))
    },
  })
}

function useWorkspaceChangeInvalidation(queryClient: QueryClient) {
  useEffect(() => {
    let sub = subscriptions.get(queryClient)
    if (!sub) {
      sub = { consumers: 0, listener: (raw) => { const detail = (raw as CustomEvent<WorkspaceChangeEvent>).detail; if (detail?.project_id) void invalidateProjectChangeQueries(queryClient, detail.project_id, detail) } }
      subscriptions.set(queryClient, sub); window.addEventListener('nova:workspace-change', sub.listener)
    }
    sub.consumers += 1
    return () => { sub.consumers -= 1; if (sub.consumers <= 0) { window.removeEventListener('nova:workspace-change', sub.listener); subscriptions.delete(queryClient) } }
  }, [queryClient])
}

export function useProjectChangeGroups(projectId: string, options: ListProjectChangeGroupsOptions = {}) {
  useWorkspaceChangeInvalidation(useQueryClient())
  return useQuery({ queryKey: projectChangeKeys.list(projectId, options), queryFn: () => listProjectChangeGroups(projectId, options), enabled: Boolean(projectId), staleTime: 10_000 })
}

export function useProjectChangeReviewThread(projectId: string, id: string, baseId = '') {
  useWorkspaceChangeInvalidation(useQueryClient())
  return useQuery({ ...reviewThreadOptions(projectId, id, baseId), enabled: Boolean(projectId && id) })
}

/** Coordinates the snapshot diff Review surface with durable unified comments. */
export function useWritingChangeReview({ projectId = '', workspace, contextKey, hostActive, selectedFile, agentVisible, onBeforeOpen, onShowAgent }: {
  projectId?: string; workspace: string; contextKey: string; hostActive: boolean
  selectedFile: string | null; agentVisible: boolean; onBeforeOpen: () => boolean | Promise<boolean>; onShowAgent: () => void
}) {
  const queryClient = useQueryClient()
  const [activeReviewRequest, setActiveReviewRequest] = useState<ChangeReviewScopeRequest | null>(null)
  const [reviewFeedback, setReviewFeedback] = useState<ReviewFeedbackSelection | null>(null)
  const [submittedReviewCommentIDs, setSubmittedReviewCommentIDs] = useState<ReadonlySet<string>>(() => new Set())
  const selectedFileRef = useRef(selectedFile), reviewRequestIDRef = useRef(0)

  useEffect(() => { if (selectedFileRef.current !== selectedFile) setActiveReviewRequest(null); selectedFileRef.current = selectedFile }, [selectedFile])
  useEffect(() => { setActiveReviewRequest(null); setReviewFeedback(null); setSubmittedReviewCommentIDs(new Set()) }, [contextKey, workspace])
  useEffect(() => { if (!hostActive) setActiveReviewRequest(null) }, [hostActive])

  return {
    activeReviewRequest, activeReviewThreadID: activeReviewRequest?.threadID || '', reviewFeedback, submittedReviewCommentIDs,
    openChangeReview: useCallback(async (threadID: string, groupID = '') => {
      if (!threadID || !(await onBeforeOpen())) return false
      setActiveReviewRequest({ id: ++reviewRequestIDRef.current, threadID, groupID }); return true
    }, [onBeforeOpen]),
    closeChangeReview: useCallback(() => setActiveReviewRequest(null), []),
    selectReviewFeedback: useCallback((reviewThreadId: string, comments: WorkspaceChangeComment[]) => {
      const pending = comments.filter((c) => !c.deleted && !submittedReviewCommentIDs.has(c.id))
      setReviewFeedback(pending.length ? { source: 'workspace_change', reviewThreadId, comments: pending } : null)
      if (pending.length && !agentVisible) onShowAgent()
    }, [agentVisible, onShowAgent, submittedReviewCommentIDs]),
    removeReviewFeedback: useCallback((commentID: string) => {
      setReviewFeedback((cur) => { const c = cur?.comments.filter((x) => x.id !== commentID) ?? []; return cur && c.length ? { ...cur, comments: c } : null })
      if (projectId) void deleteProjectChangeComment(projectId, commentID).then(() => invalidateProjectChangeQueries(queryClient, projectId)).catch((e) => logWorkspaceChangeError('Failed to delete diff review comment', e))
    }, [projectId, queryClient]),
    submitReviewFeedback: useCallback((fb: ReviewFeedbackSelection) => {
      setSubmittedReviewCommentIDs((cur) => new Set([...cur, ...fb.comments.map((c) => c.id)]))
      setReviewFeedback((cur) => (cur?.reviewThreadId === fb.reviewThreadId ? null : cur))
    }, []),
    restoreReviewFeedback: useCallback((fb: ReviewFeedbackSelection) => {
      const restored = new Set(fb.comments.map((c) => c.id))
      setSubmittedReviewCommentIDs((cur) => new Set([...cur].filter((id) => !restored.has(id))))
      setReviewFeedback((cur) => (cur?.reviewThreadId === fb.reviewThreadId ? cur : fb))
    }, []),
  }
}
