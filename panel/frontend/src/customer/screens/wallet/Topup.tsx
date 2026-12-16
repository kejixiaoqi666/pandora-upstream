import { useState } from 'react'
import { failureText } from '../../../core/error-ref'
import { formatMoney } from '../../../core/format'
import { useDebounced } from '../../../core/useDebounced'
import { Input } from '../../../ui'
import { Btn, cx, Num, Sheet } from '../../kit'
import { methodKey, usableMethods, usePaymentMethods } from '../common/catalog'
import { endsIntent, recallPayable, useIntentKey, usePlacedOrder } from '../common/intent'
import { useOrderPayable } from '../common/orders'
import { PaymentModal, type PayState } from '../common/PayFlow'
import { PayMethodPicker, pickMethod } from '../common/PayMethodPicker'
import { useTopup } from './queries'
import { parseTopupAmount, TOPUP_PRESETS } from './logic'
import css from './Wallet.module.css'

const FEE_QUOTE_DEBOUNCE_MS = 300
const yuan = (c: number) => (c % 100 === 0 ? `¥${c / 100}` : formatMoney(c))

export function TopupSheet({ open, onClose }: { open: boolean; onClose: () => void }) {
  const topup = useTopup()
  const intentKey = useIntentKey()
  const placed = usePlacedOrder<{ orderId: string; orderNo: string; amount: number }>()
  const payable = useOrderPayable()
  const [reopening, setReopening] = useState(false)
  const [preset, setPreset] = useState<number | 'other'>(100)
  const [custom, setCustom] = useState('')
  const [methodChoice, setMethodChoice] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [pay, setPay] = useState<PayState | null>(null)

  const amountText = preset === 'other' ? custom : String(preset)
  const parsed = parseTopupAmount(amountText)
  const amountCents = 'error' in parsed ? undefined : parsed.cents
  const settledAmount = useDebounced(amountText, FEE_QUOTE_DEBOUNCE_MS)
  const quotedAmount = parseTopupAmount(settledAmount)
  const methods = usePaymentMethods(!('error' in quotedAmount) ? quotedAmount.cents : undefined)
  const [chains, setChains] = useState(false)
  const ready = amountCents !== undefined && amountText === settledAmount
  const method = ready ? pickMethod(methods.data, methodChoice, amountCents) : null
  const picker = <PayMethodPicker methods={ready ? methods : { ...methods, data: undefined, isPending: true }} selected={method} onSelect={(m) => setMethodChoice(methodKey(m))} amount={amountCents} chainView={{ open: chains, setOpen: setChains }} />
  const list = methods.data ?? []
  const floor = list.length > 0 ? Math.max(100, Math.min(...list.map((m) => m.min_amount))) : 100
  const belowMin = !('error' in parsed) && list.length > 0 && usableMethods(list, amountCents).length === 0

  async function recharge() {
    const p = parseTopupAmount(amountText)
    if ('error' in p) return setError(p.error)
    if (!method) return setError('暂无可用的支付方式')
    setError(null)
    const body = { amount: p.cents }
    setReopening(true)
    const again = await recallPayable(placed, body, (o) => payable(o.orderId)).finally(() => setReopening(false))
    if (again) return setPay({ phase: 'redirect', ...again, method })
    topup.mutate(
      { amount: p.cents, key: intentKey.keyFor(body) },
      {
        onSuccess: (order) => {
          intentKey.reset()
          const created = { orderId: order.order_id, orderNo: order.order_no, amount: order.amount }
          placed.remember(body, created)
          setPay({ phase: 'redirect', ...created, method })
        },
        onError: (e) => {
          if (endsIntent(e)) intentKey.reset()
          setError(failureText(e, '充值失败，请稍后重试'))
        },
      },
    )
  }

  return (
    <>
      <Sheet open={open && pay === null} onClose={chains ? () => setChains(false) : onClose} title={chains ? '选择 USDT 网络' : '充值'} dismissible={!topup.isPending}>
        {chains ? picker : <div className={css.topup}>
          <div className={css.amtShow} aria-live="polite">
            <Num className={css.amtCur}>¥</Num>
            <Num className={css.amtVal}>{'error' in parsed ? amountText || '0' : (parsed.cents / 100).toString()}</Num>
          </div>
          <div className={css.amts} role="radiogroup" aria-label="充值金额">
            {TOPUP_PRESETS.map((v) => (
              <button
                key={v}
                type="button"
                role="radio"
                aria-checked={preset === v}
                className={cx(css.am, preset === v && css.amOn)}
                onClick={() => {
                  setPreset(v)
                  setError(null)
                }}
              >
                ¥{v}
              </button>
            ))}
            <button
              type="button"
              role="radio"
              aria-checked={preset === 'other'}
              className={cx(css.am, preset === 'other' && css.amOn)}
              onClick={() => setPreset('other')}
            >
              其他
            </button>
          </div>
          {preset === 'other' && (
            <Input
              autoFocus
              mono
              inputMode="decimal"
              aria-label="其他金额（元）"
              placeholder="输入金额，如 88"
              value={custom}
              onChange={(e) => {
                setCustom(e.target.value.replace(/[^\d.]/g, ''))
                setError(null)
              }}
              error={error ?? undefined}
            />
          )}
          <p className={css.faint}>{`最少 ${yuan(floor)}，单次最多 ¥50,000`}</p>
          {error && preset !== 'other' && (
            <p className={css.error} role="alert">
              {error}
            </p>
          )}
          {amountCents !== undefined && picker}
          <Btn tone="hot" full busy={topup.isPending || reopening} disabled={!method} onClick={() => void recharge()}>
            {belowMin ? `至少充 ${yuan(floor)}` : method ? <>充值 <Num>{formatMoney(method.total!)}</Num></> : '充值'}
          </Btn>
        </div>}
      </Sheet>
      <PaymentModal
        state={pay}
        onClose={() => {
          setPay(null)
          onClose()
        }}
        onUnpayable={placed.forget}
        onOtherMethod={() => setPay(null)}
      />
    </>
  )
}
