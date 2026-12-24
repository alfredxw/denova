import type { LucideIcon } from 'lucide-react'
import { Check, ChevronDown, Loader2, PencilLine, ShieldAlert, ShieldQuestion } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { ComposerMenuSubTrigger } from '@/components/Chat/ComposerMenuRow'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuSub, DropdownMenuSubContent, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import type { CodexSandbox } from '@/features/agent-runtime/types'
import type { ConversationConfigController } from '@/features/conversation-config/types'
import { toast } from '@/lib/toast'
import { useAgentApprovalMode } from './AgentApprovalProvider'
import { AGENT_APPROVAL_MODES, type AgentApprovalMode } from './modes'

const MODE_META: Record<AgentApprovalMode, { icon: LucideIcon; tone: string; sandbox: CodexSandbox }> = {
  ask: { icon: ShieldQuestion, tone: 'text-amber-500', sandbox: 'read-only' },
  write: { icon: PencilLine, tone: 'text-emerald-500', sandbox: 'workspace-write' },
  full_access: { icon: ShieldAlert, tone: 'text-red-500', sandbox: 'danger-full-access' },
}
const CONTENT_CLASS = 'w-80 max-w-[calc(100vw-1rem)] border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-1.5 text-[var(--nova-text)]'

/** Safety-mode selector that can stand alone or live inside a composer options menu. */
export function AgentApprovalModeMenu({ runActive, presentation = 'standalone', conversationConfig }: { runActive: boolean; presentation?: 'standalone' | 'submenu'; conversationConfig?: ConversationConfigController }) {
  const { t } = useTranslation()
  const defaultApproval = useAgentApprovalMode()
  const runtime = conversationConfig?.snapshot?.runtime
  const codex = runtime?.kind === 'codex' ? runtime.codex : undefined
  const codexMode = AGENT_APPROVAL_MODES.find((m) => MODE_META[m].sandbox === (codex?.sandbox ?? 'workspace-write')) ?? 'write'
  const prefix = codex ? 'agentApproval.codex' : 'agentApproval.mode'
  const approval = conversationConfig ? {
    mode: codex ? codexMode : conversationConfig.snapshot?.approval_mode ?? defaultApproval.mode,
    initialized: conversationConfig.initialized, saving: conversationConfig.saving,
    setMode: (mode: AgentApprovalMode) => conversationConfig.patch(codex ? { codex: { ...codex, sandbox: MODE_META[mode].sandbox } } : { approval_mode: mode }),
  } : defaultApproval

  if (!approval.initialized || (runtime && runtime.kind !== 'native' && runtime.kind !== 'codex')) return null

  const disabled = approval.saving || Boolean(codex && runActive)
  const { icon: CurrentIcon, tone } = MODE_META[approval.mode]
  const currentLabel = t(`${prefix}.${approval.mode}.label`)
  const ariaLabel = `${t('agentApproval.input.section')}: ${currentLabel}`
  const changeMode = (next: AgentApprovalMode) => { if (!disabled && next !== approval.mode) void approval.setMode(next).then((ok) => { if (!ok) toast.error(t('agentApproval.input.changeFailed')) }) }

  const items = (
    <>
      {runActive ? <><div className="px-2 py-1.5 text-[11px] leading-4 text-[var(--nova-text-faint)]">{t(codex ? 'agentApproval.codex.runActive' : 'agentApproval.input.appliesNextTurn')}</div><DropdownMenuSeparator className="bg-[var(--nova-border-soft)]" /></> : null}
      {AGENT_APPROVAL_MODES.map((mode) => {
        const { icon: Icon, tone: itemTone } = MODE_META[mode]
        return (
          <DropdownMenuItem key={mode} disabled={disabled} onSelect={() => changeMode(mode)} className="cursor-pointer items-start gap-2 px-2 py-2 focus:bg-[var(--nova-active)] focus:text-[var(--nova-text)]">
            <Icon className={`mt-0.5 h-4 w-4 ${itemTone}`} />
            <span className="min-w-0 flex-1">
              <span className="flex items-center gap-1.5 font-medium text-[var(--nova-text)]">{t(`${prefix}.${mode}.label`)}</span>
              <span className="mt-0.5 block text-[11px] leading-4 text-[var(--nova-text-faint)]">{t(`${prefix}.${mode}.description`)}</span>
            </span>
            {approval.mode === mode ? <Check className="mt-0.5 h-3.5 w-3.5 text-[var(--nova-text-muted)]" /> : null}
          </DropdownMenuItem>
        )
      })}
    </>
  )

  if (presentation === 'submenu') {
    return (
      <DropdownMenuGroup>
        <DropdownMenuSub>
          <ComposerMenuSubTrigger icon={approval.saving ? Loader2 : CurrentIcon} iconClassName={approval.saving ? 'animate-spin' : tone} label={t('agentApproval.input.section')} detail={currentLabel} detailTone="faint" disabled={approval.saving} aria-label={ariaLabel} />
          {/* Narrow viewports use a drill-in layer because side-by-side submenus are clipped by the viewport edge. */}
          <DropdownMenuSubContent className={`${CONTENT_CLASS} max-[700px]:[translate:calc(-100%+0.5rem)_0]`}>{items}</DropdownMenuSubContent>
        </DropdownMenuSub>
      </DropdownMenuGroup>
    )
  }

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button type="button" size="sm" variant="ghost" disabled={approval.saving} aria-label={ariaLabel}
          className="nova-agent-composer-pill nova-agent-approval-trigger h-8 max-w-40 shrink-0 gap-1.5 rounded-[10px] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2 text-xs font-medium text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]">
          {approval.saving ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <CurrentIcon className={`h-3.5 w-3.5 ${tone}`} />}
          <span className="nova-agent-approval-label truncate">{currentLabel}</span>
          <ChevronDown className="nova-agent-approval-chevron h-3 w-3 text-[var(--nova-text-faint)]" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" side="top" className={CONTENT_CLASS}>{items}</DropdownMenuContent>
    </DropdownMenu>
  )
}
