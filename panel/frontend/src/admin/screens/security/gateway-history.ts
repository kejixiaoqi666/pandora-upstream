import { z } from 'zod'

export const HISTORY_KINDS = [
  ['request', '订阅请求'], ['alert', '告警'], ['case', '案件'], ['snapshot', '证据快照'],
  ['case_event', '案件记录'], ['verdict', '历史判定'], ['rule_hit', '规则线索'], ['token_history', '换链记录'], ['daily', '每日汇总'],
] as const

export const gatewayHistoryResponse = z.object({
  summary: z.object({ total: z.number().int(), recorded: z.number().int(), loopback: z.number().int(), private: z.number().int(), unknown: z.number().int(), linked: z.number().int(), anonymous: z.number().int(), accounts: z.number().int() }),
  rows: z.array(z.object({
    source_id: z.string(), batch_id: z.string(), request_id: z.string().nullable(), kind: z.string(), at: z.string(),
    user_id: z.string().nullable(), email: z.string(), ip: z.string(),
    source_quality: z.enum(['recorded', 'loopback', 'private', 'unknown']),
    summary: z.string(), evidence: z.record(z.string(), z.unknown()), sha256: z.string(),
  })),
  total: z.number().int(),
})
export type GatewayHistoryRow = z.output<typeof gatewayHistoryResponse>['rows'][number]

/** 回环和未记录的来源不能用于认人或一键加名单。IPv4 映射 IPv6 同样处理。 */
export function sourceQuality(ip: string): 'recorded' | 'loopback' | 'unknown' {
  const v = ip.trim().toLowerCase().replace(/^::ffff:/, '')
  if (!v) return 'unknown'
  if (v === '::1' || v === '0:0:0:0:0:0:0:1' || /^127\.\d{1,3}\.\d{1,3}\.\d{1,3}$/.test(v)) return 'loopback'
  return 'recorded'
}

/** 只处理展示副本。归档原文和参与 SHA256 的字节不变；嵌套对象、数组也可能带 UA。 */
export function gatewayEvidenceText(evidence: GatewayHistoryRow['evidence']): string {
  return JSON.stringify(evidence, (key, value: unknown) => {
    const field = key.toLowerCase().replace(/[-_\s]/g, '')
    return field === 'ua' || field === 'rawua' || field === 'useragent' || field === 'rawuseragent' ? '（已隐藏原始 UA）' : value
  }, 2)
}

export const ANONYMOUS_FILTERS = [
  ['', '全部身份'], ['all', '全部未关联记录'], ['loopback', '未关联 · 回环来源'], ['private', '未关联 · 私有来源'], ['unknown', '未关联 · 未记录来源'], ['identity_unknown', '未关联 · 来源已记录'],
] as const

export function sourceText(ip: string, quality: 'recorded' | 'loopback' | 'private' | 'unknown' = sourceQuality(ip)): string {
  if (quality === 'loopback') return `${ip} · 回环，真实来源未记录`
  if (!ip || quality === 'unknown') return '真实来源未记录'
  if (quality === 'private') return `${ip} · 私有 / 内网来源`
  return ip
}
