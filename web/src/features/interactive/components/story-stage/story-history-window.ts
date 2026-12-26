import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { getInteractiveExecutionDetails } from '../../api'
import type { Snapshot, StoryHistoryPage, TurnEvent } from '../../types'

export const STORY_HISTORY_CACHE_MAX_TURNS = 10_000
export const STORY_HISTORY_CACHE_MAX_BYTES = 96 * 1024 * 1024

interface CacheLimits { maxTurns: number; maxBytes: number }
interface StoryHistoryWindow {
  stageKey: string; turns: TurnEvent[]; turnStart: number; beforeCursor: string
  hasMore: boolean; expanded: boolean; followLatest: boolean; approximateBytes: number
}

const DEFAULT_LIMITS: CacheLimits = { maxTurns: STORY_HISTORY_CACHE_MAX_TURNS, maxBytes: STORY_HISTORY_CACHE_MAX_BYTES }
const turnBytesCache = new WeakMap<TurnEvent, number>()

function estimateTurnBytes(turn: TurnEvent): number {
  let chars = 80
    + (turn.id?.length ?? 0)
    + (turn.branch_id?.length ?? 0)
    + (turn.ts?.length ?? 0)
    + (turn.user?.length ?? 0)
    + (turn.narrative?.length ?? 0)
    + (turn.thinking?.length ?? 0)
  if (turn.display_events) {
    for (const ev of turn.display_events) {
      chars += 48 + (ev.content?.length ?? 0) + (ev.args?.length ?? 0) + (ev.result?.length ?? 0)
    }
  }
  if (turn.attachments) chars += turn.attachments.length * 96
  return Math.max(1, chars * 2)
}

function turnBytes(turn: TurnEvent) {
  let est = turnBytesCache.get(turn)
  if (est === undefined) {
    est = estimateTurnBytes(turn)
    turnBytesCache.set(turn, est)
  }
  return est
}

export function boundStoryTurns(turns: TurnEvent[], keep: 'earliest' | 'latest', limits: CacheLimits = DEFAULT_LIMITS) {
  if (!turns.length) return { turns: [] as TurnEvent[], approximateBytes: 0, trimmed: false }
  const selected: TurnEvent[] = []
  let approximateBytes = 0
  const append = (turn: TurnEvent) => {
    const bytes = turnBytes(turn)
    if (selected.length >= limits.maxTurns || (selected.length > 0 && approximateBytes + bytes > limits.maxBytes)) return false
    selected.push(turn); approximateBytes += bytes; return true
  }
  if (keep === 'earliest') { for (const t of turns) if (!append(t)) break }
  else { for (let i = turns.length - 1; i >= 0; i--) if (!append(turns[i])) break; selected.reverse() }
  return { turns: selected, approximateBytes, trimmed: selected.length < turns.length }
}

function mergeTurns(current: TurnEvent[], latest: TurnEvent[]): TurnEvent[] {
  if (!current.length) return latest
  if (!latest.length) return current
  const idx = new Map(current.map((t, i) => [t.id, i]))
  const overlap = latest.findIndex((t) => idx.has(t.id))
  return overlap < 0 ? latest : [...current.slice(0, idx.get(latest[overlap].id) || 0), ...latest.slice(overlap)]
}

export function createStoryHistoryWindow(stageKey: string, snapshot: Snapshot | null): StoryHistoryWindow {
  const b = boundStoryTurns(snapshot?.turns || [], 'latest')
  return {
    stageKey, turns: b.turns, turnStart: Math.max(0, (snapshot?.turn_count || snapshot?.turns.length || 0) - b.turns.length),
    beforeCursor: snapshot?.history_before_cursor || '', hasMore: snapshot?.has_earlier_turns === true || b.trimmed,
    expanded: false, followLatest: true, approximateBytes: b.approximateBytes,
  }
}

export function reconcileStoryHistoryWindow(current: StoryHistoryWindow, stageKey: string, snapshot: Snapshot | null): StoryHistoryWindow {
  if (!snapshot || current.stageKey !== stageKey) return createStoryHistoryWindow(stageKey, snapshot)
  if (!current.followLatest) return current
  const b = boundStoryTurns(mergeTurns(current.turns, snapshot.turns || []), 'latest')
  return {
    ...current, turns: b.turns, turnStart: Math.max(0, (snapshot.turn_count || snapshot.turns.length) - b.turns.length),
    beforeCursor: current.beforeCursor || snapshot.history_before_cursor || '',
    hasMore: current.hasMore || snapshot.has_earlier_turns === true || b.trimmed, approximateBytes: b.approximateBytes,
  }
}

export function prependStoryHistoryPage(current: StoryHistoryWindow, stageKey: string, page: StoryHistoryPage): StoryHistoryWindow {
  if (current.stageKey !== stageKey) return current
  const ids = new Set(current.turns.map((t) => t.id))
  const earlier = (page.turns || []).filter((t) => !ids.has(t.id))
  const merged = [...earlier, ...current.turns]
  const newest = boundStoryTurns(merged, 'latest')
  const followLatest = current.followLatest && !newest.trimmed
  const b = followLatest ? newest : boundStoryTurns(merged, 'earliest')
  return {
    stageKey, turns: b.turns, turnStart: Math.max(0, current.turnStart - earlier.length),
    beforeCursor: page.before_cursor || '', hasMore: page.has_more, expanded: true, followLatest, approximateBytes: b.approximateBytes,
  }
}

export function projectStoryHistorySnapshot(snapshot: Snapshot | null, win: StoryHistoryWindow, stageKey: string): Snapshot | null {
  if (!snapshot || win.stageKey !== stageKey) return snapshot
  if (!win.followLatest) return { ...snapshot, turns: win.turns, turn_start: win.turnStart }
  const b = boundStoryTurns(mergeTurns(win.turns, snapshot.turns || []), 'latest')
  return { ...snapshot, turns: b.turns, turn_start: Math.max(0, (snapshot.turn_count || snapshot.turns.length) - b.turns.length) }
}

export function useStoryHistoryWindow(stageKey: string, snapshot: Snapshot | null) {
  const [historyWindow, setHistoryWindow] = useState(() => createStoryHistoryWindow(stageKey, snapshot))
  const [details, setDetails] = useState<TurnEvent[]>([])
  const pending = useRef(new Map<string, Promise<void>>())

  useEffect(() => setHistoryWindow((c) => reconcileStoryHistoryWindow(c, stageKey, snapshot)), [snapshot, stageKey])
  const historySnapshot = useMemo(() => projectStoryHistorySnapshot(snapshot, historyWindow, stageKey), [historyWindow, snapshot, stageKey])
  const byCursor = useMemo(() => new Map(details.map((t) => [t.execution_cursor, t])), [details])
  const displaySnapshot = useMemo(() => {
    if (!historySnapshot || byCursor.size === 0) return historySnapshot
    let changed = false
    const nextTurns = historySnapshot.turns.map((turn) => {
      const d = turn.execution_cursor && byCursor.get(turn.execution_cursor)
      if (!d) return turn
      changed = true
      return { ...turn, thinking: d.thinking, display_events: d.display_events, execution_cursor: undefined }
    })
    return changed ? { ...historySnapshot, turns: nextTurns } : historySnapshot
  }, [byCursor, historySnapshot])

  const detailLimits = { maxTurns: STORY_HISTORY_CACHE_MAX_TURNS, maxBytes: Math.max(0, STORY_HISTORY_CACHE_MAX_BYTES - historyWindow.approximateBytes) }
  useEffect(() => {
    const retained = new Set(historySnapshot?.turns.map((t) => t.execution_cursor))
    setDetails((cur) => { const next = boundStoryTurns(cur.filter((t) => retained.has(t.execution_cursor)), 'latest', detailLimits).turns; return next.length === cur.length ? cur : next })
  }, [historySnapshot, historyWindow.approximateBytes])

  const loadExecutionDetails = useCallback(async (turnId: string) => {
    const turn = historySnapshot?.turns.find((t) => t.id === turnId), cursor = turn?.execution_cursor
    if (!cursor || !turn || !historySnapshot || byCursor.has(cursor)) return
    const existing = pending.current.get(cursor)
    if (existing) return existing
    const req = getInteractiveExecutionDetails(historySnapshot.story_id, historySnapshot.branch_id, cursor)
      .then((d) => setDetails((cur) => boundStoryTurns([...cur, { ...turn, thinking: d.thinking, display_events: d.display_events }], 'latest', detailLimits).turns))
      .finally(() => { pending.current.delete(cursor) })
    pending.current.set(cursor, req)
    return req
  }, [byCursor, historySnapshot, historyWindow.approximateBytes])

  return {
    displaySnapshot, historyWindow, loadExecutionDetails,
    prependPage: useCallback((page: StoryHistoryPage) => setHistoryWindow((c) => prependStoryHistoryPage(c, stageKey, page)), [stageKey]),
    resetToLatest: useCallback(() => setHistoryWindow(createStoryHistoryWindow(stageKey, snapshot)), [snapshot, stageKey]),
  }
}
