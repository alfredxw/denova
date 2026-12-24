import { AlertTriangle, Check, ChevronRight, Clipboard, Search } from 'lucide-react'
import { useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import type { AgentRunTrace, AgentRunTraceRecord } from '@/lib/api'
import { cn } from '@/lib/utils'

interface SpanItem { id: string; kind: 'llm' | 'tool' | 'other'; label: string; status: string; offsetMs: number; durationMs: number; attrs: Record<string, unknown>; raw: AgentRunTraceRecord }
interface RecordItem { id: string; index: number; type: string; label: string; preview: string; createdAt: string; payload: unknown; raw: AgentRunTraceRecord }

const PRE_CLASS = 'm-0 whitespace-pre-wrap font-mono text-[11px] leading-relaxed text-[var(--nova-text)] [overflow-wrap:anywhere]'
const str = (v: unknown) => (typeof v === 'string' ? v.trim() : '')
const num = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) ? v : 0)
const obj = (v: unknown): Record<string, unknown> => (v && typeof v === 'object' && !Array.isArray(v) ? v as Record<string, unknown> : {})
const parseTime = (v: string) => { const p = v ? Date.parse(v) : NaN; return Number.isFinite(p) ? p : 0 }

export function formatTrajectoryDuration(ms?: number): string {
  if (ms === undefined || !Number.isFinite(ms) || ms < 0) return '—'
  if (ms < 1000) return `${Math.round(ms)}ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(ms < 10_000 ? 2 : 1)}s`
  return `${Math.floor(ms / 60_000)}m ${((ms % 60_000) / 1000).toFixed(0)}s`
}

function analyzeTrajectory(trace: AgentRunTrace) {
  const rawSpans: Array<Omit<SpanItem, 'offsetMs'> & { startedMs: number }> = []
  const records: RecordItem[] = []
  let llmDurationMs = 0, toolDurationMs = 0

  trace.records.forEach((record, index) => {
    const data = record.data || {}
    if (record.type === 'trace_span') {
      const name = str(data.name) || 'span', attrs = obj(data.attrs), durationMs = num(data.duration_ms)
      const kind: SpanItem['kind'] = name.includes('llm') || name.includes('model') ? 'llm' : name.includes('tool') ? 'tool' : 'other'
      if (kind === 'llm') llmDurationMs += durationMs
      if (kind === 'tool') toolDurationMs += durationMs
      rawSpans.push({ id: str(data.span_id) || `span-${index}`, kind, label: kind === 'tool' ? str(attrs.tool_name) || name : kind === 'llm' ? str(attrs.model) || name : name, status: str(data.status) || 'ok', startedMs: parseTime(str(data.started_at) || record.created_at), durationMs, attrs, raw: record })
    }
    const label = record.type === 'trace_span' ? str(obj(data.attrs).tool_name) || str(obj(data.attrs).model) || str(data.name) || record.type
      : record.type === 'trace_content' ? str(data.type) || str(data.content_type) || 'content'
      : record.type === 'event' ? str(data.event_type) || 'event'
      : str(data.tool_name) || record.type
    const preview = [data.error, data.status, data.content, data.message, obj(data.payload).content, obj(data.event_data).content, obj(data.attrs).finish_reason].map(str).find(Boolean) || ''
    records.push({ id: `rec-${index}`, index, type: record.type, label, preview: preview.length > 140 ? `${preview.slice(0, 140)}…` : preview, createdAt: record.created_at, payload: record.type === 'trace_content' ? (data.payload ?? data) : data, raw: record })
  })

  const minStart = rawSpans.reduce((m, s) => (s.startedMs > 0 && (m === 0 || s.startedMs < m) ? s.startedMs : m), 0)
  const spans: SpanItem[] = rawSpans.map(({ startedMs, ...s }) => ({ ...s, offsetMs: minStart > 0 && startedMs >= minStart ? startedMs - minStart : 0 }))
  return {
    totalDurationMs: Math.max(trace.summary.duration_ms || 0, spans.reduce((m, s) => Math.max(m, s.offsetMs + s.durationMs), 0), llmDurationMs + toolDurationMs),
    llmDurationMs, toolDurationMs,
    llmCalls: trace.summary.llm_calls ?? spans.filter((s) => s.kind === 'llm').length,
    toolCalls: trace.summary.tool_calls ?? spans.filter((s) => s.kind === 'tool').length,
    promptTokens: trace.summary.prompt_tokens || 0,
    cachedTokens: trace.summary.cached_prompt_tokens || 0,
    cacheHitRate: trace.summary.cache_hit_rate,
    spans, records,
  }
}

export function TrajectoryTraceWorkspace({ trace }: { trace: AgentRunTrace }) {
  const { t } = useTranslation()
  const [tab, setTab] = useState<'records' | 'timeline' | 'raw'>('records')
  const [query, setQuery] = useState('')
  const [expandedIDs, setExpandedIDs] = useState<Set<string>>(() => new Set())
  const [selectedSpanID, setSelectedSpanID] = useState('')
  const [copiedID, setCopiedID] = useState('')

  const analysis = useMemo(() => analyzeTrajectory(trace), [trace])
  const needle = query.trim().toLowerCase()
  const visibleRecords = useMemo(() => (needle ? analysis.records.filter((r) => `${r.type} ${r.label} ${r.preview} ${JSON.stringify(r.payload)}`.toLowerCase().includes(needle)) : analysis.records), [analysis.records, needle])
  const selectedSpan = useMemo(() => analysis.spans.find((s) => s.id === selectedSpanID) ?? analysis.spans[0] ?? null, [analysis.spans, selectedSpanID])

  const copyJSON = async (id: string, value: unknown) => {
    try {
      await navigator.clipboard.writeText(JSON.stringify(value, null, 2))
      setCopiedID(id)
      window.setTimeout(() => setCopiedID((cur) => (cur === id ? '' : cur)), 1500)
    } catch (error) { console.warn('[TrajectoryTraceWorkspace.tsx] clipboard write failed', error) }
  }
  const renderCopyBtn = (id: string, value: unknown, withLabel = false) => (
    <Button type="button" size={withLabel ? 'xs' : 'icon-xs'} variant={withLabel ? 'outline' : 'ghost'} onClick={() => void copyJSON(id, value)} aria-label={withLabel ? undefined : t('trajectory.inspector.copy')}>
      {copiedID === id ? <Check className={cn('size-3 text-[var(--nova-success)]', withLabel && 'mr-1')} /> : <Clipboard className={cn('size-3', withLabel && 'mr-1')} />}
      {withLabel && t('trajectory.inspector.copy')}
    </Button>
  )

  const cacheText = analysis.cacheHitRate !== undefined ? `${Math.round(analysis.cacheHitRate * 100)}%` : analysis.promptTokens > 0 ? `${Math.round((analysis.cachedTokens / analysis.promptTokens) * 100)}%` : '—'

  return (
    <div className="flex h-full min-h-0 min-w-0 flex-col">
      <div className="flex shrink-0 flex-wrap items-center gap-x-4 gap-y-1 border-b border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-1.5 text-[10px]">
        {([
          [t('trajectory.metric.total'), formatTrajectoryDuration(analysis.totalDurationMs)],
          [t('common.model'), `${analysis.llmCalls} · ${formatTrajectoryDuration(analysis.llmDurationMs)}`],
          [t('trajectory.metric.tools'), `${analysis.toolCalls} · ${formatTrajectoryDuration(analysis.toolDurationMs)}`],
          [t('trajectory.metric.cache'), cacheText],
        ] as const).map(([label, value]) => (
          <div key={label} className="flex items-baseline gap-1.5"><span className="text-[var(--nova-text-faint)]">{label}</span><span className="font-mono font-medium text-[var(--nova-text)]">{value}</span></div>
        ))}
      </div>
      <div className="flex h-8 shrink-0 items-center gap-1 border-b border-[var(--nova-border)] px-2" role="tablist" aria-label={t('trajectory.workspace.tabs')}>
        {(['records', 'timeline', 'raw'] as const).map((view) => (
          <button key={view} type="button" role="tab" aria-selected={tab === view} onClick={() => setTab(view)}
            className={cn('relative h-full min-w-0 px-2.5 text-[10px] text-[var(--nova-text-faint)] transition-colors hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]',
              tab === view && 'bg-[var(--nova-active)] text-[var(--nova-text)] after:absolute after:inset-x-2 after:bottom-0 after:h-px after:bg-[var(--nova-text-muted)]')}>
            {t(`trajectory.view.${view}`)}
          </button>
        ))}
        {tab === 'records' && (
          <div className="ml-auto flex items-center gap-1 rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 py-0.5">
            <Search className="size-3 text-[var(--nova-text-faint)]" />
            <input type="search" value={query} onChange={(e) => setQuery(e.target.value)} placeholder={t('common.search')} className="w-36 bg-transparent text-[10px] text-[var(--nova-text)] outline-none placeholder:text-[var(--nova-text-faint)] sm:w-48" />
          </div>
        )}
      </div>
      {trace.truncated && (
        <div className="flex shrink-0 items-center gap-2 border-b border-[var(--nova-border)] bg-[var(--nova-warning-bg)] px-3 py-1 text-[10px] text-[var(--nova-warning)]"><AlertTriangle className="size-3" />{t('trajectory.truncated')}</div>
      )}
      {tab === 'records' && (
        <div className="min-h-0 flex-1 space-y-1 overflow-auto p-3">
          {visibleRecords.map((item) => {
            const expanded = expandedIDs.has(item.id)
            return (
              <div key={item.id} className="overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)]">
                <button type="button" aria-expanded={expanded} onClick={() => setExpandedIDs((p) => { const n = new Set(p); if (n.has(item.id)) n.delete(item.id); else n.add(item.id); return n })}
                  className="flex min-h-8 w-full cursor-pointer items-center gap-2 px-2.5 py-1.5 text-left hover:bg-[var(--nova-hover)]">
                  <ChevronRight className={cn('size-3 shrink-0 text-[var(--nova-text-faint)] transition-transform', expanded && 'rotate-90')} />
                  <span className="shrink-0 rounded bg-[var(--nova-active)] px-1.5 py-0.5 font-mono text-[9px] text-[var(--nova-text-muted)]">{item.type}</span>
                  <span className="shrink-0 font-mono text-[10px] font-medium text-[var(--nova-text)]">{item.label}</span>
                  {item.preview && <span className="min-w-0 flex-1 truncate text-[10px] text-[var(--nova-text-faint)]">{item.preview}</span>}
                </button>
                {expanded && (
                  <div className="border-t border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)] p-2.5">
                    <div className="mb-1.5 flex items-center justify-between text-[9px] text-[var(--nova-text-faint)]"><span>#{item.index + 1} · {item.createdAt || '—'}</span>{renderCopyBtn(item.id, item.raw)}</div>
                    <pre className={cn(PRE_CLASS, 'max-h-96 overflow-auto')}>{JSON.stringify(item.payload, null, 2)}</pre>
                  </div>
                )}
              </div>
            )
          })}
          {!visibleRecords.length && <div className="py-10 text-center text-xs text-[var(--nova-text-faint)]">{t('trajectory.inspector.empty')}</div>}
        </div>
      )}
      {tab === 'timeline' && (
        <div className="grid min-h-0 flex-1 grid-cols-1 divide-y divide-[var(--nova-border)] overflow-hidden lg:grid-cols-[minmax(0,1fr)_360px] lg:divide-x lg:divide-y-0">
          <div className="min-h-0 space-y-1 overflow-auto p-3">
            {!analysis.spans.length ? <div className="py-10 text-center text-xs text-[var(--nova-text-faint)]">{t('trajectory.timeline.empty')}</div> : analysis.spans.map((span) => {
              const total = Math.max(analysis.totalDurationMs, 1), leftPct = Math.min(98, (span.offsetMs / total) * 100), widthPct = Math.max(1.5, Math.min(100 - leftPct, (span.durationMs / total) * 100))
              return (
                <button key={span.id} type="button" onClick={() => setSelectedSpanID(span.id)}
                  className={cn('flex w-full cursor-pointer flex-col gap-1 rounded-[var(--nova-radius)] border px-2.5 py-1.5 text-left transition-colors', selectedSpan?.id === span.id ? 'border-[var(--nova-text-muted)] bg-[var(--nova-active)]' : 'border-[var(--nova-border-soft)] bg-[var(--nova-surface)] hover:bg-[var(--nova-hover)]')}>
                  <div className="flex items-center justify-between gap-2 text-[10px]"><span className="truncate font-mono font-medium text-[var(--nova-text)]">{span.label}</span><span className="shrink-0 font-mono text-[var(--nova-text-faint)]">{formatTrajectoryDuration(span.durationMs)}</span></div>
                  <div className="relative h-2 w-full overflow-hidden rounded-full bg-[var(--nova-surface-2)]">
                    <div className={cn('absolute top-0 h-full rounded-full', span.status === 'error' ? 'bg-[var(--nova-danger)]' : span.kind === 'llm' ? 'bg-[var(--nova-accent-green)]' : 'bg-[var(--nova-warning)]')} style={{ left: `${leftPct}%`, width: `${widthPct}%` }} />
                  </div>
                </button>
              )
            })}
          </div>
          <aside className="min-h-0 overflow-auto bg-[var(--nova-surface-2)] p-3">
            {selectedSpan ? (
              <div className="space-y-2">
                <div className="flex items-center justify-between gap-2"><div className="truncate font-mono text-xs font-medium text-[var(--nova-text)]">{selectedSpan.label}</div>{renderCopyBtn(selectedSpan.id, selectedSpan.raw)}</div>
                <div className="font-mono text-[10px] text-[var(--nova-text-faint)]">{selectedSpan.kind} · {selectedSpan.status} · {formatTrajectoryDuration(selectedSpan.durationMs)}</div>
                <pre className={PRE_CLASS}>{JSON.stringify(selectedSpan.attrs, null, 2)}</pre>
              </div>
            ) : <div className="py-10 text-center text-xs text-[var(--nova-text-faint)]">{t('trajectory.inspector.empty')}</div>}
          </aside>
        </div>
      )}
      {tab === 'raw' && (
        <div className="flex min-h-0 flex-1 flex-col overflow-hidden p-3">
          <div className="mb-2 flex justify-end">{renderCopyBtn('raw', trace, true)}</div>
          <pre className={cn(PRE_CLASS, 'min-h-0 flex-1 overflow-auto rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-3')}>{JSON.stringify(trace, null, 2)}</pre>
        </div>
      )}
    </div>
  )
}
