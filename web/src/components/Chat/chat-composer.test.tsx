import { createRef, useLayoutEffect, useState } from 'react'
import { act, fireEvent, render, renderHook, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { AgentQuickPromptSettings } from '@/features/settings/types'
import type { SessionSummary } from '@/lib/api'
import { AgentComposerControls } from './AgentComposerControls'
import { AttachmentPreviewScopeProvider, ComposerAttachmentTray, SentMessageAttachments } from './ComposerAttachments'
import { applyInputPrefill } from './InputArea'
import { inputCommandValue, useInputCommands, type CommandScope } from './InputCommandMenu'
import { SessionHistoryPopover } from './SessionHistoryPopover'
import { TokenUsageDialog } from './TokenUsagePanel'
import { ComposerTokenInput, type ComposerTokenInputHandle } from './composer-token-input'
import { searchInputCommands } from './input-command-search'
import { formatCompactSessionTime } from './session-time'

describe('ComposerTokenInput', () => {
  it('preserves the IME marked range until Chinese text replaces it', () => {
    function DraftBox() {
      const [value, setValue] = useState('前后')
      return <ComposerTokenInput value={value} onChange={setValue} />
    }
    render(<DraftBox />)
    const input = screen.getByRole<HTMLTextAreaElement>('textbox')
    fireEvent.compositionStart(input)
    for (const pinyin of ['n', 'ni', 'nihao']) {
      fireEvent.input(input, {
        isComposing: true, inputType: 'insertCompositionText', data: pinyin,
        target: { value: `前${pinyin}后`, selectionStart: 1, selectionEnd: 1 + pinyin.length },
      })
      expect([input.selectionStart, input.selectionEnd]).toEqual([1, 1 + pinyin.length])
    }
    fireEvent.input(input, { isComposing: true, target: { value: '前你好后', selectionStart: 3, selectionEnd: 3 } })
    fireEvent.compositionEnd(input, { data: '你好' })
    expect(input).toHaveValue('前你好后')
    expect([input.selectionStart, input.selectionEnd]).toEqual([3, 3])
  })

  it('preserves drafts across suggestion sync, deletes tokens atomically (except IME), and handles Chinese slash trigger', () => {
    const ref = createRef<ComposerTokenInputHandle>()
    const onTokenRemove = vi.fn(), onTrigger = vi.fn()
    function DraftBox({ ready }: { ready: boolean }) {
      const [value, setValue] = useState('')
      useLayoutEffect(() => { if (ready) ref.current!.replaceActiveTriggerText('草稿') }, [ready])
      return <ComposerTokenInput ref={ref} value={value} onChange={setValue} knownSkills={ready ? ['outline'] : []} />
    }
    const { rerender } = render(<DraftBox ready={false} />)
    rerender(<DraftBox ready />)
    expect(ref.current!.getValue()).toBe('草稿')

    function TokenBox() {
      const [value, setValue] = useState('/skill text')
      return <ComposerTokenInput ref={ref} value={value} onChange={setValue} knownSkills={['skill']} onTokenRemove={onTokenRemove} onTriggerChange={onTrigger} />
    }
    rerender(<TokenBox />)
    const input = screen.getByRole('textbox')
    act(() => ref.current!.setSelectionRange(6, 6))
    fireEvent.keyDown(input, { key: 'Backspace', isComposing: true })
    expect(onTokenRemove).not.toHaveBeenCalled()
    fireEvent.keyDown(input, { key: 'Backspace' })
    expect(ref.current!.getValue()).toBe(' text')
    expect(onTokenRemove).toHaveBeenCalledExactlyOnceWith({ kind: 'skill', value: 'skill' })

    fireEvent.change(input, { target: { value: '、out', selectionStart: 4 } })
    expect(onTrigger).toHaveBeenLastCalledWith({ kind: 'slash', query: 'out' })
    act(() => ref.current!.replaceActiveTriggerWithToken({ kind: 'skill', value: 'outline' }))
    expect(ref.current!.getValue()).toBe('/outline ')

    // External reference tokens sync into the composer and render highlighted mirror spans.
    function ExternalTokenBox({ files }: { files: string[] }) {
      const [value, setValue] = useState('')
      return (
        <ComposerTokenInput
          ref={ref}
          value={value}
          onChange={setValue}
          knownFiles={files}
          externalTokens={files.map((f) => ({ kind: 'file' as const, value: f }))}
        />
      )
    }
    const { container: extContainer } = render(<ExternalTokenBox files={['chapters/ch01.md']} />)
    expect(ref.current!.getValue()).toBe('@chapters/ch01.md ')
    expect(extContainer.querySelector('.nova-composer-token')).toHaveTextContent('@chapters/ch01.md')
  })
})

describe('useInputCommands, searchInputCommands & applyInputPrefill', () => {
  const quickPrompts: AgentQuickPromptSettings[] = [
    { id: 'first', name: '/new', prompt: 'Discuss', enabled: true, behavior: 'send' },
    { id: 'second', name: '/new', prompt: 'Review', enabled: true, behavior: 'fill' },
    { id: 'hidden', name: 'Hidden', prompt: 'Hidden', enabled: false, behavior: 'fill' },
    { id: 'ideas', name: '梳理思路', prompt: 'Explore', enabled: true, behavior: 'fill' },
  ]

  it('keeps prompt IDs unique, ranks matches by position, respects scope, and handles prefill modes', () => {
    const { result } = renderHook(({ scope }: { scope: CommandScope }) => useInputCommands({
      scope, skills: [{ name: 'new', description: 'Reserved' }, { name: 'code-review', description: 'Review' }], quickPrompts, goalEnabled: false,
    }), { initialProps: { scope: 'all' as CommandScope } })
    act(() => result.current.setCommandQuery(''))
    expect(new Set(result.current.filteredCommands.map(inputCommandValue)).size).toBe(result.current.filteredCommands.length)
    expect(result.current.filteredSkillCommands.map(({ command }) => command.cmd)).toEqual(['/code-review'])
    expect(result.current.filteredBuiltinCommands.some(({ command }) => command.cmd === '/goal')).toBe(false)

    act(() => result.current.setCommandQuery('思路'))
    expect(result.current.filteredQuickPromptCommands).toMatchObject([{ index: 0, command: { id: 'ideas' } }])
    act(() => result.current.setCommandQuery('core'))
    expect(result.current.filteredCommands.map(({ cmd }) => cmd)).toEqual(['/code-review'])

    expect(searchInputCommands(['/check-core', '/code-review', '/core', '/code-review-core'], 'core', (n) => n)).toEqual(['/code-review', '/core', '/code-review-core', '/check-core'])
    expect(searchInputCommands(['code-review'], 'covi', (n) => n)).toEqual([])

    expect(applyInputPrefill('existing draft', { prompt: 'rep', nonce: 1, mode: 'replace' })).toBe('rep')
    expect(applyInputPrefill('existing draft  ', { prompt: 'quick', nonce: 2, mode: 'append' })).toBe('existing draft\n\nquick')
    expect(applyInputPrefill('   ', { prompt: 'quick', nonce: 3, mode: 'append' })).toBe('quick')
  })
})

describe('ComposerAttachments, AgentComposerControls, SessionHistoryPopover & TokenUsageDialog', () => {
  it('previews draft and persisted attachments without removing them', () => {
    const onRemove = vi.fn()
    const file = new File(['image'], 'draft.png', { type: 'image/png' })
    const { rerender } = render(<ComposerAttachmentTray items={[{ id: 'd1', file, previewURL: 'blob:draft' }]} onRemove={onRemove} />)
    fireEvent.click(screen.getByRole('button', { name: '预览 draft.png' }))
    expect(screen.getByRole('dialog', { name: 'draft.png' })).toBeInTheDocument()
    expect(onRemove).not.toHaveBeenCalled()

    const attID = 'att_0123456789abcdef0123456789abcdef'
    const expectedURL = `/api/projects/project%20one/attachments/${attID}?scope=story&scope_id=story%2Fone`
    rerender(<AttachmentPreviewScopeProvider projectId="project one" scope={{ kind: 'story', id: 'story/one' }}><SentMessageAttachments attachments={[{ id: attID, name: 'scene.png', media_type: 'image/png', size: 8 }]} /></AttachmentPreviewScopeProvider>)
    expect(screen.getByAltText('scene.png')).toHaveAttribute('src', expectedURL)
  })

  it('switches idle send to Resume when interruption is pending and disables when blocked', async () => {
    const onSend = vi.fn()
    const { rerender } = render(<AgentComposerControls generationActive={false} hasSendableContent={false} resumeAvailable onSend={onSend} sendDisabled={false} disabled={false} />)
    const resume = screen.getByRole('button', { name: '继续生成' })
    expect(resume).toHaveAttribute('data-action', 'resume')
    await userEvent.click(resume)
    expect(onSend).toHaveBeenCalledTimes(1)
    rerender(<AgentComposerControls generationActive={false} hasSendableContent={false} resumeAvailable onSend={onSend} sendDisabled disabled={false} />)
    expect(screen.getByRole('button', { name: '继续生成' })).toBeDisabled()
  })

  it('searches and switches sessions, closes before async switch settles, and formats compact session times', async () => {
    const user = userEvent.setup()
    const now = Date.now()
    const list: SessionSummary[] = [
      { id: 's-a', title: 'Running draft', created_at: new Date(now - 12 * 60_000).toISOString(), updated_at: new Date(now - 11 * 60_000).toISOString(), message_count: 4, running: true, active: true },
      { id: 's-b', title: 'Character notes', created_at: new Date(now - 4 * 3600_000).toISOString(), updated_at: new Date(now - 3 * 3600_000).toISOString(), message_count: 2, running: false, active: false },
    ]
    let resolveSwitch!: () => void
    const onSwitch = vi.fn(() => new Promise<void>((r) => { resolveSwitch = r })), onManage = vi.fn()
    render(<SessionHistoryPopover sessions={list} activeSessionId="s-a" onSwitch={onSwitch} onManage={onManage} />)
    await user.click(screen.getByRole('button', { name: '会话历史' }))
    expect(screen.getByText('11m')).toBeInTheDocument()
    await user.type(screen.getByRole('combobox', { name: '搜索会话' }), 'Character')
    expect(screen.queryByText('Running draft')).not.toBeInTheDocument()
    await user.click(screen.getByRole('option', { name: '切换到会话 Character notes' }))
    expect(onSwitch).toHaveBeenCalledWith('s-b')
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
    await act(async () => resolveSwitch())
    await user.click(screen.getByRole('button', { name: '会话历史' }))
    await user.click(screen.getByRole('button', { name: '管理全部会话' }))
    expect(onManage).toHaveBeenCalledOnce()

    const refNow = Date.UTC(2026, 7, 29, 12, 0, 0)
    expect(formatCompactSessionTime(refNow - 1_000, refNow)).toBe('1s')
    expect(formatCompactSessionTime(refNow - 11 * 60_000, refNow)).toBe('11m')
    expect(formatCompactSessionTime(refNow - 3 * 86_400_000, refNow)).toBe('3d')
    expect(formatCompactSessionTime('invalid', refNow)).toBe('')
  })

  it('displays external aggregate token totals and cache write breakdowns', () => {
    const { rerender } = render(<TokenUsageDialog open onOpenChange={vi.fn()} messages={[{ id: 'ext', role: 'token_usage', run_id: 'op', prompt_tokens: 300, completion_tokens: 150, total_tokens: 450 }]} />)
    expect(screen.getByText('引擎仅提供累计用量，未提供逐次调用明细。')).toBeInTheDocument()
    expect(screen.queryByText('缓存写入')).not.toBeInTheDocument()
    rerender(<TokenUsageDialog open onOpenChange={vi.fn()} messages={[{ id: 'ant', role: 'token_usage', run_id: 'r', prompt_tokens: 10100, cached_prompt_tokens: 8000, cache_write_prompt_tokens: 2000, uncached_prompt_tokens: 2100, cache_hit_rate: 0.792, completion_tokens: 50, total_tokens: 10150, model_calls: 1, usage_calls: [{ index: 1, prompt_tokens: 10100, cached_prompt_tokens: 8000, cache_write_prompt_tokens: 2000, uncached_prompt_tokens: 2100, cache_hit_rate: 0.792, completion_tokens: 50, total_tokens: 10150 }] }]} />)
    expect(screen.getByText('缓存写入')).toBeInTheDocument()
    expect(screen.getAllByText('2,000').length).toBeGreaterThanOrEqual(2)
  })
})
