import type { ChapterSummary, ManuscriptNode, WorkspaceSummary } from '@/lib/api'

export type BookExportMode = 'full' | 'node' | 'range'

export const ALL_RANGE_CONTAINER = '__all__'

export interface ExportOutlineNode {
  path: string
  title: string
  directory: boolean
  depth: number
  parentPath: string | null
  breadcrumb: string
  entry: number
  exit: number
  leafCount: number
  nonEmptyCount: number
  words: number
  children: ExportOutlineNode[]
}

export interface ExportOutlineIndex {
  roots: ExportOutlineNode[]
  byPath: Map<string, ExportOutlineNode>
  expandableDirectories: ExportOutlineNode[]
  rangeContainers: ExportOutlineNode[]
  leaves: ExportOutlineNode[]
  totalNodes: number
  totalLeaves: number
  totalNonEmpty: number
  totalWords: number
}

export interface VisibleOutlineRow {
  node: ExportOutlineNode
  hasChildren: boolean
  expanded: boolean
  withinSelected: boolean
}

export interface ExportSelectionStats {
  leafCount: number
  nonEmptyCount: number
  emptyCount: number
  words: number
}

export function buildExportOutlineIndex(
  summary: Pick<WorkspaceSummary, 'manuscript' | 'chapters'>,
): ExportOutlineIndex {
  const chaptersByPath = new Map<string, ChapterSummary>()
  for (const chapter of summary.chapters) {
    chaptersByPath.set(chapter.path, chapter)
  }
  const sourceRoots = Array.isArray(summary.manuscript)
    ? summary.manuscript
    : fallbackManuscriptFromChapters(summary.chapters)

  const byPath = new Map<string, ExportOutlineNode>()
  const expandableDirectories: ExportOutlineNode[] = []
  const rangeContainers: ExportOutlineNode[] = []
  const leaves: ExportOutlineNode[] = []
  let seq = 0

  const visit = (
    items: ManuscriptNode[],
    depth: number,
    parentPath: string | null,
    parentTitles: string[],
  ): ExportOutlineNode[] => {
    const result: ExportOutlineNode[] = []
    for (const item of items) {
      seq += 1
      const entry = seq
      const breadcrumbParts = [...parentTitles, item.title]
      const breadcrumb = breadcrumbParts.join(' / ')
      const children = item.directory && Array.isArray(item.children)
        ? visit(item.children, depth + 1, item.path, breadcrumbParts)
        : []
      const exit = seq

      let leafCount = 0
      let nonEmptyCount = 0
      let words = 0
      if (item.directory) {
        for (const child of children) {
          leafCount += child.leafCount
          nonEmptyCount += child.nonEmptyCount
          words += child.words
        }
      } else {
        const chapter = chaptersByPath.get(item.path)
        leafCount = 1
        words = chapter?.words ?? 0
        nonEmptyCount = words > 0 ? 1 : 0
      }

      const node: ExportOutlineNode = {
        path: item.path,
        title: item.title,
        directory: item.directory,
        depth,
        parentPath,
        breadcrumb,
        entry,
        exit,
        leafCount,
        nonEmptyCount,
        words,
        children,
      }
      byPath.set(node.path, node)
      if (!node.directory) {
        leaves.push(node)
      }
      result.push(node)
    }
    return result
  }

  const roots = visit(sourceRoots, 0, null, [])

  const collectContainers = (items: ExportOutlineNode[]) => {
    for (const node of items) {
      if (node.directory && node.children.length > 0) {
        expandableDirectories.push(node)
        rangeContainers.push(node)
        collectContainers(node.children)
      }
    }
  }
  collectContainers(roots)

  let totalLeaves = 0
  let totalNonEmpty = 0
  let totalWords = 0
  for (const root of roots) {
    totalLeaves += root.leafCount
    totalNonEmpty += root.nonEmptyCount
    totalWords += root.words
  }

  return {
    roots,
    byPath,
    expandableDirectories,
    rangeContainers,
    leaves,
    totalNodes: byPath.size,
    totalLeaves,
    totalNonEmpty,
    totalWords,
  }
}

export function ancestorPathsOf(index: ExportOutlineIndex, path: string): string[] {
  const ancestors: string[] = []
  let current = index.byPath.get(path)?.parentPath ?? null
  while (current) {
    ancestors.push(current)
    current = index.byPath.get(current)?.parentPath ?? null
  }
  return ancestors
}

export function flattenVisibleOutlineRows(
  index: ExportOutlineIndex,
  expandedPaths: ReadonlySet<string>,
  selectedPath: string,
  query: string,
): VisibleOutlineRow[] {
  const normalizedQuery = query.trim().toLowerCase()
  const selectedNode = selectedPath ? index.byPath.get(selectedPath) : undefined
  const rows: VisibleOutlineRow[] = []

  const isWithinSelected = (node: ExportOutlineNode): boolean => {
    if (!selectedNode || node.path === selectedNode.path) return false
    return node.entry > selectedNode.entry && node.entry <= selectedNode.exit
  }

  if (!normalizedQuery) {
    const walk = (items: ExportOutlineNode[]) => {
      for (const node of items) {
        const hasChildren = node.directory && node.children.length > 0
        const expanded = hasChildren && expandedPaths.has(node.path)
        rows.push({ node, hasChildren, expanded, withinSelected: isWithinSelected(node) })
        if (expanded) walk(node.children)
      }
    }
    walk(index.roots)
    return rows
  }

  const selfMatches = (node: ExportOutlineNode): boolean => (
    node.title.toLowerCase().includes(normalizedQuery)
    || node.path.toLowerCase().includes(normalizedQuery)
  )

  const descendantMatchCache = new Map<string, boolean>()
  const hasMatchingDescendant = (node: ExportOutlineNode): boolean => {
    const cached = descendantMatchCache.get(node.path)
    if (cached !== undefined) return cached
    let matched = false
    for (const child of node.children) {
      if (selfMatches(child) || hasMatchingDescendant(child)) {
        matched = true
        break
      }
    }
    descendantMatchCache.set(node.path, matched)
    return matched
  }

  const walkFiltered = (items: ExportOutlineNode[], ancestorMatched: boolean) => {
    for (const node of items) {
      const ownMatch = selfMatches(node)
      const childMatch = hasMatchingDescendant(node)
      if (!ancestorMatched && !ownMatch && !childMatch) continue
      const hasChildren = node.directory && node.children.length > 0
      const expanded = hasChildren && (childMatch || expandedPaths.has(node.path))
      rows.push({ node, hasChildren, expanded, withinSelected: isWithinSelected(node) })
      if (expanded) {
        walkFiltered(node.children, ancestorMatched || ownMatch)
      }
    }
  }
  walkFiltered(index.roots, false)
  return rows
}

export function getRangeEndpoints(index: ExportOutlineIndex, containerPath: string): ExportOutlineNode[] {
  if (containerPath === ALL_RANGE_CONTAINER) {
    return index.leaves
  }
  return index.byPath.get(containerPath)?.children ?? []
}

export function computeNodeStats(index: ExportOutlineIndex, targetPath: string): ExportSelectionStats {
  const node = targetPath ? index.byPath.get(targetPath) : undefined
  if (!node) return { leafCount: 0, nonEmptyCount: 0, emptyCount: 0, words: 0 }
  return {
    leafCount: node.leafCount,
    nonEmptyCount: node.nonEmptyCount,
    emptyCount: Math.max(0, node.leafCount - node.nonEmptyCount),
    words: node.words,
  }
}

export function computeRangeStats(
  index: ExportOutlineIndex,
  fromPath: string,
  toPath: string,
): ExportSelectionStats {
  const fromNode = fromPath ? index.byPath.get(fromPath) : undefined
  const toNode = toPath ? index.byPath.get(toPath) : undefined
  if (!fromNode || !toNode) {
    return { leafCount: 0, nonEmptyCount: 0, emptyCount: 0, words: 0 }
  }
  if (fromNode.path !== toNode.path) {
    const overlaps = (
      (fromNode.entry <= toNode.entry && toNode.exit <= fromNode.exit)
      || (toNode.entry <= fromNode.entry && fromNode.exit <= toNode.exit)
    )
    if (overlaps || fromNode.entry > toNode.entry) {
      return { leafCount: 0, nonEmptyCount: 0, emptyCount: 0, words: 0 }
    }
  }
  let leafCount = 0
  let nonEmptyCount = 0
  let words = 0
  for (const leaf of index.leaves) {
    if (leaf.entry < fromNode.entry) continue
    if (leaf.entry > toNode.exit) break
    leafCount += 1
    if (leaf.words > 0) {
      nonEmptyCount += 1
      words += leaf.words
    }
  }
  return {
    leafCount,
    nonEmptyCount,
    emptyCount: Math.max(0, leafCount - nonEmptyCount),
    words,
  }
}

export function deriveDefaultRange(index: ExportOutlineIndex): {
  containerPath: string
  fromPath: string
  toPath: string
} {
  const endpoints = index.leaves
  if (endpoints.length === 0) {
    return { containerPath: ALL_RANGE_CONTAINER, fromPath: '', toPath: '' }
  }
  return {
    containerPath: ALL_RANGE_CONTAINER,
    fromPath: endpoints[0].path,
    toPath: endpoints[endpoints.length - 1].path,
  }
}

export function deriveInitialRangeForNode(
  index: ExportOutlineIndex,
  nodePath: string,
): { containerPath: string; fromPath: string; toPath: string } {
  const node = nodePath ? index.byPath.get(nodePath) : undefined
  if (!node) return deriveDefaultRange(index)
  if (node.directory && node.children.length > 0) {
    return {
      containerPath: node.path,
      fromPath: node.children[0].path,
      toPath: node.children[node.children.length - 1].path,
    }
  }
  if (node.parentPath && index.byPath.has(node.parentPath)) {
    return {
      containerPath: node.parentPath,
      fromPath: node.path,
      toPath: node.path,
    }
  }
  return {
    containerPath: ALL_RANGE_CONTAINER,
    fromPath: node.path,
    toPath: node.path,
  }
}

function fallbackManuscriptFromChapters(chapters: ChapterSummary[]): ManuscriptNode[] {
  const roots: ManuscriptNode[] = []
  const dirMap = new Map<string, ManuscriptNode>()

  const ensureDir = (ancestors: ManuscriptNode[]): ManuscriptNode[] => {
    let parentList = roots
    for (const ancestor of ancestors) {
      let existing = dirMap.get(ancestor.path)
      if (!existing) {
        existing = {
          path: ancestor.path,
          title: ancestor.title,
          directory: true,
          children: [],
        }
        dirMap.set(ancestor.path, existing)
        parentList.push(existing)
      }
      parentList = existing.children!
    }
    return parentList
  }

  for (const chapter of chapters) {
    const targetList = ensureDir(chapter.ancestors ?? [])
    targetList.push({
      path: chapter.path,
      title: chapter.display_title,
      index: chapter.index,
      directory: false,
    })
  }
  return roots
}
