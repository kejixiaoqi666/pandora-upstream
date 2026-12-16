// 付款方式：单选列表、方式标记、改用余额（从 PayFlow.tsx 拆出）

import { useId, useLayoutEffect, useRef, useState, type KeyboardEvent } from 'react'
import { formatMoney } from '../../../core/format'
import { navigate } from '../../../core/router'
import { useBalance } from '../../queries'
import { Skeleton, useToast } from '../../../ui'
import { Btn, cx, Icon, Num, Sheet } from '../../kit'
import { isChain, methodKey, methodRows, usePaymentMethods, belowMethodMinimum, usableMethods, type PaymentMethod } from './catalog'
import { minLine } from './fee'
import { ChoiceList } from './Flow'
import css from './PayFlow.module.css'
import { orderTitle, rebuyQuery, useCancelOrder, useOrder, type OrderDetail } from './orders'
import type { PayState } from './PayFlow'

// ---------------------------------------------------------------------------
// 付款方式单选（样稿 .pays / .pay）
// ---------------------------------------------------------------------------

/** 仅首次默认选非链上方式；明确选过的渠道不可用时要求重选。 */
export function pickMethod(list: readonly PaymentMethod[] | undefined, key: string, amount?: number): PaymentMethod | null {
  const usable = usableMethods(list ?? [], amount)
  return usable.find((m) => (!amount || m.total !== undefined) && (key ? methodKey(m) === key : !isChain(m))) ?? null
}

export type PickerView = '选择 USDT 网络' | '更换通道' | null

function moveRadio(e: KeyboardEvent<HTMLDivElement>) {
  if (!['ArrowDown', 'ArrowUp', 'ArrowRight', 'ArrowLeft'].includes(e.key)) return
  const buttons = Array.from(e.currentTarget.querySelectorAll<HTMLButtonElement>('[role="radio"]:not([disabled])'))
  const cur = buttons.findIndex((b) => b === e.target)
  if (cur < 0) return
  e.preventDefault()
  const step = e.key === 'ArrowDown' || e.key === 'ArrowRight' ? 1 : -1
  const next = buttons[(cur + step + buttons.length) % buttons.length]
  next?.focus()
  if (!next?.hasAttribute('aria-haspopup')) next?.click()
}

function ChannelChoices({ channels, selected, onSelect, close }: {
  channels: PaymentMethod[]
  selected: PaymentMethod | null
  onSelect: (m: PaymentMethod) => void
  close: () => void
}) {
  const [draft, setDraft] = useState(selected)
  const group = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const current = group.current?.querySelector<HTMLButtonElement>('[aria-checked="true"]')
    current?.setAttribute('data-autofocus', '')
    current?.focus()
  }, [])
  const choice = draft && channels.find((m) => methodKey(m) === methodKey(draft) && m.total === draft.total)
  return (
    <div className={css.sheetBody} ref={group} onKeyDown={moveRadio}>
      <ChoiceList label="支付通道" selected={choice ? methodKey(choice) : null}
        onSelect={(key) => setDraft(channels.find((m) => methodKey(m) === key) ?? null)}
        items={channels.map((m, i) => ({ key: methodKey(m), label: m.provider_name, badge: i === 0 ? '推荐' : undefined, desc: `实付 ${formatMoney(m.total!)}` }))} />
      {!choice && <p role="alert">报价已更新，请重新选择。</p>}
      <Btn full disabled={!choice} onClick={() => { if (choice) { onSelect(choice); close() } }}>确认通道</Btn>
      <Btn full tone="text" onClick={close}>取消</Btn>
    </div>
  )
}

interface MethodsQuery {
  data?: readonly PaymentMethod[]
  isPending: boolean
  isError: boolean
  refetch: () => unknown
}

export function MethodMark({ method }: { method: string | undefined }) {
  if (method === 'alipay') {
    return (
      <span className={cx(css.pi, css.piAli)} aria-hidden="true">
        支
      </span>
    )
  }
  if (method === 'wxpay' || method === 'wechat') {
    return (
      <span className={cx(css.pi, css.piWx)} aria-hidden="true">
        微
      </span>
    )
  }
  return (
    <span className={cx(css.pi, css.piOther)} aria-hidden="true">
      <Icon name="card" size={17} />
    </span>
  )
}

/** 样稿 .sh-lbl + .pays：付款方式单选行（钱包充值、订单页去支付共用） */
export function PayMethodPicker({
  methods,
  selected,
  onSelect,
  label = '支付方式',
  /** 这单应付（分，不含手续费），给了就把低于最低额的方式置灰 */
  amount,
  sheet,
}: {
  methods: MethodsQuery
  selected: PaymentMethod | null
  onSelect: (m: PaymentMethod) => void
  label?: string
  amount?: number
  sheet?: { view: PickerView; setView: (view: PickerView) => void }
}) {
  const labelId = useId()
  const [localView, setLocalView] = useState<PickerView>(null)
  const { view, setView } = sheet ?? { view: localView, setView: setLocalView }
  const close = () => setView(null)
  const data = methods.data ?? []
  const channels = selected && ['wxpay', 'wechat', 'alipay'].includes(selected.method)
    ? usableMethods(data, amount).filter((m) => m.method === selected.method && m.total !== undefined) : []
  const rows = methodRows(data.filter((m) => !amount || m.total !== undefined || belowMethodMinimum(m, amount) || isChain(m)), amount)
  const chains = rows.filter(isChain)
  const list = rows.filter((m) => !isChain(m)).map((m) => selected && selected.method && selected.method === m.method ? selected : m)
  const chainsBody = (
    <div className={css.sheetBody}>
      <p>请选择与转出钱包一致的网络，选错链可能无法到账。</p>
      {chains.map((m) => (
        <Btn key={methodKey(m)} full tone="soft" disabled={belowMethodMinimum(m, amount) || m.total === undefined}
          onClick={() => { onSelect(m); close() }}>
          {m.label} · {belowMethodMinimum(m, amount) ? minLine(m) : m.total !== undefined ? `实付 ${formatMoney(m.total)}` : '等待报价'}
        </Btn>
      ))}
      <Btn full tone="text" onClick={close}>返回付款方式</Btn>
    </div>
  )
  const body = view === '更换通道' ? <ChannelChoices channels={channels} selected={selected} onSelect={onSelect} close={close} /> : chainsBody
  if (sheet && view) return body

  const firstUsableIdx = list.findIndex((m) => !belowMethodMinimum(m, amount))

  return (
    <div className={css.picker}>
      <div className={css.pickLabel}>
        <span id={labelId}>{label}</span>
        {!methods.isPending && !methods.isError && channels.length > 1 && (
          <Btn tone="text" size="sm" aria-haspopup="dialog" onClick={() => setView('更换通道')}>更换通道</Btn>
        )}
      </div>
      {methods.isPending ? (
        <Skeleton height={56} radius="14px" />
      ) : methods.isError ? (
        <div className={css.error} role="alert">
          支付方式读取失败，
          <button type="button" className={css.inlineRetry} onClick={() => void methods.refetch()}>
            重试
          </button>
        </div>
      ) : rows.length === 0 ? (
        <div className={css.hint}>暂无可用的支付方式，请稍后再试。</div>
      ) : (
        <div className={css.pays} role="radiogroup" aria-labelledby={labelId} onKeyDown={moveRadio}>
          {list.map((m, i) => {
            const off = belowMethodMinimum(m, amount)
            const on = !off && selected !== null && methodKey(m) === methodKey(selected)
            const line = off ? minLine(m) : m.total !== undefined ? `实付 ${formatMoney(m.total)}` : ''
            const tab = on || (selected === null && i === firstUsableIdx) ? 0 : -1
            return (
              <button
                key={methodKey(m)}
                type="button"
                role="radio"
                aria-checked={on}
                aria-disabled={off ? 'true' : undefined}
                disabled={off}
                tabIndex={tab}
                className={cx(css.pay, on && css.payOn, off && css.payOff)}
                onClick={() => !off && onSelect(m)}
              >
                <MethodMark method={m.method} />
                <span className={css.pt}>
                  {m.label}
                  {line && <small>{on && channels.length > 1 && `${m.provider_name} · `}{line}</small>}
                </span>
                <span className={css.dot} aria-hidden="true" />
              </button>
            )
          })}
          {chains.length > 0 && (
            <button type="button" role="radio" aria-checked={!!selected && isChain(selected)} aria-haspopup="dialog"
              className={cx(css.pay, selected && isChain(selected) && css.payOn)} onClick={() => setView('选择 USDT 网络')}>
              <MethodMark method="usdt" />
              <span className={css.pt}>
                {selected && isChain(selected) ? <>{selected.label}<small>实付 {formatMoney(selected.total!)} · 更换网络</small></> : 'USDT · 选择网络'}
              </span>
              <span className={css.dot} aria-hidden="true" />
            </button>
          )}
        </div>
      )}
      {!sheet && <Sheet open={!!view} title={view ?? ''} onClose={close}>{body}</Sheet>}
    </div>
  )
}

// ---------------------------------------------------------------------------
// 选支付方式：列当前可用的方式（GET v1/payment-methods，修订 R61）
// ---------------------------------------------------------------------------
export function Choose({ state, onPick, onLater, view, setView }: { state: Extract<PayState, { phase: 'choose' }>; onPick: (m: PaymentMethod) => void; onLater: () => void; view: PickerView; setView: (view: PickerView) => void }) {
  const methods = usePaymentMethods(state.amount)
  const order = useOrder(state.orderId)
  const [key, setKey] = useState('')
  const method = pickMethod(methods.data, key, state.amount)
  const noUsable = methods.data !== undefined && methods.data.length > 0 && usableMethods(methods.data, state.amount).length === 0
  const picker = <PayMethodPicker methods={methods} selected={method} amount={state.amount} onSelect={(m) => setKey(methodKey(m))} sheet={{ view, setView }} />
  if (view) return picker
  return (
    <div className={css.sheetBody}>
      <div className={css.ps}>
        <span className={css.psWhat}>
          {order.data ? orderTitle(order.data) : '订单'}
          <small>
            <Num>{state.orderNo}</Num>
          </small>
        </span>
        <Num className={css.psAmt}>{formatMoney(state.amount)}</Num>
      </div>
      {picker}
      {noUsable && (
        <p className={css.hint}>这张单的金额低于现在所有付款方式的最低额，在线付不了；可以取消这张单，再重新下单。</p>
      )}
      <Btn tone="hot" full disabled={!method} onClick={() => method && onPick(method)}>
        {method ? <>去支付 <Num>{formatMoney(method.total!)}</Num></> : '请选择付款方式'}
      </Btn>
      {order.data && <SwitchToBalance order={order.data} onLeave={onLater} />}
      <button type="button" className={css.later} onClick={onLater}>
        稍后支付
      </button>
    </div>
  )
}

/**
 * 改用余额付（用户 10-16 定：已下的单也能用余额付）。余额只在下单时冻结，已下的单补不进去，
 * 所以是取消这张（不扣钱、优惠码退回），带着同样的套餐与价格档回确认页重下，余额在那里默认用上。
 * 充值单、余额为 0、认不出原来买的是什么的不显示。onLeave：在弹窗里时先关弹窗。
 */
export function SwitchToBalance({ order, onLeave }: { order: OrderDetail; onLeave?: () => void }) {
  const balance = useBalance()
  const cancel = useCancelOrder()
  const toast = useToast()
  const rebuy = rebuyQuery(order)
  const left = balance.data?.balance ?? 0
  if (!rebuy || left <= 0 || order.status !== 'pending_payment') return null
  return (
    <div className={css.swb}>
      <p>
        余额还有 <b><Num>{formatMoney(left)}</Num></b>。想用余额付：先取消这张单（不扣钱，用过的优惠码退回），再按现在的价格回到确认页，余额自动用上。
      </p>
      <Btn
        tone="soft"
        size="sm"
        busy={cancel.isPending}
        onClick={() =>
          void cancel.mutateAsync(order.id).then(
            () => {
              onLeave?.()
              navigate('/checkout', { query: rebuy })
            },
            // 单已被付掉、网络断等：留在原处说一声，不吞掉
            (e: unknown) => toast((e instanceof Error && e.message) || '没取消成，请稍后再试', 'danger'),
          )
        }
      >
        取消这张单，改用余额付
      </Btn>
    </div>
  )
}
