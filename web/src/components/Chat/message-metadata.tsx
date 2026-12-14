import { useState } from 'react'
import { Bot, Check, ChevronLeft, ChevronRight, Copy, Dice5, GitBranch, Hash, ImagePlus, Loader2, MoreHorizontal, Pencil, RefreshCw, Route, Volume2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { TooltipIconButton } from '@/components/common/tooltip-icon-button'
import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { DEFAULT_TOOLTIP_DELAY_MS, DEFAULT_TOOLTIP_SKIP_DELAY_MS, TooltipProvider } from '@/components/ui/tooltip'
import { useTrajectoryNavigation } from '@/features/trajectory/trajectory-navigation'
import { useIsMobile } from '@/hooks/useIsMobile'
import { agentSubAgentSessionKey, buildAgentSubAgentTimelineGroups, readSubAgentStatus, type AgentMessageView } from '@/lib/agent-message-view'
import type { ChatMessage, RuleRollChatMessage, SubAgentStatus, UserMessageReference } from '@/lib/api'
import { ContextCopyButton } from './ContextCopyButton'

const ACTION_BTN = 'size-5 border border-transparent bg-transparent text-[var(--nova-text-faint)] shadow-none hover:border-[var(--nova-border)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text-muted)] disabled:cursor-not-allowed disabled:opacity-45 [&_svg]:size-3'

/** Projects one delegated invocation from the parent conversation timeline. */
export function selectSubAgentSessionViews(views: AgentMessageView[], sessionKey: string) {
  return buildAgentSubAgentTimelineGroups(views).find((c) => c.key === sessionKey)?.views
    ?? views.filter((v) => agentSubAgentSessionKey(v) === sessionKey && v.kind !== 'token-usage')
}

export function subAgentSessionKey(message?: Pick<ChatMessage, 'subagent' | 'subagent_session_id' | 'run_id' | 'agent_name' | 'root_agent_name' | 'run_path'> | null) {
  if (!message?.subagent) return ''
  return message.subagent_session_id || [message.run_id || '', message.root_agent_name || '', message.agent_name || '', ...(message.run_path || [])].filter(Boolean).join('/')
}

/** Reads one unambiguous child Run from send or a released task receipt. */
export function taskSubAgentSessionKey(result: string) {
  if (!result.trim()) return ''
  try {
    const parsed = JSON.parse(result) as { results?: Array<{ ref?: { session?: unknown; run?: unknown }; task?: { ref?: { session?: unknown; run?: unknown } } }> }
    const keys = new Set<string>()
    for (const item of parsed.results || []) {
      const ref = item.ref ?? item.task?.ref
      const session = typeof ref?.session === 'string' ? ref.session.trim() : ''
      const run = typeof ref?.run === 'string' ? ref.run.trim() : ''
      if (session && run) keys.add(`${session}/${run}`)
    }
    return keys.size === 1 ? [...keys][0] : ''
  } catch { return '' }
}

export const isSubAgentTimelineMessage = (m: ChatMessage) => Boolean(m.subagent && (m.role === 'assistant' || m.role === 'thinking' || m.role === 'tool_call' || m.role === 'tool_result'))
export const isActiveSubAgentStatus = (s: SubAgentStatus) => s === 'running' || s === 'waiting_input' || s === 'aborting'
export const subAgentStatusTranslationKey = (status: SubAgentStatus | undefined, running: boolean) => `chat.subagent.status.${status ?? (running ? 'running' : 'completed')}`

export function subAgentStatusFromViews(views: AgentMessageView[]): SubAgentStatus | undefined {
  const status = readSubAgentStatus([...views].reverse().find((v) => v.kind === 'subagent-status')?.data.status)
  if (status) return status
  if (views.some((v) => v.kind === 'ask' && v.streaming)) return 'waiting_input'
  return views.some((v) => v.streaming) ? 'running' : undefined
}

/** Status cards never need the child prose or serialized tool arguments/results. */
export function buildSubAgentSummaryMessage(views: AgentMessageView[]): ChatMessage | null {
  const first = views.find((v) => v.metadata.subagent)
  if (!first) return null
  const m = first.metadata
  const id = first.partId || first.messageId
  const sessionKey = subAgentSessionKey(m)
  const subAgentStatus = subAgentStatusFromViews(views)
  return {
    id: sessionKey ? `subagent-summary:${sessionKey}` : id ? `${id}:summary` : 'subagent-summary',
    role: 'assistant', content: '',
    streaming: subAgentStatus ? isActiveSubAgentStatus(subAgentStatus) : views.some((v) => v.streaming || v.status === 'running'),
    created_at: m.created_at, run_id: m.run_id, display_segment_id: m.display_segment_id, agent_cycle: m.agent_cycle,
    agent_kind: m.agent_kind, agent_name: m.agent_name, root_agent_name: m.root_agent_name, run_path: m.run_path,
    subagent: true, subagent_session_id: m.subagent_session_id, subagent_type: m.subagent_type, subagent_status: subAgentStatus,
  }
}

/** Actions target this reply's Run, including unfinished runs without terminal prose. */
export function AgentRunActions({ projectId, runID, showLabels = false, onNavigate }: { projectId?: string; runID: string; showLabels?: boolean; onNavigate?: () => void }) {
  const { t } = useTranslation()
  const trajectory = useTrajectoryNavigation()
  if (!runID) return null
  const cls = showLabels ? 'w-full justify-start gap-2 px-3 text-sm' : ACTION_BTN
  return (
    <>
      <ContextCopyButton key={runID} showLabel={showLabels} content={runID} icon={Hash} label={t('chat.action.copyRunId')} copiedLabel={t('chat.action.runIdCopied')} failedLabel={t('chat.action.copyRunIdFailed')} className={cls} />
      {projectId && trajectory.enabled ? (
        <TooltipIconButton showTooltip={!showLabels} label={t('trajectory.openRun')} tooltipSide="top" tooltipSideOffset={3} className={cls} onClick={() => { onNavigate?.(); trajectory.open({ projectId, runId: runID }) }}>
          <Route />{showLabels ? t('trajectory.openRun') : null}
        </TooltipIconButton>
      ) : null}
    </>
  )
}

export function SentMessageReferences({ references }: { references?: UserMessageReference[] }) {
  const { t } = useTranslation()
  if (!references?.length) return null
  return (
    <div data-testid="sent-message-references" className="mb-1.5 flex max-w-full flex-col gap-1 border-b border-current/10 pb-1.5 text-[11px] leading-4">
      {references.map((ref, i) => {
        const lines = ref.start_line === undefined ? '' : ref.end_line !== undefined && ref.end_line !== ref.start_line ? `:L${ref.start_line}-L${ref.end_line}` : `:L${ref.start_line}`
        return (
          <div key={`${ref.kind}:${ref.id || ref.label}:${i}`} className="flex min-w-0 items-start gap-1.5">
            <span className="shrink-0 rounded bg-black/10 px-1 py-0.5 text-[10px] opacity-75 dark:bg-white/10">{t(`chat.reference.${ref.kind}`)}</span>
            <span className="min-w-0 break-words">
              <span className="font-medium">{ref.label}{lines}</span>
              {ref.detail && <span className="ml-1 opacity-75">— {ref.detail}</span>}
            </span>
          </div>
        )
      })}
    </div>
  )
}

export function RuleRollBlock({ message }: { message: RuleRollChatMessage }) {
  const { t } = useTranslation()
  const roll = message.rule_roll
  if (!roll) return null
  const fmt = (v: number) => (!Number.isFinite(v) ? '-' : Number.isInteger(v) ? String(v) : v.toFixed(1))
  const signed = (v: number) => (!Number.isFinite(v) ? '-' : v > 0 ? `+${fmt(v)}` : fmt(v))
  const outcomeCls = roll.outcome?.includes('success') ? 'text-[var(--nova-success)]' : roll.outcome?.includes('failure') ? 'text-[var(--nova-danger)]' : 'text-[var(--nova-text-muted)]'
  const cost = roll.cost || roll.stakes || ''
  return (
    <div className="flex justify-start">
      <div className="w-full rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2 text-xs shadow-[var(--nova-shadow)]">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <Dice5 className="h-4 w-4 shrink-0 text-[var(--nova-text-faint)]" />
          <span className="min-w-0 truncate font-semibold text-[var(--nova-text)]">{roll.label || t('snapshot.ruleRoll.title')}</span>
          <span className="rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-muted)]">{roll.difficulty || t('snapshot.noRecord')}</span>
          <span className="rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-muted)]">{[roll.dice, roll.roll_mode].filter(Boolean).join(' ') || t('snapshot.noRecord')}</span>
          {roll.outcome && <span className={`ml-auto shrink-0 font-semibold ${outcomeCls}`}>{roll.outcome}</span>}
        </div>
        <div className="mt-1.5 flex flex-wrap gap-x-3 gap-y-1 text-[11px] text-[var(--nova-text-muted)]">
          <span>{t('snapshot.field.rolls')}: {roll.rolls?.length ? roll.rolls.join(', ') : '-'}</span>
          {Number.isFinite(roll.kept_roll) && <span>{t('snapshot.field.kept_roll')}: {fmt(roll.kept_roll!)}</span>}
          {Number.isFinite(roll.bonus_total) && <span>{t('snapshot.field.bonus_total')}: {signed(roll.bonus_total!)}</span>}
          {(Number.isFinite(roll.total) || Number.isFinite(roll.target)) && <span>{t('snapshot.ruleRoll.totalTarget', { total: Number.isFinite(roll.total) ? fmt(roll.total!) : '-', target: Number.isFinite(roll.target) ? fmt(roll.target!) : '-' })}</span>}
          {Number.isFinite(roll.base_target) && <span>{t('snapshot.field.base_target')}: {fmt(roll.base_target || 0)}</span>}
        </div>
        {roll.result && <div className="mt-1.5 text-[var(--nova-text)]">{roll.result}</div>}
        {cost && <div className="mt-1 text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('snapshot.ruleRoll.cost')}: {cost}</div>}
        {roll.state_changes?.length ? (
          <div className="mt-1 flex flex-wrap gap-1">
            {roll.state_changes.map((c, i) => (
              <span key={`${c.actor_id}:${c.field_id}:${i}`} className="rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-muted)]">
                {c.actor_id} / {c.field_id} {signed(c.change)}
              </span>
            ))}
          </div>
        ) : null}
      </div>
    </div>
  )
}

export function MessageInlineMeta({ projectId, message, content, align, reserveSpace = false, hideActions = false, onEdit, editLabelKey = 'chat.action.editTurn', onCreateBranch, onReadAloud, onGenerateInteractiveImage, generatingInteractiveImage = false, interactiveImageGenerationDisabled = false, onRegenerate, onSwitchVersion, versionIndex = -1, versionCount = 0 }: {
  projectId?: string; message: ChatMessage; content: string; align: 'left' | 'right'; reserveSpace?: boolean; hideActions?: boolean
  onEdit?: (message: ChatMessage) => void; editLabelKey?: 'chat.action.editTurn' | 'chat.action.editAssistantReply'
  onCreateBranch?: (message: ChatMessage) => void; onReadAloud?: (message: ChatMessage) => void; onGenerateInteractiveImage?: (message: ChatMessage) => void
  generatingInteractiveImage?: boolean; interactiveImageGenerationDisabled?: boolean; onRegenerate?: (message: ChatMessage) => void
  onSwitchVersion?: (message: ChatMessage, direction: -1 | 1) => void; versionIndex?: number; versionCount?: number
}) {
  const { t } = useTranslation()
  const [copied, setCopied] = useState(false)
  const isMobile = useIsMobile()
  const [actionsOpen, setActionsOpen] = useState(false)
  const formatted = formatMessageHoverTime(message.created_at)
  const runID = message.run_id?.trim()
  const canSwitchVersion = Boolean(onSwitchVersion && versionCount > 1 && versionIndex >= 0)
  const hasRunActions = !hideActions && Boolean(runID && (message.role === 'assistant' || message.role === 'error'))
  const hasMessageAction = hasRunActions || (!hideActions && Boolean(onReadAloud || onEdit || onCreateBranch || onGenerateInteractiveImage || onRegenerate || canSwitchVersion))
  const showCopyAction = !hideActions && Boolean(content.trim())
  const metaTooltip = { tooltipSide: 'top' as const, tooltipSideOffset: 3, useTooltipProvider: false }

  if (!formatted && !showCopyAction && !hasMessageAction) {
    return reserveSpace ? <div className={`nova-message-meta nova-message-meta-${align} nova-message-meta-spacer`} aria-hidden="true"><span /></div> : null
  }

  const handleCopy = () => { setCopied(true); window.setTimeout(() => setCopied(false), 1200); void copyText(content) }
  const imageLabel = t(message.role === 'assistant' && (message.interactive_images?.length || message.interactive_image) ? 'chat.interactiveImage.regenerate' : 'chat.action.generateInteractiveImage')
  const actionDefs = [
    ...(onEdit ? [{ key: 'edit', label: t(editLabelKey), icon: Pencil, run: () => onEdit(message) }] : []),
    ...(onReadAloud ? [{ key: 'read', label: t('speech.read'), icon: Volume2, run: () => onReadAloud(message) }] : []),
    ...(onCreateBranch ? [{ key: 'branch', label: t('chat.action.createBranch'), icon: GitBranch, run: () => onCreateBranch(message) }] : []),
    ...(onGenerateInteractiveImage ? [{ key: 'image', label: imageLabel, icon: generatingInteractiveImage ? Loader2 : ImagePlus, spin: generatingInteractiveImage, disabled: interactiveImageGenerationDisabled, run: () => onGenerateInteractiveImage(message) }] : []),
    ...(onRegenerate ? [{ key: 'regen', label: t('chat.action.regenerateTurn'), icon: RefreshCw, run: () => onRegenerate(message) }] : []),
  ]

  if (isMobile) {
    const mobileActions = [
      ...actionDefs,
      ...(canSwitchVersion && onSwitchVersion ? [
        { key: 'prev', label: t('chat.action.prevVersion'), icon: ChevronLeft, disabled: versionIndex <= 0, run: () => onSwitchVersion(message, -1) },
        { key: 'next', label: t('chat.action.nextVersion'), icon: ChevronRight, disabled: versionIndex >= versionCount - 1, run: () => onSwitchVersion(message, 1) },
      ] : []),
    ]
    return (
      <div className={`nova-message-meta nova-message-meta-${align}`} aria-label={formatted}>
        {formatted && <time className="nova-message-time mr-auto" dateTime={message.created_at}>{formatted}</time>}
        {canSwitchVersion && <span className="text-xs tabular-nums">{versionIndex + 1}/{versionCount}</span>}
        {showCopyAction && <Button variant="ghost" size="icon" aria-label={t(copied ? 'chat.action.copyMessageDone' : 'chat.action.copyMessage')} onClick={handleCopy}>{copied ? <Check /> : <Copy />}</Button>}
        {hasMessageAction && (
          <Popover open={actionsOpen} onOpenChange={setActionsOpen}>
            <PopoverTrigger asChild><Button variant="ghost" size="icon" aria-label={t('chat.action.more')}><MoreHorizontal /></Button></PopoverTrigger>
            <PopoverContent side="top" align={align === 'right' ? 'end' : 'start'} className="flex w-72 flex-col gap-1 p-2" aria-label={t('chat.action.more')}>
              {mobileActions.map(({ key, label, icon: Icon, disabled, run }) => (
                <Button key={key} variant="ghost" className="w-full justify-start gap-2 whitespace-normal text-left" disabled={disabled} onClick={() => { setActionsOpen(false); run() }}><Icon />{label}</Button>
              ))}
              {hasRunActions && runID && <AgentRunActions projectId={projectId} runID={runID} showLabels onNavigate={() => setActionsOpen(false)} />}
            </PopoverContent>
          </Popover>
        )}
      </div>
    )
  }

  return (
    <TooltipProvider delayDuration={DEFAULT_TOOLTIP_DELAY_MS} skipDelayDuration={DEFAULT_TOOLTIP_SKIP_DELAY_MS} disableHoverableContent>
      <div className={`nova-message-meta nova-message-meta-${align}`} aria-label={formatted}>
        {showCopyAction && (
          <TooltipIconButton label={t(copied ? 'chat.action.copyMessageDone' : 'chat.action.copyMessage')} {...metaTooltip} className={ACTION_BTN} onClick={(e) => { e.stopPropagation(); handleCopy() }}>
            {copied ? <Check /> : <Copy />}
          </TooltipIconButton>
        )}
        {hasRunActions && runID && <AgentRunActions projectId={projectId} runID={runID} />}
        {actionDefs.map(({ key, label, icon: Icon, spin, disabled, run }) => (
          <TooltipIconButton key={key} label={label} {...metaTooltip} className={ACTION_BTN} disabled={disabled} onClick={(e) => { e.stopPropagation(); run() }}>
            <Icon className={spin ? 'animate-spin' : undefined} />
          </TooltipIconButton>
        ))}
        {canSwitchVersion && onSwitchVersion && (
          <>
            <TooltipIconButton label={t('chat.action.prevVersion')} {...metaTooltip} className={ACTION_BTN} disabled={versionIndex <= 0} onClick={(e) => { e.stopPropagation(); onSwitchVersion(message, -1) }}><ChevronLeft /></TooltipIconButton>
            <span className="min-w-7 text-center font-mono text-[10px] leading-5 text-[var(--nova-text-faint)]">{versionIndex + 1}/{versionCount}</span>
            <TooltipIconButton label={t('chat.action.nextVersion')} {...metaTooltip} className={ACTION_BTN} disabled={versionIndex >= versionCount - 1} onClick={(e) => { e.stopPropagation(); onSwitchVersion(message, 1) }}><ChevronRight /></TooltipIconButton>
          </>
        )}
        {formatted && <time className="nova-message-time" dateTime={message.created_at}>{formatted}</time>}
      </div>
    </TooltipProvider>
  )
}

function formatMessageHoverTime(value?: string) {
  if (!value) return ''
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return ''
  const pad = (n: number) => n.toString().padStart(2, '0')
  const time = `${pad(d.getHours())}:${pad(d.getMinutes())}`
  const now = new Date()
  return d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate()
    ? time : `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${time}`
}

async function copyText(content: string) {
  if (navigator.clipboard?.writeText) { try { await navigator.clipboard.writeText(content); return true } catch { /* fallback below */ } }
  const ta = Object.assign(document.createElement('textarea'), { value: content })
  ta.setAttribute('readonly', 'true')
  Object.assign(ta.style, { position: 'fixed', left: '-9999px', top: '0' })
  document.body.appendChild(ta); ta.select()
  try { return document.execCommand('copy') } finally { document.body.removeChild(ta) }
}

export function SubAgentSessionCard({ message, onOpen, active }: { message: ChatMessage; onOpen?: (message: ChatMessage) => void; active?: boolean }) {
  const { t } = useTranslation()
  const name = message.agent_name || message.subagent_type || t('chat.subagent.label')
  const cardContent = (
    <>
      <span className="flex h-6 w-6 shrink-0 items-center justify-center rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]"><Bot className="h-3.5 w-3.5" /></span>
      <span className="min-w-0 flex-1">
        <span className="block truncate font-medium text-[var(--nova-text)]">{t('chat.subagent.outputFrom', { name })}</span>
        <span className="mt-0.5 block truncate text-[11px] text-[var(--nova-text-faint)]">{t(subAgentStatusTranslationKey(message.subagent_status, message.streaming === true))}</span>
      </span>
      {onOpen && <span className="shrink-0 rounded border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-muted)]">{t('chat.subagent.openSession')}</span>}
    </>
  )
  const cls = 'flex min-h-10 w-full min-w-0 items-center gap-2 px-3 py-2 text-left'
  return (
    <div className="flex justify-start">
      <div className={`w-full overflow-hidden rounded-lg border bg-[var(--nova-surface)] text-xs shadow-[var(--nova-shadow)] ${active ? 'border-[var(--nova-accent)] ring-1 ring-[var(--nova-accent)]/40' : 'border-[var(--nova-border)]'}`}>
        {onOpen ? <button type="button" className={cls} onClick={() => onOpen(message)} aria-label={t('chat.subagent.outputFrom', { name })}>{cardContent}</button> : <div className={cls}>{cardContent}</div>}
      </div>
    </div>
  )
}
