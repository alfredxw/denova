import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Sparkles } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { EditorContent, useEditor, type Editor } from '@tiptap/react'
import StarterKit from '@tiptap/starter-kit'
import { TableKit } from '@tiptap/extension-table'
import { Markdown } from '@tiptap/markdown'
import type { Extensions } from '@tiptap/core'
import type { DocumentReviewController, DocumentReviewNavigationIntent } from '@/features/document-review/controller'
import { sameDocumentReviewTarget, type DocumentReviewTarget } from '@/features/document-review/types'
import type { LoreItem } from '@/lib/api'
import type { InlineEditMode } from '@/lib/api-client/inline-edit'
import { projectFileAssetURL } from '@/lib/api-client/project-files'
import { isSaveShortcut } from '@/lib/keyboard'
import { cn } from '@/lib/utils'
import {
  createDocumentReviewExtension, DocumentReviewAnnotations, sameReviewPortalTargets,
  type DocumentReviewAnnotationsHandle, type DocumentReviewDecorationState, type DocumentReviewPortalTarget,
} from './DocumentReviewAnnotations'
import { richMarkdownReviewAdapter, sourceMarkdownReviewAdapter, type DocumentReviewSnapshot } from './documentReviewAnchors'
import { createSearchHighlightExtension, findSearchMatches, searchPluginKey, selectSearchMatch, type SearchState } from './editorDecorations'
import { createIndentedHardBreakExtension, createWorkspaceImageExtension, insertPastedWorkspaceMarkdownImage, normalizeEditorText, placeEditorCaretAtClick, replaceEditorDocument, resetEditorStateHistory } from './editorDocument'
import { SelectionToolbar } from './EditorSurface'
import { InlineEditPopover } from './inline-edit/InlineEditPopover'
import { createInlineEditDecorationExtension, useTipTapInlineEdit } from './inline-edit/applyInlineEditToEditor'
import { createMarkdownParser } from './markdownParser'
import { createMarkdownSourceDocument, RawMarkdown, readMarkdownSourceDocument } from './markdownSourceDocument'

export type MarkdownContentMode = 'rich' | 'source'
export interface MarkdownContentEditorReview {
  target: DocumentReviewTarget; resourceLabel: string; controller: DocumentReviewController
  prepareSnapshot: () => Promise<DocumentReviewSnapshot>; navigationIntent?: DocumentReviewNavigationIntent | null
}
export interface MarkdownContentEditorInlineEdit { mode: InlineEditMode; loreItems?: readonly LoreItem[] }
export interface MarkdownContentEditorProps {
  projectId: string; value: string; onChange: (markdown: string) => void; mode: MarkdownContentMode
  highlightQuery?: string; onSaveShortcut?: () => void; autoFocus?: boolean
  review?: MarkdownContentEditorReview; inlineEdit?: MarkdownContentEditorInlineEdit
  extensions?: Extensions; readOnly?: boolean; 'aria-label'?: string; className?: string
}

const readModeContent = (editor: Editor, mode: MarkdownContentMode) =>
  mode === 'source' ? (readMarkdownSourceDocument(editor)?.content ?? '') : normalizeEditorText(editor.getMarkdown())

/** Controlled TipTap Markdown editor with rich and literal-source representations. */
export function MarkdownContentEditor({
  projectId, value, onChange, mode, highlightQuery, onSaveShortcut, autoFocus = false,
  review, inlineEdit: inlineEditConfig, extensions = [], readOnly = false, className, 'aria-label': ariaLabel,
}: MarkdownContentEditorProps) {
  const { t } = useTranslation()
  const initialModeRef = useRef(mode), renderedModeRef = useRef(mode), modeRef = useRef(mode)
  modeRef.current = mode
  const searchStateRef = useRef<SearchState>({ query: '', index: 0, useRegex: false })
  const [hasSelection, setHasSelection] = useState(false)
  const [reviewPortalTargets, setReviewPortalTargets] = useState<DocumentReviewPortalTarget[]>([])
  const containerRef = useRef<HTMLDivElement>(null)
  const reviewAnnotationsRef = useRef<DocumentReviewAnnotationsHandle>(null)
  const reviewDecoRef = useRef<DocumentReviewDecorationState>({ enabled: false, decorations: [] })
  const lastNavNonceRef = useRef<number | null>(null)
  const reviewRef = useRef(review); reviewRef.current = review
  const lastEmittedRef = useRef(value)
  const onChangeRef = useRef(onChange), onSaveShortcutRef = useRef(onSaveShortcut)
  useEffect(() => { onChangeRef.current = onChange; onSaveShortcutRef.current = onSaveShortcut })

  const updatePortalTargets = useCallback((targets: DocumentReviewPortalTarget[]) => {
    setReviewPortalTargets((cur) => sameReviewPortalTargets(cur, targets) ? cur : targets)
  }, [])
  const openInlineEditRef = useRef<() => boolean>(() => false)
  const editorExtensions = useMemo(() => [
    StarterKit.configure({ hardBreak: false, trailingNode: { notAfter: ['rawMarkdown'] } }),
    RawMarkdown.configure({ isSourceMode: () => modeRef.current === 'source' }),
    createIndentedHardBreakExtension(),
    createSearchHighlightExtension(searchStateRef),
    createInlineEditDecorationExtension(),
    createWorkspaceImageExtension((p) => projectFileAssetURL(projectId, p)),
    createDocumentReviewExtension(reviewDecoRef, updatePortalTargets),
    TableKit.configure({ table: { resizable: false } }),
    ...extensions,
    Markdown.configure({ marked: createMarkdownParser(), markedOptions: { gfm: true, breaks: true } }),
  ], [extensions, projectId, updatePortalTargets])

  const editor = useEditor({
    editable: !readOnly,
    autofocus: autoFocus ? 'end' : false,
    extensions: editorExtensions,
    content: initialModeRef.current === 'source' ? createMarkdownSourceDocument(value) : value,
    contentType: initialModeRef.current === 'source' ? 'json' : 'markdown',
    editorProps: {
      attributes: { role: readOnly ? 'document' : 'textbox', 'aria-multiline': 'true', ...(ariaLabel ? { 'aria-label': ariaLabel } : {}) },
      handlePaste: (view, event) => modeRef.current === 'rich' && insertPastedWorkspaceMarkdownImage(view, event),
      handleKeyDown: (_view, e) => {
        if (!e.isComposing && (e.metaKey || e.ctrlKey) && !e.shiftKey && !e.altKey && e.key.toLowerCase() === 'j' && openInlineEditRef.current()) {
          e.preventDefault(); e.stopPropagation(); return true
        }
        if ((e.metaKey || e.ctrlKey) && e.shiftKey && e.key.toLowerCase() === 'l' && reviewRef.current) {
          e.preventDefault(); e.stopPropagation(); reviewAnnotationsRef.current?.startSelectionComment(); return true
        }
        if (!isSaveShortcut(e)) return false
        e.preventDefault(); e.stopPropagation(); onSaveShortcutRef.current?.(); return true
      },
      handleClick: (view, pos, event) => { placeEditorCaretAtClick(view, pos, event); return false },
    },
    onUpdate: ({ editor: instance }) => { const md = readModeContent(instance, modeRef.current); lastEmittedRef.current = md; onChangeRef.current(md) },
  })

  useEffect(() => {
    const intent = review?.navigationIntent
    if (intent && lastNavNonceRef.current !== intent.nonce && reviewAnnotationsRef.current?.revealComment(intent.commentID)) lastNavNonceRef.current = intent.nonce
  }, [review?.controller.comments, review?.navigationIntent])

  useEffect(() => {
    if (!editor || editor.isDestroyed) return
    if (ariaLabel) editor.view.dom.setAttribute('aria-label', ariaLabel); else editor.view.dom.removeAttribute('aria-label')
  }, [ariaLabel, editor])

  useEffect(() => {
    if (!editor || editor.isDestroyed) return
    const prevMode = renderedModeRef.current, modeChanged = prevMode !== mode
    if (!modeChanged && value === lastEmittedRef.current) return
    const current = readModeContent(editor, prevMode)
    lastEmittedRef.current = value; renderedModeRef.current = mode
    if (!modeChanged && value === current) return
    replaceEditorDocument(editor, mode === 'source' ? createMarkdownSourceDocument(value) : value, { contentType: mode === 'source' ? 'json' : 'markdown', preserveSelection: !modeChanged })
    if (modeChanged) resetEditorStateHistory(editor)
  }, [editor, mode, value])

  useEffect(() => {
    if (!editor || editor.isDestroyed) return
    const query = highlightQuery?.trim() || ''
    searchStateRef.current = { query, index: 0, useRegex: false }
    editor.view.dispatch(editor.state.tr.setMeta(searchPluginKey, true))
    if (!query) return
    const matches = findSearchMatches(editor, query)
    if (matches.length > 0) selectSearchMatch(editor, matches[0])
  }, [editor, highlightQuery, mode])

  useEffect(() => {
    if (!editor || editor.isDestroyed) return
    const syncSelection = () => {
      const { from, to, empty } = editor.state.selection
      const next = !empty && editor.state.doc.textBetween(from, to, '\n').trim().length > 0
      setHasSelection((cur) => (cur === next ? cur : next))
    }
    syncSelection()
    editor.on('selectionUpdate', syncSelection)
    editor.on('update', syncSelection)
    return () => { editor.off('selectionUpdate', syncSelection); editor.off('update', syncSelection) }
  }, [editor])

  const inlineEditEnabled = Boolean(inlineEditConfig && projectId && !readOnly && mode === 'rich')
  const inlineEdit = useTipTapInlineEdit({ editor, containerRef, enabled: inlineEditEnabled, isMarkdown: true, resetKey: `${projectId}:${mode}:${String(readOnly)}`, loreItems: inlineEditConfig?.loreItems ?? [] })
  openInlineEditRef.current = inlineEdit.openFromCurrentSelection

  const selectionLeadingAction = useMemo(() => inlineEditEnabled ? ({
    label: t('editor.inlineEdit.action'), icon: <Sparkles className="h-3.5 w-3.5 text-amber-500 dark:text-amber-400" />, onClick: () => { inlineEdit.openFromCurrentSelection() },
  }) : null, [inlineEdit.openFromCurrentSelection, inlineEditEnabled, t])
  const reviewComments = useMemo(
    () => (review ? review.controller.comments.filter((c) => sameDocumentReviewTarget(c.target, review.target)) : []),
    [review?.controller.comments, review?.target],
  )

  return (
    <div ref={containerRef} className={cn('relative min-h-0 min-w-0', className)}>
      <EditorContent editor={editor} data-content-mode={mode} className="nova-markdown-editor nova-rich-markdown chat-agent-message min-w-0 text-[var(--nova-text)]" />
      {editor && review && (
        <DocumentReviewAnnotations
          ref={reviewAnnotationsRef} editor={editor} target={review.target} resourceLabel={review.resourceLabel}
          containerRef={containerRef} comments={reviewComments}
          decorationStateRef={reviewDecoRef} portalTargets={reviewPortalTargets}
          anchorAdapter={mode === 'source' ? sourceMarkdownReviewAdapter : richMarkdownReviewAdapter} enableBlockComments={mode === 'rich'}
          onPrepareSnapshot={review.prepareSnapshot} onCreate={review.controller.onCreate} onUpdate={review.controller.onUpdate} onDelete={review.controller.onDelete}
        />
      )}
      {editor && inlineEdit.session && inlineEditConfig && (
        <InlineEditPopover projectId={projectId} mode={inlineEditConfig.mode} {...inlineEdit.session} containerRef={containerRef} onApply={inlineEdit.apply} onClose={inlineEdit.close} />
      )}
      {editor && hasSelection && !inlineEdit.isOpen && (review || selectionLeadingAction) && (
        <SelectionToolbar editor={editor} mode="comment" leadingAction={selectionLeadingAction} onAction={review ? () => reviewAnnotationsRef.current?.startSelectionComment() : undefined} />
      )}
    </div>
  )
}
