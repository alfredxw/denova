import i18n from '@/i18n'
import { APIError, fetchAPI, jsonHeaders, parseSSEStream, readErrorMessage, requestJSON, type SSEEvent } from '@/lib/api-client'
import { projectAPIPath } from '@/lib/api-client/project-scope'
import { desktopBridge } from '@/lib/desktop'
import { queryClient } from '@/lib/query-client'
import type { SettingsPatch } from './merge-patch'
import { GLOBAL_SETTINGS_TARGET, projectSettingsTarget, settingsQueryKeys, settingsQueryOptions, type SettingsTarget } from './query'
import type {
  ComfyUIWorkflowCatalog, ComfyUIWorkflowSnapshot, DecisionEndpointSettings, DecisionPingResult, DecisionProfileSettings,
  ImageAPIEndpointSettings, ImageAPIProfileSettings, ImagePingResult,
  LayeredSettings, ModelCatalog, ModelDiscoveryResult, ModelEndpointSettings, ModelPingResult, ModelProfileSettings,
  SettingsLayer, UpdateApplyResult, UpdateCheckResult, UpdateInstallResult, UpdateNotesRange, UpdateNotesResult,
  UpdateStatus, WebAccessSettings, WebSearchTestResult,
} from './types'

export { GLOBAL_SETTINGS_TARGET, projectSettingsTarget, type SettingsTarget }
export { createSettingsMergePatch, type SettingsPatch } from './merge-patch'

interface SettingsFileResult { path: string; status: 'saved' | 'failed'; code?: string }
/** Keeps a failed multi-file save and its canonical readback together so callers reconcile before retrying. */
export class SettingsSaveError extends APIError {
  readonly snapshot: LayeredSettings
  constructor(error: APIError, snapshot: LayeredSettings, files: SettingsFileResult[]) {
    const byStatus = (s: 'saved' | 'failed') => files.filter(f => f.status === s).map(f => f.path).join(', '), saved = byStatus('saved')
    super(i18n.t(saved ? 'settings.partialSaveFailed' : 'settings.filesSaveFailed', { saved, failed: byStatus('failed') }), error)
    this.snapshot = snapshot; this.cause = error
  }
}

const settingsSaveFiles = (err: unknown): SettingsFileResult[] | null => {
  if (!(err instanceof APIError) || err.code !== 'settings_file_save_failed') return null
  const files = err.details?.files
  return Array.isArray(files) && files.length && files.every(f => f && typeof f.path === 'string' && (f.status === 'saved' || f.status === 'failed') && (f.code === undefined || typeof f.code === 'string')) ? files : null
}
const postJSON = <T>(path: string, body: unknown, signal?: AbortSignal, timeoutMs?: number): Promise<T> =>
  requestJSON(path, { method: 'POST', headers: jsonHeaders, body: JSON.stringify(body), signal, timeoutMs })

export const fetchSettingsTarget = (target: SettingsTarget): Promise<LayeredSettings> => queryClient.fetchQuery(settingsQueryOptions(target))
export const fetchSettings = () => fetchSettingsTarget(GLOBAL_SETTINGS_TARGET)
export const fetchProjectSettings = (projectId: string) => fetchSettingsTarget(projectSettingsTarget(projectId))
export async function refreshSettingsTarget(target: SettingsTarget): Promise<LayeredSettings> {
  const opts = settingsQueryOptions(target)
  await queryClient.invalidateQueries({ queryKey: opts.queryKey, exact: true, refetchType: 'none' })
  return queryClient.fetchQuery({ ...opts, staleTime: 0 })
}
export const refreshSettings = () => refreshSettingsTarget(GLOBAL_SETTINGS_TARGET)
export const refreshProjectSettings = (projectId: string) => refreshSettingsTarget(projectSettingsTarget(projectId))
/** Removes cached settings snapshots, primarily for tests and sign-out. */
export function invalidateSettingsCache(projectId?: string) {
  if (projectId === undefined) queryClient.removeQueries({ queryKey: settingsQueryKeys.all })
  else queryClient.removeQueries({ queryKey: settingsQueryKeys.project(projectId), exact: true })
}

function primeSettingsQuery(queryKey: readonly string[], snapshot: LayeredSettings, invalidateAll: boolean) {
  void queryClient.cancelQueries({ queryKey, exact: true })
  if (invalidateAll) void queryClient.invalidateQueries({ queryKey: settingsQueryKeys.all, refetchType: 'all', predicate: q => q.queryKey.length !== queryKey.length || q.queryKey.some((v, i) => v !== queryKey[i]) })
  queryClient.setQueryData(queryKey, snapshot)
}

export async function patchSettingsTarget(target: SettingsTarget, layer: SettingsLayer, changes: SettingsPatch, baseRevision?: string): Promise<LayeredSettings> {
  const queryKey = target.kind === 'project' ? settingsQueryKeys.project(target.projectId) : settingsQueryKeys.global()
  const path = target.kind === 'project' ? projectAPIPath(target.projectId, 'settings') : '/api/settings'
  try {
    const snapshot = await requestJSON<LayeredSettings>(path, { method: 'PATCH', headers: jsonHeaders, body: JSON.stringify({ layer, changes, ...(baseRevision ? { base_revision: baseRevision } : {}) }) })
    primeSettingsQuery(queryKey, snapshot, layer === 'user'); return snapshot
  } catch (error) {
    const files = settingsSaveFiles(error)
    if (!(error instanceof APIError) || !files) throw error
    let snapshot: LayeredSettings
    try { await queryClient.cancelQueries({ queryKey, exact: true }); snapshot = await refreshSettingsTarget(target) }
    catch (refreshError) { console.error('[settings] failed to refresh settings after a partial save', refreshError); throw error }
    primeSettingsQuery(queryKey, snapshot, layer === 'user')
    throw new SettingsSaveError(error, snapshot, files)
  }
}

export const patchSettings = (layer: SettingsLayer, changes: SettingsPatch, baseRevision?: string) => patchSettingsTarget(GLOBAL_SETTINGS_TARGET, layer, changes, baseRevision)
export const patchProjectSettings = (projectId: string, layer: SettingsLayer, changes: SettingsPatch, baseRevision?: string) => patchSettingsTarget(projectSettingsTarget(projectId), layer, changes, baseRevision)
/** Revokes one saved rule by stable ID so concurrent additions cannot be lost. */
export async function revokeAgentApprovalRule(id: string): Promise<LayeredSettings> {
  const snapshot = await requestJSON<LayeredSettings>(`/api/settings/agent-approval-rules/${encodeURIComponent(id)}`, { method: 'DELETE' })
  primeSettingsQuery(settingsQueryKeys.global(), snapshot, true); return snapshot
}

export const testWebSearch = (settings: WebAccessSettings, query: string, signal: AbortSignal) => postJSON<WebSearchTestResult>('/api/settings/web-search/test', { settings, query }, signal, 60_000)
export const checkForUpdate = (): Promise<UpdateCheckResult> => requestJSON('/api/update/check', { timeoutMs: 60_000 })
export const getUpdateNotes = (range: UpdateNotesRange, signal?: AbortSignal): Promise<UpdateNotesResult> =>
  requestJSON(`/api/update/notes?${new URLSearchParams({ to: range.toVersion, ...(range.fromVersion ? { from: range.fromVersion } : {}) })}`, { signal, timeoutMs: 60_000 })
export async function installUpdateStream(signal?: AbortSignal): Promise<ReadableStream<SSEEvent>> {
  const res = await fetchAPI('/api/update/install/stream', { method: 'POST', signal })
  if (!res.ok) throw new Error(await readErrorMessage(res))
  if (!res.body) throw new Error('No response body')
  return parseSSEStream(res.body)
}
export const applyUpdate = (when: 'now' | 'when_idle' | 'cancel' = 'now') => postJSON<UpdateApplyResult>('/api/update/apply', { when })
export const fetchModelCatalog = (signal?: AbortSignal): Promise<ModelCatalog> => requestJSON('/api/models/catalog', { signal })
export const discoverModels = (endpoint: ModelEndpointSettings, profile: ModelProfileSettings, signal?: AbortSignal) => postJSON<ModelDiscoveryResult>('/api/models/discover', { endpoint, profile }, signal, 60_000)
export const pingModelProfile = (endpoint: ModelEndpointSettings, profile: ModelProfileSettings, signal?: AbortSignal) => postJSON<ModelPingResult>('/api/models/ping', { endpoint, profile }, signal, 60_000)
export const pingImageProfile = (endpoint: ImageAPIEndpointSettings, profile: ImageAPIProfileSettings, signal?: AbortSignal) => postJSON<ImagePingResult>('/api/images/ping', { endpoint, profile }, signal, 60_000)
export const pingDecisionProfile = (endpoint: DecisionEndpointSettings, profile: DecisionProfileSettings, signal?: AbortSignal) => postJSON<DecisionPingResult>('/api/decision/ping', { endpoint, profile }, signal, 60_000)
export const uploadUpdate = (file: File): Promise<UpdateInstallResult> => { const body = new FormData(); body.append('file', file); return requestJSON('/api/update/upload', { method: 'POST', body, timeoutMs: 0 }) }
export const discoverComfyUIWorkflows = (endpoint: ImageAPIEndpointSettings, profile: ImageAPIProfileSettings, signal?: AbortSignal) => postJSON<ComfyUIWorkflowCatalog>('/api/images/comfyui/workflows/discover', { endpoint, profile }, signal, 60_000)
export const loadComfyUIWorkflow = (endpoint: ImageAPIEndpointSettings, profile: ImageAPIProfileSettings, path: string, signal?: AbortSignal) => postJSON<ComfyUIWorkflowSnapshot>('/api/images/comfyui/workflows/load', { endpoint, profile, path }, signal, 60_000)
export const getUpdateStatus = (signal?: AbortSignal): Promise<UpdateStatus> => desktopBridge() ? desktopBridge()!.updates.status() : requestJSON('/api/update/status', { signal, cache: 'no-store' })
