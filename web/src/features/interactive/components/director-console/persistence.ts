export type DirectorConsoleTab = 'overview' | 'controls' | 'routes'

const REVEAL_PREFIX = 'nova.directorConsole.revealed.'
const TAB_PREFIX = 'nova.directorConsole.tab.'
const LEGACY_TAB_PREFIX = 'nova.directorConsole.stateTab.'

const storageKey = (prefix: string, storyId?: string) => `${prefix}${storyId || 'default'}`
const read = (key: string) => { try { return window.localStorage.getItem(key) } catch { return null } }
const write = (key: string, value: string) => { try { window.localStorage.setItem(key, value) } catch { /* ignore private mode */ } }

export const readStoredDirectorRevealed = (storyId?: string): boolean => read(storageKey(REVEAL_PREFIX, storyId)) === '1'
export const writeStoredDirectorRevealed = (storyId: string | undefined, revealed: boolean) => write(storageKey(REVEAL_PREFIX, storyId), revealed ? '1' : '0')

export function readStoredDirectorConsoleTab(storyId?: string): DirectorConsoleTab | null {
  const value = read(storageKey(TAB_PREFIX, storyId)) || read(storageKey(LEGACY_TAB_PREFIX, storyId))
  if (value === 'overview' || value === 'controls' || value === 'routes') return value
  if (value === 'tuning') return 'controls'
  if (value === 'branches') return 'routes'
  if (value === 'changes' || value === 'actors' || value === 'world' || value === 'plan') return 'overview'
  return null
}

export const writeStoredDirectorConsoleTab = (storyId: string | undefined, tab: DirectorConsoleTab) => write(storageKey(TAB_PREFIX, storyId), tab)
