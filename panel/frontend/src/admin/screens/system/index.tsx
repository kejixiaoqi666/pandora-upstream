import type { AdminScreenProps } from '../index'
import { SiteTab } from '../content/SiteTab'
import { ThemeTab } from '../content/ThemeTab'
import { SwitchesTab } from '../security/SwitchesTab'
import Setup from '../setup'
import { AiTab } from './AiTab'
import { ChannelsTab } from './ChannelsTab'
import { HooksTab } from './HooksTab'
import { RetentionTab } from './RetentionTab'
import { TemplatesTab } from './TemplatesTab'

// 设置：站点 / 主题与插槽 / 通知渠道 / 邮件模板 / Webhook / 降级开关 / 数据保留 / AI 运维 / 上线清单（11-10 起上线清单是这里的页签，页面仍在 screens/setup；12-24 起降级开关也在这里，页面仍在 screens/security）
export default function System({ tab }: AdminScreenProps) {
  switch (tab) {
    case 'notify':
      return <ChannelsTab />
    case 'templates':
      return <TemplatesTab />
    case 'hooks':
      return <HooksTab />
    case 'switches':
      return <SwitchesTab />
    case 'theme':
      return <ThemeTab />
    case 'retention':
      return <RetentionTab />
    case 'ai':
      return <AiTab />
    case 'setup':
      return <Setup />
    default:
      return <SiteTab />
  }
}
