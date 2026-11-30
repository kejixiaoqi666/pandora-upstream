import type { AdminScreenProps } from '../index'
import { SiteTab } from '../content/SiteTab'
import { ThemeTab } from '../content/ThemeTab'
import Setup from '../setup'
import { ChannelsTab } from './ChannelsTab'
import { HooksTab } from './HooksTab'
import { RetentionTab } from './RetentionTab'
import { TemplatesTab } from './TemplatesTab'

// 设置：站点 / 主题与插槽 / 通知渠道 / 邮件模板 / Webhook / 数据保留 / 上线清单（11-10 起上线清单是这里的页签，页面仍在 screens/setup）
export default function System({ tab }: AdminScreenProps) {
  switch (tab) {
    case 'notify':
      return <ChannelsTab />
    case 'templates':
      return <TemplatesTab />
    case 'hooks':
      return <HooksTab />
    case 'theme':
      return <ThemeTab />
    case 'retention':
      return <RetentionTab />
    case 'setup':
      return <Setup />
    default:
      return <SiteTab />
  }
}
