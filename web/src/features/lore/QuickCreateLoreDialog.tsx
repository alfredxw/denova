import { useContext, useEffect, useId, useMemo, useRef, useState } from 'react'
import { QueryClientContext } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import type { LoreItem } from '@/lib/api'
import { toast } from '@/lib/toast'
import { createNamedLoreItem, validateLoreItemName } from './LoreCreateEditor'
import { LoreSelect } from './LoreFilters'
import { notifyLoreUpdated } from './events'
import { knowledgeSections } from './knowledge-sections'
import { useOptionalLoreCategories } from './lore-lens-preferences'

/** Lightweight dialog for turning a selected prose term into a Project Lore entry without leaving the chapter. */
export function QuickCreateLoreDialog({ open, projectId, initialName, items, onOpenChange, onCreated }: {
  open: boolean; projectId: string; initialName: string; items: readonly LoreItem[]; onOpenChange: (open: boolean) => void; onCreated?: (item: LoreItem) => void
}) {
  const { t } = useTranslation(), queryClient = useContext(QueryClientContext), categories = useOptionalLoreCategories(projectId)
  const sections = useMemo(() => knowledgeSections(categories), [categories]), id = useId(), nameRef = useRef<HTMLInputElement>(null)
  const defaultCategory = sections.find(s => s.id === 'character')?.id || sections[0]?.id || 'character'
  const [name, setName] = useState(initialName), [category, setCategory] = useState(defaultCategory), [brief, setBrief] = useState(''), [saving, setSaving] = useState(false), [error, setError] = useState('')

  useEffect(() => {
    if (!open) return
    setName(initialName.trim()); setCategory(defaultCategory); setBrief(''); setError('')
    const frame = requestAnimationFrame(() => nameRef.current?.focus())
    return () => cancelAnimationFrame(frame)
  }, [defaultCategory, initialName, open])

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (saving) return
    const title = name.trim(), err = validateLoreItemName(title, items, t)
    if (err) { setError(err); nameRef.current?.focus(); return }
    setSaving(true); setError('')
    try {
      const created = await createNamedLoreItem(projectId, { name: title, type: category, importance: 'important', load_mode: 'auto', brief_description: brief.trim() })
      console.info('[lore-lens] created lore item from selection', { projectId, itemId: created.id })
      notifyLoreUpdated({ projectId, ids: [created.id], source: 'quick-create' })
      void queryClient?.invalidateQueries({ queryKey: ['lore-items', projectId] })
      toast.success(t('lore.lens.quickCreateSuccess', { name: created.name }))
      onOpenChange(false); onCreated?.(created)
    } catch (cause) { console.error('[lore-lens] failed to quick-create lore item', { projectId, category, cause }); setError(t('lore.create.failed')) }
    finally { setSaving(false) }
  }

  return (
    <Dialog open={open} onOpenChange={next => { if (!saving) onOpenChange(next) }}>
      <DialogContent className="sm:max-w-md" data-testid="quick-create-lore-dialog">
        <DialogHeader><DialogTitle>{t('lore.lens.quickCreateTitle')}</DialogTitle></DialogHeader>
        <form onSubmit={e => void submit(e)} className="space-y-4">
          <FieldGroup>
            <Field data-invalid={Boolean(error)}><FieldLabel htmlFor={`${id}-name`}>{t('settingPanel.field.name')}</FieldLabel><Input ref={nameRef} id={`${id}-name`} value={name} disabled={saving} aria-invalid={Boolean(error)} onChange={e => { setName(e.target.value); setError('') }} />{error && <FieldError role="alert">{error}</FieldError>}</Field>
            <Field><FieldLabel htmlFor={`${id}-category`}>{t('settingPanel.field.type')}</FieldLabel><LoreSelect id={`${id}-category`} value={category} onValueChange={setCategory} disabled={saving} options={sections.map(s => ({ value: s.id, label: s.name || t(s.labelKey) }))} /></Field>
            <Field><FieldLabel htmlFor={`${id}-brief`}>{t('settingPanel.field.briefDescription')}</FieldLabel><Textarea id={`${id}-brief`} value={brief} disabled={saving} rows={3} placeholder={t('lore.lens.quickCreateBriefPlaceholder')} onChange={e => setBrief(e.target.value)} /></Field>
          </FieldGroup>
          <DialogFooter><Button type="button" variant="outline" disabled={saving} onClick={() => onOpenChange(false)}>{t('common.cancel')}</Button><Button type="submit" disabled={saving}>{t(saving ? 'common.saving' : 'lore.lens.quickCreateSubmit')}</Button></DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
