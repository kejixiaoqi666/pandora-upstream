import { useQueryClient } from '@tanstack/react-query'
import { useEffect, useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { formatDate, formatMoney } from '../../../core/format'
import { navigate } from '../../../core/router'
import { Skeleton } from '../../../ui'
import { Btn, Icon, Sheet } from '../../kit'
import { useSiteTimeZone } from '../../queries'
import type { PaymentMethod } from './catalog'
import { isPlanArchivedRefund, PAID_STATUSES, useOrder, type OrderDetail } from './orders'
import { armLaunch } from './pay-launch'
import { Choose, SHEET_END, type PickerView } from './PayMethodPicker'
import { PayPanel, archivedPaidText } from './PayPanel'

export type PayState =
  /** 下单成功、待外部支付：弹窗一打开就发起 pay 并跳收银台 */
  | { phase: 'redirect'; orderId: string; orderNo: string; amount: number; method: PaymentMethod }
  /** 0 元订单已当场履约，或回跳后确认已支付（含在付款面板里轮询到已付） */
  | { phase: 'done'; orderId: string }
  /** 收银台回跳：轮询订单直到 paid / fulfilled，最多 2 分钟 */
  | { phase: 'confirm'; orderId: string }
  /** 已有的待支付订单（订单页「去支付」）：先选支付方式，选完进入 redirect */
  | { phase: 'choose'; orderId: string; orderNo: string; amount: number }

/** 回跳地址：相对入口页解析，令用户端在后台前缀或子路径下也成立；后端要求以 PublicBaseURL + "/" 开头 */
export function payReturnUrl(orderId: string, base = window.location.href): string {
  return new URL(`./#/orders/${encodeURIComponent(orderId)}?paid=1`, base).href
}

/** 支付成功文案，按订单种类（契约用户端-03 支付条目） */
export function paySuccessText(o: Pick<OrderDetail, 'kind' | 'paid_amount' | 'total_amount' | 'subscription_period_end'>, timeZone?: string): string {
  switch (o.kind) {
    case 'topup':
      return `余额 +${formatMoney(o.paid_amount || o.total_amount)}`
    case 'stack':
      return '已叠加，总流量加上了'
    case 'traffic_reset':
      return '本期流量已清零'
    case 'boost':
      return '流量已加上'
    case 'upgrade':
      return '已换好，链接不变'
    // 独立节点：订单上的到期日是那份订阅的，不写
    case 'node':
      return '节点已开通，在 App 里更新一下就能用'
    default:
      return o.subscription_period_end ? `已开通，有效期至 ${formatDate(o.subscription_period_end, timeZone)}` : '已开通'
  }
}

/** 回跳后要刷新的读数：余额、套餐、订单全在 customer 前缀下 */
function useRefreshAccount() {
  const client = useQueryClient()
  return () => void client.invalidateQueries({ queryKey: ['customer'] })
}

const TITLES: Record<PayState['phase'], string> = { redirect: '付款', done: '支付成功', confirm: '正在确认支付结果', choose: '去支付' }

/**
 * onUnpayable：支付接口确认订单已不可支付（别处取消、已超时或已付掉等）时调用，
 * 结账与充值借它 forget() 记下的待支付单，下次同样的请求重新下单。
 * 409 conflict 会先刷新订单，只有确认不是待付才调；payment_in_progress 从不调。
 */
/** onOtherMethod：调用方自己选付款方式时（如充值弹层），付款面板里「换个付款方式」回到调用方 */
export function PaymentModal({
  state: given,
  onClose,
  onUnpayable,
  onOtherMethod,
}: {
  state: PayState | null
  onClose: () => void
  onUnpayable?: () => void
  onOtherMethod?: () => void
}) {
  // choose 态选定后在弹窗内部转成 redirect；换了订单或关掉就作废
  const [picked, setPicked] = useState<{ orderId: string; method: PaymentMethod } | null>(null)
  // 回跳确认等久了点「继续付款」：同一张单转成 choose 态
  const [resumed, setResumed] = useState<Extract<PayState, { phase: 'choose' }> | null>(null)
  // 回跳确认按地址里的那张单一直查（继续付款以后也查），付掉了就回到成功态
  const confirm = useConfirmation(given?.phase === 'confirm' ? given.orderId : undefined)
  const chosen: PayState | null = given?.phase === 'confirm' && resumed?.orderId === given.orderId && !confirm.paid ? resumed : given
  const state: PayState | null =
    chosen?.phase === 'choose' && picked?.orderId === chosen.orderId
      ? { phase: 'redirect', orderId: chosen.orderId, orderNo: chosen.orderNo, amount: chosen.amount, method: picked.method }
      : chosen
  const close = () => {
    setPicked(null)
    setResumed(null)
    onClose()
  }
  // 付款面板里轮询到已付：就地换成成功态
  const [paidHere, setPaidHere] = useState<string | null>(null)
  const [view, setView] = useState<PickerView>(null)
  const title = !state ? '' : (state.phase === 'confirm' && confirm.paid) || paidHere === stateOrder(state) ? '支付成功' : TITLES[state.phase]
  return (
    <Sheet open={state !== null} onClose={view ? () => setView(null) : close} title={view ?? title}>
      <div className={SHEET_END}>
        {state?.phase === 'choose' && (
          <Choose
            state={state}
            sheet={{ view, setView }}
            onPick={(method) => {
              armLaunch(state.orderId)
              setPicked({ orderId: state.orderId, method })
            }}
            onLater={close}
          />
        )}
        {state?.phase === 'redirect' &&
          (paidHere === state.orderId ? (
            <Done orderId={state.orderId} onClose={close} />
          ) : (
            <PayPanel
              orderId={state.orderId}
              amount={state.amount}
              method={state.method}
              returnUrl={payReturnUrl(state.orderId)}
              onPaid={() => setPaidHere(state.orderId)}
              onUnpayable={onUnpayable}
              onOtherMethod={picked ? () => setPicked(null) : onOtherMethod}
              onLater={() => {
                close()
                navigate('/orders')
              }}
            />
          ))}
        {state?.phase === 'done' && <Done orderId={state.orderId} onClose={close} />}
        {state?.phase === 'confirm' && (
          <Confirming confirm={confirm} onClose={close} onResume={(o) => setResumed({ phase: 'choose', orderId: o.id, orderNo: o.order_no, amount: o.payable_amount })} />
        )}
      </div>
    </Sheet>
  )
}

const stateOrder = (s: PayState) => s.orderId
const BODY = 'flex flex-col items-center gap-4 pt-1 text-center text-foreground'

// ---------------------------------------------------------------------------
// 成功态
// ---------------------------------------------------------------------------
function Done({ orderId, onClose }: { orderId: string; onClose: () => void }) {
  const order = useOrder(orderId)
  const refresh = useRefreshAccount()
  // 打开即刷新一次账户读数（余额、套餐）
  useEffect(() => refresh(), []) // eslint-disable-line react-hooks/exhaustive-deps
  return <SuccessBody order={order.data} loading={order.isPending} onClose={onClose} />
}

/** 付完点「完成」去哪：充值回钱包看余额，其余（套餐、叠加、重置、节点……）去我的套餐 */
const afterPaid = (kind: OrderDetail['kind'] | undefined) => (kind === 'topup' ? '/wallet' : '/subs')

function SuccessBody({ order, loading, onClose }: { order: OrderDetail | undefined; loading: boolean; onClose: () => void }) {
  const tz = useSiteTimeZone()
  return (
    <div className={BODY}>
      <span className="grid size-14 place-items-center rounded-full bg-success-soft text-success">
        <Icon name="check" size={28} />
      </span>
      <div className="text-heading">{loading ? <Skeleton width={160} height={16} /> : order ? paySuccessText(order, tz) : '订单已完成'}</div>
      <Btn
        tone="primary"
        full
        data-autofocus
        onClick={() => {
          onClose()
          navigate(afterPaid(order?.kind))
        }}
      >
        完成
      </Btn>
    </div>
  )
}

// ---------------------------------------------------------------------------
// 回跳确认：3 秒一次、最多 2 分钟；orders.changed 到了也会立即重拉
// ---------------------------------------------------------------------------
const POLL_MS = 3000

const POLL_LIMIT_MS = 120_000
/** 回跳后这么久还没到账：多半是在收银台取消了或没付完，改口「还没收到付款」并给「继续付款」，后台照旧查满 2 分钟 */
const SLOW_MS = 8000

function useConfirmation(orderId: string | undefined) {
  // 超时按订单记：同一个弹窗里换了订单，新订单重新计满 2 分钟
  const [timedOutFor, setTimedOutFor] = useState<string | null>(null)
  const timedOut = orderId !== undefined && timedOutFor === orderId
  const [slowFor, setSlowFor] = useState<string | null>(null)
  const slow = orderId !== undefined && slowFor === orderId
  const order = useOrder(orderId, timedOut ? false : POLL_MS)
  const refresh = useRefreshAccount()
  const status = order.data?.status
  const paid = status !== undefined && PAID_STATUSES.has(status)
  const closed = status === 'cancelled' || status === 'expired'

  useEffect(() => {
    if (orderId === undefined) return
    const timer = setTimeout(() => setTimedOutFor(orderId), POLL_LIMIT_MS)
    const slowTimer = setTimeout(() => setSlowFor(orderId), SLOW_MS)
    return () => {
      clearTimeout(timer)
      clearTimeout(slowTimer)
    }
  }, [orderId])
  // 转为已支付、或套餐停售转了余额时刷新余额、套餐
  const refunded = order.data !== undefined && isPlanArchivedRefund(order.data)
  useEffect(() => {
    if (paid || refunded) refresh()
  }, [paid, refunded]) // eslint-disable-line react-hooks/exhaustive-deps
  return { order, status, paid, closed, timedOut, slow }
}

/** onResume：订单还能付时「继续付款」，回到选付款方式、再进付款面板（还是这张单） */
function Confirming({ confirm, onClose, onResume }: { confirm: ReturnType<typeof useConfirmation>; onClose: () => void; onResume: (o: OrderDetail) => void }) {
  const { order, status, paid, closed, timedOut, slow } = confirm
  if (paid) return <SuccessBody order={order.data} loading={false} onClose={onClose} />

  const message = order.isError
    ? isApiError(order.error, 'not_found')
      ? '找不到这个订单。'
      : '暂时查不到支付结果，可稍后在订单中查看。'
    : closed
      ? status === 'expired'
        ? '订单已超时取消，没有扣款。'
        : order.data && isPlanArchivedRefund(order.data)
          ? archivedPaidText(order.data)
          : '订单已取消。'
      : timedOut
        ? '支付结果确认中，可稍后在订单中查看。'
        : null

  // 还在等、订单仍待付：过了几秒还没到账就不再说「一般几秒就好」，给继续付款的入口；后台照旧在查，到账了照样变成功
  const unpaid = !message && slow && order.data?.status === 'pending_payment' ? order.data : null

  return (
    <div className={BODY}>
      <div role="status" className="text-body">
        {unpaid ? (
          <>
            <b className="block font-semibold">还没收到付款</b>
            <span className="text-label text-muted-foreground">没付完的话可以继续付款；已经付了的，到账后这里会自己更新。</span>
          </>
        ) : (
          (message ?? '正在确认支付结果，一般几秒就好…')
        )}
      </div>
      {order.data && (
        <div className="text-label text-muted-foreground">
          订单 {order.data.order_no} · {formatMoney(order.data.payable_amount)}
        </div>
      )}
      {unpaid && (
        <Btn tone="primary" full onClick={() => onResume(unpaid)}>
          继续付款
        </Btn>
      )}
      <Btn tone="soft" full onClick={onClose} data-autofocus={!unpaid || undefined}>
        {message ? '查看订单' : '稍后查看'}
      </Btn>
      {order.data && isPlanArchivedRefund(order.data) && (
        <Btn
          tone="soft"
          full
          onClick={() => {
            onClose()
            navigate('/wallet')
          }}
        >
          去钱包看看
        </Btn>
      )}
    </div>
  )
}
