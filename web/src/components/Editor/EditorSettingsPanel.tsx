import { memo, useCallback, useEffect, useId, useMemo, useRef, useState, type PointerEvent } from 'react'
import type { Editor } from '@tiptap/react'
import { BookMarked, BookOpen, Check, Code2, Crosshair, Ellipsis, ImagePlus, PanelLeft, Quote, Save, Settings, TriangleAlert, Type, WrapText } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { AutosaveStatusIndicator, type AutosaveStatus } from '@/components/forms/autosave-status'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuCheckboxItem, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Field, FieldContent, FieldDescription, FieldLabel, FieldTitle } from '@/components/ui/field'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Sheet, SheetContent, SheetTitle, SheetTrigger } from '@/components/ui/sheet'
import { Switch } from '@/components/ui/switch'
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/ui/tooltip'
import { DEFAULT_LORE_LENS_PREFERENCES, EDITOR_SETTINGS_STORAGE_KEY } from '@/features/lore/lore-lens-preferences'
import { FontPicker } from '@/features/settings/FontPicker'
import { TextSizeControl } from '@/features/settings/TextSizeControl'
import { DEFAULT_READING_FONT_SIZE, READING_FONT_SIZE_STEPS } from '@/features/settings/font-size-steps'
import { useIsMobile } from '@/hooks/useIsMobile'
import { formatLocaleNumber } from '@/i18n'
import { MISSING_WORKSPACE_REVISION } from '@/lib/api-client/workspace'
import { getLineNumber } from './editorDocument'
import type { ExternalContentConflict } from './useEditorDraftPersistence'

export type EditorTheme = 'ide' | 'paper' | 'sepia'
export type SaveStatus = 'dirty' | 'auto-saving' | 'auto-saved' | 'manual-saving' | 'manual-saved' | 'error'
export type WritingEditorMode = 'document' | 'source'

export interface EditorSettings { lineHeight: number; firstLineIndent: boolean; theme: EditorTheme; dialogueHighlightColor: string; loreLensEnabled: boolean; loreLensMatchKeywords: boolean }
export interface ReadingTypographySettings {
  fontFamily: string; fontSize: number; loading: boolean; status: AutosaveStatus; error?: string | null
  onFontFamilyChange: (value: string) => void; onFontSizeChange: (value: number) => void; onRetry: () => void | Promise<unknown>
}
export interface EditorToolbarProps {
  fileName: string; displayTitle?: string; chapterPath?: string; chapterWords?: number; currentLine?: number
  statsEditor?: Editor | null; contentSyncNonce?: number; initialChapterWords?: number
  saveStatus: SaveStatus | null; onSave: () => void | Promise<void>; editorMode: WritingEditorMode
  onEditorModeChange: (mode: WritingEditorMode) => void; sourceWordWrap: boolean; onSourceWordWrapToggle: () => void
  settingsOpen: boolean; onSettingsOpenChange: (open: boolean) => void; settings: EditorSettings
  onSettingsChange: (settings: EditorSettings) => void; readingTypography?: ReadingTypographySettings
  onOpenOutline?: () => void; onGenerateIllustration?: (chapterPath: string) => void; onRevealChapter?: (chapterPath: string) => void
  generateIllustrationDisabled: boolean
}

export const THEME_STYLES: Record<EditorTheme, { labelKey: string; background: string; color: string; accent: string; dialogueHighlight: string }> = {
  ide: { labelKey: 'editor.theme.ide', background: 'var(--nova-editor-ide-bg)', color: 'var(--nova-editor-ide-color)', accent: 'var(--nova-editor-ide-accent)', dialogueHighlight: 'var(--nova-dialogue-highlight)' },
  paper: { labelKey: 'editor.theme.paper', background: '#f5efe4', color: '#252525', accent: '#dfd3c2', dialogueHighlight: '#8a3f13' },
  sepia: { labelKey: 'editor.theme.sepia', background: '#efe3cc', color: '#2f271f', accent: '#d8c6a6', dialogueHighlight: '#75451f' },
}

const COLOR_HEX_RE = /^#[0-9a-fA-F]{6}$/
const DEFAULT_SETTINGS: EditorSettings = { lineHeight: 1.9, firstLineIndent: true, theme: 'ide', dialogueHighlightColor: '', ...DEFAULT_LORE_LENS_PREFERENCES }
const cardCls = 'nova-editor-control rounded-lg border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-2.5'
const iconCls = 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'
const normalizeColor = (v: unknown): string | null => (typeof v === 'string' && (v === '' || COLOR_HEX_RE.test(v)) ? v : null)

const SAVE_META: Record<SaveStatus, { label: string; aria: string; cls: string; dot?: string; subtle?: boolean }> = {
  dirty: { label: 'editor.status.dirty', aria: 'editor.status.dirtyAria', cls: 'text-[var(--nova-text-faint)]', dot: 'bg-[var(--nova-text-faint)] opacity-60', subtle: true },
  'auto-saving': { label: 'editor.status.autoSaving', aria: 'editor.status.autoSavingAria', cls: 'text-[var(--nova-text-faint)]', dot: 'animate-pulse bg-[var(--nova-text-muted)] opacity-70', subtle: true },
  'auto-saved': { label: 'editor.status.autoSaved', aria: 'editor.status.autoSavedAria', cls: 'text-[var(--nova-text-faint)]', subtle: true },
  'manual-saving': { label: 'editor.status.manualSaving', aria: 'editor.status.manualSavingAria', cls: 'text-[var(--nova-text-muted)]' },
  'manual-saved': { label: 'editor.status.manualSaved', aria: 'editor.status.manualSavedAria', cls: 'text-[var(--nova-accent-green)]' },
  error: { label: 'editor.status.error', aria: 'editor.status.errorAria', cls: 'text-[var(--nova-danger)]' },
}

export function EditorSaveStatus({ status, onRetry }: { status: SaveStatus | null; onRetry?: () => void }) {
  const { t } = useTranslation()
  if (!status) return null
  const m = SAVE_META[status]
  if (status === 'error' && onRetry) {
    return <button type="button" onClick={onRetry} aria-live="polite" aria-label={t(m.aria)} className={`inline-flex h-5 min-w-5 cursor-pointer items-center justify-end gap-1 text-[11px] transition-colors hover:underline ${m.cls}`}><span>{t(m.label)}</span></button>
  }
  return (
    <span aria-live="polite" aria-label={t(m.aria)} className={`inline-flex h-5 min-w-5 items-center justify-end gap-1 text-[11px] transition-colors ${m.cls}`}>
      {status === 'auto-saved' ? <Check className="h-3 w-3 opacity-45" /> : m.dot ? <span className={`h-1.5 w-1.5 rounded-full ${m.dot}`} /> : null}
      <span className={m.subtle ? 'sr-only' : ''}>{t(m.label)}</span>
    </span>
  )
}

/** Shared data-safety notices for Writing document surfaces. */
export function EditorPersistenceNotices({ workspace, fileName, revision, externalConflict, externalConflictSaving, onKeepLocal, onLoadExternal }: {
  workspace: string; fileName: string; revision: string; externalConflict: ExternalContentConflict | null; externalConflictSaving: boolean; onKeepLocal: () => void | Promise<void>; onLoadExternal: () => void
}) {
  const { t } = useTranslation()
  const conflict = externalConflict?.workspace === workspace && externalConflict.fileName === fileName ? externalConflict : null
  const bannerCls = 'flex shrink-0 gap-2 border-b border-[var(--nova-warning)]/30 bg-[var(--nova-warning-bg)] px-3 py-2 text-[11px] text-[var(--nova-text-muted)]'
  return (
    <>
      {revision === MISSING_WORKSPACE_REVISION && (
        <div role="alert" className={`${bannerCls} items-start`}>
          <TriangleAlert className="mt-0.5 h-4 w-4 shrink-0 text-[var(--nova-warning)]" />
          <div className="min-w-0"><div className="font-medium text-[var(--nova-text)]">{t('editor.orphaned.title')}</div><div className="mt-0.5 text-[var(--nova-text-faint)]">{t('editor.orphaned.description')}</div></div>
        </div>
      )}
      {conflict && (
        <div role="alert" tabIndex={-1} data-editor-conflict-banner="true" className={`${bannerCls} flex-wrap items-center focus:outline-none focus-visible:ring-2 focus-visible:ring-[var(--nova-warning)]`}>
          <TriangleAlert className="h-4 w-4 shrink-0 text-[var(--nova-warning)]" />
          <div className="min-w-[180px] flex-1">
            <div className="font-medium text-[var(--nova-text)]">{t('editor.externalConflict.title')}</div>
            <div className="mt-0.5 text-[var(--nova-text-faint)]">{t('editor.externalConflict.description')}</div>
            {conflict.recoveryID && <div className="mt-0.5 font-mono text-[10px] text-[var(--nova-text-faint)]">{t('common.autosave.conflictPreservedDetail', { id: conflict.recoveryID })}</div>}
          </div>
          <Button type="button" size="xs" variant="outline" disabled={externalConflictSaving} onClick={() => void onKeepLocal()}>{t('editor.externalConflict.keepLocal')}</Button>
          <Button type="button" size="xs" disabled={externalConflictSaving} onClick={onLoadExternal}>{t('editor.externalConflict.loadExternal')}</Button>
        </div>
      )}
    </>
  )
}

const EditorLiveStats = memo(function EditorLiveStats({
  editor, contentSyncNonce, initialWords, fallbackWords, fallbackLine, editorMode, isMobile,
}: {
  editor?: Editor | null; contentSyncNonce?: number; initialWords?: number; fallbackWords?: number; fallbackLine?: number; editorMode: WritingEditorMode; isMobile: boolean
}) {
  const { t } = useTranslation()
  const [stats, setStats] = useState(() => ({
    words: editor && !editor.isDestroyed ? editor.storage.characterCount.characters() : (initialWords ?? fallbackWords),
    line: editor && !editor.isDestroyed ? getLineNumber(editor.state.doc, editor.state.selection.head) : (fallbackLine ?? 1),
    focused: Boolean(editor && !editor.isDestroyed && editor.isFocused),
  }))

  useEffect(() => {
    if (!editor || editor.isDestroyed) {
      setStats({ words: initialWords ?? fallbackWords, line: fallbackLine ?? 1, focused: false })
      return
    }
    let wordTimer: number | null = null
    let lastWordSyncAt = 0
    let lineFrame: number | null = null
    const readNow = (withWords: boolean) => {
      if (editor.isDestroyed) return
      const nextLine = getLineNumber(editor.state.doc, editor.state.selection.head)
      const nextFocused = editor.isFocused
      const nextWords = withWords ? editor.storage.characterCount.characters() : undefined
      if (withWords) lastWordSyncAt = Date.now()
      setStats((cur) => {
        const words = nextWords ?? cur.words
        if (cur.words === words && cur.line === nextLine && cur.focused === nextFocused) return cur
        return { words, line: nextLine, focused: nextFocused }
      })
    }
    const scheduleWords = () => {
      const elapsed = Date.now() - lastWordSyncAt
      if (elapsed >= 80 && wordTimer === null) { readNow(true); return }
      if (wordTimer !== null) return
      wordTimer = window.setTimeout(() => { wordTimer = null; readNow(true) }, Math.max(16, 80 - elapsed))
    }
    const scheduleLine = () => {
      if (lineFrame !== null) return
      lineFrame = window.requestAnimationFrame(() => { lineFrame = null; readNow(false) })
    }
    const onDoc = () => { scheduleWords(); scheduleLine() }
    const onFocus = () => readNow(false)
    const onBlur = () => setStats((cur) => (cur.focused ? { ...cur, focused: false } : cur))
    readNow(true)
    editor.on('update', onDoc)
    editor.on('selectionUpdate', scheduleLine)
    editor.on('focus', onFocus)
    editor.on('blur', onBlur)
    return () => {
      if (wordTimer !== null) window.clearTimeout(wordTimer)
      if (lineFrame !== null) window.cancelAnimationFrame(lineFrame)
      editor.off('update', onDoc)
      editor.off('selectionUpdate', scheduleLine)
      editor.off('focus', onFocus)
      editor.off('blur', onBlur)
    }
  }, [contentSyncNonce, editor, fallbackLine, fallbackWords, initialWords])

  const words = editor ? stats.words : fallbackWords
  const line = editor ? (stats.focused ? stats.line : undefined) : fallbackLine
  if (words === undefined) return null
  if (isMobile) {
    return (
      <span className="truncate">
        {t('common.words', { count: formatLocaleNumber(words) })}
        {editorMode === 'source' && line !== undefined && ` · ${t('editor.currentLine', { line: formatLocaleNumber(line) })}`}
      </span>
    )
  }
  return (
    <span className="flex shrink-0 items-center gap-1.5 whitespace-nowrap text-[11px] font-normal text-[var(--nova-text-faint)]">
      <span>{t('common.words', { count: formatLocaleNumber(words) })}</span>
      {line !== undefined && (<><span aria-hidden>·</span><span>{t('editor.currentLine', { line: formatLocaleNumber(line) })}</span></>)}
    </span>
  )
})

export function EditorToolbar(props: EditorToolbarProps) {
  const isMobile = useIsMobile()
  const { t } = useTranslation()
  const {
    fileName, displayTitle, chapterPath, chapterWords, currentLine, statsEditor, contentSyncNonce, initialChapterWords, saveStatus, onSave, editorMode, onEditorModeChange,
    sourceWordWrap, onSourceWordWrapToggle, settingsOpen, onSettingsOpenChange, settings, onSettingsChange, readingTypography,
    onOpenOutline, onGenerateIllustration, onRevealChapter, generateIllustrationDisabled,
  } = props
  const settingsPanel = <EditorSettingsPanel settings={settings} onChange={onSettingsChange} onClose={() => onSettingsOpenChange(false)} readingTypography={readingTypography} />
  const showLiveStats = statsEditor !== undefined || chapterWords !== undefined

  if (isMobile) {
    return (
      <div className="nova-mobile-editor-toolbar flex h-11 shrink-0 items-center justify-between gap-2 border-b px-3">
        <div className="flex min-w-0 items-center gap-2 text-xs text-muted-foreground">
          {showLiveStats && <EditorLiveStats editor={statsEditor} contentSyncNonce={contentSyncNonce} initialWords={initialChapterWords} fallbackWords={chapterWords} fallbackLine={currentLine} editorMode={editorMode} isMobile />}
          <EditorSaveStatus status={saveStatus} onRetry={() => void onSave()} />
        </div>
        <div className="flex shrink-0 items-center">
          {editorMode === 'document' && (
            <Sheet open={settingsOpen} onOpenChange={onSettingsOpenChange}>
              <SheetTrigger asChild><Button variant="ghost" size="icon" aria-label={t('editor.settings')}><Settings /></Button></SheetTrigger>
              <SheetContent side="right" showCloseButton={false} className="nova-mobile-sheet gap-0 p-0">
                <SheetTitle className="sr-only">{t('editor.settings')}</SheetTitle>
                <div className="min-h-0 overflow-y-auto">{settingsPanel}</div>
              </SheetContent>
            </Sheet>
          )}
          <DropdownMenu>
            <DropdownMenuTrigger asChild><Button variant="ghost" size="sm" aria-label={t('editor.tools')}><Ellipsis />{t('editor.tools')}</Button></DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-64">
              <DropdownMenuGroup>
                <DropdownMenuCheckboxItem checked={editorMode === 'source'} onCheckedChange={(c) => onEditorModeChange(c ? 'source' : 'document')}><Code2 />{t('editor.mode.source')}</DropdownMenuCheckboxItem>
                {editorMode === 'source' && <DropdownMenuCheckboxItem checked={sourceWordWrap} onCheckedChange={onSourceWordWrapToggle}><WrapText />{t('files.editor.enableWordWrap')}</DropdownMenuCheckboxItem>}
              </DropdownMenuGroup>
              <DropdownMenuSeparator />
              <DropdownMenuGroup>
                {onOpenOutline && <DropdownMenuItem onSelect={onOpenOutline}><PanelLeft />{t('planning.outlineNavigation')}</DropdownMenuItem>}
                {chapterPath && onRevealChapter && <DropdownMenuItem onSelect={() => onRevealChapter(chapterPath)}><Crosshair />{t('editor.revealChapterInOutlineTooltip')}</DropdownMenuItem>}
                {onGenerateIllustration && <DropdownMenuItem disabled={generateIllustrationDisabled || !chapterPath} onSelect={() => { if (chapterPath) onGenerateIllustration(chapterPath) }}><ImagePlus />{t('editor.generateIllustration')}</DropdownMenuItem>}
                <DropdownMenuItem onSelect={() => void onSave()}><Save />{t('editor.save')}</DropdownMenuItem>
              </DropdownMenuGroup>
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
      </div>
    )
  }

  return (
    <div className="nova-editor-toolbar flex h-9 shrink-0 items-center justify-between gap-3 overflow-hidden border-b px-3">
      <div className="flex min-w-0 flex-1 items-center gap-2 text-xs text-[var(--nova-text-muted)]">
        {onOpenOutline && <TooltipIconButton label={t('planning.outlineNavigation')} onClick={onOpenOutline} size="icon-xs" showTooltip={false} tooltipSide="bottom" className={iconCls}><PanelLeft className="h-3.5 w-3.5" /></TooltipIconButton>}
        <BookOpen className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" />
        <span className="min-w-0 truncate font-medium text-[var(--nova-text)]">{displayTitle || fileName}</span>
        {showLiveStats && <EditorLiveStats editor={statsEditor} contentSyncNonce={contentSyncNonce} initialWords={initialChapterWords} fallbackWords={chapterWords} fallbackLine={currentLine} editorMode={editorMode} isMobile={false} />}
      </div>
      <TooltipProvider>
        <div className="flex shrink-0 items-center gap-1">
          <EditorSaveStatus status={saveStatus} onRetry={() => void onSave()} />
          <TooltipIconButton label={t(editorMode === 'source' ? 'editor.mode.showDocument' : 'editor.mode.showSource')} aria-label={t('editor.mode.source')} aria-pressed={editorMode === 'source'} onClick={() => onEditorModeChange(editorMode === 'source' ? 'document' : 'source')} size="icon-xs" tooltipSide="bottom" useTooltipProvider={false} className={editorMode === 'source' ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : iconCls}><Code2 className="h-3.5 w-3.5" /></TooltipIconButton>
          {editorMode === 'source' && <TooltipIconButton label={t(sourceWordWrap ? 'files.editor.disableWordWrap' : 'files.editor.enableWordWrap')} size="icon-xs" tooltipSide="bottom" useTooltipProvider={false} className={sourceWordWrap ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)]'} aria-pressed={sourceWordWrap} onClick={onSourceWordWrapToggle}><WrapText className="h-3.5 w-3.5" /></TooltipIconButton>}
          {onGenerateIllustration && <TooltipIconButton label={t(generateIllustrationDisabled ? 'editor.generateIllustrationDisabled' : 'editor.generateIllustration')} size="icon-xs" tooltipSide="bottom" useTooltipProvider={false} className={`${iconCls} disabled:cursor-not-allowed disabled:opacity-45`} disabled={generateIllustrationDisabled || !chapterPath} onClick={() => { if (chapterPath) onGenerateIllustration(chapterPath) }}><ImagePlus className="h-3.5 w-3.5" /></TooltipIconButton>}
          {chapterPath && onRevealChapter && <TooltipIconButton label={t('editor.revealChapterInOutlineTooltip')} onClick={() => onRevealChapter(chapterPath)} size="icon-xs" tooltipSide="bottom" useTooltipProvider={false} className={iconCls}><Crosshair className="h-3.5 w-3.5" /></TooltipIconButton>}
          <TooltipIconButton label={t('editor.save')} onClick={onSave} size="icon-xs" tooltipSide="bottom" useTooltipProvider={false} className={iconCls}><Save className="w-3.5 h-3.5" /></TooltipIconButton>
          {editorMode === 'document' && (
            <Popover open={settingsOpen} onOpenChange={onSettingsOpenChange}>
              <Tooltip>
                <TooltipTrigger asChild><PopoverTrigger asChild><Button type="button" size="icon-xs" variant="ghost" className={iconCls} aria-label={t('editor.settings')}><Settings className="h-3.5 w-3.5" /></Button></PopoverTrigger></TooltipTrigger>
                <TooltipContent side="bottom" sideOffset={6}>{t('editor.settings')}</TooltipContent>
              </Tooltip>
              <PopoverContent align="end" side="bottom" className="nova-editor-settings-panel w-[320px] max-w-[calc(100vw-16px)] overflow-hidden rounded-lg border border-[var(--nova-border)] p-0 text-[var(--nova-text)]">{settingsPanel}</PopoverContent>
            </Popover>
          )}
        </div>
      </TooltipProvider>
    </div>
  )
}

export function EditorSettingsPanel({ settings, onChange, onClose, readingTypography }: {
  settings: EditorSettings; onChange: (s: EditorSettings) => void; onClose: () => void; readingTypography?: ReadingTypographySettings
}) {
  const { t } = useTranslation()
  const indentDescId = useId()
  const patch = (partial: Partial<EditorSettings>) => onChange({ ...settings, ...partial })

  return (
    <div>
      <div className="flex items-center justify-between gap-3 border-b border-[var(--nova-border-soft)] px-3 py-2">
        <div className="text-xs font-medium text-[var(--nova-text)]">{t('editor.settings')}</div>
        <button type="button" className="rounded px-2 py-1 text-xs text-[var(--nova-text-faint)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]" onClick={onClose}>{t('common.close')}</button>
      </div>
      <div className="space-y-2 p-2.5">
        {readingTypography && (
          <>
            <div className={cardCls}>
              <div className="mb-1.5 flex items-center justify-between gap-3">
                <div className="flex min-w-0 items-center gap-2 text-xs font-medium text-[var(--nova-text-muted)]"><Type className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />{t('settings.appearance.readingFont')}</div>
                <AutosaveStatusIndicator status={readingTypography.status} error={readingTypography.error} onRetry={readingTypography.onRetry} className="shrink-0" />
              </div>
              <FontPicker value={readingTypography.fontFamily} disabled={readingTypography.loading} onValueChange={readingTypography.onFontFamilyChange} className="h-8 bg-[var(--nova-surface)]" />
            </div>
            <div className={cardCls}>
              <div className="mb-2 text-xs font-medium text-[var(--nova-text-muted)]">{t('settings.appearance.readingFontSize')}</div>
              <TextSizeControl value={readingTypography.fontSize} steps={READING_FONT_SIZE_STEPS} defaultValue={DEFAULT_READING_FONT_SIZE} ariaLabel={t('settings.appearance.readingFontSize')} disabled={readingTypography.loading} onValueChange={readingTypography.onFontSizeChange} />
            </div>
          </>
        )}
        <label className={`${cardCls} block`}>
          <span className="mb-1 flex items-center justify-between gap-2 text-[11px]">
            <span className="font-medium text-[var(--nova-text-muted)]">{t('editor.lineHeight')}</span>
            <span className="font-mono text-[11px] text-[var(--nova-text)]">{settings.lineHeight.toFixed(1)}</span>
          </span>
          <input type="range" min="1.4" max="2.6" step="0.1" value={settings.lineHeight} aria-label={t('editor.lineHeight')} onChange={(e) => patch({ lineHeight: Number(e.target.value) })} className="nova-editor-range w-full" />
        </label>
        <FieldLabel className="nova-editor-control cursor-pointer rounded-lg border border-[var(--nova-border)] bg-[var(--nova-surface-2)]">
          <Field orientation="horizontal">
            <FieldContent className="min-w-0">
              <FieldTitle className="text-xs text-[var(--nova-text-muted)]">{t('editor.firstLineIndent')}</FieldTitle>
              <FieldDescription id={indentDescId} className="text-[11px] text-[var(--nova-text-faint)]">{t('editor.firstLineIndentDescription')}</FieldDescription>
            </FieldContent>
            <Switch checked={settings.firstLineIndent} onCheckedChange={(firstLineIndent) => patch({ firstLineIndent })} aria-label={t('editor.firstLineIndent')} aria-describedby={indentDescId} />
          </Field>
        </FieldLabel>
        <div className={`${cardCls} space-y-2`}>
          <div className="flex items-center justify-between gap-3">
            <span className="flex min-w-0 items-center gap-2 text-xs font-medium text-[var(--nova-text-muted)]"><BookMarked className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" /><span className="truncate">{t('editor.loreLens')}</span></span>
            <Switch checked={settings.loreLensEnabled} onCheckedChange={(loreLensEnabled) => patch({ loreLensEnabled })} aria-label={t('editor.loreLens')} />
          </div>
          {settings.loreLensEnabled && (
            <div className="flex items-center justify-between gap-3 border-t border-[var(--nova-border-soft)] pt-2">
              <span className="min-w-0 truncate text-[11px] text-[var(--nova-text-muted)]">{t('editor.loreLensMatchKeywords')}</span>
              <Switch checked={settings.loreLensMatchKeywords} onCheckedChange={(loreLensMatchKeywords) => patch({ loreLensMatchKeywords })} aria-label={t('editor.loreLensMatchKeywords')} />
            </div>
          )}
        </div>
        <div className={`${cardCls} block`}>
          <div className="mb-1.5 flex items-center gap-2 text-xs font-medium text-[var(--nova-text-muted)]"><Quote className="h-3.5 w-3.5 text-[var(--nova-text-faint)]" />{t('editor.dialogueHighlightColor')}</div>
          <DialogueHighlightColorPicker value={settings.dialogueHighlightColor} defaultColor={THEME_STYLES[settings.theme].dialogueHighlight} onChange={(dialogueHighlightColor) => patch({ dialogueHighlightColor })} onReset={() => patch({ dialogueHighlightColor: '' })} />
        </div>
        <div>
          <div className="mb-1.5 px-0.5 text-xs font-medium text-[var(--nova-text-muted)]">{t('editor.backgroundTheme')}</div>
          <div className="grid grid-cols-3 gap-1.5">
            {(Object.keys(THEME_STYLES) as EditorTheme[]).map((theme) => (
              <button key={theme} type="button" aria-pressed={settings.theme === theme} onClick={() => patch({ theme })}
                className={`nova-editor-theme-option relative flex min-w-0 items-center gap-1.5 rounded-lg border border-[var(--nova-border)] p-1.5 text-left text-xs ${settings.theme === theme ? 'is-active bg-[var(--nova-active)] text-[var(--nova-text)]' : 'bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'}`}>
                <span className="flex min-w-0 items-center gap-2">
                  <span className="flex h-7 w-8 shrink-0 items-center justify-center rounded border border-black/15 text-[9px]" style={{ background: THEME_STYLES[theme].background, color: THEME_STYLES[theme].color }}>Aa</span>
                  <span className="truncate font-medium">{t(THEME_STYLES[theme].labelKey)}</span>
                </span>
                {settings.theme === theme && <Check className="absolute right-1 top-1 h-3 w-3 text-[var(--nova-accent-green)]" />}
              </button>
            ))}
          </div>
        </div>
      </div>
    </div>
  )
}

export function loadEditorSettings(): EditorSettings {
  try {
    const p = JSON.parse(localStorage.getItem(EDITOR_SETTINGS_STORAGE_KEY) || 'null') as Partial<EditorSettings> | null
    if (!p) return DEFAULT_SETTINGS
    return {
      lineHeight: p.lineHeight ?? DEFAULT_SETTINGS.lineHeight,
      firstLineIndent: p.firstLineIndent ?? DEFAULT_SETTINGS.firstLineIndent,
      theme: p.theme && p.theme in THEME_STYLES ? p.theme : DEFAULT_SETTINGS.theme,
      dialogueHighlightColor: normalizeColor(p.dialogueHighlightColor) ?? '',
      loreLensEnabled: typeof p.loreLensEnabled === 'boolean' ? p.loreLensEnabled : DEFAULT_SETTINGS.loreLensEnabled,
      loreLensMatchKeywords: typeof p.loreLensMatchKeywords === 'boolean' ? p.loreLensMatchKeywords : DEFAULT_SETTINGS.loreLensMatchKeywords,
    }
  } catch { return DEFAULT_SETTINGS }
}

function DialogueHighlightColorPicker({ value, defaultColor, onChange, onReset }: { value: string; defaultColor: string; onChange: (v: string) => void; onReset: () => void }) {
  const { t } = useTranslation()
  const color = normalizeColor(value) || normalizeColor(defaultColor) || '#ffd166'
  const hsv = useMemo(() => hexToHsv(color), [color])
  const fieldRef = useRef<HTMLButtonElement>(null), hueRef = useRef<HTMLButtonElement>(null)
  const clamp = (n: number) => Math.min(1, Math.max(0, n))
  const updateField = useCallback((x: number, y: number) => { const r = fieldRef.current?.getBoundingClientRect(); if (r) onChange(hsvToHex({ h: hsv.h, s: clamp((x - r.left) / r.width), v: clamp(1 - (y - r.top) / r.height) })) }, [hsv.h, onChange])
  const updateHue = useCallback((x: number) => { const r = hueRef.current?.getBoundingClientRect(); if (r) onChange(hsvToHex({ ...hsv, h: clamp((x - r.left) / r.width) * 360 })) }, [hsv, onChange])
  const drag = (fn: (e: PointerEvent<HTMLButtonElement>) => void) => (e: PointerEvent<HTMLButtonElement>) => { e.currentTarget.setPointerCapture(e.pointerId); fn(e) }

  return (
    <div className="space-y-2">
      <button ref={fieldRef} type="button" aria-label={t('editor.dialogueHighlightField')} className="relative h-16 w-full overflow-hidden rounded-md border border-[var(--nova-border)]"
        onPointerDown={drag((e) => updateField(e.clientX, e.clientY))} onPointerMove={(e) => { if (e.buttons === 1) updateField(e.clientX, e.clientY) }}
        style={{ background: `linear-gradient(to top, #000, transparent), linear-gradient(to right, #fff, ${hsvToHex({ h: hsv.h, s: 1, v: 1 })})` }}>
        <span className="absolute h-3 w-3 -translate-x-1/2 -translate-y-1/2 rounded-full border-2 border-white shadow-[0_0_0_1px_rgba(0,0,0,0.55)]" style={{ left: `${hsv.s * 100}%`, top: `${(1 - hsv.v) * 100}%` }} />
      </button>
      <button ref={hueRef} type="button" aria-label={t('editor.dialogueHighlightHue')} className="relative h-4 w-full rounded-md border border-[var(--nova-border)]"
        onPointerDown={drag((e) => updateHue(e.clientX))} onPointerMove={(e) => { if (e.buttons === 1) updateHue(e.clientX) }}
        style={{ background: 'linear-gradient(to right, #ef4444, #eab308, #22c55e, #06b6d4, #6366f1, #d946ef, #ef4444)' }}>
        <span className="absolute top-1/2 h-6 w-2 -translate-x-1/2 -translate-y-1/2 rounded-full border border-white bg-[var(--nova-surface)] shadow-[0_0_0_1px_rgba(0,0,0,0.45)]" style={{ left: `${(hsv.h / 360) * 100}%` }} />
      </button>
      <div className="flex items-center gap-2">
        <span className="h-7 w-7 shrink-0 rounded-md border border-[var(--nova-border)]" style={{ background: color }} />
        <input value={color} aria-label={t('editor.dialogueHighlightHex')} onChange={(e) => { const next = e.target.value.startsWith('#') ? e.target.value : `#${e.target.value}`; if (COLOR_HEX_RE.test(next)) onChange(next) }} className="min-w-0 flex-1 rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2 py-1 font-mono text-[11px] text-[var(--nova-text)] outline-none focus:border-[var(--nova-field-focus-border)]" />
        <button type="button" className="shrink-0 rounded px-2 py-1 text-[11px] text-[var(--nova-text-faint)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]" onClick={onReset}>{t('editor.dialogueHighlightReset')}</button>
      </div>
    </div>
  )
}

function hexToHsv(hex: string) {
  const n = normalizeColor(hex) || '#ffd166', r = parseInt(n.slice(1, 3), 16) / 255, g = parseInt(n.slice(3, 5), 16) / 255, b = parseInt(n.slice(5, 7), 16) / 255
  const max = Math.max(r, g, b), d = max - Math.min(r, g, b)
  const h = d === 0 ? 0 : max === r ? 60 * (((g - b) / d) % 6) : max === g ? 60 * ((b - r) / d + 2) : 60 * ((r - g) / d + 4)
  return { h: h < 0 ? h + 360 : h, s: max === 0 ? 0 : d / max, v: max }
}

function hsvToHex({ h, s, v }: { h: number; s: number; v: number }) {
  const c = v * s, x = c * (1 - Math.abs(((h / 60) % 2) - 1)), m = v - c
  const rgb = h < 60 ? [c, x, 0] : h < 120 ? [x, c, 0] : h < 180 ? [0, c, x] : h < 240 ? [0, x, c] : h < 300 ? [x, 0, c] : [c, 0, x]
  return `#${rgb.map((ch) => Math.round((ch + m) * 255).toString(16).padStart(2, '0')).join('')}`
}
