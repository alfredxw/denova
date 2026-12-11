/**
 * Best-effort synchronous parser for incomplete JSON streamed by tool-call
 * argument deltas. Completes unclosed strings, objects, arrays, and trailing
 * delimiters for display formatting only; execution always uses raw input_text.
 */
export function parsePartialJson(raw: string): unknown {
  const input = raw.trim()
  if (!input) return undefined
  try {
    return JSON.parse(input)
  } catch {
    // Fall through to structural repair.
  }

  const repaired = repairPartialJson(input)
  if (!repaired) return undefined
  try {
    return JSON.parse(repaired)
  } catch {
    return undefined
  }
}

function repairPartialJson(input: string): string | undefined {
  const first = input[0]
  if (first !== '{' && first !== '[' && first !== '"') return undefined

  let out = ''
  const stack: Array<'{' | '['> = []
  let inString = false
  let escaped = false

  for (let i = 0; i < input.length; i += 1) {
    const ch = input[i]
    if (inString) {
      if (escaped) {
        out += ch
        escaped = false
        continue
      }
      if (ch === '\\') {
        out += ch
        escaped = true
        continue
      }
      if (ch === '"') {
        inString = false
        out += ch
        continue
      }
      // Escape raw control characters inside a partial string so JSON.parse accepts it.
      if (ch === '\n') { out += '\\n'; continue }
      if (ch === '\r') { out += '\\r'; continue }
      if (ch === '\t') { out += '\\t'; continue }
      out += ch
      continue
    }

    if (ch === '"') {
      inString = true
      out += ch
      continue
    }
    if (ch === '{' || ch === '[') {
      stack.push(ch)
      out += ch
      continue
    }
    if (ch === '}' || ch === ']') {
      const expected = ch === '}' ? '{' : '['
      if (stack.length > 0 && stack[stack.length - 1] === expected) {
        stack.pop()
      }
      out += ch
      continue
    }
    out += ch
  }

  if (inString) {
    // Drop dangling backslash or incomplete \uXXXX escape before closing the quote.
    if (escaped) {
      out = out.slice(0, -1)
    } else {
      const incompleteUnicode = out.match(/\\u[0-9a-fA-F]{0,3}$/)
      if (incompleteUnicode) {
        out = out.slice(0, -incompleteUnicode[0].length)
      }
    }
    out += '"'
  }

  out = trimIncompleteTrailingToken(out, stack)

  // Close remaining open containers in reverse order.
  for (let i = stack.length - 1; i >= 0; i -= 1) {
    out += stack[i] === '{' ? '}' : ']'
  }
  return out
}

function trimIncompleteTrailingToken(source: string, stack: Array<'{' | '['>): string {
  let out = source.trimEnd()

  // Complete or strip an incomplete primitive / number token at the end.
  const primitiveMatch = out.match(/([,:\[\{]\s*)(t|tr|tru|f|fa|fal|fals|n|nu|nul|-|[-+]?\d+(?:\.\d*)?[eE][-+]?)$/)
  if (primitiveMatch) {
    const token = primitiveMatch[2]
    const prefix = out.slice(0, out.length - token.length)
    if (token === 't' || token === 'tr' || token === 'tru') {
      out = `${prefix}true`
    } else if (token === 'f' || token === 'fa' || token === 'fal' || token === 'fals') {
      out = `${prefix}false`
    } else if (token === 'n' || token === 'nu' || token === 'nul') {
      out = `${prefix}null`
    } else {
      // Incomplete negative sign or exponent: drop the partial number value.
      out = prefix.trimEnd()
    }
  } else if (/([,:\[\{]\s*)-?\d+\.$/.test(out)) {
    // Trailing decimal point like `12.` -> `12`
    out = out.slice(0, -1)
  }

  // Iteratively trim trailing commas, colons, or lone object keys without values.
  while (true) {
    const trimmed = out.trimEnd()
    if (trimmed.endsWith(',')) {
      out = trimmed.slice(0, -1)
      continue
    }
    if (trimmed.endsWith(':')) {
      // Remove `"key":` when inside an object so the enclosing object stays valid.
      const withoutKey = stripTrailingObjectKey(trimmed.slice(0, -1).trimEnd())
      if (withoutKey !== null) {
        out = withoutKey
        continue
      }
      out = `${trimmed}null`
      break
    }
    // Inside an object, a trailing string after `{` or `,` is a partial property key with no colon yet.
    if (stack[stack.length - 1] === '{') {
      const withoutKey = stripTrailingObjectKey(trimmed)
      if (withoutKey !== null) {
        out = withoutKey
        continue
      }
    }
    out = trimmed
    break
  }
  return out
}

function stripTrailingObjectKey(text: string): string | null {
  if (!text.endsWith('"')) return null
  // Walk backward to find the opening quote of this string literal.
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
  if (beforeKey.endsWith('{')) return beforeKey
  if (beforeKey.endsWith(',')) return beforeKey.slice(0, -1).trimEnd()
  return null
}
