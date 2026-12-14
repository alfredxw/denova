import {
  discardAgentPreviews,
  mergeAgentMessageMetadata,
  mergeTimelineItem,
  type AgentMessageMetadata,
  type AgentTimelineItem,
  type AgentTimelineItemStatus,
  type TimelineRetryInfo,
  type TimelineStreamEvent,
} from './agent-ui'

export interface TimelinePatch {
  status?: AgentTimelineItemStatus
  streaming?: boolean
  metadata?: AgentMessageMetadata
}

export interface TimelineBatch {
  retractIDs: string[]
  updates: Map<string, AgentTimelineItem>
  patches: Map<string, TimelinePatch>
  checkpointCommit: boolean
}

/** Projects typed Timeline SSE frames into incremental display batches. */
export class TimelineStreamProjection {
  private active = new Map<string, AgentTimelineItem>()
  private updates = new Map<string, AgentTimelineItem>()
  private patches = new Map<string, TimelinePatch>()
  private retractIDs: string[] = []
  private inCheckpoint = false
  private checkpointBuffer = new Map<string, AgentTimelineItem>()
  private checkpointCommit = false
  private latestSeq = 0
  private currentRetry: TimelineRetryInfo | null = null

  get seq(): number { return this.latestSeq }
  get retry(): TimelineRetryInfo | null { return this.currentRetry }

  consume(frame: TimelineStreamEvent): { terminal: boolean; turnEvent?: Extract<TimelineStreamEvent, { event: 'turn.event' }>['data'] } {
    if (frame.seq && frame.seq > this.latestSeq) this.latestSeq = frame.seq
    switch (frame.event) {
      case 'checkpoint.start':
        this.inCheckpoint = true; this.checkpointBuffer.clear()
        return { terminal: false }
      case 'checkpoint.commit':
        this.inCheckpoint = false
        for (const [id, item] of this.checkpointBuffer) this.updates.set(id, item)
        this.checkpointBuffer.clear(); this.checkpointCommit = true
        return { terminal: false }
      case 'item.upsert': {
        this.currentRetry = null
        const item: AgentTimelineItem = { ...frame.data, streaming: frame.data.streaming === true }
        this.publishItem(item, item.streaming === true)
        return { terminal: false }
      }
      case 'item.delta': {
        this.currentRetry = null
        const d = frame.data
        const cur = this.active.get(d.id)
        const next: AgentTimelineItem = d.kind === 'tool' ? (() => {
          const inputText = `${cur?.input_text || ''}${d.input_delta || ''}`
          return { ...(cur || { id: d.id, kind: 'tool' }), id: d.id, kind: 'tool', status: cur?.status || 'running', streaming: true, tool_call_id: d.tool_call_id || cur?.tool_call_id || d.id, tool_name: d.tool_name || cur?.tool_name || 'unknown_tool', input_text: inputText, input: inputText, metadata: mergeAgentMessageMetadata(cur?.metadata, d.metadata) }
        })() : {
          ...(cur || { id: d.id, kind: d.kind }), id: d.id, kind: d.kind, text: `${cur?.text || ''}${d.text_delta || ''}`, streaming: true, metadata: mergeAgentMessageMetadata(cur?.metadata, d.metadata),
        }
        this.publishItem(next, true)
        return { terminal: false }
      }
      case 'item.complete': {
        const cur = this.active.get(frame.data.id)
        if (cur) this.publishItem({ ...cur, kind: cur.kind || frame.data.kind, streaming: false, metadata: mergeAgentMessageMetadata(cur.metadata, frame.data.metadata) }, false)
        else this.mergePatch(frame.data.id, { streaming: false, metadata: frame.data.metadata })
        return { terminal: false }
      }
      case 'item.patch': {
        const { id, status, metadata } = frame.data
        const cur = this.active.get(id) || this.updates.get(id)
        if (cur) this.publishItem({ ...cur, ...(status ? { status } : {}), metadata: mergeAgentMessageMetadata(cur.metadata, metadata) }, this.active.has(id))
        else this.mergePatch(id, { status, metadata })
        return { terminal: false }
      }
      case 'item.retract': {
        const ids = frame.data.ids || []
        if (ids.length) {
          const idSet = new Set(ids)
          for (const store of [this.active, this.updates]) {
            for (const [key, item] of store) {
              if (idSet.has(key) || idSet.has(item.tool_call_id || '') || idSet.has(item.metadata?.display_segment_id || '')) store.delete(key)
            }
          }
          this.retractIDs.push(...ids)
        }
        if (frame.data.retry) this.currentRetry = frame.data.retry
        return { terminal: false }
      }
      case 'turn.event':
        return { terminal: false, turnEvent: frame.data }
      case 'turn.done':
        this.currentRetry = null; this.finish()
        return { terminal: true }
      default: {
        const unhandled: never = frame
        throw new Error(`Unknown timeline stream event: ${String(unhandled)}`)
      }
    }
  }

  finish() {
    this.currentRetry = null
    for (const [id, item] of this.active) {
      if (item.kind === 'assistant' || item.kind === 'reasoning') this.publishItem({ ...item, streaming: false }, false)
      else this.active.delete(id)
    }
    this.active.clear()
  }

  takeBatch(): TimelineBatch {
    const batch: TimelineBatch = { retractIDs: this.retractIDs, updates: this.updates, patches: this.patches, checkpointCommit: this.checkpointCommit }
    this.retractIDs = []; this.updates = new Map(); this.patches = new Map(); this.checkpointCommit = false
    return batch
  }

  private publishItem(item: AgentTimelineItem, keepActive: boolean) {
    if (keepActive) this.active.set(item.id, item)
    else this.active.delete(item.id)
    ;(this.inCheckpoint ? this.checkpointBuffer : this.updates).set(item.id, item)
  }

  private mergePatch(id: string, patch: TimelinePatch) {
    const cur = this.patches.get(id)
    this.patches.set(id, {
      status: patch.status || cur?.status,
      streaming: patch.streaming !== undefined ? patch.streaming : cur?.streaming,
      metadata: mergeAgentMessageMetadata(cur?.metadata, patch.metadata),
    })
  }
}

export function applyTimelineBatch(items: AgentTimelineItem[], batch: TimelineBatch): AgentTimelineItem[] {
  if (!batch.retractIDs.length && !batch.updates.size && !batch.patches.size) return items
  let next = batch.retractIDs.length ? discardAgentPreviews(items, batch.retractIDs) : items
  if (batch.updates.size) {
    const remaining = new Map(batch.updates)
    next = next.map((item) => {
      const update = remaining.get(item.id)
      if (!update) return item
      remaining.delete(item.id)
      return mergeTimelineItem(item, update)
    })
    if (remaining.size) next = [...next, ...remaining.values()]
  }
  if (batch.patches.size) {
    next = next.map((item) => {
      const p = batch.patches.get(item.id)
      if (!p) return item
      return {
        ...item,
        ...(p.status ? { status: p.status } : {}),
        ...(p.streaming !== undefined ? { streaming: p.streaming } : item.streaming && p.metadata?.display_phase === 'final' ? { streaming: false } : {}),
        metadata: mergeAgentMessageMetadata(item.metadata, p.metadata),
      }
    })
  }
  return next
}
