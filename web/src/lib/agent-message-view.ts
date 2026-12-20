import { replaceEqualDeep } from '@tanstack/react-query'
import i18n from '@/i18n'
import { localizeAgentRuntimeError } from './agent-runtime-error'
import type {
  AgentAskInteraction,
  ChapterIllustration,
  ChatMessage,
  ChatPlanAction,
  InteractiveImage,
  InteractiveImageError,
  InteractiveImageStatus,
  PublicRuleRoll,
  TokenUsageCall,
} from './api-client/types'
import type { AgentMessageMetadata, AgentTimelineItem, AgentUIMessage } from './agent-ui'

export type AgentMessageViewKind =
  | 'user'
  | 'assistant'
  | 'reasoning'
  | 'tool'
  | 'tool-result'
  | 'ask'
  | 'rule-roll'
  | 'context-compaction'
  | 'token-usage'
  | 'execution-summary'
  | 'proposed-plan'
  | 'todo'
  | 'system'
  | 'error'
  | 'activity'
  | 'subagent-status'
  | 'interactive-image'
  | 'clear'

export interface AgentPartRef {
  messageId: string
  partId: string
  partIndex: number
  type: string
}

export interface AgentMessageView {
  key: string
  kind: AgentMessageViewKind
  messageId: string
  partId: string
  partIndex: number
  ref: AgentPartRef
  item: AgentTimelineItem
  metadata: AgentMessageMetadata
  data: Record<string, unknown>
  content: string
  status?: 'running' | 'success' | 'error' | 'cancelled'
  streaming: boolean
  toolName?: string
  input?: unknown
  output?: unknown
  errorText?: string
  approval?: AgentAskInteraction
}

export interface AgentTokenUsageRecord {
  id?: string
  role?: 'token_usage'
  run_id?: string
  agent_kind?: string
  created_at?: string
  prompt_tokens?: number
  cached_prompt_tokens?: number
  cache_write_prompt_tokens?: number
  uncached_prompt_tokens?: number
  cache_hit_rate?: number
  completion_tokens?: number
  reasoning_tokens?: number
  total_tokens?: number
  model_calls?: number
  generated_bytes?: number
  usage_calls?: TokenUsageCall[]
}

/** Display-only timing facts for one root Agent run. */
export interface AgentExecutionTiming {
  runID: string
  startedAtMS?: number
  finishedAtMS?: number
  durationMS?: number
  status?: string
}

// Timeline items are immutable. Caching by item identity keeps completed
// history stable while only the active streaming item is rebuilt.
const itemViewCache = new WeakMap<AgentTimelineItem, AgentMessageView | null>()

export function buildAgentMessageViews(messages: AgentUIMessage[]): AgentMessageView[] {
  const views: AgentMessageView[] = []
  for (const item of messages) {
    if (itemViewCache.has(item)) {
      const cached = itemViewCache.get(item)
      if (cached) views.push(cached)
      continue
    }
    const view = buildAgentMessageView(item)
    itemViewCache.set(item, view)
    if (view) views.push(view)
  }
  return projectToolApprovals(projectCurrentTodoPlans(projectInteractiveMediaResults(views)))
}

// Interactive image results can have both a tool call and a richer durable
// interactive_image item. Prefer the interactive_image item when both describe
// the same call; result-only histories still keep the tool renderer.
function projectInteractiveMediaResults(views: AgentMessageView[]): AgentMessageView[] {
  const durableResults = new Set(
    views
      .filter((view) => view.kind === 'interactive-image')
      .map(interactiveMediaResultKey),
  )
  if (durableResults.size === 0) return views
  return views.filter((view) => !(
    view.kind === 'tool' &&
    view.metadata.tool_presentation?.result === 'interactive_media' &&
    durableResults.has(interactiveMediaResultKey(view))
  ))
}

function interactiveMediaResultKey(view: AgentMessageView) {
  const runID = view.metadata.run_id?.trim()
  return `${runID ? `run:${runID}` : `message:${view.messageId}`}:part:${view.partId}`
}

// Tool approvals are lifecycle state for an existing tool call, not a new
// timeline item. Correlate by the durable tool_call_id and keep unmatched
// records as trace diagnostics instead of letting them split the run fold.
function projectToolApprovals(views: AgentMessageView[]): AgentMessageView[] {
  const toolIndexes = new Map<string, number>()
  views.forEach((view, index) => {
    if (view.kind === 'tool' && view.partId) toolIndexes.set(view.partId, index)
  })
  const approvals = new Map<number, AgentAskInteraction>()
  const matchedAskIndexes = new Set<number>()
  views.forEach((view, index) => {
    if (view.kind !== 'ask') return
    const interaction = readAskInteraction(view.data)
    if (interaction?.kind !== 'tool_approval') return
    const toolIndex = toolIndexes.get(interaction.tool_call_id)
    if (toolIndex === undefined) return
    approvals.set(toolIndex, interaction)
    matchedAskIndexes.add(index)
  })
  if (approvals.size === 0) return views
  return views
    .map((view, index) => approvals.has(index) ? { ...view, approval: approvals.get(index) } : view)
    .filter((_, index) => !matchedAskIndexes.has(index))
}

// todo is a run-local replacement state, not an append-only activity feed.
// Keep only the latest pending/successful plan for each root/subagent run; a
// successful empty plan clears the card while failed calls remain visible as
// diagnostics without erasing the last committed plan.
function projectCurrentTodoPlans(views: AgentMessageView[]): AgentMessageView[] {
  const selected = new Map<string, number | null>()
  const projected = new Set<number>()
  views.forEach((view, index) => {
    if (view.kind !== 'todo' && (view.kind !== 'tool' || view.metadata.tool_presentation?.call !== 'todo' || view.status === 'error')) return
    projected.add(index)
    const scope = todoPlanScope(view)
    if (view.status === 'success' && todoPlanIsEmpty(view)) {
      selected.set(scope, null)
      return
    }
    selected.set(scope, index)
  })
  if (projected.size === 0) return views
  const visible = new Set(Array.from(selected.values()).filter((index): index is number => index !== null))
  return views.filter((_, index) => !projected.has(index) || visible.has(index))
}

function todoPlanScope(view: AgentMessageView) {
  const subagent = agentSubAgentSessionKey(view)
  return `${view.metadata.run_id || 'unscoped'}\u001f${subagent}`
}

function todoPlanIsEmpty(view: AgentMessageView) {
  const output = view.kind === 'todo' ? view.data : parseStructuredValue(view.output)
  if (output && output.schema === 'agent.todo.v1' && Array.isArray(output.items)) return output.items.length === 0
  return false
}

function parseStructuredValue(value: unknown): Record<string, unknown> | null {
  if (value && typeof value === 'object' && !Array.isArray(value)) return value as Record<string, unknown>
  if (typeof value !== 'string' || !value.trim()) return null
  try {
    const parsed = JSON.parse(value)
    return parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? parsed as Record<string, unknown> : null
  } catch {
    return null
  }
}

export function selectAgentTokenUsageRecords(messages: AgentUIMessage[]): AgentTokenUsageRecord[] {
  return buildAgentMessageViews(messages)
    .filter((view) => view.kind === 'token-usage')
    .map(agentTokenUsageRecordFromView)
}

/**
 * Merges the live cycle edge and durable terminal summary for every run.
 * The server duration is authoritative once present; old history without a
 * summary intentionally remains untimed.
 */
export function selectAgentExecutionTimings(views: AgentMessageView[]): Map<string, AgentExecutionTiming> {
  const timings = new Map<string, AgentExecutionTiming>()
  for (const view of views) {
    if (view.kind !== 'execution-summary') continue
    const runID = readString(view.data.run_id) || view.metadata.run_id || readString(view.data.operation_id)
    if (!runID) continue

    const current = timings.get(runID) || { runID }
    const startedAtMS = readTimestamp(view.data.run_started_at)
    const finishedAtMS = readTimestamp(view.data.run_finished_at)
    const durationMS = readNumber(view.data.duration_ms)
    const status = readString(view.data.run_status) || readString(view.data.status)
    timings.set(runID, {
      ...current,
      startedAtMS: startedAtMS !== undefined
        ? Math.min(current.startedAtMS ?? startedAtMS, startedAtMS)
        : current.startedAtMS,
      finishedAtMS: finishedAtMS ?? current.finishedAtMS,
      durationMS: durationMS !== undefined && durationMS >= 0 ? durationMS : current.durationMS,
      status: status || current.status,
    })
  }
  return timings
}

export function countCompletedAgentTurnSignals(messages: AgentUIMessage[]): number {
  return buildAgentMessageViews(messages).filter((view) =>
    (view.kind === 'assistant' || view.kind === 'tool-result' || view.kind === 'tool') &&
    (Boolean(agentViewContent(view).trim()) || view.status === 'success'),
  ).length
}

export function hasCompletedAgentTurn(messages: AgentUIMessage[], isStreaming: boolean): boolean {
  return !isStreaming && countCompletedAgentTurnSignals(messages) > 0
}

export function agentViewContent(view: AgentMessageView) {
  return view.content || readString(view.data.content) || readString(view.data.message) || readString(view.data.error)
}

/** Content whose full height must be reserved for the next visible streaming frame. */
export function agentViewLayoutContent(view: AgentMessageView) {
  if (view.streaming && view.metadata.streaming_target_content !== undefined) {
    return view.metadata.streaming_target_content
  }
  return agentViewContent(view)
}

export function agentViewNavigationAnchor(view: AgentMessageView) {
  return view.metadata.navigation_turn_id || view.metadata.turn_id || ''
}

export function isAgentTraceView(view: AgentMessageView) {
  if (view.kind === 'interactive-image') return false
  if (
    view.metadata.tool_presentation?.call === 'image' ||
    view.metadata.tool_presentation?.result === 'image' ||
    view.metadata.tool_presentation?.call === 'interactive_media' ||
    view.metadata.tool_presentation?.result === 'interactive_media'
  ) return false
  return view.kind === 'reasoning' || view.kind === 'tool' || view.kind === 'tool-result' ||
    (view.kind === 'ask' && agentViewAskInteraction(view)?.kind === 'tool_approval')
}

export function isAgentRunMetadataView(view: AgentMessageView) {
  return view.kind === 'token-usage' || view.kind === 'execution-summary'
}

export function isAgentTerminalExecutionSummaryView(view: AgentMessageView) {
  return view.kind === 'execution-summary' && readTimestamp(view.data.run_finished_at) !== undefined && readNumber(view.data.duration_ms) !== undefined
}

export function agentViewAskInteraction(view: AgentMessageView) {
  return view.approval || (view.kind === 'ask' ? readAskInteraction(view.data) : undefined)
}

export function agentViewAskID(view: AgentMessageView) {
  return agentViewAskInteraction(view)?.id?.trim() || ''
}

export function isAgentSubAgentTimelineView(view: AgentMessageView) {
  return view.metadata.subagent === true && Boolean(agentSubAgentSessionKey(view))
}

export function agentSubAgentSessionKey(view: AgentMessageView) {
  const metadata = view.metadata
  if (metadata.subagent_session_id) return metadata.subagent_session_id
  if (metadata.run_id && (metadata.agent_name || metadata.subagent_type)) {
    return `${metadata.run_id}:${metadata.agent_name || metadata.subagent_type}`
  }
  if (metadata.run_path?.length) return metadata.run_path.join('/')
  return ''
}

export interface AgentSubAgentTimelineGroup {
  key: string
  startIndex: number
  viewIndexes: number[]
  views: AgentMessageView[]
}

/** Projects each delegated invocation into one card at its first timeline position. */
export function buildAgentSubAgentTimelineGroups(views: AgentMessageView[]): AgentSubAgentTimelineGroup[] {
  const groupsByKey = new Map<string, AgentSubAgentTimelineGroup>()
  const groups: AgentSubAgentTimelineGroup[] = []
  views.forEach((view, index) => {
    if (isAgentSubAgentTimelineView(view)) {
      const key = agentSubAgentSessionKey(view)
      let group = groupsByKey.get(key)
      if (!group) {
        group = { key, startIndex: index, viewIndexes: [], views: [] }
        groupsByKey.set(key, group)
        groups.push(group)
      }
      group.viewIndexes.push(index)
      appendSubAgentTimelineView(group, view)
      return
    }

    // Historical approval records did not carry SubAgent metadata. A resolved
    // tool-call link still identifies the delegated invocation that owns it.
    for (const group of groups) {
      if (isAgentSubAgentTimelineBridgeView(view, group.views)) {
        group.viewIndexes.push(index)
        group.views.push(view)
        break
      }
    }
  })
  return groups
}

// Completed histories from the former scalar recorder can contain one text
// view per streamed token. Once isolated by session, adjacent text of the same
// role is one presentation block and can be reconstructed without data loss.
function appendSubAgentTimelineView(group: AgentSubAgentTimelineGroup, view: AgentMessageView) {
  const previous = group.views[group.views.length - 1]
  if (
    previous &&
    !previous.streaming &&
    !view.streaming &&
    (view.kind === 'assistant' || view.kind === 'reasoning') &&
    previous.kind === view.kind
  ) {
    group.views[group.views.length - 1] = {
      ...previous,
      content: agentViewContent(previous) + agentViewContent(view),
    }
    return
  }
  group.views.push(view)
}

export function isAgentSubAgentTimelineBridgeView(candidate: AgentMessageView, groupedViews: AgentMessageView[]) {
  if (candidate.kind !== 'ask' || candidate.streaming) return false
  const toolCallID = readString(candidate.data.tool_call_id)
  if (!toolCallID) return false
  return groupedViews.some(view => isAgentSubAgentTimelineView(view) && view.kind === 'tool' && view.partId === toolCallID)
}

export function shareAgentMessageViews(previous: AgentMessageView[], next: AgentMessageView[]) {
  const byKey = new Map(previous.map(view => [agentViewStableKey(view), view]))
  return next.map(view => replaceEqualDeep(byKey.get(agentViewStableKey(view)), view))
}

export function agentViewStableKey(view: AgentMessageView) {
  if (view.kind === 'context-compaction') {
    // Automatic compaction can persist a failed attempt and a later success
    // with the same backend record ID. Include the timestamp so both history
    // rows remain distinct instead of colliding as duplicate React keys.
    return `${view.kind}:${view.messageId}:${view.partId}:${view.status}:${view.metadata.created_at || ''}`
  }
  const runID = view.metadata.run_id?.trim()
  const segmentID = view.metadata.display_segment_id?.trim()
  if (runID && segmentID) {
    if ((view.kind === 'tool' || view.kind === 'tool-result') && view.partId) {
      return `${view.kind}:run:${runID}:segment:${segmentID}:part:${view.partId}`
    }
    return `${view.kind}:run:${runID}:segment:${segmentID}`
  }
  if (runID && (view.kind === 'tool' || view.kind === 'tool-result') && view.partId) {
    const scope = agentSubAgentSessionKey(view) || 'root'
    return `${view.kind}:run:${runID}:scope:${scope}:part:${view.partId}`
  }
  return `${view.kind}:${view.messageId}:${view.partId}`
}

export function isPlanProtocolToolName(name: string) {
  return name === 'proposed_plan'
}

const renderMessagesCache = new WeakMap<AgentMessageView, ChatMessage | null>()

export function agentViewToRenderMessage(view: AgentMessageView, options: { forceDone?: boolean } = {}): ChatMessage | null {
  if (options.forceDone) return buildRenderMessage(view, options)
  if (renderMessagesCache.has(view)) return renderMessagesCache.get(view) ?? null
  const message = buildRenderMessage(view, options)
  renderMessagesCache.set(view, message)
  return message
}

function buildRenderMessage(view: AgentMessageView, options: { forceDone?: boolean }): ChatMessage | null {
  const data = view.data
  const meta = metadataToChatFields(view)
  const streaming = options.forceDone ? false : view.streaming
  const status = view.status
  const id = view.partId || view.messageId
  switch (view.kind) {
    case 'user':
      return { id, role: 'user', content: view.content, streaming, ...meta }
    case 'assistant':
      return { id, role: 'assistant', content: view.content, streaming, ...meta }
    case 'reasoning':
      return { id, role: 'thinking', content: view.content, streaming, ...meta }
    case 'tool': {
      const recordedInput = view.item.input_text
      const args = typeof recordedInput === 'string' ? recordedInput : stringifyInput(view.input)
      const result = status === 'error' ? view.errorText : stringifyOutput(view.output)
      return {
        id,
        role: 'tool_call',
        content: args ? `${view.toolName || ''}\n${args}` : view.toolName || '',
        name: view.toolName,
        args,
        args_preview: typeof recordedInput !== 'string',
        result_truncated: view.item.display_truncated === true,
        status,
        result,
        ask: view.approval,
        illustration: readChapterIllustration(view.item.illustration) || readChapterIllustration(view.output),
        streaming,
        ...meta,
      }
    }
    case 'ask':
      return {
        id,
        role: 'ask',
        content: view.content,
        status,
        streaming,
        ask: readAskInteraction(data),
        ...meta,
      }
    case 'tool-result':
      return {
        id,
        role: 'tool_result',
        content: view.content,
        name: view.toolName || readString(data.name),
        result: readString(data.result) || view.content,
        illustration: readChapterIllustration(view.item.illustration ?? data.illustration)
          || readChapterIllustration(readString(data.result) || view.content),
        status,
        streaming,
        ...meta,
      }
    case 'rule-roll':
      return { id, role: 'rule_roll', content: view.content, rule_roll: readRuleRoll(data.rule_roll) || readRuleRoll(data), streaming, ...meta }
    case 'context-compaction':
      return { id, role: 'context_compaction', content: view.content, status, streaming, ...contextFields(data), ...meta }
    case 'token-usage':
      return { id, role: 'token_usage', content: view.content, ...tokenUsageFields(data), ...meta }
    case 'execution-summary':
      return null
    case 'proposed-plan':
      return { id, role: 'proposed_plan', content: view.content, status, streaming, thinking_preview: readString(data.thinking_preview), plan_action: readPlanAction(data.plan_action), ...meta }
    case 'todo':
      return { id, role: 'todo_updated', content: JSON.stringify(data), ...meta }
    case 'system':
      return { id, role: 'system', content: view.content, streaming, ...meta }
    case 'error':
      return { id, role: 'error', content: view.content, streaming, ...meta }
    case 'activity':
      return { id, role: 'system', content: view.content, streaming, ...meta }
    case 'subagent-status':
      return { id, role: 'system', content: '', subagent_status: readSubAgentStatus(data.status), streaming: false, ...meta }
    case 'interactive-image':
      return {
        id,
        role: 'tool_result',
        content: view.content,
        name: view.toolName || readString(data.name),
        result: readString(data.result) || view.content,
        interactive_image: readInteractiveImage(data.interactive_image),
        interactive_images: readInteractiveImages(data.interactive_images),
        interactive_image_error: readInteractiveImageError(data.interactive_image_error),
        interactive_image_status: readInteractiveImageStatus(data),
        status,
        streaming,
        ...meta,
      }
    case 'clear':
      return { id, type: 'clear', role: 'system', content: '', created_at: readString(data.created_at) || meta.created_at }
    default:
      return null
  }
}

/** Direct 1-to-1 flat projection from one AgentTimelineItem to AgentMessageView. */
function buildAgentMessageView(item: AgentTimelineItem): AgentMessageView | null {
  const metadata: AgentMessageMetadata = item.metadata || {}
  if (item.kind === 'user' && metadata.display_hidden) return null

  const data = objectData(item.data)
  const partId = item.tool_call_id || readString(data.id) || item.id
  const ref: AgentPartRef = { messageId: item.id, partId, partIndex: 0, type: item.kind }
  const base = {
    key: `${item.id}:${partId}`,
    messageId: item.id,
    partId,
    partIndex: 0,
    ref,
    item,
    metadata,
    data,
  }

  switch (item.kind) {
    case 'user': {
      const content = item.text || ''
      if (!content && !metadata.attachments?.length) return null
      return { ...base, kind: 'user', content, streaming: false }
    }
    case 'system': {
      const content = item.text || readString(data.content) || readString(data.message)
      if (!content) return null
      return { ...base, kind: 'system', content, streaming: false }
    }
    case 'assistant': {
      const content = item.text || ''
      const streaming = item.streaming === true
      if (!content && !streaming) return null
      return { ...base, kind: 'assistant', content, streaming }
    }
    case 'reasoning': {
      const content = item.text || ''
      const streaming = item.streaming === true
      if (!content && !streaming) return null
      return { ...base, kind: 'reasoning', content, streaming }
    }
    case 'tool': {
      const toolName = firstNonEmpty(item.tool_name || '', 'unknown_tool')
      const status = item.status || 'running'
      // ask has a dedicated durable item emitted only after pending state is
      // committed. Hide speculative and successful model frames to avoid duplicate
      // UI, but retain terminal failures because no durable interaction exists.
      if (metadata.tool_presentation?.call === 'interaction' && status !== 'error') return null
      return {
        ...base,
        kind: 'tool',
        content: toolName,
        status,
        streaming: item.streaming === true,
        toolName,
        input: item.input !== undefined ? item.input : item.input_text,
        output: item.output,
        errorText: item.error_text || '',
      }
    }
    case 'tool_result': {
      const content = item.text || readString(data.content) || readString(data.result)
      return {
        ...base,
        kind: 'tool-result',
        content,
        status: item.status || normalizeStatus(data.status),
        streaming: item.streaming === true,
        toolName: item.tool_name || readString(data.name),
        output: item.output ?? data.result ?? data.content,
      }
    }
    case 'ask': {
      const status = item.status || normalizeStatus(data.status)
      return {
        ...base,
        kind: 'ask',
        content: firstAskQuestion(data),
        status,
        streaming: item.streaming === true || readString(data.status) === 'pending',
      }
    }
    case 'context_compaction': {
      const content = item.text || readString(data.content) || readString(data.message)
      const status = item.status || normalizeStatus(data.status) || (data.status === 'completed' ? 'success' : data.status === 'failed' ? 'error' : 'running')
      return {
        ...base,
        kind: 'context-compaction',
        content,
        status,
        streaming: item.streaming === true || status === 'running',
      }
    }
    case 'token_usage':
      return { ...base, kind: 'token-usage', content: item.text || readString(data.content), streaming: false }
    case 'execution_summary':
      return { ...base, kind: 'execution-summary', content: '', streaming: false }
    case 'proposed_plan': {
      const content = item.text || readString(data.content) || readString(data.message)
      const status = item.status || normalizeStatus(data.status)
      return { ...base, kind: 'proposed-plan', content, status, streaming: item.streaming === true || status === 'running' }
    }
    case 'todo':
      return { ...base, kind: 'todo', content: '', status: 'success', streaming: false }
    case 'error': {
      const content = item.text || readString(data.content) || readString(data.message) || readString(data.error)
      return { ...base, kind: 'error', content: localizeAgentRuntimeError(data, content, key => i18n.t(key)), streaming: false }
    }
    case 'interactive_image': {
      const content = item.text || readString(data.content) || readString(data.message)
      const status = item.status || normalizeStatus(data.status)
      return {
        ...base,
        kind: 'interactive-image',
        content,
        status,
        streaming: item.streaming === true || status === 'running',
        toolName: item.tool_name || readString(data.name) || 'generate_interactive_image',
      }
    }
    case 'rule_roll':
      return { ...base, kind: 'rule-roll', content: item.text || readString(data.content), streaming: false }
    case 'subagent_status':
      return { ...base, kind: 'subagent-status', content: '', status: item.status || normalizeStatus(data.status), streaming: false }
    case 'clear':
      return { ...base, kind: 'clear', content: '', streaming: false }
    case 'activity': {
      const content = item.text || readString(data.content)
      if (!content) return null
      const status = item.status || normalizeStatus(data.status)
      return { ...base, kind: 'activity', content, status, streaming: item.streaming === true || status === 'running' }
    }
    default: {
      const unhandled: never = item.kind
      void unhandled
      return null
    }
  }
}

function readTimestamp(value: unknown): number | undefined {
  if (typeof value !== 'string' || !value.trim()) return undefined
  const timestamp = Date.parse(value)
  return Number.isFinite(timestamp) ? timestamp : undefined
}

function metadataToChatFields(view: AgentMessageView): Partial<ChatMessage> {
  const metadata = view.metadata
  return {
    created_at: metadata.created_at,
    run_id: metadata.run_id,
    agent_kind: metadata.agent_kind,
    agent_name: metadata.agent_name,
    root_agent_name: metadata.root_agent_name,
    run_path: metadata.run_path,
    subagent: metadata.subagent,
    subagent_session_id: metadata.subagent_session_id,
    subagent_type: metadata.subagent_type,
    parent_call_id: metadata.parent_call_id,
    streaming_target_content: metadata.streaming_target_content,
    turn_id: metadata.turn_id,
    navigation_turn_id: metadata.navigation_turn_id,
    canonical_message_id: metadata.canonical_message_id,
    turn_versions: metadata.turn_versions,
    turn_version_index: metadata.turn_version_index,
    user_references: metadata.user_references,
    attachments: metadata.attachments,
    tool_presentation: metadata.tool_presentation,
  }
}

function contextFields(data: Record<string, unknown>): Partial<ChatMessage> {
  return {
    runtime_managed: data.runtime_managed === true,
    phase: readString(data.phase),
    attempt: readNumber(data.attempt),
    tokens_before: readNumber(data.tokens_before),
    tokens_after: readNumber(data.tokens_after),
    projected_tokens_before: readNumber(data.projected_tokens_before),
    projected_tokens_after: readNumber(data.projected_tokens_after),
    reserved_completion_tokens: readNumber(data.reserved_completion_tokens),
    reserved_tool_result_tokens: readNumber(data.reserved_tool_result_tokens),
    context_window_tokens: readNumber(data.context_window_tokens),
    threshold: readNumber(data.threshold),
    target_ratio: readNumber(data.target_ratio),
    revision: readNumber(data.revision),
    source_message_count: readNumber(data.source_message_count),
    message_count_before: readNumber(data.message_count_before),
    message_count_after: readNumber(data.message_count_after),
    skipped_reason: readString(data.skipped_reason),
  }
}

function tokenUsageFields(data: Record<string, unknown>): Partial<ChatMessage> {
  return {
    run_id: readString(data.run_id),
    agent_kind: readString(data.agent_kind),
    prompt_tokens: readNumber(data.prompt_tokens),
    cached_prompt_tokens: readNumber(data.cached_prompt_tokens),
    cache_write_prompt_tokens: readNumber(data.cache_write_prompt_tokens),
    uncached_prompt_tokens: readNumber(data.uncached_prompt_tokens),
    cache_hit_rate: readNumber(data.cache_hit_rate),
    completion_tokens: readNumber(data.completion_tokens),
    reasoning_tokens: readNumber(data.reasoning_tokens),
    total_tokens: readNumber(data.total_tokens),
    model_calls: readNumber(data.model_calls),
    generated_bytes: readNumber(data.generated_bytes),
    usage_calls: readUsageCalls(data.usage_calls),
  }
}

function stringifyInput(input: unknown) {
  if (input === undefined) return ''
  if (typeof input === 'string') return input
  try {
    return JSON.stringify(input)
  } catch {
    return String(input)
  }
}

function stringifyOutput(output: unknown) {
  if (output === undefined) return ''
  if (typeof output === 'string') return output
  try {
    return JSON.stringify(output, null, 2)
  } catch {
    return String(output)
  }
}

function readChapterIllustration(value: unknown): ChapterIllustration | undefined {
  let data = objectData(value)
  if (typeof value === 'string') {
    try {
      data = objectData(JSON.parse(value))
    } catch {
      return undefined
    }
  }
  const schema = readString(data.schema)
  const imagePath = readString(data.image_path)
  if (!schema || !imagePath) return undefined
  return {
    schema,
    chapter_path: readString(data.chapter_path),
    image_path: imagePath,
    meta_path: readString(data.meta_path),
    markdown: readString(data.markdown),
    alt_text: readString(data.alt_text),
    profile_id: readString(data.profile_id),
    provider: readString(data.provider),
    model: readString(data.model),
    size: readString(data.size) || undefined,
    quality: readString(data.quality) || undefined,
    output_format: readString(data.output_format) || undefined,
    created_at: readString(data.created_at) || undefined,
    revised_prompt: readString(data.revised_prompt) || undefined,
    mime_type: readString(data.mime_type) || undefined,
    size_bytes: readNumber(data.size_bytes),
  }
}

function readInteractiveImage(value: unknown): InteractiveImage | undefined {
  const data = objectData(value)
  const schema = readString(data.schema)
  const imagePath = readString(data.image_path)
  if (!schema || !imagePath) return undefined
  return {
    schema,
    story_id: readString(data.story_id),
    branch_id: readString(data.branch_id),
    turn_id: readString(data.turn_id),
    image_path: imagePath,
    meta_path: readString(data.meta_path),
    alt_text: readString(data.alt_text),
    profile_id: readString(data.profile_id),
    provider: readString(data.provider),
    model: readString(data.model),
    size: readString(data.size),
    quality: readString(data.quality),
    output_format: readString(data.output_format),
    created_at: readString(data.created_at),
    revised_prompt: readString(data.revised_prompt),
    mime_type: readString(data.mime_type),
    size_bytes: readNumber(data.size_bytes),
  }
}

function readInteractiveImages(value: unknown): InteractiveImage[] | undefined {
  if (!Array.isArray(value)) return undefined
  const images = value.map(readInteractiveImage).filter((item): item is InteractiveImage => Boolean(item))
  return images.length ? images : undefined
}

function readInteractiveImageError(value: unknown): InteractiveImageError | undefined {
  const data = objectData(value)
  const schema = readString(data.schema)
  if (!schema) return undefined
  return {
    schema,
    story_id: readString(data.story_id),
    branch_id: readString(data.branch_id),
    turn_id: readString(data.turn_id),
    message: readString(data.message),
    created_at: readString(data.created_at),
  }
}

function readRuleRoll(value: unknown): PublicRuleRoll | undefined {
  const data = objectData(value)
  if (Object.keys(data).length === 0) return undefined
  const rolls = Array.isArray(data.rolls)
    ? data.rolls.map(item => readNumber(item)).filter((item): item is number => item !== undefined)
    : undefined
  const stateChanges = Array.isArray(data.state_changes)
    ? data.state_changes
        .map((item) => {
          const change = objectData(item)
          const actorId = readString(change.actor_id)
          const fieldId = readString(change.field_id)
          if (!actorId || !fieldId) return null
          return { actor_id: actorId, field_id: fieldId, change: readNumber(change.change) || 0, reason: readString(change.reason) }
        })
        .filter((item): item is NonNullable<typeof item> => Boolean(item))
    : undefined
  return {
    resolution_id: readString(data.resolution_id),
    label: readString(data.label),
    difficulty: readString(data.difficulty),
    dice: readString(data.dice),
    roll_mode: readString(data.roll_mode),
    rolls,
    kept_roll: readNumber(data.kept_roll),
    base_target: readNumber(data.base_target),
    target: readNumber(data.target),
    bonus_total: readNumber(data.bonus_total),
    total: readNumber(data.total),
    outcome: readString(data.outcome),
    result: readString(data.result),
    cost: readString(data.cost),
    stakes: readString(data.stakes),
    state_changes: stateChanges,
  }
}

function readInteractiveImageStatus(data: Record<string, unknown>): InteractiveImageStatus | undefined {
  const status = readString(data.interactive_image_status) || readString(data.status)
  return status === 'running' || status === 'success' || status === 'error' ? status : undefined
}

function readPlanAction(value: unknown): ChatPlanAction | undefined {
  const action = readString(value)
  return action === 'approved' || action === 'continue' || action === 'exited' ? action : undefined
}

function agentTokenUsageRecordFromView(view: AgentMessageView): AgentTokenUsageRecord {
  const data = view.data
  return {
    id: view.partId,
    role: 'token_usage',
    run_id: readString(data.run_id) || view.metadata.run_id,
    agent_kind: readString(data.agent_kind) || view.metadata.agent_kind,
    created_at: readString(data.created_at) || view.metadata.created_at,
    prompt_tokens: readNumber(data.prompt_tokens),
    cached_prompt_tokens: readNumber(data.cached_prompt_tokens),
    cache_write_prompt_tokens: readNumber(data.cache_write_prompt_tokens),
    uncached_prompt_tokens: readNumber(data.uncached_prompt_tokens),
    cache_hit_rate: readNumber(data.cache_hit_rate),
    completion_tokens: readNumber(data.completion_tokens),
    reasoning_tokens: readNumber(data.reasoning_tokens),
    total_tokens: readNumber(data.total_tokens),
    model_calls: readNumber(data.model_calls),
    generated_bytes: readNumber(data.generated_bytes),
    usage_calls: readUsageCalls(data.usage_calls),
  }
}

function readUsageCalls(value: unknown): TokenUsageCall[] | undefined {
  if (!Array.isArray(value)) return undefined
  const calls = value
    .map((item) => {
      if (!item || typeof item !== 'object' || Array.isArray(item)) return null
      const data = item as Record<string, unknown>
      return {
        index: readNumber(data.index),
        created_at: readString(data.created_at),
        finish_reason: readString(data.finish_reason),
        requested_tools: readStringArray(data.requested_tools),
        after_tools: readStringArray(data.after_tools),
        prompt_tokens: readNumber(data.prompt_tokens),
        cached_prompt_tokens: readNumber(data.cached_prompt_tokens),
        cache_write_prompt_tokens: readNumber(data.cache_write_prompt_tokens),
        uncached_prompt_tokens: readNumber(data.uncached_prompt_tokens),
        cache_hit_rate: readNumber(data.cache_hit_rate),
        completion_tokens: readNumber(data.completion_tokens),
        reasoning_tokens: readNumber(data.reasoning_tokens),
        total_tokens: readNumber(data.total_tokens),
      }
    })
    .filter((item): item is NonNullable<typeof item> => Boolean(item))
  return calls.length ? calls as TokenUsageCall[] : undefined
}

function firstAskQuestion(data: Record<string, unknown>) {
  const questions = Array.isArray(data.questions) ? data.questions : []
  return readString(objectData(questions[0]).question)
}

function readAskInteraction(data: Record<string, unknown>): AgentAskInteraction | undefined {
  const id = readString(data.id)
  const toolCallID = readString(data.tool_call_id)
  const agentKind = readString(data.agent_kind)
  const status = readString(data.status)
  const questions = data.questions ?? (data.kind === 'tool_approval' ? [] : undefined)
  if (!id || !toolCallID || !agentKind || !['pending', 'answered', 'cancelled'].includes(status) || !Array.isArray(questions)) {
    return undefined
  }
  return { ...data, questions } as unknown as AgentAskInteraction
}

function normalizeStatus(value: unknown): AgentMessageView['status'] {
  const status = readString(value)
  return status === 'running' || status === 'error' || status === 'success' || status === 'cancelled' ? status : undefined
}

export function readSubAgentStatus(value: unknown) {
  const status = readString(value)
  return ['running', 'waiting_input', 'aborting', 'completed', 'failed', 'incomplete', 'blocked', 'aborted'].includes(status)
    ? status as import('./api-client/types').SubAgentStatus
    : undefined
}

function objectData(value: unknown): Record<string, unknown> {
  return value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : {}
}

function readString(value: unknown) {
  return typeof value === 'string' ? value : ''
}

function readNumber(value: unknown) {
  const numberValue = typeof value === 'number' ? value : Number(value)
  return Number.isFinite(numberValue) ? numberValue : undefined
}

function readStringArray(value: unknown): string[] | undefined {
  if (!Array.isArray(value)) return undefined
  const result = value.map(item => readString(item)).filter(Boolean)
  return result.length ? result : undefined
}

function firstNonEmpty(...values: string[]) {
  return values.find(value => value.trim()) || ''
}
