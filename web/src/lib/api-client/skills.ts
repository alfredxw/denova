import { requestJSON, sendJSON } from './client'
import { projectAPIPath, projectResourceTarget, resourceTargetKey, type ResourceTarget } from './project-scope'
import type { SkillCreateMetadata, SkillDocument, SkillFileDocument, SkillPreferenceChange, SkillScope, SkillSnapshot } from './types'

export interface SkillSaveTarget { scope: SkillScope; name: string }
/** Selects the global Skill catalog or the catalog merged with one Project layer. */
export type SkillCatalogTarget = ResourceTarget

export const projectSkillTarget = (projectId: string): SkillCatalogTarget => projectResourceTarget(projectId)
export const skillCatalogTargetKey = (target: SkillCatalogTarget): string => resourceTargetKey(target)

const skillsPath = (target: SkillCatalogTarget, suffix = '') =>
  (target.kind === 'project' ? projectAPIPath(target.projectId, `skills${suffix}`) : `/api/skills${suffix}`)

export async function getSkills(target: SkillCatalogTarget): Promise<SkillSnapshot> {
  const data = await requestJSON<SkillSnapshot>(skillsPath(target))
  return { scopes: data.scopes || [], skills: data.skills || [], shared_enabled: data.shared_enabled ?? false }
}

export const setSkillPreference = (target: SkillCatalogTarget, change: SkillPreferenceChange) =>
  sendJSON<SkillSnapshot>(skillsPath(target, '/preferences'), 'PATCH', change)

export async function getSkillDocument(target: SkillCatalogTarget, scope: SkillScope, name: string): Promise<SkillDocument> {
  const data = await requestJSON<SkillDocument>(`${skillsPath(target, '/document')}?${new URLSearchParams({ scope, name })}`)
  return { ...data, files: data.files || [] }
}

export const getSkillFileDocument = (target: SkillCatalogTarget, scope: SkillScope, name: string, path: string) =>
  requestJSON<SkillFileDocument>(`${skillsPath(target, '/file')}?${new URLSearchParams({ scope, name, path })}`)

export const createSkill = (target: SkillCatalogTarget, scope: SkillScope, name: string, description = '', agents: string[] = [], metadata: SkillCreateMetadata = {}) =>
  sendJSON<SkillDocument>(skillsPath(target), 'POST', { scope, name, description, agents, category: metadata.category, capabilities: metadata.capabilities })

export async function saveSkillDocument(catalogTarget: SkillCatalogTarget, scope: SkillScope, name: string, content: string, target?: SkillSaveTarget, baseRevision?: string): Promise<SkillDocument> {
  const data = await sendJSON<SkillDocument>(skillsPath(catalogTarget, '/document'), 'PUT', {
    scope, name, content, target_scope: target?.scope, target_name: target?.name, base_revision: baseRevision,
  })
  return { ...data, files: data.files || [] }
}

export const saveSkillFileDocument = (target: SkillCatalogTarget, scope: SkillScope, name: string, path: string, content: string, baseRevision?: string) =>
  sendJSON<SkillFileDocument>(skillsPath(target, '/file'), 'PUT', { scope, name, path, content, base_revision: baseRevision })

export const deleteSkillDocument = async (target: SkillCatalogTarget, scope: SkillScope, name: string): Promise<void> => {
  await sendJSON(`${skillsPath(target, '/document')}?${new URLSearchParams({ scope, name })}`, 'DELETE')
}
