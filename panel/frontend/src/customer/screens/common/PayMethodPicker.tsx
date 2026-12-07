// 付款方式：单选列表、方式标记、改用余额（从 PayFlow.tsx 拆出）

import { useId, useState, type KeyboardEvent } from 'react'
import { formatMoney } from '../../../core/format'
import { navigate } from '../../../core/router'
import { useBalance } from '../../queries'
import { Skeleton, useToast } from '../../../ui'
import { Btn, cx, Icon, Num } from '../../kit'
import { methodKey, usePaymentMethods, belowMethodMinimum, usableMethods, type PaymentMethod } from './catalog'
import { feeLine, minLine } from './fee'
import css from './PayFlow.module.css'
import { orderTitle, rebuyQuery, useCancelOrder, useOrder, type OrderDetail } from './orders'
import type { PayState } from './PayFlow'

// ---------------------------------------------------------------------------
// 付款方式单选（样稿 .pays / .pay）
// ---------------------------------------------------------------------------

/** 选中的付款方式：先筛出付得了这笔应付的方式；按 key 在可用列表里找，找不到取第一个；没有可用方式时为 null */
export function pickMethod(list: readonly PaymentMethod[] | undefined, key: string, amount?: number): PaymentMethod | null {
  if (!list || list.length === 0) return null
  const usable = usableMethods(list, amount)
  if (usable.length === 0) return null
  if (key) {
    const hit = usable.find((m) => methodKey(m) === key)
    if (hit) return hit
  }
  return usable[0] ?? null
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
}: {
  methods: MethodsQuery
  selected: PaymentMethod | null
  onSelect: (m: PaymentMethod) => void
  label?: string
  amount?: number
}) {
  const labelId = useId()
  const list = methods.data ?? []
  const selectedKey = selected ? methodKey(selected) : ''

  const onRadiogroupKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    const usable = usableMethods(list, amount)
    if (usable.length === 0) return
    const vertical = e.key === 'ArrowDown' || e.key === 'ArrowUp'
    const horizontal = e.key === 'ArrowRight' || e.key === 'ArrowLeft'
    if (!vertical && !horizontal) return
    e.preventDefault()
    const idx = usable.findIndex((m) => methodKey(m) === selectedKey)
    const cur = idx >= 0 ? idx : 0
    const next =
      e.key === 'ArrowDown' || e.key === 'ArrowRight' ? (cur + 1) % usable.length : (cur - 1 + usable.length) % usable.length
    const m = usable[next]
    if (!m) return
    onSelect(m)
    const buttons = e.currentTarget.querySelectorAll<HTMLButtonElement>('[role="radio"]:not([disabled])')
    const focusIdx = usable.findIndex((u) => methodKey(u) === methodKey(m))
    buttons[focusIdx]?.focus()
  }

  const firstUsableIdx = list.findIndex((m) => !belowMethodMinimum(m, amount))

  return (
    <div className={css.picker}>
      <div className={css.pickLabel} id={labelId}>{label}</div>
      {methods.isPending ? (
        <Skeleton height={56} radius="14px" />
      ) : methods.isError ? (
        <div className={css.error} role="alert">
          支付方式读取失败，
          <button type="button" className={css.inlineRetry} onClick={() => void methods.refetch()}>
            重试
          </button>
        </div>
      ) : list.length === 0 ? (
        <div className={css.hint}>暂无可用的支付方式，请稍后再试。</div>
      ) : (
        <div className={css.pays} role="radiogroup" aria-labelledby={labelId} onKeyDown={onRadiogroupKeyDown}>
          {list.map((m, i) => {
            const off = belowMethodMinimum(m, amount)
            const on = !off && selected !== null && methodKey(m) === methodKey(selected)
            const line = off ? minLine(m) : feeLine(m)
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
                  {line && <small>{line}</small>}
                </span>
                <span className={css.dot} aria-hidden="true" />
              </button>
            )
          })}
        </div>
      )}
    </div>
  )
}

// ---------------------------------------------------------------------------
// 选支付方式：列当前可用的方式（GET v1/payment-methods，修订 R61）
// ---------------------------------------------------------------------------
export function Choose({ state, onPick, onLater }: { state: Extract<PayState, { phase: 'choose' }>; onPick: (m: PaymentMethod) => void; onLater: () => void }) {
  const methods = usePaymentMethods(state.amount)
  const order = useOrder(state.orderId)
  const [key, setKey] = useState('')
  const method = pickMethod(methods.data, key, state.amount)
  const noUsable = methods.data !== undefined && methods.data.length > 0 && usableMethods(methods.data, state.amount).length === 0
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
      <PayMethodPicker methods={methods} selected={method} amount={state.amount} onSelect={(m) => setKey(methodKey(m))} />
      {noUsable && (
        <p className={css.hint}>这张单的金额低于现在所有付款方式的最低额，在线付不了；可以取消这张单，再重新下单。</p>
      )}
      <Btn tone="hot" full disabled={!method} onClick={() => method && onPick(method)}>
        去支付 <Num>{formatMoney(method?.total ?? state.amount)}</Num>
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
