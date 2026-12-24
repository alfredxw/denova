import { Fragment, type ReactNode } from 'react'
import { cn } from '@/lib/utils'
import { useToolNavigation } from '../tool-navigation'
import {
  booleanMeta, DetailBlock, DetailPre, DetailStack, ExternalLink, fieldMeta, formatMaybeJSON, inlinePreview,
  MetaLine, numberValue, numericMeta, parseRecord, recordArray, recordValue, splitCanonicalResult, stringArray,
  stringValue, type ToolDetailAdapter, type ToolDetailRenderProps,
} from './shared'

const LINK_CANDIDATE = /(["'][^"'\n]+["']|(?:[A-Za-z]:[\\/]|\/|\.\.?[\\/])?[A-Za-z0-9_@~.+-]+(?:[\\/][^\s"'`|<>]+)+(?::\d+(?::\d+)?)?|(?:\.\.?[\\/])?[A-Za-z0-9_@~-]+\.[A-Za-z0-9_-]+(?::\d+(?::\d+)?)?)/g
const KNOWN_EXTENSIONLESS_FILES = new Set(['Dockerfile', 'Makefile', 'LICENSE', 'README'])
const EDIT_ISSUE_KEYS: Record<string, string> = {
  not_found: 'notFound', not_unique: 'notUnique', empty_old_string: 'emptyOldString', no_change: 'noChange',
  fragment_too_large: 'fragmentTooLarge', scan_limit: 'scanLimit', replacement_limit: 'replacementLimit', total_replacement_limit: 'totalReplacementLimit',
}

export const workspaceToolDetailAdapters: Record<string, ToolDetailAdapter> = {
  read: {
    layout: 'output',
    renderInput: ({ input, rawInput }) => (
      <DetailStack className="space-y-1.5">
        <DetailPre className="text-[var(--nova-text)]"><WorkspacePathText>{stringValue(input.path) || rawInput}</WorkspacePathText></DetailPre>
        <MetaLine items={[numericMeta('offset', input.offset), numericMeta('byte_offset', input.byte_offset), numericMeta('limit', input.limit), numericMeta('depth', input.depth), booleanMeta('hidden', input.hidden)]} />
      </DetailStack>
    ),
    renderOutput: ({ result, t }) => {
      const parts = splitCanonicalResult(result)
      if (parts.metadata?.schema !== 'resource.read.v1') return <DetailPre>{formatMaybeJSON(result)}</DetailPre>
      const content = parts.payload.replace(/\n+$/, '') || stringValue(recordValue(parts.metadata.recovery).suggestion) || t('chat.tool.noReturn')
      const lines = parseReadLines(content)
      if (!lines) return <DetailPre>{content}</DetailPre>
      return (
        <div data-nova-read-output className="grid min-w-0 grid-cols-[max-content_minmax(0,1fr)] gap-x-2 text-[var(--nova-text)]">
          {lines.map((line, i) => (
            <div key={`${line.number}-${i}`} className="contents">
              <span aria-hidden data-nova-read-line-number className="select-none text-right text-[var(--nova-text-faint)]">{line.number}</span>
              <DetailPre data-nova-read-line-content>{line.content}</DetailPre>
            </div>
          ))}
        </div>
      )
    },
  },
  glob: {
    layout: 'output',
    renderInput: ({ input }) => {
      const paths = stringArray(input.paths)
      return (
        <DetailStack className="space-y-1.5">
          <DetailPre className="text-[var(--nova-text)]">{paths.length ? paths.join('\n') : '.'}</DetailPre>
          <MetaLine items={[booleanMeta('hidden', input.hidden), booleanMeta('gitignore', input.gitignore), numericMeta('limit', input.limit), fieldMeta('cursor', input.cursor)]} />
        </DetailStack>
      )
    },
    renderOutput: (props) => renderCanonicalSearchOutput(props, (content) => (
      <div className="min-w-0 space-y-0.5">
        {content.split('\n').map((line, i, arr) => <DetailPre key={`${line}-${i}`}><WorkspacePathText>{line}</WorkspacePathText>{i < arr.length - 1 ? '\n' : ''}</DetailPre>)}
      </div>
    )),
  },
  grep: {
    layout: 'output',
    renderInput: ({ input, rawInput }) => {
      const pattern = stringValue(input.pattern)
      const paths = [stringValue(input.path), ...stringArray(input.paths)].filter(Boolean)
      const primary = pattern ? (paths.length ? `${pattern}\n${paths.join('\n')}` : pattern) : (stringValue(input.command) || rawInput)
      return (
        <DetailStack className="space-y-1.5">
          <DetailPre className="text-[var(--nova-text)]"><LinkifyWorkspacePaths text={primary} /></DetailPre>
          <MetaLine items={[fieldMeta('glob', input.glob), fieldMeta('type', input.type), fieldMeta('output_mode', input.output_mode), numericMeta('context', input.context), booleanMeta('ignore_case', input.ignore_case), booleanMeta('fixed_strings', input.fixed_strings), fieldMeta('cursor', input.cursor)]} />
        </DetailStack>
      )
    },
    renderOutput: (props) => renderCanonicalSearchOutput(props, (content) => (
      <div className="min-w-0 space-y-0.5">
        {content.split('\n').map((line, i, arr) => {
          const nl = i < arr.length - 1 ? '\n' : ''
          const m = line.match(/^(.*?)(:\d+(?::\d+)?)(:.*)?$/)
          return m
            ? <DetailPre key={`${line}-${i}`}><WorkspacePathText>{m[1]}</WorkspacePathText>{m[2]}{m[3] || ''}{nl}</DetailPre>
            : <DetailPre key={`${line}-${i}`}><LinkifyWorkspacePaths text={line} />{nl}</DetailPre>
        })}
      </div>
    )),
  },
  bash: { layout: 'output', renderInput: renderShellInput, renderOutput: renderShellOutput },
  pwsh: { layout: 'output', renderInput: renderShellInput, renderOutput: renderShellOutput },
  write: {
    layout: 'input',
    renderInput: ({ input, t }) => {
      const content = stringValue(input.content)
      return (
        <DetailStack>
          <DetailPre className="border-b border-[var(--nova-border)] pb-2 text-[var(--nova-text)]"><WorkspacePathText>{stringValue(input.path)}</WorkspacePathText></DetailPre>
          <DetailPre className={content ? undefined : 'text-[var(--nova-text-faint)]'}>{content || t('chat.tool.emptyContent')}</DetailPre>
        </DetailStack>
      )
    },
    renderOutput: renderMutationOutput,
  },
  edit: { layout: 'input', renderInput: renderEditInput, renderOutput: renderMutationOutput, summarize: summarizeEditFailure },
  web_search: {
    layout: 'output',
    renderInput: ({ input }) => (
      <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
        <span className="min-w-0 break-words text-[var(--nova-text)]">{stringValue(input.query)}</span>
        <MetaLine items={[fieldMeta('time_range', input.time_range), numericMeta('max_results', input.max_results)]} />
      </div>
    ),
    renderOutput: ({ result, t }) => {
      const res = parseRecord(result)
      if (res?.schema !== 'web_search.v1') return <DetailPre>{formatMaybeJSON(result)}</DetailPre>
      const results = recordArray(res.results)
      if (!results.length) return <DetailPre>{stringValue(res.message) || t('chat.tool.noReturn')}</DetailPre>
      return (
        <DetailStack>
          {results.map((item, i) => {
            const url = stringValue(item.url)
            let host = ''
            try { host = new URL(url).hostname.replace(/^www\./, '') } catch { /* ignore invalid URL */ }
            return (
              <DetailBlock key={`${url}-${i}`}>
                <div className="font-sans text-xs font-medium leading-4"><ExternalLink href={url}>{stringValue(item.title) || url}</ExternalLink></div>
                <MetaLine items={[stringValue(item.provider) || host, stringValue(item.published_at)]} />
                {stringValue(item.summary) && <div className="font-sans text-[11px] leading-4 text-[var(--nova-text-muted)]">{stringValue(item.summary)}</div>}
              </DetailBlock>
            )
          })}
        </DetailStack>
      )
    },
  },
  web_fetch: {
    layout: 'output',
    renderInput: ({ input }) => {
      const url = stringValue(input.url)
      return (
        <DetailStack className="space-y-1.5">
          <DetailPre className="text-[var(--nova-text)]"><ExternalLink href={url}>{url}</ExternalLink></DetailPre>
          <MetaLine items={[numericMeta('start_index', input.start_index), numericMeta('max_chars', input.max_chars)]} />
        </DetailStack>
      )
    },
    renderOutput: ({ result, t }) => {
      const res = parseRecord(result)
      if (res?.schema !== 'web_fetch.v1') return <DetailPre>{formatMaybeJSON(result)}</DetailPre>
      const finalURL = stringValue(res.final_url) || stringValue(res.url)
      const content = stringValue(res.content) || stringValue(res.excerpt)
      return (
        <DetailStack>
          {(stringValue(res.title) || finalURL) && (
            <DetailBlock>
              <div className="font-sans text-xs font-medium leading-4"><ExternalLink href={finalURL}>{stringValue(res.title) || finalURL}</ExternalLink></div>
              <MetaLine items={[stringValue(res.byline), stringValue(res.fetch_method), stringValue(res.content_type), res.truncated === true ? t('chat.tool.detail.truncated') : '']} />
            </DetailBlock>
          )}
          {content ? <DetailPre className="text-[var(--nova-text-muted)]">{content}</DetailPre> : <DetailPre>{stringValue(res.message) || t('chat.tool.noReturn')}</DetailPre>}
          {stringValue(res.warning) && <div className="text-[var(--nova-warning)]">{stringValue(res.warning)}</div>}
        </DetailStack>
      )
    },
  },
  list_agents: {
    layout: 'output',
    renderInput: ({ rawInput }) => <DetailPre>{formatMaybeJSON(rawInput)}</DetailPre>,
    renderOutput: ({ result }) => <DetailPre>{formatMaybeJSON(result)}</DetailPre>,
    summarize: ({ input, result, t }) => {
      const res = parseRecord(result)
      if (res?.error) return stringValue(recordValue(res.error).code) || t('chat.tool.status.error')
      const defs = (res?.kind || input.kind) === 'definitions'
      const label = t(defs ? 'chat.subagent.definitions' : 'chat.subagent.instances')
      return res ? `${label} · ${recordArray(defs ? res.definitions : res.agents).length}` : label
    },
  },
}

function renderShellInput({ input, rawInput }: ToolDetailRenderProps) {
  const cwd = stringValue(input.cwd)
  const envText = Object.entries(recordValue(input.env)).map(([k, v]) => `${k}=${String(v)}`).join(' ')
  return (
    <DetailStack className="space-y-1.5">
      <DetailPre className="text-[var(--nova-text)]"><LinkifyWorkspacePaths text={stringValue(input.command) || rawInput} cwd={cwd} /></DetailPre>
      <MetaLine items={[cwd ? `cwd=${cwd}` : '', input.pty === true ? 'PTY' : '', numericMeta('timeout', input.timeout_seconds, 's'), envText ? `env ${envText}` : '']} />
    </DetailStack>
  )
}

function renderShellOutput({ input, result, t }: ToolDetailRenderProps) {
  const parts = splitCanonicalResult(result)
  const cwd = stringValue(input.cwd)
  if (parts.metadata?.schema !== 'process.result.v1') return <DetailPre><LinkifyWorkspacePaths text={formatMaybeJSON(result)} cwd={cwd} /></DetailPre>
  let content = parts.payload.trimEnd() || stringValue(recordValue(parts.metadata.recovery).suggestion) || t('chat.tool.noReturn')
  if (content === '[Command executed successfully with no output]') content = t('chat.tool.noReturn')
  return <DetailPre><LinkifyWorkspacePaths text={content} cwd={cwd} /></DetailPre>
}

function renderEditInput({ input, result, t }: ToolDetailRenderProps) {
  const isDelete = stringValue(input.operation) === 'delete'
  const edits = Array.isArray(input.edits) ? input.edits.map(recordValue) : []
  const failure = parseEditFailure(result)
  const path = stringValue(input.path)
  return (
    <DetailStack>
      <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 border-b border-[var(--nova-border)] pb-2">
        {isDelete ? <span className="min-w-0 break-all text-[var(--nova-text)]">{path}</span> : <WorkspacePathText className="min-w-0 break-all text-[var(--nova-text)]">{path}</WorkspacePathText>}
        {isDelete && <span className="text-[10px] text-[var(--nova-danger)]">{t('chat.tool.edit.delete')}</span>}
      </div>
      {edits.map((edit, index) => {
        const issues = failure?.issues.filter((issue) => issue.edit_index === index) || []
        const oldText = stringValue(edit.old_string)
        const truncated = issues.length > 0 && oldText.length > 512
        return (
          <div key={index} data-nova-edit-index={index} className={cn('space-y-1.5', index > 0 && 'border-t border-[var(--nova-border)] pt-2')}>
            <div className="font-medium text-[var(--nova-text)]">{t('chat.tool.edit.item', { number: index + 1 })}</div>
            {issues.map((issue, j) => <div key={j} className="text-[var(--nova-danger)]">{editIssueMessage(issue, t)}</div>)}
            <div className="grid min-w-0 grid-cols-[auto_minmax(0,1fr)] gap-2 border-l-2 border-red-500/45 bg-red-500/5 px-2 py-1.5 text-[var(--nova-danger)]"><span aria-hidden>−</span><DetailPre>{truncated ? inlinePreview(oldText, 512) : oldText}</DetailPre></div>
            {truncated && <div className="text-[var(--nova-text-faint)]">{t('chat.tool.edit.previewTruncated')}</div>}
            <div className="grid min-w-0 grid-cols-[auto_minmax(0,1fr)] gap-2 border-l-2 border-emerald-500/45 bg-emerald-500/5 px-2 py-1.5 text-[var(--nova-accent-green)]"><span aria-hidden>+</span><DetailPre>{stringValue(edit.new_string)}</DetailPre></div>
            {edit.replace_all === true && <div className="text-[10px] text-[var(--nova-text-faint)]">{t('chat.tool.edit.replaceAll')}</div>}
          </div>
        )
      })}
    </DetailStack>
  )
}

function renderMutationOutput({ result, t }: ToolDetailRenderProps) {
  const failure = parseEditFailure(result)
  if (failure) {
    return (
      <DetailStack>
        <div>{t('chat.tool.edit.failedBatch')}</div>
        {failure.issues.map((issue, i) => {
          const idx = numberValue(issue.edit_index)
          return <div key={i}>{idx === undefined ? '' : `${t('chat.tool.edit.item', { number: idx + 1 })}: `}{editIssueMessage(issue, t)}</div>
        })}
        {failure.truncated && <div>{t('chat.tool.edit.issuesTruncated')}</div>}
        <div>{t('chat.tool.edit.retryBatch')}</div>
      </DetailStack>
    )
  }
  const receipt = parseRecord(result)
  const schema = stringValue(receipt?.schema)
  if (schema !== 'workspace_change.tool_result.v1' && schema !== 'workspace_change.tool_noop.v1') return <DetailPre>{formatMaybeJSON(result)}</DetailPre>
  if (schema === 'workspace_change.tool_noop.v1') return <span>{t('chat.tool.change.unchanged')}</span>
  const stats = recordValue(receipt?.file_stats)
  const lines = numberValue(stats.lines)
  const chars = numberValue(stats.characters)
  return <span>{[t('chat.tool.change.applied'), lines === undefined ? '' : t('chat.tool.change.lines', { count: lines }), chars === undefined ? '' : t('chat.tool.change.characters', { count: chars })].filter(Boolean).join(' · ')}</span>
}

function parseEditFailure(result: string) {
  const receipt = parseRecord(result.replace(/^\[tool error\]\s*/, ''))
  if (receipt?.schema !== 'workspace_change.tool_error.v1' || receipt.code !== 'invalid_edit' || receipt.workspace_mutated !== false) return null
  const details = recordValue(receipt.details)
  return Array.isArray(details.issues) ? { issues: recordArray(details.issues), truncated: details.issues_truncated === true } : null
}

function summarizeEditFailure({ result, t }: ToolDetailRenderProps) {
  const failure = parseEditFailure(result)
  if (!failure) return ''
  const nums = [...new Set(failure.issues.map((issue) => numberValue(issue.edit_index)))].filter((i): i is number => i !== undefined && Number.isInteger(i) && i >= 0).map((i) => i + 1)
  return nums.length ? t('chat.tool.edit.failedItems', { items: nums.join(t('chat.tool.edit.itemSeparator')) }) : t('chat.tool.edit.failedBatch')
}

function editIssueMessage(issue: Record<string, unknown>, t: ToolDetailRenderProps['t']) {
  const code = stringValue(issue.code)
  if (EDIT_ISSUE_KEYS[code]) return t(`chat.tool.edit.issue.${EDIT_ISSUE_KEYS[code]}`)
  const otherIndex = numberValue(recordValue(issue.details).other_edit_index)
  if ((code === 'duplicate_id' || code === 'overlap') && otherIndex !== undefined) {
    return t(`chat.tool.edit.issue.${code === 'duplicate_id' ? 'duplicateID' : 'overlap'}`, { number: otherIndex + 1 })
  }
  return t('chat.tool.edit.issue.invalid')
}

function renderCanonicalSearchOutput(props: ToolDetailRenderProps, render: (content: string) => ReactNode) {
  const parts = splitCanonicalResult(props.result)
  if (parts.metadata?.schema !== 'workspace.search.v1') return <DetailPre>{formatMaybeJSON(props.result)}</DetailPre>
  return render(parts.payload.trimEnd() || stringValue(recordValue(parts.metadata.recovery).suggestion) || props.t('chat.tool.noReturn'))
}

function parseReadLines(content: string) {
  const parsed: Array<{ number: string; content: string }> = []
  for (const line of content.split('\n')) {
    const sep = line.indexOf('\t')
    const number = line.slice(0, sep).trim()
    if (sep < 1 || !/^\d+$/.test(number)) return null
    parsed.push({ number, content: line.slice(sep + 1) })
  }
  return parsed
}

function WorkspacePathText({ children, cwd, className }: { children: string; cwd?: string; className?: string }) {
  const nav = useToolNavigation()
  const path = nav ? resolveWorkspaceFilePath(children, nav.workspace, cwd) : null
  if (!path || !nav) return className ? <span className={className}>{children}</span> : <>{children}</>
  return (
    <button type="button" data-nova-workspace-path={path} className={cn('cursor-pointer text-left font-mono text-inherit hover:text-[var(--nova-text)] hover:underline focus-visible:text-[var(--nova-text)] focus-visible:underline focus-visible:outline-none', className)} onClick={(e) => { e.stopPropagation(); nav.open({ kind: 'workspace_file', path }) }}>
      {children}
    </button>
  )
}

function LinkifyWorkspacePaths({ text, cwd }: { text: string; cwd?: string }) {
  const matches = [...text.matchAll(LINK_CANDIDATE)]
  if (!matches.length) return <>{text}</>
  let cursor = 0
  return (
    <>
      {matches.map((m, i) => {
        const start = m.index || 0
        const before = text.slice(cursor, start)
        cursor = start + m[0].length
        return <Fragment key={`${start}-${i}`}>{before}<WorkspacePathText cwd={cwd}>{m[0]}</WorkspacePathText></Fragment>
      })}
      {text.slice(cursor)}
    </>
  )
}

const isAbsolutePath = (v: string) => v.startsWith('/') || /^[A-Za-z]:\//.test(v)

function normalizeRelative(value: string): string | null {
  const segs: string[] = []
  for (const s of value.replace(/\\/g, '/').split('/')) {
    if (!s || s === '.') continue
    if (s === '..') { if (!segs.length) return null; segs.pop(); continue }
    segs.push(s)
  }
  return segs.length ? segs.join('/') : null
}

function normalizeAbsolute(value: string) {
  const norm = value.trim().replace(/\\/g, '/').replace(/\/+$/, '')
  if (!isAbsolutePath(norm)) return ''
  const prefixLen = norm.startsWith('/') ? 1 : 3
  const rel = normalizeRelative(norm.slice(prefixLen))
  return rel === null ? '' : `${norm.slice(0, prefixLen)}${rel}`.replace(/\/$/, '')
}

function relativeToWorkspace(value: string, workspace: string) {
  const norm = normalizeAbsolute(value)
  if (!norm) return null
  const win = /^[A-Za-z]:\//.test(workspace)
  const cmp = win ? norm.toLowerCase() : norm
  const cmpWs = win ? workspace.toLowerCase() : workspace
  return cmp === cmpWs || !cmp.startsWith(`${cmpWs}/`) ? null : normalizeRelative(norm.slice(workspace.length + 1))
}

export function resolveWorkspaceFilePath(candidate: string, workspace: string, cwd = ''): string | null {
  let cleaned = candidate.trim()
  if ((cleaned.startsWith('"') && cleaned.endsWith('"')) || (cleaned.startsWith("'") && cleaned.endsWith("'"))) cleaned = cleaned.slice(1, -1).trim()
  cleaned = cleaned.replace(/[),;]+$/, '')
  const isURI = /^[A-Za-z][A-Za-z0-9+.-]*:\/\//.test(cleaned) || (/^[A-Za-z][A-Za-z0-9+.-]*:/.test(cleaned) && !/^[A-Za-z]:[\\/]/.test(cleaned))
  if (!cleaned || /[*?[\]{}]/.test(cleaned) || isURI || cleaned.endsWith('/') || cleaned.endsWith('\\')) return null
  const posMatch = cleaned.match(/^(.*?):\d+(?::\d+)?$/)
  const withoutPos = posMatch && !/^[A-Za-z]$/.test(posMatch[1]) ? posMatch[1] : cleaned
  const baseName = withoutPos.replace(/\\/g, '/').split('/').pop() || ''
  if (!baseName.startsWith('.') && !baseName.includes('.') && !KNOWN_EXTENSIONLESS_FILES.has(baseName)) return null
  const normWs = normalizeAbsolute(workspace)
  const normCand = withoutPos.replace(/\\/g, '/')
  if (isAbsolutePath(normCand)) return normWs ? relativeToWorkspace(normCand, normWs) : null
  let base = ''
  if (cwd.trim()) {
    const normCwd = cwd.trim().replace(/\\/g, '/')
    if (isAbsolutePath(normCwd)) {
      const relCwd = normWs ? relativeToWorkspace(normCwd, normWs) : null
      if (relCwd === null) return null
      base = relCwd
    } else base = normCwd
  }
  return normalizeRelative([base, normCand].filter(Boolean).join('/'))
}
