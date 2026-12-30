import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type ReactNode, type SyntheticEvent, type UIEvent } from 'react'
import { ChevronDown } from 'lucide-react'
import { AnimatePresence, motion, useReducedMotionConfig } from 'motion/react'
import { useTranslation } from 'react-i18next'
import { Virtuoso, type Components, type ContextProp, type ListItem } from 'react-virtuoso'
import { LoadingState } from '@/components/common/LoadingState'
import { Button } from '@/components/ui/button'
import { novaEase } from '@/features/motion/motion-tokens'
import {
  agentViewAskInteraction,
  agentViewContent,
  agentViewToRenderMessage,
  buildAgentMessageViews,
  isAgentRunMetadataView,
  isAgentTraceView,
  selectAgentExecutionTimings,
  shareAgentExecutionTimings,
  shareAgentMessageViews,
  type AgentExecutionTiming,
  type AgentMessageView,
} from '@/lib/agent-message-view'
import type { AgentUIMessage } from '@/lib/agent-ui'
import type { ChatAttachmentScope } from '@/lib/chat-attachments'
import { cn } from '@/lib/utils'
import { AgentChatListRow, buildAgentChatListItems, chatListItemNavigationAnchor, shareAgentChatListItems, type AgentChatListItem, type AgentChatMessageActions } from './AgentChatListRow'
import { AttachmentPreviewScopeProvider } from './ComposerAttachments'
import { ToolInspectorHost, type InspectableToolMessage } from './ToolInspector'
import { VirtualizedMessageState } from './VirtualizedMessageState'
import { VIRTUOSO_BOTTOM_THRESHOLD, useVirtuosoBottomLock, type AfterContentAnchorMode, type ScrollElementBottomIntoViewOptions } from './useVirtuosoBottomLock'

export interface AgentMessageListProjection {
  views: AgentMessageView[]
  initialPosition: 'start' | 'end'
  subAgentPresentation: 'card' | 'content'
}

/** Durable UI attached to the last visible row of one Agent run. */
export interface AgentTimelineAttachment {
  id: string
  runId: string
  content: ReactNode
}

export interface TurnScrollRequest {
  anchorId: string
  requestId: number
}

interface MessageListProps extends AgentChatMessageActions {
  projectId?: string
  attachmentScope?: ChatAttachmentScope
  messages: AgentUIMessage[]
  projection?: AgentMessageListProjection
  isStreaming: boolean
  activeRunId?: string
  visible?: boolean
  isExecutionActive?: boolean
  activityContent: string
  highlightDialogue?: boolean
  scrollResetKey?: string
  bottomPaddingClassName?: string
  bottomPaddingPx?: number
  contentClassName?: string
  onScrollerChange?: (element: HTMLElement | null) => void
  beforeContent?: ReactNode
  afterContent?: ReactNode
  afterContentScroll?: 'follow' | 'reveal-heading'
  afterContentKey?: string
  hasEarlierMessages?: boolean
  isLoadingEarlierMessages?: boolean
  onLoadEarlierMessages?: () => void | Promise<void>
  autoLoadEarlierMessages?: boolean
  onLoadExecutionDetails?: (navigationAnchor: string) => Promise<void>
  timelineAttachments?: AgentTimelineAttachment[]
  messageStyle?: CSSProperties
  collapseTraceGroups?: boolean
  activeTraceDisplay?: 'expanded' | 'collapsed'
  turnScrollRequest?: TurnScrollRequest
  onVisibleTurnAnchorChange?: (anchorId: string) => void
}

interface MessageListVirtuosoContext {
  bottomPaddingClassName: string
  bottomPaddingPx?: number
  contentClassName?: string
  beforeContent?: ReactNode
  afterContent?: ReactNode
  afterContentKey?: string
  onAfterContentInteractionStart: (mode?: AfterContentAnchorMode, stickyRoot?: HTMLElement | null) => void
  onAfterContentInteraction: () => void
  onAfterContentInteractionReset: () => void
  onAfterContentLayoutStabilized: () => void
  hasEarlierMessages: boolean
  isLoadingEarlierMessages: boolean
  onLoadEarlierMessages?: () => void | Promise<void>
}

const INITIAL_END_INDEX = { index: 'LAST' as const, align: 'end' as const }
const OVERSCAN = { main: 520, reverse: 260 }
const INCREASE_VIEWPORT_BY = { top: 420, bottom: 900 }
const FIRST_ITEM_INDEX = 1_000_000
const EMPTY_TIMELINE_ATTACHMENTS: AgentTimelineAttachment[] = []
const LIST_COMPONENTS: Components<AgentChatListItem, MessageListVirtuosoContext> = { Header: MessageListHeader, Footer: MessageListFooter }

export function MessageList(props: MessageListProps) {
  return <VirtualizedMessageState key={props.scrollResetKey || 'default'}><MessageListContent {...props} /></VirtualizedMessageState>
}

function MessageListContent(props: MessageListProps) {
  const {
    projectId, attachmentScope, messages, projection, isStreaming, activeRunId, visible = true,
    isExecutionActive = isStreaming, activityContent, highlightDialogue = false, scrollResetKey,
    bottomPaddingClassName = '', bottomPaddingPx, contentClassName, onScrollerChange,
    beforeContent, afterContent, afterContentScroll = 'follow', afterContentKey,
    hasEarlierMessages = false, isLoadingEarlierMessages = false, onLoadEarlierMessages,
    autoLoadEarlierMessages = false, onLoadExecutionDetails, timelineAttachments = EMPTY_TIMELINE_ATTACHMENTS,
    messageStyle, collapseTraceGroups = false, activeTraceDisplay = 'expanded',
    onOpenSubAgentSession, turnScrollRequest, onVisibleTurnAnchorChange,
  } = props
  const { t } = useTranslation()
  const reducedMotion = useReducedMotionConfig()
  const containerRef = useRef<HTMLDivElement | null>(null)
  const renderedItemsRef = useRef<ListItem<AgentChatListItem>[]>([])
  const lastVisibleTurnAnchorRef = useRef('')
  const lastTurnScrollRequestIdRef = useRef<number | null>(null)
  const previousViews = useRef<AgentMessageView[]>([])
  const previousListItems = useRef<AgentChatListItem[]>([])
  const previousTimings = useRef<Map<string, AgentExecutionTiming>>(new Map())
  const settledRowKeysRef = useRef<{ resetKey: string; initialized: boolean; keys: Set<string> }>({
    resetKey: scrollResetKey || 'default',
    initialized: false,
    keys: new Set(),
  })
  const views = useMemo(() => (previousViews.current = shareAgentMessageViews(previousViews.current, projection?.views ?? buildAgentMessageViews(messages))), [messages, projection?.views])
  const viewsRef = useRef(views); viewsRef.current = views
  const [disclosures, setDisclosures] = useState<Record<string, boolean>>({})
  const liveRunIDs = useRef(new Set<string>())
  const initialPosition = projection?.initialPosition ?? 'end'
  const subAgentPresentation = projection?.subAgentPresentation ?? 'card'
  const executionTimings = useMemo(() => (previousTimings.current = shareAgentExecutionTimings(previousTimings.current, selectAgentExecutionTimings(views))), [views])

  const replyViews = views.slice(views.findLastIndex((v) => v.kind === 'user' || v.kind === 'clear') + 1)
  const hasActiveResponse = replyViews.some((v) =>
    v.kind !== 'user' && !isAgentRunMetadataView(v) && v.kind !== 'clear'
    && (!activeRunId || !v.metadata.run_id || v.metadata.run_id === activeRunId || v.metadata.subagent)
    && (v.streaming || v.status === 'running'),
  )
  const hasFinalResponse = replyViews.some((v) =>
    v.kind === 'assistant' && !v.metadata.subagent && (!activeRunId || v.metadata.run_id === activeRunId)
    && v.metadata.display_phase === 'final' && agentViewContent(v).trim(),
  )
  const visibleActivityContent = hasActiveResponse ? '' : activityContent || (isStreaming && !hasFinalResponse ? t('chat.activity.thinking') : '')

  const listItems = useMemo(() => (previousListItems.current = shareAgentChatListItems(previousListItems.current, buildAgentChatListItems({
    views, isStreaming, activeRunId, isExecutionActive, visibleActivityContent,
    collapseTraceGroups, groupSubAgentTimeline: Boolean(onOpenSubAgentSession),
    timelineAttachments, disclosures, activeTraceDisplay,
  }))), [activeTraceDisplay, disclosures, activeRunId, collapseTraceGroups, isExecutionActive, isStreaming, onOpenSubAgentSession, timelineAttachments, views, visibleActivityContent])

  useLayoutEffect(() => {
    if ((isStreaming || isExecutionActive) && activeRunId) liveRunIDs.current.add(activeRunId)
    setDisclosures((current) => {
      const missing = listItems.filter((item) => item.kind === 'process' && !(item.key in current) && (item.running || (activeTraceDisplay === 'expanded' && liveRunIDs.current.has(item.runId))))
      if (!missing.length) return current
      const next = { ...current }
      for (const item of missing) if (item.kind === 'process') next[item.key] = item.running ? item.expanded : true
      return next
    })
  }, [activeRunId, activeTraceDisplay, isExecutionActive, isStreaming, listItems])

  const revealAfterContent = Boolean(afterContent) && afterContentScroll === 'reveal-heading'
  const tailFollowActive = (isStreaming || isExecutionActive) && !revealAfterContent
  const firstItemIndex = usePrependStableFirstItemIndex(listItems, scrollResetKey)
  const initialPositionKey = scrollResetKey || 'default'
  const hasInitialContent = views.length > 0 || isStreaming || Boolean(activityContent)
  const [positionedKey, setPositionedKey] = useState('')
  const initialPositionReady = initialPosition === 'start' || !visible || !hasInitialContent || positionedKey === initialPositionKey
  const resolveMessageScroller = useCallback(() => containerRef.current?.querySelector<HTMLElement>('.nova-chat-canvas') || null, [])

  const scrollLock = useVirtuosoBottomLock({
    resetKey: scrollResetKey, resetPosition: initialPosition, itemCount: listItems.length,
    autoFollowEnabled: tailFollowActive, revealAfterContent, visible, bottomInsetPx: bottomPaddingPx, resolveScroller: resolveMessageScroller,
  })
  const setScroller = useCallback((el: HTMLElement | Window | null) => {
    scrollLock.scrollerRef(el)
    onScrollerChange?.(el instanceof HTMLElement ? el : null)
  }, [onScrollerChange, scrollLock.scrollerRef])

  const latestInteractiveCardAnchor = useMemo(() => latestInteractiveCardBottomAnchorTarget(listItems), [listItems])
  const lastInteractiveCardAnchorKeyRef = useRef<string | null>(null)

  const virtuosoContext = useMemo<MessageListVirtuosoContext>(() => ({
    bottomPaddingClassName, bottomPaddingPx, contentClassName, beforeContent, afterContent, afterContentKey,
    onAfterContentInteractionStart: scrollLock.beginAfterContentInteraction,
    onAfterContentInteraction: scrollLock.releaseBottomLock,
    onAfterContentInteractionReset: scrollLock.resetAfterContentInteraction,
    onAfterContentLayoutStabilized: scrollLock.restoreAfterContentScrollPosition,
    hasEarlierMessages, isLoadingEarlierMessages, onLoadEarlierMessages,
  }), [beforeContent, afterContent, afterContentKey, bottomPaddingClassName, bottomPaddingPx, contentClassName, hasEarlierMessages, isLoadingEarlierMessages, onLoadEarlierMessages, scrollLock.beginAfterContentInteraction, scrollLock.releaseBottomLock, scrollLock.resetAfterContentInteraction, scrollLock.restoreAfterContentScrollPosition])

  const anchorLatestInteractiveCardBottom = useCallback((element?: HTMLElement) => {
    const rowKey = element?.closest<HTMLElement>('[data-nova-chat-row-key]')?.dataset.novaChatRowKey || latestInteractiveCardAnchor?.rowKey
    if (rowKey) scheduleChatRowBottomAnchor(() => containerRef.current, rowKey, Math.max(0, bottomPaddingPx || 0), scrollLock.scrollElementBottomIntoView)
  }, [bottomPaddingPx, latestInteractiveCardAnchor?.rowKey, scrollLock.scrollElementBottomIntoView])

  useEffect(() => {
    const bottomInsetPx = Math.max(0, bottomPaddingPx || 0)
    const anchorKey = latestInteractiveCardAnchor ? `${latestInteractiveCardAnchor.anchorKey}:${Math.round(bottomInsetPx)}` : ''
    const prev = lastInteractiveCardAnchorKeyRef.current
    lastInteractiveCardAnchorKeyRef.current = anchorKey
    if (!latestInteractiveCardAnchor) return undefined
    if ((prev === null && tailFollowActive) || (prev !== null && anchorKey !== prev)) {
      return scheduleChatRowBottomAnchor(() => containerRef.current, latestInteractiveCardAnchor.rowKey, bottomInsetPx, scrollLock.scrollElementBottomIntoView)
    }
    return undefined
  }, [bottomPaddingPx, latestInteractiveCardAnchor, scrollLock.scrollElementBottomIntoView, tailFollowActive])

  const notifyVisibleTurnAnchor = useCallback((renderedItems: ListItem<AgentChatListItem>[], viewportStartOverride?: number) => {
    if (!onVisibleTurnAnchorChange) return
    const viewportStart = viewportStartOverride ?? resolveMessageScroller()?.scrollTop ?? 0
    for (const rendered of renderedItems) {
      if (rendered.offset + rendered.size <= viewportStart) continue
      const anchorId = chatListItemNavigationAnchor(rendered.data || listItems[rendered.index - firstItemIndex])
      if (!anchorId) continue
      if (lastVisibleTurnAnchorRef.current !== anchorId) {
        lastVisibleTurnAnchorRef.current = anchorId
        onVisibleTurnAnchorChange(anchorId)
      }
      return
    }
  }, [firstItemIndex, listItems, onVisibleTurnAnchorChange, resolveMessageScroller])

  const earlierRequest = useRef(false)
  const historyAnchorFrameRef = useRef<number | null>(null)
  const historyScrollAnchor = useRef<{ key: string; firstKey?: string; offset: number } | null>(null)
  const captureHistoryAnchor = useCallback((scroller: HTMLElement | null) => {
    if (!scroller || (historyScrollAnchor.current && historyScrollAnchor.current.firstKey !== listItems[0]?.key)) return
    const viewport = scroller.getBoundingClientRect()
    const row = [...scroller.querySelectorAll<HTMLElement>('[data-nova-chat-row-key]')].find((r) => {
      const b = r.getBoundingClientRect()
      return b.bottom > viewport.top && b.top < viewport.bottom
    })
    if (row) historyScrollAnchor.current = { key: row.dataset.novaChatRowKey!, firstKey: listItems[0]?.key || '', offset: (row.parentElement || row).getBoundingClientRect().top - viewport.top }
  }, [listItems])

  // Record initially loaded & prepended historical rows so only newly appended live rows and expanded trace rows animate in.
  const settledState = settledRowKeysRef.current
  if (settledState.resetKey !== initialPositionKey) {
    settledState.resetKey = initialPositionKey
    settledState.initialized = false
    settledState.keys = new Set()
  }
  if (!settledState.initialized && listItems.length > 0) {
    for (const item of listItems) settledState.keys.add(item.key)
    settledState.initialized = true
  } else if (historyScrollAnchor.current && historyScrollAnchor.current.firstKey && historyScrollAnchor.current.firstKey !== listItems[0]?.key) {
    const anchorIdx = listItems.findIndex((item) => item.key === historyScrollAnchor.current!.firstKey)
    if (anchorIdx > 0) {
      for (let idx = 0; idx < anchorIdx; idx += 1) settledState.keys.add(listItems[idx].key)
    }
  }

  // Observe tail row height growth (images, KaTeX, code blocks) during live auto-follow.
  const streamingRowObserverRef = useRef<ResizeObserver | null>(null)
  const streamingRowRef = useCallback((el: HTMLDivElement | null) => {
    streamingRowObserverRef.current?.disconnect()
    streamingRowObserverRef.current = null
    if (!el || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(() => scrollLock.syncStreamingTailLayout())
    observer.observe(el)
    streamingRowObserverRef.current = observer
  }, [scrollLock.syncStreamingTailLayout])
  useEffect(() => () => {
    streamingRowObserverRef.current?.disconnect()
    streamingRowObserverRef.current = null
    if (historyAnchorFrameRef.current !== null) { cancelAnimationFrame(historyAnchorFrameRef.current); historyAnchorFrameRef.current = null }
  }, [])

  const handleItemsRendered = useCallback((items: ListItem<AgentChatListItem>[]) => {
    renderedItemsRef.current = items
    notifyVisibleTurnAnchor(items)
  }, [notifyVisibleTurnAnchor])

  useLayoutEffect(() => {
    if (turnScrollRequest?.anchorId && lastTurnScrollRequestIdRef.current !== turnScrollRequest.requestId) {
      const targetIndex = listItems.findIndex((item) => chatListItemNavigationAnchor(item) === turnScrollRequest.anchorId)
      if (targetIndex < 0) return
      historyScrollAnchor.current = null
      const frame = requestAnimationFrame(() => { scrollLock.scrollToIndex(targetIndex, { align: 'start', behavior: 'auto' }); lastTurnScrollRequestIdRef.current = turnScrollRequest.requestId })
      return () => cancelAnimationFrame(frame)
    }
    const anchor = historyScrollAnchor.current
    if (!anchor || (anchor.firstKey !== undefined && anchor.firstKey === listItems[0]?.key)) return
    const index = listItems.findIndex((item) => item.key === anchor.key)
    if (index < 0) { historyScrollAnchor.current = null; return }
    const frame = requestAnimationFrame(() => { scrollLock.scrollToIndex(index, { align: 'start', behavior: 'auto', offset: -anchor.offset }); historyScrollAnchor.current = null })
    return () => cancelAnimationFrame(frame)
  }, [listItems, scrollLock.scrollToIndex, turnScrollRequest])

  const handleMessageScroll = useCallback((e: UIEvent<HTMLDivElement>) => {
    scrollLock.onScroll(e)
    notifyVisibleTurnAnchor(renderedItemsRef.current, e.currentTarget.scrollTop)
    if (earlierRequest.current && historyAnchorFrameRef.current === null && typeof requestAnimationFrame === 'function') {
      const scroller = e.currentTarget
      historyAnchorFrameRef.current = requestAnimationFrame(() => {
        historyAnchorFrameRef.current = null
        if (earlierRequest.current) captureHistoryAnchor(scroller)
      })
    }
    const shouldLoadEarlier = autoLoadEarlierMessages && initialPositionReady && e.currentTarget.scrollTop < 240 && hasEarlierMessages && !isLoadingEarlierMessages && !earlierRequest.current && onLoadEarlierMessages
    if (shouldLoadEarlier) {
      captureHistoryAnchor(e.currentTarget)
      earlierRequest.current = true
      void Promise.resolve(onLoadEarlierMessages()).finally(() => { earlierRequest.current = false })
    }
  }, [autoLoadEarlierMessages, captureHistoryAnchor, hasEarlierMessages, initialPositionReady, isLoadingEarlierMessages, notifyVisibleTurnAnchor, onLoadEarlierMessages, scrollLock.onScroll])

  const onProcessExpandedChange = useCallback(async (key: string, expanded: boolean, navigationAnchor: string) => {
    scrollLock.releaseBottomLock()
    if (expanded) await onLoadExecutionDetails?.(navigationAnchor)
    const scroller = resolveMessageScroller()
    const row = scroller?.querySelector<HTMLElement>(`[data-nova-chat-row-key="${CSS.escape(key)}"]`)
    if (row && scroller) historyScrollAnchor.current = { key, offset: (row.parentElement || row).getBoundingClientRect().top - scroller.getBoundingClientRect().top }
    setDisclosures((current) => ({ ...current, [key]: expanded }))
  }, [onLoadExecutionDetails, resolveMessageScroller, scrollLock.releaseBottomLock])

  const actionsRef = useRef<AgentChatMessageActions>({ ...props, onInteractiveCardLayoutChange: anchorLatestInteractiveCardBottom })
  actionsRef.current = { ...props, onInteractiveCardLayoutChange: anchorLatestInteractiveCardBottom }
  const listItemsRef = useRef(listItems); listItemsRef.current = listItems
  const firstItemIndexRef = useRef(firstItemIndex); firstItemIndexRef.current = firstItemIndex
  const hasEditMessage = Boolean(props.onEditMessage)
  const hasEditAssistantReply = Boolean(props.onEditAssistantReply)
  const hasCreateBranch = Boolean(props.onCreateBranch)
  const hasRegenerateMessage = Boolean(props.onRegenerateMessage)
  const hasSwitchMessageVersion = Boolean(props.onSwitchMessageVersion)
  const hasOpenSubAgentSession = Boolean(props.onOpenSubAgentSession)
  const hasInsertIllustration = Boolean(props.onInsertIllustration)
  const hasReadAloud = Boolean(props.onReadAloud)
  const hasGenerateInteractiveImage = Boolean(props.onGenerateInteractiveImage)
  const hasCancelInteractiveImage = Boolean(props.onCancelInteractiveImage)
  const hasApprovePlan = Boolean(props.onApprovePlan)
  const hasContinuePlan = Boolean(props.onContinuePlan)
  const hasExitPlanMode = Boolean(props.onExitPlanMode)
  const hasResolveAsk = Boolean(props.onResolveAsk)

  const itemContent = useCallback((index: number, item?: AgentChatListItem) => {
    const items = listItemsRef.current
    const localIdx = index - firstItemIndexRef.current
    const resolvedItem = item || items[localIdx]
    if (!resolvedItem) return null
    const nextItem = items[localIdx + 1]
    const isLast = !nextItem
    const continuesTrace = resolvedItem.kind === 'message' && isAgentTraceView(resolvedItem.view) && nextItem?.kind === 'message' && isAgentTraceView(nextItem.view)
    const timing = resolvedItem.kind === 'process' && resolvedItem.showTiming ? executionTimings.get(resolvedItem.runId) : undefined
    const canMutate = resolvedItem.kind === 'message' ? (!isStreaming && props.canMutateMessage?.(resolvedItem.view) !== false) : undefined
    const animateEnter = resolvedItem.kind !== 'empty'
      && resolvedItem.kind !== 'attachment'
      && !settledRowKeysRef.current.keys.has(resolvedItem.key)
      && !(isLast && isStreaming && resolvedItem.kind === 'message' && resolvedItem.view.streaming)
    return (
      <AgentChatListRow
        projectId={projectId} item={resolvedItem} isLast={isLast} continuesTrace={continuesTrace} timing={timing}
        canMutate={canMutate} animateEnter={animateEnter}
        animateAttachment={resolvedItem.kind === 'attachment' && liveRunIDs.current.has(resolvedItem.runId)}
        contentClassName={contentClassName}
        isStreaming={isStreaming} tailFollowActive={tailFollowActive} onProcessExpandedChange={onProcessExpandedChange}
        subAgentPresentation={subAgentPresentation} highlightDialogue={highlightDialogue} messageStyle={messageStyle}
        streamingRowRef={tailFollowActive ? streamingRowRef : undefined}
        syncStreamingTailLayout={tailFollowActive ? scrollLock.syncStreamingTailLayout : undefined}
        actionsRef={actionsRef} activeSubAgentSessionKey={props.activeSubAgentSessionKey}
        generatingInteractiveImageTurnId={props.generatingInteractiveImageTurnId}
        hasEditMessage={hasEditMessage} hasEditAssistantReply={hasEditAssistantReply} hasCreateBranch={hasCreateBranch}
        hasRegenerateMessage={hasRegenerateMessage} hasSwitchMessageVersion={hasSwitchMessageVersion}
        hasOpenSubAgentSession={hasOpenSubAgentSession} hasInsertIllustration={hasInsertIllustration} hasReadAloud={hasReadAloud}
        hasGenerateInteractiveImage={hasGenerateInteractiveImage} hasCancelInteractiveImage={hasCancelInteractiveImage} hasApprovePlan={hasApprovePlan} hasContinuePlan={hasContinuePlan}
        hasExitPlanMode={hasExitPlanMode} hasResolveAsk={hasResolveAsk} hasInteractiveCardLayoutChange
      />
    )
  }, [
    contentClassName, executionTimings, hasApprovePlan, hasCancelInteractiveImage, hasContinuePlan, hasCreateBranch, hasEditAssistantReply, hasEditMessage,
    hasExitPlanMode, hasGenerateInteractiveImage, hasInsertIllustration, hasOpenSubAgentSession, hasReadAloud,
    hasRegenerateMessage, hasResolveAsk, hasSwitchMessageVersion, highlightDialogue, isStreaming, messageStyle,
    onProcessExpandedChange, projectId, props.activeSubAgentSessionKey, props.canMutateMessage, props.generatingInteractiveImageTurnId,
    scrollLock.syncStreamingTailLayout, streamingRowRef, subAgentPresentation, tailFollowActive,
  ])

  useLayoutEffect(() => {
    if (initialPosition !== 'end' || !visible || !hasInitialContent || positionedKey === initialPositionKey) return
    const scroller = resolveMessageScroller()
    if (!scroller || scroller.clientHeight <= 0) { setPositionedKey(initialPositionKey); return }
    let secondFrame = 0
    const placeAtBottom = () => {
      scrollLock.virtuosoRef.current?.scrollToIndex({ index: 'LAST', align: 'end', behavior: 'auto' })
      const el = resolveMessageScroller()
      if (el) el.scrollTop = Math.max(0, el.scrollHeight - el.clientHeight)
    }
    placeAtBottom()
    const firstFrame = window.requestAnimationFrame(() => {
      placeAtBottom()
      secondFrame = window.requestAnimationFrame(() => { placeAtBottom(); setPositionedKey(initialPositionKey) })
    })
    return () => { window.cancelAnimationFrame(firstFrame); if (secondFrame) window.cancelAnimationFrame(secondFrame) }
  }, [hasInitialContent, initialPosition, initialPositionKey, positionedKey, resolveMessageScroller, scrollLock.virtuosoRef, visible])

  const resolveInspectedMessage = useCallback((message: InspectableToolMessage) => {
    const view = viewsRef.current.find((v) => v.partId === message.id && v.metadata.run_id === message.run_id && v.metadata.subagent_session_id === message.subagent_session_id)
    const current = view && agentViewToRenderMessage(view)
    return current && (current.role === 'tool_call' || current.role === 'tool_result' || current.role === 'ask') ? current : undefined
  }, [])

  const computeItemKey = useCallback((index: number, item?: AgentChatListItem) => item?.key || listItemsRef.current[index - firstItemIndexRef.current]?.key || `agent-chat-item-${index}`, [])

  return (
    <ToolInspectorHost projectId={projectId} resolveMessage={resolveInspectedMessage} restoreFocus={resolveMessageScroller}>
      <AttachmentPreviewScopeProvider projectId={projectId} scope={attachmentScope}>
        <div ref={containerRef} className="relative flex min-h-0 flex-1 flex-col">
          <Virtuoso
            key={scrollResetKey || 'default'} ref={scrollLock.virtuosoRef} scrollerRef={setScroller}
            onScroll={handleMessageScroll} onWheel={scrollLock.onWheel} onKeyDown={scrollLock.onKeyDown}
            onPointerDown={scrollLock.onPointerDown} onPointerMove={scrollLock.onPointerMove} onPointerUp={scrollLock.onPointerUp} onPointerCancel={scrollLock.onPointerCancel}
            onTouchStart={scrollLock.onTouchStart} onTouchMove={scrollLock.onTouchMove} onTouchEnd={scrollLock.onTouchEnd} onTouchCancel={scrollLock.onTouchCancel}
            atBottomStateChange={scrollLock.onAtBottomStateChange} atBottomThreshold={VIRTUOSO_BOTTOM_THRESHOLD}
            totalListHeightChanged={tailFollowActive ? scrollLock.syncStreamingTailLayout : scrollLock.syncIdleBottomLayout}
            initialTopMostItemIndex={initialPosition === 'end' ? INITIAL_END_INDEX : 0} firstItemIndex={firstItemIndex}
            data={listItems} context={virtuosoContext} components={LIST_COMPONENTS} alignToBottom={false}
            computeItemKey={computeItemKey} itemContent={itemContent} itemsRendered={handleItemsRendered}
            overscan={OVERSCAN} increaseViewportBy={INCREASE_VIEWPORT_BY} data-stream-active={tailFollowActive ? '' : undefined}
            className={cn('nova-chat-canvas min-h-0 flex-1 overflow-y-auto overflow-x-hidden [overflow-anchor:none] [scrollbar-gutter:stable]', !initialPositionReady && 'pointer-events-none opacity-0')}
            aria-busy={!initialPositionReady} aria-hidden={!initialPositionReady || undefined} aria-label={t('common.messages', { count: views.length })}
          />
          {!initialPositionReady && <LoadingState label={t('common.loading')} variant="panel" layout="conversation" className="pointer-events-none absolute inset-0 min-h-0 bg-[var(--nova-bg)]" />}
          <AnimatePresence>
            {scrollLock.isAwayFromBottom && (
              <motion.button
                key="scroll-to-bottom"
                type="button" data-nova-scroll-to-bottom aria-label={t('chat.action.scrollToBottom')}
                initial={reducedMotion ? { opacity: 0 } : { opacity: 0, y: 6, scale: 0.94 }}
                animate={{ opacity: 1, y: 0, scale: 1 }}
                exit={reducedMotion ? { opacity: 0 } : { opacity: 0, y: 4, scale: 0.94 }}
                transition={{ duration: reducedMotion ? 0.08 : 0.16, ease: novaEase }}
                onPointerDown={(e) => { if (e.button === 0) { e.preventDefault(); scrollLock.scrollToBottom('smooth') } }}
                onClick={(e) => { if (e.detail === 0) scrollLock.scrollToBottom('smooth') }}
                className="absolute z-30 flex h-8 w-8 items-center justify-center rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface)]/85 text-[var(--nova-text-faint)] shadow-[0_10px_24px_rgba(0,0,0,0.16)] backdrop-blur-xl transition-[background-color,color,border-color,transform] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] active:scale-95 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--nova-ring)]"
                style={{ bottom: typeof bottomPaddingPx === 'number' ? Math.max(24, bottomPaddingPx + 12) : 24, right: 24 }}
              >
                <ChevronDown className="h-3.5 w-3.5" />
              </motion.button>
            )}
          </AnimatePresence>
        </div>
      </AttachmentPreviewScopeProvider>
    </ToolInspectorHost>
  )
}

function usePrependStableFirstItemIndex(items: AgentChatListItem[], resetKey?: string) {
  const stateRef = useRef({ resetKey, firstKey: '', firstItemIndex: FIRST_ITEM_INDEX })
  const state = stateRef.current
  const nextFirstKey = items[0]?.key || ''
  if (state.resetKey !== resetKey) { state.resetKey = resetKey; state.firstKey = nextFirstKey; state.firstItemIndex = FIRST_ITEM_INDEX; return state.firstItemIndex }
  if (state.firstKey && state.firstKey !== nextFirstKey) {
    const offset = items.findIndex((item) => item.key === state.firstKey)
    state.firstItemIndex = offset > 0 ? Math.max(0, state.firstItemIndex - offset) : offset < 0 ? FIRST_ITEM_INDEX : state.firstItemIndex
  }
  state.firstKey = nextFirstKey
  return state.firstItemIndex
}

function MessageListHeader({ context }: ContextProp<MessageListVirtuosoContext>) {
  const { t } = useTranslation()
  if (!context.hasEarlierMessages && context.beforeContent) return <div className={cn('nova-message-list-header px-3 pb-4 pt-5 sm:px-6', context.contentClassName)}>{context.beforeContent}</div>
  if (!context.hasEarlierMessages) return <div aria-hidden="true" className="nova-message-list-header h-5 shrink-0" />
  return (
    <div className="nova-message-list-header flex min-h-10 shrink-0 items-center justify-center px-4 py-2">
      <Button type="button" variant="ghost" size="sm" disabled={context.isLoadingEarlierMessages} onClick={() => void context.onLoadEarlierMessages?.()} className="h-7 text-xs text-[var(--nova-text-muted)]">
        {context.isLoadingEarlierMessages ? t('chat.history.loadingEarlier') : t('chat.history.loadEarlier')}
      </Button>
    </div>
  )
}

function MessageListFooter({ context }: ContextProp<MessageListVirtuosoContext>) {
  const hasMeasuredPadding = typeof context.bottomPaddingPx === 'number'
  return (
    <>
      {context.afterContent ? (
        <StableAfterContentBoundary
          resetKey={context.afterContentKey} className={cn('px-3 pb-4 sm:px-6', context.contentClassName)}
          onInteractionStart={context.onAfterContentInteractionStart} onInteraction={context.onAfterContentInteraction}
          onInteractionReset={context.onAfterContentInteractionReset} onLayoutStabilized={context.onAfterContentLayoutStabilized}
        >
          {context.afterContent}
        </StableAfterContentBoundary>
      ) : null}
      <div aria-hidden="true" data-nova-chat-bottom-spacer className={hasMeasuredPadding ? 'shrink-0' : `shrink-0 ${context.bottomPaddingClassName}`} style={hasMeasuredPadding ? { height: context.bottomPaddingPx } : undefined} />
    </>
  )
}

export function StableAfterContentBoundary({ children, className, resetKey, onInteractionStart, onInteraction, onInteractionReset, onLayoutStabilized }: {
  children: ReactNode; className: string; resetKey?: string; onInteractionStart: (mode?: AfterContentAnchorMode, stickyRoot?: HTMLElement | null) => void; onInteraction: () => void; onInteractionReset: () => void; onLayoutStabilized: () => void
}) {
  const contentRef = useRef<HTMLDivElement | null>(null)
  useLayoutEffect(() => {
    const content = contentRef.current
    if (!content) return
    onInteractionReset()
    onLayoutStabilized()
    const resizeObserver = new ResizeObserver(onLayoutStabilized)
    resizeObserver.observe(content)
    return () => resizeObserver.disconnect()
  }, [onInteractionReset, onLayoutStabilized, resetKey])
  const handleInteractionStart = (event: SyntheticEvent) => {
    const target = event.target instanceof Element ? event.target : null
    const positionAnchor = target?.closest<HTMLElement>('[data-nova-after-content-anchor="position"]')
    if (positionAnchor) {
      onInteractionStart('position', positionAnchor.closest<HTMLElement>('[data-nova-after-content-sticky-root]') ?? contentRef.current)
      return
    }
    onInteractionStart('auto')
  }
  return <div ref={contentRef} data-nova-chat-after-content className={className} onPointerDownCapture={handleInteractionStart} onKeyDownCapture={handleInteractionStart} onClickCapture={onInteraction}>{children}</div>
}

function scheduleChatRowBottomAnchor(resolveContainer: () => HTMLElement | null, rowKey: string, bottomInsetPx: number, anchor: (el: HTMLElement, options?: ScrollElementBottomIntoViewOptions) => void) {
  let cancelled = false
  const frameID = requestAnimationFrame(() => {
    if (cancelled) return
    const container = resolveContainer()
    const row = container ? [...container.querySelectorAll<HTMLElement>('[data-nova-chat-row-key]')].find((r) => r.dataset.novaChatRowKey === rowKey) : null
    if (!row) return
    const scroller = container?.querySelector<HTMLElement>('.nova-chat-canvas') || null
    let visibleBottomPx: number | undefined
    if (scroller) {
      const scrollerRect = scroller.getBoundingClientRect()
      let composerTop: number | null = null
      for (const composer of container?.parentElement?.querySelectorAll<HTMLElement>('.nova-chat-input-area .nova-agent-composer') || []) {
        if (container?.contains(composer)) continue
        const rect = composer.getBoundingClientRect()
        if (rect.width > 0 && rect.height > 0 && Number.isFinite(rect.top) && rect.top > scrollerRect.top && rect.top <= scrollerRect.bottom) {
          composerTop = composerTop === null ? rect.top : Math.max(composerTop, rect.top)
        }
      }
      visibleBottomPx = composerTop ?? scrollerRect.bottom - Math.max(0, bottomInsetPx)
    }
    anchor(row, { bottomInsetPx, lockAfterScroll: true, visibleBottomPx })
  })
  return () => { cancelled = true; cancelAnimationFrame(frameID) }
}

function latestInteractiveCardBottomAnchorTarget(items: AgentChatListItem[]) {
  for (let i = items.length - 1; i >= 0; i -= 1) {
    const item = items[i]
    const views = item.kind === 'message' ? [item.view] : item.kind === 'legacy-message' ? (item.openView ? [item.openView] : []) : item.kind === 'process' && !item.expanded ? item.views : []
    for (let j = views.length - 1; j >= 0; j -= 1) {
      const view = views[j]
      const approval = agentViewAskInteraction(view)
      if (approval?.kind === 'tool_approval' && approval.status === 'pending') return { anchorKey: `tool-approval:${item.key}:${approval.id}:${approval.tool_call_id}`, rowKey: item.key }
      if (view.kind !== 'proposed-plan') continue
      const content = agentViewContent(view)
      const stableKey = view.partId || view.messageId || view.metadata.created_at || `${content.slice(0, 64)}:${content.length}`
      const thinkingLen = typeof view.data.thinking_preview === 'string' ? view.data.thinking_preview.length : 0
      const dynamicKey = view.streaming || view.status === 'running' ? `${stableKey}:${view.status || ''}:${content.length}:${thinkingLen}` : stableKey
      return { anchorKey: `${view.kind}:${item.key}:${dynamicKey}`, rowKey: item.key }
    }
  }
  return null
}
