import type { ITheme } from '@xterm/xterm'

const FALLBACKS = {
  dark: { background: '#141412', foreground: '#e8e8e2', border: '#2a2a27' },
  light: { background: '#fafafa', foreground: '#1b1b1b', border: '#dedede' },
} as const

const DARK_ANSI = {
  black: '#3a3a36', red: '#d37a73', green: '#8eae98', yellow: '#c49a58',
  blue: '#7f9dc0', magenta: '#b18ec2', cyan: '#79aeae', white: '#d8d8d2',
  brightBlack: '#6d6d66', brightRed: '#e2938c', brightGreen: '#a6c4af',
  brightYellow: '#d9b478', brightBlue: '#9db8d6', brightMagenta: '#c7a8d5',
  brightCyan: '#96c5c5', brightWhite: '#f3f3ee',
} as const

const LIGHT_ANSI = {
  black: '#3c3c3c', red: '#963f39', green: '#2f6944', yellow: '#8a611f',
  blue: '#385378', magenta: '#6a4380', cyan: '#26605f', white: '#8c8c8c',
  brightBlack: '#6a6a6a', brightRed: '#b4544d', brightGreen: '#417f57',
  brightYellow: '#a3752b', brightBlue: '#4a6b96', brightMagenta: '#82589a',
  brightCyan: '#357a78', brightWhite: '#1b1b1b',
} as const

const cssVar = (name: string, fallback: string) =>
  (typeof window === 'undefined' ? '' : window.getComputedStyle(document.documentElement).getPropertyValue(name).trim()) || fallback

/** Build the xterm theme from live CSS variables for the active workbench theme. */
export function terminalTheme(dark: boolean): ITheme {
  const fb = dark ? FALLBACKS.dark : FALLBACKS.light
  const background = cssVar('--nova-bg', fb.background)
  const foreground = cssVar('--nova-text', fb.foreground)
  return {
    background,
    foreground,
    cursor: foreground,
    cursorAccent: background,
    selectionBackground: cssVar('--nova-active', fb.border),
    selectionInactiveBackground: cssVar('--nova-hover', fb.border),
    ...(dark ? DARK_ANSI : LIGHT_ANSI),
  }
}
