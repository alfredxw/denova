import { forwardRef, useEffect, useImperativeHandle, useRef, useState } from 'react'
import { AtSign, BookOpen, FileText, Hash, Palette } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { CommandGroup, CommandItem } from '@/components/ui/command'
import { INPUT_SUGGESTION_GROUP_CLASS_NAME, InputSuggestionMenu, inputSuggestionItemClassName } from './InputCommandMenu'

export interface ReferencePickerItem { value: string; label: string; description?: string; kind?: 'file' | 'lore' | 'style' }
export interface FileReferencePickerHandle { moveActive: (direction: 1 | -1) => boolean; selectActive: () => boolean }

interface FileReferencePickerProps {
  open: boolean; query: string; items: Array<string | ReferencePickerItem>; onSelect: (item: ReferencePickerItem) => void
  trigger?: '@' | '#'; placeholder?: string; emptyText?: string; heading?: string
}

const itemKey = (item: ReferencePickerItem) => `${item.kind || 'file'}:${item.value}`

/** Compact composer picker for @ references and # scene styles. */
export const FileReferencePicker = forwardRef<FileReferencePickerHandle, FileReferencePickerProps>(function FileReferencePicker({
  open, query, items, onSelect, trigger = '@', placeholder, emptyText, heading,
}, ref) {
  const { t } = useTranslation()
  const q = query.toLowerCase()
  const defaultKind = trigger === '#' ? 'style' as const : 'file' as const
  const visibleItems = items
    .map((item): ReferencePickerItem => typeof item === 'string' ? { value: item, label: item, kind: defaultKind } : { ...item, kind: item.kind ?? defaultKind })
    .filter((f) => `${f.label}\n${f.value}\n${f.description || ''}`.toLowerCase().includes(q))
    .slice(0, 30)
  const [activeIndex, setActiveIndex] = useState(0)
  const itemRefs = useRef<Array<HTMLDivElement | null>>([])
  const activeItem = visibleItems[activeIndex] ?? visibleItems[0]

  useEffect(() => { if (open) setActiveIndex(0) }, [open, query])
  useEffect(() => { if (activeIndex >= visibleItems.length) setActiveIndex(0) }, [activeIndex, visibleItems.length])
  useEffect(() => { if (open) itemRefs.current[activeIndex]?.scrollIntoView({ block: 'nearest' }) }, [activeIndex, open, visibleItems.length])

  useImperativeHandle(ref, () => ({
    moveActive(direction) {
      if (!open || !visibleItems.length) return false
      setActiveIndex((c) => (c + direction + visibleItems.length) % visibleItems.length)
      return true
    },
    selectActive() {
      if (!open || !activeItem) return false
      onSelect(activeItem)
      return true
    },
  }), [activeItem, onSelect, open, visibleItems.length])

  return (
    <InputSuggestionMenu
      open={open} value={activeItem ? itemKey(activeItem) : undefined}
      onValueChange={(value) => { const idx = visibleItems.findIndex((i) => itemKey(i) === value); if (idx >= 0) setActiveIndex(idx) }}
      icon={trigger === '#' ? Hash : AtSign} title={heading ?? t('chat.fileReference.heading')}
      description={placeholder ?? t('chat.fileReference.placeholder')} shortcut={trigger} emptyText={emptyText ?? t('chat.fileReference.empty')}
    >
      <CommandGroup className={INPUT_SUGGESTION_GROUP_CLASS_NAME}>
        {visibleItems.map((file, index) => {
          const active = index === activeIndex
          const ItemIcon = file.kind === 'lore' ? BookOpen : file.kind === 'style' ? Palette : FileText
          const kindLabel = t(file.kind === 'lore' ? 'chat.fileReference.kindLore' : file.kind === 'style' ? 'chat.fileReference.kindStyle' : 'chat.fileReference.kindFile')
          return (
            <CommandItem
              key={itemKey(file)} ref={(el) => { itemRefs.current[index] = el }} value={itemKey(file)}
              data-reference-kind={file.kind} onMouseEnter={() => setActiveIndex(index)} onSelect={() => onSelect(file)}
              aria-label={[`${trigger}${file.label}`, file.description, kindLabel].filter(Boolean).join(' · ')}
              className={inputSuggestionItemClassName(active)}
            >
              <span className={`flex size-6 shrink-0 items-center justify-center rounded-md ${active ? 'bg-[var(--nova-surface-2)] text-[var(--nova-text)]' : 'text-[var(--nova-text-faint)]'}`}><ItemIcon className="size-3.5" /></span>
              <span className="max-w-[42%] shrink-0 truncate text-xs font-medium text-[var(--nova-text)]">{trigger}{file.label}</span>
              <span className="min-w-0 flex-1 truncate text-xs text-[var(--nova-text-muted)]">{file.description}</span>
              <span className="ml-1 shrink-0 text-[11px] text-[var(--nova-text-faint)]">{kindLabel}</span>
            </CommandItem>
          )
        })}
      </CommandGroup>
    </InputSuggestionMenu>
  )
})
