import { useEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTheme } from 'next-themes'
import { useTranslation } from 'react-i18next'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldLabel } from '@/components/ui/field'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { getAgentChatProjects } from '@/features/agent-chat/api'
import { fetchAPI, requestJSON } from '@/lib/api-client/client'
import { randomUUID } from '@/lib/uuid'
import { consumer, localized, management, platformError, platformLocale, releasePluginConsumer, type ContributionContext, type ProjectExtensionConfiguration, type ProjectPlugin, type RuntimeSnapshot } from './api'
import { ConfigurationForm, configurationValidator } from './ConfigurationForm'
import type { PluginActionSelection, PluginLauncherTarget } from './PluginWorkspace'
import { RuntimeSetup, type Setup } from './RuntimeSetup'

export function PluginLauncher({ target, onClose, onSelect }: { target: PluginLauncherTarget; onClose: () => void; onSelect: (selection: PluginActionSelection) => Promise<void> }) {
  const { t, i18n } = useTranslation()
  const client = useQueryClient()
  const [projectId, setProjectId] = useState(target.projectId ?? '')
  const [scene, setScene] = useState<ContributionContext>(target.context ?? 'general')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const projects = useQuery({ queryKey: ['platform', 'projects'], queryFn: () => getAgentChatProjects() })
  const configuration = useQuery({ queryKey: ['platform', 'project-config', projectId], queryFn: () => management<ProjectExtensionConfiguration>(`/projects/${projectId}/extensions`), enabled: Boolean(projectId) })
  const plugins = useQuery({ queryKey: ['platform', 'project-plugins', projectId, scene, i18n.language], queryFn: () => management<ProjectPlugin[]>(`/projects/${projectId}/plugins?context=${scene}&locale=${platformLocale(i18n.language)}`), enabled: Boolean(projectId) })
  const [models, setModels] = useState<Record<string, string>>({})
  useEffect(() => { setModels(configuration.data?.extensions.models ?? {}) }, [configuration.data])

  const projectName = projects.data?.find((p) => p.id === projectId)?.name ?? projectId
  const compare = (a: { id: string; title: ProjectPlugin['name'] }, b: { id: string; title: ProjectPlugin['name'] }) => localized(a.title, i18n.language).localeCompare(localized(b.title, i18n.language), i18n.language) || a.id.localeCompare(b.id)
  const entries = (plugins.data ?? []).filter((p) => !target.pluginId || target.pluginId === p.id).sort((a, b) => compare({ id: a.id, title: a.name }, { id: b.id, title: b.name }))
  const modelChanged = JSON.stringify(models) !== JSON.stringify(configuration.data?.extensions.models ?? {})
  const changeSetup = (setup: Setup) => { setProjectId(setup.projectId); setModels(setup.models) }

  const save = async (disabledPlugins = configuration.data?.extensions.disabledPlugins ?? []) => {
    if (!configuration.data) return
    const saved = await management<ProjectExtensionConfiguration>(`/projects/${projectId}/extensions`, 'PUT', { expectedRevision: configuration.data.revision, extensions: { disabledPlugins, models } })
    client.setQueryData(['platform', 'project-config', projectId], saved)
    await client.invalidateQueries({ queryKey: ['platform', 'project-plugins', projectId] })
  }
  const perform = async (work: () => Promise<void>) => {
    setError(''); setBusy(true)
    try { await work() } catch (cause) { console.error('[plugins] project action failed', { projectId, error: cause }); setError(platformError(cause)) } finally { setBusy(false) }
  }

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose() }}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader><DialogTitle>{t('platform.plugins.actions')}</DialogTitle><DialogDescription>{t('platform.plugins.description')}</DialogDescription></DialogHeader>
        <fieldset disabled={busy} className="flex min-w-0 flex-col gap-4">
          <RuntimeSetup projectLocked={Boolean(target.projectId)} value={{ projectId, models, configuration: {} }} onChange={changeSetup} />
          {target.projectId && <p className="break-words text-sm text-muted-foreground">{t('platform.project')}: {projectName}</p>}
          {!target.context && (
            <Field><FieldLabel>{t('platform.plugins.context')}</FieldLabel>
              <Select value={scene} onValueChange={(v) => setScene(v as ContributionContext)}>
                <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
                <SelectContent><SelectGroup>{(['writing', 'game', 'general'] as const).map((v) => <SelectItem key={v} value={v}>{t(`platform.plugins.context.${v}`)}</SelectItem>)}</SelectGroup></SelectContent>
              </Select>
            </Field>
          )}
          {(error || plugins.error || configuration.error) && <InlineErrorNotice message={error || platformError(plugins.error || configuration.error)} />}
          {projectId && plugins.isPending && <p role="status">{t('common.loading')}</p>}
          {projectId && plugins.isSuccess && entries.length === 0 && <p className="text-sm text-muted-foreground">{t('platform.plugins.empty')}</p>}
          {entries.map((plugin) => (
            <section key={plugin.id} className="flex min-w-0 flex-col gap-3 rounded-md border p-3">
              <div className="flex items-start justify-between gap-3">
                <h3 className="min-w-0 break-words font-medium">{localized(plugin.name, i18n.language)}</h3>
                <Switch aria-label={t('platform.plugins.projectEnabled', { name: localized(plugin.name, i18n.language) })} checked={!configuration.data?.extensions.disabledPlugins.includes(plugin.id)} disabled={!configuration.data}
                  onCheckedChange={(enabled) => void perform(() => save(enabled ? configuration.data!.extensions.disabledPlugins.filter((id) => id !== plugin.id) : [...configuration.data!.extensions.disabledPlugins, plugin.id]))} />
              </div>
              {!plugin.enabled && <p className="text-sm text-muted-foreground">{t('platform.plugins.disabled')}</p>}
              {plugin.problem && <InlineErrorNotice message={t(plugin.problem.messageKey)} />}
              {plugin.models.length > 0 && <RuntimeSetup projectLocked value={{ projectId, models, configuration: {} }} modelRequirements={plugin.models} onChange={changeSetup} />}
              <div className="flex flex-wrap gap-2">
                {plugin.actions.toSorted(compare).map((action) => (
                  <Button key={action.kind + action.id} variant="outline" disabled={!plugin.enabled || Boolean(plugin.problem) || !configuration.data || plugin.models.some((s) => s.required && !models[s.key])}
                    onClick={() => void perform(async () => { if (modelChanged) await save(); await onSelect({ projectId, projectName, context: scene, plugin, action }) })}>
                    {localized(action.title, i18n.language)}
                  </Button>
                ))}
              </div>
              <PluginContentTransfer projectId={projectId} pluginId={plugin.id} />
              {plugin.actions.length === 0 && <p className="text-sm text-muted-foreground">{t('platform.plugins.toolsOnly')}</p>}
            </section>
          ))}
          {modelChanged && <Button disabled={!configuration.data} onClick={() => void perform(() => save())}>{t('platform.plugins.saveModels')}</Button>}
        </fieldset>
      </DialogContent>
    </Dialog>
  )
}

function PluginContentTransfer({ projectId, pluginId }: { projectId: string; pluginId: string }) {
  const { t } = useTranslation()
  const input = useRef<HTMLInputElement>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [imported, setImported] = useState(false)
  const endpoint = `/api/platform/manage/projects/${projectId}/plugins/${pluginId}/content`
  const perform = async (work: () => Promise<void>) => {
    setError(''); setBusy(true)
    try { await work() } catch (cause) { console.error('[plugins] content transfer failed', { projectId, pluginId, error: cause }); setError(platformError(cause)) } finally { setBusy(false) }
  }
  return (
    <details className="text-sm">
      <summary className="cursor-pointer">{t('platform.plugins.content')}</summary>
      <p className="mt-2 text-muted-foreground">{t('platform.plugins.contentHelp')}</p>
      <div className="mt-2 flex flex-wrap gap-2">
        <Button variant="outline" size="sm" disabled={busy} onClick={() => void perform(async () => {
          const response = await fetchAPI(endpoint)
          if (!response.ok) { const body = await response.json(); throw new Error(t(body.messageKey)) }
          const url = URL.createObjectURL(await response.blob()), link = document.createElement('a')
          link.href = url; link.download = `${pluginId}-content.zip`; link.click(); setTimeout(() => URL.revokeObjectURL(url), 1000)
        })}>{t('platform.plugins.exportContent')}</Button>
        <Button variant="outline" size="sm" disabled={busy} onClick={() => input.current?.click()}>{t('platform.plugins.importContent')}</Button>
        <input ref={input} type="file" accept=".zip,application/zip" className="hidden" aria-label={t('platform.plugins.importContent')} onChange={(e) => {
          const file = e.target.files?.[0]; e.target.value = ''
          if (file) void perform(async () => { await requestJSON(endpoint, { method: 'POST', headers: { 'Content-Type': 'application/zip' }, body: file }); setImported(true) })
        }} />
      </div>
      {imported && <p role="status">{t('platform.plugins.contentImported')}</p>}
      {error && <InlineErrorNotice message={error} />}
    </details>
  )
}

export function PluginCommandDialog({ selection, onClose }: { selection: PluginActionSelection; onClose: () => void }) {
  const { t, i18n } = useTranslation()
  const { resolvedTheme } = useTheme()
  const [input, setInput] = useState<Record<string, unknown>>({})
  const [busy, setBusy] = useState(false)
  const [result, setResult] = useState('')
  const [error, setError] = useState('')
  const abort = useRef<AbortController | null>(null)
  const activeRuntime = useRef<RuntimeSnapshot | null>(null)
  const mounted = useRef(true)

  useEffect(() => {
    mounted.current = true
    const release = () => {
      abort.current?.abort()
      if (activeRuntime.current) void releasePluginConsumer(activeRuntime.current).catch((e) => console.error('[plugins] release command failed', e))
    }
    window.addEventListener('pagehide', release)
    return () => { mounted.current = false; window.removeEventListener('pagehide', release); release() }
  }, [])

  const run = async () => {
    if (busy || !selection.action.form) return
    if (configurationValidator.validateFormData(input, selection.action.form.schema).errors.length) { setError(t('platform.settings.invalidValue')); return }
    const controller = new AbortController()
    abort.current = controller; setBusy(true); setResult(''); setError('')
    let runtime: RuntimeSnapshot | undefined
    try {
      runtime = await management<RuntimeSnapshot>('/plugin-actions/open', 'POST', {
        projectId: selection.projectId, pluginId: selection.plugin.id, releaseId: selection.plugin.releaseId, context: selection.context,
        kind: 'command', actionId: selection.action.id, consumerId: randomUUID(), locale: i18n.language, theme: resolvedTheme,
      })
      activeRuntime.current = runtime
      controller.signal.throwIfAborted()
      const response = await consumer<{ content: string; data?: unknown }>(runtime, `/tools/${selection.action.target.id}/invoke`, 'POST', { input }, controller.signal)
      if (mounted.current) setResult([response.content, response.data === undefined ? '' : JSON.stringify(response.data, null, 2)].filter(Boolean).join('\n\n'))
    } catch (cause) {
      if (!controller.signal.aborted) console.error('[plugins] command failed', { plugin: selection.plugin.id, command: selection.action.id, error: cause })
      if (mounted.current) setError(controller.signal.aborted ? t('platform.plugins.cancelled') : platformError(cause))
    } finally {
      if (runtime) await releasePluginConsumer(runtime).catch((e) => { console.error('[plugins] release command failed', e); if (mounted.current) setError(platformError(e)) })
      activeRuntime.current = null; abort.current = null
      if (mounted.current) setBusy(false)
    }
  }

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose() }}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader><DialogTitle>{localized(selection.action.title, i18n.language)}</DialogTitle><DialogDescription>{localized(selection.plugin.name, i18n.language)} · {selection.projectName}</DialogDescription></DialogHeader>
        {selection.action.form && <ConfigurationForm definition={selection.action.form} values={input} disabled={busy} onChange={setInput} />}
        {error && <InlineErrorNotice message={error} />}
        {busy && <p role="status">{t('platform.plugins.running')}</p>}
        {result && (
          <div className="flex min-w-0 flex-col gap-2">
            <pre className="max-h-[45dvh] overflow-auto whitespace-pre-wrap break-words rounded-md bg-muted p-3 text-sm">{result}</pre>
            <Button variant="outline" onClick={() => void navigator.clipboard.writeText(result).catch((e) => setError(platformError(e)))}>{t('platform.plugins.copyResult')}</Button>
          </div>
        )}
        <DialogFooter>{busy ? <Button variant="outline" onClick={() => abort.current?.abort()}>{t('platform.plugins.cancel')}</Button> : <Button onClick={() => void run()}>{t('platform.plugins.run')}</Button>}</DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
