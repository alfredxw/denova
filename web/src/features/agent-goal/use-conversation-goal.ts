import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { ConversationConfigBinding } from '@/features/conversation-config/types'
import { jsonHeaders, requestJSON } from '@/lib/api-client'
import { projectAPIPath } from '@/lib/api-client/project-scope'

export type ConversationGoalStatus = 'active' | 'paused' | 'completed' | 'blocked' | 'cleared'
export type ConversationGoalAction = 'set' | 'pause' | 'resume' | 'clear'
export interface ConversationGoal {
  id: string; objective: string; status: ConversationGoalStatus; revision: number
  report?: string; created_at: string; updated_at: string; active_since?: string; active_duration_millis?: number
}

function goalTransport(binding: ConversationConfigBinding) {
  const projectId = binding.project_id?.trim() || ''
  if (!projectId) throw new Error('Conversation goal requires a Project ID')
  const { project_id: _, ...transportBinding } = binding
  return { path: projectAPIPath(projectId, 'conversation-goal'), transportBinding }
}

export function useConversationGoal(binding: ConversationConfigBinding | undefined, executionActive: boolean) {
  const normalized = useMemo(() => (
    binding && (binding.mode === 'writing' || binding.mode === 'agent_chat' || binding.mode === 'interactive')
      ? { ...binding, project_id: binding.project_id?.trim(), session_id: binding.session_id?.trim(), story_id: binding.story_id?.trim(), branch_id: binding.branch_id?.trim() }
      : undefined
  ), [binding?.mode, binding?.project_id, binding?.session_id, binding?.story_id, binding?.branch_id])
  const key = normalized ? `${normalized.mode}:${normalized.project_id || ''}:${normalized.session_id || ''}:${normalized.story_id || ''}:${normalized.branch_id || ''}` : ''
  const [goal, setGoal] = useState<ConversationGoal | null>(null)
  const [loading, setLoading] = useState(Boolean(normalized))
  const [saving, setSaving] = useState(false)
  const generation = useRef(0), savingRef = useRef(false), wasActive = useRef(executionActive)

  const reload = useCallback(async () => {
    const cur = ++generation.current
    if (!normalized) { setGoal(null); setLoading(false); return null }
    setLoading(true)
    try {
      const { path, transportBinding } = goalTransport(normalized)
      const q = new URLSearchParams()
      for (const [k, v] of Object.entries(transportBinding)) if (v) q.set(k, v)
      const next = (await requestJSON<{ goal: ConversationGoal | null }>(`${path}?${q}`)).goal
      if (generation.current === cur) setGoal(next)
      return next
    } catch (reason) {
      if (generation.current === cur) setGoal(null)
      console.warn('[conversation-goal] load failed', { binding: normalized, reason })
      return null
    } finally { if (generation.current === cur) setLoading(false) }
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key])

  useEffect(() => { setGoal(null); void reload(); return () => { generation.current += 1 } }, [reload])
  useEffect(() => { const settled = wasActive.current && !executionActive; wasActive.current = executionActive; if (settled) void reload() }, [executionActive, reload])

  const mutate = useCallback(async (action: ConversationGoalAction, objective?: string) => {
    if (!normalized || savingRef.current) return null
    savingRef.current = true; setSaving(true)
    try {
      const { path, transportBinding } = goalTransport(normalized)
      const { goal: next } = await requestJSON<{ goal: ConversationGoal | null }>(path, {
        method: 'POST', headers: jsonHeaders,
        body: JSON.stringify({ binding: transportBinding, action, expected_revision: goal?.revision || 0, ...(objective === undefined ? {} : { objective }) }),
      })
      if (!next) throw new Error('Conversation goal mutation returned no goal')
      setGoal(next.status !== 'cleared' ? next : null)
      return next
    } catch (reason) {
      console.warn('[conversation-goal] mutation failed', { binding: normalized, action, reason })
      await reload()
      return null
    } finally { savingRef.current = false; setSaving(false) }
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [goal?.revision, key, reload])

  return { goal, loading, saving, reload, set: (objective: string) => mutate('set', objective), pause: () => mutate('pause'), resume: () => mutate('resume'), clear: () => mutate('clear') }
}
