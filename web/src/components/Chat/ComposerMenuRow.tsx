import type { ComponentProps, ReactNode } from 'react'
import { Check, Loader2, type LucideIcon } from 'lucide-react'
import { DropdownMenuCheckboxItem, DropdownMenuGroup, DropdownMenuItem, DropdownMenuSub, DropdownMenuSubContent, DropdownMenuSubTrigger } from '@/components/ui/dropdown-menu'
import { cn } from '@/lib/utils'

interface ComposerMenuRowContentProps { icon: LucideIcon; iconClassName?: string; label: ReactNode; detail?: ReactNode; detailTone?: 'muted' | 'faint' }
export interface PersistedSettingsMenuOption { id: string; label: string; meta?: string }

const ROW_CLS = 'grid min-h-8 cursor-pointer grid-cols-[1.25rem_minmax(0,1fr)_minmax(0,auto)_1rem] items-center gap-x-2 px-2 py-1 text-sm [&>svg:first-of-type]:justify-self-center'

const RowContent = ({ icon: Icon, iconClassName, label, detail, detailTone = 'muted' }: ComposerMenuRowContentProps) => (
  <>
    <Icon aria-hidden className={iconClassName} />
    <span className="min-w-0 truncate">{label}</span>
    {detail !== undefined && <span className={cn('max-w-36 justify-self-end truncate text-xs font-normal', detailTone === 'faint' ? 'text-[var(--nova-text-faint)]' : 'text-muted-foreground')}>{detail}</span>}
  </>
)

export const ComposerMenuItem = ({ icon, iconClassName, label, detail, detailTone, className, ...props }: ComposerMenuRowContentProps & Omit<ComponentProps<typeof DropdownMenuItem>, 'children'>) => (
  <DropdownMenuItem className={cn(ROW_CLS, className)} {...props}><RowContent icon={icon} iconClassName={iconClassName} label={label} detail={detail} detailTone={detailTone} /></DropdownMenuItem>
)

export const ComposerMenuCheckboxItem = ({ icon, iconClassName, label, detail, detailTone, className, ...props }: ComposerMenuRowContentProps & Omit<ComponentProps<typeof DropdownMenuCheckboxItem>, 'children'>) => (
  <DropdownMenuCheckboxItem className={cn(ROW_CLS, 'pr-2 [&_[data-slot=dropdown-menu-checkbox-item-indicator]]:static [&_[data-slot=dropdown-menu-checkbox-item-indicator]]:col-start-4 [&_[data-slot=dropdown-menu-checkbox-item-indicator]]:row-start-1 [&_[data-slot=dropdown-menu-checkbox-item-indicator]]:place-self-center', className)} {...props}>
    <RowContent icon={icon} iconClassName={iconClassName} label={label} detail={detail} detailTone={detailTone} />
  </DropdownMenuCheckboxItem>
)

export const ComposerMenuSubTrigger = ({ icon, iconClassName, label, detail, detailTone, className, ...props }: ComposerMenuRowContentProps & Omit<ComponentProps<typeof DropdownMenuSubTrigger>, 'children'>) => (
  <DropdownMenuSubTrigger className={cn(ROW_CLS, '[&>svg:last-child]:col-start-4 [&>svg:last-child]:row-start-1 [&>svg:last-child]:ml-0 [&>svg:last-child]:justify-self-center', className)} {...props}>
    <RowContent icon={icon} iconClassName={iconClassName} label={label} detail={detail} detailTone={detailTone} />
  </DropdownMenuSubTrigger>
)

export const ComposerMenuShortcut = ({ children }: { children: ReactNode }) => (
  <kbd className="rounded border border-border bg-muted px-1.5 py-0.5 font-mono text-[10px] leading-none text-muted-foreground">{children}</kbd>
)

export function PersistedSettingsMenuSub({ icon: Icon, label, currentLabel, value, options, saving = false, disabled = false, emptyLabel, onValueChange }: {
  icon: LucideIcon; label: string; currentLabel: string; value: string; options: PersistedSettingsMenuOption[]
  saving?: boolean; disabled?: boolean; emptyLabel?: string; onValueChange: (value: string) => void | Promise<unknown>
}) {
  return (
    <DropdownMenuGroup>
      <DropdownMenuSub>
        <ComposerMenuSubTrigger icon={Icon} label={label} detail={currentLabel} disabled={disabled || saving} aria-label={label} />
        <DropdownMenuSubContent className="w-72 max-w-[calc(100vw-1rem)] border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-2 text-xs text-[var(--nova-text)] max-[700px]:[translate:calc(-100%+0.5rem)_0]">
          <DropdownMenuGroup>
            {options.map((opt) => {
              const selected = opt.id === value
              return (
                <DropdownMenuItem key={opt.id} disabled={saving} onSelect={(e) => { e.preventDefault(); void onValueChange(opt.id) }}>
                  {saving && selected ? <Loader2 className="animate-spin" /> : <Check className={cn(selected ? 'opacity-100' : 'opacity-0')} />}
                  <span className="min-w-0 flex-1 truncate">{opt.label}</span>
                  {opt.meta && <span className="text-[10px] text-muted-foreground">{opt.meta}</span>}
                </DropdownMenuItem>
              )
            })}
            {!options.length && emptyLabel && <DropdownMenuItem disabled>{emptyLabel}</DropdownMenuItem>}
          </DropdownMenuGroup>
        </DropdownMenuSubContent>
      </DropdownMenuSub>
    </DropdownMenuGroup>
  )
}
