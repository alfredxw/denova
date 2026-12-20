import { jsonHeaders, requestJSON } from './client'
import { buildBookExportParams, fetchBookExportFile, type BookExportFile, type BookExportFormat, type BookExportScope } from './books'
import { assertProjectScope } from './project-scope'
import type {
  ChapterNumberingMode,
  ChapterStructure,
  LoreItem,
  LoreItemInput,
  ManuscriptInsertInput,
  ManuscriptMutationResult,
  ManuscriptRenumberPreview,
  StructurePreview,
  WorkspaceSummary,
} from './types'

export interface ProjectBookFileNode {
  name: string
  type: 'file' | 'dir'
  children?: ProjectBookFileNode[]
}

export interface ProjectBookSnapshot {
  project_id: string
  workspace: string
  tree: ProjectBookFileNode[]
  summary: WorkspaceSummary
}

interface ProjectBookTreeEnvelope {
  project_id: string
  workspace: string
  tree: ProjectBookFileNode[]
}

interface ProjectBookSummaryEnvelope {
  project_id: string
  workspace: string
  summary: WorkspaceSummary
}

interface ProjectLoreItemsEnvelope {
  project_id: string
  items?: LoreItem[]
}

interface ProjectLoreItemEnvelope {
  project_id: string
  item?: LoreItem
}

function projectBookURL(projectId: string) {
  return `/api/projects/${encodeURIComponent(projectId)}/book`
}

export async function getProjectBookSnapshot(projectId: string): Promise<ProjectBookSnapshot> {
  const snapshot = await requestJSON<ProjectBookSnapshot>(projectBookURL(projectId))
  assertProjectScope(projectId, snapshot.project_id)
  return {
    ...snapshot,
    tree: Array.isArray(snapshot.tree) ? snapshot.tree : [],
    summary: {
      ...snapshot.summary,
      chapters: Array.isArray(snapshot.summary?.chapters) ? snapshot.summary.chapters : [],
      chapter_plans: Array.isArray(snapshot.summary?.chapter_plans) ? snapshot.summary.chapter_plans : [],
    },
  }
}

export async function getProjectBookTree(projectId: string): Promise<ProjectBookFileNode[]> {
  const response = await requestJSON<ProjectBookTreeEnvelope>(`${projectBookURL(projectId)}/tree`)
  assertProjectScope(projectId, response.project_id)
  return Array.isArray(response.tree) ? response.tree : []
}

export async function getProjectBookSummary(projectId: string): Promise<WorkspaceSummary> {
  const response = await requestJSON<ProjectBookSummaryEnvelope>(`${projectBookURL(projectId)}/summary`)
  assertProjectScope(projectId, response.project_id)
  return {
    ...response.summary,
    chapters: Array.isArray(response.summary?.chapters) ? response.summary.chapters : [],
    chapter_plans: Array.isArray(response.summary?.chapter_plans) ? response.summary.chapter_plans : [],
  }
}

export async function exportProjectBook(
  projectId: string,
  input: { format: BookExportFormat } & BookExportScope,
): Promise<BookExportFile> {
  const params = buildBookExportParams(input)
  return fetchBookExportFile(`${projectBookURL(projectId)}/export?${params.toString()}`, input.format)
}

export async function setProjectChapterConfirmed(projectId: string, path: string, confirmed: boolean) {
  const response = await requestJSON<{ project_id: string; path: string; confirmed: boolean; message: string }>(
    `${projectBookURL(projectId)}/chapter-status`,
    {
      method: 'PATCH',
      headers: jsonHeaders,
      body: JSON.stringify({ path, confirmed }),
    },
  )
  assertProjectScope(projectId, response.project_id)
  return response
}

export async function setProjectChaptersConfirmed(projectId: string, paths: string[], confirmed: boolean) {
  const response = await requestJSON<{ project_id: string; paths: string[]; confirmed: boolean; message: string }>(
    `${projectBookURL(projectId)}/chapter-status`,
    {
      method: 'PATCH',
      headers: jsonHeaders,
      body: JSON.stringify({ paths, confirmed }),
    },
  )
  assertProjectScope(projectId, response.project_id)
  return response
}

function projectLoreURL(projectId: string) {
  return `${projectBookURL(projectId)}/lore/items`
}

export async function getProjectLoreItems(projectId: string): Promise<LoreItem[]> {
  const data = await requestJSON<ProjectLoreItemsEnvelope>(projectLoreURL(projectId))
  assertProjectScope(projectId, data.project_id)
  return data.items ?? []
}

export async function createProjectLoreItem(projectId: string, item: Partial<LoreItemInput>): Promise<LoreItem> {
  const response = await requestJSON<ProjectLoreItemEnvelope>(projectLoreURL(projectId), {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify(item),
  })
  assertProjectScope(projectId, response.project_id)
  if (!response.item) throw new Error('Invalid Project Lore item response')
  return response.item
}

export async function updateProjectLoreItem(
  projectId: string,
  id: string,
  item: LoreItemInput,
  baseRevision?: string,
): Promise<LoreItem> {
  const response = await requestJSON<ProjectLoreItemEnvelope>(`${projectLoreURL(projectId)}/${encodeURIComponent(id)}`, {
    method: 'PUT',
    headers: jsonHeaders,
    body: JSON.stringify(baseRevision ? { ...item, base_revision: baseRevision } : item),
  })
  assertProjectScope(projectId, response.project_id)
  if (!response.item) throw new Error('Invalid Project Lore item response')
  return response.item
}

export async function deleteProjectLoreItem(projectId: string, id: string): Promise<void> {
  const response = await requestJSON<{ project_id: string }>(
    `${projectLoreURL(projectId)}/${encodeURIComponent(id)}`,
    { method: 'DELETE' },
  )
  assertProjectScope(projectId, response.project_id)
}

export async function previewBookStructure(projectId: string, structure: ChapterStructure): Promise<StructurePreview> {
  return requestJSON(`${projectBookURL(projectId)}/structure/preview`, {
    method: 'POST', headers: jsonHeaders, body: JSON.stringify({ structure }),
  })
}

export async function applyBookStructure(projectId: string, preview: StructurePreview): Promise<StructurePreview> {
  return requestJSON(`${projectBookURL(projectId)}/structure`, {
    method: 'PUT', headers: jsonHeaders, body: JSON.stringify({ structure: preview.to, revision: preview.revision }),
  })
}

export async function insertBookChapter(projectId: string, input: ManuscriptInsertInput): Promise<ManuscriptMutationResult> {
  const response = await requestJSON<ManuscriptMutationResult>(`${projectBookURL(projectId)}/chapters/insert`, {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify(input),
  })
  if (response.project_id) assertProjectScope(projectId, response.project_id)
  return { ...response, renames: Array.isArray(response.renames) ? response.renames : [] }
}

export async function deleteBookChapter(projectId: string, path: string, renumber: boolean): Promise<ManuscriptMutationResult> {
  const response = await requestJSON<ManuscriptMutationResult>(`${projectBookURL(projectId)}/chapters/delete`, {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({ path, renumber }),
  })
  if (response.project_id) assertProjectScope(projectId, response.project_id)
  return { ...response, renames: Array.isArray(response.renames) ? response.renames : [] }
}

export async function previewBookChapterRenumber(
  projectId: string,
  mode: ChapterNumberingMode = 'auto',
): Promise<ManuscriptRenumberPreview> {
  const response = await requestJSON<ManuscriptRenumberPreview>(`${projectBookURL(projectId)}/chapters/renumber/preview`, {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({ mode }),
  })
  if (response.project_id) assertProjectScope(projectId, response.project_id)
  return { ...response, renames: Array.isArray(response.renames) ? response.renames : [] }
}

export async function applyBookChapterRenumber(
  projectId: string,
  preview: Pick<ManuscriptRenumberPreview, 'mode' | 'revision'>,
): Promise<ManuscriptRenumberPreview> {
  const response = await requestJSON<ManuscriptRenumberPreview>(`${projectBookURL(projectId)}/chapters/renumber`, {
    method: 'PUT',
    headers: jsonHeaders,
    body: JSON.stringify({ mode: preview.mode, revision: preview.revision }),
  })
  if (response.project_id) assertProjectScope(projectId, response.project_id)
  return { ...response, renames: Array.isArray(response.renames) ? response.renames : [] }
}
