import type { TFunction } from 'i18next'
import type { ActorStateField, ActorStateInitialActor, ActorTraitDefinition, ActorTraitPool } from '../../../types'
import type { ExplorerProps, TreeNode } from './types'

export const templateNodeId = (template: { id?: string }, index: number) => `template:${template.id || index}`
export const fieldNodeId = (templateId: string, _field: ActorStateField, index: number) => `field:${templateId}:${index}`
export const actorNodeId = (actor: ActorStateInitialActor, index: number) => `actor:${actor.id || actor.template_id || 'actor'}-${index}`
export const poolNodeId = (pool: ActorTraitPool, index: number) => `pool:${pool.id || index}`
export const traitNodeId = (pool: ActorTraitPool, trait: ActorTraitDefinition, index: number) => `trait:${pool.id || 'pool'}:${trait.id || index}`

export const normalizeStateName = (value: string | undefined) => (value || '').normalize('NFKC').trim().toLocaleLowerCase()
export const actorStateFieldNameHasPathSeparator = (value: string | undefined) => normalizeStateName(value).includes('/')

/** Build a tree view of the actor state system for navigation. */
export function buildStateTree(value: ExplorerProps['value'], t: TFunction): TreeNode[] {
  const templates = value.templates || []
  const initialActors = value.initial_actors || []
  const pools = value.trait_pools || []

  const templateNodes: TreeNode[] = templates.map((template, tIndex) => {
    const fields = template.fields || []
    const grouped = new Map<string, Array<{ field: ActorStateField; index: number }>>()
    fields.forEach((field, index) => {
      const group = field.group?.trim() || t('settingPanel.actorState.explorer.ungroupedFields')
      const list = grouped.get(group) || []
      list.push({ field, index })
      grouped.set(group, list)
    })
    return {
      id: templateNodeId(template, tIndex),
      kind: 'template',
      label: template.name || template.id || t('settingPanel.actorState.explorer.templateFallback', { count: tIndex + 1 }),
      subtitle: t('settingPanel.actorState.explorer.fieldCount', { count: fields.length }),
      selectable: true,
      data: { kind: 'template', template, index: tIndex },
      children: Array.from(grouped.entries()).map(([group, entries], groupIndex) => ({
        id: `field-group:${template.id}:${encodeURIComponent(group)}:${groupIndex}`,
        kind: 'field-group' as const,
        label: group,
        badge: `${entries.length}`,
        selectable: false,
        children: entries.map(({ field, index }) => ({
          id: fieldNodeId(template.id, field, index),
          kind: 'field' as const,
          label: field.name || t('settingPanel.actorState.explorer.fieldFallback', { count: index + 1 }),
          subtitle: field.type,
          selectable: true,
          children: [],
          data: { kind: 'field' as const, field, fieldIndex: index, template, templateIndex: tIndex },
        })),
      })),
    }
  })

  const poolNodes: TreeNode[] = pools.map((pool, pIndex) => {
    const traits = pool.traits || []
    return {
      id: poolNodeId(pool, pIndex),
      kind: 'pool',
      label: pool.name || pool.id || t('settingPanel.actorState.explorer.poolFallback', { count: pIndex + 1 }),
      subtitle: pool.description || t('settingPanel.actorState.explorer.traitCount', { count: traits.length }),
      badge: `${traits.length}`,
      selectable: true,
      data: { kind: 'pool', pool, poolIndex: pIndex },
      children: traits.map((trait, tIndex) => ({
        id: traitNodeId(pool, trait, tIndex),
        kind: 'trait' as const,
        label: trait.name || trait.id || t('settingPanel.actorState.explorer.traitFallback', { count: tIndex + 1 }),
        subtitle: trait.summary || t('settingPanel.actorState.explorer.weight', { count: trait.weight ?? 1 }),
        selectable: true,
        children: [],
        data: { kind: 'trait' as const, trait, traitIndex: tIndex, pool, poolIndex: pIndex },
      })),
    }
  })

  const actorNodes: TreeNode[] = initialActors.map((actor, actorIndex) => {
    const template = templates.find((item) => item.id === actor.template_id)
    return {
      id: actorNodeId(actor, actorIndex),
      kind: 'actor',
      label: actor.name || actor.id || t('settingPanel.actorState.explorer.actorFallback', { count: actorIndex + 1 }),
      subtitle: actor.role || template?.name || actor.template_id,
      selectable: true,
      children: [],
      data: { kind: 'actor', actor, actorIndex, template },
    }
  })

  return [
    { id: 'group:templates', kind: 'group', label: t('settingPanel.actorState.templates'), badge: `${templates.length}`, selectable: false, children: templateNodes },
    { id: 'group:traits', kind: 'trait-library', label: t('settingPanel.actorState.explorer.traitLibrary'), badge: `${pools.length}`, selectable: false, children: poolNodes },
    { id: 'group:actors', kind: 'actors-group', label: t('settingPanel.actorState.initialActors'), badge: `${initialActors.length}`, selectable: false, children: actorNodes },
  ]
}

export function findNode(nodes: TreeNode[], id: string): TreeNode | null {
  for (const node of nodes) {
    if (node.id === id) return node
    const found = node.children.length ? findNode(node.children, id) : null
    if (found) return found
  }
  return null
}

export function getBreadcrumb(nodes: TreeNode[], id: string): TreeNode[] {
  const path: TreeNode[] = []
  const dfs = (list: TreeNode[]): boolean => {
    for (const node of list) {
      path.push(node)
      if (node.id === id || (node.children.length > 0 && dfs(node.children))) return true
      path.pop()
    }
    return false
  }
  dfs(nodes)
  return path
}

export function getExpandedAncestors(nodes: TreeNode[], id: string): Set<string> {
  return new Set(getBreadcrumb(nodes, id).filter((n) => n.children.length > 0).map((n) => n.id))
}

export function getDefaultExpanded(nodes: TreeNode[]): Set<string> {
  const expanded = new Set<string>()
  for (const node of nodes) {
    if (!node.children.length) continue
    expanded.add(node.id)
    const first = node.children[0]
    if (first?.children.length) {
      expanded.add(first.id)
      for (const gc of first.children) {
        if (gc.kind === 'field-group' && gc.children.length) expanded.add(gc.id)
      }
    }
  }
  return expanded
}

export function findFirstSelectable(nodes: TreeNode[]): TreeNode | null {
  for (const node of nodes) {
    if (node.selectable) return node
    const found = node.children.length ? findFirstSelectable(node.children) : null
    if (found) return found
  }
  return null
}

export function isActorStateExplorerValueValid(value: ExplorerProps['value']) {
  const templateIds = new Set<string>()
  const poolIds = new Set<string>()

  for (const pool of value.trait_pools || []) {
    if (!pool.id || !pool.name || poolIds.has(pool.id)) return false
    poolIds.add(pool.id)
    const traitIds = new Set<string>()
    for (const trait of pool.traits || []) {
      const weight = trait.weight ?? 1
      if (!trait.id || !trait.name || traitIds.has(trait.id) || !Number.isFinite(weight) || weight <= 0) return false
      traitIds.add(trait.id)
    }
  }

  for (const tpl of value.templates || []) {
    if (!tpl.id || !tpl.name || templateIds.has(tpl.id)) return false
    templateIds.add(tpl.id)
    const fieldNames = new Set<string>()
    for (const field of tpl.fields || []) {
      const normalized = normalizeStateName(field.name)
      if (!normalized || actorStateFieldNameHasPathSeparator(field.name) || fieldNames.has(normalized)) return false
      fieldNames.add(normalized)
      if (field.max_field) {
        const capacity = tpl.fields?.find((c) => c.name === field.max_field)
        if (field.type !== 'number' || field.max !== undefined || !capacity || capacity === field || capacity.type !== 'number' || capacity.max_field) return false
      }
    }
    const rulePools = new Set<string>()
    for (const rule of tpl.trait_rules || []) {
      const pool = (value.trait_pools || []).find((c) => c.id === rule.pool_id)
      if (!pool || rulePools.has(rule.pool_id) || !Number.isInteger(rule.draw_count) || rule.draw_count < 1 || rule.draw_count > (pool.traits?.length || 0)) return false
      rulePools.add(rule.pool_id)
    }
  }

  return (value.initial_actors || []).every((a) => Boolean(a.id && a.name && a.template_id && templateIds.has(a.template_id)))
}
