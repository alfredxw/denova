import { useState, type ReactNode } from 'react'
import { AlertCircle, ChevronDown, ChevronRight, Loader2, ScrollText, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import type { ContextAnalysis, ContextAnalysisCompaction, ContextAnalysisPart } from '@/lib/api'
import { cn } from '@/lib/utils'
import { ContextCopyButton, focusDialogContentOnOpen } from './ContextCopyButton'

export const CONTEXT_ANALYSIS_SIMULATED_MESSAGE = '[Denova context analysis probe]'

const fmt = (value: number) => new Intl.NumberFormat().format(value)
const isCompactionPart = (p: ContextAnalysisPart) => p.source === '上下文压缩' || p.content.includes('[Denova Context Compaction]') || p.content.includes('[Nova Context Compaction]')
const isStandalonePart = (p: ContextAnalysisPart) => isCompactionPart(p) || p.source === '稳定作品上下文' || p.source === '稳定上下文' || Boolean(p.id?.startsWith('director_instruction_part_'))
const formatMessageCopy = (p: ContextAnalysisPart) => { const role = p.role || p.kind || 'message'; return `[${p.tool_name ? `${role}:${p.tool_name}` : role}]\n${p.content}` }
const compactionMeta = (t: ReturnType<typeof useTranslation>['t'], c: ContextAnalysisCompaction) =>
  t('chat.contextAnalysis.compactionMeta', { source: t('chat.contextAnalysis.sourceMessages', { count: c.source_message_count ?? 0 }), before: fmt(c.tokens_before ?? 0), after: fmt(c.tokens_after ?? 0) })

interface MessageGroup { id: string; title: string; source: string; parts: ContextAnalysisPart[]; messages: ContextAnalysisPart[]; bytes: number; tokens: number }

export function ContextAnalysisDialog({ open, loading, error, analysis, onOpenChange, onRemoveCompaction, title, description }: {
  open: boolean; loading: boolean; error: string | null; analysis: ContextAnalysis | null
  onOpenChange: (open: boolean) => void; onRemoveCompaction?: () => void | Promise<void>; title?: string; description?: string
}) {
  const { t } = useTranslation()
  const [removing, setRemoving] = useState(false)
  const [removeError, setRemoveError] = useState<string | null>(null)
  const groups = analysis ? buildFinalMessageGroups(analysis.context_messages, t) : []
  const fullCopy = analysis ? [...(analysis.system_prompt.trim() ? [`[system]\n${analysis.system_prompt}`] : []), ...analysis.context_messages.map(formatMessageCopy)].join('\n\n') : ''
  const copyLabels = { copiedLabel: t('chat.contextAnalysis.copied'), failedLabel: t('chat.contextAnalysis.copyFailed') }

  const handleRemove = async () => {
    if (!onRemoveCompaction || removing) return
    setRemoving(true); setRemoveError(null)
    try { await onRemoveCompaction() } catch (e) { setRemoveError(t('chat.contextAnalysis.removeCompactionFailed', { error: (e as Error).message })) } finally { setRemoving(false) }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent tabIndex={-1} onOpenAutoFocus={focusDialogContentOnOpen} className="flex max-h-[86vh] max-w-5xl flex-col gap-0 overflow-hidden border-[var(--nova-border)] bg-[var(--nova-bg)] p-0 text-[var(--nova-text)]">
        <DialogHeader className="border-b border-[var(--nova-border)] px-4 py-3 pr-10">
          <div className="flex items-center justify-between gap-3">
            <DialogTitle className="flex min-w-0 items-center gap-2 text-sm"><ScrollText className="h-4 w-4 shrink-0 text-[var(--nova-text-muted)]" /><span className="truncate">{title || t('chat.contextAnalysis.title')}</span></DialogTitle>
            {analysis && !loading && !error && <ContextCopyButton content={fullCopy} label={t('chat.contextAnalysis.copyAll')} {...copyLabels} showLabel />}
          </div>
          <DialogDescription className="text-xs text-[var(--nova-text-faint)]">{description || t('chat.contextAnalysis.description')}</DialogDescription>
        </DialogHeader>
        <div className="min-h-0 flex-1 overflow-y-auto px-4 py-3">
          {loading ? (
            <div className="flex min-h-44 items-center justify-center gap-2 text-xs text-[var(--nova-text-muted)]"><Loader2 className="h-4 w-4 animate-spin" />{t('chat.contextAnalysis.loading')}</div>
          ) : error ? (
            <div className="flex min-h-32 items-center gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-3 py-2 text-xs text-[var(--nova-danger)]"><AlertCircle className="h-4 w-4 shrink-0" />{error}</div>
          ) : analysis ? (
            <div className="flex flex-col gap-4">
              <div className="grid gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-2 text-[11px] sm:grid-cols-5">
                {[
                  [t('chat.contextAnalysis.tokenEstimate'), fmt(analysis.projected_token_estimate ?? analysis.token_estimate ?? 0)],
                  [t('chat.contextAnalysis.contextWindow'), analysis.context_window_tokens ? fmt(analysis.context_window_tokens) : t('common.notSet')],
                  [t('chat.contextAnalysis.contextUsage'), analysis.context_window_tokens ? `${analysis.context_usage_ratio ? Math.round(analysis.context_usage_ratio * 100) : 0}%` : t('common.notSet')],
                  [t('chat.contextAnalysis.compaction'), analysis.compaction_active ? t('chat.contextAnalysis.compactionActive', { revision: analysis.compaction_revision ?? 0 }) : t('chat.contextAnalysis.compactionInactive')],
                  [t('chat.contextAnalysis.wouldCompact'), analysis.would_compact ? t('common.yes') : t('common.no')],
                ].map(([label, value]) => (
                  <div key={label} className="min-w-0"><div className="truncate text-[var(--nova-text-faint)]">{label}</div><div className="mt-0.5 truncate font-medium text-[var(--nova-text)]">{value}</div></div>
                ))}
              </div>
              {analysis.compaction?.removable && onRemoveCompaction && (
                <div className="flex flex-wrap items-center justify-end gap-2">
                  {removeError && <span role="alert" className="min-w-0 break-words text-xs text-destructive">{removeError}</span>}
                  <button type="button" disabled={removing} aria-label={t('chat.contextAnalysis.removeCompaction')} onClick={handleRemove} className="nova-nav-item inline-flex h-7 shrink-0 items-center gap-1 rounded border border-border bg-background px-2 text-[11px] text-muted-foreground disabled:cursor-not-allowed disabled:opacity-50">
                    {removing ? <Loader2 className="size-3.5 animate-spin" /> : <Trash2 className="size-3.5" />}
                    {t(removing ? 'chat.contextAnalysis.removingCompaction' : 'chat.contextAnalysis.removeCompaction')}
                  </button>
                </div>
              )}
              <section className="flex flex-col gap-2">
                <div className="flex items-center justify-between gap-3">
                  <h3 className="text-xs font-medium text-[var(--nova-text)]">{t('chat.contextAnalysis.systemPrompt')}</h3>
                  <div className="flex items-center gap-1">
                    {analysis.system_prompt && <ContextCopyButton content={analysis.system_prompt} label={t('chat.contextAnalysis.copySection')} {...copyLabels} />}
                    <span className="text-[11px] text-[var(--nova-text-faint)]">{t('chat.contextAnalysis.partCount', { count: analysis.system_prompt_parts.length })}</span>
                  </div>
                </div>
                <div className="flex flex-col gap-2">
                  {analysis.system_prompt_parts.length
                    ? analysis.system_prompt_parts.map((part, i) => <ContextPartItem key={`${part.id || part.title}:${i}`} part={part} showRole={false} />)
                    : <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-xs text-[var(--nova-text-faint)]">{t('chat.contextAnalysis.noParts')}</div>}
                </div>
              </section>
              <section className="flex flex-col gap-2">
                <div className="flex items-center justify-between gap-3">
                  <h3 className="text-xs font-medium text-[var(--nova-text)]">{t('chat.contextAnalysis.finalMessages')}</h3>
                  <span className="text-[11px] text-[var(--nova-text-faint)]">{t('chat.contextAnalysis.groupCount', { count: groups.length, parts: groups.reduce((s, g) => s + g.parts.length, 0) })}</span>
                </div>
                <div className="flex flex-col gap-2">
                  {groups.length ? groups.map((group) => {
                    const groupComp = group.parts.some(isCompactionPart) ? analysis.compaction : undefined
                    const groupCopy = group.messages.length === 1 ? group.messages[0].content : group.messages.map(formatMessageCopy).join('\n\n')
                    if (group.parts.length === 1 && !group.messages.some((m) => m.parts?.length)) {
                      return <ContextPartItem key={group.id} part={group.parts[0]} showRole showKind copyContent={groupCopy} copyLabel={t('chat.contextAnalysis.copyGroup')} compaction={groupComp} />
                    }
                    const cMeta = groupComp ? compactionMeta(t, groupComp) : ''
                    return (
                      <DisclosureFrame
                        key={group.id} title={group.title}
                        meta={`${group.source} · ${t('chat.contextAnalysis.groupPartCount', { count: group.parts.length })}${cMeta ? ` · ${cMeta}` : ''}`}
                        size={<span className="shrink-0 text-[10px] text-muted-foreground">{t('chat.contextAnalysis.partSize', { tokens: fmt(group.tokens), bytes: fmt(group.bytes) })}</span>}
                        action={<div className="flex shrink-0 items-center gap-1"><ContextCopyButton content={groupCopy} label={t('chat.contextAnalysis.copyGroup')} {...copyLabels} /></div>}
                        contentClassName="px-3 py-2"
                      >
                        <div className="flex flex-col gap-2 border-l border-border pl-3">
                          {group.parts.map((part, i) => <ContextPartItem key={`${part.id || part.title}:${i}`} part={part} variant="inline" defaultOpen showRole showKind />)}
                        </div>
                      </DisclosureFrame>
                    )
                  }) : <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-xs text-[var(--nova-text-faint)]">{t('chat.contextAnalysis.noParts')}</div>}
                </div>
              </section>
            </div>
          ) : <div className="min-h-32 text-xs text-[var(--nova-text-faint)]">{t('chat.contextAnalysis.empty')}</div>}
        </div>
      </DialogContent>
    </Dialog>
  )
}

function DisclosureFrame({ title, meta, size, action, children, defaultOpen = false, variant = 'card', contentClassName }: {
  title: ReactNode; meta?: ReactNode; size?: ReactNode; action?: ReactNode; children: ReactNode; defaultOpen?: boolean; variant?: 'card' | 'inline'; contentClassName?: string
}) {
  const [open, setOpen] = useState(defaultOpen)
  return (
    <Collapsible open={open} onOpenChange={setOpen} className={cn(variant === 'card' && 'rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)]')}>
      <div className={cn('flex items-center gap-2', variant === 'card' && 'px-3 py-2')}>
        <CollapsibleTrigger asChild>
          <button type="button" className={cn('flex min-w-0 flex-1 items-center gap-2 text-left', variant === 'inline' && 'rounded-[6px] px-2 py-1.5 hover:bg-[var(--nova-hover)]')}>
            {open ? <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" /> : <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" />}
            <span className="min-w-0 flex-1">
              <span className="block truncate text-[11px] font-medium text-foreground">{title}</span>
              {meta && <span className="block truncate text-[10px] text-muted-foreground">{meta}</span>}
            </span>
            {variant === 'inline' && size}
          </button>
        </CollapsibleTrigger>
        {action}
        {variant === 'card' && size}
      </div>
      <CollapsibleContent className={cn(variant === 'card' && 'border-t border-border', contentClassName)}>{children}</CollapsibleContent>
    </Collapsible>
  )
}

function ContextPartItem({ part, showRole, showKind = false, copyContent, copyLabel, compaction, variant = 'card', defaultOpen = false }: {
  part: ContextAnalysisPart; showRole: boolean; showKind?: boolean; copyContent?: string; copyLabel?: string; compaction?: ContextAnalysisCompaction; variant?: 'card' | 'inline'; defaultOpen?: boolean
}) {
  const { t } = useTranslation()
  const meta = [part.source, showKind ? kindLabel(part, t) : '', part.tool_name, showRole ? part.role : '', part.note, compaction ? compactionMeta(t, compaction) : ''].filter(Boolean).join(' · ')
  return (
    <DisclosureFrame
      variant={variant} defaultOpen={defaultOpen} title={part.title || part.source} meta={meta}
      size={<span className="shrink-0 text-[10px] text-muted-foreground">{t('chat.contextAnalysis.partSize', { tokens: fmt(part.token_estimate), bytes: fmt(part.bytes) })}</span>}
      action={<ContextCopyButton content={copyContent ?? part.content} label={copyLabel || t('chat.contextAnalysis.copyPart')} copiedLabel={t('chat.contextAnalysis.copied')} failedLabel={t('chat.contextAnalysis.copyFailed')} />}
      contentClassName={variant === 'inline' ? 'px-2 pb-2' : 'p-3'}
    >
      {part.content.trim()
        ? <pre className={cn('max-h-72 overflow-auto whitespace-pre-wrap break-words text-[11px] leading-5 text-muted-foreground', variant === 'inline' && 'pl-5')}>{part.content}</pre>
        : <div className={cn('text-[11px] text-muted-foreground', variant === 'inline' && 'pl-5')}>{t('chat.contextAnalysis.emptyPart')}</div>}
    </DisclosureFrame>
  )
}

function buildFinalMessageGroups(messages: ContextAnalysisPart[], t: ReturnType<typeof useTranslation>['t']): MessageGroup[] {
  const groups: MessageGroup[] = []
  let current: MessageGroup | null = null, turnIdx = 0, looseIdx = 0
  messages.forEach((part, index) => {
    const norm = { ...part, title: `#${index + 1} ${part.title || part.source}` }
    const displayParts = norm.parts?.length ? norm.parts.map((c) => ({ ...c, title: c.title || c.source })) : [norm]
    const standalone = isStandalonePart(norm)
    if (norm.role === 'user' && !standalone) {
      turnIdx += 1
      const isCur = norm.source === '本轮上下文' || norm.source === '本轮互动指令' || norm.source === '本轮导演指令'
      current = { id: `turn-${turnIdx}-${norm.id || index}`, title: isCur ? t('chat.contextAnalysis.currentTurnGroup') : t('chat.contextAnalysis.turnGroup', { index: turnIdx }), source: norm.source, parts: [], messages: [], bytes: 0, tokens: 0 }
      groups.push(current)
    } else if (!current || standalone) {
      looseIdx += 1
      current = { id: `group-${looseIdx}-${norm.id || index}`, title: standalone ? (norm.title || norm.source) : t('chat.contextAnalysis.messageGroup', { index: looseIdx }), source: norm.source, parts: [], messages: [], bytes: 0, tokens: 0 }
      groups.push(current)
    }
    current.parts.push(...displayParts); current.messages.push(norm); current.bytes += norm.bytes || 0; current.tokens += norm.token_estimate
    if (standalone) current = null
  })
  return groups
}

function kindLabel(part: ContextAnalysisPart, t: ReturnType<typeof useTranslation>['t']) {
  const kind = part.kind || (part.role === 'tool' ? 'tool_result' : part.role === 'user' || part.role === 'assistant' ? 'body' : '')
  const map: Record<string, string> = { tool_call: 'toolCall', tool_result: 'toolResult', reasoning: 'reasoning', provider_continuation: 'providerContinuation' }
  if (map[kind]) return t(`chat.contextAnalysis.kind.${map[kind]}`)
  if (kind === 'body') return t(part.role === 'user' ? 'chat.contextAnalysis.kind.userBody' : part.role === 'assistant' ? 'chat.contextAnalysis.kind.assistantBody' : 'chat.contextAnalysis.kind.body')
  return kind || part.role || t('chat.contextAnalysis.kind.message')
}
