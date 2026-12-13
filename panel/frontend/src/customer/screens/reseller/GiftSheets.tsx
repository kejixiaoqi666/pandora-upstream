// 分销礼品卡的弹层：开卡、取卡密（先提示再取，取出后复制或下载 TXT）、退款（长按确认）。规则见 .agents/rules/module-reseller-gift.md

import { useState } from 'react'
import { copyText } from '../../../core/clipboard'
import { saveFile } from '../../../core/download'
import { formatMoney } from '../../../core/format'
import { HoldButton, Input, Select, Skeleton, useToast } from '../../../ui'
import { Btn, Meta, Num, Sheet } from '../../kit'
import type { ResellerMe } from '../../queries'
import { usePlans } from '../common/catalog'
import { endsIntent, useIntentKey } from '../common/intent'
import { periodLabel } from '../common/purchase'
import { GIFT_BATCH_MAX, giftCodesText, giftFileName, giftRefundSummary, parseGiftCount } from './gift-logic'
import { resellerUnitPrice } from './logic'
import { useGiftOpen, useGiftRefund, useGiftReveal } from './queries'
import type { GiftCard } from './schemas'
import css from './Reseller.module.css'
import g from './Gift.module.css'
import pick from './OpenSheets.module.css'

export function GiftOpenSheet({ open, onClose, me, left }: { open: boolean; onClose: () => void; me: ResellerMe; left: number | null }) {
  const toast = useToast()
  const plans = usePlans()
  const mutation = useGiftOpen()
  const key = useIntentKey()
  const [planId, setPlanId] = useState('')
  const [priceId, setPriceId] = useState('')
  const [count, setCount] = useState('10')
  const [errors, setErrors] = useState<{ plan?: string; price?: string; count?: string; form?: string }>({})
  const openable = (plans.data ?? []).filter((p) => p.allow_new_purchase && p.prices.length > 0)
  const plan = openable.find((p) => p.id === planId)
  const price = plan?.prices.find((pr) => pr.id === priceId)
  const parsed = parseGiftCount(count)
  const unit = price ? resellerUnitPrice(price.unit_amount, me.discount_bp) : null
  const sum = unit !== null && 'count' in parsed ? unit * parsed.count : null

  function close() {
    setErrors({})
    onClose()
  }

  function submit() {
    if (!plan) return setErrors({ plan: '先选套餐' })
    if (!price) return setErrors({ price: '再选买多久' })
    if ('error' in parsed) return setErrors({ count: parsed.error })
    setErrors({})
    const body = { plan_id: plan.id, price_id: price.id, count: parsed.count }
    mutation.mutate(
      { body, key: key.keyFor(body) },
      {
        onSuccess: (r) => {
          key.reset()
          close()
          toast(`已开 ${r.count} 张${plan.name}，要卖的时候再取卡密`)
        },
        onError: (e) => {
          if (endsIntent(e)) key.reset()
          const f = (e as { fields?: Record<string, string> }).fields
          setErrors({ count: f?.count, plan: f?.plan_id, price: f?.price_id, form: f && Object.keys(f).length > 0 ? undefined : e.message || '没开成，请稍后再试' })
        },
      },
    )
  }

  return (
    <Sheet
      open={open}
      onClose={close}
      title="开礼品卡"
      size={480}
      dismissible={!mutation.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={close}>
            再想想
          </Btn>
          <Btn tone="hot" busy={mutation.isPending} onClick={submit}>
            {sum !== null ? `付款开卡，扣 ${formatMoney(sum)}` : '付款开卡'}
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
            onChange={(e) => {
              const next = openable.find((p) => p.id === e.target.value)
              setPlanId(e.target.value)
              setPriceId(next?.prices.length === 1 ? next.prices[0]!.id : '')
            }}
            error={errors.plan}
          />
        )}
        {plan && (
          <fieldset className={pick.period}>
            <legend>买多久</legend>
            <div className={pick.tiers}>
              {plan.prices.map((pr) => (
                <label key={pr.id} className={pick.tier}>
                  <input type="radio" name="gift-price" checked={priceId === pr.id} onChange={() => setPriceId(pr.id)} />
                  <b>{periodLabel(pr.billing_interval, pr.interval_count)}</b>
                  <Num>{formatMoney(resellerUnitPrice(pr.unit_amount, me.discount_bp))}</Num>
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
        <Input
          label="开几张"
          inputMode="numeric"
          hint={`一次 1–${GIFT_BATCH_MAX} 张${left !== null ? `，今天还能开 ${left} 份（订阅和礼品卡合计）` : ''}`}
          value={count}
          onChange={(e) => setCount(e.target.value)}
          error={errors.count}
        />
        <Meta size="sm">
          余额 <b>{formatMoney(me.balance)}</b>。卡密永不过期，客户兑换后 App 第一次连上才开始计时。礼品卡不能续费，到期后客户再买一张新卡。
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

/** 取卡密：有没取出过的先提示「取出后不能自助退款」，再取；取到后显示、复制（开头带兑换页地址）、下载 TXT */
export function GiftRevealSheet({ cards, redeemUrl, onClose }: { cards: GiftCard[] | null; redeemUrl: string; onClose: () => void }) {
  const toast = useToast()
  const reveal = useGiftReveal()
  const [codes, setCodes] = useState<string[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const list = cards ?? []
  const fresh = list.filter((c) => c.status === 'stock').length
  // 都取出过的不用再提示：打开就取
  const [auto, setAuto] = useState<GiftCard[] | null>(null)
  if (cards !== auto) {
    setAuto(cards)
    setCodes(null)
    setError(null)
    if (cards && cards.length > 0 && cards.every((c) => c.status === 'revealed')) go(cards)
  }

  function go(target: GiftCard[] = list) {
    reveal.mutate(
      target.map((c) => c.id),
      {
        onSuccess: (r) => {
          const by = new Map(r.cards.map((c) => [c.id, c.code]))
          setCodes(target.map((c) => by.get(c.id) ?? '').filter(Boolean))
        },
        onError: (e) => setError(e.message || '没取成，请稍后再试'),
      },
    )
  }

  async function copy() {
    if (codes && (await copyText(giftCodesText(codes, redeemUrl)))) toast(`已复制 ${codes.length} 张卡密${redeemUrl ? '，开头带兑换页地址' : ''}`)
    else toast('复制失败，请手动选中复制', 'danger')
  }

  function download() {
    if (!codes) return
    saveFile(new Blob([giftCodesText(codes, redeemUrl)], { type: 'text/plain;charset=utf-8' }), giftFileName(list[0]?.plan_name ?? '', codes.length))
  }

  return (
    <Sheet
      open={cards !== null}
      onClose={onClose}
      title={codes ? `${codes.length} 张卡密` : `取出 ${list.length} 张卡密`}
      size={520}
      dismissible={!reveal.isPending}
      actions={
        codes ? (
          <>
            <Btn tone="soft" onClick={() => void copy()}>
              复制全部
            </Btn>
            <Btn tone="soft" onClick={download}>
              下载 TXT
            </Btn>
            <Btn tone="hot" onClick={onClose}>
              好了
            </Btn>
          </>
        ) : (
          <>
            <Btn tone="soft" onClick={onClose} disabled={reveal.isPending}>
              取消
            </Btn>
            <Btn tone="hot" busy={reveal.isPending} onClick={() => go()}>
              取出卡密
            </Btn>
          </>
        )
      }
    >
      {codes ? (
        <>
          <p className={css.p}>客户在兑换页输入卡密就能兑换。{redeemUrl ? <>兑换页：<span className={g.mono}>{redeemUrl}</span></> : '分销专用域名还没配好，暂时没有兑换页地址。'}</p>
          <pre className={g.codes}>{codes.join('\n')}</pre>
        </>
      ) : (
        fresh > 0 && (
          <p className={css.warn} role="status">
            {fresh === list.length ? `这 ${fresh} 张` : `其中 ${fresh} 张还没取出过，`}取出后就<b>不能自助退款</b>了（我们没法确认卡密有没有给出去）。要卖几张取几张。
          </p>
        )
      )}
      {error && (
        <p className={css.error} role="alert">
          {error}
        </p>
      )}
    </Sheet>
  )
}

/** 退款没取出过的卡：写明套餐、尾号与退回的钱，长按确认 */
export function GiftRefundSheet({ cards, onClose }: { cards: GiftCard[] | null; onClose: () => void }) {
  const toast = useToast()
  const refund = useGiftRefund()
  const key = useIntentKey()
  const [error, setError] = useState<string | null>(null)
  const list = cards ?? []
  const sum = list.reduce((a, c) => a + c.unit_price, 0)

  function close() {
    setError(null)
    onClose()
  }

  async function go() {
    setError(null)
    const ids = list.map((c) => c.id)
    try {
      const r = await refund.mutateAsync({ ids, key: key.keyFor(ids) })
      key.reset()
      toast(`已退 ${formatMoney(r.total)} 到余额`)
      close()
    } catch (e) {
      if (endsIntent(e)) key.reset()
      setError((e instanceof Error && e.message) || '没退成，请稍后再试')
      throw e
    }
  }

  return (
    <Sheet
      open={cards !== null}
      onClose={close}
      title={`退款 ${list.length} 张`}
      dismissible={!refund.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={close} disabled={refund.isPending}>
            不退
          </Btn>
          <HoldButton variant="danger" onConfirm={go} confirmAgainLabel="再点一次确认退款" doneLabel="已退款">
            {`按住退款 ${formatMoney(sum)}`}
          </HoldButton>
        </>
      }
    >
      <p className={css.p}>{giftRefundSummary(list)}</p>
      <p className={css.p}>
        退回 <b>{formatMoney(sum)}</b> 到你的余额（开卡时付的钱原数退回）。退款后{list.length > 1 ? '这些' : '这张'}卡作废，卡密不能再兑换。
      </p>
      {error && (
        <p className={css.error} role="alert">
          {error}
        </p>
      )}
    </Sheet>
  )
}
