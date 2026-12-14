import { cloneElement, createContext, isValidElement, useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { ChevronRight, Eye, EyeOff, KeyRound } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { SettingsFieldRow } from '@/components/forms/settings-field-row'
import { Badge } from '@/components/ui/badge'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { InputGroup, InputGroupAddon, InputGroupButton, InputGroupInput } from '@/components/ui/input-group'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { cn } from '@/lib/utils'
import type { SettingsFieldRequest } from './settings-sections'

export const SettingsPageVisibility = createContext(true)
export const FIELD_INHERIT_VALUE = '__inherit__'
export const ROW_CLS = 'nova-settings-row rounded-md border-0 bg-transparent px-2 py-1.5'
const INPUT_CLS = 'nova-field min-h-7 flex-1 rounded-[var(--nova-radius)] border px-2.5 py-1.5 outline-none placeholder:text-[var(--nova-text-faint)] focus:border-[var(--nova-field-focus-border)] focus:bg-[var(--nova-surface-3)]'

export interface SelectOption { value: string; label: string; disabled?: boolean }
export interface KeyedOption { readonly value: string; readonly labelKey: string }

/** Shared Select wrapper preserving panel styling and accessibility attributes across settings editors. */
export const SelectBox = ({ id, value, onValueChange, options, disabled, size = 'sm', ariaLabel, ariaDescribedBy, ariaInvalid, triggerClassName, contentClassName }: {
  id?: string; value: string; onValueChange: (v: string) => void; options: readonly SelectOption[]
  disabled?: boolean; size?: 'sm' | 'default'; ariaLabel?: string; ariaDescribedBy?: string; ariaInvalid?: boolean; triggerClassName?: string; contentClassName?: string
}) => (
  <Select value={value} disabled={disabled} onValueChange={onValueChange}>
    <SelectTrigger id={id} size={size} className={cn('w-full', triggerClassName)} aria-label={ariaLabel} aria-describedby={ariaDescribedBy} aria-invalid={ariaInvalid}><SelectValue /></SelectTrigger>
    <SelectContent className={cn('nova-panel border text-[var(--nova-text)]', contentClassName)}>
      <SelectGroup>{options.map(o => <SelectItem key={o.value} value={o.value} disabled={o.disabled}>{o.label}</SelectItem>)}</SelectGroup>
    </SelectContent>
  </Select>
)

export function FieldRow({ label, description, children }: { label: string; description?: string; children: ReactNode }) {
  const fallbackId = useId(), controlId = (isValidElement<{ id?: string }>(children) ? children.props.id : undefined) || fallbackId
  return <SettingsFieldRow title={label} description={description} htmlFor={controlId} className={ROW_CLS} contentClassName="sm:w-44 sm:flex-none" controlClassName="flex-1">{isValidElement<{ id?: string }>(children) ? cloneElement(children, { id: controlId }) : children}</SettingsFieldRow>
}

export const Text = ({ label, value, placeholder, type = 'text', disabled, onChange }: { label: string; value?: string; placeholder?: string; type?: string; disabled?: boolean; onChange: (v: string) => void }) =>
  <FieldRow label={label}><input type={type} value={value ?? ''} placeholder={placeholder} disabled={disabled} onChange={e => onChange(e.target.value)} className={`${INPUT_CLS} disabled:opacity-50`} /></FieldRow>

export const Num = ({ label, value, placeholder, step = 1, min, max, onChange }: { label: string; value: number | null; placeholder?: string; step?: number; min?: number; max?: number; onChange: (v: number | null) => void }) =>
  <FieldRow label={label}><input type="number" step={step} min={min} max={max} value={value ?? ''} placeholder={placeholder} onChange={e => onChange(e.target.value === '' ? null : Number(e.target.value))} className={INPUT_CLS} /></FieldRow>

export function InheritedSelect({ label, description, value, inheritedLabel, options, ariaLabel, onChange }: {
  label: string; description?: string; value: string; inheritedLabel: string; options: readonly KeyedOption[]; ariaLabel?: string; onChange: (v: string) => void
}) {
  const { t } = useTranslation()
  return (
    <FieldRow label={label} description={description}>
      <SelectBox value={value || FIELD_INHERIT_VALUE} ariaLabel={ariaLabel} onValueChange={v => onChange(v === FIELD_INHERIT_VALUE ? '' : v)}
        options={[{ value: FIELD_INHERIT_VALUE, label: t('common.defaultValue', { value: inheritedLabel }) }, ...options.map(o => ({ value: o.value, label: t(o.labelKey) }))]} />
    </FieldRow>
  )
}

export const ProfileField = ({ label, className, children }: { label: string; className?: string; children: ReactNode }) =>
  <label className={cn('flex min-w-0 flex-col gap-1', className)}><span className="text-[11px] leading-none text-[var(--nova-text-faint)]">{label}</span>{children}</label>

export function ApiKeyInput({ label, value, placeholder, onChange }: { label: string; value: string; placeholder: string; onChange: (value: string) => void }) {
  const { t } = useTranslation(), [visible, setVisible] = useState(false)
  return (
    <InputGroup className="nova-field">
      <InputGroupAddon className="pl-2 pr-0"><KeyRound className="size-3.5" aria-hidden="true" /></InputGroupAddon>
      <InputGroupInput type={visible ? 'text' : 'password'} value={value} placeholder={placeholder} aria-label={label} autoComplete="off" autoCapitalize="none" spellCheck={false} className="font-mono text-xs" onChange={e => onChange(e.target.value)} />
      <InputGroupAddon align="inline-end" className="pr-1">
        <InputGroupButton type="button" size="icon-xs" aria-label={t(visible ? 'settings.apiKey.hide' : 'settings.apiKey.show')} aria-pressed={visible} className="text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]" onClick={() => setVisible(v => !v)}>
          {visible ? <EyeOff className="size-3.5" aria-hidden="true" /> : <Eye className="size-3.5" aria-hidden="true" />}
        </InputGroupButton>
      </InputGroupAddon>
    </InputGroup>
  )
}

export function SettingsDisclosureCard({ level, badge, title, subtitle, defaultOpen, revealRequest, actions, children }: {
  level: 'connection' | 'model'; badge: string; title: string; subtitle: string; defaultOpen: boolean; revealRequest?: SettingsFieldRequest; actions?: ReactNode; children: ReactNode
}) {
  const isConn = level === 'connection', [open, setOpen] = useState(defaultOpen || Boolean(revealRequest))
  useLayoutEffect(() => { if (revealRequest) setOpen(true) }, [revealRequest])
  return (
    <Collapsible open={open} onOpenChange={setOpen} data-settings-level={level}
      className={cn('overflow-hidden border bg-[var(--nova-surface-2)]', isConn ? 'rounded-[var(--nova-radius)] border-[var(--nova-border)]' : 'rounded-md border-[var(--nova-border-soft)]')}>
      <div className="flex min-w-0 items-stretch transition-colors hover:bg-[var(--nova-hover)]">
        <CollapsibleTrigger asChild>
          <button type="button" className={cn('group/disclosure-trigger flex min-w-0 flex-1 items-center text-left outline-none focus-visible:ring-2 focus-visible:ring-ring/50', isConn ? 'gap-2.5 rounded-l-[var(--nova-radius)] px-3 py-2.5' : 'gap-2 rounded-l-md px-2.5 py-2')}>
            <ChevronRight className="size-4 shrink-0 text-[var(--nova-text-faint)] transition-transform group-data-[state=open]/disclosure-trigger:rotate-90" aria-hidden="true" />
            <Badge variant={isConn ? 'secondary' : 'outline'} className="shrink-0">{badge}</Badge>
            <span className="min-w-0 flex-1">
              <span className={cn('block truncate text-xs text-[var(--nova-text)]', isConn ? 'font-semibold' : 'font-medium')}>{title}</span>
              <span className="block truncate text-[11px] text-[var(--nova-text-faint)]">{subtitle}</span>
            </span>
          </button>
        </CollapsibleTrigger>
        {actions && <div className="flex shrink-0 items-center px-1.5">{actions}</div>}
      </div>
      <CollapsibleContent className={cn('border-t bg-[var(--nova-surface)]', isConn ? 'border-[var(--nova-border)]' : 'border-[var(--nova-border-soft)]')}>{children}</CollapsibleContent>
    </Collapsible>
  )
}

/** Manages one in-flight AbortController that resets when dependencies change or on unmount. */
export function useAbortableRequest(resetKey: string, onReset?: () => void) {
  const ref = useRef<AbortController | null>(null), onResetRef = useRef(onReset)
  onResetRef.current = onReset
  useEffect(() => { ref.current?.abort(); ref.current = null; onResetRef.current?.() }, [resetKey])
  useEffect(() => () => ref.current?.abort(), [])
  return {
    start: () => { ref.current?.abort(); return (ref.current = new AbortController()) },
    abort: () => { ref.current?.abort(); ref.current = null },
    clearIfCurrent: (c: AbortController) => { if (ref.current === c) { ref.current = null; return true } return false },
  }
}
