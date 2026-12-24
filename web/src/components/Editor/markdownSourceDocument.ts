import { Node, type JSONContent } from '@tiptap/core'
import type { Node as ProseMirrorNode } from '@tiptap/pm/model'
import type { Editor } from '@tiptap/react'
import { Plugin, TextSelection } from '@tiptap/pm/state'

export const RAW_MARKDOWN_NODE = 'rawMarkdown'

/** Literal Markdown source node hosted by ProseMirror without adding fences or exiting on Enter. */
export const RawMarkdown = Node.create<{ isSourceMode: () => boolean }>({
  name: RAW_MARKDOWN_NODE,
  group: 'block',
  content: 'text*',
  marks: '',
  code: true,
  defining: true,
  isolating: true,
  addOptions: () => ({ isSourceMode: () => false }),
  addProseMirrorPlugins() {
    return [new Plugin({
      props: {
        handleDOMEvents: {
          beforeinput: (view, event) => {
            if (!this.options.isSourceMode() || event.isComposing || event.inputType !== 'insertText' || !event.data?.includes('\n')) return false
            event.preventDefault()
            view.dispatch(view.state.tr.insertText(event.data.replace(/\r\n?/g, '\n')).scrollIntoView())
            return true
          },
        },
      },
      appendTransaction: (_trs, _prev, state) => {
        if (!this.options.isSourceMode() || (state.doc.childCount === 1 && state.doc.firstChild?.type === this.type)) return null
        const text = state.doc.textBetween(0, state.doc.content.size, '\n')
        const caret = state.doc.textBetween(0, state.selection.head, '\n').length
        const tr = state.tr.replaceWith(0, state.doc.content.size, this.type.create(null, text ? state.schema.text(text) : undefined))
        return tr.setSelection(TextSelection.create(tr.doc, 1 + Math.min(caret, text.length)))
      },
    })]
  },
  parseHTML: () => [{ tag: 'pre[data-nova-raw-markdown]', preserveWhitespace: 'full' }],
  renderHTML: () => ['pre', { 'data-nova-raw-markdown': 'true', spellcheck: 'false' }, ['code', 0]],
  addKeyboardShortcuts() {
    return {
      'Mod-a': () => this.options.isSourceMode() && this.editor.commands.setTextSelection({ from: 1, to: this.editor.state.doc.content.size - 1 }),
      Tab: () => this.editor.commands.insertContent('\t'),
    }
  },
})

/** Creates a schema-valid source document without parsing Markdown syntax. */
export function createMarkdownSourceDocument(value: string): JSONContent {
  const source = value.replace(/\r\n?/g, '\n')
  return { type: 'doc', content: [{ type: RAW_MARKDOWN_NODE, ...(source ? { content: [{ type: 'text', text: source }] } : {}) }] }
}

/** Returns the literal source and its first ProseMirror text position. */
export function readMarkdownSourceDocument(value: Editor | ProseMirrorNode): { content: string; contentStart: number } | null {
  const doc = 'state' in value ? value.state.doc : value
  let result: { content: string; contentStart: number } | null = null
  doc.descendants((node, pos) => {
    if (result || node.type.name !== RAW_MARKDOWN_NODE) return
    result = { content: node.textContent, contentStart: pos + 1 }
    return false
  })
  return result
}
