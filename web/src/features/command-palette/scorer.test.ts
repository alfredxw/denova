import { describe, expect, it } from 'vitest'
import { buildCommandPaletteSections, parseCommandQuery, prepareCommandEntries } from './scorer'
import type { CommandPaletteEntry } from './types'

function makeEntry(overrides: Partial<CommandPaletteEntry> & Pick<CommandPaletteEntry, 'id' | 'title'>): CommandPaletteEntry {
  return {
    group: 'chapters',
    scope: 'content',
    icon: null,
    onSelect: () => undefined,
    ...overrides,
  }
}

describe('command palette scorer', () => {
  it('parses halfwidth and fullwidth scope prefixes', () => {
    expect(parseCommandQuery('>保存')).toEqual({ scope: 'commands', query: '保存' })
    expect(parseCommandQuery('＞save')).toEqual({ scope: 'commands', query: 'save' })
    expect(parseCommandQuery('@温照野')).toEqual({ scope: 'lore', query: '温照野' })
    expect(parseCommandQuery('＠星海')).toEqual({ scope: 'lore', query: '星海' })
    expect(parseCommandQuery('#42')).toEqual({ scope: 'content', query: '42' })
    expect(parseCommandQuery('／设置')).toEqual({ scope: 'navigate', query: '设置' })
    expect(parseCommandQuery('  普通搜索  ')).toEqual({ scope: 'all', query: '普通搜索' })
  })

  it('surfaces the previous target first in MRU empty view and filters out dead or current IDs', () => {
    const entries = prepareCommandEntries([
      makeEntry({ id: 'chapter:ch1', title: '第一章 潮声', trackRecent: true }),
      makeEntry({ id: 'lore:wen', group: 'lore', scope: 'lore', title: '温照野', trackRecent: true }),
      makeEntry({ id: 'action:save', group: 'actions', scope: 'commands', title: '保存当前文档' }),
      makeEntry({ id: 'route:ide', group: 'routes', scope: 'navigate', title: '写作', trackRecent: true }),
    ])

    const { sections } = buildCommandPaletteSections(
      entries,
      '',
      ['chapter:ch1', 'lore:deleted', 'lore:wen', 'route:ide'],
      'chapter:ch1',
    )

    expect(sections[0].id).toBe('recent')
    expect(sections[0].entries.map((item) => item.id)).toEqual(['lore:wen', 'route:ide'])
    // Items already shown in Recent are not duplicated in lower groups.
    expect(sections.find((section) => section.id === 'routes')).toBeUndefined()
    expect(sections.find((section) => section.id === 'actions')?.entries.map((item) => item.id)).toEqual(['action:save'])
  })

  it('ranks exact title and alias keywords above weak substring hits and supports multi-token CJK search', () => {
    const entries = prepareCommandEntries([
      makeEntry({ id: 'lore:weak', group: 'lore', scope: 'lore', title: '港城杂记', subtitle: '提及星海剑客与旧码头' }),
      makeEntry({ id: 'lore:alias', group: 'lore', scope: 'lore', title: '温照野', keywords: ['星海剑客', '巡夜司'], subtitle: '港城执事' }),
      makeEntry({ id: 'lore:exact', group: 'lore', scope: 'lore', title: '星海剑客', subtitle: '江湖称号' }),
    ])

    const single = buildCommandPaletteSections(entries, '星海剑客', [])
    expect(single.sections[0].entries.map((item) => item.id)).toEqual(['lore:exact', 'lore:alias', 'lore:weak'])

    const multi = buildCommandPaletteSections(entries, '温照野 巡夜司', [])
    expect(multi.sections[0].entries.map((item) => item.id)).toEqual(['lore:alias'])
  })

  it('keeps large novels (2,000 chapters + 500 lore + 50 stories) fast and caps rendered items to <= 40', () => {
    const raw: CommandPaletteEntry[] = []
    for (let i = 1; i <= 2000; i++) {
      raw.push(makeEntry({
        id: `chapter:chapters/ch${String(i).padStart(5, '0')}.md`,
        title: `第${i}章 风起云涌`,
        subtitle: `第一卷 · 3000 字`,
        keywords: [`ch${String(i).padStart(5, '0')}`, String(i)],
      }))
    }
    for (let i = 1; i <= 500; i++) {
      raw.push(makeEntry({
        id: `lore:entity-${i}`,
        group: 'lore',
        scope: 'lore',
        title: `风起角色${i}`,
        keywords: [`别名${i}`],
      }))
    }
    for (let i = 1; i <= 50; i++) {
      raw.push(makeEntry({
        id: `story:story-${i}`,
        group: 'stories',
        scope: 'content',
        title: `风起故事线${i}`,
      }))
    }

    const prepared = prepareCommandEntries(raw)
    const start = performance.now()
    const result = buildCommandPaletteSections(prepared, '风起', [])
    const elapsed = performance.now() - start

    const totalRendered = result.sections.reduce((sum, section) => sum + section.entries.length, 0)
    expect(totalRendered).toBeGreaterThan(0)
    expect(totalRendered).toBeLessThanOrEqual(40)
    expect(elapsed).toBeLessThan(100)

    const chapterMatch = buildCommandPaletteSections(prepared, '1999', [])
    expect(chapterMatch.sections[0].entries[0].id).toBe('chapter:chapters/ch01999.md')
  })
})
