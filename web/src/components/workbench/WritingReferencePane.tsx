import { memo, useMemo, useState, type ReactNode } from 'react'
import { ArrowLeftRight, AtSign, BookMarked, ChevronDown, ChevronLeft, ChevronRight, Columns2, FileText, RefreshCw, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { LoadingState } from '@/components/common/LoadingState'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from '@/components/ui/command'
import { Empty, EmptyContent, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { TooltipProvider } from '@/components/ui/tooltip'
import { ProjectMarkdownPreview } from '@/features/files/ProjectMarkdownPreview'
import { ProjectBinaryPreview } from '@/features/files/ProjectSourceEditor'
import { LoreMarkdownEditor } from '@/features/lore/LoreMarkdownEditor'
import { LoreReferences } from '@/features/lore/LoreReferences'
import { MaterialImage } from '@/features/lore/MaterialImage'
import { loreNameKey } from '@/features/lore/lore-reference'
import { loreTypeLabel } from '@/features/lore/options'
import { useOptionalLoreCategories } from '@/features/lore/lore-lens-preferences'
import { loreImageURL, type LoreItem, type WorkspaceSummary } from '@/lib/api'
import type { ProjectFileDocument } from '@/lib/api-client/project-files'
import { workspaceFileKind } from '@/lib/workspace-file-kind'
import { ImageFilePreview } from './ImageFilePreview'
import { canGoBackInReference, canGoForwardInReference, currentReferenceTarget, sameReferenceTarget, type ReferenceFileLoadStatus, type WritingReferencePaneState, type WritingReferenceTarget } from './reference-pane-state'
import type { Tab } from './TabController'

export type { ReferenceFileLoadStatus }
export interface WritingReferencePaneProps {
  projectId: string; state: WritingReferencePaneState; selectedFile: string | null; tabs: readonly Tab[]
  summary: WorkspaceSummary | null; loreItems: readonly LoreItem[]; fileDocument: ProjectFileDocument | null
  fileLoadStatus: ReferenceFileLoadStatus; onOpenTarget: (target: WritingReferenceTarget) => void
  onNavigateHistory: (direction: -1 | 1) => void; onSwapWithPrimary: (target: WritingReferenceTarget) => void | Promise<void>
  onClose: () => void; onRetryFileLoad: (path: string) => void; onReferenceFile?: (path: string) => void
  onReferenceLoreItem?: (itemId: string) => void; hideCloseButton?: boolean
}

type QuickEntry = { key: string; label: string; subtitle: string; target: WritingReferenceTarget }
const BTN_CLS = 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] disabled:opacity-35'

function targetLabel(target: WritingReferenceTarget | null, summary: WorkspaceSummary | null, loreItems: readonly LoreItem[], t: (key: string) => string): string {
  if (!target) return t('workbench.referencePane.selectTarget')
  if (target.kind === 'lore-item') return loreItems.find((c) => c.id === target.itemId)?.name || target.itemId
  if (summary?.outline?.path === target.path) return summary.outline.title || t('command.doc.outline')
  if (summary?.ideas?.path === target.path) return summary.ideas.title || t('command.doc.ideas')
  const plan = summary?.chapter_plans?.find((c) => c.path === target.path)
  if (plan) return plan.title || target.path.split('/').pop() || target.path
  const chapter = summary?.chapters?.find((c) => c.path === target.path)
  return chapter ? chapter.display_title || chapter.file_name : target.path.split('/').pop() || target.path
}

/** Read-only side-by-side reference pane for outlines, chapters, assets, and Lore entries. */
export const WritingReferencePane = memo(function WritingReferencePane({
  projectId, state, selectedFile, tabs, summary, loreItems, fileDocument, fileLoadStatus,
  onOpenTarget, onNavigateHistory, onSwapWithPrimary, onClose, onRetryFileLoad, onReferenceFile, onReferenceLoreItem, hideCloseButton = false,
}: WritingReferencePaneProps) {
  const { t } = useTranslation()
  const [pickerOpen, setPickerOpen] = useState(false)
  const categories = useOptionalLoreCategories(projectId)
  const target = currentReferenceTarget(state)
  const activeLoreItem = useMemo(() => (target?.kind === 'lore-item' ? loreItems.find((i) => i.id === target.itemId) ?? null : null), [loreItems, target])

  const fileGroups = useMemo(() => {
    const seen = new Set<string>()
    const add = (list: QuickEntry[], prefix: string, path: string, label: string, subtitle = path) => { if (!seen.has(path)) { seen.add(path); list.push({ key: `${prefix}:${path}`, label, subtitle, target: { kind: 'file', path } }) } }
    const planning: QuickEntry[] = [], openFiles: QuickEntry[] = [], chapters: QuickEntry[] = []
    if (summary?.outline) add(planning, 'plan', summary.outline.path, summary.outline.title || t('command.doc.outline'))
    if (summary?.ideas) add(planning, 'plan', summary.ideas.path, summary.ideas.title || t('command.doc.ideas'))
    for (const p of summary?.chapter_plans ?? []) add(planning, 'plan', p.path, p.title || p.path.split('/').pop() || p.path)
    for (const tab of tabs) if (tab.kind === 'file') add(openFiles, 'tab', tab.path, targetLabel({ kind: 'file', path: tab.path }, summary, loreItems, t))
    for (const ch of summary?.chapters ?? []) add(chapters, 'ch', ch.path, ch.display_title || ch.file_name, ch.volume || ch.path)
    return [
      { heading: t('workbench.referencePane.groupPlanning'), entries: planning, markCurrent: true },
      { heading: t('workbench.referencePane.groupOpenTabs'), entries: openFiles, markCurrent: false },
      { heading: t('workbench.referencePane.groupChapters'), entries: chapters, markCurrent: false },
    ]
  }, [loreItems, summary, t, tabs])

  const select = (next: WritingReferenceTarget) => { setPickerOpen(false); onOpenTarget(next) }
  const openLoreName = (name: string) => { const m = loreItems.find((i) => loreNameKey(i.name) === loreNameKey(name)); if (m) onOpenTarget({ kind: 'lore-item', itemId: m.id }) }
  const referenceAction = target?.kind === 'file' && onReferenceFile ? () => onReferenceFile(target.path)
    : target?.kind === 'lore-item' && activeLoreItem && onReferenceLoreItem ? () => onReferenceLoreItem(activeLoreItem.id) : null
  const loreImage = activeLoreItem ? loreImageURL(projectId, activeLoreItem) : null
  const emptyView = (icon: ReactNode, title: string, action: ReactNode = t('workbench.referencePane.selectTarget'), onAction = () => setPickerOpen(true)) => (
    <Empty className="h-full border-0"><EmptyHeader><EmptyMedia variant="icon">{icon}</EmptyMedia><EmptyTitle className="text-sm">{title}</EmptyTitle></EmptyHeader><EmptyContent><Button type="button" variant="outline" size="sm" onClick={onAction}>{action}</Button></EmptyContent></Empty>
  )

  return (
    <section data-testid="writing-reference-pane" aria-label={t('workbench.referencePane.title')} className="flex h-full min-h-0 min-w-0 flex-col bg-[var(--nova-surface)] text-[var(--nova-text)]">
      <TooltipProvider>
        <header className="flex h-9 shrink-0 items-center justify-between gap-1.5 border-b border-[var(--nova-border-soft)] bg-[var(--nova-surface)] px-2">
          <div className="flex min-w-0 flex-1 items-center gap-0.5">
            <TooltipIconButton label={t('workbench.referencePane.back')} size="icon-xs" tooltipSide="bottom" useTooltipProvider={false} disabled={!canGoBackInReference(state)} onClick={() => onNavigateHistory(-1)} className={BTN_CLS}><ChevronLeft className="h-3.5 w-3.5" /></TooltipIconButton>
            <TooltipIconButton label={t('workbench.referencePane.forward')} size="icon-xs" tooltipSide="bottom" useTooltipProvider={false} disabled={!canGoForwardInReference(state)} onClick={() => onNavigateHistory(1)} className={BTN_CLS}><ChevronRight className="h-3.5 w-3.5" /></TooltipIconButton>
            <Popover open={pickerOpen} onOpenChange={setPickerOpen}>
              <PopoverTrigger asChild>
                <button type="button" data-testid="reference-pane-picker" className="ml-0.5 flex h-6 min-w-0 max-w-[220px] items-center gap-1.5 rounded-[var(--nova-radius)] border border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)] px-2 text-xs font-medium text-[var(--nova-text)] transition-colors hover:border-[var(--nova-border)] hover:bg-[var(--nova-hover)]">
                  {target?.kind === 'lore-item' ? <BookMarked className="h-3 w-3 shrink-0 text-emerald-500" /> : <FileText className="h-3 w-3 shrink-0 text-[var(--nova-text-faint)]" />}
                  <span className="min-w-0 flex-1 truncate text-left">{targetLabel(target, summary, loreItems, t)}</span>
                  <ChevronDown className="h-3 w-3 shrink-0 text-[var(--nova-text-faint)]" />
                </button>
              </PopoverTrigger>
              <PopoverContent align="start" className="w-72 p-0">
                <Command>
                  <CommandInput placeholder={t('workbench.referencePane.searchPlaceholder')} />
                  <CommandList className="max-h-72">
                    <CommandEmpty>{t('command.empty')}</CommandEmpty>
                    {fileGroups.map((group) => group.entries.length > 0 && (
                      <CommandGroup key={group.heading} heading={group.heading}>
                        {group.entries.map((entry) => (
                          <CommandItem key={entry.key} value={`${entry.label} ${entry.subtitle}`} onSelect={() => select(entry.target)}>
                            <FileText className="h-3.5 w-3.5 text-[var(--nova-text-muted)]" /><span className="min-w-0 flex-1 truncate">{entry.label}</span>
                            {group.markCurrent && sameReferenceTarget(target, entry.target) && <span className="text-[10px] text-[var(--nova-text-faint)]">{t('common.current')}</span>}
                          </CommandItem>
                        ))}
                      </CommandGroup>
                    ))}
                    {loreItems.length > 0 && (
                      <CommandGroup heading={t('workbench.referencePane.groupLore')}>
                        {loreItems.map((item) => {
                          const lt: WritingReferenceTarget = { kind: 'lore-item', itemId: item.id }
                          return (
                            <CommandItem key={`lore:${item.id}`} value={`${item.name} ${item.brief_description || ''} ${(item.tags || []).join(' ')}`} onSelect={() => select(lt)}>
                              <BookMarked className="h-3.5 w-3.5 text-emerald-500" /><span className="min-w-0 flex-1 truncate">{item.name}</span>
                              {sameReferenceTarget(target, lt) && <span className="text-[10px] text-[var(--nova-text-faint)]">{t('common.current')}</span>}
                            </CommandItem>
                          )
                        })}
                      </CommandGroup>
                    )}
                  </CommandList>
                </Command>
              </PopoverContent>
            </Popover>
            <span className="ml-1 shrink-0 rounded-full border border-[var(--nova-border)] px-1.5 py-0.5 text-[10px] leading-none text-[var(--nova-text-faint)]">{t('workbench.referencePane.readOnlyBadge')}</span>
          </div>
          <div className="flex shrink-0 items-center gap-0.5">
            {target && <TooltipIconButton label={t(target.kind === 'lore-item' ? 'workbench.referencePane.editLore' : 'workbench.referencePane.swapWithEditor')} size="icon-xs" tooltipSide="bottom" useTooltipProvider={false} onClick={() => { void onSwapWithPrimary(target) }} className={BTN_CLS}><ArrowLeftRight className="h-3.5 w-3.5" /></TooltipIconButton>}
            {!hideCloseButton && <TooltipIconButton label={t('workbench.referencePane.close')} size="icon-xs" tooltipSide="bottom" useTooltipProvider={false} onClick={onClose} className={BTN_CLS}><X className="h-3.5 w-3.5" /></TooltipIconButton>}
          </div>
        </header>
      </TooltipProvider>

      <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
        {!target ? emptyView(<Columns2 />, t('workbench.referencePane.emptyTitle'))
          : target.kind === 'lore-item' ? (activeLoreItem ? (
            <div className="flex min-h-0 flex-1 flex-col overflow-y-auto" key={activeLoreItem.id}>
              <div className="flex flex-col gap-2.5 px-4 pt-4 pb-2">
                <div className="break-words text-base font-semibold tracking-tight text-[var(--nova-text)]">{activeLoreItem.name}</div>
                <div className="flex flex-wrap gap-1">
                  <Badge variant="secondary">{categories.find((c) => c.id === activeLoreItem.type)?.name || loreTypeLabel(activeLoreItem.type, t)}</Badge>
                  {!activeLoreItem.enabled && <Badge variant="outline">{t('lore.references.disabled')}</Badge>}
                  {activeLoreItem.tags.map((tag) => <Badge key={tag} variant="outline">{tag}</Badge>)}
                </div>
                {activeLoreItem.brief_description && <p className="whitespace-pre-wrap break-words text-xs leading-5 text-[var(--nova-text-muted)]">{activeLoreItem.brief_description}</p>}
                {loreImage && <div className="max-h-56 max-w-full self-start overflow-hidden rounded-md border border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)]"><MaterialImage src={loreImage} alt={activeLoreItem.image?.alt_text || activeLoreItem.name} className="max-h-56 max-w-full object-contain" /></div>}
              </div>
              {activeLoreItem.content
                ? <LoreMarkdownEditor projectId={projectId} mode="rich" value={activeLoreItem.content} onChange={() => {}} readOnly items={[...loreItems]} onOpenReference={openLoreName} aria-label={t('lore.references.content', { name: activeLoreItem.name })} className="px-4 pb-3 [&_.tiptap]:outline-none" />
                : <p className="px-4 py-2 text-xs text-[var(--nova-text-faint)]">{t('lore.references.emptyContent')}</p>}
              <LoreReferences items={[...loreItems]} id={activeLoreItem.id} content={activeLoreItem.content} onOpen={openLoreName} />
            </div>
          ) : emptyView(<BookMarked />, t('workbench.referencePane.loreMissing')))
            : fileLoadStatus === 'missing' ? emptyView(<FileText />, t('workbench.referencePane.fileMissing'))
              : fileLoadStatus === 'error' && !fileDocument ? emptyView(<FileText />, t('workbench.referencePane.loadFailed'), <><RefreshCw className="h-3.5 w-3.5" data-icon="inline-start" />{t('common.retry')}</>, () => onRetryFileLoad(target.path))
                : !fileDocument ? <LoadingState label={t('router.loading')} variant="panel" className="h-full min-h-0" />
                  : fileDocument.kind === 'image' ? <ImageFilePreview projectId={projectId} path={target.path} revision={fileDocument.revision} />
                    : fileDocument.kind === 'binary' ? <ProjectBinaryPreview />
                      : workspaceFileKind(target.path) === 'markdown' ? <ProjectMarkdownPreview projectId={projectId} path={target.path} content={fileDocument.content ?? ''} onOpenFile={(p) => onOpenTarget({ kind: 'file', path: p })} className="min-h-0 flex-1 overflow-y-auto bg-[var(--nova-surface)] px-5 py-4" />
                        : target.path.trim().toLowerCase().endsWith('.txt')
                          ? <div className="min-h-0 flex-1 overflow-y-auto bg-[var(--nova-surface)] px-5 py-4"><div className="mx-auto max-w-3xl whitespace-pre-wrap break-words text-sm leading-7 text-[var(--nova-text)]">{fileDocument.content ?? ''}</div></div>
                          : <div className="min-h-0 flex-1 overflow-auto bg-[var(--nova-surface)] p-4"><pre className="whitespace-pre-wrap break-words font-mono text-xs leading-6 text-[var(--nova-text-muted)]">{fileDocument.content ?? ''}</pre></div>}
      </div>

      {target && (target.kind === 'lore-item' ? activeLoreItem : Boolean(fileDocument)) && (
        <footer className="flex h-9 shrink-0 items-center justify-between gap-2 border-t border-[var(--nova-border-soft)] bg-[var(--nova-surface)] px-3 text-[11px] text-[var(--nova-text-faint)]">
          <span className="min-w-0 flex-1 truncate">{target.kind === 'file' ? (target.path === selectedFile ? t('workbench.referencePane.sameFileMirror') : target.path) : t('tab.loreTitle')}</span>
          {referenceAction && <Button type="button" variant="outline" size="xs" className="h-6 shrink-0 gap-1 px-2 text-[11px]" onClick={referenceAction}><AtSign className="h-3 w-3" />{t('workbench.referencePane.referenceInAgent')}</Button>}
        </footer>
      )}
    </section>
  )
})
