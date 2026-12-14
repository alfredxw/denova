import type { Settings } from './types'

type JSONMergePatch<T> = T extends readonly unknown[] ? T | null
  : T extends object ? { [K in keyof T]?: JSONMergePatch<NonNullable<T[K]>> | null }
    : T | null

export type SettingsPatch = JSONMergePatch<Settings>

const UNCHANGED = Symbol('unchanged')
const isPlainObject = (v: unknown): v is Record<string, unknown> => Boolean(v) && typeof v === 'object' && !Array.isArray(v)

function diffValue(baseline: unknown, draft: unknown): unknown | typeof UNCHANGED {
  if (Object.is(baseline, draft)) return UNCHANGED
  if (Array.isArray(baseline) || Array.isArray(draft)) return JSON.stringify(baseline) === JSON.stringify(draft) ? UNCHANGED : draft
  if (!isPlainObject(baseline) || !isPlainObject(draft)) return draft
  const result: Record<string, unknown> = {}
  for (const key of new Set([...Object.keys(baseline), ...Object.keys(draft)])) {
    if (!Object.hasOwn(draft, key) || draft[key] === undefined) { result[key] = null; continue }
    if (!Object.hasOwn(baseline, key)) { result[key] = draft[key]; continue }
    const child = diffValue(baseline[key], draft[key])
    if (child !== UNCHANGED) result[key] = child
  }
  return Object.keys(result).length === 0 ? UNCHANGED : result
}

/** Builds a settings patch, retaining complete atomic engine model selections. */
export function createSettingsMergePatch(baseline: Settings, draft: Settings): SettingsPatch {
  const patch = diffValue(baseline, draft)
  if (patch === UNCHANGED || !isPlainObject(patch)) return {}
  const settingsPatch = patch as SettingsPatch
  // The API replaces each engine model/effort branch atomically; recursive diff would drop unchanged siblings.
  for (const role of ['ide', 'general', 'interactive_story'] as const) {
    const runtimePatch = settingsPatch.agent_runtimes?.[role]
    for (const engine of ['codex', 'claude', 'grok', 'antigravity'] as const) {
      const settings = draft.agent_runtimes?.[role]?.[engine]
      if (runtimePatch?.[engine] && settings) Object.assign(runtimePatch, { [engine]: { ...settings } })
    }
  }
  return settingsPatch
}
