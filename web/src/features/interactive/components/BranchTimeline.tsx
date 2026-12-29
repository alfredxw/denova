import { useCallback, useEffect, useMemo, useRef, useState, type PointerEvent as ReactPointerEvent, type ReactNode, type RefObject } from 'react'
import { ArrowLeft, ChevronDown, Crosshair, GitBranch, Move, Plus, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useIsMobile } from '@/hooks/useIsMobile'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import type { BranchSummary, PlotNode, Snapshot } from '../types'
import { branchCreationSourceFromPlotNode, branchDisplayName, CreateBranchDialog, plotNodesFromSnapshot, type BranchCreationSource } from './branching/CreateBranchDialog'

interface BranchTimelineProps {
  projectId: string; snapshot: Snapshot | null; branches: BranchSummary[]; currentBranchId: string
  onSwitchBranch: (branchId: string) => void; onCreateBranch: (turnId: string, title: string, customAgentId?: string) => void | Promise<void>
  onDeleteBranch: (branchId: string) => void; onBackToStory?: () => void; headerControls?: ReactNode
}
interface TimelineRow { branchId: string; branch?: BranchSummary; nodes: PlotNode[]; startColumn: number; empty: boolean; color: string; colorSoft: string }
interface PositionedNode { node: PlotNode; x: number; y: number; color: string; colorSoft: string }
interface EmptyBranchMarker { branch: BranchSummary; x: number; y: number; color: string; colorSoft: string; from?: PositionedNode }
interface GraphMetrics { columnWidth: number; laneHeight: number; nodeCardWidth: number; nodeDotX: number; nodeCenterY: number; left: number; top: number; right: number; bottom: number }
interface GraphLayout {
  rows: TimelineRow[]; positionedNodes: PositionedNode[]; emptyBranches: EmptyBranchMarker[]; width: number; height: number; metrics: GraphMetrics
  connections: Array<{ from: PositionedNode; to: PositionedNode | EmptyBranchMarker; branchChanged: boolean; color: string; dashed?: boolean }>
}

const DEFAULT_METRICS: GraphMetrics = { columnWidth: 220, laneHeight: 74, nodeCardWidth: 176, nodeDotX: 18, nodeCenterY: 26, left: 32, top: 26, right: 72, bottom: 24 }
const BRANCH_COLORS = ['#7fa7d9', '#d6aa62', '#81b38d', '#c98c8c', '#a795d8', '#72b8b7'].map((color) => ({
  color,
  colorSoft: `color-mix(in srgb, ${color} 14%, color-mix(in srgb, var(--nova-surface) 84%, transparent))`,
}))
const isEmptyBranch = (b: BranchSummary, branchesWithNodes: ReadonlySet<string>) => b.id !== 'main' && b.head === b.from_event && !branchesWithNodes.has(b.id)
const scrollToPoint = (el: HTMLElement, left: number, top: number, behavior: ScrollBehavior) =>
  typeof el.scrollTo === 'function' ? el.scrollTo({ left, top, behavior }) : ((el.scrollLeft = left), (el.scrollTop = top))
const connectionPath = (from: { x: number; y: number }, to: { x: number; y: number }, m: GraphMetrics) => {
  const sx = from.x + m.nodeCardWidth, sy = from.y + m.nodeCenterY, ex = to.x, ey = to.y + m.nodeCenterY, c = Math.max(52, Math.min(120, Math.abs(ex - sx) * 0.42))
  return `M ${sx} ${sy} C ${sx + c} ${sy}, ${ex - c} ${ey}, ${ex} ${ey}`
}

export function BranchTimeline({ projectId, snapshot, branches, currentBranchId, onSwitchBranch, onCreateBranch, onDeleteBranch, onBackToStory, headerControls }: BranchTimelineProps) {
  const { t } = useTranslation()
  const isMobile = useIsMobile()
  const [selectedId, setSelectedId] = useState<string | null>(null), [selectedSnapshot, setSelectedSnapshot] = useState<PlotNode | null>(null)
  const [creationSource, setCreationSource] = useState<BranchCreationSource | null>(null), [deleteTarget, setDeleteTarget] = useState<BranchSummary | null>(null)
  const nodes = useMemo(() => plotNodesFromSnapshot(snapshot, t), [snapshot, t])
  const labels = { main: t('branchTimeline.mainBranch'), unknown: t('branchTimeline.unknownBranch') }
  const formatBranch = (branch?: BranchSummary) => branchDisplayName(branch, labels)
  const graphBranches = useMemo(() => {
    if (snapshot?.graph?.branches?.length) return snapshot.graph.branches
    if (branches.length) return branches
    const map = new Map<string, BranchSummary>()
    for (const n of nodes) { const prev = map.get(n.branch_id); map.set(n.branch_id, { id: n.branch_id, head: n.head || !prev ? n.id : prev.head, title: n.branch_id, created_at: n.ts, current: n.branch_id === (snapshot?.branch_id || 'main') }) }
    return [...map.values()]
  }, [branches, nodes, snapshot])
  const selectedNode = nodes.find((n) => n.id === selectedId) || (selectedSnapshot?.id === selectedId ? selectedSnapshot : null)

  return (
    <>
      {isMobile ? (
        <MobileTimelineView
          nodes={nodes} branches={[...new Map([...(snapshot?.graph?.branches ?? []), ...branches].map((b) => [b.id, b])).values()]}
          currentBranchId={currentBranchId} selectedId={selectedId} formatBranch={formatBranch} headerControls={headerControls}
          onBackToStory={onBackToStory} onSwitchBranch={(id) => { setSelectedId(null); onSwitchBranch(id) }}
          onSelectId={setSelectedId} onCreateBranch={(n) => setCreationSource(branchCreationSourceFromPlotNode(n))} onDeleteBranch={setDeleteTarget}
        />
      ) : (
        <DesktopTimelineView
          snapshot={snapshot} nodes={nodes} graphBranches={graphBranches} currentBranchId={currentBranchId}
          selectedId={selectedId} selectedNode={selectedNode} formatBranch={formatBranch}
          headerControls={headerControls} onBackToStory={onBackToStory} onSwitchBranch={onSwitchBranch}
          onSelectNode={(n) => { setSelectedId(n.id); setSelectedSnapshot(n); if (n.branch_id !== currentBranchId) onSwitchBranch(n.branch_id) }}
          onCreateBranch={(n) => setCreationSource(branchCreationSourceFromPlotNode(n))} onDeleteBranch={setDeleteTarget}
        />
      )}
      <CreateBranchDialog projectId={projectId} source={creationSource} onClose={() => setCreationSource(null)} onCreate={(s, title, agentId) => onCreateBranch(s.turnId, title, agentId)} />
      <ConfirmDialog
        open={Boolean(deleteTarget)} onOpenChange={(open) => { if (!open) setDeleteTarget(null) }}
        title={t('branchTimeline.deleteEmptyBranch')} description={t('branchTimeline.confirmDeleteEmpty', { name: formatBranch(deleteTarget ?? undefined) })}
        confirmLabel={t('common.delete')} tone="danger"
        onConfirm={() => { if (!deleteTarget) return; onDeleteBranch(deleteTarget.id); if (selectedNode?.branch_id === deleteTarget.id) setSelectedId(null) }}
      />
    </>
  )
}

function MobileTimelineView({ nodes, branches, currentBranchId, selectedId, formatBranch, headerControls, onBackToStory, onSwitchBranch, onSelectId, onCreateBranch, onDeleteBranch }: {
  nodes: PlotNode[]; branches: BranchSummary[]; currentBranchId: string; selectedId: string | null
  formatBranch: (b?: BranchSummary) => string; headerControls?: ReactNode; onBackToStory?: () => void
  onSwitchBranch: (id: string) => void; onSelectId: (id: string | null) => void; onCreateBranch: (node: PlotNode) => void; onDeleteBranch: (branch: BranchSummary) => void
}) {
  const { t } = useTranslation()
  const current = branches.find((b) => b.id === currentBranchId)
  const visibleNodes = useMemo(() => {
    const byId = new Map(nodes.map((n) => [n.id, n])), path = new Set<string>()
    for (let id = current?.head || current?.from_event; id && !path.has(id); id = byId.get(id)?.parent_id) path.add(id)
    return nodes.filter((n) => path.has(n.id) || n.branch_id === currentBranchId)
  }, [current?.from_event, current?.head, currentBranchId, nodes])

  const branchesWithNodes = useMemo(() => new Set(nodes.map((n) => n.branch_id)), [nodes])

  return (
    <section className="flex h-full min-h-0 min-w-0 flex-col bg-background" aria-label={t('branchTimeline.title')}>
      <header className="flex shrink-0 flex-col gap-2 border-b p-3">
        <div className="flex items-center gap-2">
          {onBackToStory && <Button variant="ghost" onClick={onBackToStory}><ArrowLeft />{t('branchTimeline.backToStory')}</Button>}
          <h2 className="ml-auto text-sm font-medium">{t('branchTimeline.title')}</h2>
        </div>
        {headerControls}
        <Select value={currentBranchId} onValueChange={onSwitchBranch}>
          <SelectTrigger className="w-full" aria-label={t('branchTimeline.title')}><GitBranch /><SelectValue /></SelectTrigger>
          <SelectContent><SelectGroup>{branches.map((b) => <SelectItem key={b.id} value={b.id}>{formatBranch(b)}</SelectItem>)}</SelectGroup></SelectContent>
        </Select>
      </header>
      <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain p-3">
        {current && isEmptyBranch(current, branchesWithNodes) && (
          <div className="mb-3 flex items-center justify-between gap-2 rounded-lg border p-3 text-sm text-muted-foreground">
            <span>{t('branchTimeline.emptyBranch')}</span>
            <Button variant="ghost" aria-label={t('branchTimeline.deleteEmptyBranch')} onClick={() => onDeleteBranch(current)}><Trash2 /></Button>
          </div>
        )}
        {visibleNodes.length ? (
          <ol className="flex flex-col gap-2">
            {visibleNodes.map((node, index) => (
              <li key={node.id} className="overflow-hidden rounded-xl border">
                <button type="button" className="flex w-full min-w-0 items-center gap-3 p-3 text-left" aria-expanded={selectedId === node.id} onClick={() => onSelectId(selectedId === node.id ? null : node.id)}>
                  <span className="shrink-0 text-xs tabular-nums text-muted-foreground">{index + 1}</span>
                  <span className="min-w-0 flex-1">
                    <span className="block break-words text-sm font-medium">{node.title}</span>
                    <span className="mt-1 block text-xs text-muted-foreground">{node.id === current?.head ? t('branchTimeline.currentNode') : formatBranch(branches.find((b) => b.id === node.branch_id))}{node.terminal ? ` · ${t('branchTimeline.terminalBadge')}` : ''}</span>
                  </span>
                  <ChevronDown className={`size-4 shrink-0 ${selectedId === node.id ? 'rotate-180' : ''}`} />
                </button>
                {selectedId === node.id && (
                  <div className="flex flex-col gap-3 border-t p-3">
                    <p className="whitespace-pre-wrap break-words text-sm leading-relaxed text-muted-foreground">{node.summary}</p>
                    <Button variant="outline" className="w-full" onClick={() => onCreateBranch(node)}><Plus />{t('branchTimeline.createBranch')}</Button>
                  </div>
                )}
              </li>
            ))}
          </ol>
        ) : <p className="p-4 text-center text-sm text-muted-foreground">{t('branchTimeline.noNodes')}</p>}
      </div>
    </section>
  )
}

function DesktopTimelineView({ snapshot, nodes, graphBranches, currentBranchId, selectedId, selectedNode, formatBranch, headerControls, onBackToStory, onSwitchBranch, onSelectNode, onCreateBranch, onDeleteBranch }: {
  snapshot: Snapshot | null; nodes: PlotNode[]; graphBranches: BranchSummary[]; currentBranchId: string; selectedId: string | null; selectedNode: PlotNode | null
  formatBranch: (b?: BranchSummary) => string; headerControls?: ReactNode; onBackToStory?: () => void; onSwitchBranch: (id: string) => void
  onSelectNode: (node: PlotNode) => void; onCreateBranch: (node: PlotNode) => void; onDeleteBranch: (branch: BranchSummary) => void
}) {
  const { t } = useTranslation()
  const scrollRef = useRef<HTMLDivElement | null>(null), dragRef = useRef({ x: 0, y: 0, left: 0, top: 0, active: false, moved: false, suppressClick: false })
  const [scrollSize, setScrollSize] = useState({ width: 0, height: 0 })

  useEffect(() => {
    const node = scrollRef.current
    if (!node) return
    const updateSize = () => setScrollSize((c) => (c.width === node.clientWidth && c.height === node.clientHeight ? c : { width: node.clientWidth, height: node.clientHeight }))
    updateSize()
    const obs = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(updateSize) : null; obs?.observe(node)
    const prevTouch = node.style.touchAction; node.style.touchAction = 'none'
    const ac = new AbortController(), opt = { signal: ac.signal }
    node.addEventListener('pointerdown', (e) => {
      if ((e.pointerType === 'mouse' && e.button !== 0) || (e.target instanceof Element && e.target.closest('[data-no-drag], button, input, textarea, select, a'))) return
      dragRef.current = { x: e.clientX, y: e.clientY, left: node.scrollLeft, top: node.scrollTop, active: true, moved: false, suppressClick: false }; node.setPointerCapture(e.pointerId)
    }, opt)
    node.addEventListener('pointermove', (e) => {
      const d = dragRef.current
      if (!d.active) return
      const dx = e.clientX - d.x, dy = e.clientY - d.y
      if (!d.moved && Math.hypot(dx, dy) > 4) { d.moved = true; d.suppressClick = true }
      if (d.moved) { e.preventDefault(); node.scrollLeft = d.left - dx; node.scrollTop = d.top - dy }
    }, opt)
    node.addEventListener('pointerup', (e) => { dragRef.current.active = false; if (node.hasPointerCapture(e.pointerId)) node.releasePointerCapture(e.pointerId) }, opt)
    node.addEventListener('pointercancel', () => { dragRef.current.active = false }, opt)
    node.addEventListener('click', (e) => { if (dragRef.current.suppressClick) { dragRef.current.suppressClick = false; e.preventDefault(); e.stopPropagation() } }, { capture: true, signal: ac.signal })
    return () => { obs?.disconnect(); ac.abort(); node.style.touchAction = prevTouch }
  }, [])

  const layout = useMemo(() => buildGraphLayout(nodes, graphBranches, buildMetrics(scrollSize.width), scrollSize), [graphBranches, nodes, scrollSize])
  const emptyBranchCount = layout.emptyBranches.length
  const nodeOrderByID = useMemo(() => new Map(nodes.map((n, i) => [n.id, i + 1])), [nodes])
  const currentPos = useMemo(() => {
    const head = graphBranches.find((b) => b.id === currentBranchId)?.head, p = layout.positionedNodes
    return p.find((i) => i.node.id === selectedId) || p.find((i) => i.node.id === head) || p.find((i) => i.node.current && i.node.branch_id === currentBranchId) || p.find((i) => i.node.branch_id === currentBranchId && i.node.head) || null
  }, [currentBranchId, graphBranches, layout.positionedNodes, selectedId])

  const recenter = useCallback(() => {
    const s = scrollRef.current
    if (s && currentPos) scrollToPoint(s, Math.max(0, currentPos.x - s.clientWidth * 0.35), Math.max(0, currentPos.y - s.clientHeight * 0.45), 'smooth')
  }, [currentPos])
  useEffect(() => { if (currentPos) window.requestAnimationFrame(recenter) }, [currentPos, recenter])

  return (
    <div className="flex h-full min-h-0 flex-col border-0 border-[var(--nova-border)] bg-[var(--nova-surface)] p-4">
      <div className="flex items-center justify-between gap-2 text-xs text-[var(--nova-text-faint)]">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <div className="flex items-center gap-1.5 rounded-[var(--nova-radius)] px-1.5 py-1 font-medium text-[var(--nova-text)]"><GitBranch className="h-3.5 w-3.5 text-[var(--nova-accent-blue)]" />{t('branchTimeline.title')}</div>
          {headerControls}
          {onBackToStory && <Button variant="outline" size="xs" className="nova-nav-item gap-1.5 border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]" onClick={onBackToStory}><ArrowLeft className="h-3.5 w-3.5" />{t('branchTimeline.backToStory')}</Button>}
        </div>
        <div className="flex min-w-0 flex-1 items-center justify-end gap-2 overflow-hidden">
          <span className="truncate text-[var(--nova-text-faint)]">{t('branchTimeline.nodeCount', { count: nodes.length || snapshot?.turns?.length || 0 })}</span>
          {emptyBranchCount > 0 && <Badge variant="outline" className="hidden border-[var(--nova-accent)]/35 bg-[var(--nova-accent)]/10 text-[var(--nova-accent)] sm:inline-flex">{t('branchTimeline.emptyBranchCount', { count: emptyBranchCount })}</Badge>}
        </div>
      </div>

      <div className="mt-2 flex min-h-0 flex-1 flex-col overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] shadow-[var(--nova-shadow)]">
        <div className="nova-topbar flex min-h-10 shrink-0 flex-wrap items-center justify-between gap-2 border-b px-3 py-1.5 sm:px-4">
          <div className="flex min-w-0 flex-1 items-center gap-2 overflow-x-auto">
            {layout.rows.map((row) => (
              <button key={row.branchId} type="button" onClick={() => onSwitchBranch(row.branchId)} style={row.branchId === currentBranchId ? { borderColor: row.color, background: row.colorSoft } : undefined} className={`nova-nav-item flex h-7 max-md:min-h-9 shrink-0 items-center gap-2 rounded-[var(--nova-radius)] border px-2 text-xs transition ${row.branchId === currentBranchId ? 'is-active text-[var(--nova-text)]' : 'border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]'}`}>
                <span className="h-2.5 w-2.5 rounded-full shadow-[0_0_10px_currentColor]" style={{ background: row.color, color: row.color }} />
                <span className="max-w-32 truncate">{formatBranch(row.branch)}</span>
                <span className="text-[var(--nova-text-faint)]">{row.nodes.length}</span>
              </button>
            ))}
            {!layout.rows.length && <span className="text-xs text-[var(--nova-text-faint)]">{t('branchTimeline.noRoutes')}</span>}
          </div>
          <span className="hidden shrink-0 items-center gap-1.5 text-xs text-[var(--nova-text-faint)] sm:flex"><Move className="h-3.5 w-3.5" />{t('branchTimeline.dragHint')}</span>
        </div>

        <div ref={scrollRef} className="min-h-0 flex-1 cursor-grab select-none overflow-auto overscroll-contain bg-[var(--nova-surface-2)] touch-none active:cursor-grabbing" data-testid="branch-graph-scroll">
          <div data-testid="branch-graph-canvas" data-edge-count={layout.connections.length} className="relative min-w-max" style={{ width: layout.width, height: layout.height }}>
            <div className="pointer-events-none absolute inset-0 bg-[radial-gradient(circle_at_1px_1px,rgba(163,163,163,0.12)_1px,transparent_0)] [background-size:18px_18px]" />
            <svg className="pointer-events-none absolute inset-0 overflow-visible" width={layout.width} height={layout.height} aria-hidden="true">
              {layout.connections.map((c) => <path key={`${c.from.node.id}-${'node' in c.to ? c.to.node.id : c.to.branch.id}`} d={connectionPath(c.from, c.to, layout.metrics)} fill="none" stroke={c.color} strokeWidth={c.branchChanged ? 2.6 : 2} strokeDasharray={c.dashed ? '4 6' : undefined} strokeLinecap="round" strokeLinejoin="round" opacity={0.9} />)}
            </svg>
            {layout.positionedNodes.map(({ node, x, y, color, colorSoft }) => (
              <button
                key={node.id} type="button" data-no-drag onClick={() => onSelectNode(node)}
                className={`absolute z-10 flex h-[52px] cursor-pointer items-center gap-2 overflow-hidden rounded-[var(--nova-radius)] border px-3 py-1.5 text-left shadow-[0_8px_18px_rgba(0,0,0,0.20)] backdrop-blur-sm transition ${node.id === selectedId ? 'text-[var(--nova-text)] ring-2 ring-white/10' : node.current ? 'text-[var(--nova-text)]' : 'border-[var(--nova-border)] text-[var(--nova-text-muted)] hover:border-[var(--nova-active)] hover:text-[var(--nova-text)]'}`}
                style={{ left: x, top: y, width: layout.metrics.nodeCardWidth, background: node.id === selectedId ? `linear-gradient(180deg, rgba(50,50,50,0.96), ${colorSoft})` : colorSoft, borderColor: node.id === selectedId || node.current ? color : undefined, boxShadow: node.id === selectedId ? `0 10px 24px rgba(0,0,0,0.28), 0 0 0 1px ${color}33` : undefined }}
                aria-label={t('branchTimeline.nodeAria', { index: nodeOrderByID.get(node.id) || 1, title: node.title, state: node.current ? t('branchTimeline.currentNode') : node.terminal ? t('branchTimeline.terminalNode') : '' })}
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
              <div key={empty.branch.id} className="absolute z-10 flex h-[38px] cursor-grab items-center gap-2 rounded-[var(--nova-radius)] border border-dashed px-3 text-xs text-[var(--nova-text-muted)] active:cursor-grabbing" style={{ left: empty.x, top: empty.y + 5, width: layout.metrics.nodeCardWidth, borderColor: empty.color, background: empty.colorSoft }}>
                <span className="h-2.5 w-2.5 rounded-full" style={{ background: empty.color }} />
                <span className="min-w-0 flex-1 truncate">{t('branchTimeline.emptyBranch')}</span>
                <button type="button" data-no-drag onClick={() => onDeleteBranch(empty.branch)} className="rounded p-1 text-[var(--nova-danger)] opacity-75 hover:bg-[var(--nova-danger-bg)] hover:opacity-100" aria-label={t('branchTimeline.deleteEmptyBranchWithName', { name: formatBranch(empty.branch) })}><Trash2 className="h-3.5 w-3.5" /></button>
              </div>
            ))}
            {!layout.rows.length && <span className="absolute left-6 top-6 text-xs text-[var(--nova-text-faint)]">{t('branchTimeline.noNodes')}</span>}
          </div>
        </div>

        <div className="flex min-h-[48px] shrink-0 items-center justify-between gap-3 border-t border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 text-xs text-[var(--nova-text-faint)] sm:px-4">
          {selectedNode ? <div className="min-w-0"><span className="text-[var(--nova-text)]">{t('branchTimeline.selectedNode')}</span><span className="truncate">{selectedNode.title}</span></div> : <span>{t('branchTimeline.selectHint')}</span>}
          <Button size="xs" variant="outline" className="nova-nav-item shrink-0 gap-1.5 border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] sm:hidden" onClick={recenter} disabled={!currentPos} aria-label={t('branchTimeline.recenter')}><Crosshair className="h-3.5 w-3.5" /></Button>
          {graphBranches.length <= 1 ? <div className="hidden flex-1 text-center text-[11px] text-[var(--nova-text-faint)] sm:block">{t('branchTimeline.linearRoute')}</div> : <MiniMap layout={layout} scrollRef={scrollRef} ariaLabel={t('branchTimeline.minimap')} />}
          {selectedNode && <Button size="xs" className="shrink-0 gap-1.5 border border-[var(--nova-border)] bg-[var(--nova-active)] text-[var(--nova-text)] hover:bg-[var(--nova-hover)]" onClick={() => onCreateBranch(selectedNode)}><Plus className="h-3.5 w-3.5" />{t('branchTimeline.createBranch')}</Button>}
        </div>
      </div>
    </div>
  )
}

function MiniMap({ layout, scrollRef, ariaLabel }: { layout: GraphLayout; scrollRef: RefObject<HTMLDivElement | null>; ariaLabel: string }) {
  const [vp, setVp] = useState({ left: 0, top: 0, width: 100, height: 100 }), dragging = useRef(false)
  useEffect(() => {
    const s = scrollRef.current
    if (!s) return
    let frame = 0
    const apply = () => {
      frame = 0
      if (layout.width <= 0 || layout.height <= 0) return
      const next = { left: (s.scrollLeft / layout.width) * 100, top: (s.scrollTop / layout.height) * 100, width: Math.min(100, (s.clientWidth / layout.width) * 100), height: Math.min(100, (s.clientHeight / layout.height) * 100) }
      setVp((cur) => (cur.left === next.left && cur.top === next.top && cur.width === next.width && cur.height === next.height ? cur : next))
    }
    const schedule = () => { if (!frame) frame = requestAnimationFrame(apply) }
    apply()
    s.addEventListener('scroll', schedule, { passive: true })
    const obs = new ResizeObserver(schedule); obs.observe(s)
    return () => { if (frame) cancelAnimationFrame(frame); s.removeEventListener('scroll', schedule); obs.disconnect() }
  }, [layout.height, layout.width, scrollRef])
  const moveTo = (e: ReactPointerEvent<HTMLDivElement>) => {
    const s = scrollRef.current
    if (!s) return
    const rect = e.currentTarget.getBoundingClientRect()
    const rx = Math.min(1, Math.max(0, (e.clientX - rect.left) / rect.width)), ry = Math.min(1, Math.max(0, (e.clientY - rect.top) / rect.height))
    scrollToPoint(s, Math.max(0, rx * layout.width - s.clientWidth / 2), Math.max(0, ry * layout.height - s.clientHeight / 2), dragging.current ? 'auto' : 'smooth')
  }
  return (
    <div className="group relative hidden h-10 min-w-[220px] max-w-[380px] flex-1 cursor-crosshair overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] shadow-[inset_0_1px_0_rgba(255,255,255,0.06),0_8px_22px_rgba(0,0,0,0.20)] sm:block" onPointerDown={(e) => { dragging.current = true; e.currentTarget.setPointerCapture(e.pointerId); moveTo(e) }} onPointerMove={(e) => { if (dragging.current) moveTo(e) }} onPointerUp={(e) => { dragging.current = false; e.currentTarget.releasePointerCapture(e.pointerId) }} onPointerCancel={() => { dragging.current = false }} aria-label={ariaLabel}>
      <div className="pointer-events-none absolute inset-0 bg-[linear-gradient(180deg,rgba(255,255,255,0.045),rgba(255,255,255,0)_42%),radial-gradient(circle_at_50%_0%,rgba(186,186,186,0.12),transparent_62%)]" />
      <svg className="absolute inset-0 h-full w-full px-2 py-1.5" viewBox={`0 0 ${layout.width} ${layout.height}`} preserveAspectRatio="none" aria-hidden="true">
        {layout.connections.map((c) => <path key={`m-${c.from.node.id}-${'node' in c.to ? c.to.node.id : c.to.branch.id}`} d={connectionPath(c.from, c.to, layout.metrics)} fill="none" stroke={c.color} strokeWidth={c.branchChanged ? 5 : 4} strokeDasharray={c.dashed ? '10 12' : undefined} strokeLinecap="round" opacity={c.dashed ? 0.18 : 0.34} />)}
        {layout.positionedNodes.map((i) => <circle key={`mn-${i.node.id}`} cx={i.x + layout.metrics.nodeDotX} cy={i.y + layout.metrics.nodeCenterY} r={i.node.current || i.node.head ? 6 : 4.5} fill={i.node.current ? 'var(--nova-text)' : i.color} opacity={i.node.current ? 0.95 : 0.62} />)}
      </svg>
      <div className="absolute rounded-[5px] border border-white/45 bg-white/10 shadow-[0_0_0_1px_rgba(0,0,0,0.35),0_0_18px_rgba(216,216,216,0.16),inset_0_1px_0_rgba(255,255,255,0.22)] transition-[left,top,width,height] duration-150 group-active:duration-0" style={{ left: `${vp.left}%`, top: `${vp.top}%`, width: `${vp.width}%`, height: `${vp.height}%` }} />
    </div>
  )
}

const buildMetrics = (w: number): GraphMetrics => w > 0 && w < 640
  ? { columnWidth: Math.max(Math.max(152, Math.min(176, w - 72)) + 26, 190), laneHeight: 76, nodeCardWidth: Math.max(152, Math.min(176, w - 72)), nodeDotX: 18, nodeCenterY: 24, left: 24, top: 28, right: 28, bottom: 28 }
  : w >= 1180 ? { ...DEFAULT_METRICS, columnWidth: 270, right: 112 } : DEFAULT_METRICS

function buildGraphLayout(nodes: PlotNode[], branches: BranchSummary[], metrics: GraphMetrics, vp: { width: number; height: number }): GraphLayout {
  const byId = new Map(nodes.map((n) => [n.id, n])), colById = new Map<string, number>()
  const depth = (id: string, path = new Set<string>()): number => {
    if (colById.has(id)) return colById.get(id)!
    if (path.has(id)) return 0
    path.add(id)
    const c = byId.get(id)?.parent_id ? depth(byId.get(id)!.parent_id!, path) + 1 : 0
    path.delete(id); colById.set(id, c); return c
  }
  nodes.forEach((n) => depth(n.id))

  const branchesWithNodes = new Set(nodes.map((n) => n.branch_id))
  const rowsByBranch = new Map<string, TimelineRow>()
  branches.forEach((b, i) => rowsByBranch.set(b.id, { branchId: b.id, branch: b, nodes: [], startColumn: Math.max(0, b.from_event ? (colById.get(b.from_event) ?? 0) + 1 : 0), empty: isEmptyBranch(b, branchesWithNodes), ...BRANCH_COLORS[i % BRANCH_COLORS.length] }))
  for (const n of nodes) {
    if (!rowsByBranch.has(n.branch_id)) rowsByBranch.set(n.branch_id, { branchId: n.branch_id, nodes: [], startColumn: 0, empty: false, ...BRANCH_COLORS[rowsByBranch.size % BRANCH_COLORS.length] })
    rowsByBranch.get(n.branch_id)!.nodes.push(n)
  }
  const rows = [...rowsByBranch.values()].map((r) => ({ ...r, nodes: r.nodes.sort((a, b) => ((colById.get(a.id) ?? 0) - (colById.get(b.id) ?? 0)) || a.id.localeCompare(b.id)) }))
  const dispCol = new Map<string, number>()
  let maxCol = 0
  for (const r of rows) {
    let prev = -1
    for (const n of r.nodes) { const c = Math.max(colById.get(n.id) ?? 0, prev + 1); dispCol.set(n.id, c); prev = c; maxCol = Math.max(maxCol, c) }
    maxCol = Math.max(maxCol, r.startColumn)
  }
  const positionedNodes: PositionedNode[] = [], nodeById = new Map<string, PositionedNode>()
  rows.forEach((r, ri) => r.nodes.forEach((node) => { const item: PositionedNode = { node, x: metrics.left + (dispCol.get(node.id) ?? 0) * metrics.columnWidth, y: metrics.top + ri * metrics.laneHeight, color: r.color, colorSoft: r.colorSoft }; positionedNodes.push(item); nodeById.set(node.id, item) }))

  const connections: GraphLayout['connections'] = [], seen = new Set<string>()
  const link = (from?: PositionedNode, to?: PositionedNode | EmptyBranchMarker, color = '', dashed = false) => {
    if (!from || !to) return
    const key = `${from.node.id}->${'node' in to ? to.node.id : to.branch.id}`
    if (!seen.has(key)) { seen.add(key); connections.push({ from, to, branchChanged: 'node' in to ? from.node.branch_id !== to.node.branch_id : true, color, dashed }) }
  }
  positionedNodes.forEach((p) => p.node.parent_id && link(nodeById.get(p.node.parent_id), p, p.color))
  rows.forEach((r) => r.nodes.slice(1).forEach((n, i) => link(nodeById.get(r.nodes[i].id), nodeById.get(n.id), r.color)))
  const emptyBranches: EmptyBranchMarker[] = rows.flatMap((r, ri) => !r.branch || !r.empty ? [] : [{ branch: r.branch, x: metrics.left + r.startColumn * metrics.columnWidth, y: metrics.top + ri * metrics.laneHeight, color: r.color, colorSoft: r.colorSoft, from: r.branch.from_event ? nodeById.get(r.branch.from_event) : undefined }])
  emptyBranches.forEach((e) => link(e.from, e, e.color, true))

  return {
    rows, positionedNodes, connections, emptyBranches, metrics,
    width: Math.max(vp.width || 0, metrics.left + metrics.right + (maxCol + 1) * metrics.columnWidth + metrics.nodeCardWidth),
    height: Math.max(vp.height || 0, 180, metrics.top + metrics.bottom + rows.length * metrics.laneHeight),
  }
}
