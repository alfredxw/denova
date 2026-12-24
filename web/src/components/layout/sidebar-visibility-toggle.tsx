import { PanelLeftClose, PanelLeftOpen } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

export function SidebarVisibilityToggle({ visible, onToggle, className }: { visible: boolean; onToggle: () => void; className?: string }) {
  const { t } = useTranslation()
  const Icon = visible ? PanelLeftClose : PanelLeftOpen
  return (
    <Button type="button" variant="ghost" size="icon-xs" className={cn('hidden shrink-0 text-[var(--nova-text-muted)] lg:inline-flex', className)}
      onClick={onToggle} aria-label={t(visible ? 'layout.sidebar.collapse' : 'layout.sidebar.expand')} aria-pressed={visible}>
      <Icon />
    </Button>
  )
}
