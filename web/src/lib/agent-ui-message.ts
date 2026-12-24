import type { AgentMessageMetadata, AgentTimelineItem, AgentTimelineItemKind, AgentTimelineItemStatus } from './agent-ui'

export type AgentDataPartKind =
  | 'agent-activity' | 'agent-ask' | 'agent-clear' | 'agent-context-compaction' | 'agent-error'
  | 'agent-execution-summary' | 'agent-interactive-image' | 'agent-proposed-plan' | 'agent-todo'
  | 'agent-rule-roll' | 'agent-subagent-status' | 'agent-system' | 'agent-token-usage'
  | 'agent-tool-result' | 'agent-workspace-change'

const DATA_KIND_MAP: Record<AgentDataPartKind, AgentTimelineItemKind> = {
  'agent-activity': 'activity', 'agent-ask': 'ask', 'agent-clear': 'clear',
  'agent-context-compaction': 'context_compaction', 'agent-error': 'error',
  'agent-execution-summary': 'execution_summary', 'agent-interactive-image': 'interactive_image',
  'agent-proposed-plan': 'proposed_plan', 'agent-todo': 'todo', 'agent-rule-roll': 'rule_roll',
  'agent-subagent-status': 'subagent_status', 'agent-system': 'system', 'agent-token-usage': 'token_usage',
  'agent-tool-result': 'tool_result', 'agent-workspace-change': 'activity',
}

const localID = (prefix: string) => `${prefix}-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`

export function createAgentTextMessage({ id, role, text, state = 'done', metadata }: { id?: string; role: 'user' | 'system' | 'assistant'; text: string; state?: 'streaming' | 'done'; metadata?: AgentMessageMetadata }): AgentTimelineItem {
  return { id: id || localID(role), kind: role, text, streaming: state === 'streaming', ...(metadata ? { metadata } : {}) }
}

export function createAgentReasoningMessage({ id, text, state = 'done', metadata }: { id?: string; text: string; state?: 'streaming' | 'done'; metadata?: AgentMessageMetadata }): AgentTimelineItem {
  return { id: id || localID('reasoning'), kind: 'reasoning', text, streaming: state === 'streaming', ...(metadata ? { metadata } : {}) }
}

export function createAgentToolMessage({ id, name, state, input, output, errorText, status, metadata }: {
  id?: string; name: string; state: 'input-streaming' | 'input-available' | 'output-available' | 'output-error'
  input?: unknown; output?: unknown; errorText?: string; status?: AgentTimelineItemStatus; metadata?: AgentMessageMetadata
}): AgentTimelineItem {
  const messageID = id || localID('tool')
  return {
    id: messageID, kind: 'tool', tool_call_id: messageID, tool_name: name || 'unknown_tool',
    status: status || (state === 'output-error' ? 'error' : state === 'output-available' ? 'success' : 'running'),
    streaming: state === 'input-streaming',
    input_text: typeof input === 'string' ? input : undefined,
    input: state === 'input-streaming' || typeof input !== 'string' ? input : parseAgentToolInput(input),
    ...(output !== undefined && state !== 'output-error' ? { output } : {}),
    ...(errorText !== undefined || state === 'output-error' ? { error_text: errorText || String(output || '') } : {}),
    ...(metadata ? { metadata } : {}),
  }
}

export function createAgentDataMessage({ id, partId, type, data, metadata }: { id?: string; partId?: string; type: AgentDataPartKind; data: Record<string, unknown>; metadata?: AgentMessageMetadata }): AgentTimelineItem {
  const kind = DATA_KIND_MAP[type]
  const rawDataID = typeof data.id === 'string' && data.id.trim() ? data.id.trim() : ''
  const rawStatus = typeof data.status === 'string' ? data.status.toLowerCase().trim() : ''
  const status: AgentTimelineItemStatus | undefined =
    rawStatus === 'running' || rawStatus === 'pending' || rawStatus === 'started' ? 'running'
    : rawStatus === 'success' || rawStatus === 'completed' || rawStatus === 'answered' ? 'success'
    : rawStatus === 'error' || rawStatus === 'failed' ? 'error'
    : rawStatus === 'cancelled' || rawStatus === 'canceled' ? 'cancelled'
    : kind === 'todo' ? 'success' : undefined
  const text = typeof data.content === 'string' ? data.content : typeof data.message === 'string' ? data.message : undefined
  return {
    id: id || partId || rawDataID || localID(type), kind,
    ...(status ? { status } : {}),
    ...(rawStatus === 'pending' || status === 'running' ? { streaming: true } : {}),
    ...(text ? { text } : {}),
    data, ...(metadata ? { metadata } : {}),
  }
}

export function agentMessageText(item: AgentTimelineItem) {
  return item.kind === 'user' || item.kind === 'assistant' || item.kind === 'system' ? (item.text || '') : ''
}

export function agentMessageDisplayText(item: AgentTimelineItem) {
  return item.metadata?.streaming_target_content ?? item.text ?? ''
}

export function agentMessageHasDataPart(item: AgentTimelineItem, type: AgentDataPartKind) {
  return item.kind === DATA_KIND_MAP[type]
}

export function parseAgentToolInput(value: string) {
  if (!value) return undefined
  try { return JSON.parse(value) } catch { return value }
}
