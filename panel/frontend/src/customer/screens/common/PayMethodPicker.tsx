// 付款方式：单选列表、方式标记、改用余额（从 PayFlow.tsx 拆出）

import { useLayoutEffect, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'
import { cn } from '@/lib/utils'
import { formatMoney } from '../../../core/format'
import { navigate } from '../../../core/router'
import { useBalance } from '../../queries'
import { Skeleton, useToast } from '../../../ui'
import { Btn, cx, Icon, Num, Sheet } from '../../kit'
import { isChain, methodKey, methodRows, usePaymentMethods, belowMethodMinimum, usableMethods, type PaymentMethod } from './catalog'
import { minLine } from './fee'
import { ChoiceList } from './Flow'
import css from './PayFlow.module.css'
import { lastMethod, methodCode } from './pay-launch'
import { orderTitle, rebuyQuery, useCancelOrder, useOrder, type OrderDetail } from './orders'
import type { PayState } from './PayFlow'

// ---------------------------------------------------------------------------
// 付款方式单选（样稿 .pays / .pay）
// ---------------------------------------------------------------------------

/** 没明确选过时：上次用的方式还付得了就选它，否则取第一个非链上方式（xiaobai 12-24 定）；明确选过的渠道不可用时要求重选。 */
export function pickMethod(list: readonly PaymentMethod[] | undefined, key: string, amount?: number): PaymentMethod | null {
  const usable = usableMethods(list ?? [], amount).filter((m) => !amount || m.total !== undefined)
  if (key) return usable.find((m) => methodKey(m) === key) ?? null
  const last = lastMethod()
  return usable.find((m) => methodCode(m) === last) ?? usable.find((m) => !isChain(m)) ?? null
}

/** 没有底部按钮区的弹层：最后一个按钮离面板底留的空，手机上再加底部安全区 */
export const SHEET_END = 'pb-[calc(1.25rem+env(safe-area-inset-bottom))]'

export type PickerView = '选择 USDT 网络' | '换条线路' | null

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
      <ChoiceList label="付款线路" selected={choice ? methodKey(choice) : null}
        onSelect={(key) => setDraft(channels.find((m) => methodKey(m) === key) ?? null)}
        items={channels.map((m, i) => ({ key: methodKey(m), label: m.provider_name, badge: i === 0 ? '推荐' : undefined, desc: `实付 ${formatMoney(m.total!)}` }))} />
      {!choice && <p role="alert">报价已更新，请重新选择。</p>}
      <Btn full disabled={!choice} onClick={() => choice && onSelect(choice)}>用这条线路</Btn>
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

function MethodMark({ method }: { method: string | undefined }) {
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

const ROW = 'flex w-full cursor-pointer items-center gap-3 px-4 py-3 text-left text-body text-foreground outline-none transition-colors hover:bg-sunken focus-visible:ring-3 focus-visible:ring-ring/50 focus-visible:ring-inset'

function RadioDot({ on }: { on: boolean }) {
  return <span aria-hidden="true" className={cn('size-[18px] flex-none rounded-full transition-[border-width] duration-150', on ? 'border-[5px] border-primary' : 'border-[1.5px] border-muted-foreground')} />
}

/**
 * 付款方式（确认页、订单页去支付、钱包充值共用）：平时只有一行「当前方式 更换」，点开才列出全部，选完收回一行。
 * 还没选上（只剩要先选网络的方式，或选过的不可用了）时直接展开。实付只在和应付不一样时写。
 */
export function PayMethodPicker({
  methods,
  selected,
  onSelect,
  /** 这单应付（分，不含手续费），给了就把低于最低额的方式置灰 */
  amount,
  sheet,
}: {
  methods: MethodsQuery
  selected: PaymentMethod | null
  onSelect: (m: PaymentMethod) => void
  amount?: number
  sheet?: { view: PickerView; setView: (view: PickerView) => void }
}) {
  const [localView, setLocalView] = useState<PickerView>(null)
  const { view, setView } = sheet ?? { view: localView, setView: setLocalView }
  // null = 用户还没动过：首次渲染不播展开动画、不抢焦点
  const [opened, setOpened] = useState<boolean | null>(null)
  // 应付变了会重新取各方式的报价：等的时候照旧画着刚才的样子（展开的还展开着、同一份列表），不闪占位、不重播展开动画；
  // 实付是上一个金额的，换成同样高的灰条，行高不变
  const [shown, setShown] = useState(selected)
  if (selected && selected !== shown) setShown(selected)
  const [last, setLast] = useState({ data: methods.data, amount })
  if (methods.data && methods.data !== last.data) setLast({ data: methods.data, amount })
  const lastData = last.data
  const stale = methods.isPending && lastData !== undefined && shown !== null
  const current = stale ? shown : selected
  const box = useRef<HTMLDivElement>(null)
  const open = opened === true || current === null
  const close = () => setView(null)
  const data = (stale ? lastData : methods.data) ?? []
  const channels = current && ['wxpay', 'wechat', 'alipay'].includes(current.method)
    ? usableMethods(data, amount).filter((x) => x.method === current.method && x.total !== undefined) : []
  const rows = methodRows(data.filter((x) => !amount || x.total !== undefined || belowMethodMinimum(x, amount) || isChain(x)), amount)
  const chains = rows.filter(isChain)
  const list = rows.filter((x) => !isChain(x)).map((x) => current && current.method && current.method === x.method ? current : x)
  const paid = (x: PaymentMethod): ReactNode => {
    if (x.total === undefined || x.total === (stale ? last.amount : amount)) return null
    return stale ? <span className="flex h-[1lh] items-center"><Skeleton width="6em" height="0.8em" /></span> : `实付 ${formatMoney(x.total)}`
  }

  // 展开、收起会换掉刚点的那个按钮：把焦点接到展开后选中的那行，或收起后的「更换」
  useLayoutEffect(() => {
    if (opened === null) return
    box.current?.querySelector<HTMLElement>(opened ? '[role="radio"][tabindex="0"]' : '[aria-expanded]')?.focus({ preventScroll: true })
    // 手机上展开后下半截会落到固定的付款按钮下面：滚到整张列表都看得见（留白是 scroll-mb）
    if (opened) box.current?.scrollIntoView({ block: 'nearest' })
  }, [opened])

  const choose = (x: PaymentMethod) => {
    onSelect(x)
    close()
    setOpened(false)
  }
  const body = view === '换条线路' ? <ChannelChoices channels={channels} selected={selected} onSelect={choose} close={close} /> : (
    <div className={css.sheetBody}>
      <p>请选择与转出钱包一致的网络，选错链可能无法到账。</p>
      {chains.map((x) => (
        <Btn key={methodKey(x)} full tone="soft" disabled={belowMethodMinimum(x, amount) || x.total === undefined} onClick={() => choose(x)}>
          {x.label} · {belowMethodMinimum(x, amount) ? minLine(x) : x.total !== undefined ? `实付 ${formatMoney(x.total)}` : '等待报价'}
        </Btn>
      ))}
      <Btn full tone="text" onClick={close}>返回付款方式</Btn>
    </div>
  )
  if (sheet && view) return body

  const firstUsable = list.find((x) => !belowMethodMinimum(x, amount))
  const enter = opened === null ? undefined : 'animate-enter'

  return (
    <div data-slot="pay-method" ref={box} className="max-[959px]:scroll-mb-28" aria-busy={stale || undefined}>
      {methods.isPending && !stale ? (
        <Skeleton height={56} radius="12px" />
      ) : methods.isError ? (
        <div className={css.error} role="alert">
          支付方式读取失败，
          <button type="button" className={css.inlineRetry} onClick={() => void methods.refetch()}>
            重试
          </button>
        </div>
      ) : rows.length === 0 ? (
        <div className="text-label text-muted-foreground">暂无可用的支付方式，请稍后再试。</div>
      ) : !open ? (
        <div key="row" className={enter}>
          <button type="button" aria-expanded={false} aria-label={`付款方式：${current.label}，更换`} className={cn(ROW, 'rounded-xl border border-border')} onClick={() => setOpened(true)}>
            <MethodMark method={isChain(current) ? 'usdt' : current.method} />
            <span className="min-w-0 flex-1 wrap-anywhere">
              {current.label}
              {/* 换过线路的写明是哪条：付不了的那条不会被当成还在用 */}
              {channels.length > 1 && channels[0] !== current && <small className="block text-label text-muted-foreground">{current.provider_name}</small>}
              {paid(current) && <small className="block text-label text-muted-foreground tabular-nums">{paid(current)}</small>}
            </span>
            <span className="flex-none text-label font-medium text-brand">更换</span>
          </button>
        </div>
      ) : (
        <div key="list" className={enter}>
          <div role="radiogroup" aria-label="付款方式" onKeyDown={moveRadio} className="divide-y divide-border overflow-hidden rounded-xl border border-border">
            {list.map((x) => {
              const off = belowMethodMinimum(x, amount)
              const on = !off && current !== null && methodKey(x) === methodKey(current)
              const line = off ? minLine(x) : paid(x)
              return (
                <button
                  key={methodKey(x)}
                  type="button"
                  role="radio"
                  aria-checked={on}
                  disabled={off}
                  tabIndex={on || (current === null && x === firstUsable) ? 0 : -1}
                  className={cn(ROW, off && 'cursor-not-allowed opacity-55 hover:bg-transparent')}
                  // 点选完收起；方向键换项（合成的点击，detail 为 0）时不收，让人接着往下选
                  onClick={(e) => {
                    onSelect(x)
                    setOpened(e.detail === 0)
                  }}
                >
                  <MethodMark method={x.method} />
                  <span className="min-w-0 flex-1 wrap-anywhere">
                    {x.label}
                    {line && <small className="block text-label text-muted-foreground tabular-nums">{line}</small>}
                  </span>
                  <RadioDot on={on} />
                </button>
              )
            })}
            {chains.length > 0 && (
              <button type="button" role="radio" aria-checked={!!current && isChain(current)} aria-haspopup="dialog" tabIndex={(current && isChain(current)) || (!current && !firstUsable) ? 0 : -1} className={ROW} onClick={() => setView('选择 USDT 网络')}>
                <MethodMark method="usdt" />
                <span className="min-w-0 flex-1 wrap-anywhere">
                  {current && isChain(current) ? <>{current.label}<small className="block text-label text-muted-foreground">更换网络</small></> : 'USDT · 选择网络'}
                </span>
                <RadioDot on={!!current && isChain(current)} />
              </button>
            )}
          </div>
          {channels.length > 1 && (
            <button type="button" aria-haspopup="dialog" className="mt-3 cursor-pointer rounded-sm text-label font-medium text-brand outline-none hover:underline focus-visible:ring-3 focus-visible:ring-ring/50" onClick={() => setView('换条线路')}>
              付不了？换条线路
            </button>
          )}
        </div>
      )}
      {!sheet && <Sheet open={!!view} title={view ?? ''} onClose={close}><div className={SHEET_END}>{body}</div></Sheet>}
    </div>
  )
}

// ---------------------------------------------------------------------------
// 选支付方式：列当前可用的方式（GET v1/payment-methods，修订 R61）
// ---------------------------------------------------------------------------
/** sheet：在弹层里时由弹层接管子视图（换条线路、USDT 网络）；在页面上（付款页「换个付款方式」）不给，选择器自己开弹层 */
export function Choose({ state, onPick, onLater, sheet }: { state: Extract<PayState, { phase: 'choose' }>; onPick: (m: PaymentMethod) => void; onLater: () => void; sheet?: { view: PickerView; setView: (view: PickerView) => void } }) {
  const methods = usePaymentMethods(state.amount)
  const order = useOrder(state.orderId)
  const [key, setKey] = useState('')
  const method = pickMethod(methods.data, key, state.amount)
  const noUsable = methods.data !== undefined && methods.data.length > 0 && usableMethods(methods.data, state.amount).length === 0
  const picker = <PayMethodPicker methods={methods} selected={method} amount={state.amount} onSelect={(m) => setKey(methodKey(m))} sheet={sheet} />
  if (sheet?.view) return picker
  return (
    <div data-slot="pay-choose" className="flex flex-col gap-4 text-foreground">
      <div className="text-center">
        <div className="text-label text-muted-foreground">{order.data ? orderTitle(order.data) : '订单'}</div>
        <Num className="text-figure-lg">{formatMoney(state.amount)}</Num>
      </div>
      {picker}
      {noUsable && (
        <p className="m-0 text-label text-muted-foreground">这张单的金额低于现在所有付款方式的最低额，在线付不了；可以取消这张单，再重新下单。</p>
      )}
      <Btn tone="hot" full disabled={!method} onClick={() => method && onPick(method)}>
        {method ? <>去支付 <Num>{formatMoney(method.total!)}</Num></> : '请选择付款方式'}
      </Btn>
      {order.data && <SwitchToBalance order={order.data} onLeave={onLater} />}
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
    <div data-slot="pay-balance" className="rounded-xl bg-sunken p-4 text-label text-muted-foreground">
      <p className="m-0 mb-3">
        余额还有 <Num className="font-semibold text-foreground">{formatMoney(left)}</Num>。改用余额会取消这张单（优惠码退回），按现在的价格重新下单。
      </p>
      <Btn
        tone="soft"
        size="sm"
        busy={cancel.isPending}
        onClick={() =>
          void cancel.mutateAsync(order.id).then(
            () => {
              onLeave?.()
              // 付款页上（没有 onLeave）这张单已作废，不留在历史里：确认页返回落到付款页之前那页；订单页的弹层照常留着订单页
              navigate('/checkout', { query: rebuy, replace: !onLeave })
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
