export function canonicalFileTreePath(path: string, directory: boolean): string {
  const normalized = path.replace(/^\/+|\/+$/g, '')
  return directory && normalized ? `${normalized}/` : normalized
}

export const applicationFileTreePath = (path: string) => path.replace(/\/+$/g, '')

export function expandedFileTreePathsForReset(paths: readonly string[], initialExpansion: 'closed' | 'open' | number, initialExpandedPaths: readonly string[]): string[] {
  if (initialExpansion === 'closed') return [...initialExpandedPaths]
  const expanded = new Set(initialExpandedPaths)
  for (const path of paths) {
    const parts = path.split('/').filter(Boolean)
    const maxDepth = path.endsWith('/') ? parts.length : Math.max(0, parts.length - 1)
    for (let depth = 1; depth <= maxDepth; depth += 1) {
      if (initialExpansion === 'open' || depth <= initialExpansion) expanded.add(`${parts.slice(0, depth).join('/')}/`)
    }
  }
  return [...expanded]
}

export async function writeClipboardText(value: string) {
  if (!navigator.clipboard?.writeText) throw new Error('Clipboard API is unavailable')
  await navigator.clipboard.writeText(value)
}
