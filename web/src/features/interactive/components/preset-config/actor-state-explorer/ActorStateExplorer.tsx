import { useCallback, useEffect, useMemo, useState, type KeyboardEvent } from 'react'
import { ChevronRight, Copy, Database, FileSpreadsheet, Hash, Layers, PanelLeft, Plus, Sparkle, Trash2, User, Users, X, type LucideIcon } from 'lucide-react'
import { AnimatePresence, motion } from 'motion/react'
import type { TFunction } from 'i18next'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { ScrollArea } from '@/components/ui/scroll-area'
import { novaEase } from '@/features/motion/motion-tokens'
import { cn } from '@/lib/utils'
import type { ActorStateField, ActorStateInitialActor, ActorStateTemplate, ActorTraitDefinition, ActorTraitPool, StoryDirectorActorStateSystem } from '../../../types'
import { cloneWithNewId, nextPresetId } from '../PresetEditorChrome'
import { ActorDetailEditor, FieldDetailEditor, PoolDetailEditor, TemplateDetailEditor, TraitDetailEditor } from './editors'

export type TreeNodeKind = 'group' | 'template' | 'field-group' | 'field' | 'actors-group' | 'actor' | 'trait-library' | 'pool' | 'trait'
export type TreeNodeData =
  | { kind: 'template'; template: ActorStateTemplate; index: number }
  | { kind: 'field'; field: ActorStateField; fieldIndex: number; template: ActorStateTemplate; templateIndex: number }
  | { kind: 'actor'; actor: ActorStateInitialActor; actorIndex: number; template?: ActorStateTemplate }
  | { kind: 'pool'; pool: ActorTraitPool; poolIndex: number }
  | { kind: 'trait'; trait: ActorTraitDefinition; traitIndex: number; pool: ActorTraitPool; poolIndex: number }

export interface TreeNode { id: string; kind: TreeNodeKind; label: string; subtitle?: string; badge?: string; selectable: boolean; children: TreeNode[]; data?: TreeNodeData }
export interface ExplorerProps { value: StoryDirectorActorStateSystem; onChange: (value: StoryDirectorActorStateSystem) => void; onValidityChange?: (valid: boolean) => void }

export const templateNodeId = (template: { id?: string }, index: number) => `template:${template.id || index}`
export const fieldNodeId = (templateId: string, _field: ActorStateField, index: number) => `field:${templateId}:${index}`
export const actorNodeId = (actor: ActorStateInitialActor, index: number) => `actor:${actor.id || actor.template_id || 'actor'}-${index}`
export const poolNodeId = (pool: ActorTraitPool, index: number) => `pool:${pool.id || index}`
export const traitNodeId = (pool: ActorTraitPool, trait: ActorTraitDefinition, index: number) => `trait:${pool.id || 'pool'}:${trait.id || index}`
export const normalizeStateName = (value: string | undefined) => (value || '').normalize('NFKC').trim().toLocaleLowerCase()
export const actorStateFieldNameHasPathSeparator = (value: string | undefined) => normalizeStateName(value).includes('/')
export const replaceAt = <T,>(list: T[] | undefined, index: number, next: T) => (list || []).map((item, i) => (i === index ? next : item))

const GROUP_KINDS = new Set<TreeNodeKind>(['group', 'field-group', 'actors-group', 'trait-library'])
const KIND_ICONS: Record<TreeNodeKind, LucideIcon> = {
  group: Database, template: FileSpreadsheet, 'field-group': Layers, field: Hash,
  'actors-group': Users, actor: User, 'trait-library': Layers, pool: Layers, trait: Sparkle,
}

function findTree(nodes: TreeNode[], match: (n: TreeNode) => boolean): TreeNode | null {
  for (const node of nodes) {
    if (match(node)) return node
    const found = node.children.length ? findTree(node.children, match) : null
    if (found) return found
  }
  return null
}
export const findNode = (nodes: TreeNode[], id: string) => findTree(nodes, (n) => n.id === id)

function getBreadcrumb(nodes: TreeNode[], id: string): TreeNode[] {
  const path: TreeNode[] = []
  const dfs = (list: TreeNode[]): boolean => {
    for (const node of list) { path.push(node); if (node.id === id || (node.children.length > 0 && dfs(node.children))) return true; path.pop() }
    return false
  }
  dfs(nodes); return path
}

function getDefaultExpanded(nodes: TreeNode[]): Set<string> {
  const expanded = new Set<string>()
  for (const node of nodes) {
    if (!node.children.length) continue
    expanded.add(node.id)
    const first = node.children[0]
    if (first?.children.length) {
      expanded.add(first.id)
      for (const gc of first.children) if (gc.kind === 'field-group' && gc.children.length) expanded.add(gc.id)
    }
  }
  return expanded
}

function buildStateTree(value: ExplorerProps['value'], t: TFunction): TreeNode[] {
  const templates = value.templates || [], initialActors = value.initial_actors || [], pools = value.trait_pools || []
  const templateNodes: TreeNode[] = templates.map((template, tIndex) => {
    const fields = template.fields || [], grouped = new Map<string, Array<{ field: ActorStateField; index: number }>>()
    fields.forEach((field, index) => {
      const group = field.group?.trim() || t('settingPanel.actorState.explorer.ungroupedFields')
      const list = grouped.get(group) || []; list.push({ field, index }); grouped.set(group, list)
    })
    return {
      id: templateNodeId(template, tIndex), kind: 'template', selectable: true,
      label: template.name || template.id || t('settingPanel.actorState.explorer.templateFallback', { count: tIndex + 1 }),
      subtitle: t('settingPanel.actorState.explorer.fieldCount', { count: fields.length }), data: { kind: 'template', template, index: tIndex },
      children: [...grouped.entries()].map(([group, entries], gi) => ({
        id: `field-group:${template.id}:${encodeURIComponent(group)}:${gi}`, kind: 'field-group' as const, label: group, badge: `${entries.length}`, selectable: false,
        children: entries.map(({ field, index }) => ({
          id: fieldNodeId(template.id, field, index), kind: 'field' as const, selectable: true, children: [],
          label: field.name || t('settingPanel.actorState.explorer.fieldFallback', { count: index + 1 }), subtitle: field.type,
          data: { kind: 'field' as const, field, fieldIndex: index, template, templateIndex: tIndex },
        })),
      })),
    }
  })
  const poolNodes: TreeNode[] = pools.map((pool, pIndex) => {
    const traits = pool.traits || []
    return {
      id: poolNodeId(pool, pIndex), kind: 'pool', badge: `${traits.length}`, selectable: true,
      label: pool.name || pool.id || t('settingPanel.actorState.explorer.poolFallback', { count: pIndex + 1 }),
      subtitle: pool.description || t('settingPanel.actorState.explorer.traitCount', { count: traits.length }), data: { kind: 'pool', pool, poolIndex: pIndex },
      children: traits.map((trait, tIndex) => ({
        id: traitNodeId(pool, trait, tIndex), kind: 'trait' as const, selectable: true, children: [],
        label: trait.name || trait.id || t('settingPanel.actorState.explorer.traitFallback', { count: tIndex + 1 }),
        subtitle: trait.summary || t('settingPanel.actorState.explorer.weight', { count: trait.weight ?? 1 }),
        data: { kind: 'trait' as const, trait, traitIndex: tIndex, pool, poolIndex: pIndex },
      })),
    }
  })
  const actorNodes: TreeNode[] = initialActors.map((actor, actorIndex) => {
    const template = templates.find((item) => item.id === actor.template_id)
    return {
      id: actorNodeId(actor, actorIndex), kind: 'actor', selectable: true, children: [],
      label: actor.name || actor.id || t('settingPanel.actorState.explorer.actorFallback', { count: actorIndex + 1 }),
      subtitle: actor.role || template?.name || actor.template_id, data: { kind: 'actor', actor, actorIndex, template },
    }
  })
  return [
    { id: 'group:templates', kind: 'group', label: t('settingPanel.actorState.templates'), badge: `${templates.length}`, selectable: false, children: templateNodes },
    { id: 'group:traits', kind: 'trait-library', label: t('settingPanel.actorState.explorer.traitLibrary'), badge: `${pools.length}`, selectable: false, children: poolNodes },
    { id: 'group:actors', kind: 'actors-group', label: t('settingPanel.actorState.initialActors'), badge: `${initialActors.length}`, selectable: false, children: actorNodes },
  ]
}

function isActorStateExplorerValueValid(value: ExplorerProps['value']) {
  const templateIds = new Set<string>(), poolIds = new Set<string>()
  for (const pool of value.trait_pools || []) {
    if (!pool.id || !pool.name || poolIds.has(pool.id)) return false
    poolIds.add(pool.id)
    const traitIds = new Set<string>()
    for (const trait of pool.traits || []) {
      const w = trait.weight ?? 1
      if (!trait.id || !trait.name || traitIds.has(trait.id) || !Number.isFinite(w) || w <= 0) return false
      traitIds.add(trait.id)
    }
  }
  for (const tpl of value.templates || []) {
    if (!tpl.id || !tpl.name || templateIds.has(tpl.id)) return false
    templateIds.add(tpl.id)
    const fieldNames = new Set<string>(), rulePools = new Set<string>()
    for (const field of tpl.fields || []) {
      const normalized = normalizeStateName(field.name)
      if (!normalized || actorStateFieldNameHasPathSeparator(field.name) || fieldNames.has(normalized)) return false
      fieldNames.add(normalized)
      if (field.max_field) {
        const cap = tpl.fields?.find((c) => c.name === field.max_field)
        if (field.type !== 'number' || field.max !== undefined || !cap || cap === field || cap.type !== 'number' || cap.max_field) return false
      }
    }
    for (const rule of tpl.trait_rules || []) {
      const pool = (value.trait_pools || []).find((c) => c.id === rule.pool_id)
      if (!pool || rulePools.has(rule.pool_id) || !Number.isInteger(rule.draw_count) || rule.draw_count < 1 || rule.draw_count > (pool.traits?.length || 0)) return false
      rulePools.add(rule.pool_id)
    }
  }
  return (value.initial_actors || []).every((a) => Boolean(a.id && a.name && a.template_id && templateIds.has(a.template_id)))
}

export function ActorStateExplorer({ value, onChange, onValidityChange }: ExplorerProps & { layout?: 'card' | 'attached' }) {
  const { t } = useTranslation()
  const [navigatorOpen, setNavigatorOpen] = useState(false)
  const tree = useMemo(() => buildStateTree(value, t), [t, value])
  const [selectedId, setSelectedId] = useState(''), [expandedIds, setExpandedIds] = useState<Set<string>>(() => getDefaultExpanded(tree))

  useEffect(() => { if (!selectedId || !findNode(tree, selectedId)) setSelectedId(findTree(tree, (n) => n.selectable)?.id || '') }, [tree, selectedId])
  useEffect(() => { onValidityChange?.(isActorStateExplorerValueValid(value)) }, [onValidityChange, value])

  const selectedNode = useMemo(() => (selectedId ? findNode(tree, selectedId) : null), [tree, selectedId])
  const toggleExpanded = useCallback((id: string) => setExpandedIds((prev) => { const n = new Set(prev); n.has(id) ? n.delete(id) : n.add(id); return n }), [])
  const remapNodeId = useCallback((prevId: string, nextId: string) => {
    if (prevId === nextId) return
    setSelectedId((c) => (c === prevId ? nextId : c))
    setExpandedIds((c) => { if (!c.has(prevId)) return c; const n = new Set(c); n.delete(prevId); n.add(nextId); return n })
  }, [])
  const selectAndReveal = useCallback((id: string) => {
    setSelectedId(id)
    const ancestors = getBreadcrumb(tree, id).filter((n) => n.children.length > 0).map((n) => n.id)
    if (ancestors.length) setExpandedIds((prev) => new Set([...prev, ...ancestors]))
  }, [tree])
  const handleSelect = useCallback((id: string) => { selectAndReveal(id); setNavigatorOpen(false) }, [selectAndReveal])
  const selectLater = (id: string) => setTimeout(() => handleSelect(id), 0)

  const treeActions: TreeAddActions = {
    onAddTemplate: () => {
      const tpl: ActorStateTemplate = { id: nextPresetId('tpl'), name: t('settingPanel.actorState.explorer.newTemplate', { count: (value.templates?.length || 0) + 1 }), description: '', fields: [], trait_rules: [] }
      onChange({ ...value, templates: [...(value.templates || []), tpl] }); selectLater(`template:${tpl.id}`)
    },
    onAddField: (templateId) => {
      const idx = (value.templates || []).findIndex((i) => i.id === templateId)
      if (idx < 0) return
      const tpl = value.templates![idx], fields = [...(tpl.fields || []), { name: t('settingPanel.actorState.explorer.newField', { count: (tpl.fields?.length || 0) + 1 }), type: 'string' }]
      onChange({ ...value, templates: replaceAt(value.templates, idx, { ...tpl, fields }) }); selectLater(`field:${templateId}:${fields.length - 1}`)
    },
    onAddActor: (templateId) => {
      const tid = templateId || value.templates?.[0]?.id || ''
      if (!tid) return
      const actors = value.initial_actors || [], actor: ActorStateInitialActor = { id: nextPresetId('actor'), name: t('settingPanel.actorState.explorer.newActor', { count: actors.length + 1 }), template_id: tid, role: 'supporting', state: {} }
      onChange({ ...value, initial_actors: [...actors, actor] }); selectLater(`actor:${actor.id}-${actors.length}`)
    },
    onAddPool: () => {
      const pool: ActorTraitPool = { id: nextPresetId('pool'), name: t('settingPanel.actorState.explorer.newPool', { count: (value.trait_pools?.length || 0) + 1 }), description: '', traits: [] }
      onChange({ ...value, trait_pools: [...(value.trait_pools || []), pool] }); selectLater(`pool:${pool.id}`)
    },
    onAddTrait: (poolId) => {
      const idx = (value.trait_pools || []).findIndex((p) => p.id === poolId)
      if (idx < 0) return
      const pool = value.trait_pools![idx], trait = { id: nextPresetId('trait'), name: t('settingPanel.actorState.explorer.newTrait', { count: (pool.traits?.length || 0) + 1 }), weight: 1 }
      onChange({ ...value, trait_pools: replaceAt(value.trait_pools, idx, { ...pool, traits: [...(pool.traits || []), trait] }) }); selectLater(`trait:${poolId}:${trait.id}`)
    },
  }

  const handleDuplicateNode = (node: TreeNode) => {
    const d = node.data
    if (!d) return
    const insertAfter = <T,>(list: T[] | undefined, idx: number, item: T) => { const next = [...(list || [])]; next.splice(idx + 1, 0, item); return next }
    if (d.kind === 'template') {
      const cloned = { ...cloneWithNewId(d.template, 'tpl'), fields: (d.template.fields || []).map(({ id: _i, path: _p, ...r }) => r) }
      onChange({ ...value, templates: insertAfter(value.templates, d.index, cloned) }); selectLater(`template:${cloned.id}`)
    } else if (d.kind === 'actor') {
      const cloned = { ...cloneWithNewId(d.actor, 'actor'), state: { ...(d.actor.state || {}) } }
      onChange({ ...value, initial_actors: insertAfter(value.initial_actors, d.actorIndex, cloned) }); selectLater(`actor:${cloned.id}-${d.actorIndex + 1}`)
    } else if (d.kind === 'pool') {
      const cloned: ActorTraitPool = { ...cloneWithNewId(d.pool, 'pool'), traits: (d.pool.traits || []).map((tr) => ({ ...tr, id: nextPresetId('trait') })) }
      onChange({ ...value, trait_pools: insertAfter(value.trait_pools, d.poolIndex, cloned) }); selectLater(`pool:${cloned.id}`)
    }
  }

  const handleDeleteNode = (node: TreeNode) => {
    const d = node.data
    if (!d) return
    if (d.kind === 'template') onChange({ ...value, templates: (value.templates || []).filter((_, i) => i !== d.index), initial_actors: (value.initial_actors || []).filter((a) => a.template_id !== d.template.id) })
    else if (d.kind === 'field') onChange({ ...value, templates: replaceAt(value.templates, d.templateIndex, { ...d.template, fields: (d.template.fields || []).filter((_, i) => i !== d.fieldIndex).map((f) => (f.max_field === d.field.name ? { ...f, max_field: undefined } : f)) }) })
    else if (d.kind === 'actor') onChange({ ...value, initial_actors: (value.initial_actors || []).filter((_, i) => i !== d.actorIndex) })
    else if (d.kind === 'pool') onChange({ ...value, trait_pools: (value.trait_pools || []).filter((_, i) => i !== d.poolIndex), templates: (value.templates || []).map((tpl) => ({ ...tpl, trait_rules: (tpl.trait_rules || []).filter((r) => r.pool_id !== d.pool.id) })) })
    else if (d.kind === 'trait') {
      const pool = { ...d.pool, traits: (d.pool.traits || []).filter((_, i) => i !== d.traitIndex) }, rem = pool.traits.length
      onChange({ ...value, trait_pools: replaceAt(value.trait_pools, d.poolIndex, pool), templates: (value.templates || []).map((tpl) => ({ ...tpl, trait_rules: (tpl.trait_rules || []).flatMap((r) => (r.pool_id !== pool.id ? [r] : rem > 0 ? [{ ...r, draw_count: Math.min(r.draw_count, rem) }] : [])) })) })
    }
  }

  const breadcrumb = selectedNode ? getBreadcrumb(tree, selectedNode.id) : [], data = selectedNode?.data
  const detailKey = !data ? 'empty' : data.kind === 'template' ? `template:${data.index}` : data.kind === 'field' ? `field:${data.templateIndex}:${data.fieldIndex}` : data.kind === 'actor' ? `actor:${data.actorIndex}` : data.kind === 'pool' ? `pool:${data.poolIndex}` : `trait:${data.poolIndex}:${data.traitIndex}`
  const onIdChange = (nextId: string) => { if (selectedNode) remapNodeId(selectedNode.id, nextId) }

  return (
    <div className="actor-state-explorer isolate h-full min-h-0 overflow-hidden">
      <div className="actor-state-explorer-layout grid h-full min-h-0 grid-rows-[minmax(0,1fr)] overflow-hidden">
        <button type="button" className="actor-state-navigation-backdrop" data-open={navigatorOpen} onClick={() => setNavigatorOpen(false)} aria-hidden="true" tabIndex={-1} />
        <div className="actor-state-navigation h-full min-h-0 overflow-hidden" data-open={navigatorOpen}>
          <aside className="flex h-full min-h-0 flex-col overflow-hidden rounded-none border-r border-[var(--nova-border)] bg-[var(--nova-surface)]">
            <div className="flex min-h-10 items-center justify-between gap-2 border-b border-[var(--nova-border)] px-3 py-2">
              <span className="truncate text-xs font-semibold text-[var(--nova-text)]">{t('settingPanel.actorState.explorer.structure')}</span>
              <Button type="button" variant="ghost" size="icon-sm" className="actor-state-navigation-close size-8 rounded-full" onClick={() => setNavigatorOpen(false)} aria-label={t('settingPanel.actorState.explorer.closeStructure')}><X /></Button>
            </div>
            <ScrollArea className="actor-state-tree-scroll min-h-0 flex-1 overflow-hidden" data-testid="actor-state-tree-scroll">
              <div role="tree" aria-label={t('settingPanel.actorState.explorer.structure')} aria-orientation="vertical" className="w-full min-w-0 max-w-full overflow-hidden p-1.5 pr-2" onKeyDown={(e) => handleTreeArrowKey(e, selectAndReveal)}>
                {tree.map((node) => <StateTreeNode key={node.id} node={node} selectedId={selectedId} expandedIds={expandedIds} indentLevel={0} onSelect={handleSelect} onToggleExpanded={toggleExpanded} actions={treeActions} />)}
              </div>
            </ScrollArea>
          </aside>
        </div>

        <div className="flex h-full min-h-0 flex-col overflow-hidden rounded-none bg-[var(--nova-bg)]">
          <div className="flex min-h-10 items-center border-b border-[var(--nova-border)] px-4 py-2">
            <Button type="button" variant="ghost" size="icon-sm" className="actor-state-navigation-trigger mr-2 rounded-full text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]" onClick={() => setNavigatorOpen(true)} aria-label={t('settingPanel.actorState.explorer.openStructure')}><PanelLeft /></Button>
            {breadcrumb.length > 0 && (
              <nav className="flex flex-1 items-center gap-0.5 text-xs" aria-label={t('settingPanel.actorState.explorer.breadcrumb')}>
                {breadcrumb.map((item, i) => {
                  const isLast = i === breadcrumb.length - 1
                  return (
                    <span key={`${item.id}-${i}`} className="flex items-center gap-0.5">
                      {i > 0 && <ChevronRight className="h-3 w-3 shrink-0 text-[var(--nova-text-faint)]" />}
                      {item.selectable && !isLast ? <button type="button" className="truncate text-[var(--nova-text-muted)] transition-colors hover:text-[var(--nova-text)]" onClick={() => handleSelect(item.id)}>{item.label}</button>
                        : <span className={cn('truncate', isLast ? 'font-medium text-[var(--nova-text)]' : 'text-[var(--nova-text-faint)]')}>{item.label}</span>}
                    </span>
                  )
                })}
              </nav>
            )}
            {selectedNode?.selectable && data && (
              <div className="flex items-center gap-1">
                <Button type="button" variant="ghost" size="icon-sm" className="h-7 w-7 rounded-full text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]" onClick={() => handleDuplicateNode(selectedNode)} aria-label={t('settingPanel.presetConfig.copy')}><Copy className="h-3.5 w-3.5" /></Button>
                <Button type="button" variant="ghost" size="icon-sm" className="h-7 w-7 rounded-full text-[var(--nova-text-faint)] hover:bg-[var(--nova-danger-bg)] hover:text-[var(--nova-danger)]" onClick={() => handleDeleteNode(selectedNode)} aria-label={t('common.delete')}><Trash2 className="h-3.5 w-3.5" /></Button>
              </div>
            )}
          </div>
          <div className="min-h-0 flex-1 overflow-y-auto" data-testid="actor-state-detail-scroll">
            <div key={detailKey} className="mx-auto w-full max-w-[1120px] p-4 2xl:p-5">
              {!selectedNode || !data ? (
                <div className="flex h-64 items-center justify-center text-center">
                  <div>
                    <div className="text-sm text-[var(--nova-text-muted)]">{t('settingPanel.actorState.explorer.selectTitle')}</div>
                    <div className="mt-1 text-xs text-[var(--nova-text-faint)]">{t('settingPanel.actorState.explorer.selectDesc')}</div>
                  </div>
                </div>
              ) : data.kind === 'template' ? <TemplateDetailEditor template={data.template} templateIndex={data.index} selectedId={selectedId} tree={tree} value={value} onChange={onChange} onIdChange={onIdChange} onSelect={handleSelect} />
                : data.kind === 'field' ? <FieldDetailEditor field={data.field} fieldIndex={data.fieldIndex} template={data.template} templateIndex={data.templateIndex} value={value} onChange={onChange} onIdChange={onIdChange} />
                : data.kind === 'actor' ? <ActorDetailEditor actor={data.actor} actorIndex={data.actorIndex} template={data.template} value={value} onChange={onChange} onIdChange={onIdChange} />
                : data.kind === 'pool' ? <PoolDetailEditor pool={data.pool} poolIndex={data.poolIndex} selectedId={selectedId} value={value} onChange={onChange} onIdChange={onIdChange} onSelect={handleSelect} />
                : <TraitDetailEditor trait={data.trait} traitIndex={data.traitIndex} pool={data.pool} poolIndex={data.poolIndex} value={value} onChange={onChange} onIdChange={onIdChange} />}
            </div>
          </div>
        </div>
      </div>
    </div>
  )
}

interface TreeAddActions { onAddTemplate: () => void; onAddField: (tid: string) => void; onAddActor: (tid: string) => void; onAddPool: () => void; onAddTrait: (pid: string) => void }

function StateTreeNode({ node, selectedId, expandedIds, indentLevel, onSelect, onToggleExpanded, actions }: {
  node: TreeNode; selectedId: string; expandedIds: Set<string>; indentLevel: number; onSelect: (id: string) => void; onToggleExpanded: (id: string) => void; actions: TreeAddActions
}) {
  const { t } = useTranslation()
  const isGroup = GROUP_KINDS.has(node.kind), expanded = expandedIds.has(node.id), hasChildren = node.children.length > 0
  const isSelected = !isGroup && node.id === selectedId, childrenId = `${node.id}-children`, Icon = KIND_ICONS[node.kind] || FileSpreadsheet
  const addCfg = node.kind === 'group' ? { fn: actions.onAddTemplate, label: t('settingPanel.actorState.addTemplate') }
    : node.kind === 'trait-library' ? { fn: actions.onAddPool, label: t('settingPanel.actorState.explorer.addPool') }
    : node.kind === 'actors-group' ? { fn: () => actions.onAddActor(''), label: t('settingPanel.actorState.addInitialActor') }
    : node.kind === 'template' ? { fn: () => actions.onAddField(node.data?.kind === 'template' ? node.data.template.id : ''), label: t('settingPanel.actorState.explorer.addChild') }
    : node.kind === 'pool' ? { fn: () => actions.onAddTrait(node.data?.kind === 'pool' ? node.data.pool.id || '' : ''), label: t('settingPanel.actorState.explorer.addChild') }
    : null
  const renderChildren = () => node.children.map((c) => <StateTreeNode key={c.id} node={c} selectedId={selectedId} expandedIds={expandedIds} indentLevel={indentLevel + 1} onSelect={onSelect} onToggleExpanded={onToggleExpanded} actions={actions} />)

  return (
    <div role={isGroup ? 'none' : 'treeitem'} data-node-id={isGroup ? undefined : node.id} aria-label={isGroup ? undefined : node.label} aria-selected={isGroup ? undefined : isSelected} aria-expanded={isGroup ? undefined : hasChildren ? expanded : undefined} aria-level={isGroup ? undefined : indentLevel + 1} tabIndex={isGroup ? undefined : isSelected ? 0 : -1} className={cn('min-w-0 max-w-full overflow-hidden', isGroup ? 'mt-0.5' : 'relative')}>
      <div role={isGroup ? 'treeitem' : undefined} aria-label={isGroup ? node.label : undefined} aria-expanded={isGroup ? expanded : undefined} aria-level={isGroup ? indentLevel + 1 : undefined} className="min-w-0 max-w-full overflow-hidden">
        <div className={cn('group flex min-h-8 w-full min-w-0 max-w-full items-center gap-1 overflow-hidden rounded-[8px] pr-1.5 transition-colors duration-150 focus-within:bg-[var(--nova-hover)]', isGroup ? 'hover:bg-[var(--nova-hover)]' : isSelected ? 'bg-[var(--nova-active)] text-[var(--nova-text)] shadow-[inset_0_0_0_1px_var(--nova-border)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]')} style={{ paddingLeft: 2 }}>
          {(isGroup || hasChildren) && (
            <button type="button" className="flex size-6 shrink-0 items-center justify-center rounded-[6px] text-[var(--nova-text-faint)] transition-colors hover:bg-[var(--nova-surface)] hover:text-[var(--nova-text)] focus-visible:text-[var(--nova-text)]" onClick={(e) => { e.stopPropagation(); onToggleExpanded(node.id) }} aria-label={t(expanded ? 'settingPanel.actorState.explorer.collapse' : 'settingPanel.actorState.explorer.expand')} aria-expanded={expanded} aria-controls={childrenId}>
              <ChevronRight className={cn('h-3.5 w-3.5 transition-transform duration-150 motion-reduce:transition-none', expanded && 'rotate-90')} />
            </button>
          )}
          {isGroup ? <span className="min-w-0 flex-1 truncate py-1 text-[11px] font-semibold text-[var(--nova-text-faint)]">{node.label}</span> : (
            <>
              <Icon className="h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)]" />
              <button type="button" className="flex min-w-0 flex-1 flex-col items-start py-1 text-left" onClick={() => onSelect(node.id)}>
                <span className="block w-full truncate text-[12px] font-medium leading-tight">{node.label}</span>
                {node.subtitle && <span className={cn('mt-0.5 block w-full truncate text-[10px] text-[var(--nova-text-faint)]', node.kind === 'field' && 'font-mono')}>{node.subtitle}</span>}
              </button>
            </>
          )}
          {node.badge && <span className={cn('shrink-0 truncate rounded-full border border-[var(--nova-border)] px-1.5 py-0.5 text-[10px] leading-none text-[var(--nova-text-faint)]', isGroup ? 'bg-[var(--nova-surface)]' : 'max-w-[4.5rem] bg-[var(--nova-surface-2)]')}>{node.badge}</span>}
          {addCfg && <button type="button" className="flex size-6 shrink-0 items-center justify-center rounded-[6px] text-[var(--nova-text-faint)] opacity-0 transition-opacity duration-150 hover:bg-[var(--nova-surface)] hover:text-[var(--nova-text)] group-hover:opacity-100 group-focus-within:opacity-100 focus-visible:opacity-100 [@media(pointer:coarse)]:opacity-100" onClick={(e) => { e.stopPropagation(); addCfg.fn() }} aria-label={addCfg.label}><Plus className="h-3.5 w-3.5" /></button>}
        </div>
        {isGroup ? (
          <AnimatePresence initial={false}>
            {expanded && (
              <motion.div id={childrenId} role="group" initial={{ height: 0, opacity: 0 }} animate={{ height: 'auto', opacity: 1 }} exit={{ height: 0, opacity: 0 }} transition={{ duration: 0.2, ease: novaEase }} className="min-w-0 max-w-full overflow-hidden">
                <div className="state-tree-branch mt-px min-w-0 max-w-full overflow-hidden">{renderChildren()}</div>
              </motion.div>
            )}
          </AnimatePresence>
        ) : hasChildren && expanded ? <div id={childrenId} role="group" className="state-tree-branch mt-px min-w-0 max-w-full overflow-hidden">{renderChildren()}</div> : null}
      </div>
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
  event.preventDefault(); onSelect(next.dataset.nodeId); next.focus()
}
