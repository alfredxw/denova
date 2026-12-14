import { useCallback, useEffect, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/utils'
import type { ActorStateInitialActor, ActorStateTemplate, ActorTraitPool } from '../../../types'
import { cloneWithNewId, nextPresetId } from '../utils'
import { buildStateTree, findFirstSelectable, findNode, getDefaultExpanded, getExpandedAncestors, isActorStateExplorerValueValid } from './build-tree'
import { StateDetailArea } from './detail/StateDetailArea'
import { StateTreeNavigator } from './tree/StateTreeNavigator'
import type { ExplorerProps, TreeNode } from './types'

export function ActorStateExplorer({ value, onChange, onValidityChange, layout = 'card' }: ExplorerProps & { layout?: 'card' | 'attached' }) {
  const { t } = useTranslation()
  const [navigatorOpen, setNavigatorOpen] = useState(false)
  const tree = useMemo(() => buildStateTree(value, t), [t, value])
  const [selectedId, setSelectedId] = useState('')
  const [expandedIds, setExpandedIds] = useState<Set<string>>(() => getDefaultExpanded(tree))

  useEffect(() => {
    if (!selectedId || !findNode(tree, selectedId)) setSelectedId(findFirstSelectable(tree)?.id || '')
  }, [tree, selectedId])

  const selectedNode = useMemo(() => (selectedId ? findNode(tree, selectedId) : null), [tree, selectedId])

  const toggleExpanded = useCallback((id: string) => {
    setExpandedIds((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }, [])

  const remapNodeId = useCallback((previousId: string, nextId: string) => {
    if (previousId === nextId) return
    setSelectedId((cur) => (cur === previousId ? nextId : cur))
    setExpandedIds((cur) => {
      if (!cur.has(previousId)) return cur
      const next = new Set(cur)
      next.delete(previousId)
      next.add(nextId)
      return next
    })
  }, [])

  const selectAndReveal = useCallback((id: string) => {
    setSelectedId(id)
    const ancestors = getExpandedAncestors(tree, id)
    if (ancestors.size > 0) setExpandedIds((prev) => new Set([...prev, ...ancestors]))
  }, [tree])

  const handleSelect = useCallback((id: string) => {
    selectAndReveal(id)
    setNavigatorOpen(false)
  }, [selectAndReveal])

  const selectLater = useCallback((id: string) => setTimeout(() => handleSelect(id), 0), [handleSelect])

  const handleAddTemplate = useCallback(() => {
    const newTemplate: ActorStateTemplate = {
      id: nextPresetId('tpl'),
      name: t('settingPanel.actorState.explorer.newTemplate', { count: (value.templates?.length || 0) + 1 }),
      description: '',
      fields: [],
      trait_rules: [],
    }
    onChange({ ...value, templates: [...(value.templates || []), newTemplate] })
    selectLater(`template:${newTemplate.id}`)
  }, [onChange, selectLater, t, value])

  const handleAddField = useCallback((templateId: string) => {
    const templates = [...(value.templates || [])]
    const tIndex = templates.findIndex((item) => item.id === templateId)
    if (tIndex < 0) return
    const fields = [...(templates[tIndex].fields || []), { name: t('settingPanel.actorState.explorer.newField', { count: (templates[tIndex].fields?.length || 0) + 1 }), type: 'string' }]
    templates[tIndex] = { ...templates[tIndex], fields }
    onChange({ ...value, templates })
    selectLater(`field:${templateId}:${fields.length - 1}`)
  }, [onChange, selectLater, t, value])

  const handleAddActor = useCallback((templateId: string) => {
    const effectiveTemplateId = templateId || value.templates?.[0]?.id || ''
    if (!effectiveTemplateId) return
    const actors = [...(value.initial_actors || [])]
    const newActor: ActorStateInitialActor = {
      id: nextPresetId('actor'),
      name: t('settingPanel.actorState.explorer.newActor', { count: actors.length + 1 }),
      template_id: effectiveTemplateId,
      role: 'supporting',
      state: {},
    }
    actors.push(newActor)
    onChange({ ...value, initial_actors: actors })
    selectLater(`actor:${newActor.id}-${actors.length - 1}`)
  }, [onChange, selectLater, t, value])

  const handleAddPool = useCallback(() => {
    const pools = [...(value.trait_pools || [])]
    const newPool: ActorTraitPool = {
      id: nextPresetId('pool'),
      name: t('settingPanel.actorState.explorer.newPool', { count: pools.length + 1 }),
      description: '',
      traits: [],
    }
    pools.push(newPool)
    onChange({ ...value, trait_pools: pools })
    selectLater(`pool:${newPool.id}`)
  }, [onChange, selectLater, t, value])

  const handleAddTrait = useCallback((poolId: string) => {
    const pools = [...(value.trait_pools || [])]
    const pIndex = pools.findIndex((p) => p.id === poolId)
    if (pIndex < 0) return
    const newTrait = { id: nextPresetId('trait'), name: t('settingPanel.actorState.explorer.newTrait', { count: (pools[pIndex].traits?.length || 0) + 1 }), weight: 1 }
    pools[pIndex] = { ...pools[pIndex], traits: [...(pools[pIndex].traits || []), newTrait] }
    onChange({ ...value, trait_pools: pools })
    selectLater(`trait:${poolId}:${newTrait.id}`)
  }, [onChange, selectLater, t, value])

  const handleDuplicateNode = useCallback((node: TreeNode) => {
    const data = node.data
    if (!data) return
    if (data.kind === 'template') {
      const cloned = cloneWithNewId(data.template, 'tpl')
      cloned.fields = (data.template.fields || []).map(({ id: _i, path: _p, ...rest }) => rest)
      const templates = [...(value.templates || [])]
      templates.splice(data.index + 1, 0, cloned)
      onChange({ ...value, templates })
      selectLater(`template:${cloned.id}`)
    } else if (data.kind === 'actor') {
      const cloned = { ...cloneWithNewId(data.actor, 'actor'), state: { ...(data.actor.state || {}) } }
      const actors = [...(value.initial_actors || [])]
      actors.splice(data.actorIndex + 1, 0, cloned)
      onChange({ ...value, initial_actors: actors })
      selectLater(`actor:${cloned.id}-${data.actorIndex + 1}`)
    } else if (data.kind === 'pool') {
      const cloned: ActorTraitPool = { ...cloneWithNewId(data.pool, 'pool'), traits: (data.pool.traits || []).map((tr) => ({ ...tr, id: nextPresetId('trait') })) }
      const pools = [...(value.trait_pools || [])]
      pools.splice(data.poolIndex + 1, 0, cloned)
      onChange({ ...value, trait_pools: pools })
      selectLater(`pool:${cloned.id}`)
    }
  }, [onChange, selectLater, value])

  const handleDeleteNode = useCallback((node: TreeNode) => {
    const data = node.data
    if (!data) return
    switch (data.kind) {
      case 'template':
        onChange({ ...value, templates: (value.templates || []).filter((_, i) => i !== data.index), initial_actors: (value.initial_actors || []).filter((a) => a.template_id !== data.template.id) })
        break
      case 'field': {
        const templates = [...(value.templates || [])]
        const tpl = templates[data.templateIndex]
        templates[data.templateIndex] = {
          ...tpl,
          fields: (tpl.fields || []).filter((_, i) => i !== data.fieldIndex).map((f) => (f.max_field === data.field.name ? { ...f, max_field: undefined } : f)),
        }
        onChange({ ...value, templates })
        break
      }
      case 'actor':
        onChange({ ...value, initial_actors: (value.initial_actors || []).filter((_, i) => i !== data.actorIndex) })
        break
      case 'pool':
        onChange({
          ...value,
          trait_pools: (value.trait_pools || []).filter((_, i) => i !== data.poolIndex),
          templates: (value.templates || []).map((tpl) => ({ ...tpl, trait_rules: (tpl.trait_rules || []).filter((r) => r.pool_id !== data.pool.id) })),
        })
        break
      case 'trait': {
        const pools = [...(value.trait_pools || [])]
        const pool = { ...pools[data.poolIndex], traits: (pools[data.poolIndex].traits || []).filter((_, i) => i !== data.traitIndex) }
        pools[data.poolIndex] = pool
        const remaining = pool.traits.length
        onChange({
          ...value,
          trait_pools: pools,
          templates: (value.templates || []).map((tpl) => ({
            ...tpl,
            trait_rules: (tpl.trait_rules || []).flatMap((r) => (r.pool_id !== pool.id ? [r] : remaining > 0 ? [{ ...r, draw_count: Math.min(r.draw_count, remaining) }] : [])),
          })),
        })
        break
      }
    }
  }, [onChange, value])

  useEffect(() => { onValidityChange?.(isActorStateExplorerValueValid(value)) }, [onValidityChange, value])

  const attached = layout === 'attached'

  return (
    <div className={cn('actor-state-explorer isolate overflow-hidden', attached ? 'h-full min-h-0' : 'min-h-[320px]')}>
      <div className={cn('grid min-h-0', attached ? 'actor-state-explorer-layout h-full grid-rows-[minmax(0,1fr)] overflow-hidden' : 'min-h-[320px] gap-3 lg:grid-cols-[280px_minmax(0,1fr)]')}>
        {attached && <button type="button" className="actor-state-navigation-backdrop" data-open={navigatorOpen} onClick={() => setNavigatorOpen(false)} aria-hidden="true" tabIndex={-1} />}
        <div className={cn(attached && 'actor-state-navigation h-full min-h-0 overflow-hidden')} data-open={navigatorOpen}>
          <StateTreeNavigator
            attached={attached}
            tree={tree}
            selectedId={selectedId}
            expandedIds={expandedIds}
            onClose={attached ? () => setNavigatorOpen(false) : undefined}
            onSelect={handleSelect}
            onKeyboardSelect={selectAndReveal}
            onToggleExpanded={toggleExpanded}
            onAddTemplate={handleAddTemplate}
            onAddField={handleAddField}
            onAddActor={handleAddActor}
            onAddPool={handleAddPool}
            onAddTrait={handleAddTrait}
          />
        </div>
        <StateDetailArea
          attached={attached}
          tree={tree}
          selectedNode={selectedNode}
          selectedId={selectedId}
          value={value}
          onChange={onChange}
          onNodeIdChange={remapNodeId}
          onOpenNavigation={attached ? () => setNavigatorOpen(true) : undefined}
          onSelect={handleSelect}
          onDuplicateNode={handleDuplicateNode}
          onDeleteNode={handleDeleteNode}
        />
      </div>
    </div>
  )
}
