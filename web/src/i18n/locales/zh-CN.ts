import common from './zh-CN/common'
import shell from './zh-CN/shell'
import writing from './zh-CN/writing'
import lore from './zh-CN/lore'
import chat from './zh-CN/chat'
import agents from './zh-CN/agents'
import trajectory from './zh-CN/trajectory'
import settings from './zh-CN/settings'
import settingPanel from './zh-CN/settingPanel'
import interactive from './zh-CN/interactive'
import market from './zh-CN/market'
import bailian from './zh-CN/bailian'
import platform from './zh-CN/platform'

const zhCN = {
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

export default zhCN
