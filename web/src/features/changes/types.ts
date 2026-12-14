import type { DiffFileDocument } from '@/features/diff/types'
import type { SnapshotFileStat } from '@/lib/api-client/types'

export type ChangeReviewStatus = 'pending' | 'accepted' | 'rejected' | 'mixed'
export type ChangeApplyState = 'prepared' | 'applied' | 'reverted' | 'conflicted'
export type ReviewThreadContinuity = 'continuous' | 'discontinuous' | 'conflicted'
export type WorkspaceChangeImpact = 'content' | 'structure'
export type WorkspaceChangeOrigin = 'external' | 'files-tab' | 'project-page'
export type WorkspaceFileChangeType = 'added' | 'updated' | 'deleted'

export interface WorkspaceChangeCommentAnchor {
  kind?: string; side?: 'before' | 'after'
  /** Start/end are UTF-8 byte offsets, never JavaScript UTF-16 offsets. */
  encoding?: 'utf8-bytes-v1'; revision?: string; start?: number; end?: number; quote?: string; prefix?: string; suffix?: string
}

export interface WorkspaceChangeComment {
  workspace?: string; id: string; group_id: string; change_set_id?: string; edit_id?: string; hunk_id?: string
  body: string; author?: string; deleted?: boolean; anchor?: WorkspaceChangeCommentAnchor
  review_path?: string; review_line?: number; created_at?: string; updated_at?: string
}

export interface WorkspaceChangeGroupSummary {
  id: string; origin?: string; review_thread_id?: string; run_id?: string; session_id?: string; created_at: string
  review_status: ChangeReviewStatus; apply_state: ChangeApplyState; change_set_count?: number; paths?: string[]
  files?: SnapshotFileStat[]; base_id?: string; dismissed?: boolean; agent_touched_paths?: string[]
  comment_count?: number; can_undo?: boolean; can_redo?: boolean; pending_edit_count?: number
}

export interface ReviewThreadFile extends DiffFileDocument {
  base_group_id: string; base_change_set_id: string; latest_group_id: string; latest_change_set_id: string
  group_ids: string[]; change_set_ids: string[]; pending_edit_ids: string[]
  review_status: ChangeReviewStatus; apply_state: ChangeApplyState; continuity: ReviewThreadContinuity; omitted_iteration_count?: number
}

export interface ReviewThread {
  id: string; latest_group_id: string; groups: WorkspaceChangeGroupSummary[]; comments: WorkspaceChangeComment[]; files: ReviewThreadFile[]
  created_at?: string; updated_at?: string; review_status?: ChangeReviewStatus; apply_state?: ChangeApplyState
  pending_edit_count?: number; comment_count?: number
}

export interface WorkspaceFileChange { path: string; type: WorkspaceFileChangeType }
export interface WorkspaceChangeMetadata { impact: WorkspaceChangeImpact; origin: WorkspaceChangeOrigin }

export interface WorkspaceChangeEvent {
  project_id?: string; workspace?: string; source?: string; resync?: boolean; changes?: WorkspaceFileChange[]
  change_group_id?: string; group_id?: string; change_set_id?: string; path?: string; paths?: string[]; affected_paths?: string[]; action?: string
}

export interface CreateWorkspaceChangeCommentRequest {
  group_id: string; path?: string; change_set_id?: string; edit_id?: string; hunk_id?: string; body: string; anchor?: WorkspaceChangeCommentAnchor
}

export interface WorkspaceChangeMutationResult { project_id?: string; workspace?: string; affected_paths?: string[]; message?: string }

export function workspaceChangeImpact(event: WorkspaceChangeEvent): WorkspaceChangeImpact {
  if (event.resync) return 'structure'
  const changes = event.changes ?? []
  return changes.length > 0 && changes.every((c) => c.type === 'updated') ? 'content' : 'structure'
}

export function workspaceChangePaths(event: WorkspaceChangeEvent): string[] {
  return [...new Set([...(event.affected_paths ?? []), ...(event.paths ?? []), ...(event.changes ?? []).map((c) => c.path), ...(event.path ? [event.path] : [])].filter(Boolean))]
}

export function isProjectChangeForProject(event: Pick<WorkspaceChangeEvent, 'project_id'> | null | undefined, projectId: string): boolean {
  return projectId ? event?.project_id === projectId : !event?.project_id
}
