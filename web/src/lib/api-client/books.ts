import { fetchAPI, parseSSEStream, readErrorMessage, requestJSON, sendJSON } from './client'
import type { ChapterStructure, BookCoverResult, BookMeta, BookRecord, BookSortMode, BookshelfResult, NovelImportResult, SSEEvent } from './types'

export type BookExportFormat = 'txt'
export interface BookExportScope { target?: string; from?: string; to?: string }
export interface BookExportFile { filename: string; blob: Blob }

export async function getBookshelf(): Promise<BookshelfResult> {
  const data = await requestJSON<Partial<BookshelfResult>>('/api/books')
  return { books: data.books || [], sort_mode: data.sort_mode === 'manual' ? 'manual' : 'recent' }
}

export const getBooks = async (): Promise<BookRecord[]> => (await getBookshelf()).books
export const removeBook = (path: string) => sendJSON<{ message: string; workspace: string }>('/api/books/remove', 'POST', { path })
export const reorderBooks = (paths: string[]) => sendJSON<{ message: string }>('/api/books/reorder', 'POST', { paths })
export const setBookSortMode = (mode: BookSortMode) => sendJSON<{ message: string }>('/api/books/sort-mode', 'POST', { mode })

function novelImportForm(file: File, options: {
  structure?: ChapterStructure; bookTitle?: string; author?: string; description?: string
  sampleChars?: number; splitRegex?: string; splitStrategy?: string
}) {
  const form = new FormData()
  form.append('file', file)
  if (options.structure) form.append('structure', options.structure)
  if (options.bookTitle) form.append('book_title', options.bookTitle)
  if (options.author) form.append('author', options.author)
  if (options.description) form.append('description', options.description)
  if (options.sampleChars !== undefined) form.append('sample_chars', String(options.sampleChars))
  if (options.splitRegex !== undefined) form.append('split_regex', options.splitRegex)
  if (options.splitStrategy) form.append('split_strategy', options.splitStrategy)
  return form
}

export async function previewNovelImportStream(
  file: File,
  options: { structure?: ChapterStructure; sampleChars?: number; splitRegex?: string; splitStrategy?: string } = {},
): Promise<ReadableStream<SSEEvent>> {
  const res = await fetchAPI('/api/books/import-novel/preview/stream', { method: 'POST', body: novelImportForm(file, options) })
  if (!res.ok) { const data = await res.json().catch(() => ({})); throw new Error(data.error || `HTTP ${res.status}`) }
  if (!res.body) throw new Error('No response body')
  return parseSSEStream(res.body)
}

export const importNovel = (
  file: File,
  options: { structure?: ChapterStructure; bookTitle?: string; author?: string; description?: string; sampleChars?: number; splitRegex?: string; splitStrategy?: string } = {},
) => requestJSON<NovelImportResult>('/api/books/import-novel', { method: 'POST', body: novelImportForm(file, options) })

export const createBook = (title: string, author?: string, description?: string, structure: ChapterStructure = 'chapters') =>
  sendJSON<{ project_id: string; workspace: string; book_meta: BookMeta }>('/api/books/create', 'POST', { title, author: author ?? '', description: description ?? '', structure })

export const getBookInfo = (path: string) => requestJSON<BookMeta>(`/api/books/info?path=${encodeURIComponent(path)}`)
export const updateBookInfo = (path: string, title: string, author: string, description: string) =>
  sendJSON<BookMeta>('/api/books/info', 'PUT', { path, title, author, description })

export function bookCoverURL(path: string, version?: string): string {
  const params = new URLSearchParams({ path })
  if (version) params.set('v', version)
  return `/api/books/cover?${params}`
}

export const generateBookCover = (input: {
  path: string; mode?: 'agent' | 'custom'; commandId?: string; prompt?: string
  imagePresetId?: string; instruction?: string; profileId?: string
}) => sendJSON<BookCoverResult>('/api/books/cover/generate', 'POST', {
  path: input.path, mode: input.mode || 'agent', command_id: input.commandId || '', prompt: input.prompt || '',
  image_preset_id: input.imagePresetId || '', instruction: input.instruction || '', profile_id: input.profileId || '',
})

export function uploadBookCover(path: string, file: File): Promise<BookCoverResult> {
  const form = new FormData()
  form.append('path', path)
  form.append('file', file)
  return requestJSON('/api/books/cover/upload', { method: 'POST', body: form })
}

export function buildBookExportParams(input: { format: BookExportFormat } & BookExportScope): URLSearchParams {
  const params = new URLSearchParams({ format: input.format })
  if (input.target) params.set('target', input.target)
  if (input.from) params.set('from', input.from)
  if (input.to) params.set('to', input.to)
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
  document.body.appendChild(link)
  link.click()
  link.remove()
  window.setTimeout(() => URL.revokeObjectURL(href), 0)
}
