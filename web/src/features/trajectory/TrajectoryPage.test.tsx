import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import i18next from '@/i18n'
import type { AgentRunTrace, GlobalAgentRunTraceSummary } from '@/lib/api'
import { toast } from '@/lib/toast'
import { TrajectoryRunHeader, TrajectoryRunList } from './TrajectoryPage'

vi.mock('@/lib/toast', () => ({ toast: { success: vi.fn(), error: vi.fn() } }))

const trace: AgentRunTrace = {
  summary: { id: 'run-long-complete-identity', created_at: '', path: '', status: 'success', events: 0, context_parts: 0, parent_run_id: 'parent' },
  records: [],
  children: [
    { id: 'child-1', agent_name: 'Writer', created_at: '', path: '', status: 'success', events: 0, context_parts: 0, llm_calls: 3, tool_calls: 2 },
    { id: 'child-old', agent_name: 'Reader', created_at: '', path: '', status: 'unavailable', events: 0, context_parts: 0 },
  ],
}

const makeRun = (overrides: Partial<GlobalAgentRunTraceSummary>): GlobalAgentRunTraceSummary => ({
  id: 'run-id', created_at: '2026-08-26T15:34:51Z', path: 'trajectory.jsonl', status: 'success',
  events: 12, context_parts: 3, duration_ms: 250_000, llm_calls: 21, tool_calls: 27, content_captured: true,
  agent_kind: 'ide', project_id: 'test-book', project_name: 'TestBook', session_id: 'session-default', session_title: 'Session title', trajectory_uri: 'trajectory:default',
  ...overrides,
})

describe('TrajectoryPage components', () => {
  const writeText = vi.fn()
  beforeEach(async () => {
    vi.clearAllMocks()
    writeText.mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    await i18next.changeLanguage('en-US')
  })

  it('copies the exact ID and resource URI and reports clipboard failure', async () => {
    render(<TrajectoryRunHeader trace={trace} trajectoryURI="trajectory://projects/book/runs/run-long-complete-identity" onOpenRun={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: /^Copy Run ID$/ }))
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(trace.summary.id))
    fireEvent.click(screen.getByRole('button', { name: 'Copy trajectory reference' }))
    await waitFor(() => expect(writeText).toHaveBeenCalledWith('trajectory://projects/book/runs/run-long-complete-identity'))
    writeText.mockRejectedValueOnce(new Error('clipboard denied'))
    fireEvent.click(screen.getByRole('button', { name: /^Copy Run ID$/ }))
    await waitFor(() => expect(toast.error).toHaveBeenCalled())
  })

  it('opens children and parent by exact Run identity and explains unavailable history', async () => {
    const open = vi.fn()
    render(<TrajectoryRunHeader trace={trace} trajectoryURI="trajectory:run" onOpenRun={open} />)
    expect(screen.queryByRole('button', { name: 'Open subagent: Writer' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Subagents (2)' }))
    fireEvent.click(screen.getByRole('button', { name: 'Open subagent: Writer' }))
    expect(open).toHaveBeenCalledWith('child-1')
    expect(screen.getByRole('button', { name: 'Open subagent: Reader' })).toBeDisabled()
    expect(screen.getByText(/Trace not captured/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Copy Run ID for Reader' }))
    await waitFor(() => expect(writeText).toHaveBeenCalledWith('child-old'))
    fireEvent.click(screen.getByRole('button', { name: 'Back to parent Run' }))
    expect(open).toHaveBeenCalledWith('parent')
  })

  it('shows each project once and keeps session identifiers out of the visual hierarchy', () => {
    const runs = [
      makeRun({ id: 'selected-run', session_id: 'session-first', session_title: 'Read the outline', trajectory_uri: 'trajectory:selected', agent_kind: 'ide' }),
      makeRun({ id: 'second-run', session_id: 'session-second', session_title: 'Continue the chapter', trajectory_uri: 'trajectory:second', agent_kind: 'writer' }),
      makeRun({ id: 'no-session-one', session_id: undefined, session_title: undefined, trajectory_uri: 'trajectory:no-session-one' }),
      makeRun({ id: 'no-session-two', session_id: undefined, session_title: undefined, trajectory_uri: 'trajectory:no-session-two' }),
      makeRun({ id: 'agents-run', project_id: 'agents', project_name: 'Agents', session_id: 'session-agents', session_title: 'Profile review', trajectory_uri: 'trajectory:agents' }),
    ]
    render(<TrajectoryRunList runs={runs} selectedRunURI="trajectory:selected" onSelect={vi.fn()} />)
    expect(screen.getAllByText('TestBook')).toHaveLength(1)
    expect(screen.getAllByText('Agents')).toHaveLength(1)
    expect(screen.getByText('Read the outline')).toBeInTheDocument()
    expect(screen.getByText('Continue the chapter')).toBeInTheDocument()
    expect(screen.queryByText('session-first')).not.toBeInTheDocument()
    expect(screen.getAllByRole('button', { name: /TestBook · No session · 2 runs/ })).toHaveLength(1)
    expect(screen.getByText('ide')).toBeInTheDocument()
    expect(screen.queryByText('writer')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /TestBook · Continue the chapter .* 1 runs/ }))
    expect(screen.getByText('writer')).toBeInTheDocument()
  })
})
