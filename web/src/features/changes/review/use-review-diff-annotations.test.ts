import { describe, expect, it } from 'vitest'
import type { ReviewThreadFile, WorkspaceChangeComment } from '../types'
import { resolveCommentThreads, reviewAnchorFromLineSelection, reviewCommentTarget } from './use-review-diff-annotations'
import { Utf8OffsetIndex } from './utf8-offset-index'

const reviewFile = (): ReviewThreadFile => ({
  path: 'chapters/ch01.md', before_content: 'old\n', after_content: 'first\n第二行\nthird\n',
  base_revision: 'before-revision', revision: 'after-revision',
  base_group_id: 'group-1', base_change_set_id: 'set-1', latest_group_id: 'group-2', latest_change_set_id: 'set-2',
  group_ids: ['group-1', 'group-2'], change_set_ids: ['set-1', 'set-2'], pending_edit_ids: ['edit-1'],
  review_status: 'pending', apply_state: 'applied', continuity: 'continuous',
})

describe('review diff annotations', () => {
  it('binds cumulative before and after comments to their owning change sets', () => {
    const file = reviewFile()
    expect(reviewCommentTarget(file, 'before')).toEqual({ group_id: 'group-1', change_set_id: 'set-1', path: 'chapters/ch01.md' })
    expect(reviewCommentTarget(file, 'after')).toEqual({ group_id: 'group-2', change_set_id: 'set-2', path: 'chapters/ch01.md' })
  })

  it('persists selected lines as UTF-8 byte ranges and anchors cross-column selections to the start side', () => {
    const file = reviewFile()
    const result = reviewAnchorFromLineSelection(file, { start: 2, end: 3, side: 'additions' })
    expect(result).toMatchObject({ side: 'after', lineNumber: 3, anchor: { side: 'after', encoding: 'utf8-bytes-v1', revision: 'after-revision', quote: '第二行\nthird' } })
    expect(result.anchor.start).toBe(new TextEncoder().encode('first\n').length)
    expect(result.anchor.end).toBe(new TextEncoder().encode('first\n第二行\nthird').length)
    expect(reviewAnchorFromLineSelection(file, { start: 1, end: 3, side: 'deletions', endSide: 'additions' })).toMatchObject({ side: 'before', lineNumber: 1, anchor: { quote: 'old' } })
  })

  it('relocates an anchor only when its quote is unique', () => {
    const file = reviewFile()
    const relocated: WorkspaceChangeComment = {
      id: 'comment-1', group_id: 'group-2', change_set_id: 'set-2', body: 'Check this',
      anchor: { side: 'after', encoding: 'utf8-bytes-v1', revision: 'old-revision', start: 0, end: 5, quote: 'third' },
    }
    expect(resolveCommentThreads(file, [relocated])).toMatchObject({ threads: [{ side: 'after', comments: [{ id: 'comment-1' }] }], outdated: [] })
    expect(resolveCommentThreads({ ...file, after_content: 'third\nthird\n' }, [relocated])).toMatchObject({ threads: [], outdated: [{ id: 'comment-1' }] })
  })
})

describe('Utf8OffsetIndex byte mapping', () => {
  it('maps CJK, emoji, CRLF, multibyte boundaries, and out-of-range inputs', () => {
    const idx = new Utf8OffsetIndex('A中😀\r\n尾\n')
    expect([idx.byteLength, idx.lineCount]).toEqual([14, 3])
    expect([0, 1, 4, 8, 9, 10, 14].map((o) => idx.positionAtByteOffset(o))).toEqual([
      { lineNumber: 1, column: 1 }, { lineNumber: 1, column: 2 }, { lineNumber: 1, column: 3 },
      { lineNumber: 1, column: 5 }, { lineNumber: 1, column: 5 }, { lineNumber: 2, column: 1 }, { lineNumber: 3, column: 1 },
    ])
    expect([[1, 2], [1, 3], [1, 4], [1, 5], [2, 1], [3, 1]].map(([lineNumber, column]) => idx.byteOffsetAtPosition({ lineNumber, column }))).toEqual([1, 4, 4, 8, 10, 14])

    const multi = new Utf8OffsetIndex('前😀后')
    expect(multi.positionAtByteOffset(1)).toEqual({ lineNumber: 1, column: 1 })
    expect(multi.positionAtByteOffset(5)).toEqual({ lineNumber: 1, column: 2 })
    expect([multi.sliceBytes(0, 3), multi.sliceBytes(3, 7), multi.sliceBytes(7, 10)]).toEqual(['前', '😀', '后'])
    expect([multi.byteOffsetAtUtf16Offset(2), multi.utf16OffsetAtByteOffset(6)]).toEqual([3, 1])

    const empty = new Utf8OffsetIndex('')
    expect([empty.byteLength, empty.lineCount, empty.byteOffsetAtPosition({ lineNumber: 99, column: 99 }), empty.sliceBytes(-10, 100)]).toEqual([0, 1, 0, ''])
    expect(empty.positionAtByteOffset(100)).toEqual({ lineNumber: 1, column: 1 })
  })
})
