import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { APIError, jsonHeaders, requestJSON } from '@/lib/api-client'
import { projectAPIPath } from '@/lib/api-client/project-scope'
import { queryClient } from '@/lib/query-client'
import { GLOBAL_SETTINGS_TARGET, settingsQueryKeys, subscribeSettingsTarget } from '@/features/settings/query'
import type { ConversationConfigBinding, ConversationConfigChanges, ConversationConfigController, ConversationConfigSnapshot } from './types'

const UPDATED_EVENT = 'nova:conversation-config-updated'
const BINDING_FIELDS = ['project_id', 'session_id', 'story_id', 'branch_id', 'origin', 'resource_id', 'run_id'] as const
let nextSourceId = 1

type UpdatedDetail = { bindingKey: string; source: string; snapshot: ConversationConfigSnapshot }

function transport(binding: ConversationConfigBinding) {
  const projectId = binding.project_id?.trim() || ''
  if (!projectId) return { path: '/api/conversation-config', body: binding }
  const { project_id: _ignored, ...body } = binding
  return { path: projectAPIPath(projectId, 'conversation-config'), body }
}

const fetchConfig = (b: ConversationConfigBinding) => {
  const { path, body } = transport(b)
  const query = new URLSearchParams(Object.entries(body).filter(([, v]) => Boolean(v)) as [string, string][])
  return requestJSON<ConversationConfigSnapshot>(`${path}?${query}`)
}

const inflightConfigLoads = new Map<string, Promise<ConversationConfigSnapshot>>()

const fetchCoalescedConfig = (bindingKey: string, b: ConversationConfigBinding, forceFresh = false) => {
  if (!forceFresh) {
    const existing = inflightConfigLoads.get(bindingKey)
    if (existing) return existing
  }
  const promise = fetchConfig(b).finally(() => {
    if (inflightConfigLoads.get(bindingKey) === promise) inflightConfigLoads.delete(bindingKey)
  })
  inflightConfigLoads.set(bindingKey, promise)
  return promise
}

const patchConfig = (b: ConversationConfigBinding, changes: ConversationConfigChanges, base_revision: number) => {
  const { path, body } = transport(b)
  return requestJSON<ConversationConfigSnapshot>(path, { method: 'PATCH', headers: jsonHeaders, body: JSON.stringify({ binding: body, base_revision, changes }) })
}

export function conversationConfigBindingKey(binding: ConversationConfigBinding) {
  // Writing and AgentChat share one product Session journal.
  const mode = binding.mode === 'writing' || binding.mode === 'agent_chat' ? 'project_conversation' : binding.mode
  return [mode, ...BINDING_FIELDS.map((f) => binding[f] ?? '')].join('\u001f')
}

const errText = (r: unknown) => (r instanceof Error ? r.message : String(r || 'Unknown error'))

/** Owns one conversation's compare-and-swap configuration snapshot. */
export function useConversationConfig(binding?: ConversationConfigBinding): ConversationConfigController {
  const normalized = binding ? Object.assign({ mode: binding.mode }, ...BINDING_FIELDS.map((f) => (binding[f]?.trim() ? { [f]: binding[f]!.trim() } : {}))) as ConversationConfigBinding : undefined
  const bindingKey = normalized ? conversationConfigBindingKey(normalized) : ''
  const idKey = normalized ? `${normalized.mode}\u001f${bindingKey}` : ''
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const normalizedBinding = useMemo(() => normalized, [idKey])

  const [source] = useState(() => `conversation-config-${nextSourceId++}`)
  const [bound, setBound] = useState<{ key: string; snapshot: ConversationConfigSnapshot | null; error: string | null }>({ key: '', snapshot: null, error: null })
  const [loading, setLoading] = useState(Boolean(normalizedBinding))
  const [saving, setSaving] = useState(false)
  const refs = useRef({ gen: 0, saving: false })

  // Scope state synchronously so a previous conversation never stays actionable while the next loads.
  const snapshot = bound.key === bindingKey ? bound.snapshot : null
  const error = bound.key === bindingKey ? bound.error : null

  const reload = useCallback(async (forceFresh = false) => {
    const gen = ++refs.current.gen
    if (!normalizedBinding) { setBound({ key: '', snapshot: null, error: null }); setLoading(false); return null }
    setLoading(true)
    try {
      const next = await fetchCoalescedConfig(bindingKey, normalizedBinding, forceFresh)
      if (gen !== refs.current.gen) return null
      setBound({ key: bindingKey, snapshot: next, error: null })
      return next
    } catch (reason) {
      if (gen !== refs.current.gen) return null
      console.warn('[conversation-config] load failed', { binding: normalizedBinding, reason })
      setBound({ key: bindingKey, snapshot: null, error: errText(reason) })
      return null
    } finally { if (gen === refs.current.gen) setLoading(false) }
  }, [bindingKey, normalizedBinding])

  useEffect(() => { refs.current.saving = false; setSaving(false); void reload(false); return () => { refs.current.gen += 1 } }, [reload])

  useEffect(() => {
    if (!bindingKey) return
    const sync = (e: Event) => {
      const d = (e as CustomEvent<UpdatedDetail>).detail
      if (d && d.source !== source && d.bindingKey === bindingKey) {
        setBound({ key: bindingKey, snapshot: d.snapshot, error: null })
      }
    }
    window.addEventListener(UPDATED_EVENT, sync)
    return () => window.removeEventListener(UPDATED_EVENT, sync)
  }, [bindingKey, source])

  useEffect(() => {
    if ((snapshot !== null && snapshot.revision !== 0) || (snapshot === null && !error)) return
    return subscribeSettingsTarget(GLOBAL_SETTINGS_TARGET, () => { void reload(true) })
  }, [error, reload, snapshot?.revision])

  const patch = useCallback(async (changes: ConversationConfigChanges) => {
    if (!normalizedBinding || refs.current.saving || !Object.values(changes).some((v) => v !== undefined)) return false
    const base = snapshot ?? await reload(true)
    if (!base || refs.current.saving) return false
    refs.current.saving = true; setSaving(true)
    setBound((cur) => (cur.key === bindingKey ? { ...cur, error: null } : cur))
    try {
      let next: ConversationConfigSnapshot
      try { next = await patchConfig(normalizedBinding, changes, base.revision) }
      catch (reason) {
        if (changes.runtime || !(reason instanceof APIError) || reason.status !== 409) throw reason
        next = await patchConfig(normalizedBinding, changes, (await fetchConfig(normalizedBinding)).revision)
      }
      setBound({ key: bindingKey, snapshot: next, error: null })
      window.dispatchEvent(new CustomEvent<UpdatedDetail>(UPDATED_EVENT, { detail: { bindingKey, source, snapshot: next } }))
      return true
    } catch (reason) {
      const message = errText(reason)
      console.warn('[conversation-config] save failed', { binding: normalizedBinding, changes, reason })
      let latest = snapshot
      try { latest = await fetchConfig(normalizedBinding) } catch (reloadError) { console.warn('[conversation-config] reload after save failure failed', { binding: normalizedBinding, reloadError }) }
      setBound({ key: bindingKey, snapshot: latest, error: message })
      return false
    } finally {
      refs.current.saving = false; setSaving(false)
      if (changes.runtime !== undefined || ((changes.profile_id !== undefined || changes.thinking_level !== undefined) && (base.agent_kind === 'ide' || base.agent_kind === 'interactive_story'))) {
        void queryClient.invalidateQueries({ queryKey: settingsQueryKeys.all, refetchType: 'all' }).catch((reason) => console.warn('[conversation-config] refresh remembered selection settings failed', { reason }))
      }
    }
  }, [bindingKey, normalizedBinding, reload, snapshot, source])

  const reloadFresh = useCallback(() => reload(true), [reload])
  return { binding: normalizedBinding, snapshot, initialized: snapshot !== null, loading: Boolean(normalizedBinding) && (loading || (snapshot === null && error === null)), saving, error, patch, reload: reloadFresh }
}
