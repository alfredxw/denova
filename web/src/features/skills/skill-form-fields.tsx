import { useId } from 'react'
import { Bot, FileCode2, Tags } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { FormField } from '@/components/forms/form-field'
import { FormSectionHeader } from '@/components/forms/form-section-header'
import { FieldLegend, FieldSet } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import type { VisibleAgentKey } from '@/features/agents/agent-registry'
import type { SkillScope, SkillScopeInfo } from '@/lib/api'
import { groupSkillAgents, scopeLabel, skillAgentOptions, skillCategoryLabel, skillCategoryOptions, writingWorkflowCapability } from './skill-utils'

export function PreviewRow({ label, value, wide = false }: { label: string; value: string; wide?: boolean }) {
  return (
    <div className={`rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2 ${wide ? 'md:col-span-2' : ''}`}>
      <div className="text-[10px] uppercase text-[var(--nova-text-faint)]">{label}</div>
      <div className="mt-1 truncate font-mono text-xs text-[var(--nova-text)]">{value}</div>
    </div>
  )
}

export interface SkillMetadataSectionsProps {
  scopes: SkillScopeInfo[]
  scope: SkillScope
  onScopeChange: (scope: SkillScope) => void
  name: string
  onNameChange: (name: string) => void
  description: string
  onDescriptionChange: (description: string) => void
  invalidName: boolean
  descriptionRequired?: boolean
  targetName: string
  targetPath: string
  showIdentityPreview?: boolean
  category: string
  onCategoryChange: (value: string) => void
  capabilities: string[]
  onCapabilitiesChange: (value: string[]) => void
  agents: VisibleAgentKey[]
  onAgentsChange: (value: VisibleAgentKey[]) => void
}

/** Shared identity, classification, and agent-targeting sections for Skill creation and config. */
export function SkillMetadataSections({
  scopes, scope, onScopeChange, name, onNameChange, description, onDescriptionChange,
  invalidName, descriptionRequired = false, targetName, targetPath, showIdentityPreview = false,
  category, onCategoryChange, capabilities, onCapabilitiesChange, agents, onAgentsChange,
}: SkillMetadataSectionsProps) {
  const { t } = useTranslation()
  const nameId = useId()
  const descriptionId = useId()
  const trimmedDescription = description.trim()
  const normalizedCategory = category.trim() || 'general'
  const categories = skillCategoryOptions.includes(normalizedCategory as typeof skillCategoryOptions[number])
    ? skillCategoryOptions
    : [...skillCategoryOptions, normalizedCategory]
  const writingWorkflow = capabilities.includes(writingWorkflowCapability)
  const agentGroups = groupSkillAgents(skillAgentOptions)

  return (
    <>
      <section className="flex flex-col gap-3 border-b border-[var(--nova-border)] pb-5">
        <FormSectionHeader icon={FileCode2} title={t('skills.create.section.identity')} />
        <div className="grid gap-3 md:grid-cols-2">
          <FieldSet className="min-w-0 gap-1.5 text-xs">
            <FieldLegend variant="label" className="mb-0 text-[11px] font-normal text-muted-foreground">{t('skills.create.scope')}</FieldLegend>
            <ToggleGroup type="single" value={scope} onValueChange={(v) => { if (v) onScopeChange(v as SkillScope) }} variant="outline" size="sm" spacing={1} aria-label={t('skills.create.scope')} className="w-full">
              {scopes.map((item) => (
                <ToggleGroupItem key={item.scope} value={item.scope} className={`nova-nav-item h-8 min-w-0 flex-1 rounded-[var(--nova-radius)] ${scope === item.scope ? 'is-active' : 'bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]'}`}>
                  {scopeLabel(item.scope, t)}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
          </FieldSet>
          <FormField htmlFor={nameId} label={t('skills.create.name')} description={invalidName ? undefined : t('skills.create.nameHint')} error={invalidName ? t('skills.create.invalidName') : undefined}>
            <Input id={nameId} value={name} onChange={(e) => onNameChange(e.target.value)} aria-invalid={invalidName} placeholder={t('skills.create.namePlaceholder')} className="nova-field h-8 w-full rounded-[var(--nova-radius)] border px-2.5 font-mono outline-none aria-invalid:border-[var(--nova-danger)]" />
          </FormField>
        </div>
        {showIdentityPreview && (
          <div className="grid gap-2 md:grid-cols-2">
            <PreviewRow label={t('skills.create.preview.command')} value={`/${targetName}`} />
            <PreviewRow label={t('skills.create.preview.scope')} value={scopeLabel(scope, t)} />
            <PreviewRow label={t('skills.create.preview.path')} value={targetPath || t('skills.agent.pathFallback')} wide />
          </div>
        )}
        <FormField htmlFor={descriptionId} label={t('skills.create.description')} description={!descriptionRequired || trimmedDescription ? t('skills.create.descriptionHint') : undefined} error={descriptionRequired && !trimmedDescription ? t('skills.config.descriptionRequired') : undefined}>
          <Input id={descriptionId} value={description} onChange={(e) => onDescriptionChange(e.target.value)} aria-invalid={descriptionRequired && !trimmedDescription} placeholder={t('skills.create.descriptionPlaceholder')} className="nova-field h-8 w-full rounded-[var(--nova-radius)] border px-2.5 outline-none" />
        </FormField>
      </section>

      <section className="flex flex-col gap-3 border-b border-[var(--nova-border)] pb-5">
        <FormSectionHeader icon={Tags} title={t('skills.create.section.classification')} />
        <div className="grid gap-3 md:grid-cols-2">
          <label className="flex min-w-0 flex-col gap-1.5 text-xs text-[var(--nova-text-muted)]">
            <span className="font-medium text-[var(--nova-text)]">{t('skills.category.label')}</span>
            <Select value={normalizedCategory} onValueChange={onCategoryChange}>
              <SelectTrigger aria-label={t('skills.category.label')} className="w-full border-[var(--nova-border)] bg-[var(--nova-surface)] text-xs"><SelectValue /></SelectTrigger>
              <SelectContent className="border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text)]">
                {categories.map((value) => <SelectItem key={value} value={value} className="text-xs">{skillCategoryLabel(value, t)}</SelectItem>)}
              </SelectContent>
            </Select>
            <span className="text-[11px] leading-5 text-[var(--nova-text-faint)]">{t('skills.category.hint')}</span>
          </label>
          <div className="flex min-w-0 flex-col gap-1.5">
            <span className="text-xs font-medium text-[var(--nova-text)]">{t('skills.capabilities.label')}</span>
            <label className="flex min-h-9 cursor-pointer items-center justify-between gap-3 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-3 py-2">
              <span className="min-w-0">
                <span className="block text-xs text-[var(--nova-text)]">{t('skills.capabilities.writingWorkflow')}</span>
                <span className="mt-0.5 block text-[11px] leading-4 text-[var(--nova-text-faint)]">{t('skills.capabilities.writingWorkflowHint')}</span>
              </span>
              <Switch
                checked={writingWorkflow}
                onCheckedChange={(checked) => onCapabilitiesChange(checked ? [...new Set([...capabilities, writingWorkflowCapability])] : capabilities.filter((c) => c !== writingWorkflowCapability))}
                aria-label={t('skills.capabilities.writingWorkflow')}
                className="shrink-0"
              />
            </label>
          </div>
        </div>
      </section>

      <section className="flex flex-col gap-3 border-b border-[var(--nova-border)] pb-5">
        <FormSectionHeader icon={Bot} title={t('skills.create.section.agents')} />
        <div className="flex flex-col gap-3">
          {agentGroups.map((group) => (
            <div key={group.group}>
              <div className="mb-1.5 text-[11px] font-medium text-[var(--nova-text-faint)]">{t(group.group)}</div>
              <div className="grid gap-2 md:grid-cols-2">
                {group.agents.map((agent) => {
                  const Icon = agent.icon
                  const checked = agents.includes(agent.key)
                  return (
                    <label key={agent.key} className={`nova-nav-item flex min-h-14 cursor-pointer items-center gap-3 rounded-[var(--nova-radius)] border px-3 py-2 ${checked ? 'is-active border-[var(--nova-border)]' : 'border-transparent bg-[var(--nova-surface)] text-[var(--nova-text-muted)] hover:border-[var(--nova-border)]'}`}>
                      <input
                        type="checkbox"
                        checked={checked}
                        onChange={(e) => onAgentsChange(e.target.checked ? (agents.includes(agent.key) ? agents : [...agents, agent.key]) : agents.filter((a) => a !== agent.key))}
                        className="h-3.5 w-3.5"
                      />
                      <Icon className="h-4 w-4 shrink-0 text-[var(--nova-text-muted)]" />
                      <span className="min-w-0">
                        <span className="block truncate font-medium text-[var(--nova-text)]">{t(agent.titleKey)}</span>
                        <span className="block truncate text-[11px] text-[var(--nova-text-faint)]">{t(agent.subtitleKey)}</span>
                      </span>
                    </label>
                  )
                })}
              </div>
            </div>
          ))}
        </div>
        <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 text-[11px] leading-5 text-[var(--nova-text-faint)]">
          {agents.length === 0 ? t('skills.create.agentsAllHint') : t('skills.create.agentsHint')}
        </div>
      </section>
    </>
  )
}
