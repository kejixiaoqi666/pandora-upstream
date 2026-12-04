import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { formatMoney } from '../../../core/format'
import { Segmented, Skeleton, useToast } from '../../../ui'
import { useApi } from '../../../shell/runtime'
import { Btn, Meta, Num, Sheet } from '../../kit'
import { LoadError } from '../common/Blocks'
import { copyText } from '../common/clients'
import { fetchResellerItems, useEnsureAccounts, useResellerStats, type ListFilter } from './api'
import { STATE_TEXT, usableLinks } from './model'
import type { ResellerStats, StatsTotals } from './schemas'
import css from './Reseller.module.css'

// 分销中心的统计、挂靠账号补建提示、全部链接弹层（用户 12-04 要）

type Period = 'today' | 'week' | 'month' | 'all'
const PERIODS: readonly { value: Period; label: string }[] = [
  { value: 'today', label: '今天' },
  { value: 'week', label: '近 7 天' },
  { value: 'month', label: '本月' },
  { value: 'all', label: '累计' },
]

/** 统计卡：选时间段看开通、续费份数与花费、退回；下面是近 30 天每天花费的柱子 */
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

function Figures({ t }: { t: StatsTotals }) {
  return (
    <dl className={css.figures}>
      <div>
        <dt>新开</dt>
        <dd>
          <Num>{t.opened}</Num> 份
        </dd>
      </div>
      <div>
        <dt>续费</dt>
        <dd>
          <Num>{t.renewed}</Num> 份
        </dd>
      </div>
      <div>
        <dt>花费</dt>
        <dd>
          <Num>{formatMoney(t.spent)}</Num>
        </dd>
      </div>
      <div>
        <dt>销毁退回</dt>
        <dd>
          <Num>{formatMoney(t.refunded)}</Num>
        </dd>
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
            title={`${md(d.date)}：新开 ${d.opened} 份，续费 ${d.renewed} 份，花费 ${formatMoney(d.spent)}${d.refunded > 0 ? `，退回 ${formatMoney(d.refunded)}` : ''}`}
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
        有 <b>{unlinked}</b> 份订阅还没有客户账号。每份配一个账号：账号是「你的邮箱名-编号」，密码和账号一样，邀请人是你；订阅仍在你名下，扣款、续费、退款都不变。
      </p>
      {active && (
        <Btn size="sm" busy={busy} onClick={() => void run()}>
          生成账号
        </Btn>
      )}
    </div>
  )
}

/** 全部链接弹层：当前筛选下的每一份连同账号、链接全部列出，可逐条复制或一次复制全部 */
export function AllLinksSheet({ filter, open, onClose }: { filter: Omit<ListFilter, 'offset'>; open: boolean; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const items = useQuery({
    queryKey: ['customer', 'reseller', 'all-links', filter],
    queryFn: () => fetchResellerItems(api, filter),
    enabled: open,
    staleTime: 0,
    gcTime: 0,
  })
  const list = items.data ?? []
  const links = usableLinks(list)

  async function copy(text: string, what: string) {
    if (await copyText(text)) toast(`${what}已复制`)
    else toast('复制失败，请手动选中复制', 'danger')
  }

  return (
    <Sheet
      open={open}
      onClose={onClose}
      title={filter.state || filter.q ? '当前筛选的全部链接' : '全部链接'}
      size={640}
      footerStart={items.data ? <Meta size="sm">共 {list.length} 份，能用的链接 {links.length} 条</Meta> : undefined}
      actions={
        <Btn tone="hot" disabled={links.length === 0} onClick={() => void copy(links.join('\n'), `${links.length} 条链接`)}>
          复制全部链接
        </Btn>
      }
    >
      {items.isError ? (
        <LoadError error={items.error} what="链接" onRetry={() => void items.refetch()} />
      ) : items.isPending ? (
        <Skeleton height={200} />
      ) : list.length === 0 ? (
        <Meta>没有订阅。</Meta>
      ) : (
        <ol className={css.linkList}>
          {list.map((i) => (
            <li key={i.id}>
              <div className={css.linkHead}>
                <b>{i.label || i.plan_name}</b>
                <span className={css.plan}>{STATE_TEXT[i.state]}</span>
                {i.account_email && (
                  <button type="button" className={css.textBtn} onClick={() => void copy(i.account_email, '账号')}>
                    {i.account_email}
                  </button>
                )}
              </div>
              {i.link ? (
                <div className={css.linkRow}>
                  <code className={css.linkFull}>{i.link}</code>
                  <Btn size="sm" tone="soft" onClick={() => void copy(i.link, '链接')} aria-label={`复制「${i.label || i.plan_name}」的链接`}>
                    复制
                  </Btn>
                </div>
              ) : (
                <Meta size="sm">没有可用链接</Meta>
              )}
            </li>
          ))}
        </ol>
      )}
    </Sheet>
  )
}
