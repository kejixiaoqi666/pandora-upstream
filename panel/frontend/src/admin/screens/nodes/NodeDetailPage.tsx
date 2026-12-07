import { href, navigate, useHashLocation } from '../../../core/router'
import { formatBytes } from '../../../core/format'
import { Empty, QueryView, Region, Tag } from '../../../ui'
import { bannerOf } from './diagnose'
import { DetailPage, SideFact, SideFacts, StatusDot, useNow, type StatusTone, StatusBanner } from '../../kit'
import css from './detail.module.css'
import { addressLabel, nodeState, protocolLabel } from './logic'
import { poolNamesText } from './basic-form'
import { NodeCopyAction } from './NodeCopy'
import { NodeIdentity } from './NodeIdentity'
import { NodeMonitor } from './NodeMonitor'
import { NodeHeaderAction, NodeOps } from './NodeOps'
import { NodeProtocol } from './NodeProtocol'
import { NodeSettings } from './NodeSettings'
import { runState, certBadge } from './runtime'
import { useNodeDetail, useNodes } from './queries'
import type { NodeRow } from './schemas'
import { trafficUsageLabel } from './xb'

export const DETAIL_TABS = [
  ['metrics', '概览'],
  ['proto', '协议参数'],
  ['settings', '设置'],
  ['ops', '身份与操作'],
] as const
export type DetailTab = (typeof DETAIL_TABS)[number][0]

/** nodeState 的 tone（ok / danger / 其余）落到 StatusDot 的 tone */
function statusDotTone(tone: string): StatusTone {
  if (tone === 'ok') return 'ok'
  if (tone === 'danger') return 'bad'
  return 'off'
}

/**
 * node 是列表行（列表里有就秒出），列表没加载到时用单取结果 detail 兜底；
 * detail 同时给协议页签带编辑字段。「设置」页签的编辑器要 traffic_rate，从 detail 取
 */
export function NodeDetailPage({ id, tab }: { id: string; tab: DetailTab }) {
  const list = useNodes()
  const detail = useNodeDetail(id)
  const location = useHashLocation()
  // 证书剩余天数按分钟走，不在渲染里读时钟
  const now = useNow().getTime()
  // 列表页带来的筛选查询串原样带着走，返回时还原
  const listQuery = Object.fromEntries(location.query)
  const back = { href: href('/nodes/nodes', listQuery), label: '节点' }
  // 以单条详情为准；它还没回来时先用列表缓存里的这一行秒出
  const row: NodeRow | null = detail.data ?? list.data?.nodes.find((n) => n.id === id) ?? null

  if (!row) {
    return (
      <DetailPage back={back} title="节点详情">
        <QueryView query={detail} rows={4} isEmpty={(d) => d === null} empty={<Empty title="不存在或已删除" description="这个节点可能刚被删除，回到列表刷新看看。" />}>
          {() => null}
        </QueryView>
      </DetailPage>
    )
  }

  const state = nodeState(row)
  const run = runState(row)
  const cert = certBadge(row.cert, now)
  const banner = bannerOf(row, run, cert)

  return (
    <DetailPage
      back={back}
      title={
        <>
          {row.country_code && <span className={css.pageCc}>{row.country_code}</span>}
          {row.name}
        </>
      }
      meta={
        <>
          <StatusDot tone={statusDotTone(state.tone)}>{state.label}</StatusDot>
          <span className={css.subMono}>{addressLabel(row)}</span>
          <span>{protocolLabel(row.node_type)}</span>
          <span>{row.server_name ?? '未绑定服务器'}</span>
        </>
      }
      actions={
        <>
          <NodeCopyAction node={row} />
          <NodeHeaderAction node={row} />
        </>
      }
      tabs={{
        label: '节点详情',
        items: DETAIL_TABS.map(([value, label]) => ({ value, label })),
        value: tab,
        onChange: (t) => navigate(`/nodes/nodes/${id}/${t}`, { replace: true, query: listQuery }),
      }}
      side={
        <SideFacts label="节点信息">
          <SideFact label="服务器">
            {row.server_id ? (
              <a href={href(`/servers/${row.server_id}`)}>{row.server_name ?? '服务器'}</a>
            ) : row.serving_status === 'retired' ? (
              '未绑定'
            ) : (
              <a href={href(`/nodes/nodes/${id}/ops`, { ...listQuery, bind: '1' })}>未绑定 · 去绑定</a>
            )}
          </SideFact>
          <SideFact label="地区">
            <Region code={row.region_code} city={row.city} />
          </SideFact>
          <SideFact label="权限组">{poolNamesText(row.pools) ?? '未划入权限组'}</SideFact>
          <SideFact label="是否下发">
            {row.delivered_to_users ? (
              // 下发中但带说明（心跳超时仍下发、运行降级时兜底下发）：说明用警告色原样显示，不说「正在下发」了事
              row.delivery_note ? (
                <span className={css.warnText}>{row.delivery_note}</span>
              ) : (
                <span className={css.okText}>正在下发给用户</span>
              )
            ) : (
              // 后端的说明是完整句子（多数已写明「不下发」），原样显示，不再加前缀
              <span className={css.warnText}>{row.delivery_note || '不下发'}</span>
            )}
          </SideFact>
          <SideFact label="本周期用量">
            {row.traffic.limit_bytes === null ? (
              <>
                {formatBytes(row.traffic.used_bytes)}
                <span className={css.faint}> / 不限</span>
              </>
            ) : (
              trafficUsageLabel(row.traffic)
            )}
            {row.traffic.exceeded_at && <Tag tone="danger">超限</Tag>}
          </SideFact>
          <SideFact label="运行状态">
            {run === null ? '—' : run.label}
            {run !== null && run.detail !== '' && (
              <span className={css.faint}>{run.detail}</span>
            )}
          </SideFact>
          <SideFact label="证书">
            {row.cert === null ? '—' : (cert?.label ?? '—')}
            {cert !== null && cert.detail !== '' && (
              <span className={css.faint}>{cert.detail}</span>
            )}
          </SideFact>
        </SideFacts>
      }
    >
      <StatusBanner
        tone={banner.tone}
        title={banner.title}
        body={banner.body}
        action={banner.action && { label: banner.action.label, href: href(banner.action.path, { ...listQuery, ...banner.action.query }) }}
      />
      {/* 换页签时子组件状态重置 */}
      <div key={`${id}-${tab}`} className={css.stack}>
        {tab === 'metrics' && <NodeMonitor node={row} />}
        {tab === 'proto' && <NodeProtocol node={row} detail={detail} />}
        {tab === 'settings' && <NodeSettings node={row} baseRate={detail.data?.traffic_rate ?? null} />}
        {tab === 'ops' && (
          <>
            <NodeIdentity node={row} />
            <NodeOps node={row} />
          </>
        )}
      </div>
    </DetailPage>
  )
}
