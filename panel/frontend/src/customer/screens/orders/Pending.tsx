import { useState } from 'react'
import { cn } from '@/lib/utils'
import { failureText } from '../../../core/error-ref'
import { formatMoney } from '../../../core/format'
import { useNow } from '../../../core/useNow'
import { ConfirmModal, useToast } from '../../../ui'
import { Btn, Num } from '../../kit'
import { LoadError } from '../common/Blocks'
import { queryFailure, queryOutcome, useQueryOrderPayment, type QueryOutcome } from '../common/order-query'
import { orderTitle, useCancelOrder, useOpenOrders, type OrderRow } from '../common/orders'
import type { PayState } from '../common/PayFlow'
import { LIST, ListTitle, TEXT_BTN } from './Parts'

/** 取消确认写明退回什么：用过的优惠码、冻结的余额各自写；都没有就说没有扣钱 */
export function cancelBody(
  o: Pick<OrderRow, 'kind' | 'plan_name' | 'item_name' | 'interval' | 'interval_count' | 'payable_amount' | 'balance_applied' | 'discount_amount'>,
): string {
  let text = `${orderTitle(o)} · ${formatMoney(o.payable_amount)}。`
  const balance = o.balance_applied
  const discount = o.discount_amount
  if (balance > 0 && discount > 0) {
    text += `取消后用过的优惠码和冻结的 ${formatMoney(balance)} 余额会立即退回。`
  } else if (balance > 0) {
    text += `取消后冻结的 ${formatMoney(balance)} 余额会立即退回。`
  } else if (discount > 0) {
    text += `取消后用过的优惠码会退回，可以再用。`
  } else {
    text += `取消后这张单作废，没有扣钱。`
  }
  return `${text}如果你已经付过款，请不要取消：取消前系统会先向支付渠道核对一次，已付的按已付处理。`
}

/**
 * 「我已付款」（和付款页同一个叫法）：付完钱订单还挂着（回调丢了或还没到）时，让后端去渠道查一次。
 * 结果分三种显示在结果条里：已到账、渠道尚未确认、查询失败。
 */
export function PaymentRefresh({ orderId, onOutcome }: { orderId: string; onOutcome: (o: QueryOutcome) => void }) {
  const query = useQueryOrderPayment()
  const toast = useToast()
  const run = async () => {
    try {
      const outcome = queryOutcome(await query.mutateAsync(orderId))
      onOutcome(outcome)
      // 到账后订单离开待支付，这一行与按钮随之消失，结果条可能来不及被看到：再弹一条
      if (outcome.kind === 'settled') toast(outcome.text)
    } catch (e) {
      onOutcome(queryFailure(e))
    }
  }
  return (
    <button type="button" className={TEXT_BTN} disabled={query.isPending} onClick={() => void run()}>
      {query.isPending ? '正在查…' : '我已付款'}
    </button>
  )
}

export function RefreshNote({ outcome: o }: { outcome: QueryOutcome | undefined }) {
  if (!o) return null
  return (
    <p
      role="status"
      className={cn('m-0 mt-3 animate-enter rounded-xl px-3 py-2 text-label', o.kind === 'failed' ? 'bg-destructive-soft text-destructive' : 'bg-sunken text-muted-foreground')}
    >
      {o.text}
    </p>
  )
}

/** 还剩多久：一行里要和三个动作排得下，比提醒里的「N 分钟后自动取消」短；到点会取消写在块标题右边 */
function timeLeft(expiresAt: string | undefined, now: Date): string {
  if (!expiresAt) return ''
  const minutes = Math.ceil((Date.parse(expiresAt) - now.getTime()) / 60_000)
  return minutes > 0 ? `剩 ${minutes} 分钟` : '即将取消'
}

/**
 * 待支付置顶：每张单两行，上行买的什么与多少钱，下行还剩多久与动作；后端 30 分钟不付自动取消。
 * hold：订单页还在等下面的列表，这块先不画，等两样都到了再一起出来（index.tsx 的 waiting）
 */
export function PendingOrders({ onPay, hold }: { onPay: (s: PayState) => void; hold: boolean }) {
  const open = useOpenOrders()
  const cancel = useCancelOrder()
  const toast = useToast()
  // 每 30 秒刷新一次「现在」，让倒计时重算
  const now = useNow(30_000)
  const [confirming, setConfirming] = useState<OrderRow | null>(null)
  const [outcomes, setOutcomes] = useState<Record<string, QueryOutcome>>({})

  if (open.isPending || hold) return null
  if (open.isError) return <LoadError error={open.error} onRetry={() => void open.refetch()} what="待支付订单" />
  if (!open.data.orders.length) return null
  // 一屏至多一个实心主按钮：只有一张单时才用实心
  const single = open.data.orders.length === 1

  async function doCancel(o: OrderRow) {
    try {
      const r = await cancel.mutateAsync(o.id)
      toast(r.already_terminal ? '订单已经取消了' : '订单已取消')
    } catch (e) {
      toast(failureText(e, '取消失败'), 'danger')
    } finally {
      setConfirming(null)
    }
  }

  return (
    <section aria-label="待支付">
      <ListTitle aside={`${open.data.count} 笔 · 超时自动取消`}>待支付</ListTitle>
      <div className={cn(LIST, 'border-warn-line')}>
        {open.data.orders.map((o) => (
          <div key={o.id} role="group" aria-label={orderTitle(o)} className="px-4 py-3">
            <div className="flex items-baseline justify-between gap-3">
              <span className="min-w-0 text-body font-semibold wrap-anywhere">{orderTitle(o)}</span>
              <Num className="flex-none text-heading">{formatMoney(o.payable_amount)}</Num>
            </div>
            <div className="mt-2 flex flex-wrap items-center justify-end gap-x-3 gap-y-1">
              <span className="mr-auto text-label text-warn tabular-nums">{timeLeft(o.expires_at, now)}</span>
              {o.cancellable && (
                <button type="button" className={TEXT_BTN} onClick={() => setConfirming(o)}>
                  取消订单
                </button>
              )}
              {o.has_payment_intent && <PaymentRefresh orderId={o.id} onOutcome={(r) => setOutcomes((m) => ({ ...m, [o.id]: r }))} />}
              <Btn size="sm" tone={single ? 'hot' : 'soft'} onClick={() => onPay({ phase: 'choose', orderId: o.id, orderNo: o.order_no, amount: o.payable_amount })}>
                去支付
              </Btn>
            </div>
            <RefreshNote outcome={outcomes[o.id]} />
          </div>
        ))}
      </div>
      <ConfirmModal
        open={confirming !== null}
        title="取消这笔订单？"
        body={confirming ? cancelBody(confirming) : ''}
        confirmLabel="取消订单"
        cancelLabel="再想想"
        tone="danger"
        onConfirm={() => (confirming ? doCancel(confirming) : undefined)}
        onCancel={() => setConfirming(null)}
      />
    </section>
  )
}
