import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { setConfiguredLocale } from '@/i18n'
import type { ToolCallChatMessage } from '@/lib/api'
import { MessageItem } from './MessageItem'
import { formatToolJSON, inspectToolMessage } from './ToolInspectorDialog'
import { ToolExecutionBlock } from './message-tool'
import { workspaceToolDetailAdapters } from './tool-detail/workspace'

vi.mock('@/components/monaco/DenovaMonaco', () => ({
  DenovaMonacoEditor: ({ value, options }: { value: string; options: { ariaLabel: string; readOnly: boolean } }) => <textarea aria-label={options.ariaLabel} value={value} readOnly={options.readOnly} />,
}))

afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals(); act(() => setConfiguredLocale('zh-CN')) })

describe('ToolExecutionBlock & tool details', () => {
  it.each(['read', 'write', 'bash', 'prepare_interactive_turn'])(
    'keeps %s compact until opened and preserves expanded state across streaming completion',
    (name) => {
      const msg = { id: `streaming-${name}`, role: 'tool_call' as const, name, status: 'running' as const, streaming: true }
      const input = JSON.stringify({ path: 'chapter.md', command: 'echo progress' })
      const { container, rerender } = render(<ToolExecutionBlock message={{ ...msg, args: '' }} />)
      const header = container.querySelector('[data-nova-tool-header]') as HTMLElement
      expect(header).toBeDisabled()
      rerender(<ToolExecutionBlock message={{ ...msg, args: input }} />)
      expect(container.querySelector('[data-nova-tool-input-stream]')).not.toBeInTheDocument()
      fireEvent.click(header)
      expect(container.querySelector('[data-nova-tool-input-stream]')).toHaveAttribute('aria-busy', 'true')
      rerender(<ToolExecutionBlock message={{ ...msg, args: input, streaming: false, status: 'success', result: 'Completed' }} />)
      expect(header).toHaveAttribute('aria-expanded', 'true')
      fireEvent.click(header)
      expect(header).toHaveAttribute('aria-expanded', 'false')
    },
  )

  it('formats partial JSON input, keeps non-JSON raw, opens delegated sessions, and auto-expands approvals', async () => {
    const opened: string[] = []
    const { container, rerender } = render(<ToolExecutionBlock
      message={{ role: 'tool_call', name: 'task', args: JSON.stringify({ action: 'start', starts: [{ prompt: 'inspect' }] }), result: JSON.stringify({ results: [{ task: { ref: { agent: 'general-purpose', session: 'child-session', run: 'child-run' } } }] }), status: 'success', tool_presentation: { call: 'delegation', result: 'delegation' } }}
      onOpenSubAgentSession={(k) => opened.push(k)}
    />)
    fireEvent.click(container.querySelector('[data-nova-tool-header]') as HTMLElement)
    expect(opened).toEqual(['child-session/child-run'])

    rerender(<ToolExecutionBlock message={{ id: 's-json', role: 'tool_call', name: 'write', args: '{"path":"ch01.md","options":{"recursive":tr', status: 'running', streaming: true }} />)
    fireEvent.click(container.querySelector('[data-nova-tool-header]') as HTMLElement)
    await waitFor(() => expect(container.querySelector('[data-nova-tool-input-stream]')).toHaveTextContent('"recursive": true'))

    rerender(<ToolExecutionBlock message={{ id: 's-raw', role: 'tool_call', name: 'write', args: '*files* [link](https://example.com)', status: 'running', streaming: true }} />)
    expect(container.querySelector('[data-nova-tool-input-stream]')?.textContent).toBe('*files* [link](https://example.com)')

    rerender(<ToolExecutionBlock message={{ role: 'tool_call', name: 'bash', args: '{"command":"echo approval"}', status: 'running', streaming: false, ask: { schema: 'ask.pending.v1', id: 'app-1', tool_call_id: 'c1', agent_kind: 'writer', kind: 'tool_approval', status: 'pending', questions: [], approval: { tool_name: 'bash', command: 'echo approval', mode: 'ask', risk: 'low', rule_id: 'command-review', args_hash: 'h' } } }} />)
    expect(container.querySelector('[data-nova-tool-header]')).toHaveAttribute('aria-expanded', 'true')
    expect(container.querySelector('[data-tool-approval-panel]')).toHaveTextContent('echo approval')
  })

  it('formats partial read envelopes and dual line continuation offsets', () => {
    const dirMeta = JSON.stringify({ schema: 'resource.read.v1', status: 'partial', source: { kind: 'directory', path: '.' }, limits: { returned: 200, truncated: true }, recovery: { retryable: true, suggestion: 'Narrow path.' } })
    const { container, rerender } = render(<ToolExecutionBlock message={{ role: 'tool_call', name: 'read', args: '{"path":"."}', result: `${dirMeta}\nAGENTS.md`, status: 'success' }} />)
    expect(screen.getByText(/已返回当前批次/)).toBeInTheDocument()
    expect(container.querySelector('.lucide-triangle-alert')).not.toBeInTheDocument()

    const lineMeta = JSON.stringify({ schema: 'resource.read.v1', status: 'partial', source: { kind: 'file', path: 'long.txt' }, limits: { truncated: true, next_offset: 1, next_byte_offset: 65536 } })
    rerender(<ToolExecutionBlock message={{ role: 'tool_call', name: 'read', args: '{"path":"long.txt"}', result: `${lineMeta}\nfrag`, status: 'success' }} />)
    expect(screen.getByText(/offset=1、byte_offset=65536/)).toBeInTheDocument()
  })

  it('renders interactive rule check audits, submitted turns, and localized diagnostics', () => {
    const { container, rerender } = render(<ToolExecutionBlock message={{
      role: 'tool_call', name: 'prepare_interactive_turn', status: 'success',
      args: JSON.stringify({ action: '穿过蒸汽阀门', intent: '进入控制室', difficulty: 'hard', adjudication: { reason: '行动有风险', state_refs: [{ actor_id: 'protagonist', field_id: '体力' }] }, outcomes: { critical_failure: { result: '严重灼伤。' } } }),
      result: JSON.stringify({ dice: '1d20', rolls: [1], kept_roll: 1, bonus_total: 15, bonus_details: [{ kind: 'story', reason: 'Story-wide roll modifier.', value: 10 }], base_target: 20, total: 16, target: 25, outcome: 'critical_failure', result: '严重灼伤。' }),
    }} />)
    expect(container.querySelector('[data-nova-tool-summary]')).toHaveTextContent('大失败 · 严重灼伤。')
    fireEvent.click(container.querySelector('[data-nova-tool-header]') as HTMLElement)
    expect(container.querySelector('[data-nova-tool-detail-unified]')).toBeInTheDocument()
    expect(screen.getByText('全局检定修正')).toBeInTheDocument()
    expect(screen.getByText(/1d20 \[1\].*\+15.*16 \/ 25/)).toBeInTheDocument()

    rerender(<ToolExecutionBlock message={{
      role: 'tool_call', name: 'submit_interactive_turn', status: 'success',
      args: JSON.stringify({ choices: ['原地', '原地'], plan_update: { mode: 'replace_sections', sections: [{ heading: '## 下一幕', markdown: '跟进警报。' }] } }),
      result: JSON.stringify({ ready: false, module_status: { choices: 'rejected' }, diagnostics: [{ module: 'choices', code: 'duplicate_choice', path: '/choices/1' }], diagnostics_truncated: true, plan_update_detail: { retry_sections: ['## 未解决线索'] } }),
    }} />)
    expect(container.querySelector('[data-nova-tool-summary]')).toHaveTextContent('回合尚未就绪 · 2 个行动选项')
    expect(screen.getByText('行动选项存在重复。')).toBeInTheDocument()
    expect(screen.getByText('## 未解决线索')).toBeInTheDocument()
  })

  it('localizes edit failure diagnostics, overlap previews, and defers folded read details', () => {
    const edits = [{ old_string: 'a', new_string: 'b' }, { old_string: '长原文'.repeat(400) + 'TAIL', new_string: 'c' }, { old_string: 'missing', new_string: 'd' }]
    const errRes = '[tool error]\n' + JSON.stringify({ schema: 'workspace_change.tool_error.v1', code: 'invalid_edit', workspace_mutated: false, details: { path: 'state.md', issues: [{ edit_index: 1, code: 'overlap', details: { other_edit_index: 0 } }, { edit_index: 2, code: 'not_found' }] } })
    const { container, rerender } = render(<ToolExecutionBlock message={{ role: 'tool_call', name: 'edit', args: JSON.stringify({ path: 'state.md', edits }), status: 'error', result: errRes }} />)
    expect(container.querySelector('[data-nova-tool-summary]')).toHaveTextContent('第 2、3 项校验失败')
    fireEvent.click(container.querySelector('[data-nova-tool-header]') as HTMLElement)
    expect(container.querySelector('[data-nova-edit-index="1"]')).toHaveTextContent('与第 1 项的修改范围重叠')
    expect(container.querySelector('[data-nova-edit-index="1"]')).not.toHaveTextContent('TAIL')
    expect(container.querySelector('[data-nova-edit-index="2"]')).toHaveTextContent('未找到原文')

    setConfiguredLocale('en-US')
    rerender(<ToolExecutionBlock message={{ role: 'tool_call', name: 'edit', args: JSON.stringify({ path: 'state.md', edits }), status: 'error', result: errRes }} />)
    expect(container.querySelector('[data-nova-tool-summary]')).toHaveTextContent('Edits 2, 3 failed validation')

    const adapter = workspaceToolDetailAdapters.read
    if (adapter.layout === 'unified') throw new Error('expected split read adapter')
    const renderOutput = vi.spyOn(adapter, 'renderOutput')
    const readMsg = { role: 'tool_call' as const, name: 'read', args: '{"path":"ch.md"}', result: 'v1', status: 'success' as const }
    const { container: c2, rerender: r2 } = render(<ToolExecutionBlock message={readMsg} />)
    expect(renderOutput).not.toHaveBeenCalled()
    fireEvent.click(c2.querySelector('[data-nova-tool-header]') as HTMLElement)
    expect(renderOutput).toHaveBeenCalledTimes(1)
    r2(<ToolExecutionBlock message={{ ...readMsg }} />)
    expect(renderOutput).toHaveBeenCalledTimes(1)
    r2(<ToolExecutionBlock message={{ ...readMsg, result: 'v2' }} />)
    expect(renderOutput).toHaveBeenCalledTimes(2)
  })
})

describe('ToolInspector & JSON formatting', () => {
  it('enlarges expanded tools, copies exact raw input, follows live updates, and inspects Ask without controls', async () => {
    const copy = vi.fn().mockResolvedValue(undefined)
    vi.stubGlobal('navigator', { ...navigator, clipboard: { writeText: copy } })
    const raw = ' {"id":9223372036854775807,"command":"pwd"} '
    const message: ToolCallChatMessage = { id: 'call-1', role: 'tool_call', name: 'bash', args: raw, status: 'running' }
    const { container, rerender } = render(<MessageItem message={message} />)
    const header = container.querySelector('[data-nova-tool-header]')!
    expect(screen.queryByRole('button', { name: '查看工具详情' })).not.toBeInTheDocument()
    fireEvent.click(header)
    fireEvent.click(within(header.parentElement!).getByRole('button', { name: '查看工具详情' }))
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('tab', { name: '原始数据' }))
    expect((await within(dialog).findByRole('textbox', { name: '输入' }) as HTMLTextAreaElement).value).toContain('9223372036854775807')
    fireEvent.click(within(dialog).getAllByRole('button', { name: '复制原文' })[0])
    expect(copy).toHaveBeenCalledWith(raw)
    rerender(<MessageItem message={{ ...message, status: 'success', result: 'finished\nraw output' }} />)
    expect(within(dialog).getByRole('textbox', { name: '输出' })).toHaveValue('finished\nraw output')
    fireEvent.click(within(dialog).getByRole('button', { name: '关闭' }))

    rerender(<MessageItem message={{ role: 'ask', ask: { schema: 'ask.pending.v1', id: 'ask-1', tool_call_id: 'call-ask', agent_kind: 'ide', status: 'pending', questions: [{ id: 'q1', question: 'Which chapter?' }] } }} />)
    fireEvent.click(screen.getByRole('button', { name: '查看工具详情' }))
    const askDialog = await screen.findByRole('dialog')
    expect(within(askDialog).getByText('Which chapter?')).toBeVisible()
    expect(within(askDialog).queryByRole('textbox')).not.toBeInTheDocument()

    expect(formatToolJSON('{"id":9223372036854775807,"id":1}')).toEqual({ language: 'json', text: '{\n  "id": 9223372036854775807,\n  "id": 1\n}' })
    expect(formatToolJSON('{"a":1,}')).toEqual({ text: '{"a":1,}', language: 'plaintext' })
    expect(inspectToolMessage({ id: 'c1', role: 'tool_call', name: 'bash', args: ' {} ', result: JSON.stringify({ schema: 'process.result.v1', output_truncated: true }) + '\npg' })).toMatchObject({ callId: 'c1', truncated: true })
  })
})
