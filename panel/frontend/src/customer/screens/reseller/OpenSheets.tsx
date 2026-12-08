// 分销中心的批量开、按链接续费、续费勾选的弹层（从 index.tsx 拆出）

import { useState } from 'react'
import { formatMoney } from '../../../core/format'
import { Input, Select, Skeleton, TextArea, useToast } from '../../../ui'
import { Btn, Meta, Num, Sheet } from '../../kit'
import type { ResellerMe } from '../../queries'
import { usePlans } from '../common/catalog'
import { endsIntent, useIntentKey } from '../common/intent'
import { periodLabel } from '../common/purchase'
import { useOpen, useRenew } from './queries'
import { BATCH_MAX, parseLinks, parseOpen, resellerUnitPrice } from './logic'
import css from './Reseller.module.css'
import pick from './OpenSheets.module.css'

// ---------------------------------------------------------------------------
// 弹层：批量开、按链接续费、续费勾选的、品牌名、重置链接；销毁走长按确认
// ---------------------------------------------------------------------------
export function OpenSheet({ open, onClose, me, onOpened }: { open: boolean; onClose: () => void; me: ResellerMe; onOpened: (ids: string[], total: number) => void }) {
  const plans = usePlans()
  const mutation = useOpen()
  const key = useIntentKey()
  const [planId, setPlanId] = useState('')
  const [priceId, setPriceId] = useState('')
  const [count, setCount] = useState('1')
  const [labels, setLabels] = useState('')
  const [errors, setErrors] = useState<{ plan?: string; price?: string; count?: string; labels?: string; form?: string }>({})
  // 先选套餐（下拉），再选买多久（xiaobai 12-08 定：一行一个「套餐 × 时长」太长，找不到）
  const openable = (plans.data ?? []).filter((p) => p.allow_new_purchase && p.prices.length > 0)
  const plan = openable.find((p) => p.id === planId)
  const price = plan?.prices.find((pr) => pr.id === priceId)
  const parsed = parseOpen(count, labels)
  const unit = price ? resellerUnitPrice(price.unit_amount, me.discount_bp) : null
  const sum = unit !== null && 'count' in parsed ? unit * parsed.count : null

  // 换套餐时尽量留住同样的时长（「1 年」换个套餐还是「1 年」）；只有一档就直接选上
  function pickPlan(id: string) {
    const next = openable.find((p) => p.id === id)
    const was = plan?.prices.find((pr) => pr.id === priceId)
    const same = was && next?.prices.find((pr) => pr.billing_interval === was.billing_interval && pr.interval_count === was.interval_count)
    setPlanId(id)
    setPriceId(same?.id ?? (next?.prices.length === 1 ? next.prices[0]!.id : ''))
    setErrors((e) => ({ ...e, plan: undefined, price: undefined }))
  }

  function close() {
    setErrors({})
    onClose()
  }

  function submit() {
    if (!plan) return setErrors({ plan: '先选套餐' })
    if (!price) return setErrors({ price: '再选买多久' })
    if ('error' in parsed) return setErrors(parsed.error)
    setErrors({})
    const body = { plan_id: plan.id, price_id: price.id, count: parsed.count, labels: parsed.labels }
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
          setErrors({ count: f?.count, labels: f?.labels, plan: f?.plan_id, price: f?.price_id, form: f && Object.keys(f).length > 0 ? undefined : e.message || '没开成，请稍后再试' })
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
        {plans.isPending ? (
          <Skeleton height={50} />
        ) : (
          <Select
            label="套餐"
            placeholder="选一个套餐"
            options={openable.map((p) => ({ value: p.id, label: p.name }))}
            value={planId}
            onChange={(e) => pickPlan(e.target.value)}
            error={errors.plan}
          />
        )}
        {plan && (
          // 原生单选：方向键换档、读屏都现成；外观照确认页的「买多久」小块
          <fieldset className={pick.period}>
            <legend>买多久</legend>
            <div className={pick.tiers}>
              {plan.prices.map((pr) => (
                <label key={pr.id} className={pick.tier}>
                  <input type="radio" name="reseller-price" checked={priceId === pr.id} onChange={() => setPriceId(pr.id)} />
                  <b>{periodLabel(pr.billing_interval, pr.interval_count)}</b>
                  <Num>{formatMoney(resellerUnitPrice(pr.unit_amount, me.discount_bp))}</Num>
                  {me.discount_bp > 0 && <s>{formatMoney(pr.unit_amount)}</s>}
                </label>
              ))}
            </div>
            {errors.price && (
              <p className={css.error} role="alert">
                {errors.price}
              </p>
            )}
          </fieldset>
        )}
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
