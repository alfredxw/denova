import { useCallback, useEffect, useState } from 'react'

const RECENT_STORAGE_KEY = 'nova.commandPalette.recent.v1'
const RECENT_UPDATED_EVENT = 'nova:command-palette-recent-updated'
const MAX_RECENT_PER_PROJECT = 20
const MAX_TRACKED_PROJECTS = 24
const bucketKey = (projectId: string) => projectId.trim() || '__global__'

type StoredRecentMap = Record<string, { ids: string[]; updatedAt: number }>

function readStoredMap(): StoredRecentMap {
  if (typeof window === 'undefined') return {}
  try {
    const parsed = JSON.parse(window.localStorage.getItem(RECENT_STORAGE_KEY) || 'null')
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
    const result: StoredRecentMap = {}
    for (const [key, value] of Object.entries(parsed as Record<string, unknown>)) {
      if (!value || typeof value !== 'object' || Array.isArray(value)) continue
      const { ids, updatedAt } = value as { ids?: unknown; updatedAt?: unknown }
      if (!Array.isArray(ids)) continue
      result[key] = {
        ids: ids.filter((id): id is string => typeof id === 'string' && id.length > 0).slice(0, MAX_RECENT_PER_PROJECT),
        updatedAt: typeof updatedAt === 'number' && Number.isFinite(updatedAt) ? updatedAt : 0,
      }
    }
    return result
  } catch {
    return {}
  }
}

export function readRecentCommandIds(projectId: string): string[] {
  return readStoredMap()[bucketKey(projectId)]?.ids ?? []
}

export function recordRecentCommandId(projectId: string, entryId: string): string[] {
  const trimmed = entryId.trim()
  if (!trimmed) return readRecentCommandIds(projectId)
  const key = bucketKey(projectId)
  const map = readStoredMap()
  const existing = map[key]?.ids ?? []
  if (existing[0] === trimmed) return existing
  const next = [trimmed, ...existing.filter((id) => id !== trimmed)].slice(0, MAX_RECENT_PER_PROJECT)
  map[key] = { ids: next, updatedAt: Date.now() }
  if (typeof window !== 'undefined') {
    try {
      const trimmedEntries = Object.entries(map).sort((a, b) => b[1].updatedAt - a[1].updatedAt).slice(0, MAX_TRACKED_PROJECTS)
      window.localStorage.setItem(RECENT_STORAGE_KEY, JSON.stringify(Object.fromEntries(trimmedEntries)))
    } catch (error) {
      console.warn('[command-palette] failed to persist recent navigation history', { error })
    }
    window.dispatchEvent(new CustomEvent(RECENT_UPDATED_EVENT, { detail: { projectId: key } }))
  }
  return next
}

/** Reactive MRU list scoped to the active project so passive and palette navigation stay aligned. */
export function useRecentCommandIds(projectId: string) {
  const key = bucketKey(projectId)
  const [recentIds, setRecentIds] = useState<string[]>(() => readRecentCommandIds(key))

  useEffect(() => {
    const sync = () => setRecentIds(readRecentCommandIds(key))
    sync()
    const onUpdated = (event: Event) => {
      const detail = (event as CustomEvent<{ projectId?: string }>).detail
      if (!detail?.projectId || detail.projectId === key) sync()
    }
    const onStorage = (event: StorageEvent) => { if (event.key === RECENT_STORAGE_KEY) sync() }
    window.addEventListener(RECENT_UPDATED_EVENT, onUpdated)
    window.addEventListener('storage', onStorage)
    return () => {
      window.removeEventListener(RECENT_UPDATED_EVENT, onUpdated)
      window.removeEventListener('storage', onStorage)
    }
  }, [key])

  const recordRecent = useCallback((entryId: string) => setRecentIds(recordRecentCommandId(key, entryId)), [key])
  return { recentIds, recordRecent }
}
