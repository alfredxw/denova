import { expect, it } from 'vitest'
import type { AgentUIMessage } from '@/lib/agent-ui'
import { appendDataMessage, markPlanUIMessageAction } from './agent-chat-state'

it('keeps parallel questions ordered without duplicating rediscovered cards', () => {
  let messages: AgentUIMessage[] = []
  const update = (fn: (value: AgentUIMessage[]) => AgentUIMessage[]) => { messages = fn(messages) }
  for (const id of ['first', 'second', 'first']) appendDataMessage(update, 'data-agent-ask', { id, status: 'pending' })
  expect(messages).toHaveLength(2)
  appendDataMessage(update, 'data-agent-ask', { id: 'first', status: 'answered' })
  expect(messages.map(message => message.data)).toEqual([{ id: 'first', status: 'answered' }, { id: 'second', status: 'pending' }])
})

it('marks action state on proposed_plan items', () => {
  const messages: AgentUIMessage[] = [{
    id: 'msg-plan',
    kind: 'proposed_plan',
    status: 'running',
    data: { id: 'plan-1', content: 'Outline', status: 'pending' },
  }]
  const updated = markPlanUIMessageAction(
    messages,
    { messageId: 'msg-plan', partId: 'plan-1', partIndex: 0, type: 'proposed_plan' },
    'approved',
  )
  expect(updated[0]).toMatchObject({
    kind: 'proposed_plan',
    status: 'success',
    data: { id: 'plan-1', plan_action: 'approved', status: 'success' },
  })
})
