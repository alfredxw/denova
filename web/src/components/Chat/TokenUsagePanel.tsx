import { useMemo } from 'react'
import { BarChart3, Clock3, Hash, Route } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { useTrajectoryNavigation } from '@/features/trajectory/trajectory-navigation'
import type { AgentTokenUsageRecord } from '@/lib/agent-message-view'
import type { TokenUsageChatMessage } from '@/lib/api'
import { focusDialogContentOnOpen } from './ContextCopyButton'

const MAX_TOKEN_USAGE_MESSAGES = 10
export type TokenUsageRecord = AgentTokenUsageRecord | TokenUsageChatMessage

type TokenUsageRow = {
  id: string; requestCreatedAt?: string; callCreatedAt?: string; finishReason: string
  requestedTools: string[]; afterTools: string[]; callIndex: number
  promptTokens: number; cachedPromptTokens: number; cacheWritePromptTokens: number
  uncachedPromptTokens: number; cacheHitRate: number; completionTokens: number; reasoningTokens: number; totalTokens: number
}

const num = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) ? v : 0)
const defaultNumberFormatter = new Intl.NumberFormat()
const fmtNum = (v: number) => (Number.isFinite(v) ? defaultNumberFormatter.format(v) : '0')
const fmtPct = (v: number) => (!Number.isFinite(v) || v <= 0 ? '0%' : `${Math.round(v * 1000) / 10}%`)
const tsVal = (v?: string) => { const t = v ? Date.parse(v) : NaN; return Number.isFinite(t) ? t : 0 }
const uncachedTokens = (v: { prompt_tokens?: number; cached_prompt_tokens?: number; uncached_prompt_tokens?: number }) =>
  num(v.uncached_prompt_tokens) > 0 ? num(v.uncached_prompt_tokens) : num(v.prompt_tokens) <= 0 ? 0 : Math.max(0, num(v.prompt_tokens) - Math.max(0, num(v.cached_prompt_tokens)))

const FINISH_REASON_KEYS: Record<string, string> = { tool_calls: 'toolCalls', stop: 'stop', end_turn: 'stop', length: 'length', content_filter: 'contentFilter' }

export function TokenUsageDialog({ projectId, open, messages, onOpenChange }: {
  projectId?: string; open: boolean; messages: TokenUsageRecord[]; onOpenChange: (open: boolean) => void
}) {
  const { t } = useTranslation()
  const trajectory = useTrajectoryNavigation()
  const usageMessages = useMemo(() => (open ? messages
    .filter((m) => (!m.role || m.role === 'token_usage') && (num(m.model_calls) > 0 || num(m.total_tokens) > 0))
    .slice().sort((a, b) => tsVal(a.created_at) - tsVal(b.created_at)).slice(-MAX_TOKEN_USAGE_MESSAGES) : []), [messages, open])

  const usageGroups = useMemo(() => (open ? usageMessages.map((msg) => {
    const runID = msg.run_id || msg.id || ''
    const calls = Array.isArray(msg.usage_calls) ? msg.usage_calls.filter((c) => num(c.prompt_tokens) > 0 || num(c.completion_tokens) > 0 || num(c.total_tokens) > 0) : []
    const rows: TokenUsageRow[] = calls.length === 0
      ? [{ id: `${runID || 'usage'}:summary`, requestCreatedAt: msg.created_at, callCreatedAt: msg.created_at, finishReason: '', requestedTools: [], afterTools: [], callIndex: msg.model_calls === 1 ? 1 : 0, promptTokens: num(msg.prompt_tokens), cachedPromptTokens: num(msg.cached_prompt_tokens), cacheWritePromptTokens: num(msg.cache_write_prompt_tokens), uncachedPromptTokens: uncachedTokens(msg), cacheHitRate: num(msg.cache_hit_rate), completionTokens: num(msg.completion_tokens), reasoningTokens: num(msg.reasoning_tokens), totalTokens: num(msg.total_tokens) }]
      : calls.slice().sort((a, b) => (num(a.index) - num(b.index)) || (tsVal(a.created_at) - tsVal(b.created_at))).map((c, i) => ({
          id: `${runID || 'usage'}:${c.index || i + 1}`, requestCreatedAt: msg.created_at, callCreatedAt: c.created_at || msg.created_at,
          finishReason: c.finish_reason || '', requestedTools: Array.isArray(c.requested_tools) ? c.requested_tools.filter(Boolean) : [], afterTools: Array.isArray(c.after_tools) ? c.after_tools.filter(Boolean) : [],
          callIndex: num(c.index) || i + 1, promptTokens: num(c.prompt_tokens), cachedPromptTokens: num(c.cached_prompt_tokens), cacheWritePromptTokens: num(c.cache_write_prompt_tokens),
          uncachedPromptTokens: uncachedTokens(c), cacheHitRate: num(c.cache_hit_rate), completionTokens: num(c.completion_tokens), reasoningTokens: num(c.reasoning_tokens), totalTokens: num(c.total_tokens),
        }))
    return { id: runID || msg.id || msg.created_at || 'usage', message: msg, rows }
  }) : []), [open, usageMessages])

  const stats = useMemo(() => {
    const acc = { count: 0, promptTokens: 0, cachedPromptTokens: 0, cacheWritePromptTokens: 0, uncachedPromptTokens: 0, completionTokens: 0, reasoningTokens: 0, totalTokens: 0, modelCalls: 0 as number | undefined, cacheHitRate: 0 }
    if (!open) return acc
    for (const m of usageMessages) {
      acc.count += 1; acc.promptTokens += num(m.prompt_tokens); acc.cachedPromptTokens += num(m.cached_prompt_tokens)
      acc.cacheWritePromptTokens += num(m.cache_write_prompt_tokens); acc.uncachedPromptTokens += uncachedTokens(m)
      acc.completionTokens += num(m.completion_tokens); acc.reasoningTokens += num(m.reasoning_tokens); acc.totalTokens += num(m.total_tokens)
      acc.modelCalls = acc.modelCalls !== undefined && num(m.model_calls) > 0 ? acc.modelCalls + m.model_calls! : undefined
    }
    acc.cacheHitRate = acc.promptTokens > 0 ? acc.cachedPromptTokens / acc.promptTokens : 0
    return acc
  }, [open, usageMessages])

  const summaryItems = useMemo(() => (open ? [
    [t('chat.tokenUsage.summary.requests'), fmtNum(stats.count)],
    [t('chat.tokenUsage.cacheHit'), fmtPct(stats.cacheHitRate)],
    [t('chat.tokenUsage.totalTokens'), fmtNum(stats.totalTokens)],
    [t('chat.tokenUsage.modelCalls'), stats.modelCalls === undefined ? t('chat.tokenUsage.unavailable') : fmtNum(stats.modelCalls)],
    [t('chat.tokenUsage.summary.prompt'), fmtNum(stats.promptTokens)],
    [t('chat.tokenUsage.summary.cached'), fmtNum(stats.cachedPromptTokens)],
    ...(stats.cacheWritePromptTokens > 0 ? [[t('chat.tokenUsage.summary.cacheWrite'), fmtNum(stats.cacheWritePromptTokens)]] : []),
    [t('chat.tokenUsage.summary.uncached'), fmtNum(stats.uncachedPromptTokens)],
    [t('chat.tokenUsage.summary.output'), fmtNum(stats.completionTokens)],
    [t('chat.tokenUsage.summary.reasoning'), fmtNum(stats.reasoningTokens)],
  ] : []), [open, stats, t])

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent tabIndex={-1} onOpenAutoFocus={focusDialogContentOnOpen} className="flex max-h-[88vh] max-w-[min(96vw,1400px)] flex-col gap-0 overflow-hidden border-[var(--nova-border)] bg-[var(--nova-bg)] p-0 text-[var(--nova-text)]">
        <DialogHeader className="border-b border-[var(--nova-border)] px-4 py-3">
          <DialogTitle className="flex items-center gap-2 text-sm"><BarChart3 className="h-4 w-4 text-[var(--nova-text-muted)]" />{t('chat.tokenUsage.dialogTitle')}</DialogTitle>
          <DialogDescription className="text-xs text-[var(--nova-text-faint)]">{t('chat.tokenUsage.dialogDescription')}</DialogDescription>
        </DialogHeader>
        <div className="min-h-0 flex-1 overflow-y-auto px-4 py-3">
          {usageGroups.some((g) => g.rows.length > 0) ? (
            <div className="space-y-4">
              <div className="grid gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-2 text-[11px] sm:grid-cols-4">
                {summaryItems.map(([label, value]) => <div key={label} className="min-w-0"><div className="truncate text-[var(--nova-text-faint)]">{label}</div><div className="mt-0.5 truncate font-mono font-medium text-[var(--nova-text)]">{value}</div></div>)}
              </div>
              <div className="grid gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-3 text-[11px] text-[var(--nova-text-muted)] md:grid-cols-3">
                {([[BarChart3, 'source'], [Hash, 'calls'], [Clock3, 'timing']] as const).map(([Icon, key]) => (
                  <div key={key} className="flex min-w-0 gap-2">
                    <span className="mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center rounded-md border border-[var(--nova-border-soft)] bg-[var(--nova-surface)] text-[var(--nova-text-faint)]"><Icon className="h-3.5 w-3.5" /></span>
                    <div className="min-w-0"><div className="font-medium text-[var(--nova-text)]">{t(`chat.tokenUsage.${key}.title`)}</div><div className="mt-0.5 leading-4 text-[var(--nova-text-faint)]">{t(`chat.tokenUsage.${key}.body`)}</div></div>
                  </div>
                ))}
              </div>
              <div className="overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)]">
                <div className="flex items-center justify-between gap-3 border-b border-[var(--nova-border)] px-3 py-2">
                  <h3 className="text-xs font-medium text-[var(--nova-text)]">{t('chat.tokenUsage.requestList')}</h3>
                  <span className="text-[11px] text-[var(--nova-text-faint)]">{t('chat.tokenUsage.requestAndCallCount', { requests: usageMessages.length, calls: stats.modelCalls === undefined ? t('chat.tokenUsage.unavailable') : stats.modelCalls })}</span>
                </div>
                <div className="space-y-3 p-2">
                  {usageGroups.map((group, idx) => {
                    const { message } = group
                    const runID = message.run_id?.trim() || ''
                    return (
                      <section key={group.id} className="overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border-soft)] bg-[var(--nova-surface)]">
                        <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1 border-b border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)] px-3 py-2 text-[11px]">
                          <div className="min-w-0">
                            <div className="font-medium text-[var(--nova-text)]">{t('chat.tokenUsage.requestGroup', { count: idx + 1 })}</div>
                            <div className="mt-0.5 flex flex-wrap gap-x-3 gap-y-1 text-[var(--nova-text-faint)]">
                              <span>{message.agent_kind || '-'}</span><span>{formatTimestamp(message.created_at)}</span><span>{t('chat.tokenUsage.columns.run')}: <span className="font-mono">{runID || '-'}</span></span>
                            </div>
                          </div>
                          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[var(--nova-text-muted)]">
                            <span>{t('chat.tokenUsage.modelCalls')}: {num(message.model_calls) > 0 ? fmtNum(message.model_calls!) : t('chat.tokenUsage.unavailable')}</span>
                            <span>{t('chat.tokenUsage.totalTokens')}: {fmtNum(num(message.total_tokens))}</span>
                            <span>{t('chat.tokenUsage.uncachedTokens')}: {fmtNum(uncachedTokens(message))}</span>
                            <span>{t('chat.tokenUsage.cacheHit')}: {fmtPct(num(message.cache_hit_rate))}</span>
                            {runID && projectId && trajectory.enabled && (
                              <button type="button" onClick={() => { onOpenChange(false); trajectory.open({ projectId, runId: runID }) }} className="nova-nav-item inline-flex h-6 items-center gap-1 rounded border border-[var(--nova-border)] px-1.5 font-sans text-[10px] text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]">
                                <Route className="h-3 w-3" />{t('trajectory.openRun')}
                              </button>
                            )}
                          </div>
                        </div>
                        <div className="divide-y divide-[var(--nova-border-soft)]">{group.rows.map((row) => <TokenUsageCallCard key={row.id} row={row} />)}</div>
                      </section>
                    )
                  })}
                </div>
              </div>
            </div>
          ) : <div className="flex min-h-40 items-center justify-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-xs text-[var(--nova-text-faint)]">{t('chat.tokenUsage.emptyDetail')}</div>}
        </div>
      </DialogContent>
    </Dialog>
  )
}

function TokenUsageCallCard({ row }: { row: TokenUsageRow }) {
  const { t } = useTranslation()
  const breakdown = (
    <div className="min-w-0">
      <div className="text-[10px] text-[var(--nova-text-faint)]">{t('chat.tokenUsage.columns.callTokens')}</div>
      <div className="font-mono font-medium text-[var(--nova-text)]">{fmtNum(row.totalTokens)}</div>
      <div className="mt-1 flex flex-wrap gap-x-2 gap-y-1 text-[10px] leading-4 text-[var(--nova-text-faint)]">
        {([['prompt', row.promptTokens], ['cached', row.cachedPromptTokens], ...(row.cacheWritePromptTokens > 0 ? [['cacheWrite', row.cacheWritePromptTokens] as const] : []), ['uncached', row.uncachedPromptTokens], ['completion', row.completionTokens], ['reasoning', row.reasoningTokens]] as const).map(([key, val]) => (
          <span key={key}>{t(`chat.tokenUsage.columns.${key}`)}: <span className="font-mono">{fmtNum(val)}</span></span>
        ))}
      </div>
    </div>
  )
  if (row.callIndex === 0) return <div className="space-y-2 p-3 text-xs"><div className="text-[var(--nova-text-faint)]">{t('chat.tokenUsage.aggregateOnly')}</div>{breakdown}</div>
  const purpose = row.requestedTools.length ? t('chat.tokenUsage.finishReason.toolCallsWithName', { tools: row.requestedTools.join(', ') })
    : row.afterTools.length ? t('chat.tokenUsage.finishReason.afterTool', { tools: row.afterTools.join(', ') })
      : FINISH_REASON_KEYS[row.finishReason] ? t(`chat.tokenUsage.finishReason.${FINISH_REASON_KEYS[row.finishReason]}`)
        : row.finishReason ? t('chat.tokenUsage.finishReason.raw', { reason: row.finishReason }) : t('chat.tokenUsage.finishReason.unknown')
  const toolBadges = (tools: string[], empty: string) => tools.length
    ? <div className="mt-1 flex flex-wrap gap-1">{tools.map((tool, i) => <span key={`${tool}-${i}`} className="inline-flex min-w-0 max-w-full rounded-md border border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px]"><span className="min-w-0 truncate font-mono text-[var(--nova-text-muted)]">{tool}</span></span>)}</div>
    : <div className="mt-0.5 text-[11px] text-[var(--nova-text-faint)]">{empty}</div>
  return (
    <div className="grid gap-2 p-2.5 text-xs md:grid-cols-[92px_minmax(250px,1.15fr)_minmax(210px,1fr)_minmax(210px,1fr)_minmax(170px,0.8fr)_92px] md:items-center md:gap-3">
      <div className="min-w-0"><div className="font-medium text-[var(--nova-text)]">{t('chat.tokenUsage.callIndex', { count: row.callIndex })}</div><div className="mt-0.5 text-[10px] text-[var(--nova-text-faint)]">{purpose}</div></div>
      {breakdown}
      <div className="min-w-0"><div className="text-[10px] text-[var(--nova-text-faint)]">{t('chat.tokenUsage.columns.requestedTools')}</div>{toolBadges(row.requestedTools, t('chat.tokenUsage.tool.none'))}</div>
      <div className="min-w-0"><div className="text-[10px] text-[var(--nova-text-faint)]">{t('chat.tokenUsage.columns.afterTools')}</div>{toolBadges(row.afterTools, '-')}</div>
      <div className="min-w-0"><div className="text-[10px] text-[var(--nova-text-faint)]">{t('chat.tokenUsage.columns.callTime')}</div><div className="mt-0.5 font-mono text-[11px] text-[var(--nova-text)]">{formatTimestamp(row.callCreatedAt || row.requestCreatedAt)}</div></div>
      <div className="min-w-0 md:text-right"><div className="text-[10px] text-[var(--nova-text-faint)]">{t('chat.tokenUsage.columns.cacheHit')}</div><div className="mt-0.5 font-mono font-medium text-[var(--nova-text)]">{fmtPct(row.cacheHitRate)}</div></div>
    </div>
  )
}

const timestampFormatter = new Intl.DateTimeFormat(undefined, { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false })

function formatTimestamp(value?: string) {
  const ts = tsVal(value)
  if (!ts) return '-'
  const parts = timestampFormatter.formatToParts(new Date(ts))
  const g = (type: Intl.DateTimeFormatPartTypes) => parts.find((p) => p.type === type)?.value || ''
  return `${g('year')}-${g('month')}-${g('day')} ${g('hour')}:${g('minute')}:${g('second')}`
}
