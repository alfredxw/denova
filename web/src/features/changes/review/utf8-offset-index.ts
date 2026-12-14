export interface TextPosition { lineNumber: number; column: number }
interface IndexedLine { u0: number; u1: number; uAfter: number; b0: number; b1: number; bAfter: number }

const utf8Width = (cp: number) => (cp <= 0x7f ? 1 : cp <= 0x7ff ? 2 : cp <= 0xffff ? 3 : 4)
const clampInt = (v: number, min: number, max: number) => (Number.isFinite(v) ? Math.min(max, Math.max(min, Math.trunc(v))) : min)

function findLine(lines: IndexedLine[], offset: number, key: 'b0' | 'u0'): number {
  let lo = 0, hi = lines.length - 1
  while (lo < hi) { const mid = Math.ceil((lo + hi) / 2); if (lines[mid][key] <= offset) lo = mid; else hi = mid - 1 }
  return lo
}

function scanLine(text: string, start: number, end: number, limit: number, byBytes: boolean): number {
  let pos = start, bytes = 0
  while (pos < end) {
    const cp = text.codePointAt(pos) ?? text.charCodeAt(pos), w = utf8Width(cp), u = cp > 0xffff ? 2 : 1
    if (byBytes ? bytes + w > limit : pos - start + u > limit) break
    bytes += w; pos += u
  }
  return byBytes ? pos - start : bytes
}

function indexLines(text: string): IndexedLine[] {
  const result: IndexedLine[] = []
  let u0 = 0, b0 = 0, u = 0, b = 0
  while (u < text.length) {
    const code = text.charCodeAt(u)
    if (code === 10 || code === 13) {
      const u1 = u, b1 = b, step = code === 13 && text.charCodeAt(u + 1) === 10 ? 2 : 1
      u += step; b += step
      result.push({ u0, u1, uAfter: u, b0, b1, bAfter: b })
      u0 = u; b0 = b
      continue
    }
    const cp = text.codePointAt(u) ?? code
    u += cp > 0xffff ? 2 : 1; b += utf8Width(cp)
  }
  result.push({ u0, u1: text.length, uAfter: text.length, b0, b1: b, bAfter: b })
  return result
}

/** Maps UTF-8 byte offsets persisted by the change ledger to UTF-16 line/column coordinates. */
export class Utf8OffsetIndex {
  readonly text: string
  readonly byteLength: number
  readonly lineCount: number
  private readonly lines: IndexedLine[]

  constructor(text: string) {
    this.text = text
    this.lines = indexLines(text)
    this.byteLength = this.lines[this.lines.length - 1].bAfter
    this.lineCount = this.lines.length
  }

  positionAtByteOffset(offset: number): TextPosition {
    const target = clampInt(offset, 0, this.byteLength), idx = findLine(this.lines, target, 'b0'), l = this.lines[idx]
    return { lineNumber: idx + 1, column: scanLine(this.text, l.u0, l.u1, Math.min(target, l.b1) - l.b0, true) + 1 }
  }

  byteOffsetAtPosition({ lineNumber, column }: TextPosition): number {
    const l = this.lines[clampInt(lineNumber, 1, this.lines.length) - 1]
    return l.b0 + scanLine(this.text, l.u0, l.u1, clampInt(column, 1, l.u1 - l.u0 + 1) - 1, false)
  }

  byteOffsetAtUtf16Offset(offset: number): number {
    const target = clampInt(offset, 0, this.text.length), l = this.lines[findLine(this.lines, target, 'u0')]
    return target > l.u1 ? l.b1 + Math.min(target - l.u1, l.bAfter - l.b1) : l.b0 + scanLine(this.text, l.u0, l.u1, target - l.u0, false)
  }

  utf16OffsetAtByteOffset(offset: number): number {
    const target = clampInt(offset, 0, this.byteLength), l = this.lines[findLine(this.lines, target, 'b0')]
    return target > l.b1 ? l.u1 + Math.min(target - l.b1, l.uAfter - l.u1) : l.u0 + scanLine(this.text, l.u0, l.u1, target - l.b0, true)
  }

  sliceBytes(start: number, end: number): string {
    const s = clampInt(start, 0, this.byteLength), e = clampInt(end, s, this.byteLength)
    return this.text.slice(this.utf16OffsetAtByteOffset(s), this.utf16OffsetAtByteOffset(e))
  }
}
