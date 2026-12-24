import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from 'react'
import { useTranslation } from 'react-i18next'
import { useTheme } from 'next-themes'
import { FitAddon } from '@xterm/addon-fit'
import { WebglAddon } from '@xterm/addon-webgl'
import { Terminal, type ITheme } from '@xterm/xterm'
import { RotateCcw, TerminalSquare } from 'lucide-react'
import '@xterm/xterm/css/xterm.css'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { Button } from '@/components/ui/button'
import { getContentFontScale, subscribeContentFontScale } from '@/features/settings/content-font-scale'
import type { AgentChatTerminalTab } from '../types'
import { closeTerminalSession, createTerminalSession, getTerminalRuntimeStatus, terminalAttachURL, type TerminalSessionInfo } from './api'
import { TerminalConnection } from './connection'

export type AgentChatTerminalStatus = 'connecting' | 'ready' | 'exited' | 'error'

// Literal stack required because WebGL canvas ctx.font ignores CSS custom properties.
const FONT_FAMILY = 'ui-monospace, SFMono-Regular, "SF Mono", Menlo, Consolas, "Liberation Mono", monospace'
const ANSI_KEYS = ['black', 'red', 'green', 'yellow', 'blue', 'magenta', 'cyan', 'white', 'brightBlack', 'brightRed', 'brightGreen', 'brightYellow', 'brightBlue', 'brightMagenta', 'brightCyan', 'brightWhite'] as const
const DARK_COLORS = ['#141412', '#e8e8e2', '#2a2a27', '#3a3a36', '#d37a73', '#8eae98', '#c49a58', '#7f9dc0', '#b18ec2', '#79aeae', '#d8d8d2', '#6d6d66', '#e2938c', '#a6c4af', '#d9b478', '#9db8d6', '#c7a8d5', '#96c5c5', '#f3f3ee'] as const
const LIGHT_COLORS = ['#fafafa', '#1b1b1b', '#dedede', '#3c3c3c', '#963f39', '#2f6944', '#8a611f', '#385378', '#6a4380', '#26605f', '#8c8c8c', '#6a6a6a', '#b4544d', '#417f57', '#a3752b', '#4a6b96', '#82589a', '#357a78', '#1b1b1b'] as const
const cssVar = (name: string, fb: string) => (typeof window === 'undefined' ? '' : window.getComputedStyle(document.documentElement).getPropertyValue(name).trim()) || fb

function terminalTheme(dark: boolean): ITheme {
  const [bgFb, fgFb, borderFb, ...ansi] = dark ? DARK_COLORS : LIGHT_COLORS
  const background = cssVar('--nova-bg', bgFb); const foreground = cssVar('--nova-text', fgFb)
  return {
    background, foreground, cursor: foreground, cursorAccent: background,
    selectionBackground: cssVar('--nova-active', borderFb), selectionInactiveBackground: cssVar('--nova-hover', borderFb),
    ...Object.fromEntries(ANSI_KEYS.map((k, i) => [k, ansi[i]])),
  }
}

/** Terminal surface backed by a backend PTY session for configured CLIs or a shell. */
export function TerminalTabView({ tab, active, onSessionEstablished, onTitleChange, onStatusChange }: {
  tab: AgentChatTerminalTab; active: boolean
  onSessionEstablished: (tabId: string, session: TerminalSessionInfo) => boolean
  onTitleChange: (tabId: string, title: string) => void; onStatusChange: (tabId: string, status: AgentChatTerminalStatus | null) => void
}) {
  const { t } = useTranslation()
  const dark = useTheme().resolvedTheme !== 'light'
  const fontSize = useSyncExternalStore(subscribeContentFontScale, getContentFontScale, getContentFontScale).terminal
  const containerRef = useRef<HTMLDivElement | null>(null)
  const rt = useRef({
    term: null as Terminal | null, fit: null as FitAddon | null, webgl: null as WebglAddon | null,
    conn: null as TerminalConnection | null, onTitle: onTitleChange, established: null as TerminalSessionInfo | null,
    resolving: null as Promise<TerminalSessionInfo> | null, released: new Set<string>(),
  })
  rt.current.onTitle = onTitleChange
  const [state, setState] = useState<{ status: AgentChatTerminalStatus; detail: string; attempt: number }>({ status: 'connecting', detail: '', attempt: 0 })

  useEffect(() => { onStatusChange(tab.id, state.status) }, [onStatusChange, state.status, tab.id])
  useEffect(() => () => { onStatusChange(tab.id, null) }, [onStatusChange, tab.id])

  const fitTerminal = useCallback(() => {
    const el = containerRef.current
    if (!rt.current.term || !rt.current.fit || !el || !el.clientWidth || !el.clientHeight) return
    try { rt.current.fit.fit() } catch (error) { console.warn('[TerminalTabView] fit failed', { tabId: tab.id, error }) }
  }, [tab.id])

  const loadWebgl = (term: Terminal) => {
    try {
      rt.current.webgl?.dispose()
      const webgl = new WebglAddon()
      webgl.onContextLoss(() => { rt.current.webgl = null; webgl.dispose() })
      term.loadAddon(webgl); rt.current.webgl = webgl
    } catch (error) { console.warn('[TerminalTabView] webgl renderer unavailable', { error }) }
  }

  useEffect(() => {
    const el = containerRef.current
    if (!el) return
    const term = new Terminal({ allowProposedApi: true, convertEol: false, cursorBlink: true, fontSize: getContentFontScale().terminal, fontFamily: FONT_FAMILY, scrollback: 5000, theme: terminalTheme(dark) })
    const fit = new FitAddon()
    term.loadAddon(fit); term.open(el); loadWebgl(term)
    term.onData((data) => rt.current.conn?.send(data))
    term.onResize(({ cols, rows }) => rt.current.conn?.resize(cols, rows))
    term.onTitleChange((title) => { const next = normalizeTerminalTitle(title); if (next) rt.current.onTitle(tab.id, next) })
    rt.current.term = term; rt.current.fit = fit
    const observer = new ResizeObserver(fitTerminal)
    observer.observe(el)
    return () => { observer.disconnect(); term.dispose(); rt.current.term = null; rt.current.fit = null }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [fitTerminal])

  useEffect(() => {
    const id = window.requestAnimationFrame(() => {
      const term = rt.current.term
      if (!term) return
      term.options.theme = terminalTheme(dark); term.options.fontSize = fontSize
      fitTerminal(); term.refresh(0, term.rows - 1)
    })
    return () => window.cancelAnimationFrame(id)
  }, [dark, fitTerminal, fontSize])

  useEffect(() => {
    if (!active) return
    const id = window.requestAnimationFrame(() => { if (rt.current.term) loadWebgl(rt.current.term); fitTerminal() })
    return () => window.cancelAnimationFrame(id)
  }, [active, fitTerminal])

  useEffect(() => {
    let cancelled = false
    const term = rt.current.term
    if (!term) return
    setState((s) => ({ ...s, status: 'connecting', detail: '' })); fitTerminal()
    const attach = async () => {
      const pending = rt.current.resolving ?? (async () => {
        if (rt.current.established) return rt.current.established
        if (tab.terminalSessionId) { const existing = (await getTerminalRuntimeStatus()).sessions.find((s) => s.id === tab.terminalSessionId); if (existing) return existing }
        return createTerminalSession(tab.projectId, { owner_tab_id: tab.id, profile_id: tab.profileId, title: tab.title, cols: term.cols, rows: term.rows })
      })()
      rt.current.resolving = pending
      let session: TerminalSessionInfo
      try { session = await pending } finally { if (rt.current.resolving === pending) rt.current.resolving = null }
      rt.current.established = session
      if (!onSessionEstablished(tab.id, session)) {
        rt.current.established = null
        if (!rt.current.released.has(session.id)) {
          rt.current.released.add(session.id)
          try { await closeTerminalSession(session.id) } catch (error) { rt.current.released.delete(session.id); console.warn('[TerminalTabView] releasing abandoned session failed', { tabId: tab.id, sessionId: session.id, error }) }
        }
        return
      }
      if (cancelled) return
      rt.current.conn = new TerminalConnection(terminalAttachURL(session.id, session.token), {
        onOutput: (chunk) => rt.current.term?.write(chunk),
        onControl: (frame) => {
          if (frame.type === 'ready') { setState((s) => ({ ...s, status: 'ready' })); rt.current.conn?.resize(rt.current.term?.cols ?? session.cols, rt.current.term?.rows ?? session.rows) }
          else if (frame.type === 'exit') setState((s) => ({ ...s, status: 'exited', detail: frame.error || String(frame.code) }))
          else if (frame.type === 'error') setState((s) => ({ ...s, status: 'error', detail: frame.error }))
        },
        onClosed: (origin) => {
          if (origin !== 'local' && !cancelled) setState((s) => ({ ...s, status: s.status === 'exited' ? s.status : 'error', detail: s.detail || t('agentChat.terminal.disconnected') }))
        },
      })
    }
    attach().catch((error) => { if (!cancelled) { console.error('[TerminalTabView] terminal attach failed', { tabId: tab.id, error }); setState((s) => ({ ...s, status: 'error', detail: error instanceof Error ? error.message : String(error) })) } })
    return () => { cancelled = true; rt.current.conn?.close(); rt.current.conn = null }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [state.attempt, tab.id])

  const restart = () => {
    const prevId = rt.current.established?.id || tab.terminalSessionId
    setState((s) => ({ ...s, status: 'connecting', detail: '' }))
    void (async () => { if (prevId) await closeTerminalSession(prevId); rt.current.established = null; rt.current.resolving = null; rt.current.term?.reset(); setState((s) => ({ ...s, attempt: s.attempt + 1 })) })()
      .catch((error) => { console.error('[TerminalTabView] restarting terminal failed', { tabId: tab.id, sessionId: prevId, error }); setState((s) => ({ ...s, status: 'error', detail: error instanceof Error ? error.message : String(error) })) })
  }

  return (
    <div className="flex h-full min-h-0 flex-col bg-[var(--nova-bg)]">
      <div ref={containerRef} className="min-h-0 flex-1 overflow-hidden px-2 pt-2" />
      {state.status === 'error' ? (
        <div className="flex shrink-0 items-center gap-2 px-2 pb-2 pt-1">
          <InlineErrorNotice className="min-w-0 flex-1" message={state.detail || t('agentChat.terminal.error')} title={t('agentChat.terminal.errorTitle')} />
          <Button type="button" variant="outline" size="xs" className="shrink-0" onClick={() => setState((s) => ({ ...s, attempt: s.attempt + 1 }))}>{t('agentChat.terminal.reattach')}</Button>
          <Button type="button" variant="ghost" size="xs" className="shrink-0" onClick={restart}><RotateCcw data-icon="inline-start" />{t('agentChat.terminal.restart')}</Button>
        </div>
      ) : (
        <div className="flex h-7 shrink-0 items-center gap-2 border-t border-[var(--nova-border)] px-3 text-[11px] text-[var(--nova-text-faint)]">
          <TerminalSquare className="size-3" aria-hidden="true" />
          <span className="min-w-0 truncate">{terminalTabLabel(tab, t)}</span>
          <span className="ml-auto shrink-0">{state.status === 'connecting' ? t('agentChat.terminal.connecting') : state.status === 'ready' ? t('agentChat.terminal.running') : t('agentChat.terminal.exited', { detail: state.detail || '0' })}</span>
          {state.status === 'exited' ? <Button type="button" variant="ghost" size="xs" onClick={restart}><RotateCcw data-icon="inline-start" />{t('agentChat.terminal.restart')}</Button> : null}
        </div>
      )}
    </div>
  )
}

export const terminalTabLabel = (tab: AgentChatTerminalTab, t: (key: string) => string) =>
  tab.title || (tab.profileId === 'shell' ? t('agentChat.terminal.profile.shell') : tab.profileName || tab.profileId)

export function normalizeTerminalTitle(title: string): string {
  const printable = title.replace(/[\u0000-\u001f\u007f]/g, '').trim()
  const app = [[/\bclaude(?:\s+code)?\b/i, 'claude'], [/\bcodex\b/i, 'codex'], [/\bnvim\b/i, 'nvim'], [/\bvim\b/i, 'vim']] as const
  return app.find(([p]) => p.test(printable))?.[1] ?? Array.from(printable).slice(0, 80).join('')
}
