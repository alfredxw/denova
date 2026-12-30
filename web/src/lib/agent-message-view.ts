import { replaceEqualDeep } from '@tanstack/react-query'
import i18n from '@/i18n'
import { localizeAgentRuntimeError } from './agent-runtime-error'
import type { AgentMessageMetadata, AgentTimelineItem, AgentUIMessage } from './agent-ui'
import type {
  AgentAskInteraction, ChapterIllustration, ChatMessage, ChatPlanAction, InteractiveImage,
  InteractiveImageError, InteractiveImageStatus, PublicRuleRoll, SubAgentStatus, TokenUsageCall,
} from './api-client/types'

export type AgentMessageViewKind =
  | 'user' | 'assistant' | 'reasoning' | 'tool' | 'tool-result' | 'ask' | 'rule-roll'
  | 'context-compaction' | 'token-usage' | 'execution-summary' | 'proposed-plan'
  | 'todo' | 'system' | 'error' | 'activity' | 'subagent-status' | 'interactive-image' | 'clear'

export interface AgentPartRef { messageId: string; partId: string; partIndex: number; type: string }
export interface AgentMessageView {
  key: string; kind: AgentMessageViewKind; messageId: string; partId: string; partIndex: number
  ref: AgentPartRef; item: AgentTimelineItem; metadata: AgentMessageMetadata; data: Record<string, unknown>
  content: string; status?: 'running' | 'success' | 'error' | 'cancelled'; streaming: boolean
  toolName?: string; input?: unknown; output?: unknown; errorText?: string; approval?: AgentAskInteraction
}
export interface AgentTokenUsageRecord {
  id?: string; role?: 'token_usage'; run_id?: string; agent_kind?: string; created_at?: string
  prompt_tokens?: number; cached_prompt_tokens?: number; cache_write_prompt_tokens?: number; uncached_prompt_tokens?: number
  cache_hit_rate?: number; completion_tokens?: number; reasoning_tokens?: number; total_tokens?: number
  model_calls?: number; generated_bytes?: number; usage_calls?: TokenUsageCall[]
}
export interface AgentExecutionTiming { runID: string; startedAtMS?: number; finishedAtMS?: number; durationMS?: number; status?: string }
export interface AgentSubAgentTimelineGroup { key: string; startIndex: number; viewIndexes: number[]; views: AgentMessageView[] }

const itemViewCache = new WeakMap<AgentTimelineItem, AgentMessageView | null>()
const renderMessagesCache = new WeakMap<AgentMessageView, ChatMessage | null>()
const tokenUsageCache = new WeakMap<AgentTimelineItem, AgentTokenUsageRecord>()
const SUBAGENT_STATUSES = new Set(['running', 'waiting_input', 'aborting', 'completed', 'failed', 'incomplete', 'blocked', 'aborted'])
const ASK_STATUSES = new Set(['pending', 'answered', 'cancelled'])

const objectData = (v: unknown): Record<string, unknown> => (v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : {})
const readString = (v: unknown) => (typeof v === 'string' ? v : '')
const readNumber = (v: unknown) => { const n = typeof v === 'number' ? v : Number(v); return Number.isFinite(n) ? n : undefined }
const readTimestamp = (v: unknown) => { if (typeof v !== 'string' || !v.trim()) return undefined; const ts = Date.parse(v); return Number.isFinite(ts) ? ts : undefined }
const normalizeStatus = (v: unknown): AgentMessageView['status'] => {
  const s = readString(v)
  return s === 'running' || s === 'error' || s === 'success' || s === 'cancelled' ? s : undefined
}
const parseRecord = (v: unknown): Record<string, unknown> | null => {
  if (v && typeof v === 'object' && !Array.isArray(v)) return v as Record<string, unknown>
  if (typeof v !== 'string' || !v.trim()) return null
  try { const p = JSON.parse(v); return p && typeof p === 'object' && !Array.isArray(p) ? (p as Record<string, unknown>) : null } catch { return null }
}
const stringifyValue = (value: unknown, pretty: boolean) => {
  if (value === undefined) return ''
  if (typeof value === 'string') return value
  try { return JSON.stringify(value, null, pretty ? 2 : undefined) } catch { return String(value) }
}
const readImageRecord = <T,>(value: unknown, parseJSON = true): T | undefined => {
  const data = parseJSON ? parseRecord(value) : objectData(value)
  return data && readString(data.schema) && readString(data.image_path) ? (data as unknown as T) : undefined
}
const readAskInteraction = (data: Record<string, unknown>): AgentAskInteraction | undefined => {
  const questions = data.questions ?? (data.kind === 'tool_approval' ? [] : undefined)
  if (!readString(data.id) || !readString(data.tool_call_id) || !readString(data.agent_kind) || !ASK_STATUSES.has(readString(data.status)) || !Array.isArray(questions)) return undefined
  return { ...data, questions } as unknown as AgentAskInteraction
}
export const readSubAgentStatus = (value: unknown): SubAgentStatus | undefined => {
  const s = readString(value)
  return SUBAGENT_STATUSES.has(s) ? (s as SubAgentStatus) : undefined
}

export function buildAgentMessageViews(messages: AgentUIMessage[]): AgentMessageView[] {
  const views: AgentMessageView[] = []
  for (const item of messages) {
    let view = itemViewCache.get(item)
    if (!itemViewCache.has(item)) { view = buildAgentMessageView(item); itemViewCache.set(item, view) }
    if (view) views.push(view)
  }
  return projectToolApprovals(projectCurrentTodoPlans(projectInteractiveMediaResults(views)))
}

function projectInteractiveMediaResults(views: AgentMessageView[]): AgentMessageView[] {
  const keyOf = (v: AgentMessageView) => `${v.metadata.run_id?.trim() ? `run:${v.metadata.run_id.trim()}` : `message:${v.messageId}`}:part:${v.partId}`
  const durable = new Set(views.filter((v) => v.kind === 'interactive-image').map(keyOf))
  return durable.size ? views.filter((v) => !(v.kind === 'tool' && v.metadata.tool_presentation?.result === 'interactive_media' && durable.has(keyOf(v)))) : views
}

function projectToolApprovals(views: AgentMessageView[]): AgentMessageView[] {
  const toolIndexes = new Map<string, number>(), approvals = new Map<number, AgentAskInteraction>(), matched = new Set<number>()
  views.forEach((v, i) => { if (v.kind === 'tool' && v.partId) toolIndexes.set(v.partId, i) })
  views.forEach((v, i) => {
    if (v.kind !== 'ask') return
    const interaction = readAskInteraction(v.data)
    const toolIndex = interaction?.kind === 'tool_approval' ? toolIndexes.get(interaction.tool_call_id) : undefined
    if (toolIndex !== undefined && interaction) { approvals.set(toolIndex, interaction); matched.add(i) }
  })
  return approvals.size ? views.map((v, i) => (approvals.has(i) ? { ...v, approval: approvals.get(i) } : v)).filter((_, i) => !matched.has(i)) : views
}

function projectCurrentTodoPlans(views: AgentMessageView[]): AgentMessageView[] {
  const selected = new Map<string, number | null>(), projected = new Set<number>()
  views.forEach((v, i) => {
    if (v.kind !== 'todo' && (v.kind !== 'tool' || v.metadata.tool_presentation?.call !== 'todo' || v.status === 'error')) return
    projected.add(i)
    const scope = `${v.metadata.run_id || 'unscoped'}\u001f${agentSubAgentSessionKey(v)}`
    const out = v.kind === 'todo' ? v.data : parseRecord(v.output)
    const empty = Boolean(out && out.schema === 'agent.todo.v1' && Array.isArray(out.items) && out.items.length === 0)
    selected.set(scope, v.status === 'success' && empty ? null : i)
  })
  if (!projected.size) return views
  const visible = new Set([...selected.values()].filter((i): i is number => i !== null))
  return views.filter((_, i) => !projected.has(i) || visible.has(i))
}

export function selectAgentTokenUsageRecords(messages: AgentUIMessage[]): AgentTokenUsageRecord[] {
  const records: AgentTokenUsageRecord[] = []
  for (const item of messages) {
    if (item.kind !== 'token_usage') continue
    let record = tokenUsageCache.get(item)
    if (!record) {
      const data = objectData(item.data)
      const metadata = item.metadata || {}
      record = {
        ...(data as AgentTokenUsageRecord),
        id: item.tool_call_id || readString(data.id) || item.id,
        role: 'token_usage' as const,
        run_id: readString(data.run_id) || metadata.run_id,
        agent_kind: readString(data.agent_kind) || metadata.agent_kind,
        created_at: readString(data.created_at) || metadata.created_at,
      }
      tokenUsageCache.set(item, record)
    }
    records.push(record)
  }
  return records
}

export function shareAgentExecutionTimings(
  previous: Map<string, AgentExecutionTiming>,
  next: Map<string, AgentExecutionTiming>,
): Map<string, AgentExecutionTiming> {
  let changed = previous.size !== next.size
  for (const [runID, timing] of next) {
    const prev = previous.get(runID)
    if (prev && prev.startedAtMS === timing.startedAtMS && prev.finishedAtMS === timing.finishedAtMS && prev.durationMS === timing.durationMS && prev.status === timing.status) {
      next.set(runID, prev)
    } else {
      changed = true
    }
  }
  return changed ? next : previous
}

export function selectAgentExecutionTimings(views: AgentMessageView[]): Map<string, AgentExecutionTiming> {
  const timings = new Map<string, AgentExecutionTiming>()
  for (const v of views) {
    if (v.kind !== 'execution-summary') continue
    const runID = readString(v.data.run_id) || v.metadata.run_id || readString(v.data.operation_id)
    if (!runID) continue
    const cur = timings.get(runID) || { runID }, startedAtMS = readTimestamp(v.data.run_started_at), durationMS = readNumber(v.data.duration_ms)
    timings.set(runID, {
      ...cur, startedAtMS: startedAtMS !== undefined ? Math.min(cur.startedAtMS ?? startedAtMS, startedAtMS) : cur.startedAtMS,
      finishedAtMS: readTimestamp(v.data.run_finished_at) ?? cur.finishedAtMS,
      durationMS: durationMS !== undefined && durationMS >= 0 ? durationMS : cur.durationMS,
      status: readString(v.data.run_status) || readString(v.data.status) || cur.status,
    })
  }
  return timings
}

export const countCompletedAgentTurnSignals = (messages: AgentUIMessage[]) =>
  buildAgentMessageViews(messages).filter((v) => (v.kind === 'assistant' || v.kind === 'tool-result' || v.kind === 'tool') && (Boolean(agentViewContent(v).trim()) || v.status === 'success')).length
export const hasCompletedAgentTurn = (messages: AgentUIMessage[], isStreaming: boolean) => !isStreaming && countCompletedAgentTurnSignals(messages) > 0
export const agentViewContent = (view: AgentMessageView) => view.content || readString(view.data.content) || readString(view.data.message) || readString(view.data.error)
export const agentViewLayoutContent = (view: AgentMessageView) => (view.streaming && view.metadata.streaming_target_content !== undefined ? view.metadata.streaming_target_content : agentViewContent(view))
export const agentViewNavigationAnchor = (view: AgentMessageView) => view.metadata.navigation_turn_id || view.metadata.turn_id || ''
export const isAgentRunMetadataView = (view: AgentMessageView) => view.kind === 'token-usage' || view.kind === 'execution-summary'
export const isAgentTerminalExecutionSummaryView = (view: AgentMessageView) => view.kind === 'execution-summary' && readTimestamp(view.data.run_finished_at) !== undefined && readNumber(view.data.duration_ms) !== undefined
export const agentViewAskInteraction = (view: AgentMessageView) => view.approval || (view.kind === 'ask' ? readAskInteraction(view.data) : undefined)
export const agentViewAskID = (view: AgentMessageView) => agentViewAskInteraction(view)?.id?.trim() || ''
export const isAgentSubAgentTimelineView = (view: AgentMessageView) => view.metadata.subagent === true && Boolean(agentSubAgentSessionKey(view))
export const isPlanProtocolToolName = (name: string) => name === 'proposed_plan'

export function isAgentTraceView(view: AgentMessageView) {
  const p = view.metadata.tool_presentation
  if (view.kind === 'interactive-image' || p?.call === 'image' || p?.result === 'image' || p?.call === 'interactive_media' || p?.result === 'interactive_media') return false
  return view.kind === 'reasoning' || view.kind === 'tool' || view.kind === 'tool-result' || (view.kind === 'ask' && agentViewAskInteraction(view)?.kind === 'tool_approval')
}

export function agentSubAgentSessionKey(view: AgentMessageView) {
  const m = view.metadata
  if (m.subagent_session_id) return m.subagent_session_id
  if (m.run_id && (m.agent_name || m.subagent_type)) return `${m.run_id}:${m.agent_name || m.subagent_type}`
  return m.run_path?.length ? m.run_path.join('/') : ''
}

export function buildAgentSubAgentTimelineGroups(views: AgentMessageView[]): AgentSubAgentTimelineGroup[] {
  const byKey = new Map<string, AgentSubAgentTimelineGroup>(), groups: AgentSubAgentTimelineGroup[] = []
  views.forEach((view, index) => {
    if (isAgentSubAgentTimelineView(view)) {
      const key = agentSubAgentSessionKey(view)
      let group = byKey.get(key)
      if (!group) { group = { key, startIndex: index, viewIndexes: [], views: [] }; byKey.set(key, group); groups.push(group) }
      group.viewIndexes.push(index)
      const prev = group.views.at(-1)
      if (prev && !prev.streaming && !view.streaming && (view.kind === 'assistant' || view.kind === 'reasoning') && prev.kind === view.kind) {
        group.views[group.views.length - 1] = { ...prev, content: agentViewContent(prev) + agentViewContent(view) }
      } else group.views.push(view)
      return
    }
    for (const group of groups) if (isAgentSubAgentTimelineBridgeView(view, group.views)) { group.viewIndexes.push(index); group.views.push(view); break }
  })
  return groups
}

export function isAgentSubAgentTimelineBridgeView(candidate: AgentMessageView, groupedViews: AgentMessageView[]) {
  if (candidate.kind !== 'ask' || candidate.streaming) return false
  const toolCallID = readString(candidate.data.tool_call_id)
  return Boolean(toolCallID && groupedViews.some((v) => isAgentSubAgentTimelineView(v) && v.kind === 'tool' && v.partId === toolCallID))
}

export function shareAgentMessageViews(previous: AgentMessageView[], next: AgentMessageView[]) {
  if (!previous.length) return next
  const byKey = new Map(previous.map((v) => [agentViewStableKey(v), v]))
  let changed = previous.length !== next.length
  const shared = next.map((v, index) => {
    const prev = byKey.get(agentViewStableKey(v))
    const resolved = prev === v ? prev : replaceEqualDeep(prev, v)
    if (resolved !== previous[index]) changed = true
    return resolved
  })
  return changed ? shared : previous
}

export function agentViewStableKey(view: AgentMessageView) {
  if (view.kind === 'context-compaction') {
    // Automatic compaction can persist a failed attempt and a later success
    // with the same backend record ID. Include the timestamp so both history
    // rows remain distinct instead of colliding as duplicate React keys.
    return `${view.kind}:${view.messageId}:${view.partId}:${view.status}:${view.metadata.created_at || ''}`
  }
  const runID = view.metadata.run_id?.trim(), segmentID = view.metadata.display_segment_id?.trim()
  const isTool = view.kind === 'tool' || view.kind === 'tool-result'
  if (runID && segmentID) return isTool && view.partId ? `${view.kind}:run:${runID}:segment:${segmentID}:part:${view.partId}` : `${view.kind}:run:${runID}:segment:${segmentID}`
  if (runID && isTool && view.partId) return `${view.kind}:run:${runID}:scope:${agentSubAgentSessionKey(view) || 'root'}:part:${view.partId}`
  return `${view.kind}:${view.messageId}:${view.partId}`
}

export function agentViewToRenderMessage(view: AgentMessageView, options: { forceDone?: boolean } = {}): ChatMessage | null {
  if (options.forceDone) return buildRenderMessage(view, options)
  if (renderMessagesCache.has(view)) return renderMessagesCache.get(view) ?? null
  const message = buildRenderMessage(view, options)
  renderMessagesCache.set(view, message); return message
}

function buildRenderMessage(view: AgentMessageView, options: { forceDone?: boolean }): ChatMessage | null {
  const { data, metadata: m, status } = view
  const meta: Partial<ChatMessage> = {
    created_at: m.created_at, run_id: m.run_id, agent_kind: m.agent_kind, agent_name: m.agent_name, root_agent_name: m.root_agent_name,
    run_path: m.run_path, subagent: m.subagent, subagent_session_id: m.subagent_session_id, subagent_type: m.subagent_type,
    parent_call_id: m.parent_call_id, streaming_target_content: m.streaming_target_content, turn_id: m.turn_id,
    navigation_turn_id: m.navigation_turn_id, canonical_message_id: m.canonical_message_id, turn_versions: m.turn_versions,
    turn_version_index: m.turn_version_index, user_references: m.user_references, attachments: m.attachments, tool_presentation: m.tool_presentation,
  }
  const streaming = options.forceDone ? false : view.streaming, id = view.partId || view.messageId

  switch (view.kind) {
    case 'user': case 'assistant': case 'system': case 'error': return { id, role: view.kind, content: view.content, streaming, ...meta }
    case 'activity': return { id, role: 'system', content: view.content, streaming, ...meta }
    case 'reasoning': return { id, role: 'thinking', content: view.content, streaming, ...meta }
    case 'tool': {
      const recordedInput = view.item.input_text
      const args = typeof recordedInput === 'string' ? recordedInput : stringifyValue(view.input, false)
      return {
        id, role: 'tool_call', content: args ? `${view.toolName || ''}\n${args}` : view.toolName || '', name: view.toolName,
        args, args_preview: typeof recordedInput !== 'string', result_truncated: view.item.display_truncated === true, status,
        result: status === 'error' ? view.errorText : stringifyValue(view.output, true), ask: view.approval,
        illustration: readImageRecord<ChapterIllustration>(view.item.illustration) || readImageRecord<ChapterIllustration>(view.output), streaming, ...meta,
      }
    }
    case 'ask': return { id, role: 'ask', content: view.content, status, streaming, ask: readAskInteraction(data), ...meta }
    case 'tool-result': {
      const result = readString(data.result) || view.content
      return { id, role: 'tool_result', content: view.content, name: view.toolName || readString(data.name), result, illustration: readImageRecord<ChapterIllustration>(view.item.illustration ?? data.illustration) || readImageRecord<ChapterIllustration>(result), status, streaming, ...meta }
    }
    case 'rule-roll': {
      const raw = Object.keys(objectData(data.rule_roll)).length ? objectData(data.rule_roll) : data
      return { id, role: 'rule_roll', content: view.content, rule_roll: Object.keys(raw).length ? (raw as unknown as PublicRuleRoll) : undefined, streaming, ...meta }
    }
    case 'context-compaction': return { ...(data as Partial<ChatMessage>), runtime_managed: data.runtime_managed === true, id, role: 'context_compaction', content: view.content, status, streaming, ...meta }
    case 'token-usage': return { id, role: 'token_usage', content: view.content, ...(data as Partial<ChatMessage>), ...meta }
    case 'execution-summary': return null
    case 'proposed-plan': {
      const a = readString(data.plan_action)
      const plan_action: ChatPlanAction | undefined = a === 'approved' || a === 'continue' || a === 'exited' ? a : undefined
      return { id, role: 'proposed_plan', content: view.content, status, streaming, thinking_preview: readString(data.thinking_preview), plan_action, ...meta }
    }
    case 'todo': return { id, role: 'todo_updated', content: JSON.stringify(data), ...meta }
    case 'subagent-status': return { id, role: 'system', content: '', subagent_status: readSubAgentStatus(data.status), streaming: false, ...meta }
    case 'interactive-image': {
      const errObj = objectData(data.interactive_image_error), imgStatus = readString(data.interactive_image_status) || readString(data.status)
      const images = Array.isArray(data.interactive_images) ? data.interactive_images.map((x) => readImageRecord<InteractiveImage>(x, false)).filter((x): x is InteractiveImage => Boolean(x)) : []
      return {
        id, role: 'tool_result', content: view.content, name: view.toolName || readString(data.name), result: readString(data.result) || view.content,
        interactive_image: readImageRecord<InteractiveImage>(data.interactive_image, false), interactive_images: images.length ? images : undefined,
        interactive_image_error: readString(errObj.schema) ? (errObj as unknown as InteractiveImageError) : undefined,
        interactive_image_status: imgStatus === 'running' || imgStatus === 'success' || imgStatus === 'error' ? (imgStatus as InteractiveImageStatus) : undefined,
        status, streaming, ...meta,
      }
    }
    case 'clear': return { id, type: 'clear', role: 'system', content: '', created_at: readString(data.created_at) || meta.created_at }
    default: return null
  }
}

function buildAgentMessageView(item: AgentTimelineItem): AgentMessageView | null {
  const metadata: AgentMessageMetadata = item.metadata || {}
  if (item.kind === 'user' && metadata.display_hidden) return null
  const data = objectData(item.data), partId = item.tool_call_id || readString(data.id) || item.id
  const base = { key: `${item.id}:${partId}`, messageId: item.id, partId, partIndex: 0, ref: { messageId: item.id, partId, partIndex: 0, type: item.kind }, item, metadata, data }
  const textContent = item.text || readString(data.content) || readString(data.message), st = item.status || normalizeStatus(data.status)

  switch (item.kind) {
    case 'user': return !item.text && !metadata.attachments?.length ? null : { ...base, kind: 'user', content: item.text || '', streaming: false }
    case 'system': return textContent ? { ...base, kind: 'system', content: textContent, streaming: false } : null
    case 'assistant': case 'reasoning': return !item.text && item.streaming !== true ? null : { ...base, kind: item.kind, content: item.text || '', streaming: item.streaming === true }
    case 'tool': {
      const toolName = (item.tool_name || '').trim() ? item.tool_name! : 'unknown_tool', status = item.status || 'running'
      return metadata.tool_presentation?.call === 'interaction' && status !== 'error' ? null : { ...base, kind: 'tool', content: toolName, status, streaming: item.streaming === true, toolName, input: item.input !== undefined ? item.input : item.input_text, output: item.output, errorText: item.error_text || '' }
    }
    case 'tool_result': return { ...base, kind: 'tool-result', content: item.text || readString(data.content) || readString(data.result), status: st, streaming: item.streaming === true, toolName: item.tool_name || readString(data.name), output: item.output ?? data.result ?? data.content }
    case 'ask': return { ...base, kind: 'ask', content: readString(objectData((Array.isArray(data.questions) ? data.questions : [])[0]).question), status: st, streaming: item.streaming === true || readString(data.status) === 'pending' }
    case 'context_compaction': {
      const status = st || (data.status === 'completed' ? 'success' : data.status === 'failed' ? 'error' : 'running')
      return { ...base, kind: 'context-compaction', content: textContent, status, streaming: item.streaming === true || status === 'running' }
    }
    case 'token_usage': return { ...base, kind: 'token-usage', content: item.text || readString(data.content), streaming: false }
    case 'execution_summary': return { ...base, kind: 'execution-summary', content: '', streaming: false }
    case 'proposed_plan': return { ...base, kind: 'proposed-plan', content: textContent, status: st, streaming: item.streaming === true || st === 'running' }
    case 'todo': return { ...base, kind: 'todo', content: '', status: 'success', streaming: false }
    case 'error': return { ...base, kind: 'error', content: localizeAgentRuntimeError(data, textContent || readString(data.error), (k) => i18n.t(k)), streaming: false }
    case 'interactive_image': return { ...base, kind: 'interactive-image', content: textContent, status: st, streaming: item.streaming === true || st === 'running', toolName: item.tool_name || readString(data.name) || 'generate_interactive_image' }
    case 'rule_roll': return { ...base, kind: 'rule-roll', content: item.text || readString(data.content), streaming: false }
    case 'subagent_status': return { ...base, kind: 'subagent-status', content: '', status: st, streaming: false }
    case 'clear': return { ...base, kind: 'clear', content: '', streaming: false }
    case 'activity': {
      const content = item.text || readString(data.content)
      return content ? { ...base, kind: 'activity', content, status: st, streaming: item.streaming === true || st === 'running' } : null
    }
    default: { const unhandled: never = item.kind; void unhandled; return null }
  }
}
