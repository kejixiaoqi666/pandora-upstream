import { formatBytes } from '../../../core/format'
import { href } from '../../../core/router'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { Empty } from '../../../ui'
import { LoadError } from '../common/Blocks'
import { useSubscriptionUsage } from '../common/subscriptions'
import { buildUsageBars, bytesParts, projectUsage, type TrafficSummary, type UsageStop } from '../common/traffic'
import css from './UsageCard.module.css'

interface UsageCardProps {
  subscriptionId: string
  /** 主卡算好的流量摘要；没有流量额度时为 null，只画柱不预测 */
  summary: TrafficSummary | null
  resetAt: string | null
  /** 一次性套餐的到期日；永久或订阅套餐为 null（订阅套餐按 resetAt 预测） */
  expiresAt: string | null
  /** 开了付费流量重置才给「流量不够？」链到重置页 */
  resetPrice: number | null
  /** 已到期或本期流量用完：不预测，只说用了多少 */
  stop?: UsageStop | null
}

export function UsageCard({ subscriptionId, summary, resetAt, expiresAt, resetPrice, stop = null }: UsageCardProps) {
  const usage = useSubscriptionUsage(subscriptionId)

  if (usage.isPending) return <UsageSkeleton />
  if (usage.isError) {
    return (
      <section className={css.usage}>
        <h2 className={css.usageName}>本期用量</h2>
        <LoadError error={usage.error} onRetry={() => void usage.refetch()} what="用量" />
      </section>
    )
  }

  const report = usage.data
  const chart = buildUsageBars(report)
  const projection = summary ? projectUsage(summary, report.avg_daily_bytes, resetAt, new Date(), expiresAt, stop) : null
  const dense = chart.bars.length > 40

  return (
    <section className={css.usage}>
      <div className={css.usageHead}>
        <div className={css.usageTitle}>
          <div className={css.usageTitleRow}>
            <span className={css.usageName}>本期用量</span>
            {chart.range && <span className={css.usageRange}>{chart.range}</span>}
          </div>
          {projection && (
            <div className={projection.short ? css.projectionShort : css.projection}>
              {projection.text}
              {projection.short && (resetPrice !== null || stop === 'used_up') && (
                <a className={css.inlineLink} href={href(`/subs/${subscriptionId}/traffic`)}>
                  流量不够？
                </a>
              )}
            </div>
          )}
        </div>
        <dl className={css.usageStats}>
          {(
            [
              ['日均', report.avg_daily_bytes],
              ['今天', report.today_bytes],
            ] as const
          ).map(([label, bytes]) => {
            const [num, unit] = bytesParts(bytes)
            return (
              <div key={label}>
                <dt>{label}</dt>
                <dd>
                  {num}
                  <span> {unit}</span>
                </dd>
              </div>
            )
          })}
        </dl>
      </div>
      {chart.bars.length > 0 ? (
        <div className={css.chart}>
          <div className={dense ? css.barsDense : css.bars} role="img" aria-label={`本期每日用量，${chart.range}，日均 ${formatBytes(report.avg_daily_bytes)}`}>
            {chart.bars.map((b) => (
              <div
                key={b.date}
                className={b.bytes === null ? css.barFuture : b.today ? css.barToday : css.bar}
                style={b.bytes === null ? undefined : { height: `max(4px, ${b.height}%)` }}
                title={b.bytes === null ? `${b.date.slice(5)} · 未到` : `${b.date.slice(5)}${b.today ? '（今天）' : ''} · ${formatBytes(b.bytes)}`}
              />
            ))}
          </div>
          <div className={css.axis}>
            <span>{chart.start}</span>
            <span>{chart.endLabel}</span>
          </div>
        </div>
      ) : (
        <Empty bare title="本期还没有用量记录" description="App 连上节点后，每天的用量会显示在这里。" />
      )}
    </section>
  )
}

export function UsageSkeleton() {
  return (
    <SkeletonOf label="用量加载中">
      <div className={css.usage}>
        <div className={css.usageHead}>
          <div className={css.usageTitle}>
            <span className={css.usageName}>本期用量 01-01 至 01-31</span>
            <span className={css.projection}>按目前的速度，本期预计用到 000 GB，够用。</span>
          </div>
          <dl className={css.usageStats}>
            {['日均', '今天'].map((label) => (
              <div key={label}>
                <dt>{label}</dt>
                <dd>00 GB</dd>
              </div>
            ))}
          </dl>
        </div>
        <svg className="block h-[150px] w-full" />
      </div>
    </SkeletonOf>
  )
}
