import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { Dispatch, SetStateAction } from 'react'
import { useAutoSaveQueue } from '@/hooks/useAutoSave'
import { saveWithRevisionRecovery } from '@/lib/revision-conflict'
import { rebaseJSONValue, rebaseJSONWithRecovery } from '@/lib/three-way-rebase'
import { createSettingsMergePatch, fetchSettingsTarget, patchSettingsTarget, refreshSettingsTarget } from './api'
import { queryClient } from '@/lib/query-client'
import { settingsQueryOptions, subscribeSettingsTarget } from './query'
import type { SettingsTarget } from './query'
import type { LayeredSettings, Settings, SettingsLayer } from './types'
import { SettingsSaveError } from './save-error'

const settingsForLayer = (layered: LayeredSettings, layer: SettingsLayer): Settings =>
  layer === 'user' ? layered.user : layered.workspace

const settingsRevisionForLayer = (layered: LayeredSettings | null, layer: SettingsLayer): string | undefined =>
  layer === 'user' ? layered?.revisions?.user : layered?.revisions?.workspace

function stableStringifySettings(value: unknown): string {
  const sort = (v: unknown): unknown => {
    if (Array.isArray(v)) return v.map(sort)
    if (!v || typeof v !== 'object') return v
    return Object.keys(v as Record<string, unknown>).sort().reduce<Record<string, unknown>>((acc, k) => {
      acc[k] = sort((v as Record<string, unknown>)[k])
      return acc
    }, {})
  }
  return JSON.stringify(sort(value))
}

function useSettingsLayerAutoSave(options: {
  layer: SettingsLayer
  draft: Settings
  saved: Settings
  baseRevision?: string
  ready: boolean
  syncKey: number
  save: (settings: Settings, baseRevision?: string) => Promise<LayeredSettings>
  onSavingChange: (saving: boolean) => void
  onSaved: (next: LayeredSettings, submitted: Settings) => void | Promise<void>
  onPartialSaved: (next: LayeredSettings, submitted: Settings) => Promise<Settings>
  onStaleSuccess: (next: LayeredSettings) => void | Promise<void>
  onError: (message: string) => void
}) {
  const { layer, draft, saved, baseRevision, ready, syncKey } = options
  const draftKey = useMemo(() => stableStringifySettings(draft), [draft])
  const savedKey = useMemo(() => stableStringifySettings(saved), [saved])
  const scopeKey = `${layer}\u0000${syncKey}`
  const optsRef = useRef(options)
  optsRef.current = options
  const sRef = useRef({
    baseline: savedKey,
    initialized: false,
    mounted: true,
    waitingSync: false,
    latestDraft: draft,
    latestKey: draftKey,
    baseRev: baseRevision || '',
    blockedKey: '',
    observedKey: '',
    generation: 0,
    syncKey,
  })
  sRef.current.latestDraft = draft
  sRef.current.latestKey = draftKey
  if (draftKey !== sRef.current.blockedKey) sRef.current.blockedKey = ''

  const queue = useAutoSaveQueue<{ draft: Settings; key: string; generation: number }, LayeredSettings>({
    scopeKey,
    delayMs: 1000,
    save: async ({ value: req }) => {
      const s = sRef.current
      const opts = optsRef.current
      if (s.mounted) opts.onSavingChange(true)
      try {
        const next = s.baseRev ? await opts.save(req.draft, s.baseRev) : await opts.save(req.draft)
        if (!s.mounted) return next
        if (req.generation !== s.generation) { await opts.onStaleSuccess(next); return next }
        s.baseline = req.key
        s.baseRev = settingsRevisionForLayer(next, layer) || s.baseRev
        s.blockedKey = ''
        await opts.onSaved(next, req.draft)
        return next
      } catch (error) {
        if (s.mounted && error instanceof SettingsSaveError) {
          if (req.generation !== s.generation) { await opts.onStaleSuccess(error.snapshot); throw error }
          const retained = await opts.onPartialSaved(error.snapshot, req.draft)
          if (s.mounted && req.generation === s.generation) {
            s.baseline = stableStringifySettings(settingsForLayer(error.snapshot, layer))
            s.baseRev = settingsRevisionForLayer(error.snapshot, layer) || s.baseRev
            cancel()
            s.blockedKey = stableStringifySettings(retained)
            s.observedKey = s.blockedKey
          }
        }
        if (s.mounted && req.generation === s.generation) {
          if (!(error instanceof SettingsSaveError)) s.blockedKey = req.key
          opts.onError(error instanceof Error ? error.message : String(error))
        }
        throw error
      } finally {
        if (s.mounted) opts.onSavingChange(false)
      }
    },
  })
  const { cancel, edit, flush: flushQueue, getSnapshot, hasWork, reset } = queue

  useEffect(() => {
    sRef.current.mounted = true
    return () => { sRef.current.mounted = false; sRef.current.generation += 1 }
  }, [])

  useEffect(() => {
    const s = sRef.current
    if (s.syncKey === syncKey) return
    s.syncKey = syncKey
    s.generation += 1
    s.baseline = savedKey
    s.baseRev = baseRevision || ''
    s.initialized = true
    s.waitingSync = false
    s.blockedKey = ''
    s.observedKey = ''
    reset(scopeKey)
  }, [baseRevision, reset, savedKey, scopeKey, syncKey])

  useEffect(() => {
    if (!ready) return
    const s = sRef.current
    if (!s.initialized) {
      s.baseline = savedKey
      s.baseRev = baseRevision || ''
      s.waitingSync = draftKey !== savedKey
      s.initialized = true
      return
    }
    if (s.latestKey === s.baseline) {
      s.baseline = savedKey
      s.baseRev = baseRevision || s.baseRev
    }
  }, [baseRevision, draftKey, ready, savedKey])

  useEffect(() => {
    const s = sRef.current
    if (!ready) { s.observedKey = ''; cancel(); return }
    if (s.waitingSync) { if (draftKey === s.baseline) s.waitingSync = false; return }
    if (draftKey === s.baseline) { s.observedKey = draftKey; if (getSnapshot().status !== 'saving') cancel(); return }
    if (draftKey === s.blockedKey || s.observedKey === draftKey) return
    s.observedKey = draftKey
    edit({ draft, key: draftKey, generation: s.generation })
  }, [cancel, draft, draftKey, edit, getSnapshot, ready, syncKey])

  const flush = useCallback(async () => {
    const s = sRef.current
    if (!optsRef.current.ready || s.waitingSync) return null
    const key = s.latestKey
    if (key === s.baseline && getSnapshot().status !== 'saving') { cancel(); return null }
    if (key !== s.baseline && (!hasWork() || getSnapshot().status === 'error')) {
      s.blockedKey = ''
      s.observedKey = key
      edit({ draft: s.latestDraft, key, generation: s.generation })
    }
    const result = await flushQueue()
    const snap = getSnapshot()
    if (snap.status === 'error') throw snap.error
    return result
  }, [cancel, edit, flushQueue, getSnapshot, hasWork])

  const error = queue.error instanceof Error ? queue.error.message : queue.error === null ? null : String(queue.error)
  return { flush, status: queue.status, error }
}

type SaveLayerSettings = (settings: Settings, baseRevision?: string) => Promise<LayeredSettings>
type LayerValues<T> = Record<SettingsLayer, T>

type SettingsSnapshotSource =
  | { kind: 'load' }
  | { kind: 'own-save'; layer: SettingsLayer; submitted: Settings }
  | { kind: 'partial-save'; layer: SettingsLayer; submitted: Settings }

interface UseLayeredSettingsDraftOptions {
  target: SettingsTarget
  layer: SettingsLayer
  sourcePrefix: string
  loadSettings?: () => Promise<LayeredSettings>
  saveUserSettings?: SaveLayerSettings
  saveWorkspaceSettings?: SaveLayerSettings
}

const emptyDrafts = (): LayerValues<Settings> => ({ user: {}, workspace: {} })

/** Owns independent user/workspace drafts, rebases external updates, and serializes saves per layer. */
export function useLayeredSettingsDraft({
  target,
  layer,
  sourcePrefix,
  loadSettings,
  saveUserSettings,
  saveWorkspaceSettings,
}: UseLayeredSettingsDraftOptions) {
  const targetKind = target.kind
  const projectId = target.kind === 'project' ? target.projectId : ''
  // Reuse the canonical snapshot on the first render instead of flashing an
  // empty form while the same cached data resolves through a Promise.
  const [layered, setLayered] = useState<LayeredSettings | null>(() => loadSettings
    ? null
    : queryClient.getQueryData<LayeredSettings>(settingsQueryOptions(target).queryKey) ?? null)
  const [drafts, setDrafts] = useState<LayerValues<Settings>>(() => layered
    ? { user: layered.user, workspace: layered.workspace }
    : emptyDrafts())
  const [ready, setReady] = useState(Boolean(layered))
  const [syncVersions, setSyncVersions] = useState<LayerValues<number>>({ user: 0, workspace: 0 })
  const [savingLayers, setSavingLayers] = useState<LayerValues<boolean>>({ user: false, workspace: false })
  const [error, setError] = useState<string | null>(null)
  const mountedRef = useRef(true)
  const readyRef = useRef(ready)
  const layeredRef = useRef(layered)
  const draftsRef = useRef(drafts)
  const baselinesRef = useRef(drafts)
  const loadSequenceRef = useRef(0)
  const applySequenceRef = useRef(0)
  const suppressQuerySyncRef = useRef(0)

  const applySnapshot = useCallback(async (next: LayeredSettings, source: SettingsSnapshotSource) => {
    const applySequence = applySequenceRef.current + 1
    applySequenceRef.current = applySequence
    // Query structural sharing preserves identity when revalidation finds no
    // change. Do not rebase drafts or reset autosave for the same snapshot.
    if (source.kind === 'load' && next === layeredRef.current) return draftsRef.current
    const nextBaselines: LayerValues<Settings> = { user: next.user, workspace: next.workspace }
    const previousSnapshot = layeredRef.current
    const capturedBaselines = baselinesRef.current
    const capturedDrafts = draftsRef.current
    let nextDrafts = nextBaselines
    if (readyRef.current) {
      const rebaseLayer = async (targetLayer: SettingsLayer) => {
        if (source.kind === 'own-save' && source.layer === targetLayer) {
          return Promise.resolve(rebaseJSONValue(
            source.submitted,
            capturedDrafts[targetLayer],
            nextBaselines[targetLayer],
          ))
        }
        const partial = source.kind === 'partial-save' && source.layer === targetLayer
        const rebased = await rebaseJSONWithRecovery({
          resource: 'settings',
          scope: `${sourcePrefix}:${targetLayer}`,
          id: targetLayer,
          baseline: {
            revision: settingsRevisionForLayer(previousSnapshot, targetLayer),
            value: capturedBaselines[targetLayer],
          },
          local: {
            revision: settingsRevisionForLayer(previousSnapshot, targetLayer),
            value: partial ? source.submitted : capturedDrafts[targetLayer],
          },
          external: {
            revision: settingsRevisionForLayer(next, targetLayer),
            value: nextBaselines[targetLayer],
          },
        })
        // Retain failed edits over the canonical partial result, then replay
        // edits made during the save (including a return to the old baseline).
        return partial ? rebaseJSONValue(source.submitted, capturedDrafts[targetLayer], rebased) : rebased
      }
      const [user, workspace] = await Promise.all([rebaseLayer('user'), rebaseLayer('workspace')])
      nextDrafts = { user, workspace }
    }

    if (!mountedRef.current || applySequence !== applySequenceRef.current) return null
    // A user edit may land while an overlapping conflict is being archived. Replay
    // that newer edit over the prepared snapshot instead of replacing it.
    if (draftsRef.current !== capturedDrafts) {
      nextDrafts = {
        user: rebaseJSONValue(capturedDrafts.user, draftsRef.current.user, nextDrafts.user),
        workspace: rebaseJSONValue(capturedDrafts.workspace, draftsRef.current.workspace, nextDrafts.workspace),
      }
    }

    readyRef.current = true
    layeredRef.current = next
    draftsRef.current = nextDrafts
    baselinesRef.current = nextBaselines
    setLayered(next)
    setDrafts(nextDrafts)
    setReady(true)
    // The failed lane reconciles its baseline itself and retains its error.
    // Resetting it here would turn the preserved draft into an automatic retry.
    setSyncVersions((current) => ({
      user: current.user + (source.kind === 'partial-save' && source.layer === 'user' ? 0 : 1),
      workspace: current.workspace + (source.kind === 'partial-save' && source.layer === 'workspace' ? 0 : 1),
    }))
    setError(null)
    return nextDrafts
  }, [sourcePrefix])

  const reload = useCallback(async (fresh = false) => {
    const sequence = loadSequenceRef.current + 1
    loadSequenceRef.current = sequence
    try {
      const settingsTarget: SettingsTarget = targetKind === 'project'
        ? { kind: 'project', projectId }
        : { kind: 'global' }
      const next = await (loadSettings ?? (fresh
        ? () => refreshSettingsTarget(settingsTarget)
        : () => fetchSettingsTarget(settingsTarget)))()
      if (!mountedRef.current || sequence !== loadSequenceRef.current) return null
      const applied = await applySnapshot(next, { kind: 'load' })
      return applied ? next : null
    } catch (cause) {
      if (!mountedRef.current || sequence !== loadSequenceRef.current) return null
      const message = cause instanceof Error ? cause.message : String(cause)
      console.error(`[settings] failed to load layered settings for ${sourcePrefix}`, cause)
      setError(message)
      return null
    }
  }, [applySnapshot, loadSettings, projectId, sourcePrefix, targetKind])

  useEffect(() => {
    mountedRef.current = true
    void reload()
    return () => {
      mountedRef.current = false
      loadSequenceRef.current += 1
      applySequenceRef.current += 1
    }
  }, [reload])

  useEffect(() => {
    const settingsTarget: SettingsTarget = targetKind === 'project'
      ? { kind: 'project', projectId }
      : { kind: 'global' }
    return subscribeSettingsTarget(settingsTarget, (snapshot) => {
      if (suppressQuerySyncRef.current === 0) void applySnapshot(snapshot, { kind: 'load' })
    })
  }, [applySnapshot, projectId, targetKind])

  const setDraft: Dispatch<SetStateAction<Settings>> = useCallback((action) => {
    // Publish intent before React batches the render. A save or refresh may
    // rebase in that interval and must see every edit already accepted here.
    const current = draftsRef.current
    const settings = typeof action === 'function' ? action(current[layer]) : action
    const next = { ...current, [layer]: settings }
    draftsRef.current = next
    setDrafts(next)
  }, [layer])

  const saveLayer = useCallback(async (targetLayer: SettingsLayer, settings: Settings, baseRevision?: string) => {
    // This baseline belongs to the revision used by the first write. A reload may
    // advance baselinesRef while that request is in flight, but it must not change
    // how the original draft is interpreted during a conflict retry.
    const saveBaseline = baselinesRef.current[targetLayer]
    const customUpdater = targetLayer === 'user' ? saveUserSettings : saveWorkspaceSettings
    let patchBaseline = saveBaseline
    let recoveryBaselineRevision = baseRevision
    let latestRevision: string | undefined
    // Recovery reads belong to this save too. Publishing them into this draft
    // mid-save would reset the lane and automatically retry a later partial failure.
    suppressQuerySyncRef.current += 1
    try {
      return await saveWithRevisionRecovery({
        baseline: saveBaseline,
        draft: settings,
        revision: baseRevision,
        save: (nextDraft, revision) => customUpdater
          ? customUpdater(nextDraft, revision)
          : patchSettingsTarget(
              targetKind === 'project' ? { kind: 'project', projectId } : { kind: 'global' },
              targetLayer,
              createSettingsMergePatch(patchBaseline, nextDraft),
              revision,
            ),
        loadLatest: async () => {
          const settingsTarget: SettingsTarget = targetKind === 'project'
            ? { kind: 'project', projectId }
            : { kind: 'global' }
          const latest = await (loadSettings ?? (() => refreshSettingsTarget(settingsTarget)))()
          latestRevision = settingsRevisionForLayer(latest, targetLayer)
          return {
            value: settingsForLayer(latest, targetLayer),
            revision: latestRevision,
          }
        },
        rebase: async (baseline, draft, latest) => {
          const rebased = await rebaseJSONWithRecovery({
            resource: 'settings',
            scope: `${sourcePrefix}:${targetLayer}`,
            id: targetLayer,
            baseline: { revision: recoveryBaselineRevision, value: baseline },
            local: { revision: recoveryBaselineRevision, value: draft },
            external: { revision: latestRevision, value: latest },
          })
          recoveryBaselineRevision = latestRevision
          patchBaseline = latest
          return rebased
        },
      })
    } finally {
      suppressQuerySyncRef.current -= 1
    }
  }, [loadSettings, projectId, saveUserSettings, saveWorkspaceSettings, sourcePrefix, targetKind])

  const saveUser = useCallback((settings: Settings, revision?: string) => saveLayer('user', settings, revision), [saveLayer])
  const saveWorkspace = useCallback((settings: Settings, revision?: string) => saveLayer('workspace', settings, revision), [saveLayer])
  const applySavedSettings = useCallback(async (
    targetLayer: SettingsLayer,
    next: LayeredSettings,
    submitted: Settings,
  ) => {
    await applySnapshot(next, { kind: 'own-save', layer: targetLayer, submitted })
  }, [applySnapshot])
  const applyPartialSettings = useCallback(async (targetLayer: SettingsLayer, next: LayeredSettings, submitted: Settings) => {
    const retained = await applySnapshot(next, { kind: 'partial-save', layer: targetLayer, submitted })
    return retained?.[targetLayer] ?? draftsRef.current[targetLayer]
  }, [applySnapshot])
  const updateSavingLayer = useCallback((targetLayer: SettingsLayer, saving: boolean) => {
    if (!mountedRef.current) return
    setSavingLayers((current) => current[targetLayer] === saving ? current : { ...current, [targetLayer]: saving })
  }, [])
  const handleSaveError = useCallback((targetLayer: SettingsLayer, message: string) => {
    console.error(`[settings] failed to save ${targetLayer} settings for ${sourcePrefix}: ${message}`)
    setError(message)
  }, [sourcePrefix])

  const userAutoSave = useSettingsLayerAutoSave({
    layer: 'user',
    draft: drafts.user,
    saved: layered?.user ?? {},
    baseRevision: layered?.revisions?.user,
    ready,
    syncKey: syncVersions.user,
    save: saveUser,
    onSavingChange: (saving) => updateSavingLayer('user', saving),
    onSaved: (next, submitted) => applySavedSettings('user', next, submitted),
    onPartialSaved: (next, submitted) => applyPartialSettings('user', next, submitted),
    onStaleSuccess: async () => { await reload() },
    onError: (message) => handleSaveError('user', message),
  })
  const workspaceAutoSave = useSettingsLayerAutoSave({
    layer: 'workspace',
    draft: drafts.workspace,
    saved: layered?.workspace ?? {},
    baseRevision: layered?.revisions?.workspace,
    ready,
    syncKey: syncVersions.workspace,
    save: saveWorkspace,
    onSavingChange: (saving) => updateSavingLayer('workspace', saving),
    onSaved: (next, submitted) => applySavedSettings('workspace', next, submitted),
    onPartialSaved: (next, submitted) => applyPartialSettings('workspace', next, submitted),
    onStaleSuccess: async () => { await reload() },
    onError: (message) => handleSaveError('workspace', message),
  })

  const saveNow = useCallback(async () => {
    setError(null)
    const flush = layer === 'user' ? userAutoSave.flush : workspaceAutoSave.flush
    try {
      return await flush()
    } catch (cause) {
      const message = cause instanceof Error ? cause.message : String(cause)
      if (mountedRef.current) setError(message)
      throw cause
    }
  }, [layer, userAutoSave.flush, workspaceAutoSave.flush])

  const activeAutoSave = layer === 'user' ? userAutoSave : workspaceAutoSave

  return {
    layered,
    draft: drafts[layer],
    setDraft,
    saving: savingLayers.user || savingLayers.workspace,
    autosaveStatus: activeAutoSave.status,
    autosaveError: activeAutoSave.error,
    error,
    setError,
    reload,
    saveNow,
  }
}
