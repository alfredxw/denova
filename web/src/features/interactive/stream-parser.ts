const TAG_PREFIXES = ['<think', '</think']
const START_TAG_RE = /^<\s*think\s*>/i
const END_TAG_RE = /^<\s*\/\s*think\s*>/i
const ANY_TAG_RE = /<\s*\/?\s*think\s*>/i
const FIND_END_TAG_RE = /<\s*\/\s*think\s*>/i

export interface NarrativeChunk {
  text: string
  /** When true, caller must clear previously displayed streaming prose (it was an untagged thinking preamble). */
  reset: boolean
}

/** Streaming filter that passes narrative prose through while hiding `<think>` blocks and orphan `</think>` preambles. */
export function createInteractiveNarrativeFilter() {
  let buffer = ''
  let inThink = false
  let emittedVisible = false

  function drain(flushAll: boolean): NarrativeChunk {
    let output = ''
    let reset = false
    const requestReset = () => {
      if (!emittedVisible && !output) return
      reset = true
      output = ''
      emittedVisible = false
    }

    while (buffer) {
      if (inThink) {
        const end = FIND_END_TAG_RE.exec(buffer)
        if (end) {
          buffer = buffer.slice(end.index + end[0].length).replace(/^\s+/, '')
          inThink = false
          continue
        }
        const keep = flushAll ? 0 : partialTagSuffixLength(buffer)
        buffer = buffer.slice(buffer.length - keep)
        return { text: output, reset }
      }

      const start = START_TAG_RE.exec(buffer)
      if (start) {
        buffer = buffer.slice(start[0].length)
        inThink = true
        requestReset()
        continue
      }
      const end = END_TAG_RE.exec(buffer)
      if (end) {
        buffer = buffer.slice(end[0].length).replace(/^\s+/, '')
        requestReset()
        continue
      }

      const next = ANY_TAG_RE.exec(buffer)
      if (next && next.index > 0) {
        output += buffer.slice(0, next.index)
        emittedVisible = true
        buffer = buffer.slice(next.index)
        continue
      }
      if (next && next.index === 0) continue

      const keep = flushAll ? 0 : partialTagSuffixLength(buffer)
      const emit = buffer.slice(0, buffer.length - keep)
      if (emit) {
        output += emit
        emittedVisible = true
      }
      buffer = buffer.slice(buffer.length - keep)
      return { text: output, reset }
    }
    return { text: output, reset }
  }

  return {
    push(chunk: string): NarrativeChunk {
      if (!chunk) return { text: '', reset: false }
      buffer += chunk
      return drain(false)
    },
    flush: (): NarrativeChunk => drain(true),
  }
}

/** Strips `<think>` blocks and orphan `</think>` preambles from stored narrative prose. */
export function sanitizeStoredNarrative(text: string): string {
  if (!text) return text
  let result = text.replace(/<think>[\s\S]*?(?:<\/think>|$)/gi, '')
  const close = result.search(FIND_END_TAG_RE)
  if (close >= 0) result = result.slice(close).replace(FIND_END_TAG_RE, '')
  return result.replace(/<\/?\s*think\s*>/gi, '').trim()
}

function partialTagSuffixLength(value: string): number {
  const lower = value.toLowerCase()
  const max = Math.min(value.length, 11)
  for (let length = max; length > 0; length--) {
    const raw = lower.slice(lower.length - length)
    const suffix = raw.startsWith('<') ? raw.replace(/^<\s*\/\s*/, '</').replace(/^<\s*/, '<').replace(/\s+$/, '') : raw
    if (TAG_PREFIXES.some((tag) => tag.startsWith(suffix))) return length
  }
  return 0
}
