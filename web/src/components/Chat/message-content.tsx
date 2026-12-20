import { Children, Fragment, cloneElement, createContext, isValidElement, memo, useContext, useEffect, useMemo, useRef, useState, type ComponentType, type ReactNode } from 'react'
import { cjk } from '@streamdown/cjk'
import { ChevronDown, ChevronRight } from 'lucide-react'
import { Streamdown, defaultComponents, defaultRehypePlugins, type Components as StreamdownComponents, type ControlsConfig, type StreamdownTranslations } from 'streamdown'
import { useTranslation } from 'react-i18next'
import { ImagePreviewDialog } from '@/components/common/ImagePreviewDialog'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { LORE_LENS_ATTR, LORE_LENS_CLASS, useLoreLensMatcher, type LoreEntityMatcher } from '@/features/lore/lore-entity-matcher'
import { useMotionIntensity } from '@/features/motion/motion-preferences'
import { projectFileAssetURL, type ChatMessage, type ThinkingChatMessage } from '@/lib/api'
import { findDialogueHighlightRanges } from '@/lib/dialogue-highlight'
import { isWorkspaceImagePath } from '@/lib/workspace-file-kind'
import { useVirtualizedMessageState } from './VirtualizedMessageState'
import { useAgentTraceDisplay } from './agent-trace-display'

type StreamdownPlugins = NonNullable<React.ComponentProps<typeof Streamdown>['plugins']>

const MARKDOWN_PLUGINS_PROSE: StreamdownPlugins = { cjk }
// @streamdown/math disables singleDollarTextMath by default, so only match real math delimiters.
const MATH_DELIMITER_RE = /\$\$|\\\[|\\\(/
let cachedMathPlugins: StreamdownPlugins | null = null
let mathPluginsPromise: Promise<StreamdownPlugins> | null = null
let idlePreloadScheduled = false

function loadMathPlugins(): Promise<StreamdownPlugins> {
  if (cachedMathPlugins) return Promise.resolve(cachedMathPlugins)
  if (!mathPluginsPromise) {
    mathPluginsPromise = Promise.all([
      import('@streamdown/math'),
      import('katex/dist/katex.min.css'),
    ]).then(([mathMod]) => {
      cachedMathPlugins = { cjk, math: mathMod.math }
      return cachedMathPlugins
    }).catch((err) => {
      mathPluginsPromise = null
      throw err
    })
  }
  return mathPluginsPromise
}

function scheduleIdleMathPreload() {
  if (idlePreloadScheduled || cachedMathPlugins || typeof window === 'undefined') return
  idlePreloadScheduled = true
  const run = () => { void loadMathPlugins().catch(() => {}) }
  if ('requestIdleCallback' in window && typeof window.requestIdleCallback === 'function') {
    window.requestIdleCallback(run, { timeout: 4000 })
  } else {
    window.setTimeout(run, 1500)
  }
}

const MARKDOWN_CONTROLS = { code: { copy: true, download: false }, table: { copy: true, download: false, fullscreen: true }, image: false, mermaid: false } satisfies ControlsConfig
// Keep Streamdown's HTML sanitization without URL hardening so bare workspace image paths resolve cleanly.
const MARKDOWN_REHYPE = [defaultRehypePlugins.raw, defaultRehypePlugins.sanitize]
const PROSE_TAGS = ['p', 'li', 'h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'blockquote'] as const

interface MarkdownRenderContextValue {
  highlightDialogue: boolean
  loreMatcher: LoreEntityMatcher | null
  projectId: string
}

const MarkdownRenderContext = createContext<MarkdownRenderContextValue>({
  highlightDialogue: false,
  loreMatcher: null,
  projectId: '',
})

// Stable module-level component wrappers keep element identities constant when
// streaming ends and loreMatcher activates, avoiding DOM/image remount flicker.
function ChatMarkdownImageFromContext(props: ChatMarkdownImageProps) {
  const { projectId } = useContext(MarkdownRenderContext)
  return <ChatMarkdownImage {...props} projectId={projectId} />
}

const STATIC_STREAMDOWN_COMPONENTS: StreamdownComponents = {
  a: ChatMarkdownLink,
  img: ChatMarkdownImageFromContext,
  ...Object.fromEntries(PROSE_TAGS.map((Tag) => {
    const DefaultTag = defaultComponents[Tag] as ComponentType<Record<string, unknown>>
    return [
      Tag,
      function MarkdownProseTag(props: Record<string, unknown> & { children?: ReactNode }) {
        const { highlightDialogue, loreMatcher } = useContext(MarkdownRenderContext)
        if (!highlightDialogue && !loreMatcher) return <DefaultTag {...props} />
        const decorated = decorateProseNodes(props.children, highlightDialogue, loreMatcher, loreMatcher ? new Set<string>() : undefined)
        return <DefaultTag {...props}>{decorated}</DefaultTag>
      },
    ]
  })),
} as StreamdownComponents

interface ChatMarkdownImageProps { src?: string; alt?: string; title?: string; projectId?: string }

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

export const chatAssetURL = (projectId: string, path: string) => (projectId ? projectFileAssetURL(projectId, path) : '')

export const MarkdownContent = memo(function MarkdownContent({ content, highlightDialogue, projectId, streaming = false, animateWords = true }: {
  content: string; highlightDialogue: boolean; projectId: string; streaming?: boolean; animateWords?: boolean
}) {
  const { t } = useTranslation()
  const contextLoreMatcher = useLoreLensMatcher()
  const loreMatcher = !streaming && contextLoreMatcher?.hasTerms ? contextLoreMatcher : null
  const renderContext = useMemo<MarkdownRenderContextValue>(
    () => ({ highlightDialogue, loreMatcher, projectId }),
    [highlightDialogue, loreMatcher, projectId],
  )
  const translations = useMemo<Partial<StreamdownTranslations>>(() => ({
    copied: t('chat.action.copyMessageDone'), copyCode: t('chat.markdown.copyCode'), copyTable: t('chat.markdown.copyTable'),
    copyTableAsCsv: t('chat.markdown.copyTableAsCsv'), copyTableAsMarkdown: t('chat.markdown.copyTableAsMarkdown'),
    copyTableAsTsv: t('chat.markdown.copyTableAsTsv'), exitFullscreen: t('chat.markdown.exitFullscreen'), viewFullscreen: t('chat.markdown.viewFullscreen'),
  }), [t])

  // Keep Streamdown in streaming mode once a message has streamed during this mount so
  // completion does not unmount/remount the DOM tree, flash images/code, or drop selection.
  const everStreamedRef = useRef(streaming)
  if (streaming) everStreamedRef.current = true
  const mode = everStreamedRef.current ? 'streaming' : 'static'

  const hasMath = MATH_DELIMITER_RE.test(content)
  const [mathPlugins, setMathPlugins] = useState<StreamdownPlugins | null>(() => cachedMathPlugins)
  useEffect(() => {
    scheduleIdleMathPreload()
    if (!hasMath || mathPlugins) return
    let active = true
    void loadMathPlugins().then((loaded) => { if (active) setMathPlugins(loaded) }).catch(() => {})
    return () => { active = false }
  }, [hasMath, mathPlugins])
  const plugins = hasMath && mathPlugins ? mathPlugins : MARKDOWN_PLUGINS_PROSE

  return (
    <MarkdownRenderContext.Provider value={renderContext}>
      <Streamdown
        animated={everStreamedRef.current && animateWords} className="nova-streamdown min-w-0 space-y-2"
        components={STATIC_STREAMDOWN_COMPONENTS} controls={MARKDOWN_CONTROLS} isAnimating={streaming} lineNumbers={false} mode={mode}
        plugins={plugins} rehypePlugins={MARKDOWN_REHYPE} tableMaxHeight={0} translations={translations}
      >
        {content}
      </Streamdown>
    </MarkdownRenderContext.Provider>
  )
})

function ChatMarkdownLink({ href, children }: { href?: string; title?: string; children?: ReactNode }) {
  return <a href={href} {...(/^https?:\/\//i.test(href?.trim() || '') ? { target: '_blank', rel: 'noopener noreferrer' } : {})}>{children}</a>
}

function ChatMarkdownImage({ src = '', alt = '', title = '', projectId = '' }: ChatMarkdownImageProps) {
  const { t } = useTranslation()
  const trimmed = src.trim()
  let imageSrc = trimmed
  if (trimmed && !/^(https?:|data:|blob:|\/)/i.test(trimmed)) {
    let workspacePath = trimmed
    try { workspacePath = decodeURIComponent(trimmed) } catch { /* literal filename chars */ }
    imageSrc = isWorkspaceImagePath(workspacePath) ? chatAssetURL(projectId, workspacePath) : trimmed
  }
  if (!imageSrc) return null
  const imageTitle = alt || title || t('chat.image.previewTitle')
  return (
    <ImagePreviewDialog src={imageSrc} title={imageTitle} alt={alt || imageTitle} path={trimmed && !/^(data:|blob:)/i.test(trimmed) ? src : undefined}>
      <button type="button" className="nova-chat-image-button" aria-label={t('chat.image.openPreview')}>
        <img src={imageSrc} alt={alt || imageTitle} loading="lazy" decoding="async" />
      </button>
    </ImagePreviewDialog>
  )
}

function decorateProseNodes(children: ReactNode, highlightDialogue: boolean, loreMatcher: LoreEntityMatcher | null, seen: Set<string> | undefined): ReactNode {
  return Children.map(children, (child, index) => {
    if (typeof child === 'string') return decorateProseText(child, highlightDialogue, loreMatcher, seen, `md-${index}`)
    if (!isValidElement(child) || child.type === 'code' || child.type === 'pre' || child.type === 'a' || child.type === ChatMarkdownLink || child.type === ChatMarkdownImage) return child
    const props = child.props as { children?: ReactNode }
    return props.children === undefined ? child : cloneElement(child, undefined, decorateProseNodes(props.children, highlightDialogue, loreMatcher, seen))
  })
}

function decorateProseText(text: string, highlightDialogue: boolean, loreMatcher: LoreEntityMatcher | null, seen: Set<string> | undefined, keyPrefix: string): ReactNode {
  if (!text) return text
  const ranges = highlightDialogue ? findDialogueHighlightRanges(text) : []
  const nodes: ReactNode[] = []
  if (!ranges.length) {
    appendLoreNodes(nodes, text, loreMatcher, seen, keyPrefix)
    return nodes.length === 1 && typeof nodes[0] === 'string' ? nodes[0] : <Fragment key={`${keyPrefix}-lore-frag`}>{nodes}</Fragment>
  }
  let last = 0
  ranges.forEach((r, i) => {
    if (r.from > last) appendLoreNodes(nodes, text.slice(last, r.from), loreMatcher, seen, `${keyPrefix}-nar-${i}`)
    const dlg: ReactNode[] = []
    appendLoreNodes(dlg, text.slice(r.from, r.to), loreMatcher, seen, `${keyPrefix}-dlg-${i}`)
    nodes.push(<span key={`${keyPrefix}-dialogue-${i}`} className="nova-dialogue-highlight">{dlg}</span>)
    last = r.to
  })
  if (last < text.length) appendLoreNodes(nodes, text.slice(last), loreMatcher, seen, `${keyPrefix}-tail`)
  return <Fragment key={`${keyPrefix}-prose-frag`}>{nodes}</Fragment>
}

function appendLoreNodes(target: ReactNode[], text: string, loreMatcher: LoreEntityMatcher | null, seen: Set<string> | undefined, keyPrefix: string) {
  if (!text) return
  const matches = loreMatcher ? loreMatcher.findMatches(text, seen) : []
  if (!matches.length) { target.push(text); return }
  let last = 0
  matches.forEach((m, i) => {
    if (m.from > last) target.push(text.slice(last, m.from))
    target.push(<span key={`${keyPrefix}-lore-${i}`} className={LORE_LENS_CLASS} {...{ [LORE_LENS_ATTR]: m.itemId }}>{text.slice(m.from, m.to)}</span>)
    last = m.to
  })
  if (last < text.length) target.push(text.slice(last))
}

/** Manual choices override the user's default streaming presentation. */
export function ThinkingBlock({ projectId, message, content, streaming, showAgentSource = true }: { projectId: string; message: ThinkingChatMessage; content: string; streaming: boolean; showAgentSource?: boolean }) {
  const { t } = useTranslation()
  const motionIntensity = useMotionIntensity()
  const traceDisplay = useAgentTraceDisplay()
  const preview = content.split(/\r?\n/).find((line) => line.trim())?.trim().replace(/\s+/g, ' ') || ''
  const [expansion, setExpanded] = useVirtualizedMessageState<'auto' | boolean>('thinking-expanded', 'auto')
  const [contentExpanded, setContentExpanded] = useVirtualizedMessageState('thinking-content-expanded', false)
  const expanded = expansion === 'auto' ? traceDisplay === 'live' && streaming : expansion
  const displayContent = streaming && message.streaming_target_content !== undefined ? message.streaming_target_content : content
  const collapsible = content.length > 500 || content.split('\n').length > 8

  return (
    <div className="flex justify-start">
      <div className="w-full">
        <Collapsible open={expanded} onOpenChange={setExpanded} className="not-prose mb-0">
          <CollapsibleTrigger aria-label={t(expanded ? 'chat.trace.collapseThinking' : 'chat.trace.expandThinking')} className="flex w-full min-w-0 items-center gap-1 py-1 text-xs text-[var(--nova-text-muted)] transition-colors hover:text-[var(--nova-text)]">
            <span className={streaming ? 'shimmer shrink-0 text-xs font-medium' : 'shrink-0'}>{t(streaming && !preview ? 'chat.activity.thinking' : 'chat.trace.thinking')}</span>
            {preview ? (<><span aria-hidden="true" className="shrink-0">·</span><span data-thinking-preview className="min-w-0 flex-1 truncate text-left">{preview}</span></>) : <span className="flex-1" />}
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
                  <MarkdownContent content={displayContent} highlightDialogue={false} projectId={projectId} streaming={streaming} animateWords={motionIntensity === 'full'} />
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
