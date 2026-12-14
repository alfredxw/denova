import { useCallback, useEffect, useMemo, useRef, useState, type PointerEvent as ReactPointerEvent, type ReactNode, type RefObject } from 'react'
import { ArrowLeft, ChevronDown, ChevronUp, Crosshair, GitBranch, Move, Plus, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useIsMobile } from '@/hooks/useIsMobile'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import type { BranchSummary, PlotNode, Snapshot } from '../types'
import { CreateBranchDialog } from './branching/CreateBranchDialog'
import { branchCreationSourceFromPlotNode, branchDisplayName, plotNodesFromSnapshot, type BranchCreationSource } from './branching/model'

export interface BranchTimelineProps {
  projectId: string
  snapshot: Snapshot | null
  branches: BranchSummary[]
  currentBranchId: string
  onSwitchBranch: (branchId: string) => void
  onCreateBranch: (turnId: string, title: string, customAgentId?: string) => void | Promise<void>
  onDeleteBranch: (branchId: string) => void
  expanded?: boolean
  fill?: boolean
  onExpandedChange?: (expanded: boolean) => void
  variant?: 'panel' | 'workspace'
  onBackToStory?: () => void
  headerControls?: ReactNode
}

interface TimelineRow { branchId: string; branch?: BranchSummary; nodes: PlotNode[]; startColumn: number; empty: boolean; color: string; colorSoft: string }
interface PositionedNode { node: PlotNode; row: number; column: number; x: number; y: number; color: string; colorSoft: string }
interface EmptyBranchMarker { branch: BranchSummary; row: number; column: number; x: number; y: number; color: string; colorSoft: string; from?: PositionedNode }
interface GraphMetrics { columnWidth: number; laneHeight: number; nodeCardWidth: number; nodeDotX: number; nodeCenterY: number; left: number; top: number; right: number; bottom: number }
interface GraphLayout {
  rows: TimelineRow[]
  positionedNodes: PositionedNode[]
  nodeById: Map<string, PositionedNode>
  connections: Array<{ from: PositionedNode; to: PositionedNode | EmptyBranchMarker; branchChanged: boolean; color: string; dashed?: boolean }>
  emptyBranches: EmptyBranchMarker[]
  width: number
  height: number
  metrics: GraphMetrics
}

const DEFAULT_GRAPH_METRICS: GraphMetrics = {
  columnWidth: 220, laneHeight: 74, nodeCardWidth: 176, nodeDotX: 18, nodeCenterY: 26,
  left: 32, top: 26, right: 72, bottom: 24,
}
const BRANCH_COLORS = [
  { color: '#7fa7d9', soft: 'rgba(127,167,217,0.14)' },
  { color: '#d6aa62', soft: 'rgba(214,170,98,0.14)' },
  { color: '#81b38d', soft: 'rgba(129,179,141,0.14)' },
  { color: '#c98c8c', soft: 'rgba(201,140,140,0.14)' },
  { color: '#a795d8', soft: 'rgba(167,149,216,0.14)' },
  { color: '#72b8b7', soft: 'rgba(114,184,183,0.14)' },
]

export function BranchTimeline(props: BranchTimelineProps) {
  return useIsMobile() ? <MobileBranchTimeline {...props} /> : <DesktopBranchTimeline {...props} />
}

/** Scrollable route list on touch screens using the same graph and branch commands. */
function MobileBranchTimeline({ projectId, snapshot, branches, currentBranchId, onSwitchBranch, onCreateBranch, onDeleteBranch, onBackToStory, headerControls }: BranchTimelineProps) {
  const { t } = useTranslation()
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [creationSource, setCreationSource] = useState<BranchCreationSource | null>(null)
  const [deleteOpen, setDeleteOpen] = useState(false)
  const nodes = useMemo(() => plotNodesFromSnapshot(snapshot, t), [snapshot, t])
  const routes = [...new Map([...(snapshot?.graph?.branches ?? []), ...branches].map((b) => [b.id, b])).values()]
  const current = routes.find((b) => b.id === currentBranchId)
  const labels = { main: t('branchTimeline.mainBranch'), unknown: t('branchTimeline.unknownBranch') }
  const visibleNodes = useMemo(() => {
    const byId = new Map(nodes.map((n) => [n.id, n]))
    const path = new Set<string>()
    for (let id = current?.head || current?.from_event; id && !path.has(id); id = byId.get(id)?.parent_id) path.add(id)
    return nodes.filter((n) => path.has(n.id) || n.branch_id === currentBranchId)
  }, [current?.head, current?.from_event, nodes, currentBranchId])
  const emptyBranch = current && isEmptyBranch(current, nodes)

  return (
    <section className="flex h-full min-h-0 min-w-0 flex-col bg-background" aria-label={t('branchTimeline.title')}>
      <header className="flex shrink-0 flex-col gap-2 border-b p-3">
        <div className="flex items-center gap-2">
          {onBackToStory ? <Button variant="ghost" onClick={onBackToStory}><ArrowLeft />{t('branchTimeline.backToStory')}</Button> : null}
          <h2 className="ml-auto text-sm font-medium">{t('branchTimeline.title')}</h2>
        </div>
        {headerControls}
        <Select value={currentBranchId} onValueChange={(id) => { setSelectedId(null); onSwitchBranch(id) }}>
          <SelectTrigger className="w-full" aria-label={t('branchTimeline.title')}><GitBranch /><SelectValue /></SelectTrigger>
          <SelectContent><SelectGroup>{routes.map((b) => <SelectItem key={b.id} value={b.id}>{branchDisplayName(b, labels)}</SelectItem>)}</SelectGroup></SelectContent>
        </Select>
      </header>
      <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain p-3">
        {emptyBranch ? (
          <div className="mb-3 flex items-center justify-between gap-2 rounded-lg border p-3 text-sm text-muted-foreground">
            <span>{t('branchTimeline.emptyBranch')}</span>
            <Button variant="ghost" aria-label={t('branchTimeline.deleteEmptyBranch')} onClick={() => setDeleteOpen(true)}><Trash2 /></Button>
          </div>
        ) : null}
        {visibleNodes.length ? (
          <ol className="flex flex-col gap-2">
            {visibleNodes.map((node, index) => (
              <li key={node.id} className="overflow-hidden rounded-xl border">
                <button type="button" className="flex w-full min-w-0 items-center gap-3 p-3 text-left" aria-expanded={selectedId === node.id} onClick={() => setSelectedId(selectedId === node.id ? null : node.id)}>
                  <span className="shrink-0 text-xs tabular-nums text-muted-foreground">{index + 1}</span>
                  <span className="min-w-0 flex-1">
                    <span className="block break-words text-sm font-medium">{node.title}</span>
                    <span className="mt-1 block text-xs text-muted-foreground">
                      {node.id === current?.head ? t('branchTimeline.currentNode') : branchDisplayName(routes.find((b) => b.id === node.branch_id), labels)}
                      {node.terminal ? ` · ${t('branchTimeline.terminalBadge')}` : ''}
                    </span>
                  </span>
                  <ChevronDown className={`size-4 shrink-0 ${selectedId === node.id ? 'rotate-180' : ''}`} />
                </button>
                {selectedId === node.id ? (
                  <div className="flex flex-col gap-3 border-t p-3">
                    <p className="whitespace-pre-wrap break-words text-sm leading-relaxed text-muted-foreground">{node.summary}</p>
                    <Button variant="outline" className="w-full" onClick={() => setCreationSource(branchCreationSourceFromPlotNode(node))}><Plus />{t('branchTimeline.createBranch')}</Button>
                  </div>
                ) : null}
              </li>
            ))}
          </ol>
        ) : <p className="p-4 text-center text-sm text-muted-foreground">{t('branchTimeline.noNodes')}</p>}
      </div>
      <CreateBranchDialog projectId={projectId} source={creationSource} onClose={() => setCreationSource(null)} onCreate={(s, title, agentId) => onCreateBranch(s.turnId, title, agentId)} />
      <ConfirmDialog open={deleteOpen} onOpenChange={setDeleteOpen} title={t('branchTimeline.deleteEmptyBranch')} description={t('branchTimeline.confirmDeleteEmpty', { name: branchDisplayName(current, labels) })} confirmLabel={t('common.delete')} tone="danger" onConfirm={() => { if (emptyBranch) return onDeleteBranch(current.id) }} />
    </section>
  )
}

function DesktopBranchTimeline({
  projectId, snapshot, branches, currentBranchId, onSwitchBranch, onCreateBranch, onDeleteBranch,
  expanded: controlledExpanded, fill = false, onExpandedChange, variant = 'panel', onBackToStory, headerControls,
}: BranchTimelineProps) {
  const { t } = useTranslation()
  const [internalExpanded, setInternalExpanded] = useState(false)
  const [selectedNodeId, setSelectedNodeId] = useState<string | null>(null)
  const [selectedNodeSnapshot, setSelectedNodeSnapshot] = useState<PlotNode | null>(null)
  const [branchCreationSource, setBranchCreationSource] = useState<BranchCreationSource | null>(null)
  const [deleteBranchTarget, setDeleteBranchTarget] = useState<BranchSummary | null>(null)
  const scrollRef = useRef<HTMLDivElement | null>(null)

  const graphNodes = useMemo(() => plotNodesFromSnapshot(snapshot, t), [snapshot, t])
  const graphBranches = useMemo(() => buildGraphBranches(snapshot, branches, graphNodes), [branches, graphNodes, snapshot])
  const selectedNode = graphNodes.find((n) => n.id === selectedNodeId) || (selectedNodeSnapshot?.id === selectedNodeId ? selectedNodeSnapshot : null)
  const workspaceMode = variant === 'workspace'
  const expanded = workspaceMode ? true : controlledExpanded ?? internalExpanded
  const scrollSize = useElementSize(scrollRef, expanded)
  useDragScroll(scrollRef, expanded)
  const emptyBranchCount = graphBranches.filter((b) => isEmptyBranch(b, graphNodes)).length
  const metrics = useMemo(() => buildGraphMetrics(scrollSize.width), [scrollSize.width])
  const layout = useMemo(() => buildGraphLayout(graphNodes, graphBranches, metrics, scrollSize), [graphBranches, graphNodes, metrics, scrollSize])
  const nodeOrderByID = useMemo(() => new Map(graphNodes.map((n, i) => [n.id, i + 1])), [graphNodes])

  const currentPositionedNode = useMemo(() => {
    const branchHead = graphBranches.find((b) => b.id === currentBranchId)?.head
    return layout.positionedNodes.find((i) => i.node.id === selectedNodeId)
      || layout.positionedNodes.find((i) => i.node.id === branchHead)
      || layout.positionedNodes.find((i) => i.node.current && i.node.branch_id === currentBranchId)
      || layout.positionedNodes.find((i) => i.node.branch_id === currentBranchId && i.node.head)
      || null
  }, [currentBranchId, graphBranches, layout.positionedNodes, selectedNodeId])

  const recenter = useCallback(() => {
    const scroller = scrollRef.current
    if (!scroller || !currentPositionedNode) return
    scrollElementTo(scroller, Math.max(0, currentPositionedNode.x - scroller.clientWidth * 0.35), Math.max(0, currentPositionedNode.y - scroller.clientHeight * 0.45), 'smooth')
  }, [currentPositionedNode])

  useEffect(() => {
    if (!expanded || !currentPositionedNode) return
    window.requestAnimationFrame(recenter)
  }, [currentPositionedNode, expanded, recenter])

  const setExpanded = (next: boolean) => {
    if (workspaceMode) return
    if (controlledExpanded === undefined) setInternalExpanded(next)
    onExpandedChange?.(next)
  }

  const selectNode = useCallback((node: PlotNode) => {
    setSelectedNodeId(node.id)
    setSelectedNodeSnapshot(node)
    if (node.branch_id !== currentBranchId) onSwitchBranch(node.branch_id)
  }, [currentBranchId, onSwitchBranch])

  const formatBranch = (branch?: BranchSummary) => branchDisplayName(branch, { main: t('branchTimeline.mainBranch'), unknown: t('branchTimeline.unknownBranch') })

  return (
    <div className={`${workspaceMode ? 'h-full min-h-0 border-0 p-4' : `${fill ? 'h-full min-h-0' : expanded ? 'h-[min(260px,calc(100vh-96px))] min-h-[180px]' : 'h-[48px]'} border-t px-3 py-2 transition-[height] sm:px-4`} flex flex-col border-[var(--nova-border)] bg-[var(--nova-surface)]`}>
      <div className="flex items-center justify-between gap-2 text-xs text-[var(--nova-text-faint)]">
        {workspaceMode ? (
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <div className="flex items-center gap-1.5 rounded-[var(--nova-radius)] px-1.5 py-1 font-medium text-[var(--nova-text)]">
              <GitBranch className="h-3.5 w-3.5 text-[var(--nova-accent-blue)]" />{t('branchTimeline.title')}
            </div>
            {headerControls}
            {onBackToStory && (
              <Button variant="outline" size="xs" className="nova-nav-item gap-1.5 border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]" onClick={onBackToStory}>
                <ArrowLeft className="h-3.5 w-3.5" />{t('branchTimeline.backToStory')}
              </Button>
            )}
          </div>
        ) : (
          <button type="button" className="nova-nav-item flex items-center gap-1.5 rounded-[var(--nova-radius)] px-1.5 py-1 font-medium text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]" onClick={() => setExpanded(!expanded)}>
            <GitBranch className="h-3.5 w-3.5 text-[var(--nova-accent-blue)]" />{t('branchTimeline.title')}
            {expanded ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronUp className="h-3.5 w-3.5" />}
          </button>
        )}
        <div className="flex min-w-0 flex-1 items-center justify-end gap-2 overflow-hidden">
          <span className="truncate text-[var(--nova-text-faint)]">{t('branchTimeline.nodeCount', { count: graphNodes.length || snapshot?.turns?.length || 0 })}</span>
          {emptyBranchCount > 0 && <Badge variant="outline" className="hidden border-[var(--nova-accent)]/35 bg-[var(--nova-accent)]/10 text-[var(--nova-accent)] sm:inline-flex">{t('branchTimeline.emptyBranchCount', { count: emptyBranchCount })}</Badge>}
        </div>
      </div>

      {expanded && (
        <div className="mt-2 flex min-h-0 flex-1 flex-col overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] shadow-[var(--nova-shadow)]">
          <div className="nova-topbar flex min-h-10 shrink-0 flex-wrap items-center justify-between gap-2 border-b px-3 py-1.5 sm:px-4">
            <div className="flex min-w-0 flex-1 items-center gap-2 overflow-x-auto">
              {layout.rows.map((row) => (
                <button
                  key={row.branchId} type="button"
                  className={`nova-nav-item flex h-7 max-md:min-h-9 shrink-0 items-center gap-2 rounded-[var(--nova-radius)] border px-2 text-xs transition ${row.branchId === currentBranchId ? 'is-active text-[var(--nova-text)]' : 'border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]'}`}
                  style={row.branchId === currentBranchId ? { borderColor: row.color, background: row.colorSoft } : undefined}
                  onClick={() => onSwitchBranch(row.branchId)}
                >
                  <span className="h-2.5 w-2.5 rounded-full shadow-[0_0_10px_currentColor]" style={{ background: row.color, color: row.color }} />
                  <span className="max-w-32 truncate">{formatBranch(row.branch)}</span>
                  <span className="text-[var(--nova-text-faint)]">{row.nodes.length}</span>
                </button>
              ))}
              {layout.rows.length === 0 && <span className="text-xs text-[var(--nova-text-faint)]">{t('branchTimeline.noRoutes')}</span>}
            </div>
            <span className="hidden shrink-0 items-center gap-1.5 text-xs text-[var(--nova-text-faint)] sm:flex">
              <Move className="h-3.5 w-3.5" />{t('branchTimeline.dragHint')}
            </span>
          </div>

          <div ref={scrollRef} className="min-h-0 flex-1 cursor-grab select-none overflow-auto overscroll-contain bg-[var(--nova-surface-2)] touch-none active:cursor-grabbing" data-testid="branch-graph-scroll">
            <div data-testid="branch-graph-canvas" data-edge-count={layout.connections.length} className="relative min-w-max" style={{ width: layout.width, height: layout.height }}>
              <div className="pointer-events-none absolute inset-0 bg-[radial-gradient(circle_at_1px_1px,rgba(163,163,163,0.12)_1px,transparent_0)] [background-size:18px_18px]" />
              <svg className="pointer-events-none absolute inset-0 overflow-visible" width={layout.width} height={layout.height} aria-hidden="true">
                {layout.connections.map((c) => (
                  <path
                    key={`${c.from.node.id}-${'node' in c.to ? c.to.node.id : c.to.branch.id}`}
                    d={connectionPath(c.from, c.to, layout.metrics)}
                    fill="none" stroke={c.color} strokeWidth={c.branchChanged ? 2.6 : 2}
                    strokeDasharray={c.dashed ? '4 6' : undefined} strokeLinecap="round" strokeLinejoin="round" opacity={0.9}
                  />
                ))}
              </svg>

              {layout.positionedNodes.map(({ node, x, y, color, colorSoft }) => (
                <button
                  key={node.id} type="button" data-no-drag onClick={() => selectNode(node)}
                  className={`absolute z-10 flex h-[52px] cursor-pointer items-center gap-2 overflow-hidden rounded-[var(--nova-radius)] border px-3 py-1.5 text-left shadow-[0_8px_18px_rgba(0,0,0,0.20)] backdrop-blur transition ${node.id === selectedNodeId ? 'text-[var(--nova-text)] ring-2 ring-white/10' : node.current ? 'text-[var(--nova-text)]' : 'border-[var(--nova-border)] text-[var(--nova-text-muted)] hover:border-[var(--nova-active)] hover:text-[var(--nova-text)]'}`}
                  style={{
                    left: x, top: y, width: layout.metrics.nodeCardWidth,
                    background: node.id === selectedNodeId ? `linear-gradient(180deg, rgba(50,50,50,0.96), ${colorSoft})` : colorSoft,
                    borderColor: node.id === selectedNodeId || node.current ? color : undefined,
                    boxShadow: node.id === selectedNodeId ? `0 10px 24px rgba(0,0,0,0.28), 0 0 0 1px ${color}33` : undefined,
                  }}
                  aria-label={t('branchTimeline.nodeAria', {
                    index: nodeOrderByID.get(node.id) || 1, title: node.title,
                    state: node.current ? t('branchTimeline.currentNode') : node.terminal ? t('branchTimeline.terminalNode') : '',
                  })}
                >
                  <span className="h-2.5 w-2.5 shrink-0 rounded-full shadow-[0_0_14px_currentColor]" style={{ background: color, color }} />
                  <span className="min-w-0 flex-1 overflow-hidden">
                    <span className="block truncate text-[12px] leading-4 font-medium">{node.title}</span>
                    <span className="mt-0.5 block truncate text-[11px] leading-4 text-[var(--nova-text-faint)]">{node.summary || t('branchTimeline.nodeFallback')}</span>
                  </span>
                  {node.terminal && <Badge variant="outline" className="h-5 max-w-14 shrink-0 border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-1.5 text-[10px] text-[var(--nova-danger)]">{t('branchTimeline.terminalBadge')}</Badge>}
                  {node.head && <Badge variant="outline" className="h-5 max-w-12 shrink-0 border-[var(--nova-border)] bg-[var(--nova-surface)] px-1.5 text-[10px] text-[var(--nova-text-muted)]">HEAD</Badge>}
                </button>
              ))}

              {layout.emptyBranches.map((empty) => (
                <div
                  key={empty.branch.id}
                  className="absolute z-10 flex h-[38px] cursor-grab items-center gap-2 rounded-[var(--nova-radius)] border border-dashed px-3 text-xs text-[var(--nova-text-muted)] active:cursor-grabbing"
                  style={{ left: empty.x, top: empty.y + 5, width: layout.metrics.nodeCardWidth, borderColor: empty.color, background: empty.colorSoft }}
                >
                  <span className="h-2.5 w-2.5 rounded-full" style={{ background: empty.color }} />
                  <span className="min-w-0 flex-1 truncate">{t('branchTimeline.emptyBranch')}</span>
                  <button
                    type="button" data-no-drag onClick={() => setDeleteBranchTarget(empty.branch)}
                    className="rounded p-1 text-[var(--nova-danger)] opacity-75 hover:bg-[var(--nova-danger-bg)] hover:opacity-100"
                    aria-label={t('branchTimeline.deleteEmptyBranchWithName', { name: formatBranch(empty.branch) })}
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                  </button>
                </div>
              ))}

              {layout.rows.length === 0 && <span className="absolute left-6 top-6 text-xs text-[var(--nova-text-faint)]">{t('branchTimeline.noNodes')}</span>}
            </div>
          </div>

          <div className="flex min-h-[48px] shrink-0 items-center justify-between gap-3 border-t border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 text-xs text-[var(--nova-text-faint)] sm:px-4">
            {selectedNode ? (
              <div className="min-w-0">
                <span className="text-[var(--nova-text)]">{t('branchTimeline.selectedNode')}</span>
                <span className="truncate">{selectedNode.title}</span>
              </div>
            ) : <span>{t('branchTimeline.selectHint')}</span>}
            <Button size="xs" variant="outline" className="nova-nav-item shrink-0 gap-1.5 border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] sm:hidden" onClick={recenter} disabled={!currentPositionedNode} aria-label={t('branchTimeline.recenter')}>
              <Crosshair className="h-3.5 w-3.5" />
            </Button>
            {graphBranches.length <= 1
              ? <div className="hidden flex-1 text-center text-[11px] text-[var(--nova-text-faint)] sm:block">{t('branchTimeline.linearRoute')}</div>
              : <MiniMap layout={layout} scrollRef={scrollRef} ariaLabel={t('branchTimeline.minimap')} />}
            {selectedNode && (
              <Button size="xs" className="shrink-0 gap-1.5 border border-[var(--nova-border)] bg-[var(--nova-active)] text-[var(--nova-text)] hover:bg-[var(--nova-hover)]" onClick={() => setBranchCreationSource(branchCreationSourceFromPlotNode(selectedNode))}>
                <Plus className="h-3.5 w-3.5" />{t('branchTimeline.createBranch')}
              </Button>
            )}
          </div>
        </div>
      )}

      <CreateBranchDialog projectId={projectId} source={branchCreationSource} onClose={() => setBranchCreationSource(null)} onCreate={(s, title, agentId) => onCreateBranch(s.turnId, title, agentId)} />
      <ConfirmDialog
        open={Boolean(deleteBranchTarget)}
        onOpenChange={(open) => { if (!open) setDeleteBranchTarget(null) }}
        title={t('branchTimeline.deleteEmptyBranch')}
        description={t('branchTimeline.confirmDeleteEmpty', { name: deleteBranchTarget ? formatBranch(deleteBranchTarget) : '' })}
        confirmLabel={t('common.delete')} tone="danger"
        onConfirm={() => {
          if (!deleteBranchTarget) return
          onDeleteBranch(deleteBranchTarget.id)
          if (selectedNode?.branch_id === deleteBranchTarget.id) setSelectedNodeId(null)
        }}
      />
    </div>
  )
}

function MiniMap({ layout, scrollRef, ariaLabel }: { layout: GraphLayout; scrollRef: RefObject<HTMLDivElement | null>; ariaLabel: string }) {
  const [viewport, setViewport] = useState({ left: 0, top: 0, width: 100, height: 100 })
  const draggingRef = useRef(false)

  const updateViewport = useCallback(() => {
    const scroller = scrollRef.current
    if (!scroller || layout.width <= 0 || layout.height <= 0) return
    setViewport({
      left: (scroller.scrollLeft / layout.width) * 100,
      top: (scroller.scrollTop / layout.height) * 100,
      width: Math.min(100, (scroller.clientWidth / layout.width) * 100),
      height: Math.min(100, (scroller.clientHeight / layout.height) * 100),
    })
  }, [layout.height, layout.width, scrollRef])

  useEffect(() => {
    const scroller = scrollRef.current
    if (!scroller) return
    updateViewport()
    scroller.addEventListener('scroll', updateViewport, { passive: true })
    const observer = new ResizeObserver(updateViewport)
    observer.observe(scroller)
    return () => { scroller.removeEventListener('scroll', updateViewport); observer.disconnect() }
  }, [scrollRef, updateViewport])

  const moveTo = (event: ReactPointerEvent<HTMLDivElement>) => {
    const scroller = scrollRef.current
    if (!scroller) return
    const rect = event.currentTarget.getBoundingClientRect()
    const rx = Math.min(1, Math.max(0, (event.clientX - rect.left) / rect.width))
    const ry = Math.min(1, Math.max(0, (event.clientY - rect.top) / rect.height))
    scrollElementTo(scroller, Math.max(0, rx * layout.width - scroller.clientWidth / 2), Math.max(0, ry * layout.height - scroller.clientHeight / 2), draggingRef.current ? 'auto' : 'smooth')
  }

  return (
    <div
      className="group relative hidden h-10 min-w-[220px] max-w-[380px] flex-1 cursor-crosshair overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] shadow-[inset_0_1px_0_rgba(255,255,255,0.06),0_8px_22px_rgba(0,0,0,0.20)] sm:block"
      onPointerDown={(e) => { draggingRef.current = true; e.currentTarget.setPointerCapture(e.pointerId); moveTo(e) }}
      onPointerMove={(e) => { if (draggingRef.current) moveTo(e) }}
      onPointerUp={(e) => { draggingRef.current = false; e.currentTarget.releasePointerCapture(e.pointerId) }}
      onPointerCancel={() => { draggingRef.current = false }}
      aria-label={ariaLabel}
    >
      <div className="pointer-events-none absolute inset-0 bg-[linear-gradient(180deg,rgba(255,255,255,0.045),rgba(255,255,255,0)_42%),radial-gradient(circle_at_50%_0%,rgba(186,186,186,0.12),transparent_62%)]" />
      <div className="pointer-events-none absolute inset-x-0 top-0 h-px bg-white/10" />
      <div className="pointer-events-none absolute inset-y-0 left-0 w-8 bg-gradient-to-r from-[var(--nova-surface-2)] to-transparent" />
      <div className="pointer-events-none absolute inset-y-0 right-0 w-8 bg-gradient-to-l from-[var(--nova-surface-2)] to-transparent" />
      <svg className="absolute inset-0 h-full w-full px-2 py-1.5" viewBox={`0 0 ${layout.width} ${layout.height}`} preserveAspectRatio="none" aria-hidden="true">
        <defs>
          <filter id="nova-minimap-soft-glow" x="-20%" y="-80%" width="140%" height="260%">
            <feGaussianBlur stdDeviation="1.6" result="blur" />
            <feMerge><feMergeNode in="blur" /><feMergeNode in="SourceGraphic" /></feMerge>
          </filter>
        </defs>
        {layout.connections.map((c) => (
          <path
            key={`mini-${c.from.node.id}-${'node' in c.to ? c.to.node.id : c.to.branch.id}`}
            d={connectionPath(c.from, c.to, layout.metrics)} fill="none" stroke={c.color}
            strokeWidth={c.branchChanged ? 5 : 4} strokeDasharray={c.dashed ? '10 12' : undefined}
            strokeLinecap="round" strokeLinejoin="round" opacity={c.dashed ? 0.18 : 0.34}
          />
        ))}
        {layout.positionedNodes.map((item) => (
          <circle
            key={`mini-node-${item.node.id}`}
            cx={item.x + layout.metrics.nodeDotX} cy={item.y + layout.metrics.nodeCenterY}
            r={item.node.current || item.node.head ? 6 : 4.5}
            fill={item.node.current ? 'var(--nova-text)' : item.color}
            opacity={item.node.current ? 0.95 : 0.62}
            filter={item.node.current ? 'url(#nova-minimap-soft-glow)' : undefined}
          />
        ))}
      </svg>
      <div
        className="absolute rounded-[5px] border border-white/45 bg-white/10 shadow-[0_0_0_1px_rgba(0,0,0,0.35),0_0_18px_rgba(216,216,216,0.16),inset_0_1px_0_rgba(255,255,255,0.22)] transition-all duration-150 group-active:duration-0"
        style={{ left: `${viewport.left}%`, top: `${viewport.top}%`, width: `${viewport.width}%`, height: `${viewport.height}%` }}
      />
      <div className="pointer-events-none absolute inset-0 rounded-md ring-1 ring-black/30" />
    </div>
  )
}

function buildGraphMetrics(viewportWidth: number): GraphMetrics {
  if (viewportWidth > 0 && viewportWidth < 640) {
    const nodeCardWidth = Math.max(152, Math.min(DEFAULT_GRAPH_METRICS.nodeCardWidth, viewportWidth - 72))
    return { columnWidth: Math.max(nodeCardWidth + 26, 190), laneHeight: 76, nodeCardWidth, nodeDotX: 18, nodeCenterY: 24, left: 24, top: 28, right: 28, bottom: 28 }
  }
  return viewportWidth >= 1180 ? { ...DEFAULT_GRAPH_METRICS, columnWidth: 270, right: 112 } : DEFAULT_GRAPH_METRICS
}

function buildGraphLayout(nodes: PlotNode[], branches: BranchSummary[], metrics = DEFAULT_GRAPH_METRICS, viewport = { width: 0, height: 0 }): GraphLayout {
  const columnById = buildNodeColumns(nodes)
  const rowsByBranch = new Map<string, TimelineRow>()
  for (const [index, branch] of branches.entries()) {
    const p = BRANCH_COLORS[index % BRANCH_COLORS.length]
    rowsByBranch.set(branch.id, {
      branchId: branch.id, branch, nodes: [],
      startColumn: Math.max(0, branch.from_event ? (columnById.get(branch.from_event) ?? 0) + 1 : 0),
      empty: isEmptyBranch(branch, nodes), color: p.color, colorSoft: p.soft,
    })
  }
  for (const node of nodes) {
    if (!rowsByBranch.has(node.branch_id)) {
      const p = BRANCH_COLORS[rowsByBranch.size % BRANCH_COLORS.length]
      rowsByBranch.set(node.branch_id, { branchId: node.branch_id, nodes: [], startColumn: 0, empty: false, color: p.color, colorSoft: p.soft })
    }
    rowsByBranch.get(node.branch_id)!.nodes.push(node)
  }

  const rows = Array.from(rowsByBranch.values()).map((row) => ({
    ...row,
    nodes: row.nodes.sort((a, b) => ((columnById.get(a.id) ?? 0) - (columnById.get(b.id) ?? 0)) || a.id.localeCompare(b.id)),
  }))

  const displayColumnById = new Map<string, number>()
  for (const row of rows) {
    let prev = -1
    for (const node of row.nodes) {
      const col = Math.max(columnById.get(node.id) ?? 0, prev + 1)
      displayColumnById.set(node.id, col)
      prev = col
    }
  }
  let maxColumn = 0
  for (const node of nodes) maxColumn = Math.max(maxColumn, displayColumnById.get(node.id) ?? 0)
  for (const row of rows) maxColumn = Math.max(maxColumn, row.startColumn)

  const positionedNodes: PositionedNode[] = []
  const nodeById = new Map<string, PositionedNode>()
  rows.forEach((row, rowIndex) => {
    for (const node of row.nodes) {
      const column = displayColumnById.get(node.id) ?? 0
      const item: PositionedNode = { node, row: rowIndex, column, x: metrics.left + column * metrics.columnWidth, y: metrics.top + rowIndex * metrics.laneHeight, color: row.color, colorSoft: row.colorSoft }
      positionedNodes.push(item)
      nodeById.set(node.id, item)
    }
  })

  const connections: GraphLayout['connections'] = []
  const seen = new Set<string>()
  const addConnection = (from: PositionedNode | undefined, to: PositionedNode | EmptyBranchMarker | undefined, color: string, dashed = false) => {
    if (!from || !to) return
    const key = `${from.node.id}->${'node' in to ? to.node.id : to.branch.id}`
    if (seen.has(key)) return
    seen.add(key)
    connections.push({ from, to, branchChanged: 'node' in to ? from.node.branch_id !== to.node.branch_id : true, color, dashed })
  }
  for (const p of positionedNodes) if (p.node.parent_id) addConnection(nodeById.get(p.node.parent_id), p, p.color)
  for (const row of rows) for (let i = 1; i < row.nodes.length; i += 1) addConnection(nodeById.get(row.nodes[i - 1].id), nodeById.get(row.nodes[i].id), row.color)

  const emptyBranches: EmptyBranchMarker[] = rows.flatMap((row, rowIndex) => !row.branch || !row.empty ? [] : [{
    branch: row.branch, row: rowIndex, column: row.startColumn,
    x: metrics.left + row.startColumn * metrics.columnWidth, y: metrics.top + rowIndex * metrics.laneHeight,
    color: row.color, colorSoft: row.colorSoft, from: row.branch.from_event ? nodeById.get(row.branch.from_event) : undefined,
  }])
  for (const empty of emptyBranches) addConnection(empty.from, empty, empty.color, true)

  return {
    rows, positionedNodes, nodeById, connections, emptyBranches, metrics,
    width: Math.max(viewport.width || 0, metrics.left + metrics.right + (maxColumn + 1) * metrics.columnWidth + metrics.nodeCardWidth),
    height: Math.max(viewport.height || 0, 180, metrics.top + metrics.bottom + rows.length * metrics.laneHeight),
  }
}

function connectionPath(from: Pick<PositionedNode, 'x' | 'y'>, to: Pick<PositionedNode | EmptyBranchMarker, 'x' | 'y'>, metrics = DEFAULT_GRAPH_METRICS) {
  const sx = from.x + metrics.nodeCardWidth, sy = from.y + metrics.nodeCenterY, ex = to.x, ey = to.y + metrics.nodeCenterY
  const curve = Math.max(52, Math.min(120, Math.abs(ex - sx) * 0.42))
  return `M ${sx} ${sy} C ${sx + curve} ${sy}, ${ex - curve} ${ey}, ${ex} ${ey}`
}

function buildNodeColumns(nodes: PlotNode[]) {
  const byId = new Map(nodes.map((n) => [n.id, n]))
  const colById = new Map<string, number>()
  const visit = (id: string, path = new Set<string>()): number => {
    const cached = colById.get(id)
    if (cached !== undefined) return cached
    if (path.has(id)) return 0
    path.add(id)
    const col = byId.get(id)?.parent_id ? visit(byId.get(id)!.parent_id!, path) + 1 : 0
    path.delete(id)
    colById.set(id, col)
    return col
  }
  for (const node of nodes) visit(node.id)
  return colById
}

function isEmptyBranch(branch: BranchSummary, nodes: PlotNode[]) {
  return branch.id !== 'main' && branch.head === branch.from_event && !nodes.some((n) => n.branch_id === branch.id)
}

function buildGraphBranches(snapshot: Snapshot | null, branches: BranchSummary[], nodes: PlotNode[]): BranchSummary[] {
  if (snapshot?.graph?.branches?.length) return snapshot.graph.branches
  if (branches.length) return branches
  if (!nodes.length) return []
  const summaries = new Map<string, BranchSummary>()
  for (const node of nodes) {
    const existing = summaries.get(node.branch_id)
    summaries.set(node.branch_id, {
      id: node.branch_id, head: node.head || !existing ? node.id : existing.head,
      title: node.branch_id, created_at: node.ts, current: node.branch_id === (snapshot?.branch_id || 'main'),
    })
  }
  return Array.from(summaries.values())
}

function scrollElementTo(el: HTMLElement, left: number, top: number, behavior: ScrollBehavior) {
  if (typeof el.scrollTo === 'function') { el.scrollTo({ left, top, behavior }); return }
  el.scrollLeft = left
  el.scrollTop = top
}

function useElementSize(ref: RefObject<HTMLElement | null>, active: boolean) {
  const [size, setSize] = useState({ width: 0, height: 0 })
  useEffect(() => {
    const node = active ? ref.current : null
    if (!node) return
    const update = () => setSize((c) => (c.width === node.clientWidth && c.height === node.clientHeight ? c : { width: node.clientWidth, height: node.clientHeight }))
    update()
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(update)
    observer.observe(node)
    return () => observer.disconnect()
  }, [active, ref])
  return size
}

function useDragScroll(ref: RefObject<HTMLElement | null>, active: boolean) {
  const dragRef = useRef({ x: 0, y: 0, left: 0, top: 0, active: false, moved: false, suppressClick: false })
  useEffect(() => {
    const node = active ? ref.current : null
    if (!node) return
    const prevTouchAction = node.style.touchAction
    node.style.touchAction = 'none'
    const onDown = (e: PointerEvent) => {
      if ((e.pointerType === 'mouse' && e.button !== 0) || (e.target instanceof Element && e.target.closest('[data-no-drag], button, input, textarea, select, a'))) return
      dragRef.current = { x: e.clientX, y: e.clientY, left: node.scrollLeft, top: node.scrollTop, active: true, moved: false, suppressClick: false }
      node.setPointerCapture(e.pointerId)
    }
    const onMove = (e: PointerEvent) => {
      const d = dragRef.current
      if (!d.active) return
      const dx = e.clientX - d.x, dy = e.clientY - d.y
      if (!d.moved && Math.hypot(dx, dy) > 4) { d.moved = true; d.suppressClick = true }
      if (!d.moved) return
      e.preventDefault()
      node.scrollLeft = d.left - dx
      node.scrollTop = d.top - dy
    }
    const onUp = (e: PointerEvent) => {
      dragRef.current.active = false
      if (node.hasPointerCapture(e.pointerId)) node.releasePointerCapture(e.pointerId)
    }
    const onCancel = () => { dragRef.current.active = false }
    const onClick = (e: MouseEvent) => {
      if (!dragRef.current.suppressClick) return
      dragRef.current.suppressClick = false
      e.preventDefault()
      e.stopPropagation()
    }
    node.addEventListener('pointerdown', onDown)
    node.addEventListener('pointermove', onMove)
    node.addEventListener('pointerup', onUp)
    node.addEventListener('pointercancel', onCancel)
    node.addEventListener('click', onClick, true)
    return () => {
      node.removeEventListener('pointerdown', onDown)
      node.removeEventListener('pointermove', onMove)
      node.removeEventListener('pointerup', onUp)
      node.removeEventListener('pointercancel', onCancel)
      node.removeEventListener('click', onClick, true)
      node.style.touchAction = prevTouchAction
    }
  }, [active, ref])
}
