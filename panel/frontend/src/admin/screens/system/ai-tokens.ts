import { z } from 'zod'

// 设置 › AI 运维：AI 运维令牌（MCP）的接口形状与纯逻辑。形状照 panel/internal/module/auth/handler/api_tokens.go：
// 没有 omitempty 的字段必填，last_used_at / revoked_at 是指针（nullable）。校验文案与 auth service 的 CreateAPIToken 相同。

export const apiTokenSchema = z.object({
  id: z.string(),
  user_id: z.string(),
  owner_email: z.string(),
  name: z.string(),
  scope: z.enum(['read', 'write', 'support']),
  tail: z.string(),
  created_at: z.string(),
  expires_at: z.string(),
  last_used_at: z.string().nullable(),
  revoked_at: z.string().nullable(),
})
export type ApiToken = z.output<typeof apiTokenSchema>

export const apiTokenListSchema = z.object({
  tokens: z.array(apiTokenSchema),
  max_live: z.number(),
  max_days: z.number(),
})

/** 新建结果：secret 是明文，只在这一次响应里出现 */
export const apiTokenCreatedSchema = z.object({ token: apiTokenSchema, secret: z.string() })
export type ApiTokenCreated = z.output<typeof apiTokenCreatedSchema>

/** 吊销回 204 */
export const apiTokenRevoked = z.undefined()

export type ApiTokenScope = ApiToken['scope']
export const SCOPE_LABEL: Readonly<Record<ApiTokenScope, string>> = { read: '只读', write: '可写', support: '客服' }
export const DAY_OPTIONS = [7, 30, 90] as const
export const NAME_MAX = 40

export interface ApiTokenBody {
  name: string
  scope: ApiTokenScope
  days: number
}

type Fields = Partial<Record<'name' | 'scope' | 'days', string>>

/** 本地校验，与后端同键同文案（名称按字数，不是字节） */
export function checkApiTokenForm(input: ApiTokenBody): { ok: true; body: ApiTokenBody } | { ok: false; fields: Fields } {
  const name = input.name.trim()
  const fields: Fields = {}
  if (name === '') fields.name = '请填写名称'
  else if ([...name].length > NAME_MAX) fields.name = '名称最多 40 个字'
  // 控制字符：与后端 r < 0x20 || r == 0x7f 同口径
  else if ([...name].some((ch) => ch.charCodeAt(0) < 0x20 || ch.charCodeAt(0) === 0x7f)) fields.name = '名称不能含控制字符'
  if (!Number.isInteger(input.days) || input.days < 1 || input.days > 90) fields.days = '有效期在 1 到 90 天之间'
  return Object.keys(fields).length > 0 ? { ok: false, fields } : { ok: true, body: { ...input, name } }
}

export type TokenState = 'live' | 'expired' | 'revoked'

export function tokenState(t: ApiToken, now: Date): TokenState {
  if (t.revoked_at !== null) return 'revoked'
  return new Date(t.expires_at).getTime() <= now.getTime() ? 'expired' : 'live'
}

/** 在用的排前面，同一类里新建的在前（后端已按新建时间排好，这里只稳定地分组） */
export function sortTokens(rows: readonly ApiToken[], now: Date): ApiToken[] {
  const rank: Record<TokenState, number> = { live: 0, expired: 1, revoked: 2 }
  return rows.map((t, i) => ({ t, i })).sort((a, b) => rank[tokenState(a.t, now)] - rank[tokenState(b.t, now)] || a.i - b.i).map((x) => x.t)
}

/** MCP 地址：后台入口页所在的目录（反代前缀）下的 v1/mcp；hash 路由不影响 */
export function mcpUrl(pageHref: string): string {
  return new URL('v1/mcp', pageHref).toString()
}

/** Claude Code 一条命令接上；令牌只出现在这一次显示里 */
export function claudeCodeCommand(url: string, secret: string): string {
  return `claude mcp add --transport http pandora ${url} --header "Authorization: Bearer ${secret}"`
}

/** Cursor 等用 mcpServers JSON 配置的客户端 */
export function jsonConfig(url: string, secret: string): string {
  return JSON.stringify({ mcpServers: { pandora: { url, headers: { Authorization: `Bearer ${secret}` } } } }, null, 2)
}
