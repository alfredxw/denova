import type { ReactNode } from 'react'
import { SortableContext, horizontalListSortingStrategy } from '@dnd-kit/sortable'
import { ArrowLeft, ArrowRight, BookMarked, Bot, Columns2, Ellipsis, Pin, PinOff, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { ContextMenuItem, ContextMenuSeparator } from '@/components/ui/context-menu'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { TabsTrigger } from '@/components/ui/tabs'
import { useIsMobile } from '@/hooks/useIsMobile'
import type { WorkspaceSummary } from '@/lib/api'
import { orderPinnedTabs, WorkbenchDocumentTab, WorkbenchTabDragContext, WorkbenchTabStrip } from './WorkbenchTabStrip'

const TABS_STORAGE_PREFIX = 'nova.layout.tabs:'
const ACTIVE_TAB_STORAGE_PREFIX = 'nova.layout.activeTab:'
export const WRITING_SUBAGENT_TAB_KEY = 'subagent'

export type Tab =
  | { kind: 'file'; path: string; pinned?: boolean }
  | { kind: 'lore'; pinned?: boolean }
  | { kind: 'subagent'; parentSessionId: string; sessionKey: string; title: string; returnTabKey: string | null; pinned?: never }

export const tabKey = (tab: Tab): string => (tab.kind === 'file' ? `file:${tab.path}` : tab.kind === 'lore' ? 'lore' : WRITING_SUBAGENT_TAB_KEY)
export const orderTabs = (tabs: Tab[]) => orderPinnedTabs(tabs)
export const setTabPinned = (tabs: Tab[], key: string, pinned: boolean): Tab[] =>
  orderTabs(tabs.map((tab) => (tab.kind !== 'subagent' && tabKey(tab) === key ? { ...tab, pinned: pinned || undefined } : tab)))

export function dedupeTabs(tabs: Tab[]): Tab[] {
  const seen = new Set<string>()
  return tabs.filter((tab) => { const k = tabKey(tab); if (seen.has(k)) return false; seen.add(k); return true })
}

export function reorderTabs(tabs: Tab[], sourceKey: string, targetKey: string): Tab[] {
  const from = tabs.findIndex((t) => tabKey(t) === sourceKey), to = tabs.findIndex((t) => tabKey(t) === targetKey)
  if (from < 0 || to < 0 || from === to) return tabs
  const next = [...tabs]
  next.splice(to, 0, next.splice(from, 1)[0])
  return orderTabs(next)
}

export function enforceTabLimit(tabs: Tab[], protectedKey: string | null, max: number, activations: Map<string, number>): Tab[] {
  let current = orderTabs(dedupeTabs(tabs))
  if (max >= 1) {
    while (current.filter((t) => t.kind !== 'subagent').length > max) {
      let victim: string | null = null, lowest = Infinity
      for (const tab of current) {
        if (tab.kind === 'subagent' || tab.pinned) continue
        const key = tabKey(tab)
        if (key === protectedKey) continue
        const score = activations.get(key) ?? 0
        if (score < lowest) { lowest = score; victim = key }
      }
      if (!victim) break
      current = current.filter((t) => tabKey(t) !== victim)
      activations.delete(victim)
    }
  }
  return current.length === tabs.length && current.every((t, i) => t === tabs[i]) ? tabs : current
}

const formatTabLabel = (tab: Tab, summary: WorkspaceSummary | null, loreLabel: string): string =>
  tab.kind === 'lore' ? loreLabel : tab.kind === 'subagent' ? tab.title : summary?.chapters?.find((c) => c.path === tab.path)?.display_title || tab.path.split('/').pop() || tab.path

export function readTabsFor(workspace: string): Tab[] {
  if (typeof window === 'undefined' || !workspace) return []
  try {
    const parsed = JSON.parse(window.localStorage.getItem(TABS_STORAGE_PREFIX + workspace) || 'null')
    if (!Array.isArray(parsed)) return []
    return orderTabs(dedupeTabs(parsed.flatMap((item): Tab[] => {
      if (item && typeof item === 'object') {
        const pinned = item.pinned === true ? true : undefined
        if (item.kind === 'file' && typeof item.path === 'string') return [{ kind: 'file', path: item.path, pinned }]
        if (item.kind === 'lore') return [{ kind: 'lore', pinned }]
      }
      return typeof item === 'string' ? [{ kind: 'file', path: item }] : []
    })))
  } catch { return [] }
}

export const readActiveTabKeyFor = (workspace: string): string | null => typeof window === 'undefined' || !workspace ? null : window.localStorage.getItem(ACTIVE_TAB_STORAGE_PREFIX + workspace)
export const persistTabsFor = (workspace: string, tabs: Tab[]) => { if (typeof window !== 'undefined' && workspace) window.localStorage.setItem(TABS_STORAGE_PREFIX + workspace, JSON.stringify(tabs.filter((t) => t.kind !== 'subagent'))) }
export const persistActiveTabKeyFor = (workspace: string, activeTabKey: string | null) => {
  if (typeof window === 'undefined' || !workspace) return
  if (activeTabKey) window.localStorage.setItem(ACTIVE_TAB_STORAGE_PREFIX + workspace, activeTabKey)
  else window.localStorage.removeItem(ACTIVE_TAB_STORAGE_PREFIX + workspace)
}

export function TabController({ tabs, activeTabKey, summary, actions, onActivateTab, onCloseTab, onCloseTabs, onTogglePin, onMoveTab, onOpenInReference }: {
  tabs: Tab[]; activeTabKey: string | null; summary: WorkspaceSummary | null; actions?: ReactNode
  onActivateTab: (tab: Tab) => void; onCloseTab: (tab: Tab) => void; onCloseTabs?: (tabs: Tab[]) => void | Promise<void>
  onTogglePin: (tab: Tab) => void; onMoveTab: (sourceKey: string, targetKey: string) => void; onOpenInReference?: (tab: Tab) => void
}) {
  const { t } = useTranslation()
  const isMobile = useIsMobile()
  const activateTabKey = (key: string) => { const tab = tabs.find((c) => tabKey(c) === key); if (tab && key !== activeTabKey) onActivateTab(tab) }
  const closeTabs = (targets: Tab[]) => {
    if (targets.length === 0) return
    if (onCloseTabs) void onCloseTabs(targets)
    else targets.forEach(onCloseTab)
  }
  const tabsOnSide = (anchor: Tab, side: 'left' | 'right') => {
    const anchorIndex = tabs.findIndex((candidate) => tabKey(candidate) === tabKey(anchor))
    if (anchorIndex < 0) return []
    return side === 'left' ? tabs.slice(0, anchorIndex) : tabs.slice(anchorIndex + 1)
  }

  if (isMobile) {
    if (!tabs.length) return null
    const activeIndex = tabs.findIndex((tab) => tabKey(tab) === activeTabKey)
    const activeTab = tabs[activeIndex]
    return (
      <WorkbenchTabStrip
        value={activeTabKey ?? ''} onValueChange={activateTabKey} tabVariant="line" endActionsVariant="inline"
        endActions={activeTab && (
          <DropdownMenu>
            <DropdownMenuTrigger asChild><Button variant="ghost" size="icon" aria-label={t('tab.actions')}><Ellipsis /></Button></DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-64">
              <div className="break-words px-2 py-3 text-sm font-medium">{formatTabLabel(activeTab, summary, t('tab.lore'))}</div>
              <DropdownMenuSeparator />
              <DropdownMenuGroup>
                {activeTab.kind !== 'subagent' && <DropdownMenuItem onSelect={() => onTogglePin(activeTab)}>{activeTab.pinned ? <PinOff /> : <Pin />}{t(activeTab.pinned ? 'tab.unpin' : 'tab.pin')}</DropdownMenuItem>}
                {activeTab.kind === 'file' && onOpenInReference && <DropdownMenuItem onSelect={() => onOpenInReference(activeTab)}><Columns2 />{t('tab.openInReference')}</DropdownMenuItem>}
                <DropdownMenuItem disabled={activeIndex === 0 || !!tabs[activeIndex - 1]?.pinned !== !!activeTab.pinned} onSelect={() => onMoveTab(activeTabKey!, tabKey(tabs[activeIndex - 1]))}><ArrowLeft />{t('tab.moveLeft')}</DropdownMenuItem>
                <DropdownMenuItem disabled={activeIndex === tabs.length - 1 || !!tabs[activeIndex + 1]?.pinned !== !!activeTab.pinned} onSelect={() => onMoveTab(activeTabKey!, tabKey(tabs[activeIndex + 1]))}><ArrowRight />{t('tab.moveRight')}</DropdownMenuItem>
              </DropdownMenuGroup>
              <DropdownMenuSeparator />
              <DropdownMenuGroup><DropdownMenuItem onSelect={() => onCloseTab(activeTab)}><X />{t('common.close')}</DropdownMenuItem></DropdownMenuGroup>
              <DropdownMenuSeparator />
              <DropdownMenuGroup>
                <DropdownMenuItem disabled={tabsOnSide(activeTab, 'left').length === 0} onSelect={() => closeTabs(tabsOnSide(activeTab, 'left'))}><ArrowLeft />{t('tab.closeLeft')}</DropdownMenuItem>
                <DropdownMenuItem disabled={tabsOnSide(activeTab, 'right').length === 0} onSelect={() => closeTabs(tabsOnSide(activeTab, 'right'))}><ArrowRight />{t('tab.closeRight')}</DropdownMenuItem>
                <DropdownMenuItem onSelect={() => closeTabs(tabs)}><X />{t('tab.closeAll')}</DropdownMenuItem>
              </DropdownMenuGroup>
            </DropdownMenuContent>
          </DropdownMenu>
        )}
      >
        {tabs.map((tab) => (
          <TabsTrigger key={tabKey(tab)} value={tabKey(tab)} className="h-full min-w-28 max-w-52 flex-none gap-2 rounded-none px-3 after:!bottom-0">
            {tab.kind === 'lore' ? <BookMarked /> : tab.kind === 'subagent' ? <Bot /> : null}
            <span className="truncate">{formatTabLabel(tab, summary, t('tab.lore'))}</span>{tab.pinned && <Pin className="size-3" />}
          </TabsTrigger>
        ))}
      </WorkbenchTabStrip>
    )
  }

  return (
    <WorkbenchTabDragContext onDragEnd={({ active, over }) => { if (over && active.id !== over.id) onMoveTab(String(active.id), String(over.id)) }}>
      <SortableContext items={tabs.map(tabKey)} strategy={horizontalListSortingStrategy}>
        <WorkbenchTabStrip value={activeTabKey ?? ''} onValueChange={activateTabKey} endActions={actions}>
          {tabs.length === 0 ? <div className="flex h-full items-center px-3 text-[var(--nova-text-faint)]">{t('tab.empty')}</div> : tabs.map((tab) => {
            const key = tabKey(tab), label = formatTabLabel(tab, summary, t('tab.lore'))
            const icon = tab.kind === 'lore' ? <BookMarked className="size-3.5 text-emerald-500" /> : tab.kind === 'subagent' ? <Bot className="size-3.5 text-[var(--nova-text-muted)]" /> : undefined
            return (
              <WorkbenchDocumentTab
                key={key} sortableId={key} value={key} label={label} icon={icon} pinned={tab.pinned}
                closeLabel={t('tab.close', { label })} menuClassName="min-w-40" onClose={() => onCloseTab(tab)}
                menuContent={(
                  <>
                    {tab.kind !== 'subagent' && (
                      <>
                        <ContextMenuItem onSelect={() => onTogglePin(tab)}>{tab.pinned ? <PinOff /> : <Pin />}{t(tab.pinned ? 'tab.unpin' : 'tab.pin')}</ContextMenuItem>
                        {tab.kind === 'file' && onOpenInReference && <ContextMenuItem onSelect={() => onOpenInReference(tab)}><Columns2 />{t('tab.openInReference')}</ContextMenuItem>}
                        <ContextMenuSeparator />
                      </>
                    )}
                    <ContextMenuItem onSelect={() => onCloseTab(tab)}>{t('common.close')}</ContextMenuItem>
                    <ContextMenuSeparator />
                    <ContextMenuItem disabled={tabsOnSide(tab, 'left').length === 0} onSelect={() => closeTabs(tabsOnSide(tab, 'left'))}>
                      {t('tab.closeLeft')}
                    </ContextMenuItem>
                    <ContextMenuItem disabled={tabsOnSide(tab, 'right').length === 0} onSelect={() => closeTabs(tabsOnSide(tab, 'right'))}>
                      {t('tab.closeRight')}
                    </ContextMenuItem>
                    <ContextMenuItem onSelect={() => closeTabs(tabs)}>
                      {t('tab.closeAll')}
                    </ContextMenuItem>
                  </>
                )}
              />
            )
          })}
        </WorkbenchTabStrip>
      </SortableContext>
    </WorkbenchTabDragContext>
  )
}
