import { useCallback, useEffect, useRef, useState } from 'react'
import { createContext, useContext, useMemo, type ReactNode } from 'react'
import { fetchSettings, patchSettings } from '@/features/settings/api'
import { GLOBAL_SETTINGS_TARGET, subscribeSettingsTarget } from '@/features/settings/query'
import type { LayeredSettings } from '@/features/settings/types'
import { DEFAULT_AGENT_APPROVAL_MODE, normalizeAgentApprovalMode, type AgentApprovalMode } from './modes'

interface AgentApprovalContextValue { mode: AgentApprovalMode; initialized: boolean; saving: boolean; setMode: (mode: AgentApprovalMode) => Promise<boolean> }
const AgentApprovalContext = createContext<AgentApprovalContextValue>({ mode: DEFAULT_AGENT_APPROVAL_MODE, initialized: false, saving: false, setMode: async () => false })
const extractMode = (s: Pick<LayeredSettings, 'user' | 'effective'>) => normalizeAgentApprovalMode(s.user?.agent_approval_mode) || normalizeAgentApprovalMode(s.effective?.agent_approval_mode)

export function AgentApprovalProvider({ children }: { children: ReactNode }) {
  const [state, setState] = useState<{ mode: AgentApprovalMode; initialized: boolean; saving: boolean }>({ mode: DEFAULT_AGENT_APPROVAL_MODE, initialized: false, saving: false })
  const savingRef = useRef(false)

  useEffect(() => {
    let active = true
    setState((s) => ({ ...s, initialized: false }))
    void fetchSettings()
      .then((settings) => { if (active) setState((s) => ({ ...s, mode: extractMode(settings) || DEFAULT_AGENT_APPROVAL_MODE, initialized: true })) })
      .catch((reason) => {
        if (!active) return
        console.error('[features/agent-approval/AgentApprovalProvider.tsx] failed to load the user safety mode; falling back to Ask', reason)
        setState((s) => ({ ...s, mode: 'ask', initialized: true }))
      })
    const unsub = subscribeSettingsTarget(GLOBAL_SETTINGS_TARGET, (settings) => setState((s) => ({ ...s, mode: extractMode(settings) || DEFAULT_AGENT_APPROVAL_MODE, initialized: true })))
    return () => { active = false; unsub() }
  }, [])

  const setMode = useCallback(async (next: AgentApprovalMode) => {
    if (savingRef.current) return false
    savingRef.current = true; setState((s) => ({ ...s, saving: true }))
    try {
      const saved = extractMode(await patchSettings('user', { agent_approval_mode: next }))
      if (!saved) throw new Error('server response did not include the saved user mode')
      setState({ mode: saved, initialized: true, saving: false })
      return true
    } catch (reason) {
      console.error('[agent-approval] failed to save the user safety mode', reason)
      setState((s) => ({ ...s, saving: false }))
      return false
    } finally { savingRef.current = false }
  }, [])

  const value = useMemo<AgentApprovalContextValue>(() => ({ ...state, setMode }), [setMode, state])
  return <AgentApprovalContext.Provider value={value}>{children}</AgentApprovalContext.Provider>
}

export const useAgentApprovalMode = () => useContext(AgentApprovalContext)
