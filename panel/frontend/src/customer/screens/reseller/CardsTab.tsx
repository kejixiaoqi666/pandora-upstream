// 分销中心「礼品卡」标签：批量开卡（扣余额，按自己的折扣）→ 卡密只在开完与「复制未兑换卡密」时现取；
// 卡列表（打码的卡密、对应订阅的状态，详情、重置链接、销毁沿用订阅那一套）；开卡记录（每批张数、单价、扣款、已兑换）。
// 礼品卡没有续费：一张卡就是一份独立订阅。

import { useState } from 'react'
import { saveFile } from '../../../core/download'
import { copyText } from '../../../core/clipboard'
import { formatMoney } from '../../../core/format'
import { Empty, FilterTabs, Input, Pager, Select, Skeleton, Tag, useToast, type FilterTabItem } from '../../../ui'
import { useApi } from '../../../shell/runtime'
import { Btn, Meta, Num, Sheet } from '../../kit'
import type { ResellerMe } from '../../queries'
import { LoadError } from '../common/Blocks'
import { usePlans } from '../common/catalog'
import { endsIntent, useIntentKey } from '../common/intent'
import { periodLabel } from '../common/purchase'
import { formatDate } from '../common/traffic'
import { DetailSheet } from './Detail'
import { DestroyConfirm, RotateSheet } from './ItemSheets'
import { BATCH_MAX, exportName, parseCardCount, remainText, resellerUnitPrice, STATE_TEXT, trafficText } from './logic'
import { CARD_PAGE, fetchCardCodes, useCardBatches, useCards, useOpenCards, type CardFilter } from './queries'
import type { ResellerCard, ResellerItem } from './schemas'
import css from './Reseller.module.css'
import pick from './OpenSheets.module.css'

type View = 'cards' | 'batches'

export function CardsTab({ me }: { me: ResellerMe }) {
  const active = me.status === 'active'
  const canSell = active && me.enabled
  const [view, setView] = useState<View>('cards')
  const [opening, setOpening] = useState(false)
  const [fresh, setFresh] = useState<string[] | null>(null)

  return (
    <>
      <div className={css.cardsBar}>
        <FilterTabs
          label="礼品卡"
          value={view}
          onChange={setView}
          items={[
            { value: 'cards', label: '卡' },
            { value: 'batches', label: '开卡记录' },
          ]}
        />
        <Btn tone="hot" size="sm" disabled={!canSell} onClick={() => setOpening(true)}>
          批量开卡
        </Btn>
      </div>
      {view === 'cards' ? <CardList active={active} /> : <BatchList onCodes={setFresh} />}
      <OpenCardsSheet open={opening} onClose={() => setOpening(false)} me={me} onOpened={setFresh} />
      <CodesSheet codes={fresh} onClose={() => setFresh(null)} />
    </>
  )
}

// ---------------------------------------------------------------------------
// 卡列表
// ---------------------------------------------------------------------------
function CardList({ active }: { active: boolean }) {
  const [filter, setFilter] = useState<CardFilter>('')
  const [offset, setOffset] = useState(0)
  const [detail, setDetail] = useState<ResellerItem | null>(null)
  const [rotating, setRotating] = useState<ResellerItem | null>(null)
  const [destroying, setDestroying] = useState<ResellerItem | null>(null)
  const list = useCards(filter, offset)
  const filters: readonly FilterTabItem<CardFilter>[] = [
    { value: '', label: '全部' },
    { value: 'unredeemed', label: '未兑换' },
    { value: 'redeemed', label: '已兑换' },
  ]

  return (
    <>
      <div className={css.cardsFilter}>
        <FilterTabs
          label="兑换状态"
          value={filter}
          onChange={(f) => {
            setFilter(f)
            setOffset(0)
          }}
          items={filters}
        />
      </div>
      {list.isError ? (
        <LoadError error={list.error} what="礼品卡" onRetry={() => void list.refetch()} />
      ) : list.isPending ? (
        <Skeleton height={240} radius="var(--radius-lg)" />
      ) : list.data.items.length === 0 ? (
        <Empty title={filter === '' ? '还没有开过礼品卡' : '没有符合条件的卡'} />
      ) : (
        <>
          <ul className={css.cardRows} aria-label="礼品卡">
            {list.data.items.map((card) => (
              <CardRow
                key={card.id}
                card={card}
                active={active}
                onDetail={setDetail}
                onRotate={setRotating}
                onDestroy={setDestroying}
              />
            ))}
          </ul>
          <Pager total={list.data.total} limit={CARD_PAGE} offset={offset} onChange={setOffset} />
        </>
      )}
      <DetailSheet item={detail} active={active} onClose={() => setDetail(null)} />
      <RotateSheet item={rotating} onClose={() => setRotating(null)} />
      <DestroyConfirm item={destroying} onClose={() => setDestroying(null)} />
    </>
  )
}

function CardRow({
  card,
  active,
  onDetail,
  onRotate,
  onDestroy,
}: {
  card: ResellerCard
  active: boolean
  onDetail: (it: ResellerItem) => void
  onRotate: (it: ResellerItem) => void
  onDestroy: (it: ResellerItem) => void
}) {
  const sub = card.subscription
  const ended = !sub || sub.state === 'ended'
  return (
    <li>
      <span className={css.cardMain}>
        <span className={css.mono}>{card.code}</span>
        <Meta size="sm">
          {sub ? sub.plan_name : '—'}
          {' · '}
          {card.redeemed_at ? `兑换于 ${formatDate(card.redeemed_at)}` : `开于 ${formatDate(card.created_at)}`}
          {sub && card.redeemed_at && !ended && ` · ${trafficText(sub)} · ${remainText(sub)}`}
        </Meta>
      </span>
      <Tag tone={!ended && !card.redeemed_at ? 'warn' : 'neutral'}>{!sub || sub.state === 'ended' ? STATE_TEXT.ended : card.redeemed_at ? STATE_TEXT[sub.state] : '未兑换'}</Tag>
      {sub && (
        <span className={css.rowActs}>
          <Btn size="sm" tone="soft" onClick={() => onDetail(sub)}>
            详情
          </Btn>
          {active && !ended && card.redeemed_at && (
            <Btn size="sm" tone="soft" onClick={() => onRotate(sub)}>
              重置链接
            </Btn>
          )}
          {active && !ended && (
            <Btn size="sm" tone="text" onClick={() => onDestroy(sub)}>
              销毁
            </Btn>
          )}
        </span>
      )}
    </li>
  )
}

// ---------------------------------------------------------------------------
// 开卡记录：每批一行，可再取这批还没兑换的卡密
// ---------------------------------------------------------------------------
function BatchList({ onCodes }: { onCodes: (codes: string[]) => void }) {
  const api = useApi()
  const toast = useToast()
  const plans = usePlans()
  const [offset, setOffset] = useState(0)
  const [loading, setLoading] = useState<string | null>(null)
  const batches = useCardBatches(offset)
  const planName = (id: string) => plans.data?.find((p) => p.id === id)?.name ?? '套餐'

  async function codesOf(batchId: string) {
    setLoading(batchId)
    try {
      const got = await fetchCardCodes(api, batchId)
      if (got.codes.length === 0) toast('这批的卡都兑换了')
      else onCodes(got.codes)
    } catch (e) {
      toast((e as Error).message || '没取到卡密，请稍后再试')
    } finally {
      setLoading(null)
    }
  }

  if (batches.isError) return <LoadError error={batches.error} what="开卡记录" onRetry={() => void batches.refetch()} />
  if (batches.isPending) return <Skeleton height={200} radius="var(--radius-lg)" />
  if (batches.data.items.length === 0) return <Empty title="还没有开卡记录" />
  return (
    <>
      <ul className={css.cardRows} aria-label="开卡记录">
        {batches.data.items.map((b) => (
          <li key={b.batch_id}>
            <span className={css.cardMain}>
              <b>
                {planName(b.plan_id)} × <Num>{b.count}</Num>
              </b>
              <Meta size="sm">
                {formatDate(b.created_at)} · 单价 {formatMoney(b.unit_price)} · 扣 {formatMoney(b.unit_price * b.count)} · 已兑换 {b.redeemed} / {b.count}
              </Meta>
            </span>
            {b.redeemed < b.count && (
              <Btn size="sm" tone="soft" busy={loading === b.batch_id} onClick={() => void codesOf(b.batch_id)}>
                取未兑换卡密
              </Btn>
            )}
          </li>
        ))}
      </ul>
      <Pager total={batches.data.total} limit={CARD_PAGE} offset={offset} onChange={setOffset} />
    </>
  )
}

// ---------------------------------------------------------------------------
// 批量开卡：选套餐、时长、张数；开完立刻取这批卡密给复制、下载
// ---------------------------------------------------------------------------
function OpenCardsSheet({ open, onClose, me, onOpened }: { open: boolean; onClose: () => void; me: ResellerMe; onOpened: (codes: string[]) => void }) {
  const api = useApi()
  const toast = useToast()
  const plans = usePlans()
  const mutation = useOpenCards()
  const key = useIntentKey()
  const [planId, setPlanId] = useState('')
  const [priceId, setPriceId] = useState('')
  const [count, setCount] = useState('10')
  const [errors, setErrors] = useState<{ plan?: string; price?: string; count?: string; form?: string }>({})
  const openable = (plans.data ?? []).filter((p) => p.allow_new_purchase && p.prices.length > 0)
  const plan = openable.find((p) => p.id === planId)
  const price = plan?.prices.find((pr) => pr.id === priceId)
  const parsed = parseCardCount(count)
  const unit = price ? resellerUnitPrice(price.unit_amount, me.discount_bp) : null
  const sum = unit !== null && 'count' in parsed ? unit * parsed.count : null

  function pickPlan(id: string) {
    const next = openable.find((p) => p.id === id)
    setPlanId(id)
    setPriceId(next?.prices.length === 1 ? next.prices[0]!.id : '')
    setErrors({})
  }

  function close() {
    setErrors({})
    onClose()
  }

  function submit() {
    if (!plan) return setErrors({ plan: '先选套餐' })
    if (!price) return setErrors({ price: '再选时长' })
    if ('error' in parsed) return setErrors({ count: parsed.error })
    setErrors({})
    const body = { plan_id: plan.id, price_id: price.id, count: parsed.count }
    mutation.mutate(
      { body, key: key.keyFor(body) },
      {
        onSuccess: (r) => {
          key.reset()
          close()
          void fetchCardCodes(api, r.batch_id).then(
            (got) => onOpened(got.codes),
            () => toast('卡已开好，卡密到「开卡记录」里取'),
          )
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
      title="批量开卡"
      size={480}
      dismissible={!mutation.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={close}>
            再想想
          </Btn>
          <Btn tone="hot" busy={mutation.isPending} onClick={submit}>
            {sum !== null ? `开卡，扣 ${formatMoney(sum)}` : '开卡'}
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
          <fieldset className={pick.period}>
            <legend>时长</legend>
            <div className={pick.tiers}>
              {plan.prices.map((pr) => (
                <label key={pr.id} className={pick.tier}>
                  <input type="radio" name="reseller-card-price" checked={priceId === pr.id} onChange={() => setPriceId(pr.id)} />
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
        <Input label="开几张" inputMode="numeric" hint={`一次最多 ${BATCH_MAX} 张，每天最多 ${me.daily_limit} 份`} value={count} onChange={(e) => setCount(e.target.value)} error={errors.count} />
        <Meta size="sm">
          余额 <b>{formatMoney(me.balance)}</b> · 一张卡一份独立订阅，客户兑换后第一次使用才开始计时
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

/** 卡密：复制全部、下载 TXT（一行一个） */
function CodesSheet({ codes, onClose }: { codes: string[] | null; onClose: () => void }) {
  const toast = useToast()
  const text = (codes ?? []).join('\n')
  return (
    <Sheet
      open={codes !== null}
      onClose={onClose}
      title={`卡密 · ${codes?.length ?? 0} 张`}
      size={480}
      actions={
        <>
          <Btn tone="soft" onClick={() => saveFile(new Blob([text + '\n'], { type: 'text/plain;charset=utf-8' }), exportName(new Date(), '礼品卡.txt'))}>
            下载 TXT
          </Btn>
          <Btn
            onClick={() =>
              void copyText(text).then((ok) => {
                toast(ok ? `已复制 ${codes?.length ?? 0} 张` : '复制失败，请下载 TXT')
              })
            }
          >
            复制全部
          </Btn>
        </>
      }
    >
      <Meta size="sm">没兑换的卡密之后也能在「开卡记录」里再取；客户凭卡密在兑换站兑换。</Meta>
      <pre className={css.codes}>{text}</pre>
    </Sheet>
  )
}
