import { Node, mergeAttributes, type Content, type JSONContent } from '@tiptap/core'
import Image from '@tiptap/extension-image'
import type { Node as ProseMirrorNode } from '@tiptap/pm/model'
import { EditorState, Selection } from '@tiptap/pm/state'
import type { EditorView } from '@tiptap/pm/view'
import type { Editor } from '@tiptap/react'

/** Small per-editor LRU for parsed Markdown output keyed by exact source string equality. */
export class ParsedMarkdownDocumentCache {
  private readonly entries = new Map<string, { source: string; document: JSONContent }>()
  private readonly maxEntries: number

  constructor(maxEntries = 12) {
    if (!Number.isInteger(maxEntries) || maxEntries < 1) throw new RangeError('Parsed Markdown cache size must be a positive integer')
    this.maxEntries = maxEntries
  }

  get(key: string, source: string): JSONContent | undefined {
    const entry = this.entries.get(key)
    if (!entry || entry.source !== source) return undefined
    this.entries.delete(key)
    this.entries.set(key, entry)
    return entry.document
  }

  set(key: string, source: string, document: JSONContent) {
    this.entries.delete(key)
    this.entries.set(key, { source, document })
    while (this.entries.size > this.maxEntries) {
      const oldest = this.entries.keys().next().value
      if (oldest === undefined) break
      this.entries.delete(oldest)
    }
  }
}

/** Checks whether the first non-empty line already starts with 2+ spaces or full-width spaces. */
export function hasNativeIndent(text: string): boolean {
  const first = text.split('\n').find((line) => line.trim())
  return Boolean(first && /^[\s\u3000]{2,}/.test(first))
}

export const isTxtFile = (name: string | null) => Boolean(name && name.toLowerCase().endsWith('.txt'))
export const isMarkdownFile = (name: string | null) => Boolean(name && /\.(md|markdown)$/i.test(name))

export function createWorkspaceImageExtension(resolveAsset: (path: string) => string) {
  return Image.extend({
    renderHTML({ HTMLAttributes }) {
      const raw = HTMLAttributes.src
      const trimmed = typeof raw === 'string' ? raw.trim() : ''
      const src = trimmed && !/^(https?:|data:|blob:|\/)/i.test(trimmed) && trimmed.startsWith('assets/') ? resolveAsset(trimmed) : raw
      return ['img', mergeAttributes(this.options.HTMLAttributes, HTMLAttributes, { src })]
    },
  }).configure({ inline: false, allowBase64: true })
}

/** Inserts copied workspace Markdown image references as image nodes even when HTML clipboard has <pre>. */
export function insertPastedWorkspaceMarkdownImage(view: EditorView, event: ClipboardEvent): boolean {
  let md = event.clipboardData?.getData('text/plain').trim() || ''
  const fenced = md.match(/^```(?:markdown|md)?\s*\r?\n([\s\S]*?)\r?\n```$/i)
  if (fenced) md = fenced[1].trim()
  const match = md.match(/^!\[((?:\\.|[^\]])*)\]\((assets\/[^\s)]*)\)$/)
  const imageType = view.state.schema.nodes.image
  if (!match || !imageType) return false
  const alt = match[1].replace(/\\([\\\]])/g, '$1')
  event.preventDefault()
  view.dispatch(view.state.tr.replaceSelectionWith(imageType.create({ src: match[2], alt, title: alt || undefined })).scrollIntoView())
  return true
}

/** Hard break node preserving first-line indent rendering in writing mode. */
export function createIndentedHardBreakExtension() {
  return Node.create({
    name: 'hardBreak',
    inline: true,
    group: 'inline',
    selectable: false,
    linebreakReplacement: true,
    parseHTML: () => [{ tag: 'br' }],
    renderHTML: () => ['span', { class: 'nova-hard-break' }, ['br']],
    addKeyboardShortcuts() {
      return { 'Shift-Enter': () => Boolean(this.editor && !this.editor.isDestroyed && this.editor.commands.setHardBreak()) }
    },
    addCommands() {
      return {
        setHardBreak: () => ({ commands }) => commands.first([() => commands.exitCode(), () => commands.insertContent({ type: this.name })]),
      }
    },
  })
}

export function readEditorText(editor: Editor, fileName: string | null): string {
  return normalizeEditorText(isTxtFile(fileName) ? editor.getText({ blockSeparator: '\n' }) : editor.getMarkdown())
}

/** Rebuilds editor state after file switches so undo history never crosses files. */
export function resetEditorStateHistory(editor: Editor) {
  const { schema, doc, selection, plugins } = editor.state
  editor.view.updateState(EditorState.create({ schema, doc, selection, plugins }))
}

/** Replaces the document and clears per-document plugin state in one view update. */
export function replaceEditorDocumentWithFreshState(editor: Editor, document: ProseMirrorNode) {
  const state = editor.state
  const tr = state.tr.replaceWith(0, state.doc.content.size, document)
  editor.view.updateState(EditorState.create({ schema: state.schema, doc: tr.doc, selection: tr.selection, plugins: state.plugins }))
}

/** Replaces editor content without adding an undo step, optionally retaining the current selection. */
export function replaceEditorDocument(
  editor: Editor,
  content: Content,
  { contentType, preserveSelection }: { contentType: 'html' | 'markdown' | 'json'; preserveSelection: boolean },
) {
  const prev = preserveSelection ? { from: editor.state.selection.from, to: editor.state.selection.to } : null
  const restoreFocus = preserveSelection && editor.view.hasFocus()
  editor.chain().setMeta('addToHistory', false).setContent(content, { emitUpdate: false, contentType }).run()
  if (!prev) return
  const max = Math.max(1, editor.state.doc.content.size - 1)
  const from = Math.min(Math.max(1, prev.from), max)
  editor.commands.setTextSelection({ from, to: Math.min(Math.max(from, prev.to), max) })
  if (restoreFocus) editor.commands.focus()
}

/** Places a collapsed caret at ProseMirror's click position without disturbing range selection. */
export function placeEditorCaretAtClick(view: EditorView, position: number, event?: MouseEvent) {
  if (!view.state.selection.empty || event?.shiftKey || event?.metaKey || event?.ctrlKey || event?.altKey) return false
  const bounded = Math.min(Math.max(0, position), view.state.doc.content.size)
  view.dispatch(view.state.tr.setSelection(Selection.near(view.state.doc.resolve(bounded))))
  view.focus()
  return true
}

export function normalizeEditorText(text: string): string {
  return text.replace(/\r\n/g, '\n').split('\n').map((l) => l.trimEnd()).join('\n').replace(/\n{4,}/g, '\n\n\n').trimEnd().concat('\n')
}

export function updateCharacterStats(editor: Editor, setSelected: (v: number) => void, setTotal?: (v: number) => void) {
  setTotal?.(editor.storage.characterCount.characters())
  const { from, to, empty } = editor.state.selection
  setSelected(empty ? 0 : countTextCharacters(editor.state.doc.textBetween(from, to, '\n')))
}

function isJSWhitespace(code: number): boolean {
  if (code <= 0x20) return code === 0x20 || (code >= 0x09 && code <= 0x0d)
  if (code < 0xa0) return false
  if (code === 0xa0 || code === 0x1680 || code === 0x2028 || code === 0x2029 || code === 0x202f || code === 0x205f || code === 0x3000 || code === 0xfeff) return true
  return code >= 0x2000 && code <= 0x200a
}

export function countTextCharacters(text: string): number {
  const len = text.length
  let count = len
  for (let i = 0; i < len; i += 1) {
    const code = text.charCodeAt(i)
    if (isJSWhitespace(code)) {
      count -= 1
    } else if (code >= 0xd800 && code <= 0xdbff && i + 1 < len) {
      const next = text.charCodeAt(i + 1)
      if (next >= 0xdc00 && next <= 0xdfff) {
        count -= 1
        i += 1
      }
    }
  }
  return count
}

/** Returns the 1-based top-level block line number at a ProseMirror document position. */
export function getLineNumber(doc: ProseMirrorNode, pos: number): number {
  if (pos <= 0) return 1
  return doc.resolve(Math.min(pos, doc.content.size)).index(0) + 1
}
