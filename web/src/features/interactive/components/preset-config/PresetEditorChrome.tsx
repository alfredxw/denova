import { useId, type ReactNode } from 'react'
import { Layers3 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { EmptyState } from '@/components/common/EmptyState'
import { Field, FieldError, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { cn } from '@/lib/utils'

/** Shared control styles for interactive preset editors. */
export const presetInputClassName = 'nova-field h-8 text-xs focus-visible:ring-0'
export const presetSelectClassName = 'nova-field h-8 w-full text-xs focus:ring-0'
export const presetIconActionClassName = 'nova-nav-item rounded-[10px] border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)] transition-colors hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'
export const presetActionButtonClassName = 'nova-nav-item gap-1.5 rounded-[10px] border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)] transition-colors hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'
export const presetFieldGridClassName = 'grid grid-cols-[repeat(auto-fit,minmax(min(100%,14rem),1fr))] gap-3'
export const presetNestedEditorShellClassName = 'grid min-h-0 grid-cols-[repeat(auto-fit,minmax(min(100%,16rem),1fr))] gap-2'
export const presetDetailScrollPaneClassName = 'min-w-0 overflow-hidden rounded-[14px] bg-[var(--nova-surface)] p-3'

export function presetStatusLabel(item: { custom?: boolean; builtin_overridden?: boolean }, t: (key: string) => string) {
  if (item.custom) return t('settingPanel.custom')
  if (item.builtin_overridden) return t('settingPanel.builtInOverridden')
  return t('settingPanel.builtIn')
}

export function PresetEmptyState({ title, description, action }: { title: string; description: string; action?: ReactNode }) {
  return (
    <EmptyState
      icon={Layers3}
      title={title}
      description={description}
      variant="dashed"
      content={action}
      className="m-5 min-h-48 w-auto flex-1 self-stretch bg-[var(--nova-surface)] sm:m-8"
    />
  )
}

export function PresetField({ label, children, htmlFor, error, errorId, className }: {
  label: ReactNode
  children: ReactNode
  htmlFor?: string
  error?: ReactNode
  errorId?: string
  className?: string
}) {
  return (
    <Field data-invalid={Boolean(error)} className={cn('min-w-0 gap-1.5 text-xs', className)}>
      {htmlFor ? (
        <>
          <FieldLabel htmlFor={htmlFor} className="min-w-0 truncate font-normal text-[11px] text-[var(--nova-text-faint)]">{label}</FieldLabel>
          {children}
        </>
      ) : (
        <FieldLabel className="grid w-full min-w-0 gap-1.5 font-normal text-[var(--nova-text-muted)]">
          <span className="truncate text-[11px] text-[var(--nova-text-faint)]">{label}</span>
          {children}
        </FieldLabel>
      )}
      {error && <FieldError id={errorId} className="text-[11px]">{error}</FieldError>}
    </Field>
  )
}

const controlClassName = `${presetInputClassName} min-w-0 shadow-none`

/** Shared resource identity editor used by every preset module. */
export function PresetMetadataPanel({
  name, description, status, onNameChange, onDescriptionChange, hint,
}: {
  name: string
  description: string
  status: string
  onNameChange: (value: string) => void
  onDescriptionChange: (value: string) => void
  hint?: string
}) {
  const { t } = useTranslation()
  const nameId = useId()
  const descriptionId = useId()

  return (
    <section className="preset-metadata-shell shrink-0" data-testid="preset-metadata">
      <div className="preset-metadata-grid">
        <PresetField className="preset-metadata-name" label={t('settingPanel.field.name')} htmlFor={nameId}>
          <Input id={nameId} className={controlClassName} value={name} onChange={(e) => onNameChange(e.target.value)} />
        </PresetField>
        <PresetField className="preset-metadata-description" label={t('settingPanel.field.description')} htmlFor={descriptionId}>
          <Input id={descriptionId} className={controlClassName} value={description} onChange={(e) => onDescriptionChange(e.target.value)} placeholder={t('settingPanel.placeholder.description')} />
        </PresetField>
        <div className="preset-metadata-status grid min-w-0 gap-1.5">
          <span className="preset-field-label">{t('settingPanel.presetConfig.status')}</span>
          <span className="preset-status-badge">
            <span className="preset-status-dot" aria-hidden="true" />
            <span className="truncate">{status}</span>
          </span>
        </div>
      </div>
      {hint && <p className="preset-metadata-hint">{hint}</p>}
    </section>
  )
}

/** Metadata plus content shell shared by event, rule and actor-state modules. */
export function PresetModuleEditorShell<T extends { name: string; description: string; custom: boolean; builtin_overridden?: boolean }>({
  draft, setDraft, contentClassName = 'grid min-h-0 flex-1 gap-4 overflow-y-auto p-3 sm:p-4', children,
}: {
  draft: T
  setDraft: (draft: T | null) => void
  contentClassName?: string
  children: ReactNode
}) {
  const { t } = useTranslation()
  return (
    <div className="preset-module-editor flex min-h-0 flex-1 flex-col overflow-hidden">
      <PresetMetadataPanel
        name={draft.name}
        description={draft.description}
        status={presetStatusLabel(draft, t)}
        hint={t(draft.custom ? 'settingPanel.storyDirector.customEditable' : 'settingPanel.storyDirector.builtInEditHint')}
        onNameChange={(name) => setDraft({ ...draft, name })}
        onDescriptionChange={(description) => setDraft({ ...draft, description })}
      />
      <div className={contentClassName}>{children}</div>
    </div>
  )
}
