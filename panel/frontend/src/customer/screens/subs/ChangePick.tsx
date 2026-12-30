import { href } from '../../../core/router'
import type { ReactNode } from 'react'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { Empty } from '../../../ui'
import { usePageHead } from '../../head'
import { useSiteTimeZone } from '../../queries'
import { Btn, Chip, Rows } from '../../kit'
import { LoadError } from '../common/Blocks'
import { devicesText, KIND_NAME, planTraffic, priceFor, usePlans, validityText, type Plan } from '../common/catalog'
import { useHoldings } from '../common/holdings'
import { day, money, moneyShort, perPeriod } from '../common/purchase'
import { tierOf, useQuote, type QuoteRow } from '../common/quote'
import type { Subscription } from '../common/subscriptions'
import { ReportNotice } from '../../../shell/ReportNotice'

/** 换过去要付多少：「今天付 ¥21.00」/「退 ¥9.00 到余额」 */
function changeResult(row: Pick<QuoteRow, 'total' | 'refund'>): string {
  if (row.total > 0) return `今天付 ${money(row.total)}`
  if (row.refund > 0) return `退 ${money(row.refund)} 到余额`
  return '今天不用付'
}

/** 同一档月价比较：比现在贵的标「更大」，便宜的标「更便宜」；只在同类型的按时间套餐之间比 */
function sizeTag(target: Plan, current: Plan | undefined): 'bigger' | 'cheaper' | null {
  if (!current || target.kind !== current.kind || target.kind === 'one_time') return null
  const a = priceFor(target, '1m')?.unit_amount
  const b = priceFor(current, '1m')?.unit_amount
  if (a === undefined || b === undefined || a === b) return null
  return a > b ? 'bigger' : 'cheaper'
}

/**
 * 换个套餐（原型 change-pick）：从卡片进来，已知换的是哪一份。一次报价按套餐展开，
 * 每行写今天付多少、用到哪天，点了去确认页把账算清楚。
 */
export function ChangePick({ id }: { id: string }) {
  usePageHead('换个套餐', '/subs')
  const h = useHoldings()
  const plans = usePlans()
  const sub = h.held.find((s) => s.id === id)
  const quote = useQuote(sub?.changeable ? { action: 'change', subscription_id: sub.id } : null)
  if (h.subs.isPending || plans.isPending) return <OptionsSkeleton />
  const failed = h.subs.isError ? h.subs : plans.isError ? plans : null
  if (failed) return <LoadError error={failed.error} onRetry={() => void failed.refetch()} what="套餐" />
  if (!sub || !sub.changeable)
    return (
      <>
        <ReportNotice kind="subs.cant_change" />
        <Empty
          title="这一份现在不能换套餐"
          description="已经停用的套餐不能换，可以另买一份。"
          action={
            <Btn href={href('/plans')} tone="soft">
              去选购
            </Btn>
          }
        />
      </>
    )
  const current = plans.data!.find((p) => p.id === sub.plan_id)
  const price = sub.renewal_price
  return (
    <div data-slot="change-pick" className="flex w-full flex-col gap-4">
      <p className="m-0 px-1 text-body text-muted-foreground">
        {h.naming.multi && `「${h.naming.dn(sub)}」`}现在是 <b className="font-semibold text-foreground">{sub.plan_name}</b>
        {current && ` · ${planTraffic(current)} · ${devicesText(current.max_devices)}`}
        {price && price.billing_interval !== 'one_time' && ` · ${moneyShort(price.unit_amount)}${perPeriod(price.billing_interval, price.interval_count)}`}
      </p>
      {quote.isPending ? (
        <OptionsSkeleton />
      ) : quote.isError ? (
        <LoadError error={quote.error} onRetry={() => void quote.refetch()} what="价格" />
      ) : quote.data.quotes.length === 0 ? (
        <Empty title="暂时没有能换的套餐" description="可以另买一份，或者到期后再来看看。" />
      ) : (
        <Rows>
          {[...new Set(quote.data.quotes.map((q) => q.plan_id))]
            .filter((planId) => planId !== sub.plan_id)
            .map((planId) => {
              const plan = plans.data!.find((p) => p.id === planId)
              const row = tierOf(quote.data!.quotes, sub, (q) => q.plan_id === planId)
              return plan && row ? <Option key={planId} sub={sub} row={row} plan={plan} current={current} /> : null
            })}
        </Rows>
      )}
      <p className="m-0 px-1 text-label text-muted-foreground">下一步先看账单再确认。换了马上生效，从今天重新起算，链接不变。</p>
    </div>
  )
}

function Option({ sub, row, plan, current }: { sub: Subscription; row: QuoteRow; plan: Plan; current: Plan | undefined }) {
  const timeZone = useSiteTimeZone()
  const tag = sizeTag(plan, current)
  const once = plan.kind === 'one_time'
  const month = once ? undefined : priceFor(plan, '1m')
  const validity = once ? (row.validity_days ?? priceFor(plan, 'once')?.validity_days ?? null) : null
  // 永久的到期日是 100 年后的哨兵日期，不写出来
  const until = (once && validity === null) || !row.period_end ? (once ? validityText(validity) : '') : `用到 ${day(row.period_end, undefined, timeZone)}`
  const price = month ? `${moneyShort(month.unit_amount)}${perPeriod(month.billing_interval, month.interval_count)}` : null
  return (
    <OptionRow
      name={plan.name}
      tag={tag && <Chip className="whitespace-nowrap">{tag === 'bigger' ? '更大' : '更便宜'}</Chip>}
      facts={[once ? KIND_NAME.one_time : null, planTraffic(plan), devicesText(plan.max_devices), price].filter(Boolean).join(' · ')}
      result={changeResult(row)}
      until={until}
      action={
        <Btn size="sm" tone="soft" href={href('/checkout', { change: sub.id, plan: plan.id })} id={`btn-change-${plan.id}`}>
          换成{plan.name}
        </Btn>
      }
    />
  )
}

/**
 * 一行选项。宽屏三列：套餐、今天付多少、按钮；手机上第一行是套餐名和金额，最后一行是用到哪天和按钮。
 * 按钮是这一行的直接子元素（浏览器用例按它找行）
 */
function OptionRow({ name, tag, facts, result, until, action }: { name: string; tag?: ReactNode; facts: string; result: string; until: string; action: ReactNode }) {
  return (
    <div className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-6 gap-y-1 border-t border-border px-4 py-4 first:border-t-0 min-[960px]:grid-cols-[minmax(0,1fr)_auto_auto] min-[960px]:px-6 min-[960px]:*:last:col-start-3 min-[960px]:*:last:row-span-2 min-[960px]:*:last:row-start-1">
      <h2 className="m-0 text-body font-semibold wrap-anywhere">{name}</h2>
      <p className="m-0 text-right text-body font-semibold tabular-nums">{result}</p>
      <p className="m-0 flex items-center gap-2 text-label text-muted-foreground max-[959px]:col-span-2">
        {/* 抵掉 Chip 自带的 4px 左外边距，和套餐名对齐 */}
        {tag && <span className="-ml-1 flex-none">{tag}</span>}
        <span>{facts}</span>
      </p>
      <p className="m-0 text-label text-muted-foreground tabular-nums min-[960px]:text-right">{until}</p>
      {action}
    </div>
  )
}

function OptionsSkeleton() {
  return (
    <SkeletonOf label="可换的套餐加载中" className="w-full">
      <Rows>
        {[0, 1, 2].map((i) => (
          <OptionRow
            key={i}
            name="套餐名称"
            facts="每期 000G · 0 台 · ¥00/月"
            result="今天付 ¥00.00"
            until="用到 1月1日"
            action={
              <Btn size="sm" tone="soft">
                换成套餐名称
              </Btn>
            }
          />
        ))}
      </Rows>
    </SkeletonOf>
  )
}
