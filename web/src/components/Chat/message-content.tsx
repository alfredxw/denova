import { Children, Fragment, cloneElement, isValidElement, memo, useMemo, type ReactNode } from 'react'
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
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { LORE_LENS_ATTR, LORE_LENS_CLASS, useLoreLensMatcher, type LoreEntityMatcher } from '@/features/lore/lore-entity-matcher'
import { useMotionIntensity } from '@/features/motion/motion-preferences'
import { useBottomScrollLock } from '@/hooks/useBottomScrollLock'
import { projectFileAssetURL, type ChatMessage, type ThinkingChatMessage } from '@/lib/api'
import { findDialogueHighlightRanges } from '@/lib/dialogue-highlight'
import { isWorkspaceImagePath } from '@/lib/workspace-file-kind'
import { useVirtualizedMessageState } from './VirtualizedMessageState'
import { useAgentTraceDisplay } from './agent-trace-display'

const chatMarkdownPlugins = { cjk, math }
const chatMarkdownControls = {
  code: { copy: true, download: false },
  table: { copy: true, download: false, fullscreen: true },
  image: false,
  mermaid: false,
} satisfies ControlsConfig
// Keep Streamdown's HTML sanitization without its final URL hardener, which
// would rewrite bare workspace image paths before ChatMarkdownImage resolves them.
const chatMarkdownRehypePlugins = [defaultRehypePlugins.raw, defaultRehypePlugins.sanitize]
const PROSE_TAGS = ['p', 'li', 'h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'blockquote'] as const

interface ChatMarkdownImageProps {
  src?: string
  alt?: string
  title?: string
  projectId?: string
}

export function AgentSourceBadge({ message, compact = false }: { message: ChatMessage; compact?: boolean }) {
  const { t } = useTranslation()
  const name = message.agent_name || message.subagent_type || t('chat.subagent.label')
  return (
    <span className={`mb-1 inline-flex max-w-full items-center rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-faint)] ${compact ? 'mb-0 min-w-0' : ''}`}>
      <span className="truncate">{compact ? name : t('chat.subagent.outputFrom', { name })}</span>
    </span>
  )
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
    .replace(/\]<\]minimax\[>\[/g, '')
    .replace(/<tool_call>[\s\S]*?<\/tool_call>/gi, '')
    .replace(/<invoke\s+name="[^"]*"[\s\S]*?<\/invoke>/gi, '')
    .replace(/<think>[\s\S]*?(?:<\/think>|$)/gi, '')
  const close = result.search(/<\s*\/\s*think\s*>/i)
  if (close >= 0) result = result.slice(close).replace(/<\s*\/\s*think\s*>/i, '')
  return result.replace(/<\/?\s*think\s*>/gi, '')
}

export const MarkdownContent = memo(function MarkdownContent({
  content,
  highlightDialogue,
  projectId,
  streaming = false,
  animateWords = true,
}: {
  content: string
  highlightDialogue: boolean
  projectId: string
  streaming?: boolean
  animateWords?: boolean
}) {
  const { t } = useTranslation()
  const contextLoreMatcher = useLoreLensMatcher()
  const loreMatcher = !streaming && contextLoreMatcher?.hasTerms ? contextLoreMatcher : null
  const components = useMemo(() => ({
    a: ChatMarkdownLink,
    ...(highlightDialogue || loreMatcher ? buildProseMarkdownComponents(highlightDialogue, loreMatcher) : {}),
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

function buildProseMarkdownComponents(highlightDialogue: boolean, loreMatcher: LoreEntityMatcher | null) {
  const decorate = (children: ReactNode) => decorateProseNodes(children, highlightDialogue, loreMatcher, loreMatcher ? new Set<string>() : undefined)
  return Object.fromEntries(
    PROSE_TAGS.map((Tag) => [Tag, ({ children }: { children?: ReactNode }) => <Tag>{decorate(children)}</Tag>]),
  )
}

function ChatMarkdownLink({ href, children }: { href?: string; title?: string; children?: ReactNode }) {
  const external = /^https?:\/\//i.test(href?.trim() || '')
  return <a href={href} {...(external ? { target: '_blank', rel: 'noopener noreferrer' } : {})}>{children}</a>
}

function ChatMarkdownImage({ src = '', alt = '', title = '', projectId = '' }: ChatMarkdownImageProps) {
  const { t } = useTranslation()
  const imageSrc = normalizeChatImageSrc(src, projectId)
  if (!imageSrc) return null
  const imageTitle = alt || title || t('chat.image.previewTitle')
  const trimmed = src.trim()
  const imagePath = trimmed && !/^(data:|blob:)/i.test(trimmed) ? src : undefined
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
  if (!trimmed || /^(https?:|data:|blob:|\/)/i.test(trimmed)) return trimmed
  let workspacePath = trimmed
  try {
    workspacePath = decodeURIComponent(trimmed)
  } catch {
    // Invalid percent sequences can be literal filename characters.
  }
  return isWorkspaceImagePath(workspacePath) ? chatAssetURL(projectId, workspacePath) : trimmed
}

export function chatAssetURL(projectId: string, path: string) {
  return projectId ? projectFileAssetURL(projectId, path) : ''
}

function decorateProseNodes(
  children: ReactNode,
  highlightDialogue: boolean,
  loreMatcher: LoreEntityMatcher | null,
  seenItemIds: Set<string> | undefined,
): ReactNode {
  return Children.map(children, (child, index) => {
    if (typeof child === 'string') return decorateProseText(child, highlightDialogue, loreMatcher, seenItemIds, `md-${index}`)
    if (!isValidElement(child)) return child
    if (child.type === 'code' || child.type === 'pre' || child.type === 'a' || child.type === ChatMarkdownLink || child.type === ChatMarkdownImage) return child
    const props = child.props as { children?: ReactNode }
    return props.children === undefined ? child : cloneElement(child, undefined, decorateProseNodes(props.children, highlightDialogue, loreMatcher, seenItemIds))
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
  const ranges = highlightDialogue ? findDialogueHighlightRanges(text) : []
  const nodes: ReactNode[] = []
  if (ranges.length === 0) {
    appendLoreTextNodes(nodes, text, loreMatcher, seenItemIds, keyPrefix)
    return nodes.length === 1 && typeof nodes[0] === 'string' ? nodes[0] : <Fragment key={`${keyPrefix}-lore-frag`}>{nodes}</Fragment>
  }
  let lastIndex = 0
  ranges.forEach((range, index) => {
    if (range.from > lastIndex) appendLoreTextNodes(nodes, text.slice(lastIndex, range.from), loreMatcher, seenItemIds, `${keyPrefix}-nar-${index}`)
    const dialogueChildren: ReactNode[] = []
    appendLoreTextNodes(dialogueChildren, text.slice(range.from, range.to), loreMatcher, seenItemIds, `${keyPrefix}-dlg-${index}`)
    nodes.push(<span key={`${keyPrefix}-dialogue-${index}`} className="nova-dialogue-highlight">{dialogueChildren}</span>)
    lastIndex = range.to
  })
  if (lastIndex < text.length) appendLoreTextNodes(nodes, text.slice(lastIndex), loreMatcher, seenItemIds, `${keyPrefix}-tail`)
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
  const matches = loreMatcher ? loreMatcher.findMatches(text, seenItemIds) : []
  if (matches.length === 0) {
    target.push(text)
    return
  }
  let lastIndex = 0
  matches.forEach((match, index) => {
    if (match.from > lastIndex) target.push(text.slice(lastIndex, match.from))
    target.push(
      <span key={`${keyPrefix}-lore-${index}`} className={LORE_LENS_CLASS} {...{ [LORE_LENS_ATTR]: match.itemId }}>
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
  const preview = content.split(/\r?\n/).find((line) => line.trim())?.trim().replace(/\s+/g, ' ') || ''
  const [expansion, setExpanded] = useVirtualizedMessageState<'auto' | boolean>('thinking-expanded', 'auto')
  const expanded = expansion === 'auto' ? traceDisplay === 'live' && streaming : expansion
  const displayContent = streaming && message.streaming_target_content !== undefined ? message.streaming_target_content : content
  const contentScrollLock = useBottomScrollLock<HTMLDivElement>({
    enabled: streaming && expanded,
    resetKey: `${message.id || message.created_at || 'thinking'}:thinking-stream`,
    contentKey: `${expanded ? 'expanded' : 'collapsed'}:${content.length}`,
  })

  return (
    <div className="flex justify-start">
      <div className="w-full">
        <Collapsible open={expanded} onOpenChange={setExpanded} className="not-prose mb-0">
          <CollapsibleTrigger
            aria-label={t(expanded ? 'chat.trace.collapseThinking' : 'chat.trace.expandThinking')}
            className="flex w-full min-w-0 items-center gap-1 py-1 text-xs text-[var(--nova-text-muted)] transition-colors hover:text-[var(--nova-text)]"
          >
            <span className={streaming ? 'shimmer shrink-0 text-xs font-medium' : 'shrink-0'}>
              {t(streaming && !preview ? 'chat.activity.thinking' : 'chat.trace.thinking')}
            </span>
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
                  ref={contentScrollLock.ref}
                  role="region"
                  tabIndex={0}
                  aria-label={t('chat.trace.thinkingContent')}
                  data-nova-scroll-lock="thinking"
                  onScroll={contentScrollLock.onScroll}
                  onWheel={contentScrollLock.onWheel}
                  onKeyDown={contentScrollLock.onKeyDown}
                  className="scroll-fade-y scroll-fade-8 max-h-80 overflow-x-hidden overflow-y-auto overscroll-contain px-2.5 py-2 text-xs leading-4 text-[var(--nova-text-muted)] whitespace-normal break-words [overflow-anchor:none] focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-inset focus-visible:ring-[var(--nova-accent)]"
                >
                  <MarkdownContent
                    content={displayContent}
                    highlightDialogue={false}
                    projectId={projectId}
                    streaming={streaming}
                    animateWords={motionIntensity === 'full'}
                  />
                </div>
              </div>
            </div>
          </CollapsibleContent>
        </Collapsible>
      </div>
    </div>
  )
}
