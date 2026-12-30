import { useState, type Dispatch, type SetStateAction } from 'react'
import { cn } from '@/lib/utils'
import { isApiError } from '../../../core/api-error'
import { failureText } from '../../../core/error-ref'
import { formatMoney } from '../../../core/format'
import { Input, QueryView } from '../../../ui'
import { usePageHead } from '../../head'
import { useBalance, useSiteTimeZone } from '../../queries'
import { Btn, Num, Sheet } from '../../kit'
import { priceFor, usePlans } from '../common/catalog'
import { Callout, ChoiceList } from '../common/Flow'
import { useHoldings } from '../common/holdings'
import { AddToApp } from '../common/ImportSheet'
import { endsIntent, useIntentKey } from '../common/intent'
import { SHEET_END } from '../common/PayMethodPicker'
import { day as dayIn, gb, heldSubs, makeNaming, money, type Naming } from '../common/purchase'
import { ResultView, type ResultInfo } from '../common/Result'
import { UpdateHelpLink } from '../common/UpdateHelp'
import type { Subscription } from '../common/subscriptions'
import { shortDate } from '../common/traffic'
import { LIST, ListTitle, ROW, RowContent, TEXT_BTN } from '../orders/Parts'
import {
  useGiftPreview,
  useMyGiftCards,
  useRedeemGift,
  type GiftCard,
  type PlacementOption,
  type RedeemResult,
} from './queries'
import {
  giftConditions,
  giftFace,
  giftKind,
  normalizeGiftCode,
  placementBlocked,
  redeemViews,
  redemptionGain,
  selectedView,
  simpleRedeem,
} from './logic'

const ERROR = 'm-0 text-label text-destructive'

/**
 * 兑换卡弹层与结果页：先查卡面，选项与默认值由服务端给；没有默认值时按钮置灰「先选一种用法」。
 */

export type RedeemDone = ResultInfo & { newSub?: Subscription }

export function RedeemSheet({
  open,
  onClose,
  onDone,
}: {
  open: boolean
  onClose: () => void
  onDone: (r: RedeemDone) => void
}) {
  const preview = useGiftPreview()
  const timeZone = useSiteTimeZone()
  const h = useHoldings()
  const plans = usePlans()
  const [code, setCode] = useState('')
  const [error, setError] = useState<string | null>(null)
  // 兑换在 RedeemSheet 这一层：兑换中弹层不能关
  const redeem = useRedeemGift()

  const normalized = normalizeGiftCode(code)
  const card = preview.data && preview.variables === normalized ? preview.data.card : null
  const placement = card?.placement ?? null
  const options = placement?.options ?? []
  const views =
    card
      ? redeemViews(
          {
            card,
            held: h.held,
            naming: h.naming,
            monthPrice: (id) => plans.data?.find((p) => p.id === id) && priceFor(plans.data.find((p) => p.id === id)!, '1m')?.unit_amount,
            timeZone,
          },
          options,
          placement?.default_key ?? '',
        )
      : []

  const title = !card ? '兑换卡' : views.length > 1 ? placement?.question || '这张卡怎么用？' : '兑换这张卡'

  function handleClose() {
    preview.reset()
    setCode('')
    setError(null)
    onClose()
  }

  return (
    <Sheet open={open} onClose={handleClose} title={title} dismissible={!redeem.isPending}>
      {open && (
        <RedeemBody
          code={code}
          setCode={setCode}
          error={error}
          setError={setError}
          preview={preview}
          normalized={normalized}
          card={card}
          views={views}
          redeem={redeem}
          holdings={h}
          onClose={handleClose}
          onDone={onDone}
        />
      )}
    </Sheet>
  )
}

function RedeemBody({
  code,
  setCode,
  error,
  setError,
  preview,
  normalized,
  card,
  views,
  redeem,
  holdings: h,
  onClose,
  onDone,
}: {
  code: string
  setCode: Dispatch<SetStateAction<string>>
  error: string | null
  setError: Dispatch<SetStateAction<string | null>>
  preview: ReturnType<typeof useGiftPreview>
  normalized: string
  card: GiftCard | null
  views: ReturnType<typeof redeemViews>
  redeem: ReturnType<typeof useRedeemGift>
  holdings: ReturnType<typeof useHoldings>
  onClose: () => void
  onDone: (r: RedeemDone) => void
}) {
  const balance = useBalance()
  const timeZone = useSiteTimeZone()
  const intentKey = useIntentKey()
  const redeemed = useMyGiftCards().data ?? []
  const [picked, setPicked] = useState<string | null>(null)
  const [panelError, setPanelError] = useState<string | null>(null)
  // 带条件的卡被服务端按条件拒了（不满足新用户 / 付费用户、次数用完）：再点也一样，主按钮灰掉，原因留在下面
  const [refused, setRefused] = useState(false)

  const placement = card?.placement ?? null
  const options = placement?.options ?? []
  const selected = selectedView(views, picked, placement?.default_key ?? '')
  const blocked = placement !== null && options.length === 0 && card ? placementBlocked(card) : false
  const simple = card && (placement === null || options.length === 0) ? simpleRedeem(card) : null
  const chosen = simple ?? selected
  const conditions = card ? giftConditions(card) : []

  function lookup() {
    if (normalized.length < 8) return setError('先输入完整的卡号')
    setError(null)
    preview.mutate(normalized, { onError: (e) => setError(failureText(e, '没找到这张卡，检查一下有没有输错。')) })
  }

  function toHistory() {
    onClose()
    requestAnimationFrame(() => document.getElementById('gift-history')?.scrollIntoView({ block: 'start' }))
  }

  function backToStep1() {
    preview.reset()
    setPicked(null)
    setPanelError(null)
    setRefused(false)
  }

  function go() {
    if (!card) return
    const option = options.find((o) => o.key === selected?.key)
    const body = { code: normalized, ...(option ? { choice: { kind: option.kind, ...(option.subscription_id ? { subscription_id: option.subscription_id } : {}) } } : {}) }
    const before = new Set(h.held.map((s) => s.id))
    setPanelError(null)
    redeem.mutate(
      { body, key: intentKey.keyFor(body) },
      {
        onSuccess: async (r) => {
          intentKey.reset()
          const [subs, links] = await Promise.all([h.subs.refetch(), h.links.refetch()])
          const fresh = heldSubs(subs.data ?? [])
          const bal = (await balance.refetch()).data?.balance ?? null
          onDone(redeemResult(card, option, r, fresh, before, makeNaming(fresh, links.data), bal, timeZone))
        },
        onError: (e) => {
          if (endsIntent(e)) intentKey.reset()
          setPanelError(failureText(e, '没兑换成，请稍后再试'))
          // 前端拿不全付费记录、判不了条件满不满足；服务端按条件拒了才知道（Go 回 422、不带 fields）
          if (conditions.length > 0 && isApiError(e, 'validation_failed') && Object.keys(e.fields).length === 0) setRefused(true)
        },
      },
    )
  }

  if (!card) {
    return (
      <div data-slot="redeem" className={cn('flex flex-col gap-4 text-foreground', SHEET_END)}>
        <Input
          id="code-input"
          aria-label="卡号"
          mono
          autoComplete="off"
          autoFocus
          placeholder="卡上的一串字母和数字"
          className="uppercase"
          value={code}
          onChange={(e) => {
            setCode(e.target.value)
            setError(null)
          }}
          onKeyDown={(e) => e.key === 'Enter' && lookup()}
        />
        {/* 一直留着一行的位置：查不到卡时说明写在这里，弹层不变高；没有报错时只是占位，不算提醒 */}
        <p className={cn(ERROR, '-my-2 min-h-[1lh]')} role={error ? 'alert' : undefined}>
          {error}
        </p>
        <Btn tone="hot" full busy={preview.isPending} disabled={!normalized} onClick={lookup}>
          兑换
        </Btn>
        {redeemed.length > 0 && (
          <button type="button" className={cn(TEXT_BTN, 'self-center')} onClick={toHistory}>
            兑换过的卡
          </button>
        )}
      </div>
    )
  }

  return (
    <div data-slot="redeem" className={cn('flex animate-enter flex-col gap-4 text-foreground', SHEET_END)}>
      <div className="rounded-2xl border border-brand-line bg-brand-soft p-5">
        <div className="text-label text-brand">{giftKind(card)}</div>
        <h3 className="m-0 mt-1 text-title wrap-anywhere">{giftFace(card)}</h3>
        <Num className="mt-3 block text-label text-muted-foreground">{normalized}</Num>
        {conditions.length > 0 && (
          <ul aria-label="使用条件" className="m-0 mt-3 list-none space-y-1 border-t border-brand-line p-0 pt-3 text-label text-foreground">
            {conditions.map((c) => (
              <li key={c}>{c}</li>
            ))}
          </ul>
        )}
      </div>
      {blocked ? (
        <p className={ERROR}>现在没有在用的套餐，这张卡暂时用不了。先续费再来兑换，卡不会过期。</p>
      ) : (
        <>
          {views.length > 1 && (
            <ChoiceList
              label="怎么用这张卡"
              selected={selected?.key ?? null}
              onSelect={setPicked}
              items={views.map((v) => ({ key: v.key, label: v.label, desc: v.desc, badge: v.badge }))}
            />
          )}
          {chosen && <Callout id="redeem-sentence">{chosen.sentence}</Callout>}
          <Btn tone="hot" full busy={redeem.isPending} disabled={!chosen || refused} onClick={go} id="btn-redeem-go">
            {refused ? '这张卡你用不了' : chosen ? chosen.verb : '先选一种用法'}
          </Btn>
        </>
      )}
      {panelError && (
        <p className={ERROR} role="alert">
          {panelError}
        </p>
      )}
      {!redeem.isPending && (
        <button type="button" className={cn(TEXT_BTN, 'self-center')} onClick={backToStep1}>
          换一张卡
        </button>
      )}
    </div>
  )
}

export function RedeemResult({ info }: { info: RedeemDone }) {
  const h = useHoldings()
  usePageHead('完成', '/wallet')
  const sub = info.newSub ? (h.held.find((s) => s.id === info.newSub!.id) ?? info.newSub) : undefined
  const next = sub ? <AddToApp sub={sub} url={h.urlOf(sub.id)} naming={h.naming} title="添加到 App 就能用了" /> : info.next
  return <ResultView info={{ ...info, next }} />
}

/** 兑换过的卡：一张都没有时整块不画 */
export function GiftHistory() {
  const mine = useMyGiftCards()
  const timeZone = useSiteTimeZone()
  if (mine.isPending || mine.data?.length === 0) return null
  return (
    <section id="gift-history" aria-label="兑换过的卡">
      <ListTitle>兑换过的卡</ListTitle>
      <QueryView query={mine} empty={null}>
        {(rows) => (
          <div className={LIST}>
            {rows.map((r, i) => (
              <div key={`${r.redeemed_at}-${i}`} className={ROW}>
                <RowContent icon="card" title={redemptionGain(r)} sub={`${shortDate(r.redeemed_at, timeZone)} · ${r.code_hint}`} />
              </div>
            ))}
          </div>
        )}
      </QueryView>
    </section>
  )
}

/** 兑换好了：按选定的用法写，不用服务端 summary（那里的话术带「订阅」等词） */
function redeemResult(
  card: GiftCard,
  o: PlacementOption | undefined,
  r: RedeemResult,
  fresh: readonly Subscription[],
  before: ReadonlySet<string>,
  naming: Naming,
  balance: number | null,
  timeZone: string | undefined,
): RedeemDone {
  const day = (at: string) => dayIn(at, new Date(), timeZone)
  const sub = fresh.find((s) => s.id === o?.subscription_id)
  const who = sub ? naming.who(sub) : '这一份'
  const end = sub?.current_period_end ? day(sub.current_period_end) : o?.new_period_end ? day(o.new_period_end) : ''
  const np = card.plan_name ?? r.plan_granted ?? ''
  const balanceLine = r.balance ? [`余额 +${formatMoney(r.balance)}${balance !== null ? `，现在余额 ${money(balance)}` : ''}（结账时自动先用）`] : []
  const prize = r.prize_label ? [`抽中了「${r.prize_label}」`] : []
  if (o?.kind === 'new') {
    const created = fresh.find((s) => !before.has(s.id))
    const newEnd = o?.new_permanent ? '永久有效' : created?.current_period_end ? day(created.current_period_end) : end
    return {
      title: '新的一份开好了',
      happened: [`${created ? naming.dn(created) : np}，${newEnd}`],
      kept: before.size ? ['原来的照常用，链接没变'] : [],
      changeable: '可以在「我的套餐」里给它起个名字，好分清。',
      newSub: created,
    }
  }
  if (o?.kind === 'change') {
    const credit = o.credit ?? 0
    const changeEnd = o.new_permanent ? '永久有效' : end
    return {
      title: o.expired ? '已恢复使用' : `已换成${np}`,
      next: (
        <>
          <p className="text-body">在 App 里点一次「更新」，就能看到{np}的节点。</p>
          <UpdateHelpLink />
        </>
      ),
      happened: [
        `${naming.multi && sub ? `「${naming.sn(sub)}」` : '你原来的套餐'}现在是${np}，${changeEnd}`,
        ...(credit > 0 ? [`${money(credit)} 已退到余额${balance !== null ? `，现在余额 ${money(balance)}` : ''}（在「钱包」里，可用于续费、买套餐）`] : []),
      ],
      kept: ['链接没变'],
    }
  }
  if (o?.kind === 'stack') {
    const stackEnd = o.new_permanent ? '永久有效' : end
    return {
      title: '已叠加',
      happened: [`${who}总流量加上了${o.new_permanent ? '，永久有效' : stackEnd ? `，用到 ${stackEnd}` : ''}`, ...balanceLine],
      kept: ['链接没变，设备不用重新添加'],
    }
  }
  if (o?.kind === 'renew' || o?.kind === 'extend_days') {
    const renewEnd = o.new_permanent ? '永久有效' : end
    return {
      title: '兑换好了',
      happened: [
        ...prize,
        `${who}${o.new_permanent ? '永久有效' : `用到 ${renewEnd}`}${o.period_end && !o.new_permanent ? `（原来 ${day(o.period_end)}）` : ''}`,
        ...balanceLine,
      ],
      kept: ['链接没变，设备不用重新添加'],
    }
  }
  if (o?.kind === 'reset_traffic') {
    return {
      title: '流量已清零重算',
      happened: [...prize, `${who}本期又有 ${gb(o.traffic_cap ?? 0)} 能用`, ...balanceLine],
      kept: ['链接没变', ...(end ? [`到期日不变（${end}）`] : [])],
    }
  }
  if (o?.kind === 'add_traffic' || r.traffic_bytes) {
    return {
      title: `已加 ${gb(r.traffic_bytes ?? 0)}`,
      happened: [
        ...prize,
        sub
          ? `${gb(r.traffic_bytes ?? 0)} 加到了${who}${sub.plan_kind === 'one_time' ? '的总流量上' : '本期的流量上，只在本期有效'}`
          : `本期流量 +${gb(r.traffic_bytes ?? 0)}`,
        ...balanceLine,
      ],
      kept: sub ? ['链接没变，不用重新添加'] : [],
    }
  }
  return { title: '兑换好了', happened: [...prize, ...(balanceLine.length ? balanceLine : ['已经生效'])], kept: [] }
}
