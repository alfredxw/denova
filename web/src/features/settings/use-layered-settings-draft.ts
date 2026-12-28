import { useCallback, useEffect, useMemo, useRef, useState, type Dispatch, type SetStateAction } from 'react'
import { registerDirtyDraftGuard, useAutoSaveQueue } from '@/hooks/useAutoSave'
import { queryClient } from '@/lib/query-client'
import { saveWithRevisionRecovery } from '@/lib/revision-conflict'
import { rebaseJSONValue, rebaseJSONWithRecovery } from '@/lib/three-way-rebase'
import { createSettingsMergePatch, fetchSettingsTarget, patchSettingsTarget, refreshSettingsTarget, SettingsSaveError } from './api'
import { settingsQueryOptions, subscribeSettingsTarget, type SettingsTarget } from './query'
import type { LayeredSettings, Settings, SettingsLayer } from './types'

type SaveLayerSettings = (settings: Settings, baseRevision?: string) => Promise<LayeredSettings>
type LayerValues<T> = Record<SettingsLayer, T>
type SnapshotSource = { kind: 'load' } | { kind: 'own-save' | 'partial-save'; layer: SettingsLayer; submitted: Settings }

const errMsg = (e: unknown) => e instanceof Error ? e.message : String(e)
const stableStringify = (value: unknown): string => {
  if (value === null || typeof value !== 'object') return JSON.stringify(value)
  if (Array.isArray(value)) {
    let out = '['
    for (let i = 0; i < value.length; i += 1) {
      if (i > 0) out += ','
      const item = value[i]
      out += item === undefined || typeof item === 'function' || typeof item === 'symbol' ? 'null' : stableStringify(item)
    }
    return `${out}]`
  }
  const rec = value as Record<string, unknown>
  const keys = Object.keys(rec).sort()
  let out = '{'
  let first = true
  for (let i = 0; i < keys.length; i += 1) {
    const k = keys[i]
    const v = rec[k]
    if (v === undefined || typeof v === 'function' || typeof v === 'symbol') continue
    if (!first) out += ','
    first = false
    out += `${JSON.stringify(k)}:${stableStringify(v)}`
  }
  return `${out}}`
}

function useSettingsLayerAutoSave(options: {
  layer: SettingsLayer; draft: Settings; saved: Settings; baseRevision?: string; ready: boolean; syncKey: number
  save: SaveLayerSettings; onSavingChange: (saving: boolean) => void; onSaved: (next: LayeredSettings, submitted: Settings) => Promise<void>
  onPartialSaved: (next: LayeredSettings, submitted: Settings) => Promise<Settings>; onStaleSuccess: () => Promise<void>; onError: (msg: string) => void
}) {
  const { layer, draft, saved, baseRevision, ready, syncKey } = options
  const draftKey = useMemo(() => stableStringify(draft), [draft]), savedKey = useMemo(() => stableStringify(saved), [saved])
  const scopeKey = `${layer}\u0000${syncKey}`, optsRef = useRef(options)
  optsRef.current = options
  const sRef = useRef({ baseline: savedKey, initialized: false, mounted: true, waitingSync: false, latestDraft: draft, latestKey: draftKey, baseRev: baseRevision || '', blockedKey: '', observedKey: '', generation: 0, syncKey })
  sRef.current.latestDraft = draft; sRef.current.latestKey = draftKey
  if (draftKey !== sRef.current.blockedKey) sRef.current.blockedKey = ''

  const queue = useAutoSaveQueue<{ draft: Settings; key: string; generation: number }, LayeredSettings>({
    scopeKey, delayMs: 1000,
    save: async ({ value: req }) => {
      const s = sRef.current, opts = optsRef.current
      if (s.mounted) opts.onSavingChange(true)
      try {
        const next = s.baseRev ? await opts.save(req.draft, s.baseRev) : await opts.save(req.draft)
        if (!s.mounted) return next
        if (req.generation !== s.generation) { await opts.onStaleSuccess(); return next }
        s.baseline = req.key; s.baseRev = next.revisions?.[layer] || s.baseRev; s.blockedKey = ''
        await opts.onSaved(next, req.draft); return next
      } catch (error) {
        if (s.mounted && error instanceof SettingsSaveError) {
          if (req.generation !== s.generation) { await opts.onStaleSuccess(); throw error }
          const retained = await opts.onPartialSaved(error.snapshot, req.draft)
          if (s.mounted && req.generation === s.generation) {
            s.baseline = stableStringify(error.snapshot[layer]); s.baseRev = error.snapshot.revisions?.[layer] || s.baseRev
            cancel(); s.blockedKey = stableStringify(retained); s.observedKey = s.blockedKey
          }
        }
        if (s.mounted && req.generation === s.generation) { if (!(error instanceof SettingsSaveError)) s.blockedKey = req.key; opts.onError(errMsg(error)) }
        throw error
      } finally { if (s.mounted) opts.onSavingChange(false) }
    },
  })
  const { cancel, edit, flush: flushQueue, getSnapshot, hasWork, reset } = queue

  useEffect(() => { sRef.current.mounted = true; return () => { sRef.current.mounted = false; sRef.current.generation += 1 } }, [])
  useEffect(() => {
    const s = sRef.current; if (s.syncKey === syncKey) return
    Object.assign(s, { syncKey, generation: s.generation + 1, baseline: savedKey, baseRev: baseRevision || '', initialized: true, waitingSync: false, blockedKey: '', observedKey: '' })
    reset(scopeKey)
  }, [baseRevision, reset, savedKey, scopeKey, syncKey])
  useEffect(() => {
    if (!ready) return
    const s = sRef.current
    if (!s.initialized) Object.assign(s, { baseline: savedKey, baseRev: baseRevision || '', waitingSync: draftKey !== savedKey, initialized: true })
    else if (s.latestKey === s.baseline) { s.baseline = savedKey; s.baseRev = baseRevision || s.baseRev }
  }, [baseRevision, draftKey, ready, savedKey])
  useEffect(() => {
    const s = sRef.current
    if (!ready) { s.observedKey = ''; cancel(); return }
    if (s.waitingSync) { if (draftKey === s.baseline) s.waitingSync = false; return }
    if (draftKey === s.baseline) { s.observedKey = draftKey; if (getSnapshot().status !== 'saving') cancel(); return }
    if (draftKey === s.blockedKey || s.observedKey === draftKey) return
    s.observedKey = draftKey; edit({ draft, key: draftKey, generation: s.generation })
  }, [cancel, draft, draftKey, edit, getSnapshot, ready, syncKey])

  const flush = useCallback(async () => {
    const s = sRef.current, key = s.latestKey
    if (!optsRef.current.ready || s.waitingSync) return null
    if (key === s.baseline && getSnapshot().status !== 'saving') { cancel(); return null }
    if (key !== s.baseline && (!hasWork() || getSnapshot().status === 'error')) { s.blockedKey = ''; s.observedKey = key; edit({ draft: s.latestDraft, key, generation: s.generation }) }
    const result = await flushQueue(), snap = getSnapshot()
    if (snap.status === 'error') throw snap.error
    return result
  }, [cancel, edit, flushQueue, getSnapshot, hasWork])
  const hasUnsavedChanges = useCallback(() => {
    const s = sRef.current
    if (!optsRef.current.ready || s.waitingSync) return false
    return hasWork() || s.latestKey !== s.baseline
  }, [hasWork])
  return { flush, hasUnsavedChanges, status: queue.status, error: queue.error === null ? null : errMsg(queue.error) }
}

/** Owns independent user/workspace drafts, rebases external updates, and serializes saves per layer. */
export function useLayeredSettingsDraft({ target, layer, sourcePrefix, loadSettings, saveUserSettings, saveWorkspaceSettings }: {
  target: SettingsTarget; layer: SettingsLayer; sourcePrefix: string
  loadSettings?: () => Promise<LayeredSettings>; saveUserSettings?: SaveLayerSettings; saveWorkspaceSettings?: SaveLayerSettings
}) {
  const targetKind = target.kind, projectId = target.kind === 'project' ? target.projectId : ''
  const resolveTarget = useCallback((): SettingsTarget => targetKind === 'project' ? { kind: 'project', projectId } : { kind: 'global' }, [projectId, targetKind])
  const [layered, setLayered] = useState<LayeredSettings | null>(() => loadSettings ? null : queryClient.getQueryData<LayeredSettings>(settingsQueryOptions(target).queryKey) ?? null)
  const [drafts, setDrafts] = useState<LayerValues<Settings>>(() => layered ? { user: layered.user, workspace: layered.workspace } : { user: {}, workspace: {} })
  const [ready, setReady] = useState(Boolean(layered)), [syncVersions, setSyncVersions] = useState<LayerValues<number>>({ user: 0, workspace: 0 })
  const [savingLayers, setSavingLayers] = useState<LayerValues<boolean>>({ user: false, workspace: false }), [error, setError] = useState<string | null>(null)
  const refs = useRef({ mounted: true, ready, layered, drafts, baselines: drafts, loadSeq: 0, applySeq: 0, suppressSync: 0 })

  const rebase = useCallback((l: SettingsLayer, baseRev: string | undefined, extRev: string | undefined, baseline: Settings, local: Settings, external: Settings) =>
    rebaseJSONWithRecovery({ resource: 'settings', scope: `${sourcePrefix}:${l}`, id: l, baseline: { revision: baseRev, value: baseline }, local: { revision: baseRev, value: local }, external: { revision: extRev, value: external } }), [sourcePrefix])

  const applySnapshot = useCallback(async (next: LayeredSettings, source: SnapshotSource) => {
    const r = refs.current, seq = ++r.applySeq
    if (source.kind === 'load' && next === r.layered) return r.drafts
    const nextBase: LayerValues<Settings> = { user: next.user, workspace: next.workspace }, prev = r.layered, capBase = r.baselines, capDrafts = r.drafts
    let nextDrafts = nextBase
    if (r.ready) {
      const rebaseLayer = async (l: SettingsLayer) => {
        if (source.kind === 'own-save' && source.layer === l) return rebaseJSONValue(source.submitted, capDrafts[l], nextBase[l])
        const partial = source.kind === 'partial-save' && source.layer === l
        const rebased = await rebase(l, prev?.revisions?.[l], next.revisions?.[l], capBase[l], partial ? source.submitted : capDrafts[l], nextBase[l])
        return partial ? rebaseJSONValue(source.submitted, capDrafts[l], rebased) : rebased
      }
      const [user, workspace] = await Promise.all([rebaseLayer('user'), rebaseLayer('workspace')])
      nextDrafts = { user, workspace }
    }
    if (!r.mounted || seq !== r.applySeq) return null
    if (r.drafts !== capDrafts) nextDrafts = { user: rebaseJSONValue(capDrafts.user, r.drafts.user, nextDrafts.user), workspace: rebaseJSONValue(capDrafts.workspace, r.drafts.workspace, nextDrafts.workspace) }
    Object.assign(r, { ready: true, layered: next, drafts: nextDrafts, baselines: nextBase })
    setLayered(next); setDrafts(nextDrafts); setReady(true); setError(null)
    setSyncVersions(c => ({ user: c.user + (source.kind === 'partial-save' && source.layer === 'user' ? 0 : 1), workspace: c.workspace + (source.kind === 'partial-save' && source.layer === 'workspace' ? 0 : 1) }))
    return nextDrafts
  }, [rebase])

  const reload = useCallback(async (fresh = false) => {
    const r = refs.current, seq = ++r.loadSeq
    try {
      const t = resolveTarget(), next = await (loadSettings ?? (fresh ? () => refreshSettingsTarget(t) : () => fetchSettingsTarget(t)))()
      return !r.mounted || seq !== r.loadSeq ? null : (await applySnapshot(next, { kind: 'load' })) ? next : null
    } catch (cause) {
      if (r.mounted && seq === r.loadSeq) { console.error(`[settings] failed to load layered settings for ${sourcePrefix}`, cause); setError(errMsg(cause)) }
      return null
    }
  }, [applySnapshot, loadSettings, resolveTarget, sourcePrefix])

  useEffect(() => { const r = refs.current; r.mounted = true; void reload(); return () => { r.mounted = false; r.loadSeq += 1; r.applySeq += 1 } }, [reload])
  useEffect(() => subscribeSettingsTarget(resolveTarget(), snap => { if (refs.current.suppressSync === 0) void applySnapshot(snap, { kind: 'load' }) }), [applySnapshot, resolveTarget])

  const setDraft: Dispatch<SetStateAction<Settings>> = useCallback(action => {
    const cur = refs.current.drafts, next = { ...cur, [layer]: typeof action === 'function' ? action(cur[layer]) : action }
    refs.current.drafts = next; setDrafts(next)
  }, [layer])

  const saveLayer = useCallback(async (l: SettingsLayer, settings: Settings, baseRev?: string) => {
    const r = refs.current, saveBase = r.baselines[l], custom = l === 'user' ? saveUserSettings : saveWorkspaceSettings
    let patchBase = saveBase, recRev = baseRev, latestRev: string | undefined
    r.suppressSync += 1
    try {
      return await saveWithRevisionRecovery({
        baseline: saveBase, draft: settings, revision: baseRev,
        save: (d, rev) => custom ? custom(d, rev) : patchSettingsTarget(resolveTarget(), l, createSettingsMergePatch(patchBase, d), rev),
        loadLatest: async () => { const latest = await (loadSettings ?? (() => refreshSettingsTarget(resolveTarget())))(); latestRev = latest.revisions?.[l]; return { value: latest[l], revision: latestRev } },
        rebase: async (base, d, latest) => { const rebased = await rebase(l, recRev, latestRev, base, d, latest); recRev = latestRev; patchBase = latest; return rebased },
      })
    } finally { r.suppressSync -= 1 }
  }, [loadSettings, rebase, resolveTarget, saveUserSettings, saveWorkspaceSettings])

  const autoSaveProps = (l: SettingsLayer) => ({
    layer: l, draft: drafts[l], saved: layered?.[l] ?? {}, baseRevision: layered?.revisions?.[l], ready, syncKey: syncVersions[l],
    save: (s: Settings, rev?: string) => saveLayer(l, s, rev),
    onSavingChange: (saving: boolean) => { if (refs.current.mounted) setSavingLayers(c => c[l] === saving ? c : { ...c, [l]: saving }) },
    onSaved: async (next: LayeredSettings, submitted: Settings) => { await applySnapshot(next, { kind: 'own-save', layer: l, submitted }) },
    onPartialSaved: async (next: LayeredSettings, submitted: Settings) => (await applySnapshot(next, { kind: 'partial-save', layer: l, submitted }))?.[l] ?? refs.current.drafts[l],
    onStaleSuccess: async () => { await reload() },
    onError: (msg: string) => { console.error(`[settings] failed to save ${l} settings for ${sourcePrefix}: ${msg}`); setError(msg) },
  })
  const userAuto = useSettingsLayerAutoSave(autoSaveProps('user')), wsAuto = useSettingsLayerAutoSave(autoSaveProps('workspace'))
  const activeAuto = layer === 'user' ? userAuto : wsAuto
  const saveNow = useCallback(async () => {
    setError(null)
    try { return await (layer === 'user' ? userAuto.flush : wsAuto.flush)() }
    catch (cause) { if (refs.current.mounted) setError(errMsg(cause)); throw cause }
  }, [layer, userAuto.flush, wsAuto.flush])

  useEffect(() => registerDirtyDraftGuard({
    workspace: targetKind === 'project' ? projectId : 'global',
    fileName: `settings:${sourcePrefix}`,
    hasUnsavedChanges: () => userAuto.hasUnsavedChanges() || wsAuto.hasUnsavedChanges(),
    flush: async () => {
      try {
        await Promise.all([
          userAuto.hasUnsavedChanges() ? userAuto.flush() : Promise.resolve(null),
          wsAuto.hasUnsavedChanges() ? wsAuto.flush() : Promise.resolve(null),
        ])
        return true
      } catch (cause) {
        if (refs.current.mounted) setError(errMsg(cause))
        return false
      }
    },
  }), [projectId, sourcePrefix, targetKind, userAuto.flush, userAuto.hasUnsavedChanges, wsAuto.flush, wsAuto.hasUnsavedChanges])

  return { layered, draft: drafts[layer], setDraft, saving: savingLayers.user || savingLayers.workspace, autosaveStatus: activeAuto.status, autosaveError: activeAuto.error, error, setError, reload, saveNow }
}
