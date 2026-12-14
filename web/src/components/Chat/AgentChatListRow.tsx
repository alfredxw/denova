import { memo, useEffect, useLayoutEffect, useState, type CSSProperties, type ReactNode, type RefCallback } from 'react'
import { ChevronRight, LoaderCircle } from 'lucide-react'
import { motion, useReducedMotionConfig } from 'motion/react'
import { useTranslation } from 'react-i18next'
import { Collapsible, CollapsibleTrigger } from '@/components/ui/collapsible'
import { useMotionIntensity } from '@/features/motion/motion-preferences'
import { listItem, novaEase } from '@/features/motion/motion-tokens'
import {
  agentSubAgentSessionKey,
  agentViewContent,
  agentViewNavigationAnchor,
  agentViewToRenderMessage,
  isAgentSubAgentTimelineView,
  isAgentTraceView,
  type AgentExecutionTiming,
  type AgentMessageView,
  type AgentPartRef,
} from '@/lib/agent-message-view'
import type { AgentAskAnswer, AgentAskResolution, ChapterIllustration, ChatMessage } from '@/lib/api'
import { cn } from '@/lib/utils'
import { AgentActivityShimmer, MessageItem, type AssistantMessagePresentation } from './MessageItem'
import { VirtualizedMessageRow, useVirtualizedMessageState } from './VirtualizedMessageState'
import { AgentRunActions } from './message-metadata'
import { subAgentSessionKey } from './subagent-session'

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
  generatingInteractiveImageTurnId?: string
  activeSubAgentSessionKey?: string
  onApprovePlan?: (ref: AgentPartRef) => void
  onContinuePlan?: (view: AgentMessageView) => void
  onExitPlanMode?: () => void
  onResolveAsk?: (view: AgentMessageView, action: { status: 'answered'; answers: AgentAskAnswer[] } | { status: 'cancelled' }) => Promise<AgentAskResolution>
  onInteractiveCardLayoutChange?: (element?: HTMLElement) => void
}

const AgentMessageItem = memo(function AgentMessageItem({ projectId, view, assistantPresentation, highlightDialogue = false, messageStyle, subAgentPresentation = 'card', isStreaming, actions }: {
  projectId?: string
  view: AgentMessageView
  assistantPresentation?: AssistantMessagePresentation
  highlightDialogue?: boolean
  messageStyle?: CSSProperties
  subAgentPresentation?: 'card' | 'content'
  isStreaming: boolean
  actions: AgentChatMessageActions
}) {
  const message = agentViewToRenderMessage(view)
  if (!message) return null
  const canMutate = !isStreaming && actions.canMutateMessage?.(view) !== false
  const openSubAgent = actions.onOpenSubAgentSession ? (opened: typeof message) => {
    const sessionKey = subAgentSessionKey(opened)
    if (sessionKey) actions.onOpenSubAgentSession!({ ...view, metadata: { ...view.metadata, subagent: true, subagent_session_id: sessionKey } })
  } : undefined
  return (
    <MessageItem
      projectId={projectId}
      message={message}
      assistantPresentation={assistantPresentation}
      highlightDialogue={highlightDialogue}
      messageStyle={messageStyle}
      onEdit={canMutate && actions.onEditMessage ? () => actions.onEditMessage!(view) : undefined}
      onEditAssistantReply={canMutate && actions.onEditAssistantReply ? () => actions.onEditAssistantReply!(view) : undefined}
      onCreateBranch={!isStreaming && actions.onCreateBranch ? () => actions.onCreateBranch!(view) : undefined}
      onRegenerate={canMutate && actions.onRegenerateMessage ? () => actions.onRegenerateMessage!(view) : undefined}
      onSwitchVersion={!isStreaming && actions.onSwitchMessageVersion ? (_m, dir) => actions.onSwitchMessageVersion!(view, dir) : undefined}
      onOpenSubAgentSession={openSubAgent}
      onInsertIllustration={actions.onInsertIllustration}
      onReadAloud={actions.onReadAloud ? () => actions.onReadAloud!(view) : undefined}
      onGenerateInteractiveImage={!isStreaming && actions.onGenerateInteractiveImage ? () => actions.onGenerateInteractiveImage!(view) : undefined}
      generatingInteractiveImageTurnId={actions.generatingInteractiveImageTurnId}
      activeSubAgentSessionKey={actions.activeSubAgentSessionKey}
      subAgentPresentation={subAgentPresentation}
      onApprovePlan={!isStreaming && actions.onApprovePlan ? () => actions.onApprovePlan!(view.ref) : undefined}
      onContinuePlan={!isStreaming && actions.onContinuePlan ? () => actions.onContinuePlan!(view) : undefined}
      onExitPlanMode={!isStreaming ? actions.onExitPlanMode : undefined}
      onInteractiveCardLayoutChange={actions.onInteractiveCardLayoutChange}
      onResolveAsk={actions.onResolveAsk ? (_m, action) => actions.onResolveAsk!(view, action) : undefined}
    />
  )
})

function AgentExecutionProcess({ views, running, expanded, onExpandedChange, timing }: {
  views: AgentMessageView[]
  running: boolean
  expanded: boolean
  onExpandedChange: (expanded: boolean) => void | Promise<void>
  timing?: AgentExecutionTiming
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

  const duration = hasFinalDuration
    ? formatExecutionDuration(timing.durationMS as number)
    : hasLiveStart ? formatExecutionDuration(Math.max(0, Date.now() - (timing?.startedAtMS as number))) : ''

  const changeExpanded = async (next: boolean) => {
    setLoading(true); setFailed(false)
    try { await onExpandedChange(next) } catch (error) { console.error('[agent-execution] load execution details failed', error); setFailed(true) } finally { setLoading(false) }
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
          {running ? <span aria-hidden="true" className="size-1.5 animate-pulse rounded-full bg-[var(--nova-text-muted)]" /> : null}
          <span>{label}</span>
          {loading ? <LoaderCircle aria-label={t('common.loading')} className="size-3 animate-spin" /> : null}
          {failed ? <span role="alert">{t('chat.history.loadExecutionFailed')}</span> : null}
          {duration ? <><span aria-hidden="true">·</span><span className="font-mono tabular-nums">{duration}</span></> : null}
          <ChevronRight aria-hidden="true" data-agent-execution-toggle-icon className={`size-3 opacity-60 transition-[transform,opacity] duration-[var(--nova-motion-fast)] ease-[var(--nova-panel-motion-ease)] group-hover:opacity-100 ${expanded ? 'rotate-90' : ''}`} />
        </CollapsibleTrigger>
      </Collapsible>
    </div>
  )
}

function formatExecutionDuration(milliseconds: number) {
  const totalSeconds = Math.max(0, Math.floor(milliseconds / 1_000))
  const seconds = totalSeconds % 60
  const totalMinutes = Math.floor(totalSeconds / 60)
  if (totalMinutes === 0) return `${seconds}s`
  const hours = Math.floor(totalMinutes / 60)
  return hours === 0 ? `${totalMinutes}m${seconds}s` : `${hours}h${totalMinutes % 60}m${seconds}s`
}

export function AgentChatListRow(props: AgentChatMessageActions & {
  projectId?: string
  item: AgentChatListItem
  executionTimings: ReadonlyMap<string, AgentExecutionTiming>
  nextItem?: AgentChatListItem
  animateAttachment?: boolean
  isStreaming: boolean
  tailFollowActive: boolean
  onProcessExpandedChange?: (key: string, expanded: boolean, navigationAnchor: string) => void | Promise<void>
  subAgentPresentation: 'card' | 'content'
  highlightDialogue: boolean
  messageStyle?: CSSProperties
  contentClassName?: string
  streamingRowRef?: RefCallback<HTMLDivElement>
  syncStreamingTailLayout?: () => void
}) {
  const { projectId, item, nextItem, animateAttachment = false, executionTimings, isStreaming, tailFollowActive, onProcessExpandedChange, subAgentPresentation, highlightDialogue, messageStyle, contentClassName, streamingRowRef, syncStreamingTailLayout } = props
  const { t } = useTranslation()
  const isLast = !nextItem
  const continuesTrace = item.kind === 'message' && isAgentTraceView(item.view) && nextItem?.kind === 'message' && isAgentTraceView(nextItem.view)
  const turnAnchor = chatListItemNavigationAnchor(item)

  useLayoutEffect(() => {
    if (isLast && tailFollowActive) syncStreamingTailLayout?.()
  }, [isLast, item, syncStreamingTailLayout, tailFollowActive])

  return (
    <VirtualizedMessageRow value={item.key}>
      <motion.div
        ref={isLast ? streamingRowRef : undefined}
        data-nova-chat-item={item.kind}
        data-agent-execution-content={'processKey' in item ? item.processKey : undefined}
        data-tool-call-depth={'depth' in item ? item.depth : undefined}
        data-nova-chat-tail-row={isLast ? '' : undefined}
        data-nova-chat-row-key={item.key}
        data-nova-chat-turn-anchor={turnAnchor}
        style={'depth' in item && item.depth ? { paddingInlineStart: `${24 + Math.min(item.depth, 4) * 12}px` } : undefined}
        className={cn('min-w-0 px-6', contentClassName, isLast ? 'pb-0' : continuesTrace || ('processKey' in item && item.processKey) || item.kind === 'process' ? 'pb-2' : 'pb-4')}
        variants={listItem}
        initial={item.kind === 'attachment' || (isLast && isStreaming) ? false : 'initial'}
        animate="animate"
        transition={{ duration: 0.18, ease: novaEase }}
      >
        {item.kind === 'empty' ? (
          <div className="flex min-h-[240px] items-center justify-center">
            <div className="rounded-lg border border-[var(--nova-border)] bg-[var(--nova-surface)] px-4 py-3 text-center text-sm text-[var(--nova-text-muted)] shadow-[0_14px_34px_rgba(0,0,0,0.22)]">
              {t('chat.empty')}
            </div>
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
          <AgentExecutionProcess views={item.views} running={item.running} expanded={item.expanded} onExpandedChange={(expanded) => onProcessExpandedChange?.(item.key, expanded, item.navigationAnchor)} timing={item.showTiming ? executionTimings.get(item.runId) : undefined} />
        ) : item.kind === 'run-actions' ? (
          <div className="flex flex-wrap items-center gap-2 px-1"><AgentRunActions projectId={projectId} runID={item.runId} /></div>
        ) : item.kind === 'attachment' ? (
          <TimelineAttachment enter={animateAttachment}>{item.content}</TimelineAttachment>
        ) : item.kind === 'legacy-message' ? (
          <MessageItem
            projectId={projectId}
            message={item.message}
            highlightDialogue={highlightDialogue}
            messageStyle={messageStyle}
            onOpenSubAgentSession={item.openView && props.onOpenSubAgentSession ? () => props.onOpenSubAgentSession!(item.openView!) : undefined}
            activeSubAgentSessionKey={props.activeSubAgentSessionKey}
            onResolveAsk={item.openView && props.onResolveAsk ? (_m, action) => props.onResolveAsk!(item.openView!, action) : undefined}
          />
        ) : (
          <AgentMessageItem
            projectId={projectId}
            view={item.view}
            assistantPresentation={item.processKey && item.view.kind === 'assistant' ? 'progress' : 'message'}
            highlightDialogue={highlightDialogue}
            messageStyle={messageStyle}
            subAgentPresentation={subAgentPresentation}
            isStreaming={isStreaming}
            actions={props}
          />
        )}
      </motion.div>
    </VirtualizedMessageRow>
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
