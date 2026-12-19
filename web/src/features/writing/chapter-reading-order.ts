import type { ChapterSummary, ManuscriptNode } from '@/lib/api'

/**
 * Flattens the manuscript tree into the reading order shown by the outline.
 * Manuscript nodes decide the order; `chapters` decides which nodes actually exist
 * as readable chapters. When no manuscript tree is available, keep the summary order.
 */
export function buildReadingOrder(
  chapters: readonly ChapterSummary[],
  manuscript?: readonly ManuscriptNode[] | null,
): ChapterSummary[] {
  if (!manuscript || manuscript.length === 0) return [...chapters]

  const chapterByPath = new Map(chapters.map((chapter) => [chapter.path, chapter]))
  const order: ChapterSummary[] = []
  const visit = (nodes: readonly ManuscriptNode[]) => {
    for (const node of nodes) {
      if (node.directory) {
        if (node.children?.length) visit(node.children)
        continue
      }
      const chapter = chapterByPath.get(node.path)
      if (chapter) order.push(chapter)
    }
  }
  visit(manuscript)
  return order
}

/** Returns the chapter immediately after `currentPath`, or null at the end/unknown path. */
export function nextReadingChapter(
  order: readonly ChapterSummary[],
  currentPath: string | null | undefined,
): ChapterSummary | null {
  if (!currentPath) return null
  const index = order.findIndex((chapter) => chapter.path === currentPath)
  if (index < 0 || index + 1 >= order.length) return null
  return order[index + 1] ?? null
}

/** Returns the chapter immediately before `currentPath`, or null at the start/unknown path. */
export function previousReadingChapter(
  order: readonly ChapterSummary[],
  currentPath: string | null | undefined,
): ChapterSummary | null {
  if (!currentPath) return null
  const index = order.findIndex((chapter) => chapter.path === currentPath)
  if (index <= 0) return null
  return order[index - 1] ?? null
}
