import { useNow } from '../../kit'
import type { AdminScreenProps } from '../index'
import { AdjustTab } from './AdjustTab'
import { ArrearsTab } from './ArrearsTab'
import { OrdersTab } from './OrdersTab'

// 订单模块：订单 / 待处理到账 / 收入调整。支付渠道与佣金提现 11-10 起在「支付」模块（screens/payment）。
export default function Billing({ tab, rest }: AdminScreenProps) {
  const now = useNow()
  if (tab === 'arrears') return <ArrearsTab now={now} />
  if (tab === 'adjust') return <AdjustTab />
  if (tab === 'nodes') return <OrdersTab rest={rest} now={now} tab="nodes" />
  return <OrdersTab rest={rest} now={now} tab="orders" />
}
