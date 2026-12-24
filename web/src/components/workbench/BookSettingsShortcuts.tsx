import { useEffect, useId, useMemo, useState, type MouseEvent } from 'react'
import { DndContext, PointerSensor, closestCenter, useSensor, useSensors } from '@dnd-kit/core'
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
const LEGACY_DEFAULTS = ['setting/outline.md', 'CREATOR.md', 'setting/progress.md']
const LORE_TAB_PIN_KEY = '@lore-tab'
const DEFAULT_PINNED_PATHS = [...LEGACY_DEFAULTS, 'ideas.md', LORE_TAB_PIN_KEY, 'setting/character-states.md']
const CURRENT_CHAPTER_PLAN_PIN_KEY = '@current-chapter-plan'
const ICON_BTN_CLS = 'text-[var(--nova-text-faint)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] disabled:opacity-35'
const MISSING_BORDER_CLS = 'border-dashed border-[color-mix(in_srgb,var(--nova-warning)_45%,var(--nova-border))]'
const MISSING_ICON_CLS = 'h-3 w-3 text-[color-mix(in_srgb,var(--nova-warning)_68%,var(--nova-text-faint))]'

type BookSettingItem =
  | { kind: 'file'; path: string; title: string; exists: boolean; pinKey?: string }
  | { kind: 'lore'; title: string; exists: true; pinKey: typeof LORE_TAB_PIN_KEY; description: string }

const pinKeyOf = (item: BookSettingItem) => (item.kind === 'lore' ? item.pinKey : item.pinKey ?? item.path)
const isSelected = (item: BookSettingItem, selectedFile: string | null, loreTabActive: boolean) =>
  item.kind === 'lore' ? loreTabActive : item.exists && selectedFile === item.path

/** Project-level pinned book settings with dynamic file discovery and persisted order. */
export function BookSettingsShortcuts({
  projectId, tree, outline, ideas, chapterPlans, selectedFile, headerPinned, onSelectFile,
  onOpenLoreTab, loreTabActive = false, onToggleHeaderPinned, latestChapterAvailable = false,
  backToTopAvailable = false, onLocateLatestChapter, onBackToTop, handlers, onRequestCreate,
}: {
  projectId: string; tree: FileNode[]; outline?: DocumentPreview; ideas?: DocumentPreview; chapterPlans: DocumentPreview[]
  selectedFile: string | null; headerPinned: boolean; onSelectFile: (path: string) => void | Promise<void>
  onOpenLoreTab?: () => void | Promise<boolean | void>; loreTabActive?: boolean; onToggleHeaderPinned: () => void
  latestChapterAvailable?: boolean; backToTopAvailable?: boolean; onLocateLatestChapter?: () => void
  onBackToTop?: () => void; handlers: OutlineFileActionHandlers; onRequestCreate?: (item: { path: string; title: string }) => void
}) {
  const { t } = useTranslation()
  const [query, setQuery] = useState('')
  const [pinnedPaths, setPinnedPaths] = useState<string[]>(() => readPinnedPaths(projectId))
  const [missingItem, setMissingItem] = useState<BookSettingItem | null>(null)
  const headerPinnedSwitchId = useId()
  const sensors = useSensors(useSensor(PointerSensor, { activationConstraint: { distance: 6 } }))
  const candidates = useMemo(() => discoverBookSettings(tree, outline, ideas, chapterPlans, t), [chapterPlans, ideas, outline, t, tree])
  const byKey = new Map(candidates.map((item) => [pinKeyOf(item), item]))
  const visibleMissing = missingItem?.kind === 'file' && !byKey.get(pinKeyOf(missingItem))?.exists ? missingItem : null

  useEffect(() => { setPinnedPaths(readPinnedPaths(projectId)); setMissingItem(null) }, [projectId])
  useEffect(() => { if (projectId) window.localStorage.setItem(STORAGE_PREFIX + projectId, JSON.stringify({ version: PINNED_STORAGE_VERSION, paths: pinnedPaths })) }, [pinnedPaths, projectId])

  const pinnedItems = pinnedPaths.map((k) => byKey.get(k)).filter((x): x is BookSettingItem => Boolean(x))
  const ordered = [...pinnedItems, ...candidates.filter((i) => !pinnedPaths.includes(pinKeyOf(i)))]
  const q = query.trim().toLocaleLowerCase()
  const filtered = q ? ordered.filter((i) => `${i.title} ${i.kind === 'file' ? i.path : i.description}`.toLocaleLowerCase().includes(q)) : ordered
  const togglePinned = (path: string) => setPinnedPaths((cur) => (cur.includes(path) ? cur.filter((x) => x !== path) : [...cur, path]))
  const missingLabel = (item: BookSettingItem) => (item.kind === 'file' && !item.exists ? t('planning.bookSettingMissingTooltip', { title: item.title, path: item.path }) : undefined)

  const selectItem = (item: BookSettingItem, event?: MouseEvent<HTMLButtonElement>) => {
    if (item.kind === 'lore') { setMissingItem(null); void onOpenLoreTab?.(); return }
    if (!item.exists) { setMissingItem(item); return }
    setMissingItem(null)
    if (event?.altKey && handlers.onOpenInReference) { event.preventDefault(); handlers.onOpenInReference(item.path); return }
    void onSelectFile(item.path)
  }

  return (
    <section className="space-y-1.5">
      <div className="nova-book-settings-header-row flex items-center justify-between gap-2 px-1">
        <span className="shrink-0 whitespace-nowrap text-[11px] font-medium text-[var(--nova-text-faint)]">{t('planning.bookSettings')}</span>
        <div className="nova-book-settings-header-actions flex shrink-0 items-center gap-0.5">
          {onLocateLatestChapter && latestChapterAvailable && <TooltipIconButton label={t('planning.locateLatestChapter')} size="icon-sm" tooltipDelayMs={DEFAULT_TOOLTIP_DELAY_MS} tooltipSide="bottom" className={ICON_BTN_CLS} onClick={onLocateLatestChapter}><ArrowDownToLine className="h-3.5 w-3.5" /></TooltipIconButton>}
          {onBackToTop && <TooltipIconButton label={t('common.backToTop')} size="icon-sm" tooltipDelayMs={DEFAULT_TOOLTIP_DELAY_MS} tooltipSide="bottom" disabled={!backToTopAvailable} className={ICON_BTN_CLS} onClick={onBackToTop}><ArrowUp className="h-3.5 w-3.5" /></TooltipIconButton>}
          <Popover>
            <PopoverTrigger asChild>
              <Button variant="ghost" size="sm" className="h-7 gap-1 px-2 text-[10px] text-[var(--nova-text-faint)]" aria-label={t('planning.manageBookSettings')}>
                <Settings2 className="h-3 w-3" /><span className="nova-book-settings-manage-label">{t('planning.manageBookSettings')}</span>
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
                  <Input value={query} onChange={(e) => setQuery(e.target.value)} placeholder={t('planning.searchBookSettings')} className="h-8 pl-7 text-xs" />
                </div>
                <div className="max-h-72 space-y-1 overflow-y-auto pr-1">
                  <DndContext sensors={sensors} collisionDetection={closestCenter} onDragEnd={({ active, over }) => { if (over && active.id !== over.id) setPinnedPaths((cur) => { const from = cur.indexOf(String(active.id)), to = cur.indexOf(String(over.id)); return from < 0 || to < 0 ? cur : arrayMove(cur, from, to) }) }}>
                    <SortableContext items={pinnedPaths} strategy={verticalListSortingStrategy}>
                      {filtered.map((item) => (
                        <SortableSettingRow key={pinKeyOf(item)} item={item} pinned={pinnedPaths.includes(pinKeyOf(item))} selected={isSelected(item, selectedFile, loreTabActive)} missingAriaLabel={missingLabel(item)} onSelect={selectItem} onTogglePinned={togglePinned} />
                      ))}
                    </SortableContext>
                  </DndContext>
                  {filtered.length === 0 && <div className="py-4 text-center text-xs text-[var(--nova-text-faint)]">{t('planning.noMatchingBookSettings')}</div>}
                </div>
              </div>
            </PopoverContent>
          </Popover>
        </div>
      </div>

      {pinnedItems.length > 0 ? (
        <div data-testid="book-setting-shortcuts" className="grid grid-cols-[repeat(auto-fill,minmax(4rem,1fr))] gap-1">
          {pinnedItems.map((item) => {
            const key = pinKeyOf(item)
            const selected = isSelected(item, selectedFile, loreTabActive)
            const shortcut = (
              <button type="button" data-book-setting-state={item.exists ? 'ready' : 'missing'} aria-label={missingLabel(item)} onClick={(e) => selectItem(item, e)} className={`nova-nav-item relative w-full max-w-full px-2.5 py-1 text-center text-[11px] font-medium ${selected ? 'is-active' : item.exists ? 'bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]' : `border ${MISSING_BORDER_CLS} bg-[color-mix(in_srgb,var(--nova-warning-bg)_42%,var(--nova-surface-2))] text-[var(--nova-text-muted)] hover:border-[var(--nova-warning)] hover:bg-[var(--nova-warning-bg)]`}`}>
                <span className="flex items-center justify-center gap-1 truncate">{item.kind === 'lore' && <BookMarked aria-hidden="true" className="h-3 w-3 shrink-0 text-emerald-500" />}<span className="truncate">{item.title}</span></span>
                {!item.exists && <CircleDashed aria-hidden="true" className={`absolute right-1.5 top-1/2 -translate-y-1/2 ${MISSING_ICON_CLS}`} />}
              </button>
            )
            return item.kind === 'lore' ? <div key={key}>{shortcut}</div> : <OutlineFileActions key={key} path={item.path} showTrigger={false} {...(item.exists ? handlers : {})}>{shortcut}</OutlineFileActions>
          })}
        </div>
      ) : (
        <div className="rounded border border-dashed border-[var(--nova-border)] px-2 py-2 text-center text-[10px] text-[var(--nova-text-faint)]">{t('planning.noPinnedBookSettings')}</div>
      )}

      {visibleMissing && (
        <div role="status" className="rounded-[var(--nova-radius)] border border-[var(--nova-warning)]/25 bg-[var(--nova-warning-bg)] px-2.5 py-2">
          <div className="text-[11px] font-medium text-[var(--nova-warning)]">{t('planning.bookSettingMissingTitle', { title: visibleMissing.title })}</div>
          <div className="mt-0.5 text-[10px] leading-4 text-[var(--nova-text-muted)]">{t('planning.bookSettingMissingDescription', { path: visibleMissing.path })}</div>
          {onRequestCreate && <Button type="button" variant="ghost" size="xs" className="mt-1.5 h-6 gap-1 px-1.5 text-[10px] text-[var(--nova-warning)] hover:bg-[var(--nova-hover)]" onClick={() => onRequestCreate(visibleMissing)}><MessageCircle className="h-3 w-3" />{t('planning.bookSettingAskAgent')}</Button>}
        </div>
      )}
    </section>
  )
}

function SortableSettingRow({ item, pinned, selected, missingAriaLabel, onSelect, onTogglePinned }: {
  item: BookSettingItem; pinned: boolean; selected: boolean; missingAriaLabel?: string; onSelect: (item: BookSettingItem) => void; onTogglePinned: (path: string) => void
}) {
  const { t } = useTranslation()
  const key = pinKeyOf(item)
  const { attributes, listeners, setNodeRef, transform, transition, isDragging } = useSortable({ id: key, disabled: !pinned })
  return (
    <div ref={setNodeRef} style={{ transform: CSS.Transform.toString(transform), transition }} className={`flex items-center gap-1 rounded-md border px-1 py-1 ${selected ? 'border-[var(--nova-border)] bg-[var(--nova-active)]' : item.exists ? 'border-transparent bg-[var(--nova-surface)]' : `${MISSING_BORDER_CLS} bg-[color-mix(in_srgb,var(--nova-warning-bg)_32%,var(--nova-surface))]`} ${isDragging ? 'z-10 opacity-70 shadow-lg' : ''}`}>
      <button type="button" disabled={!pinned} aria-label={t('planning.reorderBookSetting', { title: item.title })} className="cursor-grab p-1 text-[var(--nova-text-faint)] disabled:cursor-default disabled:opacity-20" {...attributes} {...listeners}><GripVertical className="h-3.5 w-3.5" /></button>
      <button type="button" data-book-setting-state={item.exists ? 'ready' : 'missing'} aria-label={missingAriaLabel} className="min-w-0 flex-1 px-1 text-left" onClick={() => onSelect(item)}>
        <span className="flex items-center gap-1 truncate text-xs text-[var(--nova-text)]">{item.kind === 'lore' && <BookMarked aria-hidden="true" className="h-3 w-3 shrink-0 text-emerald-500" />}<span className="truncate">{item.title}</span></span>
        <span className="flex min-w-0 items-center gap-1 truncate text-[10px] text-[var(--nova-text-faint)]">{!item.exists && <CircleDashed aria-hidden="true" className={`shrink-0 ${MISSING_ICON_CLS}`} />}<span className="truncate">{item.kind === 'file' ? item.path : item.description}</span></span>
      </button>
      <button type="button" aria-label={t(pinned ? 'planning.unpinBookSetting' : 'planning.pinBookSetting', { title: item.title })} className="rounded p-1.5 text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]" onClick={() => onTogglePinned(key)}>{pinned ? <PinOff className="h-3.5 w-3.5" /> : <Pin className="h-3.5 w-3.5" />}</button>
    </div>
  )
}

function discoverBookSettings(tree: FileNode[], outline: DocumentPreview | undefined, ideas: DocumentPreview | undefined, chapterPlans: DocumentPreview[], t: (key: string) => string): BookSettingItem[] {
  const paths = flattenFileTree(tree), existing = new Set(paths)
  const fileEntry = (path: string, key: string, exists = existing.has(path)): [string, BookSettingItem] => [path, { kind: 'file', path, title: t(key), exists }]
  const outlinePath = outline?.path ?? 'setting/outline.md', ideasPath = ideas?.path ?? 'ideas.md'
  const known = new Map<string, BookSettingItem>([
    fileEntry(outlinePath, 'planning.outlineTab', Boolean(outline) || existing.has(outlinePath)),
    fileEntry('CREATOR.md', 'planning.creatorRulesTab'),
    fileEntry('setting/progress.md', 'planning.writingProgressTab'),
    fileEntry(ideasPath, 'planning.ideas', Boolean(ideas) || existing.has(ideasPath)),
    [LORE_TAB_PIN_KEY, { kind: 'lore', title: t('planning.loreSettings'), exists: true, pinKey: LORE_TAB_PIN_KEY, description: t('tab.loreTitle') }],
    fileEntry('setting/character-states.md', 'planning.characterStates'),
  ])
  const latestPlan = chapterPlans.at(-1)
  if (latestPlan) known.set(CURRENT_CHAPTER_PLAN_PIN_KEY, { kind: 'file', path: latestPlan.path, title: t('planning.currentChapterPlan'), exists: true, pinKey: CURRENT_CHAPTER_PLAN_PIN_KEY })
  const planPaths = new Set(chapterPlans.map((p) => p.path))
  for (const path of paths) {
    const low = path.toLocaleLowerCase()
    if (!low.endsWith('.md') || /^(?:chapters|interactive|\.nova|\.denova)\//.test(low) || planPaths.has(path)) continue
    const cur = known.get(path)
    known.set(path, cur ? { ...cur, exists: true } : { kind: 'file', path, title: (path.split('/').pop() || path).replace(/\.md$/i, '').replace(/[-_]+/g, ' '), exists: true })
  }
  return [...known.values()]
}

function readPinnedPaths(projectId: string) {
  if (!projectId) return DEFAULT_PINNED_PATHS
  const isStrings = (v: unknown): v is string[] => Array.isArray(v) && v.every((x) => typeof x === 'string')
  const withLore = (paths: string[]) => { if (paths.includes(LORE_TAB_PIN_KEY)) return paths; const at = paths.indexOf('ideas.md'); return at < 0 ? [...paths, LORE_TAB_PIN_KEY] : [...paths.slice(0, at + 1), LORE_TAB_PIN_KEY, ...paths.slice(at + 1)] }
  try {
    const parsed = JSON.parse(window.localStorage.getItem(STORAGE_PREFIX + projectId) || 'null')
    if (parsed?.version === PINNED_STORAGE_VERSION && isStrings(parsed.paths)) return parsed.paths
    if (parsed?.version === 2 && isStrings(parsed.paths)) return withLore(parsed.paths)
    if (isStrings(parsed)) return parsed.length === LEGACY_DEFAULTS.length && parsed.every((p, i) => p === LEGACY_DEFAULTS[i]) ? DEFAULT_PINNED_PATHS : withLore(parsed)
  } catch { /* ignore */ }
  return DEFAULT_PINNED_PATHS
}
