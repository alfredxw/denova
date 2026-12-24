import { forwardRef, useLayoutEffect, useRef } from 'react'
import { HighlightedText } from '@/components/common/HighlightedText'
import { Textarea, type TextareaProps } from '@/components/ui/textarea'
import { cn } from '@/lib/utils'

interface SearchHighlightTextareaProps extends TextareaProps {
  highlightQuery?: string
  containerClassName?: string
}

/** Overlays a synchronized `<pre>` highlight layer behind a transparent-text Textarea when `highlightQuery` is non-empty. */
export const SearchHighlightTextarea = forwardRef<HTMLTextAreaElement, SearchHighlightTextareaProps>(function SearchHighlightTextarea({ highlightQuery, containerClassName, className, value, onScroll, style, ...props }, forwardedRef) {
  const query = highlightQuery?.trim() || ''
  const text = String(value ?? '')
  const textareaRef = useRef<HTMLTextAreaElement | null>(null)
  const overlayRef = useRef<HTMLPreElement | null>(null)

  const syncScroll = () => {
    if (!textareaRef.current || !overlayRef.current) return
    overlayRef.current.scrollTop = textareaRef.current.scrollTop
    overlayRef.current.scrollLeft = textareaRef.current.scrollLeft
  }

  useLayoutEffect(syncScroll, [query, text])

  return (
    <div className={cn('relative w-full', containerClassName)}>
      {query && (
        <pre ref={overlayRef} aria-hidden="true" className={cn(className, 'pointer-events-none absolute inset-0 m-0 overflow-hidden whitespace-pre-wrap break-words border-transparent bg-transparent')}>
          <HighlightedText text={text} query={query} />
        </pre>
      )}
      <Textarea
        ref={(node) => {
          textareaRef.current = node
          if (typeof forwardedRef === 'function') forwardedRef(node)
          else if (forwardedRef) forwardedRef.current = node
        }}
        value={value}
        className={className}
        style={query ? { ...style, color: 'transparent', caretColor: 'var(--nova-text)' } : style}
        onScroll={(e) => { syncScroll(); onScroll?.(e) }}
        {...props}
      />
    </div>
  )
})
