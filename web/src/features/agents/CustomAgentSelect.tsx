import { useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { GLOBAL_SETTINGS_TARGET, projectSettingsTarget, settingsQueryOptions } from '@/features/settings/query'
import type { AgentRuntimeKind, CustomAgentConfig } from '@/features/settings/types'
import { cn } from '@/lib/utils'
import { runtimeKindForContract } from './agent-registry'

const BUILTIN_VALUE = '__builtin_agent__'
const INHERIT_VALUE = '__inherit_agent__'
const RUNTIME_TITLE_KEY: Record<AgentRuntimeKind, string> = {
  general: 'agents.general.title', ide: 'agents.ide.title',
  interactive_story: 'agents.interactiveStory.title', image: 'agents.image.title',
}

/** Selects one Agent instance without exposing runtime kinds as user-defined code. */
export function CustomAgentSelect({ projectId = '', runtimeKind, value, onValueChange, inheritLabel, disabled = false, size, className }: {
  projectId?: string; runtimeKind: AgentRuntimeKind; value?: string; onValueChange: (customAgentId: string | undefined) => void
  inheritLabel?: string; disabled?: boolean; size?: 'sm' | 'default'; className?: string
}) {
  const { t } = useTranslation()
  const triggerRef = useRef<HTMLButtonElement>(null)
  const [triggerWidth, setTriggerWidth] = useState<number>()
  const compact = size === 'sm'
  const itemClassName = compact ? 'h-7 border border-transparent pr-[30px] pl-2.5 [&>span:last-child]:block [&>span:last-child]:min-w-0 [&>span:last-child]:truncate' : undefined
  const itemStyle = compact ? { fontSize: 'var(--nova-ui-compact-font-size)', lineHeight: 'var(--nova-ui-compact-line-height)', paddingBlock: 0, borderRadius: 'min(var(--radius-md),10px)' } : undefined
  const query = useQuery(settingsQueryOptions(projectId.trim() ? projectSettingsTarget(projectId) : GLOBAL_SETTINGS_TARGET))
  const catalog = query.data?.effective.custom_agents
  const agents = customAgentsForRuntime(catalog, runtimeKind)
  const archived = value ? catalog?.find((a) => a.id === value && runtimeKindForContract(a.contract) === runtimeKind && a.enabled === false) : undefined
  const selectedValue = value === undefined && inheritLabel ? INHERIT_VALUE : (value || BUILTIN_VALUE)

  return (
    <Select
      value={selectedValue}
      onValueChange={(next) => onValueChange(next === INHERIT_VALUE ? undefined : next === BUILTIN_VALUE ? '' : next)}
      disabled={disabled || query.isLoading}
      onOpenChange={(open) => { if (open && compact) setTriggerWidth(triggerRef.current?.getBoundingClientRect().width) }}
    >
      <SelectTrigger ref={triggerRef} size={size} className={cn(compact && 'nova-ui-compact', className)} aria-label={t('agents.custom.select')}><SelectValue /></SelectTrigger>
      <SelectContent className={cn(compact && 'min-w-0 rounded-[min(var(--radius-md),10px)]')} style={compact ? { width: triggerWidth, borderRadius: itemStyle?.borderRadius } : undefined}>
        <SelectGroup className="p-0">
          {inheritLabel && <SelectItem value={INHERIT_VALUE} className={itemClassName} style={itemStyle}>{inheritLabel}</SelectItem>}
          <SelectItem value={BUILTIN_VALUE} className={itemClassName} style={itemStyle}>{t(RUNTIME_TITLE_KEY[runtimeKind])}</SelectItem>
          {archived?.id && <SelectItem value={archived.id} className={itemClassName} style={itemStyle} disabled>{archived.name || archived.id} · {t('agents.custom.archived')}</SelectItem>}
          {agents.map((a) => <SelectItem key={a.id} value={a.id!} className={itemClassName} style={itemStyle}>{a.name}</SelectItem>)}
        </SelectGroup>
      </SelectContent>
    </Select>
  )
}

export function customAgentsForRuntime(agents: CustomAgentConfig[] | undefined, runtimeKind: AgentRuntimeKind) {
  return (agents ?? []).filter((a) => a.enabled !== false && runtimeKindForContract(a.contract) === runtimeKind && Boolean(a.id?.trim()) && Boolean(a.name?.trim()))
}
