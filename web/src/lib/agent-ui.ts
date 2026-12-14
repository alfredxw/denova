import {
  createSSEConnectionScope,
  fetchAPI,
  parseTimelineEventStream,
  responseAPIError,
  SSE_HEADER_TIMEOUT_MS,
  SSE_RECONNECT_HEADER_TIMEOUT_MS,
  SSE_STALE_TIMEOUT_MS,
} from './api-client/client'
import type { AgentPageContext, ToolPresentation, UserMessageReference } from './api-client/types'
import type { ChatAttachmentDescriptor, ChatAttachmentUpload } from './chat-attachments'

export type AgentDisplayRole =
  | 'user'
  | 'assistant'
  | 'thinking'
  | 'tool_call'
  | 'tool_result'
  | 'ask'
  | 'rule_roll'
  | 'context_compaction'
  | 'token_usage'
  | 'execution_summary'
  | 'proposed_plan'
  | 'system'
  | 'error'

export type AgentTimelineItemKind =
  | 'user'
  | 'assistant'
  | 'reasoning'
  | 'tool'
  | 'tool_result'
  | 'ask'
  | 'proposed_plan'
  | 'todo'
  | 'context_compaction'
  | 'token_usage'
  | 'execution_summary'
  | 'interactive_image'
  | 'rule_roll'
  | 'subagent_status'
  | 'clear'
  | 'system'
  | 'error'
  | 'activity'

export type AgentTimelineItemStatus = 'running' | 'success' | 'error' | 'cancelled'

export interface AgentMessageMetadata {
  created_at?: string
  display_role?: AgentDisplayRole
  display_phase?: 'candidate' | 'progress' | 'final' | 'partial'
  history_type?: string
  run_id?: string
  agent_cycle?: number
  display_segment_id?: string
  canonical_message_id?: string
  agent_kind?: string
  agent_name?: string
  root_agent_name?: string
  run_path?: string[]
  subagent?: boolean
  subagent_session_id?: string
  subagent_type?: string
  provider_call_id?: string
  parent_call_id?: string
  display_hidden?: boolean
  streaming_target_content?: string
  turn_id?: string
  navigation_turn_id?: string
  execution_details_deferred?: boolean
  turn_versions?: { turn_id: string; ts: string; current?: boolean }[]
  turn_version_index?: number
  user_references?: UserMessageReference[]
  tool_presentation?: ToolPresentation
  attachments?: ChatAttachmentDescriptor[]
}

/** Single strongly-typed timeline unit shared by history pagination, live SSE, and Game story stage. */
export interface AgentTimelineItem {
  id: string
  kind: AgentTimelineItemKind
  status?: AgentTimelineItemStatus
  streaming?: boolean
  text?: string
  tool_call_id?: string
  tool_name?: string
  input_text?: string
  input?: unknown
  output?: unknown
  error_text?: string
  display_truncated?: boolean
  illustration?: unknown
  data?: Record<string, unknown>
  metadata?: AgentMessageMetadata
}

/** Stable alias retained across UI components for the unified flat timeline item. */
export type AgentUIMessage = AgentTimelineItem

export interface TimelineRetryInfo {
  attempt?: number
  max_attempts?: number
  delay_ms?: number
  output_state?: string
}

export type TimelineStreamEvent =
  | { event: 'item.upsert'; seq?: number; data: AgentTimelineItem }
  | {
      event: 'item.delta'
      seq?: number
      data: {
        id: string
        kind: 'assistant' | 'reasoning' | 'tool'
        text_delta?: string
        tool_call_id?: string
        tool_name?: string
        input_delta?: string
        metadata?: AgentMessageMetadata
      }
    }
  | {
      event: 'item.complete'
      seq?: number
      data: {
        id: string
        kind: 'assistant' | 'reasoning'
        metadata?: AgentMessageMetadata
      }
    }
  | {
      event: 'item.patch'
      seq?: number
      data: {
        id: string
        status?: AgentTimelineItemStatus
        metadata?: AgentMessageMetadata
      }
    }
  | {
      event: 'item.retract'
      seq?: number
      data: {
        ids?: string[]
        retry?: TimelineRetryInfo
      }
    }
  | {
      event: 'turn.event'
      seq?: number
      data: {
        event: string
        data?: Record<string, unknown>
      }
    }
  | { event: 'checkpoint.start'; seq?: number; data: Record<string, unknown> }
  | { event: 'checkpoint.commit'; seq?: number; data: { version?: number; cursor?: number } }
  | { event: 'turn.done'; seq?: number; data: { reason: string } }

export interface AgentChatTransportOptions {
  /** Endpoint that accepts a new turn. */
  api?: string
  /** Endpoint used to reconnect to an exact display task. */
  streamApi?: string
  /** Immutable server-owned binding echoed on every request and reconnect. */
  scope?: Record<string, string>
}

/** Local request lifecycle callbacks; these are never sent to the server. */
export interface AgentChatRequestMetadata {
  onSubmissionAccepted?: () => void
}

export interface AgentSendOptions {
  body?: Record<string, unknown>
  headers?: HeadersInit
  metadata?: AgentChatRequestMetadata
  abortSignal?: AbortSignal
  messages?: AgentTimelineItem[]
}

export interface AgentReconnectOptions {
  headers?: HeadersInit
}

export interface AgentTimelineTransport {
  sendMessages(options: AgentSendOptions): Promise<ReadableStream<TimelineStreamEvent>>
  reconnectToStream(options: AgentReconnectOptions, signal?: AbortSignal): Promise<ReadableStream<TimelineStreamEvent> | null>
  setActiveStreamTarget?(taskID: string, after?: number, scope?: Record<string, string>): void
  clearActiveStreamTarget?(): void
  takeInitialSubmissionOutcome?(commandID: string, missingOutcome?: InitialSubmissionOutcome): InitialSubmissionOutcome
}

interface AgentChatRequestBody {
  page_context?: AgentPageContext
  command_id?: string
  resume_interruption_id?: string
  references?: string[]
  lore_references?: string[]
  style_scenes?: string[]
  selections?: Array<{
    file_name: string
    start_line: number
    end_line: number
    content: string
  }>
  ide_context?: { current_file?: string; open_files?: string[] }
  plan_mode?: boolean
  writing_skill?: string
  image_preset_id?: string
  teller_id?: string
  comment_ids?: string[]
  attachments?: ChatAttachmentUpload[]
}

export class AgentChatTransport implements AgentTimelineTransport {
  private activeStreamTaskID = ''
  private activeStreamAfter = 0
  private activeStreamScope: Record<string, string> = {}
  private readonly initialSubmissionOutcomes = new Map<string, InitialSubmissionOutcome>()

  private readonly api: string
  private readonly streamApi: string
  private readonly scope: Record<string, string>

  constructor(options: AgentChatTransportOptions = {}) {
    this.api = options.api || ''
    this.streamApi = options.streamApi || ''
    this.scope = { ...(options.scope || {}) }
  }

  async sendMessages(options: AgentSendOptions): Promise<ReadableStream<TimelineStreamEvent>> {
    // A new POST creates a new backend task. It must be rebound from `/active`
    // before any reconnect can target a stream.
    this.activeStreamTaskID = ''
    this.activeStreamAfter = 0
    this.activeStreamScope = {}

    if (!this.api) throw new Error('Agent chat endpoint is not configured')
    const payload: Record<string, unknown> = {
      ...(options.body || {}),
      message: bodyMessage(options.body) || latestUserText(options.messages || []),
      ...this.scope,
    }
    const commandID = typeof payload.command_id === 'string' ? payload.command_id.trim() : ''
    const connection = createSSEConnectionScope({
      headerTimeoutMs: SSE_HEADER_TIMEOUT_MS,
      signal: options.abortSignal,
    })
    let response: Response
    try {
      response = await fetchAPI(this.api, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          ...(options.headers ? Object.fromEntries(new Headers(options.headers).entries()) : {}),
        },
        body: JSON.stringify(payload),
        signal: connection.signal,
      })
      connection.markHeadersReceived()
      if (commandID) this.initialSubmissionOutcomes.set(commandID, initialSubmissionOutcomeForStatus(response.status))
      if (!response.ok) {
        connection.cleanup()
        throw await responseAPIError(response)
      }
    } catch (error) {
      connection.cleanup()
      if (commandID && !this.initialSubmissionOutcomes.has(commandID)) {
        this.initialSubmissionOutcomes.set(commandID, 'uncertain')
      }
      throw error
    }
    if (!response.body) {
      connection.cleanup()
      throw new Error('Agent display stream response has no body')
    }
    // A successful HTTP response proves durable acceptance before the model finishes its turn.
    options.metadata?.onSubmissionAccepted?.()
    return parseTimelineEventStream(response.body, {
      staleTimeoutMs: SSE_STALE_TIMEOUT_MS,
      onStale: connection.abortStale,
      onClose: connection.cleanup,
    })
  }

  async reconnectToStream(options: AgentReconnectOptions = {}, signal?: AbortSignal): Promise<ReadableStream<TimelineStreamEvent> | null> {
    // Bound only HTTP attachment and wire silence between server heartbeats.
    // A model may keep the stream open indefinitely as long as heartbeats flow.
    const connection = createSSEConnectionScope({
      headerTimeoutMs: SSE_RECONNECT_HEADER_TIMEOUT_MS,
      signal,
    })
    try {
      const response = await fetchAPI(this.activeStreamURL(), {
        method: 'GET',
        headers: options.headers,
        signal: connection.signal,
      })
      connection.markHeadersReceived()
      if (response.status === 204) {
        connection.cleanup()
        return null
      }
      if (!response.ok) {
        connection.cleanup()
        throw await responseAPIError(response)
      }
      if (!response.body) {
        connection.cleanup()
        throw new Error('Agent display stream response has no body')
      }
      return parseTimelineEventStream(response.body, {
        staleTimeoutMs: SSE_STALE_TIMEOUT_MS,
        onStale: connection.abortStale,
        onClose: connection.cleanup,
      })
    } catch (error) {
      connection.cleanup()
      throw error
    }
  }

  /** Select the exact backend task and optional server-issued display cursor. */
  setActiveStreamTarget(taskID: string, after?: number, scope: Record<string, string> = {}) {
    const nextTaskID = taskID.trim()
    if (!nextTaskID) throw new Error('Cannot select an empty Agent stream task')
    const nextAfter = after ?? 0
    if (!Number.isSafeInteger(nextAfter) || nextAfter < 0) {
      throw new Error('Cannot select an invalid Agent stream cursor')
    }
    this.activeStreamTaskID = nextTaskID
    this.activeStreamAfter = nextAfter
    this.activeStreamScope = { ...scope }
  }

  clearActiveStreamTarget() {
    this.activeStreamTaskID = ''
    this.activeStreamAfter = 0
    this.activeStreamScope = {}
  }

  /** Consume the acceptance classification captured at the HTTP boundary. */
  takeInitialSubmissionOutcome(
    commandID: string,
    missingOutcome: InitialSubmissionOutcome = 'uncertain',
  ): InitialSubmissionOutcome {
    const key = commandID.trim()
    const outcome = this.initialSubmissionOutcomes.get(key) || missingOutcome
    this.initialSubmissionOutcomes.delete(key)
    return outcome
  }

  private activeStreamURL() {
    if (!this.activeStreamTaskID) throw new Error('Cannot reconnect without an exact Agent stream task')
    if (!this.streamApi) throw new Error('Agent stream endpoint is not configured')
    const query = new URLSearchParams({ task_id: this.activeStreamTaskID })
    for (const [key, value] of Object.entries(this.activeStreamScope)) query.set(key, value)
    for (const [key, value] of Object.entries(this.scope)) query.set(key, value)
    if (this.activeStreamAfter > 0) query.set('after', String(this.activeStreamAfter))
    // The recovery cursor is a one-connection hand-off. If that connection is
    // interrupted, the next inspection canonically reloads again before
    // selecting another replay/suffix boundary.
    this.activeStreamAfter = 0
    return `${this.streamApi}?${query.toString()}`
  }
}

export function buildAgentChatRequestBody(body: AgentChatRequestBody): AgentChatRequestBody {
  const commentIDs = normalizeCommentIDs(body.comment_ids)
  return {
    ...(body.command_id?.trim() ? { command_id: body.command_id.trim() } : {}),
    ...(body.resume_interruption_id?.trim() ? { resume_interruption_id: body.resume_interruption_id.trim() } : {}),
    references: body.references || [],
    lore_references: body.lore_references || [],
    style_scenes: body.style_scenes || [],
    selections: body.selections || [],
    ide_context: body.ide_context,
    page_context: body.page_context,
    plan_mode: body.plan_mode || false,
    writing_skill: body.writing_skill || undefined,
    image_preset_id: body.image_preset_id || undefined,
    teller_id: body.teller_id || undefined,
    comment_ids: commentIDs.length ? commentIDs : undefined,
    attachments: body.attachments?.length ? body.attachments : undefined,
  }
}

export type InitialSubmissionOutcome = 'accepted' | 'rejected' | 'uncertain'

/** 2xx proves durable acceptance; 4xx proves rejection; 5xx remains ambiguous. */
export function initialSubmissionOutcomeForStatus(status: number): InitialSubmissionOutcome {
  if (status >= 200 && status < 300) return 'accepted'
  if (status >= 400 && status < 500) return 'rejected'
  return 'uncertain'
}

/** Retract exact display items from one failed model attempt, keeping earlier tools. */
export function discardAgentPreviews(items: AgentTimelineItem[], ids: string[]): AgentTimelineItem[] {
  if (!ids.length) return items
  const discarded = new Set(ids)
  return items.filter(item =>
    !discarded.has(item.id)
    && !discarded.has(item.tool_call_id || '')
    && !discarded.has(item.metadata?.display_segment_id || ''),
  )
}

/**
 * Exact-ID reconciliation for history + replay items. Replaces the legacy
 * prefix-hash heuristic: history and live SSE emit identical deterministic IDs.
 */
export function reconcileTimelineItems(items: AgentTimelineItem[]): AgentTimelineItem[] {
  const indexByID = new Map<string, number>()
  const result: AgentTimelineItem[] = []
  for (const item of items) {
    const key = item.id
    if (!key) {
      result.push(item)
      continue
    }
    const existingIndex = indexByID.get(key)
    if (existingIndex === undefined) {
      indexByID.set(key, result.length)
      result.push(item)
      continue
    }
    result[existingIndex] = mergeTimelineItem(result[existingIndex], item)
  }
  return result
}

export function mergeTimelineItem(existing: AgentTimelineItem, incoming: AgentTimelineItem): AgentTimelineItem {
  if (existing === incoming) return existing
  const metadata = mergeAgentMessageMetadata(existing.metadata, incoming.metadata)

  if (existing.kind === 'assistant' || existing.kind === 'reasoning') {
    const prevText = existing.text || ''
    const nextText = incoming.text || ''
    // While an after=0 reconnect replays deltas up to the durable history
    // prefix, avoid visually shrinking the already-persisted body backward.
    const text = prevText.length > nextText.length && prevText.startsWith(nextText) ? prevText : nextText
    return {
      ...existing,
      ...incoming,
      streaming: incoming.streaming === true,
      text,
      metadata,
    }
  }

  if (existing.kind === 'tool' || existing.kind === 'ask' || existing.kind === 'context_compaction') {
    const preferExisting = itemStatusRank(existing.status, existing.streaming) > itemStatusRank(incoming.status, incoming.streaming)
    const base = preferExisting ? existing : incoming
    const secondary = preferExisting ? incoming : existing
    const mergedToolFields = existing.kind === 'tool'
      ? {
          tool_name: base.tool_name && base.tool_name !== 'unknown_tool' ? base.tool_name : (secondary.tool_name || base.tool_name),
          input_text: base.input_text !== undefined && base.input_text !== '' ? base.input_text : secondary.input_text,
          input: base.input !== undefined ? base.input : secondary.input,
        }
      : {}
    return {
      ...secondary,
      ...base,
      ...mergedToolFields,
      streaming: base.streaming === true,
      data: secondary.data || base.data ? { ...(secondary.data || {}), ...(base.data || {}) } : undefined,
      metadata,
    }
  }

  if (existing.kind === 'execution_summary') {
    return {
      ...existing,
      ...incoming,
      streaming: false,
      data: { ...(existing.data || {}), ...(incoming.data || {}) },
      metadata,
    }
  }

  return {
    ...existing,
    ...incoming,
    streaming: incoming.streaming === true,
    ...(existing.data || incoming.data ? { data: { ...(existing.data || {}), ...(incoming.data || {}) } } : {}),
    metadata,
  }
}

export function mergeAgentMessageMetadata(
  left?: AgentMessageMetadata,
  right?: AgentMessageMetadata,
): AgentMessageMetadata | undefined {
  if (!left) return right
  if (!right) return left
  return { ...left, ...right }
}

function itemStatusRank(status?: AgentTimelineItemStatus, streaming?: boolean): number {
  if (status === 'success' || status === 'error' || status === 'cancelled') return 3
  if (status === 'running' && !streaming) return 2
  if (status === 'running' || streaming) return 1
  return 0
}

function normalizeCommentIDs(ids: AgentChatRequestBody['comment_ids']): string[] {
  return Array.from(new Set((ids ?? []).map((id) => id.trim()).filter(Boolean)))
}

function bodyMessage(body: Record<string, unknown> | undefined) {
  const message = body?.message
  return typeof message === 'string' ? message : ''
}

function latestUserText(messages: AgentTimelineItem[]) {
  for (let index = messages.length - 1; index >= 0; index -= 1) {
    const message = messages[index]
    if (message.kind !== 'user') continue
    const text = (message.text || '').trim()
    if (text) return text
  }
  return ''
}
