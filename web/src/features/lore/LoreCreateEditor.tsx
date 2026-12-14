import { useEffect, useId, useRef, useState } from 'react'
import { BookMarked, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { createProjectLoreItem, type LoreItem, type LoreItemInput } from '@/lib/api'
import type { LoreIndexMembership } from '@/lib/api-client/types'
import { LoreIndexMemberships } from './LoreIndexMemberships'
import { notifyLoreUpdated } from './events'

export function validateLoreItemName(title: string, items: readonly LoreItem[], t: (key: string) => string): string {
  if (!/[\p{L}\p{Nd}]/u.test(title) || title.includes('[[') || title.includes(']]')) return t('lore.create.invalidName')
  return items.some(i => i.name.trim().toLowerCase() === title.toLowerCase()) ? t('lore.create.duplicateName') : ''
}

export async function createNamedLoreItem(
  projectId: string,
  input: { name: string; type: string; importance: LoreItemInput['importance']; load_mode: LoreItemInput['load_mode']; brief_description?: string; index_memberships?: LoreIndexMembership[] },
) {
  return createProjectLoreItem(projectId, {
    enabled: true, tags: [], keywords: [], brief_description: '', content: '', ...input,
  })
}

/** A title-only creation surface; no permanent identity exists until naming finishes. */
export function LoreCreateEditor({ projectId, category, categoryLabel, importance, loadMode, items, onCreated, onCancel }: {
  projectId: string; category: string; categoryLabel: string; importance: LoreItemInput['importance']
  loadMode: LoreItemInput['load_mode']; items: LoreItem[]; onCreated: (item: LoreItem) => void; onCancel: () => void
}) {
  const { t } = useTranslation(), inputId = useId(), input = useRef<HTMLInputElement>(null)
  const flags = useRef({ mounted: false, submitting: false, composing: false })
  const [name, setName] = useState(''), [memberships, setMemberships] = useState<LoreIndexMembership[]>([]), [saving, setSaving] = useState(false), [error, setError] = useState('')

  useEffect(() => {
    flags.current.mounted = true
    const frame = requestAnimationFrame(() => input.current?.focus())
    return () => { flags.current.mounted = false; cancelAnimationFrame(frame) }
  }, [])

  const create = async () => {
    if (flags.current.submitting || flags.current.composing) return
    const title = name.trim(), err = validateLoreItemName(title, items, t)
    if (err) { setError(err); input.current?.focus(); return }
    flags.current.submitting = true; setSaving(true); setError('')
    try {
      const item = await createNamedLoreItem(projectId, { name: title, type: category, importance, load_mode: loadMode, index_memberships: memberships })
      console.info('[lore-create] created item', { projectId, itemId: item.id })
      if (flags.current.mounted) onCreated(item); else notifyLoreUpdated({ projectId })
    } catch (cause) {
      console.error('[lore-create] failed to create item', { projectId, category, cause })
      if (flags.current.mounted) { setError(t('lore.create.failed')); input.current?.focus() }
    } finally { flags.current.submitting = false; if (flags.current.mounted) setSaving(false) }
  }

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col bg-[var(--nova-bg)]" data-testid="lore-create-editor" aria-busy={saving}>
      <div className="flex shrink-0 items-start gap-2 border-b p-3">
        <BookMarked className="mt-2 size-4 shrink-0 text-muted-foreground" />
        <FieldGroup className="min-w-0 flex-1">
          <Field data-invalid={Boolean(error)}>
            <FieldLabel htmlFor={inputId} className="sr-only">{t('settingPanel.field.name')}</FieldLabel>
            <Input ref={input} id={inputId} value={name} readOnly={saving} aria-invalid={Boolean(error)} aria-describedby={`${inputId}-hint`} placeholder={t('lore.create.namePlaceholder', { category: categoryLabel })} onChange={e => { setName(e.target.value); setError('') }} onCompositionStart={() => { flags.current.composing = true }} onCompositionEnd={() => { flags.current.composing = false }} onKeyDown={e => {
              if (flags.current.composing || e.nativeEvent.isComposing || e.keyCode === 229) return
              if (e.key === 'Escape' && !saving) { e.preventDefault(); onCancel() }
              if (e.key === 'Enter' || (e.key === 'Tab' && !e.shiftKey && name.trim())) { e.preventDefault(); void create() }
            }} />
            <FieldDescription id={`${inputId}-hint`}>{t('lore.create.nameHint')}</FieldDescription>
            {error && <FieldError role="alert">{error}</FieldError>}
          </Field>
        </FieldGroup>
        <Button size="icon-sm" variant="ghost" disabled={saving} aria-label={t('common.cancel')} onClick={onCancel}><X /></Button>
      </div>
      <div className="w-full max-w-sm shrink-0 px-4 py-3"><LoreIndexMemberships projectId={projectId} memberships={memberships} onChange={setMemberships} /></div>
      <div className="flex min-h-0 flex-1 p-2 sm:p-3">
        <div role="textbox" aria-label={t('settingPanel.field.content')} aria-readonly="true" tabIndex={0} onFocus={() => void create()} className="min-h-32 min-w-0 flex-1 cursor-text rounded-md border p-3 text-sm text-muted-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring">{saving ? t('common.saving') : t('lore.create.contentHint')}</div>
      </div>
    </div>
  )
}
