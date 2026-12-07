import { jsonHeaders, requestJSON } from './client'
import { projectAPIPath } from './project-scope'
import type {
  VersionCommandResult,
  VersionDiff,
  VersionDiffComparison,
  VersionEntry,
  VersionRestorePlan,
  VersionRestoreResult,
  VersionStatus,
} from './types'

export const versionQueryKeys = {
  all: ['versions'] as const,
  status: (projectId: string) => ['versions', 'status', projectId] as const,
  history: (projectId: string, limit: number) => ['versions', 'history', projectId, limit] as const,
  turns: (projectId: string, sessionId = '') => ['versions', 'turns', projectId, sessionId] as const,
  diff: (projectId: string, versionId: string, comparison: VersionDiffComparison, baseId = '') =>
    ['versions', 'diff', projectId, versionId, comparison, baseId] as const,
}

export interface ListSnapshotsOptions {
  source?: string
  sessionId?: string
  limit?: number
}

export async function listSnapshots(projectId: string, options: ListSnapshotsOptions = {}): Promise<VersionEntry[]> {
  const query = new URLSearchParams()
  if (options.source) query.set('source', options.source)
  if (options.sessionId) query.set('session_id', options.sessionId)
  if (options.limit) query.set('limit', String(options.limit))
  const suffix = query.size ? `?${query.toString()}` : ''
  const data = await requestJSON<{ project_id?: string; snapshots?: VersionEntry[] }>(
    `${projectAPIPath(projectId, 'snapshots')}${suffix}`,
  )
  return Array.isArray(data.snapshots) ? data.snapshots : []
}

export async function getVersionStatus(projectId: string): Promise<VersionStatus> {
  const status = await requestJSON<VersionStatus>(projectAPIPath(projectId, 'snapshots/status'))
  return {
    ...status,
    changes: status.changes ?? [],
  }
}

export async function getVersions(projectId: string, limit = 30): Promise<VersionEntry[]> {
  return listSnapshots(projectId, { limit })
}

export async function createVersion(projectId: string, message = ''): Promise<VersionCommandResult> {
  return requestJSON(projectAPIPath(projectId, 'snapshots'), {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({ message }),
  })
}

export async function getVersionDiff(
  projectId: string,
  id: string,
  path?: string,
  comparison: VersionDiffComparison = 'workspace',
  view: 'all' | 'initial' = 'all',
  baseId?: string,
): Promise<VersionDiff> {
  const query = new URLSearchParams({ comparison })
  if (path) query.set('path', path)
  if (baseId) query.set('base', baseId)
  if (view === 'initial') query.set('view', view)
  return requestJSON(`${projectAPIPath(projectId, `snapshots/${encodeURIComponent(id)}/diff`)}?${query.toString()}`)
}

function restoreBody(paths?: string[], mode?: 'snapshot' | 'undo_turn') {
  const payload: { paths?: string[]; mode?: 'snapshot' | 'undo_turn' } = {}
  if (paths && paths.length > 0) payload.paths = paths
  if (mode) payload.mode = mode
  if (!payload.paths && !payload.mode) return undefined
  return JSON.stringify(payload)
}

export async function getVersionRestorePlan(projectId: string, id: string, paths?: string[]): Promise<VersionRestorePlan> {
  return requestJSON(projectAPIPath(projectId, `snapshots/${encodeURIComponent(id)}/restore-plan`), {
    method: 'POST',
    headers: jsonHeaders,
    body: restoreBody(paths),
  })
}

export async function restoreVersion(projectId: string, id: string, paths?: string[]): Promise<VersionRestoreResult> {
  return requestJSON(projectAPIPath(projectId, `snapshots/${encodeURIComponent(id)}/restore`), {
    method: 'POST',
    headers: jsonHeaders,
    body: restoreBody(paths),
  })
}

export async function undoTurnSnapshot(projectId: string, id: string, paths?: string[]): Promise<VersionRestoreResult> {
  return requestJSON(projectAPIPath(projectId, `snapshots/${encodeURIComponent(id)}/restore`), {
    method: 'POST',
    headers: jsonHeaders,
    body: restoreBody(paths, 'undo_turn'),
  })
}

export async function dismissSnapshot(projectId: string, id: string): Promise<VersionEntry> {
  const data = await requestJSON<{ project_id?: string; snapshot: VersionEntry }>(
    projectAPIPath(projectId, `snapshots/${encodeURIComponent(id)}/dismiss`),
    { method: 'POST', headers: jsonHeaders },
  )
  return data.snapshot
}
