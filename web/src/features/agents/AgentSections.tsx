import { useEffect, useState, type ReactElement, type ReactNode } from 'react'
import { Brain, Check, ChevronDown, ChevronRight, Cpu, FolderOpen, ImagePlus, ScrollText, Wrench, type LucideIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { FormField } from '@/components/forms/form-field'
import { FormSectionHeader } from '@/components/forms/form-section-header'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { checkAgentEngine, fetchAgentEngines, fetchEngineModels } from '@/features/agent-runtime/api'
import { useRuntimeProfiles } from '@/features/agent-runtime/api-profiles'
import { AGENT_ENGINE_IDS, resolveRuntimePreferences, runtimeModelFromKey, runtimeModelKey, type AgentEngineID, type EngineDescriptor, type EngineModels, type RuntimePreferences } from '@/features/agent-runtime/types'
import { normalizeThinkingLevel, THINKING_LEVELS } from '@/features/settings/thinking-levels'
import type { AgentContextOverride, AgentModelOverride, AgentPromptBlocks, AgentPromptOverride, AgentPromptSource, AgentToolOverride, ResolvedAgentContextSettings, Settings } from '@/features/settings/types'
import type { AgentToolDefinition, ToolKey, VisibleAgentKey } from './agent-registry'

export type SelectOpt = { value: string; label: string; disabled?: boolean }
const CHECKPOINT_MAX = 1000
const hasText = (v?: string) => v !== undefined && v !== ''
const BUDGET_FIELDS = [
  ['max_fragment_bytes', 'agents.field.maxFragmentKB', 1, 16384, 1, 1024],
  ['max_total_injected_bytes', 'agents.field.maxInjectedKB', 1, 65536, 1, 1024],
  ['max_fragments', 'agents.field.maxContextFragments', 1, 4096, 1, 1],
  ['max_metadata_field_bytes', 'agents.field.maxContextMetadataKB', 1, 64, 1, 1024],
  ['max_provider_input_bytes', 'agents.field.maxProviderInputKB', 129, 65536, 128, 1024],
] as const
const ENGINE_KEYS = {
  native: ['', ''],
  codex: ['agentRuntime.sharedCodexHome', 'agentRuntime.loginInTerminal'],
  claude: ['agentRuntime.sharedClaudeHome', 'agentRuntime.claudeLoginInTerminal'],
  grok: ['agentRuntime.sharedGrokHome', 'agentRuntime.grokLoginInTerminal'],
  antigravity: ['agentRuntime.sharedAntigravityHome', 'agentRuntime.antigravityLoginInTerminal'],
} as const

export const mergeAgentModelOverride = (parent: AgentModelOverride, child: AgentModelOverride): AgentModelOverride => ({ profile_id: child.profile_id || parent.profile_id, temperature: child.temperature ?? parent.temperature, thinking_level: child.thinking_level || parent.thinking_level })
export const mergeAgentPromptOverride = (parent: AgentPromptOverride, child: AgentPromptOverride): AgentPromptOverride => ({ flow_prompt: child.flow_prompt?.trim() ? child.flow_prompt : parent.flow_prompt, system_prompt: child.system_prompt?.trim() ? child.system_prompt : parent.system_prompt })

export const MutedNote = ({ children }: { children: ReactNode }) => <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-[11px] leading-5 text-[var(--nova-text-faint)]">{children}</div>
export const EmptyHint = ({ children }: { children: ReactNode }) => <div className="rounded-[var(--nova-radius)] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-3 text-[11px] text-[var(--nova-text-faint)]">{children}</div>

export function AgentSelect({ value, onChange, options, ariaLabel, placeholder, disabled, size = 'sm', triggerClassName = 'min-w-0 flex-1', contentClassName, popper }: {
  value: string; onChange: (v: string) => void; options: SelectOpt[]; ariaLabel?: string; placeholder?: string; disabled?: boolean; size?: 'sm' | 'default'; triggerClassName?: string; contentClassName?: string; popper?: boolean
}) {
  return <Select value={value} disabled={disabled} onValueChange={onChange}><SelectTrigger size={size} className={triggerClassName} aria-label={ariaLabel}><SelectValue placeholder={placeholder} /></SelectTrigger><SelectContent position={popper ? 'popper' : undefined} align={popper ? 'start' : undefined} className={contentClassName}><SelectGroup>{options.map((o) => <SelectItem key={o.value} value={o.value} disabled={o.disabled}>{o.label}</SelectItem>)}</SelectGroup></SelectContent></Select>
}

export const ConfigSection = ({ icon, title, action, border = true, children }: { icon: LucideIcon; title: string; action?: ReactNode; border?: boolean; children: ReactNode }) => (
  <section className={`flex flex-col gap-3 pb-5 ${border ? 'border-b border-[var(--nova-border)]' : ''}`}>
    {action ? <div className="flex min-w-0 flex-wrap items-center gap-2"><FormSectionHeader icon={icon} title={title} />{action}</div> : <FormSectionHeader icon={icon} title={title} />}
    {children}
  </section>
)

function InheritanceStatus({ label, inherited, onReset }: { label: string; inherited: boolean; onReset?: () => void }) {
  const { t } = useTranslation()
  return <span className="inline-flex min-w-0 flex-wrap items-center gap-2 text-xs text-muted-foreground">
    <span>{t(inherited ? 'agents.badge.inherited' : 'agents.badge.customized')}</span>
    {!inherited && onReset && <Button type="button" variant="ghost" size="xs" onClick={onReset} aria-label={t('agents.action.restoreField', { field: label })}>{t('agents.action.restoreInheritance')}</Button>}
  </span>
}

export const Field = ({ label, inherited, onReset, children }: { label: string; inherited?: boolean; onReset?: () => void; children: ReactNode }) => (
  <FormField label={label}><div className="flex min-w-0 flex-col gap-2"><div className="flex min-w-0 flex-wrap items-center gap-2">{children}</div>{inherited !== undefined && <InheritanceStatus label={label} inherited={inherited} onReset={onReset} />}</div></FormField>
)

export function ToggleSwitch({ checked, onChange, ariaLabel, statusLabel }: { checked: boolean; onChange: (c: boolean) => void; ariaLabel: string; statusLabel?: string }) {
  const { t } = useTranslation()
  const dot = (statusLabel || t(checked ? 'agents.option.on' : 'agents.option.off')) === t('agents.option.default') ? 'bg-[var(--nova-text-faint)]' : checked ? 'bg-[var(--nova-success)]' : 'bg-[var(--nova-danger)]'
  return <span className="inline-flex shrink-0 items-center gap-1.5"><Switch checked={checked} onCheckedChange={onChange} aria-label={ariaLabel} /><span aria-hidden="true" className={`size-1.5 shrink-0 rounded-full ${dot}`} /></span>
}

export const SwitchWithInheritance = ({ checked, onChange, ariaLabel, statusLabel, inherited, onReset }: { checked: boolean; onChange: (c: boolean) => void; ariaLabel: string; statusLabel?: string; inherited: boolean; onReset?: () => void }) => (
  <span className="inline-flex max-w-full flex-wrap items-center gap-2"><ToggleSwitch checked={checked} onChange={onChange} ariaLabel={ariaLabel} statusLabel={statusLabel} /><InheritanceStatus label={ariaLabel} inherited={inherited} onReset={onReset} /></span>
)

export function AgentConfigurationDisclosure({ id, icon: Icon, title, summary, defaultOpen = false, headingLevel = 2, children }: {
  id: string; icon: LucideIcon; title: string; summary: string; defaultOpen?: boolean; headingLevel?: 2 | 3; children: ReactNode
}): ReactNode {
  const Heading = headingLevel === 2 ? 'h2' : 'h3'
  return (
    <Collapsible defaultOpen={defaultOpen} data-agent-configuration-section={id} className="min-w-0 border-b border-[var(--nova-border)] pb-4 last:border-b-0">
      <Heading><CollapsibleTrigger asChild>
        <button type="button" aria-label={title} className="group/configuration flex min-h-11 w-full items-center gap-3 rounded-[var(--nova-radius)] py-2 text-left outline-none transition-colors hover:bg-[var(--nova-hover)] focus-visible:ring-2 focus-visible:ring-ring/50 motion-reduce:transition-none">
          <Icon className="size-4 shrink-0 text-[var(--nova-text-muted)]" />
          <span className="min-w-0 flex-1"><span className="block text-sm font-semibold text-[var(--nova-text)]">{title}</span><span className="mt-1 block text-xs font-normal leading-relaxed text-[var(--nova-text-muted)]">{summary}</span></span>
          <ChevronDown aria-hidden="true" className="size-4 shrink-0 text-[var(--nova-text-faint)] transition-transform group-data-[state=open]/configuration:rotate-180 motion-reduce:transition-none" />
        </button>
      </CollapsibleTrigger></Heading>
      <CollapsibleContent className="flex min-w-0 flex-col gap-6 pt-3 [&>section:last-child]:border-b-0 [&>section:last-child]:pb-0">{children}</CollapsibleContent>
    </Collapsible>
  )
}

export function ReadonlyPromptSourceBlock({ title, source, content = '' }: { title: string; source?: string; content?: string }): ReactElement {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  return (
    <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)]">
      <button type="button" onClick={() => setOpen((v) => !v)} className="flex w-full items-center gap-2 px-3 py-2 text-left" aria-expanded={open}>
        {open ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
        <span className="min-w-0 flex-1"><span className="block truncate text-[11px] font-medium">{title}</span>{source && <span className="block truncate text-[10px] text-[var(--nova-text-faint)]">{source}</span>}</span>
        <span className="rounded border border-[var(--nova-border)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-faint)]">{t('agents.prompt.badge.readonly')}</span>
      </button>
      {open && <pre className="max-h-64 overflow-auto whitespace-pre-wrap border-t border-[var(--nova-border)] p-3 text-[11px] leading-5 text-[var(--nova-text-faint)]">{content || '—'}</pre>}
    </div>
  )
}

export function AgentEngineSection({ value, inherited, onChange, beforeSwitch, onCatalog }: {
  value: RuntimePreferences; inherited: RuntimePreferences; onChange: (v: RuntimePreferences) => void; beforeSwitch: () => Promise<unknown>; onCatalog: (e: EngineDescriptor[]) => void
}) {
  const { t } = useTranslation()
  const resolved = resolveRuntimePreferences(inherited, value), selected = resolved.selected ?? 'native'
  const { profiles, failed: profilesFailed } = useRuntimeProfiles(selected)
  const [engines, setEngines] = useState<EngineDescriptor[]>([]), [models, setModels] = useState<EngineModels>({ items: [] }), [busy, setBusy] = useState(false), [error, setError] = useState('')
  const engine = engines.find((i) => i.id === selected), ready = engine?.status === 'ready'
  const settings = selected === 'native' ? undefined : resolved[selected], ownSettings = selected === 'native' ? undefined : value[selected]
  const execCfg = selected === 'codex' && resolved.codex?.sandbox ? { sandbox: resolved.codex.sandbox } : {}
  const ctxWindow = selected === 'grok' ? resolved.grok?.context_window : undefined
  const patch = ctxWindow ? { ...execCfg, context_window: ctxWindow } : execCfg
  const selectedProfile = profiles.find((i) => i.id === runtimeModelKey(settings)), model = models.items.find((i) => i.id === settings?.model)
  const source = settings?.profile_id ? 'denova' : 'cli', apiProfiles = selected === 'codex' || selected === 'claude'
  const [homeKey, loginKey] = ENGINE_KEYS[selected]

  useEffect(() => { if (engines.length) onCatalog(engines) }, [engines, onCatalog])
  useEffect(() => {
    let active = true
    void fetchAgentEngines().then(({ items }) => { if (active) setEngines(items) }).catch(() => { if (active) setError(t('agentRuntime.connectionFailed')) })
    return () => { active = false }
  }, [t])
  useEffect(() => {
    if (selected === 'native' || !ready) { setModels({ items: [] }); return }
    let active = true; setModels({ items: [] }); setError('')
    void fetchEngineModels(selected).then((next) => { if (active) setModels(next) }).catch(() => { if (active) setError(t('agentRuntime.connectionFailed')) })
    return () => { active = false }
  }, [engine, ready, selected, t])

  const act = async (fn: () => Promise<unknown>) => {
    setBusy(true); setError('')
    try { await fn() } catch (cause) { console.warn('[agent-runtime] configuration action failed', cause); setError(cause instanceof Error ? cause.message : t('agentRuntime.connectionFailed')) }
    finally { setBusy(false) }
  }
  const engineOpts = (engines.length ? engines : AGENT_ENGINE_IDS.map((id) => ({ id, name_key: `agentRuntime.${id}` }))).map((i) => ({ value: i.id, label: t(i.name_key) }))
  const modelOpts: SelectOpt[] = [
    ...(settings && !model && !selectedProfile ? [{ value: runtimeModelKey(settings), label: settings.profile_id ?? settings.model ?? '', disabled: true }] : []),
    ...(source === 'cli' ? models.items.map((i) => ({ value: `cli:${i.id}`, label: i.display_name, disabled: !ready })) : profiles.map((i) => ({ value: i.id, label: i.label }))),
  ]

  return (
    <AgentConfigurationDisclosure id="runtime" icon={Cpu} title={t('agentRuntime.title')} summary={[t(`agentRuntime.${selected}`), selected !== 'native' && (selectedProfile?.label ?? model?.display_name ?? settings?.profile_id ?? settings?.model)].filter(Boolean).join(' · ')} defaultOpen>
      <div className="grid min-w-0 gap-3 @xl/agent-settings:grid-cols-2">
        <Field label={t('agentRuntime.engine')} inherited={value.selected == null} onReset={value.selected ? () => void act(async () => { await beforeSwitch(); const next = { ...value }; delete next.selected; onChange(next) }) : undefined}>
          <AgentSelect value={selected} disabled={busy} ariaLabel={t('agentRuntime.engine')} options={engineOpts} onChange={(id) => void act(async () => { await beforeSwitch(); onChange({ ...value, selected: id as AgentEngineID }) })} />
        </Field>
        {selected !== 'native' && <Field label={t(settings?.profile_id ? 'agentRuntime.cliConnection' : 'agentRuntime.connection')}>
          <Badge variant="secondary" role="status">{ready && <Check className="text-[var(--nova-success)]" />}{t(`agentRuntime.status.${engine?.status ?? 'unchecked'}`)}</Badge>
          <Button size="sm" variant="outline" disabled={busy} onClick={() => void act(async () => { const checked = await checkAgentEngine(selected); setEngines((items) => items.map((i) => i.id === checked.id ? checked : i)) })}>{t('agentRuntime.check')}</Button>
        </Field>}
      </div>
      {selected !== 'native' && <>
        {apiProfiles && <Field label={t('agentRuntime.modelSource')}>
          <ToggleGroup type="single" variant="outline" size="sm" value={source} disabled={busy} aria-label={t('agentRuntime.modelSource')} className="max-w-full flex-wrap" onValueChange={(next) => {
            if (!next || next === source) return
            const key = next === 'denova' ? profiles[0]?.id : `cli:${models.default_id || models.items[0]?.id || ''}`
            if (key && key !== 'cli:') onChange({ ...value, [selected]: { ...patch, ...runtimeModelFromKey(key) } })
          }}>
            <ToggleGroupItem value="cli" disabled={source !== 'cli' && (!ready || !models.items.length)}>{t('agentRuntime.cliModels')}</ToggleGroupItem>
            <ToggleGroupItem value="denova" disabled={source !== 'denova' && !profiles.length}>{t('agentRuntime.apiModels')}</ToggleGroupItem>
          </ToggleGroup>
        </Field>}
        {apiProfiles && !profiles.length && <p className="text-xs text-muted-foreground">{t(selected === 'codex' ? 'agentRuntime.codexProfilesHint' : 'agentRuntime.claudeProfilesHint')}</p>}
        <p className="text-xs leading-relaxed text-[var(--nova-text-muted)]">{t(settings?.profile_id ? 'agentRuntime.apiProfileHint' : homeKey)}</p>
        {engine?.reason_key && <p className="text-xs leading-relaxed text-[var(--nova-text-muted)]">{t(engine.reason_key)}</p>}
        {!settings?.profile_id && engine?.status === 'auth_required' && <p role="status" className="text-xs leading-relaxed text-[var(--nova-text-muted)]">{t(loginKey)}</p>}
        <div className="grid min-w-0 gap-3 @xl/agent-settings:grid-cols-2">
          <Field label={t('agentRuntime.model')} inherited={ownSettings == null} onReset={ownSettings ? () => { const next = { ...value }; delete next[selected]; onChange(next) } : undefined}>
            <AgentSelect value={runtimeModelKey(settings)} disabled={busy || (source === 'cli' ? !ready : !profiles.length)} ariaLabel={t('agentRuntime.model')} placeholder={t('agentRuntime.chooseModel')} popper contentClassName="w-(--radix-select-trigger-width) max-w-[calc(100vw-2rem)]" options={modelOpts} onChange={(key) => onChange({ ...value, [selected]: { ...patch, ...runtimeModelFromKey(key) } })} />
          </Field>
          {model && model.efforts.length > 0 && <Field label={t('agentRuntime.effort')}><AgentSelect value={settings?.effort ?? 'default'} disabled={busy} ariaLabel={t('agentRuntime.effort')} options={[{ value: 'default', label: t('agentRuntime.defaultEffort') }, ...model.efforts.map((e) => ({ value: e, label: e }))]} onChange={(effort) => onChange({ ...value, [selected]: { ...patch, model: model.id, ...(effort === 'default' ? {} : { effort }) } })} /></Field>}
          {selected === 'grok' && model && <Field label={t('agentRuntime.contextWindow')}><AgentSelect value={ctxWindow ? String(ctxWindow) : 'default'} disabled={busy} ariaLabel={t('agentRuntime.contextWindow')} options={[{ value: 'default', label: t('agentRuntime.defaultContextWindow') }, ...[256000, 500000, 1000000].map((s) => ({ value: String(s), label: `${s / 1000}K` }))]} onChange={(size) => onChange({ ...value, grok: { model: model.id, ...(settings?.effort ? { effort: settings.effort } : {}), ...(size === 'default' ? {} : { context_window: Number(size) }) } })} /></Field>}
        </div>
      </>}
      <div className="flex flex-col gap-1.5 text-[11px] leading-relaxed text-[var(--nova-text-faint)]">
        <p>{t('agentRuntime.defaultsOnly')}</p>
        {selected !== 'native' && <p>{t(selected === 'grok' || selected === 'antigravity' ? 'agentRuntime.policy.cliTools' : 'agentRuntime.policy.providedToolsWithoutApproval')}</p>}
      </div>
      {profilesFailed && <p role="alert" className="text-xs text-destructive">{t('agentRuntime.profilesFailed')}</p>}
      {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
    </AgentConfigurationDisclosure>
  )
}

export function AgentModelSection({ value, inherited, profiles, onChange }: { value: AgentModelOverride; inherited: AgentModelOverride; profiles: Array<{ id: string; label: string }>; onChange: (p: Partial<AgentModelOverride>) => void }) {
  const { t } = useTranslation()
  const hasProfile = hasText(value.profile_id), hasThinking = hasText(value.thinking_level)
  return <ConfigSection icon={Brain} title={t('agents.section.model')}>
    <div className="grid gap-3 @xl/agent-settings:grid-cols-2">
      <Field label={t('agents.field.modelProfile')} inherited={!hasProfile} onReset={hasProfile ? () => onChange({ profile_id: '' }) : undefined}><AgentSelect value={hasProfile ? value.profile_id || 'default' : inherited.profile_id || 'default'} ariaLabel={t('agents.field.modelProfile')} options={profiles.map((p) => ({ value: p.id, label: p.label }))} onChange={(profile_id) => onChange({ profile_id })} /></Field>
      <Field label={t('agents.field.thinkingLevel')} inherited={!hasThinking} onReset={hasThinking ? () => onChange({ thinking_level: '' }) : undefined}><AgentSelect value={normalizeThinkingLevel(hasThinking ? value.thinking_level : inherited.thinking_level) ?? 'default'} ariaLabel={t('agents.field.thinkingLevel')} options={THINKING_LEVELS.map((l) => ({ value: l, label: t(`agents.thinkingLevel.${l}`) }))} onChange={(thinking_level) => onChange({ thinking_level })} /></Field>
    </div>
  </ConfigSection>
}

export function AgentImageModelSection({ value, inherited, profiles, onChange }: { value: string; inherited: string; profiles: Array<{ id: string; label: string }>; onChange: (id: string) => void }) {
  const { t } = useTranslation()
  const has = hasText(value)
  return <ConfigSection icon={ImagePlus} title={t('agents.section.imageModel')}>
    <Field label={t('agents.field.imageModelProfile')} inherited={!has} onReset={has ? () => onChange('') : undefined}><AgentSelect value={has ? value : inherited || 'default'} ariaLabel={t('agents.field.imageModelProfile')} options={profiles.map((p) => ({ value: p.id, label: p.label }))} onChange={onChange} /></Field>
    <MutedNote>{t('agents.imageModel.note')}</MutedNote>
  </ConfigSection>
}

export function AgentToolSection({ value, rows, onChange }: { value: AgentToolOverride; rows: AgentToolDefinition[]; onChange: (key: ToolKey, v: boolean | null) => void }) {
  const { t } = useTranslation()
  return <ConfigSection icon={Wrench} title={t('agents.section.tools')}>
    {rows.length === 0 ? <EmptyHint>—</EmptyHint> : <div className="flex flex-col">{rows.map((tool) => {
      const Icon = tool.icon, explicit = value[tool.key], inherited = explicit === undefined
      const isCheck = tool.availability === 'runtime_check', isUnavail = tool.availability === 'unavailable'
      const availLabel = isCheck ? t('agents.tool.availability.runtimeCheck') : isUnavail ? t('agents.skills.unavailable') : ''
      const availHint = isUnavail && tool.unavailableReasonKey ? t(tool.unavailableReasonKey) : availLabel
      return <div key={tool.key} className="flex min-h-16 min-w-0 flex-wrap items-center gap-3 border-b border-[var(--nova-border)] py-3 last:border-b-0">
        <Icon className="h-4 w-4 shrink-0 text-[var(--nova-text-muted)]" />
        <div className="min-w-0 flex-1 basis-40">
          <div className="flex min-w-0 items-center gap-2">
            <span className="min-w-0 break-words font-medium">{t(tool.titleKey)}</span>
            {(isCheck || isUnavail) && <span className={`shrink-0 rounded px-1.5 py-0.5 text-[10px] ${isUnavail ? 'bg-[var(--nova-danger-bg)] text-[var(--nova-danger)]' : 'bg-[var(--nova-warning-bg)] text-[var(--nova-warning)]'}`}>{availLabel}</span>}
          </div>
          <div className="mt-0.5 truncate text-[11px] text-[var(--nova-text-faint)]">{tool.toolNames.length > 0 ? tool.toolNames.join(' / ') : t(tool.subtitleKey)}</div>
          {isUnavail && availHint && <div className="mt-0.5 truncate text-[10px] text-[var(--nova-danger)]">{availHint}</div>}
        </div>
        <SwitchWithInheritance checked={Boolean(inherited ? tool.allowed : explicit)} onChange={(c) => onChange(tool.key, c)} ariaLabel={t(tool.titleKey)} inherited={inherited} onReset={!inherited ? () => onChange(tool.key, null) : undefined} />
      </div>
    })}</div>}
  </ConfigSection>
}

export function AgentContextSection({ agent, effective, resolved }: { agent: VisibleAgentKey; effective: Settings; resolved?: ResolvedAgentContextSettings }) {
  const { t } = useTranslation()
  const comp = resolved ? t('agents.context.compactionValue', { threshold: Math.round(resolved.compaction_threshold * 100) }) : '-'
  const rows = agent === 'ide' ? [[t('agents.context.currentBook'), 'workspace'], [t('agents.context.defaultTeller'), effective.ide_story_teller_id || 'rhythm'], [t('agents.context.sessionContext'), comp]]
    : agent === 'interactive_story' ? [[t('agents.context.storyState'), 'story jsonl'], [t('agents.context.teller'), t('agents.context.currentStoryTeller')], [t('agents.context.sessionContext'), comp]]
      : [[t('agents.context.inputSource'), t('agents.context.inputSourceValue')], [t('agents.context.outputShape'), t('agents.context.outputShapeValue')], [t('agents.context.historyBoundary'), comp]]
  return <ConfigSection icon={FolderOpen} title={t('agents.section.context')} border={false}>
    <div className="grid gap-2 @xl/agent-settings:grid-cols-3">{rows.map(([title, val]) => <div key={title} className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2">
      <div className="flex items-center gap-1.5 text-[var(--nova-text)]"><Check className="h-3.5 w-3.5 text-[var(--nova-accent-green)]" /><span className="font-medium">{title}</span></div>
      <div className="mt-1 truncate text-[11px] text-[var(--nova-text-faint)]">{val}</div>
    </div>)}</div>
  </ConfigSection>
}

export function AgentPromptSection({ value, inherited, builtin, blocks, sources, onChange }: {
  value: AgentPromptOverride; inherited: AgentPromptOverride; builtin: string; blocks?: AgentPromptBlocks; sources?: AgentPromptSource[]; onChange: (p: Partial<AgentPromptOverride>) => void
}) {
  const { t } = useTranslation()
  const list: AgentPromptSource[] = sources?.length ? sources : [
    ...(blocks?.runtime_contract ? [{ id: 'runtime_contract', title: 'Runtime Contract', source: 'Denova runtime', content: blocks.runtime_contract }] : []),
    ...(blocks?.output_protocol ? [{ id: 'output_protocol', title: 'Output Format', source: 'Denova runtime', content: blocks.output_protocol }] : []),
    { id: 'flow', title: 'Flow Rules', source: 'Denova built-in', content: blocks?.editable_system_prompt || builtin || '', editable: true, field: 'flow_prompt' },
    { id: 'custom', title: 'Custom Rules', source: 'user/workspace config', content: '', editable: true, field: 'system_prompt' },
  ]
  const custom = list.find((s) => s.editable && s.field === 'system_prompt')
  const renderEditor = (src: AgentPromptSource) => {
    const field = src.field!, has = Boolean(value[field]?.trim()), title = t(`agents.prompt.source.${src.id}`, { defaultValue: src.title })
    return <Field label={title} inherited={!has} onReset={has ? () => onChange({ [field]: '' }) : undefined}><Textarea value={has ? value[field]! : inherited[field]?.trim() ? inherited[field]! : src.content ?? ''} aria-label={title} placeholder={t(field === 'system_prompt' ? 'agents.prompt.customPlaceholder' : 'agents.prompt.placeholder')} onChange={(e) => onChange({ [field]: e.target.value })} className="min-h-48 resize-y rounded-[var(--nova-radius)] text-sm leading-relaxed" /></Field>
  }
  return <section className="flex min-w-0 flex-col gap-6">
    {custom && renderEditor(custom)}
    <AgentConfigurationDisclosure id="prompt-sources" icon={ScrollText} headingLevel={3} title={t('agents.prompt.references')} summary={t('agents.prompt.referencesSummary')}>
      <div className="divide-y divide-[var(--nova-border)]">{list.filter((s) => s !== custom).map((src) => {
        const editable = Boolean(src.editable && src.field), customized = editable && Boolean(value[src.field!]?.trim())
        const title = t(`agents.prompt.source.${src.id}`, { defaultValue: src.title })
        return <Collapsible key={`${src.id}:${src.field ?? 'readonly'}`} className="min-w-0 py-2">
          <h4><CollapsibleTrigger className="group flex min-h-11 w-full items-center gap-3 rounded-[var(--nova-radius)] text-left hover:bg-[var(--nova-hover)] focus-visible:outline-2 focus-visible:outline-ring">
            <ChevronDown className="size-4 shrink-0 text-muted-foreground transition-transform group-data-[state=open]:rotate-180 motion-reduce:transition-none" />
            <span className="min-w-0 flex-1 break-words text-xs font-medium">{title}</span>
            <span className="shrink-0 text-xs font-normal text-muted-foreground">{t(customized ? 'agents.badge.customized' : editable ? 'agents.prompt.badge.editable' : 'agents.prompt.badge.readonly')}</span>
          </CollapsibleTrigger></h4>
          <CollapsibleContent className="min-w-0 pb-3 pt-2">
            {src.id === 'teller' && src.source && <p className="mb-2 text-xs text-muted-foreground">{src.source}</p>}
            {editable ? renderEditor(src) : src.content?.trim() ? <pre className="max-h-64 overflow-auto whitespace-pre-wrap break-words text-xs leading-relaxed text-muted-foreground">{src.content}</pre> : <p className="text-xs text-muted-foreground">{t('agents.prompt.empty')}</p>}
          </CollapsibleContent>
        </Collapsible>
      })}</div>
    </AgentConfigurationDisclosure>
  </section>
}

export function AgentRuntimeContextSection({ value, resolved, onChange, contextPolicy = true, inputBudget = true }: {
  contextPolicy?: boolean; inputBudget?: boolean; value: AgentContextOverride; resolved: ResolvedAgentContextSettings; onChange: (p: Partial<AgentContextOverride>) => void
}) {
  const { t } = useTranslation()
  const switchRow = (key: 'compaction_enabled' | 'tool_result_context_enabled', labelKey: string) => (
    <Field key={key} label={t(labelKey)}><SwitchWithInheritance checked={value[key] ?? resolved[key]} onChange={(c) => onChange({ [key]: c })} ariaLabel={t(labelKey)} inherited={value[key] == null} onReset={value[key] != null ? () => onChange({ [key]: null }) : undefined} /></Field>
  )
  return <ConfigSection icon={FolderOpen} title={t('agents.section.runtimeContext')}>
    <div className="grid gap-3 @xl/agent-settings:grid-cols-2">
      {contextPolicy && <>
        {switchRow('compaction_enabled', 'agents.field.compactionEnabled')}
        <Field label={t('agents.field.compactionThreshold')} inherited={value.compaction_threshold == null} onReset={value.compaction_threshold != null ? () => onChange({ compaction_threshold: null }) : undefined}>
          <Input type="number" aria-label={t('agents.field.compactionThreshold')} min={50} max={98} step={1} value={Math.round((value.compaction_threshold ?? resolved.compaction_threshold) * 100)} onChange={(e) => onChange({ compaction_threshold: e.target.value === '' ? null : Number(e.target.value) / 100 })} className="h-7 flex-1 text-xs" />
        </Field>
        {switchRow('tool_result_context_enabled', 'agents.field.toolResultContext')}
      </>}
      {inputBudget && BUDGET_FIELDS.map(([key, labelKey, min, max, step, scale]) => {
        const overridden = value[key] != null, raw = value[key] ?? resolved[key]
        return <Field key={key} label={t(labelKey)} inherited={!overridden} onReset={overridden ? () => onChange({ [key]: null }) : undefined}>
          <Input type="number" aria-label={t(labelKey)} min={min} max={max} step={step} value={scale === 1 ? raw : Math.round(raw / scale)} onChange={(e) => onChange({ [key]: e.target.value === '' ? null : Number(e.target.value) * scale })} className="h-7 flex-1 text-xs" />
        </Field>
      })}
    </div>
    <MutedNote>{contextPolicy && <>{t('agents.context.compactionNote')}<div className="mt-1">{t('agents.context.toolResultContextNote')}</div></>}{inputBudget && <div className="mt-1">{t('agents.context.assemblyBudgetNote')}</div>}</MutedNote>
  </ConfigSection>
}

export function AgentCheckpointSection({ value, resolved, sources = [], onChange }: { value: AgentContextOverride; resolved: ResolvedAgentContextSettings; sources?: AgentPromptSource[]; onChange: (p: Partial<AgentContextOverride>) => void }): ReactElement {
  const { t } = useTranslation()
  const overridden = value.checkpoint_guidance != null, guidance = value.checkpoint_guidance ?? resolved.checkpoint_guidance ?? ''
  return <ConfigSection icon={ScrollText} title={t('agents.section.checkpoint')}>
    <p className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.checkpoint.protocolNote')}</p>
    <div className="flex flex-col gap-2">{sources.map((s) => <ReadonlyPromptSourceBlock key={s.id} title={t(`agents.checkpoint.source.${s.id}`, { defaultValue: s.title })} source={s.source} content={s.content} />)}</div>
    <Field label={t('agents.field.checkpointGuidance')} inherited={!overridden} onReset={overridden ? () => onChange({ checkpoint_guidance: null }) : undefined}>
      <Textarea autoResize maxLength={CHECKPOINT_MAX * 2} value={guidance} aria-label={t('agents.field.checkpointGuidance')} placeholder={t('agents.checkpoint.guidancePlaceholder')} onChange={(e) => { const chars = Array.from(e.target.value); onChange({ checkpoint_guidance: chars.length <= CHECKPOINT_MAX ? e.target.value : chars.slice(0, CHECKPOINT_MAX).join('') }) }} className="min-h-32 min-w-0 flex-1 resize-y font-mono text-xs leading-5" />
    </Field>
    <div className="flex items-start justify-between gap-3 text-[10px] leading-4 text-[var(--nova-text-faint)]"><span>{t('agents.checkpoint.guidanceNote')}</span><span className="shrink-0">{Array.from(guidance).length}/{CHECKPOINT_MAX}</span></div>
  </ConfigSection>
}
