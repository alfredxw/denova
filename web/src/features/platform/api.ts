import i18n from '@/i18n'
import { APIError, jsonHeaders, requestJSON } from '@/lib/api-client/client'
import { errorMessage } from '@/lib/error-diagnostics'
import { remoteAccessIsLocal } from '@/features/remote-access/api'

export type PackageKind = 'plugin' | 'game'
export type ContributionContext = 'writing' | 'game' | 'general'
export type LocalizedText = { 'zh-CN': string; 'en-US': string }
export type ReleaseRef = { package: { kind: PackageKind; id: string }; releaseId: string }

export interface PageContribution { id: string; titleKey: string; viewId: string; agent?: { instructions: string; modelSlot: string; tools?: string[]; toolsets?: string[] } }
export interface Contributions {
  pages?: PageContribution[]
  tools?: { id: string; definition: string; agentContexts?: ContributionContext[] }[]
  toolsets?: { id: string; tools: string[] }[]
  commands?: { id: string; titleKey: string; contexts: ContributionContext[]; target: { kind: 'tool' | 'panel'; id: string } }[]
  panels?: { id: string; titleKey: string; contexts: ContributionContext[]; viewId: string }[]
}
export interface Manifest {
  id: string; version: string; apiMajor: number; minHostVersion: string; name: LocalizedText; description?: LocalizedText
  views?: { id: string; source: { kind: 'static' | 'backend'; path: string } }[]; runtime?: { backend?: unknown }
  settings?: { schema: string; defaults: string; uiSchema?: string }; projectContent?: string[]
  modelSlots?: { id: string; titleKey: string; kind: string; required: boolean }[]
  permissions: { required: string[]; optional: string[] }
  requires?: { pluginId: string; versionRange: string; contributions: string[] }[]
  contributes?: Contributions; definitions?: Contributions & { agents?: { id: string; definition: string }[] }
  game?: { cover?: string; setup?: { schema: string; defaults: string; uiSchema?: string }; viewId: string; storage: { kind: 'self' | 'story'; saveFormat?: string }; story?: { modelSlot: string }; uses?: { agents?: string[]; toolsets?: string[] } }
}
export interface Release { ref: ReleaseRef; manifest: Manifest; digest: string; installedAt: string; grants?: string[] }
export interface GitHubSource { url: string; ref: string; path: string; commit?: string }
export interface GitHubUpdate { status: 'current' | 'available'; source: GitHubSource }
export interface Installed { source?: GitHubSource; id: string; enabled: boolean; removed?: boolean; currentRelease: string; grants: string[]; releases: Release[] }
export interface CatalogEntry extends Installed { kind: PackageKind; unavailableReason?: string }
export interface GamePreferences { defaultGameId: string }
export interface Candidate { source?: GitHubSource; candidateId: string; kind: PackageKind; manifest: Manifest; digest: string; files: string[]; bytes: number }
export interface Development { source?: GitHubSource; developmentId: string; kind: PackageKind; projectId: string; relativePath: string }
export interface DevelopmentSource extends Development { projectName: string; manifest?: Manifest; messageKey?: string }
export interface Instance { storyId?: string; instanceId: string; gameId: string; releaseId: string; title: string; projectId?: string; dependencies: { pluginId: string; releaseId: string }[]; models: Record<string, string>; setup: Record<string, unknown>; preview: boolean; createdAt: string }
export interface RuntimeSnapshot {
  id: string; status: string; viewUrl?: string; connection: { baseUrl: string; token: string; consumerId?: string }
  context: { source: ReleaseRef; scope: { kind: string; projectId?: string; instanceId?: string; storyId?: string; branchId?: string }; locale: string; theme: string; environment: string; settings: Record<string, unknown>; setup?: Record<string, unknown> }
}
export interface ConfigurationProblem { messageKey: string; fields?: { path: string[]; keyword: string }[] }
export interface ConfigurationDocument { revision: string; releaseId: string; form: { schema: import('@rjsf/utils').RJSFSchema; uiSchema: import('@rjsf/utils').UiSchema; defaults: Record<string, unknown> } | null; overrides: Record<string, unknown>; values: Record<string, unknown>; problem?: ConfigurationProblem }
export interface RuntimeSetupDocument extends ConfigurationDocument { models: { key: string; kind: string; required: boolean }[] }
export interface PluginAction { id: string; kind: 'command' | 'panel'; title: LocalizedText; target: { kind: 'tool' | 'panel'; id: string }; form?: NonNullable<ConfigurationDocument['form']> }
export interface PluginPage { id: string; pluginId: string; releaseId: string; title: LocalizedText; agent: boolean }
export interface ProjectPlugin { pages: PluginPage[]; id: string; releaseId: string; name: LocalizedText; enabled: boolean; problem?: ConfigurationProblem; models: RuntimeSetupDocument['models']; actions: PluginAction[] }
export interface ProjectExtensionConfiguration { revision: string; extensions: { disabledPlugins: string[]; models: Record<string, string> } }

export const BUILTIN_GAME_ID = 'builtin.story'
export const managementBase = '/api/platform/manage'
export const platformLocale = (language: string): 'zh-CN' | 'en-US' => (language.startsWith('zh') ? 'zh-CN' : 'en-US')
export const localized = (text: LocalizedText | undefined, language: string) => text?.[platformLocale(language)] ?? ''
export const sourceManifestPath = (source: Pick<Development, 'relativePath' | 'kind'>) =>
  `${source.relativePath === '.' ? '' : `${source.relativePath}/`}${source.kind === 'game' ? 'denova.game.json' : 'denova.plugin.json'}`

/** Mirrors backend host-bound route classification so LAN browsers fail fast with a clear reason. */
export function hostOnlyManagement(path: string, method = 'GET'): boolean {
  const m = method.toUpperCase()
  if (m === 'OPTIONS') return false
  const parts = path.split('?')[0].split('/').filter(Boolean)
  if (!parts.length) return true
  const [section, , third, fourth, fifth] = parts
  if (m === 'GET' || m === 'HEAD') return (parts.length === 3 && ((section === 'instances' && third === 'export') || (section === 'development' && third === 'check'))) || (parts.length === 4 && section === 'packages' && fourth === 'update')
  if (section === 'game-preferences') return !(parts.length === 1 && m === 'PATCH')
  if (section === 'instances') return !((parts.length === 2 && (m === 'PATCH' || m === 'DELETE')) || (parts.length === 3 && third === 'stop' && m === 'POST'))
  if (section === 'runtimes') return !((parts.length === 3 && third === 'stop' && m === 'POST') || (parts.length === 4 && third === 'consumers' && m === 'DELETE'))
  if (section === 'projects') return !((parts.length === 3 && third === 'extensions' && m === 'PUT') || (parts.length === 5 && third === 'plugins' && fifth === 'content' && m === 'POST'))
  return true
}

export function management<T>(path: string, method = 'GET', body?: unknown): Promise<T> {
  if (!remoteAccessIsLocal() && hostOnlyManagement(path, method)) {
    return Promise.reject(new APIError(i18n.t('platform.errors.LOCAL_HOST_ONLY'), { status: 403, code: 'LOCAL_HOST_ONLY', payload: { code: 'LOCAL_HOST_ONLY', messageKey: 'platform.errors.LOCAL_HOST_ONLY' } }))
  }
  const slow = method !== 'GET' || /\/(?:update|build|check|export)(?:$|\?)/.test(path)
  return requestJSON<T>(managementBase + path, { method, ...(slow ? { timeoutMs: 120_000 } : {}), ...(body === undefined ? {} : { headers: jsonHeaders, body: JSON.stringify(body) }) })
}

export function consumer<T>(runtime: RuntimeSnapshot, path: string, method = 'GET', body?: unknown, signal?: AbortSignal): Promise<T> {
  return requestJSON<T>(runtime.connection.baseUrl + path, {
    method, signal, timeoutMs: 0,
    headers: { ...jsonHeaders, Authorization: `Bearer ${runtime.connection.token}`, ...(runtime.connection.consumerId ? { 'X-Denova-Consumer': runtime.connection.consumerId } : {}) },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
  })
}

export function platformError(error: unknown): string {
  const key = error instanceof APIError && typeof error.payload.messageKey === 'string' ? error.payload.messageKey : 'platform.errors.RUNTIME_FAILED'
  let summary = i18n.exists(key) ? i18n.t(key) : i18n.t('platform.errors.RUNTIME_FAILED')
  if (error instanceof APIError) {
    if (error.code === 'GITHUB_RATE_LIMIT' && typeof error.payload.retryAt === 'string') {
      summary = i18n.t('platform.errors.GITHUB_RATE_LIMIT_UNTIL', { time: new Date(error.payload.retryAt).toLocaleString(i18n.resolvedLanguage) })
    }
    return errorMessage({ summary, code: error.code, status: error.status, requestID: error.requestID, details: { ...error.details, detail: error.details?.detail || error.payload.diagnostic } })
  }
  return errorMessage({ summary, details: { detail: error instanceof Error ? error.message : undefined } })
}

/** Best-effort release also survives a normal browser page unload. */
export async function releasePluginConsumer(runtime: RuntimeSnapshot) {
  if (runtime.connection.consumerId) await requestJSON(`${managementBase}/runtimes/${runtime.id}/consumers/${runtime.connection.consumerId}`, { method: 'DELETE', keepalive: true })
}
