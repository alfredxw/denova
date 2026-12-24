import { jsonHeaders, requestJSON, sendJSON } from './client'
import { projectAPIPath } from './project-scope'
import type { VersionCommandResult, VersionDiff, VersionDiffComparison, VersionEntry, VersionRestorePlan, VersionRestoreResult, VersionStatus } from './types'

export const versionQueryKeys = {
  all: ['versions'] as const,
  status: (projectId: string) => ['versions', 'status', projectId] as const,
  history: (projectId: string, limit: number) => ['versions', 'history', projectId, limit] as const,
  turns: (projectId: string, sessionId = '') => ['versions', 'turns', projectId, sessionId] as const,
  diff: (projectId: string, versionId: string, comparison: VersionDiffComparison, baseId = '') => ['versions', 'diff', projectId, versionId, comparison, baseId] as const,
}

export interface ListSnapshotsOptions { source?: string; sessionId?: string; limit?: number }

export async function listSnapshots(projectId: string, options: ListSnapshotsOptions = {}): Promise<VersionEntry[]> {
  const query = new URLSearchParams()
  if (options.source) query.set('source', options.source)
  if (options.sessionId) query.set('session_id', options.sessionId)
  if (options.limit) query.set('limit', String(options.limit))
  const data = await requestJSON<{ snapshots?: VersionEntry[] }>(`${projectAPIPath(projectId, 'snapshots')}${query.size ? `?${query}` : ''}`)
  return Array.isArray(data.snapshots) ? data.snapshots : []
}

export async function getVersionStatus(projectId: string): Promise<VersionStatus> {
  const status = await requestJSON<VersionStatus>(projectAPIPath(projectId, 'snapshots/status'))
  return { ...status, changes: status.changes ?? [] }
}

export const getVersions = (projectId: string, limit = 30) => listSnapshots(projectId, { limit })
export const createVersion = (projectId: string, message = '') =>
  sendJSON<VersionCommandResult>(projectAPIPath(projectId, 'snapshots'), 'POST', { message }, { timeoutMs: 60_000 })

export function getVersionDiff(
  projectId: string, id: string, path?: string, comparison: VersionDiffComparison = 'workspace',
  view: 'all' | 'initial' = 'all', baseId?: string,
): Promise<VersionDiff> {
  const query = new URLSearchParams({ comparison })
  if (path) query.set('path', path)
  if (baseId) query.set('base', baseId)
  if (view === 'initial') query.set('view', view)
  return requestJSON(`${projectAPIPath(projectId, `snapshots/${encodeURIComponent(id)}/diff`)}?${query}`)
}

const restorePayload = (paths?: string[], mode?: 'snapshot' | 'undo_turn') => {
  const payload: { paths?: string[]; mode?: 'snapshot' | 'undo_turn' } = {}
  if (paths?.length) payload.paths = paths
  if (mode) payload.mode = mode
  return payload.paths || payload.mode ? payload : undefined
}

export const getVersionRestorePlan = (projectId: string, id: string, paths?: string[]) =>
  sendJSON<VersionRestorePlan>(projectAPIPath(projectId, `snapshots/${encodeURIComponent(id)}/restore-plan`), 'POST', restorePayload(paths), { headers: jsonHeaders })
export const restoreVersion = (projectId: string, id: string, paths?: string[]) =>
  sendJSON<VersionRestoreResult>(projectAPIPath(projectId, `snapshots/${encodeURIComponent(id)}/restore`), 'POST', restorePayload(paths), { headers: jsonHeaders, timeoutMs: 60_000 })
export const undoTurnSnapshot = (projectId: string, id: string, paths?: string[]) =>
  sendJSON<VersionRestoreResult>(projectAPIPath(projectId, `snapshots/${encodeURIComponent(id)}/restore`), 'POST', restorePayload(paths, 'undo_turn'), { headers: jsonHeaders, timeoutMs: 60_000 })
export const dismissSnapshot = async (projectId: string, id: string): Promise<VersionEntry> =>
  (await requestJSON<{ snapshot: VersionEntry }>(projectAPIPath(projectId, `snapshots/${encodeURIComponent(id)}/dismiss`), { method: 'POST', headers: jsonHeaders })).snapshot
