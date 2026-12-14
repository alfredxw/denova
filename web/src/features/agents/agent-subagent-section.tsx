import { useMemo, useState } from 'react'
import { Bot, Edit3, Plus, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle } from '@/components/ui/alert-dialog'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import type { AgentModelOverride, AgentToolOverride, Settings, SubAgentConfig } from '@/features/settings/types'
import { THINKING_LEVELS } from '@/features/settings/thinking-levels'
import { Field, SectionTitle, SwitchWithInheritance, ToggleSwitch } from './agent-form-controls'
import { SUB_AGENT_PARENT_KEYS, type AgentToolDefinition, type SubAgentParentKey, type ToolKey } from './agent-registry'

const normalizeSubAgentID = (v: string) => v.trim().toLowerCase().replace(/[^a-z0-9_-]+/g, '-').replace(/[-_]{2,}/g, '-').replace(/^[-_]+|[-_]+$/g, '')
const effectiveParents = (s: SubAgentConfig): SubAgentParentKey[] => (s.parents?.length ? SUB_AGENT_PARENT_KEYS.filter((p) => s.parents!.includes(p)) : [])
const normalizeSubAgent = (v: SubAgentConfig): SubAgentConfig => ({
  ...v, id: normalizeSubAgentID(v.id || ''), name: v.name ?? '', description: v.description ?? '', system_prompt: v.system_prompt ?? '', parents: effectiveParents(v),
})

function mergeVisibleSubAgents(effective: SubAgentConfig[], draft: SubAgentConfig[]) {
  const map = new Map<string, SubAgentConfig>()
  for (const s of [...effective, ...draft]) {
    const n = normalizeSubAgent(s)
    if (n.id) map.set(n.id, n)
  }
  return Array.from(map.values())
}

function upsertSubAgent(current: SubAgentConfig[], next: SubAgentConfig, previousID?: string) {
  const nextID = normalizeSubAgentID(next.id || '')
  const oldID = normalizeSubAgentID(previousID || nextID)
  if (!nextID) return current
  return [...current.filter((s) => { const id = normalizeSubAgentID(s.id || ''); return id !== nextID && id !== oldID }), next]
}

function nextSubAgentID(current: SubAgentConfig[]) {
  const used = new Set(current.map((s) => s.id).filter(Boolean))
  for (let i = 1; i < 1000; i += 1) if (!used.has(`subagent-${i}`)) return `subagent-${i}`
  return `subagent-${Date.now()}`
}

const statusPillClass = (on: boolean) =>
  `shrink-0 rounded-[var(--nova-radius)] border px-1.5 py-0.5 text-[10px] ${on ? 'border-[var(--nova-success)]/30 bg-[var(--nova-success-bg)] text-[var(--nova-success)]' : 'border-[var(--nova-danger)]/30 bg-[var(--nova-danger-bg)] text-[var(--nova-danger)]'}`

export function AgentSubAgentSection({ agent, toolRows, generalSettings, effectiveGeneralSettings, subAgents, effectiveSubAgents, profiles, onGeneralChange, onChange }: {
  agent: SubAgentParentKey; toolRows: AgentToolDefinition[]
  generalSettings: Settings['general_sub_agents']; effectiveGeneralSettings: Settings['general_sub_agents']
  subAgents: SubAgentConfig[]; effectiveSubAgents: SubAgentConfig[]; profiles: Array<{ id: string; label: string }>
  onGeneralChange: (agent: SubAgentParentKey, value: boolean | null) => void
  onChange: (updater: (current: SubAgentConfig[]) => SubAgentConfig[]) => void
}) {
  const { t } = useTranslation()
  const [deleteTarget, setDeleteTarget] = useState<SubAgentConfig | null>(null)
  const [editing, setEditing] = useState<{ id: string; value: SubAgentConfig } | null>(null)
  const availableToolRows = toolRows.filter((tool) => tool.availableToSubAgents)
  const allMerged = useMemo(() => mergeVisibleSubAgents(effectiveSubAgents, subAgents), [effectiveSubAgents, subAgents])
  const visibleSubAgents = useMemo(() => allMerged.filter((s) => effectiveParents(s).includes(agent)), [agent, allMerged])
  const generalExplicit = generalSettings?.[agent]
  const generalEnabled = effectiveGeneralSettings?.[agent] ?? effectiveGeneralSettings?.default ?? false

  const deleteSelected = (everywhere: boolean) => {
    if (!deleteTarget) return
    const deleteID = normalizeSubAgentID(deleteTarget.id || '')
    if (!deleteID) return
    const base = visibleSubAgents.find((s) => normalizeSubAgentID(s.id || '') === deleteID) ?? deleteTarget
    onChange((current) => {
      if (!everywhere) return upsertSubAgent(current, normalizeSubAgent({ ...base, enabled: true, parents: effectiveParents(base).filter((p) => p !== agent) }), deleteID)
      const hasOverride = current.some((s) => normalizeSubAgentID(s.id || '') === deleteID)
      return hasOverride
        ? current.filter((s) => normalizeSubAgentID(s.id || '') !== deleteID)
        : upsertSubAgent(current, normalizeSubAgent({ ...base, enabled: false, parents: [] }), deleteID)
    })
    if (editing?.id === deleteID) setEditing(null)
    setDeleteTarget(null)
  }

  return (
    <section className="flex flex-col gap-3 border-b border-[var(--nova-border)] pb-5">
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <SectionTitle icon={Bot} title={t('agents.section.subAgents')} />
        <button
          type="button"
          onClick={() => {
            const nextID = nextSubAgentID(allMerged)
            setEditing({ id: nextID, value: { id: nextID, name: t('agents.subAgents.newName'), description: t('agents.subAgents.newDescription'), system_prompt: t('agents.subAgents.newPrompt'), enabled: true, parents: [agent], model: {}, tools: {} } })
          }}
          className="nova-nav-item ml-auto inline-flex items-center gap-1.5 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2.5 py-1 text-[11px] text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]"
        >
          <Plus className="h-3.5 w-3.5" />{t('agents.subAgents.add')}
        </button>
      </div>
      <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2">
        <div className="flex min-w-0 items-center gap-2">
          <Bot className="mt-0.5 h-4 w-4 shrink-0 text-[var(--nova-text-muted)]" />
          <div className="min-w-0 flex-1">
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <span className="font-medium">{t('agents.subAgents.general.title')}</span>
              <span className={statusPillClass(generalEnabled)}>{t(generalEnabled ? 'agents.option.on' : 'agents.option.off')}</span>
            </div>
            <div className="mt-1 text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.subAgents.general.description')}</div>
          </div>
          <SwitchWithInheritance
            checked={Boolean(generalEnabled)}
            onChange={(checked) => onGeneralChange(agent, checked)}
            ariaLabel={t('agents.subAgents.general.enabled')}
            inherited={generalExplicit == null}
            onReset={generalExplicit != null ? () => onGeneralChange(agent, null) : undefined}
          />
        </div>
      </div>
      {visibleSubAgents.length === 0 ? (
        <div className="rounded-[var(--nova-radius)] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-3 text-[11px] text-[var(--nova-text-faint)]">
          {t('agents.subAgents.empty')}
        </div>
      ) : (
        <div className="flex flex-col gap-2">
          {visibleSubAgents.map((sub, index) => {
            const parents = effectiveParents(sub)
            const availableForCurrent = parents.includes(agent)
            const enabled = (sub.enabled ?? true) && availableForCurrent
            const restrictionCount = Object.values(sub.tools ?? {}).filter((v) => v === false).length
            return (
              <div key={`${sub.id || 'subagent'}:${index}`} data-subagent-id={sub.id} className="flex min-w-0 items-center gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2">
                <Bot className="h-4 w-4 shrink-0 text-[var(--nova-text-muted)]" />
                <div className="min-w-0 flex-1">
                  <div className="flex min-w-0 flex-wrap items-center gap-2">
                    <span className="min-w-0 truncate font-medium">{sub.name || sub.id || t('agents.subAgents.untitled')}</span>
                    <span className={statusPillClass(enabled)}>{t(enabled ? 'agents.option.on' : 'agents.option.off')}</span>
                    {!availableForCurrent && <span className="shrink-0 rounded bg-[var(--nova-danger-bg)] px-1.5 py-0.5 text-[10px] text-[var(--nova-danger)]">{t('agents.subAgents.unavailableShort')}</span>}
                  </div>
                  <div className="mt-1 flex min-w-0 flex-wrap gap-x-2 gap-y-1 text-[11px] text-[var(--nova-text-faint)]">
                    <span className="max-w-full font-mono break-all">{sub.id}</span>
                    <span>{parents.map((p) => t(`agents.subAgents.parent.${p}`)).join(', ')}</span>
                    <span>{restrictionCount === 0 ? t('agents.subAgents.toolsInherited') : t('agents.subAgents.toolsRestricted', { count: restrictionCount })}</span>
                  </div>
                </div>
                <ToggleSwitch
                  checked={enabled}
                  ariaLabel={t('agents.subAgents.enabled')}
                  onChange={(on) => {
                    const id = normalizeSubAgentID(sub.id || '')
                    if (!id) return
                    const nextParents = on ? SUB_AGENT_PARENT_KEYS.filter((p) => p === agent || parents.includes(p)) : parents.filter((p) => p !== agent)
                    onChange((cur) => upsertSubAgent(cur, normalizeSubAgent({ ...sub, parents: nextParents, enabled: true }), id))
                  }}
                />
                <button type="button" onClick={() => { const id = normalizeSubAgentID(sub.id || ''); if (id) setEditing({ id, value: normalizeSubAgent(sub) }) }} className="nova-icon-button flex h-7 w-7 shrink-0 items-center justify-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]" aria-label={t('agents.subAgents.edit')}>
                  <Edit3 className="h-3.5 w-3.5" />
                </button>
                <button type="button" onClick={() => setDeleteTarget(sub)} className="nova-icon-button flex h-7 w-7 shrink-0 items-center justify-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] text-[var(--nova-text-muted)] hover:text-[var(--nova-danger)]" aria-label={t('agents.subAgents.delete')}>
                  <Trash2 className="h-3.5 w-3.5" />
                </button>
              </div>
            )
          })}
        </div>
      )}
      <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-[11px] leading-5 text-[var(--nova-text-faint)]">
        {t('agents.subAgents.note')}
      </div>

      <Dialog open={Boolean(editing)} onOpenChange={(open) => { if (!open) setEditing(null) }}>
        {editing && (
          <DialogContent className="nova-panel flex max-h-[min(760px,calc(100vh-2rem))] flex-col overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] p-0 text-[var(--nova-text)] shadow-[var(--nova-shadow)]">
            <DialogHeader className="shrink-0 gap-1 border-b border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-4 py-3 text-left">
              <DialogTitle className="text-sm">{editing.value.name || editing.value.id || t('agents.subAgents.untitled')}</DialogTitle>
              <DialogDescription className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.subAgents.dialogDescription')}</DialogDescription>
            </DialogHeader>
            <div className="@container/agent-settings min-h-0 flex-1 overflow-y-auto px-4 py-4">
              <SubAgentEditor
                agent={agent}
                subAgent={editing.value}
                toolRows={availableToolRows}
                profiles={profiles}
                onChange={(patch) => setEditing((cur) => cur ? { ...cur, value: normalizeSubAgent({ ...cur.value, ...patch }) } : cur)}
              />
            </div>
            <DialogFooter className="mx-0 mb-0 shrink-0 border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-4 py-3">
              <button type="button" onClick={() => { onChange((cur) => upsertSubAgent(cur, normalizeSubAgent(editing.value), editing.id)); setEditing(null) }} className="nova-nav-item rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-1.5 text-xs text-[var(--nova-text)] hover:bg-[var(--nova-hover)]">
                {t('agents.subAgents.done')}
              </button>
            </DialogFooter>
          </DialogContent>
        )}
      </Dialog>

      <AlertDialog open={deleteTarget !== null} onOpenChange={(open) => { if (!open) setDeleteTarget(null) }}>
        <AlertDialogContent size="sm" className="border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text)] shadow-[var(--nova-shadow)]">
          <AlertDialogHeader>
            <AlertDialogTitle>{t('agents.subAgents.deleteTitle')}</AlertDialogTitle>
            <AlertDialogDescription>{t('agents.subAgents.deleteDescription')}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t('common.cancel')}</AlertDialogCancel>
            <button type="button" onClick={() => deleteSelected(false)} className="nova-nav-item rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-1.5 text-xs text-[var(--nova-text)] hover:bg-[var(--nova-hover)]">
              {t('agents.subAgents.deleteCurrentParent')}
            </button>
            <AlertDialogAction variant="destructive" onClick={() => deleteSelected(true)}>{t('agents.subAgents.deleteEverywhere')}</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </section>
  )
}

function SubAgentEditor({ agent, subAgent, toolRows, profiles, onChange }: {
  agent: SubAgentParentKey; subAgent: SubAgentConfig; toolRows: AgentToolDefinition[]
  profiles: Array<{ id: string; label: string }>; onChange: (patch: Partial<SubAgentConfig>) => void
}) {
  const { t } = useTranslation()
  const parentSet = new Set(effectiveParents(subAgent))
  const tools = subAgent.tools ?? {}
  const model = subAgent.model ?? {}
  const setModel = (patch: Partial<AgentModelOverride>) => onChange({ model: { ...model, ...patch } })
  const setTool = (key: ToolKey, value: boolean | null) => {
    const next: AgentToolOverride = { ...tools }
    if (value === null) delete next[key]; else next[key] = value
    onChange({ tools: next })
  }

  return (
    <div className="flex flex-col gap-3">
      <div className="grid gap-3 @xl/agent-settings:grid-cols-2">
        <Field label={t('agents.subAgents.id')}><Input aria-label={t('agents.subAgents.id')} value={subAgent.id ?? ''} onChange={(e) => onChange({ id: normalizeSubAgentID(e.target.value) })} className="h-7 text-xs" /></Field>
        <Field label={t('agents.subAgents.name')}><Input aria-label={t('agents.subAgents.name')} value={subAgent.name ?? ''} onChange={(e) => onChange({ name: e.target.value })} className="h-7 text-xs" /></Field>
      </div>
      <div className="grid gap-3 @xl/agent-settings:grid-cols-2">
        <Field label={t('agents.subAgents.description')}><Input aria-label={t('agents.subAgents.description')} value={subAgent.description ?? ''} onChange={(e) => onChange({ description: e.target.value })} className="h-7 text-xs" /></Field>
        <Field label={t('agents.field.modelProfile')}>
          <Select value={model.profile_id || '__inherit__'} onValueChange={(id) => setModel({ profile_id: id === '__inherit__' ? '' : id })}>
            <SelectTrigger size="sm" className="w-full" aria-label={t('agents.field.modelProfile')}><SelectValue /></SelectTrigger>
            <SelectContent><SelectGroup>
              <SelectItem value="__inherit__">{t('agents.option.inherit')}</SelectItem>
              {profiles.map((p) => <SelectItem key={p.id} value={p.id}>{p.label}</SelectItem>)}
            </SelectGroup></SelectContent>
          </Select>
        </Field>
      </div>
      <Field label={t('agents.subAgents.prompt')}>
        <Textarea autoResize aria-label={t('agents.subAgents.prompt')} value={subAgent.system_prompt ?? ''} onChange={(e) => onChange({ system_prompt: e.target.value })} placeholder={t('agents.subAgents.promptPlaceholder')} className="min-h-28 resize-y text-xs leading-5" />
      </Field>
      <Field label={t('agents.field.thinkingLevel')}>
        <Select value={model.thinking_level || '__inherit__'} onValueChange={(l) => setModel({ thinking_level: l === '__inherit__' ? '' : l })}>
          <SelectTrigger size="sm" className="w-full" aria-label={t('agents.field.thinkingLevel')}><SelectValue /></SelectTrigger>
          <SelectContent><SelectGroup>
            <SelectItem value="__inherit__">{t('agents.option.inherit')}</SelectItem>
            {THINKING_LEVELS.map((l) => <SelectItem key={l} value={l}>{t(`agents.thinkingLevel.${l}`)}</SelectItem>)}
          </SelectGroup></SelectContent>
        </Select>
      </Field>
      <div>
        <div className="mb-1.5 text-[var(--nova-text-muted)]">{t('agents.subAgents.parents')}</div>
        <div className="flex flex-wrap gap-2">
          {SUB_AGENT_PARENT_KEYS.map((p) => (
            <label key={p} className="inline-flex items-center gap-1.5 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 py-1 text-[11px] text-[var(--nova-text-muted)]">
              <input type="checkbox" checked={parentSet.has(p)} onChange={(e) => {
                const next = new Set(parentSet)
                if (e.target.checked) next.add(p); else next.delete(p)
                onChange({ parents: SUB_AGENT_PARENT_KEYS.filter((k) => next.has(k)) })
              }} />
              {t(`agents.subAgents.parent.${p}`)}
            </label>
          ))}
        </div>
        {!parentSet.has(agent) && <div className="mt-1.5 text-[11px] text-[var(--nova-danger)]">{t('agents.subAgents.notAvailableForCurrent')}</div>}
      </div>
      <div>
        <div className="mb-1.5 text-[var(--nova-text-muted)]">{t('agents.subAgents.tools')}</div>
        <div className="grid gap-2 @xl/agent-settings:grid-cols-2">
          {toolRows.map((tool) => {
            const explicit = tools[tool.key]
            const inherited = explicit == null
            const parentAllows = tool.allowed && tool.availability !== 'unavailable'
            return (
              <div key={tool.key} className="flex min-w-0 items-center gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 py-1.5">
                <span className="min-w-0 flex-1 truncate text-[11px]">{t(tool.titleKey)}</span>
                {!parentAllows && <span className="shrink-0 rounded bg-[var(--nova-danger-bg)] px-1.5 py-0.5 text-[10px] text-[var(--nova-danger)]">{t('agents.skills.unavailable')}</span>}
                {parentAllows ? (
                  <SwitchWithInheritance checked={Boolean(inherited || explicit)} onChange={(c) => setTool(tool.key, c)} ariaLabel={t(tool.titleKey)} inherited={inherited} onReset={!inherited ? () => setTool(tool.key, null) : undefined} />
                ) : (
                  <span className="inline-flex shrink-0 items-center gap-1.5">
                    <Switch checked={false} disabled aria-label={t(tool.titleKey)} />
                    {inherited ? <span className="w-7 text-center text-[10px] leading-none text-[var(--nova-text-faint)]">{t('agents.badge.inherited')}</span>
                      : <button type="button" onClick={() => setTool(tool.key, null)} className="w-7 text-center text-[10px] leading-none text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]">{t('agents.badge.overridden')}</button>}
                  </span>
                )}
              </div>
            )
          })}
        </div>
      </div>
    </div>
  )
}
