import type { TFunction } from 'i18next'
import type { Teller } from './types'

export const DEFAULT_NARRATIVE_STYLE_ID = 'rhythm'
const BUILTIN_IDS = new Set(['rhythm', 'classic', 'screenwriter', 'grimdark'])
const isUntouchedBuiltin = (teller: Teller) => BUILTIN_IDS.has(teller.id) && !teller.custom && !teller.builtin_overridden

export const resolveNarrativeStyle = (tellers: Teller[], requestedID?: string): Teller | undefined =>
  tellers.find((i) => i.id === requestedID) ?? tellers.find((i) => i.id === DEFAULT_NARRATIVE_STYLE_ID) ?? tellers[0]

export const narrativeStyleName = (teller: Teller, t: TFunction) =>
  isUntouchedBuiltin(teller) ? t(`narrativeStyle.builtin.${teller.id}.name`) : teller.name || teller.id

export const narrativeStyleDescription = (teller: Teller, t: TFunction) =>
  isUntouchedBuiltin(teller) ? t(`narrativeStyle.builtin.${teller.id}.description`) : teller.description || ''
