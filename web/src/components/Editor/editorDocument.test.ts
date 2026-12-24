import { Editor, type Extensions } from '@tiptap/core'
import StarterKit from '@tiptap/starter-kit'
import { closeHistory } from '@tiptap/pm/history'
import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  ParsedMarkdownDocumentCache, countTextCharacters, createWorkspaceImageExtension, insertPastedWorkspaceMarkdownImage,
  placeEditorCaretAtClick, replaceEditorDocument, replaceEditorDocumentWithFreshState, resetEditorStateHistory,
} from './editorDocument'
import { RawMarkdown, createMarkdownSourceDocument, readMarkdownSourceDocument } from './markdownSourceDocument'
import { computeInlineEditDiff } from './inline-edit/InlineEditPopover'

describe('countTextCharacters & ParsedMarkdownDocumentCache', () => {
  it.each([['中文 English', 9], [' \t\r\n\u00a0\u3000', 0], ['😀汉字👩‍💻', 6], ['e\u0301', 2], ['\ud800a\udc00', 3]])(
    'counts visible Unicode code points in %j', (text, expected) => expect(countTextCharacters(text)).toBe(expected),
  )

  it('reuses only an exact source match and evicts the least recently used entry', () => {
    const cache = new ParsedMarkdownDocumentCache(2)
    const doc = (text?: string) => ({ type: 'doc', content: [{ type: 'paragraph', ...(text ? { content: [{ type: 'text', text }] } : {}) }] })
    const first = doc(), second = doc('two'), third = doc('three')
    cache.set('/books/demo\u0000chapters/one.md', 'one', first)
    cache.set('/books/demo\u0000chapters/two.md', 'two', second)
    expect(cache.get('/books/demo\u0000chapters/one.md', 'one')).toBe(first)
    expect(cache.get('/books/demo\u0000chapters/one.md', 'changed')).toBeUndefined()
    cache.set('/books/demo\u0000chapters/three.md', 'three', third)
    expect(cache.get('/books/demo\u0000chapters/two.md', 'two')).toBeUndefined()
    expect(cache.get('/books/demo\u0000chapters/one.md', 'one')).toBe(first)
    expect(cache.get('/books/demo\u0000chapters/three.md', 'three')).toBe(third)
  })
})

describe('TipTap document replacement, source mode & paste', () => {
  let editor: Editor | null = null
  const create = (content: string | Record<string, unknown>, extra: Extensions = []) => (editor = new Editor({ extensions: [StarterKit, ...extra], content }))
  afterEach(() => { editor?.destroy(); editor = null })

  it('preserves and clamps the caret while replacing the current document', () => {
    const ed = create('<p>abcdef</p>')
    ed.commands.setTextSelection(4)
    replaceEditorDocument(ed, '<p>abcXYZdef</p>', { contentType: 'html', preserveSelection: true })
    expect([ed.state.selection.from, ed.state.selection.to]).toEqual([4, 4])
    ed.commands.setTextSelection(7)
    replaceEditorDocument(ed, '<p>x</p>', { contentType: 'html', preserveSelection: true })
    expect([ed.state.selection.from, ed.state.selection.to]).toEqual([2, 2])
  })

  it('isolates undo history after replacing one file via resetEditorStateHistory or fresh state', () => {
    const ed = create('<p>first file</p>')
    ed.commands.setTextSelection(11); ed.commands.insertContent(' draft')
    replaceEditorDocument(ed, '<p>second file</p>', { contentType: 'html', preserveSelection: false })
    resetEditorStateHistory(ed)
    ed.commands.setTextSelection(12); ed.commands.insertContent(' draft')
    expect(ed.commands.undo()).toBe(true); expect(ed.getText()).toBe('second file'); expect(ed.commands.undo()).toBe(false)

    const nextDoc = ed.schema.nodeFromJSON({ type: 'doc', content: [{ type: 'paragraph', content: [{ type: 'text', text: 'third file' }] }] })
    const updateState = vi.spyOn(ed.view, 'updateState')
    replaceEditorDocumentWithFreshState(ed, nextDoc)
    expect(updateState).toHaveBeenCalledTimes(1); expect(ed.getText()).toBe('third file')
    ed.commands.setTextSelection(11); ed.commands.insertContent(' draft')
    expect(ed.commands.undo()).toBe(true); expect(ed.getText()).toBe('third file'); expect(ed.commands.undo()).toBe(false)
  })

  it('moves a collapsed caret on click but keeps range selections intact', () => {
    const ed = create('<p>abcdef</p>')
    ed.commands.setTextSelection(7)
    expect(placeEditorCaretAtClick(ed.view, 3)).toBe(true); expect([ed.state.selection.from, ed.state.selection.to]).toEqual([3, 3])
    ed.commands.setTextSelection({ from: 2, to: 5 })
    expect(placeEditorCaretAtClick(ed.view, 3)).toBe(false); expect([ed.state.selection.from, ed.state.selection.to]).toEqual([2, 5])
  })

  it('inserts copied workspace Markdown images instead of HTML code blocks and accepts fenced refs only', () => {
    const ed = create('<p>正文</p>', [createWorkspaceImageExtension((p) => `/asset/${p}`)])
    ed.commands.setTextSelection(3)
    const preventDefault = vi.fn()
    const event = (plain: string, html = '') => ({ clipboardData: { getData: (t: string) => (t === 'text/plain' ? plain : html) }, preventDefault }) as unknown as ClipboardEvent
    expect(insertPastedWorkspaceMarkdownImage(ed.view, event('![坠碑夜](assets/illustrations/ch01/run/image.png)', '<pre><code>ignored</code></pre>'))).toBe(true)
    expect(preventDefault).toHaveBeenCalledTimes(1)
    expect(ed.getJSON()).toEqual({
      type: 'doc',
      content: [
        { type: 'paragraph', content: [{ type: 'text', text: '正文' }] },
        { type: 'image', attrs: { src: 'assets/illustrations/ch01/run/image.png', alt: '坠碑夜', title: '坠碑夜', width: null, height: null } },
        { type: 'paragraph' },
      ],
    })
    expect(insertPastedWorkspaceMarkdownImage(ed.view, event('```markdown\n![雨夜](assets/illustrations/ch01/rain.png)\n```'))).toBe(true)
    expect(insertPastedWorkspaceMarkdownImage(ed.view, event('```markdown\n普通代码\n```'))).toBe(false)
  })

  it('preserves literal Markdown source editing, deletion, undo, and switch to rich mode', () => {
    let sourceMode = true
    editor = new Editor({
      extensions: [StarterKit.configure({ trailingNode: { notAfter: ['rawMarkdown'] } }), RawMarkdown.configure({ isSourceMode: () => sourceMode })],
      content: createMarkdownSourceDocument('Old body.'),
    })
    const content = 'Updated [[白塔议会]]\n\n`[[Code]]`'
    editor.commands.selectAll(); editor.commands.insertContent({ type: 'text', text: content })
    expect(readMarkdownSourceDocument(editor)?.content).toBe(content)
    editor.view.dispatch(closeHistory(editor.state.tr))
    editor.commands.selectAll(); editor.commands.deleteSelection()
    expect(readMarkdownSourceDocument(editor)?.content).toBe('')
    editor.commands.undo(); expect(readMarkdownSourceDocument(editor)?.content).toBe(content)
    sourceMode = false
    editor.commands.setContent({ type: 'doc', content: [{ type: 'paragraph', content: [{ type: 'text', text: 'Rich text' }] }] })
    expect(readMarkdownSourceDocument(editor)).toBeNull(); expect(editor.getText()).toBe('Rich text')
  })
})

describe('computeInlineEditDiff', () => {
  it('produces fine-grained Chinese word diff and falls back to char diff without Intl.Segmenter', () => {
    const parts = computeInlineEditDiff('温照野站在栈桥尽头，低声说：“潮汐快涨了。”', '温照野站在栈桥尽头，按住剑柄说：“潮汐要涨了。”', 'zh-CN')
    expect(parts.some((p) => p.kind === 'equal' && p.value.includes('温照野站在栈桥尽头'))).toBe(true)
    expect(parts.some((p) => p.kind === 'removed' && p.value.includes('低声'))).toBe(true)
    expect(parts.some((p) => p.kind === 'added' && p.value.includes('按住剑柄'))).toBe(true)
    expect(computeInlineEditDiff('夜雾沉沉。', '夜雾浓重。', 'zh-CN', null)).toEqual([
      { kind: 'equal', value: '夜雾' }, { kind: 'removed', value: '沉沉' }, { kind: 'added', value: '浓重' }, { kind: 'equal', value: '。' },
    ])
  })
})
