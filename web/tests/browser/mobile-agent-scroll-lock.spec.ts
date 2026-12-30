import type { TimelineStreamEvent } from '../../src/lib/agent-ui'
import { expect, test, type Page } from '../support/fixtures'
import { createAndOpenBook } from '../support/api'

test.use({ hasTouch: true, isMobile: true })

const runId = 'touch-scroll-run'
const thinkingId = 'touch-thinking-id'
const sse = (frames: TimelineStreamEvent[]) => frames.map(frame => `event: ${frame.event}\ndata: ${JSON.stringify(frame.data)}\n\n`).join('')

async function swipe(page: Page, x: number, y1: number, y2: number) {
  const client = await page.context().newCDPSession(page)
  await client.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x, y: y1 }] })
  for (let i = 1; i <= 8; i++) {
    await client.send('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: [{ x, y: y1 + (y2 - y1) * i / 8 }] })
    await page.waitForTimeout(20)
  }
  await client.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] })
  await client.detach()
}

test('mobile touch scroll up is preserved while thinking streams', async ({ page, request }) => {
  test.setTimeout(90_000)
  await createAndOpenBook(request, 'Mobile Touch Scroll E2E')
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
    active: true, status: 'running', phase: 'running', task_id: 'touch-task', active_operation_id: runId, stream_attached: true,
  } }))
  await page.addInitScript(() => {
    const originalFetch = window.fetch.bind(window)
    window.fetch = async (...args) => {
      const response = await originalFetch(...args)
      if (!response.headers.has('x-test-touch-scroll')) return response
      const bytes = new Uint8Array(await response.arrayBuffer())
      let listener: EventListener
      return new Response(new ReadableStream({
        start(controller) {
          controller.enqueue(bytes)
          listener = event => controller.enqueue(new TextEncoder().encode((event as CustomEvent<string>).detail))
          window.addEventListener('test-touch-scroll', listener)
        },
        cancel() { window.removeEventListener('test-touch-scroll', listener) },
      }), { headers: { 'content-type': 'text/event-stream' } })
    }
  })
  const initial = sse([{
    event: 'item.delta',
    data: { id: thinkingId, kind: 'reasoning', text_delta: '移动端思考内容。'.repeat(40), metadata: { run_id: runId, display_segment_id: thinkingId } },
  }])
  await page.route('**/chat/stream?*', route => route.fulfill({
    headers: { 'content-type': 'text/event-stream', 'x-test-touch-scroll': 'true' },
    body: initial,
  }))
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/')
  await page.getByRole('tab', { name: 'Agent', exact: true }).click()
  const canvas = page.locator('.nova-chat-canvas:visible').last()
  await expect(canvas).toBeVisible()
  await expect(page.locator('[data-thinking-content]').filter({ visible: true }).first()).toBeVisible()
  await expect.poll(() => canvas.evaluate(el => Math.round(el.scrollHeight - el.scrollTop - el.clientHeight))).toBeLessThan(40)
  const before = await canvas.evaluate(el => el.scrollTop)
  await swipe(page, 195, 300, 650)
  await expect.poll(() => canvas.evaluate(el => Math.round(el.scrollHeight - el.scrollTop - el.clientHeight))).toBeGreaterThan(100)
  const afterSwipe = await canvas.evaluate(el => ({ top: el.scrollTop, max: el.scrollHeight - el.clientHeight }))
  expect(afterSwipe.top).toBeLessThan(before - 100)

  await page.evaluate(frame => window.dispatchEvent(new CustomEvent('test-touch-scroll', { detail: frame })), sse([{
    event: 'item.delta',
    data: { id: thinkingId, kind: 'reasoning', text_delta: '更多流式思考内容。'.repeat(40), metadata: { run_id: runId, display_segment_id: thinkingId } },
  }]))
  await page.waitForTimeout(900)
  const afterOutput = await canvas.evaluate(el => ({ top: el.scrollTop, max: el.scrollHeight - el.clientHeight }))
  console.log('TOUCH_METRICS', JSON.stringify({ before, afterSwipe, afterOutput }))
  expect(Math.abs(afterOutput.top - afterSwipe.top)).toBeLessThan(80)
  expect(afterOutput.max - afterOutput.top).toBeGreaterThan(100)

  // Fast real-device swipes can take over scrolling before pointermove fires.
  // A touchmove-only downward gesture must still release bottom-follow.
  const jumpToBottom = page.locator('[data-nova-scroll-to-bottom]')
  if (await jumpToBottom.count()) await jumpToBottom.click()
  await page.waitForTimeout(400)
  if (await jumpToBottom.count()) await jumpToBottom.click()
  await expect.poll(() => canvas.evaluate(el => Math.round(el.scrollHeight - el.scrollTop - el.clientHeight))).toBeLessThan(40)
  const beforeTouchOnly = await canvas.evaluate(el => el.scrollTop)
  await canvas.evaluate(el => {
    const point = (y: number) => new Touch({ identifier: 7, target: el, clientX: 195, clientY: y })
    const start = point(300)
    const moved = point(560)
    el.dispatchEvent(new TouchEvent('touchstart', { bubbles: true, cancelable: true, touches: [start], targetTouches: [start], changedTouches: [start] }))
    el.dispatchEvent(new TouchEvent('touchmove', { bubbles: true, cancelable: true, touches: [moved], targetTouches: [moved], changedTouches: [moved] }))
    el.dispatchEvent(new TouchEvent('touchend', { bubbles: true, cancelable: true, touches: [], targetTouches: [], changedTouches: [moved] }))
    el.scrollTop -= 420
    el.dispatchEvent(new Event('scroll', { bubbles: true }))
  })
  await expect.poll(() => canvas.evaluate(el => Math.round(el.scrollHeight - el.scrollTop - el.clientHeight))).toBeGreaterThan(100)
  const afterTouchOnly = await canvas.evaluate(el => ({ top: el.scrollTop, max: el.scrollHeight - el.clientHeight }))
  expect(afterTouchOnly.top).toBeLessThan(beforeTouchOnly - 100)
  await page.evaluate(frame => window.dispatchEvent(new CustomEvent('test-touch-scroll', { detail: frame })), sse([{
    event: 'item.delta',
    data: { id: thinkingId, kind: 'reasoning', text_delta: '第三段流式思考内容。'.repeat(40), metadata: { run_id: runId, display_segment_id: thinkingId } },
  }]))
  await page.waitForTimeout(900)
  const afterTouchOnlyOutput = await canvas.evaluate(el => ({ top: el.scrollTop, max: el.scrollHeight - el.clientHeight }))
  expect(Math.abs(afterTouchOnlyOutput.top - afterTouchOnly.top)).toBeLessThan(80)
  expect(afterTouchOnlyOutput.max - afterTouchOnlyOutput.top).toBeGreaterThan(100)
})
