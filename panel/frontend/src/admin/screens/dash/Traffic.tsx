import { ArrowDown01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { HugeiconsIcon } from '@hugeicons/react'
import { useState, type ReactNode } from 'react'
import { cn } from '@/lib/utils'
import { formatBytes, formatCount, formatRegion } from '../../../core/format'
import { href, type RouteQuery } from '../../../core/router'
import { Flag, Segmented } from '../../../ui'
import { barPct, comparison, periodToQuery, regionTraffic, sharePct, sinceNote, splitDeleted } from '../../traffic/model'
import { PeriodPicker, useTrafficPeriod } from '../../traffic/PeriodPicker'
import { useNodeTraffic, useSiteTraffic, useUserTraffic } from '../../traffic/queries'
import type { NodeTraffic } from '../../traffic/schemas'
import { TrafficChart } from '../../traffic/TrafficChart'
import { ArrowLink, CardEmpty, CardError, Panel, PanelSkeleton } from './parts'
import { formatPercent, percentChange, type Target } from './logic'
import css from './Rank.module.css'

type Who = 'nodes' | 'regions' | 'users' | 'sites'

const WHO_OPTIONS = [
  { value: 'nodes', label: '节点' },
  { value: 'regions', label: '地区' },
  { value: 'users', label: '用户' },
  { value: 'sites', label: '网站' },
] as const

/** 各排行的表头、页脚说明的主语与去处（网站没有对应的列表页） */
const WHO_TEXT: Record<Who, { name: string; value: string; share: string; note: string; link?: { label: string; to: Target } }> = {
  nodes: { name: '节点', value: '流量', share: '占比', note: '节点流量', link: { label: '全部节点', to: { module: 'nodes', tab: 'nodes' } } },
  regions: { name: '地区', value: '流量', share: '占比', note: '节点流量', link: { label: '全部节点', to: { module: 'nodes', tab: 'nodes' } } },
  users: { name: '用户', value: '流量', share: '占比', note: '用户明细', link: { label: '全部用户', to: { module: 'users', tab: 'list' } } },
  sites: { name: '网站', value: '人次', share: '占用户', note: '网站' },
}

interface Row {
  key: string
  name: string
  /** 地区行：名字前画旗，后面跟节点数 */
  region?: { code: string | null; nodes: number }
  /** 已删除的节点合成的那一行：有几个。垫底，不排名次、不画条 */
  deleted?: number
  /** 没有详情页的（已删除的节点、网站）不给链接 */
  path: string | null
  query?: RouteQuery
  value: bigint
  text: string
}

/** 「流量」：左边一段时间的走势，右边同一段时间的节点、地区、用户或网站排行 */
export function Traffic() {
  const [period, setPeriod] = useTrafficPeriod()
  const [who, setWho] = useState<Who>('nodes')
  const nodes = useNodeTraffic(period)
  const compare = useComparison(nodes.isPlaceholderData ? undefined : nodes.data)
  const users = useUserTraffic(period, who === 'users')
  const sites = useSiteTraffic(period, who === 'sites')
  const q = { nodes, regions: nodes, users, sites }[who]
  const text = WHO_TEXT[who]

  const rowsOf: Record<Who, () => Row[] | undefined> = {
    nodes: () => {
      if (!nodes.data) return undefined
      const { live, deleted } = splitDeleted(nodes.data.items)
      const list: Row[] = live.map((n) => ({
        key: n.node_id,
        name: n.display_name ?? n.name,
        path: `/nodes/nodes/${encodeURIComponent(n.node_id)}`,
        // 带着时间段进节点详情，看到的是同一段
        query: periodToQuery(period),
        ...bytes(BigInt(n.total_bytes)),
      }))
      return deleted ? [...list, { key: 'deleted', name: `已删除的 ${deleted.nodes} 个节点`, deleted: deleted.nodes, path: null, ...bytes(deleted.total) }] : list
    },
    regions: () =>
      nodes.data &&
      regionTraffic(nodes.data.items).map((r) => ({
        key: r.code ?? '',
        name: r.code === null ? '没设地区' : formatRegion(r.code),
        region: r,
        path: r.code === null ? null : '/nodes/nodes',
        query: { q: r.code },
        ...bytes(r.total),
      })),
    users: () => users.data?.items.map((u) => ({ key: u.user_id, name: u.email_masked, path: `/users/list/${encodeURIComponent(u.user_id)}`, ...bytes(BigInt(u.total_bytes)) })),
    sites: () => sites.data?.items.map((x) => ({ key: x.site, name: x.site, path: null, value: BigInt(x.users), text: formatCount(x.users) })),
  }
  const rows = rowsOf[who]() ?? null
  const total = who === 'sites' ? BigInt(sites.data?.users ?? 0) : BigInt((who === 'users' ? users : nodes).data?.total_bytes ?? 0)
  const count = { nodes: `${nodes.data?.items.length} 个节点`, regions: `${rows?.length} 个地区`, users: `前 ${rows?.length} 名`, sites: '每人每天计一次' }[who]
  const since = q.data && !q.isPlaceholderData ? sinceNote(q.data) : null
  const notes = [since, who === 'sites' && sites.data?.enabled === false && sites.data.since !== null && '访问留证已关闭，不再更新'].filter(Boolean)

  const head = (
    <div className={css.headerRow}>
      <span>{text.name}</span>
      <span className={css.alignRight}>{text.value}</span>
      <span className={css.alignRight}>{text.share}</span>
    </div>
  )

  return (
    <Panel
      id="dash-traffic"
      title="流量"
      extra={<PeriodPicker value={period} shown={nodes.data} onChange={setPeriod} />}
      footer={
        <>
          <span>{notes.length > 0 && `${text.note}：${notes.join('；')}`}</span>
          <span className="ml-auto">{text.link && <ArrowLink to={text.link.to}>{text.link.label}</ArrowLink>}</span>
        </>
      }
    >
      <div className="grid lg:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
        <TrafficChart query={nodes} period={period} onPeriod={setPeriod} compare={compare} className="px-(--dash-pad) py-(--space-16)" />
        <div className="flex min-w-0 flex-col border-border max-lg:border-t lg:border-l">
          <div className="flex min-h-11 items-center gap-3 px-(--dash-pad) pt-2 pb-1 text-label text-muted-foreground tabular-nums">
            {/* 数量在左、分段选择靠右（xiaobai 12-25）：选择钉在右端，数量的字数变了它也不挪 */}
            <span className="min-w-0 truncate">{rows !== null && rows.length > 0 && count}</span>
            <span className="ml-auto flex-none">
              <Segmented size="sm" label="排行对象" options={WHO_OPTIONS} value={who} onChange={setWho} />
            </span>
          </div>
          {/* 固定表头加 8 行高：换时间段、换排行对象、展开全部时，下面的卡片不挪位 */}
          <div className={css.frame}>
            {rows === null || rows.length === 0 ? head : null}
            {q.isError && !q.data ? (
              <CardError what={who === 'sites' ? '网站排行' : '流量排行'} error={q.error} onRetry={() => void q.refetch()} />
            ) : rows === null ? (
              <PanelSkeleton rows={8} height={20} />
            ) : rows.length > 0 ? (
              <Rank
                key={who}
                rows={rows}
                total={total}
                head={head}
                restText={(n) => ({ nodes: `其余 ${n} 个节点`, regions: `其余 ${n} 个地区`, users: `第 ${TOP + 1}–${TOP + n} 名`, sites: `其余 ${n} 个网站` })[who]}
                // 网站是人次，同一个人会去好几个网站，加起来没有意义
                sumRest={who !== 'sites'}
              />
            ) : sites.data && who === 'sites' && (!sites.data.enabled || sites.data.since === null) ? (
              <SitesEmpty enabled={sites.data.enabled} />
            ) : (
              <p className="px-(--dash-pad) py-(--space-16) text-label text-muted-foreground">{who === 'sites' ? '这段时间没有记录' : '这段时间没有流量'}</p>
            )}
          </div>
        </div>
      </div>
    </Panel>
  )
}

/** 「较上月同期 +12.3%」：另取上一段的合计来比；基数太小时不写（与「趋势」同口径） */
function useComparison(data: NodeTraffic | undefined): ReactNode {
  const c = data ? comparison(data) : null
  const before = useNodeTraffic(c?.against ?? { period: 'month' }, undefined, c !== null)
  if (c === null || !before.data || before.isPlaceholderData) return null
  const [current, previous] = [Number(c.current), Number(before.data.total_bytes)]
  const change = current > previous * 10 ? null : percentChange(current, previous)
  return change === null ? null : (
    <span title={c.hint}>
      {c.label} <span className="text-foreground">{formatPercent(change)}</span>
    </span>
  )
}

const bytes = (value: bigint) => ({ value, text: formatBytes(String(value)) })

/** 网站排行要开两处才有数据：面板的访问留证开关，和节点机本机的 access.json（缺省都关） */
function SitesEmpty({ enabled }: { enabled: boolean }) {
  return enabled ? (
    <CardEmpty title="还没有节点上报访问记录" text={'节点机缺省不记录：在 /etc/pandora-native/access.json 写入 {"enabled": true}，再运行 systemctl reload pandora-native，约半小时后出现。'} />
  ) : (
    <CardEmpty
      title="网站统计没有打开"
      text="要先打开「访问留证」：面板会保存每份订阅访问过的域名、来源 IP 与时间，这里只显示汇总。"
      link={{ label: '去打开', to: { module: 'system', tab: 'switches' } }}
    />
  )
}

/** 收起时列几名；总数只多出一名时直接列全，不为一行再点一次 */
const TOP = 7

/**
 * rows 已从大到小（已删除的合计垫底）。缺省只列前几名，其余合成一行，点开在框里滚着看全部（照 Shadcn UI Kit 的 Chart 38）。
 * 表头跟着列表一起滚：有没有滚动条，表头和数字都对得齐
 */
function Rank({ rows, total, head, restText, sumRest }: { rows: Row[]; total: bigint; head: ReactNode; restText: (n: number) => string; sumRest: boolean }) {
  const [open, setOpen] = useState(false)
  const max = rows[0]?.value ?? 0n
  const folds = rows.length > TOP + 1
  const rest = rows.slice(TOP)
  const restCount = rest.reduce((n, r) => n + (r.deleted ?? 1), 0)
  const restBytes = rest.reduce((sum, r) => sum + r.value, 0n)
  return (
    <>
      <div className={css.scroll}>
        {head}
        <ol className={css.rankList}>
          {(folds && !open ? rows.slice(0, TOP) : rows).map((row, i) => {
            const cells = (
              <>
                <span className={css.barNameCell}>
                  <i className={css.bar} style={{ width: `${row.deleted ? 0 : barPct(row.value, max)}%` }} />
                  <span className={css.rankNo}>{!row.deleted && i + 1}</span>
                  {row.region && <Flag code={row.region.code} className="relative mr-2 flex-none" />}
                  <span className={css.nameText}>{row.name}</span>
                  {row.region && <span className="relative ml-2 flex-none text-label text-muted-foreground tabular-nums">{row.region.nodes} 个节点</span>}
                </span>
                <span className={css.metricVal}>{row.text}</span>
                <span className={css.percentVal}>{sharePct(row.value, total)}</span>
              </>
            )
            return (
              <li key={row.key} className={css.rankItem}>
                {row.path === null ? <div className={css.rowLink}>{cells}</div> : <a href={href(row.path, row.query)} className={css.rowLink}>{cells}</a>}
              </li>
            )
          })}
        </ol>
      </div>
      {folds && (
        <button type="button" className={css.restRow} aria-expanded={open} onClick={() => setOpen(!open)}>
          <span className="inline-flex items-center gap-1">
            {open ? `收起，只看前 ${TOP} 名` : restText(restCount)}
            <HugeiconsIcon icon={ArrowDown01Icon} size={14} strokeWidth={1.8} aria-hidden="true" className={cn('transition-transform duration-(--motion-dur-fast)', open && 'rotate-180')} />
          </span>
          {!open && sumRest && (
            <>
              <span className={css.metricVal}>{formatBytes(String(restBytes))}</span>
              <span className={css.percentVal}>{sharePct(restBytes, total)}</span>
            </>
          )}
        </button>
      )}
    </>
  )
}
