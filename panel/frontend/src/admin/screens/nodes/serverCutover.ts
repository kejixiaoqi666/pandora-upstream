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

export function cutoverTargetLabel(i: ServerInstance): string {
  const name = i.hostname || i.remote_ip || (i.main ? '主机器' : '新机器')
  const block = cutoverTargetBlock(i)
  return `${name}${i.main ? '（主）' : ''}${block ? ` · ${block}` : ' · 已准备'}`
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
