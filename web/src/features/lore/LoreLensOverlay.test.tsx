import { useRef } from 'react'
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { LoreItem } from '@/lib/api'
import { LoreLensOverlay } from './LoreLensOverlay'

vi.mock('./lore-lens-preferences', () => ({ useOptionalLoreCategories: () => [] }))

const sampleItem: LoreItem = {
  id: 'wen-zhaoye', name: '温照野', type: 'character', type_source: 'manual', enabled: true, importance: 'important', load_mode: 'auto',
  brief_description: '港城巡夜司执事，擅长潮汐剑术。', content: '常驻港城旧码头。', tags: [], keywords: [],
  created_at: '2026-12-07T00:00:00Z', updated_at: '2026-12-07T00:00:00Z',
}
const makeRect = (top: number, height = 20, left = 40, width = 80): DOMRect =>
  ({ x: left, y: top, top, left, right: left + width, bottom: top + height, width, height, toJSON: () => ({}) }) as DOMRect

function OverlayHarness() {
  const containerRef = useRef<HTMLDivElement | null>(null)
  return (
    <div ref={containerRef} data-testid="container">
      <div data-testid="scroller"><p><span data-lore-lens-id="wen-zhaoye">温照野</span></p></div>
      <LoreLensOverlay containerRef={containerRef} projectId="project-1" items={[sampleItem]} enabled editable={false} />
    </div>
  )
}

describe('LoreLensOverlay', () => {
  it('keeps a pinned preview open during scroll while visible and closes once scrolled out of view', () => {
    render(<OverlayHarness />)
    const container = screen.getByTestId('container'), scroller = screen.getByTestId('scroller'), mention = screen.getByText('温照野')
    vi.spyOn(container, 'getBoundingClientRect').mockReturnValue(makeRect(0, 600, 0, 800))
    let mentionTop = 180
    vi.spyOn(mention, 'getBoundingClientRect').mockImplementation(() => makeRect(mentionTop))

    fireEvent.click(mention)
    const initialTop = screen.getByTestId('lore-lens-card').style.top

    fireEvent.scroll(scroller)
    expect(screen.getByTestId('lore-lens-card').style.top).toBe(initialTop)

    mentionTop = 240
    fireEvent.scroll(scroller)
    expect(screen.getByTestId('lore-lens-card').style.top).not.toBe(initialTop)

    mentionTop = -40
    fireEvent.scroll(scroller)
    expect(screen.queryByTestId('lore-lens-card')).not.toBeInTheDocument()
  })
})
