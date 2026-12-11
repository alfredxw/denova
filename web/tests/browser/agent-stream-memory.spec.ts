import { writeFile } from 'node:fs/promises'
import type { AgentTimelineItem, TimelineStreamEvent } from '../../src/lib/agent-ui'
import { expect, test } from '../support/fixtures'
import { createAndOpenBook } from '../support/api'
import { openWritingAgent, submitAgentChatMessage } from '../support/agent-chat'

test('large tool loops do not clone completed results on subsequent stream chunks', async ({ page, request, context }) => {
  await createAndOpenBook(request, 'Large stream memory regression')
  // Count copied result characters rather than relying on a machine-specific
  // RSS threshold. This verifies incremental projection avoids O(N^2) cloning.
  await page.addInitScript(() => {
    const original = window.structuredClone
    let copiedResultCharacters = 0
    Object.defineProperty(window, '__copiedAgentResultCharacters', { get: () => copiedResultCharacters })
    window.structuredClone = ((value: unknown, options?: StructuredSerializeOptions) => {
      const item = value as { kind?: string; output?: unknown } | null
      if (item?.kind === 'tool' && typeof item.output === 'string') {
        copiedResultCharacters += item.output.length
      }
      return original(value, options)
    }) as typeof window.structuredClone
  })
  const frames: TimelineStreamEvent[] = []
  const history: AgentTimelineItem[] = []
  const result = 'Chapter evidence. '.repeat(2400)
  for (let i = 0; i < 200; i++) {
    const toolCallId = `read-${i}`
    const itemId = `tool:large-run:${toolCallId}`
    const input = { path: `chapter-${i}.md` }
    const inputText = JSON.stringify(input)
    frames.push(
      { event: 'item.delta', data: { id: itemId, kind: 'tool', tool_call_id: toolCallId, tool_name: 'read', input_delta: inputText, metadata: { run_id: 'large-run' } } },
      {
        event: 'item.upsert',
        data: {
          id: itemId,
          kind: 'tool',
          tool_call_id: toolCallId,
          tool_name: 'read',
          status: 'running',
          streaming: false,
          input_text: inputText,
          input,
          metadata: { run_id: 'large-run' },
        },
      },
      {
        event: 'item.upsert',
        data: {
          id: itemId,
          kind: 'tool',
          tool_call_id: toolCallId,
          tool_name: 'read',
          status: 'success',
          streaming: false,
          input_text: inputText,
          input,
          output: result,
          metadata: { run_id: 'large-run' },
        },
      },
    )
    history.push({
      id: itemId,
      kind: 'tool',
      tool_call_id: toolCallId,
      tool_name: 'read',
      status: 'success',
      streaming: false,
      input_text: inputText,
      input,
      output: result,
      metadata: { run_id: 'large-run' },
    })
  }
  frames.push(
    { event: 'item.delta', data: { id: 'answer', kind: 'assistant', text_delta: 'All 200 chapters read.', metadata: { run_id: 'large-run' } } },
    { event: 'item.complete', data: { id: 'answer', kind: 'assistant' } },
    { event: 'turn.done', data: { reason: 'stop' } },
  )
  history.push({ id: 'answer', kind: 'assistant', text: 'All 200 chapters read.', streaming: false, metadata: { run_id: 'large-run' } })
  let submitted = false
  await page.route(/\/api\/projects\/[^/]+\/agent-chat\/chat$/, route => {
    submitted = true
    return route.fulfill({
      headers: { 'content-type': 'text/event-stream' },
      body: frames.map(frame => `event: ${frame.event}\ndata: ${JSON.stringify(frame.data)}\n\n`).join(''),
    })
  })
  // A settled stream reloads its canonical page. Keep the mocked durable lane
  // consistent with the mocked stream so recovery cannot erase its results.
  await page.route('**/session/messages?*', route => submitted
    ? route.fulfill({ json: { messages: history, page: { has_more: false, total: history.length } } })
    : route.continue())
  await page.goto('/')
  const composer = await openWritingAgent(page)
  const cdp = await context.newCDPSession(page)
  await cdp.send('Performance.enable')
  await submitAgentChatMessage(page, composer, 'Read the chapter collection.')
  await expect(page.getByText('All 200 chapters read.', { exact: true })).toBeVisible()
  await expect(page.getByText('200 次工具调用', { exact: false })).toBeVisible()
  const copied = await page.evaluate(() => (window as unknown as { __copiedAgentResultCharacters: number }).__copiedAgentResultCharacters)
  expect(copied).toBeLessThan(result.length * 200 * 2)
  await page.screenshot({ path: test.info().outputPath('large-tool-loop.png') })
  const metrics = await cdp.send('Performance.getMetrics')
  const measurements = test.info().outputPath('stream-memory.json')
  await writeFile(measurements, JSON.stringify({
    results: 200, resultCharacters: result.length * 200, copiedResultCharacters: copied,
    heapUsedBytes: metrics.metrics.find(metric => metric.name === 'JSHeapUsedSize')?.value,
  }, null, 2))
  await test.info().attach('stream-memory.json', { contentType: 'application/json', path: measurements })
})
