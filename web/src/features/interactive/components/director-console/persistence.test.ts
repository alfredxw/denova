import { beforeEach, describe, expect, it } from 'vitest'
import { readStoredDirectorConsoleTab, writeStoredDirectorConsoleTab } from './DirectorConsole'

describe('director-console persistence', () => {
  beforeEach(() => { window.localStorage.clear() })

  it('round-trips console tabs per story, rejects bogus values, and migrates legacy keys', () => {
    expect(readStoredDirectorConsoleTab('story-a')).toBeNull()
    writeStoredDirectorConsoleTab('story-a', 'controls')
    writeStoredDirectorConsoleTab('story-b', 'routes')
    expect(readStoredDirectorConsoleTab('story-a')).toBe('controls')
    expect(readStoredDirectorConsoleTab('story-b')).toBe('routes')
    window.localStorage.setItem('nova.directorConsole.tab.story-a', 'bogus')
    expect(readStoredDirectorConsoleTab('story-a')).toBeNull()

    window.localStorage.setItem('nova.directorConsole.stateTab.story-x', 'world')
    window.localStorage.setItem('nova.directorConsole.tab.story-y', 'branches')
    window.localStorage.setItem('nova.directorConsole.tab.story-z', 'tuning')
    expect(readStoredDirectorConsoleTab('story-x')).toBe('overview')
    expect(readStoredDirectorConsoleTab('story-y')).toBe('routes')
    expect(readStoredDirectorConsoleTab('story-z')).toBe('controls')
  })
})
