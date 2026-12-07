import { useNow } from '../../kit'
import type { AdminScreenProps } from '../index'
import { ProvidersTab } from './ProvidersTab'
import { Commission } from './Commission'

// 支付模块（11-10 从「订单与收款」拆出）；页面都在本目录（12-07 从 billing/ 与 marketing/ 搬来），与订单、营销共用的 api、model、logic、queries、schemas 与样式仍在原处。
// 地址 /payment/providers、/payment/commission/<review|withdraw|settings>?status=open|done|all（原 /billing/commission、/marketing/commission）。
export default function Payment({ tab, rest }: AdminScreenProps) {
  const now = useNow()
  if (tab === 'commission') return <Commission rest={rest} />
  return <ProvidersTab now={now} />
}
