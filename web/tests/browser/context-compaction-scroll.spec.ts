import { expect, test } from '../support/fixtures'
import { createAndOpenBook } from '../support/api'
import { openWritingAgent } from '../support/agent-chat'

test('context compaction summary uses the conversation scroller and expands without a nested scroll area', async ({ page, request }) => {
  await createAndOpenBook(request, 'Compaction Scroll E2E')
  const settings = await (await request.get('/api/settings')).json()
  await page.route(/\/api\/(?:projects\/[^/]+\/)?settings$/, route => route.fulfill({ json: { ...settings, effective: { ...settings.effective, theme: 'dark', language: 'zh-CN' } } }))
  const summary = Array.from({ length: 30 }, (_, i) => `第 ${i + 1} 段压缩摘要：保留人物冲突、时间线和待办事项，供后续续写使用。`).join('\n')
  const messages: unknown[] = []
  for (let i = 0; i < 40; i += 1) {
    messages.push({ id: `u-${i}`, kind: 'user', text: `历史问题 ${i}：请分析这一章的节奏。` })
    messages.push({ id: `a-${i}`, kind: 'assistant', text: `历史回答 ${i}：这一章围绕主线推进，建议保留冲突并补充细节。`, streaming: false, metadata: { run_id: `hist-${i}`, display_phase: 'final' } })
  }
  messages.push({
    id: 'compaction-1', kind: 'context_compaction', status: 'success', streaming: false, text: summary,
    data: { id: 'compaction-1', role: 'context_compaction', status: 'success', phase: 'model_step', runtime_managed: true, content: summary },
  })
  await page.route('**/session/messages?*', route => route.fulfill({ json: { messages, page: { has_more: false, total: messages.length } } }))
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto('/')
  await openWritingAgent(page)

  const canvas = page.locator('.nova-chat-canvas:visible').last()
  const summaryArea = page.getByTestId('context-compaction-summary')
  const cardRow = summaryArea.locator('xpath=ancestor::*[@data-nova-chat-row-key][1]')
  await expect(summaryArea).toBeVisible()
  await expect(page.locator('[data-nova-scroll-lock="context-compaction-summary"]')).toHaveCount(0)
  const geometry = await summaryArea.evaluate(element => ({
    scrollHeight: element.scrollHeight,
    clientHeight: element.clientHeight,
    overflowY: getComputedStyle(element).overflowY,
    canvas: (() => { const canvas = element.closest('.nova-chat-canvas') as HTMLElement; return { top: canvas.scrollTop, max: canvas.scrollHeight - canvas.clientHeight } })(),
  }))
  expect(geometry.canvas.max).toBeGreaterThan(400)
  expect(geometry.overflowY).not.toBe('auto')
  expect(geometry.overflowY).not.toBe('scroll')
  expect(geometry.scrollHeight).toBeGreaterThan(geometry.clientHeight)

  const expand = cardRow.getByRole('button', { name: '展开全文', exact: true })
  await expect(expand).toHaveAttribute('aria-expanded', 'false')
  const collapsedHeight = await summaryArea.evaluate(element => element.getBoundingClientRect().height)
  await expand.click()
  const collapse = cardRow.getByRole('button', { name: '收起', exact: true })
  await expect(collapse).toHaveAttribute('aria-expanded', 'true')
  await expect.poll(() => summaryArea.evaluate(element => element.getBoundingClientRect().height)).toBeGreaterThan(collapsedHeight + 100)
  await collapse.click()
  await expect(expand).toHaveAttribute('aria-expanded', 'false')

  await summaryArea.scrollIntoViewIfNeeded()
  const box = await summaryArea.boundingBox()
  expect(box).not.toBeNull()
  await page.mouse.move(box!.x + box!.width / 2, box!.y + box!.height / 2)
  const before = await canvas.evaluate(element => element.scrollTop)
  await page.mouse.wheel(0, -120)
  await expect.poll(() => canvas.evaluate(element => element.scrollTop)).toBeLessThan(before)
  const afterUp = await canvas.evaluate(element => element.scrollTop)
  await page.mouse.wheel(0, 120)
  await expect.poll(() => canvas.evaluate(element => element.scrollTop)).toBeGreaterThan(afterUp)
})
