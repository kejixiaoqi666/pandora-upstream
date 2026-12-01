import type { NodeRow, ServerInstance } from './schemas'

export interface CutoverNodeDraft {
  id: string
  row_version: number
  name: string
  selected: boolean
  from_host: string
  to_host: string
}

/** 前端只预筛能确定的准备度；能力是否满足所选节点仍由后端按真实协议裁决。 */
export function cutoverTargetBlock(i: ServerInstance): string | null {
  if (i.identity_status !== 'active') return '没有有效身份'
  if (!i.online) return '机器离线'
  if (i.nodes.config_failed > 0) return `当前配置有 ${i.nodes.config_failed} 个应用失败`
  if (i.nodes.expected === 0) return '还没有收到期望配置'
  if (i.nodes.config_current !== i.nodes.expected || i.nodes.config_lagging > 0)
    return `配置尚未全部应用（${i.nodes.config_current}/${i.nodes.expected}）`
  return null
}

/** 机器的叫法：主机名，没有就用接入地址，再没有按主 / 新机器 */
export function cutoverMachineName(i: ServerInstance): string {
  return `${i.hostname || i.remote_ip || (i.main ? '主机器' : '新机器')}${i.main ? '（主）' : ''}`
}

export function cutoverTargetLabel(i: ServerInstance): string {
  const block = cutoverTargetBlock(i)
  return `${cutoverMachineName(i)}${block ? ` · ${block}` : ' · 已准备'}`
}

/** 可以随这次切换一并吊销的机器：目标以外、身份仍有效的（与后端只吊销有效与待生效身份同口径） */
export function cutoverRevokeCandidates(instances: readonly ServerInstance[], targetId: string): ServerInstance[] {
  if (!targetId) return []
  return instances.filter((i) => i.id !== targetId && i.identity_status === 'active')
}

/** 默认勾选：这次切走了这台服务器全部未退役的节点、且目标以外只剩一台有效机器时，勾上那一台；否则都不勾 */
export function cutoverRevokeDefaults(candidates: readonly ServerInstance[], drafts: readonly CutoverNodeDraft[]): string[] {
  const all = drafts.length > 0 && drafts.every((n) => n.selected)
  return all && candidates.length === 1 ? [candidates[0]!.id] : []
}

/** 实际要吊销的机器：管理员动过的按他勾的，没动过的按默认 */
export function cutoverRevokeIds(candidates: readonly ServerInstance[], defaults: readonly string[], touched: Readonly<Record<string, boolean>>): string[] {
  return candidates.filter((i) => touched[i.id] ?? defaults.includes(i.id)).map((i) => i.id)
}

export function cutoverNodeDrafts(nodes: readonly NodeRow[], serverId: string, toHost: string): CutoverNodeDraft[] {
  return nodes
    .filter((n) => n.server_id === serverId && n.serving_status !== 'retired')
    .map((n) => ({
      id: n.id,
      row_version: n.row_version,
      name: n.name,
      selected: n.serving_status === 'active',
      from_host: n.server_host ?? '',
      to_host: toHost,
    }))
}

export function cutoverDraftErrors(nodes: readonly CutoverNodeDraft[]): Record<string, string> {
  const selected = nodes.filter((n) => n.selected)
  if (selected.length === 0) return { nodes: '至少选择一个节点' }
  const out: Record<string, string> = {}
  for (const n of selected) {
    if (!n.from_host.trim()) out[n.id] = '当前地址为空，不能切换'
    else if (!n.to_host.trim()) out[n.id] = '请填写新地址'
    else if (n.from_host.trim() === n.to_host.trim()) out[n.id] = '新地址不能与当前地址相同'
  }
  return out
}

export function cutoverRequestNodes(nodes: readonly CutoverNodeDraft[]) {
  return nodes.filter((n) => n.selected).map((n) => ({
    id: n.id,
    row_version: n.row_version,
    from_host: n.from_host.trim(),
    to_host: n.to_host.trim(),
  }))
}
