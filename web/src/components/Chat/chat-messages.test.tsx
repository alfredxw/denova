import { act, fireEvent, render, renderHook, screen, waitFor } from '@testing-library/react'
import type { PointerEvent, UIEvent, WheelEvent } from 'react'
import type { VirtuosoHandle } from 'react-virtuoso'
import { afterEach, describe, expect, it, vi } from 'vitest'
import i18next, { setConfiguredLocale } from '@/i18n'
import { NovaMotionProvider } from '@/features/motion/motion-preferences'
import { TrajectoryNavigationProvider } from '@/features/trajectory/trajectory-navigation'
import { agentViewContent, buildAgentMessageViews, buildAgentSubAgentTimelineGroups, type AgentMessageView, type AgentMessageViewKind } from '@/lib/agent-message-view'
import type { AgentUIMessage } from '@/lib/agent-ui'
import type { AgentAskResolution, AskChatMessage } from '@/lib/api'
import { AgentChatListRow, buildAgentChatListItems, buildAgentRunPresentation, chatListItemNavigationAnchor, chatListItemRunID, type AgentChatListItem } from './AgentChatListRow'
import { AgentSubAgentSessionPanel } from './AgentSubAgentSessionPanel'
import { AskInteractionCard } from './AskInteractionCard'
import { MessageItem } from './MessageItem'
import { StableAfterContentBoundary } from './MessageList'
import { VirtualizedMessageRow, VirtualizedMessageState } from './VirtualizedMessageState'
import { MessageInlineMeta, SubAgentSessionCard, buildSubAgentSummaryMessage, selectSubAgentSessionViews, subAgentStatusFromViews, taskSubAgentSessionKey } from './message-metadata'
import { useVirtuosoBottomLock } from './useVirtuosoBottomLock'

const originalClipboard = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
afterEach(() => {
  vi.restoreAllMocks(); vi.unstubAllGlobals()
  act(() => setConfiguredLocale('zh-CN'))
  if (originalClipboard) Object.defineProperty(navigator, 'clipboard', originalClipboard)
  else Reflect.deleteProperty(navigator, 'clipboard')
})

const subAgentView = (id: string, sessionID: string, opts: { agentName?: string; content?: string; subagent?: boolean; kind?: AgentMessageViewKind } = {}) => ({
  key: id, kind: opts.kind ?? 'assistant', messageId: id, partId: id, content: opts.content ?? id, streaming: false,
  metadata: { run_id: 'run-1', agent_name: opts.agentName ?? 'researcher', root_agent_name: 'writer', run_path: ['writer', opts.agentName ?? 'researcher'], subagent: opts.subagent ?? true, subagent_session_id: sessionID || undefined },
}) as AgentMessageView

const runItems = (messages: AgentUIMessage[], active: boolean) => buildAgentChatListItems({
  views: buildAgentMessageViews(messages), isStreaming: active, isExecutionActive: active, visibleActivityContent: '',
  collapseTraceGroups: true, groupSubAgentTimeline: false, timelineAttachments: [], activeTraceDisplay: 'collapsed',
})
const renderRows = (item: AgentChatListItem | AgentChatListItem[], active: boolean) => {
  const items = Array.isArray(item) ? item : [item]
  return items.map((it, i) => {
    const nextItem = items[i + 1]
    return <AgentChatListRow key={it.key} projectId="project-a" item={it} isLast={!nextItem} continuesTrace={Boolean(nextItem && 'processKey' in nextItem && nextItem.processKey)} isStreaming={active} tailFollowActive={active} subAgentPresentation="card" highlightDialogue={false} />
  })
}

describe('MessageItem streaming Markdown & thinking', () => {
  it('renders animated Markdown, math, CJK emphasis, links, images, and Streamdown controls', async () => {
    const content = '# 实时标题\n\n**该强调应正确包含句号。**后文继续。\n\n$$\nx^2 + y^2 = z^2\n$$'
    const { container, rerender } = render(<MessageItem message={{ role: 'assistant', content, streaming: true }} />)
    expect(screen.getByRole('heading', { name: '实时标题' })).toBeInTheDocument()
    expect(container.querySelector('[data-streamdown="strong"]')).toHaveTextContent('该强调应正确包含句号。')
    await waitFor(() => expect(container.querySelector('.katex-display')).toBeInTheDocument())
    expect(container.querySelector('[data-sd-animate]')).toBeInTheDocument()

    rerender(<>
      <MessageItem message={{ role: 'assistant', content, streaming: false }} />
      <MessageItem projectId="project-message" message={{ role: 'assistant', content: '[参考资料](https://example.com/docs)\n\n[危险链接](javascript:alert(1))\n\n![封面](assets/illustrations/坠碑夜/cover.png)' }} />
    </>)
    expect(container.querySelector('[data-sd-animate]')).not.toBeInTheDocument()
    expect(container.querySelector('a[href="https://example.com/docs"]')).toHaveAttribute('target', '_blank')
    expect(container.querySelector('a[href^="javascript:"]')).not.toBeInTheDocument()
    expect(container.querySelector('img[alt="封面"]')).toHaveAttribute('src', '/api/projects/project-message/files/asset?path=assets%2Fillustrations%2F%E5%9D%A0%E7%A2%91%E5%A4%9C%2Fcover.png')

    rerender(<MessageItem message={{ role: 'assistant', content: '```ts\nconst a = 1\n```\n\n| 项目 | 状态 |\n| --- | --- |\n| 代码块 | 已验证 |', streaming: false }} />)
    expect(screen.getByRole('button', { name: '复制代码' })).toBeInTheDocument()
    const table = container.querySelector<HTMLElement>('[data-streamdown="table"]')
    expect(table?.parentElement).toHaveClass('overflow-x-auto')
    expect(table?.parentElement?.style.maxHeight).toBe('')
    fireEvent.click(screen.getByTitle('复制表格'))
    expect(screen.getByRole('button', { name: 'Markdown' })).toBeInTheDocument()
    fireEvent.click(screen.getByTitle('全屏查看'))
    expect(screen.getByRole('dialog', { name: '全屏查看' })).toBeInTheDocument()
    expect(screen.queryByTitle(/下载|download/i)).not.toBeInTheDocument()
  })

  it('preserves Streamdown blockquote/heading styling and DOM node identity across streaming completion', () => {
    const markdown = '#### 小节标题\n\n> 引用段落\n\n![封面](assets/illustrations/cover.png)'
    const { container, rerender } = render(<MessageItem projectId="project-live" message={{ role: 'assistant', content: markdown, streaming: true }} />)
    const blockquote = container.querySelector('[data-streamdown="blockquote"]')
    const h4 = container.querySelector('[data-streamdown="heading-4"]')
    const img = container.querySelector('img[alt="封面"]')
    expect(blockquote).toBeInTheDocument()
    expect(h4).toBeInTheDocument()
    expect(img).toBeInTheDocument()

    // Completing streaming must not tear down and remount the narrative DOM tree.
    rerender(<MessageItem projectId="project-live" message={{ role: 'assistant', content: markdown, streaming: false }} />)
    expect(container.querySelector('[data-streamdown="blockquote"]')).toBe(blockquote)
    expect(container.querySelector('[data-streamdown="heading-4"]')).toBe(h4)
    expect(container.querySelector('img[alt="封面"]')).toBe(img)
  })

  it('renders streaming thinking as Markdown and respects motion intensity', async () => {
    const content = '**正在分析。**\n\n$$\nx^2 + y^2 = z^2\n$$\n\n![分析图](assets/image/generated/analysis.png)'
    const { container, rerender } = render(<NovaMotionProvider intensity="system"><MessageItem projectId="project-thinking" message={{ role: 'thinking', content, streaming: true }} /></NovaMotionProvider>)
    fireEvent.click(screen.getByRole('button', { name: '展开思考' }))
    expect(container.querySelector('[data-streamdown="strong"]')).toHaveTextContent('正在分析。')
    await waitFor(() => expect(container.querySelector('.katex-display')).toBeInTheDocument())
    expect(container.querySelector('[data-sd-animate]')).not.toBeInTheDocument()
    expect(container.querySelector('img[alt="分析图"]')).toHaveAttribute('src', '/api/projects/project-thinking/files/asset?path=assets%2Fimage%2Fgenerated%2Fanalysis.png')

    rerender(<NovaMotionProvider intensity="full"><MessageItem message={{ role: 'thinking', content: '**Streaming** text.', streaming: true }} /></NovaMotionProvider>)
    expect(container.querySelector('[data-sd-animate]')).toBeInTheDocument()
    for (const intensity of ['reduced', 'off', 'system'] as const) {
      rerender(<NovaMotionProvider intensity={intensity}><MessageItem message={{ role: 'thinking', content: '**Streaming** text.', streaming: true }} /></NovaMotionProvider>)
      expect(container.querySelector('[data-sd-animate]')).not.toBeInTheDocument()
    }
    for (const intensity of ['system', 'full', 'reduced', 'off'] as const) {
      rerender(<NovaMotionProvider intensity={intensity}><MessageItem message={{ role: 'assistant', content: 'Streaming reply.', streaming: true }} /></NovaMotionProvider>)
      expect(container.querySelector('[data-sd-animate]')).toBeInTheDocument()
    }
  })
})

describe('AgentChatListRow & run presentation', () => {
  it('manages historical actions, nested tool trees, Run references, and branch creation', async () => {
    await i18next.changeLanguage('en-US')
    const view = buildAgentMessageViews([{ id: 'old-reply', kind: 'assistant', text: 'Earlier scene', metadata: { turn_id: 'old-turn', agent_kind: 'interactive_story', display_phase: 'final' } }])[0]
    const generateImage = vi.fn(), readAloud = vi.fn()
    const rowActionsRef = { current: { canMutateMessage: () => false, onEditAssistantReply: vi.fn(), onRegenerateMessage: vi.fn(), onGenerateInteractiveImage: generateImage, onReadAloud: readAloud } }
    const drawRow = (streaming: boolean) => <AgentChatListRow item={{ kind: 'message', key: view.key, view, sourceIndex: 0 }} isLast isStreaming={streaming} tailFollowActive={false} subAgentPresentation="card" highlightDialogue={false} actionsRef={rowActionsRef} hasEditAssistantReply hasRegenerateMessage hasGenerateInteractiveImage hasReadAloud />
    const { rerender } = render(drawRow(false))
    fireEvent.click(screen.getByRole('button', { name: 'Generate interactive image' }))
    fireEvent.click(screen.getByRole('button', { name: i18next.t('speech.read') }))
    expect(generateImage).toHaveBeenCalledWith(view)
    expect(readAloud).toHaveBeenCalledWith(view)
    expect(screen.queryByRole('button', { name: 'Edit AI reply' })).not.toBeInTheDocument()
    rerender(drawRow(true))
    expect(screen.queryByRole('button', { name: 'Generate interactive image' })).not.toBeInTheDocument()

    const nested = buildAgentChatListItems({
      views: buildAgentMessageViews([
        { id: 'parent', kind: 'tool', tool_name: 'bash', tool_call_id: 'parent-call', status: 'success', input: {}, output: 'done', metadata: { run_id: 'root-run', navigation_turn_id: 'turn-1' } },
        { id: 'child', kind: 'tool', tool_name: 'read', tool_call_id: 'child-call', status: 'success', input: {}, output: 'read', metadata: { run_id: 'root-run', parent_call_id: 'parent-call' } },
      ]),
      isStreaming: true, isExecutionActive: true, visibleActivityContent: '', collapseTraceGroups: true, groupSubAgentTimeline: false,
      timelineAttachments: [{ id: 'state', runId: 'root-run', content: 'Turn state' }],
    })
    expect(nested.map((i) => i.kind)).toEqual(['process', 'message', 'message', 'attachment'])
    expect(nested.slice(1, 3)).toMatchObject([{ depth: 0 }, { depth: 1 }])
    expect(nested.map(chatListItemRunID)).toEqual(['root-run', 'root-run', 'root-run', 'root-run'])
    expect(nested.slice(0, 3).map(chatListItemNavigationAnchor)).toEqual(['turn-1', 'turn-1', 'turn-1'])

    const open = vi.fn()
    const msgs: AgentUIMessage[] = [{ id: 't', kind: 'reasoning', text: 'Working', metadata: { run_id: 'current-run', agent_kind: 'ide' } }]
    const drawRun = (active: boolean) => <TrajectoryNavigationProvider value={{ enabled: true, intent: null, open }}>{renderRows(runItems(msgs, active), active)}</TrajectoryNavigationProvider>
    rerender(drawRun(true))
    expect(screen.queryByRole('button', { name: 'Copy Run ID' })).not.toBeInTheDocument()
    rerender(drawRun(false))
    expect(screen.getAllByRole('button', { name: 'Copy Run ID' })).toHaveLength(1)
    fireEvent.click(screen.getByRole('button', { name: 'Open in Trajectory' }))
    expect(open).toHaveBeenCalledWith({ projectId: 'project-a', runId: 'current-run' })
    msgs.push({ id: 'r', kind: 'assistant', text: 'Final answer', metadata: { run_id: 'current-run', agent_kind: 'ide', display_phase: 'final' } })
    rerender(drawRun(false))
    expect(screen.getAllByRole('button', { name: 'Copy Run ID' })).toHaveLength(1)

    const onCreateBranch = vi.fn()
    const branchActionsRef = { current: { onCreateBranch } }
    const canonical = buildAgentMessageViews([{ id: 'm1', kind: 'assistant', text: 'Done', metadata: { run_id: 'r1', display_phase: 'final', canonical_message_id: 'c1' } }])[0]
    const partial = buildAgentMessageViews([{ id: 'm2', kind: 'assistant', text: 'Part', metadata: { run_id: 'r2', display_phase: 'partial' } }])[0]
    rerender(<AgentChatListRow item={{ kind: 'message', key: canonical.key, view: canonical, sourceIndex: 0 }} isLast isStreaming={false} tailFollowActive={false} subAgentPresentation="card" highlightDialogue={false} actionsRef={branchActionsRef} hasCreateBranch />)
    fireEvent.click(screen.getByRole('button', { name: 'Create branch from here' }))
    expect(onCreateBranch).toHaveBeenCalledWith(canonical)
    rerender(<AgentChatListRow item={{ kind: 'message', key: partial.key, view: partial, sourceIndex: 0 }} isLast isStreaming={false} tailFollowActive={false} subAgentPresentation="card" highlightDialogue={false} actionsRef={branchActionsRef} hasCreateBranch />)
    expect(screen.queryByRole('button', { name: 'Create branch from here' })).not.toBeInTheDocument()
  })

  it('builds run presentations across cycles and keeps child journals attached', () => {
    const reasoning = buildAgentMessageViews([{ id: 't', kind: 'reasoning', text: 'Checking', metadata: { run_id: 'run' } }])
    expect(buildAgentRunPresentation(reasoning, 0, true)?.sections).toMatchObject([{ kind: 'process', active: true }])
    expect(buildAgentRunPresentation(reasoning, 0, false)?.sections).toMatchObject([{ kind: 'process', active: false }])

    const views = buildAgentMessageViews([
      { id: 'root', kind: 'assistant', text: 'Parent answer', metadata: { run_id: 'parent-run', agent_cycle: 1 } },
      { id: 'child', kind: 'reasoning', text: 'Child', metadata: { run_id: 'parent-run', agent_cycle: 7, subagent: true, subagent_session_id: 'child-session', agent_name: 'reviewer' } },
      { id: 'next', kind: 'assistant', text: 'Follow-up', metadata: { run_id: 'parent-run', agent_cycle: 2 } },
    ])
    const pres = buildAgentRunPresentation(views, 0, true)
    expect(pres?.nextIndex).toBe(2)
    expect(pres?.sections.flatMap((s) => s.kind === 'process' ? s.views : [s.view])).toEqual(views.slice(0, 2))
    expect(buildAgentRunPresentation(views, 2, false)?.sections.map((s) => s.kind === 'message' && agentViewContent(s.view))).toEqual(['Follow-up'])
  })
})

describe('MessageInlineMeta & SubAgent projections', () => {
  it('handles trajectory shortcuts, clipboard copy/failure, and SubAgent cards/panels', async () => {
    await i18next.changeLanguage('en-US')
    const open = vi.fn(), writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    const message = { role: 'assistant' as const, content: 'Done', run_id: 'run-42' }
    const { rerender } = render(<TrajectoryNavigationProvider value={{ enabled: false, intent: null, open }}><MessageInlineMeta projectId="project-a" message={message} content="Done" align="left" /></TrajectoryNavigationProvider>)
    expect(screen.queryByRole('button', { name: 'Open in Trajectory' })).not.toBeInTheDocument()
    rerender(<TrajectoryNavigationProvider value={{ enabled: true, intent: null, open }}><MessageInlineMeta projectId="project-a" message={message} content="Done" align="left" /></TrajectoryNavigationProvider>)
    fireEvent.click(screen.getByRole('button', { name: 'Open in Trajectory' }))
    expect(open).toHaveBeenCalledWith({ projectId: 'project-a', runId: 'run-42' })
    fireEvent.click(screen.getByRole('button', { name: 'Copy Run ID' }))
    await waitFor(() => expect(writeText).toHaveBeenCalledWith('run-42'))
    expect(await screen.findByRole('button', { name: 'Run ID copied' })).toBeInTheDocument()

    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: vi.fn().mockRejectedValue(new Error('denied')) } })
    rerender(<MessageInlineMeta message={{ role: 'error', content: 'Failed', run_id: 'failed-run' }} content="Failed" align="left" />)
    fireEvent.click(screen.getByRole('button', { name: 'Copy Run ID' }))
    expect(await screen.findByRole('button', { name: 'Failed to copy Run ID' })).toBeInTheDocument()

    const openSub = vi.fn()
    const subMsg = { role: 'assistant' as const, content: '# Live child', agent_name: 'general-purpose', subagent: true, subagent_session_id: 'child', streaming: true }
    rerender(<SubAgentSessionCard message={subMsg} onOpen={openSub} />)
    fireEvent.click(screen.getByRole('button', { name: 'general-purpose output' }))
    expect(openSub).toHaveBeenCalledWith(subMsg)
    expect(screen.queryByText('# Live child')).not.toBeInTheDocument()

    rerender(<AgentSubAgentSessionPanel chrome="tab" messages={[]} sessionKey="child" />)
    expect(screen.queryByRole('button', { name: 'Close SubAgent details' })).not.toBeInTheDocument()
    rerender(<AgentSubAgentSessionPanel messages={[]} sessionKey="child" onClose={vi.fn()} />)
    expect(screen.getByRole('button', { name: 'Close SubAgent details' })).toBeInTheDocument()
  })

  it('isolates concurrent SubAgent views, projects status without reading tool payloads, and parses task refs', () => {
    const views = [subAgentView('a1', 's-a', { content: 'A1 ', kind: 'reasoning' }), subAgentView('b1', 's-b', { content: 'B1 ' }), subAgentView('a2', 's-a', { content: 'A2', kind: 'reasoning' }), subAgentView('b2', 's-b', { content: 'B2' })]
    expect(selectSubAgentSessionViews(views, 's-a')).toEqual([{ ...views[0], content: 'A1 A2' }])
    expect(buildAgentSubAgentTimelineGroups(views).map((g) => g.key)).toEqual(['s-a', 's-b'])
    const settled = { ...subAgentView('st', 's-a', { kind: 'subagent-status' }), data: { status: 'failed' } }
    expect(subAgentStatusFromViews([views[0], settled])).toBe('failed')
    expect(buildSubAgentSummaryMessage([{ ...views[0], streaming: true }, settled])).toMatchObject({ subagent_status: 'failed', streaming: false })
    const tool: AgentMessageView = { ...subAgentView('t', 's-c', { kind: 'tool' }), status: 'running', get input() { throw new Error('must not read') }, get output() { throw new Error('must not read') } }
    expect(buildSubAgentSummaryMessage([tool])).toMatchObject({ id: 'subagent-summary:s-c', streaming: true })
    expect(taskSubAgentSessionKey(JSON.stringify({ results: [{ ref: { session: 'child', run: 'run' } }] }))).toBe('child/run')
    expect(taskSubAgentSessionKey(JSON.stringify({ results: [{ ref: { session: 'c', run: '1' } }, { ref: { session: 'c', run: '2' } }] }))).toBe('')
  })
})

describe('useVirtuosoBottomLock, StableAfterContentBoundary & AskInteractionCard', () => {
  const makeScroller = (scrollHeight = 1000, scrollTop = 500) => {
    const el = document.createElement('div')
    Object.defineProperty(el, 'clientHeight', { value: 500 })
    Object.defineProperty(el, 'scrollHeight', { value: scrollHeight, configurable: true })
    el.scrollTop = scrollTop
    return el
  }

  it('restores a reader position moved by programmatic compensation during streaming', () => {
    const scroller = makeScroller(1000, 500)
    const { result } = renderHook(() => useVirtuosoBottomLock({ itemCount: 3, autoFollowEnabled: true, resolveScroller: () => scroller }))
    act(() => result.current.onWheel({ deltaY: -100 } as WheelEvent<HTMLDivElement>))
    scroller.scrollTop = 400
    act(() => result.current.onScroll({ currentTarget: scroller } as unknown as UIEvent<HTMLDivElement>))
    scroller.scrollTop = 460
    act(() => result.current.onScroll({ currentTarget: scroller } as unknown as UIEvent<HTMLDivElement>))
    expect(scroller.scrollTop).toBe(400)
    act(() => result.current.onWheel({ deltaY: 100 } as WheelEvent<HTMLDivElement>))
    scroller.scrollTop = 460
    act(() => result.current.onScroll({ currentTarget: scroller } as unknown as UIEvent<HTMLDivElement>))
    expect(scroller.scrollTop).toBe(460)
  })

  it('tracks bottom lock, tail materialization, footer expansion, and user upward scroll release', () => {
    const scroller = makeScroller(1000, 500)
    const { result, rerender } = renderHook(({ count, streaming }) => useVirtuosoBottomLock({ itemCount: count, autoFollowEnabled: streaming, revealAfterContent: true, resolveScroller: () => scroller }), { initialProps: { count: 6, streaming: false } })
    Object.defineProperty(scroller, 'scrollHeight', { value: 300_000, configurable: true })
    act(() => result.current.syncIdleBottomLayout())
    expect(scroller.scrollTop).toBe(299_500)
    act(() => result.current.onWheel({ deltaY: -100 } as WheelEvent<HTMLDivElement>))
    scroller.scrollTop = 200_000
    Object.defineProperty(scroller, 'scrollHeight', { value: 301_000, configurable: true })
    act(() => result.current.syncIdleBottomLayout())
    expect(scroller.scrollTop).toBe(200_000)

    const scrollToIndex = vi.fn()
    result.current.virtuosoRef.current = { scrollToIndex } as unknown as VirtuosoHandle
    act(() => result.current.scrollToBottom())
    rerender({ count: 1000, streaming: true })
    expect(scrollToIndex).toHaveBeenCalledWith({ index: 'LAST', align: 'end', behavior: 'auto' })

    const s2 = makeScroller(1000, 500)
    const { result: r2 } = renderHook(() => useVirtuosoBottomLock({ itemCount: 3, autoFollowEnabled: false, resolveScroller: () => s2 }))
    act(() => { r2.current.beginAfterContentInteraction(); r2.current.releaseBottomLock() })
    Object.defineProperty(s2, 'scrollHeight', { value: 1400, configurable: true })
    act(() => r2.current.restoreAfterContentScrollPosition())
    expect(s2.scrollTop).toBe(900)
    act(() => { r2.current.onPointerDown({ clientY: 200 } as PointerEvent<HTMLDivElement>); r2.current.onPointerMove({ clientY: 220 } as PointerEvent<HTMLDivElement>) })
    s2.scrollTop = 400
    Object.defineProperty(s2, 'scrollHeight', { value: 1600, configurable: true })
    act(() => r2.current.restoreAfterContentScrollPosition())
    expect(s2.scrollTop).toBe(400)

    // Position-anchored footer controls (e.g. entity tabs) must keep scrollTop
    // instead of pulling the viewport to the bottom when height grows.
    const s3 = makeScroller(1000, 500)
    const { result: r3 } = renderHook(() => useVirtuosoBottomLock({ itemCount: 3, autoFollowEnabled: false, resolveScroller: () => s3 }))
    act(() => r3.current.beginAfterContentInteraction('position'))
    Object.defineProperty(s3, 'scrollHeight', { value: 1400, configurable: true })
    act(() => r3.current.restoreAfterContentScrollPosition())
    expect(s3.scrollTop).toBe(500)
    act(() => r3.current.onWheel({ deltaY: 120 } as WheelEvent<HTMLDivElement>))
    s3.scrollTop = 650
    Object.defineProperty(s3, 'scrollHeight', { value: 1500, configurable: true })
    act(() => r3.current.restoreAfterContentScrollPosition())
    expect(s3.scrollTop).toBe(650)

    // Mouse text-selection drags must not release bottom-lock or after-content anchoring.
    const s4 = makeScroller(1000, 500)
    const { result: r4 } = renderHook(() => useVirtuosoBottomLock({ itemCount: 3, autoFollowEnabled: false, resolveScroller: () => s4 }))
    act(() => r4.current.beginAfterContentInteraction('position'))
    act(() => {
      r4.current.onPointerDown({ clientY: 200, pointerType: 'mouse', target: document.createElement('p'), currentTarget: s4 } as unknown as PointerEvent<HTMLDivElement>)
      r4.current.onPointerMove({ clientY: 240, pointerType: 'mouse' } as PointerEvent<HTMLDivElement>)
    })
    Object.defineProperty(s4, 'scrollHeight', { value: 1400, configurable: true })
    act(() => r4.current.restoreAfterContentScrollPosition())
    expect(s4.scrollTop).toBe(500)
  })

  it('notifies layout stabilization on after-content resize and routes position-anchored interactions', () => {
    let notifyResize = () => {}
    vi.stubGlobal('ResizeObserver', class { constructor(cb: () => void) { notifyResize = cb } observe() {} disconnect() {} })
    const onInteractionStart = vi.fn()
    const onLayoutStabilized = vi.fn()
    const { container } = render(
      <StableAfterContentBoundary className="" onInteractionStart={onInteractionStart} onInteraction={vi.fn()} onInteractionReset={vi.fn()} onLayoutStabilized={onLayoutStabilized}>
        <section data-nova-after-content-sticky-root>
          <div data-nova-after-content-anchor="position"><button type="button">Tab</button></div>
          <button type="button">Expand</button>
        </section>
      </StableAfterContentBoundary>,
    )
    onLayoutStabilized.mockClear()
    act(() => notifyResize())
    expect(onLayoutStabilized).toHaveBeenCalledTimes(1)
    expect(container.querySelector('[data-nova-chat-after-content-reserve]')).not.toBeInTheDocument()

    const stickyRoot = container.querySelector('[data-nova-after-content-sticky-root]')
    fireEvent.pointerDown(screen.getByRole('button', { name: 'Tab' }))
    expect(onInteractionStart).toHaveBeenLastCalledWith('position', stickyRoot)
    fireEvent.pointerDown(screen.getByRole('button', { name: 'Expand' }))
    expect(onInteractionStart).toHaveBeenLastCalledWith('auto')
  })

  it('persists AskInteractionCard draft across virtual unmounts and localizes tool verification', async () => {
    const message: AskChatMessage = { id: 'ask-row', role: 'ask', ask: { schema: 'ask.pending.v1', id: 'ask-call', tool_call_id: 'ask-call', agent_kind: 'ide', status: 'pending', allow_other: true, questions: [{ id: 'q1', question: 'Which chapter?' }] } }
    let complete!: (v: AgentAskResolution) => void
    const resolve = vi.fn(() => new Promise<AgentAskResolution>((done) => { complete = done }))
    const draw = (visible: boolean) => <VirtualizedMessageState>{visible && <VirtualizedMessageRow value="ask-row"><AskInteractionCard message={message} onResolve={resolve} /></VirtualizedMessageRow>}</VirtualizedMessageState>
    const { rerender } = render(draw(true))
    fireEvent.change(screen.getByRole('textbox'), { target: { value: 'Keep chapter three' } })
    rerender(draw(false)); rerender(draw(true))
    expect(screen.getByRole('textbox')).toHaveValue('Keep chapter three')
    fireEvent.click(screen.getByRole('button', { name: '提交' }))
    rerender(draw(false)); rerender(draw(true))
    expect(screen.getByRole('textbox')).toBeDisabled()
    await act(async () => complete({ schema: 'ask.result.v1', id: 'ask-call', status: 'answered', answers: [] }))
    expect(resolve).toHaveBeenCalledWith(message, { status: 'answered', answers: [{ question_id: 'q1', custom_input: 'Keep chapter three' }] })

    const verifyResolve = vi.fn().mockResolvedValue({ schema: 'ask.result.v1', id: 'verify-call', status: 'pending' })
    setConfiguredLocale('en-US')
    rerender(<AskInteractionCard message={{ id: 'v', role: 'ask', ask: { schema: 'ask.pending.v1', id: 'verify-call', tool_call_id: 'exec-1', agent_kind: 'ide', status: 'pending', allow_other: false, verification: { execution_id: 'exec-1', tool: 'publish_document', arguments: { title: 'Ch 1' } }, questions: [{ id: 'effect', question: 'Host', options: [{ id: 'executed', label: 'Executed' }, { id: 'unknown', label: 'Unknown' }] }] } }} onResolve={verifyResolve} />)
    expect(screen.getByText('Did this operation take effect?')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('radio', { name: 'I cannot determine this yet' }))
    fireEvent.click(screen.getByRole('button', { name: 'Submit' }))
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('Verification is still pending'))
    verifyResolve.mockResolvedValue({ schema: 'ask.result.v1', id: 'verify-call', status: 'cancelled', cancel_reason: 'task_aborted' })
    fireEvent.click(screen.getByRole('button', { name: 'Cancel task' }))
    await waitFor(() => expect(verifyResolve).toHaveBeenLastCalledWith(expect.anything(), { status: 'cancelled', reason: 'task_aborted' }))
  })
})
