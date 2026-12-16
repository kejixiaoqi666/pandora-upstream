// 礼品卡兑换页的接口与纯逻辑（Go reseller handler gift_cards.go 的公共兑换接口）。页面不经用户端的 ApiClient：
// 它在分销专用订阅域名上单独下发、没有登录，只连同源的四个接口。

export interface Preview {
  plan_name: string
  permanent: boolean
  traffic_limit: number | null
  shop_managed?: boolean
  redeemed: boolean
}

export interface Holding {
  holder_id: string
  plan_name: string
  /** pending 还没开始计时；live、expired、ended */
  state: string
  period_end: string | null
  permanent: boolean
  traffic_limit: number | null
  traffic_used: number
  link: string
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

export function shopDestination({ link, import_url }: { link: string; import_url?: string }) {
  if (typeof link !== 'string' || !/^https:\/\//i.test(link) || !URL.canParse(link)) throw new RedeemError(0, NETWORK_LOST)
  const page = import_url && /^\/import\?t=[\w-]+$/.test(import_url) ? import_url : link
  return { link, href: `${page}#redeemed` }
}

/** 卡密与管理编号只看字母数字（空格、横线、大小写都没关系），同 Go normalizeGift 的前半 */
export const normalize = (raw: string) => raw.toUpperCase().replace(/[^0-9A-Z]/g, '')

/** 管理密码：至少 8 位、两次一样（更多规则由服务端按登录口令规则校验） */
export function passwordProblem(p1: string, p2: string): string | null {
  if (p1.length < 8) return '管理密码至少 8 位'
  if (p1 !== p2) return '两次输入的密码不一样'
  return null
}

const GIB = 1024 ** 3
export const trafficText = (h: Pick<Holding, 'traffic_limit' | 'traffic_used'>) =>
  h.traffic_limit === null ? '不限流量' : `已用 ${(h.traffic_used / GIB).toFixed(1)} GB / ${Math.round(h.traffic_limit / GIB)} GB`

export function stateText(h: Pick<Holding, 'state' | 'period_end' | 'permanent'>): string {
  if (h.state === 'pending') return '还没开始计时（App 第一次连上后开始）'
  if (h.state === 'ended') return '已停用'
  if (h.permanent) return '长期有效'
  const end = h.period_end ? h.period_end.slice(0, 10) : ''
  return h.state === 'expired' ? `已于 ${end} 到期` : `可用到 ${end}`
}

/** 下载保存的文本：链接与管理编号，不含密码 */
export const holdingText = (h: Pick<Holding, 'link' | 'holder_id' | 'plan_name'>, page: string) =>
  `${h.plan_name}\n订阅链接：${h.link}\n管理编号：${h.holder_id}\n找回或换链接：${page}（管理密码只有你自己知道，这里不保存）\n`
