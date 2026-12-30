import { href, useHashLocation } from '../../../core/router'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { Empty } from '../../../ui'
import { usePageHead } from '../../head'
import { LoadError } from '../common/Blocks'
import { devicesText, headlinePrice, usePlans, type Plan } from '../common/catalog'
import { flowCss } from '../common/Flow'
import { useHoldings } from '../common/holdings'
import { useSiteTimeZone } from '../../queries'
import { OfferAction, OfferGrid, SampleOffers } from '../common/OfferCard'
import { PlanCard } from '../common/PlanCard'
import { addPeriod, day, endAfter } from '../common/purchase'
import type { Subscription } from '../common/subscriptions'
import { deviceTipSub } from './logic'
import css from './Pages.module.css'
import { useSheets } from './sheets'

/** 「买这个」的卡：同款已有时标「你已有一份」，推荐的标「多数人选这个」，按钮下写「新链接 · 今天起到 …」 */
function NewPlanCard({ plan, held }: { plan: Plan; held: readonly Subscription[] }) {
  const timeZone = useSiteTimeZone()
  const holders = held.filter((s) => s.plan_id === plan.id)
  const price = headlinePrice(plan)
  const badge = holders.length
    ? ({ text: `你已有${holders.length > 1 ? ` ${holders.length} 份` : '一份'}`, tone: 'soft' } as const)
    : plan.recommended
      ? ({ text: '多数人选这个', tone: 'solid' } as const)
      : null
  const note =
    price && plan.kind === 'one_time'
      ? price.validity_days === null
        ? '新链接 · 永久有效'
        : (() => {
            const end = endAfter(new Date(), price)
            return end ? `新链接 · 今天起到 ${day(end, undefined, timeZone)}` : '新链接 · 永久有效'
          })()
      : price
        ? `新链接 · 今天起到 ${day(addPeriod(new Date(), price.billing_interval, price.interval_count), undefined, timeZone)}`
        : undefined
  return (
    <PlanCard
      plan={plan}
      badge={badge}
      action={
        // 按钮上只写动作，套餐名进读屏名字（与选购页 planCardView 同一写法）
        <OfferAction href={href('/checkout', { new: plan.id })} primary={plan.recommended} id={`btn-new-${plan.id}`} aria-label={`购买${plan.name}`}>
          购买
        </OfferAction>
      }
      note={note}
    />
  )
}

/**
 * 再买一份（原型 new-pick）：我的套餐底部「再买一份，分开用」进来（带 ?c=<当前选中的那份>）。先说会得到什么，
 * 再提醒「只是自己多一台设备？不用再买」，下面是套餐卡「买这个」。
 */
export function NewPick() {
  usePageHead('再买一份', '/subs')
  const h = useHoldings()
  const plans = usePlans()
  const { actions, sheets } = useSheets(h)
  const { query } = useHashLocation()
  if (h.subs.isPending || plans.isPending)
    return (
      <SkeletonOf label="套餐加载中">
        <SampleOffers />
      </SkeletonOf>
    )
  const failed = h.subs.isError ? h.subs : plans.isError ? plans : null
  if (failed) return <LoadError error={failed.error} onRetry={() => void failed.refetch()} what="套餐" />
  // 说的是用户在我的套餐里正看着的那份（入口带 ?c=）
  const first = deviceTipSub(h.held, query.get('c'))
  const buyable = plans.data!.filter((p) => p.allow_new_purchase)
  return (
    <div className={css.page}>
      <p className={css.lead}>会得到一个新链接，流量和到期都和现在的分开算。</p>
      {first && (
        <div className={flowCss.tip}>
          <b>只是自己多一台设备？不用再买。</b>
          <br />
          {h.naming.multi ? `「${h.naming.dn(first)}」` : `你的${first.plan_name}`}最多 {devicesText(first.device_limit)}同时用，现在 {first.online_devices} 台在用。
          <div>
            <button type="button" className={flowCss.textButton} onClick={() => actions.onImport(first)} id="btn-newpick-import">
              把现在的链接添加到新设备 →
            </button>
          </div>
        </div>
      )}
      {buyable.length === 0 ? (
        <Empty title="暂时没有可买的套餐" description="新套餐上架后会出现在这里。" />
      ) : (
        <OfferGrid>
          {buyable.map((p) => (
            <NewPlanCard key={p.id} plan={p} held={h.held} />
          ))}
        </OfferGrid>
      )}
      {sheets}
    </div>
  )
}
