import { formatBytes, formatDateTime } from '../../../core/format'
import { Card, Table, Tag } from '../../../ui'
import { KvList, KvRow } from '../../kit'
import type { AccountProfile, IPProfile } from './behaviorSchemas'
import { BAND_NAME } from './behaviorLogic'
import { kindLabel } from './logic'
import type { ProfileTarget } from './ProfileDrawer'
import css from './guard.module.css'

type NodeIP = NonNullable<IPProfile['node']>
type NodeUsage = NonNullable<AccountProfile['node']>

/** IP 画像的节点侧：这个来源在节点上被怎么判过，以及哪些账号的设备用过它 */
export function NodeIPCard({ node, onOpen }: { node: NodeIP; onOpen: (t: ProfileTarget) => void }) {
  const d = node.defense
  return (
    <Card title="节点侧" subtitle="节点防御层的记录；账号由设备键反查（近 30 天）" flush={node.holders.length > 0 && !d}>
      {d && (
        <KvList boxed>
          <KvRow label="探测事件（近 30 天）">{d.events} 条{d.last_seen ? `，最近 ${formatDateTime(d.last_seen)}` : ''}</KvRow>
          <KvRow label="节点上的处置">{d.blocked ? <Tag tone="danger">已封（L{d.level}）</Tag> : '没有生效的封禁'}</KvRow>
          <KvRow label="风险画像">{d.band ? `${BAND_NAME[d.band] ?? d.band}（${d.score} 分）` : '没有画像'}</KvRow>
        </KvList>
      )}
      <Table<NodeIP['holders'][number]>
        label="在节点上用过它的账号"
        rows={node.holders}
        rowKey={(h) => h.user_id}
        columns={[
          { key: 'email', header: '账号', render: (h) => <button type="button" className={css.link} onClick={() => onOpen({ kind: 'account', key: h.user_id })}>{h.email || h.user_id.slice(0, 8)}</button> },
          { key: 'days', header: '天数', width: '70px', render: (h) => h.days },
          { key: 'nodes', header: '节点数', width: '80px', hideOnMobile: true, render: (h) => h.nodes },
          { key: 'last', header: '最近', width: '140px', render: (h) => <span className={css.mono}>{formatDateTime(h.last)}</span> },
        ]}
      />
    </Card>
  )
}

/** 账号画像的节点侧：每天的设备数与流量、用到的节点、拉取来源里被节点防御层记过的 */
export function NodeUsageCards({ node, onOpen }: { node: NodeUsage; onOpen: (t: ProfileTarget) => void }) {
  return (
    <>
      {node.flagged.length > 0 && (
        <Card title="被节点防御层记过的来源" subtitle="这个账号拉订阅用过的地址，在节点上有探测记录或被封" flush>
          <Table<NodeUsage['flagged'][number]>
            label="被记过的来源"
            rows={node.flagged}
            rowKey={(f) => f.ip}
            columns={[
              { key: 'ip', header: 'IP', render: (f) => <button type="button" className={`${css.link} ${css.mono}`} onClick={() => onOpen({ kind: 'ip', key: f.ip.replace(/\/64$/, '') })}>{f.ip}</button> },
              { key: 'events', header: '事件', width: '70px', render: (f) => f.events },
              { key: 'state', header: '处置', width: '90px', render: (f) => (f.blocked ? <Tag tone="danger">已封</Tag> : '—') },
              { key: 'band', header: '画像', width: '110px', hideOnMobile: true, render: (f) => (f.band ? (BAND_NAME[f.band] ?? f.band) : '—') },
            ]}
          />
        </Card>
      )}
      <Card title="节点使用" subtitle="近 31 天。来源地址数 = 当天在节点上出现的不同地址（手机换网也会增加）" flush>
        <Table<NodeUsage['days'][number]>
          label="每日节点使用"
          rows={[...node.days].reverse()}
          rowKey={(d) => d.day}
          columns={[
            { key: 'day', header: '日期', render: (d) => d.day },
            { key: 'devices', header: '来源地址数', render: (d) => d.devices },
            { key: 'nodes', header: '节点数', render: (d) => d.nodes },
            { key: 'bytes', header: '流量', render: (d) => formatBytes(d.bytes) },
          ]}
        />
      </Card>
      <Card title="用到的节点" flush>
        <Table<NodeUsage['nodes'][number]>
          label="用到的节点"
          rows={node.nodes}
          rowKey={(n) => n.node_id}
          columns={[
            { key: 'name', header: '节点', render: (n) => n.name },
            { key: 'days', header: '天数', width: '70px', render: (n) => n.days },
            { key: 'devices', header: '来源地址', width: '90px', hideOnMobile: true, render: (n) => n.devices },
            { key: 'bytes', header: '流量', width: '100px', render: (n) => formatBytes(n.bytes) },
            { key: 'last', header: '最近', width: '140px', render: (n) => <span className={css.mono}>{formatDateTime(n.last)}</span> },
          ]}
        />
      </Card>
    </>
  )
}

/** 账号画像的登录与注册来源：只有归类结果（运营商、国家、网络性质），没有 IP */
export function LoginSourcesCard({ logins }: { logins: AccountProfile['logins'] }) {
  return (
    <Card title="登录与注册来源" subtitle="登录或注册成功时按离线库归类后记下，不存 IP；只有功能上线之后的登录才有记录" flush>
      <Table<AccountProfile['logins'][number]>
        label="登录与注册来源"
        rows={logins}
        rowKey={(l) => `${l.asn}-${l.country}`}
        columns={[
          { key: 'asn', header: '运营商号', width: '110px', render: (l) => <span className={css.mono}>{l.asn > 0 ? `AS${l.asn}` : '—'}</span> },
          { key: 'country', header: '国家', width: '80px', render: (l) => l.country || '—' },
          { key: 'kind', header: '网络', hideOnMobile: true, render: (l) => kindLabel(l.kind) },
          { key: 'registered', header: '', width: '70px', render: (l) => (l.registered ? <Tag>注册</Tag> : null) },
          { key: 'hits', header: '次数', width: '70px', render: (l) => l.hits },
          { key: 'last', header: '最近', width: '150px', render: (l) => <span className={css.mono}>{formatDateTime(l.last_at)}</span> },
        ]}
      />
    </Card>
  )
}
