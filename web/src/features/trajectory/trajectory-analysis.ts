import type { AgentRunTrace, AgentRunTraceRecord } from '@/lib/api'

export interface TrajectorySpanItem {
  id: string
  index: number
  kind: 'llm' | 'tool' | 'other'
  label: string
  status: string
  startedMs: number
  offsetMs: number
  durationMs: number
  attrs: Record<string, unknown>
  raw: AgentRunTraceRecord
}

export interface TrajectoryRecordItem {
  id: string
  index: number
  type: string
  label: string
  preview: string
  createdAt: string
  payload: unknown
  raw: AgentRunTraceRecord
}

export interface TrajectorySummaryAnalysis {
  totalDurationMs: number
  llmDurationMs: number
  toolDurationMs: number
  llmCalls: number
  toolCalls: number
  promptTokens: number
  cachedTokens: number
  cacheHitRate?: number
  spans: TrajectorySpanItem[]
  records: TrajectoryRecordItem[]
}

export function formatTrajectoryDuration(ms?: number): string {
  if (ms === undefined || !Number.isFinite(ms) || ms < 0) return '—'
  if (ms < 1000) return `${Math.round(ms)}ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(ms < 10_000 ? 2 : 1)}s`
  const minutes = Math.floor(ms / 60_000)
  const seconds = ((ms % 60_000) / 1000).toFixed(0)
  return `${minutes}m ${seconds}s`
}

export function analyzeTrajectory(trace: AgentRunTrace): TrajectorySummaryAnalysis {
  const rawSpans: Array<Omit<TrajectorySpanItem, 'offsetMs'>> = []
  const records: TrajectoryRecordItem[] = []
  let llmDurationMs = 0
  let toolDurationMs = 0

  trace.records.forEach((record, index) => {
    const data = record.data || {}
    if (record.type === 'trace_span') {
      const name = str(data.name) || 'span'
      const attrs = obj(data.attrs)
      const kind: TrajectorySpanItem['kind'] = name.includes('llm') || name.includes('model')
        ? 'llm'
        : name.includes('tool')
          ? 'tool'
          : 'other'
      const durationMs = num(data.duration_ms)
      const startedMs = parseTime(str(data.started_at) || record.created_at)
      const label = kind === 'tool'
        ? str(attrs.tool_name) || name
        : kind === 'llm'
          ? str(attrs.model) || name
          : name
      if (kind === 'llm') llmDurationMs += durationMs
      if (kind === 'tool') toolDurationMs += durationMs
      rawSpans.push({
        id: str(data.span_id) || `span-${index}`,
        index,
        kind,
        label,
        status: str(data.status) || 'ok',
        startedMs,
        durationMs,
        attrs,
        raw: record,
      })
    }

    const preview = recordPreview(record)
    records.push({
      id: `rec-${index}`,
      index,
      type: record.type,
      label: recordLabel(record),
      preview,
      createdAt: record.created_at,
      payload: record.type === 'trace_content' ? (data.payload ?? data) : data,
      raw: record,
    })
  })

  const minStart = rawSpans.reduce((min, s) => (s.startedMs > 0 && (min === 0 || s.startedMs < min) ? s.startedMs : min), 0)
  const spans: TrajectorySpanItem[] = rawSpans.map((s) => ({
    ...s,
    offsetMs: minStart > 0 && s.startedMs >= minStart ? s.startedMs - minStart : 0,
  }))
  const spanEnd = spans.reduce((max, s) => Math.max(max, s.offsetMs + s.durationMs), 0)
  const totalDurationMs = Math.max(trace.summary.duration_ms || 0, spanEnd, llmDurationMs + toolDurationMs)

  return {
    totalDurationMs,
    llmDurationMs,
    toolDurationMs,
    llmCalls: trace.summary.llm_calls ?? spans.filter((s) => s.kind === 'llm').length,
    toolCalls: trace.summary.tool_calls ?? spans.filter((s) => s.kind === 'tool').length,
    promptTokens: trace.summary.prompt_tokens || 0,
    cachedTokens: trace.summary.cached_prompt_tokens || 0,
    cacheHitRate: trace.summary.cache_hit_rate,
    spans,
    records,
  }
}

function recordLabel(record: AgentRunTraceRecord): string {
  const data = record.data || {}
  if (record.type === 'trace_span') {
    const attrs = obj(data.attrs)
    return str(attrs.tool_name) || str(attrs.model) || str(data.name) || record.type
  }
  if (record.type === 'trace_content') {
    return str(data.type) || str(data.content_type) || 'content'
  }
  if (record.type === 'event') {
    return str(data.event_type) || 'event'
  }
  return str(data.tool_name) || record.type
}

function recordPreview(record: AgentRunTraceRecord): string {
  const data = record.data || {}
  const candidates = [
    str(data.error),
    str(data.status),
    str(data.content),
    str(data.message),
    str(obj(data.payload).content),
    str(obj(data.event_data).content),
    str(obj(data.attrs).finish_reason),
  ].filter(Boolean)
  const text = candidates[0] || ''
  return text.length > 140 ? `${text.slice(0, 140)}…` : text
}

function str(v: unknown): string { return typeof v === 'string' ? v.trim() : '' }
function num(v: unknown): number { return typeof v === 'number' && Number.isFinite(v) ? v : 0 }
function obj(v: unknown): Record<string, unknown> {
  return v && typeof v === 'object' && !Array.isArray(v) ? v as Record<string, unknown> : {}
}
function parseTime(v: string): number {
  if (!v) return 0
  const parsed = Date.parse(v)
  return Number.isFinite(parsed) ? parsed : 0
}
