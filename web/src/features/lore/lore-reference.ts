import { Node, nodeInputRule, type Editor, type JSONContent } from '@tiptap/core'
import { TableKit } from '@tiptap/extension-table'
import { MarkdownManager } from '@tiptap/markdown'
import type { Node as ProseMirrorNode } from '@tiptap/pm/model'
import { Plugin, PluginKey } from '@tiptap/pm/state'
import { Decoration, DecorationSet } from '@tiptap/pm/view'
import StarterKit from '@tiptap/starter-kit'
import Suggestion, { type SuggestionProps } from '@tiptap/suggestion'
import { createMarkdownParser } from '@/components/Editor/markdownParser'
import { RAW_MARKDOWN_NODE } from '@/components/Editor/markdownSourceDocument'

export const loreNameKey = (name: string) => name.trim().toLowerCase()
export const loreSuggestionKey = new PluginKey('loreSuggestion')

export const LoreReference = Node.create({
  name: 'loreReference', group: 'inline', inline: true, atom: true, selectable: true,
  extendNodeSchema: ext => (ext.name === 'loreReference' ? { leafText: (n: ProseMirrorNode) => n.attrs.name } : {}),
  addAttributes: () => ({ name: { default: '', parseHTML: el => el.getAttribute('data-lore-reference') } }),
  parseHTML: () => [{ tag: 'span[data-lore-reference]' }],
  renderHTML: ({ node }) => ['span', {
    'data-lore-reference': node.attrs.name, role: 'button', tabindex: '0',
    class: 'cursor-pointer rounded-sm text-primary underline decoration-dotted underline-offset-4 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
  }, node.attrs.name],
  renderText: ({ node }) => `[[${node.attrs.name}]]`,
  addInputRules() {
    return [nodeInputRule({ find: /(?<!\\)\[\[((?:(?!\[\[|\]\])[^\n])+(?:\](?=\]\]))?)\]\]$/, type: this.type, getAttributes: m => (m[1].trim() ? { name: m[1].trim() } : false) })]
  },
  markdownTokenizer: {
    name: 'loreReference', level: 'inline', start: src => src.indexOf('[['),
    tokenize(src) {
      const m = /^\[\[((?:(?!\[\[|\]\])[\s\S])+(?:\](?=\]\]))?)\]\]/.exec(src)
      return m?.[1].trim() ? { type: 'loreReference', raw: m[0], name: m[1].trim() } : undefined
    },
  },
  parseMarkdown: (token, helpers) => helpers.createNode('loreReference', { name: token.name }),
  renderMarkdown: node => `[[${node.attrs?.name}]]`,
})

const parser = new MarkdownManager({ marked: createMarkdownParser(), extensions: [StarterKit, TableKit, LoreReference] })

/** Uses the editor's parser so backlinks and visible links agree, including escapes and tables. */
export function loreReferenceNames(content: string): string[] {
  const names = new Map<string, string>()
  const visit = (n: JSONContent) => {
    if (n.type === LoreReference.name) { const name = String(n.attrs?.name || ''); names.set(loreNameKey(name), name) }
    n.content?.forEach(visit)
  }
  visit(parser.parse(content))
  return [...names.values()]
}

export function createLoreReferenceExtension(options: {
  describe: (name: string) => { label: string; missing: boolean }; onOpen: (name: string) => void
  onSuggest: (props: SuggestionProps | null) => void; onKeyDown: (e: KeyboardEvent) => boolean; onEditor: (editor: Editor | null) => void
}) {
  return LoreReference.extend({
    onCreate({ editor }) { options.onEditor(editor) },
    onDestroy() { options.onEditor(null) },
    addProseMirrorPlugins() {
      const openTarget = (e: Event) => {
        const el = e.target instanceof Element ? e.target.closest('[data-lore-reference]') : null
        if (!el) return false
        e.preventDefault(); options.onOpen(el.getAttribute('data-lore-reference') || ''); return true
      }
      return [
        new Plugin({
          props: {
            decorations(state) {
              const decos: Decoration[] = []
              state.doc.descendants((node, pos) => {
                if (node.type.name !== LoreReference.name) return
                const { label, missing } = options.describe(node.attrs.name)
                decos.push(Decoration.node(pos, pos + node.nodeSize, { title: label, 'aria-label': label, 'data-reference-missing': String(missing), ...(missing ? { class: 'text-destructive decoration-wavy' } : {}) }))
              })
              return DecorationSet.create(state.doc, decos)
            },
            handleDOMEvents: { click: (_v, e) => openTarget(e), keydown: (_v, e) => (e.key === 'Enter' || e.key === ' ') && openTarget(e) },
          },
        }),
        Suggestion({
          editor: this.editor, pluginKey: loreSuggestionKey, char: '@', allowSpaces: true, allowedPrefixes: null,
          allow: ({ state: { selection: { $from } } }) => (!$from.parent.type.spec.code || $from.parent.type.name === RAW_MARKDOWN_NODE) && !$from.marks().some(m => m.type.spec.code),
          render: () => ({ onStart: options.onSuggest, onUpdate: options.onSuggest, onExit: () => options.onSuggest(null), onKeyDown: ({ event }) => !event.isComposing && event.keyCode !== 229 && options.onKeyDown(event) }),
        }),
      ]
    },
  })
}
