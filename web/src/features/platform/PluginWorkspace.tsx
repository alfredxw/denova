import { createContext, lazy, Suspense, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from 'react'
import { useTheme } from 'next-themes'
import { useTranslation } from 'react-i18next'
import { Minimize2, PanelsTopLeft, Puzzle } from 'lucide-react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import { DropdownMenuItem } from '@/components/ui/dropdown-menu'
import { useLocalAccess } from '@/features/remote-access/api'
import { randomUUID } from '@/lib/uuid'
import { localized, management, platformError, releasePluginConsumer, type ContributionContext, type LocalizedText, type PluginAction, type ProjectPlugin, type RuntimeSnapshot } from './api'
import { GamePlayer } from './GamePlayer'

const PluginLauncher = lazy(() => import('./PluginLauncher').then((m) => ({ default: m.PluginLauncher })))
const PluginCommandDialog = lazy(() => import('./PluginLauncher').then((m) => ({ default: m.PluginCommandDialog })))

export interface PluginLauncherTarget { projectId?: string; context?: ContributionContext; pluginId?: string }
export interface PluginActionSelection { projectId: string; projectName: string; context: ContributionContext; plugin: ProjectPlugin; action: PluginAction }
interface OpenPanel { key: string; title: LocalizedText; projectName: string; runtime: RuntimeSnapshot }

const PluginWorkspaceContext = createContext<((target: PluginLauncherTarget) => void) | null>(null)
export const usePluginLauncher = () => useContext(PluginWorkspaceContext)

/** One ephemeral workspace keeps panels bound to their original Project across navigation. */
export function PluginWorkspaceProvider({ children }: { children: ReactNode }) {
  const { t, i18n } = useTranslation()
  const { resolvedTheme } = useTheme()
  const [launcher, setLauncher] = useState<PluginLauncherTarget | null>(null)
  const [command, setCommand] = useState<PluginActionSelection | null>(null)
  const [panels, setPanels] = useState<OpenPanel[]>([])
  const [active, setActive] = useState('')
  const [visible, setVisible] = useState(false)
  const panelsRef = useRef(panels)
  panelsRef.current = panels
  const opening = useRef(new Set<string>())
  const mounted = useRef(true)

  useEffect(() => {
    mounted.current = true
    const releaseAll = () => {
      for (const panel of panelsRef.current) void releasePluginConsumer(panel.runtime).catch((e) => console.error('[plugins] release panel failed', e))
    }
    window.addEventListener('pagehide', releaseAll)
    return () => { window.removeEventListener('pagehide', releaseAll); mounted.current = false; releaseAll() }
  }, [])

  const openLauncher = useCallback((target: PluginLauncherTarget) => setLauncher(target), [])
  const openAction = async (selection: PluginActionSelection) => {
    if (selection.action.target.kind === 'tool') { setCommand(selection); setLauncher(null); return }
    const key = `${selection.projectId}/${selection.plugin.id}/${selection.action.target.id}`
    if (panelsRef.current.some((p) => p.key === key)) { setActive(key); setVisible(true); setLauncher(null); return }
    if (opening.current.has(key)) return
    opening.current.add(key)
    try {
      const runtime = await management<RuntimeSnapshot>('/plugin-actions/open', 'POST', {
        projectId: selection.projectId, pluginId: selection.plugin.id, releaseId: selection.plugin.releaseId, context: selection.context,
        kind: selection.action.kind, actionId: selection.action.id, consumerId: randomUUID(), locale: i18n.language, theme: resolvedTheme,
      })
      if (!mounted.current) { await releasePluginConsumer(runtime); return }
      setPanels((prev) => [...prev, {
        key, runtime, projectName: selection.projectName,
        title: { 'zh-CN': `${selection.plugin.name['zh-CN']} · ${selection.action.title['zh-CN']}`, 'en-US': `${selection.plugin.name['en-US']} · ${selection.action.title['en-US']}` },
      }])
      setActive(key); setVisible(true); setLauncher(null)
    } catch (error) {
      console.error('[plugins] open panel failed', { plugin: selection.plugin.id, project: selection.projectId, error })
      toast.error(platformError(error))
    } finally { opening.current.delete(key) }
  }

  const forgetPanel = (key: string) => {
    const remaining = panelsRef.current.filter((p) => p.key !== key)
    setPanels(remaining)
    if (active === key) setActive(remaining.at(-1)?.key ?? '')
    if (!remaining.length) setVisible(false)
  }

  const activeProjectName = panels.find((p) => p.key === active)?.projectName
  return (
    <PluginWorkspaceContext.Provider value={openLauncher}>
      {children}
      {launcher && <Suspense fallback={null}><PluginLauncher target={launcher} onClose={() => setLauncher(null)} onSelect={openAction} /></Suspense>}
      {command && <Suspense fallback={null}><PluginCommandDialog selection={command} onClose={() => setCommand(null)} /></Suspense>}
      {panels.length > 0 && (
        <>
          {!visible && <Button className="fixed right-3 bottom-3 z-40 max-w-[calc(100vw-1.5rem)] shadow-md" variant="outline" onClick={() => setVisible(true)}><PanelsTopLeft />{t('platform.plugins.openPanels', { count: panels.length })}</Button>}
          <section role="region" aria-label={t('platform.plugins.workspace')} className={visible ? 'fixed inset-2 z-40 flex min-h-0 min-w-0 flex-col overflow-hidden rounded-lg border bg-background shadow-xl sm:inset-6' : 'hidden'}>
            <header className="flex min-w-0 items-center gap-2 border-b px-2 py-1">
              <div role="tablist" aria-label={t('platform.plugins.panels')} className="flex min-w-0 flex-1 gap-1 overflow-x-auto">
                {panels.map((p) => <Button key={p.key} role="tab" aria-selected={active === p.key} variant={active === p.key ? 'secondary' : 'ghost'} className="max-w-[min(70vw,24rem)] shrink-0" title={`${localized(p.title, i18n.language)} · ${p.projectName}`} onClick={() => setActive(p.key)}><span className="truncate">{localized(p.title, i18n.language)}</span></Button>)}
              </div>
              <Button variant="ghost" size="icon" aria-label={t('platform.plugins.hide')} onClick={() => setVisible(false)}><Minimize2 /></Button>
            </header>
            <p className="truncate border-b px-3 py-1 text-xs text-muted-foreground" title={activeProjectName}>{t('platform.project')}: {activeProjectName}</p>
            {panels.map((p) => (
              <div key={p.key} role="tabpanel" aria-label={`${localized(p.title, i18n.language)} · ${p.projectName}`} className={active === p.key ? 'flex min-h-0 flex-1 flex-col' : 'hidden'}>
                <GamePlayer runtime={p.runtime} title={`${localized(p.title, i18n.language)} · ${p.projectName}`} visible={visible && active === p.key} variant="plugin" onStop={() => releasePluginConsumer(p.runtime)} onExit={() => forgetPanel(p.key)} />
              </div>
            ))}
          </section>
        </>
      )}
    </PluginWorkspaceContext.Provider>
  )
}

export function PluginActionsButton({ projectId, context, pluginId, label }: PluginLauncherTarget & { label?: string }) {
  const open = useContext(PluginWorkspaceContext)
  const { t } = useTranslation()
  return useLocalAccess() ? <Button variant="ghost" size="sm" onClick={() => open?.({ projectId, context, pluginId })}><Puzzle />{label ?? t('platform.plugins.actions')}</Button> : null
}

export function PluginActionsMenuItem({ projectId, context }: PluginLauncherTarget) {
  const open = useContext(PluginWorkspaceContext)
  const { t } = useTranslation()
  return useLocalAccess() ? <DropdownMenuItem onSelect={() => open?.({ projectId, context })}><Puzzle />{t('platform.plugins.actions')}</DropdownMenuItem> : null
}
