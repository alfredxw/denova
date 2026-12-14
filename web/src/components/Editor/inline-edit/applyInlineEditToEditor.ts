import type { JSONContent } from '@tiptap/core'
import type { Editor } from '@tiptap/react'

export type InlineEditApplyAction = 'replace' | 'insert_below'
export interface InlineEditTargetRange { from: number; to: number }

function hasBlockMarkdown(text: string): boolean {
  return /\n/.test(text) || /^(?:#{1,6}\s|>\s|[-*+]\s|\d+\.\s|```|---+$|\*\*\*+$)/.test(text.trimStart())
}

function buildBlockNodes(editor: Editor, text: string, isMarkdown: boolean): JSONContent[] {
  if (isMarkdown && editor.markdown) {
    const parsed = editor.markdown.parse(text)
    if (parsed?.type === 'doc' && Array.isArray(parsed.content) && parsed.content.length > 0) return parsed.content
  }
  return text.split(/\n{2,}/).map((para) => {
    const content: JSONContent[] = []
    para.split('\n').forEach((line, i) => {
      if (i > 0) content.push({ type: 'hardBreak' })
      if (line) content.push({ type: 'text', text: line })
    })
    return content.length > 0 ? { type: 'paragraph', content } : { type: 'paragraph' }
  })
}

/** Applies an accepted inline AI edit in a single atomic transaction for native undo. */
export function applyInlineEditToTipTap(editor: Editor, range: InlineEditTargetRange, text: string, action: InlineEditApplyAction, isMarkdown: boolean): boolean {
  if (editor.isDestroyed) return false
  const normalized = text.replace(/\r\n/g, '\n')
  if (!normalized.trim()) return false
  const { doc } = editor.state
  const from = Math.max(0, Math.min(range.from, doc.content.size))
  const to = Math.max(from, Math.min(range.to, doc.content.size))

  if (action === 'insert_below') {
    const resolved = doc.resolve(to)
    const insertPos = resolved.depth >= 1 ? resolved.after(1) : to
    return editor.chain().focus().insertContentAt(insertPos, buildBlockNodes(editor, normalized, isMarkdown), { updateSelection: true }).run()
  }

  if (doc.resolve(from).sameParent(doc.resolve(to)) && !hasBlockMarkdown(normalized)) {
    const parsed = isMarkdown && editor.markdown ? editor.markdown.parse(normalized) : null
    const onlyPara = parsed?.type === 'doc' && parsed.content?.length === 1 && parsed.content[0]?.type === 'paragraph' ? parsed.content[0].content : null
    const content = Array.isArray(onlyPara) && onlyPara.length > 0 ? onlyPara : { type: 'text', text: normalized }
    return editor.chain().focus().insertContentAt({ from, to }, content, { updateSelection: true }).run()
  }

  return editor.chain().focus().insertContentAt({ from, to }, buildBlockNodes(editor, normalized, isMarkdown), { updateSelection: true }).run()
}

/** Extracts bounded surrounding context around a ProseMirror range without serializing the full doc. */
export function extractTipTapInlineEditContext(editor: Editor, range: InlineEditTargetRange, beforeBudget: number, afterBudget: number) {
  const { doc } = editor.state
  const from = Math.max(0, Math.min(range.from, doc.content.size))
  const to = Math.max(from, Math.min(range.to, doc.content.size))
  return {
    before: doc.textBetween(Math.max(0, from - beforeBudget * 2), from, '\n\n').slice(-beforeBudget),
    selection: from < to ? doc.textBetween(from, to, '\n\n') : '',
    after: doc.textBetween(to, Math.min(doc.content.size, to + afterBudget * 2), '\n\n').slice(0, afterBudget),
  }
}
