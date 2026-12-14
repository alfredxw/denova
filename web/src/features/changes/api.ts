import type { TFunction } from 'i18next'
import { APIError, withErrorLogID } from '@/lib/api-client/client'
import { createProjectComment, deleteProjectComment, listProjectComments, updateProjectComment, type UnifiedComment } from '@/lib/api-client/comments'
import { dismissSnapshot, getVersionDiff, listSnapshots, undoTurnSnapshot } from '@/lib/api-client/versions'
import type { VersionEntry, VersionFileDiff } from '@/lib/api-client/types'
import type {
  CreateWorkspaceChangeCommentRequest, ReviewThread, ReviewThreadFile,
  WorkspaceChangeComment, WorkspaceChangeGroupSummary, WorkspaceChangeMutationResult,
} from './types'

export interface ListProjectChangeGroupsOptions {
  status?: string
  path?: string
  runID?: string
  sessionID?: string
  reviewThreadID?: string
}

export function workspaceChangeErrorMessage(t: TFunction, reason: unknown, fallbackKey: 'changes.operationFailed' | 'changes.loadFailed' = 'changes.operationFailed'): string {
  const msg = reason instanceof APIError && reason.code ? t(`changes.error.${reason.code}`, { defaultValue: t(fallbackKey) }) : t(fallbackKey)
  return withErrorLogID(msg, reason)
}

export function logWorkspaceChangeError(scope: string, reason: unknown): void {
  if (reason instanceof APIError) console.warn(scope, { status: reason.status, code: reason.code, details: reason.details, error: reason })
  else console.warn(scope, { error: reason })
}

function entryToGroupSummary(entry: VersionEntry): WorkspaceChangeGroupSummary {
  const id = entry.run_id || entry.id
  const paths = entry.changed_paths ?? entry.files?.map((f) => f.path) ?? []
  const dismissed = entry.dismissed === true
  return {
    id, origin: 'agent', review_thread_id: id, run_id: entry.run_id || id, session_id: entry.session_id,
    created_at: entry.created_at, review_status: dismissed ? 'accepted' : 'pending', apply_state: 'applied',
    change_set_count: paths.length, paths, files: entry.files, base_id: entry.base_id, dismissed,
    agent_touched_paths: entry.agent_touched_paths, can_undo: Boolean(entry.base_id) && paths.length > 0,
    can_redo: false, pending_edit_count: dismissed ? 0 : paths.length,
  }
}

function fileDiffToReviewFile(snapshotId: string, file: VersionFileDiff): ReviewThreadFile {
  return {
    path: file.path, before_content: file.original ?? '', after_content: file.modified ?? '',
    before_exists: !file.missing_in_original, after_exists: !file.missing_in_modified,
    base_revision: file.before_sha256 ?? '', revision: file.after_sha256 ?? '',
    additions: file.additions, deletions: file.deletions,
    base_group_id: snapshotId, base_change_set_id: file.path, latest_group_id: snapshotId, latest_change_set_id: file.path,
    group_ids: [snapshotId], change_set_ids: [file.path], pending_edit_ids: [],
    review_status: 'pending', apply_state: 'applied', continuity: 'continuous',
  }
}

function fromUnifiedDiffComment(item: UnifiedComment, workspace = ''): WorkspaceChangeComment {
  return {
    workspace: workspace || undefined, id: item.id, group_id: item.target.snapshot_id || '',
    change_set_id: item.target.path || '', body: item.body,
    review_path: item.target.path || undefined, review_line: item.anchor.start_line || undefined,
    anchor: {
      kind: item.anchor.kind || 'text-range', side: item.target.side || 'after', encoding: 'utf8-bytes-v1',
      revision: item.anchor.content_sha256 || '', start: item.anchor.start, end: item.anchor.end,
      quote: item.anchor.quote, prefix: item.anchor.prefix, suffix: item.anchor.suffix,
    },
    created_at: item.created_at, updated_at: item.updated_at,
  }
}

export async function listProjectChangeGroups(projectId: string, options: ListProjectChangeGroupsOptions = {}): Promise<WorkspaceChangeGroupSummary[]> {
  const entries = await listSnapshots(projectId, { source: 'turn', sessionId: options.sessionID, limit: 50 })
  return entries.map(entryToGroupSummary).filter((s) => (
    (!options.runID || s.run_id === options.runID || s.id === options.runID)
    && (options.status !== 'pending' || !s.dismissed)
    && (!options.path || (s.paths ?? []).includes(options.path))
  ))
}

export async function getProjectChangeReviewThread(projectId: string, id: string, baseId?: string): Promise<ReviewThread> {
  const [diff, commentData] = await Promise.all([
    getVersionDiff(projectId, id, undefined, baseId ? 'range' : 'parent', 'all', baseId),
    listProjectComments(projectId, { kind: 'diff', snapshotId: id }),
  ])
  const entry = diff.version
  const snapshotId = entry.run_id || entry.id || id
  const summary = entryToGroupSummary(entry)
  const comments = commentData.comments.map((c) => fromUnifiedDiffComment(c, commentData.workspace))
  summary.comment_count = comments.length
  return {
    id: snapshotId, latest_group_id: snapshotId, groups: [summary],
    files: (diff.files ?? []).map((f) => fileDiffToReviewFile(snapshotId, f)), comments,
    created_at: entry.created_at, updated_at: entry.created_at, review_status: summary.review_status,
    apply_state: 'applied', pending_edit_count: summary.pending_edit_count, comment_count: comments.length,
  }
}

export async function dismissProjectChangeGroup(projectId: string, id: string): Promise<WorkspaceChangeMutationResult> {
  await dismissSnapshot(projectId, id)
  return { project_id: projectId, affected_paths: [] }
}

export async function undoProjectChangeGroup(projectId: string, id: string, paths?: string[]): Promise<WorkspaceChangeMutationResult> {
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

export async function updateProjectChangeComment(projectId: string, id: string, body: string): Promise<WorkspaceChangeComment> {
  const data = await updateProjectComment(projectId, id, body)
  return fromUnifiedDiffComment(data.comment, data.workspace)
}

export async function deleteProjectChangeComment(projectId: string, id: string): Promise<WorkspaceChangeComment> {
  const data = await deleteProjectComment(projectId, id)
  return fromUnifiedDiffComment(data.comment, data.workspace)
}
