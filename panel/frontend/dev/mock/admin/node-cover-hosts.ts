import type { Json, MockContext, MockModule, MockResult } from '../types.ts'
import { recordAdminAudit } from './security-audit.ts'
import { mockDate } from '../clock.ts'

// ---------------------------------------------------------------------------
// 订阅伪装域名（镜像 node/handler/covers.go + service/covers.go + repo/covers.go，迁移 00084）：
// GET /v1/node-cover-hosts、PUT /v1/node-cover-hosts/:address、DELETE /v1/node-cover-hosts/:address。
// 写：要登录，没有幂等中间件（PUT 是改写、DELETE 删两次第二次 404）。
// 地址收 IPv4 或 IPv6 字面量，伪装域名是小写点分域名，在每个地址族里唯一（可各挂一个 IPv4 与一个 IPv6）；唯一冲突回 409 conflict。
// ---------------------------------------------------------------------------

const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: { error: { code, message, ...(fields ? { fields } : {}) } } })
const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)
const reply = (ctx: MockContext, r: MockResult) => ctx.send(r.status, r.body)

const ADDRESS_MSG = '入口地址要写 IPv4、IPv6 地址或域名'
const COVER_MSG = '伪装域名要写成 a.example.com 这样的域名'

const OCTET = '(25[0-5]|2[0-4]\\d|1\\d\\d|[1-9]?\\d)'
const IPV4_RE = new RegExp(`^(${OCTET}\\.){3}${OCTET}$`)
const LABEL = '[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?'
const COVER_RE = new RegExp(`^${LABEL}(\\.${LABEL})+$`)
// 地址写成域名（自家 DDNS）：最后一段以字母开头，与 Go 的 coverAddrHostRe、库 CHECK 同口径
const ADDR_HOST_RE = new RegExp(`^${LABEL}(\\.${LABEL})*\\.[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

interface Cover {
  address: string
  cover_host: string
  created_at: string
  updated_at: string
}

const at = (daysAgo: number) => new Date(Date.UTC(2026, 10, 3, 4, 0, 0) - daysAgo * 86_400_000).toISOString()

// 种子：两个入口地址（文档段），各配一个伪装域名（保留域）
let covers: Cover[] = [
  { address: '192.0.2.10', cover_host: 'cdn.example.com', created_at: at(6), updated_at: at(6) },
  { address: '198.51.100.20', cover_host: 'edge.example.net', created_at: at(2), updated_at: at(1) },
]

const sorted = () => [...covers].sort((a, b) => (a.address < b.address ? -1 : a.address > b.address ? 1 : 0))

/** coverCheckAddress：trim 后必须是 IPv4（八位组正则，不收前导零）或 IPv6 字面量（能作 URL 主机名解析；规范写法取小写） */
const isIPv6 = (a: string): boolean => {
  if (!a.includes(':')) return false
  try {
    return new URL(`http://[${a}]`).hostname.length > 2
  } catch {
    return false
  }
}
const checkAddress = (raw: string): string | null => {
  const a = raw.trim()
  const lower = a.toLowerCase()
  return IPV4_RE.test(a) || isIPv6(a) || (lower.length <= 253 && ADDR_HOST_RE.test(lower)) ? lower : null
}
/** coverCheckHost：trim、转小写，长度 ≤ 253 且符合域名正则 */
const checkHost = (raw: string): string | null => {
  const h = raw.trim().toLowerCase()
  return h.length <= 253 && COVER_RE.test(h) ? h : null
}

export const nodeCoverHostsModule: MockModule = {
  routes: {
    'GET /v1/node-cover-hosts': (ctx) => {
      ctx.send(200, sorted())
    },
    'PUT /v1/node-cover-hosts/:address': async (ctx) => {
      const body = await ctx.body()
      if (!body) return reply(ctx, err(400, 'bad_request', '请求体不是合法的 JSON'))
      const extra = Object.keys(body).find((k) => k !== 'cover_host')
      if (extra) return reply(ctx, err(400, 'bad_request', `请求体包含未知字段 "${extra}"`))
      if (body.cover_host !== undefined && typeof body.cover_host !== 'string') return reply(ctx, err(400, 'bad_request', '字段 "cover_host" 类型不正确'))
      // Go 先校验地址、再校验域名，各自回一个 fields 键，先失败的先返回
      const address = checkAddress(ctx.params.address ?? '')
      if (!address) return reply(ctx, invalid({ address: ADDRESS_MSG }))
      const host = checkHost(typeof body.cover_host === 'string' ? body.cover_host : '')
      if (!host) return reply(ctx, invalid({ cover_host: COVER_MSG }))
      // 唯一约束：伪装域名在同一地址族里不能给两个地址用
      const family = (a: string) => (a.includes(':') ? 6 : 4)
      if (covers.some((c) => c.cover_host === host && c.address !== address && family(c.address) === family(address))) {
        return reply(ctx, err(409, 'conflict', '这个伪装域名已用于同类（IPv4 或 IPv6）的别的地址'))
      }
      const now = mockDate().toISOString()
      const found = covers.find((c) => c.address === address)
      let out: Cover
      if (found) {
        found.cover_host = host
        found.updated_at = now
        out = found
      } else {
        out = { address, cover_host: host, created_at: now, updated_at: now }
        covers.push(out)
      }
      recordAdminAudit(ctx, { action: 'node.cover_host_put', resource_type: 'node_cover_host', resource_id: null })
      ctx.send(200, out as unknown as Json)
    },
    'DELETE /v1/node-cover-hosts/:address': (ctx) => {
      const address = checkAddress(ctx.params.address ?? '')
      if (!address) return reply(ctx, invalid({ address: ADDRESS_MSG }))
      if (!covers.some((c) => c.address === address)) return reply(ctx, err(404, 'not_found', '资源不存在或无权访问'))
      covers = covers.filter((c) => c.address !== address)
      recordAdminAudit(ctx, { action: 'node.cover_host_delete', resource_type: 'node_cover_host', resource_id: null })
      ctx.send(200, { deleted: true })
    },
  },
}
