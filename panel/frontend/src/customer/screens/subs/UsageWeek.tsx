import type { CSSProperties } from 'react'
import { Skeleton } from '../../../ui'
import { LoadError } from '../common/Blocks'
import { gbParts } from '../common/catalog'
import { useSubscriptionUsage } from '../common/subscriptions'
import { usageAmount, weekUsage } from './logic'
import css from './UsageWeek.module.css'

/**
 * 「流量」组第一块：最近 7 天每天用了多少（展示稿 .uc-*）。
 * 数据是按日用量接口，与「节点和每天用量」页同一查询键，缓存共享。
 * 悬停一根柱子在柱顶写当天用量、其余变淡；没悬停时今天那根常显（纯 CSS）。
 */
export function UsageWeek({ subscriptionId }: { subscriptionId: string }) {
  const usage = useSubscriptionUsage(subscriptionId)

  if (usage.isPending) {
    return (
      <div className={css.week} aria-busy="true">
        <Skeleton width={120} height={30} />
        <Skeleton height={96} radius="var(--radius-md)" />
      </div>
    )
  }
  if (usage.isError) {
    return (
      <div className={css.week}>
        <LoadError error={usage.error} onRetry={() => void usage.refetch()} what="用量" />
      </div>
    )
  }

  const week = weekUsage(usage.data.days)
  if (!week) return null
  const total = gbParts(week.total)
  const avg = usageAmount(week.avg)
  const n = week.days.length

  return (
    <div className={css.week}>
      <div className={css.head}>
        <div>
          <span className={css.k}>{n < 7 ? `最近 ${n} 天` : '最近 7 天'}</span>
          <b className={css.total}>
            {week.total > 0 ? total.value : '0'}
            <small>{week.total > 0 ? total.unit.replace('B', '') : 'G'}</small>
          </b>
        </div>
        <div className={css.side}>
          日均<b>{avg}</b>
        </div>
      </div>
      <div
        className={css.chart}
        role="img"
        aria-label={`最近 ${n} 天每天的用量：${week.days.map((d) => `${d.label} ${usageAmount(d.bytes)}`).join('，')}；日均 ${avg}`}
        style={{ '--n': n } as CSSProperties}
      >
        {week.total > 0 && <i className={css.avg} style={{ '--a': week.avgRatio } as CSSProperties} aria-hidden="true" />}
        {week.days.map((d, i) => (
          <div key={d.date} className={d.today ? css.today : css.day} aria-hidden="true">
            <span className={css.bar} style={{ '--h': d.ratio, '--i': i } as CSSProperties}>
              <i />
              <span className={css.v}>{usageAmount(d.bytes)}</span>
            </span>
            <span className={css.l}>{d.label}</span>
          </div>
        ))}
      </div>
    </div>
  )
}
