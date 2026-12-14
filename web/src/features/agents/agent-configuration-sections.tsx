import { Brain, Check, ChevronDown, FolderOpen, ImagePlus, ScrollText, Wrench } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Textarea } from '@/components/ui/textarea'
import type {
  AgentModelOverride, AgentPromptBlocks, AgentPromptOverride, AgentPromptSource, AgentToolOverride,
  ResolvedAgentContextSettings, Settings,
} from '@/features/settings/types'
import { normalizeThinkingLevel, THINKING_LEVELS } from '@/features/settings/thinking-levels'
import { AgentConfigurationDisclosure, Field, SectionTitle, SwitchWithInheritance } from './agent-form-controls'
import type { AgentToolDefinition, ToolKey, VisibleAgentKey } from './agent-registry'

const hasTextOverride = (v?: string) => v !== undefined && v !== ''

export function AgentModelSection({ value, inherited, profiles, onChange }: {
  value: AgentModelOverride; inherited: AgentModelOverride
  profiles: Array<{ id: string; label: string }>; onChange: (patch: Partial<AgentModelOverride>) => void
}) {
  const { t } = useTranslation()
  const hasProfile = hasTextOverride(value.profile_id)
  const hasThinking = hasTextOverride(value.thinking_level)
  return (
    <section className="flex flex-col gap-3 border-b border-[var(--nova-border)] pb-5">
      <SectionTitle icon={Brain} title={t('agents.section.model')} />
      <div className="grid gap-3 @xl/agent-settings:grid-cols-2">
        <Field label={t('agents.field.modelProfile')} inherited={!hasProfile} onReset={hasProfile ? () => onChange({ profile_id: '' }) : undefined}>
          <Select value={hasProfile ? value.profile_id || 'default' : inherited.profile_id || 'default'} onValueChange={(profile_id) => onChange({ profile_id })}>
            <SelectTrigger size="sm" className="min-w-0 flex-1" aria-label={t('agents.field.modelProfile')}><SelectValue /></SelectTrigger>
            <SelectContent><SelectGroup>{profiles.map((p) => <SelectItem key={p.id} value={p.id}>{p.label}</SelectItem>)}</SelectGroup></SelectContent>
          </Select>
        </Field>
        <Field label={t('agents.field.thinkingLevel')} inherited={!hasThinking} onReset={hasThinking ? () => onChange({ thinking_level: '' }) : undefined}>
          <Select value={normalizeThinkingLevel(hasThinking ? value.thinking_level : inherited.thinking_level) ?? 'default'} onValueChange={(thinking_level) => onChange({ thinking_level })}>
            <SelectTrigger size="sm" className="min-w-0 flex-1" aria-label={t('agents.field.thinkingLevel')}><SelectValue /></SelectTrigger>
            <SelectContent><SelectGroup>{THINKING_LEVELS.map((l) => <SelectItem key={l} value={l}>{t(`agents.thinkingLevel.${l}`)}</SelectItem>)}</SelectGroup></SelectContent>
          </Select>
        </Field>
      </div>
    </section>
  )
}

/** Selects the image provider profile used by generate_image. */
export function AgentImageModelSection({ value, inherited, profiles, onChange }: {
  value: string; inherited: string; profiles: Array<{ id: string; label: string }>; onChange: (profileID: string) => void
}) {
  const { t } = useTranslation()
  const hasOverride = hasTextOverride(value)
  return (
    <section className="flex flex-col gap-3 border-b border-[var(--nova-border)] pb-5">
      <SectionTitle icon={ImagePlus} title={t('agents.section.imageModel')} />
      <Field label={t('agents.field.imageModelProfile')} inherited={!hasOverride} onReset={hasOverride ? () => onChange('') : undefined}>
        <Select value={hasOverride ? value : inherited || 'default'} onValueChange={onChange}>
          <SelectTrigger size="sm" className="min-w-0 flex-1" aria-label={t('agents.field.imageModelProfile')}><SelectValue /></SelectTrigger>
          <SelectContent><SelectGroup>{profiles.map((p) => <SelectItem key={p.id} value={p.id}>{p.label}</SelectItem>)}</SelectGroup></SelectContent>
        </Select>
      </Field>
      <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-[11px] leading-5 text-[var(--nova-text-faint)]">
        {t('agents.imageModel.note')}
      </div>
    </section>
  )
}

export function AgentToolSection({ value, rows, onChange }: {
  value: AgentToolOverride; rows: AgentToolDefinition[]; onChange: (key: ToolKey, value: boolean | null) => void
}) {
  const { t } = useTranslation()
  return (
    <section className="flex flex-col gap-3 border-b border-[var(--nova-border)] pb-5">
      <SectionTitle icon={Wrench} title={t('agents.section.tools')} />
      {rows.length === 0 ? (
        <div className="rounded-[var(--nova-radius)] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-3 text-[11px] text-[var(--nova-text-faint)]">—</div>
      ) : (
        <div className="flex flex-col">
          {rows.map((tool) => {
            const Icon = tool.icon
            const explicit = value[tool.key]
            const inherited = explicit === undefined
            const isRuntimeCheck = tool.availability === 'runtime_check'
            const isUnavailable = tool.availability === 'unavailable'
            const availabilityLabel = isRuntimeCheck ? t('agents.tool.availability.runtimeCheck') : isUnavailable ? t('agents.skills.unavailable') : ''
            const availabilityHint = isUnavailable && tool.unavailableReasonKey ? t(tool.unavailableReasonKey) : availabilityLabel
            return (
              <div key={tool.key} className="flex min-h-16 min-w-0 flex-wrap items-center gap-3 border-b border-[var(--nova-border)] py-3 last:border-b-0">
                <Icon className="h-4 w-4 shrink-0 text-[var(--nova-text-muted)]" />
                <div className="min-w-0 flex-1 basis-40">
                  <div className="flex min-w-0 items-center gap-2">
                    <span className="min-w-0 break-words font-medium">{t(tool.titleKey)}</span>
                    {(isRuntimeCheck || isUnavailable) && (
                      <span className={`shrink-0 rounded px-1.5 py-0.5 text-[10px] ${isUnavailable ? 'bg-[var(--nova-danger-bg)] text-[var(--nova-danger)]' : 'bg-[var(--nova-warning-bg)] text-[var(--nova-warning)]'}`}>
                        {availabilityLabel}
                      </span>
                    )}
                  </div>
                  <div className="mt-0.5 truncate text-[11px] text-[var(--nova-text-faint)]">
                    {tool.toolNames.length > 0 ? tool.toolNames.join(' / ') : t(tool.subtitleKey)}
                  </div>
                  {isUnavailable && availabilityHint && <div className="mt-0.5 truncate text-[10px] text-[var(--nova-danger)]">{availabilityHint}</div>}
                </div>
                <SwitchWithInheritance
                  checked={Boolean(inherited ? tool.allowed : explicit)}
                  onChange={(checked) => onChange(tool.key, checked)}
                  ariaLabel={t(tool.titleKey)}
                  inherited={inherited}
                  onReset={!inherited ? () => onChange(tool.key, null) : undefined}
                />
              </div>
            )
          })}
        </div>
      )}
    </section>
  )
}

export function AgentContextSection({ agent, effective, resolved }: {
  agent: VisibleAgentKey; effective: Settings; resolved?: ResolvedAgentContextSettings
}) {
  const { t } = useTranslation()
  const compactionValue = resolved ? t('agents.context.compactionValue', { threshold: Math.round(resolved.compaction_threshold * 100) }) : '-'
  const rows = agent === 'ide'
    ? [{ title: t('agents.context.currentBook'), value: 'workspace' }, { title: t('agents.context.defaultTeller'), value: effective.ide_story_teller_id || 'rhythm' }, { title: t('agents.context.sessionContext'), value: compactionValue }]
    : agent === 'interactive_story'
      ? [{ title: t('agents.context.storyState'), value: 'story jsonl' }, { title: t('agents.context.teller'), value: t('agents.context.currentStoryTeller') }, { title: t('agents.context.sessionContext'), value: compactionValue }]
      : [{ title: t('agents.context.inputSource'), value: t('agents.context.inputSourceValue') }, { title: t('agents.context.outputShape'), value: t('agents.context.outputShapeValue') }, { title: t('agents.context.historyBoundary'), value: compactionValue }]
  return (
    <section className="flex flex-col gap-3 pb-5">
      <SectionTitle icon={FolderOpen} title={t('agents.section.context')} />
      <div className="grid gap-2 @xl/agent-settings:grid-cols-3">
        {rows.map((row) => (
          <div key={row.title} className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2">
            <div className="flex items-center gap-1.5 text-[var(--nova-text)]"><Check className="h-3.5 w-3.5 text-[var(--nova-accent-green)]" /><span className="font-medium">{row.title}</span></div>
            <div className="mt-1 truncate text-[11px] text-[var(--nova-text-faint)]">{row.value}</div>
          </div>
        ))}
      </div>
    </section>
  )
}

interface PromptEditorProps { value: AgentPromptOverride; inherited: AgentPromptOverride; onChange: (patch: Partial<AgentPromptOverride>) => void }

function PromptEditor({ source, value, inherited, onChange }: PromptEditorProps & { source: AgentPromptSource }) {
  const { t } = useTranslation()
  const field = source.field!
  const hasOverride = Boolean(value[field]?.trim())
  const content = hasOverride ? value[field]! : inherited[field]?.trim() ? inherited[field]! : source.content ?? ''
  const title = t(`agents.prompt.source.${source.id}`, { defaultValue: source.title })
  return (
    <Field label={title} inherited={!hasOverride} onReset={hasOverride ? () => onChange({ [field]: '' }) : undefined}>
      <Textarea value={content} aria-label={title} placeholder={t(field === 'system_prompt' ? 'agents.prompt.customPlaceholder' : 'agents.prompt.placeholder')} onChange={(e) => onChange({ [field]: e.target.value })} className="min-h-48 resize-y rounded-[var(--nova-radius)] text-sm leading-relaxed" />
    </Field>
  )
}

/** Keep personal instructions first; preserve source order and exact prompt text in references. */
export function AgentPromptSection({ value, inherited, builtin, blocks, sources, onChange }: PromptEditorProps & {
  builtin: string; blocks?: AgentPromptBlocks; sources?: AgentPromptSource[]
}) {
  const { t } = useTranslation()
  const promptSources: AgentPromptSource[] = sources?.length ? sources : [
    ...(blocks?.runtime_contract ? [{ id: 'runtime_contract', title: 'Runtime Contract', source: 'Denova runtime', content: blocks.runtime_contract }] : []),
    ...(blocks?.output_protocol ? [{ id: 'output_protocol', title: 'Output Format', source: 'Denova runtime', content: blocks.output_protocol }] : []),
    { id: 'flow', title: 'Flow Rules', source: 'Denova built-in', content: blocks?.editable_system_prompt || builtin || '', editable: true, field: 'flow_prompt' },
    { id: 'custom', title: 'Custom Rules', source: 'user/workspace config', content: '', editable: true, field: 'system_prompt' },
  ]
  const custom = promptSources.find((s) => s.editable && s.field === 'system_prompt')
  const references = promptSources.filter((s) => s !== custom)
  const editor = { value, inherited, onChange }

  return (
    <section className="flex min-w-0 flex-col gap-6">
      {custom && <PromptEditor source={custom} {...editor} />}
      <AgentConfigurationDisclosure id="prompt-sources" icon={ScrollText} headingLevel={3} title={t('agents.prompt.references')} summary={t('agents.prompt.referencesSummary')}>
        <div className="divide-y divide-[var(--nova-border)]">
          {references.map((source) => {
            const editable = Boolean(source.editable && source.field)
            const customized = editable && Boolean(value[source.field!]?.trim())
            const title = t(`agents.prompt.source.${source.id}`, { defaultValue: source.title })
            return (
              <Collapsible key={`${source.id}:${source.field ?? 'readonly'}`} className="min-w-0 py-2">
                <h4>
                  <CollapsibleTrigger className="group flex min-h-11 w-full items-center gap-3 rounded-[var(--nova-radius)] text-left hover:bg-[var(--nova-hover)] focus-visible:outline-2 focus-visible:outline-ring">
                    <ChevronDown className="size-4 shrink-0 text-muted-foreground transition-transform group-data-[state=open]:rotate-180 motion-reduce:transition-none" />
                    <span className="min-w-0 flex-1 break-words text-xs font-medium">{title}</span>
                    <span className="shrink-0 text-xs font-normal text-muted-foreground">{t(customized ? 'agents.badge.customized' : editable ? 'agents.prompt.badge.editable' : 'agents.prompt.badge.readonly')}</span>
                  </CollapsibleTrigger>
                </h4>
                <CollapsibleContent className="min-w-0 pb-3 pt-2">
                  {source.id === 'teller' && source.source && <p className="mb-2 text-xs text-muted-foreground">{source.source}</p>}
                  {editable ? <PromptEditor source={source} {...editor} /> : source.content?.trim()
                    ? <pre className="max-h-64 overflow-auto whitespace-pre-wrap break-words text-xs leading-relaxed text-muted-foreground">{source.content}</pre>
                    : <p className="text-xs text-muted-foreground">{t('agents.prompt.empty')}</p>}
                </CollapsibleContent>
              </Collapsible>
            )
          })}
        </div>
      </AgentConfigurationDisclosure>
    </section>
  )
}

export const mergeAgentModelOverride = (parent: AgentModelOverride, child: AgentModelOverride): AgentModelOverride => ({
  profile_id: child.profile_id || parent.profile_id,
  temperature: child.temperature ?? parent.temperature,
  thinking_level: child.thinking_level || parent.thinking_level,
})

export const mergeAgentPromptOverride = (parent: AgentPromptOverride, child: AgentPromptOverride): AgentPromptOverride => ({
  flow_prompt: child.flow_prompt?.trim() ? child.flow_prompt : parent.flow_prompt,
  system_prompt: child.system_prompt?.trim() ? child.system_prompt : parent.system_prompt,
})
