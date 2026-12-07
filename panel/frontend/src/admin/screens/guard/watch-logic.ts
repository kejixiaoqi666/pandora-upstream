import type { WatchBait } from './watch-schemas'

// 观察组页面的纯逻辑：诱饵文本与订阅号的解析、时间窗换算、结果文案。

/** 诱饵每行「真地址 诱饵地址[:端口]」，空白或逗号分隔；# 开头是注释。返回解析结果与第一处错误（行号从 1 起）。 */
export function parseBaits(text: string): { baits: WatchBait[]; error?: string } {
  const baits: WatchBait[] = []
  const lines = text.split(/\r?\n/)
  for (let i = 0; i < lines.length; i++) {
    const line = (lines[i] ?? '').trim()
    if (!line || line.startsWith('#')) continue
    const parts = line.split(/[\s,]+/).filter(Boolean)
    const [real, bait] = parts
    if (parts.length !== 2 || !real || !bait) return { baits, error: `第 ${i + 1} 行要写成「真地址 诱饵地址」` }
    let host = bait
    let port = 0
    // 只有一个冒号时按「域名或 IPv4:端口」拆；IPv6 不带端口
    const m = /^([^:]+):(\d{1,5})$/.exec(host)
    if (m?.[1] && m[2]) {
      host = m[1]
      port = Number(m[2])
      if (port < 1 || port > 65535) return { baits, error: `第 ${i + 1} 行的端口不对` }
    }
    baits.push({ real_host: real.toLowerCase(), bait_host: host.toLowerCase(), bait_port: port })
  }
  return { baits }
}

/** 把诱饵配置写回文本（编辑时回显）。 */
export function baitsText(baits: WatchBait[]): string {
  return baits.map((b) => `${b.real_host} ${b.bait_host}${b.bait_port ? `:${b.bait_port}` : ''}`).join('\n')
}

/** 订阅号：任意空白或逗号分隔的正整数，去重；不是数字的回第一处。 */
export function parseUIDs(text: string): { uids: number[]; error?: string } {
  const uids: number[] = []
  const seen = new Set<number>()
  for (const raw of text.split(/[\s,，]+/).filter(Boolean)) {
    if (!/^\d{1,15}$/.test(raw)) return { uids, error: `「${raw}」不是订阅号` }
    const n = Number(raw)
    if (n > 0 && !seen.has(n)) {
      seen.add(n)
      uids.push(n)
    }
  }
  return { uids }
}

/** datetime-local 的值（本地时间）换成 RFC3339；空或不合法回空串。 */
export function localToRFC3339(v: string): string {
  if (!v) return ''
  const d = new Date(v)
  return Number.isNaN(d.getTime()) ? '' : d.toISOString()
}

/** 入组结果的一句话。 */
export function joinResultText(r: { joined: number; moved: number; unchanged: number; skipped_insider: number; not_found: number[] }): string {
  const parts = [`新入组 ${r.joined}`]
  if (r.moved) parts.push(`从别的组换过来 ${r.moved}`)
  if (r.unchanged) parts.push(`本来就在 ${r.unchanged}`)
  if (r.skipped_insider) parts.push(`内鬼组账号跳过 ${r.skipped_insider}`)
  if (r.not_found.length) parts.push(`没找到 ${r.not_found.join('、')}`)
  return parts.join('，')
}
