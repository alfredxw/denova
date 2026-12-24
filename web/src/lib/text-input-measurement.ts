let textMeasureCanvas: HTMLCanvasElement | null = null

export const parseCssPixels = (value: string): number => { const p = Number.parseFloat(value); return Number.isFinite(p) ? p : 0 }

/** Width available to compact composer text after accounting for start/end tools. */
export function resolveCompactTextWidth(element: HTMLElement, computed: CSSStyleDeclaration): number {
  const toolbar = element.closest<HTMLElement>('.nova-agent-composer-toolbar')
  let composerWidth = 0
  if (toolbar) {
    const style = window.getComputedStyle(toolbar)
    const gap = parseCssPixels(style.columnGap || style.gap)
    const startW = toolbar.querySelector<HTMLElement>('[data-slot="agent-composer-start"]')?.getBoundingClientRect().width || 0
    const endW = toolbar.querySelector<HTMLElement>('[data-slot="agent-composer-end"]')?.getBoundingClientRect().width || 0
    composerWidth = Math.max(0, (toolbar.getBoundingClientRect().width || toolbar.clientWidth) - startW - endW - gap * 2)
  }
  return Math.max(0, (composerWidth || element.clientWidth || parseCssPixels(computed.width)) - parseCssPixels(computed.paddingLeft) - parseCssPixels(computed.paddingRight))
}

export function measureLongestLineWidth(value: string, computed: CSSStyleDeclaration): number {
  if (!value) return 0
  const ctx = (textMeasureCanvas ??= document.createElement('canvas')).getContext('2d')
  if (!ctx) return 0
  ctx.font = computed.font || `${computed.fontStyle || 'normal'} ${computed.fontVariant || 'normal'} ${computed.fontWeight || '400'} ${computed.fontSize || '16px'} ${computed.fontFamily || 'sans-serif'}`
  return value.split(/\r\n|\r|\n/).reduce((max, line) => Math.max(max, ctx.measureText(line).width), 0)
}
