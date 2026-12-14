import {
  agentViewAskInteraction,
  agentViewContent,
  agentViewNavigationAnchor,
  agentViewStableKey,
  agentViewToRenderMessage,
  buildAgentSubAgentTimelineGroups,
  isAgentRunMetadataView,
  isAgentSubAgentTimelineBridgeView,
  isAgentSubAgentTimelineView,
  isAgentTerminalExecutionSummaryView,
  isAgentTraceView,
  type AgentMessageView,
} from '@/lib/agent-message-view'
import { chatListItemRunID, type AgentChatListItem } from './AgentChatListRow'
import type { AgentTimelineAttachment } from './AgentMessageList'
import { buildSubAgentSummaryMessage } from './subagent-session'

export type AgentRunPresentationSection =
  | { active: boolean; key: string; kind: 'process'; views: AgentMessageView[] }
  | { key: string; kind: 'message'; view: AgentMessageView }

export interface AgentRunPresentation {
  key: string
  nextIndex: number
  runID: string
  sections: AgentRunPresentationSection[]
}

interface AgentProcessNode {
  view: AgentMessageView
  children: AgentProcessNode[]
}

function isVisibleMediaView(view: AgentMessageView) {
  return view.kind === 'interactive-image' || ((view.kind === 'tool' || view.kind === 'tool-result') && !isAgentTraceView(view))
}

function isRootRunView(view?: AgentMessageView) {
  return Boolean(view && !view.metadata.subagent && (view.kind === 'assistant' || isAgentTraceView(view) || isVisibleMediaView(view)))
}

/** Builds ordered process/prose sections for one contiguous root Agent cycle without mutating history. */
export function buildAgentRunPresentation(views: AgentMessageView[], startIndex: number, isStreaming: boolean): AgentRunPresentation | null {
  const first = views[startIndex]
  const runID = first?.metadata.run_id?.trim() || ''
  if (!runID || !isRootRunView(first)) return null
  const cycle = first.metadata.agent_cycle

  let settled = false
  for (let prev = startIndex - 1; prev >= 0; prev -= 1) {
    const view = views[prev]
    if (!isAgentRunMetadataView(view)) break
    if (view.metadata.run_id === runID && isAgentTerminalExecutionSummaryView(view)) settled = true
  }

  const runViews: AgentMessageView[] = []
  let nextIndex = startIndex
  while (nextIndex < views.length) {
    const view = views[nextIndex]
    if (isAgentRunMetadataView(view) && view.metadata.run_id === runID) {
      if (isAgentTerminalExecutionSummaryView(view)) settled = true
      nextIndex += 1
      continue
    }
    const subAgentBridge = isAgentSubAgentTimelineBridgeView(view, runViews)
    const viewCycle = view.metadata.agent_cycle
    if (!view.metadata.subagent && cycle !== undefined && viewCycle !== undefined && viewCycle !== cycle) break
    if ((view.metadata.run_id !== runID && !subAgentBridge) || (!isRootRunView(view) && !isAgentSubAgentTimelineView(view) && !subAgentBridge)) break
    runViews.push(view)
    nextIndex += 1
  }
  if (!runViews.length) return null

  const nextCycle = views[nextIndex]?.metadata.agent_cycle
  const active = !settled && !(nextCycle !== undefined && nextCycle !== cycle) && isStreaming
    && !views.slice(nextIndex).some((v) => !isAgentRunMetadataView(v) && (v.kind === 'user' || v.kind === 'clear'))

  let resultIndex = -1
  for (let i = runViews.length - 1; i >= 0; i -= 1) {
    const v = runViews[i]
    if (v.metadata.subagent || v.kind !== 'assistant' || !agentViewContent(v).trim()) continue
    if (v.metadata.display_phase === 'final' || v.metadata.display_phase === 'partial') { resultIndex = i; break }
    if (!active && resultIndex < 0) resultIndex = i
  }

  const sections: AgentRunPresentationSection[] = []
  const appendRunSections = (slice: AgentMessageView[], isActive: boolean) => {
    let processViews: AgentMessageView[] = []
    const flush = () => {
      if (!processViews.length) return
      sections.push({ active: isActive, key: `process-${agentViewStableKey(processViews[0])}`, kind: 'process', views: processViews })
      processViews = []
    }
    for (const view of slice) {
      if (!isVisibleMediaView(view)) { processViews.push(view); continue }
      flush()
      sections.push({ key: `message-${agentViewStableKey(view)}`, kind: 'message', view })
    }
    flush()
  }

  if (resultIndex >= 0) {
    appendRunSections(runViews.slice(0, resultIndex), false)
    sections.push({ key: `message-${agentViewStableKey(runViews[resultIndex])}`, kind: 'message', view: runViews[resultIndex] })
    appendRunSections(runViews.slice(resultIndex + 1), false)
  } else {
    appendRunSections(runViews, active)
  }

  return { key: `run-${runID}-${agentViewStableKey(runViews[0])}`, nextIndex, runID, sections }
}

function buildToolCallTree(views: AgentMessageView[]): AgentProcessNode[] {
  const nodes: AgentProcessNode[] = views.map((view) => ({ view, children: [] }))
  const toolIndexes = new Map<string, number>()
  nodes.forEach((node, index) => {
    if (node.view.kind === 'tool' && node.view.partId) toolIndexes.set(node.view.partId, index)
  })
  const roots: AgentProcessNode[] = []
  nodes.forEach((node, index) => {
    const parentIndex = node.view.metadata.parent_call_id ? toolIndexes.get(node.view.metadata.parent_call_id) : undefined
    if (parentIndex === undefined || parentIndex >= index) roots.push(node)
    else nodes[parentIndex].children.push(node)
  })
  return roots
}

export function buildAgentChatListItems({ views, isStreaming, activeRunId, isExecutionActive, visibleActivityContent, collapseTraceGroups, groupSubAgentTimeline, timelineAttachments, disclosures = {}, activeTraceDisplay = 'expanded' }: {
  views: AgentMessageView[]
  isStreaming: boolean
  activeRunId?: string
  isExecutionActive: boolean
  visibleActivityContent: string
  collapseTraceGroups: boolean
  groupSubAgentTimeline: boolean
  timelineAttachments: AgentTimelineAttachment[]
  disclosures?: Record<string, boolean>
  activeTraceDisplay?: 'expanded' | 'collapsed'
}): AgentChatListItem[] {
  const items: AgentChatListItem[] = []
  if (!isStreaming && views.every(isAgentRunMetadataView)) return [{ kind: 'empty', key: 'empty' }]
  const subAgentGroups = groupSubAgentTimeline ? buildAgentSubAgentTimelineGroups(views) : []
  const subAgentGroupsByStart = new Map(subAgentGroups.map((g) => [g.startIndex, g]))
  const groupedSubAgentIndexes = new Set(subAgentGroups.flatMap((g) => g.viewIndexes))

  function appendProcess(key: string, processViews: AgentMessageView[], active: boolean, sourceIndex: number, showTiming: boolean, owner?: { runId: string; navigationAnchor: string }) {
    const deferred = processViews.some((v) => v.metadata.execution_details_deferred)
    const running = !deferred && (active || processViews.some((v) => v.streaming || v.status === 'running'))
    const expanded = !deferred && (disclosures[key] ?? (running && activeTraceDisplay === 'expanded'))
    const runId = owner?.runId || processViews.findLast((v) => v.metadata.run_id)?.metadata.run_id || ''
    const navigationAnchor = owner?.navigationAnchor || processViews.map(agentViewNavigationAnchor).findLast(Boolean) || ''
    items.push({ kind: 'process', key, views: processViews, runId, running, expanded, showTiming, navigationAnchor })
    const appendNodes = (nodes: AgentProcessNode[], depth: number) => {
      const groups = groupSubAgentTimeline ? buildAgentSubAgentTimelineGroups(nodes.map((n) => n.view)) : []
      const byStart = new Map(groups.map((g) => [g.startIndex, g]))
      const grouped = new Set(groups.flatMap((g) => g.viewIndexes))
      nodes.forEach((node, index) => {
        const group = byStart.get(index)
        if (group) {
          const approval = group.views.find((v) => agentViewAskInteraction(v)?.status === 'pending')
          if (approval) items.push({ kind: 'message', key: `message-${agentViewStableKey(approval)}`, view: approval, sourceIndex, processKey: key, depth, ownerRunId: runId, navigationAnchor })
          else {
            const summary = buildSubAgentSummaryMessage(group.views)
            if (summary) items.push({ kind: 'legacy-message', key: `subagent-${group.key}`, message: summary, openView: group.views[0], sourceIndex, processKey: key, depth, ownerRunId: runId, navigationAnchor })
          }
          return
        }
        if (grouped.has(index)) return
        const view = node.view
        if (!(view.kind === 'reasoning' && !view.streaming && !agentViewContent(view).trim())) {
          items.push({ kind: 'message', key: agentMessageItemKey(view, sourceIndex), view, sourceIndex, processKey: key, depth, ownerRunId: runId, navigationAnchor })
        }
        appendNodes(node.children, depth + 1)
      })
    }
    const visibleViews = expanded ? processViews : processViews.filter((v) => agentViewAskInteraction(v)?.status === 'pending' || v.status === 'error')
    appendNodes(buildToolCallTree(visibleViews), 0)
  }

  for (let index = 0; index < views.length; index += 1) {
    const view = views[index]
    if (isAgentRunMetadataView(view)) continue
    const subAgentGroup = subAgentGroupsByStart.get(index)
    if (subAgentGroup) {
      const pendingApproval = subAgentGroup.views.find((item) => agentViewAskInteraction(item)?.status === 'pending')
      const approvalMessage = pendingApproval ? agentViewToRenderMessage(pendingApproval) : null
      if (pendingApproval && approvalMessage) {
        items.push({ kind: 'legacy-message', key: `subagent-approval-${subAgentGroup.key || index}`, message: approvalMessage, sourceIndex: index, openView: pendingApproval })
        continue
      }
      const summary = buildSubAgentSummaryMessage(subAgentGroup.views)
      if (summary) {
        items.push({ kind: 'legacy-message', key: `subagent-${subAgentGroup.key || index}`, message: summary, sourceIndex: index, openView: subAgentGroup.views[0] })
        continue
      }
    }
    if (groupedSubAgentIndexes.has(index)) continue
    if (collapseTraceGroups) {
      const run = buildAgentRunPresentation(views, index, isExecutionActive)
      if (run) {
        const owner = { runId: run.runID, navigationAnchor: run.sections.flatMap((s) => s.kind === 'process' ? s.views : [s.view]).map(agentViewNavigationAnchor).findLast(Boolean) || '' }
        const timedKey = (run.sections.find((s) => s.kind === 'process' && s.active) || run.sections.find((s) => s.kind === 'process'))?.key
        for (const section of run.sections) {
          if (section.kind === 'message') items.push({ kind: 'message', key: section.key, view: section.view, sourceIndex: index })
          else appendProcess(section.key, section.views, section.active, index, section.key === timedKey, owner)
        }
        const next = views[run.nextIndex]
        if (!isStreaming && !run.sections.some((s) => s.kind === 'process' && s.active)
          && !run.sections.some((s) => s.kind === 'message' && s.view.kind === 'assistant')
          && !(next?.kind === 'error' && next.metadata.run_id === run.runID)) {
          items.push({ kind: 'run-actions', key: `${run.key}-actions`, runId: run.runID })
        }
        index = run.nextIndex - 1
        continue
      }
      if (isAgentTraceView(view)) {
        const traceViews: AgentMessageView[] = []
        let nextIndex = index
        while (nextIndex < views.length && isAgentTraceView(views[nextIndex])) { traceViews.push(views[nextIndex]); nextIndex += 1 }
        const activeStreamingTrace = isExecutionActive && !views.slice(nextIndex).some((v) => !isAgentRunMetadataView(v) && (v.kind === 'user' || (v.kind === 'assistant' && Boolean(agentViewContent(v).trim()))))
        appendProcess(`trace-${agentViewStableKey(traceViews[0]) || index}`, traceViews, activeStreamingTrace, index, true)
        index = nextIndex - 1
        continue
      }
    }
    if (view.kind === 'clear') {
      items.push({ kind: 'clear', key: agentMessageItemKey(view, index), createdAt: (typeof view.data.created_at === 'string' ? view.data.created_at : '') || view.metadata.created_at })
      continue
    }
    items.push({ kind: 'message', key: agentMessageItemKey(view, index), view, sourceIndex: index })
  }

  for (const attachment of timelineAttachments) {
    const runId = attachment.runId.trim()
    if (!runId) continue
    let insertAt = -1
    for (let i = items.length - 1; i >= 0; i -= 1) {
      if (chatListItemRunID(items[i]) === runId) { insertAt = i + 1; break }
    }
    if (insertAt < 0) continue
    while (insertAt < items.length && items[insertAt]?.kind === 'attachment') insertAt += 1
    items.splice(insertAt, 0, { kind: 'attachment', key: `attachment-${attachment.id}`, runId, content: attachment.content })
  }

  if (isStreaming) {
    if (visibleActivityContent) {
      items.push({
        kind: 'activity',
        key: `activity-${visibleActivityContent.length}`,
        content: visibleActivityContent,
        runId: activeRunId && !items.some((item) => chatListItemRunID(item) === activeRunId) ? activeRunId : undefined,
      })
    } else if (!views.length) {
      items.push({ kind: 'typing', key: 'typing' })
    }
  }
  return items
}

function agentMessageItemKey(view: AgentMessageView, index: number) {
  const prefix = view.kind === 'clear' ? 'clear' : 'message'
  const stableKey = agentViewStableKey(view)
  return stableKey ? `${prefix}-${stableKey}` : view.metadata.created_at ? `${prefix}-${view.metadata.created_at}-${index}` : `${prefix}-${index}`
}
