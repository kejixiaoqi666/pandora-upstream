import { useMutation, useQueryClient } from '@tanstack/react-query'
import { z } from 'zod'
import { isApiError } from '../../../core/api-error'
import { failureText } from '../../../core/error-ref'
import { useApi } from '../../../shell/runtime'
import { archivedRefundText, ORDER_STATUSES, PAID_STATUSES } from './orders'

/** 与 Go billing.OrderPaymentQuery 的 json tag 一一对应；quarantine_kind 带 omitempty */
export const orderQuerySchema = z.object({
  order_id: z.string(),
  order_no: z.string(),
  provider_code: z.string(),
  channel_status: z.enum(['paid', 'unpaid', 'not_found']),
  reconciled: z.boolean(),
  already_recorded: z.boolean(),
  quarantine_kind: z.string().optional(),
  order_status: z.enum(ORDER_STATUSES),
})
type OrderQueryResult = z.output<typeof orderQuerySchema>

/** 三种结果：settled 已到账、pending 渠道尚未确认、failed 查询失败；wallet 为真时给「去钱包看看」按钮 */
export interface QueryOutcome {
  kind: 'settled' | 'pending' | 'failed'
  text: string
  wallet?: boolean
}

export function queryOutcome(r: OrderQueryResult): QueryOutcome {
  if (r.channel_status !== 'paid') {
    return {
      kind: 'pending',
      text: r.channel_status === 'not_found' ? '支付渠道还没有这笔付款的记录。刚付完的话，请过一两分钟再刷新。' : '支付渠道尚未确认收到付款。刚付完的话，请过一两分钟再刷新。',
    }
  }
  if (r.quarantine_kind === 'archived_plan') {
    // 套餐归档后才付款（10-16）：不开通，自动转入余额；查单结果里没有手续费，用统一说法
    return { kind: 'settled', text: `款项已到账，但套餐已停售，没有开通；${archivedRefundText(undefined)}。`, wallet: true }
  }
  if (r.quarantine_kind === 'released_order') {
    // 订单取消或超时后才到的款（Go payment afterSettleQuarantine，11-10）：同一事务里自动转入余额，手续费不退；
    // 关单 1 分钟内到的还会用这笔钱按原单自动重买。查单结果分不出重买了没有，两种都说
    return {
      kind: 'settled',
      text: `款项已到账，但订单已关闭，没有按它开通；${archivedRefundText(undefined)}。关单后 1 分钟内付的，会用这笔钱按原单自动重新下单开通。`,
      wallet: true,
    }
  }
  if (r.quarantine_kind === 'refund_before_success') {
    // 渠道先通知退款、后通知付款成功（Go payment refund_first.go）：没有开通，全额退款的已原路退回，其余等人工核对
    return { kind: 'settled', text: '支付渠道先通知这笔付款已退款，所以没有开通。付款处理中，请提交工单联系客服核对。' }
  }
  if (r.quarantine_kind) {
    // 订单已付过（excess_capture）、这份套餐不收这笔续费或更换（ineligible_subscription）：款项单独记着，等人工处理
    const why =
      r.quarantine_kind === 'excess_capture'
        ? '这张订单之前已经付过，这笔没有重复开通'
        : r.quarantine_kind === 'ineligible_subscription'
          ? '这份套餐现在不能再按这张订单续费或更换，没有开通'
          : '没有开通'
    return { kind: 'settled', text: `款项已到账，但${why}。这笔钱已单独记录，请提交工单，我们会转入余额或退回。` }
  }
  if (PAID_STATUSES.has(r.order_status)) return { kind: 'settled', text: '已到账，订单已完成。' }
  return { kind: 'pending', text: '支付渠道显示已付款，正在入账，请稍后刷新。' }
}

export function queryFailure(e: unknown): QueryOutcome {
  if (isApiError(e, 'network_error')) return { kind: 'failed', text: '查询失败：网络不通，请检查网络后重试。' }
  if (isApiError(e, 'rate_limited')) return { kind: 'failed', text: '查询太频繁了，请稍等一分钟再试。' }
  // 渠道停用 / 不支持查单 / 渠道查询失败 / 从未发起过支付：服务端给的是中文原因，原样显示；5xx 再接排障编号
  return { kind: 'failed', text: `查询失败：${failureText(e, '请稍后重试')}` }
}

/** POST v1/orders/{id}/query：无 body、不要幂等键（同一笔钱只会记一次）；按账号限流每分钟 6 次 */
export function useQueryOrderPayment() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => api.post(`v1/orders/${encodeURIComponent(id)}/query`, orderQuerySchema),
    // 补记了就是订单、余额、订阅都可能变了；没补记也重拉一次，看到的是最新状态
    onSettled: () => void client.invalidateQueries({ queryKey: ['customer'] }),
  })
}
