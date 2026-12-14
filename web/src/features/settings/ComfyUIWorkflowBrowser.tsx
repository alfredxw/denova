import { useRef, useState, type ChangeEvent, type ReactNode } from 'react'
import { Check, CircleAlert, FileJson, LoaderCircle, RefreshCw, Server, SlidersHorizontal } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { Field, FieldContent, FieldDescription, FieldGroup, FieldTitle } from '@/components/ui/field'
import { Separator } from '@/components/ui/separator'
import { cn } from '@/lib/utils'
import { discoverComfyUIWorkflows, loadComfyUIWorkflow } from './api'
import { SelectBox, useAbortableRequest } from './settings-primitives'
import type { ComfyUIBindingCandidates, ComfyUIBindings, ComfyUIInputBinding, ComfyUIInputCandidate, ComfyUIProfileSettings, ComfyUIWorkflowCatalog, ComfyUIWorkflowStatus, ComfyUIWorkflowSummary, ImageAPIEndpointSettings, ImageAPIProfileSettings } from './types'

type Activity = 'idle' | 'discovering' | 'importing' | 'loading'
const WORKFLOW_VALUE = '__workflow_value__'
const STATUS_VARIANT: Record<ComfyUIWorkflowStatus, 'secondary' | 'outline' | 'destructive'> = { ready: 'secondary', stale: 'outline', not_run: 'outline', invalid: 'destructive' }
const bindingKey = (b: ComfyUIInputBinding) => JSON.stringify([b.node_id, b.input_name])
const errText = (e: unknown) => e instanceof Error ? e.message : String(e)
const isObj = (v: unknown): v is Record<string, unknown> => Boolean(v) && typeof v === 'object' && !Array.isArray(v)
const isComfyUIAPIWorkflow = (v: unknown) => isObj(v) && Object.values(v).length > 0 && Object.values(v).every(n => isObj(n) && typeof n.class_type === 'string' && isObj(n.inputs))

const WorkflowNotice = ({ icon, iconClass, title, description, actions }: { icon: ReactNode; iconClass?: string; title: string; description: string; actions?: ReactNode }) => (
  <Empty className={cn('rounded-none p-4', actions ? 'gap-3' : 'gap-2')}>
    <EmptyHeader className={actions ? 'gap-1.5' : 'gap-1'}><EmptyMedia variant="icon" className={iconClass}>{icon}</EmptyMedia><EmptyTitle>{title}</EmptyTitle><EmptyDescription className="text-xs">{description}</EmptyDescription></EmptyHeader>
    {actions && <EmptyContent className="flex-row flex-wrap justify-center">{actions}</EmptyContent>}
  </Empty>
)

export function ComfyUIWorkflowBrowser({ endpoint, profile, onChange }: {
  endpoint: ImageAPIEndpointSettings; profile: ImageAPIProfileSettings; onChange: (settings: ComfyUIProfileSettings) => void
}) {
  const { t } = useTranslation(), fileInputRef = useRef<HTMLInputElement>(null)
  const [catalog, setCatalog] = useState<ComfyUIWorkflowCatalog | null>(null), [activity, setActivity] = useState<Activity>('idle')
  const [loadingPath, setLoadingPath] = useState(''), [error, setError] = useState(''), [candidates, setCandidates] = useState<ComfyUIBindingCandidates>({})
  const resetTransient = () => { setActivity('idle'); setLoadingPath(''); setError(''); setCandidates({}) }
  const req = useAbortableRequest(`${endpoint.base_url ?? ''}\0${endpoint.api_key ?? ''}\0${JSON.stringify(endpoint.headers ?? {})}`, () => { setCatalog(null); resetTransient() })

  const settings = profile.comfyui ?? { workflow_mode: 'remote' as const }, isImported = settings.workflow_mode === 'api', bindings = settings.bindings ?? {}
  const selectedSummary = catalog?.workflows.find(w => w.path === settings.workflow_path)
  const needsParsing = !isImported && selectedSummary !== undefined && selectedSummary.status !== 'invalid' && (!settings.workflow || selectedSummary.status !== 'ready')
  const showBindings = !isImported && Boolean(settings.workflow) && (!selectedSummary || selectedSummary.status === 'ready')

  const runTask = async (next: Activity, path: string, fn: (signal: AbortSignal) => Promise<void>, onErr: (err: unknown) => string) => {
    const c = req.start(); setActivity(next); setLoadingPath(path); setError('')
    try { await fn(c.signal) } catch (err) { if (!c.signal.aborted) setError(onErr(err)) }
    finally { if (req.clearIfCurrent(c)) { setActivity('idle'); setLoadingPath('') } }
  }
  const load = (w: ComfyUIWorkflowSummary) => w.status !== 'ready' ? Promise.resolve() : runTask('loading', w.path, async signal => {
    const snap = await loadComfyUIWorkflow(endpoint, profile, w.path, signal); if (signal.aborted) return
    setCandidates(snap.candidates ?? {})
    onChange({ workflow_mode: 'remote', workflow: snap.workflow, workflow_name: snap.name, workflow_id: snap.workflow_id, workflow_path: snap.path, workflow_modified: snap.modified, workflow_job_id: snap.job_id, workflow_job_time: snap.job_time, bindings: snap.bindings })
  }, err => t('settings.imageApi.workflowLoadFailure', { error: errText(err) }))
  const discover = () => runTask('discovering', '', async signal => {
    const result = await discoverComfyUIWorkflows(endpoint, profile, signal); if (signal.aborted) return
    setCatalog(result)
    const selected = result.workflows.find(w => w.path === settings.workflow_path)
    if (selected?.status === 'ready' && !isImported && !settings.workflow) await load(selected)
  }, err => t('settings.imageApi.workflowDiscoveryFailure', { error: errText(err) }))
  const selectWorkflow = async (w: ComfyUIWorkflowSummary) => {
    if (w.status === 'invalid') return
    if (w.status === 'ready') { await load(w); return }
    req.abort(); resetTransient()
    onChange({ workflow_mode: 'remote', workflow_name: w.name, workflow_id: w.workflow_id, workflow_path: w.path, workflow_modified: w.modified })
  }
  const importWorkflow = async (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]; e.target.value = ''; if (!file) return
    if (file.size > 5 * 1024 * 1024) { setError(t('settings.imageApi.workflowTooLarge')); return }
    await runTask('importing', '', async signal => {
      const workflow = await file.text(); if (signal.aborted) return
      if (!isComfyUIAPIWorkflow(JSON.parse(workflow))) throw new Error('invalid-api-format')
      setCandidates({}); onChange({ workflow_mode: 'api', workflow, workflow_name: file.name })
    }, err => { console.warn(`[settings] failed to read ComfyUI API workflow file=${file.name}`, err); return t('settings.imageApi.workflowInvalid') })
  }
  const updateBinding = (name: keyof ComfyUIBindings, binding?: ComfyUIInputBinding) => {
    const next = { ...bindings }; if (binding) next[name] = binding; else delete next[name]
    onChange({ ...settings, workflow_mode: 'remote', bindings: Object.keys(next).length > 0 ? next : undefined })
  }
  const actionButtons = (inNotice: boolean) => (
    <>
      <Button type="button" variant="outline" size="sm" disabled={activity !== 'idle'} onClick={() => void discover()}>
        {!inNotice && activity === 'discovering' ? <LoaderCircle className="animate-spin" data-icon="inline-start" /> : <RefreshCw data-icon="inline-start" />}
        {t(inNotice ? 'settings.imageApi.workflowRefresh' : activity === 'discovering' ? 'settings.imageApi.workflowDiscovering' : catalog ? 'settings.imageApi.workflowRefresh' : 'settings.imageApi.workflowDiscover')}
      </Button>
      <Button type="button" variant="outline" size="sm" disabled={activity !== 'idle'} onClick={() => fileInputRef.current?.click()}>
        {!inNotice && activity === 'importing' ? <LoaderCircle className="animate-spin" data-icon="inline-start" /> : <FileJson data-icon="inline-start" />}
        {t(inNotice ? 'settings.imageApi.workflowUpload' : activity === 'importing' ? 'settings.imageApi.workflowImporting' : isImported ? 'settings.imageApi.workflowReplace' : 'settings.imageApi.workflowUpload')}
      </Button>
    </>
  )

  return (
    <div className="overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] md:col-span-12">
      <input ref={fileInputRef} type="file" accept=".json,application/json" aria-label={t('settings.imageApi.workflowUpload')} className="hidden" onChange={e => void importWorkflow(e)} />
      <div className="flex flex-col gap-2 p-2.5 sm:flex-row sm:items-center">
        <div className="flex min-w-0 flex-1 items-start gap-2">
          {isImported ? <FileJson className="mt-0.5 size-4 shrink-0 text-[var(--nova-text-muted)]" aria-hidden="true" /> : <Server className="mt-0.5 size-4 shrink-0 text-[var(--nova-text-muted)]" aria-hidden="true" />}
          <div className="min-w-0">
            <div className="truncate text-xs font-medium text-[var(--nova-text)]">{settings.workflow_name || t('settings.imageApi.workflowRemoteEmptyTitle')}</div>
            <div className="break-words text-[11px] leading-4 text-[var(--nova-text-faint)]">{isImported ? t('settings.imageApi.workflowImportedHint') : settings.workflow_path || t('settings.imageApi.workflowRemoteHint')}</div>
          </div>
        </div>
        <div className="flex flex-wrap gap-1.5">{actionButtons(false)}</div>
      </div>
      {error && <><Separator /><div role="alert" className="px-2.5 py-2 text-[11px] leading-4 text-destructive">{error}</div></>}
      {catalog && (
        <><Separator /><div className="p-1.5">
          {catalog.workflows.length === 0 ? <WorkflowNotice icon={<Server />} title={t('settings.imageApi.workflowRemoteEmptyTitle')} description={t('settings.imageApi.workflowRemoteEmpty')} />
            : catalog.workflows.map(w => {
              const selected = w.path === settings.workflow_path, selectable = w.status !== 'invalid' && activity === 'idle'
              return (
                <button key={w.path} type="button" disabled={!selectable} aria-pressed={selected} onClick={() => void selectWorkflow(w)}
                  className={cn('grid w-full grid-cols-[minmax(0,1fr)_auto] items-center gap-2 rounded-[calc(var(--nova-radius)-2px)] px-2 py-2 text-left transition-colors', selected && 'bg-[var(--nova-surface-3)]', selectable ? 'hover:bg-[var(--nova-surface-2)]' : 'cursor-not-allowed opacity-70')}>
                  <span className="min-w-0">
                    <span className="flex items-center gap-1.5"><span className="truncate text-xs font-medium text-[var(--nova-text)]">{w.name}</span>{selected && <Check className="size-3.5 shrink-0 text-[var(--nova-text-muted)]" aria-label={t('settings.imageApi.workflowSelected')} />}</span>
                    <span className="block truncate text-[11px] text-[var(--nova-text-faint)]">{w.path}</span>
                  </span>
                  <Badge variant={STATUS_VARIANT[w.status]}>{w.path === loadingPath && <LoaderCircle className="animate-spin" data-icon="inline-start" />}{t(`settings.imageApi.workflowStatus.${w.status}`)}</Badge>
                </button>
              )
            })}
          <div className="px-2 pb-1 pt-1.5 text-[10px] leading-4 text-[var(--nova-text-faint)]">{t('settings.imageApi.workflowStatusHelp')}</div>
        </div></>
      )}
      {needsParsing && <><Separator /><WorkflowNotice icon={<CircleAlert />} iconClass="text-amber-600 dark:text-amber-400" title={t('settings.imageApi.workflowParseRequired')} description={t('settings.imageApi.workflowParseRequiredHint')} actions={actionButtons(true)} /></>}
      {showBindings && (
        <><Separator />
          <div className="px-2.5 py-2.5">
            <div className="flex items-center justify-between gap-2">
              <div className="flex min-w-0 items-center gap-2"><SlidersHorizontal className="size-4 shrink-0 text-[var(--nova-text-muted)]" aria-hidden="true" /><div className="text-xs font-medium leading-4 text-[var(--nova-text)]">{t('settings.imageApi.workflowBindings')}</div></div>
              <Badge className="shrink-0" variant={bindings.prompt ? 'secondary' : 'destructive'}>{bindings.prompt ? <Check data-icon="inline-start" /> : <CircleAlert data-icon="inline-start" />}{t(bindings.prompt ? 'settings.imageApi.workflowBindingsReady' : 'settings.imageApi.workflowBindingsMissing')}</Badge>
            </div>
            <div className="mt-0.5 pl-6 text-[11px] leading-4 text-[var(--nova-text-faint)]">{t('settings.imageApi.workflowBindingsHint')}</div>
          </div>
          <Separator />
          <FieldGroup className="gap-0 divide-y divide-[var(--nova-border)]">
            {([['prompt', 'Prompt', true], ['count', 'Count', false]] as const).map(([key, suffix, reqField]) => (
              <Field key={key} orientation="responsive" data-invalid={reqField && !bindings[key] ? true : undefined} className="px-2.5 py-2.5">
                <FieldContent><FieldTitle>{t(`settings.imageApi.workflowBinding${suffix}`)}</FieldTitle><FieldDescription className="text-xs">{t(`settings.imageApi.workflowBinding${suffix}Hint`)}</FieldDescription></FieldContent>
                <BindingSelect label={t(`settings.imageApi.workflowBinding${suffix}`)} binding={bindings[key]} candidates={candidates[key] ?? []} required={reqField} onChange={b => updateBinding(key, b)} />
              </Field>
            ))}
            <Field orientation="responsive" className="px-2.5 py-2.5">
              <FieldContent><FieldTitle>{t('settings.imageApi.workflowBindingSize')}</FieldTitle><FieldDescription className="text-xs">{t('settings.imageApi.workflowBindingSizeHint')}</FieldDescription></FieldContent>
              <div className="grid w-full gap-2 sm:grid-cols-2 md:w-[28.5rem]">
                {([['width', 'Width'], ['height', 'Height']] as const).map(([k, s]) => <BindingSelect key={k} label={t(`settings.imageApi.workflowBinding${s}`)} binding={bindings[k]} candidates={candidates[k] ?? []} triggerClassName="md:w-56" onChange={b => updateBinding(k, b)} />)}
              </div>
            </Field>
          </FieldGroup></>
      )}
    </div>
  )
}

function BindingSelect({ label, binding, candidates, required, triggerClassName, onChange }: {
  label: string; binding?: ComfyUIInputBinding; candidates: ComfyUIInputCandidate[]; required?: boolean; triggerClassName?: string; onChange: (binding?: ComfyUIInputBinding) => void
}) {
  const { t } = useTranslation()
  const available = !binding || candidates.some(c => bindingKey(c) === bindingKey(binding)) ? candidates : [{ ...binding, label: '' }, ...candidates]
  return (
    <SelectBox value={binding ? bindingKey(binding) : WORKFLOW_VALUE} ariaLabel={label} ariaInvalid={required && !binding ? true : undefined} triggerClassName={cn('md:w-72', triggerClassName)} contentClassName="max-h-80"
      options={[{ value: WORKFLOW_VALUE, label: t(required ? 'settings.imageApi.workflowBindingUnbound' : 'settings.imageApi.workflowBindingWorkflowValue') }, ...available.map(c => ({ value: bindingKey(c), label: `${c.label ? `${c.label} · ` : ''}${c.node_id}.${c.input_name}` }))]}
      onValueChange={next => { if (next === WORKFLOW_VALUE) { onChange(undefined); return } const sel = available.find(c => bindingKey(c) === next); if (sel) onChange({ node_id: sel.node_id, input_name: sel.input_name }) }} />
  )
}
