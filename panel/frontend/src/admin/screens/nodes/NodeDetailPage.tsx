import { useState } from 'react'
import { href, navigate, useHashLocation } from '../../../core/router'
import { Bytes, Empty, QueryView, Region, SkeletonView, Tag } from '../../../ui'
import { bannerOf, headStatus, settledBanner } from './diagnose'
import { DetailPage, SideFact, SideFacts, Status, useNow, StatusBanner } from '../../kit'
import css from './detail.module.css'
import { HoldBanner } from './HoldBanner'
import { addressLabel, protocolLabel, STATUS_TONE } from './logic'
import { poolNamesText } from './basic-form'
import { NodeCopyAction } from './NodeCopy'
import { NodeIdentity } from './NodeIdentity'
import { NodeMonitor } from './NodeMonitor'
import { NodeHeaderAction, NodeOps } from './NodeOps'
import { NodeProtocol } from './NodeProtocol'
import { NodeSettings } from './NodeSettings'
import { NodeTrafficStats } from './NodeTrafficStats'
import { runState, certBadge } from './runtime'
import { settled, useNodeDetail, useNodeIdentity, useNodes } from './queries'
import type { NodeRow } from './schemas'
import { trafficUsageLabel } from './xb'

export const DETAIL_TABS = [
  ['metrics', '概览'],
  ['proto', '协议参数'],
  ['settings', '设置'],
  ['ops', '身份与操作'],
] as const
export type DetailTab = (typeof DETAIL_TABS)[number][0]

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
  // 这次进页后出过横幅的节点：事情处理完横幅换成一句「恢复正常」留在原处，下面的内容不往上跳（设计规范第 16 节）
  const [bannerFor, setBannerFor] = useState<string | null>(null)
  const tabs = {
    label: '节点详情',
    items: DETAIL_TABS.map(([value, label]) => ({ value, label })),
    value: tab,
    onChange: (t: DetailTab) => navigate(`/nodes/nodes/${id}/${t}`, { replace: true, query: listQuery }),
  }

  if (!row) {
    // 加载中先把页签和副行的位置占好，数据回来不跳；确定没有这个节点时才不画
    const loading = detail.isPending
    return (
      <DetailPage back={back} title="节点详情" meta={loading ? <span aria-hidden="true">&nbsp;</span> : undefined} tabs={loading ? tabs : undefined}>
        <QueryView query={detail} shape="detail" isEmpty={(d) => d === null} empty={<Empty title="不存在或已删除" description="这个节点可能刚被删除，回到列表刷新看看。" />}>
          {() => null}
        </QueryView>
      </DetailPage>
    )
  }

  const run = runState(row)
  const cert = certBadge(row.cert, now)
  const state = headStatus(row, run, cert)
  const live = bannerOf(row, run, cert)
  if (live !== null && bannerFor !== id) setBannerFor(id)
  const banner = live ?? (bannerFor === id ? settledBanner(row) : null)
  // 横幅已经写了的原因，右栏不再抄一遍
  const inBanner = (text: string) => banner !== null && (banner.title === text || (banner.body !== '' && text.endsWith(banner.body)))
  const deliveryWhy = row.serving_status === 'active' && row.delivery_note !== '' && !inBanner(row.delivery_note) ? row.delivery_note : null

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
          <Status tone={STATUS_TONE[state.tone]} className={css.headState}>{state.text}</Status>
          <span className={css.subMono}>{addressLabel(row)}</span>
          <span>{protocolLabel(row.node_type)}</span>
        </>
      }
      actions={
        <>
          <NodeCopyAction node={row} />
          <NodeHeaderAction node={row} />
        </>
      }
      tabs={tabs}
      // 设置页签自己铺满：规则表要宽度，右栏那几项在别的页签都看得到
      side={tab === 'settings' ? undefined : (
        <SideFacts label="节点信息">
          <SideFact label="服务器">
            {row.server_id ? (
              <a href={href(`/servers/${row.server_id}`)}>{row.server_name ?? '服务器'}</a>
            ) : (
              '未绑定'
            )}
          </SideFact>
          <SideFact label="地区">
            <Region code={row.region_code} city={row.city} />
          </SideFact>
          <SideFact label="权限组">{poolNamesText(row.pools) ?? '未划入权限组'}</SideFact>
          <SideFact label="是否下发">
            {/* 下发中但带说明的（心跳超时仍下发、运行降级时兜底下发）不标绿 */}
            <Status tone={row.delivered_to_users ? (row.delivery_note ? 'warn' : 'ok') : STATUS_TONE[state.tone]}>
              {row.delivered_to_users ? '正在下发给用户' : '不下发'}
            </Status>
            {deliveryWhy !== null && <span className={css.sideNote}>{deliveryWhy}</span>}
          </SideFact>
          <SideFact label="本周期用量">
            {row.traffic.limit_bytes === null ? (
              <>
                <Bytes value={row.traffic.used_bytes} />
                <span className={css.faint}> / 不限</span>
              </>
            ) : (
              trafficUsageLabel(row.traffic)
            )}
            {row.traffic.exceeded_at && (
              <Tag tone="danger" className={css.sideTag}>
                超限
              </Tag>
            )}
          </SideFact>
          {run !== null && (
            <SideFact label="运行状态">
              <Status tone={STATUS_TONE[run.tone]}>{run.label}</Status>
              {run.detail !== '' && !inBanner(run.label) && <span className={css.sideNote}>{run.detail}</span>}
            </SideFact>
          )}
          {cert !== null && (
            <SideFact label="证书">
              <Status tone={STATUS_TONE[cert.tone]}>{cert.label}</Status>
              {cert.detail !== '' && !inBanner(cert.label) && <span className={css.sideNote}>{cert.detail}</span>}
            </SideFact>
          )}
        </SideFacts>
      )}
    >
      {banner !== null && (
        <HoldBanner key={id} settled={live === null}>
          <StatusBanner
            tone={banner.tone}
            title={banner.title}
            body={banner.body}
            action={banner.action && { label: banner.action.label, href: href(banner.action.path, { ...listQuery, ...banner.action.query }) }}
          />
        </HoldBanner>
      )}
      {/* 换页签时子组件状态重置 */}
      <div key={`${id}-${tab}`} className={css.stack}>
        {tab === 'metrics' && (
          <div>
            <NodeMonitor node={row} />
            <NodeTrafficStats nodeId={row.id} />
          </div>
        )}
        {tab === 'proto' && <NodeProtocol node={row} detail={detail} />}
        {tab === 'settings' && <NodeSettings node={row} baseRate={detail.data?.traffic_rate ?? null} />}
        {tab === 'ops' && <OpsTab node={row} />}
      </div>
    </DetailPage>
  )
}

/** 身份读完再一起画：先画下面的操作，身份回来会把它们顶走 */
function OpsTab({ node }: { node: NodeRow }) {
  const identity = useNodeIdentity(node.id)
  if (!settled(identity)) return <SkeletonView shape="detail" />
  return (
    <>
      <NodeIdentity node={node} />
      <NodeOps node={node} />
    </>
  )
}
