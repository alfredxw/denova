import type { ReactElement } from 'react'
import { FolderOpen, ScrollText } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import type { AgentContextOverride, AgentPromptSource, ResolvedAgentContextSettings } from '@/features/settings/types'
import { Field, ReadonlyPromptSourceBlock, SectionTitle, SwitchWithInheritance } from './agent-form-controls'

const checkpointMaxChars = 1000
type NumericFieldKey = 'max_fragment_bytes' | 'max_total_injected_bytes' | 'max_fragments' | 'max_metadata_field_bytes' | 'max_provider_input_bytes'

const BUDGET_FIELDS: Array<{ key: NumericFieldKey; labelKey: string; min: number; max: number; step: number; scale: number }> = [
  { key: 'max_fragment_bytes', labelKey: 'agents.field.maxFragmentKB', min: 1, max: 16384, step: 1, scale: 1024 },
  { key: 'max_total_injected_bytes', labelKey: 'agents.field.maxInjectedKB', min: 1, max: 65536, step: 1, scale: 1024 },
  { key: 'max_fragments', labelKey: 'agents.field.maxContextFragments', min: 1, max: 4096, step: 1, scale: 1 },
  { key: 'max_metadata_field_bytes', labelKey: 'agents.field.maxContextMetadataKB', min: 1, max: 64, step: 1, scale: 1024 },
  { key: 'max_provider_input_bytes', labelKey: 'agents.field.maxProviderInputKB', min: 129, max: 65536, step: 128, scale: 1024 },
]

export function AgentRuntimeContextSection({ value, resolved, onChange, contextPolicy = true, inputBudget = true }: {
  contextPolicy?: boolean; inputBudget?: boolean; value: AgentContextOverride
  resolved: ResolvedAgentContextSettings; onChange: (patch: Partial<AgentContextOverride>) => void
}) {
  const { t } = useTranslation()
  return (
    <section className="flex flex-col gap-3 border-b border-[var(--nova-border)] pb-5">
      <SectionTitle icon={FolderOpen} title={t('agents.section.runtimeContext')} />
      <div className="grid gap-3 @xl/agent-settings:grid-cols-2">
        {contextPolicy && (
          <>
            <Field label={t('agents.field.compactionEnabled')}>
              <SwitchWithInheritance
                checked={value.compaction_enabled ?? resolved.compaction_enabled}
                onChange={(checked) => onChange({ compaction_enabled: checked })}
                ariaLabel={t('agents.field.compactionEnabled')}
                inherited={value.compaction_enabled == null}
                onReset={value.compaction_enabled != null ? () => onChange({ compaction_enabled: null }) : undefined}
              />
            </Field>
            <Field label={t('agents.field.compactionThreshold')} inherited={value.compaction_threshold == null} onReset={value.compaction_threshold != null ? () => onChange({ compaction_threshold: null }) : undefined}>
              <Input
                type="number" aria-label={t('agents.field.compactionThreshold')} min={50} max={98} step={1}
                value={Math.round((value.compaction_threshold ?? resolved.compaction_threshold) * 100)}
                onChange={(e) => onChange({ compaction_threshold: e.target.value === '' ? null : Number(e.target.value) / 100 })}
                className="h-7 flex-1 text-xs"
              />
            </Field>
            <Field label={t('agents.field.toolResultContext')}>
              <SwitchWithInheritance
                checked={value.tool_result_context_enabled ?? resolved.tool_result_context_enabled}
                onChange={(checked) => onChange({ tool_result_context_enabled: checked })}
                ariaLabel={t('agents.field.toolResultContext')}
                inherited={value.tool_result_context_enabled == null}
                onReset={value.tool_result_context_enabled != null ? () => onChange({ tool_result_context_enabled: null }) : undefined}
              />
            </Field>
          </>
        )}
        {inputBudget && BUDGET_FIELDS.map(({ key, labelKey, min, max, step, scale }) => {
          const overridden = value[key] != null
          const raw = value[key] ?? resolved[key]
          return (
            <Field key={key} label={t(labelKey)} inherited={!overridden} onReset={overridden ? () => onChange({ [key]: null }) : undefined}>
              <Input
                type="number" aria-label={t(labelKey)} min={min} max={max} step={step}
                value={scale === 1 ? raw : Math.round(raw / scale)}
                onChange={(e) => onChange({ [key]: e.target.value === '' ? null : Number(e.target.value) * scale })}
                className="h-7 flex-1 text-xs"
              />
            </Field>
          )
        })}
      </div>
      <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-[11px] leading-5 text-[var(--nova-text-faint)]">
        {contextPolicy && <>{t('agents.context.compactionNote')}<div className="mt-1">{t('agents.context.toolResultContextNote')}</div></>}
        {inputBudget && <div className="mt-1">{t('agents.context.assemblyBudgetNote')}</div>}
      </div>
    </section>
  )
}

export function AgentCheckpointSection({ value, resolved, sources = [], onChange }: {
  value: AgentContextOverride; resolved: ResolvedAgentContextSettings
  sources?: AgentPromptSource[]; onChange: (patch: Partial<AgentContextOverride>) => void
}): ReactElement {
  const { t } = useTranslation()
  const overridden = value.checkpoint_guidance != null
  const guidance = value.checkpoint_guidance ?? resolved.checkpoint_guidance ?? ''
  const guidanceLength = Array.from(guidance).length

  return (
    <section className="flex flex-col gap-3 border-b border-[var(--nova-border)] pb-5">
      <SectionTitle icon={ScrollText} title={t('agents.section.checkpoint')} />
      <p className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('agents.checkpoint.protocolNote')}</p>
      <div className="flex flex-col gap-2">
        {sources.map((source) => (
          <ReadonlyPromptSourceBlock key={source.id} title={t(`agents.checkpoint.source.${source.id}`, { defaultValue: source.title })} source={source.source} content={source.content} />
        ))}
      </div>
      <Field label={t('agents.field.checkpointGuidance')} inherited={!overridden} onReset={overridden ? () => onChange({ checkpoint_guidance: null }) : undefined}>
        <Textarea
          autoResize maxLength={checkpointMaxChars * 2} value={guidance}
          aria-label={t('agents.field.checkpointGuidance')} placeholder={t('agents.checkpoint.guidancePlaceholder')}
          onChange={(e) => {
            const chars = Array.from(e.target.value)
            onChange({ checkpoint_guidance: chars.length <= checkpointMaxChars ? e.target.value : chars.slice(0, checkpointMaxChars).join('') })
          }}
          className="min-h-32 min-w-0 flex-1 resize-y font-mono text-xs leading-5"
        />
      </Field>
      <div className="flex items-start justify-between gap-3 text-[10px] leading-4 text-[var(--nova-text-faint)]">
        <span>{t('agents.checkpoint.guidanceNote')}</span>
        <span className="shrink-0">{guidanceLength}/{checkpointMaxChars}</span>
      </div>
    </section>
  )
}
