import { workspaceChangePaths, type WorkspaceChangeEvent } from '@/features/changes/types'
import { isLoreItemsPath } from '@/lib/workspace-path'

export const LORE_UPDATED_EVENT = 'nova:lore-updated'

export interface LoreUpdatedDetail {
  /** Stable resource scope. Consumers must ignore events from other projects. */
  projectId: string
  ids?: string[]
  source?: string
}

export function notifyLoreUpdated(detail: LoreUpdatedDetail) {
  if (detail.projectId) window.dispatchEvent(new CustomEvent<LoreUpdatedDetail>(LORE_UPDATED_EVENT, { detail }))
}

export function subscribeLoreInvalidation(
  projectId: string,
  onInvalidate: () => void,
  options: { workspace?: boolean; ignoreSource?: string } = {},
) {
  const onLore = (e: Event) => {
    const d = (e as CustomEvent<LoreUpdatedDetail>).detail
    if (d?.projectId === projectId && (!options.ignoreSource || d.source !== options.ignoreSource)) onInvalidate()
  }
  window.addEventListener(LORE_UPDATED_EVENT, onLore)
  if (!options.workspace) return () => window.removeEventListener(LORE_UPDATED_EVENT, onLore)
  const onWorkspace = (e: Event) => {
    const d = (e as CustomEvent<WorkspaceChangeEvent>).detail
    if (d?.project_id === projectId && (d.resync || workspaceChangePaths(d).some(isLoreItemsPath))) onInvalidate()
  }
  window.addEventListener('nova:workspace-change', onWorkspace)
  return () => { window.removeEventListener(LORE_UPDATED_EVENT, onLore); window.removeEventListener('nova:workspace-change', onWorkspace) }
}
