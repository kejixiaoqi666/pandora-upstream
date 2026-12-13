import { compactBytes } from '../screens/common/traffic'

// ---------------------------------------------------------------------------
// 礼品卡兑换页（Go reseller/handler/redeem_page.go 在 /redeem 下发）：所有分销商共用、中性外观，只凭卡密看这一张卡。
// 接口是同源的 POST /v1/reseller-cards/{redeem,query,reset}，正文 {code}，回 cardViewDTO（Go reseller/handler/cards.go）。
// 这里只放纯函数与请求，组件在 RedeemPage.tsx。
// ---------------------------------------------------------------------------

export type CardAction = 'redeem' | 'query' | 'reset'

/** 一张卡的情况。流量单位字节，traffic_limit 为 null 是不限；link 只在查询、重置后有 */
export interface CardView {
  code: string
  plan: string
  state: string
  period_end: string | null
  permanent: boolean
  traffic_limit: number | null
  traffic_used: number
  redeemed_at: string | null
  link: string
}

export type CardResult = { ok: true; view: CardView } | { ok: false; message: string }

const str = (v: unknown) => (typeof v === 'string' ? v : '')
const nonNeg = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) && v > 0 ? v : 0)

/** 读接口回的卡；形状不对的字段按空值处理。链接只收 http(s) */
export function readCard(raw: unknown): CardView {
  const o = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
  return {
    code: str(o.code),
    plan: str(o.plan),
    state: str(o.state),
    period_end: typeof o.period_end === 'string' ? o.period_end : null,
    permanent: o.permanent === true,
    traffic_limit: typeof o.traffic_limit === 'number' && Number.isFinite(o.traffic_limit) ? o.traffic_limit : null,
    traffic_used: nonNeg(o.traffic_used),
    redeemed_at: typeof o.redeemed_at === 'string' ? o.redeemed_at : null,
    link: httpsOnly(o.link),
  }
}

function httpsOnly(v: unknown): string {
  const s = str(v)
  try {
    const u = new URL(s)
    return u.protocol === 'https:' || u.protocol === 'http:' ? u.href : ''
  } catch {
    return ''
  }
}

/** 规整输入：去空白与横线、转大写（与 Go normalizeCardCode 同口径，只用来判断填没填） */
export const normalizeInput = (raw: string) => raw.replace(/[\s-]/g, '').toUpperCase()

const STATE_LABEL: Readonly<Record<string, string>> = {
  pending: '待激活',
  live: '使用中',
  paused: '已暂停',
  expired: '已到期',
}

export const stateLabel = (state: string) => STATE_LABEL[state] ?? '不可用'

/** 日期到日（站点时区由服务端定；这里按浏览器本地显示到日即可） */
export function day(iso: string | null): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`
}

export function minute(iso: string | null): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  const p = (n: number) => String(n).padStart(2, '0')
  return `${day(iso)} ${p(d.getHours())}:${p(d.getMinutes())}`
}

/** 到期一行：待激活写开始计时的说法，永久写长期有效，其余写日期与剩几天 */
export function expiryLine(v: Pick<CardView, 'state' | 'permanent' | 'period_end'>, now: Date = new Date()): string {
  if (v.state === 'pending') return '第一次在 App 里更新后开始计时'
  if (v.permanent) return '长期有效'
  const end = day(v.period_end)
  if (!end || !v.period_end) return '—'
  const left = Math.ceil((new Date(v.period_end).getTime() - now.getTime()) / 86_400_000)
  return left > 0 ? `${end}（剩 ${left} 天）` : end
}

export function trafficLine(v: Pick<CardView, 'traffic_limit' | 'traffic_used'>): string {
  return v.traffic_limit === null ? `已用 ${compactBytes(v.traffic_used)} · 不限量` : `已用 ${compactBytes(v.traffic_used)} / ${compactBytes(v.traffic_limit)}`
}

/** 套餐一行：套餐名，有流量上限时带上总量 */
export const planLine = (v: Pick<CardView, 'plan' | 'traffic_limit'>) => (v.traffic_limit === null ? v.plan : `${v.plan} · ${compactBytes(v.traffic_limit)}`)

/** 接口错误转成给人看的话：限频带秒数，其余用服务端的话（服务端对卡的错误只有统一的几句） */
export function errorText(status: number, body: unknown): string {
  const e = ((body && typeof body === 'object' ? (body as Record<string, unknown>).error : null) ?? {}) as Record<string, unknown>
  if (status === 429) {
    const s = typeof e.retry_after === 'number' && e.retry_after > 0 ? Math.ceil(e.retry_after) : 0
    return s > 0 ? `操作太频繁，请 ${s} 秒后再试` : '操作太频繁，请稍后再试'
  }
  const fields = e.fields && typeof e.fields === 'object' ? Object.values(e.fields as Record<string, unknown>).filter((x) => typeof x === 'string') : []
  if (fields.length > 0) return String(fields[0])
  const msg = str(e.message)
  return msg && status < 500 ? msg : '暂时连不上，请稍后再试'
}

/** 调一次兑换站接口 */
export async function callCard(action: CardAction, code: string, fetcher: typeof fetch = fetch): Promise<CardResult> {
  let res: Response
  try {
    res = await fetcher(`/v1/reseller-cards/${action}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ code }),
      credentials: 'omit',
    })
  } catch {
    return { ok: false, message: '网络不通，请检查网络后再试' }
  }
  const body: unknown = await res.json().catch(() => null)
  if (!res.ok) return { ok: false, message: errorText(res.status, body) }
  return { ok: true, view: readCard(body) }
}
