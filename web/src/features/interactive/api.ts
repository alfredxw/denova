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
import type { StoryCreateInput } from './story-helpers'
import type {
  ActorStateModule, BranchSummary, EventPackageModule, GamePlanningTemplate, ImagePreset,
  InteractiveSnapshotResponse, InteractiveStoryUpdateInput, RuleSystemModule, StoryHistoryPage,
  StoryIndex, StorySummary, StyleReference, StyleReferenceFileDocument, Teller, TurnDisplayEvent,
  TurnPresentationPatch, UpdateBranchPlanResult, UpdateTurnNarrativeResult,
} from './types'

// Bounds browser wait time for interactive image generation slightly above the
// backend provider/ComfyUI upper deadlines so stalled proxies cannot hang forever.
export const INTERACTIVE_IMAGE_REQUEST_TIMEOUT_MS = 11 * 60 * 1000

const storyPath = (id: string, suffix = '') => `/api/interactive/stories/${encodeURIComponent(id)}${suffix}`
const sendJSON = <T>(url: string, method: 'POST' | 'PATCH' | 'PUT', body: unknown, init?: { timeoutMs?: number; signal?: AbortSignal }): Promise<T> =>
  requestJSON(url, { ...init, method, headers: jsonHeaders, body: JSON.stringify(body) })

const presetApi = <T extends object, K extends string>(base: string, key: K) => ({
  list: async (): Promise<T[]> => (await requestJSON<Record<K, T[]>>(base))[key] || [],
  create: (input: Partial<T>): Promise<T> => sendJSON(base, 'POST', input),
  update: (id: string, input: Partial<T>, base_revision?: string): Promise<T> =>
    sendJSON(`${base}/${encodeURIComponent(id)}`, 'PATCH', { ...input, ...(base_revision ? { base_revision } : {}) }),
  remove: (id: string): Promise<void> => requestJSON(`${base}/${encodeURIComponent(id)}`, { method: 'DELETE' }),
})

export const getInteractiveStories = (): Promise<StoryIndex> => requestJSON('/api/interactive/stories')
export const createInteractiveStory = (input: StoryCreateInput): Promise<StorySummary> => sendJSON('/api/interactive/stories', 'POST', input)
export const updateInteractiveStory = (id: string, input: InteractiveStoryUpdateInput): Promise<StorySummary> => sendJSON(storyPath(id), 'PATCH', input)
export const selectInteractiveStory = (id: string): Promise<void> => requestJSON(storyPath(id, '/select'), { method: 'POST' })
export const deleteInteractiveStory = (id: string): Promise<void> => requestJSON(storyPath(id), { method: 'DELETE' })
export const getInteractiveSnapshot = (id: string, branch?: string): Promise<InteractiveSnapshotResponse> =>
  requestJSON(storyPath(id, `/snapshot${branch ? `?branch=${encodeURIComponent(branch)}` : ''}`))
export const getInteractiveHistoryPage = (id: string, branch: string, before: string, limit = 10): Promise<StoryHistoryPage> =>
  requestJSON(storyPath(id, `/history?${new URLSearchParams({ branch, before, limit: String(limit) })}`))
export const getInteractiveExecutionDetails = (id: string, branch: string, cursor: string): Promise<{ turn_id: string; thinking?: string; display_events?: TurnDisplayEvent[] }> =>
  requestJSON(storyPath(id, `/history/execution?${new URLSearchParams({ branch, cursor })}`))

export const { list: getInteractiveTellers, create: createInteractiveTeller, update: updateInteractiveTeller, remove: deleteInteractiveTeller } = presetApi<Teller, 'tellers'>('/api/interactive/tellers', 'tellers')
export const { list: getGamePlanningTemplates, create: createGamePlanningTemplate, update: updateGamePlanningTemplate, remove: deleteGamePlanningTemplate } = presetApi<GamePlanningTemplate, 'game_planning_templates'>('/api/game-planning-templates', 'game_planning_templates')
export const { list: getEventPackages, create: createEventPackage, update: updateEventPackage, remove: deleteEventPackage } = presetApi<EventPackageModule, 'event_packages'>('/api/event-packages', 'event_packages')
export const { list: getRuleSystems, create: createRuleSystem, update: updateRuleSystem, remove: deleteRuleSystem } = presetApi<RuleSystemModule, 'rule_systems'>('/api/rule-systems', 'rule_systems')
export const { list: getActorStates, create: createActorState, update: updateActorState, remove: deleteActorState } = presetApi<ActorStateModule, 'actor_states'>('/api/actor-states', 'actor_states')
export const { list: getImagePresets, create: createImagePreset, update: updateImagePreset, remove: deleteImagePreset } = presetApi<ImagePreset, 'presets'>('/api/image-presets', 'presets')

export const getStyleReferences = async (): Promise<StyleReference[]> => (await requestJSON<{ styles: StyleReference[] }>('/api/styles')).styles || []
export const saveStyleReference = (input: { name: string; description?: string; filename?: string; content: string }): Promise<StyleReference> => sendJSON('/api/styles', 'POST', input)
export const readStyleReferenceFile = (path: string): Promise<StyleReferenceFileDocument> => requestJSON(`/api/styles/file?path=${encodeURIComponent(path)}`)
export const updateStyleReferenceFile = (input: { path: string; content: string; base_revision?: string }): Promise<StyleReferenceFileDocument> => sendJSON('/api/styles/file', 'PUT', input)

export const getInteractiveBranches = async (id: string): Promise<BranchSummary[]> => (await requestJSON<{ branches: BranchSummary[] }>(storyPath(id, '/branches'))).branches || []
export const createInteractiveBranch = (id: string, input: { parent_event_id: string; title: string; custom_agent_id?: string }): Promise<BranchSummary> => sendJSON(storyPath(id, '/branches'), 'POST', input)
export const deleteInteractiveBranch = (id: string, branchId: string): Promise<void> => requestJSON(storyPath(id, `/branches/${encodeURIComponent(branchId)}`), { method: 'DELETE' })
export const updateInteractiveBranchPlan = (id: string, branchId: string, input: { markdown: string; base_revision: string }): Promise<UpdateBranchPlanResult> => sendJSON(storyPath(id, `/branches/${encodeURIComponent(branchId)}/plan`), 'PUT', input)
export const switchInteractiveBranch = (id: string, branch_id: string): Promise<void> => sendJSON(storyPath(id, '/switch-branch'), 'POST', { branch_id })
export const switchInteractiveTurnVersion = (id: string, input: { branch_id: string; turn_id: string; version_turn_id: string }): Promise<void> => sendJSON(storyPath(id, '/switch-turn-version'), 'POST', input)
export const updateInteractiveTurnNarrative = (id: string, turnId: string, input: { branch_id: string; narrative: string; expected_narrative: string }): Promise<UpdateTurnNarrativeResult> => sendJSON(storyPath(id, `/turns/${encodeURIComponent(turnId)}/narrative`), 'PATCH', input)
export const generateInteractiveImage = (
  id: string,
  input: { command_id: string; branch_id?: string; turn_id: string; source: 'manual' | 'auto'; force?: boolean },
  options?: { signal?: AbortSignal; timeoutMs?: number },
): Promise<{ enabled?: boolean; skipped?: boolean; skipped_reason?: string; image?: InteractiveImage }> =>
  sendJSON(storyPath(id, '/images/generate'), 'POST', input, {
    timeoutMs: options?.timeoutMs ?? INTERACTIVE_IMAGE_REQUEST_TIMEOUT_MS,
    signal: options?.signal,
  })
export const updateInteractiveTurnPresentation = (id: string, turnId: string, input: { branch_id: string; presentation: TurnPresentationPatch }): Promise<void> => sendJSON(storyPath(id, `/turns/${encodeURIComponent(turnId)}/presentation`), 'PATCH', input)

async function openTimelineStream(url: string, headerTimeoutMs: number, signal?: AbortSignal, init?: RequestInit): Promise<ReadableStream<TimelineStreamEvent>> {
  const conn = createSSEConnectionScope({ headerTimeoutMs, signal })
  try {
    const res = await fetchAPI(url, { ...init, signal: conn.signal })
    conn.markHeadersReceived()
    if (!res.ok) { conn.cleanup(); throw await responseAPIError(res) }
    if (!res.body) { conn.cleanup(); throw new Error('No response body') }
    return parseTimelineEventStream(res.body, { staleTimeoutMs: SSE_STALE_TIMEOUT_MS, onStale: conn.abortStale, onClose: conn.cleanup })
  } catch (error) { conn.cleanup(); throw error }
}

export function sendInteractiveMessage({ signal, ...body }: {
  command_id: string; mode: 'story' | 'setting'; story_id: string; branch?: string; message?: string
  start_opening?: boolean; resume_interruption_id?: string; style_scenes?: string[]
  attachments?: ChatAttachmentUpload[]; regenerate_from_turn_id?: string; signal?: AbortSignal
}): Promise<ReadableStream<TimelineStreamEvent>> {
  return openTimelineStream('/api/interactive/chat', SSE_HEADER_TIMEOUT_MS, signal, { method: 'POST', headers: jsonHeaders, body: JSON.stringify(body) })
}

export interface ActiveInteractiveChat {
  active: boolean; status?: 'running' | 'done' | 'aborted' | 'error' | 'suspended'
  pending_ask?: import('@/lib/api').AgentAskInteraction; task_id?: string; command_id?: string
  story_id?: string; branch_id?: string; message?: string; attachments?: ChatAttachmentDescriptor[]
  regenerate_from_turn_id?: string; stream_cursor?: number; cursor?: number; phase?: 'idle' | 'running' | string
  recovery_paused?: boolean; runtime_recoverable?: boolean; stream_attached?: boolean
  recovery_actions?: AgentRuntimeRecoveryAction[]; active_operation_id?: string; active_cycle?: number
  active_output?: AgentRuntimeActiveOutput; queue?: AgentRuntimeQueuedCommand[]
  open_tools?: AgentRuntimeOpenTool[]; last_operation?: AgentRuntimeOperation; pending_interruption_id?: string
}

export const resolveInteractiveAsk = (story_id: string, branch_id: string, askId: string, action: import('@/lib/agent-ask').AgentAskResolveAction): Promise<import('@/lib/api').AgentAskResolution> =>
  sendJSON(`/api/interactive/chat/asks/${encodeURIComponent(askId)}/${action.status === 'answered' ? 'answer' : 'cancel'}`, 'POST',
    { story_id, branch_id, ...(action.status === 'answered' ? { answers: action.answers } : { reason: action.reason }) })

export type InteractiveAgentCommand = { commandId: string; targetOperationId: string; storyId: string; branchId?: string } & (
  | { type: 'follow_up'; input: { message: string; styleScenes?: string[]; attachments?: ChatAttachmentUpload[] } }
  | { type: 'steer_queued' | 'cancel_queued'; targetCommandId: string; reason?: string }
  | { type: 'abort' | 'suspend'; reason?: string }
)

export function submitInteractiveAgentCommand(cmd: InteractiveAgentCommand): Promise<AgentCommandReceipt> {
  const input = 'input' in cmd ? {
    message: cmd.input.message,
    ...(cmd.input.styleScenes?.length ? { style_scenes: cmd.input.styleScenes } : {}),
    ...(cmd.input.attachments?.length ? { attachments: cmd.input.attachments } : {}),
  } : undefined
  return sendJSON('/api/interactive/chat/commands', 'POST', {
    type: cmd.type, command_id: cmd.commandId, target_operation_id: cmd.targetOperationId, story_id: cmd.storyId,
    ...(cmd.branchId ? { branch_id: cmd.branchId } : {}),
    ...('targetCommandId' in cmd && cmd.targetCommandId ? { target_command_id: cmd.targetCommandId } : {}),
    ...(input ? { input } : {}),
    ...('reason' in cmd && cmd.reason ? { reason: cmd.reason } : {}),
  })
}

export const abandonInteractivePendingTurn = (story_id: string, branch_id: string, resume_interruption_id: string): Promise<{ ok: boolean }> =>
  sendJSON('/api/interactive/chat/commands', 'POST', { type: 'abandon_pending', story_id, branch_id, resume_interruption_id })

const chatQuery = (story_id: string, branch?: string, task_id?: string, after?: string) =>
  new URLSearchParams({ story_id, ...(branch ? { branch } : {}), ...(task_id ? { task_id } : {}), ...(after ? { after } : {}) }).toString()

export const getActiveInteractiveChat = (storyId: string, branchId?: string): Promise<ActiveInteractiveChat> =>
  requestJSON(`/api/interactive/chat/active?${chatQuery(storyId, branchId)}`)

export const recoverInteractiveAgentRuntime = ({ storyId, branchId, action }: { storyId: string; branchId?: string; action: AgentRuntimeRecoveryAction }): Promise<AgentRuntimeRecoveryReceipt> =>
  sendJSON('/api/interactive/chat/recovery', 'POST', { action, story_id: storyId, ...(branchId ? { branch: branchId } : {}) })

export function streamActiveInteractiveChat({ storyId, branchId, taskId, after, signal }: { storyId: string; branchId?: string; taskId?: string; after?: string; signal?: AbortSignal }): Promise<ReadableStream<TimelineStreamEvent>> {
  const id = taskId?.trim()
  if (!id) return Promise.reject(new Error('Cannot reconnect without an exact Agent stream task'))
  return openTimelineStream(`/api/interactive/chat/stream?${chatQuery(storyId, branchId, id, after)}`, SSE_RECONNECT_HEADER_TIMEOUT_MS, signal)
}

export const analyzeInteractiveContext = (input: { mode: 'story'; story_id: string; branch?: string; message: string; style_scenes?: string[] }): Promise<ContextAnalysis> =>
  sendJSON('/api/interactive/chat/context-analysis', 'POST', input)

const structuralCommandIDs = new Map<string, string>()
async function runStructuralCommand<T>(key: string, run: (commandId: string) => Promise<T>): Promise<T> {
  const commandId = structuralCommandIDs.get(key) ?? createAgentCommandID()
  structuralCommandIDs.set(key, commandId)
  try { const res = await run(commandId); structuralCommandIDs.delete(key); return res }
  catch (error) { if (isKnownAgentCommandOutcome(error)) structuralCommandIDs.delete(key); throw error }
}

export const compactInteractiveContext = (storyId: string, branch_id?: string): Promise<void> =>
  runStructuralCommand(`compact:${storyId}:${branch_id ?? ''}`, (command_id) => sendJSON(storyPath(storyId, '/context-compaction'), 'POST', { command_id, branch_id }, { timeoutMs: 0 }))

export const removeInteractiveContextCompaction = (storyId: string, branch?: string): Promise<boolean> =>
  runStructuralCommand(`remove:${storyId}:${branch ?? ''}`, async (command_id) =>
    Boolean((await requestJSON<{ removed?: boolean }>(storyPath(storyId, `/context-compaction/active?${new URLSearchParams({ command_id, ...(branch ? { branch } : {}) })}`), { method: 'DELETE' })).removed))
