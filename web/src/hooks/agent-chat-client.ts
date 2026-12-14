import type { AgentChatTransportOptions } from '@/lib/agent-ui'
import {
  createAgentCommandID,
  type ActiveChatTask,
  type AgentAskAnswer,
  type AgentAskResolution,
  type AgentCommandDelivery,
  type AgentCommandReceipt,
  type AgentQueuedCommandAction,
  type AgentRuntimeRecoveryAction,
  type AgentRuntimeRecoveryReceipt,
  type ContextAnalysis,
  type IDEContext,
  type SessionMessagesPage,
  type SessionSummary,
  type TextSelection,
} from '@/lib/api'
import { jsonHeaders, requestJSON } from '@/lib/api-client/client'
import { projectAPIPath } from '@/lib/api-client/project-scope'
import type { AgentPageContext } from '@/lib/api-client/types'
import { normalizeIDEContext } from './agent-chat-state'

export interface AgentChatClient {
  transportOptions?: AgentChatTransportOptions
  fixedSessionId?: string
  getSessions: () => Promise<SessionSummary[]>
  getMessagesPage: (sessionId?: string, options?: { limit?: number; before?: string }) => Promise<SessionMessagesPage>
  getActiveChatTask: (sessionId: string, signal?: AbortSignal) => Promise<ActiveChatTask>
  recoverChatAgentRuntime: (action: AgentRuntimeRecoveryAction, sessionId: string, signal?: AbortSignal) => Promise<AgentRuntimeRecoveryReceipt>
  submitChatCommand: (type: AgentCommandDelivery | 'abort' | 'suspend', commandId: string, targetOperationId: string, sessionId: string, input?: Record<string, unknown>, reason?: string) => Promise<AgentCommandReceipt>
  submitQueuedChatCommand: (action: AgentQueuedCommandAction, commandId: string, targetOperationId: string, targetCommandId: string, sessionId: string, reason?: string) => Promise<AgentCommandReceipt>
  executeCommand: (command: string) => Promise<string>
  analyzeChatContext: (message: string, references?: string[], loreReferences?: string[], styleScenes?: string[], textSelections?: TextSelection[], planMode?: boolean, writingSkill?: string, ideContext?: IDEContext, imagePresetId?: string, tellerId?: string, pageContext?: AgentPageContext) => Promise<ContextAnalysis>
  createSession: (title?: string, customAgentId?: string) => Promise<SessionSummary>
  switchSession: (id: string) => Promise<SessionSummary>
  renameSession: (id: string, title: string) => Promise<void>
  deleteSession: (id: string) => Promise<SessionSummary>
  answerSessionAsk: (sessionId: string, askId: string, answers: AgentAskAnswer[]) => Promise<AgentAskResolution>
  cancelSessionAsk: (sessionId: string, askId: string, reason?: string) => Promise<AgentAskResolution>
  removeContextCompaction: (() => Promise<boolean>) | null
}

/** Build an immutable project/session API binding for one AgentChat conversation tab. */
export function createProjectAgentChatClient(projectId: string, sessionId: string): AgentChatClient {
  const basePath = projectAPIPath(projectId, 'agent-chat')
  const scope = { session_id: sessionId }
  const fixedSession = (): SessionSummary => ({ id: sessionId, title: '', created_at: '', updated_at: '', active: true, message_count: 0 })
  const unsupportedSessionMutation = async (): Promise<never> => {
    throw new Error('AgentChat 对话由项目侧栏管理 / AgentChat conversations are managed from the project sidebar')
  }
  const post = <T>(path: string, body: Record<string, unknown>, init?: { signal?: AbortSignal; timeoutMs?: number }) =>
    requestJSON<T>(`${basePath}${path}`, { ...init, method: 'POST', headers: jsonHeaders, body: JSON.stringify({ ...scope, ...body }) })

  return {
    transportOptions: { api: `${basePath}/chat`, streamApi: `${basePath}/chat/stream`, scope },
    fixedSessionId: sessionId,
    getSessions: async () => [fixedSession()],
    getMessagesPage: async (_id, options = {}) => {
      const query = new URLSearchParams({ ...scope, limit: String(options.limit || 100), ...(options.before ? { before: options.before } : {}) })
      const data = await requestJSON<{ messages?: SessionMessagesPage['messages']; page?: { next_before?: string; has_more?: boolean; total?: number } }>(
        `${basePath}/session/messages?${query}`,
        { timeoutMs: 15_000 },
      )
      return { messages: data.messages || [], nextBefore: data.page?.next_before || '0', hasMore: data.page?.has_more === true, total: data.page?.total || 0 }
    },
    getActiveChatTask: (_id, signal) => requestJSON(`${basePath}/chat/active?${new URLSearchParams(scope)}`, { signal, timeoutMs: 15_000 }),
    recoverChatAgentRuntime: (action, _id, signal) => post('/chat/recovery', { action }, { signal, timeoutMs: 15_000 }),
    submitChatCommand: (type, command_id, target_operation_id, _id, input, reason) =>
      post('/chat/commands', { type, command_id, target_operation_id, ...(input ? { input } : {}), ...(reason ? { reason } : {}) }),
    submitQueuedChatCommand: (type, command_id, target_operation_id, target_command_id, _id, reason) =>
      post('/chat/commands', { type, command_id, target_operation_id, target_command_id, ...(reason ? { reason } : {}) }),
    executeCommand: async (command) => (await post<{ result?: string }>('/command', { command })).result || '',
    analyzeChatContext: (message, references = [], lore_references = [], style_scenes = [], textSelections = [], planMode, writingSkill, ideContext, imagePresetId, tellerId, page_context) =>
      post('/chat/context-analysis', {
        message, references, lore_references, style_scenes,
        selections: textSelections.map((s) => ({ file_name: s.fileName, start_line: s.startLine, end_line: s.endLine, content: s.content })),
        ide_context: normalizeIDEContext(ideContext),
        plan_mode: planMode || false,
        writing_skill: writingSkill || undefined,
        image_preset_id: imagePresetId || undefined,
        teller_id: tellerId || undefined,
        page_context,
      }),
    createSession: unsupportedSessionMutation,
    switchSession: async (id) => (id === sessionId ? fixedSession() : unsupportedSessionMutation()),
    renameSession: unsupportedSessionMutation,
    deleteSession: unsupportedSessionMutation,
    answerSessionAsk: (_id, askId, answers) => post(`/session/asks/${encodeURIComponent(askId)}/answer`, { answers }),
    cancelSessionAsk: (_id, askId, reason = 'user_cancelled') => post(`/session/asks/${encodeURIComponent(askId)}/cancel`, { reason }),
    removeContextCompaction: async () => {
      const query = new URLSearchParams({ session_id: sessionId, command_id: createAgentCommandID() })
      return (await requestJSON<{ removed?: boolean }>(`${basePath}/chat/context-compaction/active?${query}`, { method: 'DELETE' })).removed === true
    },
  }
}
