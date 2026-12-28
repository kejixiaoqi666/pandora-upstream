import { useEffect, useRef, useState } from 'react'
import { Tag } from '../../ui/Tag'
import { Btn } from '../kit/Btn'
import { canLaunch } from '../screens/common/pay-launch'
import { detectDevice } from '../screens/common/clients'
import { QrCode } from '../screens/common/qr'
import { call, ShopError } from './api'
import { addHrefOf, defaultMethod, expiryText, isOpen, money, STATUS_TEXT, STATUS_TONE, updateSavedStatus, type OrderRef } from './logic'
import { Err, MethodPicker, usePayMethods } from './parts'
import { SubResult } from './Result'
import { intentSchema, orderSchema, type Intent, type PayMethod, type ShopOrder } from './schemas'
import css from './Shop.module.css'
import o from './OrderView.module.css'

// 一张分站订单：付款回跳（#order=<id>.<token>）、刚下的单、「我的订单」点开的都到这里。
// 没定下来（待付款、开通中）时每 3 秒查一次；「我已付款」先让服务端向渠道查一次单（refresh: true）。
// 开通后显示订阅链接。刚下的单带着用户选的付款方式进来，进来就发起支付；手机上支付宝、微信直接跳过去。

const POLL_MS = 3000

const onPhone = () => {
  const d = detectDevice(navigator.userAgent, navigator.maxTouchPoints)
  return d === 'ios' || d === 'android'
}

interface Props {
  s: string
  order: OrderRef
  /** 刚下的单：用这个付款方式马上发起支付 */
  payWith: PayMethod | null
  onBack: () => void
  onStatus: () => void
}

export function OrderView({ s, order: ref, payWith, onBack, onStatus }: Props) {
  const [order, setOrder] = useState<ShopOrder | null>(null)
  const [loadErr, setLoadErr] = useState<ShopError | null>(null)
  const [checking, setChecking] = useState(false)
  const [checked, setChecked] = useState<string | null>(null)

  // 查一次单：拿到结果或错误再写进状态（写状态都在回调里，轮询的 effect 里不同步改状态）
  const fetchOrder = (refresh: boolean) =>
    call(`/v1/shop/orders/${encodeURIComponent(ref.id)}`, orderSchema, { method: 'POST', body: { s, token: ref.token, refresh } }).then(
      (next) => ({ next, error: null }),
      (e: unknown) => ({ next: null, error: e instanceof ShopError ? e : new ShopError(0, '没查到这张单') }),
    )
  function apply({ next, error }: Awaited<ReturnType<typeof fetchOrder>>) {
    if (next) {
      setOrder(next)
      setLoadErr(null)
      updateSavedStatus(ref.id, next.status)
      onStatus()
    } else setLoadErr(error)
    return next
  }
  const load = (refresh: boolean) => fetchOrder(refresh).then(apply)

  const status = order?.status
  useEffect(() => {
    if (status && !isOpen(status)) return
    let live = true
    const tick = () => void fetchOrder(false).then((r) => live && apply(r))
    tick()
    const t = window.setInterval(() => {
      if (document.visibilityState === 'visible') tick()
    }, POLL_MS)
    return () => {
      live = false
      window.clearInterval(t)
    }
    // 只按订单与状态重排轮询；fetchOrder、apply 每次渲染都是新的
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ref.id, ref.token, status === undefined || isOpen(status)])

  async function paid() {
    setChecking(true)
    setChecked(null)
    const next = await load(true)
    setChecking(false)
    if (next?.status === 'pending') setChecked('还没收到这笔付款。付完一般几秒内到账，稍等再点一次。')
  }

  if (!order) {
    if (loadErr?.status === 404)
      return (
        <section className={css.card}>
          <h2 className={css.h2}>没找到这张单</h2>
          <p className={css.muted}>地址可能不完整。付过款但找不到，请联系店主。</p>
          <Btn tone="soft" full onClick={onBack}>
            回到小店
          </Btn>
        </section>
      )
    return (
      <section className={css.card} aria-busy="true">
        <p className={css.muted}>{loadErr ? loadErr.message : '正在查这张单…'}</p>
        {loadErr && (
          <Btn tone="soft" full onClick={() => void load(false)}>
            重新查
          </Btn>
        )}
      </section>
    )
  }

  if (order.status === 'fulfilled' && order.subscription) {
    const sub = order.subscription
    return (
      <>
        <SubResult
          title={order.kind === 'renewal' ? '续费成功' : '已开通'}
          plan={order.plan_name}
          status={expiryText(sub)}
          link={sub.link}
          addHref={addHrefOf(sub.import_url)}
          note={order.kind === 'renewal' ? '链接没变，在 App 里刷新一下订阅就行。' : undefined}
        />
        <Btn tone="text" onClick={onBack}>
          回到小店
        </Btn>
      </>
    )
  }

  return (
    <section className={css.card} aria-label="订单">
      <div className={o.head}>
        <div>
          <h2 className={css.h2}>
            {order.kind === 'renewal' ? '续费' : '买'} {order.plan_name}
          </h2>
          <p className={`${css.muted} ${css.mono}`}>{order.order_no}</p>
        </div>
        <Tag tone={STATUS_TONE[order.status]}>{STATUS_TEXT[order.status]}</Tag>
      </div>
      {order.status === 'pending' && <PayBox s={s} ref_={ref} order={order} payWith={payWith} checking={checking} onPaid={() => void paid()} />}
      {order.status === 'pending' && checked && <p className={css.note} role="status">{checked}</p>}
      {order.status === 'paid' && <p className={css.note} role="status">已收到付款，正在开通，一般几秒钟。</p>}
      {(order.status === 'cancelled' || order.status === 'expired') && (
        <>
          <p className={css.note}>{order.status === 'expired' ? '超过付款时间，这张单已关闭' : '这张单已取消'}，没有扣钱。</p>
          <Btn full onClick={onBack}>
            重新买
          </Btn>
        </>
      )}
      {order.status !== 'cancelled' && order.status !== 'expired' && (
        <Btn tone="text" className={css.center} onClick={onBack}>
          回到小店
        </Btn>
      )}
    </section>
  )
}

function PayBox({ s, ref_, order, payWith, checking, onPaid }: { s: string; ref_: OrderRef; order: ShopOrder; payWith: PayMethod | null; checking: boolean; onPaid: () => void }) {
  const [intent, setIntent] = useState<{ method: PayMethod; data: Intent } | null>(null)
  const [choosing, setChoosing] = useState(payWith === null)
  const [picked, setPicked] = useState<PayMethod | null>(payWith)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  const methods = usePayMethods(s, order.amount)
  const method = picked ?? (methods.rows ? defaultMethod(methods.rows, order.amount) : null)
  const started = useRef(false)

  async function pay(m: PayMethod, launch: boolean) {
    setBusy(true)
    setErr(null)
    try {
      const data = await call(`/v1/shop/orders/${encodeURIComponent(ref_.id)}/pay`, intentSchema, { method: 'POST', body: { s, token: ref_.token, provider: m.provider, method: m.method } })
      setIntent({ method: m, data })
      setChoosing(false)
      if (launch && data.http_method === 'GET' && canLaunch(navigator.userAgent, m, data.redirect_url)) window.location.assign(data.redirect_url)
    } catch (e) {
      setErr(e instanceof ShopError ? e.message : '没能发起付款，请再试一次')
      setChoosing(true)
    } finally {
      setBusy(false)
    }
  }

  // 刚下的单：进来就用选好的方式发起一次（StrictMode 下也只发一次）
  useEffect(() => {
    if (!payWith || started.current) return
    started.current = true
    void pay(payWith, true)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const deadline = new Date(order.expires_at)
  const until = `${String(deadline.getHours()).padStart(2, '0')}:${String(deadline.getMinutes()).padStart(2, '0')}`

  if (choosing || !intent) {
    return (
      <>
        <div className={o.amount}>
          <span className={css.muted}>应付</span>
          <span className={o.figure}>{money(order.amount)}</span>
          <span className={css.muted}>请在 {until} 前付完</span>
        </div>
        <h3 className={css.sectionTitle}>付款方式</h3>
        <MethodPicker {...methods} amount={order.amount} value={method} onChange={setPicked} />
        <Err text={err} />
        <Btn tone="hot" full busy={busy} disabled={!method} onClick={() => method && void pay(method, true)}>
          去付款 {money(method?.total ?? order.amount)}
        </Btn>
      </>
    )
  }

  const { data, method: m } = intent
  const qr = data.http_method === 'GET' && !m.method.startsWith('usdt') && !onPhone()
  return (
    <>
      <div className={o.amount}>
        <span className={css.muted}>{m.label}付款</span>
        <span className={o.figure}>{money(data.amount)}</span>
        <span className={css.muted}>
          {data.surcharge > 0 ? `含手续费 ${money(data.surcharge)} · ` : ''}请在 {until} 前付完
        </span>
      </div>
      {m.method.startsWith('usdt') && <p className={css.warnNote}>付多少 USDT 以收银台上的为准，转账时注意扣掉的手续费。</p>}
      {qr && <QrCode value={data.redirect_url} label={`用${m.label}扫码付款`} className={o.qr} />}
      {data.http_method === 'GET' ? (
        <Btn tone="hot" full href={data.redirect_url}>
          {qr ? '在这台电脑上打开收银台' : `打开${m.label}付款`}
        </Btn>
      ) : (
        <form method="post" action={data.redirect_url} className={css.actions}>
          {Object.entries(data.form_fields).map(([k, v]) => (
            <input key={k} type="hidden" name={k} value={v} />
          ))}
          <Btn tone="hot" full type="submit">
            打开收银台
          </Btn>
        </form>
      )}
      <Btn tone="soft" full busy={checking} onClick={onPaid}>
        我已付款
      </Btn>
      <button type="button" className={`${css.back} ${css.center}`} onClick={() => setChoosing(true)}>
        换个付款方式
      </button>
    </>
  )
}
