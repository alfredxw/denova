import type { FileNode } from '@/hooks/useWorkspace'

export function flattenFileTree(nodes: FileNode[], basePath = ''): string[] {
  return nodes.flatMap((node) => {
    const path = basePath ? `${basePath}/${node.name}` : node.name
    return node.type === 'file' ? [path] : flattenFileTree(node.children || [], path)
  })
}

const zhCNNumberFormatter = new Intl.NumberFormat('zh-CN')
export const formatNumber = (value: number) => zhCNNumberFormatter.format(value)
