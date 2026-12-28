import { useCallback, useEffect, useImperativeHandle, useRef, useState, type ReactNode, type Ref } from 'react'
import { flushSync } from 'react-dom'
import { useTheme } from 'next-themes'
import { useTranslation } from 'react-i18next'
import { ArrowLeft, Ellipsis, Maximize } from 'lucide-react'
import { toast } from 'sonner'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { randomUUID } from '@/lib/uuid'
import { management, platformError, type Instance, type RuntimeSnapshot } from './api'

export interface PagePresentation {
  title?: string
  contextLabel?: string
  referenceCount?: number
  suggestions?: { label: string; prompt: string }[]
  actions?: { id: string; label: string }[]
}

export interface GamePlayerHandle {
  requestExit: () => Promise<void>
  refresh: () => void
  isBusy: () => boolean
  pageAction: (id: string) => void
}

function parsePagePresentation(value: unknown): PagePresentation | undefined {
  if (!value || typeof value !== 'object' || new TextEncoder().encode(JSON.stringify(value)).byteLength > 8192) return
  const data = value as PagePresentation
  const short = (v: unknown) => typeof v === 'string' && v.length <= 200
  if ((data.title !== undefined && !short(data.title)) || (data.contextLabel !== undefined && !short(data.contextLabel))) return
  if (data.referenceCount !== undefined && (!Number.isInteger(data.referenceCount) || data.referenceCount < 0 || data.referenceCount > 100)) return
  if (data.actions !== undefined && (!Array.isArray(data.actions) || data.actions.length > 4 || data.actions.some((a) => !a || !short(a.id) || !short(a.label)))) return
  if (data.suggestions !== undefined && (!Array.isArray(data.suggestions) || data.suggestions.length > 4 || data.suggestions.some((s) => !s || !short(s.label) || typeof s.prompt !== 'string' || s.prompt.length > 2000))) return
  return data
}

/** Only the selected cross-origin frame receives this instance's credential. */
export function GamePlayer({
  ref, runtime, title, visible, onExit, onOpenInstance, menuContent, variant = 'game',
  onStop, onContext, onPresentation, onOpenLore, showMenu = true, externalBusy = false,
}: {
  ref?: Ref<GamePlayerHandle>; runtime: RuntimeSnapshot; title?: string; visible: boolean
  onExit: () => void; onOpenInstance?: (instance: Instance) => void | Promise<void>; menuContent?: ReactNode
  variant?: 'game' | 'plugin'; onStop?: () => Promise<void>; onContext?: (context: unknown) => void
  onPresentation?: (presentation: PagePresentation) => void; onOpenLore?: () => void; showMenu?: boolean; externalBusy?: boolean
}) {
  const { t, i18n } = useTranslation()
  const { resolvedTheme } = useTheme()
  const frame = useRef<HTMLIFrameElement>(null)
  const [menuOpen, setMenuOpen] = useState(false)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [frameMounted, setFrameMounted] = useState(true)
  const [confirmClose, setConfirmClose] = useState(false)
  const viewState = useRef({ busy: false, dirty: false })
  const exitGuard = useRef(false)
  const exiting = useRef(false)
  const exitReply = useRef<{ id: string; finish: (ok: boolean) => void } | null>(null)
  const postToFrame = useCallback((payload: unknown) => {
    if (runtime.viewUrl) frame.current?.contentWindow?.postMessage(payload, new URL(runtime.viewUrl).origin)
  }, [runtime.viewUrl])

  const exit = useCallback(async (force = false) => {
    if (exiting.current) return
    if (variant === 'plugin' && !force && (externalBusy || viewState.current.busy || viewState.current.dirty)) { setMenuOpen(false); setConfirmClose(true); return }
    exiting.current = true; setBusy(true); setMenuOpen(false); setError('')
    try {
      if (!force && exitGuard.current && frame.current?.contentWindow) {
        const ready = await new Promise<boolean>((resolve) => {
          const id = randomUUID()
          const timer = window.setTimeout(() => { exitReply.current = null; resolve(false) }, 45000)
          exitReply.current = { id, finish: (ok) => { clearTimeout(timer); exitReply.current = null; resolve(ok) } }
          postToFrame({ type: 'denova:prepare-exit', requestId: id })
        })
        if (!ready) { setError(t(variant === 'plugin' ? 'platform.plugins.exitNotReady' : 'platform.exitNotReady')); return }
      }
      // Dispose the frame before revoking its runtime so pending requests cancel cleanly.
      flushSync(() => setFrameMounted(false))
      await (onStop ? onStop() : management(`/runtimes/${runtime.id}/stop`, 'POST', {}))
      onExit()
    } catch (cause) { setFrameMounted(true); setError(platformError(cause)) }
    finally { exiting.current = false; setBusy(false) }
  }, [externalBusy, onExit, onStop, postToFrame, runtime.id, t, variant])

  useImperativeHandle(ref, () => ({
    requestExit: () => exit(),
    isBusy: () => externalBusy || viewState.current.busy || viewState.current.dirty,
    refresh: () => postToFrame({ type: 'denova:refresh' }),
    pageAction: (id) => postToFrame({ type: 'denova:page-action', id }),
  }), [exit, externalBusy, postToFrame])

  useEffect(() => {
    if (!runtime.viewUrl) return
    const origin = new URL(runtime.viewUrl).origin
    const receive = (event: MessageEvent) => {
      if (event.source !== frame.current?.contentWindow || event.origin !== origin) return
      const data = event.data
      if (data?.type === 'denova:open-tab' && data.tab === 'lore' && variant === 'plugin' && visible && onOpenLore) { onOpenLore(); return }
      if (data?.type === 'denova:page-presentation' && onPresentation) { const v = parsePagePresentation(data.presentation); if (v) onPresentation(v); return }
      if (data?.type === 'denova:page-context' && onContext) {
        try {
          if (new TextEncoder().encode(JSON.stringify(data.context)).byteLength > 32768) setError(t('platform.errors.LIMIT_EXCEEDED'))
          else onContext(data.context)
        } catch { setError(t('platform.errors.LIMIT_EXCEEDED')) }
        return
      }
      if (data?.type === 'denova:state' && variant === 'plugin') { viewState.current = { busy: data.busy === true, dirty: data.dirty === true }; return }
      if (data?.type === 'denova:exit-ready') { if (data.requestId === exitReply.current?.id) exitReply.current?.finish(data.ok === true); return }
      if (data?.type === 'denova:exit') { void exit(); return }
      if (data?.type === 'denova:open-instance' && onOpenInstance && typeof data.instanceId === 'string' && /^[a-f\d-]{36}$/i.test(data.instanceId)) {
        void management<Instance>(`/instances/${data.instanceId}`).then(async (instance) => {
          if (instance.projectId !== runtime.context.scope.projectId || instance.gameId !== runtime.context.source.package.id || instance.preview !== (runtime.context.environment === 'preview')) {
            setError(t('platform.errors.PERMISSION_DENIED')); return
          }
          flushSync(() => setFrameMounted(false))
          await management(`/runtimes/${runtime.id}/stop`, 'POST', {})
          await onOpenInstance(instance)
        }).catch((cause) => { setFrameMounted(true); setError(platformError(cause)) })
        return
      }
      if (data?.type === 'denova:ready' && typeof data.nonce === 'string' && data.nonce.length <= 128) {
        exitGuard.current = data.exitGuard === true
        postToFrame({ type: 'denova:bootstrap', nonce: data.nonce, connection: runtime.connection, context: { ...runtime.context, locale: i18n.language, theme: resolvedTheme, visible } })
      }
    }
    window.addEventListener('message', receive)
    postToFrame({ type: 'denova:appearance', locale: i18n.language, theme: resolvedTheme })
    return () => window.removeEventListener('message', receive)
  }, [exit, i18n.language, onContext, onOpenInstance, onOpenLore, onPresentation, postToFrame, resolvedTheme, runtime, t, variant, visible])

  useEffect(() => () => { exitReply.current?.finish(false) }, [])
  useEffect(() => { postToFrame({ type: 'denova:visibility', visible }) }, [postToFrame, visible])
  useEffect(() => {
    if (!visible) return
    let cancelled = false
    let timer: number | null = null
    const stop = () => { if (timer !== null) { window.clearInterval(timer); timer = null } }
    const poll = () => {
      if (cancelled || document.visibilityState === 'hidden') return
      void management<RuntimeSnapshot[]>('/runtimes')
        .then((items) => { if (!cancelled && !items.some((i) => i.id === runtime.id && i.status === 'running')) setError(t(variant === 'plugin' ? 'platform.plugins.runtimeStopped' : 'platform.runtimeStopped')) })
        .catch((cause) => { if (!cancelled) setError(platformError(cause)) })
    }
    const sync = () => {
      stop()
      if (document.visibilityState === 'hidden') return
      timer = window.setInterval(poll, 15_000)
    }
    const onVisibility = () => {
      if (document.visibilityState === 'visible') { poll(); sync() }
      else stop()
    }
    sync()
    document.addEventListener('visibilitychange', onVisibility)
    return () => { cancelled = true; stop(); document.removeEventListener('visibilitychange', onVisibility) }
  }, [runtime.id, t, variant, visible])

  const isPlugin = variant === 'plugin'
  return (
    <div className="relative flex min-h-0 flex-1 flex-col overflow-hidden bg-background" data-game-surface>
      {showMenu && <Button data-slot="game-player-menu" className="absolute top-3 left-3 z-10 bg-background/85 shadow-sm backdrop-blur-sm" size="icon" variant="outline" aria-label={t(isPlugin ? 'platform.plugins.panelMenu' : 'platform.storyMenu')} disabled={busy} onClick={() => setMenuOpen(true)}><Ellipsis /></Button>}
      {error && <InlineErrorNotice className="absolute top-16 right-3 left-3 z-10" message={error} />}
      {frameMounted && <iframe ref={frame} title={t(isPlugin ? 'platform.plugins.frame' : 'platform.gameFrame')} src={runtime.viewUrl} sandbox="allow-scripts allow-same-origin allow-forms allow-downloads" allow="autoplay; fullscreen" referrerPolicy="origin" className="min-h-0 w-full flex-1 border-0" />}
      <Dialog open={menuOpen} onOpenChange={setMenuOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>{t(isPlugin ? 'platform.plugins.panelMenu' : 'platform.storyMenu')}</DialogTitle>
            <DialogDescription>{title ?? t('platform.gameFrame')}{runtime.context.environment === 'preview' ? ` · ${t('platform.preview')}` : ''}</DialogDescription>
          </DialogHeader>
          {menuContent}
          <Button variant="outline" onClick={() => { setMenuOpen(false); void frame.current?.requestFullscreen().catch((e) => toast.error(platformError(e))) }}><Maximize />{t('platform.fullscreen')}</Button>
          <Button variant="outline" disabled={busy} onClick={() => void exit()}><ArrowLeft />{t(isPlugin ? 'platform.plugins.closePanel' : 'platform.exitGame')}</Button>
          {isPlugin && error && <Button variant="destructive" disabled={busy} onClick={() => { setMenuOpen(false); setConfirmClose(true) }}>{t('platform.plugins.forceClose')}</Button>}
        </DialogContent>
      </Dialog>
      <Dialog open={confirmClose} onOpenChange={setConfirmClose}>
        <DialogContent>
          <DialogHeader><DialogTitle>{t('platform.plugins.closePanel')}</DialogTitle><DialogDescription>{t('platform.plugins.closeWarning')}</DialogDescription></DialogHeader>
          <Button variant="outline" onClick={() => setConfirmClose(false)}>{t('common.cancel')}</Button>
          <Button variant="destructive" onClick={() => { setConfirmClose(false); void exit(true) }}>{t('platform.plugins.forceClose')}</Button>
        </DialogContent>
      </Dialog>
    </div>
  )
}
