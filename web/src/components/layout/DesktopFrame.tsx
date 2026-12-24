import { useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { desktopBridge } from '@/lib/desktop'
import { toast } from '@/lib/toast'

export function DesktopFrame({ children }: { children: ReactNode }) {
  const { t } = useTranslation()
  const [openMenu, setOpenMenu] = useState<string | null>(null)
  const desktop = desktopBridge()
  if (desktop?.platform !== 'win32') return children

  const menus = [
    { id: 'application', label: t('common.desktopOptions') },
    { id: 'edit', label: t('common.edit') },
    { id: 'view', label: t('common.desktopView') },
  ] as const

  return (
    <div className="nova-desktop-frame">
      <header className="nova-desktop-titlebar">
        <img src="/favicon.svg" alt="" className="size-5 shrink-0" draggable={false} />
        <nav aria-label={t('common.desktopMenu')} className="flex min-w-0 items-center gap-0.5">
          {menus.map((menu) => (
            <Button key={menu.id} variant="ghost" size="sm" aria-haspopup="menu" aria-expanded={openMenu === menu.id}
              onMouseDown={(e) => e.preventDefault()}
              onClick={async (e) => {
                const bounds = e.currentTarget.getBoundingClientRect()
                setOpenMenu(menu.id)
                try { await desktop.openMenu(menu.id, { x: bounds.left, y: bounds.bottom }) }
                catch (error) { console.error('[desktop] Menu failed to open', menu.id, error); toast.error(t('common.desktopMenuFailed')) }
                finally { setOpenMenu(null) }
              }}
              onKeyDown={(e) => {
                if (e.key === 'ArrowDown') { e.preventDefault(); e.currentTarget.click() }
                if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
                  e.preventDefault()
                  const buttons = Array.from(e.currentTarget.parentElement!.querySelectorAll('button'))
                  buttons[(buttons.indexOf(e.currentTarget) + (e.key === 'ArrowRight' ? 1 : buttons.length - 1)) % buttons.length].focus()
                }
              }}>{menu.label}</Button>
          ))}
        </nav>
      </header>
      <div className="nova-desktop-workspace">{children}</div>
    </div>
  )
}
