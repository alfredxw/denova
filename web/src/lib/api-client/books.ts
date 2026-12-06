import { fetchAPI, jsonHeaders, parseSSEStream, readErrorMessage, requestJSON } from './client'
import type { ChapterStructure, BookCoverResult, BookMeta, BookRecord, BookSortMode, BookshelfResult, NovelImportResult, SSEEvent } from './types'

export type BookExportFormat = 'txt'

export interface BookExportScope {
  target?: string
  from?: string
  to?: string
}

export interface BookExportFile {
  filename: string
  blob: Blob
}

export async function getBookshelf(): Promise<BookshelfResult> {
  const data = await requestJSON<Partial<BookshelfResult>>('/api/books')
  return {
    books: data.books || [],
    sort_mode: data.sort_mode === 'manual' ? 'manual' : 'recent',
  }
}

export async function getBooks(): Promise<BookRecord[]> {
  return (await getBookshelf()).books
}

export async function removeBook(path: string): Promise<{ message: string; workspace: string }> {
  return requestJSON('/api/books/remove', {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({ path }),
  })
}

export async function reorderBooks(paths: string[]): Promise<{ message: string }> {
  return requestJSON('/api/books/reorder', {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({ paths }),
  })
}

export async function setBookSortMode(mode: BookSortMode): Promise<{ message: string }> {
  return requestJSON('/api/books/sort-mode', {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({ mode }),
  })
}

export async function previewNovelImportStream(
  file: File,
  options: { structure?: ChapterStructure; sampleChars?: number; splitRegex?: string; splitStrategy?: string } = {},
): Promise<ReadableStream<SSEEvent>> {
  const form = new FormData()
  form.append('file', file)
  if ('structure' in options && options.structure) form.append('structure', options.structure)
  if (options.sampleChars !== undefined) form.append('sample_chars', String(options.sampleChars))
  if (options.splitRegex !== undefined) form.append('split_regex', options.splitRegex)
  if (options.splitStrategy) form.append('split_strategy', options.splitStrategy)
  const res = await fetchAPI('/api/books/import-novel/preview/stream', {
    method: 'POST',
    body: form,
  })
  if (!res.ok) {
    const data = await res.json().catch(() => ({}))
    throw new Error(data.error || `HTTP ${res.status}`)
  }
  if (!res.body) throw new Error('No response body')
  return parseSSEStream(res.body)
}

export async function importNovel(
  file: File,
  options: { structure?: ChapterStructure; bookTitle?: string; author?: string; description?: string; sampleChars?: number; splitRegex?: string; splitStrategy?: string } = {},
): Promise<NovelImportResult> {
  const form = new FormData()
  form.append('file', file)
  if ('structure' in options && options.structure) form.append('structure', options.structure)
  if (options.bookTitle) form.append('book_title', options.bookTitle)
  if (options.author) form.append('author', options.author)
  if (options.description) form.append('description', options.description)
  if (options.sampleChars !== undefined) form.append('sample_chars', String(options.sampleChars))
  if (options.splitRegex !== undefined) form.append('split_regex', options.splitRegex)
  if (options.splitStrategy) form.append('split_strategy', options.splitStrategy)
  return requestJSON('/api/books/import-novel', {
    method: 'POST',
    body: form,
  })
}

export async function createBook(title: string, author?: string, description?: string, structure: ChapterStructure = 'chapters'): Promise<{ project_id: string; workspace: string; book_meta: BookMeta }> {
  return requestJSON('/api/books/create', {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({ title, author: author ?? '', description: description ?? '', structure }),
  })
}

export async function getBookInfo(path: string): Promise<BookMeta> {
  return requestJSON(`/api/books/info?path=${encodeURIComponent(path)}`)
}

export async function updateBookInfo(path: string, title: string, author: string, description: string): Promise<BookMeta> {
  return requestJSON('/api/books/info', {
    method: 'PUT',
    headers: jsonHeaders,
    body: JSON.stringify({ path, title, author, description }),
  })
}

export function bookCoverURL(path: string, version?: string): string {
  const params = new URLSearchParams({ path })
  if (version) params.set('v', version)
  return `/api/books/cover?${params.toString()}`
}

export async function generateBookCover(input: {
  path: string
  mode?: 'agent' | 'custom'
  commandId?: string
  prompt?: string
  imagePresetId?: string
  instruction?: string
  profileId?: string
}): Promise<BookCoverResult> {
  return requestJSON('/api/books/cover/generate', {
    method: 'POST',
    headers: jsonHeaders,
    body: JSON.stringify({
      path: input.path,
      mode: input.mode || 'agent',
      command_id: input.commandId || '',
      prompt: input.prompt || '',
      image_preset_id: input.imagePresetId || '',
      instruction: input.instruction || '',
      profile_id: input.profileId || '',
    }),
  })
}

export async function uploadBookCover(path: string, file: File): Promise<BookCoverResult> {
  const form = new FormData()
  form.append('path', path)
  form.append('file', file)
  return requestJSON('/api/books/cover/upload', {
    method: 'POST',
    body: form,
  })
}

export async function exportBook(input: { path: string; format: BookExportFormat } & BookExportScope): Promise<BookExportFile> {
  const params = buildBookExportParams(input)
  params.set('path', input.path)
  return fetchBookExportFile(`/api/books/export?${params.toString()}`, input.format)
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
  if (!res.ok) {
    throw new Error(await readErrorMessage(res))
  }
  const filename = filenameFromContentDisposition(res.headers.get('Content-Disposition')) || `book.${format}`
  return { filename, blob: await res.blob() }
}

export function downloadBookExport(file: BookExportFile) {
  const href = URL.createObjectURL(file.blob)
  const link = document.createElement('a')
  link.href = href
  link.download = file.filename
  document.body.appendChild(link)
  link.click()
  link.remove()
  window.setTimeout(() => URL.revokeObjectURL(href), 0)
}

function filenameFromContentDisposition(header: string | null): string {
  if (!header) return ''
  const encoded = /filename\*=UTF-8''([^;]+)/i.exec(header)
  if (encoded?.[1]) {
    try {
      return decodeURIComponent(encoded[1])
    } catch {
      return encoded[1]
    }
  }
  const quoted = /filename="([^"]+)"/i.exec(header)
  if (quoted?.[1]) return quoted[1]
  const plain = /filename=([^;]+)/i.exec(header)
  return plain?.[1]?.trim() || ''
}
