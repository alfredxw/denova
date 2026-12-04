import { memo, useMemo, useState } from 'react'
import {
  ArrowLeftRight,
  AtSign,
  BookMarked,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Columns2,
  FileText,
  RefreshCw,
  X,
} from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { LoadingState } from '@/components/common/LoadingState'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from '@/components/ui/command'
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
import {
  canGoBackInReference,
  canGoForwardInReference,
  currentReferenceTarget,
  sameReferenceTarget,
  type WritingReferencePaneState,
  type WritingReferenceTarget,
} from './reference-pane-state'
import type { Tab } from './TabController'

export type ReferenceFileLoadStatus = 'idle' | 'loading' | 'ready' | 'missing' | 'error'

export interface WritingReferencePaneProps {
  projectId: string
  state: WritingReferencePaneState
  selectedFile: string | null
  tabs: readonly Tab[]
  summary: WorkspaceSummary | null
  loreItems: readonly LoreItem[]
  fileDocument: ProjectFileDocument | null
  fileLoadStatus: ReferenceFileLoadStatus
  onOpenTarget: (target: WritingReferenceTarget) => void
  onNavigateHistory: (direction: -1 | 1) => void
  onSwapWithPrimary: (target: WritingReferenceTarget) => void | Promise<void>
  onClose: () => void
  onRetryFileLoad: (path: string) => void
  onReferenceFile?: (path: string) => void
  onReferenceLoreItem?: (itemId: string) => void
  /** Mobile Sheet already supplies a close affordance when rendered in drawer form. */
  hideCloseButton?: boolean
}

function targetDisplayLabel(
  target: WritingReferenceTarget | null,
  summary: WorkspaceSummary | null,
  loreItems: readonly LoreItem[],
  t: (key: string) => string,
): string {
  if (!target) return t('workbench.referencePane.selectTarget')
  if (target.kind === 'lore-item') {
    const item = loreItems.find((candidate) => candidate.id === target.itemId)
    return item ? item.name : target.itemId
  }
  if (summary?.outline?.path === target.path) return summary.outline.title || t('command.doc.outline')
  if (summary?.ideas?.path === target.path) return summary.ideas.title || t('command.doc.ideas')
  const plan = summary?.chapter_plans?.find((candidate) => candidate.path === target.path)
  if (plan) return plan.title || target.path.split('/').pop() || target.path
  const chapter = summary?.chapters?.find((candidate) => candidate.path === target.path)
  if (chapter) return chapter.display_title || chapter.file_name
  return target.path.split('/').pop() || target.path
}

function isPlainTextPath(path: string): boolean {
  return path.trim().toLowerCase().endsWith('.txt')
}

/** Read-only side-by-side reference pane for outlines, chapters, assets, and Lore entries. */
export const WritingReferencePane = memo(function WritingReferencePane({
  projectId,
  state,
  selectedFile,
  tabs,
  summary,
  loreItems,
  fileDocument,
  fileLoadStatus,
  onOpenTarget,
  onNavigateHistory,
  onSwapWithPrimary,
  onClose,
  onRetryFileLoad,
  onReferenceFile,
  onReferenceLoreItem,
  hideCloseButton = false,
}: WritingReferencePaneProps) {
  const { t } = useTranslation()
  const [pickerOpen, setPickerOpen] = useState(false)
  const categories = useOptionalLoreCategories(projectId)

  const target = currentReferenceTarget(state)
  const canBack = canGoBackInReference(state)
  const canForward = canGoForwardInReference(state)
  const label = targetDisplayLabel(target, summary, loreItems, t)

  const activeLoreItem = useMemo(
    () => (target?.kind === 'lore-item' ? loreItems.find((item) => item.id === target.itemId) ?? null : null),
    [loreItems, target],
  )

  const quickEntries = useMemo(() => {
    const planning: Array<{ key: string; label: string; subtitle: string; target: WritingReferenceTarget }> = []
    if (summary?.outline) {
      planning.push({
        key: `plan:${summary.outline.path}`,
        label: summary.outline.title || t('command.doc.outline'),
        subtitle: summary.outline.path,
        target: { kind: 'file', path: summary.outline.path },
      })
    }
    if (summary?.ideas) {
      planning.push({
        key: `plan:${summary.ideas.path}`,
        label: summary.ideas.title || t('command.doc.ideas'),
        subtitle: summary.ideas.path,
        target: { kind: 'file', path: summary.ideas.path },
      })
    }
    for (const plan of summary?.chapter_plans ?? []) {
      planning.push({
        key: `plan:${plan.path}`,
        label: plan.title || plan.path.split('/').pop() || plan.path,
        subtitle: plan.path,
        target: { kind: 'file', path: plan.path },
      })
    }

    const seenPaths = new Set(planning.map((entry) => entry.target.kind === 'file' ? entry.target.path : ''))
    const openFiles: Array<{ key: string; label: string; subtitle: string; target: WritingReferenceTarget }> = []
    for (const tab of tabs) {
      if (tab.kind !== 'file' || seenPaths.has(tab.path)) continue
      seenPaths.add(tab.path)
      openFiles.push({
        key: `tab:${tab.path}`,
        label: targetDisplayLabel({ kind: 'file', path: tab.path }, summary, loreItems, t),
        subtitle: tab.path,
        target: { kind: 'file', path: tab.path },
      })
    }

    const chapters: Array<{ key: string; label: string; subtitle: string; target: WritingReferenceTarget }> = []
    for (const chapter of summary?.chapters ?? []) {
      if (seenPaths.has(chapter.path)) continue
      seenPaths.add(chapter.path)
      chapters.push({
        key: `ch:${chapter.path}`,
        label: chapter.display_title || chapter.file_name,
        subtitle: chapter.volume || chapter.path,
        target: { kind: 'file', path: chapter.path },
      })
    }

    return { planning, openFiles, chapters }
  }, [loreItems, summary, t, tabs])

  const selectFromPicker = (next: WritingReferenceTarget) => {
    setPickerOpen(false)
    onOpenTarget(next)
  }

  const openReferencedLoreName = (name: string) => {
    const matched = loreItems.find((item) => loreNameKey(item.name) === loreNameKey(name))
    if (matched) onOpenTarget({ kind: 'lore-item', itemId: matched.id })
  }

  const isSameAsPrimary = target?.kind === 'file' && target.path === selectedFile
  const swapLabel = target?.kind === 'lore-item'
    ? t('workbench.referencePane.editLore')
    : t('workbench.referencePane.swapWithEditor')

  return (
    <section
      data-testid="writing-reference-pane"
      aria-label={t('workbench.referencePane.title')}
      className="flex h-full min-h-0 min-w-0 flex-col bg-[var(--nova-surface)] text-[var(--nova-text)]"
    >
      <TooltipProvider>
        <header className="flex h-9 shrink-0 items-center justify-between gap-1.5 border-b border-[var(--nova-border-soft)] bg-[var(--nova-surface)] px-2">
          <div className="flex min-w-0 flex-1 items-center gap-0.5">
            <TooltipIconButton
              label={t('workbench.referencePane.back')}
              size="icon-xs"
              tooltipSide="bottom"
              useTooltipProvider={false}
              disabled={!canBack}
              onClick={() => onNavigateHistory(-1)}
              className="text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] disabled:opacity-35"
            >
              <ChevronLeft className="h-3.5 w-3.5" />
            </TooltipIconButton>
            <TooltipIconButton
              label={t('workbench.referencePane.forward')}
              size="icon-xs"
              tooltipSide="bottom"
              useTooltipProvider={false}
              disabled={!canForward}
              onClick={() => onNavigateHistory(1)}
              className="text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] disabled:opacity-35"
            >
              <ChevronRight className="h-3.5 w-3.5" />
            </TooltipIconButton>

            <Popover open={pickerOpen} onOpenChange={setPickerOpen}>
              <PopoverTrigger asChild>
                <button
                  type="button"
                  data-testid="reference-pane-picker"
                  className="ml-0.5 flex h-6 min-w-0 max-w-[220px] items-center gap-1.5 rounded-[var(--nova-radius)] border border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)] px-2 text-xs font-medium text-[var(--nova-text)] transition-colors hover:border-[var(--nova-border)] hover:bg-[var(--nova-hover)]"
                >
                  {target?.kind === 'lore-item'
                    ? <BookMarked className="h-3 w-3 shrink-0 text-emerald-500" />
                    : <FileText className="h-3 w-3 shrink-0 text-[var(--nova-text-faint)]" />}
                  <span className="min-w-0 flex-1 truncate text-left">{label}</span>
                  <ChevronDown className="h-3 w-3 shrink-0 text-[var(--nova-text-faint)]" />
                </button>
              </PopoverTrigger>
              <PopoverContent align="start" className="w-72 p-0">
                <Command>
                  <CommandInput placeholder={t('workbench.referencePane.searchPlaceholder')} />
                  <CommandList className="max-h-72">
                    <CommandEmpty>{t('command.empty')}</CommandEmpty>
                    {quickEntries.planning.length > 0 ? (
                      <CommandGroup heading={t('workbench.referencePane.groupPlanning')}>
                        {quickEntries.planning.map((entry) => (
                          <CommandItem
                            key={entry.key}
                            value={`${entry.label} ${entry.subtitle}`}
                            onSelect={() => selectFromPicker(entry.target)}
                          >
                            <FileText className="h-3.5 w-3.5 text-[var(--nova-text-muted)]" />
                            <span className="min-w-0 flex-1 truncate">{entry.label}</span>
                            {sameReferenceTarget(target, entry.target) ? (
                              <span className="text-[10px] text-[var(--nova-text-faint)]">{t('command.currentBadge')}</span>
                            ) : null}
                          </CommandItem>
                        ))}
                      </CommandGroup>
                    ) : null}
                    {quickEntries.openFiles.length > 0 ? (
                      <CommandGroup heading={t('workbench.referencePane.groupOpenTabs')}>
                        {quickEntries.openFiles.map((entry) => (
                          <CommandItem
                            key={entry.key}
                            value={`${entry.label} ${entry.subtitle}`}
                            onSelect={() => selectFromPicker(entry.target)}
                          >
                            <FileText className="h-3.5 w-3.5 text-[var(--nova-text-muted)]" />
                            <span className="min-w-0 flex-1 truncate">{entry.label}</span>
                          </CommandItem>
                        ))}
                      </CommandGroup>
                    ) : null}
                    {quickEntries.chapters.length > 0 ? (
                      <CommandGroup heading={t('workbench.referencePane.groupChapters')}>
                        {quickEntries.chapters.map((entry) => (
                          <CommandItem
                            key={entry.key}
                            value={`${entry.label} ${entry.subtitle}`}
                            onSelect={() => selectFromPicker(entry.target)}
                          >
                            <FileText className="h-3.5 w-3.5 text-[var(--nova-text-muted)]" />
                            <span className="min-w-0 flex-1 truncate">{entry.label}</span>
                          </CommandItem>
                        ))}
                      </CommandGroup>
                    ) : null}
                    {loreItems.length > 0 ? (
                      <CommandGroup heading={t('workbench.referencePane.groupLore')}>
                        {loreItems.map((item) => {
                          const loreTarget: WritingReferenceTarget = { kind: 'lore-item', itemId: item.id }
                          return (
                            <CommandItem
                              key={`lore:${item.id}`}
                              value={`${item.name} ${item.brief_description || ''} ${(item.tags || []).join(' ')}`}
                              onSelect={() => selectFromPicker(loreTarget)}
                            >
                              <BookMarked className="h-3.5 w-3.5 text-emerald-500" />
                              <span className="min-w-0 flex-1 truncate">{item.name}</span>
                              {sameReferenceTarget(target, loreTarget) ? (
                                <span className="text-[10px] text-[var(--nova-text-faint)]">{t('command.currentBadge')}</span>
                              ) : null}
                            </CommandItem>
                          )
                        })}
                      </CommandGroup>
                    ) : null}
                  </CommandList>
                </Command>
              </PopoverContent>
            </Popover>

            <span className="ml-1 shrink-0 rounded-full border border-[var(--nova-border)] px-1.5 py-0.5 text-[10px] leading-none text-[var(--nova-text-faint)]">
              {t('workbench.referencePane.readOnlyBadge')}
            </span>
          </div>

          <div className="flex shrink-0 items-center gap-0.5">
            {target ? (
              <TooltipIconButton
                label={swapLabel}
                size="icon-xs"
                tooltipSide="bottom"
                useTooltipProvider={false}
                onClick={() => { void onSwapWithPrimary(target) }}
                className="text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]"
              >
                <ArrowLeftRight className="h-3.5 w-3.5" />
              </TooltipIconButton>
            ) : null}
            {!hideCloseButton ? (
              <TooltipIconButton
                label={t('workbench.referencePane.close')}
                size="icon-xs"
                tooltipSide="bottom"
                useTooltipProvider={false}
                onClick={onClose}
                className="text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]"
              >
                <X className="h-3.5 w-3.5" />
              </TooltipIconButton>
            ) : null}
          </div>
        </header>
      </TooltipProvider>

      <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
        {!target ? (
          <Empty className="h-full border-0">
            <EmptyHeader>
              <EmptyMedia variant="icon"><Columns2 /></EmptyMedia>
              <EmptyTitle className="text-sm">{t('workbench.referencePane.emptyTitle')}</EmptyTitle>
            </EmptyHeader>
            <EmptyContent>
              <Button type="button" variant="outline" size="sm" onClick={() => setPickerOpen(true)}>
                {t('workbench.referencePane.selectTarget')}
              </Button>
            </EmptyContent>
          </Empty>
        ) : target.kind === 'lore-item' ? (
          activeLoreItem ? (
            <ReferenceLoreView
              projectId={projectId}
              item={activeLoreItem}
              items={loreItems}
              categoryLabel={categories.find((category) => category.id === activeLoreItem.type)?.name || loreTypeLabel(activeLoreItem.type, t)}
              onOpenReference={openReferencedLoreName}
            />
          ) : (
            <Empty className="h-full border-0">
              <EmptyHeader>
                <EmptyMedia variant="icon"><BookMarked /></EmptyMedia>
                <EmptyTitle className="text-sm">{t('workbench.referencePane.loreMissing')}</EmptyTitle>
              </EmptyHeader>
              <EmptyContent>
                <Button type="button" variant="outline" size="sm" onClick={() => setPickerOpen(true)}>
                  {t('workbench.referencePane.selectTarget')}
                </Button>
              </EmptyContent>
            </Empty>
          )
        ) : fileLoadStatus === 'loading' && !fileDocument ? (
          <LoadingState label={t('router.loading')} variant="panel" className="h-full min-h-0" />
        ) : fileLoadStatus === 'missing' ? (
          <Empty className="h-full border-0">
            <EmptyHeader>
              <EmptyMedia variant="icon"><FileText /></EmptyMedia>
              <EmptyTitle className="text-sm">{t('workbench.referencePane.fileMissing')}</EmptyTitle>
            </EmptyHeader>
            <EmptyContent>
              <Button type="button" variant="outline" size="sm" onClick={() => setPickerOpen(true)}>
                {t('workbench.referencePane.selectTarget')}
              </Button>
            </EmptyContent>
          </Empty>
        ) : fileLoadStatus === 'error' && !fileDocument ? (
          <Empty className="h-full border-0">
            <EmptyHeader>
              <EmptyMedia variant="icon"><FileText /></EmptyMedia>
              <EmptyTitle className="text-sm">{t('workbench.referencePane.loadFailed')}</EmptyTitle>
            </EmptyHeader>
            <EmptyContent>
              <Button type="button" variant="outline" size="sm" onClick={() => onRetryFileLoad(target.path)}>
                <RefreshCw className="h-3.5 w-3.5" data-icon="inline-start" />
                {t('common.retry')}
              </Button>
            </EmptyContent>
          </Empty>
        ) : !fileDocument ? (
          <LoadingState label={t('router.loading')} variant="panel" className="h-full min-h-0" />
        ) : fileDocument.kind === 'image' ? (
          <ImageFilePreview projectId={projectId} path={target.path} revision={fileDocument.revision} />
        ) : fileDocument.kind === 'binary' ? (
          <ProjectBinaryPreview />
        ) : workspaceFileKind(target.path) === 'markdown' ? (
          <ProjectMarkdownPreview
            projectId={projectId}
            path={target.path}
            content={fileDocument.content ?? ''}
            onOpenFile={(nextPath) => onOpenTarget({ kind: 'file', path: nextPath })}
            className="min-h-0 flex-1 overflow-y-auto bg-[var(--nova-surface)] px-5 py-4"
          />
        ) : isPlainTextPath(target.path) ? (
          <div className="min-h-0 flex-1 overflow-y-auto bg-[var(--nova-surface)] px-5 py-4">
            <div className="mx-auto max-w-3xl whitespace-pre-wrap break-words text-sm leading-7 text-[var(--nova-text)]">
              {fileDocument.content ?? ''}
            </div>
          </div>
        ) : (
          <div className="min-h-0 flex-1 overflow-auto bg-[var(--nova-surface)] p-4">
            <pre className="font-mono text-xs leading-6 text-[var(--nova-text-muted)] whitespace-pre-wrap break-words">
              {fileDocument.content ?? ''}
            </pre>
          </div>
        )}
      </div>

      {target && (target.kind === 'lore-item' ? activeLoreItem : Boolean(fileDocument)) ? (
        <footer className="flex h-9 shrink-0 items-center justify-between gap-2 border-t border-[var(--nova-border-soft)] bg-[var(--nova-surface)] px-3 text-[11px] text-[var(--nova-text-faint)]">
          <span className="min-w-0 flex-1 truncate">
            {target.kind === 'file'
              ? (isSameAsPrimary ? t('workbench.referencePane.sameFileMirror') : target.path)
              : t('tab.loreTitle')}
          </span>
          {target.kind === 'file' && onReferenceFile ? (
            <Button
              type="button"
              variant="outline"
              size="xs"
              className="h-6 shrink-0 gap-1 px-2 text-[11px]"
              onClick={() => onReferenceFile(target.path)}
            >
              <AtSign className="h-3 w-3" />
              {t('workbench.referencePane.referenceInAgent')}
            </Button>
          ) : null}
          {target.kind === 'lore-item' && activeLoreItem && onReferenceLoreItem ? (
            <Button
              type="button"
              variant="outline"
              size="xs"
              className="h-6 shrink-0 gap-1 px-2 text-[11px]"
              onClick={() => onReferenceLoreItem(activeLoreItem.id)}
            >
              <AtSign className="h-3 w-3" />
              {t('workbench.referencePane.referenceInAgent')}
            </Button>
          ) : null}
        </footer>
      ) : null}
    </section>
  )
})

function ReferenceLoreView({
  projectId,
  item,
  items,
  categoryLabel,
  onOpenReference,
}: {
  projectId: string
  item: LoreItem
  items: readonly LoreItem[]
  categoryLabel: string
  onOpenReference: (name: string) => void
}) {
  const { t } = useTranslation()
  const image = loreImageURL(projectId, item)
  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-y-auto" key={item.id}>
      <div className="flex flex-col gap-2.5 px-4 pt-4 pb-2">
        <div className="text-base font-semibold tracking-tight text-[var(--nova-text)] break-words">
          {item.name}
        </div>
        <div className="flex flex-wrap gap-1">
          <Badge variant="secondary">{categoryLabel}</Badge>
          {!item.enabled ? <Badge variant="outline">{t('lore.references.disabled')}</Badge> : null}
          {item.tags.map((tag) => <Badge key={tag} variant="outline">{tag}</Badge>)}
        </div>
        {item.brief_description ? (
          <p className="whitespace-pre-wrap break-words text-xs leading-5 text-[var(--nova-text-muted)]">
            {item.brief_description}
          </p>
        ) : null}
        {image ? (
          <div className="max-h-56 max-w-full self-start overflow-hidden rounded-md border border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)]">
            <MaterialImage src={image} alt={item.image?.alt_text || item.name} className="max-h-56 max-w-full object-contain" />
          </div>
        ) : null}
      </div>
      {item.content ? (
        <LoreMarkdownEditor
          projectId={projectId}
          mode="rich"
          value={item.content}
          onChange={() => {}}
          readOnly
          items={[...items]}
          onOpenReference={onOpenReference}
          aria-label={t('lore.references.content', { name: item.name })}
          className="px-4 pb-3 [&_.tiptap]:outline-none"
        />
      ) : (
        <p className="px-4 py-2 text-xs text-[var(--nova-text-faint)]">{t('lore.references.emptyContent')}</p>
      )}
      <LoreReferences items={[...items]} id={item.id} content={item.content} onOpen={onOpenReference} />
    </div>
  )
}
