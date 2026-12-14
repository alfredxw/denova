import { useCallback, useEffect, useState } from 'react'
import type { StageCharacterLayout, StageTheme } from '@/features/settings/types'
import { fetchProjectSettings, fetchSettings } from '@/features/settings/api'
import { GLOBAL_SETTINGS_TARGET, projectSettingsTarget, subscribeSettingsTarget } from '@/features/settings/query'
import { clampNum } from '../../story-helpers'

const DEFAULTS = {
  theme: undefined as StageTheme | undefined, lineHeight: 1.78, scrimOpacity: 0.75,
  textOutline: false, textMaxWidth: 896, characterLayout: 'center' as StageCharacterLayout, characterSize: 0.7,
}

export function useStagePreferences(projectId: string) {
  const [prefs, setPrefs] = useState(DEFAULTS)
  const pid = projectId.trim()
  const apply = useCallback((settings: Awaited<ReturnType<typeof fetchProjectSettings>>) => {
    const e = settings.effective || {}
    setPrefs({
      theme: e.interactive_stage_theme ?? undefined,
      lineHeight: clampNum(e.interactive_stage_line_height, 1.35, 2.4, 1.78),
      scrimOpacity: clampNum(e.interactive_stage_scrim_opacity, 0, 1, 0.75),
      textOutline: e.interactive_stage_text_outline ?? false,
      characterLayout: e.interactive_stage_character_layout || 'center',
      characterSize: clampNum(e.interactive_stage_character_size, 0.4, 1, 0.7),
      textMaxWidth: clampNum(e.interactive_stage_text_max_width, 480, 1600, 896),
    })
  }, [])

  useEffect(() => {
    void (pid ? fetchProjectSettings(pid) : fetchSettings()).then(apply).catch((err) => {
      console.warn('[use-stage-preferences.ts] failed to load story stage display settings', err)
      setPrefs(DEFAULTS)
    })
    return subscribeSettingsTarget(pid ? projectSettingsTarget(pid) : GLOBAL_SETTINGS_TARGET, apply)
  }, [apply, pid])

  return prefs
}
