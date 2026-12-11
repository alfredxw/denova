import { useMemo } from 'react'
import { parsePartialJson } from '@/lib/partial-json'
import { useBottomScrollLock } from '@/hooks/useBottomScrollLock'

interface StreamingToolInputProps {
  rawInput: string
  streamKey: string
  streaming?: boolean
}

/** Presents a readable projection without changing the execution-authoritative raw input. */
export function StreamingToolInput({ rawInput, streamKey, streaming = true }: StreamingToolInputProps) {
  const scrollLock = useBottomScrollLock<HTMLPreElement>({
    enabled: streaming,
    resetKey: `${streamKey}:tool-input-stream`,
    contentKey: rawInput.length,
  })

  const displayInput = useMemo(() => {
    const parsed = parsePartialJson(rawInput)
    if (parsed === undefined) return rawInput
    try {
      return JSON.stringify(parsed, null, 2) ?? rawInput
    } catch {
      return rawInput
    }
  }, [rawInput])

  return (
    <div
      data-language="json"
      className="group relative w-full overflow-hidden border nova-tool-surface rounded-none border-x-0 border-b-0 border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-accent-green)]"
      style={{ containIntrinsicSize: 'auto 200px', contentVisibility: 'auto' }}
    >
      <pre
        ref={scrollLock.ref}
        onScroll={scrollLock.onScroll}
        onWheel={scrollLock.onWheel}
        onKeyDown={scrollLock.onKeyDown}
        aria-busy={streaming}
        data-nova-scroll-lock="tool-input-stream"
        data-nova-tool-input-stream
        className="m-0 min-w-0 max-w-full max-h-32 overflow-x-hidden overflow-y-auto px-3 py-2.5 font-mono text-[11px] leading-relaxed whitespace-pre-wrap [overflow-anchor:none] [overflow-wrap:anywhere]"
      >
        {displayInput}
      </pre>
    </div>
  )
}
