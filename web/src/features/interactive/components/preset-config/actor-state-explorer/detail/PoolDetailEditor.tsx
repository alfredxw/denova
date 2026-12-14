import { Sparkle } from 'lucide-react'
import { AnimatePresence } from 'motion/react'
import { useTranslation } from 'react-i18next'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { nextPresetId } from '../../utils'
import type { ActorTraitPool } from '../../../../types'
import { poolNodeId, traitNodeId } from '../build-tree'
import type { ExplorerProps } from '../types'
import { DetailAnimatedSection, DetailEmptyHint, DetailField, DetailInlineRow, DetailResponsiveGrid, DetailSectionHeader, EXPLORER_INPUT_CLS } from './DetailLayout'

export function PoolDetailEditor({ pool, poolIndex, selectedId, value, onChange, onIdChange, onSelect }: {
  pool: ActorTraitPool
  poolIndex: number
  selectedId: string
  value: ExplorerProps['value']
  onChange: (value: ExplorerProps['value']) => void
  onIdChange: (nextId: string) => void
  onSelect: (id: string) => void
}) {
  const { t } = useTranslation()
  const traits = pool.traits || []

  const updatePool = (patch: Partial<ActorTraitPool>) => {
    const pools = [...(value.trait_pools || [])]
    const next = { ...pool, ...patch }
    pools[poolIndex] = next
    const templates = patch.id !== undefined && patch.id !== pool.id
      ? (value.templates || []).map((tpl) => ({
          ...tpl,
          trait_rules: (tpl.trait_rules || []).map((r) => (r.pool_id === pool.id ? { ...r, pool_id: next.id } : r)),
        }))
      : value.templates
    const nextNodeId = poolNodeId(next, poolIndex)
    if (nextNodeId !== poolNodeId(pool, poolIndex)) onIdChange(nextNodeId)
    onChange({ ...value, templates, trait_pools: pools })
  }

  return (
    <DetailResponsiveGrid className="items-start">
      <DetailAnimatedSection>
        <DetailSectionHeader title={t('settingPanel.actorState.explorer.poolInfo')} />
        <div className="grid gap-3 sm:grid-cols-2">
          <DetailField label="ID">
            <Input className={EXPLORER_INPUT_CLS} value={pool.id || ''} onChange={(e) => updatePool({ id: e.target.value })} />
          </DetailField>
          <DetailField label={t('settingPanel.field.name')}>
            <Input className={EXPLORER_INPUT_CLS} value={pool.name || ''} onChange={(e) => updatePool({ name: e.target.value })} placeholder={t('settingPanel.actorState.explorer.poolNamePlaceholder')} />
          </DetailField>
        </div>
        <DetailField label={t('common.description')}>
          <Textarea className="nova-field min-h-[64px] resize-none text-xs focus-visible:ring-0" value={pool.description || ''} onChange={(e) => updatePool({ description: e.target.value })} placeholder={t('settingPanel.actorState.explorer.poolDescriptionPlaceholder')} />
        </DetailField>
      </DetailAnimatedSection>

      <div className="space-y-2">
        <DetailSectionHeader
          title={t('settingPanel.actorState.explorer.traits')}
          badge={traits.length}
          onAdd={() => updatePool({ traits: [...traits, { id: nextPresetId('trait'), name: t('settingPanel.actorState.explorer.newTrait', { count: traits.length + 1 }), weight: 1 }] })}
          addLabel={t('settingPanel.actorState.explorer.addTrait')}
        />
        <div className="space-y-1.5">
          <AnimatePresence initial={false}>
            {traits.map((trait, tIndex) => {
              const nodeId = traitNodeId(pool, trait, tIndex)
              return (
                <DetailInlineRow
                  key={trait.id || tIndex}
                  icon={Sparkle}
                  selected={nodeId === selectedId}
                  onClick={() => onSelect(nodeId)}
                  title={trait.name || trait.id || t('settingPanel.actorState.explorer.unnamedTrait')}
                  badge={<span className="rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-faint)]">{t('settingPanel.actorState.explorer.weight', { count: trait.weight ?? 1 })}</span>}
                  subtitle={trait.summary}
                />
              )
            })}
          </AnimatePresence>
          {traits.length === 0 && <DetailEmptyHint text={t('settingPanel.actorState.explorer.emptyPool')} />}
        </div>
      </div>
    </DetailResponsiveGrid>
  )
}
