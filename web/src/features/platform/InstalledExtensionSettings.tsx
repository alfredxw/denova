import { useEffect, useId, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Info, LockKeyhole } from 'lucide-react'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Field, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Separator } from '@/components/ui/separator'
import { Switch } from '@/components/ui/switch'
import { APIError } from '@/lib/api-client/client'
import { management, platformError, platformLocale, type CatalogEntry, type ConfigurationDocument, type ConfigurationProblem, type PackageKind, type Release } from './api'
import { ConfigurationForm, configurationOverrides } from './ConfigurationForm'

export function ExtensionConfiguration({ kind, packageId, releaseId, active = true, onDirtyChange, onSaved }: {
  kind: PackageKind; packageId: string; releaseId: string; active?: boolean; onDirtyChange?: (dirty: boolean) => void; onSaved: () => void
}) {
  const { t, i18n } = useTranslation()
  const client = useQueryClient()
  const endpoint = `/packages/${kind}/${packageId}/settings`
  const locale = platformLocale(i18n.language)
  const queryKey = ['platform', 'settings', kind, packageId, releaseId, locale]
  const query = useQuery({
    queryKey, queryFn: () => management<ConfigurationDocument>(`${endpoint}?releaseId=${releaseId}&locale=${locale}`),
    enabled: active, placeholderData: (prev) => (prev?.releaseId === releaseId ? prev : undefined), staleTime: 0, refetchOnWindowFocus: false,
  })
  return (
    <section aria-label={t(`platform.settings.${kind}`)} className="flex min-w-0 flex-col gap-3">
      {query.isPending ? <><h2 className="text-sm font-semibold">{t(`platform.settings.${kind}`)}</h2><p role="status">{t('common.loading')}</p></>
        : !query.data ? <InlineErrorNotice message={platformError(query.error)} /> : <>
          {query.error && <InlineErrorNotice message={platformError(query.error)} />}
          <ConfigurationEditor key={releaseId} kind={kind} initial={query.data} endpoint={endpoint} locale={locale} onDirtyChange={onDirtyChange} onSaved={(saved) => { client.setQueryData(queryKey, saved); onSaved() }} />
        </>}
    </section>
  )
}

function ConfigurationEditor({ kind, initial, endpoint, locale, onDirtyChange, onSaved }: {
  kind: PackageKind; initial: ConfigurationDocument; endpoint: string; locale: string; onDirtyChange?: (dirty: boolean) => void; onSaved: (saved: ConfigurationDocument) => void
}) {
  const { t } = useTranslation()
  const [baseline, setBaseline] = useState(initial)
  const observed = useRef(initial)
  const [values, setValues] = useState(initial.values)
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState<ConfigurationProblem | undefined>(initial.problem)
  const [error, setError] = useState('')
  const dirty = Boolean(baseline.problem) || JSON.stringify(values) !== JSON.stringify(baseline.values)
  useEffect(() => onDirtyChange?.(dirty || busy), [busy, dirty, onDirtyChange])
  useEffect(() => {
    if (observed.current === initial) return
    observed.current = initial
    if (!dirty && !busy) { setBaseline(initial); setValues(initial.values); setProblem(initial.problem) }
  }, [busy, dirty, initial])

  const submit = async () => {
    setBusy(true); setError(''); setProblem(undefined)
    try {
      const result = await management<ConfigurationDocument>(`${endpoint}?locale=${locale}`, 'PUT', {
        releaseId: baseline.releaseId, expectedRevision: baseline.revision,
        overrides: configurationOverrides(values, baseline.form?.defaults ?? {}),
      })
      setValues(result.values); setBaseline(result); onSaved(result)
    } catch (cause) {
      console.error('[extensions] configuration operation failed', { endpoint, cause })
      if (cause instanceof APIError && typeof cause.payload.messageKey === 'string') setProblem(cause.payload as unknown as ConfigurationProblem)
      else setError(platformError(cause))
    } finally { setBusy(false) }
  }

  const heading = <h2 className="text-sm font-semibold">{t(`platform.settings.${kind}`)}</h2>
  if (!initial.form && !initial.problem) return <>{heading}<p className="text-sm text-muted-foreground">{t('platform.settings.empty')}</p></>
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        {heading}
        <div className="ml-auto flex flex-wrap items-center gap-2">
          <p className="mr-1 text-xs text-muted-foreground" title={t('platform.settings.help')}>{t(kind === 'plugin' ? 'platform.settings.effectiveNextTask' : 'platform.settings.effectiveNextStart')}</p>
          {dirty && <Button variant="ghost" size="sm" disabled={busy} onClick={() => { setValues(baseline.values); setProblem(baseline.problem); setError('') }}>{t('common.cancel')}</Button>}
          <Button variant="outline" size="sm" disabled={busy || !dirty} onClick={() => void submit()}>{t('platform.settings.save')}</Button>
          <Button variant="ghost" size="sm" disabled={busy} onClick={() => { setValues(initial.form?.defaults ?? {}); setError('') }}>{t('platform.settings.restoreDefaults')}</Button>
        </div>
      </div>
      {initial.form && <ConfigurationForm definition={initial.form} values={values} disabled={busy} onChange={setValues} />}
      {problem && <InlineErrorNotice message={[t(problem.messageKey), ...(problem.fields ?? []).map((f) => `${f.path?.join('.') || t('platform.settings.form')}: ${t('platform.settings.invalidValue')}`)].filter(Boolean).join(' ')} />}
      {error && <InlineErrorNotice message={error} />}
      {dirty && <p role="status" className="text-xs text-muted-foreground">{t('platform.settings.unsaved')}</p>}
    </div>
  )
}

/** Consumer settings belong to the extension; permissions remain host policy. */
export function InstalledExtensionSettings({ item, release, active, onDirtyChange, onSaved }: {
  item: CatalogEntry; release: Release; active: boolean; onDirtyChange: (dirty: boolean) => void; onSaved: () => void
}) {
  const [settingsDirty, setSettingsDirty] = useState(false)
  const [permissionsDirty, setPermissionsDirty] = useState(false)
  useEffect(() => onDirtyChange(settingsDirty || permissionsDirty), [onDirtyChange, permissionsDirty, settingsDirty])
  return (
    <div className="flex min-w-0 flex-col gap-4">
      <ExtensionConfiguration kind={item.kind} packageId={item.id} releaseId={release.ref.releaseId} active={active} onDirtyChange={setSettingsDirty} onSaved={onSaved} />
      <Separator />
      <InstalledPermissions item={item} release={release} onDirtyChange={setPermissionsDirty} onSaved={onSaved} />
    </div>
  )
}

function InstalledPermissions({ item, release, onDirtyChange, onSaved }: { item: CatalogEntry; release: Release; onDirtyChange: (dirty: boolean) => void; onSaved: () => void }) {
  const { t } = useTranslation()
  const id = useId()
  const initialGrants = release.grants ?? item.grants
  const [grants, setGrants] = useState(initialGrants)
  const [baseline, setBaseline] = useState(initialGrants)
  const observed = useRef(initialGrants)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const { required = [], optional = [] } = release.manifest.permissions
  const dirty = JSON.stringify([...grants].sort()) !== JSON.stringify([...baseline].sort())
  useEffect(() => onDirtyChange(dirty || busy), [busy, dirty, onDirtyChange])
  useEffect(() => {
    if (observed.current === initialGrants) return
    observed.current = initialGrants
    if (!dirty && !busy) { setBaseline(initialGrants); setGrants(initialGrants) }
  }, [busy, dirty, initialGrants])

  const save = async () => {
    setBusy(true); setError('')
    try {
      await management(`/packages/${item.kind}/${item.id}/permissions`, 'PUT', { releaseId: release.ref.releaseId, grants })
      setBaseline(grants); onSaved()
    } catch (cause) {
      console.error('[extensions] saving installed settings failed', { kind: item.kind, packageId: item.id, cause })
      setError(platformError(cause))
    } finally { setBusy(false) }
  }

  return (
    <section aria-label={t('platform.settings.permissions')} className="flex min-w-0 flex-col gap-3">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <h2 className="text-sm font-semibold">{t('platform.settings.permissions')}</h2>
        {required.length + optional.length > 0 && (
          <p className={`flex min-w-0 flex-1 items-start gap-1.5 text-xs leading-relaxed ${optional.length ? 'text-amber-700 dark:text-amber-400' : 'text-muted-foreground'}`}>
            <Info className="mt-0.5 size-3.5 shrink-0" aria-hidden="true" />{t(optional.length ? 'platform.settings.permissionsHelp' : 'platform.settings.requiredHelp')}
          </p>
        )}
        {optional.length > 0 && (
          <div className="ml-auto flex items-center gap-2">
            {dirty && <Button variant="ghost" size="sm" disabled={busy} onClick={() => { setGrants(baseline); setError('') }}>{t('common.cancel')}</Button>}
            <Button variant="outline" size="sm" disabled={busy || !dirty} onClick={() => void save()}>{t('platform.settings.savePermissions')}</Button>
          </div>
        )}
      </div>
      <FieldGroup className="gap-0 divide-y">
        {[...required, ...optional].map((permission) => {
          const isRequired = required.includes(permission)
          return (
            <Field key={permission} orientation="horizontal" className="min-h-10 gap-3 py-2">
              <FieldLabel htmlFor={id + permission} className="min-w-0 flex-1 flex-wrap [overflow-wrap:anywhere]">
                {t(`platform.permission.${permission}`)}{isRequired && <Badge variant="secondary"><LockKeyhole data-icon="inline-start" />{t('platform.required')}</Badge>}
              </FieldLabel>
              <Switch id={id + permission} aria-label={`${t(`platform.permission.${permission}`)}${isRequired ? ` (${t('platform.required')})` : ''}`}
                checked={grants.includes(permission)} disabled={busy || isRequired}
                onCheckedChange={(checked) => setGrants((cur) => (checked ? [...cur, permission] : cur.filter((v) => v !== permission)))} />
            </Field>
          )
        })}
        {required.length + optional.length === 0 && <p className="text-sm text-muted-foreground">{t('platform.settings.noPermissions')}</p>}
      </FieldGroup>
      {error && <InlineErrorNotice message={error} />}
      {dirty && <p role="status" className="text-xs text-muted-foreground">{t('platform.settings.unsaved')}</p>}
    </section>
  )
}
