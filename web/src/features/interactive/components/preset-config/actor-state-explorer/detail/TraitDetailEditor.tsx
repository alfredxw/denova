import { useTranslation } from 'react-i18next'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { parseNumberInput } from '../../utils'
import type { ActorTraitDefinition, ActorTraitPool } from '../../../../types'
import { traitNodeId } from '../build-tree'
import type { ExplorerProps } from '../types'
import { DetailAnimatedSection, DetailField, DetailSectionHeader, DetailStack, EXPLORER_INPUT_CLS, EXPLORER_TEXTAREA_CLS } from './DetailLayout'

export function TraitDetailEditor({ trait, traitIndex, pool, poolIndex, value, onChange, onIdChange }: {
  trait: ActorTraitDefinition
  traitIndex: number
  pool: ActorTraitPool
  poolIndex: number
  value: ExplorerProps['value']
  onChange: (value: ExplorerProps['value']) => void
  onIdChange: (nextId: string) => void
}) {
  const { t } = useTranslation()

  const updateTrait = (patch: Partial<ActorTraitDefinition>) => {
    const pools = [...(value.trait_pools || [])]
    const traits = [...(pools[poolIndex].traits || [])]
    const next = { ...trait, ...patch }
    traits[traitIndex] = next
    pools[poolIndex] = { ...pools[poolIndex], traits }
    const nextNodeId = traitNodeId(pool, next, traitIndex)
    if (nextNodeId !== traitNodeId(pool, trait, traitIndex)) onIdChange(nextNodeId)
    onChange({ ...value, trait_pools: pools })
  }

  return (
    <DetailStack>
      <DetailAnimatedSection>
        <DetailSectionHeader title={t('settingPanel.actorState.explorer.traitInfo')} badge={pool.name || pool.id} />
        <div className="grid gap-3 sm:grid-cols-2">
          <DetailField label="ID">
            <Input className={EXPLORER_INPUT_CLS} value={trait.id || ''} onChange={(e) => updateTrait({ id: e.target.value })} />
          </DetailField>
          <DetailField label={t('settingPanel.field.name')}>
            <Input className={EXPLORER_INPUT_CLS} value={trait.name || ''} onChange={(e) => updateTrait({ name: e.target.value })} placeholder={t('settingPanel.actorState.explorer.traitNamePlaceholder')} />
          </DetailField>
        </div>
        <DetailField label={t('settingPanel.actorState.explorer.weightLabel')}>
          <Input className={EXPLORER_INPUT_CLS} inputMode="decimal" value={trait.weight !== undefined ? String(trait.weight) : ''} onChange={(e) => updateTrait({ weight: parseNumberInput(e.target.value) ?? 1 })} />
        </DetailField>
        <DetailField label={t('settingPanel.actorState.explorer.summary')}>
          <Textarea className={EXPLORER_TEXTAREA_CLS} value={trait.summary || ''} onChange={(e) => updateTrait({ summary: e.target.value })} placeholder={t('settingPanel.actorState.explorer.traitDescriptionPlaceholder')} />
        </DetailField>
      </DetailAnimatedSection>
    </DetailStack>
  )
}
