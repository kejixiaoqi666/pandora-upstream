import type { Json, MockContext, MockModule, MockResult } from '../types.ts'
import { mockDate } from '../clock.ts'
import { seedId } from '../ids.ts'
import { adminMcpEnabled } from './security.ts'
import { recordAdminAudit } from './security-audit.ts'

// ---------------------------------------------------------------------------
// AI 运维令牌（镜像 auth/handler/api_tokens.go + service/api_tokens.go，迁移 00259）：
// GET|POST /v1/api-tokens、DELETE /v1/api-tokens/:id（204）。三条都挂发布开关 release.admin.mcp，关着回 503；
// 没有幂等中间件。新建回一次性明文，这里只存末 4 位。校验顺序与文案照 Go 的 CreateAPIToken：名称 → 权限 → 有效期。
// MCP 入口 POST /v1/mcp 只给 AI 客户端用，假后端不模拟。
// ---------------------------------------------------------------------------

const MAX_LIVE = 10
const MAX_DAYS = 90
const DAY = 86_400_000
// 种子的主人是演示管理员（dev/mock-api.ts 的 MOCK_ACCOUNTS.admin）
const ADMIN_EMAIL = 'admin@example.test'
const ADMIN_ID = seedId(`user:${ADMIN_EMAIL}`)

const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: { error: { code, message, ...(fields ? { fields } : {}) } } })
const reply = (ctx: MockContext, r: MockResult) => ctx.send(r.status, r.body)
const CLOSED = err(503, 'service_unavailable', 'AI 运维（MCP）还没打开：在后台「设置 › 降级开关」打开')
const BAD_REQUEST = err(400, 'bad_request', '请求体不是合法的 JSON')
const badType = (key: string) => err(400, 'bad_request', `字段 "${key}" 类型不正确`)

interface Token {
  id: string
  user_id: string
  owner_email: string
  name: string
  scope: 'read' | 'write' | 'support'
  tail: string
  created_at: string
  expires_at: string
  last_used_at: string | null
  revoked_at: string | null
}

// 种子：一个在用的只读令牌（演示最近使用），一个已吊销的可写令牌（演示灰显）；提示尾巴用假字符
let tokens: Token[] = [
  {
    id: 'a1c0ffee-0000-4000-8000-000000000001',
    user_id: ADMIN_ID,
    owner_email: ADMIN_EMAIL,
    name: '巡检（Claude Code）',
    scope: 'read',
    tail: 'Xq3k',
    created_at: '2026-12-20T02:00:00Z',
    expires_at: '2027-01-19T02:00:00Z',
    last_used_at: '2026-12-27T13:20:00Z',
    revoked_at: null,
  },
  {
    id: 'a1c0ffee-0000-4000-8000-000000000002',
    user_id: ADMIN_ID,
    owner_email: ADMIN_EMAIL,
    name: '旧测试',
    scope: 'write',
    tail: 'p9Za',
    created_at: '2026-12-01T02:00:00Z',
    expires_at: '2026-12-31T02:00:00Z',
    last_used_at: null,
    revoked_at: '2026-12-05T02:00:00Z',
  },
]

const ALPHABET = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_'
/** 假令牌：运维令牌 pdmcp_、客服令牌 pdsup_，加 43 位 base64url 字符（32 字节编码后的长度），低熵占位 */
function fakeSecret(scope: Token['scope']): string {
  let s = ''
  for (let i = 0; i < 43; i++) s += ALPHABET[Math.floor(Math.random() * ALPHABET.length)]
  return (scope === 'support' ? 'pdsup_' : 'pdmcp_') + s
}

function validate(body: Json): Record<string, string> {
  const fields: Record<string, string> = {}
  const name = String(body.name ?? '').trim()
  const n = [...name].length
  if (n === 0) fields.name = '请填写名称'
  else if (n > 40) fields.name = '名称最多 40 个字'
  else if ([...name].some((ch) => ch.charCodeAt(0) < 0x20 || ch.charCodeAt(0) === 0x7f)) fields.name = '名称不能含控制字符'
  if (body.scope !== 'read' && body.scope !== 'write' && body.scope !== 'support') fields.scope = '请选择只读、可写或客服'
  const days = Number(body.days ?? 0)
  if (days < 1 || days > MAX_DAYS) fields.days = '有效期在 1 到 90 天之间'
  return fields
}

export const apiTokensModule: MockModule = {
  routes: {
    'GET /v1/api-tokens': (ctx) => {
      if (!adminMcpEnabled()) return reply(ctx, CLOSED)
      ctx.send(200, { tokens: [...tokens].sort((a, b) => b.created_at.localeCompare(a.created_at)), max_live: MAX_LIVE, max_days: MAX_DAYS })
    },
    'POST /v1/api-tokens': async (ctx) => {
      if (!adminMcpEnabled()) return reply(ctx, CLOSED)
      const body = await ctx.body()
      if (!body) return reply(ctx, BAD_REQUEST)
      for (const k of Object.keys(body)) if (!['name', 'scope', 'days'].includes(k)) return reply(ctx, BAD_REQUEST)
      if (body.name !== undefined && typeof body.name !== 'string') return reply(ctx, badType('name'))
      if (body.scope !== undefined && typeof body.scope !== 'string') return reply(ctx, badType('scope'))
      // Go 里 days 是 int：非整数在解码阶段就报 400
      if (body.days !== undefined && (typeof body.days !== 'number' || !Number.isInteger(body.days))) return reply(ctx, badType('days'))
      const fields = validate(body)
      if (Object.keys(fields).length > 0) return reply(ctx, err(422, 'validation_failed', '请求参数校验未通过', fields))
      const now = mockDate()
      const live = tokens.filter((t) => t.user_id === ctx.user.userId && t.revoked_at === null && new Date(t.expires_at) > now)
      if (live.length >= MAX_LIVE) return reply(ctx, err(409, 'conflict', '每人最多 10 个在用的令牌，先吊销不用的'))
      const secret = fakeSecret(body.scope as Token['scope'])
      const token: Token = {
        id: crypto.randomUUID(),
        user_id: ctx.user.userId,
        owner_email: ctx.user.email,
        name: String(body.name).trim(),
        scope: body.scope as Token['scope'],
        tail: secret.slice(-4),
        created_at: now.toISOString(),
        expires_at: new Date(now.getTime() + Number(body.days) * DAY).toISOString(),
        last_used_at: null,
        revoked_at: null,
      }
      tokens = [token, ...tokens]
      recordAdminAudit(ctx, { action: 'admin.api_token_created', resource_type: 'api_token', resource_id: token.id })
      ctx.send(201, { token, secret })
    },
    'DELETE /v1/api-tokens/:id': (ctx) => {
      if (!adminMcpEnabled()) return reply(ctx, CLOSED)
      const t = tokens.find((x) => x.id === ctx.params.id)
      if (!t || t.revoked_at !== null) return reply(ctx, err(404, 'not_found', '令牌不存在或已吊销'))
      t.revoked_at = mockDate().toISOString()
      recordAdminAudit(ctx, { action: 'admin.api_token_revoked', resource_type: 'api_token', resource_id: t.id })
      ctx.send(204)
    },
  },
}
