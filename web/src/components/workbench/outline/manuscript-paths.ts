import type { ChapterSummary, ManuscriptPathRename } from '@/lib/api'

/** Maps a workspace-relative path across simultaneous renames (exact match, then longest directory prefix). */
export function remapManuscriptPath(path: string, renames: readonly ManuscriptPathRename[]): string {
  if (!path || renames.length === 0) return path
  let bestFrom = '', bestTo = ''
  for (const r of renames) {
    if (r.from === path) return r.to
    if (r.directory && path.startsWith(`${r.from}/`) && r.from.length > bestFrom.length) { bestFrom = r.from; bestTo = r.to }
  }
  return bestFrom ? `${bestTo}${path.slice(bestFrom.length)}` : path
}

/** Reports whether targetPath equals or sits inside ancestorPath. */
export const isManuscriptPathWithin = (ancestorPath: string, targetPath: string): boolean =>
  Boolean(ancestorPath) && (targetPath === ancestorPath || targetPath.startsWith(`${ancestorPath}/`))

/** Reports whether a path lies strictly under chapters/. */
export const isManuscriptPath = (path: string): boolean => path.startsWith('chapters/') && path.length > 'chapters/'.length

export const DEFAULT_CHAPTER_FILENAME_FORMAT = 'ch{order:05}-{chapter}-{title}.md'
export const DEFAULT_VOLUME_DIR_FORMAT = 'v{order:05}-{volume}'
export class InvalidManuscriptFormatError extends Error {}

function allocateUniquePath(existing: ReadonlySet<string>, startOrder: number, errorMessage: string, build: (order: number) => string): string {
  const attempted = new Set<string>()
  for (let order = startOrder; ; order += 1) {
    const path = build(order)
    if (!existing.has(path)) return path
    if (attempted.has(path)) throw new InvalidManuscriptFormatError(errorMessage)
    attempted.add(path)
  }
}

/** Allocates the next append-only chapter path without renaming existing prose. */
export function allocateChapterPath({ chapters, title, volumePath, format, chapterLabel }: {
  chapters: Pick<ChapterSummary, 'path' | 'index'>[]; title: string; volumePath: string; format?: string; chapterLabel: (order: number) => string
}) {
  return allocateUniquePath(new Set(chapters.map((c) => c.path)), Math.max(0, ...chapters.map((c) => c.index)) + 1, 'Chapter filename format cannot allocate a unique path', (order) => {
    const filename = formatName(format || DEFAULT_CHAPTER_FILENAME_FORMAT, { order, chapter: chapterLabel(order), title })
    if (!/\.(?:md|txt)$/i.test(filename)) throw new InvalidManuscriptFormatError('Chapter files must use .md or .txt')
    return `${volumePath || 'chapters'}/${filename}`
  })
}

/** Allocates a new volume directory; the caller creates its first chapter at the returned path. */
export function allocateVolumePath({ volumePaths, title, format }: { volumePaths: readonly string[]; title: string; format?: string }) {
  const existing = new Set(volumePaths.filter((p) => p !== 'chapters'))
  const startOrder = Math.max(existing.size, ...Array.from(existing, (p) => Number(/(?:^|\/)v(\d{5})(?:[-_ ]|$)/i.exec(p)?.[1] ?? 0))) + 1
  return allocateUniquePath(existing, startOrder, 'Volume directory format cannot allocate a unique path', (order) =>
    `chapters/${formatName(format || DEFAULT_VOLUME_DIR_FORMAT, { order, volume: title })}`,
  )
}

function formatName(format: string, values: { order: number; chapter?: string; title?: string; volume?: string }) {
  const chapter = safeFilenamePart(values.chapter || ''), title = safeFilenamePart(values.title || ''), volume = safeFilenamePart(values.volume || '')
  if ((values.title !== undefined && !title) || (values.volume !== undefined && !volume)) throw new InvalidManuscriptFormatError('The manuscript title cannot form a filename')
  const name = format.trim()
    .replace(/\{order(?::0?(\d+))?\}/g, (_m, w: string | undefined) => (w ? String(values.order).padStart(Number(w), '0') : String(values.order)))
    .replaceAll('{chapter}', chapter).replaceAll('{title}', title).replaceAll('{volume}', volume).trim()
  if (!name || name === '.' || name === '..' || name.startsWith('.') || name.length > 240 || /[\\/:*?"<>|{}\0]/.test(name)) {
    throw new InvalidManuscriptFormatError('The manuscript naming format is invalid')
  }
  return name
}

function safeFilenamePart(input: string) {
  return Array.from(input.trim()).reduce((result, char) => {
    if (/[\\/:*?"<>|\s]/u.test(char)) return result.endsWith('-') ? result : `${result}-`
    return result.length >= 48 ? result : result + char
  }, '').replace(/^[-.]+|[-.]+$/g, '')
}
