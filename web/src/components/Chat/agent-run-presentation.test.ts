import { expect, it } from 'vitest'
import { agentViewContent, buildAgentMessageViews } from '@/lib/agent-message-view'
import type { AgentUIMessage } from '@/lib/agent-ui'
import { buildAgentRunPresentation } from './agent-run-presentation'

it.each([false, true])('uses the actual execution state for a process without final prose: %s', (active) => {
  const views = buildAgentMessageViews([{
    id: 'thinking', kind: 'reasoning', text: 'Checking the result', metadata: { run_id: 'run' },
  }])
  expect(buildAgentRunPresentation(views, 0, active)?.sections).toMatchObject([
    { kind: 'process', active },
  ])
})

it.each(['ide', 'general', 'interactive_story'])('keeps completed and streaming cycles separate for %s', (agentKind) => {
  for (const streaming of [false, true]) {
    const messages: AgentUIMessage[] = [1, 2].map((cycle) => ({
      id: `reply-${cycle}`,
      kind: 'assistant',
      text: `Answer ${cycle}`,
      metadata: {
        run_id: 'same-run',
        agent_cycle: cycle,
        agent_kind: agentKind,
        display_segment_id: `reply-${cycle}`,
        display_phase: cycle === 1 ? 'progress' as const : 'final' as const,
      },
    }))
    const views = buildAgentMessageViews(messages)
    const first = buildAgentRunPresentation(views, 0, streaming)
    expect(first?.nextIndex).toBe(1)
    expect(first?.sections.map((section) => section.kind === 'message' && agentViewContent(section.view))).toEqual(['Answer 1'])
    const second = buildAgentRunPresentation(views, 1, streaming)
    expect(second?.nextIndex).toBe(2)
    expect(second?.sections.map((section) => section.kind === 'message' && agentViewContent(section.view))).toEqual(['Answer 2'])
  }
})

it('keeps a child journal with its own cycle inside the parent presentation', () => {
  const views = buildAgentMessageViews([
    {
      id: 'root', kind: 'assistant', text: 'Parent answer',
      metadata: { run_id: 'parent-run', agent_cycle: 1 },
    },
    {
      id: 'child', kind: 'reasoning', text: 'Child reasoning',
      metadata: { run_id: 'parent-run', agent_cycle: 7, subagent: true, subagent_session_id: 'child-session', agent_name: 'reviewer' },
    },
    {
      id: 'follow-up', kind: 'assistant', text: 'Follow-up answer',
      metadata: { run_id: 'parent-run', agent_cycle: 2 },
    },
  ])
  const presentation = buildAgentRunPresentation(views, 0, true)
  expect(presentation?.nextIndex).toBe(2)
  expect(presentation?.sections.flatMap((section) => section.kind === 'process' ? section.views : [section.view])).toEqual(views.slice(0, 2))
})
