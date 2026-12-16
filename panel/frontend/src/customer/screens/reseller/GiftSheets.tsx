// 分销兑换码的弹层：生成、取卡密、退款与作废。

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

export function GiftOpenSheet({ open, onClose, me }: { open: boolean; onClose: () => void; me: ResellerMe }) {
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

  function close() {
    setErrors({})
    onClose()
  }

  function submit() {
    if (!plan) return setErrors({ plan: '先选套餐' })
    if (!price) return setErrors({ price: '再选买多久' })
    if ('error' in parsed) return setErrors({ count: parsed.error })
    setErrors({})
    const body = { plan_id: plan.id, price_id: price.id, count: parsed.count, pay_on_redeem: true } as const
    mutation.mutate(
      { body, key: key.keyFor(body) },
      {
        onSuccess: (r) => {
          key.reset()
          close()
          toast(`已开 ${r.count} 张${plan.name}，未扣款。当前参考价 ${formatMoney(r.unit_price)}/张`)
        },
        onError: (e) => {
          if (endsIntent(e)) key.reset()
          const f = (e as { fields?: Record<string, string> }).fields
          setErrors({ count: f?.count, plan: f?.plan_id, price: f?.price_id, form: f?.count || f?.plan_id || f?.price_id ? undefined : f?.pay_on_redeem || e.message || '没开成，请稍后再试' })
        },
      },
    )
  }

  return (
    <Sheet
      open={open}
      onClose={close}
      title="生成兑换码"
      size={480}
      dismissible={!mutation.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={close}>
            再想想
          </Btn>
          <Btn tone="hot" busy={mutation.isPending} onClick={submit}>
            确认生成，不扣款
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
            <legend>买多久 · 每张当前参考价</legend>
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
          label="生成几张"
          inputMode="numeric"
          hint={`一次 1–${GIFT_BATCH_MAX} 张`}
          value={count}
          onChange={(e) => setCount(e.target.value)}
          error={errors.count}
        />
        <p className={css.p}>生成不占额度。客户兑换时，按当时的套餐价格和你的折扣从余额扣款，占用兑换当天的开通额度。余额或额度不足、套餐停售时暂停兑换。</p>
        <Meta size="sm">
          新生成的兑换码均由本店管理，买家无需设置密码。兑换码永不过期，App 第一次连上才开始计时。已有的密码卡仍由买家自行管理。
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

/** 只有旧卡第一次取出会失去自助退款资格。 */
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
    if (codes && (await copyText(giftCodesText(codes, redeemUrl)))) toast(`已复制 ${codes.length} 个兑换码${redeemUrl ? '，开头带兑换页地址' : ''}`)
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
      title={codes ? `${codes.length} 个兑换码` : `取出 ${list.length} 个兑换码`}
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
              取出兑换码
            </Btn>
          </>
        )
      }
    >
      {codes ? (
        <>
          <p className={css.p}>{list[0]?.shop_managed ? '免密码兑换一次，订阅由本店管理。' : '买家在平台兑换时设置管理密码，请提醒他保存管理编号。'}{redeemUrl ? <>兑换页：<span className={g.mono}>{redeemUrl}</span></> : '暂时没有可用的兑换地址。'}</p>
          <pre className={g.codes}>{codes.join('\n')}</pre>
        </>
      ) : (
        list[0]?.pay_on_redeem ? (
          <p className={css.p}>取出不扣款。未使用的兑换码可以再次查看或作废。请只把兑换码发给买家，兑换时会从你的余额扣款。</p>
        ) : fresh > 0 && (
          <p className={css.warn} role="status">
            {fresh === list.length ? `这 ${fresh} 个兑换码` : `其中 ${fresh} 个还没取出过，`}取出后就<b>不能自助退款</b>了（我们没法确认兑换码有没有给出去）。要卖几个取几个。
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

/** 新卡作废、旧卡退款共用接口，确认前列出全部尾号。 */
export function GiftRefundSheet({ cards, onClose }: { cards: GiftCard[] | null; onClose: () => void }) {
  const toast = useToast()
  const refund = useGiftRefund()
  const key = useIntentKey()
  const [error, setError] = useState<string | null>(null)
  const list = cards ?? []
  const voidOnly = list[0]?.pay_on_redeem
  const action = voidOnly ? '作废' : '退款'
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
      toast(voidOnly ? `已作废 ${r.count} 张，未扣款` : `已退 ${formatMoney(r.total)} 到余额`)
      close()
    } catch (e) {
      if (endsIntent(e)) key.reset()
      setError((e instanceof Error && e.message) || `${action}失败，请稍后再试`)
      throw e
    }
  }

  return (
    <Sheet
      open={cards !== null}
      onClose={close}
      title={`${action} ${list.length} 张`}
      dismissible={!refund.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={close} disabled={refund.isPending}>
            取消
          </Btn>
          <HoldButton variant="danger" onConfirm={go} confirmAgainLabel={`再点一次确认${action}`} doneLabel={`已${action}`}>
            {voidOnly ? '按住作废' : '按住退款'}
          </HoldButton>
        </>
      }
    >
      <p className={css.p}>{giftRefundSummary(list)}</p>
      {voidOnly ? (
        <p className={css.warn}>这些兑换码还没扣款，作废不退款。兑换码会立即失效，已收到的买家也不能再兑换。作废后无法恢复。</p>
      ) : (
        <p className={css.p}>退回 <b>{formatMoney(sum)}</b> 到你的余额（生成时付的钱原数退回）。退款后兑换码立即失效。</p>
      )}
      {error && (
        <p className={css.error} role="alert">
          {error}
        </p>
      )}
    </Sheet>
  )
}
