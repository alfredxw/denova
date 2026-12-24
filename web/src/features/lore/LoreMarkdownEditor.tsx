import { useEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import type { Editor } from '@tiptap/core'
import { exitSuggestion, type SuggestionProps } from '@tiptap/suggestion'
import { useTranslation } from 'react-i18next'
import { FileReferencePicker, type FileReferencePickerHandle } from '@/components/Chat/FileReferencePicker'
import { MarkdownContentEditor, type MarkdownContentEditorProps } from '@/components/Editor/MarkdownContentEditor'
import type { LoreItem } from '@/lib/api'
import { createLoreReferenceExtension, loreNameKey, loreSuggestionKey } from './lore-reference'

/** Shared editable/read-only Lore Markdown surface. Opening references never replaces a draft. */
export function LoreMarkdownEditor({ items, onOpenReference, ...props }: MarkdownContentEditorProps & { items: LoreItem[]; onOpenReference: (name: string) => void }) {
  const { t } = useTranslation()
  const [suggestion, setSuggestion] = useState<SuggestionProps | null>(null)
  const picker = useRef<FileReferencePickerHandle>(null), editorRef = useRef<Editor | null>(null)
  const cur = useRef({ items, onOpenReference, t }); cur.current = { items, onOpenReference, t }

  const extensions = useMemo(() => [createLoreReferenceExtension({
    describe: name => {
      const item = cur.current.items.find(i => loreNameKey(i.name) === loreNameKey(name))
      return { missing: !item, label: cur.current.t(item ? (item.enabled ? 'lore.references.open' : 'lore.references.openDisabled') : 'lore.references.missing', { name }) }
    },
    onOpen: name => cur.current.onOpenReference(name), onSuggest: setSuggestion, onEditor: e => { editorRef.current = e },
    onKeyDown: e => ((e.key === 'ArrowUp' || e.key === 'ArrowDown') ? picker.current?.moveActive(e.key === 'ArrowUp' ? -1 : 1) : (e.key === 'Enter' || e.key === 'Tab') ? picker.current?.selectActive() : false) ?? false,
  })], [])

  useEffect(() => { if (editorRef.current && !editorRef.current.isDestroyed) editorRef.current.view.dispatch(editorRef.current.state.tr) }, [items, t])
  const rect = suggestion?.clientRect?.()
  return (
    <div className="relative flex min-h-0 min-w-0 flex-1 flex-col">
      <MarkdownContentEditor {...props} extensions={extensions} />
      {suggestion && !props.readOnly && createPortal(
        <div style={{ position: 'fixed', left: rect?.left ?? 0, top: rect?.top ?? 0 }}>
          <FileReferencePicker ref={picker} open query={suggestion.query}
            items={items.map(i => ({ value: i.name, label: i.name, description: i.enabled ? i.brief_description : t('lore.references.disabled'), kind: 'lore' }))}
            heading={t('lore.references.insert')} placeholder={t('lore.references.search')} emptyText={t('lore.references.noMatches')}
            onSelect={item => {
              exitSuggestion(suggestion.editor.view, loreSuggestionKey)
              suggestion.editor.chain().focus().insertContentAt(suggestion.range, props.mode === 'source'
                ? { type: 'text', text: `[[${item.value}]]` } : { type: 'loreReference', attrs: { name: item.value } }).run()
            }} />
        </div>, document.body,
      )}
    </div>
  )
}
