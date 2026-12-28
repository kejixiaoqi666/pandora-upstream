import { useState } from 'react'
import { formatCount, formatDateTime, formatFullTime, formatRelativeTime } from '../../../core/format'
import { href } from '../../../core/router'
import { Card, EmptyValue, Modal, QueryView, Segmented, Table, Tag, Time, type TableColumn } from '../../../ui'
import { Fold, KvList, KvRow, useNow } from '../../kit'
import { asnLine, classTitle, evidenceLine, intelNote, kindText, kindTone, listsNote, riskText, riskTone, sortedEvidence } from './sources'
import {
  ATTENTION_PATH,
  beyondServers,
  calmLine,
  clampWindow,
  dispositionOf,
  hourBars,
  inboundName,
  nodeModeLabel,
  scenarioHint,
  scenarioLabel,
  severityTone,
  sourceReason,
  verdictLabel,
  MIN_WINDOW_CAP_HOURS,
  windowOptions,
  worstFirst,
} from './overview'
import { kernelFWView, parseEffective, serverSync } from './sync'
import { LEVELS, MODE_LABEL } from './logic'
import { useDefenseSettings, useOverview } from './queries'
import type { DefenseAttention, DefenseInbound, DefenseOverview, DefenseScenario, DefenseServer, DefenseSettings, DefenseSource } from './schemas'
import css from './defense.module.css'

export function OverviewTab() {
  const [hours, setHours] = useState(24)
  const overview = useOverview(hours)
  const settings = useDefenseSettings()
  // 窗口上限跟着小时统计的保留期走（后台「数据保留」）：超过的那几档不给选。已选的一档被调短了，先把选中值落到
  // 不超过上限的最长一档，查询和按钮都用它；只在显示上夹的话，查询仍带原来的档位，后端按精确的保留小时数夹
  // （如 45 天），按钮却显示 30 天
  const cap = overview.data?.max_window_hours ?? MIN_WINDOW_CAP_HOURS
  const settled = clampWindow(hours, cap)
  if (overview.data && settled !== hours) setHours(settled)
  return (
    <div className={css.stack}>
      <div className={css.toolbar}>
        <Segmented label="统计窗口" options={windowOptions(cap)} value={String(hours)} onChange={(v) => setHours(Number(v))} />
        <span className={css.spacer} />
        {overview.data && <span className={css.faint}>更新于 <Time at={overview.data.generated_at} variant="absolute" /></span>}
      </div>
      <QueryView query={overview} rows={6} isEmpty={() => false} empty={null}>
        {(o) => <OverviewBody o={o} settings={settings.data} />}
      </QueryView>
    </div>
  )
}

/** 从上到下：要你做什么 → 每台节点一句话 → 来源分三类 → 陌生来源排行 → 哪个节点被探 → 折起来的趋势与场景 */
function OverviewBody({ o, settings }: { o: DefenseOverview; settings: DefenseSettings | undefined }) {
  const [trendOpen, setTrendOpen] = useState(false)
  return (
    <>
      <AttentionPanel a={o.attention} />
      <ServerCard o={o} settings={settings} />
      <Roles o={o} />
      <SourceCard o={o} />
      <InboundCard rows={o.inbounds} />
      <Fold title="事件趋势与场景分布" hint={`最近 ${o.window_hours} 小时共 ${formatCount(o.totals.events)} 次`} open={trendOpen} onToggle={setTrendOpen}>
        <div className={css.pair}>
          <Card title="每小时事件">{o.totals.events === 0 ? <p className={css.empty}>这个窗口里节点没有报告探测事件。</p> : <Trend o={o} />}</Card>
          <Card title="场景分布" flush>
            <ScenarioTable rows={o.scenarios} />
          </Card>
        </div>
      </Fold>
    </>
  )
}

function AttentionPanel({ a }: { a: DefenseAttention }) {
  const items = beyondServers(a)
  if (a.items.length === 0) {
    return (
      <div className={css.calm} role="status">
        <Tag tone="ok">正常</Tag>
        <span>{calmLine(a)}</span>
      </div>
    )
  }
  // 只有服务器有事：下面的「节点结论」就是全部
  if (items.length === 0) return null
  return (
    <section aria-label="需要你看的">
      <ul className={css.attentionList}>
        {items.map((i) => (
          <li key={i.key} className={css.attentionItem}>
            <Tag tone={severityTone(i.severity)}>{i.severity === 'bad' ? '要处理' : i.severity === 'warn' ? '要看' : '知道'}</Tag>
            <span className={css.attentionText}>{i.text}</span>
            {i.target !== 'overview' && (
              <a className={css.attentionLink} href={href(ATTENTION_PATH[i.target])}>
                {i.target === 'rules' ? '去规则' : '去开关'}
              </a>
            )}
          </li>
        ))}
      </ul>
    </section>
  )
}

function Roles({ o }: { o: DefenseOverview }) {
  const t = o.totals
  const cells = [
    {
      key: 'stranger',
      label: '陌生来源',
      sources: t.stranger_sources,
      events: t.stranger_events,
      note: t.stranger_sources === 0 ? '没有需要盯的来源' : `升到 L2 以上的 ${formatCount(t.level2_sources + t.level3_sources)} 个`,
      strong: true,
    },
    { key: 'auth', label: '认证过的来源', sources: t.authenticated_sources, events: t.authenticated_events, note: '多半是真用户，不处置', strong: false },
    { key: 'infra', label: '基础设施', sources: t.infrastructure_sources, events: t.infrastructure_events, note: '入口、中转与探针网段，不算疑点', strong: false },
  ]
  return (
    <div className={css.roles} role="group" aria-label="来源分三类">
      {cells.map((c) => (
        <div key={c.key} className={c.strong ? css.roleMain : css.role}>
          <div className={css.roleLabel}>{c.label}</div>
          <div className={css.roleValue}>
            {formatCount(c.sources)} <span className={css.roleUnit}>个</span>
          </div>
          <div className={css.roleEvents}>{formatCount(c.events)} 次事件</div>
          <div className={css.roleNote}>{c.note}</div>
        </div>
      ))}
    </div>
  )
}

function ServerCard({ o, settings }: { o: DefenseOverview; settings: DefenseSettings | undefined }) {
  const now = useNow()
  const [picked, setPicked] = useState<DefenseServer | null>(null)
  const verdicts = new Map(o.attention.verdicts.map((v) => [v.server_id, v]))
  const notOk = o.attention.verdicts.filter((v) => v.severity !== 'ok').length
  const columns: TableColumn<DefenseServer>[] = [
    { key: 'name', header: '服务器', render: (r) => <span className={css.nowrapWide}>{r.name}</span> },
    {
      key: 'verdict',
      header: '结论',
      render: (r) => {
        const v = verdicts.get(r.server_id)
        if (!v) return <EmptyValue />
        return (
          <span className={css.verdict}>
            <Tag tone={severityTone(v.severity)}>{verdictLabel(v.code)}</Tag>
            <span className={css.verdictText}>{v.summary}</span>
          </span>
        )
      },
    },
    {
      key: 'sync',
      header: '开关同步',
      hideOnMobile: true,
      render: (r) => {
        if (!settings) return <EmptyValue />
        const v = serverSync(r, settings, now)
        return (
          <Tag tone={v.tone} title={v.detail}>
            {v.label}
          </Tag>
        )
      },
    },
    {
      key: 'kernel',
      header: '内核层',
      hideOnMobile: true,
      render: (r) => {
        const v = kernelFWView(r)
        return (
          <Tag tone={v.tone} title={v.detail}>
            {v.label}
          </Tag>
        )
      },
    },
    { key: 'seen', header: '上报', render: (r) => <span className={css.nowrapWide} title={formatFullTime(r.reported_at)}>{formatRelativeTime(r.reported_at, now)}</span> },
  ]
  return (
    <Card
      title="节点结论"
      subtitle={o.servers.length === 0 ? undefined : notOk === 0 ? `${o.servers.length} 台都正常` : `${notOk} 台要看 · 共 ${o.servers.length} 台`}
      flush
    >
      <Table columns={columns} rows={worstFirst(o.servers, o.attention.verdicts)} rowKey={(r) => r.server_id} label="节点结论" empty="还没有节点上报防御数据" onRowClick={setPicked} />
      <ServerDetail server={picked} settings={settings} onClose={() => setPicked(null)} />
    </Card>
  )
}

/** 点节点行看原始计数器：结论表只给一句话，排障时要的数字都在这里 */
function ServerDetail({ server: r, settings, onClose }: { server: DefenseServer | null; settings: DefenseSettings | undefined; onClose: () => void }) {
  if (!r) return null
  const eff = parseEffective(r.effective_levels)
  const levels = LEVELS.filter((l) => eff[l.code] !== undefined).map((l) => `${l.code} ${MODE_LABEL[eff[l.code]!]}`)
  return (
    <Modal open onClose={onClose} title={r.name} subtitle={`上报于 ${formatDateTime(r.reported_at)}`} size={560}>
      <KvList labelWidth={140}>
        <KvRow label="总开关">{r.tripped ? '已熔断' : nodeModeLabel(r.mode)}</KvRow>
        <KvRow label="面板要求">
          {nodeModeLabel(r.desired_mode)}
          {r.pools > 0 && `（含 ${r.pools} 个权限组覆盖）`}
        </KvRow>
        <KvRow label="各级实际">{levels.length ? levels.join(' · ') : <EmptyValue />}</KvRow>
        <KvRow label="开关版本">{r.applied_revision === 0 ? '未应用' : `第 ${r.applied_revision} 版${settings ? ` / 面板第 ${settings.revision} 版` : ''}`}</KvRow>
        <KvRow label="跟踪来源">{formatCount(r.tracked_sources)}</KvRow>
        <KvRow label="已处置">
          限速 {formatCount(r.throttled_handshakes)} · 拒绝回落 {formatCount(r.refused_fallbacks)} · 拖延 {formatCount(r.tarpitted)}
        </KvRow>
        <KvRow label="若强制将处置">
          降级 {formatCount(r.would_degrade)} · 拖延 {formatCount(r.would_tarpit)}
        </KvRow>
        <KvRow label="规则包">
          第 {r.rules_seq} 版 · 生效 {formatCount(r.rules_active)} 条 · 拒收 {formatCount(r.rules_rejected)} 次 · 断路器 {formatCount(r.breaker_trips)} 次
        </KvRow>
        <KvRow label="规则丢弃">
          {formatCount(r.rule_drops)} · 本来会丢 {formatCount(r.would_rule_drop)}
        </KvRow>
        <KvRow label="内核层">{kernelFWView(r).detail}</KvRow>
        <KvRow label="异常计数" muted>
          panic {r.panics} · 丢弃上报桶 {formatCount(r.dropped_buckets)} · UDP 观察 {formatCount(r.udp_observed)}
        </KvRow>
      </KvList>
    </Modal>
  )
}

function SourceCard({ o }: { o: DefenseOverview }) {
  const now = useNow()
  const notes = [intelNote(o.ip_intel, now, o.ip_intel_fetch_paused), listsNote(o.ip_lists, now, o.ip_intel_fetch_paused)].filter((n) => n !== null)
  const [picked, setPicked] = useState<DefenseSource | null>(null)
  const columns: TableColumn<DefenseSource>[] = [
    {
      key: 'source',
      header: '来源',
      mono: true,
      render: (r) => (
        <>
          {r.source}
          <span className={css.mobileKind}>
            {r.risk && <Tag tone={riskTone(r.risk.band)}>风险 {riskText(r.risk)}</Tag>} <Tag tone={kindTone(r.class.kind)}>{kindText(r.class)}</Tag>
          </span>
        </>
      ),
    },
    { key: 'risk', header: '风险', hideOnMobile: true, render: (r) => (r.risk ? <Tag tone={riskTone(r.risk.band)}>{riskText(r.risk)}</Tag> : <EmptyValue />) },
    { key: 'why', header: '原因', hideOnMobile: true, render: (r) => <span className={css.reason}>{sourceReason(r.risk)}</span> },
    {
      key: 'class',
      header: '网络',
      hideOnMobile: true,
      hideBelow: 'tight',
      render: (r) => (
        <span className={css.net} title={classTitle(r.class)}>
          <Tag tone={kindTone(r.class.kind)}>{kindText(r.class)}</Tag>
          <span className={css.netAsn}>{asnLine(r.class)}</span>
        </span>
      ),
    },
    {
      key: 'state',
      header: '处置',
      render: (r) => {
        const d = dispositionOf(r, now)
        return (
          <span className={css.wrapTag}>
            <Tag tone={d.tone} title={d.title}>
              {d.label}
            </Tag>
          </span>
        )
      },
    },
    { key: 'events', header: '事件', align: 'right', hideOnMobile: true, render: (r) => <span className="num">{formatCount(r.events)}</span> },
    { key: 'last', header: '最近', hideOnMobile: true, render: (r) => <span className={css.nowrapWide} title={formatFullTime(r.last_seen)}>{formatRelativeTime(r.last_seen, now)}</span> },
  ]
  return (
    <Card
      title="陌生来源排行"
      subtitle="按风险分"
      flush
      footer={
        notes.length > 0 && (
          <div className={css.footNotes}>
            {notes.map((n) => (
              <div key={n.text} className={n.tone === 'warn' ? css.noteWarn : css.noteQuiet}>
                {n.text}
              </div>
            ))}
          </div>
        )
      }
    >
      <Table columns={columns} rows={o.top_sources} rowKey={(r) => r.source} label="陌生来源排行" empty="窗口内没有陌生来源" onRowClick={setPicked} />
      <SourceDetail source={picked} onClose={() => setPicked(null)} />
    </Card>
  )
}

/** 点来源行看评分的依据：每一分都有一条证据，降低风险的（认证成功、面板登录过）单独标负 */
function SourceDetail({ source, onClose }: { source: DefenseSource | null; onClose: () => void }) {
  const now = useNow()
  if (!source) return null
  const r = source.risk
  const d = dispositionOf(source, now)
  return (
    <Modal open onClose={onClose} title={source.source} subtitle={`${kindText(source.class)} · ${asnLine(source.class)}`} size={560}>
      <div className={css.detail}>
        <div className={css.detailScore}>
          {r && <Tag tone={riskTone(r.band)}>{riskText(r)}</Tag>}
          <Tag tone={d.tone} title={d.title}>
            {d.label}
          </Tag>
          <span className={css.faint}>
            {formatCount(source.events)} 次 · {source.servers} 台服务器 · 首次 <Time at={source.first_seen} variant="absolute" />
          </span>
        </div>
        {r ? (
          <ul className={css.evidence}>
            {sortedEvidence(r).map((e) => (
              <li key={e.code} className={e.points < 0 ? css.evidenceDown : undefined}>
                {evidenceLine(e)}
              </li>
            ))}
            {r.evidence.length === 0 && <li className={css.faint}>没有加分或减分的依据</li>}
          </ul>
        ) : (
          <p className={css.empty}>读不到这个来源的画像数据。</p>
        )}
        <div className={css.scenarioList}>
          {source.scenarios.map((s) => (
            <div key={s}>
              <span className={css.scenarioName}>{scenarioLabel(s)}</span>
              <span className={css.faint}>{scenarioHint(s)}</span>
            </div>
          ))}
        </div>
      </div>
    </Modal>
  )
}

function InboundCard({ rows }: { rows: DefenseInbound[] }) {
  const columns: TableColumn<DefenseInbound>[] = [
    { key: 'node', header: '节点', render: (r) => (r.node_name ? r.node_name : <span className={css.faint}>{inboundName(r)}</span>) },
    { key: 'events', header: '事件', align: 'right', render: (r) => <span className="num">{formatCount(r.events)}</span> },
    {
      key: 'sources',
      header: '陌生 / 全部来源',
      align: 'right',
      mono: true,
      render: (r) => `${formatCount(r.strangers)} / ${formatCount(r.sources)}`,
    },
    { key: 'servers', header: '服务器', align: 'right', hideOnMobile: true, render: (r) => <span className="num">{r.servers}</span> },
    {
      key: 'top',
      header: '主要场景',
      hideOnMobile: true,
      render: (r) => <span title={scenarioHint(r.top_scenario)}>{scenarioLabel(r.top_scenario)}</span>,
    },
  ]
  return (
    <Card title="哪个节点被探得最多" subtitle="按事件数" flush>
      <Table columns={columns} rows={rows} rowKey={(r) => r.inbound} label="按节点" empty="窗口内没有带入站标签的事件" />
    </Card>
  )
}

function Trend({ o }: { o: DefenseOverview }) {
  const bars = hourBars(o.hours, o.window_hours, o.generated_at)
  const peak = Math.max(...bars.map((b) => b.events))
  return (
    <>
      <div className={css.bars} role="img" aria-label={`最近 ${o.window_hours} 小时事件数，每根柱 ${bars[0]!.span} 小时，最高 ${peak}`}>
        {bars.map((b) => (
          <span key={b.start} className={css.barCell} title={`${formatDateTime(b.start)} 起 ${b.span} 小时 · ${formatCount(b.events)} 次`}>
            <span className={css.bar} style={{ height: `${b.pct}%` }} />
          </span>
        ))}
      </div>
      <div className={css.axis} aria-hidden="true">
        <span>{formatDateTime(bars[0]!.start)}</span>
        <span>现在</span>
      </div>
    </>
  )
}

const scenarioColumns: TableColumn<DefenseScenario>[] = [
  { key: 'name', header: '场景', render: (r) => <span title={scenarioHint(r.name)}>{scenarioLabel(r.name)}</span> },
  { key: 'events', header: '事件', align: 'right', render: (r) => <span className="num">{formatCount(r.events)}</span> },
  { key: 'sources', header: '来源', align: 'right', hideOnMobile: true, render: (r) => <span className="num">{formatCount(r.sources)}</span> },
]

function ScenarioTable({ rows }: { rows: DefenseScenario[] }) {
  return <Table columns={scenarioColumns} rows={rows} rowKey={(r) => r.code} label="场景分布" empty="没有场景数据" />
}
