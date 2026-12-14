export interface ProjectFileEditorPreferences {
  wordWrap: boolean
}

const PREFERENCES_KEY = 'nova.project-file-editor.preferences.v1'

export const defaultProjectFileEditorPreferences = (): ProjectFileEditorPreferences => ({ wordWrap: true })

export function readProjectFileEditorPreferences(): ProjectFileEditorPreferences {
  try {
    const raw = window.localStorage.getItem(PREFERENCES_KEY)
    if (!raw) return defaultProjectFileEditorPreferences()
    const parsed = JSON.parse(raw) as Partial<ProjectFileEditorPreferences>
    return { wordWrap: parsed.wordWrap !== false }
  } catch {
    return defaultProjectFileEditorPreferences()
  }
}

export function persistProjectFileEditorPreferences(preferences: ProjectFileEditorPreferences) {
  try {
    window.localStorage.setItem(PREFERENCES_KEY, JSON.stringify({ wordWrap: preferences.wordWrap }))
  } catch {
    // Keep defaults in restricted webviews.
  }
}
