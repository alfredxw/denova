import { useEffect, useState } from 'react'
import { Archive, Plus } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { SectionedNavigation, type SectionedNavigationGroup } from '@/components/navigation/sectioned-navigation'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { SidebarGroupAction } from '@/components/ui/sidebar'
import { Textarea } from '@/components/ui/textarea'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import type { AgentRuntimeKind, CustomAgentConfig, Settings } from '@/features/settings/types'
import { createAgentCommandID } from '@/lib/api'
import { AGENTS, contractForRuntimeKind, runtimeKindForContract, type AgentViewDefinition, type VisibleAgentKey } from './agent-registry'

export type AgentSelectionID = VisibleAgentKey | `custom:${string}`
const CUSTOM_AGENT_RUNTIME_KINDS: AgentRuntimeKind[] = ['general', 'ide', 'interactive_story', 'image']

export function AgentList({ active, customAgents, onSelect, onCreate }: {
  active: AgentSelectionID; customAgents: CustomAgentConfig[]
  onSelect: (agent: AgentSelectionID) => void; onCreate: (runtimeKind: AgentRuntimeKind) => void
}) {
  const { t } = useTranslation()
  const groups = new Map<string, Array<{ id: AgentSelectionID; agent: AgentViewDefinition; title: string; description: string }>>()
  const selectedCustom = customAgents.find((a) => `custom:${a.id}` === active)
  const createRuntimeKind = runtimeKindForContract(selectedCustom?.contract) ?? CUSTOM_AGENT_RUNTIME_KINDS.find((k) => k === active) ?? 'ide'

  for (const agent of AGENTS) {
    const list = groups.get(agent.groupKey) ?? []
    list.push({ id: agent.key, agent, title: t(agent.titleKey), description: t(agent.subtitleKey) })
    groups.set(agent.groupKey, list)
  }
  for (const custom of customAgents) {
    const base = AGENTS.find((a) => a.key === runtimeKindForContract(custom.contract))
    if (!base || !custom.id) continue
    const list = groups.get(base.groupKey) ?? []
    list.push({ id: `custom:${custom.id}`, agent: base, title: custom.name || custom.id, description: custom.description || t('agents.custom.contractValue', { agent: t(base.titleKey) }) })
    groups.set(base.groupKey, list)
  }

  const navigationGroups: SectionedNavigationGroup<AgentSelectionID>[] = Array.from(groups, ([group, agents]) => {
    const runtimeKind = CUSTOM_AGENT_RUNTIME_KINDS.find((k) => AGENTS.find((a) => a.key === k)?.groupKey === group)
    const base = AGENTS.find((a) => a.key === runtimeKind)
    const createLabel = base ? t('agents.custom.createFor', { agent: t(base.titleKey) }) : ''
    return {
      id: group, title: t(group),
      action: runtimeKind ? (
        <Tooltip>
          <TooltipTrigger asChild>
            <SidebarGroupAction type="button" aria-label={createLabel} onClick={() => onCreate(runtimeKind)}><Plus aria-hidden="true" /></SidebarGroupAction>
          </TooltipTrigger>
          <TooltipContent side="right">{createLabel}</TooltipContent>
        </Tooltip>
      ) : undefined,
      items: agents.map(({ id, title, description, agent }) => ({ id, title, description, icon: agent.icon })),
    }
  })

  return (
    <div className="nova-embedded-sidebar flex h-full min-h-0 flex-col bg-sidebar text-sidebar-foreground">
      <div className="px-2 pt-2 pb-1">
        <Button type="button" variant="ghost" className="h-9 w-full justify-start rounded-md px-2 text-xs text-sidebar-foreground/80 hover:bg-sidebar-accent hover:text-sidebar-accent-foreground" onClick={() => onCreate(createRuntimeKind)}>
          <Plus data-icon="inline-start" />{t('agents.custom.create')}
        </Button>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto">
        <SectionedNavigation groups={navigationGroups} activeId={active} onSelect={onSelect} />
      </div>
    </div>
  )
}

export function AgentHeader({ agent, customAgent, onArchive }: { agent: AgentViewDefinition; customAgent?: CustomAgentConfig; onArchive?: () => void }) {
  const { t } = useTranslation()
  const Icon = agent.icon
  return (
    <header className="flex flex-col gap-2">
      <div className="flex items-start gap-3">
        <div className="flex size-10 shrink-0 items-center justify-center rounded-[var(--nova-radius)] bg-[var(--nova-surface-2)]">
          <Icon className="size-5 text-[var(--nova-text-muted)]" />
        </div>
        <div className="min-w-0 flex-1">
          <h1 className="break-words text-lg font-semibold text-balance">{customAgent?.name || t(agent.titleKey)}</h1>
          <p className="mt-1 break-words text-xs leading-relaxed text-muted-foreground">{customAgent?.description || t(agent.subtitleKey)}</p>
        </div>
      </div>
      {customAgent && (
        <div className="flex items-center justify-between gap-3">
          <p className="min-w-0 text-xs text-muted-foreground">{t('agents.custom.inherits', { agent: t(agent.titleKey) })}</p>
          {onArchive && (
            <Button type="button" variant="ghost" size="sm" className="shrink-0 text-[var(--nova-text-muted)]" onClick={onArchive}>
              <Archive className="h-3.5 w-3.5" />{t('agents.custom.archive')}
            </Button>
          )}
        </div>
      )}
    </header>
  )
}

export function CustomAgentIdentitySection({ agent, value, onChange }: {
  agent: CustomAgentConfig; value?: CustomAgentConfig; onChange: (patch: Partial<Pick<CustomAgentConfig, 'name' | 'description'>>) => void
}) {
  const { t } = useTranslation()
  return (
    <section className="grid gap-3 border-b border-[var(--nova-border)] pb-5 @xl/agent-settings:grid-cols-2">
      <label className="grid gap-1.5 text-xs">
        <span className="font-medium">{t('agents.custom.name')}</span>
        <Input value={value?.name ?? agent.name ?? ''} placeholder={agent.name} maxLength={80} onChange={(e) => onChange({ name: e.target.value })} />
      </label>
      <label className="grid gap-1.5 text-xs">
        <span className="font-medium">{t('agents.custom.baseKind')}</span>
        <Input value={t(AGENTS.find((i) => i.key === runtimeKindForContract(agent.contract))?.titleKey ?? 'agents.ide.title')} disabled />
      </label>
      <label className="col-span-full grid gap-1.5 text-xs">
        <span className="font-medium">{t('agents.custom.description')}</span>
        <Textarea autoResize value={value?.description ?? agent.description ?? ''} placeholder={agent.description} maxLength={320} onChange={(e) => onChange({ description: e.target.value })} />
      </label>
    </section>
  )
}

export function CreateCustomAgentDialog({ open, initialRuntimeKind, onOpenChange, onCreate }: {
  open: boolean; initialRuntimeKind: AgentRuntimeKind; onOpenChange: (open: boolean) => void
  onCreate: (agent: CustomAgentConfig & { id: string }) => void
}) {
  const { t } = useTranslation()
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [runtimeKind, setRuntimeKind] = useState<AgentRuntimeKind>('ide')

  useEffect(() => { if (open) { setName(''); setDescription(''); setRuntimeKind(initialRuntimeKind) } }, [initialRuntimeKind, open])

  const create = () => {
    const normalizedName = name.trim()
    if (!normalizedName) return
    onCreate({ id: `custom-${createAgentCommandID()}`, name: normalizedName, description: description.trim() || t('agents.custom.defaultDescription'), contract: contractForRuntimeKind(runtimeKind), enabled: true })
    onOpenChange(false)
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="nova-panel border text-[var(--nova-text)]">
        <DialogHeader>
          <DialogTitle>{t('agents.custom.createTitle')}</DialogTitle>
          <DialogDescription>{t('agents.custom.createDescription')}</DialogDescription>
        </DialogHeader>
        <div className="grid gap-4">
          <label className="grid gap-1.5 text-xs">
            <span className="font-medium">{t('agents.custom.baseKind')}</span>
            <Select value={runtimeKind} onValueChange={(v) => setRuntimeKind(v as AgentRuntimeKind)}>
              <SelectTrigger><SelectValue /></SelectTrigger>
              <SelectContent><SelectGroup>
                {CUSTOM_AGENT_RUNTIME_KINDS.map((k) => { const def = AGENTS.find((a) => a.key === k); return def ? <SelectItem key={k} value={k}>{t(def.titleKey)}</SelectItem> : null })}
              </SelectGroup></SelectContent>
            </Select>
          </label>
          <label className="grid gap-1.5 text-xs"><span className="font-medium">{t('agents.custom.name')}</span><Input value={name} maxLength={80} onChange={(e) => setName(e.target.value)} autoFocus /></label>
          <label className="grid gap-1.5 text-xs"><span className="font-medium">{t('agents.custom.description')}</span><Textarea autoResize value={description} maxLength={320} onChange={(e) => setDescription(e.target.value)} /></label>
        </div>
        <DialogFooter>
          <Button type="button" variant="ghost" onClick={() => onOpenChange(false)}>{t('common.cancel')}</Button>
          <Button type="button" disabled={!name.trim()} onClick={create}>{t('agents.custom.create')}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export const findCustomAgent = (settings: Settings, id: string) => id ? settings.custom_agents?.find((a) => a.id === id) : undefined

export function updateCustomAgent(settings: Settings, effective: CustomAgentConfig, mutate: (a: CustomAgentConfig) => CustomAgentConfig): Settings {
  const agents = [...(settings.custom_agents ?? [])]
  const index = agents.findIndex((a) => a.id === effective.id)
  const next = mutate(index >= 0 ? agents[index] : { ...effective })
  if (index >= 0) agents[index] = next; else agents.push(next)
  return { ...settings, custom_agents: agents }
}

export function mergeCustomAgentViews(parent: CustomAgentConfig[] = [], child: CustomAgentConfig[] = []) {
  const values = new Map<string, CustomAgentConfig>()
  for (const a of [...parent, ...child]) if (a.id) values.set(a.id, a)
  return Array.from(values.values())
}

export const isVisibleCustomAgent = (a: CustomAgentConfig) => Boolean(a.id && a.name && runtimeKindForContract(a.contract) && a.enabled !== false)
