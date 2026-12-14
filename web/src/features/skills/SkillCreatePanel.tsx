import { useState } from 'react'
import { Bot, FileCode2, Loader2, Plus, Sparkles } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { EmptyState } from '@/components/common/EmptyState'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { FormSectionHeader } from '@/components/forms/form-section-header'
import { Button } from '@/components/ui/button'
import { AGENTS, type VisibleAgentKey } from '@/features/agents/agent-registry'
import { createSkill, type SkillCatalogTarget, type SkillDocument, type SkillScope, type SkillScopeInfo } from '@/lib/api'
import { PreviewRow, SkillMetadataSections } from './skill-form-fields'
import { isValidSkillName, scopeLabel, skillCategoryLabel, skillFilePath, writingWorkflowCapability } from './skill-utils'

/** Full-page skill creation form. */
export function SkillCreatePanel({ target, scopes, defaultScope, onCreated, onAskAgent }: {
  target: SkillCatalogTarget; scopes: SkillScopeInfo[]; defaultScope: SkillScope
  onCreated: (document: SkillDocument) => void | Promise<void>; onAskAgent?: () => void
}) {
  const { t } = useTranslation()
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [scope, setScope] = useState<SkillScope>(defaultScope)
  const [agents, setAgents] = useState<VisibleAgentKey[]>(['ide'])
  const [category, setCategory] = useState('general')
  const [capabilities, setCapabilities] = useState<string[]>([])
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const trimmedName = name.trim()
  const invalidName = trimmedName !== '' && !isValidSkillName(trimmedName)
  const targetName = trimmedName || t('skills.create.namePlaceholder')
  const targetPath = skillFilePath(scopes.find((s) => s.scope === scope), targetName)

  const onCreate = async () => {
    if (!isValidSkillName(trimmedName)) { setError(t('skills.create.invalidName')); return }
    setSaving(true); setError(null)
    try {
      await onCreated(await createSkill(target, scope, trimmedName, description.trim(), agents, { category, capabilities }))
    } catch (e) {
      setError((e as Error).message)
    } finally { setSaving(false) }
  }

  return (
    <div className="min-h-0 flex-1 overflow-y-auto">
      <div className="mx-auto flex w-full min-w-0 max-w-5xl flex-col gap-5 px-4 py-5 sm:px-6">
        <section className="border-b border-[var(--nova-border)] pb-4">
          <div className="flex items-center gap-3">
            <div className="flex h-9 w-9 items-center justify-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)]">
              <Plus className="h-4 w-4 text-[var(--nova-text-muted)]" />
            </div>
            <div className="min-w-0">
              <h1 className="truncate text-sm font-semibold">{t('skills.create.title')}</h1>
              <div className="mt-1 text-[11px] text-[var(--nova-text-faint)]">{t('skills.create.subtitle')}</div>
            </div>
          </div>
        </section>
        {error && <InlineErrorNotice message={error} title={t('skills.error')} />}
        {scopes.length === 0 ? (
          <EmptyState variant="compact" icon={FileCode2} title={t('skills.create.noWritableScope')} className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text-faint)]" />
        ) : (
          <>
            <SkillMetadataSections
              scopes={scopes} scope={scope} onScopeChange={setScope} name={name} onNameChange={setName}
              description={description} onDescriptionChange={setDescription} invalidName={invalidName}
              targetName={targetName} targetPath={targetPath} category={category} onCategoryChange={setCategory}
              capabilities={capabilities} onCapabilitiesChange={setCapabilities} agents={agents} onAgentsChange={setAgents}
            />
            <section className="flex flex-col gap-3 pb-5">
              <FormSectionHeader icon={Sparkles} title={t('skills.create.section.preview')} />
              <div className="grid gap-2 md:grid-cols-2">
                <PreviewRow label={t('skills.create.preview.command')} value={`/${targetName}`} />
                <PreviewRow label={t('skills.create.preview.scope')} value={scopeLabel(scope, t)} />
                <PreviewRow label={t('skills.create.preview.category')} value={skillCategoryLabel(category, t)} />
                <PreviewRow label={t('skills.create.preview.writingWorkflow')} value={capabilities.includes(writingWorkflowCapability) ? t('common.yes') : t('common.no')} />
                <PreviewRow label={t('skills.create.preview.path')} value={targetPath || t('skills.agent.pathFallback')} wide />
                <PreviewRow label={t('skills.create.preview.agents')} value={agents.length > 0 ? agents.map((a) => t(AGENTS.find((item) => item.key === a)?.titleKey || a)).join(', ') : t('skills.create.preview.allAgents')} wide />
              </div>
              <div className="flex flex-wrap gap-2">
                <Button type="button" size="sm" variant="secondary" onClick={() => void onCreate()} disabled={saving || !trimmedName || invalidName} className="nova-nav-item h-8 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-active)] px-3">
                  {saving ? <Loader2 data-icon="inline-start" className="animate-spin" /> : <Plus data-icon="inline-start" />}
                  {t('skills.create.submit')}
                </Button>
                {onAskAgent && (
                  <Button type="button" size="sm" variant="outline" onClick={onAskAgent} className="nova-nav-item h-8 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3">
                    <Bot data-icon="inline-start" />{t('skills.create.askAgent')}
                  </Button>
                )}
              </div>
            </section>
          </>
        )}
      </div>
    </div>
  )
}
