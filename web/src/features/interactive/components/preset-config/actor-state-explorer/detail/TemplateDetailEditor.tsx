import { Hash, Layers } from 'lucide-react'
import { AnimatePresence, motion } from 'motion/react'
import { useTranslation } from 'react-i18next'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { cn } from '@/lib/utils'
import type { ActorStateTemplate } from '../../../../types'
import { fieldNodeId, findNode, templateNodeId } from '../build-tree'
import type { ExplorerProps, TreeNode } from '../types'
import { DetailAnimatedSection, DetailEmptyHint, DetailField, DetailInlineRow, DetailResponsiveGrid, DetailSectionHeader, DetailStack, EXPLORER_INPUT_CLS, FieldTypeBadge } from './DetailLayout'

export function TemplateDetailEditor({ template, templateIndex, selectedId, tree, value, onChange, onIdChange, onSelect }: {
  template: ActorStateTemplate
  templateIndex: number
  selectedId: string
  tree: TreeNode[]
  value: ExplorerProps['value']
  onChange: (value: ExplorerProps['value']) => void
  onIdChange: (nextId: string) => void
  onSelect: (id: string) => void
}) {
  const { t } = useTranslation()
  const fields = template.fields || []
  const traitRules = template.trait_rules || []
  const traitPools = value.trait_pools || []

  const updateTemplate = (patch: Partial<ActorStateTemplate>) => {
    const templates = [...(value.templates || [])]
    const next = { ...template, ...patch }
    templates[templateIndex] = next
    if (patch.id === undefined || patch.id === template.id) {
      onChange({ ...value, templates })
      return
    }
    const initial_actors = (value.initial_actors || []).map((a) => (a.template_id === template.id ? { ...a, template_id: next.id } : a))
    onIdChange(templateNodeId(next, templateIndex))
    onChange({ ...value, templates, initial_actors })
  }

  return (
    <DetailStack>
      <DetailAnimatedSection>
        <DetailSectionHeader title={t('settingPanel.actorState.explorer.templateInfo')} />
        <div className="grid gap-3 sm:grid-cols-2">
          <DetailField label="ID">
            <Input className={EXPLORER_INPUT_CLS} value={template.id} onChange={(e) => updateTemplate({ id: e.target.value })} />
          </DetailField>
          <DetailField label={t('settingPanel.field.name')}>
            <Input className={EXPLORER_INPUT_CLS} value={template.name || ''} onChange={(e) => updateTemplate({ name: e.target.value })} placeholder={t('settingPanel.actorState.explorer.templateNamePlaceholder')} />
          </DetailField>
        </div>
        <DetailField label={t('common.description')}>
          <Textarea className="nova-field min-h-[60px] resize-none text-xs focus-visible:ring-0" value={template.description || ''} onChange={(e) => updateTemplate({ description: e.target.value })} placeholder={t('settingPanel.actorState.explorer.templateDescriptionPlaceholder')} />
        </DetailField>
      </DetailAnimatedSection>

      <DetailResponsiveGrid className="items-start">
        <section className="space-y-2">
          <DetailSectionHeader
            title={t('settingPanel.actorState.fields')}
            badge={fields.length}
            onAdd={() => updateTemplate({ fields: [...fields, { name: t('settingPanel.actorState.explorer.newField', { count: fields.length + 1 }), type: 'string' }] })}
            addLabel={t('settingPanel.actorState.addField')}
          />
          <div className="space-y-1.5">
            <AnimatePresence initial={false}>
              {fields.map((field, fIndex) => {
                const nodeId = fieldNodeId(template.id, field, fIndex)
                return (
                  <DetailInlineRow
                    key={fIndex}
                    icon={Hash}
                    selected={Boolean(findNode(tree, nodeId)) && nodeId === selectedId}
                    onClick={() => onSelect(nodeId)}
                    title={field.name || t('settingPanel.actorState.explorer.unnamedField')}
                    badge={<FieldTypeBadge type={field.type} />}
                    subtitle={t('settingPanel.actorState.explorer.nameIsId')}
                  />
                )
              })}
            </AnimatePresence>
            {fields.length === 0 && <DetailEmptyHint text={t('settingPanel.actorState.explorer.emptyTemplateFields')} />}
          </div>
        </section>

        <section className="space-y-2">
          <DetailSectionHeader title={t('settingPanel.actorState.explorer.templateTraitRules')} badge={traitRules.length} />
          <div className="space-y-1.5">
            {traitPools.map((pool) => {
              const rule = traitRules.find((c) => c.pool_id === pool.id)
              return (
                <motion.div layout key={pool.id} className={cn('rounded-[12px] border bg-[var(--nova-surface)] px-3 py-2.5 transition-colors', rule ? 'border-[var(--nova-accent)]/30' : 'border-[var(--nova-border)]')}>
                  <div className="flex items-center gap-2.5">
                    <Layers className={cn('h-3.5 w-3.5 shrink-0', rule ? 'text-[var(--nova-accent)]' : 'text-[var(--nova-text-faint)]')} />
                    <div className="min-w-0 flex-1">
                      <div className="truncate text-[12px] font-medium text-[var(--nova-text)]">{pool.name || pool.id}</div>
                      <div className="truncate font-mono text-[10px] text-[var(--nova-text-faint)]">{pool.id} · {t('settingPanel.actorState.explorer.traitCount', { count: pool.traits?.length || 0 })}</div>
                    </div>
                    <Switch
                      checked={Boolean(rule)}
                      onCheckedChange={(checked) => updateTemplate({ trait_rules: checked ? [...traitRules, { pool_id: pool.id, draw_count: 1 }] : traitRules.filter((r) => r.pool_id !== pool.id) })}
                      aria-label={t('settingPanel.actorState.explorer.togglePoolForTemplate', { pool: pool.name || pool.id })}
                    />
                  </div>
                  {rule && (
                    <div className="mt-2.5 flex items-center justify-between gap-3 border-t border-[var(--nova-border)] pt-2.5">
                      <label className="text-[11px] text-[var(--nova-text-faint)]" htmlFor={`trait-count-${template.id}-${pool.id}`}>
                        {t('settingPanel.actorState.explorer.drawCountForPool')}
                      </label>
                      <Input
                        id={`trait-count-${template.id}-${pool.id}`}
                        type="number"
                        min={1}
                        max={Math.max(1, pool.traits?.length || 1)}
                        className="nova-field h-7 w-20 text-xs focus-visible:ring-0"
                        value={rule.draw_count}
                        onChange={(e) => updateTemplate({ trait_rules: traitRules.map((r) => (r.pool_id === pool.id ? { ...r, draw_count: Math.max(1, Math.floor(Number(e.target.value) || 1)) } : r)) })}
                      />
                    </div>
                  )}
                </motion.div>
              )
            })}
            {traitPools.length === 0 && <DetailEmptyHint text={t('settingPanel.actorState.explorer.emptyTraitLibrary')} />}
          </div>
        </section>
      </DetailResponsiveGrid>
    </DetailStack>
  )
}
