import type { KeyboardEvent } from 'react'
import { ChevronDown, ChevronRight, Database, FileSpreadsheet, Hash, Layers, Plus, Sparkle, User, Users, X, type LucideIcon } from 'lucide-react'
import { AnimatePresence, motion } from 'motion/react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { ScrollArea } from '@/components/ui/scroll-area'
import { novaEase } from '@/features/motion/motion-tokens'
import { cn } from '@/lib/utils'
import type { TreeNode, TreeNodeKind } from '../types'

const GROUP_KINDS = new Set<TreeNodeKind>(['group', 'field-group', 'actors-group', 'trait-library'])
const KIND_ICONS: Record<TreeNodeKind, LucideIcon> = {
  group: Database,
  template: FileSpreadsheet,
  'field-group': Layers,
  field: Hash,
  'actors-group': Users,
  actor: User,
  'trait-library': Layers,
  pool: Layers,
  trait: Sparkle,
}

export interface TreeAddActions {
  onAddTemplate?: () => void
  onAddField?: (templateId: string) => void
  onAddActor?: (templateId: string) => void
  onAddPool?: () => void
  onAddTrait?: (poolId: string) => void
}

interface StateTreeNavigatorProps extends TreeAddActions {
  attached?: boolean
  tree: TreeNode[]
  selectedId: string
  expandedIds: Set<string>
  onSelect: (id: string) => void
  onKeyboardSelect?: (id: string) => void
  onClose?: () => void
  onToggleExpanded: (id: string) => void
}

export function StateTreeNavigator({
  attached = false, tree, selectedId, expandedIds, onSelect, onKeyboardSelect = onSelect, onClose, onToggleExpanded,
  onAddTemplate, onAddField, onAddActor, onAddPool, onAddTrait,
}: StateTreeNavigatorProps) {
  const { t } = useTranslation()
  const actions: TreeAddActions = { onAddTemplate, onAddField, onAddActor, onAddPool, onAddTrait }

  return (
    <aside className={cn(
      'flex h-full min-h-0 flex-col overflow-hidden',
      attached
        ? 'rounded-none border-r border-[var(--nova-border)] bg-[var(--nova-surface)]'
        : 'rounded-[20px] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] shadow-[inset_0_1px_0_rgba(255,255,255,0.05)]',
    )}>
      <div className="flex min-h-10 items-center justify-between gap-2 border-b border-[var(--nova-border)] px-3 py-2">
        <span className="truncate text-xs font-semibold text-[var(--nova-text)]">{t('settingPanel.actorState.explorer.structure')}</span>
        {onClose && (
          <Button type="button" variant="ghost" size="icon-sm" className="actor-state-navigation-close size-8 rounded-full" onClick={onClose} aria-label={t('settingPanel.actorState.explorer.closeStructure')}>
            <X />
          </Button>
        )}
      </div>
      <ScrollArea className="actor-state-tree-scroll min-h-0 flex-1 overflow-hidden" data-testid="actor-state-tree-scroll">
        <div
          role="tree"
          aria-label={t('settingPanel.actorState.explorer.structure')}
          aria-orientation="vertical"
          className="w-full min-w-0 max-w-full overflow-hidden p-1.5 pr-2"
          onKeyDown={(e) => handleTreeArrowKey(e, onKeyboardSelect)}
        >
          {tree.map((node) => (
            <StateTreeNode key={node.id} node={node} selectedId={selectedId} expandedIds={expandedIds} indentLevel={0} onSelect={onSelect} onToggleExpanded={onToggleExpanded} actions={actions} />
          ))}
        </div>
      </ScrollArea>
    </aside>
  )
}

function StateTreeNode({ node, selectedId, expandedIds, indentLevel, onSelect, onToggleExpanded, actions }: {
  node: TreeNode
  selectedId: string
  expandedIds: Set<string>
  indentLevel: number
  onSelect: (id: string) => void
  onToggleExpanded: (id: string) => void
  actions: TreeAddActions
}) {
  const { t } = useTranslation()
  const expanded = expandedIds.has(node.id)
  const childrenId = `${node.id}-children`

  if (GROUP_KINDS.has(node.kind)) {
    const addHandler = node.kind === 'group' ? actions.onAddTemplate
      : node.kind === 'trait-library' ? actions.onAddPool
      : node.kind === 'actors-group' && actions.onAddActor ? () => actions.onAddActor!('')
      : undefined
    const addLabel = node.kind === 'group' ? t('settingPanel.actorState.addTemplate')
      : node.kind === 'trait-library' ? t('settingPanel.actorState.explorer.addPool')
      : node.kind === 'actors-group' ? t('settingPanel.actorState.addInitialActor')
      : t('settingPanel.actorState.explorer.addChild')

    return (
      <div role="none" className="mt-0.5 min-w-0 max-w-full overflow-hidden">
        <div role="treeitem" aria-label={node.label} aria-expanded={expanded} aria-level={indentLevel + 1} className="min-w-0 max-w-full overflow-hidden">
          <div className="group flex min-h-8 w-full min-w-0 max-w-full items-center gap-1 overflow-hidden rounded-[8px] pr-1.5 transition-colors duration-150 hover:bg-[var(--nova-hover)] focus-within:bg-[var(--nova-hover)]" style={{ paddingLeft: 2 }}>
            <button
              type="button"
              className="flex size-6 shrink-0 items-center justify-center rounded-[6px] text-[var(--nova-text-faint)] transition-colors hover:bg-[var(--nova-surface)] hover:text-[var(--nova-text)] focus-visible:text-[var(--nova-text)]"
              onClick={() => onToggleExpanded(node.id)}
              aria-label={expanded ? t('settingPanel.actorState.explorer.collapse') : t('settingPanel.actorState.explorer.expand')}
              aria-expanded={expanded}
              aria-controls={childrenId}
            >
              <AnimatePresence mode="wait" initial={false}>
                <motion.span
                  key={expanded ? 'expanded' : 'collapsed'}
                  initial={{ rotate: expanded ? -90 : 90, opacity: 0 }}
                  animate={{ rotate: 0, opacity: 1 }}
                  exit={{ rotate: expanded ? -90 : 90, opacity: 0 }}
                  transition={{ duration: 0.15, ease: novaEase }}
                >
                  {expanded ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
                </motion.span>
              </AnimatePresence>
            </button>
            <span className="min-w-0 flex-1 truncate py-1 text-[11px] font-semibold text-[var(--nova-text-faint)]">{node.label}</span>
            {node.badge && <span className="rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface)] px-1.5 py-0.5 text-[10px] leading-none text-[var(--nova-text-faint)]">{node.badge}</span>}
            {addHandler && (
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                className="ml-1 size-6 shrink-0 rounded-[6px] text-[var(--nova-text-faint)] opacity-0 transition-opacity duration-150 hover:bg-[var(--nova-surface)] hover:text-[var(--nova-text)] group-hover:opacity-100 group-focus-within:opacity-100 focus-visible:opacity-100 [@media(pointer:coarse)]:opacity-100"
                onClick={(e) => { e.stopPropagation(); addHandler() }}
                aria-label={addLabel}
              >
                <Plus className="h-3.5 w-3.5" />
              </Button>
            )}
          </div>
          <AnimatePresence initial={false}>
            {expanded && (
              <motion.div id={childrenId} role="group" initial={{ height: 0, opacity: 0 }} animate={{ height: 'auto', opacity: 1 }} exit={{ height: 0, opacity: 0 }} transition={{ duration: 0.2, ease: novaEase }} className="min-w-0 max-w-full overflow-hidden">
                <div className="state-tree-branch mt-px min-w-0 max-w-full overflow-hidden">
                  {node.children.map((child) => (
                    <StateTreeNode key={child.id} node={child} selectedId={selectedId} expandedIds={expandedIds} indentLevel={indentLevel + 1} onSelect={onSelect} onToggleExpanded={onToggleExpanded} actions={actions} />
                  ))}
                </div>
              </motion.div>
            )}
          </AnimatePresence>
        </div>
      </div>
    )
  }

  const isSelected = node.id === selectedId
  const hasChildren = node.children.length > 0
  const Icon = KIND_ICONS[node.kind] || FileSpreadsheet
  const addHandler = node.kind === 'template' && actions.onAddField
    ? () => actions.onAddField!(node.data?.kind === 'template' ? node.data.template.id : '')
    : node.kind === 'pool' && actions.onAddTrait
      ? () => actions.onAddTrait!(node.data?.kind === 'pool' ? node.data.pool.id || '' : '')
      : undefined

  return (
    <div role="treeitem" data-node-id={node.id} aria-label={node.label} aria-selected={isSelected} aria-expanded={hasChildren ? expanded : undefined} aria-level={indentLevel + 1} tabIndex={isSelected ? 0 : -1} className="relative min-w-0 max-w-full overflow-hidden">
      <div
        className={cn(
          'group flex min-h-8 w-full min-w-0 max-w-full items-center gap-1 overflow-hidden rounded-[8px] pr-1.5 transition-colors duration-150 focus-within:bg-[var(--nova-hover)]',
          isSelected ? 'bg-[var(--nova-active)] text-[var(--nova-text)] shadow-[inset_0_0_0_1px_var(--nova-border)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]',
        )}
        style={{ paddingLeft: 2 }}
      >
        {hasChildren && (
          <button
            type="button"
            className="flex size-6 shrink-0 items-center justify-center rounded-[6px] text-[var(--nova-text-faint)] transition-colors hover:bg-[var(--nova-surface)] hover:text-[var(--nova-text)] focus-visible:text-[var(--nova-text)]"
            onClick={(e) => { e.stopPropagation(); onToggleExpanded(node.id) }}
            aria-label={expanded ? t('settingPanel.actorState.explorer.collapse') : t('settingPanel.actorState.explorer.expand')}
            aria-expanded={expanded}
            aria-controls={childrenId}
          >
            {expanded ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
          </button>
        )}
        <Icon className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />
        <button type="button" className="flex min-w-0 flex-1 flex-col items-start py-1 text-left" onClick={() => onSelect(node.id)}>
          <span className="block w-full truncate text-[12px] font-medium leading-tight">{node.label}</span>
          {node.subtitle && <span className={cn('mt-0.5 block w-full truncate text-[10px] text-[var(--nova-text-faint)]', node.kind === 'field' && 'font-mono')}>{node.subtitle}</span>}
        </button>
        {node.badge && <span className="max-w-[4.5rem] shrink-0 truncate rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] leading-none text-[var(--nova-text-faint)]">{node.badge}</span>}
        {addHandler && (
          <button
            type="button"
            className="flex size-6 shrink-0 items-center justify-center rounded-[6px] text-[var(--nova-text-faint)] opacity-0 transition-opacity duration-150 hover:bg-[var(--nova-surface)] hover:text-[var(--nova-text)] group-hover:opacity-100 group-focus-within:opacity-100 focus-visible:opacity-100 [@media(pointer:coarse)]:opacity-100"
            onClick={(e) => { e.stopPropagation(); addHandler() }}
            aria-label={t('settingPanel.actorState.explorer.addChild')}
          >
            <Plus className="h-3.5 w-3.5" />
          </button>
        )}
      </div>
      {hasChildren && expanded && (
        <div id={childrenId} role="group" className="state-tree-branch mt-px min-w-0 max-w-full overflow-hidden">
          {node.children.map((child) => (
            <StateTreeNode key={child.id} node={child} selectedId={selectedId} expandedIds={expandedIds} indentLevel={indentLevel + 1} onSelect={onSelect} onToggleExpanded={onToggleExpanded} actions={actions} />
          ))}
        </div>
      )}
    </div>
  )
}

function handleTreeArrowKey(event: KeyboardEvent<HTMLDivElement>, onSelect: (id: string) => void) {
  if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return
  const target = event.target instanceof Element ? event.target.closest<HTMLElement>('[role="treeitem"][data-node-id]') : null
  if (!target) return
  const items = Array.from(event.currentTarget.querySelectorAll<HTMLElement>('[role="treeitem"][data-node-id]'))
  const next = items[items.indexOf(target) + (event.key === 'ArrowDown' ? 1 : -1)]
  if (!next?.dataset.nodeId) return
  event.preventDefault()
  onSelect(next.dataset.nodeId)
  next.focus()
}
