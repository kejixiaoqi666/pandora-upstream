import { useNow } from '../../kit'
import type { AdminScreenProps } from '../index'
import { ProvidersTab } from '../billing/ProvidersTab'
import { Commission } from '../marketing/Commission'

// 支付模块（11-10 从「订单与收款」拆出）：只做分发，页面组件仍在 billing/ 与 marketing/ 目录里。
// 地址 /payment/providers、/payment/commission/<review|withdraw|settings>?status=open|done|all（原 /billing/commission、/marketing/commission）。
export default function Payment({ tab, rest }: AdminScreenProps) {
  const now = useNow()
  if (tab === 'commission') return <Commission rest={rest} />
  return <ProvidersTab now={now} />
}
