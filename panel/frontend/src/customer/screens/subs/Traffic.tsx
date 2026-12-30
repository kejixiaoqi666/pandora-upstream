import { href } from '../../../core/router'
import { Empty } from '../../../ui'
import { usePageHead } from '../../head'
import { useSiteTimeZone } from '../../queries'
import { Btn, Hero, Meta, Row, Rows } from '../../kit'
import { LoadError } from '../common/Blocks'
import { gb, planTraffic, usePlans } from '../common/catalog'
import { useHoldings } from '../common/holdings'
import { day, money } from '../common/purchase'
import { tierOf, useQuote } from '../common/quote'
import { isLive, type Subscription } from '../common/subscriptions'
import { boostRow, trafficPace } from '../common/card-text'
import { MeterSkeleton } from './Loading'
import { TrafficMeter } from './Meter'
import { ResetOffer } from './ResetOffer'
import { ReportNotice } from '../../../shell/ReportNotice'

/**
 * 流量不够：剩余用量、付费重置、加油包、换更大套餐（金额来自报价接口）。
 */
export function Traffic({ id }: { id: string }) {
  usePageHead('流量不够', '/subs')
  const h = useHoldings()
  if (h.subs.isPending) return <MeterSkeleton />
  if (h.subs.isError) return <LoadError error={h.subs.error} onRetry={() => void h.subs.refetch()} what="套餐" />
  const sub = h.held.find((s) => s.id === id)
  if (!sub || !isLive(sub)) {
    return (
      <>
        <ReportNotice kind="subs.not_live" />
        <Empty
          title="这一份现在不在用"
          description="重置流量、换更大的套餐都要在一份在用的套餐上办。已过期的先续费，就能接着用。"
          action={
            <Btn href={href('/subs')} tone="soft">
              回到我的套餐
            </Btn>
          }
        />
      </>
    )
  }
  return <TrafficBody sub={sub} naming={h.naming} />
}

function TrafficBody({ sub, naming }: { sub: Subscription; naming: ReturnType<typeof useHoldings>['naming'] }) {
  const timeZone = useSiteTimeZone()
  const boost = boostRow(sub)
  // 下一期从流量清零那天起（next_reset_at）：提前续过费的，那天自动开新一期；最后一期要续上才有
  const nextCycle = sub.next_reset_at
    ? sub.current_period_end && new Date(sub.next_reset_at) < new Date(sub.current_period_end)
      ? `${day(sub.next_reset_at, undefined, timeZone)}起`
      : `${day(sub.next_reset_at, undefined, timeZone)}续上后`
    : null
  return (
    <div data-slot="traffic" className="flex w-full flex-col gap-4">
      <Hero>
        {naming.multi && <Meta>{naming.dn(sub)}</Meta>}
        {/* 没有名字那行时去掉流量块自带的上边距 */}
        <div className={naming.multi ? undefined : '-mt-6'}>
          <TrafficMeter sub={sub} pace={trafficPace(sub)} />
        </div>
        {sub.plan_kind === 'subscription' && nextCycle && sub.traffic_limit !== null && (
          <Meta>
            {nextCycle}又有 {gb(sub.traffic_limit)}
          </Meta>
        )}
      </Hero>
      <Rows className="empty:hidden">
        <ResetOffer sub={sub} />
        {boost && <Row icon="plus" title={boost.title} sub={boost.sub} value={boost.price} valueTone="num" href={href('/checkout', { boost: sub.id })} />}
        <BiggerPlan sub={sub} />
      </Rows>
    </div>
  )
}

/** 同类型套餐里流量更多的最小一档 */
function BiggerPlan({ sub }: { sub: Subscription }) {
  const plans = usePlans()
  const quote = useQuote(sub.changeable ? { action: 'change', subscription_id: sub.id } : null)
  const mine = sub.traffic_limit
  if (mine === null || !plans.data || !quote.data) return null
  const bigger = [...new Set(quote.data.quotes.map((q) => q.plan_id))]
    .map((planId) => ({ row: tierOf(quote.data!.quotes, sub, (q) => q.plan_id === planId)!, plan: plans.data!.find((p) => p.id === planId) }))
    .filter((x) => x.plan && x.plan.kind === sub.plan_kind)
    .map((x) => ({ ...x, limit: x.plan!.traffic_bytes }))
    .filter((x) => x.limit === null || (x.limit ?? 0) > mine)
    .sort((a, b) => (a.limit ?? Number.MAX_SAFE_INTEGER) - (b.limit ?? Number.MAX_SAFE_INTEGER))[0]
  if (!bigger?.plan) return null
  const pay = bigger.row.total > 0 ? `今天付 ${money(bigger.row.total)}` : '今天不用付'
  return (
    <Row
      icon="swap"
      title={`换成${bigger.plan.name}`}
      sub={`总是不够用？${planTraffic(bigger.plan)}，${pay}`}
      href={href('/checkout', { change: sub.id, plan: bigger.plan.id })}
    />
  )
}
