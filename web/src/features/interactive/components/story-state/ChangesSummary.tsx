import { Sparkle } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/utils'
import type { ActorStateSchemaSnapshot } from '../../types'
import { useActorReferenceNames } from './ledger-fields'
import { changeFieldLabel, classifyStateChange, type ActorStateEntry, type ClassifiedStateChange, type StoryStateChange } from './model'

const MAX_SUMMARY_ITEMS = 4
const trunc = (text: string, max: number) => (text.length > max ? `${text.slice(0, max)}…` : text)

export function ChangesSummary({ changes, actors, schema, standalone = false }: {
  changes: StoryStateChange[]; actors: ActorStateEntry[]; schema?: ActorStateSchemaSnapshot; standalone?: boolean
}) {
  const { t } = useTranslation()
  if (!changes.length) return null
  const items = changes.map((c) => ({ id: c.id, label: changeFieldLabel(c, actors, schema), change: classifyStateChange(c, true) }))
  const visible = items.slice(0, MAX_SUMMARY_ITEMS)
  const hiddenCount = items.length - visible.length
  return (
    <div className="story-state-ledger__summary" data-standalone={standalone || undefined} aria-label={t('storyStage.state.changesTitle', { count: changes.length })}>
      <span className="story-state-ledger__summary-title"><Sparkle aria-hidden="true" className="size-3" />{t('storyStage.state.changesTitle', { count: changes.length })}</span>
      <span className="min-w-0 truncate">
        {visible.map((item, i) => (
          <span key={item.id}>
            {i > 0 ? <span className="text-[var(--nova-text-faint)]"> · </span> : null}
            <span className="text-[var(--nova-text-muted)]">{item.label}</span> <SummaryItemValue change={item.change} />
          </span>
        ))}
        {hiddenCount > 0 ? <span className="text-[var(--nova-text-faint)]"> · {t('storyStage.state.changesMore', { count: hiddenCount })}</span> : null}
      </span>
    </div>
  )
}

function SummaryItemValue({ change }: { change: ClassifiedStateChange }) {
  const { t } = useTranslation()
  const actorNames = useActorReferenceNames()
  if (change.kind === 'delta' && change.delta !== null) {
    return <span className={cn('font-mono tabular-nums', change.tone === 'positive' ? 'text-[var(--story-state-positive)]' : 'text-[var(--story-state-negative)]')}>{change.delta >= 0 ? `+${change.delta}` : change.delta}</span>
  }
  if (change.kind === 'added') return <span className="text-[var(--story-state-positive)]">{change.text ? `+${trunc(actorNames.get(change.text) ?? change.text, 10)}` : t('storyStage.state.change.added')}</span>
  if (change.kind === 'removed') return <span className="text-[var(--story-state-negative)]">{change.text ? `−${trunc(actorNames.get(change.text) ?? change.text, 10)}` : t('storyStage.state.change.removed')}</span>
  if (change.kind === 'archived') return <span className="text-[var(--story-state-negative)]">{t('storyStage.state.change.archived')}</span>
  if (change.kind === 'restored') return <span className="text-[var(--story-state-positive)]">{t('storyStage.state.change.restored')}</span>
  return <span className="text-[var(--nova-text-faint)]">{t(change.kind === 'cleared' ? 'storyStage.state.change.cleared' : 'storyStage.state.change.updated')}</span>
}
