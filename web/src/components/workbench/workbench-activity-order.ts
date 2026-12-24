import { isPluginPageRoute, type PluginPageRoute } from '@/stores/workspace-store'
import type { ReactNode } from 'react'

export type ActivityItemID = PluginPageRoute | 'writing' | 'story' | 'market' | 'lore' | 'teller' | 'versions' | 'books' | 'agentchat' | 'skills' | 'agents' | 'automations' | 'trajectory' | 'statistics'
export interface ActivityItem { id: ActivityItemID; label: string; onClick: () => void; active: boolean; icon: ReactNode }

const ORDER_KEY = 'nova.activity.order.workspace.v1'
const HIDDEN_KEY = 'nova.activity.hidden.workspace.v1'
export const DEFAULT_ACTIVITY_ORDER: ActivityItemID[] = [
  'writing', 'story', 'agentchat', 'trajectory', 'lore', 'teller', 'versions', 'books', 'skills', 'agents', 'automations', 'statistics', 'market',
]

export const isActivityItemID = (value: string): value is ActivityItemID =>
  isPluginPageRoute(value) || DEFAULT_ACTIVITY_ORDER.includes(value as ActivityItemID)

export function sortActivityItems(items: ActivityItem[], order: ActivityItemID[]) {
  const defaults = [...DEFAULT_ACTIVITY_ORDER]
  defaults.splice(defaults.indexOf('story') + 1, 0, ...items.map((item) => item.id).filter(isPluginPageRoute))
  const rank = new Map(insertMissing(order, defaults).map((id, i) => [id, i]))
  const fallback = new Map(DEFAULT_ACTIVITY_ORDER.map((id, i) => [id, i]))
  const score = (id: ActivityItemID) => rank.get(id) ?? DEFAULT_ACTIVITY_ORDER.length + (fallback.get(id) ?? 0)
  return [...items].sort((a, b) => score(a.id) - score(b.id))
}

export function mergeVisibleActivityOrder(visibleIDs: ActivityItemID[], currentOrder: ActivityItemID[]) {
  const visible = new Set(visibleIDs)
  const merged = [...visibleIDs, ...currentOrder.filter((id) => !visible.has(id))]
  const known = new Set(merged)
  return [...merged, ...DEFAULT_ACTIVITY_ORDER.filter((id) => !known.has(id))]
}

function readStoredIDs(key: string): ActivityItemID[] | null {
  if (typeof window === 'undefined') return null
  try {
    const parsed = JSON.parse(window.localStorage.getItem(key) || 'null')
    return Array.isArray(parsed) ? parsed.filter((id): id is ActivityItemID => typeof id === 'string' && isActivityItemID(id)) : null
  } catch { return null }
}

export const readStoredActivityOrder = (): ActivityItemID[] => { const s = readStoredIDs(ORDER_KEY); return s ? insertMissing(s, DEFAULT_ACTIVITY_ORDER) : DEFAULT_ACTIVITY_ORDER }
export const storeActivityOrder = (order: ActivityItemID[]) => { if (typeof window !== 'undefined') window.localStorage.setItem(ORDER_KEY, JSON.stringify(order)) }
export const storeHiddenActivityIDs = (ids: ActivityItemID[]) => { if (typeof window !== 'undefined') window.localStorage.setItem(HIDDEN_KEY, JSON.stringify(ids)) }

export function readStoredHiddenActivityIDs(): ActivityItemID[] {
  const hidden = [...new Set(readStoredIDs(HIDDEN_KEY) ?? [])]
  return hidden.length === DEFAULT_ACTIVITY_ORDER.length ? hidden.filter((id) => id !== DEFAULT_ACTIVITY_ORDER[0]) : hidden
}

function insertMissing(stored: ActivityItemID[], defaultOrder: ActivityItemID[]) {
  const result = [...stored]
  defaultOrder.forEach((id, i) => {
    if (result.includes(id)) return
    const prev = defaultOrder.slice(0, i).reverse().find((c) => result.includes(c))
    const next = !prev ? defaultOrder.slice(i + 1).find((c) => result.includes(c)) : undefined
    if (prev) result.splice(result.indexOf(prev) + 1, 0, id)
    else if (next) result.splice(result.indexOf(next), 0, id)
    else result.push(id)
  })
  return result
}
