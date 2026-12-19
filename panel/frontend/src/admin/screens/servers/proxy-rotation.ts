import type { ProxyRotationResponse } from './schemas'

/** 一次最多选几台服务器（Go maxProxyRotationServers） */
export const PROXY_ROTATION_MAX_SERVERS = 20

/** 旧凭据宽限的可选小时数（Go 收 0–72，缺省 0；后台推荐 24） */
export const PROXY_ROTATION_GRACE_OPTIONS = [
  { value: '0', label: '不留，全部立即失效' },
  { value: '6', label: '6 小时' },
  { value: '24', label: '24 小时（推荐）' },
  { value: '72', label: '72 小时' },
] as const

export const PROXY_ROTATION_DEFAULT_GRACE = '24'

export function proxyRotationGraceHint(hours: number): string {
  return hours > 0 ? `所选服务器立即失效，其余再用 ${hours} 小时` : '所有服务器上立即失效'
}

export function proxyRotationPreview(r: ProxyRotationResponse): string {
  if (r.subscriptions === 0) return '所选服务器上没有要换的订阅。'
  return `会换 ${r.subscriptions} 份订阅（${r.users} 个账号，其中 ${r.on_roster} 份此刻在名单上），涉及 ${r.nodes} 个节点。`
}

export function proxyRotationToast(r: ProxyRotationResponse): string {
  if (r.rotated === 0) return '没有要换的订阅'
  return r.grace_hours > 0
    ? `已给 ${r.rotated} 份订阅换代理身份，旧的在其余服务器上还能用 ${r.grace_hours} 小时`
    : `已给 ${r.rotated} 份订阅换代理身份，旧的已全部失效`
}
