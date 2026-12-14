import type { ReactNode } from 'react'
import { Plus, type LucideIcon } from 'lucide-react'
import { motion } from 'motion/react'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { novaEase } from '@/features/motion/motion-tokens'
import { cn } from '@/lib/utils'

const KNOWN_FIELD_TYPES = new Set(['number', 'string', 'bool', 'enum', 'object', 'list'])

export const EXPLORER_INPUT_CLS = 'nova-field h-8 text-xs focus-visible:ring-0'
export const EXPLORER_TEXTAREA_CLS = 'nova-field min-h-[48px] resize-none text-xs focus-visible:ring-0'

export function FieldTypeBadge({ type }: { type: string }) {
  return (
    <Badge
      variant="outline"
      className={cn(
        'h-5 rounded-full border-[var(--nova-border)] px-1.5 text-[10px] font-medium',
        KNOWN_FIELD_TYPES.has(type) ? 'bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]' : 'bg-[var(--nova-surface)] text-[var(--nova-text-faint)]',
      )}
    >
      {type}
    </Badge>
  )
}

export function DetailContentFrame({ children, className }: { children: ReactNode; className?: string }) {
  return <div className={cn('mx-auto w-full max-w-[1120px]', className)}>{children}</div>
}

export function DetailStack({ children, className }: { children: ReactNode; className?: string }) {
  return <div className={cn('space-y-5', className)}>{children}</div>
}

export function DetailResponsiveGrid({ children, className, minWidth = 320 }: { children: ReactNode; className?: string; minWidth?: number }) {
  return (
    <div className={cn('grid gap-5', className)} style={{ gridTemplateColumns: `repeat(auto-fit, minmax(min(100%, ${minWidth}px), 1fr))` }}>
      {children}
    </div>
  )
}

export function DetailAnimatedSection({ children, className = 'space-y-3' }: { children: ReactNode; className?: string }) {
  return (
    <motion.section initial={{ opacity: 0, y: 4 }} animate={{ opacity: 1, y: 0 }} transition={{ duration: 0.2, ease: novaEase }} className={className}>
      {children}
    </motion.section>
  )
}

export function DetailField({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="space-y-1">
      <label className="text-[11px] text-[var(--nova-text-faint)]">{label}</label>
      {children}
    </div>
  )
}

export function DetailSelect({ label, ariaLabel, value, options, onChange, contentClassName = 'nova-panel border text-[var(--nova-text)]' }: {
  label: string
  ariaLabel?: string
  value: string
  options: Array<{ value: string; label: string }>
  onChange: (value: string) => void
  contentClassName?: string
}) {
  return (
    <DetailField label={label}>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger className="nova-field h-8 text-xs focus:ring-0" aria-label={ariaLabel}><SelectValue /></SelectTrigger>
        <SelectContent className={contentClassName}>
          <SelectGroup>
            {options.map((o) => <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>)}
          </SelectGroup>
        </SelectContent>
      </Select>
    </DetailField>
  )
}

export function DetailSectionHeader({ title, badge, onAdd, addLabel }: { title: string; badge?: string | number; onAdd?: () => void; addLabel?: string }) {
  return (
    <div className="flex items-center justify-between">
      <div className="flex items-center gap-2">
        <span className="text-[11px] font-semibold text-[var(--nova-text-faint)]">{title}</span>
        {badge !== undefined && (
          <span className="rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-faint)]">{badge}</span>
        )}
      </div>
      {onAdd && addLabel && (
        <Button type="button" variant="ghost" size="sm" className="h-7 rounded-full px-2.5 text-[11px] text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]" onClick={onAdd}>
          <Plus className="mr-1 h-3.5 w-3.5" />
          {addLabel}
        </Button>
      )}
    </div>
  )
}

export function DetailEmptyHint({ text, compact = false }: { text: string; compact?: boolean }) {
  return (
    <div className={cn('rounded-[12px] border border-dashed border-[var(--nova-border)] bg-[var(--nova-surface)] px-4 text-center text-[11px] text-[var(--nova-text-faint)]', compact ? 'py-4' : 'py-6')}>
      {text}
    </div>
  )
}

export function DetailInlineRow({ icon: Icon, selected, onClick, title, badge, subtitle }: {
  icon: LucideIcon
  selected: boolean
  onClick: () => void
  title: string
  badge?: ReactNode
  subtitle?: string
}) {
  return (
    <motion.div
      layout
      initial={{ opacity: 0, y: -4 }}
      animate={{ opacity: 1, y: 0 }}
      exit={{ opacity: 0, y: -4 }}
      transition={{ duration: 0.15, ease: novaEase }}
      className={cn(
        'group flex min-h-10 cursor-pointer items-center gap-2 rounded-[9px] border px-2.5 py-1.5 transition-colors',
        selected ? 'border-[var(--nova-border)] bg-[var(--nova-active)]' : 'border-transparent bg-transparent hover:bg-[var(--nova-hover)]',
      )}
      onClick={onClick}
    >
      <Icon className={cn('h-3.5 w-3.5 shrink-0', selected ? 'text-[var(--nova-accent)]' : 'text-[var(--nova-text-faint)]')} />
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="truncate text-[12px] font-medium text-[var(--nova-text)]">{title}</span>
          {badge}
        </div>
        {subtitle && <div className="mt-0.5 truncate text-[10px] text-[var(--nova-text-faint)]">{subtitle}</div>}
      </div>
    </motion.div>
  )
}
