import {
  agentViewContent,
  agentViewStableKey,
  isAgentSubAgentTimelineBridgeView,
  isAgentSubAgentTimelineView,
  isAgentRunMetadataView,
  isAgentTerminalExecutionSummaryView,
  isAgentTraceView,
  type AgentMessageView,
} from '@/lib/agent-message-view'

/** Display-only projection for one contiguous root Agent cycle. */
export interface AgentRunPresentation {
  key: string
  nextIndex: number
  runID: string
  sections: AgentRunPresentationSection[]
}

export type AgentRunPresentationSection =
  | { active: boolean; key: string; kind: 'process'; views: AgentMessageView[] }
  | { key: string; kind: 'message'; view: AgentMessageView }

/**
 * Builds stable ordered process/prose sections without changing persisted
 * history. A run keeps one process before its terminal result in both active
 * and completed states; the list projects its inner progress segments into individual virtual rows.
 */
export function buildAgentRunPresentation(
  views: AgentMessageView[],
  startIndex: number,
  isStreaming: boolean,
): AgentRunPresentation | null {
  const first = views[startIndex]
  const runID = first?.metadata.run_id?.trim() || ''
  if (!runID || !isRootRunView(first)) return null
  const cycle = first.metadata.agent_cycle

  const runViews: AgentMessageView[] = []
  let settled = false
  // Live execution_summary items are created at cycle start and updated in place
  // when the run finishes, so they may sit immediately before the first run view.
  for (let prev = startIndex - 1; prev >= 0; prev -= 1) {
    const view = views[prev]
    if (!isAgentRunMetadataView(view)) break
    if (view.metadata.run_id === runID && isAgentTerminalExecutionSummaryView(view)) settled = true
  }
  let nextIndex = startIndex
  while (nextIndex < views.length) {
    const view = views[nextIndex]
    if (isAgentRunMetadataView(view) && view.metadata.run_id === runID) {
      if (isAgentTerminalExecutionSummaryView(view)) settled = true
      nextIndex += 1
      continue
    }
    const subAgentBridge = isAgentSubAgentTimelineBridgeView(view, runViews)
    // Follow Up keeps the Run identity while beginning an independent reply.
    // Child journals have their own cycle counter; only root cycles divide it.
    const viewCycle = view.metadata.agent_cycle
    if (!view.metadata.subagent && cycle !== undefined && viewCycle !== undefined && viewCycle !== cycle) break
    if (
      (view.metadata.run_id !== runID && !subAgentBridge) ||
      (!isRootRunView(view) && !isAgentSubAgentTimelineView(view) && !subAgentBridge)
    ) break
    runViews.push(view)
    nextIndex += 1
  }
  if (runViews.length === 0) return null

  const nextCycle = views[nextIndex]?.metadata.agent_cycle
  const cycleCompleted = nextCycle !== undefined && nextCycle !== cycle
  const active = !settled && !cycleCompleted && isActiveRunSlice(views, nextIndex, isStreaming)
  const resultIndex = selectTerminalResultIndex(runViews, active)

  return {
    key: `run-${runID}-${agentViewStableKey(runViews[0])}`,
    nextIndex,
    runID,
    sections: resultIndex >= 0
      ? buildTerminalSections(runViews, resultIndex)
      : buildProcessSections(runViews, active),
  }
}

function isRootRunView(view?: AgentMessageView) {
  if (!view || view.metadata.subagent) return false
  return view.kind === 'assistant' || isAgentTraceView(view) || isVisibleMediaView(view)
}

function selectTerminalResultIndex(views: AgentMessageView[], active: boolean) {
  for (let index = views.length - 1; index >= 0; index -= 1) {
    const view = views[index]
    if (view.metadata.subagent || view.kind !== 'assistant' || !agentViewContent(view).trim()) continue
    if (view.metadata.display_phase === 'final' || view.metadata.display_phase === 'partial') return index
  }

  if (active) return -1

  for (let index = views.length - 1; index >= 0; index -= 1) {
    const view = views[index]
    if (view.metadata.subagent || view.kind !== 'assistant' || !agentViewContent(view).trim()) continue
    return index
  }
  return -1
}

// Active and completed runs intentionally share the same process boundary. A
// completion event must not reset that boundary or rebuild the visible
// timeline from several sibling disclosures into a different structure.
function buildProcessSections(views: AgentMessageView[], active: boolean): AgentRunPresentationSection[] {
  const sections: AgentRunPresentationSection[] = []
  appendRunSections(sections, views, active)
  return sections
}

// Once the terminal prose is known, aggregate all earlier progress into one
// disclosure while preserving post-result trace after the prose. Game emits
// state/choice submission tools after its narrative, so moving those tools
// ahead of the narrative would make the completed timeline non-chronological.
function buildTerminalSections(views: AgentMessageView[], resultIndex: number): AgentRunPresentationSection[] {
  const sections: AgentRunPresentationSection[] = []
  appendRunSections(sections, views.slice(0, resultIndex), false)
  const resultView = views[resultIndex]
  sections.push({
    key: `message-${agentViewStableKey(resultView)}`,
    kind: 'message',
    view: resultView,
  })
  appendRunSections(sections, views.slice(resultIndex + 1), false)
  return sections
}

function appendRunSections(
  sections: AgentRunPresentationSection[],
  views: AgentMessageView[],
  active: boolean,
) {
  let processViews: AgentMessageView[] = []
  const flushProcess = () => {
    if (processViews.length === 0) return
    sections.push({
      active,
      key: `process-${agentViewStableKey(processViews[0])}`,
      kind: 'process',
      views: processViews,
    })
    processViews = []
  }
  for (const view of views) {
    if (!isVisibleMediaView(view)) {
      processViews.push(view)
      continue
    }
    flushProcess()
    sections.push({
      key: `message-${agentViewStableKey(view)}`,
      kind: 'message',
      view,
    })
  }
  flushProcess()
}

function isVisibleMediaView(view: AgentMessageView) {
  return view.kind === 'interactive-image' ||
    ((view.kind === 'tool' || view.kind === 'tool-result') && !isAgentTraceView(view))
}

function isActiveRunSlice(views: AgentMessageView[], afterRunIndex: number, isStreaming: boolean) {
  if (!isStreaming) return false
  for (let index = afterRunIndex; index < views.length; index += 1) {
    const view = views[index]
    if (isAgentRunMetadataView(view)) continue
    if (view.kind === 'user' || view.kind === 'clear') return false
  }
  return true
}
