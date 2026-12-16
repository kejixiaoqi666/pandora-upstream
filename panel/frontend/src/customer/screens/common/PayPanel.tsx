// 付款面板：确认页的付款页与订单页、钱包的支付弹窗共用（从 PayFlow.tsx 拆出）

import { useMutation } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import { z } from 'zod'
import { isApiError } from '../../../core/api-error'
import { formatMoney } from '../../../core/format'
import { navigate } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Btn, Num } from '../../kit'
import { alternate, isChain, usePaymentMethods, type PaymentMethod } from './catalog'
import { detectDevice } from './clients'
import { usdtTransferNote } from './fee'
import { queryFailure, queryOutcome, useQueryOrderPayment, type QueryOutcome } from './order-query'
import css from './PayFlow.module.css'
import { archivedRefundText, isPlanArchivedRefund, PAID_STATUSES, useCancelOrder, useOrder, type OrderDetail } from './orders'
import { afterOrderCheck, payFailureAction, PAY_IN_PROGRESS_MAX_RETRIES } from './pay-retry'
import { QrCode } from './qr'

const intentSchema = z.object({
  intent_id: z.string(),
  http_method: z.enum(['GET', 'POST']),
  redirect_url: z.string(),
  form_fields: z.record(z.string(), z.string()),
  amount: z.number().int(),
  surcharge: z.number().int().nonnegative().default(0),
  reused: z.boolean(),
  // 链上 USDT 的页内付款信息（Go payDisplay，omitempty）：qr 是收款地址的二维码 data URL（内容只有地址），画不出来时缺席。
  // 现在的付款面板仍跳网关收银台，不读它；U 批次的页内付款页用
  display: z
    .object({
      address: z.string(),
      amount: z.string(),
      token: z.string(),
      network: z.string(),
      expires_at: z.string().optional(),
      expired: z.boolean(),
      qr: z.string().optional(),
    })
    .optional(),
})

// ---------------------------------------------------------------------------
// 付款面板（原型 pay）：确认页的付款页与订单页、钱包的支付弹窗共用。
//   手机：主按钮「打开支付宝付款」（顶层 GET 跳收银台），二维码收进「用另一台手机扫码」；
//   电脑：直接给收银台地址的二维码，用手机扫；下面是次按钮「在这台电脑上付款」（没带手机时用）；放不进二维码（易支付地址带签名、回跳与商品名，常常很长）
//         时退回「打开付款页」，收银台页面上自己有码。
//   付完回到这里会自动更新（每 3 秒查一次订单）；没更新再点「我已付款」主动查单。
// pay 不幂等，但服务层对同渠道复用在途意图（reused=true），重进页面是安全的。
// ---------------------------------------------------------------------------
const POLL_PAY_MS = 3000

/** 发起支付回 409 order_lapsed：这张单不能再付，只能取消（超过付款期限，或套餐已停售 fields.reason=plan_archived） */
export const isPaymentLapsed = (e: unknown) => isApiError(e, 'order_lapsed')

/** 不能再付时取消按钮的说法：套餐停售了不能「重新下单」 */
export function lapsedCancelLabel(e: unknown): string {
  return isApiError(e, 'order_lapsed') && e.fields.reason === 'plan_archived' ? '取消这张订单' : '取消这张单，重新下单'
}

/** 套餐归档后才付款（10-16）的结果一句话：不开通，钱已转进钱包余额 */
export function archivedPaidText(o: Pick<OrderDetail, 'surcharge_kept'>): string {
  return `套餐已停售，没有开通；${archivedRefundText(o.surcharge_kept)}。`
}

interface PayPanelProps {
  orderId: string
  amount: number
  method: PaymentMethod
  /** 收银台付完回跳到哪：确认页是完成页，订单页与钱包是订单页的 ?paid=1 */
  returnUrl: string
  onPaid: () => void
  onUnpayable?: () => void
  /** 换个付款方式（确认页退回去重选、弹窗回到选方式） */
  onOtherMethod?: () => void
  onReplaced?: (method: PaymentMethod) => void
  /** 稍后再付 */
  onLater?: () => void
  /** 订单过了付款期限、取消之后去哪（确认页的付款页回选购页） */
  afterCancel?: () => void
}

type Attempt = { method: PaymentMethod; replaceId?: string }

export function PayPanel({ orderId, amount, method: initial, returnUrl, onPaid, onUnpayable, onOtherMethod, onReplaced, onLater, afterCancel }: PayPanelProps) {
  const cancel = useCancelOrder()
  const methods = usePaymentMethods(amount)
  const [proposal, setProposal] = useState<Attempt | null>(null)
  const api = useApi()
  const started = useRef(false)
  const [opened, setOpened] = useState(false)
  const [outcome, setOutcome] = useState<QueryOutcome | null>(null)
  const [attempts, setAttempts] = useState(0)
  const attemptsRef = useRef(0)
  const [superseded, setSuperseded] = useState(false)
  const [conflictRefreshFailed, setConflictRefreshFailed] = useState(false)
  const retryTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const order = useOrder(orderId, POLL_PAY_MS)
  const query = useQueryOrderPayment()
  const paid = order.data !== undefined && PAID_STATUSES.has(order.data.status)
  const closed = order.data?.status === 'cancelled' || order.data?.status === 'expired'
  const phone = (() => {
    const d = detectDevice(navigator.userAgent, navigator.maxTouchPoints)
    return d === 'ios' || d === 'android'
  })()
  const pay = useMutation({
    retry: false,
    mutationFn: async ({ method, replaceId }: Attempt) => {
      if (method.total === undefined) throw new Error('缺少付款金额，请刷新后重新选择。')
      const result = await api.post(`v1/orders/${encodeURIComponent(orderId)}/pay`, intentSchema, {
        body: { provider: method.provider, method: method.method, return_url: returnUrl, expected_total: method.total, replace_intent_id: replaceId },
      })
      if (result.amount !== method.total) throw new Error('实付金额已变，请刷新后重新选择。')
      return result
    },
    onError: (e, attempt) => {
      if (isApiError(e, 'price_changed')) void methods.refetch()
      if (attempt.replaceId) return
      const action = payFailureAction(e, attemptsRef.current)
      if (action.kind === 'retry_later') {
        if (retryTimer.current) clearTimeout(retryTimer.current)
        retryTimer.current = setTimeout(() => {
          attemptsRef.current += 1
          setAttempts(attemptsRef.current)
          pay.mutate(attempt)
        }, action.delayMs)
        return
      }
      if (action.kind === 'check_order') {
        void order.refetch().then((r) => {
          const a = afterOrderCheck(r.data?.status, r.isError)
          if (a === 'unpayable') onUnpayable?.()
          else if (a === 'still_payable') {
            setSuperseded(true)
            setConflictRefreshFailed(false)
          } else setConflictRefreshFailed(true)
        })
        return
      }
      if (action.kind === 'unpayable') onUnpayable?.()
    },
  })

  useEffect(() => {
    return () => {
      if (retryTimer.current) clearTimeout(retryTimer.current)
    }
  }, [])

  useEffect(() => {
    if (started.current) return
    started.current = true
    pay.mutate({ method: initial })
  }, [pay, initial])

  useEffect(() => {
    if (paid) onPaid()
  }, [paid]) // eslint-disable-line react-hooks/exhaustive-deps

  const method = pay.variables?.method ?? initial
  const replacing = !!pay.variables?.replaceId
  const next = alternate(methods.data ?? [], method, amount)
  const redirect = pay.data?.http_method === 'GET' ? pay.data.redirect_url : null
  const unsupported = pay.data?.http_method === 'POST'
  const inProgressWaiting = !replacing && pay.isError && isApiError(pay.error, 'payment_in_progress') && attempts < PAY_IN_PROGRESS_MAX_RETRIES
  // below_method_minimum：换一种付款方式才能付，不给重试，靠「换个付款方式」；final 为真时不显示「重试」按钮，错误区走 payErrorText 显示后端原话
  const final =
    isApiError(pay.error) &&
    pay.error.status >= 400 &&
    pay.error.status < 500 &&
    !isApiError(pay.error, 'payment_in_progress') &&
    !(isApiError(pay.error, 'conflict') && (superseded || conflictRefreshFailed))
  const retryPay = () => {
    attemptsRef.current = 0
    setAttempts(0)
    setSuperseded(false)
    setConflictRefreshFailed(false)
    pay.mutate({ method })
  }
  const archived = order.data !== undefined && isPlanArchivedRefund(order.data)
  const toWallet = () => {
    onLater?.()
    navigate('/wallet')
  }
  // 关单后「我已付款」查到钱其实到了（迟到款，结果条另说去向）：不再说「没有扣钱」
  const noCharge = outcome?.kind === 'settled' ? '' : '，没有扣钱'
  const error = closed
    ? archived
      ? archivedPaidText(order.data!)
      : order.data?.status === 'expired'
        ? `这单超过 30 分钟没付，已经自动取消了${noCharge}。`
        : `这单已经取消了${noCharge}。`
    : unsupported
      ? '这个付款方式暂时用不了，换一个付款方式。'
      : superseded
        ? '这次付款已被新的发起取代，请重试。'
        : pay.isError
          ? payErrorText(pay.error)
          : null
  const after = <p className={css.hint}>{opened ? '正在等付款结果……' : ''}付完回到这里会自动更新；没更新再点下面的「我已付款」。</p>
  // 链上 USDT 的收银台上才有收款地址与它自己的二维码，钱包扫我们的码（收银台网址）没用：只给打开收银台的按钮
  const onChain = isOnChainMethod(method)
  const qr = redirect && !onChain ? <QrCode value={redirect} label={`用${method.label}扫码付款`} className={css.qr} /> : null

  function check() {
    setOutcome(null)
    query.mutate(orderId, { onSuccess: (r) => setOutcome(queryOutcome(r)), onError: (e) => setOutcome(queryFailure(e)) })
  }

  const finalAmount = pay.data?.amount ?? method.total ?? amount
  const previous = isApiError(pay.error, 'payment_unverified') ? pay.error.fields : undefined
  if (previous?.replace_intent_id && !closed && !paid) return (
    <div className={css.body}>
      <b>这张订单已有另一笔待付款</b>
      <p>原付款为 ¥{previous.current_total}，换通道后用{method.label}付 {formatMoney(finalAmount)}。换通道后请不要再使用原来的付款链接或二维码。</p>
      <Btn tone="soft" full onClick={check} busy={query.isPending}>我已付款，核实结果</Btn>
      {outcome && <p role="status">{outcome.text}</p>}
      <Btn full disabled={query.isPending} onClick={() => pay.mutate({ method, replaceId: previous.replace_intent_id })}>我还没支付，换通道付 {formatMoney(finalAmount)}</Btn>
    </div>
  )
  if (proposal && !closed && !paid) return (
    <div className={css.body}>
      <b>换一个支付通道？</b>
      <p>仍用{proposal.method.label}，保留这张订单。实付从 {formatMoney(finalAmount)} 变为 {formatMoney(proposal.method.total!)}。</p>
      <p className={css.caution}>如果已支付或不确定是否扣款，请返回点「我已付款」核实。更换后不要再用原来的付款链接或二维码。</p>
      <Btn tone="hot" full onClick={() => {
        setProposal(null)
        setOutcome(null)
        setOpened(false)
        pay.mutate(proposal, { onSuccess: () => onReplaced?.(proposal.method) })
      }}>我还没支付，换通道付 {formatMoney(proposal.method.total!)}</Btn>
      <Btn tone="soft" full onClick={() => setProposal(null)}>返回</Btn>
    </div>
  )

  return (
    <div className={css.body} data-screen="pay">
      <p className={css.note}>用{method.label}付</p>
      <div className={css.amount}>
        <Num>{formatMoney(finalAmount)}</Num>
      </div>
      {onChain && <><div className={css.hint}>按人民币计价，实际 USDT 数量以收银台为准</div><p className={css.caution}>{usdtTransferNote(method)}</p></>}
      {inProgressWaiting ? (
        <div className={css.hint}>正在发起支付，请稍候…</div>
      ) : error ? (
        <>
          <div className={css.error} role="alert">
            {error}
          </div>
          {!closed && !unsupported && !final && !replacing && (
            <Btn tone="primary" full onClick={retryPay} busy={pay.isPending}>
              重试
            </Btn>
          )}
          {isPaymentLapsed(pay.error) && (
            <Btn tone="primary" full busy={cancel.isPending} onClick={() => cancel.mutate(orderId, { onSuccess: () => (afterCancel ? afterCancel() : onLater?.()) })}>
              {lapsedCancelLabel(pay.error)}
            </Btn>
          )}
          {archived && (
            <Btn tone="primary" full onClick={toWallet}>
              去钱包看看
            </Btn>
          )}
        </>
      ) : !redirect ? (
        <div className={css.hint}>正在准备付款…</div>
      ) : onChain ? (
        <>
          <Btn href={redirect} tone="hot" full onClick={() => setOpened(true)} id="btn-open-pay">
            打开{method.label}收银台
          </Btn>
          <p className={css.hint}>收银台上有收款地址和二维码，用你的钱包扫码或转账付款。</p>
          {after}
        </>
      ) : phone ? (
        <>
          <Btn href={redirect} tone="hot" full onClick={() => setOpened(true)} id="btn-open-pay">
            打开{method.label}付款
          </Btn>
          {after}
          <details className={css.others}>
            <summary>用另一台手机扫码</summary>
            {qr ?? <p className={css.hint}>这个付款地址太长，放不进二维码，请直接点上面的按钮。</p>}
          </details>
        </>
      ) : qr ? (
        <>
          {qr}
          <p>
            <b>用手机{method.label}扫码付款</b>
          </p>
          {after}
          <a className={css.openHere} href={redirect} onClick={() => setOpened(true)} id="btn-open-pay-here">
            在这台电脑上付款
            <small>{payHereNote(method)}</small>
          </a>
        </>
      ) : (
        <>
          <Btn href={redirect} tone="hot" full onClick={() => setOpened(true)} id="btn-open-pay">
            打开{method.label}付款页
          </Btn>
          <p className={css.hint}>付款页上有二维码，用手机{method.label}扫一下。</p>
          {after}
        </>
      )}
      {!closed && (
        <Btn tone="soft" full onClick={check} busy={query.isPending} id="btn-paid">
          我已付款
        </Btn>
      )}
      {outcome && (
        <div className={outcome.kind === 'failed' ? css.error : css.hint} role="status">
          {outcome.text}
        </div>
      )}
      {outcome?.wallet && !archived && (
        <Btn tone="primary" full onClick={toWallet}>
          去钱包看看
        </Btn>
      )}
      {!closed && !paid && next && pay.data?.intent_id && (
        <Btn tone="soft" full disabled={query.isPending} onClick={() => setProposal({ method: next, replaceId: pay.data.intent_id })}>换一个支付通道</Btn>
      )}
      {onOtherMethod && !closed && !pay.isPending && (
        <button type="button" className={css.later} onClick={onOtherMethod}>
          换个付款方式
        </button>
      )}
      {onLater && !closed && (
        <button type="button" className={css.later} onClick={onLater}>
          稍后再付
        </button>
      )}
      {!closed && <p className={css.hint}>30 分钟内没付，订单自动取消，不会扣钱。</p>}
    </div>
  )
}

/** 链上 USDT（易支付接 GMPay 一类网关，方式代号 usdt.<链>，同 Go epay 的 onChainMethod）：付款在网关收银台上用钱包完成 */
export function isOnChainMethod(method: Pick<PaymentMethod, 'method'>): boolean {
  return isChain(method)
}

/** 电脑上的次按钮写清它是干什么的：没带手机时直接在这台电脑上付（二维码仍是主路径） */
export function payHereNote(method: Pick<PaymentMethod, 'method' | 'label'>): string {
  return method.method === 'alipay' ? '没带手机？在这台电脑上用支付宝网页付' : `没带手机？在这台电脑上打开${method.label}付款页，按页面提示付`
}

function payErrorText(error: unknown): string {
  if (isApiError(error, 'price_changed')) return '实付金额已变，请刷新后重新选择付款方式。'
  if (isApiError(error, 'payment_unverified')) return '还不能确认上一笔是否已支付，请先核实付款记录，不要重复付款。'
  if (isApiError(error, 'network_error')) return '网络连接失败，检查网络后重试。'
  if (isApiError(error, 'internal_error')) return '支付渠道暂时不可用，稍后重试或换一种支付方式。'
  if (isApiError(error, 'payment_in_progress')) return '支付还在发起，请稍后点重试。'
  return error instanceof Error && error.message ? error.message : '发起支付失败，请稍后重试。'
}
