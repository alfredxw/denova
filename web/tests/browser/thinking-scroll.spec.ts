import type { TimelineStreamEvent } from '../../src/lib/agent-ui'
import { expect, test, type Page } from '../support/fixtures'
import { createAndOpenBook } from '../support/api'
import { openWritingAgent } from '../support/agent-chat'

const runId = 'thinking-scroll-run'
const thinkingId = 'thinking-scroll-id'
const sse = (frames: TimelineStreamEvent[]) => frames.map(frame => `event: ${frame.event}\ndata: ${JSON.stringify(frame.data)}\n\n`).join('')
const reasoningDelta = (text: string) => sse([{
  event: 'item.delta',
  data: { id: thinkingId, kind: 'reasoning', text_delta: text, metadata: { run_id: runId, display_segment_id: thinkingId } },
}])

test('streaming thinking content does not trap or pull back the conversation scroller', async ({ page, request }) => {
  test.setTimeout(90_000)
  await createAndOpenBook(request, 'Thinking Scroll E2E')
  const settings = await (await request.get('/api/settings')).json()
  expect((await request.patch('/api/settings', { data: {
    layer: 'user', base_revision: settings.revisions.user,
    changes: { theme: 'dark', language: 'zh-CN', motion_intensity: 'reduced', agent_trace_display: 'live' },
  } })).ok()).toBe(true)
  const messages: unknown[] = []
  for (let i = 0; i < 30; i += 1) {
    messages.push({ id: `u-${i}`, kind: 'user', text: `历史问题 ${i}：继续分析。` })
    messages.push({ id: `a-${i}`, kind: 'assistant', text: `历史回答 ${i}：` + '这里是历史回复内容。'.repeat(20), streaming: false, metadata: { run_id: `hist-${i}`, display_phase: 'final' } })
  }
  await page.route('**/session/messages?*', route => route.fulfill({ json: { messages, page: { has_more: false, total: messages.length } } }))
  await page.route('**/chat/active?*', route => route.fulfill({ json: {
    active: true, status: 'running', phase: 'running', task_id: 'thinking-task', active_operation_id: runId, stream_attached: true,
  } }))
  await page.addInitScript(() => {
    const originalFetch = window.fetch.bind(window)
    window.fetch = async (...args) => {
      const response = await originalFetch(...args)
      if (!response.headers.has('x-test-thinking-scroll')) return response
      const bytes = new Uint8Array(await response.arrayBuffer())
      let listener: EventListener
      return new Response(new ReadableStream({
        start(controller) {
          controller.enqueue(bytes)
          listener = event => controller.enqueue(new TextEncoder().encode((event as CustomEvent<string>).detail))
          window.addEventListener('test-thinking-scroll', listener)
        },
        cancel() { window.removeEventListener('test-thinking-scroll', listener) },
      }), { headers: { 'content-type': 'text/event-stream' } })
    }
  })
  const firstReasoning = Array.from({ length: 60 }, (_, i) => `第一步 ${i + 1}：检查上下文与人物关系，核对时间线、场景和人物动机，确认下一步不会与既有设定冲突。`).join(' ')
  const moreReasoning = Array.from({ length: 24 }, (_, i) => `后续 ${i + 1}：继续推理并补充更多细节。`).join(' ')
  const finalReasoning = Array.from({ length: 24 }, (_, i) => `最后 ${i + 1}：展开全文后继续输出更多细节。`).join(' ')
  await page.route('**/chat/stream?*', route => route.fulfill({
    headers: { 'content-type': 'text/event-stream', 'x-test-thinking-scroll': 'true' },
    body: reasoningDelta(firstReasoning),
  }))
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto('/')
  await openWritingAgent(page)
  const thinking = page.locator('[data-thinking-content]').filter({ visible: true })
  await expect(thinking).toContainText('第一步 1：')
  await expect(page.locator('[data-nova-scroll-lock="thinking"]')).toHaveCount(0)
  const geometry = await thinking.evaluate(element => ({
    overflowY: getComputedStyle(element).overflowY,
    scrollHeight: element.scrollHeight,
    clientHeight: element.clientHeight,
  }))
  expect(['visible', 'hidden']).toContain(geometry.overflowY)
  expect(geometry.scrollHeight).toBeGreaterThan(geometry.clientHeight + 40)

  const canvas = page.locator('.nova-chat-canvas:visible').last()
  await expect.poll(() => canvas.evaluate(element => Math.round(element.scrollHeight - element.scrollTop - element.clientHeight))).toBeLessThan(20)
  const visiblePoint = async () => thinking.evaluate(element => {
    const rect = element.getBoundingClientRect()
    const canvas = element.closest('.nova-chat-canvas') as HTMLElement
    const view = canvas.getBoundingClientRect()
    const top = Math.max(rect.top, view.top, 0)
    const bottom = Math.min(rect.bottom, view.bottom, innerHeight)
    const x = rect.left + Math.min(rect.width / 2, 140)
    for (let y = top + 20; y < bottom - 10; y += 40) {
      if (document.elementFromPoint(x, y)?.closest('[data-thinking-content]')) return { x, y, visible: bottom - top }
    }
    return { x, y: (top + bottom) / 2, visible: bottom - top }
  })
  const target = await visiblePoint()
  expect(target.visible).toBeGreaterThan(40)
  await page.mouse.move(target.x, target.y)
  const before = await canvas.evaluate(element => element.scrollTop)
  await page.mouse.wheel(0, -300)
  await expect.poll(() => canvas.evaluate(element => element.scrollTop)).toBeLessThan(before - 100)
  const afterUp = await canvas.evaluate(element => element.scrollTop)

  await emit(page, reasoningDelta(moreReasoning))
  await expect(thinking).toContainText('后续 24：')
  await page.waitForTimeout(600)
  const afterOutput = await canvas.evaluate(element => ({ top: element.scrollTop, max: element.scrollHeight - element.clientHeight }))
  expect(Math.abs(afterOutput.top - afterUp)).toBeLessThan(80)
  expect(afterOutput.max - afterOutput.top).toBeGreaterThan(100)

  const frame = page.locator('[data-thinking-scroll-frame]').filter({ visible: true })
  const expandContent = frame.getByRole('button', { name: '展开全文', exact: true })
  await expect(expandContent).toHaveAttribute('aria-expanded', 'false')
  const collapsedHeight = await thinking.evaluate(element => element.getBoundingClientRect().height)
  await expandContent.click()
  await expect(frame.getByRole('button', { name: '收起', exact: true })).toHaveAttribute('aria-expanded', 'true')
  await expect.poll(() => thinking.evaluate(element => element.getBoundingClientRect().height)).toBeGreaterThan(collapsedHeight + 100)
  const expandedPoint = await visiblePoint()
  expect(expandedPoint.visible).toBeGreaterThan(40)
  await page.mouse.move(expandedPoint.x, expandedPoint.y)
  const beforeExpandedUp = await canvas.evaluate(element => element.scrollTop)
  await page.mouse.wheel(0, -300)
  await expect.poll(() => canvas.evaluate(element => element.scrollTop)).toBeLessThan(beforeExpandedUp - 100)
  const afterExpandedUp = await canvas.evaluate(element => element.scrollTop)
  await emit(page, reasoningDelta(finalReasoning))
  await expect(thinking).toContainText('最后 24：')
  await page.waitForTimeout(600)
  const afterExpandedOutput = await canvas.evaluate(element => ({ top: element.scrollTop, max: element.scrollHeight - element.clientHeight }))
  expect(Math.abs(afterExpandedOutput.top - afterExpandedUp)).toBeLessThan(80)
  expect(afterExpandedOutput.max - afterExpandedOutput.top).toBeGreaterThan(100)

  await page.mouse.wheel(0, 4000)
  await expect.poll(() => canvas.evaluate(element => Math.round(element.scrollHeight - element.scrollTop - element.clientHeight))).toBeLessThan(30)
})

async function emit(page: Page, detail: string) {
  await page.evaluate(detail => window.dispatchEvent(new CustomEvent('test-thinking-scroll', { detail })), detail)
}
