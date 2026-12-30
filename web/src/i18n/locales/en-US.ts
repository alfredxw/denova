import common from './en-US/common'
import shell from './en-US/shell'
import writing from './en-US/writing'
import lore from './en-US/lore'
import chat from './en-US/chat'
import agents from './en-US/agents'
import trajectory from './en-US/trajectory'
import settings from './en-US/settings'
import settingPanel from './en-US/settingPanel'
import interactive from './en-US/interactive'
import market from './en-US/market'
import bailian from './en-US/bailian'
import platform from './en-US/platform'

const enUS = {
  ...common,
  ...shell,
  ...writing,
  ...lore,
  ...chat,
  ...agents,
  ...trajectory,
  ...settings,
  ...settingPanel,
  ...interactive,
  ...market,
  ...bailian,
  ...platform,
} as const

export default enUS
