import { useMemo, useState, type ReactNode } from 'react'
import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { ArrowDown, ArrowUp, BarChart3, RefreshCw } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Bar, BarChart, CartesianGrid, Cell, ReferenceLine, XAxis, YAxis } from 'recharts'
import { LoadingState } from '@/components/common/LoadingState'
import { ResourceWorkspace } from '@/components/layout/resource-workspace'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { ChartContainer, ChartTooltip, ChartTooltipContent } from '@/components/ui/chart'
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { Progress } from '@/components/ui/progress'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { requestSettingsSection } from '@/features/onboarding/events'
import { GLOBAL_SETTINGS_TARGET, settingsQueryOptions } from '@/features/settings/query'
import { requestJSON } from '@/lib/api'
import { cn } from '@/lib/utils'

interface UsageTotals {
  requests: number; external_turns: number; failed_requests: number; unknown_usage: number
  prompt: number; cached: number; cache_write?: number; output: number; tokens: number
  duration_ms: number; ttft_ms: number; ttft_requests: number; latency_p50_ms: number | null; latency_p95_ms: number | null
}

interface StatisticsReport {
  projects: Array<{ id: string; name: string }>
  game: { stories: Array<{ id: string; project_id: string; name: string; turns: number; active_days: number; last_active_date: string; new_branches: number }>; days: Array<{ date: string; turns: number }>; new_branches: number }
  writing: { projects: Array<{ id: string; name: string; words: number; chapters: number; confirmed: number }>; days: Array<{ date: string; delta: number | null }> }
  usage: { totals: UsageTotals; days: Array<UsageTotals & { date: string }>; models: Array<UsageTotals & { name: string; runtime: string }> }
  issues: number
}

type Metric = 'tokens' | 'requests' | 'latency'
interface Column<T> { id: string; label: string; render: (row: T) => ReactNode; sortValue?: (row: T) => number | string | null }

const reportedTokens = (u: UsageTotals) => (u.requests + u.external_turns > u.unknown_usage ? u.tokens : null)
const meanLatency = (u: UsageTotals) => (u.requests ? u.duration_ms / u.requests : null)
const firstChunk = (u: UsageTotals) => (u.ttft_requests ? u.ttft_ms / u.ttft_requests : null)

function SectionCard({ title, action, empty, children }: { title: string; action?: ReactNode; empty?: string; children?: ReactNode }) {
  return (
    <Card size="sm">
      <CardHeader className="flex flex-wrap items-center justify-between gap-2"><CardTitle>{title}</CardTitle>{action}</CardHeader>
      <CardContent>{empty ? <Empty className="py-8"><EmptyHeader><EmptyTitle>{empty}</EmptyTitle></EmptyHeader></Empty> : children}</CardContent>
    </Card>
  )
}

function MetricStrip({ items }: { items: Array<{ label: string; value: string; detail?: ReactNode }> }) {
  return (
    <dl className={cn('grid grid-cols-2 gap-x-4 gap-y-3', items.length > 4 ? 'sm:grid-cols-3 xl:grid-cols-6' : 'sm:grid-cols-4')}>
      {items.map((item) => (
        <div key={item.label} className="flex min-w-0 flex-col gap-1">
          <dt className="text-xs text-muted-foreground">{item.label}</dt>
          <dd className="text-xl font-semibold tracking-tight tabular-nums">{item.value}</dd>
          {item.detail && <dd className="text-xs text-muted-foreground">{item.detail}</dd>}
        </div>
      ))}
    </dl>
  )
}

function TrendBarChart<T extends { date: string }>({ data, dataKey, label, color, yWidth = 48, allowDecimals, yTickFormatter, tooltipFormatter, referenceZero, cellFill }: {
  data: T[]; dataKey: string; label: string; color: string; yWidth?: number; allowDecimals?: boolean
  yTickFormatter: (value: number) => string; tooltipFormatter?: (value: unknown) => ReactNode; referenceZero?: boolean; cellFill?: (row: T) => string
}) {
  return (
    <ChartContainer config={{ [dataKey]: { label, color } }} className="h-48 w-full aspect-auto">
      <BarChart accessibilityLayer data={data} margin={{ top: 8, right: 8, left: 0 }}>
        <CartesianGrid vertical={false} />
        <XAxis dataKey="date" tickLine={false} axisLine={false} minTickGap={28} tickFormatter={(v: string) => v.slice(5).replace('-', '/')} />
        <YAxis tickLine={false} axisLine={false} width={yWidth} allowDecimals={allowDecimals} tickFormatter={yTickFormatter} />
        <ChartTooltip content={<ChartTooltipContent formatter={tooltipFormatter} />} />
        {referenceZero && <ReferenceLine y={0} stroke="var(--border)" />}
        <Bar isAnimationActive={false} dataKey={dataKey} fill={cellFill ? undefined : `var(--color-${dataKey})`} radius={3} maxBarSize={28}>
          {cellFill && data.map((row) => <Cell key={row.date} fill={cellFill(row)} />)}
        </Bar>
      </BarChart>
    </ChartContainer>
  )
}

function StatisticsTable<T>({ label, rows, columns, rowKey, defaultSort }: { label: string; rows: T[]; columns: Column<T>[]; rowKey: (row: T) => string; defaultSort: string }) {
  const [sort, setSort] = useState({ id: defaultSort, descending: true })
  const sortValue = columns.find((c) => c.id === sort.id)?.sortValue
  // Missing observations always sort last in either direction.
  const ordered = sortValue ? [...rows].sort((a, b) => {
    const l = sortValue(a), r = sortValue(b)
    if (l === null) return r === null ? 0 : 1
    if (r === null) return -1
    const cmp = typeof l === 'number' && typeof r === 'number' ? l - r : String(l).localeCompare(String(r))
    return sort.descending ? -cmp : cmp
  }) : rows
  return (
    <div className="overflow-x-auto" role="region" aria-label={label} tabIndex={0}>
      <table className="w-full text-sm">
        <caption className="sr-only">{label}</caption>
        <thead><tr className="border-b">{columns.map((col, idx) => (
          <th key={col.id} scope="col" className={cn('px-2 py-1 text-right font-normal whitespace-nowrap text-muted-foreground', idx === 0 && 'text-left')} aria-sort={col.id === sort.id ? (sort.descending ? 'descending' : 'ascending') : undefined}>
            {col.sortValue ? (
              <Button variant="ghost" size="sm" onClick={() => setSort({ id: col.id, descending: sort.id === col.id ? !sort.descending : true })}>
                {col.label}{col.id === sort.id && (sort.descending ? <ArrowDown data-icon="inline-end" /> : <ArrowUp data-icon="inline-end" />)}
              </Button>
            ) : col.label}
          </th>
        ))}</tr></thead>
        <tbody>{ordered.map((row) => (
          <tr key={rowKey(row)} className="border-b last:border-0">{columns.map((col, idx) => (
            <td key={col.id} className={cn('px-2 py-3 text-right align-middle whitespace-nowrap tabular-nums', idx === 0 && 'min-w-40 max-w-64 text-left whitespace-normal wrap-anywhere')}>{col.render(row)}</td>
          ))}</tr>
        ))}</tbody>
      </table>
    </div>
  )
}

export function StatisticsPage({ visible }: { visible: boolean }) {
  const { t, i18n } = useTranslation()
  const [project, setProject] = useState('all')
  const [days, setDays] = useState('7')
  const [tab, setTab] = useState('writing')
  const [metric, setMetric] = useState<Metric>('tokens')
  const settings = useQuery(settingsQueryOptions(GLOBAL_SETTINGS_TARGET))
  const enabled = settings.isSuccess && settings.data.effective.statistics_enabled !== false
  const query = useQuery({
    queryKey: ['statistics', project, days],
    queryFn: ({ signal }) => {
      const params = new URLSearchParams({ days, timezone: Intl.DateTimeFormat().resolvedOptions().timeZone })
      if (project !== 'all') params.set('project_id', project)
      return requestJSON<StatisticsReport>(`/api/statistics?${params}`, { signal })
    },
    enabled: visible && enabled,
    staleTime: 0,
    refetchInterval: visible && enabled ? 30_000 : false,
    placeholderData: keepPreviousData,
  })

  const lang = i18n.language
  const formatters = useMemo(() => ({
    number: new Intl.NumberFormat(lang),
    compact: new Intl.NumberFormat(lang, { notation: 'compact', maximumFractionDigits: 1 }),
    percent: new Intl.NumberFormat(lang, { style: 'percent', minimumFractionDigits: 1, maximumFractionDigits: 1 }),
    seconds: new Intl.NumberFormat(lang, { maximumFractionDigits: 1 }),
  }), [lang])

  // Release ResizeObservers when this retained route is hidden.
  if (!visible) return null

  if (!enabled) {
    return (
      <ResourceWorkspace title={t('statistics.title')} className="h-full min-h-0">
        {settings.isPending ? <LoadingState label={t('statistics.loading')} variant="panel" /> : (
          <Empty>
            <EmptyHeader><EmptyMedia variant="icon"><BarChart3 /></EmptyMedia><EmptyTitle>{t(settings.isError ? 'statistics.loadFailed' : 'statistics.disabled')}</EmptyTitle></EmptyHeader>
            <Button variant="outline" onClick={() => requestSettingsSection('general')}>{t('statistics.openSettings')}</Button>
          </Empty>
        )}
      </ResourceWorkspace>
    )
  }

  const number = (v: number) => formatters.number.format(v)
  const compact = (v: number) => formatters.compact.format(v)
  const percent = (v: number) => formatters.percent.format(v)
  const seconds = (ms: number | null) => (ms === null ? '—' : t('statistics.seconds', { value: formatters.seconds.format(ms / 1000) }))

  const renderWriting = (w: StatisticsReport['writing']) => {
    const words = w.projects.reduce((s, i) => s + i.words, 0)
    const chapters = w.projects.reduce((s, i) => s + i.chapters, 0)
    const confirmed = w.projects.reduce((s, i) => s + i.confirmed, 0)
    const observed = w.days.filter((i) => i.delta !== null)
    const delta = observed.reduce((s, i) => s + (i.delta ?? 0), 0)
    return (
      <div className="flex flex-col gap-4">
        <MetricStrip items={[
          { label: t('statistics.manuscript'), value: number(words) },
          { label: t('statistics.netChange'), value: observed.length ? `${delta > 0 ? '+' : ''}${number(delta)}` : '—' },
          { label: t('statistics.chapters'), value: number(chapters) },
          { label: t('statistics.confirmed'), value: `${number(confirmed)} / ${number(chapters)}`, detail: chapters > 0 && <Progress value={100 * confirmed / chapters} aria-label={t('statistics.chapterProgress')} /> },
        ]} />
        <SectionCard title={t('statistics.writingTrend')} empty={!observed.length ? t('statistics.noWritingHistory') : undefined}>
          <TrendBarChart data={w.days} dataKey="delta" label={t('statistics.netChange')} color="var(--nova-success)" yTickFormatter={compact} referenceZero cellFill={(d) => (d.delta ?? 0) < 0 ? 'var(--nova-danger)' : 'var(--nova-success)'} />
        </SectionCard>
        <SectionCard title={t('statistics.manuscriptDistribution')} empty={!w.projects.length ? t('statistics.noBooks') : undefined}>
          <StatisticsTable label={t('statistics.manuscriptDistribution')} rows={w.projects} rowKey={(i) => i.id} defaultSort="words" columns={[
            { id: 'name', label: t('statistics.book'), render: (i) => i.name },
            { id: 'words', label: t('statistics.manuscript'), render: (i) => number(i.words), sortValue: (i) => i.words },
            { id: 'chapters', label: t('statistics.chapters'), render: (i) => number(i.chapters), sortValue: (i) => i.chapters },
            { id: 'confirmed', label: t('statistics.chapterProgress'), sortValue: (i) => i.chapters ? i.confirmed / i.chapters : null, render: (i) => (
              <div className="flex min-w-28 flex-col gap-2"><span>{number(i.confirmed)} / {number(i.chapters)}</span><Progress value={i.chapters ? 100 * i.confirmed / i.chapters : 0} aria-label={t('statistics.chapterProgress')} /></div>
            ) },
          ]} />
        </SectionCard>
        <p className="text-xs text-muted-foreground">{t('statistics.writingCoverage')}</p>
      </div>
    )
  }

  const renderGame = (g: StatisticsReport['game'], projects: StatisticsReport['projects']) => {
    const turns = g.days.reduce((s, d) => s + d.turns, 0)
    const periodStories = g.stories.filter((s) => s.turns > 0 || s.new_branches > 0)
    const projectNames = new Map(projects.map((p) => [p.id, p.name]))
    return (
      <div className="flex flex-col gap-4">
        <MetricStrip items={[
          { label: t('statistics.gameTurns'), value: number(turns) },
          { label: t('statistics.activeDays'), value: number(g.days.filter((d) => d.turns > 0).length) },
          { label: t('statistics.activeStories'), value: number(g.stories.filter((s) => s.turns > 0).length) },
          { label: t('statistics.newBranches'), value: number(g.new_branches) },
        ]} />
        <SectionCard title={t('statistics.gameTrend')} empty={!turns ? t('statistics.noGameActivity') : undefined}>
          <TrendBarChart data={g.days} dataKey="turns" label={t('statistics.gameTurns')} color="var(--nova-success)" yWidth={40} allowDecimals={false} yTickFormatter={number} />
        </SectionCard>
        {periodStories.length > 0 && (
          <SectionCard title={t('statistics.storyActivity')}>
            <StatisticsTable label={t('statistics.storyActivity')} rows={periodStories} rowKey={(i) => `${i.project_id}/${i.id}`} defaultSort="turns" columns={[
              { id: 'name', label: t('statistics.story'), render: (i) => <><div>{i.name}</div><div className="text-xs text-muted-foreground">{projectNames.get(i.project_id)}</div></> },
              { id: 'turns', label: t('statistics.gameTurns'), render: (i) => number(i.turns), sortValue: (i) => i.turns },
              { id: 'active', label: t('statistics.activeDays'), render: (i) => number(i.active_days), sortValue: (i) => i.active_days },
              { id: 'branches', label: t('statistics.newBranches'), render: (i) => number(i.new_branches), sortValue: (i) => i.new_branches },
              { id: 'last', label: t('statistics.lastActive'), render: (i) => i.last_active_date ? new Intl.DateTimeFormat(lang, { month: 'short', day: 'numeric' }).format(new Date(`${i.last_active_date}T12:00:00`)) : '—', sortValue: (i) => i.last_active_date || null },
            ]} />
          </SectionCard>
        )}
        <p className="text-xs text-muted-foreground">{t('statistics.gameCoverage')}</p>
      </div>
    )
  }

  const renderModels = (u: StatisticsReport['usage']) => {
    const total = u.totals
    const calls = total.requests + total.external_turns
    const tokenTotal = reportedTokens(total)
    const labels = { tokens: t('statistics.tokens'), requests: t('statistics.requests'), latency: t('statistics.latency') }
    const series = u.days.map((item) => ({ ...item, value: metric === 'tokens' ? reportedTokens(item) : metric === 'requests' ? item.requests : meanLatency(item) }))
    const cacheWrite = total.cache_write ?? 0
    const tokenParts = [
      { name: t('statistics.uncached'), value: Math.max(0, total.prompt - total.cached - cacheWrite), color: 'var(--foreground)' },
      { name: t('statistics.cacheWrite'), value: cacheWrite, color: 'var(--nova-warning)' },
      { name: t('statistics.cached'), value: total.cached, color: 'var(--nova-success)' },
      { name: t('statistics.output'), value: total.output, color: 'var(--chart-2)' },
      { name: t('statistics.otherTokens'), value: Math.max(0, total.tokens - total.prompt - total.output), color: 'var(--chart-3)' },
    ].filter((p) => p.value > 0)
    const partsTotal = tokenParts.reduce((s, p) => s + p.value, 0)
    const trendEmpty = !(metric === 'tokens' ? tokenTotal !== null : total.requests > 0)
      ? t(calls ? (metric === 'tokens' ? 'statistics.noReportedTokens' : 'statistics.noNativeCalls') : 'statistics.noCalls')
      : undefined
    return (
      <div className="flex flex-col gap-4">
        <MetricStrip items={[
          { label: labels.tokens, value: tokenTotal === null ? '—' : compact(tokenTotal), detail: calls > 0 ? t('statistics.usageSamples', { reported: number(calls - total.unknown_usage), total: number(calls) }) : undefined },
          { label: labels.requests, value: number(total.requests), detail: total.external_turns ? t('statistics.externalTurns', { count: total.external_turns }) : undefined },
          { label: t('statistics.unsuccessful'), value: total.requests ? percent(total.failed_requests / total.requests) : '—', detail: total.requests ? `${number(total.failed_requests)} / ${number(total.requests)}` : undefined },
          { label: t('statistics.cacheHit'), value: total.prompt ? percent(total.cached / total.prompt) : '—' },
          { label: t('statistics.firstChunk'), value: seconds(firstChunk(total)), detail: total.ttft_requests ? t('statistics.samples', { count: total.ttft_requests }) : undefined },
          { label: t('statistics.latencyP95'), value: seconds(total.latency_p95_ms), detail: total.requests ? t('statistics.samples', { count: total.requests }) : undefined },
        ]} />
        <div className="grid min-w-0 gap-4 lg:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]">
          <SectionCard title={t('statistics.usageTrend')} empty={trendEmpty} action={
            <ToggleGroup type="single" size="sm" variant="outline" spacing={0} value={metric} onValueChange={(v) => { if (v) setMetric(v as Metric) }} aria-label={t('statistics.metric')}>
              {(['tokens', 'requests', 'latency'] as const).map((v) => <ToggleGroupItem key={v} value={v}>{labels[v]}</ToggleGroupItem>)}
            </ToggleGroup>
          }>
            <TrendBarChart data={series} dataKey="value" label={labels[metric]} color="var(--foreground)" allowDecimals={metric !== 'requests'}
              yTickFormatter={(v) => (metric === 'latency' ? seconds(Number(v)) : compact(v))}
              tooltipFormatter={(v) => <span className="font-mono tabular-nums">{metric === 'latency' ? seconds(Number(v)) : number(Number(v))}</span>} />
          </SectionCard>
          <SectionCard title={t('statistics.tokenDistribution')} empty={!tokenParts.length ? t(tokenTotal === null ? 'statistics.noReportedTokens' : 'statistics.zeroTokens') : undefined}>
            <div className="flex flex-col gap-4 py-2">
              <div className="flex h-3 overflow-hidden rounded-sm" aria-hidden="true">
                {tokenParts.map((p) => <div key={p.name} style={{ width: `${100 * p.value / partsTotal}%`, backgroundColor: p.color }} />)}
              </div>
              <dl className="flex flex-col gap-3">{tokenParts.map((p) => (
                <div key={p.name} className="flex items-center justify-between gap-3 text-xs">
                  <dt className="flex items-center gap-2"><span className="size-2 shrink-0 rounded-xs" style={{ backgroundColor: p.color }} />{p.name}</dt>
                  <dd className="text-right tabular-nums"><span title={number(p.value)}>{compact(p.value)}</span><span className="text-muted-foreground"> · {percent(p.value / partsTotal)}</span></dd>
                </div>
              ))}</dl>
            </div>
          </SectionCard>
        </div>
        <SectionCard title={t('statistics.configuredModels')} empty={!u.models.length ? t('statistics.noCalls') : undefined}>
          <StatisticsTable label={t('statistics.configuredModels')} rows={u.models} rowKey={(i) => `${i.runtime}:${i.name}`} defaultSort="tokens" columns={[
            { id: 'name', label: t('statistics.model'), render: (i) => <><div>{i.name || t('statistics.unknownModel')}</div><div className="text-xs text-muted-foreground">{t(`statistics.runtime.${i.runtime}`)}</div></> },
            { id: 'tokens', label: labels.tokens, sortValue: reportedTokens, render: (i) => <>
              <div title={reportedTokens(i) === null ? undefined : number(i.tokens)}>{reportedTokens(i) === null ? '—' : compact(i.tokens)}</div>
              {reportedTokens(i) !== null && <div className="text-xs text-muted-foreground">{t('statistics.inputOutput', { input: compact(i.prompt), output: compact(i.output) })}</div>}
              {i.unknown_usage > 0 && <div className="text-xs text-muted-foreground">{t('statistics.unknownUsage', { count: i.unknown_usage })}</div>}
            </> },
            { id: 'requests', label: labels.requests, sortValue: (i) => i.requests || null, render: (i) => (i.requests ? number(i.requests) : '—') },
            ...(total.external_turns ? [{ id: 'turns', label: t('statistics.externalTurnsLabel'), sortValue: (i: UsageTotals) => i.external_turns || null, render: (i: UsageTotals) => (i.external_turns ? number(i.external_turns) : '—') }] : []),
            { id: 'cache', label: t('statistics.cacheHit'), sortValue: (i) => (i.prompt ? i.cached / i.prompt : null), render: (i) => (i.prompt ? percent(i.cached / i.prompt) : '—') },
            { id: 'first', label: t('statistics.firstChunk'), sortValue: firstChunk, render: (i) => <><div>{seconds(firstChunk(i))}</div>{i.ttft_requests > 0 && <div className="text-xs text-muted-foreground">{t('statistics.samples', { count: i.ttft_requests })}</div>}</> },
            { id: 'latency', label: t('statistics.latencyPercentiles'), sortValue: (i) => i.latency_p95_ms, render: (i) => <><div>{seconds(i.latency_p50_ms)} / {seconds(i.latency_p95_ms)}</div>{i.requests > 0 && <div className="text-xs text-muted-foreground">{t('statistics.meanLatency', { value: seconds(meanLatency(i)) })}</div>}</> },
            { id: 'unsuccessful', label: t('statistics.unsuccessful'), sortValue: (i) => (i.requests ? i.failed_requests / i.requests : null), render: (i) => (i.requests ? <><div>{number(i.failed_requests)} / {number(i.requests)}</div><div className="text-xs text-muted-foreground">{percent(i.failed_requests / i.requests)}</div></> : '—') },
          ]} />
        </SectionCard>
        <div className="flex flex-col gap-1 text-xs text-muted-foreground">
          <p>{total.external_turns ? t('statistics.externalCoverage', { count: total.external_turns }) : t('statistics.newRecords')}</p>
          <p>{t('statistics.performanceCoverage')}</p>
        </div>
      </div>
    )
  }

  return (
    <ResourceWorkspace title={t('statistics.title')} className="h-full min-h-0" mainClassName="min-h-0 min-w-0">
      <div className="h-full overflow-auto" data-testid="statistics-page">
        <div className="mx-auto flex w-full max-w-7xl flex-col gap-4 p-4 sm:p-5">
          <header className="flex flex-wrap items-center justify-between gap-3">
            <h1 className="hidden text-xl font-semibold tracking-tight sm:block">{t('statistics.title')}</h1>
            <div className="flex flex-wrap items-center gap-2">
              <Select value={project} onValueChange={setProject}>
                <SelectTrigger aria-label={t('statistics.project')} className="w-40 max-w-full"><SelectValue /></SelectTrigger>
                <SelectContent><SelectGroup>
                  <SelectItem value="all">{t('statistics.allProjects')}</SelectItem>
                  {query.data?.projects.map((p) => <SelectItem key={p.id} value={p.id}>{p.name}</SelectItem>)}
                </SelectGroup></SelectContent>
              </Select>
              <ToggleGroup type="single" size="sm" variant="outline" spacing={0} value={days} onValueChange={(v) => { if (v) setDays(v) }} aria-label={t('statistics.period')}>
                {['1', '7', '30'].map((v) => <ToggleGroupItem key={v} value={v}>{t(`statistics.period.${v}`)}</ToggleGroupItem>)}
              </ToggleGroup>
              <Button variant="ghost" size="icon-sm" onClick={() => void query.refetch()} disabled={query.isFetching} aria-label={t('statistics.refresh')}><RefreshCw /></Button>
            </div>
          </header>
          {query.isPending ? <LoadingState label={t('statistics.loading')} variant="panel" /> : query.isError ? (
            <Empty>
              <EmptyHeader><EmptyMedia variant="icon"><BarChart3 /></EmptyMedia><EmptyTitle>{t('statistics.loadFailed')}</EmptyTitle></EmptyHeader>
              <Button variant="outline" onClick={() => void query.refetch()}>{t('common.retry')}</Button>
            </Empty>
          ) : query.data ? (
            <Tabs value={tab} onValueChange={setTab} aria-busy={query.isFetching} data-pending={query.isPlaceholderData || undefined} className="data-[pending]:opacity-50">
              <TabsList variant="line">
                <TabsTrigger value="writing">{t('statistics.writing')}</TabsTrigger>
                <TabsTrigger value="game">{t('statistics.game')}</TabsTrigger>
                <TabsTrigger value="models">{t('statistics.models')}</TabsTrigger>
              </TabsList>
              <TabsContent value="writing" className="pt-4">{renderWriting(query.data.writing)}</TabsContent>
              <TabsContent value="game" className="pt-4">{renderGame(query.data.game, query.data.projects)}</TabsContent>
              <TabsContent value="models" className="pt-4">{renderModels(query.data.usage)}</TabsContent>
            </Tabs>
          ) : <Empty><EmptyHeader><EmptyTitle>{t('statistics.empty')}</EmptyTitle><EmptyDescription>{t('statistics.newRecords')}</EmptyDescription></EmptyHeader></Empty>}
          {!!query.data?.issues && <p role="status" className="text-sm text-muted-foreground">{t('statistics.partial', { count: query.data.issues })}</p>}
        </div>
      </div>
    </ResourceWorkspace>
  )
}
