import type { ReactNode, RefObject } from 'react'
import type { Editor } from '@tiptap/react'
import { EditorContent } from '@tiptap/react'

import { EditorSearchBar } from './EditorSearchBar'
import type { EditorSettings } from './EditorSettingsPanel'
import { SelectionToolbar, type SelectionToolbarExtraAction } from './SelectionToolbar'

interface EditorSurfaceProps {
  containerRef: RefObject<HTMLDivElement | null>
  editor: Editor | null
  settings: EditorSettings
  themeStyle: {
    background: string
    color: string
    accent: string
    dialogueHighlight: string
  }
  nativeIndent: boolean
  search: {
    open: boolean
    inputRef: RefObject<HTMLInputElement | null>
    query: string
    matchIndex: number
    matchCount: number
    useRegex: boolean
    replaceOpen: boolean
    replaceText: string
    onQueryChange: (query: string) => void
    onNavigate: (direction: 1 | -1) => void
    onClose: () => void
    onToggleRegex: () => void
    onToggleReplace: () => void
    onReplaceChange: (text: string) => void
    onReplace: () => void
    onReplaceAll: () => void
  }
  showSelectionToolbar: boolean
  selectionToolbarMode?: 'quote' | 'comment'
  selectionLeadingAction?: SelectionToolbarExtraAction | null
  onSelectionAction?: () => void
  selectionSecondaryAction?: SelectionToolbarExtraAction | null
  reviewAnnotations?: ReactNode
  loreLensOverlay?: ReactNode
  inlineEditOverlay?: ReactNode
  /** Mobile start-of-chapter prompt rendered before the editor content. */
  startOfChapter?: ReactNode
  /** Mobile end-of-chapter prompt rendered in the document flow after the editor content. */
  endOfChapter?: ReactNode
}

/** Pure presentation surface; WritingDocumentEditor owns synchronization and persistence. */
export function EditorSurface({
  containerRef,
  editor,
  settings,
  themeStyle,
  nativeIndent,
  search,
  showSelectionToolbar,
  selectionToolbarMode = 'quote',
  selectionLeadingAction,
  onSelectionAction,
  selectionSecondaryAction,
  reviewAnnotations,
  loreLensOverlay,
  inlineEditOverlay,
  startOfChapter,
  endOfChapter,
}: EditorSurfaceProps) {
  return (
    <div
      ref={containerRef}
      data-editor-scroll="true"
      className="relative flex-1 overflow-y-auto px-4 py-6 md:px-10 md:py-8"
      style={{
        background: themeStyle.background,
        ['--nova-editor-color' as string]: themeStyle.color,
        ['--nova-editor-accent' as string]: themeStyle.accent,
        ['--nova-editor-line-height' as string]: String(settings.lineHeight),
        ['--nova-editor-first-line-indent' as string]: settings.firstLineIndent && !nativeIndent ? '2em' : '0',
        ['--nova-editor-dialogue-highlight' as string]: settings.dialogueHighlightColor || themeStyle.dialogueHighlight,
        overscrollBehaviorY: 'contain',
      }}
    >
      {search.open && (
        <EditorSearchBar
          inputRef={search.inputRef}
          query={search.query}
          matchIndex={search.matchIndex}
          matchCount={search.matchCount}
          useRegex={search.useRegex}
          replaceOpen={search.replaceOpen}
          replaceText={search.replaceText}
          onQueryChange={search.onQueryChange}
          onNavigate={search.onNavigate}
          onClose={search.onClose}
          onToggleRegex={search.onToggleRegex}
          onToggleReplace={search.onToggleReplace}
          onReplaceChange={search.onReplaceChange}
          onReplace={search.onReplace}
          onReplaceAll={search.onReplaceAll}
        />
      )}
      {startOfChapter}
      <EditorContent
        editor={editor}
        className={`editor-content editor-theme-${settings.theme}`}
      />
      {endOfChapter}
      {reviewAnnotations}
      {loreLensOverlay}
      {inlineEditOverlay}
      {editor && showSelectionToolbar && (
        <SelectionToolbar
          editor={editor}
          mode={selectionToolbarMode}
          leadingAction={selectionLeadingAction}
          onAction={onSelectionAction}
          secondaryAction={selectionSecondaryAction}
        />
      )}
    </div>
  )
}
