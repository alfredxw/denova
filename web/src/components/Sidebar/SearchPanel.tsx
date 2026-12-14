import { useEffect, useMemo, useRef, useState } from 'react'
import { ChevronDown, ChevronRight, FileText, Loader2, Regex, Replace, Search } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { GroupedVirtuoso } from 'react-virtuoso'
import { toast } from '@/lib/toast'
import { Input } from '@/components/ui/input'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { HighlightedText } from '@/components/common/HighlightedText'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { replaceWorkspace, searchWorkspace, type WorkspaceSearchResult } from '@/lib/api'
import { workspaceFileName } from '@/lib/workspace-path'

const SEARCH_LIMIT = 100
const FILE_RESULT_PREVIEW_LIMIT = 3

function resultDisplayName(path: string) {
  const name = workspaceFileName(path)
  const match = name.match(/^ch\d+-(第.+?章|Chapter\s+\d+)-(.+)\.md$/i)
  return match ? `${match[1]} · ${match[2]}` : name
}

/** Project-scoped text/path search with regex and recoverable replace-all. */
export function SearchPanel({ projectId, initialQueryIntent, onSelectResult, onBeforeReplace, onWorkspaceChanged }: {
  projectId: string; initialQueryIntent?: { query: string; nonce: number } | null
  onSelectResult: (result: WorkspaceSearchResult, query: string) => void | Promise<void>
  onBeforeReplace?: () => boolean | Promise<boolean>; onWorkspaceChanged?: (paths: string[]) => void | Promise<void>
}) {
  const { t } = useTranslation()
  const [query, setQuery] = useState('')
  const [results, setResults] = useState<WorkspaceSearchResult[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [useRegex, setUseRegex] = useState(false)
  const [replaceOpen, setReplaceOpen] = useState(false)
  const [replaceText, setReplaceText] = useState('')
  const [replaceConfirmOpen, setReplaceConfirmOpen] = useState(false)
  const [expandedPaths, setExpandedPaths] = useState<Set<string>>(() => new Set())
  const [selectedResultKey, setSelectedResultKey] = useState('')
  const [refreshSeq, setRefreshSeq] = useState(0)
  const requestSeq = useRef(0)
  const appliedQueryNonceRef = useRef<number | null>(null)
  const inputRef = useRef<HTMLInputElement>(null)

  useEffect(() => {
    if (!initialQueryIntent || appliedQueryNonceRef.current === initialQueryIntent.nonce) return
    appliedQueryNonceRef.current = initialQueryIntent.nonce
    setQuery(initialQueryIntent.query)
    window.requestAnimationFrame(() => inputRef.current?.focus())
  }, [initialQueryIntent])

  const trimmedQuery = query.trim()
  const { groups, groupCounts, items } = useMemo(() => {
    const grouped = new Map<string, WorkspaceSearchResult[]>()
    for (const r of results) { const list = grouped.get(r.path); if (list) list.push(r); else grouped.set(r.path, [r]) }
    const nextGroups = Array.from(grouped, ([path, groupResults]) => ({ path, results: groupResults }))
    const flatItems: WorkspaceSearchResult[] = []
    const counts = nextGroups.map((g) => { const v = expandedPaths.has(g.path) ? g.results : g.results.slice(0, FILE_RESULT_PREVIEW_LIMIT); flatItems.push(...v); return v.length })
    return { groups: nextGroups, groupCounts: counts, items: flatItems }
  }, [expandedPaths, results])
  const canReplace = Boolean(projectId && trimmedQuery && results.length > 0)

  useEffect(() => {
    const seq = ++requestSeq.current
    setError('')
    if (!projectId || !trimmedQuery) { setResults([]); setLoading(false); return }
    setLoading(true)
    const timer = window.setTimeout(() => {
      searchWorkspace(projectId, trimmedQuery, SEARCH_LIMIT, { regex: useRegex })
        .then((list) => { if (requestSeq.current === seq) setResults(list) })
        .catch((e) => { if (requestSeq.current === seq) { setResults([]); setError(e instanceof Error ? e.message : t('search.failed')) } })
        .finally(() => { if (requestSeq.current === seq) setLoading(false) })
    }, 260)
    return () => window.clearTimeout(timer)
  }, [projectId, refreshSeq, t, trimmedQuery, useRegex])

  const handleConfirmReplace = async () => {
    if (onBeforeReplace && !(await onBeforeReplace())) return false
    const data = await replaceWorkspace(projectId, { query: trimmedQuery, replacement: replaceText, regex: useRegex })
    const paths = data.files.map((f) => f.path)
    if (data.total_replacements > 0) toast.success(t('search.replaceDone', { count: data.total_replacements, files: data.files.length }))
    else toast.info(t('search.replaceNoMatches'))
    if (data.skipped.length > 0) toast.warning(t('search.replaceSkipped', { count: data.skipped.length }))
    if (paths.length > 0) await onWorkspaceChanged?.(paths)
    setRefreshSeq((v) => v + 1)
    return true
  }

  const emptyMessage = !projectId ? t('search.noWorkspace') : error || (!trimmedQuery ? t('search.empty') : loading && results.length === 0 ? t('common.searching') : groups.length === 0 ? t('search.noResults') : '')
  const toggles = [{ key: 'regex', label: t('search.toggleRegex'), active: useRegex, onClick: () => setUseRegex((v) => !v), Icon: Regex }, { key: 'replace', label: t('search.toggleReplace'), active: replaceOpen, onClick: () => setReplaceOpen((v) => !v), Icon: Replace }]

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="shrink-0 space-y-2 p-1">
        <div className="relative">
          <Search className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-[var(--nova-text-faint)]" />
          <Input ref={inputRef} autoFocus value={query} onChange={(e) => setQuery(e.target.value)} placeholder={t('search.placeholder')} className="h-8 border-[var(--nova-border)] bg-[var(--nova-surface)] pl-8 pr-8 text-xs text-[var(--nova-text)] placeholder:text-[var(--nova-text-faint)]" />
          {loading && <Loader2 className="absolute right-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 animate-spin text-[var(--nova-text-faint)]" />}
        </div>
        <div className="flex min-h-6 items-center justify-between gap-2 px-1">
          <div aria-live="polite" className="min-w-0 truncate text-[11px] text-[var(--nova-text-faint)]">{trimmedQuery && !loading && results.length > 0 ? t(results.length === SEARCH_LIMIT ? 'search.resultLimit' : 'search.resultCount', { count: results.length }) : null}</div>
          <div className="flex shrink-0 items-center gap-0.5">
            {toggles.map(({ key, label, active, onClick, Icon }) => (
              <TooltipIconButton key={key} label={label} size="icon-xs" tooltipSide="top" aria-pressed={active} onClick={onClick} className={active ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'}><Icon className="h-3.5 w-3.5" /></TooltipIconButton>
            ))}
          </div>
        </div>
        {replaceOpen && (
          <div className="flex items-center gap-1">
            <div className="relative min-w-0 flex-1">
              <Replace className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-[var(--nova-text-faint)]" />
              <Input value={replaceText} onChange={(e) => setReplaceText(e.target.value)} placeholder={t('search.replacePlaceholder')} onKeyDown={(e) => { if (e.key === 'Enter' && canReplace) { e.preventDefault(); setReplaceConfirmOpen(true) } }} className="h-8 border-[var(--nova-border)] bg-[var(--nova-surface)] pl-8 text-xs text-[var(--nova-text)] placeholder:text-[var(--nova-text-faint)]" />
            </div>
            <button type="button" onClick={() => setReplaceConfirmOpen(true)} disabled={!canReplace} className="shrink-0 rounded px-2 py-1 text-[11px] text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] disabled:opacity-40">{t('search.replaceAll')}</button>
          </div>
        )}
      </div>

      <div className="min-h-0 flex-1 px-1 pb-2">
        {emptyMessage ? (
          <div className="flex min-h-32 flex-col items-center justify-center gap-2 px-3 py-6 text-center text-xs text-[var(--nova-text-faint)]"><Search className="h-5 w-5 opacity-60" /><span>{emptyMessage}</span></div>
        ) : (
          <GroupedVirtuoso
            className="h-full" groupCounts={groupCounts}
            groupContent={(groupIndex) => {
              const group = groups[groupIndex], expandable = group.results.length > FILE_RESULT_PREVIEW_LIMIT, expanded = expandedPaths.has(group.path), displayName = resultDisplayName(group.path)
              const content = (
                <>
                  {expandable ? (expanded ? <ChevronDown className="h-3.5 w-3.5 shrink-0" /> : <ChevronRight className="h-3.5 w-3.5 shrink-0" />) : <FileText className="h-3.5 w-3.5 shrink-0" />}
                  <span className="min-w-0 flex-1"><span className="block truncate text-xs font-medium text-[var(--nova-text)]">{displayName}</span><span className="block truncate text-[10px] font-normal text-[var(--nova-text-faint)]" title={group.path}>{group.path}</span></span>
                  <span className="shrink-0 rounded-full bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] tabular-nums text-[var(--nova-text-faint)]">{group.results.length}</span>
                </>
              )
              return expandable
                ? <button type="button" aria-expanded={expanded} aria-label={t(expanded ? 'search.collapseFileResults' : 'search.expandFileResults', { name: displayName, count: group.results.length })} className="nova-nav-item flex w-full items-center gap-1.5 bg-[var(--nova-bg)] px-1 py-1.5 text-left" onClick={() => setExpandedPaths((cur) => { const next = new Set(cur); if (next.has(group.path)) next.delete(group.path); else next.add(group.path); return next })}>{content}</button>
                : <div className="flex min-w-0 items-center gap-1.5 bg-[var(--nova-bg)] px-1 py-1.5">{content}</div>
            }}
            itemContent={(index) => {
              const r = items[index], key = `${trimmedQuery}:${r.path}:${r.line}:${r.column}`, selected = selectedResultKey === key
              return (
                <div className="pb-1">
                  <button type="button" aria-current={selected ? 'true' : undefined} onClick={() => { setSelectedResultKey(key); void onSelectResult(r, trimmedQuery) }} className={`nova-nav-item block w-full border px-2 py-1.5 text-left ${selected ? 'is-active border-[var(--nova-border)]' : 'border-transparent bg-[var(--nova-surface)] hover:border-[var(--nova-border)]'}`}>
                    <div className="mb-0.5 text-[10px] tabular-nums text-[var(--nova-text-faint)]">{r.line > 0 ? t('search.line', { line: r.line }) : t('search.pathMatch')}</div>
                    <p className="line-clamp-2 whitespace-pre-wrap break-words text-xs leading-5 text-[var(--nova-text-muted)]"><HighlightedText text={r.preview || r.path} query={useRegex ? r.match_text : trimmedQuery} /></p>
                  </button>
                </div>
              )
            }}
          />
        )}
      </div>

      <ConfirmDialog open={replaceConfirmOpen} onOpenChange={setReplaceConfirmOpen} title={t('search.replaceConfirmTitle')} description={t('search.replaceConfirmDescription', { query: trimmedQuery, replacement: replaceText })} confirmLabel={t('search.replaceAll')} onConfirm={handleConfirmReplace} />
    </div>
  )
}
