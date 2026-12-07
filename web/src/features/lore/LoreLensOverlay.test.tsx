import { fireEvent, render, screen } from '@testing-library/react'
import { useRef } from 'react'
import { describe, expect, it, vi } from 'vitest'
import type { LoreItem } from '@/lib/api'
import { LoreLensOverlay } from './LoreLensOverlay'

vi.mock('./lore-lens-preferences', () => ({
  useOptionalLoreCategories: () => [],
}))

const sampleItem: LoreItem = {
  id: 'wen-zhaoye',
  name: '温照野',
  type: 'character',
  type_source: 'manual',
  enabled: true,
  importance: 'important',
  load_mode: 'auto',
  brief_description: '港城巡夜司执事，擅长潮汐剑术。',
  content: '常驻港城旧码头。',
  tags: [],
  keywords: [],
  created_at: '2026-12-07T00:00:00Z',
  updated_at: '2026-12-07T00:00:00Z',
}

function OverlayHarness() {
  const containerRef = useRef<HTMLDivElement | null>(null)
  return (
    <div ref={containerRef} data-testid="container">
      <div data-testid="scroller">
        <p>
          <span data-lore-lens-id="wen-zhaoye">温照野</span>
        </p>
      </div>
      <LoreLensOverlay
        containerRef={containerRef}
        projectId="project-1"
        items={[sampleItem]}
        enabled
        editable={false}
      />
    </div>
  )
}

function makeRect(top: number, height = 20): DOMRect {
  return {
    x: 40,
    y: top,
    top,
    left: 40,
    right: 120,
    bottom: top + height,
    width: 80,
    height,
    toJSON: () => ({}),
  } as DOMRect
}

describe('LoreLensOverlay', () => {
  it('keeps a pinned preview open during scroll while visible and closes once scrolled out of view', () => {
    render(<OverlayHarness />)
    const container = screen.getByTestId('container')
    const scroller = screen.getByTestId('scroller')
    const mention = screen.getByText('温照野')

    vi.spyOn(container, 'getBoundingClientRect').mockReturnValue({
      ...makeRect(0, 600),
      left: 0,
      right: 800,
      width: 800,
    })
    let mentionTop = 180
    vi.spyOn(mention, 'getBoundingClientRect').mockImplementation(() => makeRect(mentionTop))

    fireEvent.click(mention)
    const card = screen.getByTestId('lore-lens-card')
    const initialTop = card.style.top

    // Deferred scroll event with no movement leaves the pinned card mounted.
    fireEvent.scroll(scroller)
    expect(screen.getByTestId('lore-lens-card')).toBeInTheDocument()
    expect(screen.getByTestId('lore-lens-card').style.top).toBe(initialTop)

    // Small layout shift inside the container repositions instead of closing.
    mentionTop = 240
    fireEvent.scroll(scroller)
    expect(screen.getByTestId('lore-lens-card')).toBeInTheDocument()
    expect(screen.getByTestId('lore-lens-card').style.top).not.toBe(initialTop)

    // Scrolling the mention out of the visible container closes the card.
    mentionTop = -40
    fireEvent.scroll(scroller)
    expect(screen.queryByTestId('lore-lens-card')).not.toBeInTheDocument()
  })
})
