import type { ReactNode } from 'react'
import type { ProjectDirectoryPage, ProjectFileEntry, ProjectFileEntryType, ProjectFileTreeResolveResult } from '@/lib/api-client/project-files'

export const PROJECT_FILE_LOAD_MORE_PREFIX = '\u0000project-file-load-more:'
export type CachedProjectDirectory = ProjectDirectoryPage

export interface ProjectFileExplorerNode {
  id: string; path: string; name: string; type: ProjectFileEntryType | 'more'
  ignored: boolean; symlink: boolean; loaded: boolean; loading: boolean; children?: ProjectFileExplorerNode[]
}
export interface ProjectExplorerNodeAction { id: string; label: string; icon?: ReactNode; disabled?: boolean; onSelect: () => void }
export interface ProjectExplorerExtensions {
  deleteRecovery?: 'version-history' | 'none'
  getNodeActions?: (context: { node: ProjectFileExplorerNode; paths: string[] }) => readonly ProjectExplorerNodeAction[]
}
export interface ProjectFileTreeProjection { paths: string[]; nodesByPath: ReadonlyMap<string, ProjectFileExplorerNode>; incompletePaths: string[] }

/** Projects the normalized server tree into Pierre's path-first model. */
export function projectFileTreeProjection(nodes: readonly ProjectFileExplorerNode[]): ProjectFileTreeProjection {
  const paths: string[] = [], nodesByPath = new Map<string, ProjectFileExplorerNode>(), incompletePaths: string[] = []
  const visit = (items: readonly ProjectFileExplorerNode[]) => {
    for (const node of items) {
      if (node.type === 'more') { incompletePaths.push(node.path); continue }
      nodesByPath.set(node.path, node)
      paths.push(node.type === 'dir' ? `${node.path}/` : node.path)
      if (node.children) visit(node.children)
    }
  }
  visit(nodes)
  return { paths, nodesByPath, incompletePaths }
}

interface SourceNode { name: string; type: 'file' | 'dir'; children?: readonly SourceNode[] }

/** Adapts an already-resolved Project tree without dropping empty directories or server order. */
export function buildProjectFileTreeFromNodes(nodes: readonly SourceNode[], parentPath = ''): ProjectFileExplorerNode[] {
  return nodes.map((node) => {
    const path = parentPath ? `${parentPath}/${node.name}` : node.name
    return {
      id: path, path, name: node.name, type: node.type, ignored: false, symlink: false, loaded: true, loading: false,
      children: node.type === 'dir' ? buildProjectFileTreeFromNodes(node.children ?? [], path) : undefined,
    }
  })
}

/** Merges a resolve response into the normalized cache, appending only cursor pages. */
export function mergeProjectDirectories(current: ReadonlyMap<string, CachedProjectDirectory>, results: readonly ProjectFileTreeResolveResult[], appendPath?: string): ReadonlyMap<string, CachedProjectDirectory> {
  const next = new Map(current)
  for (const result of results) {
    if (!result.ok) continue
    for (const dir of result.directories) {
      const prev = next.get(dir.path)
      const entries = dir.path === appendPath && prev?.revision === dir.revision
        ? [...new Map<string, ProjectFileEntry>([...prev.entries, ...dir.entries].map((e) => [e.path, e])).values()]
        : dir.entries
      next.set(dir.path, { ...dir, entries })
    }
  }
  return next
}

/** Derives the UI projection while keeping unresolved directories expandable. */
export function buildProjectFileExplorerNodes(path: string, directories: ReadonlyMap<string, CachedProjectDirectory>, loadingPaths: ReadonlySet<string>, ancestors: ReadonlySet<string> = new Set()): ProjectFileExplorerNode[] {
  const dir = directories.get(path)
  if (!dir || ancestors.has(path)) return []
  const nextAncestors = new Set(ancestors).add(path)
  const nodes: ProjectFileExplorerNode[] = dir.entries.map((e) => ({
    id: e.path, path: e.path, name: e.name, type: e.type, ignored: e.ignored === true, symlink: e.symlink === true,
    loaded: directories.has(e.path), loading: loadingPaths.has(e.path),
    children: e.type === 'dir' && !e.symlink ? buildProjectFileExplorerNodes(e.path, directories, loadingPaths, nextAncestors) : undefined,
  }))
  if (dir.children_state === 'partial' && dir.continuation) {
    nodes.push({ id: `${PROJECT_FILE_LOAD_MORE_PREFIX}${path}`, path, name: '', type: 'more', ignored: false, symlink: false, loaded: true, loading: loadingPaths.has(path) })
  }
  return nodes
}
