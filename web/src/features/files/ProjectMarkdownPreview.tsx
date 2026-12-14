import { useMemo, type MouseEvent } from 'react'
import { ThemedMarkdownRenderer, type MarkdownRendererComponents } from '@/components/common/MarkdownRenderer'
import { projectFileAssetURL } from '@/lib/api-client/project-files'

interface ProjectMarkdownPreviewProps {
  projectId: string
  path: string
  content: string
  onOpenFile: (path: string) => void
  className?: string
}

/** Safe Markdown preview with project-relative images and file navigation. */
export function ProjectMarkdownPreview({ projectId, path, content, onOpenFile, className }: ProjectMarkdownPreviewProps) {
  const components = useMemo<MarkdownRendererComponents>(() => ({
    a: ({ href, children, node: _node, ...props }) => {
      const projectPath = resolveMarkdownProjectPath(path, href)
      if (!projectPath) {
        const external = Boolean(href && /^(?:https?:|mailto:)/i.test(href))
        return external || href?.startsWith('#')
          ? <a {...props} href={href} target={external ? '_blank' : undefined} rel={external ? 'noreferrer' : undefined}>{children}</a>
          : <span {...props}>{children}</span>
      }
      return <a {...props} href="#" onClick={(e: MouseEvent<HTMLAnchorElement>) => { e.preventDefault(); onOpenFile(projectPath) }}>{children}</a>
    },
    img: ({ src, alt, node: _node, ...props }) => {
      const projectPath = resolveMarkdownProjectPath(path, src)
      const external = Boolean(src && /^https?:/i.test(src))
      return <img {...props} src={projectPath ? projectFileAssetURL(projectId, projectPath) : external ? src : undefined} alt={alt ?? ''} loading="lazy" className="max-h-[70vh] max-w-full rounded-lg border border-[var(--nova-border)] object-contain" />
    },
  }), [onOpenFile, path, projectId])

  return (
    <div className={className || 'min-h-0 flex-1 overflow-y-auto bg-[var(--nova-bg)] px-5 py-5 sm:px-7'}>
      <ThemedMarkdownRenderer content={content} components={components} className="mx-auto max-w-4xl text-sm leading-7" />
    </div>
  )
}

export function resolveMarkdownProjectPath(documentPath: string, target: string | undefined): string | null {
  const trimmed = target?.trim() ?? ''
  if (!trimmed || trimmed.startsWith('#') || trimmed.startsWith('//') || /^[a-z][a-z\d+.-]*:/i.test(trimmed)) return null
  let pathname = trimmed.split(/[?#]/, 1)[0]
  try { pathname = decodeURIComponent(pathname) } catch { return null }
  if (!pathname || pathname.includes('\u0000')) return null
  const parts = pathname.startsWith('/') ? [] : documentPath.split('/').slice(0, -1).filter(Boolean)
  for (const seg of pathname.split('/')) {
    if (!seg || seg === '.') continue
    if (seg === '..') {
      if (parts.length === 0) return null
      parts.pop()
    } else parts.push(seg)
  }
  return parts.length > 0 ? parts.join('/') : null
}
