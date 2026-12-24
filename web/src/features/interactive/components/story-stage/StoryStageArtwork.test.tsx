import { act, cleanup, render } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { PresentationMaterial, TurnEvent } from '../../types'
import { StoryStageArtwork } from './StoryStageArtwork'

const pending: Array<{ src: string; onload: (() => void) | null; onerror: (() => void) | null }> = []
class ImageLoader {
  src = ''; onload: (() => void) | null = null; onerror: (() => void) | null = null
  decode = () => Promise.resolve()
  constructor() { pending.push(this) }
}
const mat = (item: string, asset: string): PresentationMaterial => ({ item_id: item, asset_id: asset, path: `assets/${asset}.png`, name: asset })
const mkTurn = (id: string, parent: string | null, asset: string): TurnEvent => ({
  id, parent_id: parent, branch_id: 'main', ts: '', user: 'Continue', narrative: 'A scene.',
  turn_result: { state_updates: [], choices: [], presentation: { background: mat('station', asset), characters: [mat('hero', asset)] } },
})
const loadAll = () => act(async () => { for (const img of pending.splice(0)) img.onload?.() })
const base = { projectId: 'project', textHidden: false, scrimOpacity: 0.75 }

describe('StoryStageArtwork', () => {
  beforeEach(() => { pending.length = 0; vi.stubGlobal('Image', ImageLoader) })
  afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.restoreAllMocks() })

  it.each([true, false])('keeps identical artwork mounted while browsing history (dynamic=%s)', async (dynamic) => {
    const settings = { background: dynamic, characters: true, default_background: mat('station', 'day') }
    const first = mkTurn('one', null, 'day'), second = mkTurn('two', 'one', 'day')
    const { container, rerender } = render(<StoryStageArtwork {...base} turn={second} previousTurnId="one" latest settings={settings} />)
    await loadAll()
    const bg = container.querySelector('[data-stage-layer="background"]'), ch = container.querySelector('[data-stage-layer="character"]'), scrim = container.querySelector('[data-testid="story-stage-scrim"]')
    expect(bg && ch).toBeTruthy()
    for (const cur of [first, second, first, second]) {
      rerender(<StoryStageArtwork {...base} turn={cur} previousTurnId={cur === second ? 'one' : undefined} latest={cur === second} settings={settings} />)
      expect(container.querySelector('[data-stage-layer="background"]')).toBe(bg)
      expect(container.querySelector('[data-stage-layer="character"]')).toBe(ch)
      expect(scrim).toHaveStyle({ opacity: '0.75' })
      expect(pending).toHaveLength(0)
    }
  })

  it('handles opening defaults, cleared scenes, partial failures, and late loads on branch/history switch', async () => {
    const settings = { background: true, characters: true, default_background: mat('station', 'opening') }
    const { container, rerender } = render(<StoryStageArtwork {...base} latest settings={settings} />)
    await loadAll()
    expect(container.querySelector('[data-stage-layer="background"]')).toHaveAttribute('alt', 'opening')
    rerender(<StoryStageArtwork {...base} latest turn={mkTurn('one', null, 'day')} settings={settings} />)
    await loadAll()
    expect(container.querySelector('[data-stage-layer="background"]')).toHaveAttribute('alt', 'day')
    rerender(<StoryStageArtwork {...base} latest turn={mkTurn('two', 'plan', 'night')} previousTurnId="one" settings={settings} />)
    expect(container.querySelector('[data-stage-layer="background"]')).toHaveAttribute('alt', 'day')
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    await act(async () => { pending[0].onerror?.(); pending[1].onload?.() })
    expect(container.querySelector('[data-stage-layer="background"]')).toHaveAttribute('alt', 'day')
    expect(container.querySelector('[data-stage-layer="character"]')).toHaveAttribute('alt', 'night')
    rerender(<StoryStageArtwork {...base} latest turn={mkTurn('two', 'plan', 'night')} previousTurnId="one" textHidden settings={{ ...settings, background: false, characters: false }} />)
    expect(container.querySelector('[data-testid="story-stage-scrim"]')).toHaveStyle({ opacity: '0' })
    expect(container.querySelector('[data-stage-layer="character"]')).toBeNull()
    const cleared = { ...mkTurn('three', 'two', 'night'), turn_result: { state_updates: [], choices: [], presentation: {} } }
    rerender(<StoryStageArtwork {...base} latest turn={cleared} settings={settings} />)
    expect(container.querySelectorAll('img')).toHaveLength(0)

    rerender(<StoryStageArtwork key="main" {...base} latest turn={mkTurn('one', null, 'day')} />)
    await loadAll()
    rerender(<StoryStageArtwork key="main" {...base} latest turn={mkTurn('two', 'plan', 'night')} previousTurnId="one" />)
    const lateLoad = pending[0].onload
    rerender(<StoryStageArtwork key="main" {...base} latest turn={mkTurn('rep', 'one', 'snow')} previousTurnId="one" />)
    expect(container.querySelectorAll('img')).toHaveLength(0)
    await act(async () => { lateLoad?.() })
    expect(container.querySelectorAll('img')).toHaveLength(0)
  })
})
