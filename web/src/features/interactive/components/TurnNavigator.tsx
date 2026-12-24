import { useMemo, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { History, X } from 'lucide-react'
import { Virtuoso } from 'react-virtuoso'
import { useIsMobile } from '@/hooks/useIsMobile'
import { Button } from '@/components/ui/button'
import { Sheet, SheetContent, SheetTitle } from '@/components/ui/sheet'

export interface TurnNavigationItem { anchorId: string; user: string; narrative: string; contextOnly?: boolean; pending?: boolean }

const MAX_MARKS = 28

export function TurnNavigator({ items, activeAnchorId = '', onSelect, earlierCount = 0, loadingEarlier = false, onSelectEarlier, renderTrigger }: {
  items: TurnNavigationItem[]; activeAnchorId?: string; onSelect: (anchorId: string) => void
  earlierCount?: number; loadingEarlier?: boolean; onSelectEarlier?: (index: number) => void; renderTrigger?: (openHistory: () => void) => ReactNode
}) {
  const { t } = useTranslation()
  const isMobile = useIsMobile()
  const [previewId, setPreviewId] = useState('')
  const [historyOpen, setHistoryOpen] = useState(false)

  const navItems = useMemo(() => {
    const total = earlierCount + items.length
    if (total <= MAX_MARKS) return Array.from({ length: total }, (_, sourceIndex) => ({ item: items[sourceIndex - earlierCount], sourceIndex }))
    const picked = new Set<number>([0, total - 1])
    const activeIdx = items.findIndex((i) => i.anchorId === activeAnchorId)
    if (activeIdx >= 0) picked.add(earlierCount + activeIdx)
    items.forEach((item, i) => { if (item.pending) picked.add(earlierCount + i) })
    for (let slot = 0; slot < MAX_MARKS; slot++) picked.add(Math.round((slot * (total - 1)) / (MAX_MARKS - 1)))
    return [...picked].sort((a, b) => a - b).map((sourceIndex) => ({ item: items[sourceIndex - earlierCount], sourceIndex }))
  }, [activeAnchorId, earlierCount, items])

  if (!items.length && !renderTrigger) return null
  const userLabel = (item?: TurnNavigationItem) =>
    !item ? t('storyStage.turnNavigator.loadTurn') : item.contextOnly ? t('storyStage.turnNavigator.autonomousContinuation') : item.user.trim() || t('storyStage.turnNavigator.emptyUser')
  const agentLabel = (item?: TurnNavigationItem) =>
    item ? item.narrative.trim() || t(item.pending ? 'storyStage.turnNavigator.generating' : 'storyStage.turnNavigator.emptyAgent') : ''

  if (isMobile) {
    return (
      <>
        {renderTrigger ? renderTrigger(() => setHistoryOpen(true)) : (
          <Button type="button" variant="ghost" size="icon" aria-label={t('storyStage.turnNavigator.label')} title={t('storyStage.mobile.history')} onClick={() => setHistoryOpen(true)}><History /></Button>
        )}
        <Sheet open={historyOpen} onOpenChange={setHistoryOpen}>
          <SheetContent side="bottom" showCloseButton={false} aria-describedby={undefined} className="nova-mobile-navigation-sheet gap-0 rounded-t-2xl p-0">
            <header className="flex min-h-14 shrink-0 items-center justify-between border-b px-4">
              <SheetTitle>{t('storyStage.turnNavigator.label')}</SheetTitle>
              <Button variant="ghost" size="icon" aria-label={t('common.close')} onClick={() => setHistoryOpen(false)}><X /></Button>
            </header>
            <Virtuoso
              className="p-3" style={{ height: 'min(65dvh, 640px)' }} totalCount={earlierCount + items.length}
              computeItemKey={(i) => items[i - earlierCount]?.anchorId || `earlier-${i}`}
              itemContent={(i) => {
                const item = items[i - earlierCount]
                return (
                  <button type="button" aria-label={t('storyStage.turnNavigator.goto', { index: i + 1 })} aria-current={item?.anchorId === activeAnchorId ? 'true' : undefined} disabled={!item && loadingEarlier} className="flex w-full min-w-0 items-start gap-3 rounded-xl p-3 text-left text-sm active:bg-accent aria-current:bg-accent" onClick={() => { setHistoryOpen(false); if (item) onSelect(item.anchorId); else onSelectEarlier?.(i) }}>
                    <span className="shrink-0 tabular-nums text-muted-foreground">{i + 1}</span>
                    <span className="min-w-0 flex-1">
                      <span className="block truncate font-medium">{userLabel(item)}</span>
                      {item && <span className="mt-1 line-clamp-2 break-words text-muted-foreground">{agentLabel(item)}</span>}
                    </span>
                  </button>
                )
              }}
            />
          </SheetContent>
        </Sheet>
      </>
    )
  }

  return (
    <aside className="nova-turn-navigator" aria-label={t('storyStage.turnNavigator.label')}>
      <div className="nova-turn-navigator-track" role="list">
        {navItems.map(({ item, sourceIndex }) => {
          const anchorId = item?.anchorId || `earlier-${sourceIndex}`
          const active = item?.anchorId === activeAnchorId
          const hide = () => setPreviewId((cur) => (cur === anchorId ? '' : cur))
          return (
            <div key={anchorId} className="nova-turn-nav-slot" role="listitem" aria-posinset={sourceIndex + 1} aria-setsize={earlierCount + items.length}>
              <button
                type="button" className="nova-turn-nav-button" aria-current={active ? 'true' : undefined}
                aria-label={t('storyStage.turnNavigator.goto', { index: sourceIndex + 1 })}
                data-active={active ? 'true' : undefined} data-pending={item?.pending ? 'true' : undefined} disabled={!item && loadingEarlier}
                onClick={() => { if (item) onSelect(item.anchorId); else onSelectEarlier?.(sourceIndex) }}
                onMouseEnter={() => setPreviewId(anchorId)} onMouseLeave={hide} onFocus={() => setPreviewId(anchorId)} onBlur={hide}
              >
                <span className="nova-turn-nav-mark" aria-hidden="true" />
                {previewId === anchorId && (
                  <span className="nova-turn-nav-preview" aria-hidden="true">
                    <span className="nova-turn-nav-preview-user">{userLabel(item)}</span>
                    <span className="nova-turn-nav-preview-agent">{agentLabel(item)}</span>
                  </span>
                )}
              </button>
            </div>
          )
        })}
      </div>
    </aside>
  )
}
