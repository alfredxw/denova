import { describe, expect, it } from 'vitest'
import { agentViewToRenderMessage, buildAgentMessageViews } from './agent-message-view'
import type { AgentTimelineItem } from './agent-ui'
import { createAgentToolMessage } from './agent-ui-message'
import { completeToolMessage, updateToolMessageInput } from '@/features/interactive/components/story-stage/live-stream-messages'

describe('tool inspection projection', () => {
  it('preserves Game history and streaming arguments through tool completion', () => {
    const input = ' {"id":9223372036854775807,"id":1} '
    const history = createAgentToolMessage({ name: 'custom', state: 'output-available', input, output: 'done' })
    const started = createAgentToolMessage({ name: 'custom', state: 'input-streaming', input: input.slice(0, 10) })
    const completed = completeToolMessage(updateToolMessageInput(started, input), 'done')
    for (const message of [history, completed]) {
      expect(agentViewToRenderMessage(buildAgentMessageViews([message])[0])).toMatchObject({ args: input, args_preview: false, result: 'done' })
    }
  })

  it('prefers recorded input_text over parsed input and preserves output truncation flag', () => {
    const input = ' {"id":9223372036854775807,"id":1} '
    const messages: AgentTimelineItem[] = [{
      id: 'tool:c1',
      kind: 'tool',
      tool_call_id: 'c1',
      tool_name: 'custom',
      status: 'success',
      streaming: false,
      input: { id: 1 },
      input_text: input,
      output: 'raw\n',
      display_truncated: true,
    }]
    expect(agentViewToRenderMessage(buildAgentMessageViews(messages)[0])).toMatchObject({
      args: input,
      args_preview: false,
      result: 'raw\n',
      result_truncated: true,
    })
  })

  it('identifies parsed-only streaming input without input_text as a preview', () => {
    const messages: AgentTimelineItem[] = [{
      id: 'tool:c1',
      kind: 'tool',
      tool_call_id: 'c1',
      tool_name: 'custom',
      status: 'running',
      streaming: true,
      input: { text: 'partial' },
    }]
    expect(agentViewToRenderMessage(buildAgentMessageViews(messages)[0])).toMatchObject({
      args: '{"text":"partial"}',
      args_preview: true,
      streaming: true,
    })
  })
})
