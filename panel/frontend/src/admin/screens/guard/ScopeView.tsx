import { useState } from 'react'
import { formatDateTime } from '../../../core/format'
import { href, navigate } from '../../../core/router'
import { useMutation } from '@tanstack/react-query'
import { useApi } from '../../../shell/runtime'
import { Card, Menu, Pager, QueryView, Segmented, Select, StatStrip, Table, Tag, useToast, type TableColumn } from '../../../ui'
import { IpLink, StatusBanner } from '../../kit'
import { countText, hitCount, modeBanner, rates, rateText, reasonLabel, reasonRows, trendBars, VERDICT_LABEL, VERDICT_TONE } from './logic'
import { useFailure, useGuardEvents, useGuardOverview, useIntentKey, useInvalidateGuard } from './queries'
import { addRulesResponse, type GuardEvent, type RuleAction, type ScopeStats } from './schemas'
import { sourceQuality, sourceText } from '../security/gateway-history'
import { RequestNumber } from '../security/RequestNumber'
import { clientFamilyLabel } from '../security/trace'
import { uaFamily } from '../security/ua-family'
import css from './guard.module.css'

const WINDOWS = [
  { value: '24', label: '24 小时' },
  { value: '168', label: '7 天' },
  { value: '720', label: '30 天' },
] as const

const PAGE = 20

type Scope = 'subscription' | 'site'

/** 防御子页的两个视图（security/index.tsx 的 VIEWS）：概况 = 统计、趋势与命中原因；events = 最近命中的请求 */
export type ScopeViewKind = 'overview' | 'events'

/** 一个范围（订阅拉取入口、网站入口）的统计、命中原因与最近命中的请求；两个范围共用，统计互不混 */
export function ScopeView({ scope, view }: { scope: Scope; view: ScopeViewKind }) {
  return view === 'events' ? <Events scope={scope} /> : <Overview scope={scope} />
}

function Overview({ scope }: { scope: Scope }) {
  const [hours, setHours] = useState(24)
  const overview = useGuardOverview(hours)
  return (
    <div className={css.stack}>
      <div className={css.toolbar}>
        <Segmented label="统计窗口" options={WINDOWS} value={String(hours)} onChange={(v) => setHours(Number(v))} />
        <span className={css.spacer} />
        <span className={css.faint}>{scope === 'subscription' ? '订阅拉取与私有 DoH 都算在这里' : '登录、注册、找回密码、邮件登录、后台登录这些公开入口'}</span>
      </div>
      <QueryView query={overview} rows={5} isEmpty={() => false} empty={null}>
        {(o) => (
          <>
            {(() => {
              const st = o.scope[scope]
              const b = modeBanner(o.mode, st.totals.would_block + st.totals.would_honeypot, scope)
              return <StatusBanner tone={b.tone} title={b.title} body={b.body} action={{ label: '防御设置', onClick: () => navigate('/security/protect/settings') }} />
            })()}
            <Stats s={o.scope[scope]} mode={o.mode} />
            {/* 趋势与命中原因宽屏并排（12-06）：两张都不高，叠着时把页面拉长一屏 */}
            <div className={css.pair}>
              <Trend s={o.scope[scope]} hours={o.hours} />
              <Reasons s={o.scope[scope]} />
            </div>
          </>
        )}
      </QueryView>
    </div>
  )
}

function Stats({ s, mode }: { s: ScopeStats; mode: 'monitor' | 'enforce' }) {
  const r = rates(s)
  const items = [
    { label: '请求总数', value: countText(r.total) },
    { label: '放行', value: countText(s.totals.pass + s.totals.observe) },
    mode === 'enforce' ? { label: '已处置', value: countText(s.totals.blocked + s.totals.honeypot + s.totals.challenged) } : { label: '本应处置（没动）', value: countText(s.totals.would_block + s.totals.would_honeypot) },
    { label: '命中占比', value: rateText(r) },
  ]
  if (s.totals.observe > 0) items.splice(2, 0, { label: '只观察', value: countText(s.totals.observe) })
  return <StatStrip label="防御统计" count={items.length} items={items} />
}

function Trend({ s, hours }: { s: ScopeStats; hours: number }) {
  const bars = trendBars(s)
  if (bars.length === 0 || hitCount(s.totals) + s.totals.pass + s.totals.observe === 0) return null
  return (
    <Card flush title="请求趋势" subtitle={`最近 ${hours} 小时，每根柱一小时；柱下半截的橙色是命中规则的请求`}>
      <div className={css.bars} role="img" aria-label={`最近 ${hours} 小时的订阅请求数`}>
        {bars.map((b) => (
          <span key={b.hour} className={css.barCell} title={`${formatDateTime(b.hour)} · 共 ${b.total} 次，命中 ${b.hit} 次`}>
            <span className={css.bar} style={{ height: `${b.pct}%` }}>
              <span className={css.barHit} style={{ height: `${b.hitPct}%` }} />
            </span>
          </span>
        ))}
      </div>
      <div className={css.axis}>
        <span>{formatDateTime(bars[0]!.hour)}</span>
        <span>现在</span>
      </div>
      <div className={css.legend}>
        <span>
          <i className={css.dot} />
          全部请求
        </span>
        <span>
          <i className={`${css.dot} ${css.dotHit}`} />
          命中规则
        </span>
      </div>
    </Card>
  )
}

function Reasons({ s }: { s: ScopeStats }) {
  const rows = reasonRows(s)
  return (
    <Card flush title="为什么命中" subtitle="被拦或本应被拦的请求，按原因分">
      {rows.length === 0 ? (
        <p className={css.reasonRow}>
          <span className={css.muted}>这段时间没有请求命中规则。</span>
        </p>
      ) : (
        rows.map((r) => (
          <div key={r.reason} className={css.reasonRow}>
            <span>{r.label}</span>
            <span className={css.mono}>{countText(r.n)}</span>
          </div>
        ))
      )}
    </Card>
  )
}

const VERDICT_OPTIONS = (Object.keys(VERDICT_LABEL) as Array<keyof typeof VERDICT_LABEL>).map((v) => ({ value: v, label: VERDICT_LABEL[v] }))

function Events({ scope }: { scope: Scope }) {
  const [offset, setOffset] = useState(0)
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const intent = useIntentKey()
  // 从事件直接把来源 IP 加进名单：一键，不用再去名单页贴
  const addIP = useMutation({
    mutationFn: (v: { ip: string; action: RuleAction }) => {
      const body = { kind: 'ip', action: v.action, scope, values: [v.ip], note: scope === 'site' ? '从网站防御事件加入' : '从订阅防御事件加入' }
      return api.post('v1/guard/rules', addRulesResponse, { body, idempotencyKey: intent.keyFor(body) })
    },
    onSuccess: (r, v) => {
      intent.reset()
      toast(r.added > 0 ? `${v.ip} 已加入${v.action === 'deny' ? '拦截' : '放行'}名单` : `${v.ip} 已经在名单里`)
      void invalidate('rules')
    },
    onError: (error) => fail(error, { intent }),
  })
  const [verdict, setVerdict] = useState('')
  const list = useGuardEvents({ scope, ...(verdict ? { verdict } : {}), limit: PAGE, offset })
  const columns: TableColumn<GuardEvent>[] = [
    { key: 'at', header: '时间', width: '152px', hideOnMobile: true, render: (e) => <span className={css.time}>{formatDateTime(e.at)}</span> },
    { key: 'ip', header: '来源 IP', render: (e) => <><span className={css.mono}><IpLink ip={e.ip}>{sourceText(e.ip)}</IpLink></span><RequestNumber id={e.request_id} /><small className="m-only">{formatDateTime(e.at)}</small></> },
    { key: 'ua', header: '客户端家族', hideOnMobile: true, render: (e) => clientFamilyLabel(uaFamily(e.user_agent)) },
    {
      key: 'reason',
      header: '原因',
      render: (e) => (
        <>
          {reasonLabel(e.reason)}
          {e.detail && <span className={`${css.ellipsis} ${css.faint}`}>{e.detail}</span>}
        </>
      ),
    },
    {
      key: 'account',
      header: '账号',
      render: (e) =>
        e.user_id ? (
          <a className={`${css.link} ${css.ellipsis}`} href={href('/security/todo/trace', { account: e.user_id })} title={`溯源 ${e.email || e.user_id}`}>
            {e.email || '已注销的账号'}
          </a>
        ) : (
          <span className={`${css.mono} ${css.muted}`}>{e.token_hash ? `${e.token_hash}…` : '—'}</span>
        ),
    },
    { key: 'verdict', header: '结果', width: '120px', render: (e) => <Tag tone={VERDICT_TONE[e.verdict]}>{VERDICT_LABEL[e.verdict]}</Tag> },
    {
      key: 'actions',
      header: '',
      width: '56px',
      align: 'right',
      render: (e) =>
        e.ip && sourceQuality(e.ip) === 'recorded' ? (
          <Menu
            label={`${e.ip} 的操作`}
            triggerLabel={`${e.ip} 的操作`}
            triggerClassName={css.menuTrigger}
            trigger={<span aria-hidden="true">⋯</span>}
            align="end"
            entries={[
              { kind: 'item', key: 'deny', label: '把这个 IP 加入拦截名单', onSelect: () => addIP.mutate({ ip: e.ip, action: 'deny' }) },
              { kind: 'item', key: 'allow', label: '把这个 IP 加入放行名单', onSelect: () => addIP.mutate({ ip: e.ip, action: 'allow' }) },
            ]}
          />
        ) : null,
    },
  ]
  return (
    <Card
      flush
      title="最近命中的请求"
      subtitle="近 30 天的防御样本；同一分钟内重复命中只保留首条，放行不逐条记录"
      extra={
        <Select
          size="sm"
          aria-label="按结果筛选"
          emptyOption="全部结果"
          options={VERDICT_OPTIONS}
          value={verdict}
          onChange={(e) => {
            setVerdict(e.target.value)
            setOffset(0)
          }}
        />
      }
    >
      <QueryView query={list} rows={5} isEmpty={(d) => d.events.length === 0} empty={<p className={css.reasonRow}><span className={css.muted}>还没有请求命中规则。</span></p>}>
        {(d) => (
          <Table<GuardEvent>
            label="最近命中的请求"
            columns={columns}
            rows={d.events}
            rowKey={(e) => e.id}
            footer={
              d.total > PAGE ? <Pager inline total={d.total} limit={PAGE} offset={offset} onChange={setOffset} /> : <span className={css.footText}>共 {countText(d.total)} 条</span>
            }
          />
        )}
      </QueryView>
    </Card>
  )
}
