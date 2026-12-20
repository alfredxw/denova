import { expect, it } from 'vitest'
import { tailItemReservesStreamingSpace } from './agent-chat-list-items'
import type { AgentChatListItem } from './AgentChatListRow'

function message(kind: string, role = 'assistant'): AgentChatListItem {
  if (kind === 'legacy') {
    return { kind: 'legacy-message', key: 'k', message: { role } as never, sourceIndex: 0 }
  }
  return { kind: 'message', key: 'k', view: { kind, content: '', metadata: {} } as never, sourceIndex: 0 }
}

it('reserves the streaming runway for a prose tail but not for a compaction card', () => {
  expect(tailItemReservesStreamingSpace([message('assistant')])).toBe(true)
  expect(tailItemReservesStreamingSpace([message('assistant'), message('context-compaction')])).toBe(false)
  expect(tailItemReservesStreamingSpace([
    message('context-compaction'),
    { kind: 'activity', key: 'activity', content: 'thinking' },
  ])).toBe(false)
  expect(tailItemReservesStreamingSpace([
    message('context-compaction'),
    message('assistant'),
  ])).toBe(true)
  expect(tailItemReservesStreamingSpace([message('legacy', 'context_compaction')])).toBe(false)
})
