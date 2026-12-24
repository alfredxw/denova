export type RafStateUpdate<T> = (current: T) => T
export interface RafUpdateBatcher<T> { enqueue: (update: RafStateUpdate<T>) => void; flush: () => void; discard: () => void }
export interface RafUpdateBatcherOptions { minIntervalMs?: number }

export const STREAMING_RENDER_INTERVAL_MS = 80

/** Coalesces ordered state updates and commits them on a render-budgeted animation frame. */
export function createRafUpdateBatcher<T>(commit: (update: RafStateUpdate<T>) => void, options: RafUpdateBatcherOptions = {}): RafUpdateBatcher<T> {
  let frameID: number | null = null
  let timerID: ReturnType<typeof setTimeout> | null = null
  let lastCommitAt: number | null = null
  let pending: RafStateUpdate<T>[] = []
  const minIntervalMs = Math.max(0, options.minIntervalMs || 0)

  const commitPending = () => {
    if (!pending.length) return
    const updates = pending
    pending = []
    lastCommitAt = Date.now()
    commit((current) => updates.reduce((next, apply) => apply(next), current))
  }
  const cancel = () => {
    if (frameID !== null) { cancelAnimationFrame(frameID); frameID = null }
    if (timerID !== null) { clearTimeout(timerID); timerID = null }
  }
  const scheduleFrame = () => {
    if (frameID !== null || timerID !== null) return
    if (typeof requestAnimationFrame !== 'function') { timerID = setTimeout(() => { timerID = null; commitPending() }, 0); return }
    frameID = requestAnimationFrame(() => { frameID = null; commitPending() })
  }
  return {
    enqueue: (update) => {
      pending.push(update)
      if (frameID !== null || timerID !== null) return
      const delay = Math.max(0, minIntervalMs - (lastCommitAt === null ? minIntervalMs : Date.now() - lastCommitAt))
      if (delay === 0) scheduleFrame()
      else timerID = setTimeout(() => { timerID = null; scheduleFrame() }, delay)
    },
    flush: () => { cancel(); commitPending() },
    discard: () => { cancel(); pending = [] },
  }
}
