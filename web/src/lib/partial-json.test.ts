import { describe, expect, it } from 'vitest'
import { parsePartialJson } from './partial-json'

describe('parsePartialJson', () => {
  it('parses complete JSON values verbatim', () => {
    expect(parsePartialJson('{"path":"chapters/ch01.md","line":12}')).toEqual({
      path: 'chapters/ch01.md',
      line: 12,
    })
  })

  it('repairs unclosed strings, objects, and arrays during streaming', () => {
    expect(parsePartialJson('{"path":"chapters/ch01')).toEqual({ path: 'chapters/ch01' })
    expect(parsePartialJson('{"items":["a","b')).toEqual({ items: ['a', 'b'] })
    expect(parsePartialJson('{"content":"line1\\')).toEqual({ content: 'line1' })
    expect(parsePartialJson('{"content":"text\\u4e')).toEqual({ content: 'text' })
  })

  it('drops incomplete object keys and trailing colons or commas', () => {
    expect(parsePartialJson('{"path":"a.md",')).toEqual({ path: 'a.md' })
    expect(parsePartialJson('{"path":"a.md","content')).toEqual({ path: 'a.md' })
    expect(parsePartialJson('{"path":"a.md","content":')).toEqual({ path: 'a.md' })
  })

  it('handles incomplete primitives and numbers', () => {
    expect(parsePartialJson('{"ok":tr')).toEqual({ ok: true })
    expect(parsePartialJson('{"ok":fal')).toEqual({ ok: false })
    expect(parsePartialJson('{"value":nu')).toEqual({ value: null })
    expect(parsePartialJson('{"n":12.')).toEqual({ n: 12 })
    expect(parsePartialJson('{"n":1e')).toEqual({})
  })

  it('returns undefined for empty or non-JSON text', () => {
    expect(parsePartialJson('')).toBeUndefined()
    expect(parsePartialJson('not json at all')).toBeUndefined()
  })
})
