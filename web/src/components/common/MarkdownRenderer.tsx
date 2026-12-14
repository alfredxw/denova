import ReactMarkdown, { type Components } from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { cn } from '@/lib/utils'

export type MarkdownRendererComponents = Components

export function MarkdownRenderer({ content, components }: { content: string; components?: Components }) {
  return <ReactMarkdown remarkPlugins={[remarkGfm]} components={components}>{content}</ReactMarkdown>
}

export function ThemedMarkdownRenderer({ content, components, className }: { content: string; components?: Components; className?: string }) {
  return (
    <div className={cn('chat-agent-message min-w-0 text-[var(--nova-text)]', className)}>
      <MarkdownRenderer content={content} components={components} />
    </div>
  )
}
