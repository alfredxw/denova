import type { DiffFileDocument } from '@/features/diff/types'
import type { SnapshotFileStat } from '@/lib/api-client/types'

export type ChangeReviewDecision = 'accept' | 'reject'
export type ChangeReviewStatus = 'pending' | 'accepted' | 'rejected' | 'mixed'
export type ChangeApplyState = 'prepared' | 'applied' | 'reverted' | 'conflicted'

export interface WorkspaceChangeHunk {
  id: string
  before_start?: number
  before_end?: number
  after_start?: number
  after_end?: number
  before?: string
  after?: string
  old_string?: string
  new_string?: string
  review_status?: ChangeReviewStatus
}

export interface WorkspaceChangeEdit {
  id: string
  old_string?: string
  new_string?: string
  replacements?: number
  replace_all?: boolean
  review_status?: ChangeReviewStatus
  hunks?: WorkspaceChangeHunk[]
}

export interface WorkspaceChangeSet {
  id: string
  sequence?: number
  group_id: string
  path: string
  base_revision?: string
  revision?: string
  before_blob?: string
  after_blob?: string
  before_exists?: boolean
  after_exists?: boolean
  before_content?: string
  after_content?: string
  edits?: WorkspaceChangeEdit[]
  review_status: ChangeReviewStatus
  apply_state: ChangeApplyState
  reverts_id?: string
  replays_id?: string
  created_at: string
  origin?: string
  review_thread_id?: string
  run_id?: string
  session_id?: string
  tool_call_id?: string
}

export interface WorkspaceChangeCommentAnchor {
  kind?: string
  /** Snapshot side that owns the byte range. */
  side?: 'before' | 'after'
  /** Start/end are UTF-8 byte offsets, never JavaScript UTF-16 offsets. */
  encoding?: 'utf8-bytes-v1'
  revision?: string
  start?: number
  end?: number
  quote?: string
  prefix?: string
  suffix?: string
}

export interface WorkspaceChangeComment {
  /** Canonical workspace returned by the comment mutation envelope. */
  workspace?: string
  id: string
  group_id: string
  change_set_id?: string
  edit_id?: string
  hunk_id?: string
  body: string
  author?: string
  deleted?: boolean
  anchor?: WorkspaceChangeCommentAnchor
  /** Derived UI metadata for Agent feedback chips; not required in the ledger. */
  review_path?: string
  /** One-based line derived from the authoritative UTF-8 anchor. */
  review_line?: number
  created_at?: string
  updated_at?: string
}

export interface WorkspaceChangeGroup {
  id: string
  origin?: string
  review_thread_id?: string
  run_id?: string
  session_id?: string
  created_at: string
  review_status: ChangeReviewStatus
  apply_state: ChangeApplyState
  change_sets: WorkspaceChangeSet[]
  comments?: WorkspaceChangeComment[]
  can_undo?: boolean
  can_redo?: boolean
  pending_edit_count?: number
  comment_count?: number
}

export interface WorkspaceChangeGroupSummary {
  id: string
  origin?: string
  review_thread_id?: string
  run_id?: string
  session_id?: string
  created_at: string
  review_status: ChangeReviewStatus
  apply_state: ChangeApplyState
  change_sets?: WorkspaceChangeSet[]
  change_set_count?: number
  paths?: string[]
  files?: SnapshotFileStat[]
  base_id?: string
  dismissed?: boolean
  agent_touched_paths?: string[]
  comment_count?: number
  can_undo?: boolean
  can_redo?: boolean
  pending_edit_count?: number
}

export type ReviewThreadContinuity = 'continuous' | 'discontinuous' | 'conflicted'

/** Server-composed cumulative file projection for a review thread. */
export interface ReviewThreadFile extends DiffFileDocument {
  base_group_id: string
  base_change_set_id: string
  latest_group_id: string
  latest_change_set_id: string
  group_ids: string[]
  change_set_ids: string[]
  pending_edit_ids: string[]
  review_status: ChangeReviewStatus
  apply_state: ChangeApplyState
  continuity: ReviewThreadContinuity
  /** Earlier, non-contiguous changes excluded from the displayed snapshot. */
  omitted_iteration_count?: number
}

/** Durable review identity spanning one or more independent Agent runs. */
export interface ReviewThread {
  id: string
  latest_group_id: string
  groups: WorkspaceChangeGroupSummary[]
  comments: WorkspaceChangeComment[]
  files: ReviewThreadFile[]
  created_at?: string
  updated_at?: string
  review_status?: ChangeReviewStatus
  apply_state?: ChangeApplyState
  pending_edit_count?: number
  comment_count?: number
}

export interface WorkspaceChangeEvent {
  /** Stable Project identity for routing background and AgentChat events. */
  project_id?: string
  /** Canonical workspace identity emitted by the backend. */
  workspace?: string
  /** Ephemeral filesystem invalidations use watcher; durable Agent events omit it. */
  source?: string
  /** Re-read canonical workspace state because an event suffix was unavailable. */
  resync?: boolean
  changes?: WorkspaceFileChange[]
  change_group_id?: string
  group_id?: string
  change_set_id?: string
  path?: string
  paths?: string[]
  affected_paths?: string[]
  action?: string
}

/** Describes the minimum UI invalidation required after a workspace mutation. */
export type WorkspaceChangeImpact = 'content' | 'structure'

/** Identifies the mounted surface that already owns the canonical mutation result. */
export type WorkspaceChangeOrigin = 'external' | 'files-tab' | 'project-page'

export interface WorkspaceChangeMetadata {
  impact: WorkspaceChangeImpact
  origin: WorkspaceChangeOrigin
}

export type WorkspaceFileChangeType = 'added' | 'updated' | 'deleted'

export interface WorkspaceFileChange {
  path: string
  type: WorkspaceFileChangeType
}

export function workspaceChangeImpact(event: WorkspaceChangeEvent): WorkspaceChangeImpact {
  if (event.resync) return 'structure'
  const changes = event.changes ?? []
  return changes.length > 0 && changes.every((change) => change.type === 'updated')
    ? 'content'
    : 'structure'
}

export function workspaceChangePaths(event: WorkspaceChangeEvent): string[] {
  return Array.from(new Set([
    ...(event.affected_paths ?? []),
    ...(event.paths ?? []),
    ...((event.changes ?? []).map((change) => change.path)),
    ...(event.path ? [event.path] : []),
  ].filter(Boolean)))
}

export function isWorkspaceChangeForWorkspace(event: Pick<WorkspaceChangeEvent, 'workspace'> | null | undefined, workspace: string): boolean {
  // Once a workspace is active, identity-less events are unsafe: they may be a
  // late receipt from the previously active workspace.
  return workspace ? event?.workspace === workspace : !event?.workspace
}

export function isProjectChangeForProject(event: Pick<WorkspaceChangeEvent, 'project_id'> | null | undefined, projectId: string): boolean {
  return projectId ? event?.project_id === projectId : !event?.project_id
}

export interface ReviewWorkspaceChangeRequest {
  decision: ChangeReviewDecision
  change_set_id?: string
  edit_ids?: string[]
  base_revision?: string
}

export interface CreateWorkspaceChangeCommentRequest {
  group_id: string
  path?: string
  change_set_id?: string
  edit_id?: string
  hunk_id?: string
  body: string
  anchor?: WorkspaceChangeCommentAnchor
}

export interface WorkspaceChangeMutationResult {
  /** Stable Project identity that held the server-side mutation lease. */
  project_id?: string
  /** Canonical workspace that held the server-side mutation lease. */
  workspace?: string
  group?: WorkspaceChangeGroup
  change_group?: WorkspaceChangeGroup
  affected_paths?: string[]
  paths?: string[]
  path?: string
  message?: string
}

export function groupPaths(group?: Pick<WorkspaceChangeGroup, 'change_sets'> | null): string[] {
  if (!group) return []
  return Array.from(new Set(group.change_sets.map((changeSet) => changeSet.path).filter(Boolean)))
}
