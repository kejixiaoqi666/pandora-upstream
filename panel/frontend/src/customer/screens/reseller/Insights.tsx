import { useState } from 'react'
import { formatMoney } from '../../../core/format'
import { Segmented, Skeleton, useToast } from '../../../ui'
import { Btn, Num } from '../../kit'
import { LoadError } from '../common/Blocks'
import { useEnsureAccounts, useResellerStats } from './api'
import { openedNote } from './model'
import type { ResellerStats, StatsTotals } from './schemas'
import css from './Reseller.module.css'

// 分销中心的统计、挂靠账号补建提示（用户 12-04 要）

type Period = 'today' | 'week' | 'month' | 'all'
const PERIODS: readonly { value: Period; label: string }[] = [
  { value: 'today', label: '今天' },
  { value: 'week', label: '近 7 天' },
  { value: 'month', label: '本月' },
  { value: 'all', label: '累计' },
]

/** 统计卡：选时间段看开出、销毁张数与开通扣款、实际花费；下面是近 30 天每天花费的柱子 */
export function StatsPanel() {
  const stats = useResellerStats(true)
  const [period, setPeriod] = useState<Period>('today')
  return (
    <section className={css.statsCard} aria-label="经营统计">
      <div className={css.statsHead}>
        <h2 className={css.statsTitle}>经营统计</h2>
        <Segmented size="sm" label="统计时间段" value={period} onChange={setPeriod} options={PERIODS} />
      </div>
      {stats.isError ? (
        <LoadError error={stats.error} what="统计" onRetry={() => void stats.refetch()} />
      ) : stats.isPending ? (
        <Skeleton height={120} />
      ) : (
        <>
          <Figures t={stats.data[period]} />
          <Bars days={stats.data.days} />
        </>
      )}
    </section>
  )
}

/** 只给计数和花费：开出几张（开了就算，含还没激活和后来销毁的，12-05 分销商把「卖出」误当成卖给客户的数）、销毁几张、开通扣款（开 + 续）、实际花费（扣掉销毁退回）；售价和利润在分销商自己的发卡网 */
function Figures({ t }: { t: StatsTotals }) {
  return (
    <dl className={css.figures}>
      <div>
        <dt>开出</dt>
        <dd>
          <Num>{t.opened}</Num> 张
        </dd>
        <span className={css.figSub}>
          {openedNote(t.renewed)}
        </span>
      </div>
      <div>
        <dt>销毁</dt>
        <dd>
          <Num>{t.destroyed}</Num> 张
        </dd>
      </div>
      <div>
        <dt>开通扣款</dt>
        <dd>
          <Num>{formatMoney(t.spent)}</Num>
        </dd>
        <span className={css.figSub}>开通 + 续费从余额扣的</span>
      </div>
      <div>
        <dt>实际花费</dt>
        <dd>
          <Num>{formatMoney(t.spent - t.refunded)}</Num>
        </dd>
        {t.refunded > 0 && <span className={css.figSub}>已扣掉销毁退回 {formatMoney(t.refunded)}</span>}
      </div>
    </dl>
  )
}

/** 近 30 天每天花费；悬停或长按看当天明细 */
function Bars({ days }: { days: ResellerStats['days'] }) {
  const peak = Math.max(1, ...days.map((d) => d.spent))
  const sum = days.reduce((n, d) => n + d.spent, 0)
  if (days.length === 0) return null
  const md = (date: string) => date.slice(5).replace('-', '/')
  return (
    <figure className={css.bars}>
      <figcaption className={css.barsCap}>
        <span>近 30 天每天花费</span>
        <span>
          合计 <b>{formatMoney(sum)}</b>
        </span>
      </figcaption>
      <div className={css.barsPlot} role="img" aria-label={`近 30 天共花费 ${formatMoney(sum)}`}>
        {days.map((d) => (
          <span
            key={d.date}
            className={css.bar}
            title={`${md(d.date)}：开出 ${d.opened} 张，续费 ${d.renewed} 份，销毁 ${d.destroyed} 张，花费 ${formatMoney(d.spent)}${d.refunded > 0 ? `，退回 ${formatMoney(d.refunded)}` : ''}`}
          >
            <i style={{ height: d.spent > 0 ? `${Math.max(4, (d.spent / peak) * 100)}%` : 0 }} />
          </span>
        ))}
      </div>
      <div className={css.barsAxis}>
        <span>{md(days[0]!.date)}</span>
        <span>今天</span>
      </div>
    </figure>
  )
}

/** 有分销订阅还没挂靠账号时的提示条：一键补建（一次一批，自动接着建到没有剩余） */
export function AccountsBanner({ unlinked, active }: { unlinked: number; active: boolean }) {
  const toast = useToast()
  const ensure = useEnsureAccounts()
  const [busy, setBusy] = useState(false)
  if (unlinked <= 0) return null

  async function run() {
    setBusy(true)
    let created = 0
    try {
      for (;;) {
        const r = await ensure.mutateAsync()
        created += r.created
        if (r.remaining === 0 || r.created === 0) break
      }
      toast(`已生成 ${created} 个客户账号`)
    } catch (e) {
      toast(created > 0 ? `已生成 ${created} 个，剩下的没建成：${(e as Error).message}` : (e as Error).message || '没建成，请稍后再试', 'danger')
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className={css.banner} role="status">
      <p>
        有 <b>{unlinked}</b> 份订阅还没有客户账号。一键给每份配一个（账号「你的邮箱名-编号」，密码随机，在「详情」里看、改）；订阅仍在你名下，扣款、续费、退款不变。
      </p>
      {active && (
        <Btn size="sm" busy={busy} onClick={() => void run()}>
          生成账号
        </Btn>
      )}
    </div>
  )
}
