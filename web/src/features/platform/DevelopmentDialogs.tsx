import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTheme } from 'next-themes'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { z } from 'zod'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import { AutosaveStatusIndicator } from '@/components/forms/autosave-status'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldDescription, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { closeTerminalSession, terminalAttachURL, type TerminalSessionInfo } from '@/features/agent-chat/terminal/api'
import { TerminalConnection } from '@/features/agent-chat/terminal/connection'
import { TerminalTabView } from '@/features/agent-chat/terminal/TerminalTabView'
import type { AgentChatTerminalTab } from '@/features/agent-chat/types'
import { useProjectFileEditor } from '@/features/files/use-project-file-editor'
import { getCurrentWorkspace } from '@/lib/api-client/workspace'
import { randomUUID } from '@/lib/uuid'
import { consumer, localized, management, platformError, platformLocale, sourceManifestPath, type Candidate, type DevelopmentSource, type Instance, type Manifest, type Release, type RuntimeSnapshot } from './api'
import { emptySetup, RuntimeSetup } from './RuntimeSetup'

const editableManifest = z.object({
  id: z.string(), version: z.string(),
  name: z.object({ 'zh-CN': z.string(), 'en-US': z.string() }).passthrough(),
  description: z.object({ 'zh-CN': z.string().optional(), 'en-US': z.string().optional() }).passthrough().optional(),
  permissions: z.object({ required: z.array(z.string()).optional(), optional: z.array(z.string()).optional() }).passthrough().optional(),
  game: z.object({ cover: z.string().optional() }).passthrough().optional(),
}).passthrough()

export function SourceManifestEditor({ source, refreshSignal, onSaved, onOpenFile, onFlushChange }: {
  source: DevelopmentSource; refreshSignal: number; onSaved: () => void; onOpenFile: (path: string) => void; onFlushChange: (flush: EditorFlushHandler | null) => void
}) {
  const { t, i18n } = useTranslation()
  const id = useId()
  const path = sourceManifestPath(source)
  const editor = useProjectFileEditor({ projectId: source.projectId, selectedPath: path, autoSaveEnabled: true, autoSaveDelayMs: 1200, onSaved })
  const language = platformLocale(i18n.language)
  const refreshed = useRef(refreshSignal)
  const manifest = useMemo(() => { try { return editableManifest.parse(JSON.parse(editor.draft)) } catch { return null } }, [editor.draft])

  useEffect(() => { onFlushChange(editor.flush); return () => onFlushChange(null) }, [editor.flush, onFlushChange])
  useEffect(() => {
    if (editor.loading || !editor.document || refreshed.current === refreshSignal) return
    refreshed.current = refreshSignal
    void editor.reload().catch((e) => console.error('[extensions] refresh manifest failed', { projectId: source.projectId, error: e }))
  }, [editor.loading, editor.document, editor.reload, refreshSignal, source.projectId])

  const update = (changes: Partial<z.infer<typeof editableManifest>>) => editor.setDraft(`${JSON.stringify({ ...manifest, ...changes }, null, 2)}\n`)
  if (editor.loading || (!editor.document && !editor.error)) return <p role="status" className="p-6 text-sm text-muted-foreground">{t('common.loading')}</p>

  return (
    <div className="flex min-w-0 flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <AutosaveStatusIndicator status={editor.status} error={editor.autoSaveError ? t('platform.sourceSaveFailed') : null} onRetry={() => editor.retry()} />
      </div>
      {editor.error && <InlineErrorNotice message={t('platform.sourceSaveFailed')} />}
      {!manifest ? <InlineErrorNotice message={t('platform.sourceInvalid')} /> : (
        <FieldGroup>
          <Field><FieldLabel htmlFor={`${id}-name`}>{t('platform.extensionName')}</FieldLabel><Input id={`${id}-name`} value={manifest.name[language]} onChange={(e) => update({ name: { ...manifest.name, [language]: e.target.value } })} /></Field>
          <Field><FieldLabel htmlFor={`${id}-description`}>{t('platform.extensionDescription')}</FieldLabel><Textarea id={`${id}-description`} value={manifest.description?.[language] ?? ''} onChange={(e) => update({ description: { ...manifest.description, [language]: e.target.value } })} /><FieldDescription>{t('platform.localizedSourceHelp')}</FieldDescription></Field>
          {source.kind === 'game' && manifest.game && <Field><FieldLabel htmlFor={`${id}-cover`}>{t('platform.sourceCover')}</FieldLabel><Input id={`${id}-cover`} value={manifest.game.cover ?? ''} placeholder="cover.png" onChange={(e) => update({ game: { ...manifest.game, cover: e.target.value || undefined } })} /><FieldDescription>{t('platform.sourceCoverHelp')}</FieldDescription></Field>}
          <Field><FieldLabel htmlFor={`${id}-version`}>{t('platform.sourceVersion')}</FieldLabel><Input id={`${id}-version`} value={manifest.version} onChange={(e) => update({ version: e.target.value })} /><FieldDescription>{t('platform.versionHelp')}</FieldDescription></Field>
        </FieldGroup>
      )}
      <details>
        <summary className="cursor-pointer text-sm text-muted-foreground">{t('platform.packageDetails')}</summary>
        <div className="mt-3 flex min-w-0 flex-col gap-4">
          {manifest && (
            <FieldGroup>
              <Field><FieldLabel htmlFor={`${id}-id`}>{t('platform.packageId')}</FieldLabel><Input id={`${id}-id`} value={manifest.id} readOnly /><FieldDescription>{t('platform.identityHelp')}</FieldDescription></Field>
              <Field><FieldLabel>{t('platform.capabilities')}</FieldLabel>
                <div className="flex flex-wrap gap-2">{[...(manifest.permissions?.required ?? []), ...(manifest.permissions?.optional ?? [])].map((p) => <Badge key={p} variant="secondary">{t(`platform.permission.${p}`, { defaultValue: p })}</Badge>)}</div>
                <FieldDescription>{t('platform.capabilitiesHelp')}</FieldDescription>
              </Field>
            </FieldGroup>
          )}
          <Button variant="outline" className="self-start" onClick={() => onOpenFile(path)}>{t('platform.openManifest')}</Button>
        </div>
      </details>
    </div>
  )
}

export function BuildTerminal({ projectId, directory, command, onClose, onOutput }: {
  projectId: string; directory: string; command: { command: string; args: string[] }; onClose: () => void; onOutput?: (output: string) => void
}) {
  const { t } = useTranslation()
  const [tab] = useState<AgentChatTerminalTab>({ kind: 'terminal', id: randomUUID(), projectId, workspace: '', group: 'primary', profileId: 'shell', title: t('platform.build') })
  const session = useRef<TerminalSessionInfo | null>(null)
  const input = useRef<TerminalConnection | null>(null)
  const decoder = useRef(new TextDecoder())
  const [ready, setReady] = useState(false)
  const [recipe, setRecipe] = useState<{ display: string; input: string } | null>(null)

  const establish = useCallback((_id: string, next: TerminalSessionInfo) => {
    session.current = next
    const cmd = /(?:^|[\\/])cmd(?:\.exe)?$/i.test(next.command)
    const powershell = cmd || /(?:pwsh|powershell)(?:\.exe)?$/i.test(next.command)
    const legacyArgs = cmd || /powershell(?:\.exe)?$/i.test(next.command)
    const posix = /(?:bash|zsh|fish|sh)(?:\.exe)?$/i.test(next.command)
    if (!powershell && !posix) return true
    const quote = (text: string) => (powershell ? `'${text.replaceAll("'", "''")}'` : `'${text.replaceAll("'", "'\\''")}'`)
    const args = (command.args ?? []).map((text) => quote(legacyArgs ? `"${text.replace(/(\\*)"/g, '$1$1\\"').replace(/(\\+)$/, '$1$1')}"` : text))
    const display = powershell ? `Set-Location -LiteralPath ${quote(directory)}\n& ${quote(command.command)} ${args.join(' ')}\n` : `cd -- ${quote(directory)} && ${quote(command.command)} ${args.join(' ')}\n`
    let payload = display.replaceAll('\n', '\r')
    if (cmd) {
      let bytes = ''
      for (let i = 0; i < display.length; i++) { const u = display.charCodeAt(i); bytes += String.fromCharCode(u & 255, u >> 8) }
      payload = `powershell.exe -NoLogo -NoProfile -EncodedCommand ${btoa(bytes)}\r`
    }
    setRecipe({ display, input: payload })
    input.current?.close()
    input.current = new TerminalConnection(terminalAttachURL(next.id, next.token), {
      onOutput: (out) => onOutput?.(decoder.current.decode(out, { stream: true })),
      onControl: (frame) => { if (frame.type === 'ready') setReady(true) },
      onClosed: () => setReady(false),
    })
    return true
  }, [command, directory, onOutput])

  useEffect(() => () => {
    input.current?.close()
    if (session.current) void closeTerminalSession(session.current.id).catch((e) => console.warn('[platform] close build terminal failed', e))
  }, [])

  return (
    <Dialog open onOpenChange={(open) => { if (!open) onClose() }}>
      <DialogContent className="flex h-[85dvh] max-w-[95vw] flex-col sm:max-w-5xl">
        <DialogHeader><DialogTitle>{t('platform.build')}</DialogTitle><DialogDescription>{t('platform.buildDescription')}</DialogDescription></DialogHeader>
        <pre className="overflow-auto whitespace-pre-wrap break-words text-xs">{recipe?.display || `${directory}\n${command.command} ${(command.args ?? []).join(' ')}`}</pre>
        <Button disabled={!ready || !recipe} onClick={() => { if (recipe) input.current?.send(recipe.input) }}>{t('platform.runBuild')}</Button>
        <div className="min-h-0 flex-1"><TerminalTabView tab={tab} active onSessionEstablished={establish} onTitleChange={() => {}} onStatusChange={() => {}} /></div>
      </DialogContent>
    </Dialog>
  )
}

export function DevelopmentPreviewDialog({ candidate, projectId, open, onClose, onPlay, onFeedback }: {
  candidate: Candidate; projectId: string; open: boolean; onClose: () => void; onPlay: (runtime: RuntimeSnapshot) => void; onFeedback: (feedback: string) => void
}) {
  const { t, i18n } = useTranslation()
  const { resolvedTheme } = useTheme()
  const [setup, setSetup] = useState({ ...emptySetup, projectId })
  const [runtime, setRuntime] = useState<RuntimeSnapshot | null>(null)
  const [panelId, setPanelId] = useState(candidate.manifest.contributes?.panels?.[0]?.viewId ?? '')
  const [busy, setBusy] = useState(false)
  const [optionalGrants, setOptionalGrants] = useState<string[]>([])
  const storyPreview = candidate.manifest.game?.storage.kind === 'story'
  const workspace = useQuery({ queryKey: ['platform', 'preview-workspace'], queryFn: getCurrentWorkspace, enabled: open && storyPreview, staleTime: 0 })
  const previewProjectId = storyPreview ? workspace.data?.project_id ?? '' : projectId
  const permissions = [...(candidate.manifest.permissions.required ?? []), ...optionalGrants]

  useEffect(() => () => {
    if (runtime) void management(`/runtimes/${runtime.id}/stop`, 'POST', {}).catch((e) => console.error('[development] stop tool preview failed', e))
  }, [runtime?.id])

  const start = async () => {
    setBusy(true)
    try {
      const release = await management<Release>(`/candidates/${candidate.candidateId}/prepare-preview`, 'POST', { grants: permissions })
      const opts = { locale: i18n.language, theme: resolvedTheme }
      if (candidate.kind === 'game') {
        const instance = await management<Instance>('/instances', 'POST', { gameId: release.manifest.id, releaseId: release.ref.releaseId, title: localized(release.manifest.name, i18n.language), projectId: previewProjectId, setup: setup.configuration, models: setup.models })
        onPlay(await management(`/instances/${instance.instanceId}/open`, 'POST', opts))
        onClose()
      } else {
        const opened = await management<RuntimeSnapshot>('/runtimes/plugin', 'POST', { pluginId: release.manifest.id, releaseId: release.ref.releaseId, scope: { kind: 'project', projectId }, settings: setup.configuration, models: setup.models, viewId: panelId, ...opts })
        if (panelId) { onPlay(opened); onClose() } else setRuntime(opened)
      }
    } catch (error) {
      console.error('[development] start preview failed', { projectId, packageId: candidate.manifest.id, error })
      onFeedback(`Preview failed: ${error instanceof Error ? error.message : String(error)}`)
      toast.error(platformError(error))
    } finally { setBusy(false) }
  }

  return (
    <Dialog open={open} onOpenChange={(next) => { if (!next && !busy) onClose() }}>
      <DialogContent className="max-h-[85dvh] overflow-y-auto sm:max-w-xl">
        <DialogHeader><DialogTitle>{t('platform.preview')}</DialogTitle><DialogDescription>{t('platform.previewDescription')}</DialogDescription></DialogHeader>
        {runtime ? <ToolConsole runtime={runtime} manifest={candidate.manifest} onStop={() => setRuntime(null)} onFeedback={onFeedback} /> : (
          <fieldset disabled={busy} className="flex min-w-0 flex-col gap-3">
            {storyPreview && <p className="text-sm text-muted-foreground">{t(previewProjectId ? 'platform.storyPreviewProject' : 'platform.storyPreviewProjectRequired')}</p>}
            {candidate.kind === 'plugin' && Boolean(candidate.manifest.contributes?.panels?.length) && (
              <label className="flex flex-col gap-2 text-sm">{t('platform.plugins.previewView')}
                <select className="rounded-md border bg-background p-2" value={panelId} onChange={(e) => setPanelId(e.target.value)}>
                  <option value="">{t('platform.plugins.toolConsole')}</option>
                  {candidate.manifest.contributes!.panels!.map((p) => <option key={p.id} value={p.viewId}>{p.id}</option>)}
                </select>
              </label>
            )}
            <RuntimeSetup projectLocked manifest={candidate.manifest} configurationEndpoint={`/candidates/${candidate.candidateId}/setup`} value={{ ...setup, projectId: previewProjectId }} onChange={setSetup} />
            {Boolean(candidate.manifest.permissions.optional?.length) && (
              <details>
                <summary className="cursor-pointer text-sm">{t('platform.optionalCapabilities')}</summary>
                <FieldGroup className="mt-3">{candidate.manifest.permissions.optional.map((p) => (
                  <Field key={p} orientation="horizontal">
                    <Switch id={`preview-${p}`} checked={optionalGrants.includes(p)} onCheckedChange={(checked) => setOptionalGrants((cur) => (checked ? [...cur, p] : cur.filter((v) => v !== p)))} />
                    <FieldLabel htmlFor={`preview-${p}`}>{t(`platform.permission.${p}`)}</FieldLabel>
                  </Field>
                ))}</FieldGroup>
              </details>
            )}
            {permissions.length > 0 && <p className="text-sm text-muted-foreground">{t('platform.previewPermissions', { permissions: permissions.map((p) => t(`platform.permission.${p}`)).join(i18n.language.startsWith('zh') ? '、' : ', ') })}</p>}
          </fieldset>
        )}
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={onClose}>{t('common.close')}</Button>
          {!runtime && <Button disabled={busy || ((candidate.kind === 'plugin' || permissions.includes('agents.run') || storyPreview) && !previewProjectId)} onClick={() => void start()}>{t('platform.startPreview')}</Button>}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function ToolConsole({ runtime, manifest, onStop, onFeedback }: { runtime: RuntimeSnapshot; manifest: Manifest; onStop: () => void; onFeedback?: (feedback: string) => void }) {
  const { t } = useTranslation()
  const id = useId()
  const tools = manifest.contributes?.tools ?? []
  const [selection, setSelection] = useState(tools[0]?.id ?? '')
  const [input, setInput] = useState('{}')
  const [output, setOutput] = useState('')
  const [busy, setBusy] = useState(false)
  const run = async (action: () => Promise<void>) => {
    setBusy(true)
    try { await action() } catch (error) {
      console.error('[extensions] tool test failed', error)
      const msg = `Tool test failed: ${error instanceof Error ? error.message : String(error)}`
      setOutput(msg); onFeedback?.(msg); toast.error(platformError(error))
    } finally { setBusy(false) }
  }
  return (
    <div className="flex flex-col gap-3 rounded-lg border p-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-sm font-medium">{t('platform.toolConsole')}</h3>
        <Button variant="outline" disabled={busy} onClick={() => void run(async () => { await management(`/runtimes/${runtime.id}/stop`, 'POST', {}); onStop() })}>{t('platform.stop')}</Button>
      </div>
      {selection && (
        <>
          <Field><FieldLabel htmlFor={`${id}-tool`}>{t('platform.tool')}</FieldLabel>
            <Select value={selection} onValueChange={setSelection} disabled={busy}><SelectTrigger id={`${id}-tool`} className="w-full"><SelectValue /></SelectTrigger><SelectContent>{tools.map((tool) => <SelectItem key={tool.id} value={tool.id}>{tool.id}</SelectItem>)}</SelectContent></Select>
          </Field>
          <Field><FieldLabel htmlFor={`${id}-input`}>{t('platform.toolInput')}</FieldLabel><Textarea id={`${id}-input`} value={input} onChange={(e) => setInput(e.target.value)} disabled={busy} /></Field>
          <Button disabled={busy} onClick={() => void run(async () => {
            const result = await consumer(runtime, `/tools/${manifest.id}/${selection}/invoke`, 'POST', { input: JSON.parse(input) })
            setOutput(JSON.stringify(result, null, 2))
            onFeedback?.(`Tool ${manifest.id}/${selection}\nInput: ${input}\nResult: ${JSON.stringify(result)}`)
          })}>{t('platform.send')}</Button>
          <pre className="max-h-80 overflow-auto whitespace-pre-wrap break-words text-sm" aria-live="polite">{output}</pre>
        </>
      )}
    </div>
  )
}
