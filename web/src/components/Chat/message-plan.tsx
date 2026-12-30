import { useEffect, useState, type ReactNode } from 'react'
import { CheckCircle2, ChevronDown, Circle, CircleDot, ClipboardCheck, ListTodo, Loader2, Pencil, RefreshCw, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader } from '@/components/ui/card'
import { Collapsible, CollapsibleContent } from '@/components/ui/collapsible'
import type { ChatMessage, ChatPlanAction, ContextCompactionChatMessage, ProposedPlanChatMessage, TodoChatMessage, ToolCallChatMessage } from '@/lib/api'
import { parsePartialJson } from '@/lib/partial-json'
import { planDisplayContent } from '@/lib/plan-mode'
import { ToolInspectorButton } from './ToolInspector'
import { useVirtualizedMessageState } from './VirtualizedMessageState'
import { MarkdownContent } from './message-content'
import { stripToolResultMetadata } from './message-tool'

const PLAN_ACTION_KEYS: Record<ChatPlanAction, string> = {
  approved: 'chat.plan.approvedStatus',
  continue: 'chat.plan.continueStatus',
  exited: 'chat.plan.exitedStatus',
}

export function ContextCompactionBlock({ message }: { message: ContextCompactionChatMessage }) {
  const { t } = useTranslation()
  const status = message.status || 'running'
  const isRunning = status === 'running'
  const summary = (message.content || '').trim()
  const [expanded, setExpanded] = useVirtualizedMessageState('compaction-expanded', false)
  const collapsible = summary.length > 220 || summary.split('\n').length > 4

  return (
    <div className="flex justify-start">
      <div className="w-full overflow-hidden rounded-lg border border-[var(--nova-border)] bg-[var(--nova-surface)] text-xs shadow-[var(--nova-shadow)] backdrop-blur">
        <div className="flex min-w-0 items-start gap-2 px-3 py-2.5">
          <span className="mt-0.5 flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]" aria-label={t(`chat.contextCompaction.status.${status}`)}>
            {isRunning ? <RefreshCw className="h-3.5 w-3.5 animate-spin" /> : status === 'success' ? <CheckCircle2 className="h-3.5 w-3.5 text-[var(--nova-accent-green)]" /> : <Circle className="h-3.5 w-3.5 text-[var(--nova-danger)]" />}
          </span>
          <div className="min-w-0 flex-1">
            <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
              <span className="font-medium text-[var(--nova-text)]">{t('chat.contextCompaction.title')}</span>
              <span className={`rounded-full border px-1.5 py-0.5 text-[10px] ${status === 'error' ? 'border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] text-[var(--nova-danger)]' : 'border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]'}`}>{t(`chat.contextCompaction.status.${status}`)}</span>
              {message.revision ? <span className="font-mono text-[10px] text-[var(--nova-text-faint)]">{t('chat.contextCompaction.revision', { revision: message.revision })}</span> : null}
              {message.attempt && message.attempt > 1 ? <span className="font-mono text-[10px] text-[var(--nova-text-faint)]">{t('chat.contextCompaction.attempt', { count: message.attempt })}</span> : null}
            </div>
            <div className="mt-1 flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-[11px] text-[var(--nova-text-faint)]"><span>{t(`chat.contextCompaction.phase.${message.phase || 'pre_run'}`)}</span></div>
          </div>
        </div>
        <div
          data-testid="context-compaction-summary"
          className={`min-w-0 max-w-full border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2.5 text-[11px] leading-relaxed text-[var(--nova-text-muted)] whitespace-pre-wrap [overflow-wrap:anywhere] ${collapsible && !expanded ? 'line-clamp-5' : ''}`}
        >
          {summary || (message.runtime_managed
            ? t(isRunning ? 'chat.contextCompaction.runtimeRunning' : status === 'success' ? 'chat.contextCompaction.runtimeCompleted' : 'chat.contextCompaction.runtimeFailed')
            : t(isRunning ? 'chat.contextCompaction.waiting' : 'chat.contextCompaction.empty'))}
        </div>
        {collapsible ? (
          <div className="flex justify-end border-t border-[var(--nova-border)] px-2 py-1">
            <button
              type="button"
              aria-expanded={expanded}
              onClick={() => setExpanded((current) => !current)}
              className="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-medium text-[var(--nova-text-muted)] transition-colors hover:bg-[var(--nova-surface-2)] hover:text-[var(--nova-text)] focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-[var(--nova-ring)]"
            >
              <ChevronDown className={`h-3 w-3 transition-transform ${expanded ? 'rotate-180' : ''}`} />
              {t(expanded ? 'chat.contextCompaction.collapse' : 'chat.contextCompaction.expand')}
            </button>
          </div>
        ) : null}
      </div>
    </div>
  )
}

export function ProposedPlanBlock({ projectId, message, highlightDialogue, onApprove, onContinue, onExit, onLayoutChange }: {
  projectId: string; message: ProposedPlanChatMessage; highlightDialogue?: boolean
  onApprove?: (message: ChatMessage) => void; onContinue?: (message: ChatMessage) => void; onExit?: () => void; onLayoutChange?: () => void
}) {
  const { t } = useTranslation()
  const [localAction, setLocalAction] = useVirtualizedMessageState<ChatPlanAction | undefined>('plan-action', message.plan_action)
  const planAction = message.plan_action || localAction
  useEffect(() => { if (message.plan_action) setLocalAction(message.plan_action) }, [message.plan_action, setLocalAction])

  const pending = message.status === 'running' && !(message.content || '').trim()
  const trigger = (action: ChatPlanAction, callback?: () => void) => { setLocalAction(action); onLayoutChange?.(); callback?.() }

  return (
    <PlanShell icon={pending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <ClipboardCheck className="h-3.5 w-3.5" />} title={t('chat.plan.proposalTitle')} badge={t(pending ? 'chat.plan.generatingBadge' : 'chat.plan.proposalBadge')}>
      {pending ? (
        <PlanPendingBlock text={t('chat.plan.generatingProposal')} preview={message.thinking_preview} />
      ) : (
        <div className="flex max-h-[min(680px,calc(100vh-220px))] min-h-0 flex-col">
          <div className="chat-agent-message min-h-0 flex-1 overflow-y-auto overscroll-contain pr-1 text-sm leading-6 text-[var(--nova-text)] [scrollbar-gutter:stable]">
            <MarkdownContent content={planDisplayContent(message.content || '')} highlightDialogue={highlightDialogue === true} projectId={projectId} streaming={message.streaming === true} />
          </div>
          {planAction ? (
            <div className="mt-3 flex shrink-0 items-center gap-2 border-t border-[var(--nova-border)] bg-[var(--nova-surface)] pt-3 text-xs text-[var(--nova-text-muted)]">
              <CheckCircle2 className="h-3.5 w-3.5 text-[var(--nova-accent)]" /><span>{t(PLAN_ACTION_KEYS[planAction])}</span>
            </div>
          ) : (
            <div className="mt-3 flex shrink-0 flex-wrap justify-end gap-2 border-t border-[var(--nova-border)] bg-[var(--nova-surface)] pt-3">
              <Button type="button" size="xs" variant="outline" className="gap-1.5" onClick={() => trigger('continue', () => onContinue?.(message))}><Pencil className="h-3.5 w-3.5" />{t('chat.plan.continueDiscussion')}</Button>
              <Button type="button" size="xs" variant="outline" className="gap-1.5" onClick={() => trigger('exited', onExit)}><X className="h-3.5 w-3.5" />{t('chat.plan.exit')}</Button>
              <Button type="button" size="xs" className="gap-1.5" onClick={() => trigger('approved', () => onApprove?.(message))}><CheckCircle2 className="h-3.5 w-3.5" />{t('chat.plan.approve')}</Button>
            </div>
          )}
        </div>
      )}
    </PlanShell>
  )
}

function PlanPendingBlock({ text, preview }: { text: string; preview?: string }) {
  const { t } = useTranslation()
  const [visiblePreview, setVisiblePreview] = useState(preview || '')
  useEffect(() => {
    setVisiblePreview(preview || '')
    if (!preview) return undefined
    const timer = window.setTimeout(() => setVisiblePreview((c) => (c === preview ? '' : c)), 3500)
    return () => window.clearTimeout(timer)
  }, [preview])
  return (
    <div className="rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2.5 text-xs text-[var(--nova-text-muted)]">
      <div className="flex items-center gap-2"><span className="inline-block h-2 w-2 animate-pulse rounded-full bg-[var(--nova-text-muted)]" /><span>{text}</span></div>
      {visiblePreview && <div className="mt-1 flex min-w-0 items-center gap-1 text-[11px] text-[var(--nova-text-faint)]"><span className="shrink-0">{t('chat.plan.thinkingPreviewLabel')}</span><span className="min-w-0 truncate">{visiblePreview}</span></div>}
    </div>
  )
}

function PlanShell({ icon, title, badge, children }: { icon: ReactNode; title: string; badge?: string; children: ReactNode }) {
  return (
    <div className="flex justify-start">
      <Collapsible asChild defaultOpen data-slot="plan">
        <Card className="w-full overflow-hidden rounded-lg border border-[var(--nova-border)] bg-[var(--nova-surface)] text-xs shadow-[var(--nova-shadow)] backdrop-blur">
          <CardHeader data-slot="plan-header" className="flex flex-row items-center justify-between gap-2 border-b border-[var(--nova-border)] px-3 py-2.5">
            <span className="flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]">{icon}</span>
            <span className="min-w-0 flex-1 text-sm font-medium text-[var(--nova-text)]">{title}</span>
            {badge && <span className="rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-faint)]">{badge}</span>}
          </CardHeader>
          <CollapsibleContent asChild><CardContent data-slot="plan-content" className="px-3 py-3">{children}</CardContent></CollapsibleContent>
        </Card>
      </Collapsible>
    </div>
  )
}

type RawTodo = { id?: string; text?: string; status?: string; delete?: boolean }

function toTodoItems(raw?: RawTodo[]) {
  return (raw || [])
    .filter((m): m is RawTodo & { text: string } => Boolean(m && typeof m === 'object' && !m.delete && typeof m.text === 'string' && m.text.trim() !== ''))
    .map((m) => ({ id: m.id, step: m.text, status: m.status || 'pending' }))
}

/** Tolerates partial streamed arguments, then trusts the structured final result. */
export function TodoListBlock({ message }: { message: ToolCallChatMessage | TodoChatMessage }) {
  const { t } = useTranslation()
  const tool = message.role === 'tool_call' ? message : null
  const status = tool ? tool.status || 'running' : 'success'
  let todos: Array<{ id?: string; step: string; status: string }> | null = null
  if (status === 'success') {
    const raw = tool ? stripToolResultMetadata(tool.result || '') : message.content || ''
    if (raw) {
      try {
        const data = JSON.parse(raw) as { schema?: string; items?: RawTodo[] }
        if (data.schema === 'agent.todo.v1' && Array.isArray(data.items)) todos = toTodoItems(data.items)
      } catch { /* ignore non-JSON */ }
    }
  }
  if (!todos) {
    const trimmed = (tool?.args || '').trim()
    const parsed = trimmed ? parsePartialJson(trimmed) as { items?: RawTodo[]; mutations?: RawTodo[] } | undefined : undefined
    todos = parsed && typeof parsed === 'object' ? toTodoItems(Array.isArray(parsed.items) ? parsed.items : Array.isArray(parsed.mutations) ? parsed.mutations : undefined) : []
  }
  const completed = todos.filter((item) => item.status === 'completed').length
  const headline = todos.find((item) => item.status === 'in_progress')?.step || t(status === 'success' ? 'chat.todo.updated' : 'chat.todo.updating')

  return (
    <div className="flex justify-start">
      <div className="w-full overflow-hidden rounded-lg border border-[var(--nova-border)] bg-[var(--nova-surface)] text-xs shadow-[var(--nova-shadow)] backdrop-blur">
        <div className="flex min-h-10 min-w-0 items-center gap-2 px-3 py-2 transition-colors hover:bg-[var(--nova-hover)]">
          <span className="flex h-6 w-6 shrink-0 items-center justify-center rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]"><ListTodo className="h-3.5 w-3.5" /></span>
          <span className="shrink-0 font-medium text-[var(--nova-text)]">{t('chat.todo.list')}</span>
          {todos.length > 0 && <span className="shrink-0 rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 font-mono text-[11px] text-[var(--nova-text-faint)]">{completed}/{todos.length}</span>}
          <span className="min-w-0 flex-1 truncate text-[var(--nova-text-faint)]">{headline}</span>
          {tool && <ToolInspectorButton />}
        </div>
        {todos.length > 0 ? (
          <ul className="grid gap-1 border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2.5">
            {todos.map((todo, i) => {
              const done = todo.status === 'completed'
              const active = todo.status === 'in_progress'
              return (
                <li key={i} className={`flex items-start gap-2 rounded-md px-2 py-1.5 leading-5 ${active ? 'border border-[var(--nova-border)] bg-[var(--nova-hover)]' : ''}`}>
                  {done ? <CheckCircle2 className="mt-0.5 h-3.5 w-3.5 shrink-0 text-[var(--nova-accent-green)]" />
                    : active ? <CircleDot className="mt-0.5 h-3.5 w-3.5 shrink-0 animate-pulse text-[var(--nova-text)]" />
                      : <Circle className="mt-0.5 h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />}
                  <span className={done ? 'text-[var(--nova-text-faint)] line-through' : active ? 'text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)]'}>{todo.step}</span>
                </li>
              )
            })}
          </ul>
        ) : (
          <div className="border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2.5 text-[var(--nova-text-faint)]">{t(status === 'running' ? 'chat.todo.parsing' : 'chat.todo.empty')}</div>
        )}
      </div>
    </div>
  )
}
