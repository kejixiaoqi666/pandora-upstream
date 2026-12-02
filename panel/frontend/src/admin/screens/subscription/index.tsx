import { SubscriptionTab } from '../nodes/SubscriptionTab'

// 订阅下发模块（11-10 从「节点与服务器」拆出）：只做分发，页面组件仍在 nodes/ 目录里。地址 /subscription，无页签。
export default function Subscription() {
  return <SubscriptionTab />
}
