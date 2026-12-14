import { useEffect, useId, useMemo, useState, type MouseEvent } from 'react'
import { DndContext, PointerSensor, closestCenter, useSensor, useSensors, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, arrayMove, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { ArrowDownToLine, ArrowUp, BookMarked, CircleDashed, GripVertical, MessageCircle, Pin, PinOff, Search, Settings2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { FileNode } from '@/hooks/useWorkspace'
import type { DocumentPreview } from '@/lib/api'
import { Button } from '@/components/ui/button'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { DEFAULT_TOOLTIP_DELAY_MS } from '@/components/ui/tooltip'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Switch } from '@/components/ui/switch'
import { OutlineFileActions, type OutlineFileActionHandlers } from './outline/OutlineFileActions'
import { flattenFileTree } from './workbench-utils'

const STORAGE_PREFIX = 'nova.outline.pinned-settings:'
const PINNED_STORAGE_VERSION = 3
const LEGACY_DEFAULT_PINNED_PATHS = ['setting/outline.md', 'CREATOR.md', 'setting/progress.md']
const LORE_TAB_PIN_KEY = '@lore-tab'
const DEFAULT_PINNED_PATHS = [...LEGACY_DEFAULT_PINNED_PATHS, 'ideas.md', LORE_TAB_PIN_KEY, 'setting/character-states.md']
const CURRENT_CHAPTER_PLAN_PIN_KEY = '@current-chapter-plan'

type BookSettingItem =
  | { kind: 'file'; path: string; title: string; exists: boolean; pinKey?: string }
  | { kind: 'lore'; title: string; exists: true; pinKey: typeof LORE_TAB_PIN_KEY; description: string }

interface BookSettingsShortcutsProps {
  projectId: string
  tree: FileNode[]
  outline?: DocumentPreview
  ideas?: DocumentPreview
  chapterPlans: DocumentPreview[]
  selectedFile: string | null
  headerPinned: boolean
  onSelectFile: (path: string) => void | Promise<void>
  onOpenLoreTab?: () => void | Promise<boolean | void>
  loreTabActive?: boolean
  onToggleHeaderPinned: () => void
  latestChapterAvailable?: boolean
  backToTopAvailable?: boolean
  onLocateLatestChapter?: () => void
  onBackToTop?: () => void
  handlers: OutlineFileActionHandlers
  onRequestCreate?: (item: { path: string; title: string }) => void
}

const pinKeyOf = (item: BookSettingItem) => (item.kind === 'lore' ? item.pinKey : item.pinKey ?? item.path)
const isSelected = (item: BookSettingItem, selectedFile: string | null, loreTabActive: boolean) =>
  item.kind === 'lore' ? loreTabActive : item.exists && selectedFile === item.path

/** Project-level pinned book settings with dynamic file discovery and persisted order. */
export function BookSettingsShortcuts({
  projectId, tree, outline, ideas, chapterPlans, selectedFile, headerPinned, onSelectFile,
  onOpenLoreTab, loreTabActive = false, onToggleHeaderPinned, latestChapterAvailable = false,
  backToTopAvailable = false, onLocateLatestChapter, onBackToTop, handlers, onRequestCreate,
}: BookSettingsShortcutsProps) {
  const { t } = useTranslation()
  const [query, setQuery] = useState('')
  const [pinnedPaths, setPinnedPaths] = useState<string[]>(() => readPinnedPaths(projectId))
  const [missingItem, setMissingItem] = useState<BookSettingItem | null>(null)
  const headerPinnedSwitchId = useId()
  const sensors = useSensors(useSensor(PointerSensor, { activationConstraint: { distance: 6 } }))
  const candidates = useMemo(() => discoverBookSettings(tree, outline, ideas, chapterPlans, t), [chapterPlans, ideas, outline, t, tree])
  const candidatesByPinKey = useMemo(() => new Map(candidates.map((item) => [pinKeyOf(item), item])), [candidates])
  const visibleMissingItem = missingItem?.kind === 'file' && !candidatesByPinKey.get(pinKeyOf(missingItem))?.exists ? missingItem : null

  useEffect(() => { setPinnedPaths(readPinnedPaths(projectId)); setMissingItem(null) }, [projectId])
  useEffect(() => {
    if (projectId) window.localStorage.setItem(STORAGE_PREFIX + projectId, JSON.stringify({ version: PINNED_STORAGE_VERSION, paths: pinnedPaths }))
  }, [pinnedPaths, projectId])

  const pinnedItems = pinnedPaths.map((key) => candidatesByPinKey.get(key)).filter((item): item is BookSettingItem => Boolean(item))
  const orderedCandidates = [...pinnedItems, ...candidates.filter((item) => !pinnedPaths.includes(pinKeyOf(item)))]
  const normalizedQuery = query.trim().toLocaleLowerCase()
  const filteredCandidates = normalizedQuery
    ? orderedCandidates.filter((item) => `${item.title} ${item.kind === 'file' ? item.path : item.description}`.toLocaleLowerCase().includes(normalizedQuery))
    : orderedCandidates

  const togglePinned = (path: string) => setPinnedPaths((cur) => cur.includes(path) ? cur.filter((item) => item !== path) : [...cur, path])
  const selectItem = (item: BookSettingItem, event?: MouseEvent<HTMLButtonElement>) => {
    if (item.kind === 'lore') { setMissingItem(null); void onOpenLoreTab?.(); return }
    if (!item.exists) { setMissingItem(item); return }
    setMissingItem(null)
    if (event?.altKey && handlers.onOpenInReference) { event.preventDefault(); handlers.onOpenInReference(item.path); return }
    void onSelectFile(item.path)
  }
  const handleDragEnd = (event: DragEndEvent) => {
    if (!event.over || event.active.id === event.over.id) return
    setPinnedPaths((cur) => {
      const from = cur.indexOf(String(event.active.id))
      const to = cur.indexOf(String(event.over?.id))
      return from < 0 || to < 0 ? cur : arrayMove(cur, from, to)
    })
  }

  return (
    <section className="space-y-1.5">
      <div className="nova-book-settings-header-row flex items-center justify-between gap-2 px-1">
        <span className="shrink-0 whitespace-nowrap text-[11px] font-medium text-[var(--nova-text-faint)]">{t('planning.bookSettings')}</span>
        <div className="nova-book-settings-header-actions flex shrink-0 items-center gap-0.5">
          {onLocateLatestChapter && latestChapterAvailable ? (
            <TooltipIconButton label={t('planning.locateLatestChapter')} size="icon-sm" tooltipDelayMs={DEFAULT_TOOLTIP_DELAY_MS} tooltipSide="bottom" className="text-[var(--nova-text-faint)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]" onClick={onLocateLatestChapter}>
              <ArrowDownToLine className="h-3.5 w-3.5" />
            </TooltipIconButton>
          ) : null}
          {onBackToTop ? (
            <TooltipIconButton label={t('common.backToTop')} size="icon-sm" tooltipDelayMs={DEFAULT_TOOLTIP_DELAY_MS} tooltipSide="bottom" disabled={!backToTopAvailable} className="text-[var(--nova-text-faint)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] disabled:opacity-35" onClick={onBackToTop}>
              <ArrowUp className="h-3.5 w-3.5" />
            </TooltipIconButton>
          ) : null}
          <Popover>
            <PopoverTrigger asChild>
              <Button variant="ghost" size="sm" className="h-7 gap-1 px-2 text-[10px] text-[var(--nova-text-faint)]" aria-label={t('planning.manageBookSettings')}>
                <Settings2 className="h-3 w-3" />
                <span className="nova-book-settings-manage-label">{t('planning.manageBookSettings')}</span>
              </Button>
            </PopoverTrigger>
            <PopoverContent align="start" className="w-80 border-[var(--nova-border)] bg-[var(--nova-menu-bg)]">
              <div className="space-y-2">
                <div>
                  <div className="text-xs font-medium text-[var(--nova-text)]">{t('planning.manageBookSettingsTitle')}</div>
                  <p className="mt-0.5 text-[10px] text-[var(--nova-text-faint)]">{t('planning.manageBookSettingsDescription')}</p>
                </div>
                <div className="flex items-center gap-2 rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2.5 py-2">
                  <Pin aria-hidden="true" className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />
                  <Label htmlFor={headerPinnedSwitchId} className="min-w-0 flex-1 cursor-pointer flex-col items-start gap-0">
                    <span className="text-[11px] font-medium text-[var(--nova-text)]">{t('planning.bookSettingsHeaderPinned')}</span>
                    <span className="text-[10px] font-normal leading-4 text-[var(--nova-text-faint)]">{t('planning.bookSettingsHeaderPinnedDescription')}</span>
                  </Label>
                  <Switch id={headerPinnedSwitchId} size="sm" checked={headerPinned} aria-label={t('planning.bookSettingsHeaderPinned')} onCheckedChange={onToggleHeaderPinned} />
                </div>
                <div className="relative">
                  <Search className="pointer-events-none absolute left-2 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-[var(--nova-text-faint)]" />
                  <Input value={query} onChange={(event) => setQuery(event.target.value)} placeholder={t('planning.searchBookSettings')} className="h-8 pl-7 text-xs" />
                </div>
                <div className="max-h-72 space-y-1 overflow-y-auto pr-1">
                  <DndContext sensors={sensors} collisionDetection={closestCenter} onDragEnd={handleDragEnd}>
                    <SortableContext items={pinnedPaths} strategy={verticalListSortingStrategy}>
                      {filteredCandidates.map((item) => (
                        <SortableSettingRow
                          key={pinKeyOf(item)}
                          item={item}
                          pinned={pinnedPaths.includes(pinKeyOf(item))}
                          selected={isSelected(item, selectedFile, loreTabActive)}
                          onSelect={selectItem}
                          onTogglePinned={togglePinned}
                        />
                      ))}
                    </SortableContext>
                  </DndContext>
                  {filteredCandidates.length === 0 ? (
                    <div className="py-4 text-center text-xs text-[var(--nova-text-faint)]">{t('planning.noMatchingBookSettings')}</div>
                  ) : null}
                </div>
              </div>
            </PopoverContent>
          </Popover>
        </div>
      </div>
      {pinnedItems.length > 0 ? (
        <div data-testid="book-setting-shortcuts" className="grid grid-cols-[repeat(auto-fill,minmax(4rem,1fr))] gap-1">
          {pinnedItems.map((item) => {
            const selected = isSelected(item, selectedFile, loreTabActive)
            const shortcut = (
              <button
                type="button"
                data-book-setting-state={item.exists ? 'ready' : 'missing'}
                aria-label={item.kind === 'file' && !item.exists ? t('planning.bookSettingMissingTooltip', { title: item.title, path: item.path }) : undefined}
                className={`nova-nav-item relative w-full max-w-full px-2.5 py-1 text-center text-[11px] font-medium ${selected ? 'is-active' : item.exists ? 'bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]' : 'border border-dashed border-[color-mix(in_srgb,var(--nova-warning)_45%,var(--nova-border))] bg-[color-mix(in_srgb,var(--nova-warning-bg)_42%,var(--nova-surface-2))] text-[var(--nova-text-muted)] hover:border-[var(--nova-warning)] hover:bg-[var(--nova-warning-bg)]'}`}
                onClick={(event) => selectItem(item, event)}
              >
                <span className="flex items-center justify-center gap-1 truncate">
                  {item.kind === 'lore' ? <BookMarked aria-hidden="true" className="h-3 w-3 shrink-0 text-emerald-500" /> : null}
                  <span className="truncate">{item.title}</span>
                </span>
                {!item.exists ? <CircleDashed aria-hidden="true" className="absolute right-1.5 top-1/2 h-3 w-3 -translate-y-1/2 text-[color-mix(in_srgb,var(--nova-warning)_68%,var(--nova-text-faint))]" /> : null}
              </button>
            )
            if (item.kind === 'lore') return <div key={pinKeyOf(item)}>{shortcut}</div>
            return (
              <OutlineFileActions
                key={pinKeyOf(item)}
                path={item.path}
                showTrigger={false}
                onOpenInReference={item.exists ? handlers.onOpenInReference : undefined}
                onReferenceFile={item.exists ? handlers.onReferenceFile : undefined}
                onRevealFile={item.exists ? handlers.onRevealFile : undefined}
                onRenameItem={item.exists ? handlers.onRenameItem : undefined}
                onDeleteItem={item.exists ? handlers.onDeleteItem : undefined}
              >
                {shortcut}
              </OutlineFileActions>
            )
          })}
        </div>
      ) : (
        <div className="rounded border border-dashed border-[var(--nova-border)] px-2 py-2 text-center text-[10px] text-[var(--nova-text-faint)]">
          {t('planning.noPinnedBookSettings')}
        </div>
      )}
      {visibleMissingItem ? (
        <div role="status" className="rounded-[var(--nova-radius)] border border-[var(--nova-warning)]/25 bg-[var(--nova-warning-bg)] px-2.5 py-2">
          <div className="text-[11px] font-medium text-[var(--nova-warning)]">{t('planning.bookSettingMissingTitle', { title: visibleMissingItem.title })}</div>
          <div className="mt-0.5 text-[10px] leading-4 text-[var(--nova-text-muted)]">{t('planning.bookSettingMissingDescription', { path: visibleMissingItem.path })}</div>
          {onRequestCreate ? (
            <Button type="button" variant="ghost" size="xs" className="mt-1.5 h-6 gap-1 px-1.5 text-[10px] text-[var(--nova-warning)] hover:bg-[var(--nova-hover)]" onClick={() => onRequestCreate(visibleMissingItem)}>
              <MessageCircle className="h-3 w-3" />
              {t('planning.bookSettingAskAgent')}
            </Button>
          ) : null}
        </div>
      ) : null}
    </section>
  )
}

function SortableSettingRow({ item, pinned, selected, onSelect, onTogglePinned }: {
  item: BookSettingItem; pinned: boolean; selected: boolean; onSelect: (item: BookSettingItem) => void; onTogglePinned: (path: string) => void
}) {
  const { t } = useTranslation()
  const key = pinKeyOf(item)
  const { attributes, listeners, setNodeRef, transform, transition, isDragging } = useSortable({ id: key, disabled: !pinned })
  return (
    <div ref={setNodeRef} style={{ transform: CSS.Transform.toString(transform), transition }} className={`flex items-center gap-1 rounded-md border px-1 py-1 ${selected ? 'border-[var(--nova-border)] bg-[var(--nova-active)]' : item.exists ? 'border-transparent bg-[var(--nova-surface)]' : 'border-dashed border-[color-mix(in_srgb,var(--nova-warning)_45%,var(--nova-border))] bg-[color-mix(in_srgb,var(--nova-warning-bg)_32%,var(--nova-surface))]'} ${isDragging ? 'z-10 opacity-70 shadow-lg' : ''}`}>
      <button type="button" disabled={!pinned} aria-label={t('planning.reorderBookSetting', { title: item.title })} className="cursor-grab p-1 text-[var(--nova-text-faint)] disabled:cursor-default disabled:opacity-20" {...attributes} {...listeners}>
        <GripVertical className="h-3.5 w-3.5" />
      </button>
      <button type="button" data-book-setting-state={item.exists ? 'ready' : 'missing'} aria-label={item.kind === 'file' && !item.exists ? t('planning.bookSettingMissingTooltip', { title: item.title, path: item.path }) : undefined} className="min-w-0 flex-1 px-1 text-left" onClick={() => onSelect(item)}>
        <span className="flex items-center gap-1 truncate text-xs text-[var(--nova-text)]">
          {item.kind === 'lore' ? <BookMarked aria-hidden="true" className="h-3 w-3 shrink-0 text-emerald-500" /> : null}
          <span className="truncate">{item.title}</span>
        </span>
        <span className="flex min-w-0 items-center gap-1 truncate text-[10px] text-[var(--nova-text-faint)]">
          {!item.exists ? <CircleDashed aria-hidden="true" className="h-3 w-3 shrink-0 text-[color-mix(in_srgb,var(--nova-warning)_68%,var(--nova-text-faint))]" /> : null}
          <span className="truncate">{item.kind === 'file' ? item.path : item.description}</span>
        </span>
      </button>
      <button type="button" aria-label={pinned ? t('planning.unpinBookSetting', { title: item.title }) : t('planning.pinBookSetting', { title: item.title })} className="rounded p-1.5 text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]" onClick={() => onTogglePinned(key)}>
        {pinned ? <PinOff className="h-3.5 w-3.5" /> : <Pin className="h-3.5 w-3.5" />}
      </button>
    </div>
  )
}

function discoverBookSettings(tree: FileNode[], outline: DocumentPreview | undefined, ideas: DocumentPreview | undefined, chapterPlans: DocumentPreview[], t: (key: string) => string): BookSettingItem[] {
  const paths = flattenFileTree(tree)
  const existing = new Set(paths)
  const outlinePath = outline?.path ?? 'setting/outline.md'
  const ideasPath = ideas?.path ?? 'ideas.md'
  const latestPlan = chapterPlans[chapterPlans.length - 1]
  const known = new Map<string, BookSettingItem>([
    [outlinePath, { kind: 'file', path: outlinePath, title: t('planning.outlineTab'), exists: Boolean(outline) || existing.has(outlinePath) }],
    ['CREATOR.md', { kind: 'file', path: 'CREATOR.md', title: t('planning.creatorRulesTab'), exists: existing.has('CREATOR.md') }],
    ['setting/progress.md', { kind: 'file', path: 'setting/progress.md', title: t('planning.writingProgressTab'), exists: existing.has('setting/progress.md') }],
    [ideasPath, { kind: 'file', path: ideasPath, title: t('planning.ideas'), exists: Boolean(ideas) || existing.has(ideasPath) }],
    [LORE_TAB_PIN_KEY, { kind: 'lore', title: t('planning.loreSettings'), exists: true, pinKey: LORE_TAB_PIN_KEY, description: t('tab.loreTitle') }],
    ['setting/character-states.md', { kind: 'file', path: 'setting/character-states.md', title: t('planning.characterStates'), exists: existing.has('setting/character-states.md') }],
  ])
  if (latestPlan) known.set(CURRENT_CHAPTER_PLAN_PIN_KEY, { kind: 'file', path: latestPlan.path, title: t('planning.currentChapterPlan'), exists: true, pinKey: CURRENT_CHAPTER_PLAN_PIN_KEY })
  const planPaths = new Set(chapterPlans.map((plan) => plan.path))
  for (const path of paths) {
    const low = path.toLocaleLowerCase()
    if (!low.endsWith('.md') || low.startsWith('chapters/') || low.startsWith('interactive/') || low.startsWith('.nova/') || low.startsWith('.denova/') || planPaths.has(path)) continue
    const cur = known.get(path)
    known.set(path, cur ? { ...cur, exists: true } : { kind: 'file', path, title: (path.split('/').pop() || path).replace(/\.md$/i, '').replace(/[-_]+/g, ' '), exists: true })
  }
  return [...known.values()]
}

function readPinnedPaths(projectId: string) {
  if (!projectId) return DEFAULT_PINNED_PATHS
  const isStrings = (v: unknown): v is string[] => Array.isArray(v) && v.every((x) => typeof x === 'string')
  const withLore = (paths: string[]) => {
    if (paths.includes(LORE_TAB_PIN_KEY)) return paths
    const idx = paths.indexOf('ideas.md')
    const at = idx < 0 ? paths.length : idx + 1
    return [...paths.slice(0, at), LORE_TAB_PIN_KEY, ...paths.slice(at)]
  }
  try {
    const parsed = JSON.parse(window.localStorage.getItem(STORAGE_PREFIX + projectId) || 'null')
    if (parsed?.version === PINNED_STORAGE_VERSION && isStrings(parsed.paths)) return parsed.paths
    if (parsed?.version === 2 && isStrings(parsed.paths)) return withLore(parsed.paths)
    if (isStrings(parsed)) return parsed.length === LEGACY_DEFAULT_PINNED_PATHS.length && parsed.every((p, i) => p === LEGACY_DEFAULT_PINNED_PATHS[i]) ? DEFAULT_PINNED_PATHS : withLore(parsed)
  } catch { /* ignore */ }
  return DEFAULT_PINNED_PATHS
}
