import type { ActorStateField, ActorStateSchemaSnapshot, ActorTraitInstance, Snapshot, StateOp, TurnEvent } from '../../types'

export type ActorStateEntry = [string, Record<string, unknown>]
export type StateFieldRenderer = 'stat' | 'inline' | 'block' | 'list' | 'object'
export type StateChangeTone = 'positive' | 'negative' | 'neutral'
export type StateChangeKind = 'delta' | 'added' | 'removed' | 'updated' | 'cleared' | 'archived' | 'restored'

export interface ActorArchiveEntry { actorId: string; name: string; templateId: string; reason: string; sourceTurnId: string }
export interface StoryStateChange { id: string; actorId?: string; path: string; op: string; value?: unknown; reason?: string }
export interface ClassifiedStateChange { kind: StateChangeKind; delta: number | null; text: string; reason?: string; tone: StateChangeTone }
export interface StoryStateModel { actors: ActorStateEntry[]; archivedActors: ActorArchiveEntry[]; worldFacts: Array<[string, unknown]>; changes: StoryStateChange[]; hasState: boolean }
export interface LedgerFieldEntry { id: string; label: string; field?: ActorStateField; value: unknown }
export interface LedgerFieldItem extends LedgerFieldEntry { renderer: StateFieldRenderer; capacity?: number; change: ClassifiedStateChange | null }
export interface LedgerFieldGroup { key: string; custom: boolean; fields: LedgerFieldItem[] }

const LONG_TEXT_THRESHOLD = 24
const BUILTIN_GROUP_PRIORITY: Record<string, number> = { overview: 0, holdings: 1, details: 3 }
const isRecord = (v: unknown): v is Record<string, unknown> => Boolean(v) && typeof v === 'object' && !Array.isArray(v)
const str = (v: unknown) => (typeof v === 'string' ? v : '')

export function buildStoryStateModel(snapshot: Snapshot | null): StoryStateModel {
  const facts = snapshot ? Object.entries(snapshot.state).filter(([, v]) => v !== undefined && v !== null) : []
  const stateObjects = actorEntries(facts)
  const archivedActors = actorArchiveEntries(facts, stateObjects)
  const archivedIds = new Set(archivedActors.map((e) => e.actorId))
  const active = stateObjects.filter(([id]) => !archivedIds.has(id))
  const actors = active.filter(([id, a]) => isActorLike(id, a))
  const worldFacts = ([
    ...facts.filter(([k]) => k !== 'actors' && k !== 'actor_archives'),
    ...active.filter(([id, a]) => !isActorLike(id, a)).map(([id, a]): [string, unknown] => [actorName(id, a), stateObjectValue(a)]),
  ] satisfies Array<[string, unknown]>)
    .map(([k, v]): [string, unknown] => [k, compactStateValue(v)])
    .filter(([, v]) => v !== undefined)
  return { actors, archivedActors, worldFacts, changes: stateChanges(snapshot?.current_turn?.state_delta), hasState: actors.length > 0 || archivedActors.length > 0 || worldFacts.length > 0 }
}

export function actorArchiveEntries(stateFacts: Array<[string, unknown]>, actors = actorEntries(stateFacts)): ActorArchiveEntry[] {
  const archives = stateFacts.find(([k]) => k === 'actor_archives')?.[1]
  if (!isRecord(archives)) return []
  const byId = new Map(actors)
  return Object.entries(archives).map(([actorId, raw]) => {
    const actor = byId.get(actorId) || {}
    const archive = isRecord(raw) ? raw : {}
    return { actorId, name: actorName(actorId, actor), templateId: str(actor.template_id), reason: str(archive.reason), sourceTurnId: str(archive.source_turn_id) }
  }).sort((a, b) => a.name.localeCompare(b.name))
}

export function actorEntries(stateFacts: Array<[string, unknown]>): ActorStateEntry[] {
  const actors = stateFacts.find(([k]) => k === 'actors')?.[1]
  if (!isRecord(actors)) return []
  return Object.entries(actors)
    .filter((e): e is ActorStateEntry => isRecord(e[1]))
    .sort(([lid, l], [rid, r]) => (isLeadActor(lid, l) ? 0 : 1) - (isLeadActor(rid, r) ? 0 : 1))
}

export const actorName = (actorId: string, actor: Record<string, unknown>) => str(actor.name) || actorId
export const actorTemplate = (actor: Record<string, unknown>, schema?: ActorStateSchemaSnapshot) => schema?.system.templates?.find((i) => i.id === str(actor.template_id))
export const actorTraits = (actor: Record<string, unknown>): ActorTraitInstance[] =>
  Array.isArray(actor.traits) ? actor.traits.filter((v): v is ActorTraitInstance => isRecord(v) && typeof v.pool_id === 'string' && typeof v.trait_id === 'string' && typeof v.name === 'string') : []

export function actorFieldEntries(actor: Record<string, unknown>, schemaFields?: ActorStateField[]): Array<{ field: ActorStateField; value: unknown }> {
  const state = isRecord(actor.state) ? actor.state : {}
  if (schemaFields !== undefined) {
    return schemaFields.map((field) => ({
      field,
      value: state[field.name] ?? (field.id ? state[field.id] : undefined) ?? (field.path ? state[field.path] : undefined),
    }))
  }
  const direct = Object.fromEntries(Object.entries(actor).filter(([k]) => !['name', 'role', 'template_id', 'state', 'traits'].includes(k)))
  return Object.entries({ ...direct, ...state }).map(([name, value]) => ({
    field: { name: humanizeStateKey(name), type: Array.isArray(value) ? 'list' : value === null ? 'object' : typeof value === 'boolean' ? 'bool' : typeof value },
    value,
  }))
}

export function stateChanges(delta: TurnEvent['state_delta']): StoryStateChange[] {
  if (!delta) return []
  const actorOps: StoryStateChange[] = (delta.actor_ops || []).map((op, i) => ({
    id: `actor:${op.actor_id}:${op.field_id}:${i}`, actorId: op.actor_id, path: op.field_id, op: op.op, value: op.value, reason: op.reason,
  }))
  const sharedOps: StoryStateChange[] = (delta.ops || []).map((op, i) => {
    const lifecycle = actorLifecycleChange(op)
    return lifecycle
      ? { id: `actor-lifecycle:${lifecycle.actorId}:${lifecycle.op}:${i}`, actorId: lifecycle.actorId, path: '', op: lifecycle.op, reason: lifecycle.reason }
      : { id: `state:${op.path}:${i}`, path: op.path, op: op.op, value: op.value, reason: op.reason }
  })
  return [...actorOps, ...sharedOps]
}

export const humanizeStateKey = (value: string) =>
  value.replace(/[_-]+/g, ' ').replace(/([a-z0-9])([A-Z])/g, '$1 $2').replace(/^\w/, (c) => c.toUpperCase())

function isLeadActor(actorId: string, actor: Record<string, unknown>) {
  return [actorId, str(actor.role), str(actor.template_id)].some((v) => ['protagonist', 'lead', 'player', '主角'].includes(v.toLowerCase()))
}

function isActorLike(actorId: string, actor: Record<string, unknown>) {
  const role = str(actor.role).toLowerCase(), tid = str(actor.template_id).toLowerCase()
  if (['story_context', 'world', 'scene', 'global', 'faction', 'base', 'instance', 'location', 'clock', 'quest'].some((m) => role === m || tid === m)) return false
  if (role || isLeadActor(actorId, actor)) return true
  const id = `${actorId} ${tid}`.toLowerCase()
  return ['important_character', 'opponent', 'supporting', 'character', 'npc', 'enemy', 'monster'].some((m) => id.includes(m))
}

function stateObjectValue(actor: Record<string, unknown>) {
  return isRecord(actor.state) ? actor.state : Object.fromEntries(Object.entries(actor).filter(([k]) => !['name', 'role', 'template_id', 'traits'].includes(k)))
}

function compactStateValue(value: unknown): unknown {
  if (value === undefined || value === null) return undefined
  if (typeof value === 'string') return value.trim() ? value : undefined
  if (Array.isArray(value)) {
    const items = value.map(compactStateValue).filter((v) => v !== undefined)
    return items.length ? items : undefined
  }
  if (isRecord(value)) {
    const entries = Object.entries(value).map(([k, v]): [string, unknown] => [k, compactStateValue(v)]).filter(([, v]) => v !== undefined)
    return entries.length ? Object.fromEntries(entries) : undefined
  }
  return value
}

// --- Field layout, number meter, and change classification ------------------

export function isBoundedNumberField(field: ActorStateField | undefined, value: unknown): boolean {
  return field?.type === 'number' && typeof value === 'number' && Number.isFinite(value)
    && typeof field.min === 'number' && Number.isFinite(field.min)
    && typeof field.max === 'number' && Number.isFinite(field.max) && field.max > field.min
}

export function resolveStateFieldLayout(field: ActorStateField | undefined, value: unknown, capacity?: unknown): { renderer: StateFieldRenderer; group: string; customGroup: boolean } {
  const renderer = resolveFieldRenderer(field, value, capacity)
  const declared = typeof field?.group === 'string' ? field.group.trim() : ''
  if (declared) return { renderer, group: declared, customGroup: true }
  const group = renderer === 'stat' || renderer === 'inline' ? 'overview' : renderer === 'block' ? 'details' : 'holdings'
  return { renderer, group, customGroup: false }
}

function resolveFieldRenderer(field: ActorStateField | undefined, value: unknown, capacity?: unknown): StateFieldRenderer {
  if (field?.type === 'number' && field.max_field && typeof value === 'number' && typeof capacity === 'number') return 'stat'
  const d = field?.display
  if (d === 'inline' || d === 'block' || d === 'list') return d
  if (d === 'stat') return isBoundedNumberField(field, value) ? 'stat' : 'inline'
  if (isBoundedNumberField(field, value)) return 'stat'
  const type = field?.type || (Array.isArray(value) ? 'list' : value === null ? 'object' : typeof value)
  if (type === 'list') return Array.isArray(value) && value.some((i) => typeof i === 'object' && i !== null) ? 'object' : 'list'
  if (type === 'object') return 'object'
  if (type === 'number' || type === 'bool' || type === 'enum') return 'inline'
  return typeof value === 'string' && value.trim().length >= LONG_TEXT_THRESHOLD ? 'block' : 'inline'
}

/** Signed ranges show magnitude from the left; color carries the sign. */
export function resolveNumberMeter(field: ActorStateField, value: unknown, capacity?: number): { widthPercent: number; tone: 'standard' | 'negative' | 'positive' | 'neutral' } | null {
  const min = field.min ?? (field.max_field ? 0 : undefined)
  const max = field.max_field ? capacity : field.max
  if (typeof value !== 'number' || !Number.isFinite(value) || typeof min !== 'number' || !Number.isFinite(min) || typeof max !== 'number' || !Number.isFinite(max) || max <= min) return null
  if (min < 0 && max > 0) {
    return { widthPercent: Math.min(100, (value < 0 ? value / min : value / max) * 100), tone: value < 0 ? 'negative' : value > 0 ? 'positive' : 'neutral' }
  }
  return { widthPercent: Math.min(100, Math.max(0, ((value - min) / (max - min)) * 100)), tone: 'standard' }
}

export function classifyStateChange(change: StoryStateChange, numeric: boolean): ClassifiedStateChange {
  const op = change.op.trim().toLowerCase()
  if (numeric && (op === 'inc' || op === 'increment' || op === 'decrement') && typeof change.value === 'number') {
    const delta = op === 'decrement' ? -Math.abs(change.value) : change.value
    return { kind: 'delta', delta, text: '', reason: change.reason, tone: delta > 0 ? 'positive' : delta < 0 ? 'negative' : 'neutral' }
  }
  const text = printableValue(change.value)
  if (op === 'archive') return { kind: 'archived', delta: null, text: '', reason: change.reason, tone: 'negative' }
  if (op === 'restore') return { kind: 'restored', delta: null, text: '', reason: change.reason, tone: 'positive' }
  if (['push', 'append', 'add'].includes(op)) return { kind: 'added', delta: null, text, reason: change.reason, tone: 'positive' }
  if (['pull', 'remove', 'delete'].includes(op)) return { kind: 'removed', delta: null, text, reason: change.reason, tone: 'negative' }
  if (op === 'unset') return { kind: 'cleared', delta: null, text: '', reason: change.reason, tone: 'neutral' }
  return { kind: 'updated', delta: null, text: '', reason: change.reason, tone: 'neutral' }
}

export function mergeFieldChanges(changes: StoryStateChange[], numeric: boolean): ClassifiedStateChange | null {
  if (!changes.length) return null
  const classified = changes.map((c) => classifyStateChange(c, numeric))
  return classified.find((c) => c.kind === 'delta') || classified.find((c) => c.kind === 'added' || c.kind === 'removed') || classified[0]
}

function printableValue(value: unknown): string {
  if (typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean') return String(value)
  if (Array.isArray(value) && value.every((i) => i === null || ['string', 'number', 'boolean'].includes(typeof i))) {
    return value.map((i) => (i === null ? '' : String(i))).filter(Boolean).join('、')
  }
  return ''
}

// --- Ledger field grouping -------------------------------------------------

export function buildLedgerGroups(entries: LedgerFieldEntry[], changes: StoryStateChange[]): LedgerFieldGroup[] {
  const groups: LedgerFieldGroup[] = []
  const byKey = new Map<string, LedgerFieldGroup>()
  const byName = new Map(entries.map((e) => [e.field?.name || e.id, e]))
  const capacities = new Set(entries.flatMap((e) => (e.field?.max_field ? [e.field.max_field] : [])))
  for (const entry of entries) {
    if (capacities.has(entry.field?.name || entry.id)) continue
    const capacityEntry = entry.field?.max_field ? byName.get(entry.field.max_field) : undefined
    const capacity = capacityEntry?.value
    const layout = resolveStateFieldLayout(entry.field, entry.value, capacity)
    let group = byKey.get(layout.group)
    if (!group) {
      group = { key: layout.group, custom: layout.customGroup, fields: [] }
      byKey.set(layout.group, group)
      groups.push(group)
    }
    group.fields.push({
      ...entry,
      renderer: layout.renderer,
      capacity: typeof capacity === 'number' ? capacity : undefined,
      change: mergeFieldChanges(matchFieldChanges(changes, entry), typeof entry.value === 'number')
        || (capacityEntry ? mergeFieldChanges(matchFieldChanges(changes, capacityEntry), false) : null),
    })
  }
  return groups.sort((a, b) => (a.custom ? 2 : BUILTIN_GROUP_PRIORITY[a.key] ?? 2) - (b.custom ? 2 : BUILTIN_GROUP_PRIORITY[b.key] ?? 2))
}

export const splitLedgerGroupsForPreview = (groups: LedgerFieldGroup[]) => ({ preview: groups.slice(0, 2), hidden: groups.slice(2) })
export const actorFieldPaths = (field: ActorStateField) => [field.id, field.path, field.name].filter((v): v is string => typeof v === 'string' && v.trim() !== '')
export const sameFieldPath = (a: string, b: string) => humanizeStateKey(a.trim()).toLocaleLowerCase() === humanizeStateKey(b.trim()).toLocaleLowerCase()

const matchFieldChanges = (changes: StoryStateChange[], entry: LedgerFieldEntry) => {
  const candidates = entry.field ? actorFieldPaths(entry.field) : [entry.id]
  return changes.filter((c) => candidates.some((p) => sameFieldPath(c.path, p) || c.path.startsWith(`${p}.`)))
}

export function changeFieldLabel(change: StoryStateChange, actors: ActorStateEntry[], schema?: ActorStateSchemaSnapshot): string {
  if (change.actorId) {
    const actor = actors.find(([id]) => id === change.actorId)?.[1]
    if (change.op === 'archive' || change.op === 'restore') return actor ? actorName(change.actorId, actor) : change.actorId
    const field = (actor ? actorTemplate(actor, schema) : undefined)?.fields?.find((c) => actorFieldPaths(c).some((p) => sameFieldPath(p, change.path)))
    return field ? field.name : humanizeStateKey(change.path)
  }
  const segments = change.path.split('.').filter(Boolean)
  return humanizeStateKey(segments[segments.length - 1] || change.path)
}

function actorLifecycleChange(op: StateOp) {
  if (!op.path.startsWith('actor_archives.')) return null
  const actorId = op.path.slice('actor_archives.'.length).trim()
  const norm = op.op.trim().toLowerCase()
  if (!actorId || (norm !== 'set' && norm !== 'unset')) return null
  const archive = isRecord(op.value) ? op.value : {}
  return { actorId, op: norm === 'set' ? 'archive' : 'restore', reason: str(op.reason) || str(archive.reason) }
}
