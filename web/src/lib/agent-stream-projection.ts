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

/**
 * Projects typed Timeline SSE frames into incremental display batches.
 * Retains only active streaming items and the current render batch; completed
 * items live in the UI list. Self-healing on delta frames without requiring
 * synthetic start events.
 */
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

  get seq(): number {
    return this.latestSeq
  }

  get retry(): TimelineRetryInfo | null {
    return this.currentRetry
  }

  consume(frame: TimelineStreamEvent): { terminal: boolean; turnEvent?: Extract<TimelineStreamEvent, { event: 'turn.event' }>['data'] } {
    if (frame.seq && frame.seq > this.latestSeq) {
      this.latestSeq = frame.seq
    }
    switch (frame.event) {
      case 'checkpoint.start':
        this.inCheckpoint = true
        this.checkpointBuffer.clear()
        return { terminal: false }

      case 'checkpoint.commit': {
        this.inCheckpoint = false
        for (const [id, item] of this.checkpointBuffer) {
          this.updates.set(id, item)
        }
        this.checkpointBuffer.clear()
        this.checkpointCommit = true
        return { terminal: false }
      }

      case 'item.upsert': {
        this.currentRetry = null
        // Backend omits `streaming` when false (Go omitempty); normalize explicitly
        // so settled upserts always clear a prior streaming flag during merge.
        const item: AgentTimelineItem = { ...frame.data, streaming: frame.data.streaming === true }
        this.publishItem(item, item.streaming === true)
        return { terminal: false }
      }

      case 'item.delta': {
        this.currentRetry = null
        const delta = frame.data
        const existing = this.active.get(delta.id)
        if (delta.kind === 'tool') {
          const nextInputText = `${existing?.input_text || ''}${delta.input_delta || ''}`
          const next: AgentTimelineItem = {
            ...(existing || { id: delta.id, kind: 'tool' }),
            id: delta.id,
            kind: 'tool',
            status: existing?.status || 'running',
            streaming: true,
            tool_call_id: delta.tool_call_id || existing?.tool_call_id || delta.id,
            tool_name: delta.tool_name || existing?.tool_name || 'unknown_tool',
            input_text: nextInputText,
            input: nextInputText,
            metadata: mergeAgentMessageMetadata(existing?.metadata, delta.metadata),
          }
          this.publishItem(next, true)
          return { terminal: false }
        }
        const next: AgentTimelineItem = {
          ...(existing || { id: delta.id, kind: delta.kind }),
          id: delta.id,
          kind: delta.kind,
          text: `${existing?.text || ''}${delta.text_delta || ''}`,
          streaming: true,
          metadata: mergeAgentMessageMetadata(existing?.metadata, delta.metadata),
        }
        this.publishItem(next, true)
        return { terminal: false }
      }

      case 'item.complete': {
        const { id, kind, metadata } = frame.data
        const existing = this.active.get(id)
        if (existing) {
          this.publishItem({
            ...existing,
            kind: existing.kind || kind,
            streaming: false,
            metadata: mergeAgentMessageMetadata(existing.metadata, metadata),
          }, false)
        } else {
          // Item may already exist from durable history; patch it settled.
          this.mergePatch(id, { streaming: false, metadata })
        }
        return { terminal: false }
      }

      case 'item.patch': {
        const { id, status, metadata } = frame.data
        const existing = this.active.get(id) || this.updates.get(id)
        if (existing) {
          const updated: AgentTimelineItem = {
            ...existing,
            ...(status ? { status } : {}),
            metadata: mergeAgentMessageMetadata(existing.metadata, metadata),
          }
          this.publishItem(updated, this.active.has(id))
        } else {
          this.mergePatch(id, { status, metadata })
        }
        return { terminal: false }
      }

      case 'item.retract': {
        const ids = frame.data.ids || []
        if (ids.length > 0) {
          const idSet = new Set(ids)
          for (const [key, item] of this.active) {
            if (idSet.has(key) || idSet.has(item.tool_call_id || '') || idSet.has(item.metadata?.display_segment_id || '')) {
              this.active.delete(key)
            }
          }
          for (const [key, item] of this.updates) {
            if (idSet.has(key) || idSet.has(item.tool_call_id || '') || idSet.has(item.metadata?.display_segment_id || '')) {
              this.updates.delete(key)
            }
          }
          this.retractIDs.push(...ids)
        }
        if (frame.data.retry) {
          this.currentRetry = frame.data.retry
        }
        return { terminal: false }
      }

      case 'turn.event':
        return { terminal: false, turnEvent: frame.data }

      case 'turn.done':
        this.currentRetry = null
        this.finish()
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
      if (item.kind === 'assistant' || item.kind === 'reasoning') {
        this.publishItem({ ...item, streaming: false }, false)
      } else {
        this.active.delete(id)
      }
    }
    this.active.clear()
  }

  takeBatch(): TimelineBatch {
    const batch: TimelineBatch = {
      retractIDs: this.retractIDs,
      updates: this.updates,
      patches: this.patches,
      checkpointCommit: this.checkpointCommit,
    }
    this.retractIDs = []
    this.updates = new Map()
    this.patches = new Map()
    this.checkpointCommit = false
    return batch
  }

  private publishItem(item: AgentTimelineItem, keepActive: boolean) {
    if (keepActive) this.active.set(item.id, item)
    else this.active.delete(item.id)
    if (this.inCheckpoint) {
      this.checkpointBuffer.set(item.id, item)
      return
    }
    this.updates.set(item.id, item)
  }

  private mergePatch(id: string, patch: TimelinePatch) {
    const existing = this.patches.get(id)
    this.patches.set(id, {
      status: patch.status || existing?.status,
      streaming: patch.streaming !== undefined ? patch.streaming : existing?.streaming,
      metadata: mergeAgentMessageMetadata(existing?.metadata, patch.metadata),
    })
  }
}

export function applyTimelineBatch(
  items: AgentTimelineItem[],
  batch: TimelineBatch,
): AgentTimelineItem[] {
  if (!batch.retractIDs.length && !batch.updates.size && !batch.patches.size) {
    return items
  }
  let next = batch.retractIDs.length > 0 ? discardAgentPreviews(items, batch.retractIDs) : items

  if (batch.updates.size > 0) {
    const remaining = new Map(batch.updates)
    next = next.map((item) => {
      const update = remaining.get(item.id)
      if (!update) return item
      remaining.delete(item.id)
      return mergeTimelineItem(item, update)
    })
    if (remaining.size > 0) {
      next = [...next, ...remaining.values()]
    }
  }

  if (batch.patches.size > 0) {
    next = next.map((item) => {
      const patch = batch.patches.get(item.id)
      if (!patch) return item
      return {
        ...item,
        ...(patch.status ? { status: patch.status } : {}),
        ...(patch.streaming !== undefined
          ? { streaming: patch.streaming }
          : item.streaming && patch.metadata?.display_phase === 'final' ? { streaming: false } : {}),
        metadata: mergeAgentMessageMetadata(item.metadata, patch.metadata),
      }
    })
  }

  return next
}
