import { useVirtualizedMessageState } from './VirtualizedMessageState'
import { Children, Fragment, cloneElement, isValidElement, memo, useMemo } from 'react'
import type { ReactNode } from 'react'
import { cjk } from '@streamdown/cjk'
import { math } from '@streamdown/math'
import { ChevronDown, ChevronRight } from 'lucide-react'
import {
  Streamdown,
  defaultRehypePlugins,
  type Components as StreamdownComponents,
  type ControlsConfig,
  type StreamdownTranslations,
} from 'streamdown'
import { useTranslation } from 'react-i18next'
import { ImagePreviewDialog } from '@/components/common/ImagePreviewDialog'
import {
  LORE_LENS_ATTR,
  LORE_LENS_CLASS,
  useLoreLensMatcher,
  type LoreEntityMatcher,
} from '@/features/lore/lore-entity-matcher'
import { projectFileAssetURL, type ThinkingChatMessage } from '@/lib/api'
import { findDialogueHighlightRanges } from '@/lib/dialogue-highlight'
import { isWorkspaceImagePath } from '@/lib/workspace-file-kind'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { useAgentTraceDisplay } from './agent-trace-display'
import { agentContentPreview } from './agent-content-preview'
import { AgentSourceBadge } from './message-source-badge'
import { StreamingContentStage } from './StreamingContentStage'
import { useMotionIntensity } from '@/features/motion/motion-preferences'

const chatMarkdownPlugins = { cjk, math }
const chatMarkdownControls = {
  code: { copy: true, download: false },
  table: { copy: true, download: false, fullscreen: true },
  image: false,
  mermaid: false,
} satisfies ControlsConfig
// Keep Streamdown's HTML sanitization without its final URL hardener: that
// hardener replaces Denova's bare workspace image paths before our image
// component can resolve them through the authenticated Project asset API.
const chatMarkdownRehypePlugins = [
  defaultRehypePlugins.raw,
  defaultRehypePlugins.sanitize,
]

interface MarkdownContentProps {
  content: string
  highlightDialogue: boolean
  projectId: string
  streaming?: boolean
  animateWords?: boolean
}

interface ChatMarkdownImageProps {
  src?: string
  alt?: string
  title?: string
  projectId?: string
}

export function StreamingPlaceholder() {
  const { t } = useTranslation()
  return (
    <div className="py-1" role="status" aria-live="polite">
      <span className="shimmer text-sm font-medium [--shimmer-color:var(--nova-text-faint)]">{t('chat.activity.thinking')}</span>
    </div>
  )
}

export function sanitizeThinkTags(text: string): string {
  let result = text
  // Remove provider-internal tokens and textual tool-call residue from history;
  // current conversations execute parsed tool calls on the backend.
  result = result.replace(/\]<\]minimax\[>\[/g, '')
  result = result.replace(/<tool_call>[\s\S]*?<\/tool_call>/gi, '')
  result = result.replace(/<invoke\s+name="[^"]*"[\s\S]*?<\/invoke>/gi, '')
  // Remove paired or unclosed <think> blocks.
  result = result.replace(/<think>[\s\S]*?(?:<\/think>|$)/gi, '')
  // Some providers omit the opening tag; drop the prefix through the first close.
  const close = result.search(/<\s*\/\s*think\s*>/i)
  if (close >= 0) {
    result = result.slice(close).replace(/<\s*\/\s*think\s*>/i, '')
  }
  // Remove any remaining standalone tags.
  return result.replace(/<\/?\s*think\s*>/gi, '')
}

export const MarkdownContent = memo(function MarkdownContent({
  content,
  highlightDialogue,
  projectId,
  streaming = false,
  animateWords = true,
}: MarkdownContentProps) {
  const { t } = useTranslation()
  const contextLoreMatcher = useLoreLensMatcher()
  const loreMatcher = !streaming && contextLoreMatcher?.hasTerms ? contextLoreMatcher : null
  const components = useMemo(() => ({
    ...(highlightDialogue || loreMatcher
      ? buildProseMarkdownComponents(highlightDialogue, loreMatcher)
      : markdownComponents),
    img: (props: ChatMarkdownImageProps) => <ChatMarkdownImage {...props} projectId={projectId} />,
  }) as StreamdownComponents, [highlightDialogue, loreMatcher, projectId])
  const translations = useMemo<Partial<StreamdownTranslations>>(() => ({
    copied: t('chat.action.copyMessageDone'),
    copyCode: t('chat.markdown.copyCode'),
    copyTable: t('chat.markdown.copyTable'),
    copyTableAsCsv: t('chat.markdown.copyTableAsCsv'),
    copyTableAsMarkdown: t('chat.markdown.copyTableAsMarkdown'),
    copyTableAsTsv: t('chat.markdown.copyTableAsTsv'),
    exitFullscreen: t('chat.markdown.exitFullscreen'),
    viewFullscreen: t('chat.markdown.viewFullscreen'),
  }), [t])
  // Let the surrounding message or panel own vertical scrolling while tables
  // retain Streamdown's horizontal overflow behavior.
  return (
    <Streamdown
      key={loreMatcher ? `lore:${loreMatcher.signature}` : 'plain'}
      animated={animateWords}
      className="nova-streamdown min-w-0 space-y-2"
      components={components}
      controls={chatMarkdownControls}
      isAnimating={streaming}
      lineNumbers={false}
      mode="streaming"
      plugins={chatMarkdownPlugins}
      rehypePlugins={chatMarkdownRehypePlugins}
      tableMaxHeight={0}
      translations={translations}
    >
      {content}
    </Streamdown>
  )
})

const markdownComponents = {
  a: ChatMarkdownLink,
  img: ChatMarkdownImage,
}

function buildProseMarkdownComponents(highlightDialogue: boolean, loreMatcher: LoreEntityMatcher | null) {
  const decorate = (children: ReactNode) => decorateProseBlock(children, highlightDialogue, loreMatcher)
  return {
    ...markdownComponents,
    p: ({ children }: { children?: ReactNode }) => <p>{decorate(children)}</p>,
    li: ({ children }: { children?: ReactNode }) => <li>{decorate(children)}</li>,
    h1: ({ children }: { children?: ReactNode }) => <h1>{decorate(children)}</h1>,
    h2: ({ children }: { children?: ReactNode }) => <h2>{decorate(children)}</h2>,
    h3: ({ children }: { children?: ReactNode }) => <h3>{decorate(children)}</h3>,
    h4: ({ children }: { children?: ReactNode }) => <h4>{decorate(children)}</h4>,
    h5: ({ children }: { children?: ReactNode }) => <h5>{decorate(children)}</h5>,
    h6: ({ children }: { children?: ReactNode }) => <h6>{decorate(children)}</h6>,
    blockquote: ({ children }: { children?: ReactNode }) => <blockquote>{decorate(children)}</blockquote>,
  }
}

function ChatMarkdownLink({ href, children }: { href?: string; title?: string; children?: ReactNode }) {
  const external = /^https?:\/\//i.test(href?.trim() || '')
  return (
    <a
      href={href}
      {...(external ? { target: '_blank', rel: 'noopener noreferrer' } : {})}
    >
      {children}
    </a>
  )
}

function ChatMarkdownImage({ src = '', alt = '', title = '', projectId = '' }: ChatMarkdownImageProps) {
  const { t } = useTranslation()
  const imageSrc = normalizeChatImageSrc(src, projectId)
  if (!imageSrc) return null
  const imageTitle = alt || title || t('chat.image.previewTitle')
  const imagePath = shouldShowImagePath(src) ? src : undefined

  return (
    <ImagePreviewDialog src={imageSrc} title={imageTitle} alt={alt || imageTitle} path={imagePath}>
      <button type="button" className="nova-chat-image-button" aria-label={t('chat.image.openPreview')}>
        <img src={imageSrc} alt={alt || imageTitle} loading="lazy" />
      </button>
    </ImagePreviewDialog>
  )
}

function normalizeChatImageSrc(src: string, projectId: string) {
  const trimmed = src.trim()
  if (!trimmed) return ''
  if (/^(https?:|data:|blob:|\/)/i.test(trimmed)) return trimmed
  let workspacePath = trimmed
  try {
    // Markdown normalizes non-ASCII destinations to encoded URIs. Decode that
    // representation once before URLSearchParams encodes the API query value.
    workspacePath = decodeURIComponent(trimmed)
  } catch {
    // Invalid percent sequences can be literal filename characters.
  }
  if (isWorkspaceImagePath(workspacePath)) return chatAssetURL(projectId, workspacePath)
  return trimmed
}

export function chatAssetURL(projectId: string, path: string) {
  return projectId ? projectFileAssetURL(projectId, path) : ''
}

function shouldShowImagePath(src: string) {
  const trimmed = src.trim()
  return Boolean(trimmed && !/^(data:|blob:)/i.test(trimmed))
}

function decorateProseBlock(
  children: ReactNode,
  highlightDialogue: boolean,
  loreMatcher: LoreEntityMatcher | null,
): ReactNode {
  const seenItemIds = loreMatcher ? new Set<string>() : undefined
  return decorateProseNodes(children, highlightDialogue, loreMatcher, seenItemIds)
}

function decorateProseNodes(
  children: ReactNode,
  highlightDialogue: boolean,
  loreMatcher: LoreEntityMatcher | null,
  seenItemIds: Set<string> | undefined,
): ReactNode {
  return Children.map(children, (child, index) => {
    if (typeof child === 'string') {
      return decorateProseText(child, highlightDialogue, loreMatcher, seenItemIds, `md-${index}`)
    }
    if (!isValidElement(child)) return child
    if (child.type === 'code' || child.type === 'pre' || child.type === 'a' || child.type === ChatMarkdownLink || child.type === ChatMarkdownImage) {
      return child
    }
    const props = child.props as { children?: ReactNode }
    if (props.children === undefined) return child
    return cloneElement(child, undefined, decorateProseNodes(props.children, highlightDialogue, loreMatcher, seenItemIds))
  })
}

function decorateProseText(
  text: string,
  highlightDialogue: boolean,
  loreMatcher: LoreEntityMatcher | null,
  seenItemIds: Set<string> | undefined,
  keyPrefix: string,
): ReactNode {
  if (!text) return text
  if (!highlightDialogue) {
    const nodes: ReactNode[] = []
    appendLoreTextNodes(nodes, text, loreMatcher, seenItemIds, keyPrefix)
    if (nodes.length === 1 && typeof nodes[0] === 'string') return nodes[0]
    return <Fragment key={`${keyPrefix}-lore-frag`}>{nodes}</Fragment>
  }
  const ranges = findDialogueHighlightRanges(text)
  if (ranges.length === 0) {
    const nodes: ReactNode[] = []
    appendLoreTextNodes(nodes, text, loreMatcher, seenItemIds, keyPrefix)
    if (nodes.length === 1 && typeof nodes[0] === 'string') return nodes[0]
    return <Fragment key={`${keyPrefix}-lore-frag`}>{nodes}</Fragment>
  }
  const nodes: ReactNode[] = []
  let lastIndex = 0

  ranges.forEach((range, index) => {
    if (range.from > lastIndex) {
      appendLoreTextNodes(nodes, text.slice(lastIndex, range.from), loreMatcher, seenItemIds, `${keyPrefix}-nar-${index}`)
    }
    const dialogueChildren: ReactNode[] = []
    appendLoreTextNodes(dialogueChildren, text.slice(range.from, range.to), loreMatcher, seenItemIds, `${keyPrefix}-dlg-${index}`)
    nodes.push(
      <span key={`${keyPrefix}-dialogue-${index}`} className="nova-dialogue-highlight">
        {dialogueChildren}
      </span>,
    )
    lastIndex = range.to
  })

  if (lastIndex < text.length) {
    appendLoreTextNodes(nodes, text.slice(lastIndex), loreMatcher, seenItemIds, `${keyPrefix}-tail`)
  }
  return <Fragment key={`${keyPrefix}-prose-frag`}>{nodes}</Fragment>
}

function appendLoreTextNodes(
  target: ReactNode[],
  text: string,
  loreMatcher: LoreEntityMatcher | null,
  seenItemIds: Set<string> | undefined,
  keyPrefix: string,
) {
  if (!text) return
  if (!loreMatcher) {
    target.push(text)
    return
  }
  const matches = loreMatcher.findMatches(text, seenItemIds)
  if (matches.length === 0) {
    target.push(text)
    return
  }
  let lastIndex = 0
  matches.forEach((match, index) => {
    if (match.from > lastIndex) target.push(text.slice(lastIndex, match.from))
    target.push(
      <span
        key={`${keyPrefix}-lore-${index}`}
        className={LORE_LENS_CLASS}
        {...{ [LORE_LENS_ATTR]: match.itemId }}
      >
        {text.slice(match.from, match.to)}
      </span>,
    )
    lastIndex = match.to
  })
  if (lastIndex < text.length) target.push(text.slice(lastIndex))
}

/** Manual choices override the user's default streaming presentation. */
export function ThinkingBlock({ projectId, message, content, streaming, showAgentSource = true }: { projectId: string; message: ThinkingChatMessage; content: string; streaming: boolean; showAgentSource?: boolean }) {
  const { t } = useTranslation()
  const motionIntensity = useMotionIntensity()
  const traceDisplay = useAgentTraceDisplay()
  const preview = agentContentPreview(content)
  const [expansion, setExpanded] = useVirtualizedMessageState<'auto' | boolean>('thinking-expanded', 'auto')
  const [contentExpanded, setContentExpanded] = useVirtualizedMessageState('thinking-content-expanded', false)
  const expanded = expansion === 'auto' ? traceDisplay === 'live' && streaming : expansion
  const collapsible = content.length > 500 || content.split('\n').length > 8

  return (
    <div className="flex justify-start">
      <div className="w-full">
        <Collapsible open={expanded} onOpenChange={setExpanded} className="not-prose mb-0">
          <CollapsibleTrigger
            aria-label={t(expanded ? 'chat.trace.collapseThinking' : 'chat.trace.expandThinking')}
            className="flex w-full min-w-0 items-center gap-1 py-1 text-xs text-[var(--nova-text-muted)] transition-colors hover:text-[var(--nova-text)]"
          >
            {streaming && !preview ? (
              <span className="shimmer shrink-0 text-xs font-medium">{t('chat.activity.thinking')}</span>
            ) : streaming ? (
              <span className="shimmer shrink-0 text-xs font-medium">{t('chat.trace.thinking')}</span>
            ) : (
              <span className="shrink-0">{t('chat.trace.thinking')}</span>
            )}
            {preview ? (
              <>
                <span aria-hidden="true" className="shrink-0">·</span>
                <span data-thinking-preview className="min-w-0 flex-1 truncate text-left">{preview}</span>
              </>
            ) : <span className="flex-1" />}
            {showAgentSource && message.subagent && <AgentSourceBadge message={message} compact />}
            {expanded ? <ChevronDown aria-hidden="true" className="size-3 shrink-0" /> : <ChevronRight aria-hidden="true" className="size-3 shrink-0" />}
          </CollapsibleTrigger>
          <CollapsibleContent className="nova-reasoning-content mt-0 text-xs text-muted-foreground outline-none">
            <div className="whitespace-pre-wrap">
              <div data-thinking-scroll-frame className="overflow-hidden rounded-md border border-border/60">
                <div
                  data-thinking-content
                  className={`min-w-0 px-2.5 py-2 text-xs leading-4 text-[var(--nova-text-muted)] whitespace-normal break-words ${collapsible && !contentExpanded ? 'scroll-fade-y scroll-fade-8 max-h-80 overflow-hidden' : ''}`}
                >
                  <StreamingContentStage content={content} targetContent={streaming ? message.streaming_target_content : undefined} streaming={streaming}>
                    {(value) => (
                      <MarkdownContent
                        content={value}
                        highlightDialogue={false}
                        projectId={projectId}
                        streaming={streaming}
                        // Word animation events bubble through the thinking
                        // disclosure; enable this extra work only for full motion.
                        animateWords={motionIntensity === 'full'}
                      />
                    )}
                  </StreamingContentStage>
                </div>
                {collapsible ? (
                  <div className="flex justify-end border-t border-border/60 px-2 py-1">
                    <button
                      type="button"
                      aria-expanded={contentExpanded}
                      onClick={() => setContentExpanded(current => !current)}
                      className="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-medium text-[var(--nova-text-muted)] transition-colors hover:bg-[var(--nova-surface-2)] hover:text-[var(--nova-text)] focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-[var(--nova-ring)]"
                    >
                      <ChevronDown className={`h-3 w-3 transition-transform ${contentExpanded ? 'rotate-180' : ''}`} />
                      {t(contentExpanded ? 'chat.trace.collapseThinkingContent' : 'chat.trace.expandThinkingContent')}
                    </button>
                  </div>
                ) : null}
              </div>
            </div>
          </CollapsibleContent>
        </Collapsible>
      </div>
    </div>
  )
}
