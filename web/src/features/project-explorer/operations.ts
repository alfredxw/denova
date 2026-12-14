import type { ProjectFileExplorerNode } from './model'

export interface ProjectFileClipboard { mode: 'copy' | 'cut'; paths: string[] }
export interface ProjectFileTransfer { source: string; destination: string }

/** Builds collision-free copy targets and rejects moving a folder into itself. */
export function buildProjectFilePastePlan(
  nodes: readonly ProjectFileExplorerNode[],
  clipboard: ProjectFileClipboard,
  targetDirectory: string,
): ProjectFileTransfer[] {
  const children = targetDirectory ? (findProjectFileNode(nodes, targetDirectory)?.children ?? []) : nodes
  const occupied = new Set(children.map((node) => node.path))
  const transfers: ProjectFileTransfer[] = []
  for (const source of removeNestedProjectPaths(clipboard.paths)) {
    if (source === targetDirectory || targetDirectory.startsWith(`${source}/`)) continue
    const base = projectBaseName(source)
    let destination = joinProjectPath(targetDirectory, base)
    if (clipboard.mode === 'copy' && occupied.has(destination)) {
      destination = nextCopyPath(targetDirectory, base, findProjectFileNode(nodes, source)?.type === 'file', occupied)
    }
    if (clipboard.mode === 'cut' && source === destination) continue
    occupied.add(destination)
    transfers.push({ source, destination })
  }
  return transfers
}

/** Builds collision-free copies beside each source, preserving multi-selection semantics. */
export function buildProjectFileDuplicatePlan(nodes: readonly ProjectFileExplorerNode[], paths: readonly string[]): ProjectFileTransfer[] {
  return removeNestedProjectPaths(paths).flatMap((source) => buildProjectFilePastePlan(nodes, { mode: 'copy', paths: [source] }, projectParentPath(source)))
}

export function findProjectFileNode(nodes: readonly ProjectFileExplorerNode[], path: string): ProjectFileExplorerNode | null {
  for (const node of nodes) {
    if (node.path === path) return node
    const nested = node.children ? findProjectFileNode(node.children, path) : null
    if (nested) return nested
  }
  return null
}

export function removeNestedProjectPaths(paths: readonly string[]): string[] {
  const sorted = [...new Set(paths)].sort((a, b) => a.length - b.length)
  return sorted.filter((path, i) => !sorted.slice(0, i).some((parent) => path.startsWith(`${parent}/`)))
}

export const projectParentPath = (path: string) => { const idx = path.lastIndexOf('/'); return idx < 0 ? '' : path.slice(0, idx) }
export const projectBaseName = (path: string) => path.slice(path.lastIndexOf('/') + 1)
export const joinProjectPath = (parent: string, name: string) => (parent ? `${parent}/${name}` : name)
export const absoluteProjectPath = (workspace: string, path: string) => {
  const root = workspace.replace(/[\\/]+$/, '')
  return root ? `${root}/${path}` : path
}

/** Chooses a collision-free sibling path for duplicating one file outside the project tree UI. */
export function nextProjectFileDuplicatePath(existingPaths: readonly string[], source: string): string {
  return nextCopyPath(projectParentPath(source), projectBaseName(source), true, new Set(existingPaths))
}

function nextCopyPath(parent: string, name: string, isFile: boolean, occupied: ReadonlySet<string>): string {
  const dot = isFile ? name.lastIndexOf('.') : -1
  const stem = dot > 0 ? name.slice(0, dot) : name
  const ext = dot > 0 ? name.slice(dot) : ''
  for (let copy = 1; ; copy += 1) {
    const candidate = joinProjectPath(parent, `${stem}${copy === 1 ? ' copy' : ` copy ${copy}`}${ext}`)
    if (!occupied.has(candidate)) return candidate
  }
}
