import { useMemo, useState } from 'react'
import { AlertTriangle, Check, ChevronRight, Clipboard, Search } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import type { AgentRunTrace } from '@/lib/api'
import { cn } from '@/lib/utils'
import { analyzeTrajectory, formatTrajectoryDuration, type TrajectorySpanItem } from './trajectory-analysis'

type WorkspaceTab = 'records' | 'timeline' | 'raw'

export function TrajectoryTraceWorkspace({ trace }: { trace: AgentRunTrace }) {
  const { t } = useTranslation()
  const [tab, setTab] = useState<WorkspaceTab>('records')
  const [query, setQuery] = useState('')
  const [expandedIDs, setExpandedIDs] = useState<Set<string>>(() => new Set())
  const [selectedSpanID, setSelectedSpanID] = useState('')
  const [copiedID, setCopiedID] = useState('')

  const analysis = useMemo(() => analyzeTrajectory(trace), [trace])
  const normalizedQuery = query.trim().toLowerCase()
  const visibleRecords = useMemo(() => (
    normalizedQuery
      ? analysis.records.filter((item) => (
        `${item.type} ${item.label} ${item.preview} ${JSON.stringify(item.payload)}`.toLowerCase().includes(normalizedQuery)
      ))
      : analysis.records
  ), [analysis.records, normalizedQuery])

  const selectedSpan: TrajectorySpanItem | null = useMemo(
    () => analysis.spans.find((s) => s.id === selectedSpanID) ?? analysis.spans[0] ?? null,
    [analysis.spans, selectedSpanID],
  )

  const toggleExpanded = (id: string) => {
    setExpandedIDs((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  const copyJSON = async (id: string, value: unknown) => {
    try {
      await navigator.clipboard.writeText(JSON.stringify(value, null, 2))
      setCopiedID(id)
      window.setTimeout(() => setCopiedID((cur) => (cur === id ? '' : cur)), 1500)
    } catch (error) {
      console.warn('[TrajectoryTraceWorkspace.tsx] clipboard write failed', error)
    }
  }

  const cacheText = analysis.cacheHitRate !== undefined
    ? `${Math.round(analysis.cacheHitRate * 100)}%`
    : analysis.promptTokens > 0
      ? `${Math.round((analysis.cachedTokens / analysis.promptTokens) * 100)}%`
      : '—'

  return (
    <div className="flex h-full min-h-0 min-w-0 flex-col">
      <div className="flex shrink-0 flex-wrap items-center gap-x-4 gap-y-1 border-b border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-1.5 text-[10px]">
        <Metric label={t('trajectory.metric.total')} value={formatTrajectoryDuration(analysis.totalDurationMs)} />
        <Metric label={t('trajectory.metric.model')} value={`${analysis.llmCalls} · ${formatTrajectoryDuration(analysis.llmDurationMs)}`} />
        <Metric label={t('trajectory.metric.tools')} value={`${analysis.toolCalls} · ${formatTrajectoryDuration(analysis.toolDurationMs)}`} />
        <Metric label={t('trajectory.metric.cache')} value={cacheText} />
      </div>

      <div className="flex h-8 shrink-0 items-center gap-1 border-b border-[var(--nova-border)] px-2" role="tablist" aria-label={t('trajectory.workspace.tabs')}>
        {(['records', 'timeline', 'raw'] as const).map((view) => (
          <button
            key={view}
            type="button"
            role="tab"
            aria-selected={tab === view}
            onClick={() => setTab(view)}
            className={cn(
              'relative h-full min-w-0 px-2.5 text-[10px] text-[var(--nova-text-faint)] transition-colors hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]',
              tab === view && 'bg-[var(--nova-active)] text-[var(--nova-text)] after:absolute after:inset-x-2 after:bottom-0 after:h-px after:bg-[var(--nova-text-muted)]',
            )}
          >
            {t(`trajectory.view.${view}`)}
          </button>
        ))}
        {tab === 'records' && (
          <div className="ml-auto flex items-center gap-1 rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 py-0.5">
            <Search className="size-3 text-[var(--nova-text-faint)]" />
            <input
              type="search"
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              placeholder={t('common.search')}
              className="w-36 bg-transparent text-[10px] text-[var(--nova-text)] outline-none placeholder:text-[var(--nova-text-faint)] sm:w-48"
            />
          </div>
        )}
      </div>

      {trace.truncated && (
        <div className="flex shrink-0 items-center gap-2 border-b border-[var(--nova-border)] bg-[var(--nova-warning-bg)] px-3 py-1 text-[10px] text-[var(--nova-warning)]">
          <AlertTriangle className="size-3" />{t('trajectory.truncated')}
        </div>
      )}

      {tab === 'records' && (
        <div className="min-h-0 flex-1 space-y-1 overflow-auto p-3">
          {visibleRecords.map((item) => {
            const expanded = expandedIDs.has(item.id)
            return (
              <div key={item.id} className="overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)]">
                <button
                  type="button"
                  aria-expanded={expanded}
                  onClick={() => toggleExpanded(item.id)}
                  className="flex min-h-8 w-full cursor-pointer items-center gap-2 px-2.5 py-1.5 text-left hover:bg-[var(--nova-hover)]"
                >
                  <ChevronRight className={cn('size-3 shrink-0 text-[var(--nova-text-faint)] transition-transform', expanded && 'rotate-90')} />
                  <span className="shrink-0 rounded bg-[var(--nova-active)] px-1.5 py-0.5 font-mono text-[9px] text-[var(--nova-text-muted)]">{item.type}</span>
                  <span className="shrink-0 font-mono text-[10px] font-medium text-[var(--nova-text)]">{item.label}</span>
                  {item.preview && <span className="min-w-0 flex-1 truncate text-[10px] text-[var(--nova-text-faint)]">{item.preview}</span>}
                </button>
                {expanded && (
                  <div className="border-t border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)] p-2.5">
                    <div className="mb-1.5 flex items-center justify-between text-[9px] text-[var(--nova-text-faint)]">
                      <span>#{item.index + 1} · {item.createdAt || '—'}</span>
                      <Button type="button" size="icon-xs" variant="ghost" onClick={() => void copyJSON(item.id, item.raw)} aria-label={t('trajectory.inspector.copy')}>
                        {copiedID === item.id ? <Check className="size-3 text-[var(--nova-success)]" /> : <Clipboard className="size-3" />}
                      </Button>
                    </div>
                    <pre className="m-0 max-h-96 overflow-auto whitespace-pre-wrap font-mono text-[11px] leading-relaxed text-[var(--nova-text)] [overflow-wrap:anywhere]">
                      {JSON.stringify(item.payload, null, 2)}
                    </pre>
                  </div>
                )}
              </div>
            )
          })}
          {visibleRecords.length === 0 && (
            <div className="py-10 text-center text-xs text-[var(--nova-text-faint)]">{t('trajectory.inspector.empty')}</div>
          )}
        </div>
      )}

      {tab === 'timeline' && (
        <div className="grid min-h-0 flex-1 grid-cols-1 divide-y divide-[var(--nova-border)] overflow-hidden lg:grid-cols-[minmax(0,1fr)_360px] lg:divide-x lg:divide-y-0">
          <div className="min-h-0 space-y-1 overflow-auto p-3">
            {analysis.spans.length === 0 ? (
              <div className="py-10 text-center text-xs text-[var(--nova-text-faint)]">{t('trajectory.timeline.empty')}</div>
            ) : analysis.spans.map((span) => {
              const total = Math.max(analysis.totalDurationMs, 1)
              const leftPct = Math.min(98, (span.offsetMs / total) * 100)
              const widthPct = Math.max(1.5, Math.min(100 - leftPct, (span.durationMs / total) * 100))
              const active = selectedSpan?.id === span.id
              return (
                <button
                  key={span.id}
                  type="button"
                  onClick={() => setSelectedSpanID(span.id)}
                  className={cn(
                    'flex w-full cursor-pointer flex-col gap-1 rounded-[var(--nova-radius)] border px-2.5 py-1.5 text-left transition-colors',
                    active ? 'border-[var(--nova-text-muted)] bg-[var(--nova-active)]' : 'border-[var(--nova-border-soft)] bg-[var(--nova-surface)] hover:bg-[var(--nova-hover)]',
                  )}
                >
                  <div className="flex items-center justify-between gap-2 text-[10px]">
                    <span className="truncate font-mono font-medium text-[var(--nova-text)]">{span.label}</span>
                    <span className="shrink-0 font-mono text-[var(--nova-text-faint)]">{formatTrajectoryDuration(span.durationMs)}</span>
                  </div>
                  <div className="relative h-2 w-full overflow-hidden rounded-full bg-[var(--nova-surface-2)]">
                    <div
                      className={cn(
                        'absolute top-0 h-full rounded-full',
                        span.status === 'error' ? 'bg-[var(--nova-danger)]' : span.kind === 'llm' ? 'bg-[var(--nova-accent-green)]' : 'bg-[var(--nova-warning)]',
                      )}
                      style={{ left: `${leftPct}%`, width: `${widthPct}%` }}
                    />
                  </div>
                </button>
              )
            })}
          </div>
          <aside className="min-h-0 overflow-auto bg-[var(--nova-surface-2)] p-3">
            {selectedSpan ? (
              <div className="space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <div className="truncate font-mono text-xs font-medium text-[var(--nova-text)]">{selectedSpan.label}</div>
                  <Button type="button" size="icon-xs" variant="ghost" onClick={() => void copyJSON(selectedSpan.id, selectedSpan.raw)} aria-label={t('trajectory.inspector.copy')}>
                    {copiedID === selectedSpan.id ? <Check className="size-3 text-[var(--nova-success)]" /> : <Clipboard className="size-3" />}
                  </Button>
                </div>
                <div className="font-mono text-[10px] text-[var(--nova-text-faint)]">
                  {selectedSpan.kind} · {selectedSpan.status} · {formatTrajectoryDuration(selectedSpan.durationMs)}
                </div>
                <pre className="m-0 whitespace-pre-wrap font-mono text-[11px] leading-relaxed text-[var(--nova-text)] [overflow-wrap:anywhere]">
                  {JSON.stringify(selectedSpan.attrs, null, 2)}
                </pre>
              </div>
            ) : (
              <div className="py-10 text-center text-xs text-[var(--nova-text-faint)]">{t('trajectory.inspector.empty')}</div>
            )}
          </aside>
        </div>
      )}

      {tab === 'raw' && (
        <div className="flex min-h-0 flex-1 flex-col overflow-hidden p-3">
          <div className="mb-2 flex justify-end">
            <Button type="button" size="xs" variant="outline" onClick={() => void copyJSON('raw', trace)}>
              {copiedID === 'raw' ? <Check className="mr-1 size-3 text-[var(--nova-success)]" /> : <Clipboard className="mr-1 size-3" />}
              {t('trajectory.inspector.copy')}
            </Button>
          </div>
          <pre className="m-0 min-h-0 flex-1 overflow-auto rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-3 font-mono text-[11px] leading-relaxed text-[var(--nova-text)] [overflow-wrap:anywhere]">
            {JSON.stringify(trace, null, 2)}
          </pre>
        </div>
      )}
    </div>
  )
}

function Metric({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex items-baseline gap-1.5">
      <span className="text-[var(--nova-text-faint)]">{label}</span>
      <span className="font-mono font-medium text-[var(--nova-text)]">{value}</span>
    </div>
  )
}
