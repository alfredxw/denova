import { createContext, useContext, useMemo, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Progress } from '@/components/ui/progress'
import { cn } from '@/lib/utils'
import { actorName, humanizeStateKey, resolveNumberMeter, type ActorStateEntry, type ClassifiedStateChange, type LedgerFieldItem } from './model'

const BLOCK_CLAMP_LENGTH = 300
const OBJECT_ENTRY_LIMIT = 20
const OBJECT_ARRAY_LIMIT = 8
const MAX_OBJECT_DEPTH = 3

const ActorNamesContext = createContext<ReadonlyMap<string, string>>(new Map())

/** Display references using the same snapshot as the Actor tabs, including archives. */
export function ActorReferenceProvider({ actors, children }: { actors: ActorStateEntry[]; children: ReactNode }) {
  const names = useMemo(() => new Map(actors.map(([id, actor]) => [id, actorName(id, actor)])), [actors])
  return <ActorNamesContext.Provider value={names}>{children}</ActorNamesContext.Provider>
}

export const useActorReferenceNames = () => useContext(ActorNamesContext)

const isRecord = (v: unknown): v is Record<string, unknown> => Boolean(v) && typeof v === 'object' && !Array.isArray(v)
const fmtNum = (v: number) => (Number.isInteger(v) ? String(v) : String(Number(v.toFixed(2))))
const trunc = (text: string, max: number) => (text.length > max ? `${text.slice(0, max)}…` : text)

export function LedgerFieldView({ item }: { item: LedgerFieldItem }) {
  const { label, value, renderer, change } = item
  return (
    <section aria-label={label} data-ledger-field data-renderer={renderer} data-change-tone={change?.tone} className="story-state-ledger__field">
      {renderer === 'stat' ? <StatFieldBody item={item} /> : (
        <>
          <div className="mb-0.5 flex min-w-0 items-baseline justify-between gap-2">
            <h4 className="story-state-ledger__field-label">{label}</h4>
            <FieldChangeChip change={change} />
          </div>
          {renderer === 'inline' ? <InlineFieldBody value={value} /> : null}
          {renderer === 'block' ? <BlockFieldBody value={value} /> : null}
          {renderer === 'list' ? <ListFieldBody value={value} /> : null}
          {renderer === 'object' ? <ObjectFieldBody value={value} /> : null}
        </>
      )}
    </section>
  )
}

function StatFieldBody({ item }: { item: LedgerFieldItem }) {
  const { t } = useTranslation()
  const field = item.field
  const value = typeof item.value === 'number' ? item.value : 0
  const min = field?.min ?? 0, max = item.capacity ?? field?.max ?? 100
  const meter = field ? resolveNumberMeter(field, value, item.capacity) : null
  const signed = meter !== null && meter.tone !== 'standard'
  const valueLabel = item.capacity !== undefined || (meter && !signed) ? `${fmtNum(value)} / ${fmtNum(max)}` : fmtNum(value)
  const ariaLabel = t('storyStage.state.metricProgress', { label: item.label, value: fmtNum(value), min: fmtNum(min), max: fmtNum(max) })

  return (
    <div>
      <div className="mb-1 flex min-w-0 items-baseline justify-between gap-2">
        <h4 className="story-state-ledger__field-label">{item.label}</h4>
        <span className="flex shrink-0 items-baseline gap-1.5">
          <FieldChangeChip change={item.change} />
          <span className="font-mono text-[11px] font-semibold tabular-nums text-[var(--nova-text)]">{valueLabel}</span>
        </span>
      </div>
      {!meter ? null : signed ? (
        <div role="meter" aria-label={ariaLabel} aria-valuemin={min} aria-valuemax={max} aria-valuenow={value} aria-valuetext={valueLabel} className="relative h-1.5 overflow-hidden rounded-full bg-[var(--nova-surface-3)]">
          <span className={cn('absolute inset-y-0 left-0 rounded-full transition-[width] duration-300 motion-reduce:transition-none', meter.tone === 'negative' ? 'bg-[var(--story-state-negative)]' : 'bg-[var(--story-state-positive)]')} style={{ width: `${meter.widthPercent}%` }} aria-hidden="true" />
        </div>
      ) : (
        <Progress value={meter.widthPercent} aria-label={ariaLabel} aria-valuetext={valueLabel} className="story-state-ledger__metric-progress h-1.5" />
      )}
    </div>
  )
}

function InlineFieldBody({ value }: { value: unknown }) {
  const { t } = useTranslation()
  if (value === null || value === undefined || value === '') return <span className="text-xs text-[var(--nova-text-faint)]">—</span>
  if (typeof value === 'boolean') {
    return (
      <span className="inline-flex items-center gap-1.5 text-xs text-[var(--nova-text)]">
        <span className={cn('size-1.5 rounded-full', value ? 'bg-[var(--nova-success)]' : 'bg-[var(--nova-text-faint)]')} />
        {value ? t('common.yes') : t('common.no')}
      </span>
    )
  }
  if (typeof value === 'number') return <span className="font-mono text-xs tabular-nums text-[var(--nova-text)]">{fmtNum(value)}</span>
  return <span className="break-words text-xs leading-5 text-[var(--nova-text)] [overflow-wrap:anywhere]">{String(value)}</span>
}

function BlockFieldBody({ value }: { value: unknown }) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useState(false)
  const text = typeof value === 'string' ? value : value == null ? '' : String(value)
  if (!text.trim()) return <span className="text-xs text-[var(--nova-text-faint)]">—</span>
  return (
    <div>
      <p className={cn('story-state-ledger__block-text', text.length > BLOCK_CLAMP_LENGTH && !expanded && 'story-state-ledger__block-text--clamped')}>{text}</p>
      {text.length > BLOCK_CLAMP_LENGTH ? (
        <button type="button" className="mt-0.5 text-[11px] text-[var(--nova-text-faint)] transition-colors hover:text-[var(--nova-text)]" onClick={() => setExpanded((v) => !v)}>
          {expanded ? t('storyStage.state.collapseField') : t('common.expand')}
        </button>
      ) : null}
    </div>
  )
}

function ListFieldBody({ value }: { value: unknown }) {
  const { t } = useTranslation()
  const actorNames = useActorReferenceNames()
  if (!Array.isArray(value) || !value.length) return <span className="text-xs text-[var(--nova-text-faint)]">{t('directorPanel.stateValue.empty')}</span>
  return (
    <ul className="story-state-ledger__item-list">
      {value.map((item, i) => {
        const displayed = typeof item === 'string' ? actorNames.get(item) ?? item : item
        return <li key={i} className="story-state-ledger__item-row">{displayed === null ? '—' : typeof displayed === 'object' ? JSON.stringify(displayed) : String(displayed)}</li>
      })}
    </ul>
  )
}

function ObjectFieldBody({ value }: { value: unknown }) {
  const { t } = useTranslation()
  if (Array.isArray(value)) {
    const items = value.filter(isRecord)
    if (!items.length) return <span className="text-xs text-[var(--nova-text-faint)]">{t('directorPanel.stateValue.empty')}</span>
    return <div className="flex flex-col gap-2">{items.slice(0, OBJECT_ARRAY_LIMIT).map((item, i) => <NestedObjectList key={i} value={item} depth={0} />)}</div>
  }
  if (!isRecord(value) || !Object.keys(value).length) return <span className="text-xs text-[var(--nova-text-faint)]">{t('directorPanel.stateValue.empty')}</span>
  return <NestedObjectList value={value} depth={0} />
}

function ObjectValue({ value, depth = 0 }: { value: unknown; depth?: number }) {
  const actorNames = useActorReferenceNames()
  if (value === null || value === undefined || value === '') return <span className="text-[var(--nova-text-faint)]">—</span>
  if (typeof value === 'boolean') return <span>{value ? '✓' : '—'}</span>
  if (typeof value === 'number') return <span className="font-mono tabular-nums">{fmtNum(value)}</span>
  if (typeof value === 'string') return <span className="break-words [overflow-wrap:anywhere]">{actorNames.get(value) ?? value}</span>
  if (Array.isArray(value)) {
    if (!value.length) return <span className="text-[var(--nova-text-faint)]">—</span>
    return (
      <ul className="story-state-ledger__object-value-list">
        {value.slice(0, OBJECT_ARRAY_LIMIT).map((item, i) => <li key={i} className="story-state-ledger__object-value-item"><ObjectValue value={item} depth={depth + 1} /></li>)}
      </ul>
    )
  }
  if (isRecord(value)) return depth >= MAX_OBJECT_DEPTH ? <span className="text-[var(--nova-text-faint)]">…</span> : <NestedObjectList value={value} depth={depth} />
  return <span>{String(value)}</span>
}

function NestedObjectList({ value, depth }: { value: Record<string, unknown>; depth: number }) {
  const actorNames = useActorReferenceNames()
  const entries = Object.entries(value).filter(([, item]) => item !== undefined)
  if (!entries.length) return <span className="text-[var(--nova-text-faint)]">—</span>
  return (
    <ul className={cn('story-state-ledger__nested-object-list', depth > 0 && 'story-state-ledger__nested-object-list--nested')} data-depth={depth}>
      {entries.slice(0, OBJECT_ENTRY_LIMIT).map(([key, item]) => (
        <li key={key} className={cn('story-state-ledger__nested-object-item', (Array.isArray(item) || isRecord(item)) && 'story-state-ledger__nested-object-item--branch')}>
          <span className="story-state-ledger__nested-object-key">{actorNames.get(key) ?? humanizeStateKey(key)}:</span>
          <div className="story-state-ledger__nested-object-value"><ObjectValue value={item} depth={depth + 1} /></div>
        </li>
      ))}
    </ul>
  )
}

function FieldChangeChip({ change }: { change: ClassifiedStateChange | null }) {
  const { t } = useTranslation()
  const actorNames = useActorReferenceNames()
  if (!change) return null
  if (change.kind === 'delta' && change.delta !== null) {
    return <span className={cn('story-state-ledger__change-chip', `story-state-ledger__change-chip--${change.tone}`)}>{change.delta >= 0 ? `+${fmtNum(change.delta)}` : fmtNum(change.delta)}</span>
  }
  if (change.kind === 'added' || change.kind === 'removed') {
    const text = change.text ? trunc(actorNames.get(change.text) ?? change.text, 16) : t('storyStage.state.change.oneItem')
    return <span className={cn('story-state-ledger__change-chip', `story-state-ledger__change-chip--${change.tone}`)}>{change.kind === 'added' ? '+' : '−'}{text}</span>
  }
  return change.kind === 'cleared' ? <span className="story-state-ledger__change-chip story-state-ledger__change-chip--neutral">{t('storyStage.state.change.cleared')}</span> : null
}
