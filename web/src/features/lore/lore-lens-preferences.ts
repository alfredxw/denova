import { useCallback, useContext, useEffect, useState } from 'react'
import { QueryClientContext } from '@tanstack/react-query'
import { workspaceChangePaths, type WorkspaceChangeEvent } from '@/features/changes/types'
import { getProjectLoreItems, type LoreCategory, type LoreItem } from '@/lib/api'
import { getLoreCategories } from '@/lib/api-client/lore'
import { isLoreItemsPath } from '@/lib/workspace-path'
import { LORE_UPDATED_EVENT, type LoreUpdatedDetail } from './events'
import { DEFAULT_LORE_CATEGORIES } from './knowledge-sections'
import { loreCategoriesKey } from './use-lore-categories'

export const EDITOR_SETTINGS_STORAGE_KEY = 'nova.editor.settings'
export const EDITOR_SETTINGS_UPDATED_EVENT = 'nova:editor-settings-updated'

export interface LoreLensPreferences { loreLensEnabled: boolean; loreLensMatchKeywords: boolean }
export const DEFAULT_LORE_LENS_PREFERENCES: LoreLensPreferences = { loreLensEnabled: true, loreLensMatchKeywords: false }
const EMPTY_LORE_ITEMS: LoreItem[] = []

export function readLoreLensPreferences(): LoreLensPreferences {
  try {
    const raw = window.localStorage.getItem(EDITOR_SETTINGS_STORAGE_KEY)
    if (!raw) return DEFAULT_LORE_LENS_PREFERENCES
    const parsed = JSON.parse(raw) as Partial<LoreLensPreferences>
    return {
      loreLensEnabled: typeof parsed.loreLensEnabled === 'boolean' ? parsed.loreLensEnabled : DEFAULT_LORE_LENS_PREFERENCES.loreLensEnabled,
      loreLensMatchKeywords: typeof parsed.loreLensMatchKeywords === 'boolean' ? parsed.loreLensMatchKeywords : DEFAULT_LORE_LENS_PREFERENCES.loreLensMatchKeywords,
    }
  } catch { return DEFAULT_LORE_LENS_PREFERENCES }
}

export function notifyEditorSettingsUpdated() {
  window.dispatchEvent(new CustomEvent(EDITOR_SETTINGS_UPDATED_EVENT))
}

export function updateLoreLensPreferences(patch: Partial<LoreLensPreferences>) {
  try {
    const raw = window.localStorage.getItem(EDITOR_SETTINGS_STORAGE_KEY)
    window.localStorage.setItem(EDITOR_SETTINGS_STORAGE_KEY, JSON.stringify({ ...(raw ? JSON.parse(raw) as Record<string, unknown> : {}), ...patch }))
  } catch (error) { console.warn('[lore-lens-preferences] failed to persist lore lens preference', error) }
  notifyEditorSettingsUpdated()
}

export function useLoreLensPreferences() {
  const [preferences, setPreferences] = useState<LoreLensPreferences>(readLoreLensPreferences)
  useEffect(() => {
    const sync = () => setPreferences(readLoreLensPreferences())
    const onStorage = (e: StorageEvent) => { if (e.key === EDITOR_SETTINGS_STORAGE_KEY) sync() }
    window.addEventListener(EDITOR_SETTINGS_UPDATED_EVENT, sync)
    window.addEventListener('storage', onStorage)
    return () => { window.removeEventListener(EDITOR_SETTINGS_UPDATED_EVENT, sync); window.removeEventListener('storage', onStorage) }
  }, [])
  const update = useCallback((patch: Partial<LoreLensPreferences>) => {
    setPreferences(cur => ({ ...cur, ...patch }))
    updateLoreLensPreferences(patch)
  }, [])
  return { preferences, update }
}

/** Reads a cached query safely even when mounted outside a QueryClientProvider. */
function useOptionalQueryCache<T>(options: {
  enabled: boolean; keyPrefix: string; projectId: string; queryKey: readonly unknown[]
  queryFn: () => Promise<T>; fallback: T; warnLabel: string; listenWorkspace?: boolean
}): T {
  const queryClient = useContext(QueryClientContext)
  const [data, setData] = useState<T>(() => (!queryClient || !options.projectId ? options.fallback : queryClient.getQueryData<T>(options.queryKey) ?? options.fallback))

  useEffect(() => {
    if (!options.enabled || !queryClient || !options.projectId) { setData(options.fallback); return }
    let cancelled = false
    const syncFromCache = () => { if (!cancelled) setData(queryClient.getQueryData<T>(options.queryKey) ?? options.fallback) }
    syncFromCache()
    void queryClient.ensureQueryData({ queryKey: options.queryKey, queryFn: options.queryFn, staleTime: 30_000 })
      .then(v => { if (!cancelled) setData(v) })
      .catch(error => console.warn(`[lore-lens] failed to load ${options.warnLabel}`, { projectId: options.projectId, error }))
    const unsubscribe = queryClient.getQueryCache().subscribe(event => {
      const key = event?.query?.queryKey
      if (Array.isArray(key) && key[0] === options.keyPrefix && key[1] === options.projectId) syncFromCache()
    })
    if (!options.listenWorkspace) return () => { cancelled = true; unsubscribe() }
    const refetch = () => { void queryClient.invalidateQueries({ queryKey: options.queryKey }, { cancelRefetch: false }) }
    const onUpdated = (e: Event) => { if ((e as CustomEvent<LoreUpdatedDetail>).detail?.projectId === options.projectId) refetch() }
    const onWorkspaceChange = (e: Event) => {
      const detail = (e as CustomEvent<WorkspaceChangeEvent>).detail
      if (detail?.project_id === options.projectId && (detail.resync || workspaceChangePaths(detail).some(isLoreItemsPath))) refetch()
    }
    window.addEventListener(LORE_UPDATED_EVENT, onUpdated)
    window.addEventListener('nova:workspace-change', onWorkspaceChange)
    return () => { cancelled = true; unsubscribe(); window.removeEventListener(LORE_UPDATED_EVENT, onUpdated); window.removeEventListener('nova:workspace-change', onWorkspaceChange) }
  }, [options.enabled, options.projectId, options.keyPrefix, queryClient])

  return data
}

export function useProjectLoreItems(projectId: string, provided?: readonly LoreItem[]): readonly LoreItem[] {
  const cached = useOptionalQueryCache({
    enabled: provided === undefined, keyPrefix: 'lore-items', projectId, queryKey: ['lore-items', projectId] as const,
    queryFn: () => getProjectLoreItems(projectId), fallback: EMPTY_LORE_ITEMS, warnLabel: 'project lore items', listenWorkspace: true,
  })
  return provided ?? cached
}

export function useOptionalLoreCategories(projectId: string): LoreCategory[] {
  return useOptionalQueryCache({
    enabled: true, keyPrefix: 'lore-categories', projectId, queryKey: loreCategoriesKey(projectId),
    queryFn: () => getLoreCategories(projectId), fallback: DEFAULT_LORE_CATEGORIES, warnLabel: 'project lore categories',
  })
}
