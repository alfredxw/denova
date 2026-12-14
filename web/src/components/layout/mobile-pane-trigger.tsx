import { PanelLeft, PanelRight } from 'lucide-react'
import type { ReactNode } from 'react'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

export function MobilePaneTrigger({ side, label, onClick, children, className, appearance = 'default' }: {
  side: 'left' | 'right'; label: string; onClick: () => void; children?: ReactNode; className?: string; appearance?: 'default' | 'compact'
}) {
  const Icon = side === 'left' ? PanelLeft : PanelRight
  const compact = appearance === 'compact' && !children
  return (
    <Button type="button" variant={compact ? 'ghost' : 'outline'} size={children ? 'sm' : compact ? 'icon-xs' : 'icon'}
      className={cn(!compact && !children && 'nova-icon-button', 'text-muted-foreground', className)} aria-label={label} onClick={onClick}>
      <Icon data-icon="inline-start" />{children}
    </Button>
  )
}
