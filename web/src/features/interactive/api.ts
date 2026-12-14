import {
  createAgentCommandID, createSSEConnectionScope, fetchAPI, jsonHeaders, parseTimelineEventStream,
  requestJSON, responseAPIError, SSE_HEADER_TIMEOUT_MS, SSE_RECONNECT_HEADER_TIMEOUT_MS, SSE_STALE_TIMEOUT_MS,
  type AgentCommandReceipt, type AgentRuntimeActiveOutput, type AgentRuntimeOpenTool, type AgentRuntimeOperation,
  type AgentRuntimeQueuedCommand, type AgentRuntimeRecoveryAction, type AgentRuntimeRecoveryReceipt,
  type ContextAnalysis, type InteractiveImage,
} from '@/lib/api-client'
import type { TimelineStreamEvent } from '@/lib/agent-ui'
import { isKnownAgentCommandOutcome } from '@/lib/agent-command'
import type { ChatAttachmentDescriptor, ChatAttachmentUpload } from '@/lib/chat-attachments'
import type { StoryCreateInput } from './opening'
import type {
  ActorStateModule, BranchSummary, EventPackageModule, GamePlanningTemplate, ImagePreset,
  InteractiveSnapshotResponse, InteractiveStoryUpdateInput, RuleSystemModule, StoryHistoryPage,
  StoryIndex, StorySummary, StyleReference, StyleReferenceFileDocument, Teller, TurnDisplayEvent,
  TurnPresentationPatch, UpdateBranchPlanResult, UpdateTurnNarrativeResult,
} from './types'

const storyPath = (storyId: string, suffix = '') => `/api/interactive/stories/${encodeURIComponent(storyId)}${suffix}`
const jsonRequest = <T>(url: string, method: 'POST' | 'PATCH' | 'PUT', body: unknown): Promise<T> =>
  requestJSON(url, { method, headers: jsonHeaders, body: JSON.stringify(body) })

function presetApi<T extends object, K extends string>(basePath: string, listKey: K) {
  return {
    list: async (): Promise<T[]> => (await requestJSON<Record<K, T[]>>(basePath))[listKey] || [],
    create: (input: Partial<T>): Promise<T> => jsonRequest(basePath, 'POST', input),
    update: (id: string, input: Partial<T>, baseRevision?: string): Promise<T> =>
      jsonRequest(`${basePath}/${encodeURIComponent(id)}`, 'PATCH', { ...input, ...(baseRevision ? { base_revision: baseRevision } : {}) }),
    remove: (id: string): Promise<void> => requestJSON(`${basePath}/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  }
}

export const getInteractiveStories = (): Promise<StoryIndex> => requestJSON('/api/interactive/stories')
export const createInteractiveStory = (input: StoryCreateInput): Promise<StorySummary> => jsonRequest('/api/interactive/stories', 'POST', input)
export const updateInteractiveStory = (id: string, input: InteractiveStoryUpdateInput): Promise<StorySummary> => jsonRequest(storyPath(id), 'PATCH', input)
export const selectInteractiveStory = (id: string): Promise<void> => requestJSON(storyPath(id, '/select'), { method: 'POST' })
export const deleteInteractiveStory = (id: string): Promise<void> => requestJSON(storyPath(id), { method: 'DELETE' })

export const getInteractiveSnapshot = (storyId: string, branchId?: string): Promise<InteractiveSnapshotResponse> =>
  requestJSON(storyPath(storyId, `/snapshot${branchId ? `?branch=${encodeURIComponent(branchId)}` : ''}`))

export const getInteractiveHistoryPage = (storyId: string, branchId: string, before: string, limit = 10): Promise<StoryHistoryPage> =>
  requestJSON(storyPath(storyId, `/history?${new URLSearchParams({ branch: branchId, before, limit: String(limit) })}`))

export interface StoryExecutionDetails { turn_id: string; thinking?: string; display_events?: TurnDisplayEvent[] }
export const getInteractiveExecutionDetails = (storyId: string, branchId: string, cursor: string): Promise<StoryExecutionDetails> =>
  requestJSON(storyPath(storyId, `/history/execution?${new URLSearchParams({ branch: branchId, cursor })}`))

const tellersApi = presetApi<Teller, 'tellers'>('/api/interactive/tellers', 'tellers')
export const { list: getInteractiveTellers, create: createInteractiveTeller, update: updateInteractiveTeller, remove: deleteInteractiveTeller } = tellersApi

const planningApi = presetApi<GamePlanningTemplate, 'game_planning_templates'>('/api/game-planning-templates', 'game_planning_templates')
export const { list: getGamePlanningTemplates, create: createGamePlanningTemplate, update: updateGamePlanningTemplate, remove: deleteGamePlanningTemplate } = planningApi

const eventPackagesApi = presetApi<EventPackageModule, 'event_packages'>('/api/event-packages', 'event_packages')
export const { list: getEventPackages, create: createEventPackage, update: updateEventPackage, remove: deleteEventPackage } = eventPackagesApi

const ruleSystemsApi = presetApi<RuleSystemModule, 'rule_systems'>('/api/rule-systems', 'rule_systems')
export const { list: getRuleSystems, create: createRuleSystem, update: updateRuleSystem, remove: deleteRuleSystem } = ruleSystemsApi

const actorStatesApi = presetApi<ActorStateModule, 'actor_states'>('/api/actor-states', 'actor_states')
export const { list: getActorStates, create: createActorState, update: updateActorState, remove: deleteActorState } = actorStatesApi

const imagePresetsApi = presetApi<ImagePreset, 'presets'>('/api/image-presets', 'presets')
export const { list: getImagePresets, create: createImagePreset, update: updateImagePreset, remove: deleteImagePreset } = imagePresetsApi

export const getStyleReferences = async (): Promise<StyleReference[]> => (await requestJSON<{ styles: StyleReference[] }>('/api/styles')).styles || []
export const saveStyleReference = (input: { name: string; description?: string; filename?: string; content: string }): Promise<StyleReference> => jsonRequest('/api/styles', 'POST', input)
export const readStyleReferenceFile = (path: string): Promise<StyleReferenceFileDocument> => requestJSON(`/api/styles/file?path=${encodeURIComponent(path)}`)
export const updateStyleReferenceFile = (input: { path: string; content: string; base_revision?: string }): Promise<StyleReferenceFileDocument> => jsonRequest('/api/styles/file', 'PUT', input)

export const getInteractiveBranches = async (storyId: string): Promise<BranchSummary[]> => (await requestJSON<{ branches: BranchSummary[] }>(storyPath(storyId, '/branches'))).branches || []
export const createInteractiveBranch = (storyId: string, input: { parent_event_id: string; title: string; custom_agent_id?: string }): Promise<BranchSummary> => jsonRequest(storyPath(storyId, '/branches'), 'POST', input)
export const deleteInteractiveBranch = (storyId: string, branchId: string): Promise<void> => requestJSON(storyPath(storyId, `/branches/${encodeURIComponent(branchId)}`), { method: 'DELETE' })
export const updateInteractiveBranchPlan = (storyId: string, branchId: string, input: { markdown: string; base_revision: string }): Promise<UpdateBranchPlanResult> => jsonRequest(storyPath(storyId, `/branches/${encodeURIComponent(branchId)}/plan`), 'PUT', input)
export const switchInteractiveBranch = (storyId: string, branchId: string): Promise<void> => jsonRequest(storyPath(storyId, '/switch-branch'), 'POST', { branch_id: branchId })
export const switchInteractiveTurnVersion = (storyId: string, input: { branch_id: string; turn_id: string; version_turn_id: string }): Promise<void> => jsonRequest(storyPath(storyId, '/switch-turn-version'), 'POST', input)
export const updateInteractiveTurnNarrative = (storyId: string, turnId: string, input: { branch_id: string; narrative: string; expected_narrative: string }): Promise<UpdateTurnNarrativeResult> => jsonRequest(storyPath(storyId, `/turns/${encodeURIComponent(turnId)}/narrative`), 'PATCH', input)
export const generateInteractiveImage = (storyId: string, input: { command_id: string; branch_id?: string; turn_id: string; source: 'manual' | 'auto'; force?: boolean }): Promise<{ enabled?: boolean; skipped?: boolean; skipped_reason?: string; image?: InteractiveImage }> => jsonRequest(storyPath(storyId, '/images/generate'), 'POST', input)
export const updateInteractiveTurnPresentation = (storyId: string, turnId: string, input: { branch_id: string; presentation: TurnPresentationPatch }): Promise<void> => jsonRequest(storyPath(storyId, `/turns/${encodeURIComponent(turnId)}/presentation`), 'PATCH', input)

export interface InteractiveStartInput {
  command_id: string; mode: 'story' | 'setting'; story_id: string; branch?: string; message?: string
  start_opening?: boolean; resume_interruption_id?: string; style_scenes?: string[]
  attachments?: ChatAttachmentUpload[]; regenerate_from_turn_id?: string; signal?: AbortSignal
}

async function openTimelineStream(url: string, headerTimeoutMs: number, signal?: AbortSignal, init?: RequestInit): Promise<ReadableStream<TimelineStreamEvent>> {
  const connection = createSSEConnectionScope({ headerTimeoutMs, signal })
  try {
    const res = await fetchAPI(url, { ...init, signal: connection.signal })
    connection.markHeadersReceived()
    if (!res.ok) { connection.cleanup(); throw await responseAPIError(res) }
    if (!res.body) { connection.cleanup(); throw new Error('No response body') }
    return parseTimelineEventStream(res.body, { staleTimeoutMs: SSE_STALE_TIMEOUT_MS, onStale: connection.abortStale, onClose: connection.cleanup })
  } catch (error) {
    connection.cleanup()
    throw error
  }
}

export function sendInteractiveMessage({ signal, ...body }: InteractiveStartInput): Promise<ReadableStream<TimelineStreamEvent>> {
  return openTimelineStream('/api/interactive/chat', SSE_HEADER_TIMEOUT_MS, signal, { method: 'POST', headers: jsonHeaders, body: JSON.stringify(body) })
}

export interface ActiveInteractiveChat {
  active: boolean
  status?: 'running' | 'done' | 'aborted' | 'error' | 'suspended'
  pending_ask?: import('@/lib/api').AgentAskInteraction
  task_id?: string; command_id?: string; story_id?: string; branch_id?: string
  message?: string; attachments?: ChatAttachmentDescriptor[]; regenerate_from_turn_id?: string
  stream_cursor?: number; cursor?: number; phase?: 'idle' | 'running' | string
  recovery_paused?: boolean; runtime_recoverable?: boolean; stream_attached?: boolean
  recovery_actions?: AgentRuntimeRecoveryAction[]; active_operation_id?: string; active_cycle?: number
  active_output?: AgentRuntimeActiveOutput; queue?: AgentRuntimeQueuedCommand[]
  open_tools?: AgentRuntimeOpenTool[]; last_operation?: AgentRuntimeOperation; pending_interruption_id?: string
}

export const resolveInteractiveAsk = (storyId: string, branchId: string, askId: string, action: import('@/lib/agent-ask').AgentAskResolveAction): Promise<import('@/lib/api').AgentAskResolution> =>
  jsonRequest(
    `/api/interactive/chat/asks/${encodeURIComponent(askId)}/${action.status === 'answered' ? 'answer' : 'cancel'}`,
    'POST',
    { story_id: storyId, branch_id: branchId, ...(action.status === 'answered' ? { answers: action.answers } : { reason: action.reason }) },
  )

export type InteractiveAgentCommand = { commandId: string; targetOperationId: string; storyId: string; branchId?: string } & (
  | { type: 'follow_up'; input: { message: string; styleScenes?: string[]; attachments?: ChatAttachmentUpload[] } }
  | { type: 'steer_queued' | 'cancel_queued'; targetCommandId: string; reason?: string }
  | { type: 'abort' | 'suspend'; reason?: string }
)

export function submitInteractiveAgentCommand(command: InteractiveAgentCommand): Promise<AgentCommandReceipt> {
  const input = 'input' in command ? {
    message: command.input.message,
    ...(command.input.styleScenes?.length ? { style_scenes: command.input.styleScenes } : {}),
    ...(command.input.attachments?.length ? { attachments: command.input.attachments } : {}),
  } : undefined
  const targetCommandId = 'targetCommandId' in command ? command.targetCommandId : ''
  const reason = 'reason' in command ? command.reason : undefined
  return jsonRequest('/api/interactive/chat/commands', 'POST', {
    type: command.type, command_id: command.commandId, target_operation_id: command.targetOperationId, story_id: command.storyId,
    ...(command.branchId ? { branch_id: command.branchId } : {}),
    ...(targetCommandId ? { target_command_id: targetCommandId } : {}),
    ...(input ? { input } : {}),
    ...(reason ? { reason } : {}),
  })
}

export const abandonInteractivePendingTurn = (storyId: string, branchId: string, interruptionID: string): Promise<{ ok: boolean }> =>
  jsonRequest('/api/interactive/chat/commands', 'POST', { type: 'abandon_pending', story_id: storyId, branch_id: branchId, resume_interruption_id: interruptionID })

function interactiveChatQuery(storyId: string, branchId?: string, taskId?: string, after?: string) {
  const params = new URLSearchParams({ story_id: storyId })
  if (branchId) params.set('branch', branchId)
  if (taskId) params.set('task_id', taskId)
  if (after) params.set('after', after)
  return params.toString()
}

export const getActiveInteractiveChat = (storyId: string, branchId?: string): Promise<ActiveInteractiveChat> =>
  requestJSON(`/api/interactive/chat/active?${interactiveChatQuery(storyId, branchId)}`)

export const recoverInteractiveAgentRuntime = (input: { storyId: string; branchId?: string; action: AgentRuntimeRecoveryAction }): Promise<AgentRuntimeRecoveryReceipt> =>
  jsonRequest('/api/interactive/chat/recovery', 'POST', { action: input.action, story_id: input.storyId, ...(input.branchId ? { branch: input.branchId } : {}) })

export function streamActiveInteractiveChat(input: { storyId: string; branchId?: string; taskId?: string; after?: string; signal?: AbortSignal }): Promise<ReadableStream<TimelineStreamEvent>> {
  const taskId = input.taskId?.trim()
  if (!taskId) return Promise.reject(new Error('Cannot reconnect without an exact Agent stream task'))
  return openTimelineStream(`/api/interactive/chat/stream?${interactiveChatQuery(input.storyId, input.branchId, taskId, input.after)}`, SSE_RECONNECT_HEADER_TIMEOUT_MS, input.signal)
}

export const analyzeInteractiveContext = (input: { mode: 'story'; story_id: string; branch?: string; message: string; style_scenes?: string[] }): Promise<ContextAnalysis> =>
  jsonRequest('/api/interactive/chat/context-analysis', 'POST', input)

const structuralCommandIDs = new Map<string, string>()
async function runStructuralCommand<T>(key: string, run: (commandId: string) => Promise<T>): Promise<T> {
  const commandId = structuralCommandIDs.get(key) ?? createAgentCommandID()
  structuralCommandIDs.set(key, commandId)
  try {
    const result = await run(commandId)
    structuralCommandIDs.delete(key)
    return result
  } catch (error) {
    if (isKnownAgentCommandOutcome(error)) structuralCommandIDs.delete(key)
    throw error
  }
}

export const compactInteractiveContext = (storyId: string, branchId?: string): Promise<void> =>
  runStructuralCommand(`compact:${storyId}:${branchId ?? ''}`, async (commandId) => {
    await jsonRequest(storyPath(storyId, '/context-compaction'), 'POST', { command_id: commandId, branch_id: branchId })
  })

export const removeInteractiveContextCompaction = (storyId: string, branchId?: string): Promise<boolean> =>
  runStructuralCommand(`remove:${storyId}:${branchId ?? ''}`, async (commandId) => {
    const query = new URLSearchParams({ command_id: commandId, ...(branchId ? { branch: branchId } : {}) })
    return Boolean((await requestJSON<{ removed?: boolean }>(storyPath(storyId, `/context-compaction/active?${query}`), { method: 'DELETE' })).removed)
  })
