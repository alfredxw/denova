import { useCallback, useEffect, useRef, useState, useSyncExternalStore, type MutableRefObject } from 'react'
import { useTranslation } from 'react-i18next'
import { useTheme } from 'next-themes'
import { FitAddon } from '@xterm/addon-fit'
import { WebglAddon } from '@xterm/addon-webgl'
import { Terminal } from '@xterm/xterm'
import { RotateCcw, TerminalSquare } from 'lucide-react'
import '@xterm/xterm/css/xterm.css'
import { Button } from '@/components/ui/button'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { getContentFontScale, subscribeContentFontScale } from '@/features/settings/content-font-scale'
import type { AgentChatTerminalTab } from '../types'
import { closeTerminalSession, createTerminalSession, getTerminalRuntimeStatus, terminalAttachURL, type TerminalSessionInfo } from './api'
import { TerminalConnection } from './connection'
import { terminalTheme } from './theme'

export type AgentChatTerminalStatus = 'connecting' | 'ready' | 'exited' | 'error'

// Literal stack required because WebGL canvas ctx.font ignores CSS custom properties.
const TERMINAL_FONT_FAMILY = 'ui-monospace, SFMono-Regular, "SF Mono", Menlo, Consolas, "Liberation Mono", monospace'

interface TerminalTabViewProps {
  tab: AgentChatTerminalTab
  active: boolean
  onSessionEstablished: (tabId: string, session: TerminalSessionInfo) => boolean
  onTitleChange: (tabId: string, title: string) => void
  onStatusChange: (tabId: string, status: AgentChatTerminalStatus | null) => void
}

/** Terminal surface backed by a backend PTY session for configured CLIs or a shell. */
export function TerminalTabView({ tab, active, onSessionEstablished, onTitleChange, onStatusChange }: TerminalTabViewProps) {
  const { t } = useTranslation()
  const { resolvedTheme } = useTheme()
  const dark = resolvedTheme !== 'light'
  const contentFontScale = useSyncExternalStore(subscribeContentFontScale, getContentFontScale, getContentFontScale)
  const containerRef = useRef<HTMLDivElement | null>(null)
  const terminalRef = useRef<Terminal | null>(null)
  const fitRef = useRef<FitAddon | null>(null)
  const webglRef = useRef<WebglAddon | null>(null)
  const connectionRef = useRef<TerminalConnection | null>(null)
  const onTitleChangeRef = useRef(onTitleChange); onTitleChangeRef.current = onTitleChange
  const establishedRef = useRef<TerminalSessionInfo | null>(null)
  const resolvingRef = useRef<Promise<TerminalSessionInfo> | null>(null)
  const releasedSessionIdsRef = useRef(new Set<string>())
  const [status, setStatus] = useState<AgentChatTerminalStatus>('connecting')
  const [statusDetail, setStatusDetail] = useState('')
  const [attempt, setAttempt] = useState(0)

  useEffect(() => { onStatusChange(tab.id, status) }, [onStatusChange, status, tab.id])
  useEffect(() => () => { onStatusChange(tab.id, null) }, [onStatusChange, tab.id])

  const fitTerminal = useCallback(() => {
    const container = containerRef.current
    if (!terminalRef.current || !fitRef.current || !container || container.clientWidth === 0 || container.clientHeight === 0) return
    try { fitRef.current.fit() }
    catch (error) { console.warn('[TerminalTabView] fit failed', { tabId: tab.id, error }) }
  }, [tab.id])

  useEffect(() => {
    const container = containerRef.current
    if (!container) return
    const terminal = new Terminal({
      allowProposedApi: true, convertEol: false, cursorBlink: true,
      fontSize: getContentFontScale().terminal, fontFamily: TERMINAL_FONT_FAMILY,
      scrollback: 5000, theme: terminalTheme(dark),
    })
    const fit = new FitAddon()
    terminal.loadAddon(fit)
    terminal.open(container)
    loadRenderer(terminal, webglRef)
    terminal.onData((data) => connectionRef.current?.send(data))
    terminal.onResize(({ cols, rows }) => connectionRef.current?.resize(cols, rows))
    terminal.onTitleChange((title) => { const normalized = normalizeTerminalTitle(title); if (normalized) onTitleChangeRef.current(tab.id, normalized) })
    terminalRef.current = terminal
    fitRef.current = fit
    const observer = new ResizeObserver(fitTerminal)
    observer.observe(container)
    return () => { observer.disconnect(); terminal.dispose(); terminalRef.current = null; fitRef.current = null }
    // Instance intentionally outlives theme changes; palette is patched below.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [fitTerminal])

  useEffect(() => {
    const id = window.requestAnimationFrame(() => {
      const terminal = terminalRef.current
      if (!terminal) return
      terminal.options.theme = terminalTheme(dark)
      terminal.refresh(0, terminal.rows - 1)
    })
    return () => window.cancelAnimationFrame(id)
  }, [dark])

  useEffect(() => {
    const terminal = terminalRef.current
    if (!terminal) return
    terminal.options.fontSize = contentFontScale.terminal
    const id = window.requestAnimationFrame(() => { fitTerminal(); terminal.refresh(0, terminal.rows - 1) })
    return () => window.cancelAnimationFrame(id)
  }, [contentFontScale.terminal, fitTerminal])

  useEffect(() => {
    if (!active) return
    const id = window.requestAnimationFrame(() => { if (terminalRef.current) loadRenderer(terminalRef.current, webglRef); fitTerminal() })
    return () => window.cancelAnimationFrame(id)
  }, [active, fitTerminal])

  useEffect(() => {
    let cancelled = false
    const terminal = terminalRef.current
    if (!terminal) return
    setStatus('connecting'); setStatusDetail(''); fitTerminal()

    const attach = async () => {
      const pending = resolvingRef.current ?? resolveSession(tab, establishedRef.current, terminal.cols, terminal.rows)
      resolvingRef.current = pending
      let session: TerminalSessionInfo
      try { session = await pending }
      finally { if (resolvingRef.current === pending) resolvingRef.current = null }
      establishedRef.current = session
      if (!onSessionEstablished(tab.id, session)) {
        establishedRef.current = null
        if (!releasedSessionIdsRef.current.has(session.id)) {
          releasedSessionIdsRef.current.add(session.id)
          try { await closeTerminalSession(session.id) }
          catch (error) { releasedSessionIdsRef.current.delete(session.id); console.warn('[TerminalTabView] releasing abandoned session failed', { tabId: tab.id, sessionId: session.id, error }) }
        }
        return
      }
      if (cancelled) return
      connectionRef.current = new TerminalConnection(terminalAttachURL(session.id, session.token), {
        onOutput: (chunk) => terminalRef.current?.write(chunk),
        onControl: (frame) => {
          if (frame.type === 'ready') {
            setStatus('ready')
            connectionRef.current?.resize(terminalRef.current?.cols ?? session.cols, terminalRef.current?.rows ?? session.rows)
          } else if (frame.type === 'exit') {
            setStatus('exited'); setStatusDetail(frame.error || String(frame.code))
          } else if (frame.type === 'error') {
            setStatus('error'); setStatusDetail(frame.error)
          }
        },
        onClosed: (origin) => {
          if (origin === 'local' || cancelled) return
          setStatus((cur) => (cur === 'exited' ? cur : 'error'))
          setStatusDetail((cur) => cur || t('agentChat.terminal.disconnected'))
        },
      })
    }

    attach().catch((error) => {
      if (cancelled) return
      console.error('[TerminalTabView] terminal attach failed', { tabId: tab.id, error })
      setStatus('error'); setStatusDetail(error instanceof Error ? error.message : String(error))
    })
    return () => { cancelled = true; connectionRef.current?.close(); connectionRef.current = null }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [attempt, tab.id])

  const restart = () => {
    const prevId = establishedRef.current?.id || tab.terminalSessionId
    setStatus('connecting'); setStatusDetail('')
    void (async () => {
      if (prevId) await closeTerminalSession(prevId)
      establishedRef.current = null; resolvingRef.current = null
      terminalRef.current?.reset()
      setAttempt((v) => v + 1)
    })().catch((error) => {
      console.error('[TerminalTabView] restarting terminal failed', { tabId: tab.id, sessionId: prevId, error })
      setStatus('error'); setStatusDetail(error instanceof Error ? error.message : String(error))
    })
  }

  return (
    <div className="flex h-full min-h-0 flex-col bg-[var(--nova-bg)]">
      <div ref={containerRef} className="min-h-0 flex-1 overflow-hidden px-2 pt-2" />
      {status === 'error' ? (
        <div className="flex shrink-0 items-center gap-2 px-2 pb-2 pt-1">
          <InlineErrorNotice className="min-w-0 flex-1" message={statusDetail || t('agentChat.terminal.error')} title={t('agentChat.terminal.errorTitle')} />
          <Button type="button" variant="outline" size="xs" className="shrink-0" onClick={() => setAttempt((v) => v + 1)}>{t('agentChat.terminal.reattach')}</Button>
          <Button type="button" variant="ghost" size="xs" className="shrink-0" onClick={restart}><RotateCcw data-icon="inline-start" />{t('agentChat.terminal.restart')}</Button>
        </div>
      ) : (
        <div className="flex h-7 shrink-0 items-center gap-2 border-t border-[var(--nova-border)] px-3 text-[11px] text-[var(--nova-text-faint)]">
          <TerminalSquare className="size-3" aria-hidden="true" />
          <span className="min-w-0 truncate">{terminalTabLabel(tab, t)}</span>
          <span className="ml-auto shrink-0">
            {status === 'connecting' ? t('agentChat.terminal.connecting') : status === 'ready' ? t('agentChat.terminal.running') : t('agentChat.terminal.exited', { detail: statusDetail || '0' })}
          </span>
          {status === 'exited' ? (
            <Button type="button" variant="ghost" size="xs" onClick={restart}><RotateCcw data-icon="inline-start" />{t('agentChat.terminal.restart')}</Button>
          ) : null}
        </div>
      )}
    </div>
  )
}

function loadRenderer(terminal: Terminal, webglRef: MutableRefObject<WebglAddon | null>) {
  try {
    webglRef.current?.dispose()
    const webgl = new WebglAddon()
    webgl.onContextLoss(() => { webglRef.current = null; webgl.dispose() })
    terminal.loadAddon(webgl)
    webglRef.current = webgl
  } catch (error) { console.warn('[TerminalTabView] webgl renderer unavailable', { error }) }
}

async function resolveSession(tab: AgentChatTerminalTab, established: TerminalSessionInfo | null, cols: number, rows: number): Promise<TerminalSessionInfo> {
  if (established) return established
  if (tab.terminalSessionId) {
    const existing = (await getTerminalRuntimeStatus()).sessions.find((s) => s.id === tab.terminalSessionId)
    if (existing) return existing
  }
  return createTerminalSession(tab.projectId, { owner_tab_id: tab.id, profile_id: tab.profileId, title: tab.title, cols, rows })
}

export const terminalTabLabel = (tab: AgentChatTerminalTab, t: (key: string) => string) =>
  tab.title || (tab.profileId === 'shell' ? t('agentChat.terminal.profile.shell') : tab.profileName || tab.profileId)

export function normalizeTerminalTitle(title: string): string {
  const printable = title.replace(/[\u0000-\u001f\u007f]/g, '').trim()
  const app = [
    { pattern: /\bclaude(?:\s+code)?\b/i, label: 'claude' },
    { pattern: /\bcodex\b/i, label: 'codex' },
    { pattern: /\bnvim\b/i, label: 'nvim' },
    { pattern: /\bvim\b/i, label: 'vim' },
  ].find(({ pattern }) => pattern.test(printable))
  return app?.label ?? Array.from(printable).slice(0, 80).join('')
}
