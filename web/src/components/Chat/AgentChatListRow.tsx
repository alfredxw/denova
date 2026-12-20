import { memo, useCallback, useEffect, useLayoutEffect, useState, type CSSProperties, type ReactNode, type RefCallback, type RefObject } from 'react'
import { ChevronRight, LoaderCircle } from 'lucide-react'
import { motion, useReducedMotionConfig } from 'motion/react'
import { useTranslation } from 'react-i18next'
import { Collapsible, CollapsibleTrigger } from '@/components/ui/collapsible'
import { useMotionIntensity } from '@/features/motion/motion-preferences'
import { novaEase } from '@/features/motion/motion-tokens'
import {
  agentSubAgentSessionKey,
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
  type AgentExecutionTiming,
  type AgentMessageView,
  type AgentPartRef,
} from '@/lib/agent-message-view'
import type { AgentAskAnswer, AgentAskResolution, ChapterIllustration, ChatMessage } from '@/lib/api'
import { cn } from '@/lib/utils'
import type { AgentTimelineAttachment } from './MessageList'
import { AgentActivityShimmer, MessageItem, type AssistantMessagePresentation } from './MessageItem'
import { VirtualizedMessageRow, useVirtualizedMessageState } from './VirtualizedMessageState'
import { AgentRunActions, buildSubAgentSummaryMessage, subAgentSessionKey } from './message-metadata'

export type AgentChatListItem =
  | { kind: 'empty'; key: string }
  | { kind: 'typing'; key: string }
  | { kind: 'activity'; key: string; content: string; runId?: string }
  | { kind: 'clear'; key: string; createdAt?: string }
  | { kind: 'message'; key: string; view: AgentMessageView; sourceIndex: number; processKey?: string; depth?: number; ownerRunId?: string; navigationAnchor?: string }
  | { kind: 'legacy-message'; key: string; message: ChatMessage; sourceIndex: number; openView?: AgentMessageView; processKey?: string; depth?: number; ownerRunId?: string; navigationAnchor?: string }
  | { kind: 'process'; key: string; views: AgentMessageView[]; runId: string; running: boolean; expanded: boolean; showTiming: boolean; navigationAnchor: string }
  | { kind: 'run-actions'; key: string; runId: string }
  | { kind: 'attachment'; key: string; runId: string; content: ReactNode }

export interface AgentChatMessageActions {
  canMutateMessage?: (view: AgentMessageView) => boolean
  onEditMessage?: (view: AgentMessageView) => void
  onEditAssistantReply?: (view: AgentMessageView) => void
  onCreateBranch?: (view: AgentMessageView) => void
  onRegenerateMessage?: (view: AgentMessageView) => void
  onSwitchMessageVersion?: (view: AgentMessageView, direction: -1 | 1) => void
  onOpenSubAgentSession?: (view: AgentMessageView) => void
  onInsertIllustration?: (illustration: ChapterIllustration) => void
  onReadAloud?: (message: AgentMessageView) => void
  onGenerateInteractiveImage?: (view: AgentMessageView) => void
  onCancelInteractiveImage?: (view: AgentMessageView) => void
  generatingInteractiveImageTurnId?: string
  activeSubAgentSessionKey?: string
  onApprovePlan?: (ref: AgentPartRef) => void
  onContinuePlan?: (view: AgentMessageView) => void
  onExitPlanMode?: () => void
  onResolveAsk?: (view: AgentMessageView, action: { status: 'answered'; answers: AgentAskAnswer[] } | { status: 'cancelled' }) => Promise<AgentAskResolution>
  onInteractiveCardLayoutChange?: (element?: HTMLElement) => void
}

export type AgentRunPresentationSection =
  | { active: boolean; key: string; kind: 'process'; views: AgentMessageView[] }
  | { key: string; kind: 'message'; view: AgentMessageView }

export interface AgentRunPresentation {
  key: string
  nextIndex: number
  runID: string
  sections: AgentRunPresentationSection[]
}

const isVisibleMediaView = (v: AgentMessageView) =>
  v.kind === 'interactive-image' || ((v.kind === 'tool' || v.kind === 'tool-result') && !isAgentTraceView(v))
const isRootRunView = (v?: AgentMessageView) =>
  Boolean(v && !v.metadata.subagent && (v.kind === 'assistant' || isAgentTraceView(v) || isVisibleMediaView(v)))

/** Builds ordered process/prose sections for one contiguous root Agent cycle without mutating history. */
export function buildAgentRunPresentation(views: AgentMessageView[], startIndex: number, isStreaming: boolean): AgentRunPresentation | null {
  const first = views[startIndex]
  const runID = first?.metadata.run_id?.trim() || ''
  if (!runID || !isRootRunView(first)) return null
  const cycle = first.metadata.agent_cycle

  let settled = false
  for (let prev = startIndex - 1; prev >= 0 && isAgentRunMetadataView(views[prev]); prev -= 1) {
    if (views[prev].metadata.run_id === runID && isAgentTerminalExecutionSummaryView(views[prev])) settled = true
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
    const bridge = isAgentSubAgentTimelineBridgeView(view, runViews)
    if (!view.metadata.subagent && cycle !== undefined && view.metadata.agent_cycle !== undefined && view.metadata.agent_cycle !== cycle) break
    if ((view.metadata.run_id !== runID && !bridge) || (!isRootRunView(view) && !isAgentSubAgentTimelineView(view) && !bridge)) break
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
      if (processViews.length) {
        sections.push({ active: isActive, key: `process-${agentViewStableKey(processViews[0])}`, kind: 'process', views: processViews })
        processViews = []
      }
    }
    for (const view of slice) {
      if (!isVisibleMediaView(view)) processViews.push(view)
      else { flush(); sections.push({ key: `message-${agentViewStableKey(view)}`, kind: 'message', view }) }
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

interface AgentProcessNode { view: AgentMessageView; children: AgentProcessNode[] }

function buildToolCallTree(views: AgentMessageView[]): AgentProcessNode[] {
  const nodes: AgentProcessNode[] = views.map((view) => ({ view, children: [] }))
  const toolIdx = new Map<string, number>()
  nodes.forEach((n, i) => { if (n.view.kind === 'tool' && n.view.partId) toolIdx.set(n.view.partId, i) })
  const roots: AgentProcessNode[] = []
  nodes.forEach((n, i) => {
    const parent = n.view.metadata.parent_call_id ? toolIdx.get(n.view.metadata.parent_call_id) : undefined
    if (parent === undefined || parent >= i) roots.push(n)
    else nodes[parent].children.push(n)
  })
  return roots
}

function agentMessageItemKey(view: AgentMessageView, index: number) {
  const prefix = view.kind === 'clear' ? 'clear' : 'message'
  const stableKey = agentViewStableKey(view)
  return stableKey ? `${prefix}-${stableKey}` : view.metadata.created_at ? `${prefix}-${view.metadata.created_at}-${index}` : `${prefix}-${index}`
}

/** Only a prose tail gets the large streaming runway; a history/compaction card does not. */
export function tailItemReservesStreamingSpace(items: AgentChatListItem[]): boolean {
  const last = [...items].reverse().find(item => item.kind !== 'activity' && item.kind !== 'typing')
  if (!last) return true
  if (last.kind === 'message') return last.view.kind !== 'context-compaction'
  if (last.kind === 'legacy-message') return last.message.role !== 'context_compaction'
  return true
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
  if (!isStreaming && views.every(isAgentRunMetadataView)) return [{ kind: 'empty', key: 'empty' }]
  const items: AgentChatListItem[] = []
  const subAgentGroups = groupSubAgentTimeline ? buildAgentSubAgentTimelineGroups(views) : []
  const subAgentByStart = new Map(subAgentGroups.map((g) => [g.startIndex, g]))
  const groupedSubAgentIdx = new Set(subAgentGroups.flatMap((g) => g.viewIndexes))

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
        const v = node.view
        if (!(v.kind === 'reasoning' && !v.streaming && !agentViewContent(v).trim())) {
          items.push({ kind: 'message', key: agentMessageItemKey(v, sourceIndex), view: v, sourceIndex, processKey: key, depth, ownerRunId: runId, navigationAnchor })
        }
        appendNodes(node.children, depth + 1)
      })
    }
    appendNodes(buildToolCallTree(expanded ? processViews : processViews.filter((v) => agentViewAskInteraction(v)?.status === 'pending' || v.status === 'error')), 0)
  }

  for (let i = 0; i < views.length; i += 1) {
    const view = views[i]
    if (isAgentRunMetadataView(view)) continue
    const subGroup = subAgentByStart.get(i)
    if (subGroup) {
      const pendingApproval = subGroup.views.find((v) => agentViewAskInteraction(v)?.status === 'pending')
      const approvalMsg = pendingApproval ? agentViewToRenderMessage(pendingApproval) : null
      if (pendingApproval && approvalMsg) {
        items.push({ kind: 'legacy-message', key: `subagent-approval-${subGroup.key || i}`, message: approvalMsg, sourceIndex: i, openView: pendingApproval })
        continue
      }
      const summary = buildSubAgentSummaryMessage(subGroup.views)
      if (summary) {
        items.push({ kind: 'legacy-message', key: `subagent-${subGroup.key || i}`, message: summary, sourceIndex: i, openView: subGroup.views[0] })
        continue
      }
    }
    if (groupedSubAgentIdx.has(i)) continue
    if (collapseTraceGroups) {
      const run = buildAgentRunPresentation(views, i, isExecutionActive)
      if (run) {
        const owner = { runId: run.runID, navigationAnchor: run.sections.flatMap((s) => s.kind === 'process' ? s.views : [s.view]).map(agentViewNavigationAnchor).findLast(Boolean) || '' }
        const timedKey = (run.sections.find((s) => s.kind === 'process' && s.active) || run.sections.find((s) => s.kind === 'process'))?.key
        for (const s of run.sections) {
          if (s.kind === 'message') items.push({ kind: 'message', key: s.key, view: s.view, sourceIndex: i })
          else appendProcess(s.key, s.views, s.active, i, s.key === timedKey, owner)
        }
        const next = views[run.nextIndex]
        if (!isStreaming && !run.sections.some((s) => s.kind === 'process' && s.active)
          && !run.sections.some((s) => s.kind === 'message' && s.view.kind === 'assistant')
          && !(next?.kind === 'error' && next.metadata.run_id === run.runID)) {
          items.push({ kind: 'run-actions', key: `${run.key}-actions`, runId: run.runID })
        }
        i = run.nextIndex - 1
        continue
      }
      if (isAgentTraceView(view)) {
        const traceViews: AgentMessageView[] = []
        let nextIndex = i
        while (nextIndex < views.length && isAgentTraceView(views[nextIndex])) { traceViews.push(views[nextIndex]); nextIndex += 1 }
        const activeTrace = isExecutionActive && !views.slice(nextIndex).some((v) => !isAgentRunMetadataView(v) && (v.kind === 'user' || (v.kind === 'assistant' && Boolean(agentViewContent(v).trim()))))
        appendProcess(`trace-${agentViewStableKey(traceViews[0]) || i}`, traceViews, activeTrace, i, true)
        i = nextIndex - 1
        continue
      }
    }
    if (view.kind === 'clear') {
      items.push({ kind: 'clear', key: agentMessageItemKey(view, i), createdAt: (typeof view.data.created_at === 'string' ? view.data.created_at : '') || view.metadata.created_at })
      continue
    }
    items.push({ kind: 'message', key: agentMessageItemKey(view, i), view, sourceIndex: i })
  }

  for (const attachment of timelineAttachments) {
    const runId = attachment.runId.trim()
    if (!runId) continue
    let insertAt = -1
    for (let i = items.length - 1; i >= 0; i -= 1) if (chatListItemRunID(items[i]) === runId) { insertAt = i + 1; break }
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

function sameLegacySummaryMessage(a: ChatMessage, b: ChatMessage): boolean {
  return a === b || (
    a.id === b.id
    && a.role === b.role
    && a.content === b.content
    && a.streaming === b.streaming
    && ('status' in a ? a.status : undefined) === ('status' in b ? b.status : undefined)
    && a.run_id === b.run_id
    && a.subagent_status === b.subagent_status
    && a.subagent_session_id === b.subagent_session_id
    && a.agent_name === b.agent_name
    && a.subagent_type === b.subagent_type
    && ('ask' in a ? a.ask : undefined) === ('ask' in b ? b.ask : undefined)
  )
}

function sameAgentChatListItem(a: AgentChatListItem, b: AgentChatListItem): boolean {
  if (a === b) return true
  if (a.kind !== b.kind || a.key !== b.key) return false
  switch (a.kind) {
    case 'empty':
    case 'typing':
      return true
    case 'activity':
      return b.kind === 'activity' && a.content === b.content && a.runId === b.runId
    case 'clear':
      return b.kind === 'clear' && a.createdAt === b.createdAt
    case 'run-actions':
      return b.kind === 'run-actions' && a.runId === b.runId
    case 'attachment':
      return b.kind === 'attachment' && a.runId === b.runId && a.content === b.content
    case 'message':
      return b.kind === 'message'
        && a.view === b.view
        && a.sourceIndex === b.sourceIndex
        && a.processKey === b.processKey
        && a.depth === b.depth
        && a.ownerRunId === b.ownerRunId
        && a.navigationAnchor === b.navigationAnchor
    case 'legacy-message':
      return b.kind === 'legacy-message'
        && a.openView === b.openView
        && a.sourceIndex === b.sourceIndex
        && a.processKey === b.processKey
        && a.depth === b.depth
        && a.ownerRunId === b.ownerRunId
        && a.navigationAnchor === b.navigationAnchor
        && sameLegacySummaryMessage(a.message, b.message)
    case 'process':
      return b.kind === 'process'
        && a.runId === b.runId
        && a.running === b.running
        && a.expanded === b.expanded
        && a.showTiming === b.showTiming
        && a.navigationAnchor === b.navigationAnchor
        && a.views.length === b.views.length
        && a.views.every((v, idx) => v === b.views[idx])
  }
}

/** Preserves unchanged row object references across streaming updates so memo(AgentChatListRow) skips untouched rows. */
export function shareAgentChatListItems(previous: AgentChatListItem[], next: AgentChatListItem[]): AgentChatListItem[] {
  if (!previous.length) return next
  const byKey = new Map<string, AgentChatListItem>()
  for (const item of previous) byKey.set(item.key, item)
  let changed = previous.length !== next.length
  const shared = next.map((item, idx) => {
    const prev = previous[idx]?.key === item.key ? previous[idx] : byKey.get(item.key)
    const resolved = prev && sameAgentChatListItem(prev, item) ? prev : item
    if (resolved !== previous[idx]) changed = true
    return resolved
  })
  return changed ? shared : previous
}

const AgentMessageItem = memo(function AgentMessageItem({ projectId, view, assistantPresentation, highlightDialogue = false, messageStyle, subAgentPresentation = 'card', isStreaming, canMutate: explicitCanMutate, actionsRef, activeSubAgentSessionKey, generatingInteractiveImageTurnId, hasEditMessage, hasEditAssistantReply, hasCreateBranch, hasRegenerateMessage, hasSwitchMessageVersion, hasOpenSubAgentSession, hasInsertIllustration, hasReadAloud, hasGenerateInteractiveImage, hasCancelInteractiveImage, hasApprovePlan, hasContinuePlan, hasExitPlanMode, hasResolveAsk, hasInteractiveCardLayoutChange }: {
  projectId?: string; view: AgentMessageView; assistantPresentation?: AssistantMessagePresentation; highlightDialogue?: boolean
  messageStyle?: CSSProperties; subAgentPresentation?: 'card' | 'content'; isStreaming: boolean; canMutate?: boolean
  actionsRef: RefObject<AgentChatMessageActions>; activeSubAgentSessionKey?: string; generatingInteractiveImageTurnId?: string
  hasEditMessage: boolean; hasEditAssistantReply: boolean; hasCreateBranch: boolean; hasRegenerateMessage: boolean
  hasSwitchMessageVersion: boolean; hasOpenSubAgentSession: boolean; hasInsertIllustration: boolean; hasReadAloud: boolean
  hasGenerateInteractiveImage: boolean; hasCancelInteractiveImage: boolean; hasApprovePlan: boolean; hasContinuePlan: boolean; hasExitPlanMode: boolean
  hasResolveAsk: boolean; hasInteractiveCardLayoutChange: boolean
}) {
  const message = agentViewToRenderMessage(view)
  const canMutate = explicitCanMutate ?? (!isStreaming && actionsRef.current.canMutateMessage?.(view) !== false)

  const onEdit = useCallback(() => { actionsRef.current.onEditMessage?.(view) }, [actionsRef, view])
  const onEditAssistantReply = useCallback(() => { actionsRef.current.onEditAssistantReply?.(view) }, [actionsRef, view])
  const onCreateBranch = useCallback(() => { actionsRef.current.onCreateBranch?.(view) }, [actionsRef, view])
  const onRegenerate = useCallback(() => { actionsRef.current.onRegenerateMessage?.(view) }, [actionsRef, view])
  const onSwitchVersion = useCallback((_m: ChatMessage, dir: -1 | 1) => { actionsRef.current.onSwitchMessageVersion?.(view, dir) }, [actionsRef, view])
  const openSubAgent = useCallback((opened: ChatMessage) => {
    const sessionKey = subAgentSessionKey(opened)
    if (sessionKey) actionsRef.current.onOpenSubAgentSession?.({ ...view, metadata: { ...view.metadata, subagent: true, subagent_session_id: sessionKey } })
  }, [actionsRef, view])
  const onInsertIllustration = useCallback((ill: ChapterIllustration) => { actionsRef.current.onInsertIllustration?.(ill) }, [actionsRef])
  const onReadAloud = useCallback(() => { actionsRef.current.onReadAloud?.(view) }, [actionsRef, view])
  const onGenerateInteractiveImage = useCallback(() => { actionsRef.current.onGenerateInteractiveImage?.(view) }, [actionsRef, view])
  const onCancelInteractiveImage = useCallback(() => { actionsRef.current.onCancelInteractiveImage?.(view) }, [actionsRef, view])
  const onApprovePlan = useCallback(() => { actionsRef.current.onApprovePlan?.(view.ref) }, [actionsRef, view.ref])
  const onContinuePlan = useCallback(() => { actionsRef.current.onContinuePlan?.(view) }, [actionsRef, view])
  const onExitPlanMode = useCallback(() => { actionsRef.current.onExitPlanMode?.() }, [actionsRef])
  const onInteractiveCardLayoutChange = useCallback((el?: HTMLElement) => { actionsRef.current.onInteractiveCardLayoutChange?.(el) }, [actionsRef])
  const onResolveAsk = useCallback((_m: ChatMessage, action: Parameters<NonNullable<AgentChatMessageActions['onResolveAsk']>>[1]) =>
    actionsRef.current.onResolveAsk!(view, action), [actionsRef, view])

  if (!message) return null
  return (
    <MessageItem
      projectId={projectId}
      message={message}
      assistantPresentation={assistantPresentation}
      highlightDialogue={highlightDialogue}
      messageStyle={messageStyle}
      onEdit={canMutate && hasEditMessage ? onEdit : undefined}
      onEditAssistantReply={canMutate && hasEditAssistantReply ? onEditAssistantReply : undefined}
      onCreateBranch={!isStreaming && hasCreateBranch ? onCreateBranch : undefined}
      onRegenerate={canMutate && hasRegenerateMessage ? onRegenerate : undefined}
      onSwitchVersion={!isStreaming && hasSwitchMessageVersion ? onSwitchVersion : undefined}
      onOpenSubAgentSession={hasOpenSubAgentSession ? openSubAgent : undefined}
      onInsertIllustration={hasInsertIllustration ? onInsertIllustration : undefined}
      onReadAloud={hasReadAloud ? onReadAloud : undefined}
      onGenerateInteractiveImage={!isStreaming && hasGenerateInteractiveImage ? onGenerateInteractiveImage : undefined}
      onCancelInteractiveImage={hasCancelInteractiveImage ? onCancelInteractiveImage : undefined}
      generatingInteractiveImageTurnId={generatingInteractiveImageTurnId}
      activeSubAgentSessionKey={activeSubAgentSessionKey}
      subAgentPresentation={subAgentPresentation}
      onApprovePlan={!isStreaming && hasApprovePlan ? onApprovePlan : undefined}
      onContinuePlan={!isStreaming && hasContinuePlan ? onContinuePlan : undefined}
      onExitPlanMode={!isStreaming && hasExitPlanMode ? onExitPlanMode : undefined}
      onInteractiveCardLayoutChange={hasInteractiveCardLayoutChange ? onInteractiveCardLayoutChange : undefined}
      onResolveAsk={hasResolveAsk ? onResolveAsk : undefined}
    />
  )
})

const AgentExecutionProcess = memo(function AgentExecutionProcess({ views, running, expanded, onExpandedChange, timing }: {
  views: AgentMessageView[]; running: boolean; expanded: boolean; onExpandedChange: (expanded: boolean) => void | Promise<void>; timing?: AgentExecutionTiming
}) {
  const { t } = useTranslation()
  const [loading, setLoading] = useState(false)
  const [failed, setFailed] = useState(false)
  const [, refresh] = useState(0)
  const hasFinalDuration = timing?.durationMS !== undefined && Number.isFinite(timing.durationMS) && timing.durationMS >= 0
  const hasLiveStart = running && timing?.startedAtMS !== undefined && Number.isFinite(timing.startedAtMS)

  useEffect(() => {
    if (hasFinalDuration || !hasLiveStart) return undefined
    const interval = window.setInterval(() => refresh((v) => v + 1), 1_000)
    return () => window.clearInterval(interval)
  }, [hasFinalDuration, hasLiveStart, timing?.startedAtMS])

  const durationMs = hasFinalDuration ? (timing.durationMS as number) : hasLiveStart ? Math.max(0, Date.now() - (timing?.startedAtMS as number)) : -1
  const totalSec = durationMs >= 0 ? Math.floor(durationMs / 1_000) : -1
  const totalMin = totalSec >= 0 ? Math.floor(totalSec / 60) : 0
  const duration = totalSec < 0 ? '' : totalMin === 0 ? `${totalSec}s` : totalMin < 60 ? `${totalMin}m${totalSec % 60}s` : `${Math.floor(totalMin / 60)}h${totalMin % 60}m${totalSec % 60}s`

  const changeExpanded = async (next: boolean) => {
    setLoading(true); setFailed(false)
    try { await onExpandedChange(next) } catch (err) { console.error('[agent-execution] load execution details failed', err); setFailed(true) } finally { setLoading(false) }
  }

  const progressCount = views.filter((v) => !v.metadata.subagent && v.kind === 'assistant' && agentViewContent(v).trim()).length
  const toolCount = views.filter((v) => v.kind === 'tool').length
  const subAgentCount = new Set(views.filter(isAgentSubAgentTimelineView).map(agentSubAgentSessionKey)).size
  const label = [
    running ? t('chat.trace.executing') : t('chat.trace.execution'),
    progressCount > 0 ? t('chat.trace.progressUpdates', { count: progressCount }) : '',
    toolCount > 0 ? t('chat.trace.toolCalls', { count: toolCount }) : '',
    subAgentCount > 0 ? t('chat.subagent.label') : '',
  ].filter(Boolean).join(' · ')

  return (
    <div className="flex justify-start" data-agent-execution-process>
      <Collapsible open={expanded} onOpenChange={(next) => void changeExpanded(next)} className="w-full">
        <CollapsibleTrigger type="button" aria-controls={undefined} disabled={loading} aria-busy={loading} className="group flex w-full min-w-0 flex-wrap items-center gap-1 py-1 text-left text-xs text-[var(--nova-text-muted)] transition-colors hover:text-[var(--nova-text)]">
          {running && <span aria-hidden="true" className="size-1.5 animate-pulse rounded-full bg-[var(--nova-text-muted)]" />}
          <span>{label}</span>
          {loading && <LoaderCircle aria-label={t('common.loading')} className="size-3 animate-spin" />}
          {failed && <span role="alert">{t('chat.history.loadExecutionFailed')}</span>}
          {duration && <><span aria-hidden="true">·</span><span className="font-mono tabular-nums">{duration}</span></>}
          <ChevronRight aria-hidden="true" data-agent-execution-toggle-icon className={`size-3 opacity-60 transition-[transform,opacity] duration-[var(--nova-motion-fast)] ease-[var(--nova-panel-motion-ease)] group-hover:opacity-100 ${expanded ? 'rotate-90' : ''}`} />
        </CollapsibleTrigger>
      </Collapsible>
    </div>
  )
})

const EMPTY_ACTIONS_REF: RefObject<AgentChatMessageActions> = { current: {} }

export const AgentChatListRow = memo(function AgentChatListRow(props: {
  projectId?: string; item: AgentChatListItem; isLast?: boolean; continuesTrace?: boolean; timing?: AgentExecutionTiming
  canMutate?: boolean; animateEnter?: boolean; animateAttachment?: boolean; isStreaming: boolean; tailFollowActive: boolean
  onProcessExpandedChange?: (key: string, expanded: boolean, navigationAnchor: string) => void | Promise<void>
  subAgentPresentation: 'card' | 'content'; highlightDialogue: boolean; messageStyle?: CSSProperties
  contentClassName?: string; streamingRowRef?: RefCallback<HTMLDivElement>; syncStreamingTailLayout?: () => void
  actionsRef?: RefObject<AgentChatMessageActions>; activeSubAgentSessionKey?: string; generatingInteractiveImageTurnId?: string
  hasEditMessage?: boolean; hasEditAssistantReply?: boolean; hasCreateBranch?: boolean; hasRegenerateMessage?: boolean
  hasSwitchMessageVersion?: boolean; hasOpenSubAgentSession?: boolean; hasInsertIllustration?: boolean; hasReadAloud?: boolean
  hasGenerateInteractiveImage?: boolean; hasCancelInteractiveImage?: boolean; hasApprovePlan?: boolean; hasContinuePlan?: boolean; hasExitPlanMode?: boolean
  hasResolveAsk?: boolean; hasInteractiveCardLayoutChange?: boolean
}) {
  const {
    projectId, item, isLast = false, continuesTrace = false, timing, canMutate, animateEnter = false, animateAttachment = false, isStreaming, tailFollowActive,
    onProcessExpandedChange, subAgentPresentation, highlightDialogue, messageStyle, contentClassName, streamingRowRef,
    syncStreamingTailLayout, actionsRef = EMPTY_ACTIONS_REF, activeSubAgentSessionKey, generatingInteractiveImageTurnId,
    hasEditMessage = false, hasEditAssistantReply = false, hasCreateBranch = false, hasRegenerateMessage = false,
    hasSwitchMessageVersion = false, hasOpenSubAgentSession = false, hasInsertIllustration = false, hasReadAloud = false,
    hasGenerateInteractiveImage = false, hasCancelInteractiveImage = false, hasApprovePlan = false, hasContinuePlan = false, hasExitPlanMode = false,
    hasResolveAsk = false, hasInteractiveCardLayoutChange = false,
  } = props
  const { t } = useTranslation()

  useLayoutEffect(() => {
    if (isLast && tailFollowActive) syncStreamingTailLayout?.()
  }, [isLast, item, syncStreamingTailLayout, tailFollowActive])

  return (
    <VirtualizedMessageRow value={item.key}>
      <AnimatedChatRowShell
        enter={animateEnter}
        refCallback={isLast ? streamingRowRef : undefined}
        item={item}
        isLast={isLast}
        continuesTrace={continuesTrace}
        contentClassName={contentClassName}
      >
        {item.kind === 'empty' ? (
          <div className="flex min-h-[240px] items-center justify-center">
            <div className="rounded-lg border border-[var(--nova-border)] bg-[var(--nova-surface)] px-4 py-3 text-center text-sm text-[var(--nova-text-muted)] shadow-[0_14px_34px_rgba(0,0,0,0.22)]">{t('chat.empty')}</div>
          </div>
        ) : item.kind === 'typing' ? (
          <div className="flex justify-start"><div className="px-1 py-2"><span className="inline-block h-2 w-2 animate-pulse rounded-full bg-[var(--nova-text-muted)]" /></div></div>
        ) : item.kind === 'activity' ? (
          <AgentActivityShimmer content={item.content} />
        ) : item.kind === 'clear' ? (
          <div className="flex items-center gap-3 py-1" role="separator" aria-label={t('chat.contextCleared')}>
            <div className="h-px flex-1 bg-[var(--nova-border)]" />
            <div className="rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-1 text-[11px] text-[var(--nova-text-muted)]">
              {t('chat.contextClearedDetail', { time: item.createdAt ? ` · ${new Date(item.createdAt).toLocaleString()}` : '' })}
            </div>
            <div className="h-px flex-1 bg-[var(--nova-border)]" />
          </div>
        ) : item.kind === 'process' ? (
          <AgentExecutionProcess views={item.views} running={item.running} expanded={item.expanded} onExpandedChange={(expanded) => onProcessExpandedChange?.(item.key, expanded, item.navigationAnchor)} timing={timing} />
        ) : item.kind === 'run-actions' ? (
          <div className="flex flex-wrap items-center gap-2 px-1"><AgentRunActions projectId={projectId} runID={item.runId} /></div>
        ) : item.kind === 'attachment' ? (
          <TimelineAttachment enter={animateAttachment}>{item.content}</TimelineAttachment>
        ) : item.kind === 'legacy-message' ? (
          <MessageItem
            projectId={projectId} message={item.message} highlightDialogue={highlightDialogue} messageStyle={messageStyle}
            onOpenSubAgentSession={item.openView && hasOpenSubAgentSession ? () => actionsRef.current.onOpenSubAgentSession?.(item.openView!) : undefined}
            activeSubAgentSessionKey={activeSubAgentSessionKey}
            onResolveAsk={item.openView && hasResolveAsk ? (_m, action) => actionsRef.current.onResolveAsk!(item.openView!, action) : undefined}
          />
        ) : (
          <AgentMessageItem
            projectId={projectId} view={item.view} assistantPresentation={item.processKey && item.view.kind === 'assistant' ? 'progress' : 'message'}
            highlightDialogue={highlightDialogue} messageStyle={messageStyle} subAgentPresentation={subAgentPresentation} isStreaming={isStreaming} canMutate={canMutate}
            actionsRef={actionsRef} activeSubAgentSessionKey={activeSubAgentSessionKey} generatingInteractiveImageTurnId={generatingInteractiveImageTurnId}
            hasEditMessage={hasEditMessage} hasEditAssistantReply={hasEditAssistantReply} hasCreateBranch={hasCreateBranch}
            hasRegenerateMessage={hasRegenerateMessage} hasSwitchMessageVersion={hasSwitchMessageVersion} hasOpenSubAgentSession={hasOpenSubAgentSession}
            hasInsertIllustration={hasInsertIllustration} hasReadAloud={hasReadAloud} hasGenerateInteractiveImage={hasGenerateInteractiveImage} hasCancelInteractiveImage={hasCancelInteractiveImage}
            hasApprovePlan={hasApprovePlan} hasContinuePlan={hasContinuePlan} hasExitPlanMode={hasExitPlanMode}
            hasResolveAsk={hasResolveAsk} hasInteractiveCardLayoutChange={hasInteractiveCardLayoutChange}
          />
        )}
      </AnimatedChatRowShell>
    </VirtualizedMessageRow>
  )
})

/** Plays a lightweight GPU-composited entrance once per newly appended row without re-triggering on Virtuoso recycle. */
function AnimatedChatRowShell({ enter, refCallback, item, isLast, continuesTrace, contentClassName, children }: {
  enter: boolean; refCallback?: RefCallback<HTMLDivElement>; item: AgentChatListItem; isLast: boolean; continuesTrace: boolean; contentClassName?: string; children: ReactNode
}) {
  const [revealed, setRevealed] = useVirtualizedMessageState('row-revealed', false)
  const [shouldAnimate] = useState(() => enter && !revealed)
  useLayoutEffect(() => { if (!revealed) setRevealed(true) }, [revealed, setRevealed])
  return (
    <div
      ref={refCallback}
      data-nova-chat-item={item.kind}
      data-agent-execution-content={'processKey' in item ? item.processKey : undefined}
      data-tool-call-depth={'depth' in item ? item.depth : undefined}
      data-nova-chat-tail-row={isLast ? '' : undefined}
      data-nova-chat-row-key={item.key}
      data-nova-chat-turn-anchor={chatListItemNavigationAnchor(item)}
      style={'depth' in item && item.depth ? { paddingInlineStart: `${24 + Math.min(item.depth, 4) * 12}px` } : undefined}
      className={cn(
        'min-w-0 px-6',
        contentClassName,
        shouldAnimate && 'nova-chat-row-enter',
        isLast ? 'pb-0' : continuesTrace || ('processKey' in item && item.processKey) || item.kind === 'process' ? 'pb-2' : 'pb-4',
      )}
    >
      {children}
    </div>
  )
}

function TimelineAttachment({ enter, children }: { enter: boolean; children: ReactNode }) {
  const [revealed, setRevealed] = useVirtualizedMessageState('attachment-revealed', false)
  const [animateEntry] = useState(() => enter && !revealed)
  const reducedMotion = useReducedMotionConfig()
  const motionIntensity = useMotionIntensity()
  useLayoutEffect(() => { setRevealed(true) }, [setRevealed])
  return (
    <motion.div
      className="overflow-hidden"
      data-nova-timeline-attachment
      initial={animateEntry && motionIntensity !== 'off' ? { height: reducedMotion ? 'auto' : 1, opacity: 0 } : false}
      animate={{ height: 'auto', opacity: 1 }}
      transition={{ height: { duration: reducedMotion ? 0 : 0.2, ease: novaEase }, opacity: { duration: motionIntensity === 'off' ? 0 : 0.14 } }}
    >
      {children}
    </motion.div>
  )
}

export function chatListItemRunID(item: AgentChatListItem): string {
  if ('ownerRunId' in item && item.ownerRunId) return item.ownerRunId
  if (item.kind === 'activity') return item.runId || ''
  if (item.kind === 'message') return item.view.metadata.run_id || ''
  if (item.kind === 'legacy-message') return item.message.run_id || item.openView?.metadata.run_id || ''
  if (item.kind === 'process' || item.kind === 'run-actions' || item.kind === 'attachment') return item.runId
  return ''
}

export function chatListItemNavigationAnchor(item?: AgentChatListItem) {
  if (!item) return ''
  if ('navigationAnchor' in item && item.navigationAnchor) return item.navigationAnchor
  if (item.kind === 'message') return agentViewNavigationAnchor(item.view)
  if (item.kind === 'legacy-message') return item.message.navigation_turn_id || item.message.turn_id || ''
  if (item.kind === 'process') return item.navigationAnchor
  return ''
}
