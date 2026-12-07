import { heartbeatLabel } from '../nodes/logic'
import type { Server } from '../nodes/schemas'
import { serverLink } from '../nodes/infra'

/**
 * 服务器详情页顶部横幅：把「接入没接入、心跳断没断、在役几个、是不是在维护」合成一句话加下一步。
 * 一次只说最要紧的一件；action 只给种类，具体去哪由页面接（签发令牌是按钮，新建节点是跳转）。
 */
export interface ServerBanner {
  tone: 'ok' | 'warn' | 'danger' | 'info' | 'neutral'
  title: string
  body: string
  action: { kind: 'token' | 'new-node'; label: string } | null
}

type BannerServer = Pick<
  Server,
  'status' | 'status_reason' | 'enrolled' | 'heartbeat_online' | 'last_heartbeat_at' | 'never_seen_node_count' | 'node_count' | 'serving_node_count' | 'capacity_nodes' | 'agent_version'
>

export function serverBanner(s: BannerServer, now: Date = new Date()): ServerBanner {
  if (s.status === 'retired') {
    return { tone: 'neutral', title: '已退役', body: s.node_count > 0 ? '这台服务器不再服务，身份已吊销；先处理名下节点，再删除空记录。' : '这台服务器不再服务，身份已吊销；可以删除空记录。', action: null }
  }
  if (s.status === 'draining' || s.status === 'maintenance') {
    const why = s.status_reason?.trim()
    return { tone: 'warn', title: '维护中', body: `名下节点暂停服务${why ? `（原因：${why}）` : ''}。维护完点「恢复服务」。`, action: null }
  }
  const link = serverLink(s, now)
  if (link === 'unenrolled') {
    return { tone: 'info', title: '还没接入', body: '签发安装令牌，在机器上用 root 执行安装命令；装好后这里会自动变成已接入。', action: { kind: 'token', label: '签发安装令牌' } }
  }
  if (link === 'never') {
    return { tone: 'warn', title: '节点端还没连上面板', body: '令牌已用过，但还没收到心跳：到机器上检查节点端服务是否在跑、能否访问面板。', action: null }
  }
  if (link === 'offline') {
    return {
      tone: 'danger',
      title: '心跳超时',
      body: `最近心跳 ${heartbeatLabel(s.last_heartbeat_at, now)}：先查机器是否开机、节点端服务是否在跑。`,
      action: null,
    }
  }
  if (s.never_seen_node_count > 0) {
    return { tone: 'warn', title: '有节点不会下发', body: `名下 ${s.never_seen_node_count} 个在役节点所在服务器从未上报心跳（多半还没装节点端）。`, action: null }
  }
  if (s.status === 'draft') {
    return { tone: 'info', title: '已接入，还没投入服务', body: '新建节点或把节点绑到这台，节点上线时这台自动投入服务。', action: { kind: 'new-node', label: '新建节点' } }
  }
  const agent = s.agent_version?.trim()
  return { tone: 'ok', title: '运行正常', body: `在役 ${s.serving_node_count} / 容量 ${s.capacity_nodes}${agent ? ` · agent ${agent}` : ''}`, action: null }
}
