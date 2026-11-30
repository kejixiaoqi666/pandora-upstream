import type { AdminScreenProps } from '../index'
import { Coupons } from './Coupons'
import { Gifts } from './Gifts'

/**
 * 优惠与礼品卡：/marketing/coupons[/<券 id>]?status=active|paused、/marketing/gifts/<视图>[/<批次 id>]。
 * 注册与邀请、注册防护 11-10 起在 用户 › 注册与邀请（/users/signup），佣金与提现在 支付 › 佣金与提现（/payment/commission）。
 */
export default function Marketing({ tab, rest }: AdminScreenProps) {
  if (tab === 'gifts') return <Gifts rest={rest} />
  return <Coupons rest={rest} />
}
