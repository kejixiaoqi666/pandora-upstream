import type { Json, MockContext, MockModule, MockResult } from '../types.ts'
import { recordAdminAudit } from './security-audit.ts'
import { mockDate } from '../clock.ts'

// ---------------------------------------------------------------------------
// 站点级 DoH 密钥（镜像 subscription/handler/doh_keys.go + service/doh_keys.go，迁移 00137）：
// GET|POST /v1/doh-keys、PATCH /v1/doh-keys/:id、POST /v1/doh-keys/:id/revoke（204）。
// 路由只挂登录，没有幂等中间件；新建返回一次性明文，库里只存哈希（这里只存末 4 位提示）。
// 校验顺序与文案照 Go 的 normalizeDoHKeyInput：标签 → 备注 → 每小时上限（0 = 缺省）。
// ---------------------------------------------------------------------------

const DEFAULT_LIMIT = 20000
const LIMIT_MAX = 1_000_000
const LABEL_MAX = 40
const NOTE_MAX = 200

const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: { error: { code, message, ...(fields ? { fields } : {}) } } })
const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)
const reply = (ctx: MockContext, r: MockResult) => ctx.send(r.status, r.body)
const BAD_REQUEST = err(400, 'bad_request', '请求体不是合法的 JSON')
const badType = (key: string) => err(400, 'bad_request', `字段 "${key}" 类型不正确`)
const NOT_FOUND = err(404, 'not_found', '密钥不存在')

interface Key {
  id: string
  label: string
  hint: string
  limit_per_hour: number
  active: boolean
  note: string
  created_at: string
  revoked_at: string | null
  last_used_at: string | null
}

// 种子：一把自用中的、一把已吊销的（演示灰显）；提示尾巴用假字符
let keys: Key[] = [
  {
    id: 'd0e1f2a3-0000-4000-8000-000000000001',
    label: '示例云',
    hint: 'Qk3x',
    limit_per_hour: DEFAULT_LIMIT,
    active: true,
    note: '自用，写进自己站的订阅模板',
    created_at: '2026-11-11T08:00:00Z',
    revoked_at: null,
    last_used_at: '2026-11-11T09:40:00Z',
  },
  {
    id: 'd0e1f2a3-0000-4000-8000-000000000002',
    label: '旧测试',
    hint: 'Zp9a',
    limit_per_hour: 500,
    active: false,
    note: '',
    created_at: '2026-11-09T08:00:00Z',
    revoked_at: '2026-11-10T08:00:00Z',
    last_used_at: null,
  },
]

const runeLen = (s: string) => [...s].length

/** 请求体里只许 Go DTO 的键（DisallowUnknownFields），类型不对给 400 */
function readBody(body: Json | null, allowed: readonly string[], types: Record<string, 'string' | 'number'>): { ok: true; body: Json } | { ok: false; result: MockResult } {
  if (!body) return { ok: false, result: BAD_REQUEST }
  for (const k of Object.keys(body)) {
    if (!allowed.includes(k)) return { ok: false, result: BAD_REQUEST }
  }
  for (const [k, t] of Object.entries(types)) {
    const v = body[k]
    if (v === undefined) continue
    // Go 里 limit_per_hour 是 int：非整数在 JSON 解码阶段就报 400
    if (typeof v !== t || (t === 'number' && !Number.isInteger(v))) return { ok: false, result: badType(k) }
  }
  return { ok: true, body }
}

/** 对应 Go 的 normalizeDoHKeyInput；editing 时标签不校验 */
function normalize(label: string, note: string, limit: number, editing: boolean): { ok: true; label: string; note: string; limit: number } | { ok: false; result: MockResult } {
  label = label.trim()
  note = note.trim()
  if (!editing && (label === '' || runeLen(label) > LABEL_MAX)) return { ok: false, result: invalid({ label: '名称必填，最多 40 个字' }) }
  if (runeLen(note) > NOTE_MAX) return { ok: false, result: invalid({ note: '备注最多 200 个字' }) }
  if (limit === 0) limit = DEFAULT_LIMIT
  if (limit < 1 || limit > LIMIT_MAX) return { ok: false, result: invalid({ limit_per_hour: '每小时上限必须是 1–1000000 的整数' }) }
  return { ok: true, label, note, limit }
}

const ALPHABET = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_'
/** 假令牌：pdk- 加 43 位 base64url 字符（32 字节编码后的长度），低熵占位，不会被当成真密钥 */
function fakeToken(): string {
  let s = ''
  for (let i = 0; i < 43; i++) s += ALPHABET[Math.floor(Math.random() * ALPHABET.length)]
  return 'pdk-' + s
}

export const dohKeysModule: MockModule = {
  routes: {
    'GET /v1/doh-keys': (ctx) => {
      ctx.send(200, { items: keys, limit: { default: DEFAULT_LIMIT, max: LIMIT_MAX } })
    },
    'POST /v1/doh-keys': async (ctx) => {
      const b = readBody(await ctx.body(), ['label', 'note', 'limit_per_hour'], { label: 'string', note: 'string', limit_per_hour: 'number' })
      if (!b.ok) return reply(ctx, b.result)
      const n = normalize(String(b.body.label ?? ''), String(b.body.note ?? ''), Number(b.body.limit_per_hour ?? 0), false)
      if (!n.ok) return reply(ctx, n.result)
      if (keys.some((k) => k.label === n.label)) return reply(ctx, err(409, 'conflict', '已有同名密钥'))
      const token = fakeToken()
      const key: Key = {
        id: crypto.randomUUID(),
        label: n.label,
        hint: token.slice(-4),
        limit_per_hour: n.limit,
        active: true,
        note: n.note,
        created_at: mockDate().toISOString(),
        revoked_at: null,
        last_used_at: null,
      }
      keys = [...keys, key]
      recordAdminAudit(ctx, { action: 'subscription.doh_key_created', resource_type: 'subscription_doh_key', resource_id: key.id })
      // 演示用的对外地址与备用地址用保留域
      ctx.send(201, {
        key,
        token,
        url: `https://doh.example.com/0123456789ab/${token}/dns-query`,
        backups: [`https://doh-backup.example.net/0123456789ab/${token}/dns-query`],
      })
    },
    'PATCH /v1/doh-keys/:id': async (ctx) => {
      const b = readBody(await ctx.body(), ['note', 'limit_per_hour'], { note: 'string', limit_per_hour: 'number' })
      if (!b.ok) return reply(ctx, b.result)
      const key = keys.find((k) => k.id === ctx.params.id)
      if (!key) return reply(ctx, NOT_FOUND)
      const n = normalize(key.label, String(b.body.note ?? ''), Number(b.body.limit_per_hour ?? 0), true)
      if (!n.ok) return reply(ctx, n.result)
      if (!key.active) return reply(ctx, err(409, 'conflict', '密钥已吊销，不能修改'))
      // 同值不写、不记审计（Go 同口径）
      if (key.note !== n.note || key.limit_per_hour !== n.limit) {
        key.note = n.note
        key.limit_per_hour = n.limit
        recordAdminAudit(ctx, { action: 'subscription.doh_key_updated', resource_type: 'subscription_doh_key', resource_id: key.id })
      }
      ctx.send(200, key)
    },
    'POST /v1/doh-keys/:id/revoke': async (ctx) => {
      const key = keys.find((k) => k.id === ctx.params.id)
      if (!key) return reply(ctx, NOT_FOUND)
      // 原因选填，没有请求体按空处理；有请求体时只许 reason
      const body = await ctx.body()
      if (body) {
        for (const k of Object.keys(body)) if (k !== 'reason') return reply(ctx, BAD_REQUEST)
        if (body.reason !== undefined && typeof body.reason !== 'string') return reply(ctx, badType('reason'))
      }
      // 已吊销的重复调用不报错、不再记审计
      if (key.active) {
        key.active = false
        key.revoked_at = mockDate().toISOString()
        recordAdminAudit(ctx, { action: 'subscription.doh_key_revoked', resource_type: 'subscription_doh_key', resource_id: key.id, reason: typeof body?.reason === 'string' ? body.reason.trim() : '' })
      }
      ctx.send(204)
    },
  },
}
