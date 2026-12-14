import type { TFunction } from 'i18next'
import type { AgentRuntimeQueuedCommand } from '@/lib/api'
import { withErrorLogID } from '@/lib/api-client'

const ERROR_CODE_KEYS: Record<string, string> = {
  'agent_runtime.capability_unsupported': 'agentRuntime.capabilityUnsupported',
  'agent_runtime.target_operation_mismatch': 'chat.runtime.operationChanged',
  'agent_runtime.queue_conflict': 'chat.runtime.queueConflict',
  'agent_runtime.invalid_phase': 'chat.runtime.operationUnavailable',
  'agent_runtime.busy': 'chat.runtime.busy',
  'agent_runtime.operation_paused': 'chat.runtime.pausedTurn',
  'agent_runtime.invalid_command': 'chat.runtime.invalidCommand',
  'agent_runtime.command_conflict': 'chat.runtime.invalidCommand',
}

export const agentCommandRetryKey = (operationID: string, type: string, payload: unknown) => JSON.stringify([operationID, type, payload])

export function rememberAgentCommandID(commands: Map<string, string>, retryKey: string, create: () => string, maxEntries = 32) {
  const existing = commands.get(retryKey)
  if (existing) return existing
  const commandID = create()
  commands.set(retryKey, commandID)
  while (commands.size > Math.max(1, maxEntries)) {
    const oldest = commands.keys().next().value
    if (oldest === undefined) break
    commands.delete(oldest)
  }
  return commandID
}

export function isKnownAgentCommandOutcome(error: unknown) {
  if (!error || typeof error !== 'object') return false
  const status = Number((error as { status?: unknown }).status)
  return Number.isFinite(status) && status >= 400 && status < 500
}

export const agentCommandErrorCode = (error: unknown) =>
  (error && typeof error === 'object' && typeof (error as { code?: unknown }).code === 'string' ? (error as { code: string }).code : '')

export function agentCommandErrorMessage(error: unknown, t: TFunction) {
  const key = ERROR_CODE_KEYS[agentCommandErrorCode(error)]
  if (key) return withErrorLogID(t(key), error)
  return withErrorLogID(t('chat.activity.requestFailed', { error: error instanceof Error ? error.message : t('chat.runtime.commandFailed') }), error)
}

export const mergeProjectedAgentQueue = (queue: AgentRuntimeQueuedCommand[] | undefined, next: AgentRuntimeQueuedCommand) =>
  [...(queue || []).filter((item) => item.command_id !== next.command_id), next]
