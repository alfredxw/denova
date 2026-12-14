import type { AgentAskAnswer, AgentAskResolution } from './api'

export type AgentAskResolveAction = { status: 'answered'; answers: AgentAskAnswer[] } | { status: 'cancelled'; reason?: 'task_aborted' }

/** Refresh terminal answers from history while keeping unresolved verifications on their card. */
export async function resolveAgentAskAndRefresh(
  action: AgentAskResolveAction,
  transport: { answer: (answers: AgentAskAnswer[]) => Promise<AgentAskResolution>; cancel: (reason?: 'task_aborted') => Promise<AgentAskResolution> },
  refreshHistory: () => void | Promise<void>,
): Promise<AgentAskResolution> {
  const resolution = action.status === 'answered' ? await transport.answer(action.answers) : await transport.cancel(action.reason)
  if (resolution.status !== 'pending') {
    void Promise.resolve().then(refreshHistory).catch((error) => console.error('[agent-ask] failed to refresh canonical history', error))
  }
  return resolution
}
