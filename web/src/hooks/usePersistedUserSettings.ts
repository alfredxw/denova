import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { createSettingsMergePatch, fetchSettings, patchSettings, refreshSettings } from '@/features/settings/api'
import { GLOBAL_SETTINGS_TARGET, subscribeSettingsTarget } from '@/features/settings/query'
import type { LayeredSettings, Settings } from '@/features/settings/types'
import { registerDirtyDraftGuard, useAutoSaveQueue } from '@/hooks/useAutoSave'
import { saveWithRevisionRecovery } from '@/lib/revision-conflict'
import { rebaseJSONWithRecovery } from '@/lib/three-way-rebase'

const PERSISTED_USER_SETTINGS_DELAY_MS = 1000
let nextSourceID = 1

type PersistedStringSettingKey = {
  [K in keyof Settings]-?: NonNullable<Settings[K]> extends string ? (string extends NonNullable<Settings[K]> ? K : never) : never
}[keyof Settings]

export type PersistedStringSettingDefaults = Partial<Record<PersistedStringSettingKey, string>>
export type PersistedStringSettingValues<TDefaults extends PersistedStringSettingDefaults> = { [K in keyof TDefaults]: string }

export interface PersistedUserSettingsController<TDefaults extends PersistedStringSettingDefaults> {
  values: PersistedStringSettingValues<TDefaults>
  loading: boolean
  isSaving: (key: keyof TDefaults) => boolean
  persist: <TKey extends keyof TDefaults>(key: TKey, next: string) => Promise<boolean>
  reload: () => Promise<LayeredSettings | null>
  flushPending: () => Promise<boolean>
}

interface PendingChange { mutationID: number; scope: string; value: string; baselineUserValue?: string; baselineUserPresent: boolean; baseRevision?: string }
interface SaveRequest {
  scope: string; changes: Partial<Record<PersistedStringSettingKey, string>>
  baselineUserValues: Partial<Record<PersistedStringSettingKey, string>>
  baselineUserPresent: Partial<Record<PersistedStringSettingKey, boolean>>
  baseRevision?: string; maxMutationID: number
}

const entriesOf = (v: Partial<Record<PersistedStringSettingKey, string>>) => Object.entries(v) as Array<[PersistedStringSettingKey, string]>

/** Owns optimistic user-level string preferences over the shared after-delay save lane. */
export function usePersistedUserSettings<TDefaults extends PersistedStringSettingDefaults>({ workspace, defaults }: {
  workspace: string; defaults: TDefaults
}): PersistedUserSettingsController<TDefaults> {
  const [values, setValues] = useState<PersistedStringSettingValues<TDefaults>>(() => ({ ...defaults }) as PersistedStringSettingValues<TDefaults>)
  const [savingKeys, setSavingKeys] = useState<ReadonlySet<PersistedStringSettingKey>>(() => new Set())
  const [loading, setLoading] = useState(Boolean(workspace))
  const [eventSource] = useState(() => `persisted-user-settings-${nextSourceID++}`)

  const mountedRef = useRef(true)
  const workspaceRef = useRef(workspace); workspaceRef.current = workspace
  const loadedWorkspaceRef = useRef(workspace)
  const valuesRef = useRef(values); valuesRef.current = values
  const snapshotRef = useRef<LayeredSettings | null>(null)
  const pendingRef = useRef(new Map<PersistedStringSettingKey, PendingChange>())
  const waitersRef = useRef(new Map<number, (saved: boolean) => void>())
  const nextMutationIDRef = useRef(1)
  const loadGenRef = useRef(0)
  const reloadLaneRef = useRef<(value: SaveRequest) => boolean>(() => false)

  const applyValues = useCallback((next: PersistedStringSettingValues<TDefaults>) => { valuesRef.current = next; setValues(next) }, [])
  const applySnapshot = useCallback((snapshot: LayeredSettings) => {
    const next = {} as PersistedStringSettingValues<TDefaults>
    for (const key of Object.keys(defaults) as Array<keyof TDefaults & PersistedStringSettingKey>) {
      const pending = pendingRef.current.get(key)?.value
      const effective = pending === '' ? snapshot.inherited?.user[key] : pending ?? snapshot.effective[key]
      next[key] = (effective || defaults[key] || '') as PersistedStringSettingValues<TDefaults>[typeof key]
    }
    applyValues(next)
  }, [applyValues, defaults])

  const lane = useAutoSaveQueue<SaveRequest, { snapshot: LayeredSettings }>({
    scopeKey: `persisted-user-settings:${eventSource}`,
    delayMs: PERSISTED_USER_SETTINGS_DELAY_MS,
    save: async ({ value: req }) => ({ snapshot: await updateSettingsOnLatestSnapshot(await refreshSettings(), req, req.scope) }),
    onSaved: ({ value: req }, { snapshot }) => {
      if (!mountedRef.current) return
      for (const [key, submitted] of entriesOf(req.changes)) {
        const p = pendingRef.current.get(key)
        if (p && p.mutationID <= req.maxMutationID && p.value === submitted) pendingRef.current.delete(key)
      }
      for (const [key, p] of pendingRef.current) {
        if (!Object.prototype.hasOwnProperty.call(req.changes, key)) continue
        const present = Object.prototype.hasOwnProperty.call(snapshot.user, key)
        p.baselineUserPresent = present
        p.baselineUserValue = present ? (snapshot.user[key] as string | undefined) : undefined
        p.baseRevision = snapshot.revisions?.user
      }
      for (const [id, resolve] of waitersRef.current) {
        if (id <= req.maxMutationID) { waitersRef.current.delete(id); resolve(true) }
      }
      snapshotRef.current = snapshot
      if (workspaceRef.current) applySnapshot(snapshot)
      setSavingKeys(new Set(pendingRef.current.keys()))
      const remaining = saveRequestFor(pendingRef.current)
      if (remaining) reloadLaneRef.current(remaining)
    },
    onError: ({ value: req }, error) => {
      console.warn('[usePersistedUserSettings.ts] failed to save user settings; local preference remains queued', { settingKeys: Object.keys(req.changes), error })
    },
  })
  reloadLaneRef.current = lane.reload

  const load = useCallback(async (fresh = false) => {
    const gen = ++loadGenRef.current
    if (!workspace) {
      snapshotRef.current = null
      applyValues({ ...defaults } as PersistedStringSettingValues<TDefaults>)
      setLoading(false)
      return null
    }
    setLoading(true)
    const isCurrent = () => mountedRef.current && gen === loadGenRef.current && workspaceRef.current === workspace
    try {
      const snapshot = await (fresh ? refreshSettings() : fetchSettings())
      if (!isCurrent()) return null
      snapshotRef.current = snapshot
      applySnapshot(snapshot)
      return snapshot
    } catch (error) {
      if (!isCurrent()) return null
      console.warn('[usePersistedUserSettings.ts] failed to load user settings', { error })
      if (!snapshotRef.current) applyValues({ ...defaults } as PersistedStringSettingValues<TDefaults>)
      return null
    } finally {
      if (isCurrent()) setLoading(false)
    }
  }, [applySnapshot, applyValues, defaults, workspace])

  useEffect(() => {
    mountedRef.current = true
    const changed = Boolean(loadedWorkspaceRef.current && workspace && loadedWorkspaceRef.current !== workspace)
    if (workspace) loadedWorkspaceRef.current = workspace
    void load(changed)
    return () => { mountedRef.current = false; loadGenRef.current += 1 }
  }, [load, workspace])

  useEffect(() => () => { for (const resolve of waitersRef.current.values()) resolve(false); waitersRef.current.clear() }, [])
  useEffect(() => subscribeSettingsTarget(GLOBAL_SETTINGS_TARGET, (snapshot) => {
    snapshotRef.current = snapshot
    if (workspaceRef.current) applySnapshot(snapshot)
  }), [applySnapshot])

  const persist = useCallback(<TKey extends keyof TDefaults>(key: TKey, next: string): Promise<boolean> => {
    const k = key as PersistedStringSettingKey
    const existing = pendingRef.current.get(k)
    const snapshot = snapshotRef.current
    const user = snapshot?.user
    const current = existing?.value ?? (next === '' ? user?.[k] ?? '' : valuesRef.current[key])
    if (!workspaceRef.current || next === current) return Promise.resolve(false)

    const mutationID = nextMutationIDRef.current++
    const hasUserKey = Boolean(user && Object.prototype.hasOwnProperty.call(user, k))
    pendingRef.current.set(k, {
      mutationID, scope: `${workspaceRef.current || 'global'}:user`, value: next,
      baselineUserValue: existing?.baselineUserValue ?? (hasUserKey ? (user?.[k] as string | undefined) : undefined),
      baselineUserPresent: existing?.baselineUserPresent ?? hasUserKey,
      baseRevision: existing?.baseRevision ?? snapshot?.revisions?.user,
    })
    loadGenRef.current += 1
    setLoading(false)
    if (snapshot) applySnapshot(snapshot)
    else applyValues({ ...valuesRef.current, [key]: next || defaults[key] || '' })
    setSavingKeys(new Set(pendingRef.current.keys()))
    const op = new Promise<boolean>((resolve) => waitersRef.current.set(mutationID, resolve))
    const req = saveRequestFor(pendingRef.current)
    if (req) lane.edit(req)
    return op
  }, [applySnapshot, applyValues, defaults, lane])

  const isSaving = useCallback((key: keyof TDefaults) => savingKeys.has(key as PersistedStringSettingKey), [savingKeys])
  const flushPending = useCallback(async () => { if (!lane.hasWork()) return true; await lane.flush(); return lane.getSnapshot().status !== 'error' }, [lane])
  useEffect(() => registerDirtyDraftGuard({
    workspace: 'global',
    fileName: eventSource,
    hasUnsavedChanges: () => lane.hasWork() || pendingRef.current.size > 0,
    flush: flushPending,
  }), [eventSource, flushPending, lane])

  return useMemo(() => ({ values, loading, isSaving, persist, reload: load, flushPending }), [flushPending, isSaving, load, loading, persist, values])
}

function saveRequestFor(pending: ReadonlyMap<PersistedStringSettingKey, PendingChange>): SaveRequest | null {
  if (!pending.size) return null
  const changes: SaveRequest['changes'] = {}, baselineUserValues: SaveRequest['baselineUserValues'] = {}, baselineUserPresent: SaveRequest['baselineUserPresent'] = {}
  let baseRevision: string | undefined, scope = 'global:user', maxMutationID = 0
  for (const [key, p] of pending) {
    if (maxMutationID === 0) scope = p.scope
    changes[key] = p.value
    baselineUserPresent[key] = p.baselineUserPresent
    if (p.baselineUserValue !== undefined) baselineUserValues[key] = p.baselineUserValue
    baseRevision ??= p.baseRevision
    maxMutationID = Math.max(maxMutationID, p.mutationID)
  }
  return { scope, changes, baselineUserValues, baselineUserPresent, baseRevision, maxMutationID }
}

async function updateSettingsOnLatestSnapshot(snapshot: LayeredSettings, req: SaveRequest, scope: string): Promise<LayeredSettings> {
  const baseline = { ...snapshot.user }
  for (const [k] of entriesOf(req.changes)) {
    if (req.baselineUserPresent[k]) baseline[k] = req.baselineUserValues[k]
    else delete baseline[k]
  }
  const local = { ...baseline }
  for (const [k, v] of entriesOf(req.changes)) {
    if (v === '') delete local[k]
    else local[k] = v
  }
  const rebased = await rebaseJSONWithRecovery({
    resource: 'settings', scope, id: 'user',
    baseline: { revision: req.baseRevision, value: baseline },
    local: { revision: req.baseRevision, value: local },
    external: { revision: snapshot.revisions?.user, value: snapshot.user },
  })
  let recoveryBaseRev = snapshot.revisions?.user, latestRev: string | undefined, patchBaseline = snapshot.user
  return saveWithRevisionRecovery({
    baseline: snapshot.user, draft: rebased, revision: snapshot.revisions?.user,
    save: (draft, rev) => patchSettings('user', createSettingsMergePatch(patchBaseline, draft), rev),
    loadLatest: async () => { const latest = await refreshSettings(); latestRev = latest.revisions?.user; return { value: latest.user, revision: latestRev } },
    rebase: async (previous, draft, external) => {
      const merged = await rebaseJSONWithRecovery({
        resource: 'settings', scope, id: 'user',
        baseline: { revision: recoveryBaseRev, value: previous },
        local: { revision: recoveryBaseRev, value: draft },
        external: { revision: latestRev, value: external },
      })
      recoveryBaseRev = latestRev; patchBaseline = external
      return merged
    },
  })
}
