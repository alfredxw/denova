import { SlidersHorizontal, Sparkles } from 'lucide-react'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import type { ImagePreset, Teller } from '@/features/interactive/types'
import { narrativeStyleName, resolveNarrativeStyle } from '@/features/interactive/narrative-style'
import { BUILTIN_WRITING_SKILLS, DEFAULT_WRITING_SKILL, type WritingSkillOption } from '@/hooks/useWritingSkillOptions'
import { PersistedSettingsMenuSub } from './ComposerMenuRow'

const writingSkillLabel = (name: string, t: ReturnType<typeof useTranslation>['t']) =>
  name === 'novel-lite' ? t('chat.writingSkill.preset.lite')
    : name === 'novel-standard' ? t('chat.writingSkill.preset.standard') : name

export function WritingImagePresetMenu({ enabled, imagePresets, imagePresetID, saving, onChange }: {
  enabled: boolean
  imagePresets: ImagePreset[]
  imagePresetID: string
  saving?: boolean
  onChange: (value: string) => void | Promise<unknown>
}) {
  const { t } = useTranslation()
  const presets = useMemo(() => (
    imagePresets.some((p) => p.id === imagePresetID)
      ? imagePresets
      : [{ id: imagePresetID || 'game-cg', name: imagePresetID || 'game-cg', description: '', prompt: '', custom: true, version: 1 }, ...imagePresets]
  ), [imagePresetID, imagePresets])
  const selected = presets.find((p) => p.id === imagePresetID) ?? presets.find((p) => p.id === 'game-cg') ?? presets[0]

  return (
    <PersistedSettingsMenuSub
      icon={Sparkles}
      label={t('chat.imagePreset')}
      currentLabel={selected?.name || imagePresetID}
      value={selected?.id || imagePresetID}
      options={presets.map((p) => ({ id: p.id, label: p.name || p.id }))}
      saving={saving}
      disabled={!enabled}
      onValueChange={onChange}
    />
  )
}

export function WritingComposerSettingsMenu({ enabled, tellers, tellerID, writingSkills, writingSkill, savingTeller, savingWritingSkill, onTellerChange, onWritingSkillChange }: {
  enabled: boolean
  tellers: Teller[]
  tellerID: string
  writingSkills: WritingSkillOption[]
  writingSkill: string
  savingTeller?: boolean
  savingWritingSkill?: boolean
  onTellerChange: (value: string) => void | Promise<unknown>
  onWritingSkillChange: (value: string) => void | Promise<unknown>
}) {
  const { t } = useTranslation()
  const selectedTeller = resolveNarrativeStyle(tellers, tellerID)
  const restoreDefault = { id: '', label: t('chat.writingSettings.restoreDefault') }
  const normalizedSkills = useMemo(() => {
    if (writingSkills.some((o) => o.name === writingSkill)) return writingSkills
    const name = writingSkill || DEFAULT_WRITING_SKILL
    const scope = BUILTIN_WRITING_SKILLS.includes(name as typeof BUILTIN_WRITING_SKILLS[number]) ? 'builtin' : 'workspace'
    return [{ name, description: '', scope, path: '', active: true, agent: 'ide' as const }, ...writingSkills]
  }, [writingSkill, writingSkills])
  const selectedSkill = normalizedSkills.find((o) => o.name === writingSkill) ?? normalizedSkills.find((o) => o.name === DEFAULT_WRITING_SKILL)

  return (
    <>
      {tellers.length > 0 ? (
        <PersistedSettingsMenuSub
          icon={SlidersHorizontal}
          label={t('chat.teller')}
          currentLabel={selectedTeller ? narrativeStyleName(selectedTeller, t) : tellerID}
          value={selectedTeller?.id || tellerID}
          options={[restoreDefault, ...tellers.map((item) => ({ id: item.id, label: narrativeStyleName(item, t) }))]}
          saving={savingTeller}
          disabled={!enabled}
          onValueChange={onTellerChange}
        />
      ) : null}
      <PersistedSettingsMenuSub
        icon={Sparkles}
        label={t('chat.writingSkill')}
        currentLabel={selectedSkill ? `${writingSkillLabel(selectedSkill.name, t)} · ${t(`chat.writingSkill.source.${selectedSkill.scope}`)}` : writingSkill}
        value={selectedSkill?.name || writingSkill}
        options={[restoreDefault, ...normalizedSkills.map((o) => ({
          id: o.name, label: writingSkillLabel(o.name, t), meta: t(`chat.writingSkill.source.${o.scope}`),
        }))]}
        saving={savingWritingSkill}
        disabled={!enabled}
        emptyLabel={t('chat.writingSkill.empty')}
        onValueChange={onWritingSkillChange}
      />
    </>
  )
}
