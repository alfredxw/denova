import { useCallback, useEffect, useMemo, useRef, useState, type Dispatch, type SetStateAction } from 'react'
import { useAutoSaveQueue } from '@/hooks/useAutoSave'
import { queryClient } from '@/lib/query-client'
import { saveWithRevisionRecovery } from '@/lib/revision-conflict'
import { rebaseJSONValue, rebaseJSONWithRecovery } from '@/lib/three-way-rebase'
import { createSettingsMergePatch, fetchSettingsTarget, patchSettingsTarget, refreshSettingsTarget } from './api'
import { settingsQueryOptions, subscribeSettingsTarget, type SettingsTarget } from './query'
import { SettingsSaveError } from './save-error'
import type { LayeredSettings, Settings, SettingsLayer } from './types'

type SaveLayerSettings = (settings: Settings, baseRevision?: string) => Promise<LayeredSettings>
type LayerValues<T> = Record<SettingsLayer, T>
type SettingsSnapshotSource =
  | { kind: 'load' }
  | { kind: 'own-save'; layer: SettingsLayer; submitted: Settings }
  | { kind: 'partial-save'; layer: SettingsLayer; submitted: Settings }

const settingsForLayer = (layered: LayeredSettings, layer: SettingsLayer): Settings => layer === 'user' ? layered.user : layered.workspace
const revisionForLayer = (layered: LayeredSettings | null, layer: SettingsLayer) => layer === 'user' ? layered?.revisions?.user : layered?.revisions?.workspace

function stableStringify(value: unknown): string {
  const sort = (v: unknown): unknown => Array.isArray(v) ? v.map(sort)
    : !v || typeof v !== 'object' ? v
      : Object.fromEntries(Object.keys(v as Record<string, unknown>).sort().map((k) => [k, sort((v as Record<string, unknown>)[k])]))
  return JSON.stringify(sort(value))
}

function useSettingsLayerAutoSave(options: {
  layer: SettingsLayer; draft: Settings; saved: Settings; baseRevision?: string; ready: boolean; syncKey: number
  save: SaveLayerSettings; onSavingChange: (saving: boolean) => void
  onSaved: (next: LayeredSettings, submitted: Settings) => void | Promise<void>
  onPartialSaved: (next: LayeredSettings, submitted: Settings) => Promise<Settings>
  onStaleSuccess: (next: LayeredSettings) => void | Promise<void>; onError: (message: string) => void
}) {
  const { layer, draft, saved, baseRevision, ready, syncKey } = options
  const draftKey = useMemo(() => stableStringify(draft), [draft])
  const savedKey = useMemo(() => stableStringify(saved), [saved])
  const scopeKey = `${layer}\u0000${syncKey}`
  const optsRef = useRef(options)
  optsRef.current = options
  const sRef = useRef({
    baseline: savedKey, initialized: false, mounted: true, waitingSync: false,
    latestDraft: draft, latestKey: draftKey, baseRev: baseRevision || '',
    blockedKey: '', observedKey: '', generation: 0, syncKey,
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
        s.baseline = req.key; s.baseRev = revisionForLayer(next, layer) || s.baseRev; s.blockedKey = ''
        await opts.onSaved(next, req.draft)
        return next
      } catch (error) {
        if (s.mounted && error instanceof SettingsSaveError) {
          if (req.generation !== s.generation) { await opts.onStaleSuccess(error.snapshot); throw error }
          const retained = await opts.onPartialSaved(error.snapshot, req.draft)
          if (s.mounted && req.generation === s.generation) {
            s.baseline = stableStringify(settingsForLayer(error.snapshot, layer))
            s.baseRev = revisionForLayer(error.snapshot, layer) || s.baseRev
            cancel(); s.blockedKey = stableStringify(retained); s.observedKey = s.blockedKey
          }
        }
        if (s.mounted && req.generation === s.generation) {
          if (!(error instanceof SettingsSaveError)) s.blockedKey = req.key
          opts.onError(error instanceof Error ? error.message : String(error))
        }
        throw error
      } finally { if (s.mounted) opts.onSavingChange(false) }
    },
  })
  const { cancel, edit, flush: flushQueue, getSnapshot, hasWork, reset } = queue

  useEffect(() => { sRef.current.mounted = true; return () => { sRef.current.mounted = false; sRef.current.generation += 1 } }, [])

  useEffect(() => {
    const s = sRef.current
    if (s.syncKey === syncKey) return
    Object.assign(s, { syncKey, generation: s.generation + 1, baseline: savedKey, baseRev: baseRevision || '', initialized: true, waitingSync: false, blockedKey: '', observedKey: '' })
    reset(scopeKey)
  }, [baseRevision, reset, savedKey, scopeKey, syncKey])

  useEffect(() => {
    if (!ready) return
    const s = sRef.current
    if (!s.initialized) {
      Object.assign(s, { baseline: savedKey, baseRev: baseRevision || '', waitingSync: draftKey !== savedKey, initialized: true })
    } else if (s.latestKey === s.baseline) {
      s.baseline = savedKey; s.baseRev = baseRevision || s.baseRev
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
      s.blockedKey = ''; s.observedKey = key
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

/** Owns independent user/workspace drafts, rebases external updates, and serializes saves per layer. */
export function useLayeredSettingsDraft({ target, layer, sourcePrefix, loadSettings, saveUserSettings, saveWorkspaceSettings }: {
  target: SettingsTarget; layer: SettingsLayer; sourcePrefix: string
  loadSettings?: () => Promise<LayeredSettings>; saveUserSettings?: SaveLayerSettings; saveWorkspaceSettings?: SaveLayerSettings
}) {
  const targetKind = target.kind
  const projectId = target.kind === 'project' ? target.projectId : ''
  const resolveTarget = useCallback((): SettingsTarget => targetKind === 'project' ? { kind: 'project', projectId } : { kind: 'global' }, [projectId, targetKind])

  const [layered, setLayered] = useState<LayeredSettings | null>(() => loadSettings ? null : queryClient.getQueryData<LayeredSettings>(settingsQueryOptions(target).queryKey) ?? null)
  const [drafts, setDrafts] = useState<LayerValues<Settings>>(() => layered ? { user: layered.user, workspace: layered.workspace } : { user: {}, workspace: {} })
  const [ready, setReady] = useState(Boolean(layered))
  const [syncVersions, setSyncVersions] = useState<LayerValues<number>>({ user: 0, workspace: 0 })
  const [savingLayers, setSavingLayers] = useState<LayerValues<boolean>>({ user: false, workspace: false })
  const [error, setError] = useState<string | null>(null)
  const mountedRef = useRef(true)
  const readyRef = useRef(ready)
  const layeredRef = useRef(layered)
  const draftsRef = useRef(drafts)
  const baselinesRef = useRef(drafts)
  const loadSeqRef = useRef(0)
  const applySeqRef = useRef(0)
  const suppressQuerySyncRef = useRef(0)

  const applySnapshot = useCallback(async (next: LayeredSettings, source: SettingsSnapshotSource) => {
    const seq = ++applySeqRef.current
    if (source.kind === 'load' && next === layeredRef.current) return draftsRef.current
    const nextBaselines: LayerValues<Settings> = { user: next.user, workspace: next.workspace }
    const prevSnapshot = layeredRef.current
    const capturedBaselines = baselinesRef.current
    const capturedDrafts = draftsRef.current
    let nextDrafts = nextBaselines
    if (readyRef.current) {
      const rebaseLayer = async (targetLayer: SettingsLayer) => {
        if (source.kind === 'own-save' && source.layer === targetLayer) {
          return rebaseJSONValue(source.submitted, capturedDrafts[targetLayer], nextBaselines[targetLayer])
        }
        const partial = source.kind === 'partial-save' && source.layer === targetLayer
        const rebased = await rebaseJSONWithRecovery({
          resource: 'settings', scope: `${sourcePrefix}:${targetLayer}`, id: targetLayer,
          baseline: { revision: revisionForLayer(prevSnapshot, targetLayer), value: capturedBaselines[targetLayer] },
          local: { revision: revisionForLayer(prevSnapshot, targetLayer), value: partial ? source.submitted : capturedDrafts[targetLayer] },
          external: { revision: revisionForLayer(next, targetLayer), value: nextBaselines[targetLayer] },
        })
        return partial ? rebaseJSONValue(source.submitted, capturedDrafts[targetLayer], rebased) : rebased
      }
      const [user, workspace] = await Promise.all([rebaseLayer('user'), rebaseLayer('workspace')])
      nextDrafts = { user, workspace }
    }
    if (!mountedRef.current || seq !== applySeqRef.current) return null
    if (draftsRef.current !== capturedDrafts) {
      nextDrafts = {
        user: rebaseJSONValue(capturedDrafts.user, draftsRef.current.user, nextDrafts.user),
        workspace: rebaseJSONValue(capturedDrafts.workspace, draftsRef.current.workspace, nextDrafts.workspace),
      }
    }
    readyRef.current = true; layeredRef.current = next; draftsRef.current = nextDrafts; baselinesRef.current = nextBaselines
    setLayered(next); setDrafts(nextDrafts); setReady(true)
    setSyncVersions((cur) => ({
      user: cur.user + (source.kind === 'partial-save' && source.layer === 'user' ? 0 : 1),
      workspace: cur.workspace + (source.kind === 'partial-save' && source.layer === 'workspace' ? 0 : 1),
    }))
    setError(null)
    return nextDrafts
  }, [sourcePrefix])

  const reload = useCallback(async (fresh = false) => {
    const seq = ++loadSeqRef.current
    try {
      const settingsTarget = resolveTarget()
      const next = await (loadSettings ?? (fresh ? () => refreshSettingsTarget(settingsTarget) : () => fetchSettingsTarget(settingsTarget)))()
      if (!mountedRef.current || seq !== loadSeqRef.current) return null
      return (await applySnapshot(next, { kind: 'load' })) ? next : null
    } catch (cause) {
      if (!mountedRef.current || seq !== loadSeqRef.current) return null
      console.error(`[settings] failed to load layered settings for ${sourcePrefix}`, cause)
      setError(cause instanceof Error ? cause.message : String(cause))
      return null
    }
  }, [applySnapshot, loadSettings, resolveTarget, sourcePrefix])

  useEffect(() => {
    mountedRef.current = true; void reload()
    return () => { mountedRef.current = false; loadSeqRef.current += 1; applySeqRef.current += 1 }
  }, [reload])

  useEffect(() => subscribeSettingsTarget(resolveTarget(), (snapshot) => {
    if (suppressQuerySyncRef.current === 0) void applySnapshot(snapshot, { kind: 'load' })
  }), [applySnapshot, resolveTarget])

  const setDraft: Dispatch<SetStateAction<Settings>> = useCallback((action) => {
    const current = draftsRef.current
    const next = { ...current, [layer]: typeof action === 'function' ? action(current[layer]) : action }
    draftsRef.current = next; setDrafts(next)
  }, [layer])

  const saveLayer = useCallback(async (targetLayer: SettingsLayer, settings: Settings, baseRevision?: string) => {
    const saveBaseline = baselinesRef.current[targetLayer]
    const customUpdater = targetLayer === 'user' ? saveUserSettings : saveWorkspaceSettings
    let patchBaseline = saveBaseline
    let recoveryBaselineRev = baseRevision
    let latestRev: string | undefined
    suppressQuerySyncRef.current += 1
    try {
      return await saveWithRevisionRecovery({
        baseline: saveBaseline, draft: settings, revision: baseRevision,
        save: (nextDraft, rev) => customUpdater ? customUpdater(nextDraft, rev) : patchSettingsTarget(resolveTarget(), targetLayer, createSettingsMergePatch(patchBaseline, nextDraft), rev),
        loadLatest: async () => {
          const latest = await (loadSettings ?? (() => refreshSettingsTarget(resolveTarget())))()
          latestRev = revisionForLayer(latest, targetLayer)
          return { value: settingsForLayer(latest, targetLayer), revision: latestRev }
        },
        rebase: async (baseline, draftValue, latest) => {
          const rebased = await rebaseJSONWithRecovery({
            resource: 'settings', scope: `${sourcePrefix}:${targetLayer}`, id: targetLayer,
            baseline: { revision: recoveryBaselineRev, value: baseline },
            local: { revision: recoveryBaselineRev, value: draftValue },
            external: { revision: latestRev, value: latest },
          })
          recoveryBaselineRev = latestRev; patchBaseline = latest
          return rebased
        },
      })
    } finally { suppressQuerySyncRef.current -= 1 }
  }, [loadSettings, resolveTarget, saveUserSettings, saveWorkspaceSettings, sourcePrefix])

  const layerAutoSaveProps = (targetLayer: SettingsLayer) => ({
    layer: targetLayer,
    draft: drafts[targetLayer],
    saved: (layered ? settingsForLayer(layered, targetLayer) : undefined) ?? {},
    baseRevision: revisionForLayer(layered, targetLayer),
    ready,
    syncKey: syncVersions[targetLayer],
    save: (settings: Settings, rev?: string) => saveLayer(targetLayer, settings, rev),
    onSavingChange: (saving: boolean) => { if (mountedRef.current) setSavingLayers((cur) => cur[targetLayer] === saving ? cur : { ...cur, [targetLayer]: saving }) },
    onSaved: async (next: LayeredSettings, submitted: Settings) => { await applySnapshot(next, { kind: 'own-save', layer: targetLayer, submitted }) },
    onPartialSaved: async (next: LayeredSettings, submitted: Settings) => (await applySnapshot(next, { kind: 'partial-save', layer: targetLayer, submitted }))?.[targetLayer] ?? draftsRef.current[targetLayer],
    onStaleSuccess: async () => { await reload() },
    onError: (msg: string) => { console.error(`[settings] failed to save ${targetLayer} settings for ${sourcePrefix}: ${msg}`); setError(msg) },
  })

  const userAutoSave = useSettingsLayerAutoSave(layerAutoSaveProps('user'))
  const workspaceAutoSave = useSettingsLayerAutoSave(layerAutoSaveProps('workspace'))
  const activeAutoSave = layer === 'user' ? userAutoSave : workspaceAutoSave

  const saveNow = useCallback(async () => {
    setError(null)
    try { return await (layer === 'user' ? userAutoSave.flush : workspaceAutoSave.flush)() }
    catch (cause) {
      if (mountedRef.current) setError(cause instanceof Error ? cause.message : String(cause))
      throw cause
    }
  }, [layer, userAutoSave.flush, workspaceAutoSave.flush])

  return {
    layered, draft: drafts[layer], setDraft,
    saving: savingLayers.user || savingLayers.workspace,
    autosaveStatus: activeAutoSave.status, autosaveError: activeAutoSave.error,
    error, setError, reload, saveNow,
  }
}
