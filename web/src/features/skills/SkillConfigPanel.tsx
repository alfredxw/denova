import { forwardRef, useCallback, useImperativeHandle, useMemo, useState } from 'react'
import { Loader2, Settings2, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { AutosaveStatusIndicator } from '@/components/forms/autosave-status'
import { Button } from '@/components/ui/button'
import type { VisibleAgentKey } from '@/features/agents/agent-registry'
import { useAutoSave } from '@/hooks/useAutoSave'
import {
  getSkillDocument, saveSkillDocument, skillCatalogTargetKey,
  type SkillCatalogTarget, type SkillDocument, type SkillScope, type SkillScopeInfo,
} from '@/lib/api'
import { SkillMetadataSections } from './skill-form-fields'
import { isValidSkillName, parseAgentKeys, saveSkillWithRecovery, skillFilePath, updateSkillConfigContent } from './skill-utils'

export interface SkillConfigPanelHandle { flush: () => Promise<boolean> }
interface SkillConfigDraft { id: string; updated_at?: string; content: string }
interface SkillConfigSaved { updated_at?: string; content: string; document: SkillDocument }

/** Autosaves metadata while keeping directory rename/move as an explicit command. */
export const SkillConfigPanel = forwardRef<SkillConfigPanelHandle, {
  target: SkillCatalogTarget; document: SkillDocument; content: string; scopes: SkillScopeInfo[]
  onUpdated: (document: SkillDocument) => void; onIdentityChanged: (document: SkillDocument) => void | Promise<void>
  onCancel: () => void; onDelete: () => void
}>(function SkillConfigPanel({ target, document, content, scopes, onUpdated, onIdentityChanged, onCancel, onDelete }, ref) {
  const { t } = useTranslation()
  const [name, setName] = useState(document.name)
  const [scope, setScope] = useState<SkillScope>(document.scope)
  const [description, setDescription] = useState(document.description)
  const [agents, setAgents] = useState<VisibleAgentKey[]>(() => parseAgentKeys(document.agent))
  const [category, setCategory] = useState(document.category || 'general')
  const [capabilities, setCapabilities] = useState<string[]>(() => [...(document.capabilities || [])])
  const [savingIdentity, setSavingIdentity] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const trimmedName = name.trim()
  const invalidName = trimmedName !== '' && !isValidSkillName(trimmedName)
  const trimmedDescription = description.trim()
  const targetName = trimmedName || document.name
  const targetPath = skillFilePath(scopes.find((s) => s.scope === scope), targetName)
  const targetWritable = scopes.some((s) => s.scope === scope)
  const identityChanged = trimmedName !== document.name || scope !== document.scope

  const configContent = useMemo(
    () => updateSkillConfigContent(content, document.name, trimmedDescription, agents, category, capabilities),
    [agents, capabilities, category, content, document.name, trimmedDescription],
  )
  const configDraft = useMemo<SkillConfigDraft>(() => ({ id: `${document.scope}:${document.name}:config`, updated_at: document.revision, content: configContent }), [configContent, document.name, document.revision, document.scope])
  const configBaseline = useMemo<SkillConfigDraft>(() => ({ id: `${document.scope}:${document.name}:config`, updated_at: document.revision, content }), [content, document.name, document.revision, document.scope])

  const configAutosave = useAutoSave<SkillConfigDraft, SkillConfigDraft, SkillConfigSaved>({
    draft: configDraft,
    baseline: configBaseline,
    active: document.editable && !identityChanged,
    scopeKey: `${skillCatalogTargetKey(target)}\u0000${configDraft.id}`,
    valid: Boolean(trimmedDescription),
    baselineFromSaved: (saved, submitted) => ({ ...submitted, content: saved.content, updated_at: saved.updated_at }),
    signature: (v) => v.content || '',
    save: async (_id, payload, baseRevision) => {
      const saved = await saveSkillDocument(target, document.scope, document.name, payload.content, undefined, baseRevision)
      return { content: saved.content, document: saved, updated_at: saved.revision }
    },
    rebase: {
      kind: 'text',
      resource: 'skill_config',
      scope: document.scope,
      loadLatest: async (submitted) => {
        const latest = await getSkillDocument(target, document.scope, document.name)
        return { value: { ...submitted, content: latest.content, updated_at: latest.revision }, revision: latest.revision }
      },
    },
    onSaved: (saved) => onUpdated(saved.document),
  })

  const flushConfigAutosave = useCallback(async (force = false) => {
    if (identityChanged) return true
    try {
      const pending = configAutosave.flushPending()
      if (pending) await pending
      else if (force || configAutosave.status === 'error') await configAutosave.saveNow('manual')
      return true
    } catch (saveError) {
      setError(saveError instanceof Error ? saveError.message : String(saveError))
      return false
    }
  }, [configAutosave.flushPending, configAutosave.saveNow, configAutosave.status, identityChanged])

  useImperativeHandle(ref, () => ({ flush: () => flushConfigAutosave(false) }), [flushConfigAutosave])

  const applyIdentityChange = async () => {
    if (!document.editable || !identityChanged) return
    if (!isValidSkillName(trimmedName)) { setError(t('skills.create.invalidName')); return }
    if (!targetWritable) { setError(t('skills.config.scopeRequired')); return }
    if (!trimmedDescription) { setError(t('skills.config.descriptionRequired')); return }
    setSavingIdentity(true); setError(null)
    try {
      const saved = await saveSkillWithRecovery({
        target, document, baseline: content,
        draft: updateSkillConfigContent(content, trimmedName, trimmedDescription, agents, category, capabilities),
        saveTarget: { scope, name: trimmedName },
        resource: 'skill_config', rebaseScope: document.scope, rebaseID: `${document.scope}:${document.name}:identity`,
      })
      await onIdentityChanged(saved)
    } catch (saveError) {
      setError(saveError instanceof Error ? saveError.message : String(saveError))
    } finally { setSavingIdentity(false) }
  }

  return (
    <div className="min-h-0 flex-1 overflow-y-auto">
      <div className="mx-auto flex w-full min-w-0 max-w-5xl flex-col gap-5 px-4 py-5 sm:px-6">
        <section className="border-b border-[var(--nova-border)] pb-4">
          <div className="flex items-center gap-3">
            <div className="flex h-9 w-9 items-center justify-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)]">
              <Settings2 className="h-4 w-4 text-[var(--nova-text-muted)]" />
            </div>
            <div className="min-w-0 flex-1">
              <h1 className="truncate text-sm font-semibold">{t('skills.config.title')}</h1>
              <div className="mt-1 text-[11px] text-[var(--nova-text-faint)]">{t('skills.config.subtitle')}</div>
            </div>
            {!identityChanged && <AutosaveStatusIndicator status={configAutosave.status} error={configAutosave.error} onRetry={configAutosave.retry} />}
          </div>
        </section>
        {error && <InlineErrorNotice message={error} title={t('skills.error')} />}
        <SkillMetadataSections
          scopes={scopes} scope={scope} onScopeChange={setScope} name={name} onNameChange={setName}
          description={description} onDescriptionChange={setDescription} invalidName={invalidName}
          descriptionRequired targetName={targetName} targetPath={targetPath} showIdentityPreview
          category={category} onCategoryChange={setCategory} capabilities={capabilities} onCapabilitiesChange={setCapabilities}
          agents={agents} onAgentsChange={setAgents}
        />
        <section className="flex flex-wrap items-center gap-2 pb-5">
          {identityChanged && (
            <>
              <Button type="button" size="sm" variant="secondary" onClick={() => void applyIdentityChange()} disabled={savingIdentity || !trimmedName || invalidName || !trimmedDescription || !targetWritable} className="nova-nav-item h-8 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-active)] px-3">
                {savingIdentity && <Loader2 data-icon="inline-start" className="animate-spin" />}
                {t('skills.config.applyIdentity')}
              </Button>
              <span className="text-[11px] text-[var(--nova-warning)]">{t('skills.config.identityHint')}</span>
            </>
          )}
          <Button type="button" size="sm" variant="outline" onClick={async () => { if (await flushConfigAutosave()) onCancel() }} className="nova-nav-item h-8 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3">
            {t('common.cancel')}
          </Button>
          <Button type="button" size="sm" variant="destructive" onClick={onDelete} disabled={savingIdentity} className="nova-nav-item ml-auto h-8 rounded-[var(--nova-radius)] border border-[var(--nova-border)] px-3">
            <Trash2 data-icon="inline-start" />{t('skills.delete.action')}
          </Button>
        </section>
      </div>
    </div>
  )
})
