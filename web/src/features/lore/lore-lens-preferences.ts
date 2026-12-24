import { useCallback, useContext, useEffect, useState } from 'react'
import { QueryClientContext } from '@tanstack/react-query'
import { getProjectLoreItems, type LoreCategory, type LoreItem } from '@/lib/api'
import { getLoreCategories } from '@/lib/api-client/lore'
import { subscribeLoreInvalidation } from './events'
import { DEFAULT_LORE_CATEGORIES } from './knowledge-sections'
import { loreCategoriesKey } from './use-lore-categories'

export const EDITOR_SETTINGS_STORAGE_KEY = 'nova.editor.settings', EDITOR_SETTINGS_UPDATED_EVENT = 'nova:editor-settings-updated'
export interface LoreLensPreferences { loreLensEnabled: boolean; loreLensMatchKeywords: boolean }
export const DEFAULT_LORE_LENS_PREFERENCES: LoreLensPreferences = { loreLensEnabled: true, loreLensMatchKeywords: false }
const EMPTY_LORE_ITEMS: LoreItem[] = []

export function readLoreLensPreferences(): LoreLensPreferences {
  try {
    const raw = window.localStorage.getItem(EDITOR_SETTINGS_STORAGE_KEY)
    const p = raw ? JSON.parse(raw) as Partial<LoreLensPreferences> : {}
    return {
      loreLensEnabled: typeof p.loreLensEnabled === 'boolean' ? p.loreLensEnabled : DEFAULT_LORE_LENS_PREFERENCES.loreLensEnabled,
      loreLensMatchKeywords: typeof p.loreLensMatchKeywords === 'boolean' ? p.loreLensMatchKeywords : DEFAULT_LORE_LENS_PREFERENCES.loreLensMatchKeywords,
    }
  } catch { return DEFAULT_LORE_LENS_PREFERENCES }
}

export const notifyEditorSettingsUpdated = () => { window.dispatchEvent(new CustomEvent(EDITOR_SETTINGS_UPDATED_EVENT)) }

export function updateLoreLensPreferences(patch: Partial<LoreLensPreferences>) {
  try {
    const raw = window.localStorage.getItem(EDITOR_SETTINGS_STORAGE_KEY)
    window.localStorage.setItem(EDITOR_SETTINGS_STORAGE_KEY, JSON.stringify({ ...(raw ? JSON.parse(raw) as Record<string, unknown> : {}), ...patch }))
  } catch (error) { console.warn('[lore-lens-preferences] failed to persist lore lens preference', error) }
  notifyEditorSettingsUpdated()
}

export function useLoreLensPreferences() {
  const [preferences, setPreferences] = useState(readLoreLensPreferences)
  useEffect(() => {
    const sync = () => setPreferences(readLoreLensPreferences())
    const onStorage = (e: StorageEvent) => { if (e.key === EDITOR_SETTINGS_STORAGE_KEY) sync() }
    window.addEventListener(EDITOR_SETTINGS_UPDATED_EVENT, sync); window.addEventListener('storage', onStorage)
    return () => { window.removeEventListener(EDITOR_SETTINGS_UPDATED_EVENT, sync); window.removeEventListener('storage', onStorage) }
  }, [])
  const update = useCallback((patch: Partial<LoreLensPreferences>) => { setPreferences(cur => ({ ...cur, ...patch })); updateLoreLensPreferences(patch) }, [])
  return { preferences, update }
}

/** Reads a cached query safely even when mounted outside a QueryClientProvider. */
function useOptionalQueryCache<T>(opts: { enabled: boolean; keyPrefix: string; projectId: string; queryKey: readonly unknown[]; queryFn: () => Promise<T>; fallback: T; warnLabel: string; listenWorkspace?: boolean }): T {
  const client = useContext(QueryClientContext)
  const [data, setData] = useState<T>(() => (!client || !opts.projectId ? opts.fallback : client.getQueryData<T>(opts.queryKey) ?? opts.fallback))
  useEffect(() => {
    if (!opts.enabled || !client || !opts.projectId) { setData(opts.fallback); return }
    let cancelled = false
    const sync = () => { if (!cancelled) setData(client.getQueryData<T>(opts.queryKey) ?? opts.fallback) }
    sync()
    void client.ensureQueryData({ queryKey: opts.queryKey, queryFn: opts.queryFn, staleTime: 30_000 })
      .then(v => { if (!cancelled) setData(v) })
      .catch(error => console.warn(`[lore-lens] failed to load ${opts.warnLabel}`, { projectId: opts.projectId, error }))
    const unsubCache = client.getQueryCache().subscribe(e => { const k = e?.query?.queryKey; if (Array.isArray(k) && k[0] === opts.keyPrefix && k[1] === opts.projectId) sync() })
    const unsubEvents = opts.listenWorkspace ? subscribeLoreInvalidation(opts.projectId, () => { void client.invalidateQueries({ queryKey: opts.queryKey }, { cancelRefetch: false }) }, { workspace: true }) : undefined
    return () => { cancelled = true; unsubCache(); unsubEvents?.() }
  }, [opts.enabled, opts.projectId, opts.keyPrefix, client])
  return data
}

export function useProjectLoreItems(projectId: string, provided?: readonly LoreItem[]): readonly LoreItem[] {
  const cached = useOptionalQueryCache({ enabled: provided === undefined, keyPrefix: 'lore-items', projectId, queryKey: ['lore-items', projectId] as const, queryFn: () => getProjectLoreItems(projectId), fallback: EMPTY_LORE_ITEMS, warnLabel: 'project lore items', listenWorkspace: true })
  return provided ?? cached
}
export const useOptionalLoreCategories = (projectId: string): LoreCategory[] =>
  useOptionalQueryCache({ enabled: true, keyPrefix: 'lore-categories', projectId, queryKey: loreCategoriesKey(projectId), queryFn: () => getLoreCategories(projectId), fallback: DEFAULT_LORE_CATEGORIES, warnLabel: 'project lore categories' })
