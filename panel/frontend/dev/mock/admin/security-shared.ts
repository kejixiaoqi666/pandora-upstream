// 后台假后端「安全」几个文件共用的小工具与种子身份（从 security.ts 拆出）

import type { Json, MockContext, MockResult } from '../types.ts'
import { userStore, type User } from './users.ts'
import { mockNow } from '../clock.ts'

// ---------------------------------------------------------------------------
// 工具
// ---------------------------------------------------------------------------
export const MIN = 60_000

export const DAY = 86_400_000

export const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: { error: { code, message, ...(fields ? { fields } : {}) } } })

export const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)

export const NOT_FOUND = err(404, 'not_found', '资源不存在或无权访问')

export const reply = (ctx: MockContext, r: MockResult) => ctx.send(r.status, r.body)

export const iso = (msAgo: number) => new Date(mockNow() - msAgo).toISOString()

export const runes = (s: string) => [...s].length

export const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

type Shape = Record<string, 'string' | 'boolean' | 'strings'>

/** httpx.DecodeJSON：非法 JSON、未知字段、类型不符都回 400 */
export async function decode(ctx: MockContext, shape: Shape): Promise<{ ok: true; body: Json } | { ok: false; result: MockResult }> {
  const body = await ctx.body()
  if (!body) return { ok: false, result: err(400, 'bad_request', '请求体不是合法的 JSON') }
  for (const [k, v] of Object.entries(body)) {
    const want = shape[k]
    if (!want) return { ok: false, result: err(400, 'bad_request', `请求体包含未知字段 "${k}"`) }
    const ok = want === 'strings' ? v === null || (Array.isArray(v) && v.every((x) => typeof x === 'string')) : v === null || typeof v === want
    if (!ok) return { ok: false, result: err(400, 'bad_request', `字段 "${k}" 类型不正确`) }
  }
  return { ok: true, body }
}

/** 归属地：Go 在读时用 GeoIP 现算，这里按前缀给固定结果（与 geoip.NetworkKind 同值） */
const GEO: ReadonlyArray<readonly [string, string, string]> = [
  ['192.0.2.', '中国 浙江 电信', 'residential'],
  ['10.', '内网地址', 'private'],
  ['192.168.', '内网地址', 'private'],
  ['127.', '本机回环地址', 'loopback'],
  ['198.51.100.1', '中国 广东 移动', 'mobile'],
  ['198.51.100.2', '中国 江苏 移动', 'mobile'],
  ['198.51.100.3', '中国 北京 移动', 'mobile'],
  ['198.51.100.4', '中国 上海 联通', 'residential'],
  ['198.51.100.5', '中国 台湾 中华电信', 'residential'],
  ['198.51.100.6', '中国 上海 教育网', 'education'],
  ['203.0.113.4', '日本 东京 Vultr', 'datacenter'],
  ['203.0.113.21', '美国 加利福尼亚 Comcast', 'residential'],
  ['203.0.113.22', '新加坡 Singtel', 'residential'],
  ['203.0.113.23', '德国 黑森 Hetzner', 'datacenter'],
  ['203.0.113.1', '美国 洛杉矶 Vultr', 'datacenter'],
  ['192.0.2.', '中国 浙江 电信', 'residential'],
]

export function geoOf(ip: string): { geo: string; kind: string } {
  const hit = ip ? GEO.find(([p]) => ip.startsWith(p)) : undefined
  return hit ? { geo: hit[1], kind: hit[2] } : { geo: '', kind: '' }
}

/** 注册地是不是境外：照 Go 的 registeredPlace，国家不是中国、香港、澳门（查不到归属地的不算） */
export function overseasGeo(geo: string): boolean {
  const country = geo.split(' ')[0] ?? ''
  return geo !== '' && !['中国', '香港', '澳门', '内网地址', '本机回环地址'].includes(country)
}

/** 境外注册的种子：这几位是在境外注册的（演示风控「境外注册」），其余在自家宽带上注册 */
const OVERSEAS_REG: Record<number, string> = { 5: '203.0.113.215', 16: '203.0.113.226', 27: '203.0.113.237', 38: '203.0.113.218' }

export const regIp = (i: number) => OVERSEAS_REG[i] ?? homeIp(i)

/** 每个用户固定的家里宽带与手机出口：各人不同，所以不会凭空形成共享 IP 聚类 */
export const homeIp = (i: number) => `192.0.2.${10 + (i % 48)}`

export const mobileIp = (i: number) => `198.51.100.${200 + (i % 48)}`

/** 00080 之前的存量审计没有明文来源 IP 与 auth_context（ip_hash 仍在）；种子里早于 30 天的行按存量写 */
export const LEGACY_MS = 30 * DAY

export const MOBILE_UA = 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Mobile/15E148'

export const ATTACK_UA = 'python-requests/2.31'

/** 当前登录的这位管理员（ctx.user）写审计时用的来源 IP */
export const ADMIN_IP = '10.8.0.9'

export const indexOf = (u: User) => userStore.indexOf(u)

export const userAt = (i: number): User => userStore[i % userStore.length]!

export const findUser = (id: string) => userStore.find((u) => u.id === id)

export const activePlan = (u: User) =>
  [...u.subs]
    .filter((s) => s.status === 'active')
    .sort((a, b) => b.created_at.localeCompare(a.created_at))[0]?.plan_name ?? null
