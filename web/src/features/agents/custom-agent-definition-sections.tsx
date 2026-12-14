import { useMemo, useState, type ReactNode } from 'react'
import { Bot, ChevronDown, ChevronRight, Database, Pin, Plus, ScrollText, Trash2, Wrench } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import type { AgentContextBinding, AgentDelegationPolicy, AgentSkillPolicy, SubAgentConfig } from '@/features/settings/types'
import type { SkillSummary } from '@/lib/api'
import { ReadonlyPromptSourceBlock, SectionTitle } from './agent-form-controls'
import type { AgentToolDefinition } from './agent-registry'

const unique = (values: string[]) => [...new Set(values)]
const EmptyHint = ({ children }: { children: ReactNode }) =>
  <div className="rounded-[var(--nova-radius)] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-3 text-[11px] text-[var(--nova-text-faint)]">{children}</div>

export function CustomAgentBehaviorSection({ instructions, runtimeContract, outputProtocol, onChange }: {
  instructions: string; runtimeContract?: string; outputProtocol?: string; onChange: (instructions: string) => void
}) {
  const { t } = useTranslation()
  return (
    <section className="flex flex-col gap-3 pb-5">
      <SectionTitle icon={ScrollText} title={t('agents.section.behavior')} />
      <label className="grid gap-1.5 text-xs">
        <span className="font-medium text-[var(--nova-text)]">{t('agents.custom.instructions')}</span>
        <span className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.custom.instructionsDescription')}</span>
        <Textarea autoResize value={instructions} onChange={(e) => onChange(e.target.value)} placeholder={t('agents.custom.instructionsPlaceholder')} className="min-h-48 resize-y text-sm leading-relaxed" />
      </label>
      <ReadonlyPromptSourceBlock title={t('agents.prompt.source.runtime_contract')} content={runtimeContract} />
      <ReadonlyPromptSourceBlock title={t('agents.prompt.source.output_protocol')} content={outputProtocol} />
    </section>
  )
}

export function AgentToolGuidanceSection({ rows, value, onChange }: {
  rows: AgentToolDefinition[]; value: Record<string, string>; onChange: (value: Record<string, string>) => void
}) {
  const { t } = useTranslation()
  const knownToolNames = useMemo(() => unique(rows.filter((r) => r.allowed).flatMap((r) => r.toolNames)).sort(), [rows])
  const [selected, setSelected] = useState('')
  const [exactName, setExactName] = useState('')
  const toolNames = unique([...knownToolNames, ...Object.keys(value), ...(selected ? [selected] : [])]).sort()
  const active = toolNames.includes(selected) ? selected : toolNames[0] || ''
  return (
    <section className="flex flex-col gap-3 border-b border-[var(--nova-border)] pb-5">
      <SectionTitle icon={Wrench} title={t('agents.section.toolGuidance')} />
      <p className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.toolGuidance.note')}</p>
      <div className="flex flex-col gap-2 @xl/agent-settings:flex-row">
        <Input value={exactName} onChange={(e) => setExactName(e.target.value)} maxLength={128} placeholder={t('agents.toolGuidance.exactPlaceholder')} />
        <Button type="button" variant="outline" disabled={!exactName.trim()} onClick={() => { setSelected(exactName.trim()); setExactName('') }}><Plus />{t('agents.toolGuidance.addExact')}</Button>
      </div>
      {active ? (
        <div className="grid gap-3 @xl/agent-settings:grid-cols-[minmax(180px,0.35fr)_minmax(0,1fr)]">
          <Select value={active} onValueChange={setSelected}>
            <SelectTrigger className="w-full" aria-label={t('agents.toolGuidance.tool')}><SelectValue /></SelectTrigger>
            <SelectContent>{toolNames.map((n) => <SelectItem key={n} value={n}>{n}</SelectItem>)}</SelectContent>
          </Select>
          <Textarea
            autoResize value={value[active] ?? ''} placeholder={t('agents.toolGuidance.placeholder')} className="min-h-28 resize-y text-xs leading-5"
            onChange={(e) => {
              const next = { ...value }
              if (e.target.value.trim()) next[active] = e.target.value
              else delete next[active]
              onChange(next)
            }}
          />
        </div>
      ) : <EmptyHint>{t('agents.toolGuidance.empty')}</EmptyHint>}
    </section>
  )
}

export function AgentSkillPolicySection({ skills, value, onChange, allowExplicit = true }: {
  skills: SkillSummary[]; value: AgentSkillPolicy; onChange: (value: AgentSkillPolicy) => void; allowExplicit?: boolean
}) {
  const { t } = useTranslation()
  const [query, setQuery] = useState('')
  const mode = value.mode ?? 'managed'
  const pinned = value.pinned ?? []
  const blocked = value.blocked ?? []
  const needle = query.trim().toLowerCase()
  const results = needle ? skills.filter((s) => `${s.name}\n${s.description}`.toLowerCase().includes(needle)).slice(0, 20) : []
  const setState = (name: string, state: 'pinned' | 'blocked' | 'default') => onChange({
    mode,
    pinned: state === 'pinned' ? unique([...pinned, name]) : pinned.filter((i) => i !== name),
    blocked: state === 'blocked' ? unique([...blocked, name]) : blocked.filter((i) => i !== name),
  })
  return (
    <section className="flex flex-col gap-3 border-b border-[var(--nova-border)] pb-5">
      <SectionTitle icon={Pin} title={t('agents.section.skills')} />
      <div className="grid gap-3 @xl/agent-settings:grid-cols-[220px_minmax(0,1fr)]">
        <Select value={mode} onValueChange={(next) => onChange({ ...value, mode: next as AgentSkillPolicy['mode'] })}>
          <SelectTrigger className="w-full" aria-label={t('agents.skills.policy')}><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value="managed">{t('agents.skills.policyManaged')}</SelectItem>
            {allowExplicit && <SelectItem value="explicit">{t('agents.skills.policyExplicit')}</SelectItem>}
          </SelectContent>
        </Select>
        <Input value={query} onChange={(e) => setQuery(e.target.value)} placeholder={t('agents.skills.searchPlaceholder')} />
      </div>
      <p className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.skills.policyNote')}</p>
      <div className="flex flex-wrap gap-1.5">
        {pinned.map((n) => <button key={`p:${n}`} type="button" onClick={() => setState(n, 'default')} className="max-w-full rounded border border-[var(--nova-success)]/30 px-2 py-1 text-left font-mono text-[10px] break-all text-[var(--nova-success)]">/{n} ×</button>)}
        {blocked.map((n) => <button key={`b:${n}`} type="button" onClick={() => setState(n, 'default')} className="max-w-full rounded border border-[var(--nova-danger)]/30 px-2 py-1 text-left font-mono text-[10px] break-all text-[var(--nova-danger)]">/{n} ×</button>)}
        {!pinned.length && !blocked.length && <span className="text-[11px] text-[var(--nova-text-faint)]">{t('agents.skills.noExceptions')}</span>}
      </div>
      {results.length > 0 && (
        <div className="grid gap-2 @3xl/agent-settings:grid-cols-2">
          {results.map((s) => (
            <div key={`${s.scope}:${s.name}`} className="flex min-w-0 items-center gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] px-3 py-2">
              <div className="min-w-0 flex-1"><div className="truncate font-mono text-xs">/{s.name}</div><div className="truncate text-[10px] text-[var(--nova-text-faint)]">{s.description}</div></div>
              <Button type="button" size="xs" variant={pinned.includes(s.name) ? 'secondary' : 'ghost'} onClick={() => setState(s.name, 'pinned')}>{t('agents.skills.pin')}</Button>
              <Button type="button" size="xs" variant={blocked.includes(s.name) ? 'destructive' : 'ghost'} onClick={() => setState(s.name, 'blocked')}>{t('agents.skills.block')}</Button>
            </div>
          ))}
        </div>
      )}
    </section>
  )
}

export function AgentDelegationPolicySection({ value, runtimeKind, subAgents, onChange }: {
  value: AgentDelegationPolicy; runtimeKind: string; subAgents: SubAgentConfig[]; onChange: (value: AgentDelegationPolicy) => void
}) {
  const { t } = useTranslation()
  const mode = value.mode ?? 'compatible'
  const selected = value.agent_ids ?? []
  const candidates = [
    { id: 'general-purpose', name: t('agents.subAgents.general.title'), description: t('agents.subAgents.general.description') },
    ...subAgents.filter((i) => i.enabled !== false && i.id && i.parents?.includes(runtimeKind)).map((i) => ({ id: i.id!, name: i.name || i.id!, description: i.description || '' })),
  ]
  return (
    <section className="flex flex-col gap-3 pb-5">
      <SectionTitle icon={Bot} title={t('agents.section.delegation')} />
      <Select value={mode} onValueChange={(next) => onChange({ ...value, mode: next as AgentDelegationPolicy['mode'] })}>
        <SelectTrigger className="max-w-xs" aria-label={t('agents.delegation.policy')}><SelectValue /></SelectTrigger>
        <SelectContent>
          <SelectItem value="compatible">{t('agents.delegation.compatible')}</SelectItem>
          <SelectItem value="selected">{t('agents.delegation.selected')}</SelectItem>
          <SelectItem value="disabled">{t('agents.delegation.disabled')}</SelectItem>
        </SelectContent>
      </Select>
      <p className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.delegation.note')}</p>
      {mode === 'selected' && (
        <div className="grid gap-2 @3xl/agent-settings:grid-cols-2">
          {candidates.map((c) => (
            <label key={c.id} className="flex items-center gap-3 rounded-[var(--nova-radius)] border border-[var(--nova-border)] px-3 py-2">
              <div className="min-w-0 flex-1"><div className="truncate text-xs font-medium">{c.name}</div><div className="truncate text-[10px] text-[var(--nova-text-faint)]">{c.description}</div></div>
              <Switch checked={selected.includes(c.id)} onCheckedChange={(en) => onChange({ mode: 'selected', agent_ids: en ? unique([...selected, c.id]) : selected.filter((id) => id !== c.id) })} />
            </label>
          ))}
        </div>
      )}
    </section>
  )
}

export function AgentContextBindingsSection({ value, onChange }: {
  value: AgentContextBinding[]; onChange: (value: AgentContextBinding[]) => void
}) {
  const { t } = useTranslation()
  const [openID, setOpenID] = useState('')
  const add = () => {
    let i = value.length + 1
    while (value.some((item) => item.id === `context-${i}`)) i++
    const next: AgentContextBinding = { id: `context-${i}`, name: t('agents.contextBindings.newName'), purpose: 'apply user-authored Agent context', slot: 'stable', content: '', hard_limit_bytes: 262144 }
    onChange([...value, next]); setOpenID(next.id)
  }
  const update = (id: string, patch: Partial<AgentContextBinding>) => onChange(value.map((item) => item.id === id ? { ...item, ...patch } : item))
  return (
    <section className="flex flex-col gap-3 pb-5">
      <div className="flex items-center gap-2">
        <SectionTitle icon={Database} title={t('agents.section.contextBindings')} />
        <Button type="button" size="xs" variant="ghost" className="ml-auto" onClick={add}><Plus />{t('agents.contextBindings.add')}</Button>
      </div>
      <p className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.contextBindings.note')}</p>
      {!value.length ? <EmptyHint>{t('agents.contextBindings.empty')}</EmptyHint> : value.map((b) => {
        const open = openID === b.id
        return (
          <div key={b.id} className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)]">
            <button type="button" onClick={() => setOpenID(open ? '' : b.id)} className="flex w-full items-center gap-2 px-3 py-2 text-left">
              {open ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
              <span className="min-w-0 flex-1 truncate text-xs font-medium">{b.name || b.id}</span>
              <span className="text-[10px] uppercase text-[var(--nova-text-faint)]">{t(`agents.contextBindings.slot.${b.slot || 'stable'}`)}</span>
            </button>
            {open && (
              <div className="grid gap-3 border-t border-[var(--nova-border)] p-3 @xl/agent-settings:grid-cols-2">
                <Input value={b.name ?? ''} aria-label={t('agents.contextBindings.name')} placeholder={t('agents.contextBindings.name')} onChange={(e) => update(b.id, { name: e.target.value })} />
                <Select value={b.slot ?? 'stable'} onValueChange={(slot) => update(b.id, { slot: slot as AgentContextBinding['slot'] })}>
                  <SelectTrigger className="w-full" aria-label={t('agents.contextBindings.slot')}><SelectValue /></SelectTrigger>
                  <SelectContent>
                    <SelectItem value="stable">{t('agents.contextBindings.slot.stable')}</SelectItem>
                    <SelectItem value="session">{t('agents.contextBindings.slot.session')}</SelectItem>
                    <SelectItem value="turn">{t('agents.contextBindings.slot.turn')}</SelectItem>
                  </SelectContent>
                </Select>
                <Input value={b.purpose ?? ''} aria-label={t('agents.contextBindings.purpose')} placeholder={t('agents.contextBindings.purpose')} onChange={(e) => update(b.id, { purpose: e.target.value })} className="col-span-full" />
                <Textarea autoResize value={b.content} aria-label={t('agents.contextBindings.content')} placeholder={t('agents.contextBindings.content')} onChange={(e) => update(b.id, { content: e.target.value })} className="col-span-full min-h-36 resize-y font-mono text-xs" />
                <label className="flex items-center gap-2 text-[11px] text-[var(--nova-text-faint)]">{t('agents.contextBindings.hardLimit')}<Input type="number" min={1024} max={16777216} value={b.hard_limit_bytes ?? 262144} onChange={(e) => update(b.id, { hard_limit_bytes: Number(e.target.value) || 262144 })} /></label>
                <Button type="button" variant="ghost" className="justify-self-end text-[var(--nova-danger)]" onClick={() => onChange(value.filter((i) => i.id !== b.id))}><Trash2 />{t('common.delete')}</Button>
              </div>
            )}
          </div>
        )
      })}
    </section>
  )
}
