import { useState, type ReactElement, type ReactNode } from 'react'
import { ChevronDown, ChevronRight, type LucideIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { FormField } from '@/components/forms/form-field'
import { FormSectionHeader } from '@/components/forms/form-section-header'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Switch } from '@/components/ui/switch'

export const SectionTitle = ({ icon, title }: { icon: LucideIcon; title: string }) =>
  <FormSectionHeader icon={icon} title={title} />

/** Inheritance is state; resetting it is a separately named, field-specific action. */
function InheritanceStatus({ label, inherited, onReset }: { label: string; inherited: boolean; onReset?: () => void }) {
  const { t } = useTranslation()
  return (
    <span className="inline-flex min-w-0 flex-wrap items-center gap-2 text-xs text-muted-foreground">
      <span>{t(inherited ? 'agents.badge.inherited' : 'agents.badge.customized')}</span>
      {!inherited && onReset && (
        <Button type="button" variant="ghost" size="xs" onClick={onReset} aria-label={t('agents.action.restoreField', { field: label })}>
          {t('agents.action.restoreInheritance')}
        </Button>
      )}
    </span>
  )
}

export function Field({ label, inherited, onReset, children }: { label: string; inherited?: boolean; onReset?: () => void; children: ReactNode }) {
  return (
    <FormField label={label}>
      <div className="flex min-w-0 flex-col gap-2">
        <div className="flex min-w-0 flex-wrap items-center gap-2">{children}</div>
        {inherited !== undefined && <InheritanceStatus label={label} inherited={inherited} onReset={onReset} />}
      </div>
    </FormField>
  )
}

export function ToggleSwitch({ checked, onChange, ariaLabel, statusLabel }: {
  checked: boolean; onChange: (checked: boolean) => void; ariaLabel: string; statusLabel?: string
}) {
  const { t } = useTranslation()
  const label = statusLabel || t(checked ? 'agents.option.on' : 'agents.option.off')
  const dotClass = label === t('agents.option.default') ? 'bg-[var(--nova-text-faint)]' : checked ? 'bg-[var(--nova-success)]' : 'bg-[var(--nova-danger)]'
  return (
    <span className="inline-flex shrink-0 items-center gap-1.5">
      <Switch checked={checked} onCheckedChange={onChange} aria-label={ariaLabel} />
      <span aria-hidden="true" className={`size-1.5 shrink-0 rounded-full ${dotClass}`} />
    </span>
  )
}

export function SwitchWithInheritance({ checked, onChange, ariaLabel, statusLabel, inherited, onReset }: {
  checked: boolean; onChange: (checked: boolean) => void; ariaLabel: string; statusLabel?: string; inherited: boolean; onReset?: () => void
}) {
  return (
    <span className="inline-flex max-w-full flex-wrap items-center gap-2">
      <ToggleSwitch checked={checked} onChange={onChange} ariaLabel={ariaLabel} statusLabel={statusLabel} />
      <InheritanceStatus label={ariaLabel} inherited={inherited} onReset={onReset} />
    </span>
  )
}

export function AgentConfigurationDisclosure({ id, icon: Icon, title, summary, defaultOpen = false, headingLevel = 2, children }: {
  id: string; icon: LucideIcon; title: string; summary: string; defaultOpen?: boolean; headingLevel?: 2 | 3; children: ReactNode
}): ReactNode {
  const Heading = headingLevel === 2 ? 'h2' : 'h3'
  return (
    <Collapsible defaultOpen={defaultOpen} data-agent-configuration-section={id} className="min-w-0 border-b border-[var(--nova-border)] pb-4 last:border-b-0">
      <Heading>
        <CollapsibleTrigger asChild>
          <button type="button" aria-label={title} className="group/configuration flex min-h-11 w-full items-center gap-3 rounded-[var(--nova-radius)] py-2 text-left outline-none transition-colors hover:bg-[var(--nova-hover)] focus-visible:ring-2 focus-visible:ring-ring/50 motion-reduce:transition-none">
            <Icon className="size-4 shrink-0 text-[var(--nova-text-muted)]" />
            <span className="min-w-0 flex-1">
              <span className="block text-sm font-semibold text-[var(--nova-text)]">{title}</span>
              <span className="mt-1 block text-xs font-normal leading-relaxed text-[var(--nova-text-muted)]">{summary}</span>
            </span>
            <ChevronDown aria-hidden="true" className="size-4 shrink-0 text-[var(--nova-text-faint)] transition-transform group-data-[state=open]/configuration:rotate-180 motion-reduce:transition-none" />
          </button>
        </CollapsibleTrigger>
      </Heading>
      <CollapsibleContent className="flex min-w-0 flex-col gap-6 pt-3 [&>section:last-child]:border-b-0 [&>section:last-child]:pb-0">
        {children}
      </CollapsibleContent>
    </Collapsible>
  )
}

export function ReadonlyPromptSourceBlock({ title, source, content = '' }: { title: string; source?: string; content?: string }): ReactElement {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  return (
    <div className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)]">
      <button type="button" onClick={() => setOpen((v) => !v)} className="flex w-full items-center gap-2 px-3 py-2 text-left" aria-expanded={open}>
        {open ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
        <span className="min-w-0 flex-1">
          <span className="block truncate text-[11px] font-medium">{title}</span>
          {source && <span className="block truncate text-[10px] text-[var(--nova-text-faint)]">{source}</span>}
        </span>
        <span className="rounded border border-[var(--nova-border)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-faint)]">{t('agents.prompt.badge.readonly')}</span>
      </button>
      {open && <pre className="max-h-64 overflow-auto whitespace-pre-wrap border-t border-[var(--nova-border)] p-3 text-[11px] leading-5 text-[var(--nova-text-faint)]">{content || '—'}</pre>}
    </div>
  )
}
