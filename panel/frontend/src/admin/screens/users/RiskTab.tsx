import { useState } from 'react'
import { formatCount } from '../../../core/format'
import { href, navigate } from '../../../core/router'
import { Button, Empty, EmptyValue, QueryView, Reveal, Table, Tag, Time } from '../../../ui'
import { Callout, cx, IpLink, KvList, KvRow, SectionTitle } from '../../kit'
import { TERM_HINT } from '../security/logic'
import { clientFamilyLabel, fetchResultLabel, networkLabel } from '../security/trace'
import { useUserProfile, type UserDetail } from './queries'
import type { UserProfile } from './schemas'
import { RequestNumber } from '../security/RequestNumber'
import { defenseAsnText, defenseBandTone, defenseEvidenceTitle, defenseKindText, defenseKindTone, defenseLevelTone, defenseRiskText, defenseRuleText } from './defense'
import css from './Detail.module.css'
import { recentIps } from './detail'
import { defenseSummary } from './defense'
import { LOGIN_IPS_WARN, loginIps7d, PROFILE_RISK_VIEW } from './logic'

export function RiskTab({ d, now }: { d: UserDetail; now: Date }) {
  const q = useUserProfile(d.id)
  const [showFetchIp, setShowFetchIp] = useState(false)
  return (
    <QueryView query={q} rows={4} isEmpty={() => false} empty={null}>
      {(p) => {
        const risk = PROFILE_RISK_VIEW[p.risk]
        const ipCount = loginIps7d(p.ips, now)
        const ipWarn = ipCount >= LOGIN_IPS_WARN
        const shared = p.related.length > 0
        return (
          <>
            <section>
              <SectionTitle
                action={
                  <a className={css.link} href={href('/security/logs/audit', { q: d.id })}>
                    看审计记录 →
                  </a>
                }
              >
                评估
              </SectionTitle>
              <KvList boxed labelWidth={140}>
                <KvRow label="风险等级">
                  <Tag tone={risk.tone} title={TERM_HINT.clusterRisk}>
                    {risk.label}
                  </Tag>{' '}
                  <span className={css.muted}>按共用 IP 推出，与风控同一规则</span>
                </KvRow>
                <KvRow label="注册 IP">
                  <span className={css.mono}>{p.registered_ip || '无记录'}</span>
                  {p.registered_geo && <span className={css.muted}> {p.registered_geo}</span>}{' '}
                  {p.registered_overseas && (
                    <Tag tone="warn" title="注册 IP 在境外。用户开着 VPN 注册很常见，所以只是观察线索，不改风险等级；结合共用 IP、拉取来源数一起判断。">
                      境外注册
                    </Tag>
                  )}
                </KvRow>
                <KvRow label="近 7 天用过的 IP">
                  <span className={ipWarn ? css.warn : undefined}>{ipCount} 个</span>
                </KvRow>
                <KvRow label="共享 IP 聚类">
                  {shared ? (
                    <span className={risk.tone === 'danger' ? css.danger : css.warn}>与 {p.related.length} 个账号共用</span>
                  ) : (
                    <>
                      无<span className={css.muted}>（近 90 天用过的 IP 都没有别的账号用过）</span>
                    </>
                  )}
                </KvRow>
              </KvList>
            </section>

            {shared && <SharedAccounts key={d.id} accounts={p.related} />}

            <section>
              <SectionTitle
                hint="登录、改密码、下单等本人操作 · 按最近一次出现排序"
                action={
                  <a className={css.link} href={href('/security/logs/access', { view: 'login', user: d.id })}>
                    看登录记录 →
                  </a>
                }
              >
                最近使用的 IP
              </SectionTitle>
              <Table
                boxed
                label="最近使用的 IP"
                rows={recentIps(p.ips)}
                rowKey={(r) => r.ip}
                empty={<Empty bare title="还没有登录记录" description="用户登录后，这里会列出出口 IP。" />}
                columns={[
                  { key: 'ip', header: 'IP', mono: true, render: (r) => <IpLink ip={r.ip} /> },
                  {
                    key: 'geo',
                    header: '归属地',
                    hideOnMobile: true,
                    render: (r) => [r.geo, networkLabel(r.network_kind)].filter(Boolean).join(' · ') || <EmptyValue />,
                  },
                  { key: 'count', hideOnMobile: true, header: '次数', align: 'right', render: (r) => r.count },
                  { key: 'first', hideOnMobile: true, header: '首次', render: (r) => <Time at={r.first} variant="absolute" className={css.muted} /> },
                  { key: 'last', header: '最近', align: 'right', render: (r) => <Time at={r.last} now={now} className={css.muted} /> },
                  {
                    key: 'accounts',
                    hideOnMobile: true,
                    header: '同 IP 账号',
                    align: 'right',
                    render: (r) =>
                      r.risk ? (
                        <>
                          {r.accounts} <Tag tone={PROFILE_RISK_VIEW[r.risk].tone}>{PROFILE_RISK_VIEW[r.risk].label}</Tag>
                        </>
                      ) : (
                        r.accounts
                      ),
                  },
                ]}
              />
            </section>

            <section>
              <SectionTitle
                hint="最近 30 天 · 按被封与风险排序"
                action={
                  <a className={css.link} href={href('/security/protect/node')}>
                    去节点防御 →
                  </a>
                }
              >
                节点防御
              </SectionTitle>
              {p.defense.sources.length > 0 && (
                <div className={css.defenseHead}>
                  <Tag tone={defenseBandTone(p.defense.worst)}>{defenseSummary(p.defense)}</Tag>
                  <span className={css.muted}>
                    分数越高越像机器；认证成功过会拉低分数。封禁由节点在本地执行，解封按到期时间自动解除，也可在「节点防御 › 拦截规则」里撤销。
                  </span>
                </div>
              )}
              <Table
                boxed
                label="节点防御"
                rows={p.defense.sources}
                rowKey={(r) => r.source}
                empty={
                  <Empty
                    bare
                    title="这些 IP 在节点上没有防御记录"
                    description="用户还没连过节点，或者连上后一直正常使用（认证成功的连接不算探测）。连过之后这里会显示节点判定的网络归类、风险分与封禁状态。"
                  />
                }
                columns={[
                  {
                    key: 'source',
                    header: '来源',
                    mono: true,
                    render: (r) => (
                      <span className={css.sourceCell}>
                        <span>{r.source}</span>
                        <span className={css.mobileTags}>
                          <Tag tone={defenseKindTone(r.kind)}>{defenseKindText(r.kind, r.domestic)}</Tag>
                          {/* 窄屏省掉「风险」两个字：来源格就那么宽，宁可一行放下 */}
                          {r.band !== '' && <Tag tone={defenseBandTone(r.band)}>{defenseRiskText(r)}</Tag>}
                        </span>
                      </span>
                    ),
                  },
                  {
                    key: 'kind',
                    header: '网络',
                    hideOnMobile: true,
                    render: (r) => (
                      <span className={css.net} title={defenseAsnText(r)}>
                        <Tag tone={defenseKindTone(r.kind)}>{defenseKindText(r.kind, r.domestic)}</Tag>
                        <span className={css.netAsn}>{defenseAsnText(r)}</span>
                      </span>
                    ),
                  },
                  {
                    key: 'risk',
                    header: '风险',
                    hideOnMobile: true,
                    render: (r) =>
                      r.band === '' ? (
                        <span className={css.muted}>没有画像</span>
                      ) : (
                        <span title={defenseEvidenceTitle(r)}>
                          <Tag tone={defenseBandTone(r.band)}>{defenseRiskText(r)}</Tag>
                        </span>
                      ),
                  },
                  {
                    key: 'rule',
                    header: '处置',
                    render: (r) =>
                      r.blocked ? (
                        <Tag tone={defenseLevelTone(r.level)}>{defenseRuleText(r, now)}</Tag>
                      ) : (
                        <span className={css.muted}>未封禁</span>
                      ),
                  },
                  { key: 'events', header: '事件', align: 'right', hideOnMobile: true, render: (r) => <span className="num">{formatCount(r.events)}</span> },
                  {
                    key: 'last',
                    header: '最近',
                    align: 'right',
                    render: (r) => <Time at={r.last_seen} now={now} className={css.muted} />,
                  },
                ]}
              />
            </section>

            <section>
              <SectionTitle
                hint={`近 7 天 ${p.fetch_sources_7d} 个来源 · 最近 ${p.fetches.length} 次`}
                action={
                  <Button size="sm" variant="text" onClick={() => setShowFetchIp((v) => !v)}>
                    {showFetchIp ? '隐藏' : '显示完整 IP'}
                  </Button>
                }
              >
                最近订阅拉取
              </SectionTitle>
              <Table
                boxed
                label="最近订阅拉取"
                rows={p.fetches}
                rowKey={(r) => `${r.at}-${r.ip}-${r.ua}`}
                empty={<Empty bare title="还没有订阅拉取" description="用户在客户端更新订阅后，这里会列出来源与客户端。" />}
                columns={[
                  {
                    key: 'ip',
                    header: 'IP',
                    // 按完整的 IPv4 留宽：点「显示完整 IP」时右边几列不跟着挪
                    width: '148px',
                    mono: true,
                    render: (r) => {
                      if (!r.ip) return <EmptyValue />
                      const shown = showFetchIp ? r.ip : maskIp(r.ip)
                      return showFetchIp ? <IpLink ip={r.ip}>{shown}</IpLink> : shown || <EmptyValue />
                    },
                  },
                  {
                    key: 'family',
                    header: '客户端',
                    hideOnMobile: true,
                    render: (r) => <FetchClient family={r.family} ua={r.ua} />,
                  },
                  {
                    key: 'request',
                    header: '请求关联',
                    width: '132px',
                    hideOnMobile: true,
                    render: (r) => <RequestNumber id={r.request_id} />,
                  },
                  {
                    key: 'result',
                    header: '结果',
                    render: (r) => <><span>{fetchResultLabel(r.result)}</span><div className="m-only"><FetchClient family={r.family} ua={r.ua} /><RequestNumber id={r.request_id} /></div></>,
                  },
                  {
                    key: 'at',
                    header: '时间',
                    align: 'right',
                    render: (r) => <Time at={r.at} now={now} className={css.muted} />,
                  },
                ]}
              />
            </section>

            {!shared && (
              <Callout action={<Button size="sm" variant="text" onClick={() => navigate('/security/todo/risk')}>去风控</Button>}>
                这个用户的出口 IP 没有和其他账号共用。共用情况在「安全 › 待处理 › 风控」里按 IP 汇总。
              </Callout>
            )}
          </>
        )
      }}
    </QueryView>
  )
}

/** 收起时露几个：12 在一到四列下都排得满 */
const SHARED_SHOWN = 12

/** 共用出口 IP 的账号：分列排，先露 12 个；「展开」在名单上方，展开后它自己不挪位 */
function SharedAccounts({ accounts }: { accounts: UserProfile['related'] }) {
  const [open, setOpen] = useState(false)
  const rest = accounts.slice(SHARED_SHOWN)
  const link = (r: UserProfile['related'][number]) => (
    <a key={r.id} className={css.link} href={href(`/users/list/${encodeURIComponent(r.id)}/risk`)}>
      {r.email}
    </a>
  )
  return (
    <section>
      <SectionTitle
        action={
          <a className={css.link} href={href('/security/todo/risk')}>
            去风控处置 →
          </a>
        }
      >
        共用 IP 的账号
      </SectionTitle>
      <div className={css.sharedBox}>
        <div className={css.sharedHead}>
          <span className={css.muted}>近 90 天用过同一个出口 IP，可能是家人、同事，也可能是批量注册。</span>
          {rest.length > 0 && (
            <Button size="sm" variant="text" aria-expanded={open} onClick={() => setOpen((v) => !v)}>
              {open ? '收起' : `展开其余 ${rest.length} 个`}
            </Button>
          )}
        </div>
        <div className={css.sharedList}>{accounts.slice(0, SHARED_SHOWN).map(link)}</div>
        <Reveal open={open} className={cx(css.sharedList, css.sharedRest)}>
          {rest.map(link)}
        </Reveal>
      </div>
    </section>
  )
}

/** 订阅拉取的客户端：客户端系列写在上面，完整 User-Agent 写在下面（过长折行，悬停可看全文）。 */
export function FetchClient({ family, ua }: { family: string; ua: string }) {
  const label = clientFamilyLabel(family) || <EmptyValue />
  if (!ua) return <>{label}</>
  return (
    <>
      <div>{label}</div>
      <div className={`${css.muted} ${css.uaText}`} title={ua}>{ua}</div>
    </>
  )
}

/** 与 identity/service/trace.go 的 maskIP 同口径 */
function maskIp(ip: string): string {
  let s = ip.trim()
  if (!s) return ''
  if (s.toLowerCase().startsWith('::ffff:')) s = s.slice(7)
  if (s.includes('.') && /^\d+\.\d+\.\d+\.\d+$/.test(s)) {
    const [a, b] = s.split('.')
    return `${a}.${b}.*.*`
  }
  if (s.includes(':')) {
    const parts = s.split(':')
    if (parts.length >= 2) return `${parts[0]}:${parts[1]}:*`
  }
  return '*'
}
