/** Best-effort synchronous parser for incomplete JSON streamed by tool-call argument deltas. */
export function parsePartialJson(raw: string): unknown {
  const input = raw.trim()
  if (!input) return undefined
  try { return JSON.parse(input) } catch { /* repair below */ }
  const repaired = repairPartialJson(input)
  if (!repaired) return undefined
  try { return JSON.parse(repaired) } catch { return undefined }
}

const PRIMITIVE_COMPLETIONS: Record<string, string> = {
  t: 'true', tr: 'true', tru: 'true',
  f: 'false', fa: 'false', fal: 'false', fals: 'false',
  n: 'null', nu: 'null', nul: 'null',
}

function repairPartialJson(input: string): string | undefined {
  if (input[0] !== '{' && input[0] !== '[' && input[0] !== '"') return undefined
  let out = ''
  const stack: Array<'{' | '['> = []
  let inString = false, escaped = false

  for (let i = 0; i < input.length; i += 1) {
    const ch = input[i]
    if (inString) {
      if (escaped) { out += ch; escaped = false }
      else if (ch === '\\') { out += ch; escaped = true }
      else if (ch === '"') { inString = false; out += ch }
      else if (ch === '\n') out += '\\n'
      else if (ch === '\r') out += '\\r'
      else if (ch === '\t') out += '\\t'
      else out += ch
      continue
    }
    if (ch === '"') inString = true
    else if (ch === '{' || ch === '[') stack.push(ch)
    else if ((ch === '}' && stack.at(-1) === '{') || (ch === ']' && stack.at(-1) === '[')) stack.pop()
    out += ch
  }

  if (inString) {
    if (escaped) out = out.slice(0, -1)
    else out = out.replace(/\\u[0-9a-fA-F]{0,3}$/, '')
    out += '"'
  }

  out = trimIncompleteTrailingToken(out, stack)
  for (let i = stack.length - 1; i >= 0; i -= 1) out += stack[i] === '{' ? '}' : ']'
  return out
}

function trimIncompleteTrailingToken(source: string, stack: Array<'{' | '['>): string {
  let out = source.trimEnd()
  const match = out.match(/([,:\[\{]\s*)(t|tr|tru|f|fa|fal|fals|n|nu|nul|-|[-+]?\d+(?:\.\d*)?[eE][-+]?)$/)
  if (match) {
    const token = match[2]
    const prefix = out.slice(0, out.length - token.length)
    out = PRIMITIVE_COMPLETIONS[token] ? `${prefix}${PRIMITIVE_COMPLETIONS[token]}` : prefix.trimEnd()
  } else if (/([,:\[\{]\s*)-?\d+\.$/.test(out)) {
    out = out.slice(0, -1)
  }

  while (true) {
    const trimmed = out.trimEnd()
    if (trimmed.endsWith(',')) { out = trimmed.slice(0, -1); continue }
    if (trimmed.endsWith(':')) {
      const withoutKey = stripTrailingObjectKey(trimmed.slice(0, -1).trimEnd())
      if (withoutKey !== null) { out = withoutKey; continue }
      return `${trimmed}null`
    }
    if (stack.at(-1) === '{') {
      const withoutKey = stripTrailingObjectKey(trimmed)
      if (withoutKey !== null) { out = withoutKey; continue }
    }
    return trimmed
  }
}

function stripTrailingObjectKey(text: string): string | null {
  if (!text.endsWith('"')) return null
  let idx = text.length - 2
  while (idx >= 0) {
    if (text[idx] === '"') {
      let backslashes = 0
      for (let b = idx - 1; b >= 0 && text[b] === '\\'; b -= 1) backslashes += 1
      if (backslashes % 2 === 0) break
    }
    idx -= 1
  }
  if (idx < 0) return null
  const beforeKey = text.slice(0, idx).trimEnd()
  return beforeKey.endsWith('{') ? beforeKey : beforeKey.endsWith(',') ? beforeKey.slice(0, -1).trimEnd() : null
}
