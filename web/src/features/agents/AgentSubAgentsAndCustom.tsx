import { useEffect, useMemo, useState } from 'react'
import { Archive, Bot, ChevronDown, ChevronRight, Database, Edit3, Pin, Plus, ScrollText, Trash2, Wrench } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { SectionedNavigation, type SectionedNavigationGroup } from '@/components/navigation/sectioned-navigation'
import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle } from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { SidebarGroupAction } from '@/components/ui/sidebar'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { imageAPIProfileID, imageAPIProfileLabel, imageAPIProfilesWithDefault } from '@/features/settings/image-profiles'
import { modelEndpointID, modelProfileID, modelProfileLabel, modelProfilesWithDefault, selectableModelProfiles } from '@/features/settings/model-profiles'
import { THINKING_LEVELS } from '@/features/settings/thinking-levels'
import type { AgentContextBinding, AgentDelegationPolicy, AgentModelOverride, AgentRuntimeKind, AgentSkillOverride, AgentSkillPolicy, AgentToolOverride, CustomAgentConfig, LayeredSettings, Settings, SettingsLayer, SubAgentConfig } from '@/features/settings/types'
import { createAgentCommandID, type SkillSummary } from '@/lib/api'
import { AGENTS, contractForRuntimeKind, runtimeKindForContract, SUB_AGENT_PARENT_KEYS, type AgentToolDefinition, type AgentViewDefinition, type SubAgentParentKey, type ToolKey, type VisibleAgentKey } from './agent-registry'
import { AgentSelect, ConfigSection, EmptyHint, Field, mergeAgentModelOverride, mergeAgentPromptOverride, MutedNote, ReadonlyPromptSourceBlock, SwitchWithInheritance, ToggleSwitch } from './AgentSections'

export type AgentSelectionID = VisibleAgentKey | `custom:${string}`
type Translate = (key: string, options?: Record<string, unknown>) => string
const CUSTOM_KINDS: AgentRuntimeKind[] = ['general', 'ide', 'interactive_story', 'image']
const unique = (values: string[]) => [...new Set(values)]
const pillCls = (on: boolean) => `shrink-0 rounded-[var(--nova-radius)] border px-1.5 py-0.5 text-[10px] ${on ? 'border-[var(--nova-success)]/30 bg-[var(--nova-success-bg)] text-[var(--nova-success)]' : 'border-[var(--nova-danger)]/30 bg-[var(--nova-danger-bg)] text-[var(--nova-danger)]'}`
const normSubID = (v: string) => v.trim().toLowerCase().replace(/[^a-z0-9_-]+/g, '-').replace(/[-_]{2,}/g, '-').replace(/^[-_]+|[-_]+$/g, '')
const subParents = (s: SubAgentConfig): SubAgentParentKey[] => (s.parents?.length ? SUB_AGENT_PARENT_KEYS.filter((p) => s.parents!.includes(p)) : [])
const normSub = (v: SubAgentConfig): SubAgentConfig => ({ ...v, id: normSubID(v.id || ''), name: v.name ?? '', description: v.description ?? '', system_prompt: v.system_prompt ?? '', parents: subParents(v) })
const upsertSub = (cur: SubAgentConfig[], next: SubAgentConfig, prevID?: string) => {
  const nID = normSubID(next.id || ''), oID = normSubID(prevID || nID)
  return nID ? [...cur.filter((s) => { const id = normSubID(s.id || ''); return id !== nID && id !== oID }), next] : cur
}
const fmtProfiles = (m: Map<string, string>, t: Translate) => Array.from(m, ([id, label]) => ({ id, label: id === 'default' ? t('agents.option.defaultProfile', { label }) : t('agents.option.profile', { id, label }) }))

export function buildProfileOptions(draft: Settings, effective: Settings, t: Translate) {
  const endpoints = new Map((effective.model_endpoints ?? []).map((e) => [modelEndpointID(e), e]))
  const models = new Map(modelProfilesWithDefault(effective).map((p) => [modelProfileID(p), p]))
  for (const e of draft.model_endpoints ?? []) { const id = modelEndpointID(e); endpoints.set(id, { ...endpoints.get(id), ...e }) }
  for (const p of draft.model_profiles ?? []) { const id = modelProfileID(p); models.set(id, { ...models.get(id), ...p }) }
  const settings = { ...effective, model_endpoints: [...endpoints.values()], model_profiles: [...models.values()] }, m = new Map<string, string>()
  selectableModelProfiles(settings).forEach((p) => { const id = modelProfileID(p); if (id) m.set(id, modelProfileLabel(p)) })
  if (modelProfilesWithDefault(settings).length === 0) m.set('default', t('agents.option.defaultModel'))
  return fmtProfiles(m, t)
}

export function buildImageProfileOptions(draft: Settings, effective: Settings, t: Translate) {
  const m = new Map<string, string>()
  for (const p of [...imageAPIProfilesWithDefault(effective), ...(draft.image_api_profiles ?? [])]) { const id = imageAPIProfileID(p); if (id) m.set(id, imageAPIProfileLabel(p)) }
  return fmtProfiles(m, t)
}

export function resolveInheritedImageProfileID(layered: LayeredSettings | null, layer: SettingsLayer): string {
  let v = 'default'
  for (const s of layer === 'workspace' ? [layered?.default, layered?.global, layered?.user] : [layered?.default, layered?.global]) { const c = s?.default_image_api_profile_id?.trim(); if (c) v = c }
  return v
}

export function skillOverrideToPolicy(value: AgentSkillOverride): AgentSkillPolicy {
  const pinned: string[] = [], blocked: string[] = []
  for (const [name, enabled] of Object.entries(value)) if (enabled) pinned.push(name); else if (enabled === false) blocked.push(name)
  return { mode: 'managed', pinned, blocked }
}

export function cloneBuiltInAgent(seed: CustomAgentConfig & { id: string }, layered: LayeredSettings, effective: Settings): CustomAgentConfig & { id: string } {
  const kind = runtimeKindForContract(seed.contract) ?? 'ide'
  const prompt = mergeAgentPromptOverride(effective.agent_prompts?.default ?? {}, effective.agent_prompts?.[kind] ?? {})
  const flow = layered.builtin_agent_prompt_sources?.[kind]?.sources?.find((s) => s.field === 'flow_prompt')?.content ?? layered.builtin_agent_prompt_blocks?.[kind]?.editable_system_prompt ?? ''
  const model = mergeAgentModelOverride(effective.agent_models?.default ?? {}, effective.agent_models?.[kind] ?? {})
  const ctx = layered.resolved_agent_contexts?.[kind]
  return {
    ...seed, runtime: kind === 'ide' || kind === 'general' || kind === 'interactive_story' ? structuredClone(effective.agent_runtimes?.[kind] ?? { selected: 'native' }) : undefined,
    instructions: [prompt.flow_prompt?.trim() || flow.trim(), prompt.system_prompt?.trim()].filter(Boolean).join('\n\n## Additional Agent Rules\n\n'),
    model: { ...model, profile_id: model.profile_id || 'default' },
    tools: Object.fromEntries((layered.resolved_agent_tool_manifests?.[kind] ?? []).map((e) => [e.capability, e.allowed])) as AgentToolOverride,
    tool_guidance: {}, skill_policy: skillOverrideToPolicy({ ...(effective.agent_skills?.default ?? {}), ...(effective.agent_skills?.[kind] ?? {}) }),
    runtime_context: ctx ? { compaction_enabled: ctx.compaction_enabled, compaction_threshold: ctx.compaction_threshold, checkpoint_guidance: ctx.checkpoint_guidance, tool_result_context_enabled: ctx.tool_result_context_enabled, max_fragment_bytes: ctx.max_fragment_bytes, max_total_injected_bytes: ctx.max_total_injected_bytes, max_fragments: ctx.max_fragments, max_metadata_field_bytes: ctx.max_metadata_field_bytes, max_provider_input_bytes: ctx.max_provider_input_bytes } : {},
    context_bindings: [], delegation: { mode: 'compatible', agent_ids: [] }, image_api_profile_id: kind === 'image' ? effective.default_image_api_profile_id || 'default' : undefined,
  }
}

export const findCustomAgent = (settings: Settings, id: string) => id ? settings.custom_agents?.find((a) => a.id === id) : undefined
export const isVisibleCustomAgent = (a: CustomAgentConfig) => Boolean(a.id && a.name && runtimeKindForContract(a.contract) && a.enabled !== false)
export function mergeCustomAgentViews(parent: CustomAgentConfig[] = [], child: CustomAgentConfig[] = []) {
  const m = new Map<string, CustomAgentConfig>()
  for (const a of [...parent, ...child]) if (a.id) m.set(a.id, a)
  return [...m.values()]
}
export function updateCustomAgent(settings: Settings, effective: CustomAgentConfig, mutate: (a: CustomAgentConfig) => CustomAgentConfig): Settings {
  const agents = [...(settings.custom_agents ?? [])], i = agents.findIndex((a) => a.id === effective.id), next = mutate(i >= 0 ? agents[i] : { ...effective })
  if (i >= 0) agents[i] = next; else agents.push(next)
  return { ...settings, custom_agents: agents }
}

export function AgentSubAgentSection({ agent, toolRows, generalSettings, effectiveGeneralSettings, subAgents, effectiveSubAgents, profiles, onGeneralChange, onChange }: {
  agent: SubAgentParentKey; toolRows: AgentToolDefinition[]; generalSettings: Settings['general_sub_agents']; effectiveGeneralSettings: Settings['general_sub_agents']
  subAgents: SubAgentConfig[]; effectiveSubAgents: SubAgentConfig[]; profiles: Array<{ id: string; label: string }>
  onGeneralChange: (agent: SubAgentParentKey, value: boolean | null) => void; onChange: (updater: (cur: SubAgentConfig[]) => SubAgentConfig[]) => void
}) {
  const { t } = useTranslation()
  const [deleteTarget, setDeleteTarget] = useState<SubAgentConfig | null>(null), [editing, setEditing] = useState<{ id: string; value: SubAgentConfig } | null>(null)
  const availTools = toolRows.filter((tool) => tool.availableToSubAgents)
  const allMerged = useMemo(() => { const m = new Map<string, SubAgentConfig>(); for (const s of [...effectiveSubAgents, ...subAgents]) { const n = normSub(s); if (n.id) m.set(n.id, n) } return [...m.values()] }, [effectiveSubAgents, subAgents])
  const visible = useMemo(() => allMerged.filter((s) => subParents(s).includes(agent)), [agent, allMerged])
  const genExplicit = generalSettings?.[agent], genEnabled = effectiveGeneralSettings?.[agent] ?? effectiveGeneralSettings?.default ?? false

  const deleteSelected = (everywhere: boolean) => {
    const deleteID = normSubID(deleteTarget?.id || ''); if (!deleteTarget || !deleteID) return
    const base = visible.find((s) => normSubID(s.id || '') === deleteID) ?? deleteTarget
    onChange((cur) => !everywhere ? upsertSub(cur, normSub({ ...base, enabled: true, parents: subParents(base).filter((p) => p !== agent) }), deleteID)
      : cur.some((s) => normSubID(s.id || '') === deleteID) ? cur.filter((s) => normSubID(s.id || '') !== deleteID) : upsertSub(cur, normSub({ ...base, enabled: false, parents: [] }), deleteID))
    if (editing?.id === deleteID) setEditing(null); setDeleteTarget(null)
  }

  const editSub = editing?.value, editParents = new Set(editSub ? subParents(editSub) : []), editTools = editSub?.tools ?? {}, editModel = editSub?.model ?? {}
  const patchEdit = (p: Partial<SubAgentConfig>) => setEditing((cur) => cur ? { ...cur, value: normSub({ ...cur.value, ...p }) } : cur)
  const patchEditModel = (p: Partial<AgentModelOverride>) => patchEdit({ model: { ...editModel, ...p } })
  const patchEditTool = (key: ToolKey, v: boolean | null) => { const next: AgentToolOverride = { ...editTools }; if (v === null) delete next[key]; else next[key] = v; patchEdit({ tools: next }) }
  const cardCls = 'rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2'

  return (
    <ConfigSection icon={Bot} title={t('agents.section.subAgents')} action={
      <button type="button" onClick={() => {
        const used = new Set(allMerged.map((s) => s.id).filter(Boolean))
        let nextID = `subagent-${Date.now()}`; for (let i = 1; i < 1000; i++) if (!used.has(`subagent-${i}`)) { nextID = `subagent-${i}`; break }
        setEditing({ id: nextID, value: { id: nextID, name: t('agents.subAgents.newName'), description: t('agents.subAgents.newDescription'), system_prompt: t('agents.subAgents.newPrompt'), enabled: true, parents: [agent], model: {}, tools: {} } })
      }} className="nova-nav-item ml-auto inline-flex items-center gap-1.5 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2.5 py-1 text-[11px] text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]"><Plus className="h-3.5 w-3.5" />{t('agents.subAgents.add')}</button>
    }>
      <div className={`${cardCls} flex min-w-0 items-center gap-2`}>
        <Bot className="mt-0.5 h-4 w-4 shrink-0 text-[var(--nova-text-muted)]" />
        <div className="min-w-0 flex-1">
          <div className="flex min-w-0 flex-wrap items-center gap-2"><span className="font-medium">{t('agents.subAgents.general.title')}</span><span className={pillCls(genEnabled)}>{t(genEnabled ? 'agents.option.on' : 'agents.option.off')}</span></div>
          <div className="mt-1 text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.subAgents.general.description')}</div>
        </div>
        <SwitchWithInheritance checked={Boolean(genEnabled)} onChange={(c) => onGeneralChange(agent, c)} ariaLabel={t('agents.subAgents.general.enabled')} inherited={genExplicit == null} onReset={genExplicit != null ? () => onGeneralChange(agent, null) : undefined} />
      </div>
      {visible.length === 0 ? <EmptyHint>{t('agents.subAgents.empty')}</EmptyHint> : <div className="flex flex-col gap-2">{visible.map((sub, i) => {
        const parents = subParents(sub), avail = parents.includes(agent), enabled = (sub.enabled ?? true) && avail, restricted = Object.values(sub.tools ?? {}).filter((v) => v === false).length
        return <div key={`${sub.id || 'subagent'}:${i}`} data-subagent-id={sub.id} className={`${cardCls} flex min-w-0 items-center gap-2`}>
          <Bot className="h-4 w-4 shrink-0 text-[var(--nova-text-muted)]" />
          <div className="min-w-0 flex-1">
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <span className="min-w-0 truncate font-medium">{sub.name || sub.id || t('agents.subAgents.untitled')}</span>
              <span className={pillCls(enabled)}>{t(enabled ? 'agents.option.on' : 'agents.option.off')}</span>
              {!avail && <span className="shrink-0 rounded bg-[var(--nova-danger-bg)] px-1.5 py-0.5 text-[10px] text-[var(--nova-danger)]">{t('agents.subAgents.unavailableShort')}</span>}
            </div>
            <div className="mt-1 flex min-w-0 flex-wrap gap-x-2 gap-y-1 text-[11px] text-[var(--nova-text-faint)]"><span className="max-w-full font-mono break-all">{sub.id}</span><span>{parents.map((p) => t(`agents.subAgents.parent.${p}`)).join(', ')}</span><span>{restricted === 0 ? t('agents.subAgents.toolsInherited') : t('agents.subAgents.toolsRestricted', { count: restricted })}</span></div>
          </div>
          <ToggleSwitch checked={enabled} ariaLabel={t('agents.subAgents.enabled')} onChange={(on) => { const id = normSubID(sub.id || ''); if (id) onChange((cur) => upsertSub(cur, normSub({ ...sub, parents: on ? SUB_AGENT_PARENT_KEYS.filter((p) => p === agent || parents.includes(p)) : parents.filter((p) => p !== agent), enabled: true }), id)) }} />
          <button type="button" onClick={() => { const id = normSubID(sub.id || ''); if (id) setEditing({ id, value: normSub(sub) }) }} className="nova-icon-button flex h-7 w-7 shrink-0 items-center justify-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]" aria-label={t('agents.subAgents.edit')}><Edit3 className="h-3.5 w-3.5" /></button>
          <button type="button" onClick={() => setDeleteTarget(sub)} className="nova-icon-button flex h-7 w-7 shrink-0 items-center justify-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] text-[var(--nova-text-muted)] hover:text-[var(--nova-danger)]" aria-label={t('agents.subAgents.delete')}><Trash2 className="h-3.5 w-3.5" /></button>
        </div>
      })}</div>}
      <MutedNote>{t('agents.subAgents.note')}</MutedNote>

      <Dialog open={Boolean(editing)} onOpenChange={(open) => { if (!open) setEditing(null) }}>
        {editing && editSub && <DialogContent className="nova-panel flex max-h-[min(760px,calc(100vh-2rem))] flex-col overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] p-0 text-[var(--nova-text)] shadow-[var(--nova-shadow)]">
          <DialogHeader className="shrink-0 gap-1 border-b border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-4 py-3 text-left"><DialogTitle className="text-sm">{editSub.name || editSub.id || t('agents.subAgents.untitled')}</DialogTitle><DialogDescription className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.subAgents.dialogDescription')}</DialogDescription></DialogHeader>
          <div className="@container/agent-settings min-h-0 flex-1 overflow-y-auto px-4 py-4"><div className="flex flex-col gap-3">
            <div className="grid gap-3 @xl/agent-settings:grid-cols-2">
              {([['id', 'agents.subAgents.id', (v: string) => normSubID(v)], ['name', 'agents.subAgents.name', (v: string) => v], ['description', 'agents.subAgents.description', (v: string) => v]] as const).map(([k, l, norm]) => (
                <Field key={k} label={t(l)}><Input aria-label={t(l)} value={editSub[k] ?? ''} onChange={(e) => patchEdit({ [k]: norm(e.target.value) })} className="h-7 text-xs" /></Field>
              ))}
              <Field label={t('agents.field.modelProfile')}><AgentSelect value={editModel.profile_id || '__inherit__'} triggerClassName="w-full" ariaLabel={t('agents.field.modelProfile')} options={[{ value: '__inherit__', label: t('agents.option.inherit') }, ...profiles.map((p) => ({ value: p.id, label: p.label }))]} onChange={(id) => patchEditModel({ profile_id: id === '__inherit__' ? '' : id })} /></Field>
            </div>
            <Field label={t('agents.subAgents.prompt')}><Textarea autoResize aria-label={t('agents.subAgents.prompt')} value={editSub.system_prompt ?? ''} onChange={(e) => patchEdit({ system_prompt: e.target.value })} placeholder={t('agents.subAgents.promptPlaceholder')} className="min-h-28 resize-y text-xs leading-5" /></Field>
            <Field label={t('agents.field.thinkingLevel')}><AgentSelect value={editModel.thinking_level || '__inherit__'} triggerClassName="w-full" ariaLabel={t('agents.field.thinkingLevel')} options={[{ value: '__inherit__', label: t('agents.option.inherit') }, ...THINKING_LEVELS.map((l) => ({ value: l, label: t(`agents.thinkingLevel.${l}`) }))]} onChange={(l) => patchEditModel({ thinking_level: l === '__inherit__' ? '' : l })} /></Field>
            <div>
              <div className="mb-1.5 text-[var(--nova-text-muted)]">{t('agents.subAgents.parents')}</div>
              <div className="flex flex-wrap gap-2">{SUB_AGENT_PARENT_KEYS.map((p) => <label key={p} className="inline-flex items-center gap-1.5 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 py-1 text-[11px] text-[var(--nova-text-muted)]"><input type="checkbox" checked={editParents.has(p)} onChange={(e) => { const next = new Set(editParents); if (e.target.checked) next.add(p); else next.delete(p); patchEdit({ parents: SUB_AGENT_PARENT_KEYS.filter((k) => next.has(k)) }) }} />{t(`agents.subAgents.parent.${p}`)}</label>)}</div>
              {!editParents.has(agent) && <div className="mt-1.5 text-[11px] text-[var(--nova-danger)]">{t('agents.subAgents.notAvailableForCurrent')}</div>}
            </div>
            <div>
              <div className="mb-1.5 text-[var(--nova-text-muted)]">{t('agents.subAgents.tools')}</div>
              <div className="grid gap-2 @xl/agent-settings:grid-cols-2">{availTools.map((tool) => {
                const explicit = editTools[tool.key], inherited = explicit == null, parentAllows = tool.allowed && tool.availability !== 'unavailable'
                return <div key={tool.key} className="flex min-w-0 items-center gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 py-1.5">
                  <span className="min-w-0 flex-1 truncate text-[11px]">{t(tool.titleKey)}</span>
                  {!parentAllows && <span className="shrink-0 rounded bg-[var(--nova-danger-bg)] px-1.5 py-0.5 text-[10px] text-[var(--nova-danger)]">{t('agents.skills.unavailable')}</span>}
                  {parentAllows ? <SwitchWithInheritance checked={Boolean(inherited || explicit)} onChange={(c) => patchEditTool(tool.key, c)} ariaLabel={t(tool.titleKey)} inherited={inherited} onReset={!inherited ? () => patchEditTool(tool.key, null) : undefined} />
                    : <span className="inline-flex shrink-0 items-center gap-1.5"><Switch checked={false} disabled aria-label={t(tool.titleKey)} />{inherited ? <span className="w-7 text-center text-[10px] leading-none text-[var(--nova-text-faint)]">{t('agents.badge.inherited')}</span> : <button type="button" onClick={() => patchEditTool(tool.key, null)} className="w-7 text-center text-[10px] leading-none text-[var(--nova-text-muted)] hover:text-[var(--nova-text)]">{t('agents.badge.overridden')}</button>}</span>}
                </div>
              })}</div>
            </div>
          </div></div>
          <DialogFooter className="mx-0 mb-0 shrink-0 border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-4 py-3"><button type="button" onClick={() => { onChange((cur) => upsertSub(cur, normSub(editing.value), editing.id)); setEditing(null) }} className="nova-nav-item rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-1.5 text-xs text-[var(--nova-text)] hover:bg-[var(--nova-hover)]">{t('agents.subAgents.done')}</button></DialogFooter>
        </DialogContent>}
      </Dialog>

      <AlertDialog open={deleteTarget !== null} onOpenChange={(open) => { if (!open) setDeleteTarget(null) }}>
        <AlertDialogContent size="sm" className="border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text)] shadow-[var(--nova-shadow)]">
          <AlertDialogHeader><AlertDialogTitle>{t('agents.subAgents.deleteTitle')}</AlertDialogTitle><AlertDialogDescription>{t('agents.subAgents.deleteDescription')}</AlertDialogDescription></AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t('common.cancel')}</AlertDialogCancel>
            <button type="button" onClick={() => deleteSelected(false)} className="nova-nav-item rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-1.5 text-xs text-[var(--nova-text)] hover:bg-[var(--nova-hover)]">{t('agents.subAgents.deleteCurrentParent')}</button>
            <AlertDialogAction variant="destructive" onClick={() => deleteSelected(true)}>{t('agents.subAgents.deleteEverywhere')}</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </ConfigSection>
  )
}

export function CustomAgentBehaviorSection({ instructions, runtimeContract, outputProtocol, onChange }: { instructions: string; runtimeContract?: string; outputProtocol?: string; onChange: (v: string) => void }) {
  const { t } = useTranslation()
  return <ConfigSection icon={ScrollText} title={t('agents.section.behavior')} border={false}>
    <label className="grid gap-1.5 text-xs"><span className="font-medium text-[var(--nova-text)]">{t('agents.custom.instructions')}</span><span className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.custom.instructionsDescription')}</span><Textarea autoResize value={instructions} onChange={(e) => onChange(e.target.value)} placeholder={t('agents.custom.instructionsPlaceholder')} className="min-h-48 resize-y text-sm leading-relaxed" /></label>
    <ReadonlyPromptSourceBlock title={t('agents.prompt.source.runtime_contract')} content={runtimeContract} />
    <ReadonlyPromptSourceBlock title={t('agents.prompt.source.output_protocol')} content={outputProtocol} />
  </ConfigSection>
}

export function AgentToolGuidanceSection({ rows, value, onChange }: { rows: AgentToolDefinition[]; value: Record<string, string>; onChange: (v: Record<string, string>) => void }) {
  const { t } = useTranslation()
  const known = useMemo(() => unique(rows.filter((r) => r.allowed).flatMap((r) => r.toolNames)).sort(), [rows])
  const [selected, setSelected] = useState(''), [exact, setExact] = useState('')
  const toolNames = unique([...known, ...Object.keys(value), ...(selected ? [selected] : [])]).sort()
  const active = toolNames.includes(selected) ? selected : toolNames[0] || ''
  return <ConfigSection icon={Wrench} title={t('agents.section.toolGuidance')}>
    <p className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.toolGuidance.note')}</p>
    <div className="flex flex-col gap-2 @xl/agent-settings:flex-row"><Input value={exact} onChange={(e) => setExact(e.target.value)} maxLength={128} placeholder={t('agents.toolGuidance.exactPlaceholder')} /><Button type="button" variant="outline" disabled={!exact.trim()} onClick={() => { setSelected(exact.trim()); setExact('') }}><Plus />{t('agents.toolGuidance.addExact')}</Button></div>
    {active ? <div className="grid gap-3 @xl/agent-settings:grid-cols-[minmax(180px,0.35fr)_minmax(0,1fr)]">
      <AgentSelect value={active} size="default" triggerClassName="w-full" ariaLabel={t('agents.toolGuidance.tool')} options={toolNames.map((n) => ({ value: n, label: n }))} onChange={setSelected} />
      <Textarea autoResize value={value[active] ?? ''} placeholder={t('agents.toolGuidance.placeholder')} className="min-h-28 resize-y text-xs leading-5" onChange={(e) => { const next = { ...value }; if (e.target.value.trim()) next[active] = e.target.value; else delete next[active]; onChange(next) }} />
    </div> : <EmptyHint>{t('agents.toolGuidance.empty')}</EmptyHint>}
  </ConfigSection>
}

export function AgentSkillPolicySection({ skills, value, onChange, allowExplicit = true }: { skills: SkillSummary[]; value: AgentSkillPolicy; onChange: (v: AgentSkillPolicy) => void; allowExplicit?: boolean }) {
  const { t } = useTranslation()
  const [query, setQuery] = useState('')
  const mode = value.mode ?? 'managed', pinned = value.pinned ?? [], blocked = value.blocked ?? [], needle = query.trim().toLowerCase()
  const results = needle ? skills.filter((s) => `${s.name}\n${s.description}`.toLowerCase().includes(needle)).slice(0, 20) : []
  const setState = (name: string, st: 'pinned' | 'blocked' | 'default') => onChange({ mode, pinned: st === 'pinned' ? unique([...pinned, name]) : pinned.filter((i) => i !== name), blocked: st === 'blocked' ? unique([...blocked, name]) : blocked.filter((i) => i !== name) })
  return <ConfigSection icon={Pin} title={t('agents.section.skills')}>
    <div className="grid gap-3 @xl/agent-settings:grid-cols-[220px_minmax(0,1fr)]">
      <AgentSelect value={mode} size="default" triggerClassName="w-full" ariaLabel={t('agents.skills.policy')} options={[{ value: 'managed', label: t('agents.skills.policyManaged') }, ...(allowExplicit ? [{ value: 'explicit', label: t('agents.skills.policyExplicit') }] : [])]} onChange={(next) => onChange({ ...value, mode: next as AgentSkillPolicy['mode'] })} />
      <Input value={query} onChange={(e) => setQuery(e.target.value)} placeholder={t('agents.skills.searchPlaceholder')} />
    </div>
    <p className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.skills.policyNote')}</p>
    <div className="flex flex-wrap gap-1.5">
      {pinned.map((n) => <button key={`p:${n}`} type="button" onClick={() => setState(n, 'default')} className="max-w-full rounded border border-[var(--nova-success)]/30 px-2 py-1 text-left font-mono text-[10px] break-all text-[var(--nova-success)]">/{n} ×</button>)}
      {blocked.map((n) => <button key={`b:${n}`} type="button" onClick={() => setState(n, 'default')} className="max-w-full rounded border border-[var(--nova-danger)]/30 px-2 py-1 text-left font-mono text-[10px] break-all text-[var(--nova-danger)]">/{n} ×</button>)}
      {!pinned.length && !blocked.length && <span className="text-[11px] text-[var(--nova-text-faint)]">{t('agents.skills.noExceptions')}</span>}
    </div>
    {results.length > 0 && <div className="grid gap-2 @3xl/agent-settings:grid-cols-2">{results.map((s) => <div key={`${s.scope}:${s.name}`} className="flex min-w-0 items-center gap-2 rounded-[var(--nova-radius)] border border-[var(--nova-border)] px-3 py-2">
      <div className="min-w-0 flex-1"><div className="truncate font-mono text-xs">/{s.name}</div><div className="truncate text-[10px] text-[var(--nova-text-faint)]">{s.description}</div></div>
      <Button type="button" size="xs" variant={pinned.includes(s.name) ? 'secondary' : 'ghost'} onClick={() => setState(s.name, 'pinned')}>{t('agents.skills.pin')}</Button>
      <Button type="button" size="xs" variant={blocked.includes(s.name) ? 'destructive' : 'ghost'} onClick={() => setState(s.name, 'blocked')}>{t('agents.skills.block')}</Button>
    </div>)}</div>}
  </ConfigSection>
}

export function AgentDelegationPolicySection({ value, runtimeKind, subAgents, onChange }: { value: AgentDelegationPolicy; runtimeKind: string; subAgents: SubAgentConfig[]; onChange: (v: AgentDelegationPolicy) => void }) {
  const { t } = useTranslation()
  const mode = value.mode ?? 'compatible', selected = value.agent_ids ?? []
  const candidates = [{ id: 'general-purpose', name: t('agents.subAgents.general.title'), description: t('agents.subAgents.general.description') }, ...subAgents.filter((i) => i.enabled !== false && i.id && i.parents?.includes(runtimeKind)).map((i) => ({ id: i.id!, name: i.name || i.id!, description: i.description || '' }))]
  return <ConfigSection icon={Bot} title={t('agents.section.delegation')} border={false}>
    <AgentSelect value={mode} size="default" triggerClassName="max-w-xs" ariaLabel={t('agents.delegation.policy')} options={['compatible', 'selected', 'disabled'].map((m) => ({ value: m, label: t(`agents.delegation.${m}`) }))} onChange={(next) => onChange({ ...value, mode: next as AgentDelegationPolicy['mode'] })} />
    <p className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.delegation.note')}</p>
    {mode === 'selected' && <div className="grid gap-2 @3xl/agent-settings:grid-cols-2">{candidates.map((c) => <label key={c.id} className="flex items-center gap-3 rounded-[var(--nova-radius)] border border-[var(--nova-border)] px-3 py-2">
      <div className="min-w-0 flex-1"><div className="truncate text-xs font-medium">{c.name}</div><div className="truncate text-[10px] text-[var(--nova-text-faint)]">{c.description}</div></div>
      <Switch checked={selected.includes(c.id)} onCheckedChange={(en) => onChange({ mode: 'selected', agent_ids: en ? unique([...selected, c.id]) : selected.filter((id) => id !== c.id) })} />
    </label>)}</div>}
  </ConfigSection>
}

export function AgentContextBindingsSection({ value, onChange }: { value: AgentContextBinding[]; onChange: (v: AgentContextBinding[]) => void }) {
  const { t } = useTranslation()
  const [openID, setOpenID] = useState('')
  const add = () => { let i = value.length + 1; while (value.some((x) => x.id === `context-${i}`)) i++; const next: AgentContextBinding = { id: `context-${i}`, name: t('agents.contextBindings.newName'), purpose: 'apply user-authored Agent context', slot: 'stable', content: '', hard_limit_bytes: 262144 }; onChange([...value, next]); setOpenID(next.id) }
  const update = (id: string, patch: Partial<AgentContextBinding>) => onChange(value.map((i) => i.id === id ? { ...i, ...patch } : i))
  return <ConfigSection icon={Database} title={t('agents.section.contextBindings')} border={false} action={<Button type="button" size="xs" variant="ghost" className="ml-auto" onClick={add}><Plus />{t('agents.contextBindings.add')}</Button>}>
    <p className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.contextBindings.note')}</p>
    {!value.length ? <EmptyHint>{t('agents.contextBindings.empty')}</EmptyHint> : value.map((b) => {
      const open = openID === b.id
      return <div key={b.id} className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)]">
        <button type="button" onClick={() => setOpenID(open ? '' : b.id)} className="flex w-full items-center gap-2 px-3 py-2 text-left">{open ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}<span className="min-w-0 flex-1 truncate text-xs font-medium">{b.name || b.id}</span><span className="text-[10px] uppercase text-[var(--nova-text-faint)]">{t(`agents.contextBindings.slot.${b.slot || 'stable'}`)}</span></button>
        {open && <div className="grid gap-3 border-t border-[var(--nova-border)] p-3 @xl/agent-settings:grid-cols-2">
          <Input value={b.name ?? ''} aria-label={t('agents.contextBindings.name')} placeholder={t('agents.contextBindings.name')} onChange={(e) => update(b.id, { name: e.target.value })} />
          <AgentSelect value={b.slot ?? 'stable'} size="default" triggerClassName="w-full" ariaLabel={t('agents.contextBindings.slot')} options={['stable', 'session', 'turn'].map((s) => ({ value: s, label: t(`agents.contextBindings.slot.${s}`) }))} onChange={(slot) => update(b.id, { slot: slot as AgentContextBinding['slot'] })} />
          <Input value={b.purpose ?? ''} aria-label={t('agents.contextBindings.purpose')} placeholder={t('agents.contextBindings.purpose')} onChange={(e) => update(b.id, { purpose: e.target.value })} className="col-span-full" />
          <Textarea autoResize value={b.content} aria-label={t('agents.contextBindings.content')} placeholder={t('agents.contextBindings.content')} onChange={(e) => update(b.id, { content: e.target.value })} className="col-span-full min-h-36 resize-y font-mono text-xs" />
          <label className="flex items-center gap-2 text-[11px] text-[var(--nova-text-faint)]">{t('agents.contextBindings.hardLimit')}<Input type="number" min={1024} max={16777216} value={b.hard_limit_bytes ?? 262144} onChange={(e) => update(b.id, { hard_limit_bytes: Number(e.target.value) || 262144 })} /></label>
          <Button type="button" variant="ghost" className="justify-self-end text-[var(--nova-danger)]" onClick={() => onChange(value.filter((i) => i.id !== b.id))}><Trash2 />{t('common.delete')}</Button>
        </div>}
      </div>
    })}
  </ConfigSection>
}

export function AgentList({ active, customAgents, onSelect, onCreate }: { active: AgentSelectionID; customAgents: CustomAgentConfig[]; onSelect: (a: AgentSelectionID) => void; onCreate: (k: AgentRuntimeKind) => void }) {
  const { t } = useTranslation()
  const groups = new Map<string, Array<{ id: AgentSelectionID; agent: AgentViewDefinition; title: string; description: string }>>()
  const createKind = runtimeKindForContract(customAgents.find((a) => `custom:${a.id}` === active)?.contract) ?? CUSTOM_KINDS.find((k) => k === active) ?? 'ide'
  for (const agent of AGENTS) (groups.get(agent.groupKey) ?? (groups.set(agent.groupKey, []), groups.get(agent.groupKey)!)).push({ id: agent.key, agent, title: t(agent.titleKey), description: t(agent.subtitleKey) })
  for (const c of customAgents) {
    const base = AGENTS.find((a) => a.key === runtimeKindForContract(c.contract))
    if (base && c.id) (groups.get(base.groupKey) ?? (groups.set(base.groupKey, []), groups.get(base.groupKey)!)).push({ id: `custom:${c.id}`, agent: base, title: c.name || c.id, description: c.description || t('agents.custom.contractValue', { agent: t(base.titleKey) }) })
  }
  const navGroups: SectionedNavigationGroup<AgentSelectionID>[] = Array.from(groups, ([group, agents]) => {
    const kind = CUSTOM_KINDS.find((k) => AGENTS.find((a) => a.key === k)?.groupKey === group), base = AGENTS.find((a) => a.key === kind)
    const createLabel = base ? t('agents.custom.createFor', { agent: t(base.titleKey) }) : ''
    return { id: group, title: t(group), action: kind ? <Tooltip><TooltipTrigger asChild><SidebarGroupAction type="button" aria-label={createLabel} onClick={() => onCreate(kind)}><Plus aria-hidden="true" /></SidebarGroupAction></TooltipTrigger><TooltipContent side="right">{createLabel}</TooltipContent></Tooltip> : undefined, items: agents.map(({ id, title, description, agent }) => ({ id, title, description, icon: agent.icon })) }
  })
  return <div className="nova-embedded-sidebar flex h-full min-h-0 flex-col bg-sidebar text-sidebar-foreground">
    <div className="px-2 pt-2 pb-1"><Button type="button" variant="ghost" className="h-9 w-full justify-start rounded-md px-2 text-xs text-sidebar-foreground/80 hover:bg-sidebar-accent hover:text-sidebar-accent-foreground" onClick={() => onCreate(createKind)}><Plus data-icon="inline-start" />{t('agents.custom.create')}</Button></div>
    <div className="min-h-0 flex-1 overflow-y-auto"><SectionedNavigation groups={navGroups} activeId={active} onSelect={onSelect} /></div>
  </div>
}

export function AgentHeader({ agent, customAgent, onArchive }: { agent: AgentViewDefinition; customAgent?: CustomAgentConfig; onArchive?: () => void }) {
  const { t } = useTranslation(), Icon = agent.icon
  return <header className="flex flex-col gap-2">
    <div className="flex items-start gap-3">
      <div className="flex size-10 shrink-0 items-center justify-center rounded-[var(--nova-radius)] bg-[var(--nova-surface-2)]"><Icon className="size-5 text-[var(--nova-text-muted)]" /></div>
      <div className="min-w-0 flex-1"><h1 className="break-words text-lg font-semibold text-balance">{customAgent?.name || t(agent.titleKey)}</h1><p className="mt-1 break-words text-xs leading-relaxed text-muted-foreground">{customAgent?.description || t(agent.subtitleKey)}</p></div>
    </div>
    {customAgent && <div className="flex items-center justify-between gap-3"><p className="min-w-0 text-xs text-muted-foreground">{t('agents.custom.inherits', { agent: t(agent.titleKey) })}</p>{onArchive && <Button type="button" variant="ghost" size="sm" className="shrink-0 text-[var(--nova-text-muted)]" onClick={onArchive}><Archive className="h-3.5 w-3.5" />{t('agents.custom.archive')}</Button>}</div>}
  </header>
}

export function CreateCustomAgentDialog({ open, initialRuntimeKind, onOpenChange, onCreate }: { open: boolean; initialRuntimeKind: AgentRuntimeKind; onOpenChange: (o: boolean) => void; onCreate: (a: CustomAgentConfig & { id: string }) => void }) {
  const { t } = useTranslation()
  const [name, setName] = useState(''), [description, setDescription] = useState(''), [kind, setKind] = useState<AgentRuntimeKind>('ide')
  useEffect(() => { if (open) { setName(''); setDescription(''); setKind(initialRuntimeKind) } }, [initialRuntimeKind, open])
  return <Dialog open={open} onOpenChange={onOpenChange}>
    <DialogContent className="nova-panel border text-[var(--nova-text)]">
      <DialogHeader><DialogTitle>{t('agents.custom.createTitle')}</DialogTitle><DialogDescription>{t('agents.custom.createDescription')}</DialogDescription></DialogHeader>
      <div className="grid gap-4">
        <label className="grid gap-1.5 text-xs"><span className="font-medium">{t('agents.custom.baseKind')}</span><AgentSelect value={kind} size="default" triggerClassName="" ariaLabel={t('agents.custom.baseKind')} options={CUSTOM_KINDS.map((k) => ({ value: k, label: t(AGENTS.find((a) => a.key === k)!.titleKey) }))} onChange={(v) => setKind(v as AgentRuntimeKind)} /></label>
        <label className="grid gap-1.5 text-xs"><span className="font-medium">{t('agents.custom.name')}</span><Input value={name} maxLength={80} onChange={(e) => setName(e.target.value)} autoFocus /></label>
        <label className="grid gap-1.5 text-xs"><span className="font-medium">{t('agents.custom.description')}</span><Textarea autoResize value={description} maxLength={320} onChange={(e) => setDescription(e.target.value)} /></label>
      </div>
      <DialogFooter>
        <Button type="button" variant="ghost" onClick={() => onOpenChange(false)}>{t('common.cancel')}</Button>
        <Button type="button" disabled={!name.trim()} onClick={() => { const n = name.trim(); if (!n) return; onCreate({ id: `custom-${createAgentCommandID()}`, name: n, description: description.trim() || t('agents.custom.defaultDescription'), contract: contractForRuntimeKind(kind), enabled: true }); onOpenChange(false) }}>{t('agents.custom.create')}</Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>
}
