import type { AdminScreenProps } from '../index'
import { SubscriptionTab } from './SubscriptionTab'

// 订阅下发模块（11-10 从「节点与服务器」拆出）；页面都在本目录（12-07 从 nodes/ 搬来），与节点共用的 infra、schemas、queries、logic 仍在 nodes/。12-06 起分四个页签（见 modules.ts）。
export default function Subscription({ tab }: AdminScreenProps) {
  return <SubscriptionTab tab={tab} />
}
