import type { LedgerFieldGroup } from './model'

export const STORY_STATE_LAYOUT_STORAGE_KEY = 'nova.interactive.storyStateLayout.v1'
export interface StoryStateLayoutGroup { key: string; field_ids: string[] }
export interface StoryStateTemplateLayout { groups: StoryStateLayoutGroup[] }
export type StoryStateLayouts = Record<string, StoryStateTemplateLayout>

const isRecord = (v: unknown): v is Record<string, unknown> => Boolean(v) && typeof v === 'object' && !Array.isArray(v)
const unique = (values: string[]) => Array.from(new Set(values))

export const defaultStoryStateLayout = (groups: LedgerFieldGroup[]): StoryStateTemplateLayout => ({
  groups: groups.map((g) => ({ key: g.key, field_ids: g.fields.map((f) => f.id) })),
})

/** Reconciles a UI-only preference with the current schema before rendering. */
export function applyStoryStateLayout(groups: LedgerFieldGroup[], preference?: StoryStateTemplateLayout | null): LedgerFieldGroup[] {
  const layout = reconcileStoryStateLayout(groups, preference)
  const groupByKey = new Map(groups.map((g) => [g.key, g]))
  const fieldById = new Map(groups.flatMap((g) => g.fields.map((f) => [f.id, f] as const)))
  return layout.groups
    .map((g) => ({ ...groupByKey.get(g.key)!, fields: g.field_ids.map((id) => fieldById.get(id)!).filter(Boolean) }))
    .filter((g) => g.fields.length > 0)
}

/** Keeps empty current groups available in the editor while pruning stale schema entries. */
export function reconcileStoryStateLayout(groups: LedgerFieldGroup[], preference?: StoryStateTemplateLayout | null): StoryStateTemplateLayout {
  if (!preference) return defaultStoryStateLayout(groups)
  const groupByKey = new Map(groups.map((g) => [g.key, g]))
  const fieldById = new Map(groups.flatMap((g) => g.fields.map((f) => [f.id, f] as const)))
  const saved = normalizeTemplateLayout(preference)
  const orderedKeys = unique([...saved.groups.map((g) => g.key).filter((k) => groupByKey.has(k)), ...groups.map((g) => g.key)])
  const savedByKey = new Map(saved.groups.map((g) => [g.key, g]))
  const assigned = new Map<string, string>()
  for (const g of saved.groups) {
    if (!groupByKey.has(g.key)) continue
    for (const id of g.field_ids) if (fieldById.has(id) && !assigned.has(id)) assigned.set(id, g.key)
  }
  return {
    groups: orderedKeys.map((key) => ({
      key,
      field_ids: unique([
        ...(savedByKey.get(key)?.field_ids || []).filter((id) => fieldById.has(id) && assigned.get(id) === key),
        ...groupByKey.get(key)!.fields.map((f) => f.id).filter((id) => !assigned.has(id)),
      ]),
    })),
  }
}

export function moveStoryStateLayoutGroup(layout: StoryStateTemplateLayout, activeKey: string, overKey: string): StoryStateTemplateLayout {
  const groups = normalizeTemplateLayout(layout).groups
  const from = groups.findIndex((g) => g.key === activeKey), to = groups.findIndex((g) => g.key === overKey)
  if (from < 0 || to < 0 || from === to) return { groups }
  const next = [...groups]
  const [moved] = next.splice(from, 1)
  next.splice(to, 0, moved)
  return { groups: next }
}

export function moveStoryStateLayoutField(layout: StoryStateTemplateLayout, fieldId: string, targetGroupKey: string, targetIndex: number): StoryStateTemplateLayout {
  const normalized = normalizeTemplateLayout(layout)
  if (!normalized.groups.some((g) => g.key === targetGroupKey) || !normalized.groups.some((g) => g.field_ids.includes(fieldId))) return normalized
  const groups = normalized.groups.map((g) => ({ ...g, field_ids: g.field_ids.filter((id) => id !== fieldId) }))
  const target = groups.find((g) => g.key === targetGroupKey)!
  target.field_ids.splice(Math.max(0, Math.min(Math.floor(targetIndex), target.field_ids.length)), 0, fieldId)
  return { groups }
}

export function readStoryStateLayouts(storyId: string): StoryStateLayouts {
  if (typeof window === 'undefined' || !storyId) return {}
  try {
    return normalizeStoryLayouts(readStoredLayouts()[storyId])
  } catch (error) {
    console.warn('[interactive-story-state] failed to read layout preferences', { storyId, key: STORY_STATE_LAYOUT_STORAGE_KEY, error })
    return {}
  }
}

export function writeStoryStateTemplateLayout(storyId: string, templateId: string, layout: StoryStateTemplateLayout | null) {
  if (typeof window === 'undefined' || !storyId || !templateId) return
  try {
    const stored = readStoredLayouts()
    const storyLayouts = normalizeStoryLayouts(stored[storyId])
    if (layout) storyLayouts[templateId] = normalizeTemplateLayout(layout)
    else delete storyLayouts[templateId]
    if (Object.keys(storyLayouts).length > 0) stored[storyId] = storyLayouts
    else delete stored[storyId]
    window.localStorage.setItem(STORY_STATE_LAYOUT_STORAGE_KEY, JSON.stringify(stored))
  } catch (error) {
    console.warn('[interactive-story-state] failed to persist layout preference', { storyId, templateId, key: STORY_STATE_LAYOUT_STORAGE_KEY, error })
  }
}

function readStoredLayouts(): Record<string, StoryStateLayouts> {
  const raw = window.localStorage.getItem(STORY_STATE_LAYOUT_STORAGE_KEY)
  if (!raw) return {}
  const parsed: unknown = JSON.parse(raw)
  return isRecord(parsed) ? parsed as Record<string, StoryStateLayouts> : {}
}

function normalizeStoryLayouts(value: unknown): StoryStateLayouts {
  if (!isRecord(value)) return {}
  return Object.fromEntries(Object.entries(value).filter(([, l]) => isRecord(l)).map(([id, l]) => [id, normalizeTemplateLayout(l)]))
}

function normalizeTemplateLayout(value: unknown): StoryStateTemplateLayout {
  if (!isRecord(value) || !Array.isArray(value.groups)) return { groups: [] }
  const seenGroups = new Set<string>(), seenFields = new Set<string>()
  const groups: StoryStateLayoutGroup[] = []
  for (const c of value.groups) {
    if (!isRecord(c)) continue
    const key = typeof c.key === 'string' ? c.key.trim() : ''
    if (!key || seenGroups.has(key)) continue
    seenGroups.add(key)
    const field_ids = Array.isArray(c.field_ids)
      ? c.field_ids.map((id) => (typeof id === 'string' ? id.trim() : '')).filter((id) => id && !seenFields.has(id) && (seenFields.add(id), true))
      : []
    groups.push({ key, field_ids })
  }
  return { groups }
}
