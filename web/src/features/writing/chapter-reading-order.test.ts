import { describe, expect, it } from 'vitest'
import type { ChapterSummary, ManuscriptNode } from '@/lib/api'
import { buildReadingOrder, nextReadingChapter, previousReadingChapter } from './chapter-reading-order'

function chapter(path: string, displayTitle = path): ChapterSummary {
  return {
    path,
    file_name: path.split('/').pop() ?? path,
    display_title: displayTitle,
    index: 1,
    words: 0,
    status: 'draft',
    confirmed: false,
    updated_at: '',
    volume: '',
    volume_path: '',
  }
}

function dir(path: string, children: ManuscriptNode[]): ManuscriptNode {
  return { path, title: path, directory: true, children }
}

function file(path: string): ManuscriptNode {
  return { path, title: path, directory: false }
}

describe('buildReadingOrder', () => {
  it('keeps chapter order within one volume', () => {
    const chapters = [chapter('vol1/ch2.md'), chapter('vol1/ch1.md')]
    const manuscript = [dir('vol1', [file('vol1/ch1.md'), file('vol1/ch2.md')])]
    expect(buildReadingOrder(chapters, manuscript).map((item) => item.path)).toEqual([
      'vol1/ch1.md',
      'vol1/ch2.md',
    ])
  })

  it('orders chapters across volumes depth-first', () => {
    const chapters = [chapter('vol2/ch3.md'), chapter('vol1/ch1.md'), chapter('vol1/ch2.md')]
    const manuscript = [
      dir('vol1', [file('vol1/ch1.md'), file('vol1/ch2.md')]),
      dir('vol2', [file('vol2/ch3.md')]),
    ]
    expect(buildReadingOrder(chapters, manuscript).map((item) => item.path)).toEqual([
      'vol1/ch1.md',
      'vol1/ch2.md',
      'vol2/ch3.md',
    ])
  })

  it('flattens nested sections in manuscript order', () => {
    const chapters = [
      chapter('book/vol1/sec2/ch2.md'),
      chapter('book/vol1/sec1/ch1.md'),
      chapter('book/vol1/sec2/sub/ch3.md'),
    ]
    const manuscript = [
      dir('book', [
        dir('book/vol1', [
          dir('book/vol1/sec1', [file('book/vol1/sec1/ch1.md')]),
          dir('book/vol1/sec2', [
            file('book/vol1/sec2/ch2.md'),
            dir('book/vol1/sec2/sub', [file('book/vol1/sec2/sub/ch3.md')]),
          ]),
        ]),
      ]),
    ]
    expect(buildReadingOrder(chapters, manuscript).map((item) => item.path)).toEqual([
      'book/vol1/sec1/ch1.md',
      'book/vol1/sec2/ch2.md',
      'book/vol1/sec2/sub/ch3.md',
    ])
  })

  it('filters out manuscript entries that are no longer chapters and ignores extra chapters', () => {
    const chapters = [chapter('vol1/ch1.md'), chapter('vol1/ch2.md'), chapter('extra.md')]
    const manuscript = [
      file('vol1/ch1.md'),
      file('vol1/missing.md'),
      dir('vol1', [file('vol1/ch2.md'), file('vol1/deleted.md')]),
    ]
    expect(buildReadingOrder(chapters, manuscript).map((item) => item.path)).toEqual([
      'vol1/ch1.md',
      'vol1/ch2.md',
    ])
  })

  it('falls back to summary chapter order when manuscript is absent or empty', () => {
    const chapters = [chapter('b.md'), chapter('a.md')]
    expect(buildReadingOrder(chapters).map((item) => item.path)).toEqual(['b.md', 'a.md'])
    expect(buildReadingOrder(chapters, null).map((item) => item.path)).toEqual(['b.md', 'a.md'])
    expect(buildReadingOrder(chapters, []).map((item) => item.path)).toEqual(['b.md', 'a.md'])
  })

  it('returns no chapters when a non-empty manuscript has no matching chapters', () => {
    expect(buildReadingOrder([chapter('a.md')], [file('missing.md')])).toEqual([])
  })
})

describe('nextReadingChapter', () => {
  const order = [chapter('a.md', 'A'), chapter('b.md', 'B'), chapter('c.md', 'C')]

  it('returns the chapter immediately following the current one', () => {
    expect(nextReadingChapter(order, 'a.md')?.path).toBe('b.md')
    expect(nextReadingChapter(order, 'b.md')?.path).toBe('c.md')
  })

  it('returns null for the last chapter, missing chapters, and absent current paths', () => {
    expect(nextReadingChapter(order, 'c.md')).toBeNull()
    expect(nextReadingChapter(order, 'missing.md')).toBeNull()
    expect(nextReadingChapter(order, null)).toBeNull()
    expect(nextReadingChapter([], 'a.md')).toBeNull()
  })
})

describe('previousReadingChapter', () => {
  const order = [chapter('a.md', 'A'), chapter('b.md', 'B'), chapter('c.md', 'C')]

  it('returns the chapter immediately before the current one', () => {
    expect(previousReadingChapter(order, 'b.md')?.path).toBe('a.md')
    expect(previousReadingChapter(order, 'c.md')?.path).toBe('b.md')
  })

  it('returns null for the first chapter, missing chapters, and absent current paths', () => {
    expect(previousReadingChapter(order, 'a.md')).toBeNull()
    expect(previousReadingChapter(order, 'missing.md')).toBeNull()
    expect(previousReadingChapter(order, null)).toBeNull()
    expect(previousReadingChapter([], 'b.md')).toBeNull()
  })
})
