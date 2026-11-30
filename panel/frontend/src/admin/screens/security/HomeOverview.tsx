import { useState } from 'react'
import { formatCount, relativeTime } from '../../../core/format'
import { href, type RouteQuery } from '../../../core/router'
import { Card, QueryView, Segmented } from '../../../ui'
import { useNow } from '../../kit'
import { useGuardOverview, useGuardTop } from '../guard/queries'
import { useAlertCount } from './alertsQueries'
import { barPct, homeReasons, homeTotals } from './home'
import css from './home.module.css'

const BLOCKED: RouteQuery = { view: 'blocked' }

const WINDOWS = [
  { value: '24', label: '24 小时' },
  { value: '168', label: '7 天' },
] as const

/**
 * 安全中心首页的「防御概况」（2026-11-13，用户「做第 3 步」，对照订阅网关的总览）：
 * 这段时间拦了多少、为什么拦、被拦最多的账号与 IP、待确认告警；每个数字都是链接，点了直接去明细。
 */
export function HomeOverview() {
  const [hours, setHours] = useState(24)
  const overview = useGuardOverview(hours)
  const top = useGuardTop(hours)
  const alerts = useAlertCount() ?? 0
  const now = useNow()
  return (
    <Card
      title="防御概况"
      subtitle={hours === 24 ? '最近 24 小时，订阅与网站入口合计' : '最近 7 天，订阅与网站入口合计'}
      extra={<Segmented size="sm" label="统计窗口" options={WINDOWS} value={String(hours)} onChange={(v) => setHours(Number(v))} />}
    >
      <QueryView query={overview} rows={3} isEmpty={() => false} empty={null}>
        {(o) => {
          const t = homeTotals(o.scope)
          const reasons = homeReasons(o.scope)
          return (
            <div className={css.body}>
              <div className={css.tiles} role="group" aria-label="防御合计">
                <Tile label="已拦下" value={t.blocked} to="/security/logs/access" query={BLOCKED} hint="已拦与给了假订阅，看被拦截的请求" />
                <Tile label="要求先验证" value={t.challenged} to="/security/logs/access" query={BLOCKED} hint="先过人机验证才放行的请求" />
                {(o.mode === 'monitor' || t.would > 0) && <Tile label="本应拦（只记录）" value={t.would} to="/security/protect/sub" hint="只记录模式下本该处置的请求" warn={o.mode === 'monitor'} />}
                <Tile label="待确认告警" value={alerts} to="/security/logs/alerts" hint="告警中心里还没确认的" warn={alerts > 0} />
              </div>
              <div className={css.cols}>
                <section className={css.col} aria-label="命中原因">
                  <h3 className={css.colHead}>
                    命中原因
                    <a className={css.more} href={href('/security/protect/sub')}>
                      看详情
                    </a>
                  </h3>
                  {reasons.length === 0 ? (
                    <p className={css.empty}>这段时间没有请求命中规则。</p>
                  ) : (
                    <ol className={css.list}>
                      {reasons.map((r) => (
                        <li key={r.reason} className={css.row}>
                          <span className={css.name} title={r.label}>
                            {r.label}
                          </span>
                          <span className={css.n}>{formatCount(r.n)}</span>
                          <span className={css.bar} aria-hidden="true">
                            <span style={{ width: `${r.pct}%` }} />
                          </span>
                        </li>
                      ))}
                    </ol>
                  )}
                </section>
                <QueryView query={top} rows={3} isEmpty={() => false} empty={null}>
                  {(tp) => (
                    <>
                      <section className={css.col} aria-label="被拦最多的账号">
                        <h3 className={css.colHead}>被拦最多的账号</h3>
                        {tp.accounts.length === 0 ? (
                          <p className={css.empty}>{tp.unknown_token_hits > 0 ? `带的链接都认不出是谁的（${formatCount(tp.unknown_token_hits)} 条，多是乱猜的）。` : '没有认得出的账号被拦。'}</p>
                        ) : (
                          <ol className={css.list}>
                            {tp.accounts.slice(0, 5).map((a) => (
                              <li key={a.user_id} className={css.row}>
                                <a className={css.name} href={href('/security/todo/trace', { account: a.user_id })} title={`溯源 ${a.email || a.user_id}${a.tokens > 1 ? `（${a.tokens} 个链接被拦）` : ''}`}>
                                  {a.email || '已注销的账号'}
                                </a>
                                <span className={css.n} title={`最近一次 ${relativeTime(a.last, now)}`}>
                                  {formatCount(a.hits)}
                                </span>
                                <span className={css.bar} aria-hidden="true">
                                  <span style={{ width: `${barPct(a.hits, tp.accounts[0]!.hits)}%` }} />
                                </span>
                              </li>
                            ))}
                          </ol>
                        )}
                      </section>
                      <section className={css.col} aria-label="被拦最多的 IP">
                        <h3 className={css.colHead}>被拦最多的 IP</h3>
                        {tp.ips.length === 0 ? (
                          <p className={css.empty}>这段时间没有来源被拦。</p>
                        ) : (
                          <ol className={css.list}>
                            {tp.ips.slice(0, 5).map((p) => (
                              <li key={p.ip} className={css.row}>
                                <a className={`${css.name} ${css.mono}`} href={href('/security/todo/trace', { ip: p.ip })} title={`溯源 ${p.ip}${p.geo ? ` · ${p.geo}` : ''}`}>
                                  {p.ip}
                                  {p.geo && <span className={css.geo}> · {p.geo}</span>}
                                </a>
                                <span className={css.n} title={`最近一次 ${relativeTime(p.last, now)}`}>
                                  {formatCount(p.hits)}
                                </span>
                                <span className={css.bar} aria-hidden="true">
                                  <span style={{ width: `${barPct(p.hits, tp.ips[0]!.hits)}%` }} />
                                </span>
                              </li>
                            ))}
                          </ol>
                        )}
                      </section>
                    </>
                  )}
                </QueryView>
              </div>
              <p className={css.foot}>排行按事件条数算：同一来源一分钟内重复命中只记一条。点账号或 IP 打开溯源画像。</p>
            </div>
          )
        }}
      </QueryView>
    </Card>
  )
}

function Tile({ label, value, to, query, hint, warn = false }: { label: string; value: number; to: string; query?: RouteQuery; hint: string; warn?: boolean }) {
  return (
    <a className={warn ? `${css.tile} ${css.tileWarn}` : css.tile} href={href(to, query)} title={hint}>
      <span className={css.tileLabel}>{label}</span>
      <span className={css.tileValue}>{formatCount(value)}</span>
    </a>
  )
}
