import { useCallback, useEffect, useMemo, useState } from 'react'
import { Activity, AlertTriangle, ArrowUpLeft, Bot, ChevronRight, Copy, Download, FileText, Link, ListTree, MessageCircle, RefreshCw, Route, Wrench } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { FeaturePageShell } from '@/components/layout/feature-page-shell'
import { closeMobilePanes } from '@/components/layout/mobile-pane-events'
import { ResourceWorkspace } from '@/components/layout/resource-workspace'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { formatDateTime } from '@/i18n'
import { downloadAgentRunTrace, exportAgentRunTrace, getAgentRunTrace, getGlobalAgentRunTraces, type AgentRunTrace, type GlobalAgentRunTraceIssue, type GlobalAgentRunTraceSummary } from '@/lib/api'
import { toast } from '@/lib/toast'
import { cn } from '@/lib/utils'
import { useTrajectoryNavigation, type TrajectoryNavigationTarget } from './trajectory-navigation'
import { formatTrajectoryDuration, TrajectoryTraceWorkspace } from './TrajectoryTraceWorkspace'

const errMsg = (cause: unknown) => (cause instanceof Error ? cause.message : String(cause || 'Unknown error'))
const sessionGroupKey = (run: GlobalAgentRunTraceSummary) => `${run.project_id}\u0000${run.session_id?.trim() || 'no-session'}`

export function TrajectoryPage() {
  const { t } = useTranslation()
  const { intent } = useTrajectoryNavigation()
  const [runsOpen, setRunsOpen] = useState(true)
  const [catalog, setCatalog] = useState<{ runs: GlobalAgentRunTraceSummary[]; issues: GlobalAgentRunTraceIssue[] }>({ runs: [], issues: [] })
  const [selectedRunURI, setSelectedRunURI] = useState('')
  const [agentFilter, setAgentFilter] = useState('all')
  const [trace, setTrace] = useState<AgentRunTrace | null>(null)
  const [loadingRuns, setLoadingRuns] = useState(false)
  const [loadingTrace, setLoadingTrace] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const agentOptions = useMemo(() => [...new Set(catalog.runs.map((r) => r.agent_kind?.trim()).filter(Boolean) as string[])].sort((a, b) => a.localeCompare(b)), [catalog.runs])
  const visibleRuns = useMemo(() => (agentFilter === 'all' ? catalog.runs : catalog.runs.filter((r) => r.agent_kind === agentFilter)), [agentFilter, catalog.runs])
  const selectedRun = useMemo(() => catalog.runs.find((r) => r.trajectory_uri === selectedRunURI) ?? null, [catalog.runs, selectedRunURI])

  const loadRuns = useCallback(async (preferred?: { runURI?: string; target?: TrajectoryNavigationTarget }) => {
    setLoadingRuns(true); setError(null)
    try {
      const res = await getGlobalAgentRunTraces(100, preferred?.target)
      setCatalog({ runs: res.runs, issues: res.issues ?? [] })
      const target = preferred?.target
      const targetRun = target ? res.runs.find((r) => r.project_id === target.projectId && r.id === target.runId) : undefined
      if (target && !targetRun) { setSelectedRunURI(''); setTrace(null); toast.warning(t('trajectory.navigation.notFound')); return }
      const nextURI = targetRun?.trajectory_uri ?? (preferred?.runURI && res.runs.some((r) => r.trajectory_uri === preferred.runURI) ? preferred.runURI : res.runs[0]?.trajectory_uri ?? '')
      setSelectedRunURI(nextURI)
      if (!nextURI) setTrace(null)
    } catch (cause) {
      console.error('[TrajectoryPage.tsx] failed to load the global Agent Run catalog', { cause })
      setError(errMsg(cause)); setCatalog({ runs: [], issues: [] }); setSelectedRunURI(''); setTrace(null)
    } finally { setLoadingRuns(false) }
  }, [t])

  useEffect(() => { void loadRuns({ target: intent ?? undefined }) }, [loadRuns, intent])
  useEffect(() => { if (agentFilter !== 'all' && !agentOptions.includes(agentFilter)) setAgentFilter('all') }, [agentFilter, agentOptions])
  useEffect(() => {
    if (!visibleRuns.length) setSelectedRunURI('')
    else if (!visibleRuns.some((r) => r.trajectory_uri === selectedRunURI)) setSelectedRunURI(visibleRuns[0].trajectory_uri)
  }, [selectedRunURI, visibleRuns])

  useEffect(() => {
    if (!selectedRun) { setTrace(null); return }
    let cancelled = false
    setTrace((cur) => (cur?.summary.id === selectedRun.id ? cur : null))
    setLoadingTrace(true); setError(null)
    void getAgentRunTrace(selectedRun.project_id, selectedRun.id)
      .then((next) => { if (!cancelled) setTrace(next) })
      .catch((cause) => {
        if (cancelled) return
        console.error('[TrajectoryPage.tsx] failed to load global Agent Run detail', { projectID: selectedRun.project_id, runID: selectedRun.id, cause })
        setError(errMsg(cause)); setTrace(null)
      })
      .finally(() => { if (!cancelled) setLoadingTrace(false) })
    return () => { cancelled = true }
  }, [selectedRun])

  const exportTrace = async () => {
    if (!selectedRun) return
    try {
      const file = await exportAgentRunTrace(selectedRun.project_id, selectedRun.id)
      downloadAgentRunTrace(file)
      toast.success(t('trajectory.export.success', { filename: file.filename }))
    } catch (cause) {
      console.error('[TrajectoryPage.tsx] failed to export Agent Run trace', { projectID: selectedRun.project_id, runID: selectedRun.id, cause })
      toast.error(t('trajectory.export.failed'), { description: errMsg(cause) })
    }
  }

  return (
    <ResourceWorkspace
      title={t('trajectory.title')} className="h-full min-h-0" mainClassName="min-h-0 min-w-0" collapseAt={850} mobilePaneScope="surface"
      left={{
        id: 'trajectory-runs', title: t('trajectory.runs.title'), side: 'left', icon: <ListTree className="size-4" />, desktopVisible: runsOpen,
        desktopClassName: 'min-h-0 border-r border-[var(--nova-border)] bg-[var(--nova-surface-2)]', mobileClassName: 'w-[min(88vw,360px)] bg-[var(--nova-surface-2)]',
        content: <TrajectoryRunList runs={visibleRuns} selectedRunURI={selectedRunURI} onSelect={(uri) => { setSelectedRunURI(uri); closeMobilePanes() }} />,
      }}
      leftResize={{ layoutKey: 'nova-trajectory-runs-layout', label: t('layout.resize.left'), defaultSize: '250px', minSize: '210px', maxSize: '40%', mainMinSize: '300px' }}
    >
      {({ isMobile, openPaneId, togglePane }) => {
        const runsVisible = isMobile ? openPaneId === 'trajectory-runs' : runsOpen
        return (
          <FeaturePageShell
            mobileHeader="toolbar" icon={Route} title={t('trajectory.title')} subtitle={t('trajectory.globalSubtitle')} error={error}
            className="[&_button]:focus-visible:border-transparent [&_button]:focus-visible:bg-[var(--nova-hover)] [&_button]:focus-visible:outline-none [&_button]:focus-visible:ring-0"
            actions={(
              <>
                <Badge variant="outline" className="hidden h-5 px-1.5 text-[9px] uppercase tracking-[0.12em] xl:inline-flex">{t('trajectory.developerBadge')}</Badge>
                <Select value={agentFilter} onValueChange={setAgentFilter}>
                  <SelectTrigger size="sm" className="hidden h-7 w-40 text-[10px] sm:flex" aria-label={t('trajectory.agentFilter')}><SelectValue /></SelectTrigger>
                  <SelectContent><SelectItem value="all">{t('trajectory.allAgents')}</SelectItem>{agentOptions.map((id) => <SelectItem key={id} value={id}>{id}</SelectItem>)}</SelectContent>
                </Select>
                <Button type="button" size="xs" variant={runsVisible ? 'secondary' : 'outline'} className="hidden px-1.5 lg:inline-flex xl:px-2.5" aria-label={t('trajectory.runs.title')} aria-pressed={runsVisible}
                  onClick={() => (isMobile ? togglePane('trajectory-runs') : setRunsOpen((v) => !v))}><ListTree /><span className="hidden xl:inline">{t('trajectory.runs.title')}</span></Button>
                <Button type="button" size="icon-xs" variant="ghost" disabled={loadingRuns || loadingTrace} onClick={() => void loadRuns({ runURI: selectedRunURI })} aria-label={t('trajectory.refresh')}><RefreshCw className={cn((loadingRuns || loadingTrace) && 'animate-spin')} /></Button>
                <Button type="button" size="xs" variant="ghost" className="px-1.5 xl:px-2.5" disabled={!selectedRun} onClick={() => void exportTrace()} aria-label={t('trajectory.export.action')}><Download /><span className="hidden xl:inline">{t('trajectory.export.action')}</span></Button>
              </>
            )}
          >
            {loadingRuns && !visibleRuns.length ? <EmptyPage icon={Activity} title={t('common.loading')} description={t('trajectory.loadingGlobalDescription')} />
              : !visibleRuns.length ? <EmptyPage icon={Route} title={t('trajectory.empty')} description={t('trajectory.emptyGlobalDescription')} />
              : (
                <div className="flex h-full min-h-0 flex-col bg-[var(--nova-bg)]">
                  {catalog.issues.length > 0 && (
                    <div className="flex shrink-0 items-center gap-2 border-b border-[var(--nova-border)] bg-[var(--nova-warning-bg)] px-3 py-1.5 text-[10px] text-[var(--nova-warning)]"><AlertTriangle className="size-3.5" />{t('trajectory.partialProjects', { count: catalog.issues.length })}</div>
                  )}
                  <section className="relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-[var(--nova-surface)]">
                    {trace ? (
                      <>
                        <TrajectoryRunHeader key={`header:${trace.summary.id}`} trace={trace} trajectoryURI={selectedRunURI} onOpenRun={(runId) => {
                          if (!selectedRun) return
                          setAgentFilter('all')
                          void loadRuns({ target: { projectId: selectedRun.project_id, runId } })
                        }} />
                        <div className="min-h-0 flex-1"><TrajectoryTraceWorkspace key={trace.summary.id} trace={trace} /></div>
                      </>
                    ) : <EmptyPage icon={Activity} title={loadingTrace ? t('common.loading') : t('trajectory.selectRun')} description={t('trajectory.selectRunDescription')} />}
                  </section>
                </div>
              )}
          </FeaturePageShell>
        )
      }}
    </ResourceWorkspace>
  )
}

const EmptyPage = ({ icon: Icon, title, description }: { icon: typeof Route; title: string; description: string }) => (
  <div className="grid min-h-0 flex-1 place-items-center px-6 text-center">
    <div><Icon className="mx-auto size-6 text-[var(--nova-text-faint)]" /><div className="mt-2 text-xs font-medium text-[var(--nova-text)]">{title}</div><p className="mt-1 max-w-md text-[11px] leading-5 text-[var(--nova-text-faint)]">{description}</p></div>
  </div>
)

export function TrajectoryRunHeader({ trace, trajectoryURI, onOpenRun }: { trace: AgentRunTrace; trajectoryURI: string; onOpenRun: (runID: string) => void }) {
  const { t } = useTranslation()
  const { summary, children = [] } = trace
  const copy = async (value: string) => {
    try { await navigator.clipboard.writeText(value); toast.success(t('common.copied')) }
    catch (error) { console.warn('[TrajectoryPage.tsx] failed to copy Run reference', { runID: summary.id, error }); toast.error(t('trajectory.copy.failed')) }
  }
  return (
    <div className="shrink-0 border-b border-border bg-background">
      <div className="flex min-w-0 flex-wrap items-center gap-1 px-2 py-1">
        {summary.parent_run_id && <Button size="xs" variant="ghost" onClick={() => onOpenRun(summary.parent_run_id!)}><ArrowUpLeft data-icon="inline-start" />{t('trajectory.parentRun')}</Button>}
        <span className="min-w-0 flex-1 truncate font-mono text-xs text-muted-foreground select-text" title={summary.id}>{summary.id}</span>
        <Button size="xs" variant="ghost" onClick={() => void copy(summary.id)} aria-label={t('trajectory.copy.runId')} title={t('trajectory.copy.runId')}><Copy data-icon="inline-start" /><span className="hidden sm:inline">{t('trajectory.copy.runId')}</span></Button>
        <Button size="xs" variant="ghost" onClick={() => void copy(trajectoryURI)} aria-label={t('trajectory.copy.reference')} title={t('trajectory.copy.reference')}><Link data-icon="inline-start" /><span className="hidden sm:inline">{t('trajectory.copy.reference')}</span></Button>
      </div>
      {children.length > 0 && (
        <Collapsible>
          <CollapsibleTrigger asChild>
            <Button size="xs" variant="ghost" className="w-full justify-start px-2">
              <ChevronRight data-icon="inline-start" className="transition-transform group-aria-expanded/button:rotate-90" />{t('trajectory.children.title', { count: children.length })}
            </Button>
          </CollapsibleTrigger>
          <CollapsibleContent className="max-h-48 overflow-auto px-2 pb-2">
            <div className="flex flex-col gap-1">{children.map((child) => (
              <div key={child.id} className="flex min-w-0 items-center gap-1">
                <Button size="xs" variant="ghost" className="h-auto min-w-0 flex-1 justify-start py-1.5" disabled={child.status === 'unavailable'} onClick={() => onOpenRun(child.id)} aria-label={t('trajectory.children.open', { name: child.agent_name || child.id })}>
                  <Bot data-icon="inline-start" />
                  <span className="flex min-w-0 flex-1 flex-col items-start gap-1 text-left">
                    <span className="max-w-full truncate">{child.agent_name || t('trajectory.runs.agent')}</span>
                    <span className="max-w-full truncate font-mono text-muted-foreground">{child.id}</span>
                    {child.status === 'unavailable' && <span className="whitespace-normal text-muted-foreground">{t('trajectory.children.unavailable')}</span>}
                  </span>
                  <span className="flex shrink-0 flex-col items-end gap-1">
                    <Badge variant="outline">{t(`trajectory.runStatus.${child.status || 'running'}`)}</Badge>
                    {child.status !== 'unavailable' && (
                      <span className="flex items-center gap-1 text-muted-foreground">
                        {formatTrajectoryDuration(child.duration_ms)}
                        <span className="hidden items-center gap-1 sm:flex" aria-label={t('trajectory.runs.calls', { models: child.llm_calls ?? 0, tools: child.tool_calls ?? 0 })}><Bot />{child.llm_calls ?? 0}<Wrench />{child.tool_calls ?? 0}</span>
                      </span>
                    )}
                  </span>
                </Button>
                <Button size="icon-xs" variant="ghost" onClick={() => void copy(child.id)} aria-label={t('trajectory.children.copy', { name: child.agent_name || child.id })}><Copy /></Button>
              </div>
            ))}</div>
          </CollapsibleContent>
        </Collapsible>
      )}
    </div>
  )
}

export function TrajectoryRunList({ runs, selectedRunURI, onSelect }: { runs: GlobalAgentRunTraceSummary[]; selectedRunURI: string; onSelect: (uri: string) => void }) {
  const { t } = useTranslation()
  const [organization, setOrganization] = useState<'session' | 'run'>('session')
  const [expandedSessions, setExpandedSessions] = useState<Set<string>>(new Set())

  const projectGroups = useMemo(() => {
    const projects = new Map<string, { key: string; name: string; runCount: number; sessions: Map<string, { key: string; sessionID: string; sessionTitle: string; runs: GlobalAgentRunTraceSummary[] }> }>()
    for (const run of [...runs].sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at))) {
      let proj = projects.get(run.project_id)
      if (!proj) { proj = { key: run.project_id, name: run.project_name, runCount: 0, sessions: new Map() }; projects.set(run.project_id, proj) }
      proj.runCount += 1
      const key = sessionGroupKey(run)
      let sess = proj.sessions.get(key)
      if (!sess) { sess = { key, sessionID: run.session_id?.trim() ?? '', sessionTitle: run.session_title?.trim() ?? '', runs: [] }; proj.sessions.set(key, sess) }
      else if (!sess.sessionTitle && run.session_title?.trim()) sess.sessionTitle = run.session_title.trim()
      sess.runs.push(run)
    }
    return [...projects.values()].map((p) => ({ ...p, sessions: [...p.sessions.values()] }))
  }, [runs])

  const selectedRun = useMemo(() => runs.find((r) => r.trajectory_uri === selectedRunURI), [runs, selectedRunURI])
  const selectedSessionKey = selectedRun ? sessionGroupKey(selectedRun) : ''
  useEffect(() => { if (selectedSessionKey) setExpandedSessions((c) => (c.has(selectedSessionKey) ? c : new Set(c).add(selectedSessionKey))) }, [selectedSessionKey])

  return (
    <aside className="h-full min-h-0 overflow-auto bg-[var(--nova-surface-2)]" aria-label={t('trajectory.runs.title')}>
      <div className="sticky top-0 z-10 flex h-9 items-center border-b border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 text-[10px] font-semibold uppercase tracking-[0.12em] text-[var(--nova-text-muted)]">
        {t('trajectory.runs.title')}<span className="ml-1 font-mono text-[var(--nova-text-faint)]">{runs.length}</span>
        <div className="ml-auto flex items-center gap-0.5 rounded-md border border-[var(--nova-border)] p-0.5" role="group" aria-label={t('trajectory.runs.organization')}>
          {(['run', 'session'] as const).map((mode) => (
            <Button key={mode} type="button" size="xs" variant={organization === mode ? 'secondary' : 'ghost'} className="h-5 px-1.5 text-[9px] font-medium normal-case tracking-normal" aria-pressed={organization === mode} onClick={() => setOrganization(mode)}>
              {t(mode === 'run' ? 'trajectory.runs.byRun' : 'trajectory.runs.bySession')}
            </Button>
          ))}
        </div>
      </div>
      <div className="overflow-x-hidden px-2 pb-2">
        {organization === 'run' ? runs.map((run) => <RunListItem key={run.trajectory_uri} run={run} selected={selectedRunURI === run.trajectory_uri} onSelect={onSelect} />)
          : projectGroups.map((project, idx) => (
            <section key={project.key} className={cn('pb-1 pt-2', idx > 0 && 'border-t border-[var(--nova-border-soft)]')} aria-label={project.name}>
              <div className="flex min-w-0 items-center gap-2 px-2 pb-1">
                <span className="min-w-0 flex-1 truncate text-[11px] font-semibold text-[var(--nova-text)]" title={project.name}>{project.name}</span>
                <span className="shrink-0 font-mono text-[9px] text-[var(--nova-text-faint)]">{t('trajectory.runs.sessionCount', { count: project.runCount })}</span>
              </div>
              <div className="space-y-0.5">{project.sessions.map((session) => {
                const expanded = expandedSessions.has(session.key)
                const containsSelected = session.runs.some((r) => r.trajectory_uri === selectedRunURI)
                const label = session.sessionID || t('trajectory.runs.noSession'), title = session.sessionTitle || label
                const fullTitle = session.sessionTitle && session.sessionID ? `${title} · ${label}` : title
                return (
                  <div key={session.key} className="w-full">
                    <button type="button" aria-expanded={expanded} aria-label={t('trajectory.runs.sessionToggle', { project: project.name, session: fullTitle, count: session.runs.length })}
                      onClick={() => setExpandedSessions((c) => { const n = new Set(c); if (n.has(session.key)) n.delete(session.key); else n.add(session.key); return n })}
                      className={cn('flex w-full min-w-0 items-center gap-1.5 rounded-[var(--nova-radius)] px-2 py-1 text-left transition-colors hover:bg-[var(--nova-surface)] focus-visible:bg-[var(--nova-hover)] focus-visible:outline-none', containsSelected && !expanded && 'bg-[var(--nova-active)]')}>
                      <ChevronRight className={cn('size-3 shrink-0 text-[var(--nova-text-faint)] transition-transform', expanded && 'rotate-90')} />
                      <MessageCircle className="size-3 shrink-0 text-[var(--nova-text-faint)]" />
                      <span className="min-w-0 flex-1 truncate text-[10px] font-medium text-[var(--nova-text-muted)]" title={fullTitle}>{title}</span>
                      <span className="shrink-0 font-mono text-[9px] text-[var(--nova-text-faint)]">{t('trajectory.runs.sessionCount', { count: session.runs.length })}</span>
                    </button>
                    {expanded && <div className="ml-3 mt-0.5 space-y-0.5 border-l border-[var(--nova-border)] pl-1.5">{session.runs.map((run) => <RunListItem key={run.trajectory_uri} run={run} selected={selectedRunURI === run.trajectory_uri} onSelect={onSelect} grouped />)}</div>}
                  </div>
                )
              })}</div>
            </section>
          ))}
      </div>
    </aside>
  )
}

function RunListItem({ run, selected, grouped = false, onSelect }: { run: GlobalAgentRunTraceSummary; selected: boolean; grouped?: boolean; onSelect: (uri: string) => void }) {
  const { t } = useTranslation()
  const status = run.status.toLowerCase()
  const dotTone = status === 'success' || status === 'completed' ? 'bg-[var(--nova-success)]' : status === 'running' ? 'bg-[var(--nova-warning)] animate-pulse' : 'bg-[var(--nova-danger)]'
  return (
    <button type="button" onClick={() => onSelect(run.trajectory_uri)} aria-current={selected ? 'true' : undefined}
      aria-label={`${grouped ? run.agent_kind || t('trajectory.runs.agent') : run.project_name} · ${run.status} · ${formatDateTime(run.created_at)} · ${run.id}`}
      className={cn('w-full rounded-[var(--nova-radius)] border border-transparent px-2 py-1.5 text-left transition-colors focus-visible:bg-[var(--nova-hover)] focus-visible:outline-none', selected ? 'bg-[var(--nova-active)]' : 'hover:bg-[var(--nova-surface)]')}>
      <span className="flex min-w-0 items-center gap-1.5">
        <span className="min-w-0 flex-1 truncate text-[11px] font-medium text-[var(--nova-text)]">{grouped ? run.agent_name || run.agent_kind || t('trajectory.runs.agent') : run.project_name}</span>
        <span className={cn('size-1.5 shrink-0 rounded-full', dotTone)} /><span className="shrink-0 font-mono text-[9px] uppercase text-[var(--nova-text-faint)]">{run.status}</span>
      </span>
      <span className="mt-0.5 flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-[9px] text-[var(--nova-text-faint)]">
        {!grouped && <span className="min-w-0 truncate text-[var(--nova-text-muted)]">{run.agent_kind || t('trajectory.runs.agent')}</span>}
        <span className="shrink-0 whitespace-nowrap font-mono">{formatDateTime(run.created_at) || '—'}</span>
        <span className="shrink-0 whitespace-nowrap">{formatTrajectoryDuration(run.duration_ms)}</span>
        <span className="flex shrink-0 items-center gap-1 whitespace-nowrap" title={t('trajectory.runs.calls', { models: run.llm_calls ?? 0, tools: run.tool_calls ?? 0 })} aria-label={t('trajectory.runs.calls', { models: run.llm_calls ?? 0, tools: run.tool_calls ?? 0 })}>
          <Bot className="size-2.5" aria-hidden="true" /><span aria-hidden="true">{run.llm_calls ?? 0}</span><Wrench className="ml-0.5 size-2.5" aria-hidden="true" /><span aria-hidden="true">{run.tool_calls ?? 0}</span>
        </span>
        <span className={cn('shrink-0', run.content_captured && 'text-[var(--nova-success)]')} role="img" aria-label={t(run.content_captured ? 'trajectory.runs.content' : 'trajectory.runs.metadata')} title={t(run.content_captured ? 'trajectory.runs.content' : 'trajectory.runs.metadata')}><FileText className="size-2.5" aria-hidden="true" /></span>
      </span>
    </button>
  )
}
