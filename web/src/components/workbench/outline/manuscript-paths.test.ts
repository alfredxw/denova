import { describe, expect, it } from 'vitest'
import { isManuscriptPath, isManuscriptPathWithin, remapManuscriptPath } from './manuscript-paths'
import { remapReferencePanePaths, type WritingReferencePaneState } from '../reference-pane-state'

describe('remapManuscriptPath', () => {
  it('remaps chained renames simultaneously without cascading twice', () => {
    const renames = [
      { from: 'chapters/ch00002-第2章-乙.md', to: 'chapters/ch00003-第3章-乙.md', from_title: '第2章 乙', to_title: '第3章 乙' },
      { from: 'chapters/ch00003-第3章-丙.md', to: 'chapters/ch00004-第4章-丙.md', from_title: '第3章 丙', to_title: '第4章 丙' },
    ]
    expect(remapManuscriptPath('chapters/ch00001-第1章-甲.md', renames)).toBe('chapters/ch00001-第1章-甲.md')
    expect(remapManuscriptPath('chapters/ch00002-第2章-乙.md', renames)).toBe('chapters/ch00003-第3章-乙.md')
    expect(remapManuscriptPath('chapters/ch00003-第3章-丙.md', renames)).toBe('chapters/ch00004-第4章-丙.md')
  })

  it('prefers exact match over longest renamed directory prefix', () => {
    const renames = [
      { from: 'chapters/v00002-第二卷', to: 'chapters/v00001-第一卷', from_title: '第二卷', to_title: '第一卷', directory: true },
      { from: 'chapters/v00002-第二卷/ch00003-第3章', to: 'chapters/v00001-第一卷/ch00001-第1章', from_title: '第3章', to_title: '第1章', directory: true },
      { from: 'chapters/v00002-第二卷/ch00003-第3章/s00002-第2节.md', to: 'chapters/v00001-第一卷/ch00001-第1章/s00001-第1节.md', from_title: '第2节', to_title: '第1节' },
    ]
    expect(remapManuscriptPath('chapters/v00002-第二卷/ch00003-第3章/s00001-第1节.md', renames))
      .toBe('chapters/v00001-第一卷/ch00001-第1章/s00001-第1节.md')
    expect(remapManuscriptPath('chapters/v00002-第二卷/ch00003-第3章/s00002-第2节.md', renames))
      .toBe('chapters/v00001-第一卷/ch00001-第1章/s00001-第1节.md')
  })

  it('remaps reference pane history entries without affecting lore items', () => {
    const state: WritingReferencePaneState = {
      open: true,
      index: 1,
      entries: [
        { kind: 'lore-item', itemId: 'lore-1' },
        { kind: 'file', path: 'chapters/ch00002-第2章-乙.md' },
        { kind: 'file', path: 'chapters/ch00003-第3章-丙.md' },
      ],
    }
    const next = remapReferencePanePaths(state, [
      { from: 'chapters/ch00002-第2章-乙.md', to: 'chapters/ch00003-第3章-乙.md', from_title: '第2章 乙', to_title: '第3章 乙' },
      { from: 'chapters/ch00003-第3章-丙.md', to: 'chapters/ch00004-第4章-丙.md', from_title: '第3章 丙', to_title: '第4章 丙' },
    ])
    expect(next.entries).toEqual([
      { kind: 'lore-item', itemId: 'lore-1' },
      { kind: 'file', path: 'chapters/ch00003-第3章-乙.md' },
      { kind: 'file', path: 'chapters/ch00004-第4章-丙.md' },
    ])
  })

  it('matches manuscript boundary helpers accurately', () => {
    expect(isManuscriptPath('chapters/ch00001.md')).toBe(true)
    expect(isManuscriptPath('chapters/')).toBe(false)
    expect(isManuscriptPath('setting/outline.md')).toBe(false)
    expect(isManuscriptPathWithin('chapters/v00001', 'chapters/v00001/ch00001.md')).toBe(true)
    expect(isManuscriptPathWithin('chapters/v00001', 'chapters/v000010/ch00001.md')).toBe(false)
  })
})
