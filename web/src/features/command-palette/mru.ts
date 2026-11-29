import { useCallback, useEffect, useState } from 'react'

const RECENT_STORAGE_KEY = 'nova.commandPalette.recent.v1'
const RECENT_UPDATED_EVENT = 'nova:command-palette-recent-updated'
const MAX_RECENT_PER_PROJECT = 20
const MAX_TRACKED_PROJECTS = 24
const GLOBAL_BUCKET = '__global__'

interface RecentBucket {
  ids: string[]
  updatedAt: number
}

type StoredRecentMap = Record<string, RecentBucket>

function bucketKey(projectId: string): string {
  const trimmed = projectId.trim()
  return trimmed || GLOBAL_BUCKET
}

function readStoredMap(): StoredRecentMap {
  if (typeof window === 'undefined') return {}
  try {
    const raw = window.localStorage.getItem(RECENT_STORAGE_KEY)
    if (!raw) return {}
    const parsed = JSON.parse(raw) as Record<string, unknown>
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
    const result: StoredRecentMap = {}
    for (const [key, value] of Object.entries(parsed)) {
      if (!value || typeof value !== 'object' || Array.isArray(value)) continue
      const candidate = value as { ids?: unknown; updatedAt?: unknown }
      if (!Array.isArray(candidate.ids)) continue
      const ids = candidate.ids.filter((id): id is string => typeof id === 'string' && id.length > 0)
      const updatedAt = typeof candidate.updatedAt === 'number' && Number.isFinite(candidate.updatedAt) ? candidate.updatedAt : 0
      result[key] = { ids: ids.slice(0, MAX_RECENT_PER_PROJECT), updatedAt }
    }
    return result
  } catch {
    return {}
  }
}

function writeStoredMap(map: StoredRecentMap) {
  if (typeof window === 'undefined') return
  try {
    const entries = Object.entries(map)
      .sort((a, b) => b[1].updatedAt - a[1].updatedAt)
      .slice(0, MAX_TRACKED_PROJECTS)
    window.localStorage.setItem(RECENT_STORAGE_KEY, JSON.stringify(Object.fromEntries(entries)))
  } catch (error) {
    console.warn('[command-palette] failed to persist recent navigation history', { error })
  }
}

export function readRecentCommandIds(projectId: string): string[] {
  const map = readStoredMap()
  return map[bucketKey(projectId)]?.ids ?? []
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
  writeStoredMap(map)
  if (typeof window !== 'undefined') {
    window.dispatchEvent(new CustomEvent(RECENT_UPDATED_EVENT, { detail: { projectId: key } }))
  }
  return next
}

/** Reactive MRU list scoped to the active project so passive and palette navigation stay aligned. */
export function useRecentCommandIds(projectId: string) {
  const key = bucketKey(projectId)
  const [recentIds, setRecentIds] = useState<string[]>(() => readRecentCommandIds(key))

  useEffect(() => {
    setRecentIds(readRecentCommandIds(key))
    const sync = () => setRecentIds(readRecentCommandIds(key))
    const onUpdated = (event: Event) => {
      const detail = (event as CustomEvent<{ projectId?: string }>).detail
      if (!detail?.projectId || detail.projectId === key) sync()
    }
    const onStorage = (event: StorageEvent) => {
      if (event.key === RECENT_STORAGE_KEY) sync()
    }
    window.addEventListener(RECENT_UPDATED_EVENT, onUpdated)
    window.addEventListener('storage', onStorage)
    return () => {
      window.removeEventListener(RECENT_UPDATED_EVENT, onUpdated)
      window.removeEventListener('storage', onStorage)
    }
  }, [key])

  const record = useCallback((entryId: string) => {
    setRecentIds(recordRecentCommandId(key, entryId))
  }, [key])

  return { recentIds, recordRecent: record }
}
