import { fetchAPI, parseSSEStream, readErrorMessage, requestJSON, sendJSON } from './client'
import { assertProjectScope } from './project-scope'
import type {
  BookCoverResult, BookMeta, BookRecord, BookSortMode, BookshelfResult, ChapterNumberingMode, ChapterStructure,
  LoreItem, LoreItemInput, ManuscriptInsertInput, ManuscriptMutationResult, ManuscriptRenumberPreview,
  NovelImportResult, SSEEvent, StructurePreview, WorkspaceSummary,
} from './types'

export type BookExportFormat = 'txt'
export interface BookExportScope { target?: string; from?: string; to?: string }
export interface BookExportFile { filename: string; blob: Blob }
export interface ProjectBookFileNode { name: string; type: 'file' | 'dir'; children?: ProjectBookFileNode[] }
export interface ProjectBookSnapshot { project_id: string; workspace: string; tree: ProjectBookFileNode[]; summary: WorkspaceSummary }

const projectBookURL = (projectId: string) => `/api/projects/${encodeURIComponent(projectId)}/book`
const projectLoreURL = (projectId: string) => `${projectBookURL(projectId)}/lore/items`
const normalizeSummary = (summary: WorkspaceSummary): WorkspaceSummary => ({
  ...summary, chapters: Array.isArray(summary?.chapters) ? summary.chapters : [], chapter_plans: Array.isArray(summary?.chapter_plans) ? summary.chapter_plans : [],
})

export async function getBookshelf(): Promise<BookshelfResult> {
  const data = await requestJSON<Partial<BookshelfResult>>('/api/books')
  return { books: data.books || [], sort_mode: data.sort_mode === 'manual' ? 'manual' : 'recent' }
}
export const getBooks = async (): Promise<BookRecord[]> => (await getBookshelf()).books
export const removeBook = (path: string) => sendJSON<{ message: string; workspace: string }>('/api/books/remove', 'POST', { path })
export const reorderBooks = (paths: string[]) => sendJSON<{ message: string }>('/api/books/reorder', 'POST', { paths })
export const setBookSortMode = (mode: BookSortMode) => sendJSON<{ message: string }>('/api/books/sort-mode', 'POST', { mode })
export const createBook = (title: string, author?: string, description?: string, structure: ChapterStructure = 'chapters') =>
  sendJSON<{ project_id: string; workspace: string; book_meta: BookMeta }>('/api/books/create', 'POST', { title, author: author ?? '', description: description ?? '', structure })
export const getBookInfo = (path: string) => requestJSON<BookMeta>(`/api/books/info?path=${encodeURIComponent(path)}`)
export const updateBookInfo = (path: string, title: string, author: string, description: string) =>
  sendJSON<BookMeta>('/api/books/info', 'PUT', { path, title, author, description })
export const bookCoverURL = (path: string, version?: string) => `/api/books/cover?${new URLSearchParams(version ? { path, v: version } : { path })}`

export const generateBookCover = (input: { path: string; mode?: 'agent' | 'custom'; commandId?: string; prompt?: string; imagePresetId?: string; instruction?: string; profileId?: string }) =>
  sendJSON<BookCoverResult>('/api/books/cover/generate', 'POST', {
    path: input.path, mode: input.mode || 'agent', command_id: input.commandId || '', prompt: input.prompt || '',
    image_preset_id: input.imagePresetId || '', instruction: input.instruction || '', profile_id: input.profileId || '',
  }, { timeoutMs: 0 })

export function uploadBookCover(path: string, file: File): Promise<BookCoverResult> {
  const form = new FormData(); form.append('path', path); form.append('file', file)
  return requestJSON('/api/books/cover/upload', { method: 'POST', body: form, timeoutMs: 60_000 })
}

type NovelImportOptions = { structure?: ChapterStructure; bookTitle?: string; author?: string; description?: string; sampleChars?: number; splitRegex?: string; splitStrategy?: string }
function novelImportForm(file: File, o: NovelImportOptions) {
  const form = new FormData()
  form.append('file', file)
  for (const [k, v] of [['structure', o.structure], ['book_title', o.bookTitle], ['author', o.author], ['description', o.description], ['split_strategy', o.splitStrategy]] as const) if (v) form.append(k, v)
  if (o.sampleChars !== undefined) form.append('sample_chars', String(o.sampleChars))
  if (o.splitRegex !== undefined) form.append('split_regex', o.splitRegex)
  return form
}

export async function previewNovelImportStream(file: File, options: Pick<NovelImportOptions, 'structure' | 'sampleChars' | 'splitRegex' | 'splitStrategy'> = {}): Promise<ReadableStream<SSEEvent>> {
  const res = await fetchAPI('/api/books/import-novel/preview/stream', { method: 'POST', body: novelImportForm(file, options) })
  if (!res.ok) { const data = await res.json().catch(() => ({})); throw new Error(data.error || `HTTP ${res.status}`) }
  if (!res.body) throw new Error('No response body')
  return parseSSEStream(res.body)
}
export const importNovel = (file: File, options: NovelImportOptions = {}) =>
  requestJSON<NovelImportResult>('/api/books/import-novel', { method: 'POST', body: novelImportForm(file, options), timeoutMs: 0 })

export function buildBookExportParams(input: { format: BookExportFormat } & BookExportScope): URLSearchParams {
  const params = new URLSearchParams({ format: input.format })
  for (const k of ['target', 'from', 'to'] as const) if (input[k]) params.set(k, input[k]!)
  return params
}

export async function fetchBookExportFile(url: string, format: BookExportFormat): Promise<BookExportFile> {
  const res = await fetchAPI(url)
  if (!res.ok) throw new Error(await readErrorMessage(res))
  const header = res.headers.get('Content-Disposition') || ''
  const encoded = /filename\*=UTF-8''([^;]+)/i.exec(header)?.[1]
  let filename = ''
  if (encoded) { try { filename = decodeURIComponent(encoded) } catch { filename = encoded } }
  else filename = /filename="([^"]+)"/i.exec(header)?.[1] || /filename=([^;]+)/i.exec(header)?.[1]?.trim() || ''
  return { filename: filename || `book.${format}`, blob: await res.blob() }
}

export function downloadBookExport(file: BookExportFile) {
  const href = URL.createObjectURL(file.blob)
  const link = Object.assign(document.createElement('a'), { href, download: file.filename })
  document.body.appendChild(link); link.click(); link.remove()
  window.setTimeout(() => URL.revokeObjectURL(href), 0)
}

async function scopedBookMutation<T extends { project_id?: string; renames?: ManuscriptMutationResult['renames'] }>(projectId: string, url: string, method: 'POST' | 'PUT', body: unknown): Promise<T> {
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
export const exportProjectBook = (projectId: string, input: { format: BookExportFormat } & BookExportScope) =>
  fetchBookExportFile(`${projectBookURL(projectId)}/export?${buildBookExportParams(input)}`, input.format)
export async function setProjectChapterConfirmed(projectId: string, path: string, confirmed: boolean) {
  const res = await sendJSON<{ project_id: string; path: string; confirmed: boolean; message: string }>(`${projectBookURL(projectId)}/chapter-status`, 'PATCH', { path, confirmed })
  assertProjectScope(projectId, res.project_id); return res
}
export async function setProjectChaptersConfirmed(projectId: string, paths: string[], confirmed: boolean) {
  const res = await sendJSON<{ project_id: string; paths: string[]; confirmed: boolean; message: string }>(`${projectBookURL(projectId)}/chapter-status`, 'PATCH', { paths, confirmed })
  assertProjectScope(projectId, res.project_id); return res
}
export async function getProjectLoreItems(projectId: string): Promise<LoreItem[]> {
  const data = await requestJSON<{ project_id: string; items?: LoreItem[] }>(projectLoreURL(projectId))
  assertProjectScope(projectId, data.project_id); return data.items ?? []
}
async function expectLoreItem(projectId: string, promise: Promise<{ project_id: string; item?: LoreItem }>): Promise<LoreItem> {
  const res = await promise
  assertProjectScope(projectId, res.project_id)
  if (!res.item) throw new Error('Invalid Project Lore item response')
  return res.item
}
export const createProjectLoreItem = (projectId: string, item: Partial<LoreItemInput>) => expectLoreItem(projectId, sendJSON(projectLoreURL(projectId), 'POST', item))
export const updateProjectLoreItem = (projectId: string, id: string, item: LoreItemInput, baseRevision?: string) =>
  expectLoreItem(projectId, sendJSON(`${projectLoreURL(projectId)}/${encodeURIComponent(id)}`, 'PUT', baseRevision ? { ...item, base_revision: baseRevision } : item))
export async function deleteProjectLoreItem(projectId: string, id: string): Promise<void> {
  assertProjectScope(projectId, (await sendJSON<{ project_id: string }>(`${projectLoreURL(projectId)}/${encodeURIComponent(id)}`, 'DELETE')).project_id)
}
export const previewBookStructure = (projectId: string, structure: ChapterStructure) => sendJSON<StructurePreview>(`${projectBookURL(projectId)}/structure/preview`, 'POST', { structure })
export const applyBookStructure = (projectId: string, preview: StructurePreview) => sendJSON<StructurePreview>(`${projectBookURL(projectId)}/structure`, 'PUT', { structure: preview.to, revision: preview.revision })
export const insertBookChapter = (projectId: string, input: ManuscriptInsertInput) => scopedBookMutation<ManuscriptMutationResult>(projectId, `${projectBookURL(projectId)}/chapters/insert`, 'POST', input)
export const deleteBookChapter = (projectId: string, path: string, renumber: boolean) => scopedBookMutation<ManuscriptMutationResult>(projectId, `${projectBookURL(projectId)}/chapters/delete`, 'POST', { path, renumber })
export const previewBookChapterRenumber = (projectId: string, mode: ChapterNumberingMode = 'auto') => scopedBookMutation<ManuscriptRenumberPreview>(projectId, `${projectBookURL(projectId)}/chapters/renumber/preview`, 'POST', { mode })
export const applyBookChapterRenumber = (projectId: string, preview: Pick<ManuscriptRenumberPreview, 'mode' | 'revision'>) => scopedBookMutation<ManuscriptRenumberPreview>(projectId, `${projectBookURL(projectId)}/chapters/renumber`, 'PUT', { mode: preview.mode, revision: preview.revision })
