import { beforeEach, describe, expect, it } from 'vitest'
import { getContentFontScale } from './content-font-scale'
import { applyFontSettings, applyReadingTypographySettings, applyUIFontSize } from './font-variables'

const cssVar = (name: string) => document.documentElement.style.getPropertyValue(name)

describe('font variables', () => {
  beforeEach(() => { document.documentElement.removeAttribute('style'); applyFontSettings({ uiFontSize: 14, readingFontSize: 18 }) })

  it('scales the complete interface type ramp from one persisted value', () => {
    applyUIFontSize(18)
    expect(cssVar('--nova-ui-body-font-size')).toBe('18px')
    expect(cssVar('--nova-ui-compact-font-size')).toBe('16.7px')
    expect(cssVar('--nova-ui-display-font-size')).toBe('30.9px')
    expect(cssVar('--nova-ui-font-size')).toBe('18px')
  })

  it('clamps released values and preserves a readable lower bound', () => {
    applyUIFontSize(100); expect(cssVar('--nova-ui-font-size')).toBe('18px')
    applyUIFontSize(1)
    expect(cssVar('--nova-ui-nano-font-size')).toBe('10px')
    expect(cssVar('--nova-ui-font-size')).toBe('11px')
  })

  it('derives editor and terminal sizes from the reading scale', () => {
    applyReadingTypographySettings({ readingFontSize: 28 })
    expect(getContentFontScale()).toEqual({ sourceEditor: 21.8, terminal: 18.7 })
    expect(cssVar('--nova-source-editor-font-size')).toBe('21.8px')
    expect(cssVar('--nova-terminal-font-size')).toBe('18.7px')
  })
})
