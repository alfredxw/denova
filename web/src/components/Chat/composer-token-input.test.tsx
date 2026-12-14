import { createRef, useLayoutEffect, useState } from 'react'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { ComposerTokenInput, type ComposerTokenInputHandle } from './composer-token-input'

describe('ComposerTokenInput', () => {
  it('preserves a new draft while a previous render synchronizes token suggestions', () => {
    const ref = createRef<ComposerTokenInputHandle>()
    const pendingSkills: string[] = []
    const readySkills = ['outline']
    function Composer({ suggestionsReady }: { suggestionsReady: boolean }) {
      const [value, setValue] = useState('')
      useLayoutEffect(() => {
        if (suggestionsReady) ref.current!.replaceActiveTriggerText('草稿')
      }, [suggestionsReady])
      return <ComposerTokenInput ref={ref} value={value} onChange={setValue}
        knownSkills={suggestionsReady ? readySkills : pendingSkills} />
    }
    const view = render(<Composer suggestionsReady={false} />)
    view.rerender(<Composer suggestionsReady />)
    expect(ref.current!.getValue()).toBe('草稿')
    expect(screen.getByRole('textbox')).toHaveValue('草稿')
  })

  it('deletes a recognized token atomically on Backspace and emits onTokenRemove', () => {
    const ref = createRef<ComposerTokenInputHandle>()
    const onTokenRemove = vi.fn()
    function Composer() {
      const [value, setValue] = useState('/skill text')
      return <ComposerTokenInput ref={ref} value={value} onChange={setValue}
        knownSkills={['skill']} onTokenRemove={onTokenRemove} />
    }
    render(<Composer />)
    const input = screen.getByRole('textbox')
    act(() => ref.current!.setSelectionRange('/skill'.length, '/skill'.length))
    fireEvent.keyDown(input, { key: 'Backspace' })
    expect(ref.current!.getValue()).toBe(' text')
    expect(onTokenRemove).toHaveBeenCalledExactlyOnceWith({ kind: 'skill', value: 'skill' })
  })

  it('ignores token Backspace during IME composition', () => {
    const ref = createRef<ComposerTokenInputHandle>()
    const onTokenRemove = vi.fn()
    function Composer() {
      const [value, setValue] = useState('/skill text')
      return <ComposerTokenInput ref={ref} value={value} onChange={setValue}
        knownSkills={['skill']} onTokenRemove={onTokenRemove} />
    }
    render(<Composer />)
    const input = screen.getByRole('textbox')
    act(() => ref.current!.setSelectionRange('/skill'.length, '/skill'.length))
    fireEvent.keyDown(input, { key: 'Backspace', isComposing: true })
    expect(ref.current!.getValue()).toBe('/skill text')
    expect(onTokenRemove).not.toHaveBeenCalled()
  })

  it('replaces an active trigger with a token and detects Chinese slash trigger', () => {
    const ref = createRef<ComposerTokenInputHandle>()
    const onTrigger = vi.fn()
    function Composer() {
      const [value, setValue] = useState('')
      return <ComposerTokenInput ref={ref} value={value} onChange={setValue} onTriggerChange={onTrigger} />
    }
    render(<Composer />)
    const input = screen.getByRole('textbox')
    fireEvent.change(input, { target: { value: '、out', selectionStart: 4 } })
    expect(onTrigger).toHaveBeenLastCalledWith({ kind: 'slash', query: 'out' })
    act(() => ref.current!.replaceActiveTriggerWithToken({ kind: 'skill', value: 'outline' }))
    expect(ref.current!.getValue()).toBe('/outline ')
  })
})
