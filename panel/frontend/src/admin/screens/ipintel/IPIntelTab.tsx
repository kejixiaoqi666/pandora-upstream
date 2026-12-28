import { useRef, useState } from 'react'
import { formatCount, formatDateTime, formatPercent, formatRelativeTime } from '../../../core/format'
import { href } from '../../../core/router'
import { Card, EmptyValue, FilterTabs, Pager, QueryView, SearchField, Segmented, Select, StatStrip, Table, Tag, Time, Toolbar, type StatItem, type TableColumn } from '../../../ui'
import { ActiveFilters, Fold } from '../../kit'
import { NETWORK_KIND_LABEL } from '../../network-kind'
import { kindTone } from '../defense/sources'
import { scenarioLabel } from '../defense/overview'
import { useIPSources, useIPSummary } from './queries'
import {
  actionText,
  banSpanText,
  CAT_LABEL,
  deltaText,
  donutArcs,
  DUR_LABEL,
  formatSpan,
  ORIGIN_LABEL,
  OWNER_FROM_LABEL,
  share,
  shortDay,
  SORT_LABEL,
  sparkHeights,
  STATUS_FILTER_LABEL,
  STATUS_FILTERS,
  STATUS_LABEL,
  statusParam,
  statusTone,
  trendBars,
  untilText,
  type SortKey,
  type StatusFilter,
} from './logic'
import { IP_CATS, type IPSource, type IPSummary } from './schemas'
import { SourceDrawer } from './SourceDrawer'
import { TopCard } from './TopCard'
import css from './ipintel.module.css'
import tabCss from './IPIntelTab.module.css'

const PAGE = 20
const DAY_OPTIONS = [
  { value: '30', label: '近 30 天' },
  { value: '7', label: '近 7 天' },
]
const SORT_OPTIONS = (Object.keys(SORT_LABEL) as SortKey[]).map((value) => ({ value, label: SORT_LABEL[value] }))

/** 安全 › IP 情报：谁被封、为什么封、封多久、封几次、做了什么；图表与表格里的每一块都能点开往下查 */
export function IPIntelTab() {
  const [days, setDays] = useState<7 | 30>(30)
  const [status, setStatus] = useState<StatusFilter>('all')
  const [category, setCategory] = useState('')
  const [kind, setKind] = useState('')
  const [q, setQ] = useState('')
  const [sort, setSort] = useState<SortKey>('recent')
  const [offset, setOffset] = useState(0)
  const [moreOpen, setMoreOpen] = useState(false)
  const archiveRef = useRef<HTMLDivElement>(null)
  const summary = useIPSummary(days)
  const sources = useIPSources({ status: statusParam(status), kind: kind || undefined, category: category || undefined, q: q.trim() || undefined, sort, limit: PAGE, offset })

  const filter = (next: () => void) => {
    next()
    setOffset(0)
  }
  const pickCategory = (key: string) => filter(() => setCategory((cur) => (cur === key ? '' : key)))
  const pickKind = (key: string) => filter(() => setKind((cur) => (cur === key ? '' : key)))
  /** 排行点一行：清掉其余筛选，只搜这个 IP，并把档案卡滚进视野 */
  const searchArchive = (ip: string) => {
    setStatus('all')
    setCategory('')
    setKind('')
    setQ(ip)
    setOffset(0)
    archiveRef.current?.scrollIntoView({ block: 'start', behavior: 'smooth' })
  }

  return (
    <div className={tabCss.stack}>
      <div className={tabCss.toolbar}>
        <Segmented label="统计窗口" options={DAY_OPTIONS} value={String(days)} onChange={(v) => setDays(v === '7' ? 7 : 30)} />
        <span className={tabCss.spacer} />
        {summary.data && <span className={tabCss.faint}>更新于 <Time at={summary.data.generated_at} variant="absolute" /></span>}
      </div>
      <QueryView query={summary} rows={9} isEmpty={() => false} empty={null}>
        {(s) => (
          <>
            <StatStrip label="IP 情报关键数" items={cardItems(s)} count={6} />
            <div className={tabCss.charts}>
              <TrendCard s={s} />
              <ReasonCard s={s} active={category} onPick={pickCategory} />
            </div>
            <Fold title="更多统计" hint="最常被拦的来源、封多久、来源网络" open={moreOpen} onToggle={setMoreOpen}>
              {moreOpen && (
                <div className={tabCss.charts}>
                  <TopCard days={days} onSearch={searchArchive} />
                  <div className={tabCss.column}>
                    <DurationCard s={s} />
                    <KindCard s={s} active={kind} onPick={pickKind} />
                  </div>
                </div>
              )}
            </Fold>
            {s.truncated && <p className={css.note}>规则太多，只读了最近的一部分</p>}
          </>
        )}
      </QueryView>
      <div ref={archiveRef}>
      <Card flush title="IP 档案">
        <div className={tabCss.filters}>
          <Toolbar end={<Select aria-label="排序" options={SORT_OPTIONS} value={sort} onChange={(e) => filter(() => setSort(e.target.value as SortKey))} />}>
            <SearchField aria-label="搜索 IP、归属单位或 AS" placeholder="搜 IP、单位名、AS" value={q} onChange={(next) => filter(() => setQ(next))} />
            <FilterTabs
              label="按状态筛选"
              value={status}
              onChange={(v) => filter(() => setStatus(v))}
              items={STATUS_FILTERS.map((value) => ({ value, label: STATUS_FILTER_LABEL[value], count: sources.data?.counts[value === 'ended' ? 'ended' : value] ?? null }))}
            />
          </Toolbar>
          {/* 原因与来源类型在上面的图里点选，所以这里只有标签、没有「筛选」按钮 */}
          <ActiveFilters
            items={[
              ...(category ? [{ key: 'category', label: `原因 ${CAT_LABEL[category] ?? category}`, onClear: () => pickCategory(category) }] : []),
              ...(kind ? [{ key: 'kind', label: `来源 ${NETWORK_KIND_LABEL[kind] ?? kind}`, onClear: () => pickKind(kind) }] : []),
            ]}
            onClear={() => filter(() => { setCategory(''); setKind('') })}
          />
        </div>
        <QueryView query={sources} rows={6} isEmpty={(d) => d.sources.length === 0} empty={<p className={css.note}>{emptyText(status, category, kind, q)}</p>}>
          {(d) => <Archive d={d} offset={offset} onOffset={setOffset} />}
        </QueryView>
      </Card>
      </div>
    </div>
  )
}

function emptyText(status: StatusFilter, category: string, kind: string, q: string): string {
  if (status !== 'all' || category || kind || q.trim()) return '没有符合筛选的来源。'
  return '这段时间还没有被封过的来源。'
}

function cardItems(s: IPSummary): StatItem[] {
  const c = s.cards
  return [
    { label: '正被封', value: formatCount(c.active) },
    { label: '今日新增', value: <>{formatCount(c.new_today)}<span className={tabCss.statSub}>较昨日 {deltaText(c.new_today, c.new_yesterday)}</span></> },
    { label: '重复被封', value: formatCount(c.repeat) },
    { label: '开机以来已丢弃', value: <>{formatCount(c.dropped)}<span className={tabCss.statSub}>本来会丢 {formatCount(c.would_drop)}</span></> },
    { label: '最长封禁', value: formatSpan(c.longest_seconds) },
    { label: '待确认', value: formatCount(c.pending) },
  ]
}

function TrendCard({ s }: { s: IPSummary }) {
  const { bars, max } = trendBars(s.trend)
  const used = new Set(IP_CATS.filter((c) => s.trend.some((d) => d.by_cat[c] > 0)))
  return (
    <Card title="每天新增封禁" subtitle={`最高 ${max} 个`}>
      {s.trend.every((d) => d.total === 0) ? (
        <p className={css.note}>这个窗口里没有新的封禁。</p>
      ) : (
        <>
          <div className={css.cols} role="img" aria-label={`近 ${s.days} 天每天新增封禁数`}>
            {bars.map((b) => (
              <div key={b.day} className={css.col} title={`${b.day} 共 ${b.total}`}>
                {b.segs.map((seg) => (
                  <span key={seg.cat} className={tabCss.seg} data-cat={seg.cat} data-h={seg.h} title={`${b.day} ${CAT_LABEL[seg.cat]} ${seg.n}`} ref={(el) => el?.style.setProperty('height', `${seg.h * 100}%`)} />
                ))}
              </div>
            ))}
          </div>
          <div className={css.axis}>
            <span>{shortDay(bars[0]!.day)}</span>
            <span>{shortDay(bars[bars.length - 1]!.day)}</span>
          </div>
          <div className={tabCss.legend}>
            {IP_CATS.filter((c) => used.has(c)).map((c) => (
              <span key={c} className={tabCss.key} data-cat={c}>
                <span className={tabCss.dot} />
                {CAT_LABEL[c]}
              </span>
            ))}
          </div>
        </>
      )}
    </Card>
  )
}

function ReasonCard({ s, active, onPick }: { s: IPSummary; active: string; onPick: (key: string) => void }) {
  const total = s.categories.reduce((n, c) => n + c.n, 0)
  const rows = s.categories.filter((c) => c.n > 0)
  return (
    <Card title="为什么被封" subtitle={`${formatCount(total)} 条规则`}>
      {rows.length === 0 && s.policy.prefixes === 0 ? (
        <p className={css.note}>这个窗口里没有新的封禁。</p>
      ) : (
        <ul className={tabCss.bars}>
          {rows.map((c) => (
            <li key={c.key}>
              <button type="button" className={css.barRow} data-cat={c.key} aria-pressed={active === c.key} onClick={() => onPick(c.key)}>
                <span className={tabCss.barName}>
                  <span className={tabCss.dot} />
                  {CAT_LABEL[c.key] ?? c.key}
                </span>
                <span className={css.barTrack}>
                  <span className={css.barFill} style={{ width: `${share(c.n, total)}%`, display: 'block' }} />
                </span>
                <span className={css.barNum}>
                  {formatCount(c.n)} · {formatPercent(c.n / total)}
                </span>
              </button>
            </li>
          ))}
        </ul>
      )}
      {s.policy.prefixes > 0 && (
        <>
          <hr className={tabCss.sep} />
          <div className={css.barRow} data-cat="policy">
            <span className={tabCss.barName}>
              <span className={tabCss.dot} />
              国内机房策略
            </span>
            <span className={tabCss.faint}>{s.policy.mode === 'enforce' ? '强制执行中' : s.policy.mode === 'monitor' ? '只观察' : '已关闭'}，不计入上面的个数</span>
            <span className={css.barNum}>{formatCount(s.policy.prefixes)} 段</span>
          </div>
        </>
      )}
    </Card>
  )
}

function DurationCard({ s }: { s: IPSummary }) {
  const total = s.durations.reduce((n, d) => n + d.n, 0)
  const max = Math.max(1, ...s.durations.map((d) => d.n))
  return (
    <Card title="设定封多久">
      {total === 0 ? (
        <p className={css.note}>这个窗口里没有生效过的封禁。</p>
      ) : (
        <ul className={tabCss.bars}>
          {s.durations.map((d) => (
            <li key={d.key} className={css.barRow} data-cat="bar">
              <span className={tabCss.barName}>{DUR_LABEL[d.key] ?? d.key}</span>
              <span className={css.barTrack}>
                <span className={css.barFill} style={{ width: `${(d.n / max) * 100}%`, display: 'block' }} />
              </span>
              <span className={css.barNum}>{formatCount(d.n)}</span>
            </li>
          ))}
        </ul>
      )}
    </Card>
  )
}

function KindCard({ s, active, onPick }: { s: IPSummary; active: string; onPick: (key: string) => void }) {
  const total = s.kinds.reduce((n, k) => n + k.n, 0)
  const arcs = donutArcs(s.kinds)
  return (
    <Card title="来源是什么网络">
      {total === 0 ? (
        <p className={css.note}>还没有被封过的来源。</p>
      ) : (
        <div className={tabCss.donutWrap}>
          <svg className={tabCss.donut} viewBox="0 0 42 42" role="img" aria-label="来源网络性质占比">
            <circle className={tabCss.donutRing} cx="21" cy="21" r="15.9155" />
            {arcs.map((a) => (
              <circle
                key={a.key}
                className={css.donutArc}
                data-cat={a.key}
                data-on={active === '' || active === a.key}
                cx="21"
                cy="21"
                r="15.9155"
                strokeDasharray={`${Math.max(0.1, a.dash[0] - (arcs.length > 1 ? 1.2 : 0))} ${a.dash[1] + (arcs.length > 1 ? 1.2 : 0)}`}
                strokeDashoffset={a.offset + 25}
                onClick={() => onPick(a.key)}
              >
                <title>{`${NETWORK_KIND_LABEL[a.key] ?? a.key} ${a.n}`}</title>
              </circle>
            ))}
            <text className={tabCss.donutNum} x="21" y="22" textAnchor="middle">
              {formatCount(total)}
            </text>
            <text className={tabCss.donutSub} x="21" y="27" textAnchor="middle">
              个来源
            </text>
          </svg>
          <div className={tabCss.kinds}>
            {s.kinds
              .filter((k) => k.n > 0)
              .map((k) => (
                <button key={k.key} type="button" className={css.kindRow} data-cat={k.key} aria-pressed={active === k.key} onClick={() => onPick(k.key)}>
                  <span className={tabCss.dot} />
                  {NETWORK_KIND_LABEL[k.key] ?? k.key}
                  <span className={tabCss.kindNum}>
                    {formatCount(k.n)} · {formatPercent(k.n / total)}
                  </span>
                </button>
              ))}
          </div>
        </div>
      )}
    </Card>
  )
}

function Spark({ daily }: { daily: readonly number[] }) {
  const hs = sparkHeights(daily)
  if (daily.every((n) => n === 0)) return <EmptyValue />
  const w = 96 / daily.length
  const total = daily.reduce((a, b) => a + b, 0)
  return (
    <svg className={tabCss.spark} viewBox="0 0 96 22" preserveAspectRatio="none" role="img" aria-label={`近 30 天共 ${total} 次`}>
      {hs.map((h, i) => (
        <rect key={i} className={css.sparkBar} x={i * w} y={22 - Math.max(h > 0 ? 2 : 0, h * 22)} width={Math.max(1, w - 0.8)} height={Math.max(h > 0 ? 2 : 0, h * 22)}>
          <title>{`${daily[i]} 次`}</title>
        </rect>
      ))}
    </svg>
  )
}

function columns(): TableColumn<IPSource>[] {
  return [
    {
      key: 'source',
      header: '来源',
      render: (s) => (
        <div className={css.cellSrc}>
          <span className={css.ip}>{s.prefix}</span>
          <span className={css.owner}>
            <Tag tone={kindTone(s.net.kind)}>{NETWORK_KIND_LABEL[s.net.kind]}</Tag>
            {s.owner ? <span>{s.owner}</span> : <span>{s.net.asn ? `AS${s.net.asn}` : '归属未知'}</span>}
            {s.owner_from && <span className={css.from}>{OWNER_FROM_LABEL[s.owner_from]}</span>}
          </span>
          <span className="m-only">
            <span className={css.sub2}>
              被封 {s.bans} 次{s.max_strikes >= 2 && ` · 累犯 ${s.max_strikes}`} · {banSpanText(s)}
            </span>
          </span>
        </div>
      ),
    },
    {
      key: 'reason',
      header: '为什么被封',
      width: '216px',
      hideOnMobile: true,
      render: (s) => (
        <>
          <span data-cat={s.category} className={tabCss.key}>
            <span className={tabCss.dot} />
            {CAT_LABEL[s.category] ?? s.category}
          </span>
          <span className={css.sub2}>
            {ORIGIN_LABEL[s.origin] ?? ''} · 首次 {formatRelativeTime(s.first_ban)}
          </span>
        </>
      ),
    },
    {
      key: 'actions',
      header: '做了什么',
      hideBelow: 'tight',
      render: (s) =>
        s.actions.length === 0 ? (
          <span className={css.sparkNone}>近 30 天没有记录</span>
        ) : (
          <div className={css.acts}>
            {s.actions.map((a) => (
              <Tag key={a.scenario} tone="neutral">
                {actionText(scenarioLabel(a.scenario), a.events)}
              </Tag>
            ))}
          </div>
        ),
    },
    { key: 'spark', header: '近 30 天', width: '120px', hideBelow: 'narrow', render: (s) => <Spark daily={s.daily} /> },
    {
      key: 'bans',
      header: '被封次数',
      width: '130px',
      hideOnMobile: true,
      render: (s) => (
        <>
          <span className="tag-end">
            <span>{s.bans} 次</span>
            <span>{s.max_strikes >= 2 && <Tag tone="warn">累犯 {s.max_strikes}</Tag>}</span>
          </span>
          <span className={css.sub2}>{banSpanText(s)}</span>
        </>
      ),
    },
    {
      key: 'status',
      header: '当前状态',
      width: '150px',
      render: (s) => (
        <>
          <Tag tone={statusTone(s.status)} title={s.last_seen ? `最近出现 ${formatRelativeTime(s.last_seen)} · ${s.servers} 台` : undefined}>
            {STATUS_LABEL[s.status]}
          </Tag>
          <span className={css.sub2}>{untilText(s, formatDateTime) || `上次 ${formatRelativeTime(s.last_ban)}`}</span>
        </>
      ),
    },
  ]
}

function Archive({ d, offset, onOffset }: { d: { total: number; truncated: boolean; sources: IPSource[] }; offset: number; onOffset: (n: number) => void }) {
  const [picked, setPicked] = useState<IPSource | null>(null)
  return (
    <>
    <SourceDrawer source={picked} onClose={() => setPicked(null)} />
    <Table
      label="IP 档案"
      columns={columns()}
      rows={d.sources}
      rowKey={(s) => s.prefix}
      onRowClick={setPicked}
      footer={
        <span className={tabCss.foot}>
          {d.total > PAGE ? <Pager inline total={d.total} limit={PAGE} offset={offset} onChange={onOffset} /> : <span>共 {d.total} 个来源</span>}
          {d.truncated && <span>来源太多，只列最近被封的 5000 个</span>}
          <a href={href('/security/todo/trace')}>去溯源</a>
        </span>
      }
    />
    </>
  )
}
