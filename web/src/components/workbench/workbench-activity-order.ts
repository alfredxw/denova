import { isPluginPageRoute, type PluginPageRoute } from '@/stores/workspace-store'
import type { ReactNode } from 'react'

export type ActivityItemID = PluginPageRoute | 'writing' | 'story' | 'market' | 'lore' | 'teller' | 'versions' | 'books' | 'agentchat' | 'skills' | 'agents' | 'automations' | 'trajectory' | 'statistics'

export interface ActivityItem {
  id: ActivityItemID
  label: string
  onClick: () => void
  active: boolean
  icon: ReactNode
}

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
  const effective = insertMissing(order, defaults)
  const rank = new Map(effective.map((id, i) => [id, i]))
  const fallback = new Map(DEFAULT_ACTIVITY_ORDER.map((id, i) => [id, i]))
  return [...items].sort((a, b) => (rank.get(a.id) ?? DEFAULT_ACTIVITY_ORDER.length + (fallback.get(a.id) ?? 0)) - (rank.get(b.id) ?? DEFAULT_ACTIVITY_ORDER.length + (fallback.get(b.id) ?? 0)))
}

export function mergeVisibleActivityOrder(visibleIDs: ActivityItemID[], currentOrder: ActivityItemID[]) {
  const visible = new Set(visibleIDs)
  const hidden = currentOrder.filter((id) => !visible.has(id))
  const known = new Set([...visibleIDs, ...hidden])
  return [...visibleIDs, ...hidden, ...DEFAULT_ACTIVITY_ORDER.filter((id) => !known.has(id))]
}

export function readStoredActivityOrder(): ActivityItemID[] {
  if (typeof window === 'undefined') return DEFAULT_ACTIVITY_ORDER
  try {
    const parsed = JSON.parse(window.localStorage.getItem(ORDER_KEY) || 'null')
    return Array.isArray(parsed)
      ? insertMissing(parsed.filter((id): id is ActivityItemID => typeof id === 'string' && isActivityItemID(id)), DEFAULT_ACTIVITY_ORDER)
      : DEFAULT_ACTIVITY_ORDER
  } catch {
    return DEFAULT_ACTIVITY_ORDER
  }
}

export function storeActivityOrder(order: ActivityItemID[]) {
  if (typeof window !== 'undefined') window.localStorage.setItem(ORDER_KEY, JSON.stringify(order))
}

export function readStoredHiddenActivityIDs(): ActivityItemID[] {
  if (typeof window === 'undefined') return []
  try {
    const parsed = JSON.parse(window.localStorage.getItem(HIDDEN_KEY) || 'null')
    if (!Array.isArray(parsed)) return []
    const hidden = [...new Set(parsed.filter((id): id is ActivityItemID => typeof id === 'string' && isActivityItemID(id)))]
    return hidden.length === DEFAULT_ACTIVITY_ORDER.length ? hidden.filter((id) => id !== DEFAULT_ACTIVITY_ORDER[0]) : hidden
  } catch {
    return []
  }
}

export function storeHiddenActivityIDs(ids: ActivityItemID[]) {
  if (typeof window !== 'undefined') window.localStorage.setItem(HIDDEN_KEY, JSON.stringify(ids))
}

function insertMissing(stored: ActivityItemID[], defaultOrder: ActivityItemID[]) {
  const result = [...stored]
  for (const id of defaultOrder) {
    if (result.includes(id)) continue
    const idx = defaultOrder.indexOf(id)
    const prev = defaultOrder.slice(0, idx).reverse().find((c) => result.includes(c))
    if (prev) { result.splice(result.indexOf(prev) + 1, 0, id); continue }
    const next = defaultOrder.slice(idx + 1).find((c) => result.includes(c))
    if (next) result.splice(result.indexOf(next), 0, id)
    else result.push(id)
  }
  return result
}
