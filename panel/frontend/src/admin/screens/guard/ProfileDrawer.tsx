import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { noContent } from '../../../core/api'
import { formatCount, formatDateTime } from '../../../core/format'
import { navigate } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, Card, Drawer, EmptyValue, QueryView, Table, Tag, Time, useToast, type TableColumn } from '../../../ui'
import { AccountLink, IpLink, KvList, KvRow, TraceProvider, type TraceTarget } from '../../kit'
import { accessAccount, accessOutcomeLabel, accessTone } from '../security/access'
import { actionLabel } from '../security/logic'
import { useIPRecentActions } from '../security/queries'
import type { AccessItem } from '../security/schemas'
import { caseSchema, type AccountProfile, type IPProfile } from './behavior-schemas'
import { useAccountProfile, useCaseDetail, useIPProfile } from './behavior-queries'
import { CasePanel } from './CasePanel'
import { CASE_STATUS, caseTitle, evidenceText, VERDICT_NAME, v2DispositionLabel, v2DispositionTone } from './behavior-logic'
import { clientFamilyLabel, fetchResultLabel } from '../security/trace'
import { LoginSourcesCard, NodeIPCard, NodeUsageCards } from './NodeSideCards'
import { RequestNumber } from '../security/RequestNumber'
import { reasonLabel } from './logic'
import { useFailure, useIntentKey, useInvalidateGuard } from './queries'
import { V2EvidencePanel } from './V2EvidencePanel'
import css from './guard.module.css'
import { NETWORK_KIND_LABEL } from '../../network-kind'

export type ProfileTarget = TraceTarget
/** 抽屉里走过的一步：IP 或账号画像，或者从账号画像点进去的案件 */
type Step = ProfileTarget | { kind: 'case'; key: string }

/**
 * 溯源抽屉：IP 画像与账号画像互相跳转，记着走过的路，能退回上一个。
 * 外框挂一个给全后台的 IpLink / AccountLink 原地弹出（xiaobai 12-11）；溯源页自己也挂一个。
 * 立案后案件就在这里接着处理，不用关掉再去「案件」页找。
 * 卡里的 IpLink / AccountLink 经内层 TraceProvider 在卡内前进一层；去别的页面（用户详情、访问日志）先关卡再跳。
 */
export function ProfileDrawer({ start, onClose }: { start: ProfileTarget | null; onClose: () => void }) {
  const [trail, setTrail] = useState<Step[]>([])
  const [seen, setSeen] = useState<ProfileTarget | null>(null)
  if (start !== seen) {
    setSeen(start)
    setTrail(start ? [start] : [])
  }
  const cur = trail[trail.length - 1] ?? null
  const open = (t: Step) => setTrail((s) => [...s, t])
  const back = trail.length > 1 ? () => setTrail((s) => s.slice(0, -1)) : null
  const ip = useIPProfile(cur?.kind === 'ip' ? cur.key : null)
  const acc = useAccountProfile(cur?.kind === 'account' ? cur.key : null)
  const kase = useCaseDetail(cur?.kind === 'case' ? cur.key : null).data?.case
  const title =
    cur?.kind === 'ip' ? `来源 ${cur.key}` : cur?.kind === 'case' ? (kase ? caseTitle(kase) : '案件') : acc.data?.email || '账号'
  const leave = (path: string, query?: Record<string, string>) => {
    onClose()
    navigate(path, query ? { query } : undefined)
  }
  const extra = (
    <>
      {back && <Button size="sm" onClick={back}>返回上一个</Button>}
      {cur?.kind === 'account' && (
        <Button size="sm" variant="primary" onClick={() => leave(`/users/list/${encodeURIComponent(cur.key)}`)}>
          打开用户详情
        </Button>
      )}
    </>
  )
  return (
    <Drawer open={start !== null} onClose={onClose} title={title} subtitle={cur?.kind === 'case' && kase ? `${kase.email} · ${CASE_STATUS[kase.status] ?? kase.status}` : undefined} width={640} extra={extra}>
      <TraceProvider open={open} inDrawer>
        {cur?.kind === 'ip' && (
          <QueryView query={ip} rows={5} isEmpty={() => false} empty={null}>
            {(p) => <IPBody p={p} onOpen={open} onLeave={leave} />}
          </QueryView>
        )}
        {cur?.kind === 'account' && (
          <QueryView query={acc} rows={5} isEmpty={() => false} empty={null}>
            {(p) => <AccountBody key={p.user_id} p={p} onOpen={open} />}
          </QueryView>
        )}
        {cur?.kind === 'case' && <CasePanel id={cur.key} />}
      </TraceProvider>
    </Drawer>
  )
}

const LISTED_LABEL: Record<string, string> = { allow: '在订阅放行名单里', deny: '在订阅拦截名单里' }

type Leave = (path: string, query?: Record<string, string>) => void

function IPBody({ p, onOpen, onLeave }: { p: IPProfile; onOpen: (t: ProfileTarget) => void; onLeave: Leave }) {
  return (
    <div className={css.stack}>
      <KvList boxed>
        {p.geo.display && <KvRow label="归属地">{p.geo.display}</KvRow>}
        {p.owner && <KvRow label="归属单位">{p.owner}</KvRow>}
        <KvRow label="网络">{NETWORK_KIND_LABEL[p.net.kind] ?? p.net.kind}{p.net.as_name ? `（AS${p.net.asn} ${p.net.as_name}）` : ''}{p.net.country ? ` · ${p.net.country}` : ''}</KvRow>
        <KvRow label="拉取（近 7 天）">{formatCount(p.pulls)} 次，失败 {formatCount(p.failures)} 次</KvRow>
        <KvRow label="首次 / 最近"><Time at={p.first} variant="absolute" /> / <Time at={p.last} /></KvRow>
        <KvRow
          label="名单"
          action={
            <Button size="sm" variant="text" onClick={() => onLeave('/security/lists/lists')}>
              管理名单
            </Button>
          }
        >
          {p.listed ? (LISTED_LABEL[p.listed] ?? p.listed) : '不在名单里'}
        </KvRow>
      </KvList>
      <Card title="拉取记录关联的账号" subtitle="账号是订阅属主，不一定是使用者" flush>
        <Table<IPProfile['accounts'][number]>
          label="来源上的账号"
          rows={p.accounts}
          rowKey={(a) => a.user_id}
          columns={[
            { key: 'email', header: '账号', render: (a) => <button type="button" className={css.link} onClick={() => onOpen({ kind: 'account', key: a.user_id })}>{a.email || a.user_id.slice(0, 8)}</button> },
            { key: 'pulls', header: '次数', width: '70px', render: (a) => formatCount(a.pulls) },
            { key: 'v', header: '判定', width: '90px', render: (a) => (a.verdict ? <Tag tone="warn">{VERDICT_NAME[a.verdict] ?? a.verdict}</Tag> : <EmptyValue />) },
          ]}
        />
      </Card>
      <RecentActions ip={p.ip} onLeave={onLeave} />
      <Card title="客户端" flush>
        <p className={css.reasonRow}>{p.families.length ? p.families.map((f) => `${f.name} ${formatCount(f.n)}`).join(' · ') : '没有记录'}</p>
      </Card>
      {p.gateway_history.length > 0 && <GatewayHistoryCard rows={p.gateway_history} onOpen={onOpen} />}
      {p.node && <NodeIPCard node={p.node} onOpen={onOpen} />}
      <EventList events={p.events} />
    </div>
  )
}

/** 这个 IP 上的登录、注册、下单、支付、后台操作等（审计），拉取与防御事件各有自己的卡 */
function RecentActions({ ip, onLeave }: { ip: string; onLeave: Leave }) {
  const q = useIPRecentActions(ip)
  const columns: TableColumn<AccessItem>[] = [
    { key: 'at', header: '时间', hideOnMobile: true, width: '140px', render: (e) => <Time at={e.occurred_at} variant="absolute" className={css.mono} /> },
    { key: 'action', header: '操作', render: (e) => <>{actionLabel(e.action ?? '')}<small className="m-only">{formatDateTime(e.occurred_at)}</small></> },
    {
      key: 'account',
      header: '账号',
      render: (e) => {
        const a = accessAccount(e)
        return <>{a.prefix}<AccountLink id={a.userId} email={a.label} /></>
      },
    },
    {
      key: 'outcome',
      header: '结果',
      width: '90px',
      render: (e) => {
        const tone = accessTone(e)
        return tone === 'bad' || tone === 'warn' ? <Tag tone={tone === 'bad' ? 'danger' : 'warn'}>{accessOutcomeLabel(e)}</Tag> : accessOutcomeLabel(e)
      },
    },
  ]
  return (
    <Card
      title="最近操作"
      subtitle="登录、注册、下单、支付等，最近 20 条"
      extra={
        <Button size="sm" variant="text" onClick={() => onLeave('/security/logs/access', { ip })}>
          全部记录
        </Button>
      }
      flush
    >
      <QueryView query={q} rows={3} isEmpty={(d) => d.length === 0} empty={<p className={css.reasonRow}>这个 IP 上没有操作记录</p>}>
        {(rows) => <Table label="这个 IP 的最近操作" rows={rows} rowKey={(e) => `${e.occurred_at}|${e.action ?? ''}|${e.request_id ?? ''}|${e.user_id ?? e.target_user_id ?? ''}`} columns={columns} />}
      </QueryView>
    </Card>
  )
}

function GatewayHistoryCard({ rows, onOpen }: { rows: IPProfile['gateway_history']; onOpen: (t: ProfileTarget) => void }) {
  return <Card title="旧系统网关历史" subtitle="只读归档，不参与当前风控" flush>
    <Table label="IP 网关历史" rows={rows} rowKey={(r) => r.source_id} columns={[
      { key: 'at', header: '时间', width: '140px', render: (r) => <Time at={r.at} variant="absolute" className={css.mono} /> },
      { key: 'kind', header: '类型', width: '80px', hideOnMobile: true, render: (r) => r.kind },
      { key: 'account', header: '账号', render: (r) => r.user_id ? <button type="button" className={css.link} onClick={() => onOpen({ kind: 'account', key: r.user_id! })}>查看账号</button> : '未关联' },
      { key: 'summary', header: '记录', render: (r) => <>{r.summary}<RequestNumber id={r.request_id} /></> },
    ]} />
  </Card>
}

function EventList({ events }: { events: IPProfile['events'] }) {
  const columns: TableColumn<IPProfile['events'][number]>[] = [
    { key: 'at', header: '时间', hideOnMobile: true, width: '140px', render: (e) => <Time at={e.at} variant="absolute" className={css.mono} /> },
    { key: 'reason', header: '原因', render: (e) => <>{reasonLabel(e.reason)}<small className="m-only">{formatDateTime(e.at)}</small><RequestNumber id={e.request_id} /></> },
  ]
  return (
    <Card title="防御事件" subtitle="最近 30 天" flush>
      <Table label="防御事件" columns={columns} rows={events} rowKey={(e) => e.id} />
    </Card>
  )
}

function AccountBody({ p, onOpen }: { p: AccountProfile; onOpen: (t: Step) => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const reviewIntent = useIntentKey()
  const caseIntent = useIntentKey()
  const review = useMutation({
    mutationFn: (value: string) => {
      const body = { review: value }
      return api.post(`v1/guard/verdicts/${p.user_id}/review`, noContent, { body, idempotencyKey: reviewIntent.keyFor([p.user_id, body]) })
    },
    onSuccess: () => {
      reviewIntent.reset()
      toast('已记录')
      void invalidate()
    },
    onError: (e) => fail(e, { intent: reviewIntent }),
  })
  const openCase = useMutation({
    mutationFn: () => {
      const body = { user_id: p.user_id, title: '', note: '' }
      return api.post('v1/guard/cases', caseSchema, { body, idempotencyKey: caseIntent.keyFor(body) })
    },
    onSuccess: () => {
      caseIntent.reset()
      toast('已立案')
      void invalidate()
    },
    onError: (e) => fail(e, { intent: caseIntent }),
  })
  // 跳进案件写在这次调用上而不是 mutation 上：结果回来前换了账号或关了抽屉，就不把人带进上一个账号的案件
  const startCase = () => openCase.mutate(undefined, { onSuccess: (created) => onOpen({ kind: 'case', key: created.id }) })
  const v = p.verdict
  const hasV2 = Boolean(v && (v.v2_evidence || v.archive_only_note || v.disposition || v.leak_score > 0 || v.abuse_score > 0 || v.resell_score > 0))
  return (
    <div className={css.stack}>
      <Card
        title="行为判定"
        extra={v ? <Tag tone={v2DispositionTone(v)}>{v2DispositionLabel(v)}</Tag> : undefined}
        footer={
          v ? (
            <>
              <Button size="sm" busy={review.isPending} onClick={() => review.mutate('confirmed')}>确认违规</Button>
              <Button size="sm" busy={review.isPending} onClick={() => review.mutate('false_positive')}>标记误报（30 天）</Button>
              {v.open_case ? (
                <Button size="sm" variant="primary" onClick={() => onOpen({ kind: 'case', key: v.open_case! })}>处理案件</Button>
              ) : (
                <Button size="sm" variant="primary" busy={openCase.isPending} onClick={startCase}>立案</Button>
              )}
              {/* 复核后才有，放最后：插在中间会把「立案」顶走 */}
              {v.review && <Button size="sm" busy={review.isPending} onClick={() => review.mutate('')}>撤销复核</Button>}
            </>
          ) : undefined
        }
      >
        {v ? (
          <div className={css.stack}>
            <p className={css.faint}>风险分 {v.score}，命中 {v.rules} 条{v.strong ? '（含强信号）' : ''}。{v.review ? `已复核：${v.review === 'confirmed' ? '确认违规' : '误报'}。` : ''}</p>
            {v.hits.map((h) => (
              <div key={h.code}>
                <strong>{h.name}</strong> <span className={css.muted}>{h.family} · +{h.score} · 自 <Time at={h.since} variant="absolute" /></span>
                <p className={`${css.faint} ${css.mono}`}>{evidenceText(h.evidence)}</p>
              </div>
            ))}
          </div>
        ) : (
          <p className={css.faint}>目前没有被行为规则标记。</p>
        )}
      </Card>
      {v && hasV2 && (
        <Card title="三轨评分与清洗证据" extra={<Tag tone={v2DispositionTone(v)}>{v2DispositionLabel(v)}</Tag>}>
          <V2EvidencePanel
            bare
            evidence={v.v2_evidence}
            archiveOnlyNote={v.archive_only_note}
            scores={{ leak: v.leak_score, abuse: v.abuse_score, resell: v.resell_score, primary: v.primary_track }}
          />
        </Card>
      )}
      {p.cases.length > 0 && (
        <Card title="案件" flush>
          {p.cases.map((c) => (
            <div key={c.id} className={css.reasonRow}>
              <button type="button" className={css.link} onClick={() => onOpen({ kind: 'case', key: c.id })}>{caseTitle(c)}</button>
              <span className={css.muted}>{CASE_STATUS[c.status] ?? c.status}</span>
            </div>
          ))}
        </Card>
      )}
      <Card title="AI 画像" extra={<Tag>待接入</Tag>}>
        {/* 用户 11-10 定：先留位置，接不接外部模型以后再定；接入时只传脱敏汇总，判定是固定结构，只作参考不自动处置 */}
        <p className={css.faint}>还没有接入。</p>
      </Card>
      <Card title="来源 IP" flush>
        <Table<AccountProfile['ips'][number]>
          label="账号的来源"
          rows={p.ips}
          rowKey={(i) => i.ip}
          columns={[
            { key: 'ip', header: 'IP', render: (i) => <button type="button" className={`${css.link} ${css.mono}`} onClick={() => onOpen({ kind: 'ip', key: i.ip })}>{i.ip}</button> },
            { key: 'net', header: '网络', hideOnMobile: true, render: (i) => NETWORK_KIND_LABEL[i.net.kind] ?? i.net.kind },
            { key: 'pulls', header: '次数', width: '70px', render: (i) => formatCount(i.pulls) },
            { key: 'last', header: '最近', width: '140px', render: (i) => <Time at={i.last} /> },
          ]}
        />
      </Card>
      {p.node && <NodeUsageCards node={p.node} onOpen={onOpen} />}
      {p.gateway_history.length > 0 && <GatewayHistoryCard rows={p.gateway_history} onOpen={onOpen} />}
      {p.logins.length > 0 && <LoginSourcesCard logins={p.logins} />}
      <Card title="最近订阅拉取" flush>
        <Table label="账号最近订阅拉取" rows={p.recent} rowKey={(r) => `${r.at}-${r.ip}-${r.request_id ?? ''}`} columns={[
          { key: 'at', header: '时间', width: '140px', hideOnMobile: true, render: (r) => <Time at={r.at} variant="absolute" className={css.mono} /> },
          { key: 'ip', header: '来源 IP', render: (r) => <><span className={css.mono}><IpLink ip={r.ip} /></span><small className="m-only">{formatDateTime(r.at)}</small></> },
          { key: 'family', header: '客户端', hideOnMobile: true, render: (r) => clientFamilyLabel(r.family) || <EmptyValue /> },
          { key: 'result', header: '拉取结果', render: (r) => <>{fetchResultLabel(r.result)}<small className="m-only">{clientFamilyLabel(r.family) || <EmptyValue />}</small><RequestNumber id={r.request_id} /></> },
        ]} />
      </Card>
      <Card title="每日拉取" subtitle="最近 31 天" flush>
        <Table<AccountProfile['daily'][number]>
          label="每日拉取"
          rows={p.daily}
          rowKey={(d) => d.day}
          columns={[
            { key: 'day', header: '日期', render: (d) => d.day },
            { key: 'p', header: '拉取', render: (d) => formatCount(d.pulls) },
            { key: 'f', header: '失败', render: (d) => formatCount(d.failures) },
            { key: 'i', header: '不同 IP', render: (d) => d.ips },
          ]}
        />
      </Card>
    </div>
  )
}
