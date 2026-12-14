import type { BranchSummary, PlotNode, Snapshot, TurnEvent } from '../../types'

export interface BranchCreationSource { turnId: string; title: string; summary?: string }

const firstLine = (value: string) => value.trim().split(/\r?\n/).find(Boolean) || ''
const truncateText = (value: string, max: number) => {
  const text = value.trim()
  return text.length > max ? `${text.slice(0, max - 1)}…` : text
}
const sourceTitle = (value: string, fallback: string) => truncateText(firstLine(value) || fallback, 28)
const sourceSummary = (value: string) => {
  const text = value.trim().replace(/\s+/g, ' ')
  return text ? truncateText(text, 160) : undefined
}

export function branchCreationSourceFromTurn(turn: TurnEvent, fallbackTitle: string): BranchCreationSource {
  return {
    turnId: turn.id,
    title: sourceTitle((turn.user_context_only ? turn.narrative : turn.user) || turn.narrative, fallbackTitle),
    summary: sourceSummary(turn.narrative),
  }
}

export function branchCreationSourceFromPlotNode(node: PlotNode): BranchCreationSource {
  return { turnId: node.id, title: node.title, summary: node.summary }
}

export function branchCreationSourceFromMessage(turnId: string, content: string, fallbackTitle: string): BranchCreationSource {
  return { turnId, title: sourceTitle(content, fallbackTitle), summary: sourceSummary(content) }
}

export function branchDisplayName(branch: BranchSummary | undefined, labels: { main: string; unknown: string }) {
  if (!branch) return labels.unknown
  return branch.id === 'main' ? labels.main : branch.title?.trim() || branch.id
}

export function plotNodesFromSnapshot(snapshot: Snapshot | null, translate: (key: string, options?: Record<string, unknown>) => string): PlotNode[] {
  if (snapshot?.graph?.nodes?.length) return snapshot.graph.nodes
  return (snapshot?.turns || []).map((turn, index, turns) => ({
    id: turn.id,
    parent_id: turn.parent_id || undefined,
    branch_id: turn.branch_id || 'main',
    title: truncateText(firstLine((turn.user_context_only ? turn.narrative : turn.user) || turn.narrative) || `${translate('branchTimeline.nodeFallback')} ${index + 1}`, 18),
    summary: truncateText(firstLine(turn.narrative) || translate('branchTimeline.nodeFallback'), 28),
    ts: turn.ts,
    current: index === turns.length - 1,
    head: index === turns.length - 1,
    terminal: turn.terminal_outcome?.terminal === true,
    terminal_type: turn.terminal_outcome?.type,
  }))
}
