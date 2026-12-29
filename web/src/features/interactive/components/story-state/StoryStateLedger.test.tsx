import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { Snapshot, TurnEvent } from '../../types'
import { StoryStateDetails, StoryStateLedger } from './StoryStateLedger'

const turn: TurnEvent = {
  id: 't1',
  parent_id: null,
  branch_id: 'main',
  ts: '',
  user: '进入',
  narrative: '走进山门。',
  state_delta: { actor_ops: [{ op: 'set', actor_id: 'hero', field_id: 'name', value: '王二狗' }] },
}

const snapshot: Snapshot = {
  story_id: 's1',
  branch_id: 'main',
  turns: [turn],
  current_turn: turn,
  state: {
    actors: {
      hero: { name: '王二狗', role: 'protagonist', state: { identity: '核心弟子', location: '山门' } },
      companion: { name: '柳听蝉', role: 'npc', state: { mood: '平静' } },
    },
    scene: '山门',
  },
}

describe('StoryStateLedger sticky navigation', () => {
  const originalIO = globalThis.IntersectionObserver

  afterEach(() => {
    if (originalIO) globalThis.IntersectionObserver = originalIO
    else Reflect.deleteProperty(globalThis, 'IntersectionObserver')
  })

  it('marks stage navigation stuck only while expanded and scrolled above the scroll container', () => {
    let callback: IntersectionObserverCallback | null = null
    let observedRoot: Element | Document | null | undefined
    const disconnect = vi.fn()

    class MockIntersectionObserver implements IntersectionObserver {
      readonly root: Element | Document | null
      readonly rootMargin = '0px'
      readonly scrollMargin = '0px'
      readonly thresholds = [0]
      constructor(cb: IntersectionObserverCallback, options?: IntersectionObserverInit) {
        callback = cb
        this.root = options?.root ?? null
        observedRoot = this.root
      }
      observe() {}
      unobserve() {}
      disconnect() { disconnect() }
      takeRecords(): IntersectionObserverEntry[] { return [] }
    }
    globalThis.IntersectionObserver = MockIntersectionObserver

    const { container } = render(
      <div className="nova-chat-canvas" style={{ overflowY: 'auto' }}>
        <StoryStateLedger snapshot={snapshot} displayPreference="preview" onDisplayPreferenceChange={vi.fn()} />
      </div>,
    )

    const scroller = container.querySelector('.nova-chat-canvas')
    const nav = container.querySelector('.story-state-ledger__navigation')
    expect(observedRoot).toBe(scroller)
    expect(nav).not.toHaveAttribute('data-stuck')

    const emit = (isIntersecting: boolean, top: number, rootTop = 100, rootHeight = 600) => {
      act(() => {
        callback?.([{
          isIntersecting,
          boundingClientRect: { top } as DOMRectReadOnly,
          rootBounds: { top: rootTop, height: rootHeight } as DOMRectReadOnly,
        } as IntersectionObserverEntry], {} as IntersectionObserver)
      })
    }

    // Scrolled past the top of the scroll container -> stuck
    emit(false, 80, 100, 600)
    expect(nav).toHaveAttribute('data-stuck', 'true')

    // Scrolled back into view -> unstuck
    emit(true, 100, 100, 600)
    expect(nav).not.toHaveAttribute('data-stuck')

    // Card sits below the scroll viewport -> unstuck
    emit(false, 900, 100, 600)
    expect(nav).not.toHaveAttribute('data-stuck')

    // Collapsing disconnects observer and clears stuck state
    emit(false, 60, 100, 600)
    expect(nav).toHaveAttribute('data-stuck', 'true')
    fireEvent.click(screen.getByRole('button', { name: '折叠状态面板' }))
    expect(nav).not.toHaveAttribute('data-stuck')
    expect(disconnect).toHaveBeenCalled()
  })

  it('does not attach a sticky observer in details presentation', () => {
    const observe = vi.fn()
    class MockIntersectionObserver implements IntersectionObserver {
      readonly root = null
      readonly rootMargin = '0px'
      readonly scrollMargin = '0px'
      readonly thresholds = [0]
      observe() { observe() }
      unobserve() {}
      disconnect() {}
      takeRecords(): IntersectionObserverEntry[] { return [] }
    }
    globalThis.IntersectionObserver = MockIntersectionObserver

    const { container } = render(<StoryStateDetails snapshot={snapshot} />)
    expect(observe).not.toHaveBeenCalled()
    expect(container.querySelector('.story-state-ledger__navigation')).not.toHaveAttribute('data-stuck')
  })

  it('preserves scrollTop via a self-trimming floor when switching to a shorter tab and clears it on collapse', () => {
    const { container } = render(
      <div className="nova-chat-canvas" style={{ overflowY: 'auto' }}>
        <StoryStateLedger snapshot={snapshot} displayPreference="preview" onDisplayPreferenceChange={vi.fn()} />
        <div data-nova-chat-bottom-spacer />
      </div>,
    )

    const scroller = container.querySelector<HTMLElement>('.nova-chat-canvas')!
    const ledger = container.querySelector<HTMLElement>('.story-state-ledger')!
    const floor = ledger.nextElementSibling as HTMLElement
    const spacer = container.querySelector<HTMLElement>('[data-nova-chat-bottom-spacer]')!

    let naturalHeight = 1100
    let scrollTop = 300
    Object.defineProperty(scroller, 'clientHeight', { configurable: true, value: 800 })
    Object.defineProperty(scroller, 'scrollTop', {
      configurable: true,
      get: () => scrollTop,
      set: (value: number) => {
        const floorPx = Number.parseFloat(floor.style.height || '0')
        const max = Math.max(0, naturalHeight + floorPx - 800)
        scrollTop = Math.max(0, Math.min(value, max))
      },
    })
    scroller.getBoundingClientRect = () => ({ top: 0, bottom: 800, left: 0, right: 800, width: 800, height: 800, x: 0, y: 0, toJSON: () => ({}) }) as DOMRect
    const tabs = ledger.querySelector<HTMLElement>('[data-slot="tabs"]')!
    tabs.getBoundingClientRect = () => ({ top: 120, bottom: 600, left: 0, right: 800, width: 800, height: 480, x: 0, y: 120, toJSON: () => ({}) }) as DOMRect
    spacer.getBoundingClientRect = () => {
      const floorPx = Number.parseFloat(floor.style.height || '0')
      const bottom = naturalHeight + floorPx - scrollTop
      return ({ top: bottom - 120, bottom, left: 0, right: 800, width: 800, height: 120, x: 0, y: bottom - 120, toJSON: () => ({}) }) as DOMRect
    }

    // Switching to a shorter tab (naturalHeight shrinks by 300px) keeps scrollTop steady via floor.
    const companionTab = screen.getByRole('tab', { name: '柳听蝉' })
    naturalHeight = 800
    fireEvent.mouseDown(companionTab)
    expect(floor.style.height).toBe('300px')
    expect(scroller.scrollTop).toBe(300)

    // Scrolling up trims the floor smoothly until it disappears.
    scrollTop = 100
    fireEvent.scroll(scroller)
    expect(floor.style.height).toBe('100px')
    scrollTop = 0
    fireEvent.scroll(scroller)
    expect(floor.style.height).toBe('')

    // Re-create a floor, then collapse -> floor clears immediately.
    scrollTop = 300
    naturalHeight = 1100
    fireEvent.mouseDown(screen.getByRole('tab', { name: '王二狗' }))
    naturalHeight = 800
    fireEvent.mouseDown(companionTab)
    expect(floor.style.height).toBe('300px')
    fireEvent.click(screen.getByRole('button', { name: '折叠状态面板' }))
    expect(floor.style.height).toBe('')
  })
})
