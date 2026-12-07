// 分销中心的批量开、按链接续费、续费勾选的弹层（从 index.tsx 拆出）

import { useState } from 'react'
import { formatMoney } from '../../../core/format'
import { Input, Skeleton, TextArea, useToast } from '../../../ui'
import { Btn, Meta, Num, Sheet } from '../../kit'
import type { ResellerMe } from '../../queries'
import { usePlans } from '../common/catalog'
import { endsIntent, useIntentKey } from '../common/intent'
import { periodLabel } from '../common/purchase'
import { useOpen, useRenew } from './queries'
import { BATCH_MAX, parseLinks, parseOpen, resellerUnitPrice } from './logic'
import css from './Reseller.module.css'

// ---------------------------------------------------------------------------
// 弹层：批量开、按链接续费、续费勾选的、品牌名、重置链接；销毁走长按确认
// ---------------------------------------------------------------------------
export function OpenSheet({ open, onClose, me, onOpened }: { open: boolean; onClose: () => void; me: ResellerMe; onOpened: (ids: string[], total: number) => void }) {
  const plans = usePlans()
  const mutation = useOpen()
  const key = useIntentKey()
  const [priceId, setPriceId] = useState('')
  const [count, setCount] = useState('1')
  const [labels, setLabels] = useState('')
  const [errors, setErrors] = useState<{ price?: string; count?: string; labels?: string; form?: string }>({})
  const choices = (plans.data ?? [])
    .filter((p) => p.allow_new_purchase)
    .flatMap((p) => p.prices.map((pr) => ({ plan: p, price: pr })))
  const chosen = choices.find((c) => c.price.id === priceId)
  const parsed = parseOpen(count, labels)
  const unit = chosen ? resellerUnitPrice(chosen.price.unit_amount, me.discount_bp) : null
  const sum = unit !== null && 'count' in parsed ? unit * parsed.count : null

  function close() {
    setErrors({})
    onClose()
  }

  function submit() {
    if (!chosen) return setErrors({ price: '先选套餐和时长' })
    if ('error' in parsed) return setErrors(parsed.error)
    setErrors({})
    const body = { plan_id: chosen.plan.id, price_id: chosen.price.id, count: parsed.count, labels: parsed.labels }
    mutation.mutate(
      { body, key: key.keyFor(body) },
      {
        onSuccess: (r) => {
          key.reset()
          setCount('1')
          setLabels('')
          close()
          onOpened(r.subscription_ids, r.total)
        },
        onError: (e) => {
          if (endsIntent(e)) key.reset()
          const f = (e as { fields?: Record<string, string> }).fields
          setErrors({ count: f?.count, labels: f?.labels, price: f?.price_id, form: f && Object.keys(f).length > 0 ? undefined : e.message || '没开成，请稍后再试' })
        },
      },
    )
  }

  return (
    <Sheet
      open={open}
      onClose={close}
      title="开订阅"
      size={480}
      dismissible={!mutation.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={close}>
            再想想
          </Btn>
          <Btn tone="hot" busy={mutation.isPending} onClick={submit}>
            {sum !== null ? `开通，扣 ${formatMoney(sum)}` : '开通'}
          </Btn>
        </>
      }
    >
      <div className={css.form}>
        <div role="radiogroup" aria-label="套餐和时长" className={css.choices}>
          {plans.isPending && <Skeleton height={50} />}
          {choices.map(({ plan, price }) => (
            <label key={price.id} className={css.choice}>
              <input type="radio" name="reseller-price" checked={priceId === price.id} onChange={() => setPriceId(price.id)} />
              <span>
                <b>{plan.name}</b> · {periodLabel(price.billing_interval, price.interval_count)}
              </span>
              <span className={css.price}>
                <Num>{formatMoney(resellerUnitPrice(price.unit_amount, me.discount_bp))}</Num>
                {me.discount_bp > 0 && <s>{formatMoney(price.unit_amount)}</s>}
              </span>
            </label>
          ))}
          {errors.price && (
            <p className={css.error} role="alert">
              {errors.price}
            </p>
          )}
        </div>
        <Input label="开几份" inputMode="numeric" hint={`一次最多 ${BATCH_MAX} 份，每天最多 ${me.daily_limit} 份`} value={count} onChange={(e) => setCount(e.target.value)} error={errors.count} />
        <TextArea
          label="备注（选填）"
          hint="每行一个，按顺序对应每一份，最多 16 字"
          rows={4}
          value={labels}
          onChange={(e) => setLabels(e.target.value)}
          error={errors.labels}
        />
        <Meta size="sm">
          余额 <b>{formatMoney(me.balance)}</b> · 客户第一次用时才开始计时
        </Meta>
        {errors.form && (
          <p className={css.error} role="alert">
            {errors.form}
          </p>
        )}
      </div>
    </Sheet>
  )
}

export function LinksSheet({ open, onClose }: { open: boolean; onClose: () => void }) {
  const toast = useToast()
  const renew = useRenew()
  const key = useIntentKey()
  const [text, setText] = useState('')
  const [error, setError] = useState<string | null>(null)

  function close() {
    setError(null)
    onClose()
  }

  function submit() {
    const parsed = parseLinks(text)
    if ('error' in parsed) return setError(parsed.error)
    setError(null)
    const body = { subscription_ids: [], links: parsed.links, price_id: null }
    renew.mutate(
      { body, key: key.keyFor(body) },
      {
        onSuccess: (r) => {
          key.reset()
          toast(`已续 ${r.count} 份，扣了 ${formatMoney(r.total)}`)
          setText('')
          close()
        },
        onError: (e) => {
          if (endsIntent(e)) key.reset()
          const f = (e as { fields?: Record<string, string> }).fields
          setError(f?.links ?? f?.subscription_ids ?? (e.message || '没续成，请稍后再试'))
        },
      },
    )
  }

  return (
    <Sheet
      open={open}
      onClose={close}
      title="按链接续费"
      size={480}
      dismissible={!renew.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={close}>
            再想想
          </Btn>
          <Btn tone="hot" busy={renew.isPending} onClick={submit}>
            续费
          </Btn>
        </>
      }
    >
      <div className={css.form}>
        <TextArea
          label="链接"
          hint="每行一条，最多 500 条，按原来买的时长续；有一条认不出就整批不续、不扣钱"
          rows={6}
          value={text}
          onChange={(e) => setText(e.target.value)}
          error={error ?? undefined}
        />
      </div>
    </Sheet>
  )
}

export function RenewSheet({ ids, onClose, onDone }: { ids: string[] | null; onClose: () => void; onDone: () => void }) {
  const toast = useToast()
  const renew = useRenew()
  const key = useIntentKey()
  const [error, setError] = useState<string | null>(null)

  function close() {
    setError(null)
    onClose()
  }

  function submit() {
    if (!ids) return
    const body = { subscription_ids: ids, links: [], price_id: null }
    renew.mutate(
      { body, key: key.keyFor(body) },
      {
        onSuccess: (r) => {
          key.reset()
          toast(`已续 ${r.count} 份，扣了 ${formatMoney(r.total)}`)
          setError(null)
          onDone()
        },
        onError: (e) => {
          if (endsIntent(e)) key.reset()
          setError(e.message || '没续成，请稍后再试')
        },
      },
    )
  }

  return (
    <Sheet
      open={ids !== null}
      onClose={close}
      title={ids && ids.length > 1 ? `续费 ${ids.length} 份` : '续费这一份'}
      dismissible={!renew.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={close}>
            再想想
          </Btn>
          <Btn tone="hot" busy={renew.isPending} onClick={submit}>
            续费
          </Btn>
        </>
      }
    >
      <p className={css.p}>按原来买的时长续，按你的折扣从余额扣。</p>
      {error && (
        <p className={css.error} role="alert">
          {error}
        </p>
      )}
    </Sheet>
  )
}
