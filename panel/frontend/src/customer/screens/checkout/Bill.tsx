import type { ReactNode } from 'react'
import { cn } from '@/lib/utils'
import { href } from '../../../core/router'
import { useDebounced } from '../../../core/useDebounced'
import { Input, Reveal, Skeleton, Switch, useToast } from '../../../ui'
import { Btn } from '../../kit'
import { methodKey, type PaymentMethod } from '../common/catalog'
import { More } from '../common/Flow'
import { PayMethodPicker, pickMethod } from '../common/PayMethodPicker'
import { money } from '../common/purchase'
import { useCancelOrder } from '../common/orders'
import type { QuoteRow, RefusalInfo } from '../common/quote'
import type { ConfirmCopy, PayCopy } from './copy'
import { CARD } from './Parts'

// ---------------------------------------------------------------------------
// 确认页右栏账单卡：明细 → 优惠码 → 余额 → 要付多少 → 付款方式 → 主按钮。
// 手机上主按钮连同它的提示固定在屏幕底部，改时长、换付款方式时金额一直看得到。
// ---------------------------------------------------------------------------

export interface BillProps {
  copy: ConfirmCopy
  pay: PayCopy
  /** 优惠码框（重置单不收券时为 null） */
  coupon: ReactNode
  onUseBalance: (v: boolean) => void
  /** 这单在线要付多少（分，不含手续费），付款方式据此置灰 */
  amount: number
  methods: {
    data?: readonly PaymentMethod[]
    isPending: boolean
    isError: boolean
    refetch: () => unknown
  }
  methodChoice: string | null
  onMethodChoice: (key: string) => void
  refusal: RefusalInfo | null
  onRefusalCleared: () => void
  updated: Updated
  /** 金额正在重算（刚换了优惠码） */
  requoting?: boolean
  busy: boolean
  blocked: string | null
  onSubmit: () => void
}

/** 建单被拒后自动重新报价的原因：金额变了（quote_changed）、所选价格下架换了档（price_gone） */
export type Updated = 'amount' | 'price' | null

const UPDATED_TEXT: Readonly<Record<NonNullable<Updated>, string>> = {
  amount: '金额刚变了，已按最新的算好，再点一次就行。',
  price: '你选的那档价格已经调整，已换成现在的价格，看一眼再点一次就行。',
}

const LINK = 'cursor-pointer rounded-sm font-medium text-brand outline-none hover:underline focus-visible:ring-3 focus-visible:ring-ring/50'

function Row({ row }: { row: ConfirmCopy['rows'][number] }) {
  return (
    <div className="py-2">
      <div className="flex justify-between gap-4">
        <span className="flex-none text-muted-foreground">{row.k}</span>
        <span className={cn('text-right tabular-nums', row.ok && 'font-semibold')}>{row.v}</span>
      </div>
      {row.calc && (
        <More className="mt-1" buttonClassName="py-0" label="怎么算的">
          <p className="mt-2 rounded-xl bg-sunken px-4 py-3 text-muted-foreground">{row.calc}</p>
        </More>
      )}
    </div>
  )
}

/**
 * 要付多少：在线要付钱时金额是这一屏最大的字，数字变了自下淡入；不用在线付的是一句话。
 * pricing：所选方式的手续费还没按新金额算出来，金额画成灰条，不先露出不含手续费的数
 */
function Due({ sum, total, pricing, updated }: { sum: PayCopy['sum']; total: number | undefined; pricing: boolean; updated: Updated }) {
  const amount = total !== undefined ? money(total) : sum.strong
  const big = Boolean(sum.strong) && !sum.after
  return (
    <p id="pay-summary" aria-busy={pricing || undefined} className={cn('text-label', big && 'flex items-baseline justify-between gap-4')}>
      {sum.text}
      {pricing && amount ? (
        <b className={cn('inline-flex h-[1lh] items-center', big ? 'text-figure' : 'text-heading')}>
          <Skeleton width="4.5em" height="0.8em" radius="6px" />
        </b>
      ) : amount && (
        <b key={amount} className={cn('inline-block animate-enter tabular-nums', big ? 'text-figure' : 'text-heading')}>
          {amount}
        </b>
      )}
      {sum.after}
      {updated && <span className="ml-2 inline-block rounded-full bg-warn-soft px-2 text-label text-warn">{updated === 'price' ? '原价格已调整' : '已更新'}</span>}
    </p>
  )
}

export function Bill({
  copy,
  pay,
  coupon,
  onUseBalance,
  amount,
  methods,
  methodChoice,
  onMethodChoice,
  refusal,
  onRefusalCleared,
  updated,
  requoting = false,
  busy,
  blocked,
  onSubmit,
}: BillProps) {
  const method = pickMethod(methods.data, methodChoice ?? '', amount)
  const total = pay.needsMethod ? method?.total : undefined
  // 应付变了、各方式按新金额的手续费还没回来：要付和按钮都不写数（不含手续费的那个数是错的）
  const pricing = pay.needsMethod && methods.isPending
  // 在等新的报价或付款方式：这时点了不算；多数一眨眼就回来，等久了才把按钮变灰，免得每换一次时长闪一下
  const waiting = requoting || pricing
  const slow = useDebounced(waiting, 300)

  return (
    <aside data-slot="bill" aria-label="账单" className={cn(CARD, 'pt-3 text-label min-[960px]:sticky min-[960px]:top-10 min-[960px]:p-6 min-[960px]:pt-4')}>
      {copy.rows.map((r) => (
        <Row key={r.k} row={r} />
      ))}
      {coupon !== null && <div className="py-2">{coupon}</div>}

      <div className="mt-2 space-y-4 border-t border-border pt-4">
        {pay.balanceLine && (
          <div id="balance-row" className="flex items-center justify-between gap-4">
            <span>
              {pay.balanceLine.strong}
              {pay.balanceLine.text}
            </span>
            <Switch
              aria-label="用余额"
              checked={pay.balanceLine.on}
              disabled={pay.balanceLine.locked}
              onChange={(e) => onUseBalance(e.target.checked)}
              id="switch-balance"
            />
          </div>
        )}
        <Due sum={pay.sum} total={total} pricing={pricing} updated={updated} />
        {pay.keptNote && (
          <p id="min-pay-note" className="text-muted-foreground">
            {pay.keptNote}
          </p>
        )}
        {pay.needsMethod && <PayMethodPicker methods={methods} selected={method} onSelect={(x) => onMethodChoice(methodKey(x))} amount={amount} />}
      </div>

      <div className="max-[959px]:fixed max-[959px]:inset-x-0 max-[959px]:bottom-0 max-[959px]:z-20 max-[959px]:border-t max-[959px]:border-border max-[959px]:bg-card max-[959px]:px-4 max-[959px]:pt-3 max-[959px]:pb-[calc(12px+env(safe-area-inset-bottom))] min-[960px]:mt-4">
        {/* 电脑上说明在按钮下面，冒出来时不把刚点的按钮顶走；手机上这一条贴着屏幕底，说明在上面 */}
        <div className="mx-auto flex max-w-[560px] flex-col gap-3 *:animate-enter">
          {refusal && <Refusal refusal={refusal} onCleared={onRefusalCleared} />}
          {updated && (
            <p role="status" className="text-warn">
              {UPDATED_TEXT[updated]}
            </p>
          )}
          <Btn tone="hot" full busy={busy} disabled={waiting ? slow : blocked !== null} onClick={() => waiting || onSubmit()} id="btn-submit" className="min-[960px]:order-first">
            {(waiting ? null : blocked) ?? (total !== undefined ? `${copy.verb}，付 ${money(total)}` : pricing ? copy.verb : pay.button)}
          </Btn>
          {pay.tooSmall && (
            <a className={cn(LINK, 'block text-center')} href={href('/wallet')}>
              去钱包充值（充 ¥1 就够），充完回来再点 →
            </a>
          )}
        </div>
      </div>
    </aside>
  )
}

// ---------------------------------------------------------------------------
// 优惠码
// ---------------------------------------------------------------------------

export function CouponBox({
  open,
  onOpen,
  input,
  onInput,
  applied,
  onApply,
  pending,
  row,
  longer,
}: {
  open: boolean
  onOpen: () => void
  input: string
  onInput: (v: string) => void
  applied: string | null
  onApply: (code: string) => void
  /** 正在按新的码重算 */
  pending: boolean
  /** 当前选中的档位：优惠额与不适用原因都按它显示 */
  row: QuoteRow
  /** 这一档用不上券、更长的档能用时：那一档的时长、能省多少，点了改选它 */
  longer?: { label: string; discount: number; onPick: () => void } | null
}) {
  const shown = open || applied !== null
  const typed = input.trim().toUpperCase()
  const on = applied !== null && typed === applied
  return (
    <div className="min-h-[1lh]">
      {!shown && (
        <button type="button" className={LINK} onClick={onOpen}>
          有优惠码？
        </button>
      )}
      <Reveal open={shown}>
        <div className="flex gap-2">
          <Input
            mono
            // 刚点了「有优惠码？」：那个按钮没了，焦点接到框里
            autoFocus={applied === null}
            aria-label="优惠码"
            placeholder="例如 AUTUMN26"
            value={input}
            onChange={(e) => onInput(e.target.value)}
            onKeyDown={(e) => e.key === 'Enter' && onApply(typed)}
            fieldClassName="min-w-0 flex-1 [&_input]:uppercase"
          />
          {/* 改过框里的字就又是「使用」：码输错了改一个字母，不用先点「不用了」 */}
          {on ? (
            <Btn
              tone="soft"
              className="min-w-22"
              busy={pending}
              onClick={() => {
                onInput('')
                onApply('')
              }}
            >
              不用了
            </Btn>
          ) : (
            <Btn tone="soft" className="min-w-22" busy={pending} onClick={() => onApply(typed)} disabled={!typed}>
              使用
            </Btn>
          )}
        </div>
        {/* 有码就一直占着这一行：重算时空着，算完写抵了多少或为什么用不了，不来回伸缩 */}
        <Reveal open={applied !== null}>
          <p role="status" className="min-h-[calc(1lh+0.5rem)] pt-2">
            {pending ? null : row.coupon_error ? (
              <span className="block animate-enter text-destructive">{row.coupon_error}</span>
            ) : row.discount > 0 ? (
              <span className="flex animate-enter justify-between gap-4 text-success tabular-nums">
                <span>已用优惠码 {applied}</span>
                <b className="font-semibold">−{money(row.discount)}</b>
              </span>
            ) : null}
          </p>
        </Reveal>
        <Reveal open={applied !== null && !pending && !!longer}>
          {longer && (
            <button type="button" className={cn(LINK, 'mt-2')} onClick={longer.onPick}>
              改选 {longer.label} 就能用，省 {money(longer.discount)} ›
            </button>
          )}
        </Reveal>
      </Reveal>
    </div>
  )
}

// ---------------------------------------------------------------------------
// 报价或建单被拒
// ---------------------------------------------------------------------------

/**
 * 报价或建单被拒：同一套餐有一张还没付款的新购单，或同一份有一张没付的续费、叠加、换套餐单（order_pending，fields.order_id）时给「去付款 / 取消它」；
 * 那张已超过付款期限（fields.lapsed）时只给「取消它」。取消后重新报价，可以直接再点一次。
 */
export function Refusal({ refusal, onCleared }: { refusal: RefusalInfo; onCleared: () => void }) {
  const toast = useToast()
  const cancel = useCancelOrder()
  const lapsed = refusal.lapsed
  return (
    <div className="rounded-xl border border-destructive-line bg-destructive-soft px-4 py-3 text-label text-destructive" role="alert">
      {refusal.text}
      {refusal.kind === 'order_pending' && refusal.orderId && (
        <div className="mt-3 flex gap-2">
          <Btn
            tone="soft"
            size="sm"
            busy={cancel.isPending}
            // 用 mutateAsync 而不是 mutate 的回调：取消成功会让报价重新拉取，报价阶段的这个提示框随之卸载，
            // 卸载后 mutate 的回调不再触发（提示「已取消」会时有时无）；promise 照样兑现
            onClick={() =>
              void cancel.mutateAsync(refusal.orderId!).then(
                () => {
                  toast('那张单已取消，没有扣钱。现在可以重新下单了')
                  onCleared()
                },
                (e: unknown) => toast((e instanceof Error && e.message) || '没取消成，请稍后再试', 'danger'),
              )
            }
          >
            取消它
          </Btn>
          {!lapsed && (
            <Btn tone="soft" size="sm" href={href(`/orders/${refusal.orderId}`)}>
              去付款
            </Btn>
          )}
        </div>
      )}
    </div>
  )
}
