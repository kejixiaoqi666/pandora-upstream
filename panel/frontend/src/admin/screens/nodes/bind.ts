// 节点绑定服务器与端口：能不能绑、服务器下拉、端口挑选与校验、绑定请求体（12-07 从 logic.ts 拆出，只搬不改）

import { formatRegion } from '../../../core/format'
import type { NodeRow } from './schemas'
import type { ServerStatus } from '../servers/schemas'

/** 绑定 / 改绑 / 解绑置灰的原因；能操作时返回 null。退役单独说，其余只看后端给的 movable */
export function bindBlock(n: Pick<NodeRow, 'serving_status' | 'movable'>): string | null {
  if (n.serving_status === 'retired') return '节点已下线'
  if (!n.movable) return '当前不能改绑 / 解绑'
  return null
}

/** 服务器下拉里能不能选：与后端 lockServerForNodes 一致，新建、绑定、复制都只拒已退役（容量满由后端 409 标到表单） */
export const serverAcceptsNodes = (s: { status: ServerStatus }) => s.status !== 'retired'

type PickServer = { id: string; name: string; region_code: string | null; city: string; node_count: number; capacity_nodes: number; status: ServerStatus; enrolled: boolean }

/**
 * 绑定弹窗与新建向导的服务器下拉：按地区排、地区写在前面（客服找「大阪」，不认 jp-osa-edge-1，10-21 测试员要滚到底才找到），
 * 括号里写「已有几个节点 / 最多几个」；没接入的标「（未接入）」，已退役的置灰
 */
export function serverPickOptions(servers: readonly PickServer[]): { value: string; label: string; disabled: boolean }[] {
  // 下拉只能放文字：「JP 日本 大阪」（formatRegion 加城市），没有地区时只写名称
  const regionText = (s: PickServer) => (s.region_code ? [formatRegion(s.region_code), s.city].filter(Boolean).join(' ') : '')
  const key = (s: PickServer) => regionText(s) || s.name
  return [...servers]
    .sort((a, b) => key(a).localeCompare(key(b), 'zh-CN') || a.name.localeCompare(b.name))
    .map((s) => {
      const region = regionText(s)
      const base = `${region ? `${region} · ` : ''}${s.name}（${s.node_count}/${s.capacity_nodes} 个节点）`
      const unenrolled = !s.enrolled && s.status !== 'retired'
      return { value: s.id, label: unenrolled ? `${base}（未接入）` : base, disabled: !serverAcceptsNodes(s) }
    })
}

/** 绑定弹窗的校验：服务器必选，端口 1–65535 必填 */
export function validateBind(serverId: string, port: string): Record<string, string> {
  const e: Record<string, string> = {}
  if (!serverId) e.server_id = '选择要绑定的服务器'
  const p = Number(port)
  if (!Number.isInteger(p) || p < 1 || p > 65535) e.server_port = '1–65535'
  return e
}

/** 端口缺省的候选：常见的 HTTPS 端口在前，都被占了再往后找 */
const PORT_CANDIDATES = [443, 8443, 2053, 2083, 2087, 2096, 10443]

/**
 * 给某台服务器挑一个没被占的端口当缺省值（绑定弹窗、新建向导用）：同一台上别的节点（不论 TCP / UDP）用过的都跳过，
 * 后端按 L4 判冲突更宽，这里保守些；候选都被占时从 20000 往上找。只是缺省值，占用以后端 409 为准
 */
export function freePort(serverId: string, nodes: readonly Pick<NodeRow, 'id' | 'server_id' | 'server_port'>[], selfId?: string): number {
  const used = new Set(usedPorts(serverId, nodes, selfId))
  const hit = PORT_CANDIDATES.find((p) => !used.has(p))
  if (hit != null) return hit
  let p = 20000
  while (used.has(p)) p++
  return p
}

/** 这台服务器上别的节点已用的端口（升序去重），端口框的说明用 */
export function usedPorts(serverId: string, nodes: readonly Pick<NodeRow, 'id' | 'server_id' | 'server_port'>[], selfId?: string): number[] {
  const ports = nodes.flatMap((n) => (n.server_id === serverId && n.id !== selfId && n.server_port != null ? [n.server_port] : []))
  return [...new Set(ports)].sort((a, b) => a - b)
}

/** 端口框说明：选了服务器就列出这台已用的端口（最多 6 个） */
export function portHint(ports: readonly number[]): string {
  if (ports.length === 0) return '同一台服务器上端口先到先得；这台还没有别的节点占端口'
  const shown = ports.slice(0, 6).join('、')
  return `同一台服务器上端口先到先得；这台已用 ${shown}${ports.length > 6 ? ` 等 ${ports.length} 个` : ''}，缺省已避开`
}

/** POST v1/nodes/:id/bind 的请求体 */
export function bindBody(n: Pick<NodeRow, 'row_version'>, serverId: string, port: string): { row_version: number; server_id: string; server_port: number } {
  return { row_version: n.row_version, server_id: serverId, server_port: Number(port) }
}

/**
 * R113 上线响应的 warnings → 带下一步的提示（Toast 用普通语气，不是错误）。首次搭建时池还没绑套餐是正常流程：
 * 先上线节点，再去套餐页发布绑了这个池的版本。只认 node/service 上线（nodeNoPoolWarning）与未绑套餐的两条提示原文，其余原样接在后面
 */
export function activationHint(warning: string): string {
  if (warning === '所在权限组没有绑定任何套餐，暂时不服务任何用户') return '已上线。所在权限组还没绑定套餐，暂时不服务用户——下一步到「套餐」页，在套餐版本里选上这个权限组并发布。'
  if (warning === '未划入权限组，不服务任何用户') return '已上线。节点还没划入权限组，不服务任何用户——下一步在「设置」页签的「访问」里点「编辑」选一个权限组。'
  return `已上线。${warning}`
}
