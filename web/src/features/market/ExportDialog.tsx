import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { randomUUID } from '@/lib/uuid'
import { ExportResourcePicker } from './ResourcePicker'
import {
  downloadExport, exchange, isCollectionKind, useDialogAction, useMarketBooks,
  type ExportDefinition, type ExportPlan, type ExportResource, type Installation, type LocalRef,
} from './api'

const resourceKey = (value: ExportResource) => JSON.stringify(value.local)

export function ExportDialog({ projectID: defaultProject, initialResources, installation, onClose }: {
  projectID?: string; initialResources?: LocalRef[]; installation?: Installation; onClose: () => void
}) {
  const { t, i18n } = useTranslation()
  const [projectID, setProjectID] = useState(defaultProject || installation?.project_id || '')
  const [choices, setChoices] = useState<ExportResource[]>([])
  const [selected, setSelected] = useState<string[]>([])
  const [name, setName] = useState(installation?.package.name || '')
  const [id, setID] = useState(installation?.package.id || randomUUID())
  const [native, setNative] = useState(false)
  const [definitions, setDefinitions] = useState<ExportDefinition[]>([])
  const [definitionID, setDefinitionID] = useState('')
  const [saveDefinition, setSaveDefinition] = useState(false)
  const [plan, setPlan] = useState<ExportPlan>()
  const [requestedRefs, setRequestedRefs] = useState(initialResources || installation?.bindings.map((b) => b.local))
  const { busy, setBusy, error, setError, run } = useDialogAction(true)
  const [books] = useMarketBooks(setError)

  useEffect(() => {
    let active = true
    void exchange<ExportDefinition[]>('/export-definitions')
      .then((items) => { if (active) setDefinitions(items) })
      .catch(() => { if (active) setError(t('market.errors.operationFailed')) })
    return () => { active = false }
  }, [setError, t])

  useEffect(() => {
    let alive = true
    setBusy(true); setError('')
    void exchange<ExportResource[]>(`/export-resources${projectID ? `?project_id=${encodeURIComponent(projectID)}` : ''}`)
      .then((result) => {
        if (!alive) return
        // Each kind exports the project collection or its acquired collections, never both.
        const filtered = result.filter((r) => {
          if (!isCollectionKind(r.local.kind)) return true
          const collections = requestedRefs?.filter((ref) => ref.kind === r.local.kind)
          return collections?.length ? collections.some((ref) => ref.id === r.local.id && ref.project_id === r.local.project_id) : r.local.id === 'all'
        })
        setChoices(filtered)
        if (requestedRefs) {
          setSelected(filtered.filter((r) => requestedRefs.some((ref) => ref.kind === r.local.kind && ref.scope === r.local.scope && ref.id === r.local.id && ref.project_id === r.local.project_id)).map(resourceKey))
        }
      })
      .catch(() => { if (alive) setError(t('market.errors.operationFailed')) })
      .finally(() => { if (alive) setBusy(false) })
    return () => { alive = false }
  }, [projectID, requestedRefs, setBusy, setError, t])

  const resources = choices.filter((r) => selected.includes(resourceKey(r)))
  const nativeAllowed = resources.length === 1 && (resources[0].local.kind === 'skill' || resources[0].local.kind.startsWith('extension.'))

  const handleDeleteDefinition = () => {
    const def = definitions.find((item) => item.package.id === definitionID)
    if (!def) return
    void run(async () => {
      await exchange(`/export-definitions/${encodeURIComponent(definitionID)}?revision=${encodeURIComponent(def.revision)}`, undefined, 'DELETE')
      setDefinitions((items) => items.filter((item) => item.package.id !== definitionID))
      setDefinitionID(''); setSaveDefinition(false)
    })
  }

  const handleSubmit = () => void run(async () => {
    if (plan) {
      await downloadExport(plan)
      toast.success(t('market.export.done'))
      onClose()
      return
    }
    const request = {
      resources: resources.map((r) => r.local),
      package: { ...(definitions.find((item) => item.package.id === definitionID)?.package || installation?.package || { locale: i18n.resolvedLanguage || i18n.language }), id, name },
      native: nativeAllowed && native,
      installation_id: installation?.installation_id,
    }
    const preview = await exchange<ExportPlan>('/exports', request)
    if (saveDefinition) {
      const existing = definitions.find((item) => item.package.id === definitionID && item.package.id === id)
      const saved = await exchange<ExportDefinition>('/export-definitions', { ...request, revision: existing?.revision }, 'PUT')
      setDefinitions((items) => [...items.filter((item) => item.package.id !== id), saved])
      setDefinitionID(id)
    }
    setPlan(preview)
  })

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose() }}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>{t('market.export.title')}</DialogTitle>
          <DialogDescription>{t('market.export.help')}</DialogDescription>
        </DialogHeader>
        {!plan ? (
          <FieldGroup>
            {definitions.length > 0 && (
              <Field>
                <FieldLabel>{t('market.export.saved')}</FieldLabel>
                <div className="flex gap-2">
                  <Select value={definitionID || 'new'} onValueChange={(value) => {
                    setDefinitionID(value === 'new' ? '' : value)
                    const def = definitions.find((item) => item.package.id === value)
                    if (!def) return
                    setID(def.package.id); setName(def.package.name); setNative(!!def.native)
                    setProjectID(def.resources.find((ref) => ref.project_id)?.project_id || '')
                    setRequestedRefs(def.resources); setSaveDefinition(true)
                  }}>
                    <SelectTrigger className="min-w-0 flex-1"><SelectValue /></SelectTrigger>
                    <SelectContent>
                      <SelectItem value="new">{t('market.export.new')}</SelectItem>
                      {definitions.map((def) => <SelectItem key={def.package.id} value={def.package.id}>{def.package.name}</SelectItem>)}
                    </SelectContent>
                  </Select>
                  {definitionID && <Button variant="outline" disabled={busy} onClick={handleDeleteDefinition}>{t('common.delete')}</Button>}
                </div>
              </Field>
            )}
            {!installation && !initialResources && (
              <Field>
                <FieldLabel>{t('market.import.project')}</FieldLabel>
                <Select value={projectID || 'global'} onValueChange={(value) => { setProjectID(value === 'global' ? '' : value); setRequestedRefs(undefined); setSelected([]) }}>
                  <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
                  <SelectContent>
                    <SelectItem value="global">{t('market.import.global')}</SelectItem>
                    {books.map((book) => <SelectItem key={book.project_id} value={book.project_id}>{book.name}</SelectItem>)}
                  </SelectContent>
                </Select>
              </Field>
            )}
            <Field>
              <FieldLabel htmlFor="export-name">{t('market.export.name')}</FieldLabel>
              <Input id="export-name" value={name} onChange={(e) => setName(e.target.value)} />
            </Field>
            <Field>
              <FieldLabel htmlFor="export-id">{t('market.export.id')}</FieldLabel>
              <Input id="export-id" value={id} onChange={(e) => setID(e.target.value)} />
            </Field>
            <ExportResourcePicker
              choices={choices}
              selected={resources}
              busy={busy}
              onCheckedChange={(items, checked) => {
                const keys = items.map(resourceKey)
                setSelected((cur) => checked ? [...new Set([...cur, ...keys])] : cur.filter((v) => !keys.includes(v)))
              }}
            />
            {nativeAllowed && (
              <Field orientation="horizontal">
                <Checkbox id="native-export" checked={native} onCheckedChange={(c) => setNative(c === true)} />
                <FieldLabel htmlFor="native-export">{t('market.export.native')}</FieldLabel>
              </Field>
            )}
            <Field orientation="horizontal">
              <Checkbox id="save-export-definition" checked={saveDefinition} onCheckedChange={(v) => setSaveDefinition(v === true)} />
              <FieldLabel htmlFor="save-export-definition">{t('market.export.save')}</FieldLabel>
            </Field>
          </FieldGroup>
        ) : (
          <div className="space-y-3">
            <p className="text-sm">{t('market.export.summary', { count: plan.resources.length || resources.length, files: plan.files, size: Math.ceil(plan.bytes / 1024) })}</p>
            <ul className="max-h-72 divide-y overflow-auto rounded-lg border">
              {plan.resources.map((r) => (
                <li key={r.id} className="p-3 text-sm break-all">
                  {t(`market.kinds.${r.kind}`)}
                  <div className="text-xs text-muted-foreground">{r.path}</div>
                </li>
              ))}
            </ul>
            <p className="text-xs text-muted-foreground">{t('market.export.frozen')}</p>
          </div>
        )}
        {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={plan ? () => setPlan(undefined) : onClose}>{t(plan ? 'market.back' : 'common.cancel')}</Button>
          <Button disabled={busy || !resources.length || !name.trim() || !/^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/.test(id)} onClick={handleSubmit}>
            {t(busy ? 'market.working' : plan ? 'market.export.download' : 'market.export.review')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
