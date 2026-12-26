import { useCallback, useEffect, useState } from 'react'
import type { WorkspaceMode } from '@/stores/workspace-store'

export const isMacPlatform = () => typeof navigator !== 'undefined' && /mac|iphone|ipad|ipod/i.test(navigator.platform || navigator.userAgent)
export const commandPaletteShortcutLabel = () => (isMacPlatform() ? '⌘K' : 'Ctrl+K')

export function currentCommandTargetId(params: { mode: WorkspaceMode; settingsOpen: boolean; selectedFile: string | null; currentStoryId: string; activeLoreId?: string | null }): string | null {
  if (params.settingsOpen) return null
  if (params.mode === 'ide' && params.selectedFile) return `chapter:${params.selectedFile}`
  if (params.mode === 'interactive' && params.currentStoryId) return `story:${params.currentStoryId}`
  if (params.mode === 'lore' && params.activeLoreId) return `lore:${params.activeLoreId}`
  return `route:${params.mode}`
}

const RECENT_STORAGE_KEY = 'nova.commandPalette.recent.v1'
const RECENT_UPDATED_EVENT = 'nova:command-palette-recent-updated'
const MAX_RECENT = 20, MAX_PROJECTS = 24
const bucketKey = (projectId: string) => projectId.trim() || '__global__'
type StoredMap = Record<string, { ids: string[]; updatedAt: number }>

function readStoredMap(): StoredMap {
  if (typeof window === 'undefined') return {}
  try {
    const parsed = JSON.parse(window.localStorage.getItem(RECENT_STORAGE_KEY) || 'null')
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
    const out: StoredMap = {}
    for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
      const rec = v as { ids?: unknown; updatedAt?: unknown }
      if (rec && typeof rec === 'object' && Array.isArray(rec.ids)) {
        out[k] = { ids: rec.ids.filter((id): id is string => typeof id === 'string' && id.length > 0).slice(0, MAX_RECENT), updatedAt: typeof rec.updatedAt === 'number' && Number.isFinite(rec.updatedAt) ? rec.updatedAt : 0 }
      }
    }
    return out
  } catch { return {} }
}

export const readRecentCommandIds = (projectId: string): string[] => readStoredMap()[bucketKey(projectId)]?.ids ?? []

export function recordRecentCommandId(projectId: string, entryId: string): string[] {
  const trimmed = entryId.trim()
  if (!trimmed) return readRecentCommandIds(projectId)
  const key = bucketKey(projectId), map = readStoredMap(), existing = map[key]?.ids ?? []
  if (existing[0] === trimmed) return existing
  const next = [trimmed, ...existing.filter((id) => id !== trimmed)].slice(0, MAX_RECENT)
  map[key] = { ids: next, updatedAt: Date.now() }
  if (typeof window !== 'undefined') {
    try { window.localStorage.setItem(RECENT_STORAGE_KEY, JSON.stringify(Object.fromEntries(Object.entries(map).sort((a, b) => b[1].updatedAt - a[1].updatedAt).slice(0, MAX_PROJECTS)))) }
    catch (error) { console.warn('[command-palette] failed to persist recent navigation history', { error }) }
    window.dispatchEvent(new CustomEvent(RECENT_UPDATED_EVENT, { detail: { projectId: key } }))
  }
  return next
}

export function useRecentCommandIds(projectId: string) {
  const key = bucketKey(projectId)
  const [recentIds, setRecentIds] = useState<string[]>(() => readRecentCommandIds(key))
  useEffect(() => {
    const sync = () => setRecentIds(readRecentCommandIds(key))
    sync()
    const onUpdated = (e: Event) => { const pid = (e as CustomEvent<{ projectId?: string }>).detail?.projectId; if (!pid || pid === key) sync() }
    const onStorage = (e: StorageEvent) => { if (e.key === RECENT_STORAGE_KEY) sync() }
    window.addEventListener(RECENT_UPDATED_EVENT, onUpdated); window.addEventListener('storage', onStorage)
    return () => { window.removeEventListener(RECENT_UPDATED_EVENT, onUpdated); window.removeEventListener('storage', onStorage) }
  }, [key])
  return { recentIds, recordRecent: useCallback((id: string) => setRecentIds(recordRecentCommandId(key, id)), [key]) }
}
