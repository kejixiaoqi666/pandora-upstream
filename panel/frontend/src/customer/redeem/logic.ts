// 礼品卡兑换页的接口与纯逻辑（Go reseller handler gift_cards.go 的公共兑换接口）。页面不经用户端的 ApiClient：
// 它在分销专用订阅域名上单独下发、没有登录，只连同源的两个接口。
import { formatDate } from '../../core/format'

export interface Preview {
  plan_name: string
  permanent: boolean
  traffic_limit: number | null
  redeemed: boolean
}

/** 调用失败：status 为 0 是没收到回答（断网、超时），重试不会重复兑换 */
export class RedeemError extends Error {
  constructor(
    readonly status: number,
    message: string,
    readonly fields: Record<string, string> = {},
  ) {
    super(message)
  }
}

export const NETWORK_LOST = '网络断了，没收到结果。再点一次就行，不会重复兑换。'

export async function post<T>(path: string, body: unknown, fetcher: typeof fetch = fetch): Promise<T> {
  let res: Response
  try {
    res = await fetcher(path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
      credentials: path === '/v1/redeem' ? 'same-origin' : 'omit',
      cache: 'no-store',
    })
  } catch {
    throw new RedeemError(0, NETWORK_LOST)
  }
  const data = (await res.json().catch(() => null)) as { error?: { message?: string; fields?: Record<string, string> } } | null
  if (!res.ok) {
    if (res.status >= 500 || !data?.error) throw new RedeemError(res.status, res.status === 429 ? '试得太多了，请 15 分钟后再试' : NETWORK_LOST)
    throw new RedeemError(res.status, data.error.message ?? '出错了，请稍后再试', data.error.fields ?? {})
  }
  if (!data) throw new RedeemError(0, NETWORK_LOST)
  return data as T
}

// 每次确认只在内存里保留这一份请求，响应丢失时原样重发。
export function shopRequest(code: string) {
  const retry_token = Array.from(crypto.getRandomValues(new Uint8Array(32)), (b) => b.toString(16).padStart(2, '0')).join('')
  return { code, retry_token }
}

/** 兑换与凭码取回的回答（Go holdingResponse 里页面用到的几项） */
export interface Holding {
  link: string
  import_url?: string
  plan_name: string
  state: string
  period_end: string | null
  permanent: boolean
}

// 不用 URL.canParse：Safari 17 才有，iOS 16 上调用直接抛 TypeError。
function parsable(link: string) {
  try {
    new URL(link)
    return true
  } catch {
    return false
  }
}

export function shopDestination({ link, import_url }: { link: string; import_url?: string }) {
  if (typeof link !== 'string' || !/^https:\/\//i.test(link) || !parsable(link)) throw new RedeemError(0, NETWORK_LOST)
  const page = import_url && /^\/import\?t=[\w-]+$/.test(import_url) ? import_url : link
  return { link, href: `${page}#redeemed` }
}

/** 卡密只看字母数字（空格、横线、大小写都没关系），同 Go normalizeGift 的前半 */
export const normalize = (raw: string) => raw.toUpperCase().replace(/[^0-9A-Z]/g, '')

/** 取回时套餐名下面那一行：待激活、到期、长期有效 */
export function holdingStatus(h: Pick<Holding, 'state' | 'period_end' | 'permanent'>): string {
  if (h.state === 'pending') return 'App 第一次连上后才开始计时'
  if (h.state === 'expired') return '已到期，续费请联系卖家'
  if (h.permanent || !h.period_end) return '长期有效'
  return `${formatDate(h.period_end)} 到期`
}
