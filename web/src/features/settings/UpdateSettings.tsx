import { useCallback, useContext, useEffect, useRef, useState, type ComponentType } from 'react'
import { ChevronDown, Download, ExternalLink, Loader2, RefreshCw, Upload } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { APP_VERSION } from '@/app-version'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Switch } from '@/components/ui/switch'
import { UpdateNotesDialog, UpdateNotesView } from '@/features/updates/UpdateNotes'
import { desktopBridge } from '@/lib/desktop'
import { errorMessage } from '@/lib/error-diagnostics'
import { applyUpdate, checkForUpdate, getUpdateStatus, installUpdateStream, uploadUpdate } from './api'
import { FieldRow, SettingsPageVisibility } from './settings-primitives'
import type { CompletedUpdate, UpdateCheckResult, UpdateInstallProgress, UpdateInstallResult } from './types'
import { notifyUpdateCheckResult } from './update-events'
import { scheduleFrontendReloadAfterUpdate } from './update-reload'

type UpdateOperation = 'idle' | 'checking' | 'installing' | 'uploading' | 'applying' | 'restarting' | 'waiting'
interface UpdateState {
  status: UpdateCheckResult | null; completedUpdate: CompletedUpdate | null; installResult: UpdateInstallResult | null; installProgress: UpdateInstallProgress | null
  operation: UpdateOperation; updateError: string | null; backgroundError: string | null; activeWork: boolean; distribution: 'web' | 'desktop'
}
const KNOWN_PHASES = new Set(['checking', 'downloading', 'verifying', 'extracting', 'replacing', 'staging', 'staged', 'installed'])
const RESTARTING_PHASES = new Set(['waiting', 'backing_up', 'applying', 'starting', 'rolling_back'])
const STATUS_BOX = 'rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2.5 py-1.5 text-[var(--nova-text-muted)]'
const ActionIcon = ({ busy, Icon }: { busy: boolean; Icon: ComponentType<{ className?: string }> }) => busy ? <Loader2 data-icon="inline-start" className="animate-spin" /> : <Icon data-icon="inline-start" />

/** Isolates status polling from the rest of the settings form so staged uploads stay intact. */
export function UpdateSettings() { return desktopBridge() ? <DesktopUpdates /> : <WebUpdates /> }
function WebUpdates() { return <UpdatePanel {...useUpdateSettings()} /> }

function DesktopUpdates() {
  const { t } = useTranslation(), updates = desktopBridge()!.updates
  const [prefs, setPrefs] = useState<{ automaticChecks: boolean; automaticDownloads: boolean }>(), [error, setError] = useState(''), [saving, setSaving] = useState(false)
  const fail = useCallback((e: unknown) => setError(errorMessage(e, t('settings.updates.error'))), [t])
  useEffect(() => {
    let active = true
    const refresh = () => { void updates.preferences().then(v => { if (active) setPrefs(v) }, e => { if (active) fail(e) }) }
    refresh(); window.addEventListener('focus', refresh)
    return () => { active = false; window.removeEventListener('focus', refresh) }
  }, [updates, fail])
  const change = async (key: 'automaticChecks' | 'automaticDownloads', value: boolean) => {
    if (!prefs) return; setSaving(true)
    try { await updates.setPreferences({ ...prefs, [key]: value }); setPrefs(await updates.preferences()); setError('') }
    catch (e) { fail(e) } finally { setSaving(false) }
  }
  return (
    <>
      {prefs && <div inert={saving}>{([['automaticChecks', 'settings.updates.autoCheck'], ['automaticDownloads', 'settings.updates.autoDownload']] as const).map(([k, lk]) => <FieldRow key={k} label={t(lk)}><Switch aria-label={t(lk)} checked={prefs[k]} onCheckedChange={v => void change(k, v)} /></FieldRow>)}</div>}
      <p className="text-xs text-[var(--nova-text-muted)]">{t('settings.updates.desktopHint')}</p>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <span className="text-sm text-[var(--nova-text-muted)]">{t('settings.updates.currentVersion', { version: APP_VERSION })}</span>
        <Button variant="outline" onClick={() => void updates.open().catch(fail)}><RefreshCw className="mr-2 size-4" />{t('settings.updates.check')}</Button>
      </div>
      {error && <InlineErrorNotice message={error} title={t('settings.updates.error')} />}
    </>
  )
}

export function useUpdateSettings() {
  const { t } = useTranslation()
  const pageVisible = useContext(SettingsPageVisibility)
  const [state, setState] = useState<UpdateState>(() => ({ status: null, completedUpdate: null, installResult: null, installProgress: null, operation: 'checking', updateError: null, backgroundError: null, activeWork: false, distribution: desktopBridge() ? 'desktop' : 'web' }))
  const patch = useCallback((p: Partial<UpdateState> | ((s: UpdateState) => Partial<UpdateState>)) => setState(cur => ({ ...cur, ...(typeof p === 'function' ? p(cur) : p) })), [])
  const reqActive = useRef(false), restartTarget = useRef<{ id: string; monitoring: boolean } | null>(null), cancelReload = useRef<(() => void) | undefined>(undefined)
  const wakePollRef = useRef<(() => void) | null>(null)

  const monitorRestart = useCallback((target: { id: string; version: string }) => {
    if (restartTarget.current?.id === target.id) return
    restartTarget.current = { id: target.id, monitoring: true }; cancelReload.current?.(); patch({ updateError: null, operation: 'restarting' })
    if (desktopBridge()) return
    cancelReload.current = scheduleFrontendReloadAfterUpdate(target, {
      onError: (reason, s) => {
        restartTarget.current = { id: target.id, monitoring: false }
        patch({ operation: 'idle', installResult: null, ...(reason === 'timeout' ? { updateError: t('settings.updates.restartTimeout') } : { backgroundError: t('settings.updates.failed', { path: s?.log_path || '' }) }) })
      },
    })
  }, [patch, t])

  const syncStatus = useCallback(async (signal?: AbortSignal): Promise<boolean> => {
    const s = await getUpdateStatus(AbortSignal.any([AbortSignal.timeout(5000), ...(signal ? [signal] : [])]))
    if (signal?.aborted || (signal && (reqActive.current || restartTarget.current?.monitoring))) return false
    const nextOp: UpdateOperation = s.restart_waiting ? 'waiting' : s.operation === 'downloading' ? 'installing' : s.operation || 'idle'
    patch({
      activeWork: Boolean(s.busy), distribution: s.distribution || 'web', completedUpdate: s.completed_update ?? null,
      operation: nextOp,
      backgroundError: s.phase === 'failed' ? t('settings.updates.failed', { path: s.log_path || '' }) : s.operation_error ? t('settings.updates.backgroundFailed', { detail: s.operation_error }) : null,
      installResult: s.phase === 'staged' ? { previous_version: s.current_version, installed_version: s.version!, installed: false, staged: true, apply_ready: true, restart_required: true, apply_log_path: s.log_path } : null,
      ...(s.check ? { status: s.check } : {}), ...(s.progress ? { installProgress: s.progress } : {}),
    })
    if (RESTARTING_PHASES.has(s.phase) && s.id && s.version) monitorRestart({ id: s.id, version: s.version })
    return Boolean(s.busy || s.restart_waiting || nextOp !== 'idle')
  }, [monitorRestart, patch, t])

  // Only poll /api/update/status while the Settings view is visible; stop once settled and idle.
  useEffect(() => {
    if (!pageVisible) return
    const c = new AbortController()
    let timer: ReturnType<typeof setTimeout> | undefined
    const schedule = (delayMs: number) => {
      clearTimeout(timer)
      if (!c.signal.aborted && document.visibilityState === 'visible') {
        timer = setTimeout(() => void poll(), delayMs)
      }
    }
    const poll = async () => {
      let keepPolling = false
      if (!reqActive.current && !restartTarget.current?.monitoring) {
        try {
          const busy = await syncStatus(c.signal)
          keepPolling = busy || restartTarget.current !== null
        } catch (e) {
          if (!c.signal.aborted) {
            patch({ operation: 'idle', backgroundError: (e as Error).message })
            keepPolling = true
          }
        }
      } else if (restartTarget.current !== null) {
        keepPolling = true
      }
      if (!c.signal.aborted && keepPolling) schedule(2000)
    }
    const onVisibility = () => {
      if (document.visibilityState === 'visible') void poll()
      else clearTimeout(timer)
    }
    wakePollRef.current = () => { schedule(2000) }
    void poll()
    document.addEventListener('visibilitychange', onVisibility)
    return () => {
      wakePollRef.current = null
      c.abort()
      clearTimeout(timer)
      document.removeEventListener('visibilitychange', onVisibility)
      cancelReload.current?.()
      restartTarget.current = null
    }
  }, [pageVisible, patch, syncStatus])

  const runAction = useCallback(async (op: UpdateOperation, reset: Partial<UpdateState>, fn: () => Promise<void>, recover = true) => {
    reqActive.current = true; patch({ operation: op, updateError: null, ...reset })
    try { await fn() } catch (e) {
      if (!recover) patch({ updateError: (e as Error).message, operation: 'idle' })
      else { patch({ updateError: (e as Error).message, installResult: null }); try { await syncStatus() } catch { patch({ operation: 'idle' }) } }
    } finally {
      reqActive.current = false
      // Restart status polling if an action moved the server into waiting/staged/active work after an idle stop.
      wakePollRef.current?.()
    }
  }, [patch, syncStatus])

  const runApply = (when: 'now' | 'when_idle' | 'cancel' = 'now') => {
    cancelReload.current?.(); restartTarget.current = null
    void runAction('applying', { backgroundError: null }, async () => { const res = await applyUpdate(when); if (res.status === 'restarting') monitorRestart(res); else await syncStatus() })
  }
  const { updateError, backgroundError, ...rest } = state
  return {
    ...rest, error: updateError || backgroundError,
    onCheck: () => void runAction('checking', { backgroundError: null }, async () => { const res = await checkForUpdate(); patch({ status: res, operation: 'idle' }); notifyUpdateCheckResult(res) }, false),
    onInstall: () => void runAction('installing', { installProgress: null }, async () => {
      const reader = (await installUpdateStream()).getReader(); let received = false
      try {
        for (;;) {
          const { done, value } = await reader.read(); if (done) break
          const data = JSON.parse(value.data) as Record<string, unknown>
          if (value.event === 'update_progress') patch({ installProgress: data as unknown as UpdateInstallProgress })
          else if (value.event === 'update_result') { received = true; patch(cur => ({ installResult: data as unknown as UpdateInstallResult, installProgress: { ...cur.installProgress, phase: 'staged', percent: 100 } })) }
          else if (value.event === 'error') throw new Error(errorMessage(data, t('settings.updates.error')))
        }
      } finally { reader.releaseLock() }
      if (!received) throw new Error(t('settings.updates.streamInterrupted'))
      patch({ operation: 'idle' })
    }),
    onApply: () => runApply(), onWait: () => runApply('when_idle'), onCancelWait: () => runApply('cancel'),
    onUpload: (file: File) => {
      patch({ updateError: null }); if (file.size > 512 * 1024 * 1024) { patch({ updateError: t('settings.updates.tooLarge') }); return }
      void runAction('uploading', { installProgress: null }, async () => patch({ installResult: await uploadUpdate(file), operation: 'idle' }))
    },
  }
}

export function UpdatePanel({ distribution, activeWork, completedUpdate, onWait, onCancelWait, status, installResult, installProgress, operation, error, onCheck, onInstall, onApply, onUpload }: ReturnType<typeof useUpdateSettings>) {
  const { t } = useTranslation(), fileInput = useRef<HTMLInputElement>(null), [notesOpen, setNotesOpen] = useState(false)
  const applyReady = Boolean(installResult?.apply_ready), waiting = operation === 'waiting', busy = operation !== 'idle', applying = operation === 'applying' || operation === 'restarting'
  const pct = Number.isFinite(installProgress?.percent) ? Math.min(100, Math.max(0, installProgress?.percent ?? 0)) : 0
  const notesTarget = applyReady && installResult ? { fromVersion: installResult.previous_version || status?.current_version || APP_VERSION, toVersion: installResult.installed_version, kind: 'available' as const }
    : status?.update_available ? { fromVersion: status.current_version, toVersion: status.latest_version, kind: 'available' as const }
      : completedUpdate ? { fromVersion: completedUpdate.previous_version, toVersion: completedUpdate.version, kind: 'completed' as const } : null

  if (distribution === 'desktop' && !desktopBridge()) return <p className="text-[var(--nova-text-muted)]">{t('settings.updates.desktopManaged')}</p>

  const installActions = !applyReady
    ? <Button size="sm" onClick={onInstall} disabled={busy || !status?.can_install}><ActionIcon busy={operation === 'installing'} Icon={Download} />{t(operation === 'installing' ? 'settings.updates.installing' : 'settings.updates.install')}</Button>
    : <><Button variant="outline" size="sm" disabled={busy && !waiting} onClick={waiting ? onCancelWait : onWait}>{t(waiting ? 'settings.updates.cancelWait' : 'settings.updates.whenIdle')}</Button><Button size="sm" disabled={busy && !waiting} onClick={() => { setNotesOpen(false); onApply() }}><ActionIcon busy={applying} Icon={RefreshCw} />{t(applying ? 'settings.updates.applying' : 'settings.updates.apply')}</Button></>
  const metaRows = [
    t('settings.updates.currentVersion', { version: status?.current_version || APP_VERSION }), t('settings.updates.latestVersion', { version: status?.latest_version || t('common.notSet') }),
    t('settings.updates.platform', { platform: status?.platform || t('common.notSet') }), t('settings.updates.publishedAt', { time: status?.published_at ? new Date(status.published_at).toLocaleString() : t('common.notSet') }),
  ]

  return (
    <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-3">
      <div className="flex flex-col gap-3">
        <div className="min-w-0 flex flex-col gap-1">
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-medium text-[var(--nova-text)]">{status ? t(status.update_available ? 'settings.updates.updateAvailableTitle' : 'settings.updates.upToDateTitle') : t('settings.updates.notChecked')}</span>
            {status?.update_available && <span className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-active)] px-1.5 py-0.5 text-[11px] text-[var(--nova-text)]">{t('settings.updates.available')}</span>}
          </div>
          <div className="grid gap-1 text-[var(--nova-text-faint)] sm:grid-cols-2">{metaRows.map((text, i) => <span key={i}>{text}</span>)}</div>
          {status?.asset && <div className="truncate text-[var(--nova-text-faint)]">{t('settings.updates.asset', { name: status.asset.name, size: formatBytes(status.asset.size) })}</div>}
          {installProgress && (
            <div className="mt-2 flex flex-col gap-1.5 rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2.5 py-2">
              <div className="flex items-center justify-between gap-3 text-[var(--nova-text-muted)]"><span>{t(KNOWN_PHASES.has(installProgress.phase) ? `settings.updates.phase.${installProgress.phase}` : 'settings.updates.phase.running')}</span><span>{t('settings.updates.progressPercent', { percent: Math.round(pct) })}</span></div>
              <div className="h-1.5 overflow-hidden rounded-full bg-[var(--nova-surface-3)]" aria-label={t('settings.updates.progressAria')}><div className="h-full rounded-full bg-[var(--nova-text)] transition-[width] duration-200" style={{ width: `${pct}%` }} /></div>
              <div className="flex flex-col gap-1 text-[11px] text-[var(--nova-text-faint)] sm:flex-row sm:items-center sm:justify-between">
                <span>{t('settings.updates.downloaded', { downloaded: formatBytes(installProgress.downloaded_bytes ?? 0), total: installProgress.total_bytes ? formatBytes(installProgress.total_bytes) : t('common.notSet') })}</span>
                {installProgress.archive_path && <span className="max-w-full truncate">{t('settings.updates.localPackage', { path: installProgress.archive_path })}</span>}
              </div>
            </div>
          )}
          {installResult?.apply_ready && <div className={STATUS_BOX}>{t('settings.updates.stagedVersion', { version: installResult.installed_version })} {t('settings.updates.stagedRestart')}</div>}
          {applyReady && activeWork && !waiting && <p className="text-[var(--nova-text-muted)]">{t('settings.updates.activeWork')}</p>}
          {waiting && <p role="status" className="text-[var(--nova-text-muted)]">{t('settings.updates.waitingIdle')}</p>}
          {operation === 'restarting' && <div className={STATUS_BOX}>{t('settings.updates.applyingRestart')}</div>}
          {error && <InlineErrorNotice className="mt-2" message={error} title={t('settings.updates.error')} />}
        </div>
        {notesTarget && <UpdateNotesView range={notesTarget} variant="preview" onOpen={() => setNotesOpen(true)} />}
        <div className="flex shrink-0 flex-wrap gap-2">
          {status?.release_url && <a href={status.release_url} target="_blank" rel="noreferrer" className="nova-nav-item inline-flex items-center gap-1.5 rounded-[var(--nova-radius)] border border-[var(--nova-border)] px-2.5 py-1 text-[var(--nova-text)]"><ExternalLink className="h-3.5 w-3.5" />{t('settings.updates.openRelease')}</a>}
          <button type="button" onClick={onCheck} disabled={busy || applyReady} className="nova-nav-item inline-flex items-center gap-1.5 rounded-[var(--nova-radius)] border border-[var(--nova-border)] px-2.5 py-1 text-[var(--nova-text)] disabled:opacity-50"><RefreshCw className={`h-3.5 w-3.5 ${operation === 'checking' ? 'animate-spin' : ''}`} />{t(operation === 'checking' ? 'settings.updates.checking' : 'settings.updates.check')}</button>
          {installActions}
        </div>
      </div>
      {distribution !== 'desktop' && (
        <Collapsible className="mt-3">
          <CollapsibleTrigger asChild><Button variant="ghost" size="sm" className="group w-full justify-start"><ChevronDown data-icon="inline-start" className="transition-transform group-data-[state=open]:rotate-180" />{t('settings.updates.manual')}</Button></CollapsibleTrigger>
          <CollapsibleContent><div className="flex min-w-0 flex-col gap-2 px-2 pt-2">
            <p className="text-xs text-[var(--nova-text-faint)]">{t('settings.updates.manualHint')}</p>
            <div className="flex flex-wrap items-center gap-2">
              <Button variant="link" size="sm" asChild><a href="https://github.com/alfredxw/denova/releases/latest" target="_blank" rel="noreferrer"><ExternalLink data-icon="inline-start" />{t('settings.updates.openRelease')}</a></Button>
              <input ref={fileInput} type="file" accept=".zip,.tar.gz" className="hidden" aria-label={t('settings.updates.selectPackage')} disabled={busy || applyReady} onChange={e => { const f = e.target.files?.[0]; e.target.value = ''; if (f) onUpload(f) }} />
              <Button variant="outline" size="sm" onClick={() => fileInput.current?.click()} disabled={busy || applyReady}><ActionIcon busy={operation === 'uploading'} Icon={Upload} />{t(operation === 'uploading' ? 'settings.updates.uploading' : 'settings.updates.selectPackage')}</Button>
            </div>
          </div></CollapsibleContent>
        </Collapsible>
      )}
      {notesTarget && <UpdateNotesDialog range={notesTarget} kind={notesTarget.kind} open={notesOpen} onOpenChange={setNotesOpen} error={error} actions={notesTarget.kind === 'available' && installActions} />}
    </div>
  )
}

function formatBytes(value: number) {
  if (!Number.isFinite(value) || value <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB']; let size = value, i = 0
  while (size >= 1024 && i < units.length - 1) { size /= 1024; i += 1 }
  return `${size.toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}
