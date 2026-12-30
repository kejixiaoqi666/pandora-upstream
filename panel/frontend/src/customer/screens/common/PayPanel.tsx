// 付款面板：确认页的付款页与订单页、钱包的支付弹窗共用（从 PayFlow.tsx 拆出）

import { useMutation } from '@tanstack/react-query'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { z } from 'zod'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { cn } from '@/lib/utils'
import { isApiError } from '../../../core/api-error'
import { formatMoney } from '../../../core/format'
import { navigate } from '../../../core/router'
import { useNow } from '../../../core/useNow'
import { useApi } from '../../../shell/runtime'
import { Btn, Icon } from '../../kit'
import { alternate, isChain, usePaymentMethods, type PaymentMethod } from './catalog'
import { detectDevice } from './clients'
import { usdtTransferNote } from './fee'
import { queryFailure, queryOutcome, useQueryOrderPayment, type QueryOutcome } from './order-query'
import { archivedRefundText, isPlanArchivedRefund, PAID_STATUSES, useCancelOrder, useOrder, type OrderDetail } from './orders'
import { canLaunch, rememberMethod, takeLaunch } from './pay-launch'
import { More } from './Flow'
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
//   一屏只有金额、倒计时和一件要做的事：手机点了「付款」直接去收银台（pay-launch.ts），退回来是「打开支付宝付款」（顶层 GET 跳收银台）；
//   电脑是「在这台电脑上打开收银台」（整页跳过去，收银台上有支付宝、微信自己的付款码），收银台网址的二维码退成次选：手机微信、支付宝扫这种第三方网址常被拦（xiaobai 12-25 定）。
//   换线路被拒时回到原来那条线路：按它重新发起一次（同渠道同金额的在途意图服务端直接复用），照旧显示付款按钮与二维码，旁边写被拒的原因（12-25）。
//   其余的路（我已付款、换条线路、换个付款方式、改用余额……）收进「付款遇到问题？」；发起失败时直接摊开。
//   付完回到这里会自动更新（每 3 秒查一次订单）；打开过收银台以后「我已付款」单独露出来，点了主动查单。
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
  /** 换个付款方式（付款页就地重选、弹窗回到选方式） */
  onOtherMethod?: () => void
  onReplaced?: (method: PaymentMethod) => void
  /** 稍后再付 */
  onLater?: () => void
  /** 订单过了付款期限、取消之后去哪（确认页的付款页回选购页） */
  afterCancel?: () => void
  /** 「付款遇到问题？」里最后一项：改用余额付 */
  extra?: ReactNode
}

type Attempt = { method: PaymentMethod; replaceId?: string }

const onPhone = () => {
  const d = detectDevice(navigator.userAgent, navigator.maxTouchPoints)
  return d === 'ios' || d === 'android'
}

/** 拼方式名进句子：中文和英文、数字相接处留一个空格（「打开 BTCPay 付款」「打开支付宝付款」） */
function spaced(...parts: string[]): string {
  return parts.reduce((s, p) => {
    const a = s.slice(-1)
    const b = p.slice(0, 1)
    const gap = (/[A-Za-z0-9]/.test(a) && /\p{Script=Han}/u.test(b)) || (/\p{Script=Han}/u.test(a) && /[A-Za-z0-9]/.test(b))
    return s + (gap ? ' ' : '') + p
  })
}

const PANEL = 'mx-auto flex w-full max-w-[360px] flex-col gap-4 text-center text-label text-foreground [&_h3]:m-0 [&_p]:my-0'
const QR = 'mx-auto size-60 rounded-xl border border-border'
const NOTE = 'rounded-xl px-4 py-3 text-left'
const LINK = 'cursor-pointer rounded-sm font-medium text-brand outline-none hover:underline focus-visible:ring-3 focus-visible:ring-ring/50'

/** 剩多久：最后 5 分钟变橙。到点后订单由 3 秒一次的轮询改成已取消，这里只说一声 */
function Countdown({ until }: { until: string }) {
  const now = useNow(1000)
  const left = Math.max(0, Math.ceil((Date.parse(until) - now.getTime()) / 1000))
  if (left === 0) return <>付款时间到了，这张单会自动取消，不会扣钱</>
  const clock = `${Math.floor(left / 60)}:${String(left % 60).padStart(2, '0')}`
  return (
    <span className={cn(left < 300 && 'text-warn')}>
      请在 <b data-slot="pay-countdown" className="font-semibold tabular-nums">{clock}</b> 内付完
    </span>
  )
}

function Head({ label, amount, children }: { label: string; amount: string; children?: ReactNode }) {
  return (
    <div>
      <p className="text-muted-foreground">{label}</p>
      <div className="pt-2 text-figure-lg tabular-nums">{amount}</div>
      {children && <div className="pt-3 text-muted-foreground">{children}</div>}
    </div>
  )
}

/** 付款页的加载占位：金额、倒计时、打开收银台的按钮，位置和加载完的一样 */
export function PayPanelSkeleton() {
  return (
    <SkeletonOf label="付款信息加载中">
      <div className={PANEL}>
        <Head label="支付宝付款" amount="¥00.00">请在 00:00 内付完</Head>
        <button type="button" className="h-14 w-full rounded-xl" />
        <span>付款遇到问题？</span>
      </div>
    </SkeletonOf>
  )
}

/** 「付款遇到问题？」里的一行 */
function Way({ title, desc, onClick, ...rest }: { title: string; desc?: string; onClick: () => void; disabled?: boolean; id?: string; 'aria-expanded'?: boolean }) {
  return (
    <button
      type="button"
      onClick={onClick}
      className="flex w-full cursor-pointer items-center gap-3 px-4 py-3 text-left outline-none transition-colors hover:bg-sunken focus-visible:ring-3 focus-visible:ring-ring/50 focus-visible:ring-inset disabled:cursor-default disabled:opacity-55"
      {...rest}
    >
      <span className="min-w-0 flex-1">
        <span className="block text-body">{title}</span>
        {desc && <span className="block text-muted-foreground">{desc}</span>}
      </span>
      <Icon name="chev" size={16} className="flex-none text-muted-foreground" />
    </button>
  )
}

export function PayPanel({ orderId, amount, method: initial, returnUrl, onPaid, onUnpayable, onOtherMethod, onReplaced, onLater, afterCancel, extra }: PayPanelProps) {
  const cancel = useCancelOrder()
  const methods = usePaymentMethods(amount)
  const [proposal, setProposal] = useState<Attempt | null>(null)
  // 换线路被拒的原因：被拒后按原来那条线路重新发起（pay.mutate 换掉了 mutation 状态，原来那笔的地址跟着没了），这里留着原因给客户看
  const [rejected, setRejected] = useState<unknown>(null)
  // 最近一次发起成功用的方式（换线路被拒时回到它）
  const lastOk = useRef(initial)
  const api = useApi()
  const started = useRef(false)
  // 这次发起是用户刚点出来的：拿到收银台地址就直接去（手机上的支付宝、微信）；用掉一次就没了
  const launch = useRef(false)
  const mounted = useRef(false)
  const [openedHere, setOpened] = useState(false)
  const [scan, setScan] = useState(false)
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
  const phone = onPhone()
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
    onSuccess: (result, { method }) => {
      lastOk.current = method
      rememberMethod(method)
      const go = launch.current && mounted.current
      launch.current = false
      if (!go || result.http_method !== 'GET' || !canLaunch(navigator.userAgent, method, result.redirect_url)) return
      setOpened(true)
      window.location.assign(result.redirect_url)
    },
    onError: (e, attempt) => {
      if (isApiError(e, 'price_changed')) void methods.refetch()
      if (attempt.replaceId) {
        // 换线路被拒：按原来那条线路重新发起。原来那笔还在就原样复用（reused）；已被别处换掉时服务端回 payment_unverified 带 replace_intent_id，走「已有另一笔待付款」；
        // 渠道建单失败（原来那笔已作废）时在原来那条线路上重建。过了付款期限的不再发起，照常给取消
        if (isPaymentLapsed(e)) return
        setRejected(e)
        launch.current = false
        if (retryTimer.current) clearTimeout(retryTimer.current)
        retryTimer.current = setTimeout(() => pay.mutate({ method: lastOk.current }), 0)
        return
      }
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
    mounted.current = true
    return () => {
      mounted.current = false
      if (retryTimer.current) clearTimeout(retryTimer.current)
    }
  }, [])

  useEffect(() => {
    if (started.current) return
    started.current = true
    launch.current = takeLaunch(orderId)
    pay.mutate({ method: initial })
  }, [pay, initial, orderId])

  useEffect(() => {
    if (paid) onPaid()
  }, [paid]) // eslint-disable-line react-hooks/exhaustive-deps

  // 从收银台退回来时页面是重新打开的：这张单之前发起过，也算打开过收银台
  const opened = openedHere || pay.data?.reused === true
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
    setRejected(null)
    attemptsRef.current = 0
    setAttempts(0)
    setSuperseded(false)
    setConflictRefreshFailed(false)
    launch.current = true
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
  // 链上 USDT 的收银台上才有收款地址与它自己的二维码，钱包扫我们的码（收银台网址）没用：只给打开收银台的按钮
  const onChain = isOnChainMethod(method)
  const qr = redirect && !onChain ? <QrCode value={redirect} label={spaced('用', method.label, '扫码付款')} className={QR} /> : null
  // 电脑上的主按钮：整页跳到收银台
  const openLabel = onChain ? '打开收银台' : phone ? spaced('打开', method.label, '付款') : '在这台电脑上打开收银台'

  function check() {
    setOutcome(null)
    query.mutate(orderId, { onSuccess: (r) => setOutcome(queryOutcome(r)), onError: (e) => setOutcome(queryFailure(e)) })
  }

  const finalAmount = pay.data?.amount ?? method.total ?? amount
  const previous = isApiError(pay.error, 'payment_unverified') ? pay.error.fields : undefined
  const checked = outcome && (
    <p role="status" className={cn(NOTE, 'animate-enter', outcome.kind === 'failed' ? 'bg-destructive-soft text-destructive' : 'bg-sunken')}>
      {outcome.text}
    </p>
  )
  if (previous?.replace_intent_id && !closed && !paid) return (
    <div className={PANEL}>
      <h3 className="text-heading">这张订单已有另一笔待付款</h3>
      <p className="text-muted-foreground">原来那笔 ¥{previous.current_total}，换线路后付 <span className="tabular-nums">{formatMoney(finalAmount)}</span></p>
      <Btn tone="soft" full onClick={check} busy={query.isPending}>我已付款，核实结果</Btn>
      {checked}
      <Btn full disabled={query.isPending} onClick={() => {
        setRejected(null)
        launch.current = true
        pay.mutate({ method, replaceId: previous.replace_intent_id })
      }}>换线路付 {formatMoney(finalAmount)}</Btn>
    </div>
  )
  if (proposal && !closed && !paid) return (
    <div className={PANEL}>
      <h3 className="text-heading">换条线路？</h3>
      <p className="text-muted-foreground">
        还用{proposal.method.label}，实付 <span className="tabular-nums">{formatMoney(finalAmount)} → {formatMoney(proposal.method.total!)}</span>
      </p>
      <p className={cn(NOTE, 'bg-warn-soft text-center text-warn')}>付过了就别换，先返回点「我已付款」</p>
      <Btn tone="hot" full onClick={() => {
        setProposal(null)
        setRejected(null)
        setOutcome(null)
        setOpened(false)
        launch.current = true
        pay.mutate(proposal, { onSuccess: () => onReplaced?.(proposal.method) })
      }}>换线路付 {formatMoney(proposal.method.total!)}</Btn>
      <Btn tone="soft" full onClick={() => setProposal(null)}>返回</Btn>
    </div>
  )

  const lapsed = isPaymentLapsed(pay.error)
  // 换一种方式才付得了的错误：把「换个付款方式」提成主按钮
  const switchMethod = error !== null && final && !lapsed && !closed ? onOtherMethod : undefined
  const ways = !closed && (
    <div className="divide-y divide-border overflow-hidden rounded-xl border border-border text-left">
      {!opened && <Way title="我已付款" desc="付了但这里没反应，点一下查结果" onClick={check} disabled={query.isPending} id="btn-paid" />}
      {phone && redirect && !onChain && (
        <>
          <Way title="用另一台手机扫码" onClick={() => setScan((v) => !v)} aria-expanded={scan} />
          {scan && <div className="animate-enter p-4">{qr ?? <p className="text-muted-foreground">这个付款地址太长，放不进二维码，请直接点上面的按钮。</p>}</div>}
        </>
      )}
      {!paid && next && pay.data?.intent_id && (
        <Way title="换条线路" desc={`还用${method.label}，换一条试试`} disabled={query.isPending} onClick={() => setProposal({ method: next, replaceId: pay.data.intent_id })} />
      )}
      {onOtherMethod && !switchMethod && !pay.isPending && <Way title="换个付款方式" onClick={onOtherMethod} />}
      {onLater && <Way title="稍后再付" desc="在「订单」里能接着付" onClick={onLater} />}
    </div>
  )

  return (
    <div className={PANEL} data-slot="pay-panel">
      <Head label={spaced(method.label, '付款')} amount={formatMoney(finalAmount)}>
        {!closed && !lapsed && order.data ? order.data.expires_at ? <Countdown until={order.data.expires_at} /> : '30 分钟内没付会自动取消，不会扣钱' : closed || lapsed ? null : '\u00a0'}
      </Head>
      {onChain && !closed && (
        <p className={cn(NOTE, 'bg-warn-soft text-warn')}>付多少 USDT 以收银台上的为准。{usdtTransferNote(method)}</p>
      )}
      {rejected !== null && !error && (
        <p className={cn(NOTE, 'bg-destructive-soft text-destructive')} role="alert">
          没换成：{isApiError(rejected, 'payment_unverified') ? '渠道还没确认原来那笔' : payErrorText(rejected).replace(/[。.]$/, '')}
        </p>
      )}
      {!inProgressWaiting && error ? (
        <>
          <p className={cn(NOTE, 'bg-destructive-soft text-destructive')} role="alert">
            {error}
          </p>
          {!closed && !unsupported && !final && !replacing && (
            <Btn tone="primary" full onClick={retryPay} busy={pay.isPending}>
              重试
            </Btn>
          )}
          {switchMethod && (
            <Btn tone="primary" full onClick={switchMethod}>
              换个付款方式
            </Btn>
          )}
          {lapsed && (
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
      ) : !redirect || inProgressWaiting ? (
        // 占着按钮的位置，备好了页面不跳
        <div role="status" aria-label={inProgressWaiting ? '正在发起支付，请稍候…' : '正在准备付款…'}>
          <Btn tone="hot" full busy>
            {openLabel}
          </Btn>
          {inProgressWaiting && <div className="pt-3 text-muted-foreground">正在发起支付，请稍候…</div>}
        </div>
      ) : (
        <div className="flex flex-col gap-3">
          <Btn href={redirect} tone="hot" full onClick={() => setOpened(true)} id="btn-open-pay">
            {openLabel}
          </Btn>
          {!phone && !onChain && (
            <>
              <p className="text-muted-foreground">打开后用手机扫收银台上的付款码</p>
              {qr && (
                <button type="button" className={cn(LINK, 'mx-auto')} onClick={() => setScan((v) => !v)} aria-expanded={scan}>
                  {scan ? '收起二维码' : '用手机扫码打开收银台'}
                </button>
              )}
              {scan && qr && (
                <div className="flex animate-enter flex-col gap-3">
                  {qr}
                  <p className="text-muted-foreground">扫码打不开就点上面的按钮</p>
                </div>
              )}
            </>
          )}
        </div>
      )}
      {opened && !closed && (
        <>
          <p role="status" className="text-muted-foreground">
            正在等付款结果，付完回到这里会自动更新
          </p>
          <Btn tone="soft" full onClick={check} busy={query.isPending} id="btn-paid">
            我已付款
          </Btn>
        </>
      )}
      {checked}
      {outcome?.wallet && !archived && (
        <Btn tone="primary" full onClick={toWallet}>
          去钱包看看
        </Btn>
      )}
      {ways &&
        (error || rejected !== null ? (
          ways
        ) : (
          <More label="付款遇到问题？" buttonClassName="mx-auto">
            <div className="space-y-3 pt-2">
              {ways}
              {extra}
            </div>
          </More>
        ))}
    </div>
  )
}

/** 链上 USDT（易支付接 GMPay 一类网关，方式代号 usdt.<链>，同 Go epay 的 onChainMethod）：付款在网关收银台上用钱包完成 */
export function isOnChainMethod(method: Pick<PaymentMethod, 'method'>): boolean {
  return isChain(method)
}

function payErrorText(error: unknown): string {
  if (isApiError(error, 'price_changed')) return '实付金额已变，请刷新后重新选择付款方式。'
  if (isApiError(error, 'payment_unverified')) return '还不能确认上一笔是否已支付，请先核实付款记录，不要重复付款。'
  if (isApiError(error, 'network_error')) return '网络连接失败，检查网络后重试。'
  if (isApiError(error, 'internal_error')) return '支付渠道暂时不可用，稍后重试或换一种支付方式。'
  if (isApiError(error, 'payment_in_progress')) return '支付还在发起，请稍后点重试。'
  return error instanceof Error && error.message ? error.message : '发起支付失败，请稍后重试。'
}
