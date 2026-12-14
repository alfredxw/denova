import { BookOpen, Check, Code2, Crosshair, Ellipsis, ImagePlus, PanelLeft, Save, Settings, TriangleAlert, WrapText } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuCheckboxItem, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Sheet, SheetContent, SheetTitle, SheetTrigger } from '@/components/ui/sheet'
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/ui/tooltip'
import { useIsMobile } from '@/hooks/useIsMobile'
import { formatLocaleNumber } from '@/i18n'
import { MISSING_WORKSPACE_REVISION } from '@/lib/api-client/workspace'
import { EditorSettingsPanel, type EditorSettings, type ReadingTypographySettings } from './EditorSettingsPanel'
import type { ExternalContentConflict } from './useEditorDraftPersistence'

export type SaveStatus = 'dirty' | 'auto-saving' | 'auto-saved' | 'manual-saving' | 'manual-saved' | 'error'
export type WritingEditorMode = 'document' | 'source'

export interface EditorToolbarProps {
  fileName: string; displayTitle?: string; chapterPath?: string; chapterWords?: number; currentLine?: number
  saveStatus: SaveStatus | null; onSave: () => void | Promise<void>; editorMode: WritingEditorMode
  onEditorModeChange: (mode: WritingEditorMode) => void; sourceWordWrap: boolean; onSourceWordWrapToggle: () => void
  settingsOpen: boolean; onSettingsOpenChange: (open: boolean) => void; settings: EditorSettings
  onSettingsChange: (settings: EditorSettings) => void; readingTypography?: ReadingTypographySettings
  onOpenOutline?: () => void; onGenerateIllustration?: (chapterPath: string) => void; onRevealChapter?: (chapterPath: string) => void
  generateIllustrationDisabled: boolean
}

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
        <div role="alert" className={`${bannerCls} flex-wrap items-center`}>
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

const iconCls = 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'

export function EditorToolbar(props: EditorToolbarProps) {
  const isMobile = useIsMobile()
  const { t } = useTranslation()
  const {
    fileName, displayTitle, chapterPath, chapterWords, currentLine, saveStatus, onSave, editorMode, onEditorModeChange,
    sourceWordWrap, onSourceWordWrapToggle, settingsOpen, onSettingsOpenChange, settings, onSettingsChange, readingTypography,
    onOpenOutline, onGenerateIllustration, onRevealChapter, generateIllustrationDisabled,
  } = props
  const settingsPanel = <EditorSettingsPanel settings={settings} onChange={onSettingsChange} onClose={() => onSettingsOpenChange(false)} readingTypography={readingTypography} />

  if (isMobile) {
    return (
      <div className="nova-mobile-editor-toolbar flex h-11 shrink-0 items-center justify-between gap-2 border-b px-3">
        <div className="flex min-w-0 items-center gap-2 text-xs text-muted-foreground">
          {chapterWords !== undefined && <span className="truncate">{t('common.words', { count: formatLocaleNumber(chapterWords) })}{editorMode === 'source' && currentLine !== undefined && ` · ${t('editor.currentLine', { line: formatLocaleNumber(currentLine) })}`}</span>}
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
        {chapterWords !== undefined && (
          <span className="flex shrink-0 items-center gap-1.5 whitespace-nowrap text-[11px] font-normal text-[var(--nova-text-faint)]">
            <span>{t('common.words', { count: formatLocaleNumber(chapterWords) })}</span>
            {currentLine !== undefined && (<><span aria-hidden>·</span><span>{t('editor.currentLine', { line: formatLocaleNumber(currentLine) })}</span></>)}
          </span>
        )}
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
