// 链上 USDT 付款信息（页内显示）：后端 POST v1/orders/:id/pay 回包里的 display。纯函数，配 onchain.test.ts。

export interface OnChainDisplay {
  address: string
  /** 币的数量，字符串原样（2.7581），不要当浮点处理 */
  amount: string
  token: string
  network: string
  expires_at?: string | null
  expired: boolean
}

const NETWORK_LABELS: Readonly<Record<string, string>> = {
  polygon: 'Polygon',
  bsc: 'BSC（BEP20）',
  tron: 'TRON（TRC20）',
  trc20: 'TRON（TRC20）',
  solana: 'Solana',
  ethereum: 'Ethereum（ERC20）',
  arbitrum: 'Arbitrum One',
  base: 'Base',
  ton: 'TON',
}

/** 链的显示名；不认识的原样大写 */
export function networkLabel(network: string): string {
  const key = network.trim().toLowerCase()
  return NETWORK_LABELS[key] ?? network.trim().toUpperCase()
}

/** 离到期还有几秒（最小 0）；没有到期时间返回 null */
export function secondsLeft(expiresAt: string | null | undefined, nowMs: number): number | null {
  if (!expiresAt) return null
  const t = Date.parse(expiresAt)
  if (Number.isNaN(t)) return null
  return Math.max(0, Math.ceil((t - nowMs) / 1000))
}

/** 分:秒，如 09:41 */
export function countdownText(seconds: number): string {
  const m = Math.floor(seconds / 60)
  const s = seconds % 60
  return `${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`
}

/** 这份付款信息现在还能不能转账：渠道没判超时，且没到期 */
export function usable(d: OnChainDisplay, nowMs: number): boolean {
  if (d.expired) return false
  const left = secondsLeft(d.expires_at, nowMs)
  return left === null || left > 0
}
