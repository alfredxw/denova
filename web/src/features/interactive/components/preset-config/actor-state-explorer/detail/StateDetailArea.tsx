import { ChevronRight, Copy, PanelLeft, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import { getBreadcrumb } from '../build-tree'
import type { ExplorerProps, TreeNode } from '../types'
import { ActorDetailEditor } from './ActorDetailEditor'
import { DetailContentFrame } from './DetailLayout'
import { FieldDetailEditor } from './FieldDetailEditor'
import { PoolDetailEditor } from './PoolDetailEditor'
import { TemplateDetailEditor } from './TemplateDetailEditor'
import { TraitDetailEditor } from './TraitDetailEditor'

export function StateDetailArea({
  attached = false, tree, selectedNode, selectedId, value, onChange, onNodeIdChange, onOpenNavigation, onSelect, onDuplicateNode, onDeleteNode,
}: {
  attached?: boolean
  tree: TreeNode[]
  selectedNode: TreeNode | null
  selectedId: string
  value: ExplorerProps['value']
  onChange: (value: ExplorerProps['value']) => void
  onNodeIdChange: (previousId: string, nextId: string) => void
  onOpenNavigation?: () => void
  onSelect: (id: string) => void
  onDuplicateNode?: (node: TreeNode) => void
  onDeleteNode?: (node: TreeNode) => void
}) {
  const { t } = useTranslation()
  const breadcrumb = selectedNode ? getBreadcrumb(tree, selectedNode.id) : []
  const data = selectedNode?.data

  const detailKey = !data ? 'empty'
    : data.kind === 'template' ? `template:${data.index}`
    : data.kind === 'field' ? `field:${data.templateIndex}:${data.fieldIndex}`
    : data.kind === 'actor' ? `actor:${data.actorIndex}`
    : data.kind === 'pool' ? `pool:${data.poolIndex}`
    : `trait:${data.poolIndex}:${data.traitIndex}`

  const renderDetail = () => {
    if (!selectedNode || !data) {
      return (
        <div className="flex h-64 items-center justify-center text-center">
          <div>
            <div className="text-sm text-[var(--nova-text-muted)]">{t('settingPanel.actorState.explorer.selectTitle')}</div>
            <div className="mt-1 text-xs text-[var(--nova-text-faint)]">{t('settingPanel.actorState.explorer.selectDesc')}</div>
          </div>
        </div>
      )
    }
    const onIdChange = (nextId: string) => onNodeIdChange(selectedNode.id, nextId)
    switch (data.kind) {
      case 'template':
        return <TemplateDetailEditor template={data.template} templateIndex={data.index} selectedId={selectedId} tree={tree} value={value} onChange={onChange} onIdChange={onIdChange} onSelect={onSelect} />
      case 'field':
        return <FieldDetailEditor field={data.field} fieldIndex={data.fieldIndex} template={data.template} templateIndex={data.templateIndex} value={value} onChange={onChange} onIdChange={onIdChange} />
      case 'actor':
        return <ActorDetailEditor actor={data.actor} actorIndex={data.actorIndex} template={data.template} value={value} onChange={onChange} onIdChange={onIdChange} />
      case 'pool':
        return <PoolDetailEditor pool={data.pool} poolIndex={data.poolIndex} selectedId={selectedId} value={value} onChange={onChange} onIdChange={onIdChange} onSelect={onSelect} />
      case 'trait':
        return <TraitDetailEditor trait={data.trait} traitIndex={data.traitIndex} pool={data.pool} poolIndex={data.poolIndex} value={value} onChange={onChange} onIdChange={onIdChange} />
    }
  }

  return (
    <div className={cn('flex h-full min-h-0 flex-col overflow-hidden', attached ? 'rounded-none bg-[var(--nova-bg)]' : 'rounded-[20px] border border-[var(--nova-border)] bg-[var(--nova-surface-2)]')}>
      <div className="flex min-h-10 items-center border-b border-[var(--nova-border)] px-4 py-2">
        {onOpenNavigation && (
          <Button type="button" variant="ghost" size="icon-sm" className="actor-state-navigation-trigger mr-2 rounded-full text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]" onClick={onOpenNavigation} aria-label={t('settingPanel.actorState.explorer.openStructure')}>
            <PanelLeft />
          </Button>
        )}
        {breadcrumb.length > 0 && (
          <nav className="flex flex-1 items-center gap-0.5 text-xs" aria-label={t('settingPanel.actorState.explorer.breadcrumb')}>
            {breadcrumb.map((item, i) => {
              const isLast = i === breadcrumb.length - 1
              return (
                <span key={`${item.id}-${i}`} className="flex items-center gap-0.5">
                  {i > 0 && <ChevronRight className="h-3 w-3 shrink-0 text-[var(--nova-text-faint)]" />}
                  {item.selectable && !isLast ? (
                    <button type="button" className="truncate text-[var(--nova-text-muted)] transition-colors hover:text-[var(--nova-text)]" onClick={() => onSelect(item.id)}>{item.label}</button>
                  ) : (
                    <span className={cn('truncate', isLast ? 'font-medium text-[var(--nova-text)]' : 'text-[var(--nova-text-faint)]')}>{item.label}</span>
                  )}
                </span>
              )
            })}
          </nav>
        )}
        {selectedNode?.selectable && data && (
          <div className="flex items-center gap-1">
            {onDuplicateNode && (
              <Button type="button" variant="ghost" size="icon-sm" className="h-7 w-7 rounded-full text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]" onClick={() => onDuplicateNode(selectedNode)} aria-label={t('settingPanel.presetConfig.copy')}>
                <Copy className="h-3.5 w-3.5" />
              </Button>
            )}
            {onDeleteNode && (
              <Button type="button" variant="ghost" size="icon-sm" className="h-7 w-7 rounded-full text-[var(--nova-text-faint)] hover:bg-[var(--nova-danger-bg)] hover:text-[var(--nova-danger)]" onClick={() => onDeleteNode(selectedNode)} aria-label={t('common.delete')}>
                <Trash2 className="h-3.5 w-3.5" />
              </Button>
            )}
          </div>
        )}
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto" data-testid="actor-state-detail-scroll">
        <div key={detailKey} className="p-4 2xl:p-5">
          <DetailContentFrame>{renderDetail()}</DetailContentFrame>
        </div>
      </div>
    </div>
  )
}
