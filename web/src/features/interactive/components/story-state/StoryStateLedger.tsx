import { createContext, memo, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type ReactElement, type ReactNode, type RefObject } from 'react'
import { motion, useReducedMotionConfig } from 'motion/react'
import { AlignLeft, AlertCircle, Archive, ArrowUpRight, BookUser, Check, ChevronDown, ChevronUp, CircleCheck, Gauge, Globe2, LayoutDashboard, Loader2, Package, SlidersHorizontal, Sparkle, Sparkles, Tag } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useToolNavigation } from '@/components/Chat/tool-navigation'
import { ImagePreviewDialog } from '@/components/common/ImagePreviewDialog'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia } from '@/components/ui/empty'
import { Progress } from '@/components/ui/progress'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { MaterialImage } from '@/features/lore/MaterialImage'
import { useMotionIntensity } from '@/features/motion/motion-preferences'
import { novaEase } from '@/features/motion/motion-tokens'
import { useIsMobile } from '@/hooks/useIsMobile'
import { loreImageURL } from '@/lib/api-client/lore'
import type { LoreItem } from '@/lib/api-client/types'
import { cn } from '@/lib/utils'
import { isRecord, truncateText } from '../../story-helpers'
import type { ActorStateSchemaSnapshot, Snapshot, StoryProtagonist } from '../../types'
import {
  actorFieldEntries, actorName, actorTemplate, actorTraits, applyStoryStateLayout, buildLedgerGroups,
  buildStoryStateModel, changeFieldLabel, classifyStateChange, humanizeStateKey, readStoryStateLayouts,
  resolveNumberMeter, splitLedgerGroupsForPreview, writeStoryStateTemplateLayout,
  type ActorArchiveEntry, type ActorStateEntry, type ClassifiedStateChange, type LedgerFieldEntry,
  type LedgerFieldGroup, type LedgerFieldItem, type StoryStateChange, type StoryStateLayouts,
  type StoryStateTemplateLayout,
} from './model'
import { StateLayoutEditor } from './StateLayoutEditor'

export const STORY_STATE_DISPLAY_STORAGE_KEY = 'nova.interactive.storyStateDisplay.v1'
export type StoryStateDisplayPreference = 'preview' | 'expanded' | 'collapsed' | 'director-only'
export const DEFAULT_STORY_STATE_DISPLAY: StoryStateDisplayPreference = 'preview'
/** Reads current project Lore; never merges library content into story state. */
export interface ActorLoreContext { projectId: string; items: readonly LoreItem[]; protagonist?: StoryProtagonist; onOpenItem?: (id: string) => void }

type StoryStatePanelMode = 'collapsed' | 'preview' | 'expanded'
interface StateLedgerPresentation { id: string; name: string; templateId: string; groups: LedgerFieldGroup[]; traits: ReturnType<typeof actorTraits> }

const DISPLAY_OPTIONS: StoryStateDisplayPreference[] = ['preview', 'expanded', 'collapsed', 'director-only']
const WORLD_STATE_TAB = '__world_state__'
const PANEL_MODE_BY_PREF: Record<StoryStateDisplayPreference, StoryStatePanelMode> = {
  preview: 'preview', expanded: 'expanded', collapsed: 'collapsed', 'director-only': 'collapsed',
}
const GROUP_ICONS: Record<string, typeof Gauge> = { overview: Gauge, holdings: Package, details: AlignLeft }
const ActorNamesContext = createContext<ReadonlyMap<string, string>>(new Map())
const fmtNum = (v: number) => (Number.isInteger(v) ? String(v) : String(Number(v.toFixed(2))))

export function readStoryStateDisplayPreference(): StoryStateDisplayPreference {
  if (typeof window === 'undefined') return DEFAULT_STORY_STATE_DISPLAY
  try {
    const v = window.localStorage.getItem(STORY_STATE_DISPLAY_STORAGE_KEY)
    return DISPLAY_OPTIONS.includes(v as StoryStateDisplayPreference) ? (v as StoryStateDisplayPreference) : v === 'visible' ? 'expanded' : DEFAULT_STORY_STATE_DISPLAY
  } catch (error) {
    console.warn('[interactive-story-state] failed to read display preference', { key: STORY_STATE_DISPLAY_STORAGE_KEY, error })
    return DEFAULT_STORY_STATE_DISPLAY
  }
}

export function writeStoryStateDisplayPreference(value: StoryStateDisplayPreference) {
  try { window.localStorage.setItem(STORY_STATE_DISPLAY_STORAGE_KEY, value) }
  catch (error) { console.warn('[interactive-story-state] failed to persist display preference', { key: STORY_STATE_DISPLAY_STORAGE_KEY, value, error }) }
}

export function ActorReferenceProvider({ actors, children }: { actors: ActorStateEntry[]; children: ReactNode }) {
  const names = useMemo(() => new Map(actors.map(([id, actor]) => [id, actorName(id, actor)])), [actors])
  return <ActorNamesContext.Provider value={names}>{children}</ActorNamesContext.Provider>
}

export function StateDisplayPreferenceMenu({ value, onChange, onCustomizeLayout, compact = false }: {
  value: StoryStateDisplayPreference; onChange: (value: StoryStateDisplayPreference) => void; onCustomizeLayout?: () => void; compact?: boolean
}) {
  const { t } = useTranslation()
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button type="button" variant="ghost" size={compact ? 'icon-sm' : 'sm'} aria-label={t('storyStage.state.displayPreference')}>
          <SlidersHorizontal data-icon="inline-start" />{compact ? null : <span>{t(`storyStage.state.display.${value}`)}</span>}
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-60">
        <DropdownMenuGroup>
          {DISPLAY_OPTIONS.map((option) => (
            <DropdownMenuItem key={option} onSelect={() => onChange(option)} className="grid cursor-pointer grid-cols-[16px_minmax(0,1fr)] items-start gap-2 px-2 py-2">
              <Check className={cn('mt-0.5 text-muted-foreground', option !== value && 'opacity-0')} />
              <span className="min-w-0">
                <span className="block text-xs font-medium">{t(`storyStage.state.display.${option}`)}</span>
                <span className="mt-0.5 block text-[10px] leading-4 text-muted-foreground">{t(`storyStage.state.display.${option}.hint`)}</span>
              </span>
            </DropdownMenuItem>
          ))}
        </DropdownMenuGroup>
        {onCustomizeLayout ? (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuItem onSelect={onCustomizeLayout} className="cursor-pointer gap-2 px-2 py-2">
              <LayoutDashboard className="text-muted-foreground" /><span className="text-xs font-medium">{t('storyStage.state.layout.customize')}</span>
            </DropdownMenuItem>
          </>
        ) : null}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function formatChangeText(c: ClassifiedStateChange, actorNames: ReadonlyMap<string, string>, t: ReturnType<typeof useTranslation>['t'], maxLen: number, emptyFallbackKey: string) {
  if (c.kind === 'delta' && c.delta !== null) return c.delta >= 0 ? `+${fmtNum(c.delta)}` : fmtNum(c.delta)
  if (c.kind === 'added' || c.kind === 'removed') {
    const label = c.text ? truncateText(actorNames.get(c.text) ?? c.text, maxLen) : ''
    return label ? `${c.kind === 'added' ? '+' : '−'}${label}` : t(emptyFallbackKey)
  }
  return t(`storyStage.state.change.${c.kind}`)
}

export function ChangesSummary({ changes, actors, schema, standalone = false }: {
  changes: StoryStateChange[]; actors: ActorStateEntry[]; schema?: ActorStateSchemaSnapshot; standalone?: boolean
}) {
  const { t } = useTranslation()
  const actorNames = useContext(ActorNamesContext)
  if (!changes.length) return null
  const items = changes.map((c) => ({ id: c.id, label: changeFieldLabel(c, actors, schema), change: classifyStateChange(c, true) }))
  const visible = items.slice(0, 4), hiddenCount = items.length - visible.length
  return (
    <div className="story-state-ledger__summary" data-standalone={standalone || undefined} aria-label={t('storyStage.state.changesTitle', { count: changes.length })}>
      <span className="story-state-ledger__summary-title"><Sparkle aria-hidden="true" className="size-3" />{t('storyStage.state.changesTitle', { count: changes.length })}</span>
      <span className="min-w-0 truncate">
        {visible.map(({ id, label, change }, i) => {
          const toneCls = change.tone === 'positive' ? 'text-[var(--story-state-positive)]' : change.tone === 'negative' ? 'text-[var(--story-state-negative)]' : 'text-[var(--nova-text-faint)]'
          const txt = change.kind === 'delta' && change.delta !== null ? (change.delta >= 0 ? `+${change.delta}` : String(change.delta)) : formatChangeText(change, actorNames, t, 10, `storyStage.state.change.${change.kind}`)
          return (
            <span key={id}>
              {i > 0 ? <span className="text-[var(--nova-text-faint)]"> · </span> : null}
              <span className="text-[var(--nova-text-muted)]">{label}</span>{' '}
              <span className={cn(change.kind === 'delta' && 'font-mono tabular-nums', toneCls)}>{txt}</span>
            </span>
          )
        })}
        {hiddenCount > 0 ? <span className="text-[var(--nova-text-faint)]"> · {t('storyStage.state.changesMore', { count: hiddenCount })}</span> : null}
      </span>
    </div>
  )
}

function FieldChangeChip({ change }: { change: ClassifiedStateChange | null }) {
  const { t } = useTranslation()
  const actorNames = useContext(ActorNamesContext)
  if (!change || (change.kind !== 'delta' && change.kind !== 'added' && change.kind !== 'removed' && change.kind !== 'cleared')) return null
  if (change.kind === 'delta' && change.delta === null) return null
  const text = change.kind === 'added' || change.kind === 'removed'
    ? `${change.kind === 'added' ? '+' : '−'}${change.text ? truncateText(actorNames.get(change.text) ?? change.text, 16) : t('storyStage.state.change.oneItem')}`
    : formatChangeText(change, actorNames, t, 16, 'storyStage.state.change.oneItem')
  return <span className={cn('story-state-ledger__change-chip', `story-state-ledger__change-chip--${change.kind === 'cleared' ? 'neutral' : change.tone}`)}>{text}</span>
}

function LedgerFieldView({ item }: { item: LedgerFieldItem }) {
  const { t } = useTranslation()
  const actorNames = useContext(ActorNamesContext)
  const [expanded, setExpanded] = useState(false)
  const { label, value, renderer, change, field, capacity } = item

  if (renderer === 'stat') {
    const numVal = typeof value === 'number' ? value : 0, min = field?.min ?? 0, max = capacity ?? field?.max ?? 100
    const meter = field ? resolveNumberMeter(field, numVal, capacity) : null
    const signed = meter !== null && meter.tone !== 'standard'
    const valueLabel = capacity !== undefined || (meter && !signed) ? `${fmtNum(numVal)} / ${fmtNum(max)}` : fmtNum(numVal)
    const ariaLabel = t('storyStage.state.metricProgress', { label, value: fmtNum(numVal), min: fmtNum(min), max: fmtNum(max) })
    return (
      <section aria-label={label} data-ledger-field data-renderer={renderer} data-change-tone={change?.tone} className="story-state-ledger__field">
        <div className="mb-1 flex min-w-0 items-baseline justify-between gap-2">
          <h4 className="story-state-ledger__field-label">{label}</h4>
          <span className="flex shrink-0 items-baseline gap-1.5"><FieldChangeChip change={change} /><span className="font-mono text-[11px] font-semibold tabular-nums text-[var(--nova-text)]">{valueLabel}</span></span>
        </div>
        {!meter ? null : signed ? (
          <div role="meter" aria-label={ariaLabel} aria-valuemin={min} aria-valuemax={max} aria-valuenow={numVal} aria-valuetext={valueLabel} className="relative h-1.5 overflow-hidden rounded-full bg-[var(--nova-surface-3)]">
            <span className={cn('absolute inset-y-0 left-0 rounded-full transition-[width] duration-300 motion-reduce:transition-none', meter.tone === 'negative' ? 'bg-[var(--story-state-negative)]' : 'bg-[var(--story-state-positive)]')} style={{ width: `${meter.widthPercent}%` }} aria-hidden="true" />
          </div>
        ) : <Progress value={meter.widthPercent} aria-label={ariaLabel} aria-valuetext={valueLabel} className="story-state-ledger__metric-progress h-1.5" />}
      </section>
    )
  }

  let body: ReactNode
  if (renderer === 'inline') {
    body = value === null || value === undefined || value === '' ? <span className="text-xs text-[var(--nova-text-faint)]">—</span>
      : typeof value === 'boolean' ? <span className="inline-flex items-center gap-1.5 text-xs text-[var(--nova-text)]"><span className={cn('size-1.5 rounded-full', value ? 'bg-[var(--nova-success)]' : 'bg-[var(--nova-text-faint)]')} />{value ? t('common.yes') : t('common.no')}</span>
      : typeof value === 'number' ? <span className="font-mono text-xs tabular-nums text-[var(--nova-text)]">{fmtNum(value)}</span>
      : <span className="break-words text-xs leading-5 text-[var(--nova-text)] [overflow-wrap:anywhere]">{String(value)}</span>
  } else if (renderer === 'block') {
    const text = typeof value === 'string' ? value : value == null ? '' : String(value)
    body = !text.trim() ? <span className="text-xs text-[var(--nova-text-faint)]">—</span> : (
      <div>
        <p className={cn('story-state-ledger__block-text', text.length > 300 && !expanded && 'story-state-ledger__block-text--clamped')}>{text}</p>
        {text.length > 300 ? <button type="button" className="mt-0.5 text-[11px] text-[var(--nova-text-faint)] transition-colors hover:text-[var(--nova-text)]" onClick={() => setExpanded((v) => !v)}>{expanded ? t('storyStage.state.collapseField') : t('common.expand')}</button> : null}
      </div>
    )
  } else if (renderer === 'list') {
    body = !Array.isArray(value) || !value.length ? <span className="text-xs text-[var(--nova-text-faint)]">{t('directorPanel.stateValue.empty')}</span> : (
      <ul className="story-state-ledger__item-list">
        {value.map((el, i) => {
          const displayed = typeof el === 'string' ? actorNames.get(el) ?? el : el
          return <li key={i} className="story-state-ledger__item-row">{displayed === null ? '—' : typeof displayed === 'object' ? JSON.stringify(displayed) : String(displayed)}</li>
        })}
      </ul>
    )
  } else if (Array.isArray(value)) {
    const items = value.filter(isRecord)
    body = items.length ? <div className="flex flex-col gap-2">{items.slice(0, 8).map((el, i) => <NestedObjectList key={i} value={el} depth={0} />)}</div> : <span className="text-xs text-[var(--nova-text-faint)]">{t('directorPanel.stateValue.empty')}</span>
  } else {
    body = isRecord(value) && Object.keys(value).length ? <NestedObjectList value={value} depth={0} /> : <span className="text-xs text-[var(--nova-text-faint)]">{t('directorPanel.stateValue.empty')}</span>
  }

  return (
    <section aria-label={label} data-ledger-field data-renderer={renderer} data-change-tone={change?.tone} className="story-state-ledger__field">
      <div className="mb-0.5 flex min-w-0 items-baseline justify-between gap-2">
        <h4 className="story-state-ledger__field-label">{label}</h4>
        <FieldChangeChip change={change} />
      </div>
      {body}
    </section>
  )
}

function ObjectValue({ value, depth = 0 }: { value: unknown; depth?: number }) {
  const actorNames = useContext(ActorNamesContext)
  if (value === null || value === undefined || value === '') return <span className="text-[var(--nova-text-faint)]">—</span>
  if (typeof value === 'boolean') return <span>{value ? '✓' : '—'}</span>
  if (typeof value === 'number') return <span className="font-mono tabular-nums">{fmtNum(value)}</span>
  if (typeof value === 'string') return <span className="break-words [overflow-wrap:anywhere]">{actorNames.get(value) ?? value}</span>
  if (Array.isArray(value)) return value.length ? <ul className="story-state-ledger__object-value-list">{value.slice(0, 8).map((el, i) => <li key={i} className="story-state-ledger__object-value-item"><ObjectValue value={el} depth={depth + 1} /></li>)}</ul> : <span className="text-[var(--nova-text-faint)]">—</span>
  if (isRecord(value)) return depth >= 3 ? <span className="text-[var(--nova-text-faint)]">…</span> : <NestedObjectList value={value} depth={depth} />
  return <span>{String(value)}</span>
}

function NestedObjectList({ value, depth }: { value: Record<string, unknown>; depth: number }) {
  const actorNames = useContext(ActorNamesContext)
  const entries = Object.entries(value).filter(([, item]) => item !== undefined)
  if (!entries.length) return <span className="text-[var(--nova-text-faint)]">—</span>
  return (
    <ul className={cn('story-state-ledger__nested-object-list', depth > 0 && 'story-state-ledger__nested-object-list--nested')} data-depth={depth}>
      {entries.slice(0, 20).map(([key, item]) => (
        <li key={key} className={cn('story-state-ledger__nested-object-item', (Array.isArray(item) || isRecord(item)) && 'story-state-ledger__nested-object-item--branch')}>
          <span className="story-state-ledger__nested-object-key">{actorNames.get(key) ?? humanizeStateKey(key)}:</span>
          <div className="story-state-ledger__nested-object-value"><ObjectValue value={item} depth={depth + 1} /></div>
        </li>
      ))}
    </ul>
  )
}

export function StateDetailsDialog({ projectId, loreItems = [], protagonist, snapshot, stateError, trigger }: {
  projectId?: string; loreItems?: LoreItem[]; protagonist?: StoryProtagonist; snapshot: Snapshot | null; stateError?: string; trigger?: ReactElement
}) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const navigation = useToolNavigation()
  const model = useMemo(() => buildStoryStateModel(snapshot), [snapshot])
  const summary = t('directorPanel.overview.state.summary', { actors: model.actors.length, world: model.worldFacts.length })
  const error = snapshot?.current_turn?.state_error || stateError
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        {trigger ?? (
          <Button type="button" variant="outline" className="h-auto w-full justify-start gap-3 px-3 py-3 text-left whitespace-normal">
            <Gauge data-icon="inline-start" />
            <span className="min-w-0 flex-1">
              <span className="block text-xs font-semibold">{t('directorPanel.overview.state.title')}</span>
              <span className="mt-0.5 block truncate text-[10px] font-normal text-muted-foreground">{summary}</span>
            </span>
            <ArrowUpRight data-icon="inline-end" />
          </Button>
        )}
      </DialogTrigger>
      <DialogContent className="director-console grid max-h-[85dvh] w-[calc(100vw-2rem)] max-w-6xl grid-rows-[auto_minmax(0,1fr)] gap-0 overflow-hidden bg-[var(--director-canvas)] p-0 text-[var(--nova-text)] max-sm:w-[calc(100vw-1rem)] max-md:max-h-[85dvh] max-md:overflow-hidden">
        <DialogHeader className="border-b border-[var(--nova-border)] bg-[var(--director-panel)] px-4 py-3 pr-12 text-left">
          <div className="flex min-w-0 items-baseline gap-2">
            <DialogTitle className="text-sm">{t('directorPanel.overview.state.dialogTitle')}</DialogTitle>
            <span className="truncate text-[11px] text-[var(--nova-text-faint)]">{t('storyStage.state.changesTitle', { count: model.changes.length })}</span>
          </div>
          <DialogDescription className="text-[11px] text-[var(--nova-text-faint)]">{t('directorPanel.overview.state.dialogDescription', { summary })}</DialogDescription>
        </DialogHeader>
        <div className="flex min-h-0 flex-col p-3">
          {error ? <InlineErrorNotice className="mb-3 shrink-0" message={error} /> : null}
          <StoryStateDetails snapshot={snapshot} actorLore={projectId ? { projectId, items: loreItems, protagonist, onOpenItem: navigation ? (id) => { setOpen(false); navigation.open({ kind: 'lore_item', id }) } : undefined } : undefined} />
        </div>
      </DialogContent>
    </Dialog>
  )
}

export const StoryStateLedger = memo(function StoryStateLedger({ snapshot, animateEntrance = false, displayPreference, onDisplayPreferenceChange, detailsAction, actorLore }: {
  snapshot: Snapshot | null; animateEntrance?: boolean; displayPreference: StoryStateDisplayPreference
  onDisplayPreferenceChange: (value: StoryStateDisplayPreference) => void; detailsAction?: ReactNode; actorLore?: ActorLoreContext
}) {
  const { t } = useTranslation()
  const reducedMotion = useReducedMotionConfig()
  const motionDisabled = useMotionIntensity() === 'off'
  const isMobile = useIsMobile()
  const data = useStoryStateLedgerData(snapshot)
  const [layoutState, setLayoutState] = useState<{ storyId: string; layouts: StoryStateLayouts }>(() => ({ storyId: data.storyId, layouts: readStoryStateLayouts(data.storyId) }))
  const [layoutEditorOpen, setLayoutEditorOpen] = useState(false)
  const turnKey = `${snapshot?.story_id || ''}:${snapshot?.branch_id || ''}:${snapshot?.current_turn?.id || ''}`
  const floorRef = useRef<HTMLDivElement>(null)
  const [panelMode, setPanelMode] = useState<StoryStatePanelMode>(isMobile ? 'collapsed' : PANEL_MODE_BY_PREF[displayPreference])
  const layouts = layoutState.storyId === data.storyId ? layoutState.layouts : {}
  const selectedLedger = data.selectedTab === WORLD_STATE_TAB ? data.worldLedger : data.actorLedgers.find((l) => l.id === data.selectedTab)

  useEffect(() => setPanelMode(isMobile ? 'collapsed' : PANEL_MODE_BY_PREF[displayPreference]), [displayPreference, turnKey, isMobile])
  useEffect(() => { setLayoutState({ storyId: data.storyId, layouts: readStoryStateLayouts(data.storyId) }); setLayoutEditorOpen(false) }, [data.storyId])

  if (!data.model.hasState || displayPreference === 'director-only') return null
  const collapsed = panelMode === 'collapsed'
  const status = snapshot?.current_turn?.state_status
  const statusLabel = stateStatusLabel(snapshot, data.model.changes.length, t)
  const toggleLabel = t(collapsed ? 'storyStage.state.expand' : 'storyStage.state.collapse')
  const badge = status === 'pending'
    ? { label: 'storyStage.state.syncingShort', cls: 'bg-[var(--story-state-pending-soft)] text-[var(--story-state-pending)]', icon: <Loader2 aria-hidden="true" className="size-3.5 animate-spin motion-reduce:animate-none" /> }
    : status === 'failed'
      ? { label: 'storyStage.state.failedShort', cls: 'bg-[var(--story-state-negative-soft)] text-[var(--story-state-negative)]', icon: <AlertCircle aria-hidden="true" className="size-3.5" /> }
      : { label: 'storyStage.state.readyShort', cls: 'bg-[var(--story-state-positive-soft)] text-[var(--story-state-positive)]', icon: <CircleCheck aria-hidden="true" className="size-3.5" /> }
  const statusIcon = <span aria-label={t(badge.label)} className={`flex size-6 shrink-0 items-center justify-center rounded-lg ${badge.cls}`}>{badge.icon}</span>

  return (
    <ActorReferenceProvider actors={data.allActors}>
      <Collapsible open={!collapsed} onOpenChange={(nextOpen) => setPanelMode(nextOpen ? 'preview' : 'collapsed')} asChild>
        <motion.section
          initial={animateEntrance && !motionDisabled ? { opacity: 0, y: reducedMotion ? 0 : 12 } : false}
          animate={{ opacity: 1, y: 0 }} transition={{ duration: motionDisabled ? 0 : reducedMotion ? 0.18 : 0.32, ease: 'easeOut' }}
          aria-label={t('storyStage.state.current')} data-state-panel-mode={panelMode} data-nova-after-content-sticky-root
          className="story-state-ledger mt-3 overflow-clip rounded-xl border border-[var(--nova-border)] bg-[var(--story-state-canvas)]"
        >
          <StateEntityPanels
            data={data} layouts={layouts} actorLore={actorLore} panelMode={panelMode} onPanelModeChange={setPanelMode}
            floorRef={floorRef} turnKey={turnKey}
            header={
              <header data-nova-chat-after-content-reveal className="flex h-10 min-w-0 items-center gap-2 px-2.5">
                {isMobile ? (
                  <CollapsibleTrigger asChild>
                    <button type="button" className="flex min-w-0 flex-1 items-center gap-2 text-left" aria-label={toggleLabel}>
                      {statusIcon}
                      <span className="min-w-0 flex-1"><span className="block text-sm font-semibold">{t('storyStage.state.current')}</span><span className="block truncate text-xs text-muted-foreground">{statusLabel}</span></span>
                      {collapsed ? <ChevronDown className="size-4 shrink-0" /> : <ChevronUp className="size-4 shrink-0" />}
                    </button>
                  </CollapsibleTrigger>
                ) : (
                  <>
                    {statusIcon}
                    <div className="flex min-w-0 flex-1 items-baseline gap-2">
                      <h2 className="shrink-0 text-[13px] font-semibold tracking-tight text-[var(--nova-text)]">{t('storyStage.state.current')}</h2>
                      <p className="min-w-0 truncate text-[11px] text-[var(--nova-text-faint)]">{statusLabel}</p>
                    </div>
                  </>
                )}
                {isMobile
                  ? selectedLedger?.groups.length ? <Button type="button" variant="ghost" size="icon-sm" aria-label={t('storyStage.state.layout.customize')} onClick={() => setLayoutEditorOpen(true)}><LayoutDashboard /></Button> : null
                  : <StateDisplayPreferenceMenu value={displayPreference} onChange={onDisplayPreferenceChange} onCustomizeLayout={selectedLedger?.groups.length ? () => setLayoutEditorOpen(true) : undefined} compact />}
                {detailsAction}
                {!isMobile && (
                  <CollapsibleTrigger asChild>
                    <Button type="button" variant="ghost" size="icon-sm" className="story-state-ledger__action" aria-label={toggleLabel}>
                      {collapsed ? <ChevronDown data-icon="inline-start" /> : <ChevronUp data-icon="inline-start" />}
                    </Button>
                  </CollapsibleTrigger>
                )}
              </header>
            }
          />
          {selectedLedger && (
            <StateLayoutEditor
              open={layoutEditorOpen} title={selectedLedger.id === WORLD_STATE_TAB ? t('storyStage.state.world') : selectedLedger.name}
              groups={selectedLedger.groups} value={layouts[selectedLedger.templateId]} onOpenChange={setLayoutEditorOpen}
              onChange={(layout) => { setLayoutState({ storyId: data.storyId, layouts: { ...layouts, [selectedLedger.templateId]: layout } }); writeStoryStateTemplateLayout(data.storyId, selectedLedger.templateId, layout) }}
              onReset={() => { const next = { ...layouts }; delete next[selectedLedger.templateId]; setLayoutState({ storyId: data.storyId, layouts: next }); writeStoryStateTemplateLayout(data.storyId, selectedLedger.templateId, null) }}
            />
          )}
        </motion.section>
      </Collapsible>
      <div ref={floorRef} aria-hidden="true" className="pointer-events-none shrink-0" />
    </ActorReferenceProvider>
  )
})

export function StoryStateDetails({ snapshot, actorLore }: { snapshot: Snapshot | null; actorLore?: ActorLoreContext }) {
  const { t } = useTranslation()
  const data = useStoryStateLedgerData(snapshot)
  const layouts = useMemo(() => readStoryStateLayouts(data.storyId), [data.storyId])
  const [panelMode, setPanelMode] = useState<StoryStatePanelMode>('expanded')
  useEffect(() => setPanelMode('expanded'), [data.storyId])

  if (!data.model.hasState) return <Empty className="min-h-20"><EmptyHeader><EmptyMedia variant="icon"><Sparkles /></EmptyMedia><EmptyDescription>{t('directorPanel.stateEmpty')}</EmptyDescription></EmptyHeader></Empty>
  return (
    <ActorReferenceProvider actors={data.allActors}>
      <Collapsible open asChild>
        <section className="story-state-ledger flex min-h-0 flex-col overflow-hidden rounded-xl border border-[var(--nova-border)] bg-[var(--story-state-canvas)]">
          <StateEntityPanels data={data} layouts={layouts} panelMode={panelMode === 'expanded' ? 'expanded' : 'preview'} actorLore={actorLore} presentation="details" onPanelModeChange={setPanelMode} />
        </section>
      </Collapsible>
    </ActorReferenceProvider>
  )
}

function useStoryStateLedgerData(snapshot: Snapshot | null) {
  const model = useMemo(() => buildStoryStateModel(snapshot), [snapshot])
  const actorLedgers = useMemo(() => model.actors.map(([actorId, actor]) => {
    const template = actorTemplate(actor, snapshot?.actor_state_schema)
    const entries: LedgerFieldEntry[] = actorFieldEntries(actor, template?.fields).map(({ field, value }) => ({
      id: field.id || field.path || field.name, label: field.name, field, value: value ?? field.default ?? null,
    }))
    const rawTid = typeof actor.template_id === 'string' ? actor.template_id.trim() : ''
    return {
      id: actorId, name: actorName(actorId, actor), templateId: template?.id || rawTid || `actor:${actorId}`,
      groups: buildLedgerGroups(entries, model.changes.filter((c) => c.actorId === actorId)), traits: actorTraits(actor),
    }
  }), [model.actors, model.changes, snapshot])
  const worldLedger = useMemo<StateLedgerPresentation>(() => ({
    id: WORLD_STATE_TAB, name: 'world', templateId: WORLD_STATE_TAB, traits: [],
    groups: buildLedgerGroups(
      model.worldFacts.flatMap(([key, value]) => isRecord(value) ? Object.entries(value).map(([nk, nv]) => ({ id: `${key}.${nk}`, label: humanizeStateKey(nk), value: nv })) : [{ id: key, label: humanizeStateKey(key), value }]),
      model.changes.filter((c) => !c.actorId),
    ),
  }), [model.changes, model.worldFacts])
  const allActors = useMemo<ActorStateEntry[]>(() => [...model.actors, ...model.archivedActors.map((e): ActorStateEntry => [e.actorId, { name: e.name, template_id: e.templateId }])], [model.actors, model.archivedActors])
  const actorTabs = useMemo(() => actorLedgers.map(({ id, name }) => ({ id, name })), [actorLedgers])
  const hasWorldFacts = model.worldFacts.length > 0
  const [selectedTab, setSelectedTab] = useState(actorTabs[0]?.id || WORLD_STATE_TAB)
  useEffect(() => {
    if ((selectedTab === WORLD_STATE_TAB && hasWorldFacts) || actorTabs.some(({ id }) => id === selectedTab)) return
    setSelectedTab(actorTabs[0]?.id || WORLD_STATE_TAB)
  }, [actorTabs, hasWorldFacts, selectedTab])
  return { model, actorLedgers, worldLedger, allActors, actorTabs, hasWorldFacts, storyId: snapshot?.story_id || '', selectedTab, setSelectedTab }
}

function findScrollContainer(el: HTMLElement): HTMLElement | null {
  let cur = el.parentElement
  while (cur) {
    const overflowY = getComputedStyle(cur).overflowY
    if (overflowY === 'auto' || overflowY === 'scroll' || overflowY === 'overlay') return cur
    cur = cur.parentElement
  }
  return null
}

function measureNaturalScrollContentHeight(scroller: HTMLElement, floorEl: HTMLElement, currentFloorPx: number): number {
  const anchorEl = scroller.querySelector<HTMLElement>('[data-nova-chat-bottom-spacer]') ?? floorEl
  const bottomInScroller = anchorEl.getBoundingClientRect().bottom - scroller.getBoundingClientRect().top + scroller.scrollTop
  return Math.max(0, bottomInScroller - currentFloorPx)
}

function StateEntityPanels({ data, layouts, panelMode, onPanelModeChange, actorLore, presentation = 'stage', header, floorRef, turnKey }: {
  data: ReturnType<typeof useStoryStateLedgerData>; layouts: StoryStateLayouts; panelMode: StoryStatePanelMode
  onPanelModeChange: (mode: StoryStatePanelMode) => void; actorLore?: ActorLoreContext; presentation?: 'stage' | 'details'; header?: ReactNode
  floorRef?: RefObject<HTMLDivElement | null>; turnKey?: string
}) {
  const { t } = useTranslation()
  const reducedMotion = useReducedMotionConfig()
  const tabsRef = useRef<HTMLDivElement>(null), sentinelRef = useRef<HTMLDivElement>(null), navRef = useRef<HTMLDivElement>(null), bodyRef = useRef<HTMLDivElement>(null)
  const pendingTabAnchorRef = useRef<{ scroller: HTMLElement; targetScrollTop: number } | null>(null)
  const floorPxRef = useRef(0)
  const floorCleanupRef = useRef<(() => void) | null>(null)
  const [navStuck, setNavStuck] = useState(false)

  useEffect(() => {
    if (presentation !== 'stage' || panelMode === 'collapsed' || typeof IntersectionObserver === 'undefined') {
      setNavStuck(false)
      return
    }
    const sentinel = sentinelRef.current
    if (!sentinel) return
    const root = findScrollContainer(sentinel)
    const observer = new IntersectionObserver(
      ([entry]) => {
        if (!entry) return
        const stuck = Boolean(
          entry.rootBounds
            && entry.rootBounds.height > 0
            && !entry.isIntersecting
            && entry.boundingClientRect.top < entry.rootBounds.top,
        )
        setNavStuck(stuck)
      },
      { root, threshold: 0 },
    )
    observer.observe(sentinel)
    return () => observer.disconnect()
  }, [presentation, panelMode])

  useLayoutEffect(() => {
    const reset = () => {
      floorCleanupRef.current?.()
      floorCleanupRef.current = null
      floorPxRef.current = 0
      if (floorRef?.current) floorRef.current.style.height = ''
    }
    reset()
    return reset
  }, [panelMode, turnKey, floorRef])

  // Preserve the reading position across tab switches of differing heights
  // without animated layout thrash or browser scroll-clamp jolts.
  useLayoutEffect(() => {
    if (presentation === 'details') { if (bodyRef.current) bodyRef.current.scrollTop = 0; return }
    const pending = pendingTabAnchorRef.current
    pendingTabAnchorRef.current = null
    const floorEl = floorRef?.current
    if (!pending || !floorEl) return
    const { scroller, targetScrollTop } = pending
    const naturalHeight = measureNaturalScrollContentHeight(scroller, floorEl, floorPxRef.current)
    const shortfall = targetScrollTop + scroller.clientHeight - naturalHeight
    const neededFloor = targetScrollTop <= 0 || shortfall < 1 ? 0 : Math.ceil(shortfall)

    floorCleanupRef.current?.()
    floorCleanupRef.current = null
    floorPxRef.current = neededFloor
    floorEl.style.height = neededFloor > 0 ? `${neededFloor}px` : ''
    scroller.scrollTop = targetScrollTop

    if (neededFloor <= 0) return
    const trimFloorOnScroll = () => {
      if (floorPxRef.current <= 0) return
      const currentNatural = measureNaturalScrollContentHeight(scroller, floorEl, floorPxRef.current)
      const nextShortfall = scroller.scrollTop + scroller.clientHeight - currentNatural
      const nextNeeded = scroller.scrollTop <= 0 || nextShortfall < 1 ? 0 : Math.ceil(nextShortfall)
      if (nextNeeded >= floorPxRef.current) return
      floorPxRef.current = nextNeeded
      floorEl.style.height = nextNeeded > 0 ? `${nextNeeded}px` : ''
      if (nextNeeded <= 0) {
        scroller.removeEventListener('scroll', trimFloorOnScroll)
        floorCleanupRef.current = null
      }
    }
    scroller.addEventListener('scroll', trimFloorOnScroll, { passive: true })
    floorCleanupRef.current = () => scroller.removeEventListener('scroll', trimFloorOnScroll)
  }, [data.selectedTab, presentation, floorRef])

  const viewMode = panelMode === 'expanded' ? 'expanded' : 'preview'
  return (
    <Tabs ref={tabsRef} value={data.selectedTab} onValueChange={(tab) => {
      if (tab === data.selectedTab) return
      if (presentation === 'stage' && tabsRef.current) {
        const scroller = findScrollContainer(tabsRef.current)
        if (scroller) {
          const delta = tabsRef.current.getBoundingClientRect().top - scroller.getBoundingClientRect().top
          const targetScrollTop = delta < -1 ? Math.max(0, scroller.scrollTop + delta) : scroller.scrollTop
          pendingTabAnchorRef.current = { scroller, targetScrollTop }
        }
      }
      data.setSelectedTab(tab)
    }} data-presentation={presentation} className="@container/state relative gap-0">
      {presentation === 'stage' ? <div ref={sentinelRef} aria-hidden="true" className="pointer-events-none absolute inset-x-0 top-0 h-px" /> : null}
      <div ref={navRef} className="story-state-ledger__navigation" data-stuck={navStuck || undefined}>
        {header}
        {panelMode !== 'collapsed' && (data.actorTabs.length > 1 || data.hasWorldFacts) && (
          <div className="story-state-ledger__tabs-scroll overflow-x-auto overflow-y-hidden px-2.5 pb-1.5">
            <TabsList aria-label={t('storyStage.state.tabs')} data-nova-after-content-anchor="position" className="story-state-ledger__tabs-list w-max max-w-none justify-start">
              {data.actorTabs.map((actor) => <TabsTrigger key={actor.id} value={actor.id} className="min-w-20 max-w-40 flex-none"><span className="truncate">{actor.name}</span></TabsTrigger>)}
              {data.hasWorldFacts && <TabsTrigger value={WORLD_STATE_TAB} className="min-w-20 flex-none"><Globe2 data-icon="inline-start" /><span>{t('storyStage.state.world')}</span></TabsTrigger>}
            </TabsList>
          </div>
        )}
      </div>
      <CollapsibleContent ref={bodyRef} forceMount className="story-state-ledger__body">
        <StateReveal open={panelMode !== 'collapsed'}>
          <div>
            {data.actorLedgers.map((ledger) => (
              ledger.id === data.selectedTab ? (
                <TabsContent key={ledger.id} value={ledger.id} className="mt-0">
                  <motion.div className="grid min-w-0 items-start @min-[44rem]/state:has-[>aside]:grid-cols-[minmax(0,0.8fr)_minmax(0,2fr)] [&>div]:min-w-0" initial={reducedMotion ? false : { opacity: 0.55, y: 2 }} animate={{ opacity: 1, y: 0 }} transition={{ duration: reducedMotion ? 0 : 0.14, ease: novaEase }}>
                    {actorLore && presentation === 'details' && <ActorLorePreview actorId={ledger.id} name={ledger.name} context={actorLore} />}
                    <LedgerBody ledger={ledger} layout={layouts[ledger.templateId]} panelMode={viewMode} emptyLabel={t('storyStage.state.actorEmpty')} cover={actorLore && presentation === 'stage' ? <ActorLorePreview actorId={ledger.id} name={ledger.name} context={actorLore} variant="cover" /> : undefined} onPanelModeChange={onPanelModeChange} />
                  </motion.div>
                </TabsContent>
              ) : null
            ))}
            {data.hasWorldFacts && data.selectedTab === WORLD_STATE_TAB && (
              <TabsContent value={WORLD_STATE_TAB} className="mt-0">
                <motion.div initial={reducedMotion ? false : { opacity: 0.55, y: 2 }} animate={{ opacity: 1, y: 0 }} transition={{ duration: reducedMotion ? 0 : 0.14, ease: novaEase }}>
                  <LedgerBody ledger={data.worldLedger} layout={layouts[data.worldLedger.templateId]} panelMode={viewMode} emptyLabel={t('storyStage.state.worldEmpty')} onPanelModeChange={onPanelModeChange} />
                </motion.div>
              </TabsContent>
            )}
          </div>
          <ActorArchiveList entries={data.model.archivedActors} />
        </StateReveal>
      </CollapsibleContent>
    </Tabs>
  )
}

function LedgerBody({ ledger, layout, panelMode, emptyLabel, onPanelModeChange, cover }: {
  ledger: StateLedgerPresentation; layout?: StoryStateTemplateLayout; panelMode: 'preview' | 'expanded'; emptyLabel: string; onPanelModeChange: (mode: StoryStatePanelMode) => void; cover?: ReactNode
}) {
  const { t } = useTranslation()
  const groups = useMemo(() => applyStoryStateLayout(ledger.groups, layout), [layout, ledger.groups])
  const { preview, hidden } = useMemo(() => splitLedgerGroupsForPreview(groups), [groups])
  const expanded = panelMode === 'expanded', decorated = groups.length > 1
  const empty = <Empty className="min-h-20"><EmptyHeader><EmptyMedia variant="icon"><Sparkles /></EmptyMedia><EmptyDescription>{emptyLabel}</EmptyDescription></EmptyHeader></Empty>
  const renderGroup = (group: LedgerFieldGroup) => {
    const label = group.custom ? group.key : t(`storyStage.state.group.${group.key}`)
    const Icon = group.custom ? Tag : GROUP_ICONS[group.key] ?? Tag
    const columns = group.fields.length === 4 ? 2 : Math.min(3, group.fields.length)
    return (
      <section key={group.key} aria-label={label} data-decorated={decorated || undefined} data-compact={group.fields.every(({ renderer }) => renderer === 'inline' || renderer === 'stat') || undefined} className="story-state-ledger__section">
        {decorated && <header className="story-state-ledger__section-header"><Icon aria-hidden="true" className="story-state-ledger__section-icon" /><h3 className="story-state-ledger__section-title">{label}</h3></header>}
        <div className="story-state-ledger__grid" data-group={group.custom ? 'custom' : group.key} style={{ '--story-state-field-columns': columns } as CSSProperties}>
          {group.fields.map((item) => <LedgerFieldView key={item.id} item={item} />)}
        </div>
      </section>
    )
  }
  return (
    <div>
      {ledger.traits.length > 0 && (
        <div className="story-state-ledger__traits flex min-w-0 flex-wrap gap-1 border-b border-[var(--nova-border-soft)] px-2.5 py-1.5">
          {ledger.traits.map((tr) => <Badge key={`${tr.pool_id}:${tr.trait_id}`} variant="secondary" className="max-w-32 truncate">{tr.name}</Badge>)}
        </div>
      )}
      {groups.length > 0 ? (
        <div className="story-state-ledger__sections">
          <div className="story-state-ledger__preview">{cover}<div className="story-state-ledger__group-flow">{preview.map(renderGroup)}</div></div>
          {hidden.length > 0 && (
            <>
              <StateReveal open={expanded} className="-my-1"><div className="story-state-ledger__group-flow py-1">{hidden.map(renderGroup)}</div></StateReveal>
              <button type="button" className="story-state-ledger__mode-toggle" onClick={() => onPanelModeChange(expanded ? 'preview' : 'expanded')}>
                {expanded ? <ChevronUp aria-hidden="true" className="size-3.5" /> : <ChevronDown aria-hidden="true" className="size-3.5" />}
                {expanded ? t('storyStage.state.collapseToPreview') : t('storyStage.state.expandAll', { count: hidden.length })}
              </button>
            </>
          )}
        </div>
      ) : cover ? <div className="story-state-ledger__sections"><div className="story-state-ledger__preview">{cover}{empty}</div></div> : empty}
    </div>
  )
}

function StateReveal({ open, children, className }: { open: boolean; children: ReactNode; className?: string }) {
  const reducedMotion = useReducedMotionConfig()
  const [rendered, setRendered] = useState(open)
  if (open && !rendered) setRendered(true)
  return (
    <motion.div
      initial={false}
      animate={{ gridTemplateRows: open ? '1fr' : '0fr', opacity: open ? 1 : 0 }}
      transition={{ type: 'tween', duration: reducedMotion ? 0 : 0.16, ease: novaEase }}
      onAnimationComplete={() => { if (!open) setRendered(false) }}
      aria-hidden={!open}
      inert={!open}
      className={className}
      style={{ display: 'grid' }}
    >
      <div className="min-h-0 overflow-hidden">{rendered ? children : null}</div>
    </motion.div>
  )
}

const characterLoreIndexCache = new WeakMap<readonly LoreItem[], { byId: Map<string, LoreItem>; byName: Map<string, LoreItem> }>()

function characterLoreIndex(items: readonly LoreItem[]) {
  let index = characterLoreIndexCache.get(items)
  if (!index) {
    const byId = new Map<string, LoreItem>()
    const byName = new Map<string, LoreItem>()
    for (const item of items) {
      if (item.type !== 'character') continue
      byId.set(item.id, item)
      const normalized = item.name.trim().toLowerCase()
      if (normalized && !byName.has(normalized)) byName.set(normalized, item)
    }
    index = { byId, byName }
    characterLoreIndexCache.set(items, index)
  }
  return index
}

function ActorLorePreview({ actorId, name, context, variant = 'details' }: { actorId: string; name: string; context: ActorLoreContext; variant?: 'details' | 'cover' }) {
  const { t } = useTranslation()
  const id = actorId === 'protagonist' && context.protagonist?.mode === 'lore' ? context.protagonist.source_lore_item_id : undefined
  const index = characterLoreIndex(context.items)
  const item = id ? index.byId.get(id) : index.byName.get(name.trim().toLowerCase())
  if (!item) return null
  const image = loreImageURL(context.projectId, item)
  const cover = image ? (
    <ImagePreviewDialog src={image} title={item.name} alt={item.name}>
      <button type="button" aria-label={t('storyStage.state.lore.viewCover', { name: item.name })} className="block aspect-[3/4] w-full cursor-zoom-in overflow-hidden rounded-md bg-transparent outline-none focus-visible:ring-2 focus-visible:ring-ring">
        <MaterialImage key={image} src={image} alt={item.name} className="h-full w-full object-cover" />
      </button>
    </ImagePreviewDialog>
  ) : null
  if (variant === 'cover') {
    return cover ? (
      <aside aria-label={t('storyStage.state.lore.title')} className="story-state-ledger__cover relative mx-auto w-full min-w-0 max-w-48">
        {cover}
        {context.onOpenItem && <Button type="button" variant="secondary" size="icon-sm" className="story-state-ledger__action absolute right-1.5 top-1.5 shadow-sm" aria-label={t('storyStage.state.lore.open')} title={t('storyStage.state.lore.open')} onClick={() => context.onOpenItem?.(item.id)}><ArrowUpRight /></Button>}
      </aside>
    ) : null
  }
  return (
    <aside aria-label={t('storyStage.state.lore.title')} className="min-w-0 p-3">
      <Card size="sm">
        <CardHeader><CardTitle className="flex items-center gap-2"><BookUser className="size-4 shrink-0" aria-hidden="true" />{t('storyStage.state.lore.title')}</CardTitle><CardDescription>{t('storyStage.state.lore.current')}</CardDescription></CardHeader>
        <CardContent className="flex min-w-0 flex-col gap-3">
          {cover && <div className="mx-auto w-full max-w-48">{cover}</div>}
          <p className="font-medium [overflow-wrap:anywhere]">{item.name}</p>
          <p className="whitespace-pre-wrap text-sm leading-relaxed text-muted-foreground [overflow-wrap:anywhere]">{item.brief_description.trim() || t('storyStage.state.lore.noDescription')}</p>
        </CardContent>
        {context.onOpenItem && <CardFooter><Button variant="outline" size="sm" onClick={() => context.onOpenItem?.(item.id)}>{t('storyStage.state.lore.open')}<ArrowUpRight data-icon="inline-end" /></Button></CardFooter>}
      </Card>
    </aside>
  )
}

function ActorArchiveList({ entries }: { entries: ActorArchiveEntry[] }) {
  const { t } = useTranslation()
  if (!entries.length) return null
  const title = t('storyStage.state.archive.title', { count: entries.length })
  return (
    <Collapsible className="story-state-ledger__archive group/archive min-w-0 border-t border-[var(--nova-border-soft)]">
      <CollapsibleTrigger asChild>
        <button type="button" aria-label={title} className="flex w-full min-w-0 items-center gap-2 px-3 py-2 text-left text-[var(--nova-text-muted)] transition-colors hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]">
          <Archive aria-hidden="true" className="size-3.5 shrink-0" />
          <span className="min-w-0 flex-1 truncate text-[11px] font-medium">{title}</span>
          <span className="hidden truncate text-[10px] text-[var(--nova-text-faint)] sm:block">{t('storyStage.state.archive.hint')}</span>
          <ChevronDown aria-hidden="true" className="size-3.5 shrink-0 transition-transform group-data-[state=open]/archive:rotate-180" />
        </button>
      </CollapsibleTrigger>
      <CollapsibleContent>
        <div className="grid grid-cols-1 gap-2 px-3 pb-3">
          {entries.map((e) => (
            <article key={e.actorId} aria-label={e.name} className="story-state-ledger__archive-item min-w-0 rounded-[10px] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2.5">
              <div className="flex min-w-0 items-baseline justify-between gap-2"><h4 className="min-w-0 truncate text-xs font-medium text-[var(--nova-text)]">{e.name}</h4><code className="shrink-0 text-[9px] text-[var(--nova-text-faint)]">{e.actorId}</code></div>
              {e.reason && <p className="mt-1 text-[10px] leading-4 text-[var(--nova-text-muted)]">{e.reason}</p>}
              {e.sourceTurnId && <p className="mt-1 truncate text-[9px] text-[var(--nova-text-faint)]">{t('storyStage.state.archive.source')}: <code>{e.sourceTurnId}</code></p>}
            </article>
          ))}
        </div>
      </CollapsibleContent>
    </Collapsible>
  )
}

function stateStatusLabel(snapshot: Snapshot | null, changeCount: number, t: ReturnType<typeof useTranslation>['t']) {
  const status = snapshot?.current_turn?.state_status
  if (status !== 'pending' && status !== 'failed') return t('storyStage.state.changesTitle', { count: changeCount })
  const turnId = snapshot?.current_turn?.id, turns = snapshot?.turns || []
  const idx = turnId ? turns.findIndex((turn) => turn.id === turnId) : -1
  const turn = idx >= 0 ? (snapshot?.turn_start || 0) + idx + 1 : snapshot?.turn_count ?? Math.max(turns.length, turnId ? 1 : 0)
  return t(status === 'pending' ? 'storyStage.state.syncing' : 'storyStage.state.failed', { turn })
}
