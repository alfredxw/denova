import { useCallback, useMemo } from 'react'
import { useStore } from 'zustand'
import { createStore, type StoreApi } from 'zustand/vanilla'
import type { ResourceDirectorySection } from './types'

type DirectoryOrder = Record<string, string[]>
const ORDER_VERSION = 1
const orderStores = new Map<string, StoreApi<DirectoryOrder>>()

function orderKnownIDs(ids: string[], storedOrder: string[] = []): string[] {
  const known = new Set(ids)
  const ordered = storedOrder.filter((id) => known.has(id))
  const orderedSet = new Set(ordered)
  return [...ordered, ...ids.filter((id) => !orderedSet.has(id))]
}

function readDirectoryOrder(storageKey: string): DirectoryOrder {
  try {
    const raw = window.localStorage.getItem(storageKey)
    if (!raw) return {}
    const parsed = JSON.parse(raw) as { version?: unknown; sections?: unknown }
    if (parsed.version !== ORDER_VERSION || !parsed.sections || typeof parsed.sections !== 'object') return {}
    return Object.fromEntries(Object.entries(parsed.sections).flatMap(([id, value]) => (
      Array.isArray(value) ? [[id, [...new Set(value.filter((v): v is string => typeof v === 'string' && v.length > 0))]]] : []
    )))
  } catch (error) {
    console.warn('[resource-directory] failed to read directory order', { storageKey, error })
    return {}
  }
}

/** Shared local display preference keyed by storageKey (including stable Project ID when project-scoped). */
export function useResourceDirectoryOrder(storageKey: string) {
  const store = useMemo(() => {
    let existing = orderStores.get(storageKey)
    if (!existing) {
      existing = createStore<DirectoryOrder>(() => readDirectoryOrder(storageKey))
      orderStores.set(storageKey, existing)
    }
    return existing
  }, [storageKey])
  const order = useStore(store)

  const reorderItems = useCallback((sectionId: string, visibleItemIds: string[], allItemIds: string[]) => {
    const current = store.getState()
    const visible = new Set(visibleItemIds)
    let pos = 0
    const next = { ...current, [sectionId]: orderKnownIDs(allItemIds, current[sectionId]).map((id) => (visible.has(id) ? visibleItemIds[pos++] : id)) }
    // Commit synchronously with drag end so rows never render stale order after drop.
    store.setState(next, true)
    try {
      window.localStorage.setItem(storageKey, JSON.stringify({ version: ORDER_VERSION, sections: next }))
    } catch (error) {
      console.warn('[resource-directory] failed to save directory order', { storageKey, error })
    }
    console.info('[resource-directory] item order changed', { storageKey, sectionId, items: visibleItemIds.length })
  }, [store, storageKey])

  return { order, reorderItems }
}

export function applyResourceDirectoryOrder(sections: ResourceDirectorySection[], order: DirectoryOrder): ResourceDirectorySection[] {
  return sections.map((section) => {
    const items = new Map(section.items.map((item) => [item.id, item]))
    return { ...section, items: orderKnownIDs([...items.keys()], order[section.id]).map((id) => items.get(id)!) }
  })
}
