import { useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type ReactNode } from 'react'
import { animate, motion, useMotionValue, useReducedMotionConfig } from 'motion/react'
import { AlignLeft, AlertCircle, Archive, ArrowUpRight, BookUser, ChevronDown, ChevronUp, CircleCheck, Gauge, Globe2, LayoutDashboard, Loader2, Package, Sparkles, Tag } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useIsMobile } from '@/hooks/useIsMobile'
import { novaEase } from '@/features/motion/motion-tokens'
import { useMotionIntensity } from '@/features/motion/motion-preferences'
import { ImagePreviewDialog } from '@/components/common/ImagePreviewDialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia } from '@/components/ui/empty'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { MaterialImage } from '@/features/lore/MaterialImage'
import { loreImageURL } from '@/lib/api-client/lore'
import type { LoreItem } from '@/lib/api-client/types'
import type { Snapshot, StoryProtagonist } from '../../types'
import type { StoryStateDisplayPreference } from './display-preference'
import { applyStoryStateLayout, readStoryStateLayouts, writeStoryStateTemplateLayout, type StoryStateLayouts, type StoryStateTemplateLayout } from './layout-preference'
import { ActorReferenceProvider, LedgerFieldView } from './ledger-fields'
import {
  actorFieldEntries, actorName, actorTemplate, actorTraits, buildLedgerGroups, buildStoryStateModel,
  humanizeStateKey, splitLedgerGroupsForPreview,
  type ActorArchiveEntry, type ActorStateEntry, type LedgerFieldEntry, type LedgerFieldGroup,
} from './model'
import { StateDisplayPreferenceMenu } from './StateDisplayPreferenceMenu'
import { StateLayoutEditor } from './StateLayoutEditor'

const WORLD_STATE_TAB = '__world_state__'
type StoryStatePanelMode = 'collapsed' | 'preview' | 'expanded'
const PANEL_MODE_BY_PREFERENCE: Record<StoryStateDisplayPreference, StoryStatePanelMode> = {
  preview: 'preview', expanded: 'expanded', collapsed: 'collapsed', 'director-only': 'collapsed',
}

/** Reads current project Lore; never merges library content into story state. */
export interface ActorLoreContext {
  projectId: string
  items: readonly LoreItem[]
  protagonist?: StoryProtagonist
  onOpenItem?: (id: string) => void
}

interface StateLedgerPresentation {
  id: string; name: string; templateId: string; groups: LedgerFieldGroup[]; traits: ReturnType<typeof actorTraits>
}

export function StoryStateLedger({ snapshot, animateEntrance = false, displayPreference, onDisplayPreferenceChange, detailsAction, actorLore }: {
  snapshot: Snapshot | null
  animateEntrance?: boolean
  displayPreference: StoryStateDisplayPreference
  onDisplayPreferenceChange: (value: StoryStateDisplayPreference) => void
  detailsAction?: ReactNode
  actorLore?: ActorLoreContext
}) {
  const { t } = useTranslation()
  const reducedMotion = useReducedMotionConfig()
  const motionDisabled = useMotionIntensity() === 'off'
  const isMobile = useIsMobile()
  const { model, actorLedgers, worldLedger, allActors, actorTabs, hasWorldFacts, storyId } = useStoryStateLedgerData(snapshot)
  const [selectedTab, setSelectedTab] = useStoryStateTab(actorTabs, hasWorldFacts)
  const [layoutState, setLayoutState] = useState<{ storyId: string; layouts: StoryStateLayouts }>(() => ({ storyId, layouts: readStoryStateLayouts(storyId) }))
  const [layoutEditorOpen, setLayoutEditorOpen] = useState(false)
  const turnKey = `${snapshot?.story_id || ''}:${snapshot?.branch_id || ''}:${snapshot?.current_turn?.id || ''}`
  const [panelMode, setPanelMode] = useState<StoryStatePanelMode>(isMobile ? 'collapsed' : PANEL_MODE_BY_PREFERENCE[displayPreference])
  const layouts = layoutState.storyId === storyId ? layoutState.layouts : {}
  const selectedLedger = selectedTab === WORLD_STATE_TAB ? worldLedger : actorLedgers.find((l) => l.id === selectedTab)

  useEffect(() => { setPanelMode(isMobile ? 'collapsed' : PANEL_MODE_BY_PREFERENCE[displayPreference]) }, [displayPreference, turnKey, isMobile])
  useEffect(() => { setLayoutState({ storyId, layouts: readStoryStateLayouts(storyId) }); setLayoutEditorOpen(false) }, [storyId])

  if (!model.hasState || displayPreference === 'director-only') return null
  const collapsed = panelMode === 'collapsed'
  const statusLabel = stateStatusLabel(snapshot, model.changes.length, t)
  const toggleLabel = collapsed ? t('storyStage.state.expand') : t('storyStage.state.collapse')

  return (
    <ActorReferenceProvider actors={allActors}>
      <Collapsible open={!collapsed} onOpenChange={(nextOpen) => setPanelMode(nextOpen ? 'preview' : 'collapsed')} asChild>
        <motion.section
          initial={animateEntrance && !motionDisabled ? { opacity: 0, y: reducedMotion ? 0 : 12 } : false}
          animate={{ opacity: 1, y: 0 }}
          transition={{ duration: motionDisabled ? 0 : reducedMotion ? 0.18 : 0.32, ease: 'easeOut' }}
          aria-label={t('storyStage.state.current')} data-state-panel-mode={panelMode}
          className="story-state-ledger mt-3 overflow-clip rounded-xl border border-[var(--nova-border)] bg-[var(--story-state-canvas)]"
        >
          <StateEntityPanels
            actorLedgers={actorLedgers} actorTabs={actorTabs} worldLedger={worldLedger} showWorld={hasWorldFacts}
            selectedTab={selectedTab} layouts={layouts} actorLore={actorLore} panelMode={panelMode}
            onSelectedTabChange={setSelectedTab} onPanelModeChange={setPanelMode}
            header={(
              <header data-nova-chat-after-content-reveal className="flex h-10 min-w-0 items-center gap-2 px-2.5">
                {isMobile ? (
                  <CollapsibleTrigger asChild>
                    <button type="button" className="flex min-w-0 flex-1 items-center gap-2 text-left" aria-label={toggleLabel}>
                      <StatusIndicator status={snapshot?.current_turn?.state_status} />
                      <span className="min-w-0 flex-1">
                        <span className="block text-sm font-semibold">{t('storyStage.state.current')}</span>
                        <span className="block truncate text-xs text-muted-foreground">{statusLabel}</span>
                      </span>
                      {collapsed ? <ChevronDown className="size-4 shrink-0" /> : <ChevronUp className="size-4 shrink-0" />}
                    </button>
                  </CollapsibleTrigger>
                ) : (
                  <>
                    <StatusIndicator status={snapshot?.current_turn?.state_status} />
                    <div className="flex min-w-0 flex-1 items-baseline gap-2">
                      <h2 className="shrink-0 text-[13px] font-semibold tracking-tight text-[var(--nova-text)]">{t('storyStage.state.current')}</h2>
                      <p className="min-w-0 truncate text-[11px] text-[var(--nova-text-faint)]">{statusLabel}</p>
                    </div>
                  </>
                )}
                {isMobile ? (
                  selectedLedger?.groups.length ? <Button type="button" variant="ghost" size="icon-sm" aria-label={t('storyStage.state.layout.customize')} onClick={() => setLayoutEditorOpen(true)}><LayoutDashboard /></Button> : null
                ) : (
                  <StateDisplayPreferenceMenu value={displayPreference} onChange={onDisplayPreferenceChange} onCustomizeLayout={selectedLedger?.groups.length ? () => setLayoutEditorOpen(true) : undefined} compact />
                )}
                {detailsAction}
                {!isMobile ? (
                  <CollapsibleTrigger asChild>
                    <Button type="button" variant="ghost" size="icon-sm" className="story-state-ledger__action" aria-label={toggleLabel}>
                      {collapsed ? <ChevronDown data-icon="inline-start" /> : <ChevronUp data-icon="inline-start" />}
                    </Button>
                  </CollapsibleTrigger>
                ) : null}
              </header>
            )}
            afterContent={<ActorArchiveList entries={model.archivedActors} />}
          />
          {selectedLedger ? (
            <StateLayoutEditor
              open={layoutEditorOpen} title={selectedLedger.id === WORLD_STATE_TAB ? t('storyStage.state.world') : selectedLedger.name}
              groups={selectedLedger.groups} value={layouts[selectedLedger.templateId]} onOpenChange={setLayoutEditorOpen}
              onChange={(layout) => {
                setLayoutState({ storyId, layouts: { ...layouts, [selectedLedger.templateId]: layout } })
                writeStoryStateTemplateLayout(storyId, selectedLedger.templateId, layout)
              }}
              onReset={() => {
                const next = { ...layouts }
                delete next[selectedLedger.templateId]
                setLayoutState({ storyId, layouts: next })
                writeStoryStateTemplateLayout(storyId, selectedLedger.templateId, null)
              }}
            />
          ) : null}
        </motion.section>
      </Collapsible>
    </ActorReferenceProvider>
  )
}

/** Full-width state projection for secondary surfaces such as the Game Console dialog. */
export function StoryStateDetails({ snapshot, actorLore }: { snapshot: Snapshot | null; actorLore?: ActorLoreContext }) {
  const { t } = useTranslation()
  const { model, actorLedgers, worldLedger, allActors, actorTabs, hasWorldFacts, storyId } = useStoryStateLedgerData(snapshot)
  const layouts = useMemo(() => readStoryStateLayouts(storyId), [storyId])
  const [selectedTab, setSelectedTab] = useStoryStateTab(actorTabs, hasWorldFacts)
  const [panelMode, setPanelMode] = useState<StoryStatePanelMode>('expanded')
  useEffect(() => { setPanelMode('expanded') }, [storyId])

  if (!model.hasState) return <StateSectionEmpty label={t('directorPanel.stateEmpty')} />
  return (
    <ActorReferenceProvider actors={allActors}>
      <Collapsible open asChild>
        <section className="story-state-ledger flex min-h-0 flex-col overflow-hidden rounded-xl border border-[var(--nova-border)] bg-[var(--story-state-canvas)]">
          <StateEntityPanels
            actorLedgers={actorLedgers} actorTabs={actorTabs} worldLedger={worldLedger} showWorld={hasWorldFacts}
            selectedTab={selectedTab} layouts={layouts} panelMode={panelMode === 'expanded' ? 'expanded' : 'preview'}
            actorLore={actorLore} presentation="details" onSelectedTabChange={setSelectedTab} onPanelModeChange={setPanelMode}
            afterContent={<ActorArchiveList entries={model.archivedActors} />}
          />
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
  const worldLedger = useMemo<StateLedgerPresentation>(() => {
    const entries: LedgerFieldEntry[] = model.worldFacts.flatMap(([key, value]) =>
      value && typeof value === 'object' && !Array.isArray(value)
        ? Object.entries(value as Record<string, unknown>).map(([nk, nv]) => ({ id: `${key}.${nk}`, label: humanizeStateKey(nk), value: nv }))
        : [{ id: key, label: humanizeStateKey(key), value }],
    )
    return { id: WORLD_STATE_TAB, name: 'world', templateId: WORLD_STATE_TAB, groups: buildLedgerGroups(entries, model.changes.filter((c) => !c.actorId)), traits: [] }
  }, [model.changes, model.worldFacts])
  const allActors = useMemo<ActorStateEntry[]>(() => [
    ...model.actors, ...model.archivedActors.map((e): ActorStateEntry => [e.actorId, { name: e.name, template_id: e.templateId }]),
  ], [model.actors, model.archivedActors])
  const actorTabs = useMemo(() => actorLedgers.map(({ id, name }) => ({ id, name })), [actorLedgers])
  return { model, actorLedgers, worldLedger, allActors, actorTabs, hasWorldFacts: model.worldFacts.length > 0, storyId: snapshot?.story_id || '' }
}

function useStoryStateTab(actorTabs: Array<{ id: string; name: string }>, showWorld: boolean) {
  const [selectedTab, setSelectedTab] = useState(actorTabs[0]?.id || WORLD_STATE_TAB)
  useEffect(() => {
    if ((selectedTab === WORLD_STATE_TAB && showWorld) || actorTabs.some(({ id }) => id === selectedTab)) return
    setSelectedTab(actorTabs[0]?.id || WORLD_STATE_TAB)
  }, [actorTabs, selectedTab, showWorld])
  return [selectedTab, setSelectedTab] as const
}

function StateEntityPanels({
  actorLedgers, actorTabs, worldLedger, showWorld, selectedTab, layouts, panelMode,
  onSelectedTabChange, onPanelModeChange, actorLore, presentation = 'stage', header, afterContent,
}: {
  actorLedgers: StateLedgerPresentation[]; actorTabs: Array<{ id: string; name: string }>; worldLedger: StateLedgerPresentation
  showWorld: boolean; selectedTab: string; layouts: StoryStateLayouts; panelMode: StoryStatePanelMode
  onSelectedTabChange: (tab: string) => void; onPanelModeChange: (mode: StoryStatePanelMode) => void
  actorLore?: ActorLoreContext; presentation?: 'stage' | 'details'; header?: ReactNode; afterContent?: ReactNode
}) {
  const { t } = useTranslation()
  const reducedMotion = useReducedMotionConfig()
  const tabsRef = useRef<HTMLDivElement>(null)
  const navRef = useRef<HTMLDivElement>(null)
  const bodyRef = useRef<HTMLDivElement>(null)
  const viewportRef = useRef<HTMLDivElement>(null)
  const contentRef = useRef<HTMLDivElement>(null)
  const height = useMotionValue<number | 'auto'>('auto')

  useLayoutEffect(() => {
    if (presentation === 'details') { if (bodyRef.current) bodyRef.current.scrollTop = 0; return }
    if (height.get() === 'auto' || !contentRef.current) return
    const controls = animate(height, contentRef.current.getBoundingClientRect().height, { type: 'tween', duration: reducedMotion ? 0 : 0.16, ease: novaEase })
    let cancelled = false, resetFrame = 0
    void controls.then(() => {
      if (cancelled) return
      height.set('auto')
      resetFrame = requestAnimationFrame(() => {
        if (tabsRef.current && navRef.current && tabsRef.current.getBoundingClientRect().top < navRef.current.getBoundingClientRect().top - 1) {
          tabsRef.current.scrollIntoView({ block: 'start', inline: 'nearest', behavior: 'instant' })
        }
      })
    })
    return () => { cancelled = true; controls.stop(); cancelAnimationFrame(resetFrame) }
  }, [selectedTab, presentation, reducedMotion, height])

  const viewMode = panelMode === 'expanded' ? 'expanded' : 'preview'
  return (
    <Tabs ref={tabsRef} value={selectedTab} onValueChange={(tab) => {
      if (tab === selectedTab) return
      if (presentation === 'stage' && viewportRef.current) height.set(viewportRef.current.getBoundingClientRect().height)
      onSelectedTabChange(tab)
    }} data-presentation={presentation} className="@container/state gap-0">
      <div ref={navRef} className="story-state-ledger__navigation">
        {header}
        {panelMode !== 'collapsed' && (actorTabs.length > 1 || showWorld) ? (
          <div className="story-state-ledger__tabs-scroll overflow-x-auto overflow-y-hidden px-2.5 pb-1.5">
            <TabsList aria-label={t('storyStage.state.tabs')} className="story-state-ledger__tabs-list w-max max-w-none justify-start">
              {actorTabs.map((actor) => <TabsTrigger key={actor.id} value={actor.id} className="min-w-20 max-w-40 flex-none"><span className="truncate">{actor.name}</span></TabsTrigger>)}
              {showWorld ? <TabsTrigger value={WORLD_STATE_TAB} className="min-w-20 flex-none"><Globe2 data-icon="inline-start" /><span>{t('storyStage.state.world')}</span></TabsTrigger> : null}
            </TabsList>
          </div>
        ) : null}
      </div>
      <CollapsibleContent ref={bodyRef} forceMount className="story-state-ledger__body">
        <StateReveal open={panelMode !== 'collapsed'}>
          <motion.div ref={viewportRef} style={{ height, overflow: 'hidden' }}>
            <div ref={contentRef}>
              {actorLedgers.map((ledger) => (
                <TabsContent key={ledger.id} value={ledger.id} forceMount hidden={selectedTab !== ledger.id} className="mt-0">
                  <motion.div className="grid min-w-0 items-start @min-[44rem]/state:has-[>aside]:grid-cols-[minmax(0,0.8fr)_minmax(0,2fr)] [&>div]:min-w-0" initial={false} animate={{ opacity: selectedTab === ledger.id ? 1 : 0 }} transition={{ duration: reducedMotion ? 0 : 0.14, ease: novaEase }}>
                    {actorLore && presentation === 'details' ? <ActorLorePreview actorId={ledger.id} name={ledger.name} context={actorLore} /> : null}
                    <LedgerBody ledger={ledger} layout={layouts[ledger.templateId]} panelMode={viewMode} emptyLabel={t('storyStage.state.actorEmpty')} cover={actorLore && presentation === 'stage' ? <ActorLorePreview actorId={ledger.id} name={ledger.name} context={actorLore} variant="cover" /> : undefined} onPanelModeChange={onPanelModeChange} />
                  </motion.div>
                </TabsContent>
              ))}
              {showWorld ? (
                <TabsContent value={WORLD_STATE_TAB} forceMount hidden={selectedTab !== WORLD_STATE_TAB} className="mt-0">
                  <motion.div initial={false} animate={{ opacity: selectedTab === WORLD_STATE_TAB ? 1 : 0 }} transition={{ duration: reducedMotion ? 0 : 0.14, ease: novaEase }}>
                    <LedgerBody ledger={worldLedger} layout={layouts[worldLedger.templateId]} panelMode={viewMode} emptyLabel={t('storyStage.state.worldEmpty')} onPanelModeChange={onPanelModeChange} />
                  </motion.div>
                </TabsContent>
              ) : null}
            </div>
          </motion.div>
          {afterContent}
        </StateReveal>
      </CollapsibleContent>
    </Tabs>
  )
}

function StatusIndicator({ status }: { status?: 'pending' | 'ready' | 'failed' }) {
  const { t } = useTranslation()
  const cfg = status === 'pending'
    ? { label: 'storyStage.state.syncingShort', cls: 'bg-[var(--story-state-pending-soft)] text-[var(--story-state-pending)]', icon: <Loader2 aria-hidden="true" className="size-3.5 animate-spin motion-reduce:animate-none" /> }
    : status === 'failed'
      ? { label: 'storyStage.state.failedShort', cls: 'bg-[var(--story-state-negative-soft)] text-[var(--story-state-negative)]', icon: <AlertCircle aria-hidden="true" className="size-3.5" /> }
      : { label: 'storyStage.state.readyShort', cls: 'bg-[var(--story-state-positive-soft)] text-[var(--story-state-positive)]', icon: <CircleCheck aria-hidden="true" className="size-3.5" /> }
  return <span aria-label={t(cfg.label)} className={`flex size-6 shrink-0 items-center justify-center rounded-lg ${cfg.cls}`}>{cfg.icon}</span>
}

function LedgerBody({ ledger, layout, panelMode, emptyLabel, onPanelModeChange, cover }: {
  ledger: StateLedgerPresentation; layout?: StoryStateTemplateLayout; panelMode: 'preview' | 'expanded'; emptyLabel: string; onPanelModeChange: (mode: StoryStatePanelMode) => void; cover?: ReactNode
}) {
  const groups = applyStoryStateLayout(ledger.groups, layout)
  return (
    <div>
      {ledger.traits.length > 0 ? (
        <div className="flex min-w-0 flex-wrap gap-1 border-b border-[var(--nova-border-soft)] px-2.5 py-1.5">
          {ledger.traits.map((tr) => <Badge key={`${tr.pool_id}:${tr.trait_id}`} variant="secondary" className="max-w-32 truncate">{tr.name}</Badge>)}
        </div>
      ) : null}
      {groups.length > 0 ? <LedgerSections groups={groups} mode={panelMode} onModeChange={onPanelModeChange} cover={cover} /> : (
        cover ? <div className="story-state-ledger__sections"><div className="story-state-ledger__preview">{cover}<StateSectionEmpty label={emptyLabel} /></div></div> : <StateSectionEmpty label={emptyLabel} />
      )}
    </div>
  )
}

function LedgerSections({ groups, mode, onModeChange, cover }: { groups: LedgerFieldGroup[]; mode: 'preview' | 'expanded'; onModeChange: (mode: StoryStatePanelMode) => void; cover?: ReactNode }) {
  const { t } = useTranslation()
  const { preview, hidden } = useMemo(() => splitLedgerGroupsForPreview(groups), [groups])
  const expanded = mode === 'expanded'
  const decorated = groups.length > 1
  return (
    <div className="story-state-ledger__sections">
      <div className="story-state-ledger__preview">
        {cover}
        <div className="story-state-ledger__group-flow">{preview.map((g) => <LedgerSectionBlock key={g.key} group={g} decorated={decorated} />)}</div>
      </div>
      {hidden.length > 0 ? (
        <>
          <StateReveal open={expanded} className="-my-1">
            <div className="story-state-ledger__group-flow py-1">{hidden.map((g) => <LedgerSectionBlock key={g.key} group={g} decorated={decorated} />)}</div>
          </StateReveal>
          <button type="button" className="story-state-ledger__mode-toggle" onClick={() => onModeChange(expanded ? 'preview' : 'expanded')}>
            {expanded ? <ChevronUp aria-hidden="true" className="size-3.5" /> : <ChevronDown aria-hidden="true" className="size-3.5" />}
            {expanded ? t('storyStage.state.collapseToPreview') : t('storyStage.state.expandAll', { count: hidden.length })}
          </button>
        </>
      ) : null}
    </div>
  )
}

function StateReveal({ open, children, className }: { open: boolean; children: ReactNode; className?: string }) {
  const reducedMotion = useReducedMotionConfig()
  return (
    <motion.div initial={false} animate={{ gridTemplateRows: open ? '1fr' : '0fr', opacity: open ? 1 : 0 }} transition={{ type: 'tween', duration: reducedMotion ? 0 : 0.16, ease: novaEase }} aria-hidden={!open} inert={!open} className={className} style={{ display: 'grid' }}>
      <div className="min-h-0 overflow-hidden">{children}</div>
    </motion.div>
  )
}

const GROUP_ICONS: Record<string, typeof Gauge> = { overview: Gauge, holdings: Package, details: AlignLeft }

function LedgerSectionBlock({ group, decorated }: { group: LedgerFieldGroup; decorated: boolean }) {
  const { t } = useTranslation()
  const label = group.custom ? group.key : t(`storyStage.state.group.${group.key}`)
  const compact = group.fields.every(({ renderer }) => renderer === 'inline' || renderer === 'stat')
  const Icon = group.custom ? Tag : GROUP_ICONS[group.key] ?? Tag
  const columns = group.fields.length === 4 ? 2 : Math.min(3, group.fields.length)
  return (
    <section aria-label={label} data-decorated={decorated || undefined} data-compact={compact || undefined} className="story-state-ledger__section">
      {decorated ? (
        <header className="story-state-ledger__section-header">
          <Icon aria-hidden="true" className="story-state-ledger__section-icon" />
          <h3 className="story-state-ledger__section-title">{label}</h3>
        </header>
      ) : null}
      <div className="story-state-ledger__grid" data-group={group.custom ? 'custom' : group.key} style={{ '--story-state-field-columns': columns } as CSSProperties}>
        {group.fields.map((item) => <LedgerFieldView key={item.id} item={item} />)}
      </div>
    </section>
  )
}

function ActorLorePreview({ actorId, name, context, variant = 'details' }: { actorId: string; name: string; context: ActorLoreContext; variant?: 'details' | 'cover' }) {
  const { t } = useTranslation()
  const id = actorId === 'protagonist' && context.protagonist?.mode === 'lore' ? context.protagonist.source_lore_item_id : undefined
  const nameKey = name.trim().toLowerCase()
  const item = context.items.find((e) => e.type === 'character' && (id ? e.id === id : e.name.trim().toLowerCase() === nameKey))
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
    if (!cover) return null
    return (
      <aside aria-label={t('storyStage.state.lore.title')} className="story-state-ledger__cover relative mx-auto w-full min-w-0 max-w-48">
        {cover}
        {context.onOpenItem ? (
          <Button type="button" variant="secondary" size="icon-sm" className="story-state-ledger__action absolute right-1.5 top-1.5 shadow-sm" aria-label={t('storyStage.state.lore.open')} title={t('storyStage.state.lore.open')} onClick={() => context.onOpenItem?.(item.id)}>
            <ArrowUpRight />
          </Button>
        ) : null}
      </aside>
    )
  }

  return (
    <aside aria-label={t('storyStage.state.lore.title')} className="min-w-0 p-3">
      <Card size="sm">
        <CardHeader>
          <CardTitle className="flex items-center gap-2"><BookUser className="size-4 shrink-0" aria-hidden="true" />{t('storyStage.state.lore.title')}</CardTitle>
          <CardDescription>{t('storyStage.state.lore.current')}</CardDescription>
        </CardHeader>
        <CardContent className="flex min-w-0 flex-col gap-3">
          {cover ? <div className="mx-auto w-full max-w-48">{cover}</div> : null}
          <p className="font-medium [overflow-wrap:anywhere]">{item.name}</p>
          <p className="whitespace-pre-wrap text-sm leading-relaxed text-muted-foreground [overflow-wrap:anywhere]">{item.brief_description.trim() || t('storyStage.state.lore.noDescription')}</p>
        </CardContent>
        {context.onOpenItem ? (
          <CardFooter><Button variant="outline" size="sm" onClick={() => context.onOpenItem?.(item.id)}>{t('storyStage.state.lore.open')}<ArrowUpRight data-icon="inline-end" /></Button></CardFooter>
        ) : null}
      </Card>
    </aside>
  )
}

function ActorArchiveList({ entries }: { entries: ActorArchiveEntry[] }) {
  const { t } = useTranslation()
  if (!entries.length) return null
  const title = t('storyStage.state.archive.title', { count: entries.length })
  return (
    <Collapsible className="group/archive min-w-0 border-t border-[var(--nova-border-soft)]">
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
          {entries.map((entry) => (
            <article key={entry.actorId} aria-label={entry.name} className="min-w-0 rounded-[10px] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2.5">
              <div className="flex min-w-0 items-baseline justify-between gap-2">
                <h4 className="min-w-0 truncate text-xs font-medium text-[var(--nova-text)]">{entry.name}</h4>
                <code className="shrink-0 text-[9px] text-[var(--nova-text-faint)]">{entry.actorId}</code>
              </div>
              {entry.reason ? <p className="mt-1 text-[10px] leading-4 text-[var(--nova-text-muted)]">{entry.reason}</p> : null}
              {entry.sourceTurnId ? <p className="mt-1 truncate text-[9px] text-[var(--nova-text-faint)]">{t('storyStage.state.archive.source')}: <code>{entry.sourceTurnId}</code></p> : null}
            </article>
          ))}
        </div>
      </CollapsibleContent>
    </Collapsible>
  )
}

function StateSectionEmpty({ label }: { label: string }) {
  return <Empty className="min-h-20"><EmptyHeader><EmptyMedia variant="icon"><Sparkles /></EmptyMedia><EmptyDescription>{label}</EmptyDescription></EmptyHeader></Empty>
}

function stateStatusLabel(snapshot: Snapshot | null, changeCount: number, t: ReturnType<typeof useTranslation>['t']) {
  const status = snapshot?.current_turn?.state_status
  if (status !== 'pending' && status !== 'failed') return t('storyStage.state.changesTitle', { count: changeCount })
  const turnId = snapshot?.current_turn?.id, turns = snapshot?.turns || []
  const idx = turnId ? turns.findIndex((turn) => turn.id === turnId) : -1
  const turn = idx >= 0 ? (snapshot?.turn_start || 0) + idx + 1 : snapshot?.turn_count ?? Math.max(turns.length, turnId ? 1 : 0)
  return t(status === 'pending' ? 'storyStage.state.syncing' : 'storyStage.state.failed', { turn })
}
