import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { GameCreationDefaults, GameDefaultField } from '@/features/interactive/game-creation-defaults'
import type { Candidate } from '@/features/platform/api'
import { getBooks, type BookRecord, type CharacterCardImportResult } from '@/lib/api'
import { fetchAPI, jsonHeaders, requestJSON } from '@/lib/api-client/client'

export interface PackageGameDefaults extends Omit<GameCreationDefaults, 'default_background'> { default_background?: { resource_id: string; item_id: string; asset_path: string } }
export const submissionURL = 'https://github.com/alfredxw/denova-index/blob/main/docs/publishing.md'
export const resourceKinds = [
  'preset.narrative', 'preset.image', 'preset.game_planning', 'preset.events', 'preset.rules', 'preset.actor_state',
  'style.reference', 'skill', 'lore.collection', 'game.openings', 'project.cover', 'project.creator', 'extension.plugin', 'extension.game',
] as const
export type ResourceKind = (typeof resourceKinds)[number]
export const isCollectionKind = (kind: ResourceKind) => kind === 'lore.collection' || kind === 'game.openings'

export interface Source { kind: 'file' | 'github' | 'https_zip'; url?: string; ref?: string; path?: string; commit?: string; filename?: string }
export interface PackageTranslation { name?: string; description?: string; usage?: string; compatibility?: string }
export interface PackageInfo { id: string; name: string; description?: string; version?: string; author?: string; min_denova_version?: string; locale?: string; translations?: Record<string, PackageTranslation>; tags?: string[]; cover?: string; usage?: string; compatibility?: string; updated_at?: string }
export interface MarketEntry { id: string; name: Record<string, string>; description: Record<string, string>; author: string; format: string; kinds: ResourceKind[]; tags: string[]; source: Source; updated_at: string; featured?: boolean; discovery?: 'github_topic'; compatibility?: Record<string, string>; usage?: Record<string, string> }
export interface Catalog { registry_url?: string; schema_version: number; entries: MarketEntry[]; fetched_at?: string; stale?: boolean; error_key?: string }
export interface PreviewResource { item_count?: number; id: string; kind: ResourceKind; path: string; requires?: string[]; name: string; description?: string; extension?: Candidate; digest: string }
export interface PackagePreview { game_defaults?: PackageGameDefaults; candidate_id: string; package: PackageInfo; format: string; resources: PreviewResource[] }
export interface Preview { character?: CharacterCardImportResult; preview_id: string; source: Source; expires_at: string; candidates: PackagePreview[] }
export interface LocalRef { kind: ResourceKind; scope: string; id: string; project_id?: string }
export interface Binding { upstream_removed?: boolean; resource_id: string; local: LocalRef; ownership: string; source_digest: string }
export interface Installation { game_defaults?: GameCreationDefaults; installation_id: string; package: PackageInfo; source: Source; project_id?: string; tracking: string; update_mode: string; bindings: Binding[]; updated_at: string; remote_state?: string; local_state?: string }
export interface PlanItem { resource_id: string; name: string; local: LocalRef; action: string; extension?: Candidate; grants?: string[] }
export interface UpdateItem { resource_id: string; member_id?: string; name: string; conflict?: boolean; resolution?: string; state: 'create' | 'update' | 'unchanged' | 'keep' | 'conflict' | 'blocked' | 'upstream_removed' }
export interface Plan { updates?: UpdateItem[]; game_defaults_unavailable?: GameDefaultField[]; game_defaults_before?: GameCreationDefaults; game_defaults_applied?: GameCreationDefaults; plan_id: string; items: PlanItem[]; installation: Installation; expires_at: string }
export interface PlanRequest { shared_resources?: 'reuse' | 'copy'; resolutions?: Record<string, Record<string, string>>; game_defaults_fields?: GameDefaultField[]; preview_id: string; candidate_id: string; resources: string[]; project_id?: string; skill_scope?: string; installation_id?: string; grants?: Record<string, string[]>; names?: Record<string, string>; replace_modified?: boolean; update_mode: string }
export interface ExportResource { item_count?: number; local: LocalRef; name: string; description?: string }
export interface ExportRequest { package: PackageInfo; resources: LocalRef[]; native?: boolean; installation_id?: string }
export interface ExportDefinition extends ExportRequest { revision: string }
export interface ExportPlan { export_id: string; package: PackageInfo; files: number; bytes: number; expires_at: string; resources: { id: string; kind: ResourceKind; path: string; requires?: string[] }[] }

export const exchange = <T>(path: string, body?: unknown, method = body === undefined ? 'GET' : 'POST') =>
  requestJSON<T>(`/api/resource-exchange${path}`, { method, timeoutMs: method === 'GET' ? undefined : 120_000, ...(body === undefined ? {} : { headers: jsonHeaders, body: JSON.stringify(body) }) })

// A selection always refers to one candidate in the same frozen preview.
export const discardPreview = (preview: Preview) => {
  void exchange(`/previews/${preview.preview_id}`, undefined, 'DELETE').catch((error) => console.error('[market] failed to release preview', error))
}

export async function previewSource(source: Source | File | { kind: 'directory'; directory: string }) {
  if (source instanceof File) { const body = new FormData(); body.set('file', source); return requestJSON<Preview>('/api/resource-exchange/previews', { method: 'POST', body, timeoutMs: 120_000 }) }
  return exchange<Preview>('/previews', source)
}

export const getCatalog = (refresh = false): Promise<Catalog> =>
  requestJSON<Catalog>(`/api/resource-market/catalog${refresh ? '/refresh' : ''}`, { method: refresh ? 'POST' : 'GET', suppressBackendUnavailableToast: true, timeoutMs: refresh ? 120_000 : 30_000 })

export async function downloadBlob(url: string, filename: string) {
  const objectURL = URL.createObjectURL(await (await fetchAPI(url)).blob())
  const link = document.createElement('a')
  link.href = objectURL; link.download = filename; link.click()
  setTimeout(() => URL.revokeObjectURL(objectURL), 1000)
}
export const downloadExport = (plan: ExportPlan) => downloadBlob(`/api/resource-exchange/exports/${plan.export_id}/download`, `${plan.package.id || 'denova-resources'}.zip`)

export const localized = (value: Record<string, string>, language: string) => value[language] || value[language.startsWith('zh') ? 'zh-CN' : 'en-US'] || Object.values(value)[0] || ''
export const isUpdateAvailable = (item: Installation) => item.tracking === 'tracked' && item.remote_state === 'update_available'
export const installationTargetName = (item: Installation, books: BookRecord[] | undefined, globalLabel: string) =>
  item.project_id ? books?.find((b) => b.project_id === item.project_id)?.name || item.project_id : globalLabel
export const packageText = (pkg: PackageInfo, lang: string) => {
  const tr = pkg.translations?.[lang]
  return { name: tr?.name || pkg.name, description: tr?.description || pkg.description, usage: tr?.usage || pkg.usage, compatibility: tr?.compatibility || pkg.compatibility }
}

export function dependencySelection(resources: PreviewResource[], ids: string[]): string[] {
  const selected = new Set<string>()
  const visit = (id: string) => { if (selected.has(id)) return; selected.add(id); resources.find((r) => r.id === id)?.requires?.forEach(visit) }
  ids.forEach(visit)
  return [...selected]
}

export function useMarketBooks(onError?: (message: string) => void, enabled = true) {
  const { t } = useTranslation()
  const [books, setBooks] = useState<BookRecord[]>([])
  const onErrorRef = useRef(onError)
  onErrorRef.current = onError
  useEffect(() => {
    if (!enabled) return
    let alive = true
    void getBooks().then((items) => { if (alive) setBooks(items) }).catch((error) => {
      if (!alive) return
      if (onErrorRef.current) onErrorRef.current(t('market.errors.projectsUnavailable'))
      else console.error('[market] books unavailable', error)
    })
    return () => { alive = false }
  }, [enabled, t])
  return [books, setBooks] as const
}

export function useDialogAction(initialBusy = false, logLabel?: string) {
  const { t } = useTranslation()
  const [busy, setBusy] = useState(initialBusy)
  const [error, setError] = useState('')
  const alive = useRef(true)
  useEffect(() => { alive.current = true; return () => { alive.current = false } }, [])
  const run = async (action: () => Promise<void>) => {
    setBusy(true); setError('')
    try { await action() }
    catch (cause) { if (logLabel) console.error(logLabel, cause); if (alive.current) setError(cause instanceof Error ? cause.message : t('market.errors.operationFailed')) }
    finally { if (alive.current) setBusy(false) }
  }
  return { busy, setBusy, error, setError, alive, run }
}
