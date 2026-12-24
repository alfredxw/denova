import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties, type KeyboardEvent, type RefObject } from 'react'
import { ArrowDownToLine, Check, CornerDownLeft, MessageSquareShare, RefreshCw, Settings, Sparkles, Square, X } from 'lucide-react'
import { diffChars, diffWords } from 'diff'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { requestSettingsSection } from '@/features/onboarding/events'
import { useIsMobile } from '@/hooks/useIsMobile'
import { APIError } from '@/lib/api-client/client'
import { streamInlineEdit, type InlineEditMeta, type InlineEditMode } from '@/lib/api-client/inline-edit'
import { cn } from '@/lib/utils'
import type { InlineEditApplyAction } from './applyInlineEditToEditor'
import { inlineEditPresetsFor } from './inlineEditPresets'

export interface InlineEditAnchor { top: number; bottom: number; left: number }
export interface InlineEditDiffPart { value: string; kind: 'equal' | 'added' | 'removed' }
export interface InlineEditPopoverProps {
  projectId: string; mode: InlineEditMode; selection: string; before: string; after: string
  matchedLoreIds: readonly string[]; storyId?: string; layout?: 'floating' | 'embedded'
  anchor?: InlineEditAnchor | null; containerRef?: RefObject<HTMLElement | null>
  onApply: (text: string, action: InlineEditApplyAction) => void; onClose: () => void; onHandOffToChat?: (instruction: string) => void
}

const segmenterCache = new Map<string, Intl.Segmenter>()

/** Computes word-level prose diff with CJK-aware Intl.Segmenter tokenization. */
export function computeInlineEditDiff(original: string, proposed: string, locale = 'zh', segmenterOverride?: Intl.Segmenter | null): InlineEditDiffPart[] {
  if (original === proposed) return original ? [{ value: original, kind: 'equal' }] : []
  if (!original) return [{ value: proposed, kind: 'added' }]
  if (!proposed) return [{ value: original, kind: 'removed' }]
  let segmenter = segmenterOverride
  if (segmenter === undefined) {
    segmenter = null
    if (typeof Intl !== 'undefined' && typeof Intl.Segmenter === 'function') {
      const key = locale.trim() || 'zh'
      segmenter = segmenterCache.get(key) ?? null
      if (!segmenter) {
        try { segmenter = new Intl.Segmenter(key, { granularity: 'word' }); segmenterCache.set(key, segmenter) } catch { segmenter = null }
      }
    }
  }
  const result: InlineEditDiffPart[] = []
  for (const c of segmenter ? diffWords(original, proposed, { intlSegmenter: segmenter }) : diffChars(original, proposed)) {
    if (!c.value) continue
    const kind: InlineEditDiffPart['kind'] = c.added ? 'added' : c.removed ? 'removed' : 'equal'
    const prev = result.at(-1)
    if (prev?.kind === kind) prev.value += c.value
    else result.push({ value: c.value, kind })
  }
  return result
}

const pillCls = (active: boolean) => cn(
  'inline-flex h-5 items-center rounded-full border px-2 text-[10px] transition-colors disabled:opacity-50',
  active ? 'border-[var(--nova-border)] bg-[var(--nova-active)] text-[var(--nova-text)]' : 'border-transparent bg-transparent text-[var(--nova-text-faint)] line-through hover:bg-[var(--nova-hover)]',
)
const ghostActionCls = 'h-7 gap-1 px-2 text-xs text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]'

/** Unified inline AI rewrite/insertion popover shared across Writing, Lore, and Game turn editors. */
export function InlineEditPopover({
  projectId, mode, selection, before, after, matchedLoreIds, storyId,
  layout = 'floating', anchor = null, containerRef, onApply, onClose, onHandOffToChat,
}: InlineEditPopoverProps) {
  const { t, i18n } = useTranslation()
  const isMobile = useIsMobile()
  const hasSelection = selection.length > 0
  const presets = useMemo(() => inlineEditPresetsFor(mode, hasSelection), [mode, hasSelection])
  const supportsStyle = mode !== 'lore'

  const [phase, setPhase] = useState<'idle' | 'streaming' | 'preview' | 'error'>('idle')
  const [instruction, setInstruction] = useState('')
  const [lastInstruction, setLastInstruction] = useState('')
  const [refinement, setRefinement] = useState('')
  const [output, setOutput] = useState('')
  const [previewMode, setPreviewMode] = useState<'diff' | 'result'>(hasSelection ? 'diff' : 'result')
  const [includeStyle, setIncludeStyle] = useState(supportsStyle)
  const [includeLore, setIncludeLore] = useState(matchedLoreIds.length > 0)
  const [meta, setMeta] = useState<InlineEditMeta | null>(null)
  const [error, setError] = useState<{ message: string; code?: string } | null>(null)

  const abortRef = useRef<AbortController | null>(null)
  const inputRef = useRef<HTMLInputElement>(null)
  const refineInputRef = useRef<HTMLInputElement>(null)
  const previewScrollRef = useRef<HTMLDivElement>(null)

  const abortStream = useCallback(() => { abortRef.current?.abort(); abortRef.current = null }, [])
  useEffect(() => abortStream, [abortStream])
  useEffect(() => { if (phase === 'idle') inputRef.current?.focus({ preventScroll: true }) }, [phase])
  useEffect(() => { if (phase === 'streaming' && previewScrollRef.current) previewScrollRef.current.scrollTop = previewScrollRef.current.scrollHeight }, [output, phase])

  const runEdit = useCallback(async (promptText: string, previousResult = '') => {
    const trimmed = promptText.trim()
    if (!trimmed) return
    abortStream()
    const controller = new AbortController()
    abortRef.current = controller
    setLastInstruction(trimmed); setError(null); setOutput(''); setPhase('streaming'); setPreviewMode(hasSelection ? 'diff' : 'result')
    try {
      const finalText = await streamInlineEdit({
        projectId, mode, instruction: trimmed, selection, before, after,
        previous_result: previousResult || undefined,
        lore_ids: includeLore && matchedLoreIds.length > 0 ? [...matchedLoreIds] : undefined,
        include_lore: includeLore && matchedLoreIds.length > 0,
        include_style: supportsStyle && includeStyle, story_id: storyId || undefined,
      }, {
        onMeta: (m) => { if (!controller.signal.aborted) setMeta(m) },
        onDelta: (d) => { if (!controller.signal.aborted) setOutput((prev) => prev + d) },
      }, controller.signal)
      if (controller.signal.aborted) return
      setOutput(finalText); setRefinement(''); setPhase('preview')
    } catch (err) {
      if (controller.signal.aborted || (err instanceof DOMException && err.name === 'AbortError')) return
      setError({ message: err instanceof APIError ? (err.summary || err.message) : err instanceof Error ? err.message : t('editor.inlineEdit.failed'), code: err instanceof APIError ? err.code : undefined })
      setPhase('error')
    } finally { if (abortRef.current === controller) abortRef.current = null }
  }, [abortStream, after, before, hasSelection, includeLore, includeStyle, matchedLoreIds, mode, projectId, selection, storyId, supportsStyle, t])

  const handleClose = useCallback(() => { abortStream(); onClose() }, [abortStream, onClose])
  const handleStop = useCallback(() => { abortStream(); setPhase(output.trim() ? 'preview' : 'idle') }, [abortStream, output])
  const handleAccept = useCallback((action: InlineEditApplyAction) => { if (output.trim()) { abortStream(); onApply(output, action) } }, [abortStream, onApply, output])

  const handleKeyDown = useCallback((e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); if (phase === 'streaming') handleStop(); else handleClose(); return }
    if (phase === 'preview' && output.trim() && ((e.key === 'Tab' && !e.shiftKey && e.target !== refineInputRef.current) || (e.key === 'Enter' && (e.metaKey || e.ctrlKey)))) {
      e.preventDefault(); e.stopPropagation(); handleAccept('replace')
    }
  }, [handleAccept, handleClose, handleStop, output, phase])

  const diffParts = useMemo(() => (hasSelection && previewMode === 'diff' ? computeInlineEditDiff(selection, output, i18n.language) : []), [hasSelection, i18n.language, output, previewMode, selection])
  const floatingStyle = useMemo<CSSProperties | undefined>(() => {
    if (layout !== 'floating') return undefined
    if (isMobile) return { position: 'sticky', bottom: 8, left: 0, right: 0, marginInline: 'auto' }
    if (!anchor) return undefined
    const el = containerRef?.current, cw = el?.clientWidth ?? 680, ch = el?.clientHeight ?? 520, st = el?.scrollTop ?? 0
    const width = Math.min(480, Math.max(280, cw - 24)), left = Math.max(12, Math.min(anchor.left, cw - width - 12))
    const estH = phase === 'idle' ? 148 : 300
    const above = anchor.bottom + 8 + estH > st + ch && anchor.top - 8 - estH >= st
    return { position: 'absolute', top: above ? Math.max(st + 8, anchor.top - estH - 8) : anchor.bottom + 8, left, width }
  }, [anchor, containerRef, isMobile, layout, phase])

  const isModelRequired = error?.code === 'api.inlineEdit.modelRequired'
  const title = t(hasSelection ? 'editor.inlineEdit.titleRewrite' : 'editor.inlineEdit.titleInsert')

  return (
    <div
      role="dialog" aria-label={title} data-testid="inline-edit-popover" style={floatingStyle}
      onKeyDown={handleKeyDown} onPointerDown={(e) => e.stopPropagation()}
      className={cn('z-40 flex flex-col overflow-hidden rounded-xl border border-[var(--nova-border)] bg-[var(--nova-menu-bg)] text-[var(--nova-text)] shadow-2xl backdrop-blur', layout === 'floating' && isMobile && 'w-[calc(100%-8px)]', layout === 'embedded' && 'w-full shadow-sm')}
    >
      <div className="flex items-center justify-between gap-2 border-b border-[var(--nova-border-soft)] px-3 py-2">
        <div className="flex min-w-0 items-center gap-1.5">
          <Sparkles className="h-3.5 w-3.5 shrink-0 text-amber-500 dark:text-amber-400" />
          <span className="truncate text-xs font-medium">{title}</span>
          {supportsStyle && <button type="button" disabled={phase === 'streaming'} onClick={() => setIncludeStyle((v) => !v)} aria-pressed={includeStyle} className={pillCls(includeStyle)} title={t('editor.inlineEdit.toggleStyle')}>{meta?.style_name && includeStyle ? meta.style_name : t('editor.inlineEdit.styleTag')}</button>}
          {matchedLoreIds.length > 0 && <button type="button" disabled={phase === 'streaming'} onClick={() => setIncludeLore((v) => !v)} aria-pressed={includeLore} className={pillCls(includeLore)} title={t('editor.inlineEdit.toggleLore')}>{t('editor.inlineEdit.loreTag', { count: matchedLoreIds.length })}</button>}
        </div>
        <Button type="button" variant="ghost" size="icon-xs" onClick={handleClose} aria-label={t('common.close')} className="text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]"><X className="h-3.5 w-3.5" /></Button>
      </div>

      {(phase === 'idle' || phase === 'error') && (
        <div className="flex flex-col gap-2 p-2.5">
          <form className="flex items-center gap-1.5" onSubmit={(e) => { e.preventDefault(); void runEdit(instruction) }}>
            <input ref={inputRef} type="text" value={instruction} onChange={(e) => setInstruction(e.target.value)} placeholder={t(hasSelection ? 'editor.inlineEdit.placeholderRewrite' : 'editor.inlineEdit.placeholderInsert')} aria-label={t('editor.inlineEdit.instructionLabel')} className="h-8 min-w-0 flex-1 rounded-lg border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2.5 text-xs text-[var(--nova-text)] placeholder:text-[var(--nova-text-faint)] focus:border-[var(--nova-text-muted)] focus:outline-none" />
            <Button type="submit" size="sm" disabled={!instruction.trim()} className="h-8 shrink-0 gap-1 px-2.5 text-xs"><CornerDownLeft className="h-3.5 w-3.5" />{t('editor.inlineEdit.run')}</Button>
          </form>
          <div className="flex flex-wrap items-center gap-1">
            {presets.map((preset) => (
              <button key={preset.id} type="button" onClick={() => { const p = t(preset.instructionKey); setInstruction(p); void runEdit(p) }} className="rounded-md border border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)] px-2 py-1 text-[11px] text-[var(--nova-text-muted)] transition-colors hover:border-[var(--nova-border)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]">
                {t(preset.labelKey)}
              </button>
            ))}
          </div>
          {phase === 'error' && error?.message && (
            <div role="alert" className="flex flex-col gap-2 rounded-lg border border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-2.5 py-2 text-xs text-[var(--nova-danger)]">
              <span>{error.message}</span>
              <div className="flex flex-wrap items-center gap-1.5">
                {isModelRequired && <Button type="button" size="xs" variant="outline" onClick={() => { handleClose(); requestSettingsSection('model') }} className="h-6 gap-1 text-[11px]"><Settings className="h-3 w-3" />{t('editor.inlineEdit.openModelSettings')}</Button>}
                {onHandOffToChat && <Button type="button" size="xs" variant="outline" onClick={() => { const h = instruction.trim() || lastInstruction; handleClose(); onHandOffToChat(h) }} className="h-6 gap-1 text-[11px]"><MessageSquareShare className="h-3 w-3" />{t('editor.inlineEdit.handOffToChat')}</Button>}
                {!isModelRequired && lastInstruction && <Button type="button" size="xs" variant="outline" onClick={() => void runEdit(lastInstruction)} className="h-6 gap-1 text-[11px]"><RefreshCw className="h-3 w-3" />{t('common.retry')}</Button>}
              </div>
            </div>
          )}
        </div>
      )}

      {(phase === 'streaming' || phase === 'preview') && (
        <div className="flex flex-col">
          <div className="flex items-center justify-between gap-2 border-b border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)] px-3 py-1">
            <span className="truncate text-[11px] text-[var(--nova-text-faint)]">{phase === 'streaming' ? t('editor.inlineEdit.generating') : lastInstruction}</span>
            {hasSelection && (
              <div role="group" aria-label={t('editor.inlineEdit.viewToggle')} className="inline-flex shrink-0 rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface)] p-0.5 text-[10px]">
                {(['diff', 'result'] as const).map((m) => (
                  <button key={m} type="button" aria-pressed={previewMode === m} onClick={() => setPreviewMode(m)} className={cn('rounded px-1.5 py-0.5 transition-colors', previewMode === m ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]')}>
                    {t(m === 'diff' ? 'editor.inlineEdit.viewDiff' : 'editor.inlineEdit.viewResult')}
                  </button>
                ))}
              </div>
            )}
          </div>
          <div ref={previewScrollRef} data-testid="inline-edit-preview" className="max-h-56 overflow-y-auto px-3 py-2.5 text-sm leading-relaxed whitespace-pre-wrap break-words">
            {output ? (
              hasSelection && previewMode === 'diff'
                ? diffParts.map((p, i) => p.kind === 'removed' ? <del key={i} className="nova-inline-edit-del">{p.value}</del> : p.kind === 'added' ? <ins key={i} className="nova-inline-edit-add">{p.value}</ins> : <span key={i}>{p.value}</span>)
                : <span>{output}</span>
            ) : <span className="text-xs text-[var(--nova-text-faint)]">{t('editor.inlineEdit.generating')}</span>}
            {phase === 'streaming' && <span className="ml-0.5 inline-block h-3.5 w-1.5 animate-pulse rounded-xs bg-[var(--nova-text-muted)] align-middle" />}
          </div>
          <div className="flex flex-col gap-2 border-t border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)] px-3 py-2">
            {phase === 'streaming' ? (
              <div className="flex items-center justify-end gap-1.5">
                <Button type="button" size="xs" variant="outline" onClick={handleStop} className="h-7 gap-1 text-xs"><Square className="h-3 w-3" />{t('editor.inlineEdit.stop')}</Button>
              </div>
            ) : (
              <>
                <div className="flex flex-wrap items-center justify-between gap-1.5">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Button type="button" size="xs" disabled={!output.trim()} onClick={() => handleAccept('replace')} className="h-7 gap-1 px-2.5 text-xs"><Check className="h-3.5 w-3.5" />{t(hasSelection ? 'editor.inlineEdit.acceptReplace' : 'editor.inlineEdit.acceptInsert')}</Button>
                    {hasSelection && <Button type="button" size="xs" variant="outline" disabled={!output.trim()} onClick={() => handleAccept('insert_below')} className="h-7 gap-1 px-2 text-xs"><ArrowDownToLine className="h-3.5 w-3.5" />{t('editor.inlineEdit.insertBelow')}</Button>}
                  </div>
                  <div className="flex items-center gap-1">
                    <Button type="button" size="xs" variant="ghost" onClick={() => void runEdit(lastInstruction)} className={ghostActionCls}><RefreshCw className="h-3 w-3" />{t('common.retry')}</Button>
                    {onHandOffToChat && <Button type="button" size="xs" variant="ghost" onClick={() => { handleClose(); onHandOffToChat(lastInstruction) }} className={ghostActionCls}><MessageSquareShare className="h-3 w-3" />{t('editor.inlineEdit.handOffToChat')}</Button>}
                    <Button type="button" size="xs" variant="ghost" onClick={handleClose} className={ghostActionCls}>{t('editor.inlineEdit.discard')}</Button>
                  </div>
                </div>
                <form className="flex items-center gap-1.5" onSubmit={(e) => { e.preventDefault(); if (refinement.trim()) void runEdit(refinement, output) }}>
                  <input ref={refineInputRef} type="text" value={refinement} onChange={(e) => setRefinement(e.target.value)} placeholder={t('editor.inlineEdit.refinePlaceholder')} aria-label={t('editor.inlineEdit.refinePlaceholder')} className="h-7 min-w-0 flex-1 rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2 text-xs text-[var(--nova-text)] placeholder:text-[var(--nova-text-faint)] focus:border-[var(--nova-text-muted)] focus:outline-none" />
                  <Button type="submit" size="xs" variant="outline" disabled={!refinement.trim()} className="h-7 shrink-0 px-2 text-xs">{t('editor.inlineEdit.refine')}</Button>
                </form>
              </>
            )}
          </div>
        </div>
      )}
    </div>
  )
}
