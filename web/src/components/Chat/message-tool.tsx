import { useLayoutEffect, useMemo } from 'react'
import { AlertTriangle, CheckCircle2, FileText, Loader2, PanelRightOpen, Square } from 'lucide-react'
import type { TFunction } from 'i18next'
import { useTranslation } from 'react-i18next'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { useBottomScrollLock } from '@/hooks/useBottomScrollLock'
import type { ChatMessageStatus, ToolCallChatMessage } from '@/lib/api'
import { parsePartialJson } from '@/lib/partial-json'
import { toolPresentationKind } from '@/lib/tool-presentation'
import { decodeToolResultEnvelope, type ToolResultEnvelope } from '@/lib/tool-result-envelope'
import { workspaceFileName } from '@/lib/workspace-path'
import type { AskInteractionResolver } from './AskInteractionCard'
import { ToolApprovalPanel } from './ToolApprovalCard'
import { ToolInspectorButton } from './ToolInspector'
import { useVirtualizedMessageState } from './VirtualizedMessageState'
import { useAgentTraceDisplay } from './agent-trace-display'
import { AgentSourceBadge } from './message-content'
import { formatMaybeJSON, hasSpecializedToolDetail, ToolCallDetail, toolDetailSummary } from './message-tool-detail'
import { taskSubAgentSessionKey } from './subagent-session'

const TOOL_NAME_KEYS: Record<string, string> = {
  unknown_tool: 'chat.tool.name.unknown',
  read: 'chat.tool.name.read',
  glob: 'chat.tool.name.glob',
  grep: 'chat.tool.name.grep',
  write: 'chat.tool.name.write',
  edit: 'chat.tool.name.edit',
  bash: 'chat.tool.name.bash',
  pwsh: 'chat.tool.name.pwsh',
  web_search: 'chat.tool.name.webSearch',
  web_fetch: 'chat.tool.name.webFetch',
  browser: 'chat.tool.name.browser',
  skill: 'chat.tool.name.skill',
  script: 'chat.tool.name.script',
  send: 'chat.subagent.sendLabel',
  await: 'chat.subagent.waitLabel',
  list_agents: 'chat.subagent.listLabel',
  config_read: 'chat.tool.name.configRead',
  config_apply: 'chat.tool.name.configApply',
  query_lore_items: 'chat.tool.name.queryLoreItems',
  list_lore_items: 'chat.tool.name.listLoreItems',
  read_lore_items: 'chat.tool.name.readLoreItems',
  write_lore_items: 'chat.tool.name.writeLoreItems',
  generate_image: 'chat.tool.name.generateImage',
  generate_chapter_illustration: 'chat.tool.name.generateChapterIllustration',
  search_story_history: 'chat.tool.name.searchStoryHistory',
  prepare_interactive_turn: 'chat.tool.name.prepareInteractiveTurn',
  submit_interactive_turn: 'chat.tool.name.submitInteractiveTurn',
  initialize_story_state_schema: 'chat.tool.name.initializeStoryStateSchema',
}

/** Localizes built-in tool names while preserving custom tool identities verbatim. */
export function toolDisplayName(name: string, t: TFunction): string {
  const normalized = name.trim() || 'unknown_tool'
  const key = TOOL_NAME_KEYS[normalized]
  return key ? t(key) : normalized
}

export function ToolStatusIcon({ status, warning = false }: { status?: ChatMessageStatus; warning?: boolean }) {
  const [cls, icon] = status === 'error'
    ? ['border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] text-[10px] text-[var(--nova-danger)]', '!']
    : warning
      ? ['border-[var(--nova-warning)]/40 bg-[var(--nova-warning-bg)] text-[var(--nova-warning)]', <AlertTriangle className="h-3.5 w-3.5" />]
      : status === 'success'
        ? ['border-[var(--nova-accent-green)]/45 bg-[var(--nova-accent-green)]/10 text-[var(--nova-accent-green)]', <CheckCircle2 className="h-3.5 w-3.5" />]
        : status === 'cancelled'
          ? ['border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-faint)]', <Square className="h-2.5 w-2.5 fill-current" />]
          : ['border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-faint)]', <Loader2 className="h-3.5 w-3.5 animate-spin will-change-transform" />]
  return <span className={`flex h-5 w-5 shrink-0 items-center justify-center rounded-full border ${cls}`}>{icon}</span>
}

function StreamingToolInput({ rawInput, streamKey, streaming = true }: { rawInput: string; streamKey: string; streaming?: boolean }) {
  const scrollLock = useBottomScrollLock<HTMLPreElement>({
    enabled: streaming,
    resetKey: `${streamKey}:tool-input-stream`,
    contentKey: rawInput.length,
  })
  const displayInput = useMemo(() => {
    const parsed = parsePartialJson(rawInput)
    if (parsed === undefined) return rawInput
    try { return JSON.stringify(parsed, null, 2) ?? rawInput } catch { return rawInput }
  }, [rawInput])

  return (
    <div
      data-language="json"
      className="group relative w-full overflow-hidden border nova-tool-surface rounded-none border-x-0 border-b-0 border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-accent-green)]"
      style={{ containIntrinsicSize: 'auto 200px', contentVisibility: 'auto' }}
    >
      <pre
        ref={scrollLock.ref}
        onScroll={scrollLock.onScroll}
        onWheel={scrollLock.onWheel}
        onKeyDown={scrollLock.onKeyDown}
        aria-busy={streaming}
        data-nova-scroll-lock="tool-input-stream"
        data-nova-tool-input-stream
        className="m-0 min-w-0 max-w-full max-h-32 overflow-x-hidden overflow-y-auto px-3 py-2.5 font-mono text-[11px] leading-relaxed whitespace-pre-wrap [overflow-anchor:none] [overflow-wrap:anywhere]"
      >
        {displayInput}
      </pre>
    </div>
  )
}

interface ParsedToolCall {
  name: string
  rawArgs: string
  args: string
  resultBody: string
  resultEnvelope: ToolResultEnvelope | null
  detailResult: string
}

// Parse each immutable message once across virtualized row remounts.
const parsedToolCalls = new WeakMap<ToolCallChatMessage, ParsedToolCall>()

function parseToolCall(message: ToolCallChatMessage): ParsedToolCall {
  const cached = parsedToolCalls.get(message)
  if (cached) return cached
  const [rawName = 'unknown_tool', ...rest] = (message.content || '').split('\n')
  const rawArgs = message.args !== undefined ? message.args : formatMaybeJSON(rest.join('\n').trim())
  const result = message.result || ''
  const resultBody = stripToolResultMetadata(result)
  const resultEnvelope = decodeToolResultEnvelope(resultBody)
  const parsed: ParsedToolCall = {
    name: message.name || rawName.trim() || 'unknown_tool',
    rawArgs,
    args: message.streaming === true ? rawArgs : formatMaybeJSON(rawArgs),
    resultBody,
    resultEnvelope,
    detailResult: resultEnvelope ? formatMaybeJSON(resultBody) : result,
  }
  parsedToolCalls.set(message, parsed)
  return parsed
}

export function ToolExecutionBlock({ message, showAgentSource = true, onResolve, onLayoutChange, onOpenSubAgentSession }: {
  message: ToolCallChatMessage
  showAgentSource?: boolean
  onResolve?: AskInteractionResolver
  onLayoutChange?: (element: HTMLElement) => void
  onOpenSubAgentSession?: (sessionKey: string) => void
}) {
  const { t } = useTranslation()
  const traceDisplay = useAgentTraceDisplay()
  const approvalInteraction = message.ask?.kind === 'tool_approval' ? message.ask : undefined
  const approvalPending = approvalInteraction?.status === 'pending'
  const [expansion, setExpanded] = useVirtualizedMessageState<'auto' | boolean>('tool-expanded', 'auto')
  const [expandedApprovalId, setExpandedApprovalId] = useVirtualizedMessageState<string | undefined>('tool-approval-id', undefined)
  const { name, rawArgs, args, resultBody, resultEnvelope, detailResult } = parseToolCall(message)
  const inputStreaming = message.streaming === true
  const automaticPreview = traceDisplay === 'live' && (name === 'write' || name === 'edit')
  const expanded = expansion === 'auto' ? Boolean(approvalPending || (automaticPreview && inputStreaming)) : expansion
  const showStreamingInput = !approvalInteraction && rawArgs.length > 0 && (inputStreaming || (expansion === 'auto' && automaticPreview))
  const canInterpretInput = !inputStreaming
  const canShowDetail = Boolean(approvalInteraction) || canInterpretInput
  const status = message.status || 'running'
  const result = message.result || ''
  const presentationKind = toolPresentationKind(message, 'call')
  const isDelegationTool = presentationKind === 'delegation'
  const isTaskWait = name === 'await' || name === 'task_wait'
  const taskSubAgent = canInterpretInput && isDelegationTool ? (message.subagent_type || parseTaskSubagentType(rawArgs)) : ''
  const fileTargetSummary = name === 'read' || name === 'write' || name === 'edit' ? workspaceFileName(extractToolArgString(rawArgs, ['file_path', 'path'])) : ''
  const displayName = isTaskWait ? t('chat.subagent.waitLabel')
    : name === 'send' ? t('chat.subagent.sendLabel')
      : name === 'list_agents' ? t('chat.subagent.listLabel')
        : isDelegationTool ? t('chat.subagent.taskLabel')
          : toolDisplayName(name, t)
  const detailArgs = canInterpretInput ? (isDelegationTool ? formatTaskDelegationArgs(rawArgs) : args) : ''

  useLayoutEffect(() => {
    if (approvalPending && approvalInteraction?.id !== expandedApprovalId) {
      setExpandedApprovalId(approvalInteraction?.id)
      setExpanded(true)
    }
  }, [approvalPending, approvalInteraction?.id, expandedApprovalId, setExpanded, setExpandedApprovalId])

  const commandDescription = name === 'grep' || name === 'bash' ? extractToolArgString(rawArgs, ['description']).trim() : ''
  const specializedSummary = canInterpretInput ? toolDetailSummary(name, rawArgs, resultBody, t) : ''
  const baseSummary = specializedSummary || (inputStreaming
    ? (fileTargetSummary || commandDescription || t('chat.tool.preparing'))
    : isTaskWait ? t('chat.subagent.waiting')
      : taskSubAgent ? t('chat.subagent.delegating', { name: taskSubAgent })
        : (commandDescription || fileTargetSummary || buildToolArgSummary(args) || t('chat.tool.preparing')))
  const taskSessionKey = (name === 'send' || name === 'task') && status === 'success' ? taskSubAgentSessionKey(resultBody) : ''
  const opensTaskSession = Boolean(taskSessionKey && onOpenSubAgentSession)
  const resultSeverity = status === 'error' ? 'error' : resultEnvelope?.severity || 'success'
  const showStackedOutcome = resultSeverity === 'warning'
  const resultPreview = isTaskWait && resultBody
    ? taskWaitResultSummary(resultBody, t)
    : resultEnvelope ? buildToolResultEnvelopeSummary(t, resultEnvelope) : buildPreview(resultBody, 80)
  const fileResultSummary = fileTargetSummary
    ? (resultPreview && (resultSeverity !== 'success' || resultEnvelope?.status === 'partial') ? `${fileTargetSummary} · ${resultPreview}` : fileTargetSummary)
    : ''
  const displaySummary = status === 'cancelled' ? t('chat.tool.result.cancelled')
    : status === 'error' ? ((name === 'edit' ? specializedSummary : '') || buildPreview(resultBody, 160) || t('chat.tool.failed'))
      : status === 'success' ? (specializedSummary || commandDescription || fileResultSummary || resultPreview || t('chat.tool.done'))
        : baseSummary
  const headerSummary = approvalPending ? t('agentApproval.approval.waiting') : displaySummary
  const canToggleDetail = Boolean(approvalInteraction || rawArgs || result) && !opensTaskSession

  return (
    <div className="flex justify-start">
      <Collapsible open={expanded} onOpenChange={opensTaskSession ? undefined : setExpanded} className="group not-prose nova-tool-surface mb-0 w-full overflow-hidden rounded-lg border border-[var(--nova-border)] bg-[var(--nova-surface)] text-[11px] shadow-sm">
        <div className={`flex min-w-0 items-center transition-colors ${canToggleDetail || opensTaskSession ? 'hover:bg-[var(--nova-hover)]' : ''}`} data-nova-tool-header-row>
          <CollapsibleTrigger
            type="button"
            disabled={!canToggleDetail && !opensTaskSession}
            onClick={opensTaskSession ? (event) => { event.preventDefault(); onOpenSubAgentSession?.(taskSessionKey) } : undefined}
            aria-label={opensTaskSession ? t('chat.subagent.openSession') : undefined}
            data-nova-tool-header
            className={`grid min-h-9 min-w-0 flex-1 grid-cols-[auto_minmax(0,1fr)] items-center gap-x-1.5 px-2.5 py-1.5 text-left leading-4 enabled:cursor-pointer disabled:cursor-default ${showStackedOutcome ? 'gap-y-0.5' : ''}`}
          >
            <ToolStatusIcon status={resultSeverity === 'error' ? 'error' : status} warning={resultSeverity === 'warning'} />
            <div className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
              <span className="min-w-0 max-w-[42%] shrink-0 truncate font-medium text-[var(--nova-text)]" title={displayName === name ? undefined : name}>
                {displayName}
              </span>
              {presentationKind === 'script' && (
                <span className="shrink-0 rounded border border-emerald-500/25 bg-emerald-500/10 px-1.5 py-0.5 text-[10px] text-emerald-700 dark:text-emerald-300">
                  {t('chat.tool.scriptBadge')}
                </span>
              )}
              {taskSubAgent && (
                <span className="min-w-0 truncate rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-muted)]">
                  {t('chat.subagent.delegating', { name: taskSubAgent })}
                </span>
              )}
              {showAgentSource && message.subagent ? <AgentSourceBadge message={message} compact /> : null}
              {approvalPending && (
                <span className="shrink-0 rounded-full border border-amber-500/25 bg-amber-500/10 px-1.5 py-0.5 text-[10px] text-amber-700 dark:text-amber-300">
                  {t('agentApproval.approval.waiting')}
                </span>
              )}
              {!showStackedOutcome && (
                <span data-nova-tool-summary className={`min-w-0 flex-1 truncate ${resultSeverity === 'error' ? 'text-[var(--nova-danger)]' : 'text-[var(--nova-text-faint)]'}`} title={headerSummary}>
                  {headerSummary}
                </span>
              )}
              {opensTaskSession && <PanelRightOpen className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" aria-hidden="true" />}
            </div>
            {showStackedOutcome && (
              <span className="col-start-2 col-end-3 whitespace-normal pt-0.5 leading-4 text-[var(--nova-warning)]">{displaySummary}</span>
            )}
          </CollapsibleTrigger>
          {expanded && canToggleDetail && canInterpretInput && <ToolInspectorButton className="mr-2" />}
        </div>
        <CollapsibleContent className="nova-tool-content text-popover-foreground outline-none">
          {showStreamingInput ? (
            <StreamingToolInput rawInput={rawArgs} streamKey={message.id || name} streaming={inputStreaming} />
          ) : canShowDetail && !approvalInteraction && hasSpecializedToolDetail(name) ? (
            <ToolCallDetail name={name} rawArgs={rawArgs} result={resultBody} resultSeverity={resultSeverity} />
          ) : canShowDetail ? (
            <div className="min-w-0 max-w-full border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)] font-mono text-[11px] leading-relaxed text-[var(--nova-text-muted)]">
              <div className={`grid min-w-0 max-w-full gap-2 overflow-x-hidden overflow-y-auto px-3 py-2.5 ${approvalInteraction ? 'max-h-80' : 'max-h-48'}`}>
                {approvalInteraction && <ToolApprovalPanel message={message} onResolve={onResolve} embedded onLayoutChange={onLayoutChange} />}
                {detailArgs && !approvalInteraction?.approval?.command && <pre className="m-0 min-w-0 max-w-full whitespace-pre-wrap [overflow-wrap:anywhere]">{detailArgs}</pre>}
                {taskSubAgent && result && <div className="text-[var(--nova-text-muted)]">{t('chat.subagent.result')}</div>}
                {result && <pre className={`m-0 min-w-0 max-w-full whitespace-pre-wrap [overflow-wrap:anywhere] ${resultSeverity === 'error' ? 'text-[var(--nova-danger)]' : resultSeverity === 'warning' ? 'text-[var(--nova-warning)]' : 'text-[var(--nova-accent-green)]'}`}>{detailResult}</pre>}
              </div>
            </div>
          ) : null}
        </CollapsibleContent>
      </Collapsible>
    </div>
  )
}

export function ToolResultBlock({ content }: { content: string }) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useVirtualizedMessageState('result-expanded', false)
  const envelope = decodeToolResultEnvelope(stripToolResultMetadata(content))
  const severity = envelope?.severity || 'success'
  const preview = envelope ? buildToolResultEnvelopeSummary(t, envelope) : buildPreview(content, 160)
  const canExpand = content.trim().length > 0
  const isProcessExitWarning = severity === 'warning' && envelope?.schema === 'process.result.v1' && envelope.status === 'failed'
  const tone = severity === 'error'
    ? 'border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] text-[var(--nova-danger)]'
    : severity === 'warning'
      ? 'border-[var(--nova-warning)]/40 bg-[var(--nova-warning-bg)] text-[var(--nova-warning)]'
      : 'border-[var(--nova-accent-green)]/35 bg-[var(--nova-accent-green)]/10 text-[var(--nova-accent-green)]'
  const titleKey = severity === 'error' ? 'chat.tool.resultFailed'
    : isProcessExitWarning ? 'chat.tool.resultAttention'
      : severity === 'warning' ? 'chat.tool.resultPartial' : 'chat.tool.resultDone'

  return (
    <div className="flex justify-start">
      <div className="nova-tool-surface w-full overflow-hidden rounded-lg border border-[var(--nova-border)] bg-[var(--nova-surface)] text-xs shadow-sm">
        <div className="flex min-w-0 items-center transition-colors hover:bg-[var(--nova-hover)]">
          <button type="button" className="flex min-w-0 flex-1 items-start gap-3 px-3 py-2.5 text-left enabled:cursor-pointer" disabled={!canExpand} aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
            <span className={`mt-0.5 flex h-7 w-7 shrink-0 items-center justify-center rounded-md border ${tone}`}>
              {severity === 'error' ? <span className="text-xs font-semibold">!</span> : severity === 'warning' ? <AlertTriangle className="h-3.5 w-3.5" /> : <CheckCircle2 className="h-3.5 w-3.5" />}
            </span>
            <div className="min-w-0 flex-1">
              <div className="flex flex-wrap items-center gap-2">
                <span className="font-medium text-[var(--nova-text)]">{t(titleKey)}</span>
                <span className={`rounded-full border px-2 py-0.5 text-[11px] ${tone}`}>{severity}</span>
              </div>
              <div className="mt-1 flex min-w-0 items-center gap-2 text-[var(--nova-text-faint)]">
                <FileText className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-muted)]" />
                <span className="truncate">{preview || t('chat.tool.noReturn')}</span>
                {canExpand && (
                  <span className="shrink-0 rounded border border-transparent px-1.5 py-0.5 text-[var(--nova-text-muted)] transition hover:border-[var(--nova-border)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]">
                    {expanded ? t('chat.tool.collapse') : t('chat.tool.expand')}
                  </span>
                )}
              </div>
            </div>
          </button>
          {expanded && <ToolInspectorButton className="mr-2" />}
        </div>
        {expanded && (
          <pre className="nova-tool-surface m-0 min-w-0 max-w-full max-h-56 overflow-x-hidden overflow-y-auto whitespace-pre-wrap border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2.5 font-mono text-[11px] leading-relaxed text-[var(--nova-text-muted)] [overflow-wrap:anywhere]">
            {content}
          </pre>
        )}
      </div>
    </div>
  )
}

function parseTaskSubagentType(args: string) {
  if (!args) return ''
  try {
    const data = JSON.parse(args) as Record<string, unknown>
    if (typeof data.subagent_type === 'string') return data.subagent_type
    const starts = Array.isArray(data.items) ? data.items.filter((item) => item?.action === 'delegate') : Array.isArray(data.starts) ? data.starts : []
    const first = starts[0]
    if (!first || typeof first !== 'object') return ''
    const agent = (first as Record<string, unknown>).agent
    return typeof agent === 'string' && agent.trim() ? agent : 'general-purpose'
  } catch {
    return args.match(/"subagent_type"\s*:\s*"([^"]+)"/)?.[1] || ''
  }
}

function taskWaitResultSummary(result: string, t: TFunction) {
  try {
    const outcomes = Array.isArray((JSON.parse(result) as { results?: Array<{ ready?: boolean; error?: string }> }).results)
      ? (JSON.parse(result) as { results: Array<{ ready?: boolean; error?: string }> }).results
      : []
    if (!outcomes.length) return t('chat.subagent.waitComplete')
    const ready = outcomes.filter((o) => o.ready === true).length
    const failed = outcomes.filter((o) => Boolean(o.error)).length
    return failed > 0
      ? t('chat.subagent.waitResultWithFailures', { ready, total: outcomes.length, failed })
      : t('chat.subagent.waitResult', { ready, total: outcomes.length })
  } catch {
    return buildPreview(result, 80) || t('chat.subagent.waitComplete')
  }
}

function formatTaskDelegationArgs(args: string) {
  if (!args) return ''
  try {
    const data = JSON.parse(args) as Record<string, unknown>
    delete data.subagent_type
    return Object.keys(data).length > 0 ? formatMaybeJSON(JSON.stringify(data)) : ''
  } catch {
    return formatMaybeJSON(args.replace(/"subagent_type"\s*:\s*"[^"]+"\s*,?\s*/g, '').replace(/,\s*}/g, '}'))
  }
}

export function stripToolResultMetadata(result: string) {
  for (const sep of ['\n\n[Denova tool result metadata]', '\n[Denova tool result metadata]']) {
    const idx = result.lastIndexOf(sep)
    if (idx >= 0) return result.slice(0, idx).trimEnd()
  }
  return result
}

const WEB_STATUS_KEYS: Record<string, string> = {
  blocked: 'chat.tool.webAccess.blocked',
  no_results: 'chat.tool.webAccess.noResults',
  providers_unavailable: 'chat.tool.webAccess.providersUnavailable',
}
const WEB_RETRY_KEYS: Record<string, string> = {
  change_query: 'chat.tool.webAccess.changeQuery',
  use_alternate_source: 'chat.tool.webAccess.useAlternateSource',
  wait_or_reconfigure: 'chat.tool.webAccess.waitOrReconfigure',
  wait_or_use_alternate_source: 'chat.tool.webAccess.waitOrUseAlternateSource',
}

function buildToolResultEnvelopeSummary(t: TFunction, result: ToolResultEnvelope) {
  const isWeb = result.schema === 'web_fetch.v1' || result.schema === 'web_search.v1'
  const webRetryKey = isWeb && result.retryStrategy ? WEB_RETRY_KEYS[result.retryStrategy] : undefined
  const isExpectedPartialPage = result.status === 'partial' && result.severity === 'success'
    && (result.schema === 'resource.read.v1' || result.schema === 'workspace.search.v1')
  let headline = isWeb && WEB_STATUS_KEYS[result.status] ? t(WEB_STATUS_KEYS[result.status]) : ''
  if (!headline && result.schema === 'process.result.v1') {
    if (result.status === 'failed') headline = result.exitCode === undefined ? t('chat.tool.result.commandExitedNonZero') : t('chat.tool.result.commandExitedWithCode', { code: result.exitCode })
    else if (result.status === 'timed_out') headline = t('chat.tool.result.timedOut')
    else if (result.status === 'cancelled') headline = t('chat.tool.result.cancelled')
  }
  if (!headline && isExpectedPartialPage) headline = t('chat.tool.result.pageReady')
  else if (!headline && (result.status === 'partial' || result.truncated)) headline = t(result.status === 'partial' ? 'chat.tool.result.partial' : 'chat.tool.result.truncated')
  if (!headline && result.severity !== 'success') headline = result.status

  const continuation = result.continuation?.kind === 'offset'
    ? t(result.continuation.byteOffset ? 'chat.tool.result.moreOffsetWithByteOffset' : 'chat.tool.result.moreOffset', { value: result.continuation.value, byteOffset: result.continuation.byteOffset })
    : result.continuation?.kind === 'cursor'
      ? t('chat.tool.result.moreCursor', { value: buildPreview(result.continuation.value, 72) })
      : ''
  const recovery = !isWeb && !result.continuation && !isExpectedPartialPage && !(result.schema === 'process.result.v1' && result.status === 'failed') ? result.recovery || '' : ''
  return [headline, webRetryKey ? t(webRetryKey) : '', continuation, recovery].filter(Boolean).join(' · ')
}

function buildToolArgSummary(args: string) {
  if (!args) return ''
  try {
    const data = JSON.parse(args) as Record<string, unknown>
    const filePath = data.file_path || data.path
    if (typeof filePath === 'string' && filePath) return workspaceFileName(filePath)
    const target = data.cwd || data.command
    if (typeof target === 'string' && target) return target
  } catch { /* fallback to preview */ }
  return buildPreview(args, 120)
}

function extractToolArgString(args: string, fields: readonly string[]) {
  if (!args) return ''
  try {
    const data = JSON.parse(args) as Record<string, unknown>
    for (const field of fields) if (typeof data[field] === 'string') return data[field] as string
    return ''
  } catch {
    const match = args.match(new RegExp(`"(?:${fields.join('|')})"\\s*:\\s*"((?:\\\\.|[^"\\\\])*)"`))
    if (!match) return ''
    try { return JSON.parse(`"${match[1]}"`) as string } catch { return match[1] }
  }
}

function buildPreview(content: string, maxLength: number) {
  const normalized = content.trim().replace(/\s+/g, ' ')
  return normalized.length <= maxLength ? normalized : `${normalized.slice(0, maxLength)}...`
}
