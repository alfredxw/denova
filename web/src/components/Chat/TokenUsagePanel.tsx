import { BarChart3, Clock3, Hash, Route } from 'lucide-react'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import type { TokenUsageChatMessage } from '@/lib/api'
import type { AgentTokenUsageRecord } from '@/lib/agent-message-view'
import { useTrajectoryNavigation } from '@/features/trajectory/trajectory-navigation'
import { focusDialogContentOnOpen } from './ContextCopyButton'

const MAX_TOKEN_USAGE_MESSAGES = 10

export type TokenUsageRecord = AgentTokenUsageRecord | TokenUsageChatMessage

type TokenUsageRow = {
  id: string
  requestCreatedAt?: string
  callCreatedAt?: string
  finishReason: string
  requestedTools: string[]
  afterTools: string[]
  callIndex: number
  promptTokens: number
  cachedPromptTokens: number
  cacheWritePromptTokens: number
  uncachedPromptTokens: number
  cacheHitRate: number
  completionTokens: number
  reasoningTokens: number
  totalTokens: number
}

const num = (value: unknown) => (typeof value === 'number' && Number.isFinite(value) ? value : 0)
const formatNumber = (value: number) => (Number.isFinite(value) ? new Intl.NumberFormat().format(value) : '0')
const formatPercent = (value: number) => (!Number.isFinite(value) || value <= 0 ? '0%' : `${Math.round(value * 1000) / 10}%`)
const timestampValue = (value?: string) => { const ts = value ? Date.parse(value) : NaN; return Number.isFinite(ts) ? ts : 0 }

function uncachedTokens(value: { prompt_tokens?: number; cached_prompt_tokens?: number; uncached_prompt_tokens?: number }) {
  const explicit = num(value.uncached_prompt_tokens)
  if (explicit > 0) return explicit
  const prompt = num(value.prompt_tokens)
  return prompt <= 0 ? 0 : Math.max(0, prompt - Math.max(0, num(value.cached_prompt_tokens)))
}

export function TokenUsageDialog({ projectId, open, messages, onOpenChange }: {
  projectId?: string
  open: boolean
  messages: TokenUsageRecord[]
  onOpenChange: (open: boolean) => void
}) {
  const { t } = useTranslation()
  const trajectoryNavigation = useTrajectoryNavigation()
  const usageMessages = useMemo(() => (
    messages
      .filter((message) => (!message.role || message.role === 'token_usage') && (num(message.model_calls) > 0 || num(message.total_tokens) > 0))
      .slice()
      .sort((a, b) => timestampValue(a.created_at) - timestampValue(b.created_at))
      .slice(-MAX_TOKEN_USAGE_MESSAGES)
  ), [messages])
  const usageGroups = useMemo(() => buildTokenUsageGroups(usageMessages), [usageMessages])
  const stats = useMemo(() => summarizeTokenUsage(usageMessages), [usageMessages])
  const hasUsage = usageGroups.some((group) => group.rows.length > 0)

  const handleOpenTrajectory = (runID: string) => {
    if (!projectId || !runID) return
    onOpenChange(false)
    trajectoryNavigation.open({ projectId, runId: runID })
  }

  const summaryItems = [
    { label: t('chat.tokenUsage.summary.requests'), value: formatNumber(stats.count) },
    { label: t('chat.tokenUsage.cacheHit'), value: formatPercent(stats.cacheHitRate) },
    { label: t('chat.tokenUsage.totalTokens'), value: formatNumber(stats.totalTokens) },
    { label: t('chat.tokenUsage.modelCalls'), value: stats.modelCalls === undefined ? t('chat.tokenUsage.unavailable') : formatNumber(stats.modelCalls) },
    { label: t('chat.tokenUsage.summary.prompt'), value: formatNumber(stats.promptTokens) },
    { label: t('chat.tokenUsage.summary.cached'), value: formatNumber(stats.cachedPromptTokens) },
    ...(stats.cacheWritePromptTokens > 0 ? [{ label: t('chat.tokenUsage.summary.cacheWrite'), value: formatNumber(stats.cacheWritePromptTokens) }] : []),
    { label: t('chat.tokenUsage.summary.uncached'), value: formatNumber(stats.uncachedPromptTokens) },
    { label: t('chat.tokenUsage.summary.output'), value: formatNumber(stats.completionTokens) },
    { label: t('chat.tokenUsage.summary.reasoning'), value: formatNumber(stats.reasoningTokens) },
  ]
  const notes = [
    { icon: BarChart3, key: 'source' },
    { icon: Hash, key: 'calls' },
    { icon: Clock3, key: 'timing' },
  ] as const

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        tabIndex={-1}
        onOpenAutoFocus={focusDialogContentOnOpen}
        className="flex max-h-[88vh] max-w-[min(96vw,1400px)] flex-col gap-0 overflow-hidden border-[var(--nova-border)] bg-[var(--nova-bg)] p-0 text-[var(--nova-text)]"
      >
        <DialogHeader className="border-b border-[var(--nova-border)] px-4 py-3">
          <DialogTitle className="flex items-center gap-2 text-sm">
            <BarChart3 className="h-4 w-4 text-[var(--nova-text-muted)]" />
            {t('chat.tokenUsage.dialogTitle')}
          </DialogTitle>
          <DialogDescription className="text-xs text-[var(--nova-text-faint)]">
            {t('chat.tokenUsage.dialogDescription')}
          </DialogDescription>
        </DialogHeader>
        <div className="min-h-0 flex-1 overflow-y-auto px-4 py-3">
          {hasUsage ? (
            <div className="space-y-4">
              <div className="grid gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-2 text-[11px] sm:grid-cols-4">
                {summaryItems.map((item) => (
                  <div key={item.label} className="min-w-0">
                    <div className="truncate text-[var(--nova-text-faint)]">{item.label}</div>
                    <div className="mt-0.5 truncate font-mono font-medium text-[var(--nova-text)]">{item.value}</div>
                  </div>
                ))}
              </div>
              <div className="grid gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-3 text-[11px] text-[var(--nova-text-muted)] md:grid-cols-3">
                {notes.map(({ icon: Icon, key }) => (
                  <div key={key} className="flex min-w-0 gap-2">
                    <span className="mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center rounded-md border border-[var(--nova-border-soft)] bg-[var(--nova-surface)] text-[var(--nova-text-faint)]">
                      <Icon className="h-3.5 w-3.5" />
                    </span>
                    <div className="min-w-0">
                      <div className="font-medium text-[var(--nova-text)]">{t(`chat.tokenUsage.${key}.title`)}</div>
                      <div className="mt-0.5 leading-4 text-[var(--nova-text-faint)]">{t(`chat.tokenUsage.${key}.body`)}</div>
                    </div>
                  </div>
                ))}
              </div>
              <div className="overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)]">
                <div className="flex items-center justify-between gap-3 border-b border-[var(--nova-border)] px-3 py-2">
                  <h3 className="text-xs font-medium text-[var(--nova-text)]">{t('chat.tokenUsage.requestList')}</h3>
                  <span className="text-[11px] text-[var(--nova-text-faint)]">
                    {t('chat.tokenUsage.requestAndCallCount', { requests: usageMessages.length, calls: stats.modelCalls === undefined ? t('chat.tokenUsage.unavailable') : stats.modelCalls })}
                  </span>
                </div>
                <div className="space-y-3 p-2">
                  {usageGroups.map((group, groupIndex) => {
                    const { message } = group
                    const runID = message.run_id?.trim() || ''
                    return (
                      <section key={group.id} className="overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border-soft)] bg-[var(--nova-surface)]">
                        <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1 border-b border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)] px-3 py-2 text-[11px]">
                          <div className="min-w-0">
                            <div className="font-medium text-[var(--nova-text)]">{t('chat.tokenUsage.requestGroup', { count: groupIndex + 1 })}</div>
                            <div className="mt-0.5 flex flex-wrap gap-x-3 gap-y-1 text-[var(--nova-text-faint)]">
                              <span>{message.agent_kind || '-'}</span>
                              <span>{formatTimestamp(message.created_at)}</span>
                              <span>{t('chat.tokenUsage.columns.run')}: <span className="font-mono">{runID || '-'}</span></span>
                            </div>
                          </div>
                          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[var(--nova-text-muted)]">
                            <span>{t('chat.tokenUsage.modelCalls')}: {num(message.model_calls) > 0 ? formatNumber(message.model_calls!) : t('chat.tokenUsage.unavailable')}</span>
                            <span>{t('chat.tokenUsage.totalTokens')}: {formatNumber(num(message.total_tokens))}</span>
                            <span>{t('chat.tokenUsage.uncachedTokens')}: {formatNumber(uncachedTokens(message))}</span>
                            <span>{t('chat.tokenUsage.cacheHit')}: {formatPercent(num(message.cache_hit_rate))}</span>
                            {runID && projectId && trajectoryNavigation.enabled ? (
                              <button
                                type="button"
                                onClick={() => handleOpenTrajectory(runID)}
                                className="nova-nav-item inline-flex h-6 items-center gap-1 rounded border border-[var(--nova-border)] px-1.5 font-sans text-[10px] text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]"
                              >
                                <Route className="h-3 w-3" />
                                {t('trajectory.openRun')}
                              </button>
                            ) : null}
                          </div>
                        </div>
                        <div className="divide-y divide-[var(--nova-border-soft)]">
                          {group.rows.map((row) => <TokenUsageCallCard key={row.id} row={row} />)}
                        </div>
                      </section>
                    )
                  })}
                </div>
              </div>
            </div>
          ) : (
            <div className="flex min-h-40 items-center justify-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-xs text-[var(--nova-text-faint)]">
              {t('chat.tokenUsage.emptyDetail')}
            </div>
          )}
        </div>
      </DialogContent>
    </Dialog>
  )
}

function TokenUsageCallCard({ row }: { row: TokenUsageRow }) {
  const { t } = useTranslation()
  if (row.callIndex === 0) {
    return <div className="space-y-2 p-3 text-xs"><div className="text-[var(--nova-text-faint)]">{t('chat.tokenUsage.aggregateOnly')}</div><TokenBreakdown row={row} /></div>
  }
  return (
    <div className="grid gap-2 p-2.5 text-xs md:grid-cols-[92px_minmax(250px,1.15fr)_minmax(210px,1fr)_minmax(210px,1fr)_minmax(170px,0.8fr)_92px] md:items-center md:gap-3">
      <div className="min-w-0">
        <div className="font-medium text-[var(--nova-text)]">{t('chat.tokenUsage.callIndex', { count: row.callIndex })}</div>
        <div className="mt-0.5 text-[10px] text-[var(--nova-text-faint)]">{formatCallPurpose(row, t)}</div>
      </div>
      <TokenBreakdown row={row} />
      <div className="min-w-0">
        <div className="text-[10px] text-[var(--nova-text-faint)]">{t('chat.tokenUsage.columns.requestedTools')}</div>
        <ToolList tools={row.requestedTools} empty={t('chat.tokenUsage.tool.none')} />
      </div>
      <div className="min-w-0">
        <div className="text-[10px] text-[var(--nova-text-faint)]">{t('chat.tokenUsage.columns.afterTools')}</div>
        <ToolList tools={row.afterTools} empty="-" />
      </div>
      <div className="min-w-0">
        <div className="text-[10px] text-[var(--nova-text-faint)]">{t('chat.tokenUsage.columns.callTime')}</div>
        <div className="mt-0.5 font-mono text-[11px] text-[var(--nova-text)]">{formatTimestamp(row.callCreatedAt || row.requestCreatedAt)}</div>
      </div>
      <div className="min-w-0 md:text-right">
        <div className="text-[10px] text-[var(--nova-text-faint)]">{t('chat.tokenUsage.columns.cacheHit')}</div>
        <div className="mt-0.5 font-mono font-medium text-[var(--nova-text)]">{formatPercent(row.cacheHitRate)}</div>
      </div>
    </div>
  )
}

function ToolList({ tools, empty }: { tools: string[]; empty: string }) {
  if (!tools.length) return <div className="mt-0.5 text-[11px] text-[var(--nova-text-faint)]">{empty}</div>
  return (
    <div className="mt-1 flex flex-wrap gap-1">
      {tools.map((tool, index) => (
        <span key={`${tool}-${index}`} className="inline-flex min-w-0 max-w-full rounded-md border border-[var(--nova-border-soft)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px]">
          <span className="min-w-0 truncate font-mono text-[var(--nova-text-muted)]">{tool}</span>
        </span>
      ))}
    </div>
  )
}

function TokenBreakdown({ row }: { row: TokenUsageRow }) {
  const { t } = useTranslation()
  const fields = [
    ['prompt', row.promptTokens],
    ['cached', row.cachedPromptTokens],
    ...(row.cacheWritePromptTokens > 0 ? [['cacheWrite', row.cacheWritePromptTokens] as const] : []),
    ['uncached', row.uncachedPromptTokens],
    ['completion', row.completionTokens],
    ['reasoning', row.reasoningTokens],
  ] as const
  return (
    <div className="min-w-0">
      <div className="text-[10px] text-[var(--nova-text-faint)]">{t('chat.tokenUsage.columns.callTokens')}</div>
      <div className="font-mono font-medium text-[var(--nova-text)]">{formatNumber(row.totalTokens)}</div>
      <div className="mt-1 flex flex-wrap gap-x-2 gap-y-1 text-[10px] leading-4 text-[var(--nova-text-faint)]">
        {fields.map(([key, value]) => (
          <span key={key}>{t(`chat.tokenUsage.columns.${key}`)}: <span className="font-mono">{formatNumber(value)}</span></span>
        ))}
      </div>
    </div>
  )
}

function summarizeTokenUsage(usageMessages: TokenUsageRecord[]) {
  const acc = {
    count: 0, promptTokens: 0, cachedPromptTokens: 0, cacheWritePromptTokens: 0,
    uncachedPromptTokens: 0, completionTokens: 0, reasoningTokens: 0, totalTokens: 0,
    modelCalls: 0 as number | undefined, cacheHitRate: 0,
  }
  for (const message of usageMessages) {
    acc.count += 1
    acc.promptTokens += num(message.prompt_tokens)
    acc.cachedPromptTokens += num(message.cached_prompt_tokens)
    acc.cacheWritePromptTokens += num(message.cache_write_prompt_tokens)
    acc.uncachedPromptTokens += uncachedTokens(message)
    acc.completionTokens += num(message.completion_tokens)
    acc.reasoningTokens += num(message.reasoning_tokens)
    acc.totalTokens += num(message.total_tokens)
    acc.modelCalls = acc.modelCalls !== undefined && num(message.model_calls) > 0 ? acc.modelCalls + message.model_calls! : undefined
  }
  acc.cacheHitRate = acc.promptTokens > 0 ? acc.cachedPromptTokens / acc.promptTokens : 0
  return acc
}

function buildTokenUsageGroups(messages: TokenUsageRecord[]) {
  return messages.map((message) => {
    const runID = message.run_id || message.id || ''
    const calls = Array.isArray(message.usage_calls)
      ? message.usage_calls.filter((call) => num(call.prompt_tokens) > 0 || num(call.completion_tokens) > 0 || num(call.total_tokens) > 0)
      : []
    const rows: TokenUsageRow[] = calls.length === 0 ? [{
      id: `${runID || 'usage'}:summary`, requestCreatedAt: message.created_at, callCreatedAt: message.created_at,
      finishReason: '', requestedTools: [], afterTools: [], callIndex: message.model_calls === 1 ? 1 : 0,
      promptTokens: num(message.prompt_tokens), cachedPromptTokens: num(message.cached_prompt_tokens),
      cacheWritePromptTokens: num(message.cache_write_prompt_tokens), uncachedPromptTokens: uncachedTokens(message),
      cacheHitRate: num(message.cache_hit_rate), completionTokens: num(message.completion_tokens),
      reasoningTokens: num(message.reasoning_tokens), totalTokens: num(message.total_tokens),
    }] : calls
      .slice()
      .sort((a, b) => (num(a.index) - num(b.index)) || (timestampValue(a.created_at) - timestampValue(b.created_at)))
      .map((call, index) => ({
        id: `${runID || 'usage'}:${call.index || index + 1}`,
        requestCreatedAt: message.created_at, callCreatedAt: call.created_at || message.created_at,
        finishReason: call.finish_reason || '',
        requestedTools: Array.isArray(call.requested_tools) ? call.requested_tools.filter(Boolean) : [],
        afterTools: Array.isArray(call.after_tools) ? call.after_tools.filter(Boolean) : [],
        callIndex: num(call.index) || index + 1,
        promptTokens: num(call.prompt_tokens), cachedPromptTokens: num(call.cached_prompt_tokens),
        cacheWritePromptTokens: num(call.cache_write_prompt_tokens), uncachedPromptTokens: uncachedTokens(call),
        cacheHitRate: num(call.cache_hit_rate), completionTokens: num(call.completion_tokens),
        reasoningTokens: num(call.reasoning_tokens), totalTokens: num(call.total_tokens),
      }))
    return { id: runID || message.id || message.created_at || 'usage', message, rows }
  })
}

function formatCallPurpose(row: TokenUsageRow, t: ReturnType<typeof useTranslation>['t']) {
  if (row.requestedTools.length > 0) return t('chat.tokenUsage.finishReason.toolCallsWithName', { tools: row.requestedTools.join(', ') })
  if (row.afterTools.length > 0) return t('chat.tokenUsage.finishReason.afterTool', { tools: row.afterTools.join(', ') })
  const mapped: Record<string, string> = {
    tool_calls: 'toolCalls', stop: 'stop', end_turn: 'stop', length: 'length', content_filter: 'contentFilter',
  }
  const key = mapped[row.finishReason]
  if (key) return t(`chat.tokenUsage.finishReason.${key}`)
  return row.finishReason ? t('chat.tokenUsage.finishReason.raw', { reason: row.finishReason }) : t('chat.tokenUsage.finishReason.unknown')
}

function formatTimestamp(value?: string) {
  const ts = timestampValue(value)
  if (!ts) return '-'
  const parts = new Intl.DateTimeFormat(undefined, {
    year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false,
  }).formatToParts(new Date(ts))
  const get = (type: Intl.DateTimeFormatPartTypes) => parts.find((item) => item.type === type)?.value || ''
  return `${get('year')}-${get('month')}-${get('day')} ${get('hour')}:${get('minute')}:${get('second')}`
}
