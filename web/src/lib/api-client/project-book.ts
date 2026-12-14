import { requestJSON, sendJSON } from './client'
import { buildBookExportParams, fetchBookExportFile, type BookExportFile, type BookExportFormat, type BookExportScope } from './books'
import { assertProjectScope } from './project-scope'
import type {
  ChapterNumberingMode, ChapterStructure, LoreItem, LoreItemInput,
  ManuscriptInsertInput, ManuscriptMutationResult, ManuscriptRenumberPreview, StructurePreview, WorkspaceSummary,
} from './types'

export interface ProjectBookFileNode { name: string; type: 'file' | 'dir'; children?: ProjectBookFileNode[] }
export interface ProjectBookSnapshot { project_id: string; workspace: string; tree: ProjectBookFileNode[]; summary: WorkspaceSummary }

const projectBookURL = (projectId: string) => `/api/projects/${encodeURIComponent(projectId)}/book`
const projectLoreURL = (projectId: string) => `${projectBookURL(projectId)}/lore/items`
const normalizeSummary = (summary: WorkspaceSummary): WorkspaceSummary => ({
  ...summary,
  chapters: Array.isArray(summary?.chapters) ? summary.chapters : [],
  chapter_plans: Array.isArray(summary?.chapter_plans) ? summary.chapter_plans : [],
})

async function scopedBookMutation<T extends { project_id?: string; renames?: ManuscriptMutationResult['renames'] }>(
  projectId: string, url: string, method: 'POST' | 'PUT', body: unknown,
): Promise<T> {
  const res = await sendJSON<T>(url, method, body)
  if (res.project_id) assertProjectScope(projectId, res.project_id)
  return { ...res, renames: Array.isArray(res.renames) ? res.renames : [] }
}

export async function getProjectBookSnapshot(projectId: string): Promise<ProjectBookSnapshot> {
  const s = await requestJSON<ProjectBookSnapshot>(projectBookURL(projectId))
  assertProjectScope(projectId, s.project_id)
  return { ...s, tree: Array.isArray(s.tree) ? s.tree : [], summary: normalizeSummary(s.summary) }
}

export async function getProjectBookTree(projectId: string): Promise<ProjectBookFileNode[]> {
  const res = await requestJSON<{ project_id: string; tree: ProjectBookFileNode[] }>(`${projectBookURL(projectId)}/tree`)
  assertProjectScope(projectId, res.project_id)
  return Array.isArray(res.tree) ? res.tree : []
}

export async function getProjectBookSummary(projectId: string): Promise<WorkspaceSummary> {
  const res = await requestJSON<{ project_id: string; summary: WorkspaceSummary }>(`${projectBookURL(projectId)}/summary`)
  assertProjectScope(projectId, res.project_id)
  return normalizeSummary(res.summary)
}

export const exportProjectBook = (projectId: string, input: { format: BookExportFormat } & BookExportScope): Promise<BookExportFile> =>
  fetchBookExportFile(`${projectBookURL(projectId)}/export?${buildBookExportParams(input)}`, input.format)

export async function setProjectChapterConfirmed(projectId: string, path: string, confirmed: boolean) {
  const res = await sendJSON<{ project_id: string; path: string; confirmed: boolean; message: string }>(`${projectBookURL(projectId)}/chapter-status`, 'PATCH', { path, confirmed })
  assertProjectScope(projectId, res.project_id)
  return res
}

export async function getProjectLoreItems(projectId: string): Promise<LoreItem[]> {
  const data = await requestJSON<{ project_id: string; items?: LoreItem[] }>(projectLoreURL(projectId))
  assertProjectScope(projectId, data.project_id)
  return data.items ?? []
}

async function expectLoreItem(projectId: string, promise: Promise<{ project_id: string; item?: LoreItem }>): Promise<LoreItem> {
  const res = await promise
  assertProjectScope(projectId, res.project_id)
  if (!res.item) throw new Error('Invalid Project Lore item response')
  return res.item
}

export const createProjectLoreItem = (projectId: string, item: Partial<LoreItemInput>) =>
  expectLoreItem(projectId, sendJSON(projectLoreURL(projectId), 'POST', item))

export const updateProjectLoreItem = (projectId: string, id: string, item: LoreItemInput, baseRevision?: string) =>
  expectLoreItem(projectId, sendJSON(`${projectLoreURL(projectId)}/${encodeURIComponent(id)}`, 'PUT', baseRevision ? { ...item, base_revision: baseRevision } : item))

export async function deleteProjectLoreItem(projectId: string, id: string): Promise<void> {
  const res = await sendJSON<{ project_id: string }>(`${projectLoreURL(projectId)}/${encodeURIComponent(id)}`, 'DELETE')
  assertProjectScope(projectId, res.project_id)
}

export const previewBookStructure = (projectId: string, structure: ChapterStructure) =>
  sendJSON<StructurePreview>(`${projectBookURL(projectId)}/structure/preview`, 'POST', { structure })

export const applyBookStructure = (projectId: string, preview: StructurePreview) =>
  sendJSON<StructurePreview>(`${projectBookURL(projectId)}/structure`, 'PUT', { structure: preview.to, revision: preview.revision })

export const insertBookChapter = (projectId: string, input: ManuscriptInsertInput) =>
  scopedBookMutation<ManuscriptMutationResult>(projectId, `${projectBookURL(projectId)}/chapters/insert`, 'POST', input)

export const deleteBookChapter = (projectId: string, path: string, renumber: boolean) =>
  scopedBookMutation<ManuscriptMutationResult>(projectId, `${projectBookURL(projectId)}/chapters/delete`, 'POST', { path, renumber })

export const previewBookChapterRenumber = (projectId: string, mode: ChapterNumberingMode = 'auto') =>
  scopedBookMutation<ManuscriptRenumberPreview>(projectId, `${projectBookURL(projectId)}/chapters/renumber/preview`, 'POST', { mode })

export const applyBookChapterRenumber = (projectId: string, preview: Pick<ManuscriptRenumberPreview, 'mode' | 'revision'>) =>
  scopedBookMutation<ManuscriptRenumberPreview>(projectId, `${projectBookURL(projectId)}/chapters/renumber`, 'PUT', { mode: preview.mode, revision: preview.revision })
