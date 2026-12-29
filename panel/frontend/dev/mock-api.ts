import { randomUUID } from 'node:crypto'
import type { IncomingMessage, ServerResponse } from 'node:http'
import type { Plugin } from 'vite'
import { passwordProblem } from '../src/core/password.ts'
import { shareAppearance } from './mock/admin/content.ts'
import { ADMIN_MODULES } from './mock/admin/index.ts'
import { readSharedSiteName, readSharedTheme } from './mock/appearance-share.ts'
import { pickAdminEvent } from './mock/admin/events.ts'
import { adminWritesEnabled, onSwitchChanged } from './mock/admin/security.ts'
import { MOCK_SITE } from './mock/customer/fixtures.ts'
import { dropSeededDevices } from './mock/customer/account.ts'
import { CUSTOMER_MODULES } from './mock/customer/index.ts'
import { effectiveRegistrationMode, emailSuffixProblem, patchCustomerSignup, customerSignup } from './mock/customer/signup.ts'
import { resellerEnabled } from './mock/customer/reseller.ts'
import { consumeQuickLogin } from './mock/quick-login.ts'
import { allowMailLinkSend, consumeMailLink, issueMailLink, lastMailLink } from './mock/mail-link.ts'
import { consumeChallenge, issueChallenge, meTwoFactor, seedTwoFactor, tryChallenge, twoFactorEnabled, verifySecondFactor } from './mock/two-factor.ts'
import { findRoute, matchPattern, type AnonContext, type Json, type MockApp, type MockContext, type MockRaw, type MockResult, type MockUser } from './mock/types.ts'
import { mockNow } from './mock/clock.ts'
import { seedId } from './mock/ids.ts'

// ---------------------------------------------------------------------------
// 形状以 panel/internal/module/*/handler 的 Go 处理器为准。这里只放外壳接口与共用设施：
// 会话、幂等表、错误信封；模块接口写在 mock/<入口>/<模块>.ts，
// 一个模块一个文件、各自维护。先外壳、后模块，未匹配的 v1/ 一律 404 信封。
// POST /__mock/customer-signup 改用户端的注册方式、邮箱验证、降级开关等（dev/mock/customer/signup.ts），缺省与 Go 一致。
// ---------------------------------------------------------------------------
export const MOCK_ACCOUNTS = {
  admin: { email: 'admin@example.test', password: 'pandora-dev-pass' },
  customer: { email: 'user@example.test', password: 'pandora-dev-pass' },
} as const

/** 用户端演示用的停用账号：口令对时登录回 403「账号已停用」，口令错照旧 401（与 Go 一致）；不在用户表里，拿不到会话 */
export const MOCK_DISABLED_ACCOUNT = { email: 'disabled@example.test', password: 'pandora-dev-pass' } as const

/**
 * 已开好两步验证的演示账号（用户端与后台各一个，同邮箱同口令）：口令对后要动态码。
 * 密钥是 RFC 6238 文档里常见的示例值（低熵、公开），用 dev/mock/two-factor.ts 的 totpAt 或任何验证器算码
 */
export const MOCK_TWO_FACTOR_ACCOUNT = { email: 'totp@example.test', password: 'pandora-dev-pass', secret: 'JBSWY3DPEHPK3PXP' } as const

/** 与 Go auth/service/store.go 的 refreshGrace 一致 */
const REFRESH_GRACE_MS = 30 * 1000
/** access 令牌有效期（秒），与架构 8.3 一致 */
const ACCESS_EXPIRES_IN = 15 * 60
const TTL_SECONDS = 2592000

const RT_COOKIE: Record<MockApp, string> = { customer: 'pandora_rt', admin: 'pandora_admin_rt' }

/** 一条登录会话的 refresh 链：照 Go 记当前一枚、上一枚与轮换时间；retired 是更早的各代（Go 靠代数与 HMAC 认出它们） */
interface RefreshFamily {
  userId: string
  app: MockApp
  cur: string
  prev: string | null
  retired: Set<string>
  rotatedAt: number
}

function parseCookieHeader(header: string | undefined): Record<string, string> {
  const out: Record<string, string> = {}
  if (!header) return out
  for (const part of header.split(';')) {
    const eq = part.indexOf('=')
    if (eq < 0) continue
    const name = part.slice(0, eq).trim()
    const value = part.slice(eq + 1).trim()
    if (name) out[name] = value
  }
  return out
}

function setRefreshCookie(res: ServerResponse, app: MockApp, value: string, maxAge?: number) {
  const name = RT_COOKIE[app]
  // Amp 里的预览是跨站 iframe，Strict 的 cookie 存不下来、一刷新就掉线；经预览域名（https）来的才放宽，本机照 Go 用 Strict
  const embedded = res.req.headers['x-forwarded-proto'] === 'https'
  const attrs = ['HttpOnly', ...(embedded ? ['SameSite=None', 'Secure', 'Partitioned'] : ['SameSite=Strict']), 'Path=/v1/auth']
  if (maxAge === 0) attrs.push('Max-Age=0')
  else attrs.push(`Max-Age=${maxAge ?? TTL_SECONDS}`)
  res.setHeader('Set-Cookie', `${name}=${value}; ${attrs.join('; ')}`)
}

function clearRefreshCookie(res: ServerResponse, app: MockApp) {
  setRefreshCookie(res, app, '', 0)
}

// 后台与用户端的登录响应同形：后台不分权限，不带权限码
function tokenPayload(token: string, user: MockUser) {
  return { access_token: token, token_type: 'Bearer' as const, expires_in: ACCESS_EXPIRES_IN, user_id: user.userId }
}

interface Session {
  userId: string
  /** 建会话的时刻与 User-Agent：用户端「账号安全」列其它会话时用 */
  created: number
  userAgent: string
  /** 这条 access 所属的 refresh 链（登录或刷新时定）：开启两步验证时据此保留当前会话、吊销其余 */
  family?: RefreshFamily
}

/**
 * 幂等表的一格，仿 middleware/idempotency.go（契约 R85）：in_flight 在途；succeeded 只收 2xx，原样重放；
 * failed 收一切非 2xx（含 5xx 与处理器抛错），同 key 同请求再来时重新执行。指纹一旦记下就不变，
 * 无论哪种状态，同 key 换请求都回 409 idempotency_key_reuse。「已绑定业务资源的 failed 回 409」
 * 这一支假后端不模拟（模块处理器没有资源绑定的概念）
 */
interface Replay {
  fingerprint: string
  state: 'in_flight' | 'succeeded' | 'failed'
  result: MockResult | null
  /** 2xx 以不可重放完成时不存响应体，同 key 同请求再来回 409 conflict */
  unreplayable?: boolean
}

/**
 * 与 Go settings/handler/middleware.go 的 adminWriteAllowlist 逐条相同（路由模板，去掉 /v1 前缀），
 * 守卫是 Go 的 TestAdminWriteAllowlistMatchesMock。GET 类一律放行。
 */
const ADMIN_WRITE_ALLOWLIST = [
  'POST /auth/login',
  'POST /auth/refresh',
  'POST /auth/logout',
  'POST /me/password',
  'POST /auth/login/second-factor',
  'POST /me/two-factor/setup',
  'POST /me/two-factor/enable',
  'POST /me/two-factor/disable',
  'POST /me/two-factor/recovery-codes',
  'POST /switches/:code',
  'POST /mail/templates/preview',
  'POST /client-errors',
  'POST /mcp',
] as const

function adminWriteExempt(method: string, path: string): boolean {
  if (method === 'GET' || method === 'HEAD' || method === 'OPTIONS') return true
  const route = path.startsWith('/v1/') ? path.slice('/v1'.length) : path
  return ADMIN_WRITE_ALLOWLIST.some((pattern) => matchPattern(pattern, method, route) !== null)
}

function send(res: ServerResponse, status: number, body?: unknown) {
  res.statusCode = status
  if (body === undefined) {
    res.end()
    return
  }
  res.setHeader('Content-Type', 'application/json; charset=utf-8')
  res.end(JSON.stringify(body))
}

function sendRaw(res: ServerResponse, status: number, raw: MockRaw, replay = false) {
  res.statusCode = status
  res.setHeader('Content-Type', raw.contentType)
  res.setHeader('Cache-Control', 'no-store')
  if (!replay) for (const [name, value] of Object.entries(raw.headers ?? {})) res.setHeader(name, value)
  res.end(raw.text)
}

function fail(res: ServerResponse, status: number, code: string, message: string, fields?: Record<string, string>) {
  // request_id 同 Go：完整 UUID（Go 是 v7，这里 v4，形状一样）
  send(res, status, { error: { code, message, ...(fields ? { fields } : {}), request_id: randomUUID() } })
}

async function readBytes(req: IncomingMessage): Promise<Buffer> {
  const chunks: Buffer[] = []
  for await (const chunk of req) chunks.push(chunk as Buffer)
  return Buffer.concat(chunks)
}

function parseObject(text: string): Json | null {
  if (text === '') return {}
  try {
    const value: unknown = JSON.parse(text)
    return value && typeof value === 'object' && !Array.isArray(value) ? (value as Json) : null
  } catch {
    return null
  }
}

const str = (v: unknown) => (typeof v === 'string' ? v : '')

/** 可选 captcha_token：有则必须是字符串且不超过 4096 字符 */
function captchaFieldError(body: Json): Record<string, string> | null {
  if (!('captcha_token' in body)) return null
  const v = body.captcha_token
  if (typeof v === 'string' && v.length <= 4096) return null
  return { captcha_token: '人机验证参数无效' }
}

function initialUsers(app: MockApp): MockUser[] {
  const tf = { email: MOCK_TWO_FACTOR_ACCOUNT.email, password: MOCK_TWO_FACTOR_ACCOUNT.password, userId: seedId(`user:${MOCK_TWO_FACTOR_ACCOUNT.email}`), displayName: '周宁' }
  seedTwoFactor(tf.userId, MOCK_TWO_FACTOR_ACCOUNT.secret)
  if (app === 'customer') return [{ ...MOCK_ACCOUNTS.customer, userId: seedId(`user:${MOCK_ACCOUNTS.customer.email}`), displayName: '张伟' }, tf]
  return [{ ...MOCK_ACCOUNTS.admin, userId: seedId(`user:${MOCK_ACCOUNTS.admin.email}`), displayName: '林舟' }, tf]
}

export function mockApi(app: MockApp): Plugin {
  const users = new Map<string, MockUser>(initialUsers(app).map((u) => [u.email, u]))
  const sessions = new Map<string, Session>()
  const registrations = new Map<string, { email: string; code: string | null }>()
  const resets = new Map<string, { code: string; attempts: number }>()
  // 实时事件流的演示开关（POST /__mock/events）与开着的流（切断开时掐掉）
  let eventsMode: 'up' | 'down' | 'stop' = 'up'
  const openStreams = new Set<ServerResponse>()
  /** POST /__mock/edge-guard：让所有 /v1/ 请求回一张边缘防护的 HTML 403（登录与 refresh 放行，免得连演示账号都进不去） */
  let edgeGuard = false
  /**
   * POST /__mock/captcha {provider, site_key} | {off: true}：让 signup-config / login-config 回这份人机验证设置，
   * 口令登录没带 captcha_token 时回 422 fields.captcha（与 Go 的 LoginWithCaptcha 同口径）。演示环境不连服务商校验令牌，
   * 截图用 Cloudflare 公开的 Turnstile 测试 site key（1x00000000000000000000AA 恒通过）。
   */
  let mockCaptcha: { provider: 'recaptcha_v2' | 'recaptcha_v3' | 'turnstile'; site_key: string } | null = null
  const replays = new Map<string, Replay>()
  const refreshFamilies = new Set<RefreshFamily>()
  const modules = app === 'admin' ? ADMIN_MODULES : CUSTOMER_MODULES

  const findFamily = (value: string): { family: RefreshFamily; which: 'cur' | 'prev' | 'retired' } | null => {
    for (const family of refreshFamilies) {
      if (family.cur === value) return { family, which: 'cur' }
      if (family.prev === value) return { family, which: 'prev' }
      if (family.retired.has(value)) return { family, which: 'retired' }
    }
    return null
  }
  const dropFamiliesOf = (userId: string) => {
    for (const f of [...refreshFamilies]) {
      if (f.userId === userId) refreshFamilies.delete(f)
    }
  }
  const bindRefresh = (res: ServerResponse, userId: string) => {
    const value = randomUUID()
    const family: RefreshFamily = { userId, app, cur: value, prev: null, retired: new Set(), rotatedAt: mockNow() }
    refreshFamilies.add(family)
    setRefreshCookie(res, app, value)
    return family
  }
  // 后台假后端启动即按内存初值重写共享的生效主题与站点名：上次会话激活过的主题、改过的站点名不会残留到用户端
  if (app === 'admin') shareAppearance()

  const issue = (userId: string, req: IncomingMessage, family?: RefreshFamily) => {
    const token = `mock-${randomUUID()}`
    sessions.set(token, { userId, created: mockNow(), userAgent: String(req.headers['user-agent'] ?? ''), family })
    return token
  }
  /** 同 Go RevokeUser(uid, 当前会话)：吊销本人其余的 access 与 refresh 链，只留发这次请求的那条 */
  const revokeOtherSessions = (userId: string, keep: string) => {
    const kept = sessions.get(keep)?.family
    for (const [token, s] of sessions) if (s.userId === userId && token !== keep) sessions.delete(token)
    for (const f of [...refreshFamilies]) if (f.userId === userId && f !== kept) refreshFamilies.delete(f)
  }
  const bearer = (req: IncomingMessage) => {
    const header = req.headers.authorization ?? ''
    const token = header.startsWith('Bearer ') ? header.slice(7) : ''
    const session = sessions.get(token)
    return session ? { token, session } : null
  }
  const userById = (id: string) => [...users.values()].find((u) => u.userId === id)

  async function handle(req: IncomingMessage, res: ServerResponse, url: URL) {
    const method = req.method ?? 'GET'
    const path = url.pathname
    const route = `${method} ${path}`
    let raw: Promise<Buffer> | null = null
    const bytes = () => (raw ??= readBytes(req))
    const text = async () => (await bytes()).toString('utf8')
    const base: Omit<AnonContext, 'params'> = {
      app,
      req,
      res,
      method,
      path,
      query: url.searchParams,
      body: async () => parseObject(await text()),
      bytes,
      send: (status, body) => send(res, status, body),
      sendRaw: (status, raw) => sendRaw(res, status, raw),
      fail: (status, code, message, fields) => fail(res, status, code, message, fields),
    }

    // --- 只有假后端有：模拟边缘防护（Cloudflare 托管质询 / WAF、nginx limit_req）-----
    // 与真实情况一致：回一张没有错误信封的 HTML 403，前端据此弹「刷新页面完成人机验证」。
    if (route === 'POST /__mock/edge-guard') {
      const body = await base.body()
      edgeGuard = body?.block === true
      return send(res, 200, { block: edgeGuard })
    }
    if (route === 'POST /__mock/captcha') {
      const body = await base.body()
      const provider = body?.provider
      mockCaptcha =
        body?.off === true || (provider !== 'recaptcha_v2' && provider !== 'recaptcha_v3' && provider !== 'turnstile')
          ? null
          : { provider, site_key: str(body?.site_key) || '1x00000000000000000000AA' }
      return send(res, 200, { captcha: mockCaptcha })
    }
    if (edgeGuard && path.startsWith('/v1/') && path !== '/v1/auth/login' && path !== '/v1/auth/refresh') {
      sendRaw(res, 403, {
        contentType: 'text/html; charset=utf-8',
        headers: { 'cf-ray': '8a1b2c3d4e5f6a7b-HKG', server: 'cloudflare' },
        text: '<!DOCTYPE html><html><head><title>Just a moment...</title></head><body><h1>安全验证</h1><p>由 Cloudflare 提供安全保护</p></body></html>',
      })
      return
    }

    // --- 匿名接口：外壳 ------------------------------------------------------
    // 前端报错上报（Go clientlog）：两个入口都有、不要登录，假后端只回 204
    if (route === 'POST /v1/client-errors') return send(res, 204)
    // 站内行为上报（Go behavior）：只有用户端有、不要登录；假后端不存，照 Go 的形状回「记录开着」与收下的条数
    if (app === 'customer' && route === 'POST /v1/behavior') {
      const body = await base.body()
      const events: unknown = body?.events
      if (!str(body?.visitor) || !Array.isArray(events) || events.length === 0) return fail(res, 422, 'validation_failed', '请求参数校验未通过')
      return send(res, 200, { recording: true, accepted: events.length })
    }
    if (route === 'POST /v1/auth/login') {
      const body = await base.body()
      if (!body) return fail(res, 400, 'bad_request', '请求体不是合法的 JSON')
      const capErr = captchaFieldError(body)
      if (capErr) return fail(res, 422, 'validation_failed', '请求参数校验未通过', capErr)
      // 与 Go 同序：人机验证在查账号与口令之前，验证码不对时只回 captcha 字段
      if (mockCaptcha && !str(body.captcha_token)) {
        return fail(res, 422, 'validation_failed', '请求参数校验未通过', { captcha: '人机验证未通过，请重试' })
      }
      const email = str(body.email).trim().toLowerCase()
      if (app === 'customer' && email === MOCK_DISABLED_ACCOUNT.email) {
        // 停用账号：口令对才明确提示停用，口令错与没注册、口令错同一句
        if (str(body.password) === MOCK_DISABLED_ACCOUNT.password) return fail(res, 403, 'forbidden', '账号已停用')
        return fail(res, 401, 'unauthorized', '邮箱或密码不正确')
      }
      const user = users.get(email)
      // 同 Go（IAM-006，用户 11-30 定）：没注册与口令错同一句，不透露邮箱注册了没有
      if (!user || user.password !== str(body.password)) return fail(res, 401, 'unauthorized', '邮箱或密码不正确')
      // 同 Go：开了两步验证只给凭证，不建会话、不种 cookie
      if (twoFactorEnabled(user.userId)) return send(res, 200, issueChallenge(user.userId, app, 'pwd'))
      const token = issue(user.userId, req, bindRefresh(res, user.userId))
      return send(res, 200, tokenPayload(token, user))
    }
    // 同 Go auth/handler/two_factor.go：凭证 5 分钟、试 5 次即作废，不跨入口；码对才建会话
    if (route === 'POST /v1/auth/login/second-factor') {
      const body = await base.body()
      if (!body) return fail(res, 400, 'bad_request', '请求体不是合法的 JSON')
      const extra = Object.keys(body).find((k) => k !== 'challenge' && k !== 'code')
      if (extra) return fail(res, 400, 'bad_request', '请求体含有未知字段')
      const missing: Record<string, string> = {}
      if (!str(body.challenge)) missing.challenge = '必填'
      if (!str(body.code)) missing.code = '必填'
      if (Object.keys(missing).length) return fail(res, 422, 'validation_failed', '请求参数校验未通过', missing)
      const expired = () => fail(res, 401, 'unauthorized', '验证已超时，请重新登录')
      const c = tryChallenge(str(body.challenge), app)
      if (!c) return expired()
      const user = userById(c.userId)
      const method = user ? verifySecondFactor(c.userId, str(body.code)) : 'off'
      if (method === 'off' || !user) {
        consumeChallenge(str(body.challenge))
        return expired()
      }
      if (method === null) return fail(res, 422, 'validation_failed', '请求参数校验未通过', { code: '动态码不正确或已用过' })
      consumeChallenge(str(body.challenge))
      const token = issue(user.userId, req, bindRefresh(res, user.userId))
      return send(res, 200, tokenPayload(token, user))
    }
    if (route === 'POST /v1/auth/refresh') {
      const cookies = parseCookieHeader(req.headers.cookie)
      const rt = cookies[RT_COOKIE[app]]
      if (!rt) return fail(res, 401, 'unauthorized', '需要登录')
      const found = findFamily(rt)
      if (!found || found.family.app !== app) {
        clearRefreshCookie(res, app)
        return fail(res, 401, 'unauthorized', '需要登录')
      }
      const { family, which } = found
      const refreshedUser = userById(family.userId)
      if (!refreshedUser) {
        refreshFamilies.delete(family)
        clearRefreshCookie(res, app)
        return fail(res, 401, 'unauthorized', '需要登录')
      }
      const okBody = (access: string) => ({ access_token: access, token_type: 'Bearer' as const, expires_in: ACCESS_EXPIRES_IN })
      if (which === 'cur') {
        if (family.prev !== null) family.retired.add(family.prev)
        family.prev = family.cur
        family.cur = randomUUID()
        family.rotatedAt = mockNow()
        setRefreshCookie(res, app, family.cur)
        return send(res, 200, okBody(issue(refreshedUser.userId, req, family)))
      }
      // 上一枚在宽限内：照 Go 不改状态，把当前那一枚原样再发一遍（Go 用 HMAC 从上一枚重算出它，这里直接取）
      if (which === 'prev' && mockNow() - family.rotatedAt <= REFRESH_GRACE_MS) {
        setRefreshCookie(res, app, family.cur)
        return send(res, 200, okBody(issue(refreshedUser.userId, req, family)))
      }
      // 上一枚过了宽限、或更早的一代（会话已被别人往前轮换过）：照 Go 判为重放、吊销整条会话；假后端的 access 不挂会话，已发的 access 照旧到期，这点与 Go 不同、不影响前端流程
      refreshFamilies.delete(family)
      clearRefreshCookie(res, app)
      return fail(res, 401, 'unauthorized', '需要登录')
    }
    // 同 Go settings/handler 的 siteConfig：演示环境当作已配好发信，password_reset 只看 notify.email 有没有停用
    if (app === 'customer' && route === 'GET /v1/site-config') {
      const cfg = customerSignup()
      return send(res, 200, { registration_mode: effectiveRegistrationMode(), email_verification: cfg.email_verification, password_reset: !cfg.mail_paused, reseller_enabled: resellerEnabled, timezone: 'Asia/Shanghai' })
    }
    // 演示环境不连第三方人机验证；mail_link_login 同 Go：设置开了且 notify.email 没停用
    if (app === 'customer' && route === 'GET /v1/signup-config') {
      const cfg = customerSignup()
      return send(res, 200, { captcha: mockCaptcha, email_suffixes: cfg.email_suffixes, mail_link_login: cfg.mail_link_login && !cfg.mail_paused })
    }
    // 同 Go settings/handler 的 loginConfig：后台登录页登录前取人机验证设置，不要登录
    if (app === 'admin' && route === 'GET /v1/login-config') {
      return send(res, 200, { captcha: mockCaptcha })
    }
    if (app === 'customer' && route === 'GET /v1/appearance') {
      // 生效主题取后台假后端经 appearance-share 写下的那份（后台激活、用户端刷新即生效）；没开过后台时用内置默认
      const shared = readSharedTheme()
      return send(res, 200, {
        site_name: readSharedSiteName() ?? MOCK_SITE,
        theme: shared ? shared.theme : { id: randomUUID(), code: 'paper', name: '默认 · 森林绿', is_builtin: true, is_active: true, tokens: { light: {}, dark: {} }, branding: {} },
        slots: { 'customer.login.notice': '<p>国庆活动：全场 8 折，优惠码 AUTUMN26</p>' },
      })
    }
    if (app === 'customer' && route === 'POST /v1/auth/register/start') {
      const body = await base.body()
      if (!body) return fail(res, 400, 'bad_request', '请求体不是合法的 JSON')
      const capErr = captchaFieldError(body)
      if (capErr) return fail(res, 422, 'validation_failed', '请求参数校验未通过', capErr)
      const email = str(body.email).trim().toLowerCase()
      if (!/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(email)) return fail(res, 422, 'validation_failed', '请求参数校验未通过', { email: '邮箱格式不正确' })
      const suffix = emailSuffixProblem(email)
      if (suffix) return fail(res, 422, 'validation_failed', '请求参数校验未通过', { email: suffix })
      const cfg = customerSignup()
      const mode = effectiveRegistrationMode()
      if (mode === 'closed') return fail(res, 403, 'forbidden', '注册已关闭')
      if (cfg.email_verification && cfg.mail_paused) return fail(res, 503, 'service_unavailable', '邮件发送暂停，暂时无法注册，请稍后再试')
      const invite = str(body.invite_code).trim().toUpperCase()
      // 仅邀请时必填；开放注册时选填，填了也要有效（同 Go resolveInviteAtStart）。演示里唯一有效的邀请码是 PANDORA
      if (mode === 'invite_only' && !invite) return fail(res, 403, 'forbidden', '需要邀请码才能注册')
      if (invite && invite !== 'PANDORA') return fail(res, 403, 'forbidden', '邀请码无效或已失效')
      // 同 Go StartRegistration（IAM-006）：邮箱已有账号照常给令牌但不发码，看起来与没注册过的一样
      const taken = users.has(email)
      const token = randomUUID()
      registrations.set(token, { email, code: cfg.email_verification ? (taken ? '' : '123456') : null })
      return send(res, 200, {
        registration_token: token,
        verification_required: cfg.email_verification,
        expires_at: new Date(mockNow() + 600_000).toISOString(),
        message: '若该邮箱可用于注册，验证码已发送',
        // 同 Go 开发模式：只在要验证且真发了码时带
        ...(cfg.email_verification && !taken ? { dev_code: '123456' } : {}),
      })
    }
    if (app === 'customer' && route === 'POST /v1/auth/register/complete') {
      const body = await base.body()
      if (!body) return fail(res, 400, 'bad_request', '请求体不是合法的 JSON')
      const reg = registrations.get(str(body.registration_token))
      if (!reg) return fail(res, 403, 'forbidden', '注册已过期，请重新获取验证码')
      if (reg.code !== null && reg.code !== str(body.code)) return fail(res, 422, 'validation_failed', '请求参数校验未通过', { code: '验证码错误或已失效，请重新获取' })
      const password = str(body.password)
      const passwordRule = passwordProblem(password)
      if (passwordRule) return fail(res, 422, 'validation_failed', '请求参数校验未通过', { password: passwordRule })
      // 同 Go CompleteRegistration：邮箱已有账号回过期，不透露邮箱注册了没有
      if (users.has(reg.email)) return fail(res, 403, 'forbidden', '注册已过期，请重新获取验证码')
      registrations.delete(str(body.registration_token))
      const user: MockUser = { email: reg.email, password, userId: randomUUID(), displayName: null, termsAcceptedAt: null }
      users.set(reg.email, user)
      return send(res, 201, { user_id: user.userId, email: user.email })
    }
    // 找回密码（identity.StartPasswordReset / CompletePasswordReset）：邮箱注册没注册回同一句、没注册的不发码（IAM-006）；
    // 演示验证码固定 123456，出现在 dev_code 里（与 Go 开发模式一致）
    if (app === 'customer' && route === 'POST /v1/auth/password-reset/start') {
      const body = await base.body()
      if (!body) return fail(res, 400, 'bad_request', '请求体不是合法的 JSON')
      const capErr = captchaFieldError(body)
      if (capErr) return fail(res, 422, 'validation_failed', '请求参数校验未通过', capErr)
      const email = str(body.email).trim().toLowerCase()
      if (!/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(email)) return fail(res, 422, 'validation_failed', '请求参数校验未通过', { email: '邮箱格式不正确' })
      if (customerSignup().mail_paused) return fail(res, 503, 'service_unavailable', '邮件发送暂停，暂时无法找回密码，请稍后再试')
      const known = users.has(email)
      if (known) resets.set(email, { code: '123456', attempts: 0 })
      return send(res, 200, {
        expires_at: new Date(mockNow() + 600_000).toISOString(),
        message: '若该邮箱已注册，验证码已发送',
        ...(known ? { dev_code: '123456' } : {}),
      })
    }
    if (app === 'customer' && route === 'POST /v1/auth/password-reset/complete') {
      const body = await base.body()
      if (!body) return fail(res, 400, 'bad_request', '请求体不是合法的 JSON')
      const email = str(body.email).trim().toLowerCase()
      const invalid = () => fail(res, 422, 'validation_failed', '请求参数校验未通过', { code: '验证码错误或已失效，请重新获取' })
      if (!/^\d{6}$/.test(str(body.code))) return invalid()
      const password = str(body.new_password)
      const passwordRule = passwordProblem(password)
      if (passwordRule) return fail(res, 422, 'validation_failed', '请求参数校验未通过', { password: passwordRule })
      const pending = resets.get(email)
      const user = users.get(email)
      if (!pending || !user || pending.attempts >= 5) return invalid()
      if (pending.code !== str(body.code)) {
        pending.attempts++
        return invalid()
      }
      resets.delete(email)
      user.password = password
      // 用户定：重置后吊销该账号的全部登录
      for (const [token, s] of sessions) if (s.userId === user.userId) sessions.delete(token)
      dropFamiliesOf(user.userId)
      return send(res, 200, { ok: true })
    }
    if (app === 'customer' && route === 'POST /v1/auth/quick-login') {
      const body = await base.body()
      const userId = consumeQuickLogin(str(body?.token))
      if (!userId) return fail(res, 401, 'unauthorized', '快捷登录链接无效或已过期')
      const token = issue(userId, req, bindRefresh(res, userId))
      return send(res, 200, { access_token: token, token_type: 'Bearer', expires_in: ACCESS_EXPIRES_IN })
    }
    if (app === 'customer' && route === 'POST /v1/auth/mail-link/start') {
      const body = await base.body()
      if (!body) return fail(res, 400, 'bad_request', '请求体不是合法的 JSON')
      // 同 Go StartMailLogin：先看设置开没开，再看 notify.email，最后才校验邮箱
      if (!customerSignup().mail_link_login) return fail(res, 403, 'forbidden', '邮件链接登录未开启')
      if (customerSignup().mail_paused) return fail(res, 503, 'service_unavailable', '邮件发送暂停，暂时无法用邮件登录，请稍后再试')
      // 与找回第 1 步同口径：开了人机验证时带 captcha_token（演示环境不连第三方，只校验类型）
      const capErr = captchaFieldError(body)
      if (capErr) return fail(res, 422, 'validation_failed', '请求参数校验未通过', capErr)
      const email = str(body.email).trim().toLowerCase()
      if (!/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(email)) return fail(res, 422, 'validation_failed', '请求参数校验未通过', { email: '邮箱格式不正确' })
      if (!allowMailLinkSend(email)) return fail(res, 429, 'rate_limited', '请求过于频繁，请稍后再试')
      // 同 Go StartMailLogin（IAM-006）：没注册的邮箱不发信，回的与注册了的一样
      const user = users.get(email)
      if (user) console.info('[mock] 邮件登录链接：#/mail-login/' + issueMailLink(user.userId))
      return send(res, 200, { ok: true, message: '如果这个邮箱已注册，登录链接已发出，15 分钟内有效' })
    }
    if (app === 'customer' && route === 'POST /v1/auth/mail-link/login') {
      const body = await base.body()
      const userId = consumeMailLink(str(body?.token))
      if (!userId) return fail(res, 401, 'unauthorized', '登录链接无效或已过期，请重新获取')
      // 同 Go（用户 11-13 定）：开了两步验证的账号用邮件链接登录也要动态码
      if (twoFactorEnabled(userId)) return send(res, 200, issueChallenge(userId, app, 'mail_link'))
      const token = issue(userId, req, bindRefresh(res, userId))
      return send(res, 200, { access_token: token, token_type: 'Bearer', expires_in: ACCESS_EXPIRES_IN })
    }
    if (app === 'customer' && route === 'POST /v1/invite/visit') {
      return send(res, 200, { ok: true })
    }
    // 只有假后端有：让实时事件流断开（测后台「实时更新已暂停」提示，批 8.2）。mode：up 正常；down 断开并让重连回 503（会一直重连）；
    // stop 断开并回 403（前端按 4xx 停下、不再连）。切到 down / stop 时立刻掐断已开的流
    if (route === 'POST /__mock/events') {
      const body = await base.body()
      const mode = str(body?.mode)
      if (mode !== 'up' && mode !== 'down' && mode !== 'stop') return fail(res, 422, 'validation_failed', '请求参数校验未通过', { mode: '只能是 up、down、stop' })
      eventsMode = mode
      if (mode !== 'up') for (const open of openStreams) open.destroy()
      return send(res, 200, { mode })
    }
    // 只有假后端有：把所有会话的上一次轮换拨到宽限之外，用来测「旧 cookie 超过 30 秒再用 = 重放」
    if (route === 'POST /__mock/expire-refresh-grace') {
      refreshFamilies.forEach((f) => (f.rotatedAt = 0))
      return send(res, 204)
    }
    // 只有假后端有：打开就登录好并跳到指定页，给预览链接用，能反复打开。to 是 # 后面的地址，email 缺省为本端演示账号
    if (route === 'GET /__mock/login') {
      const user = users.get(url.searchParams.get('email') ?? MOCK_ACCOUNTS[app].email)
      const to = url.searchParams.get('to') ?? (app === 'customer' ? '/subs' : '/')
      if (!user) return fail(res, 404, 'not_found', '没有这个演示账号')
      if (!/^\/[\w/?=&.%-]*$/.test(to)) return fail(res, 422, 'validation_failed', '请求参数校验未通过', { to: '要以 / 开头的页面地址' })
      bindRefresh(res, user.userId)
      // 登录标志在 localStorage（src/core/token.ts），只能由页面写；没有它前端开机不去 refresh
      return sendRaw(res, 200, {
        contentType: 'text/html; charset=utf-8',
        text: `<!doctype html><script>localStorage.setItem('pandora-${app}-session','1');location.replace(${JSON.stringify(`/#${to}`)})</script>`,
      })
    }
    // 只有假后端有：让测试与演示拿到刚发的登录链接
    if (app === 'customer' && route === 'GET /__mock/mail-link') {
      return send(res, 200, { token: lastMailLink() })
    }
    // 只有假后端有：改用户端的注册与发信配置（后台假后端是另一个进程，改不到这里）。只改给出的键，reset: true 先恢复缺省
    if (app === 'customer' && route === 'POST /__mock/customer-signup') {
      const body = await base.body()
      if (!body) return fail(res, 400, 'bad_request', '请求体不是合法的 JSON')
      const fields = patchCustomerSignup(body)
      if (fields) return fail(res, 422, 'validation_failed', '请求参数校验未通过', fields)
      return send(res, 200, customerSignup())
    }

    // --- admin.writes 只读门：Go 挂在整棵 /v1 上、先于认证 ----------------------
    if (app === 'admin' && !adminWriteExempt(method, path) && !adminWritesEnabled()) return fail(res, 503, 'service_unavailable', '管理端只读模式')

    // --- 匿名接口：模块 ------------------------------------------------------
    const anon = findRoute(
      modules.map((m) => m.anonymous),
      method,
      path,
    )
    if (anon) return anon.handler({ ...base, params: anon.params })

    // 登出不要求 access 有效（照 Go：凭 cookie 吊销会话；带着有效 Bearer 也一并作废；两样都没有也回 204）
    if (route === 'POST /v1/auth/logout') {
      const current = bearer(req)
      if (current) sessions.delete(current.token)
      const cookies = parseCookieHeader(req.headers.cookie)
      const rt = cookies[RT_COOKIE[app]]
      if (rt) {
        const found = findFamily(rt)
        // 照 Go：本会话签发过的任一代（含被换下的旧代）都能退出整条会话
        if (found) refreshFamilies.delete(found.family)
      }
      clearRefreshCookie(res, app)
      return send(res, 204)
    }

    // --- 以下需登录 ----------------------------------------------------------
    const auth = bearer(req)
    const user = auth ? userById(auth.session.userId) : undefined
    if (!auth || !user) return fail(res, 401, 'unauthorized', '需要登录')

    if (route === 'GET /v1/events') {
      if (eventsMode === 'down') return fail(res, 503, 'service_unavailable', '服务暂时不可用，请稍后重试')
      if (eventsMode === 'stop') return fail(res, 403, 'forbidden', '没有权限执行此操作')
      return stream(req, res)
    }

    // 「我的」两步验证：两个入口共用（同 Go identity/handler/two_factor.go 的 registerTwoFactorMe）
    if (path.startsWith('/v1/me/two-factor')) {
      if (await meTwoFactor(route, user, base, () => {
        revokeOtherSessions(user.userId, auth.token)
        if (app === 'customer') dropSeededDevices(user.userId)
      })) return
    }

    if (app === 'admin') {
      if (route === 'GET /v1/me') {
        return send(res, 200, { user_id: user.userId, email: user.email, display_name: user.displayName })
      }
      if (route === 'POST /v1/me/password') {
        const body = await base.body()
        if (!body) return fail(res, 400, 'bad_request', '请求体不是合法的 JSON')
        const oldPw = str(body.old_password)
        const newPw = str(body.new_password)
        if (!oldPw || !newPw) return fail(res, 422, 'validation_failed', '请求参数校验未通过', { old_password: '当前密码必填', new_password: '新密码必填' })
        if (oldPw !== user.password) return fail(res, 401, 'unauthorized', '当前密码不正确')
        if (newPw === oldPw) return fail(res, 400, 'bad_request', '新密码不能与当前密码相同')
        const passwordRule = passwordProblem(newPw, true)
        if (passwordRule) return fail(res, 422, 'validation_failed', '请求参数校验未通过', { password: passwordRule })
        user.password = newPw
        for (const [token, s] of sessions) if (s.userId === user.userId) sessions.delete(token)
        dropFamiliesOf(user.userId)
        return send(res, 200, { ok: true })
      }
    } else if (route === 'GET /v1/me') {
      return send(res, 200, {
        user_id: user.userId,
        email: user.email,
        display_name: user.displayName,
        status: 'active',
        created_at: '2026-05-04T11:40:00Z',
        terms_accepted_at: user.termsAcceptedAt === undefined ? '2026-05-04T11:41:00Z' : user.termsAcceptedAt,
      })
    } else if (route === 'POST /v1/me/terms') {
      user.termsAcceptedAt ??= new Date(mockNow()).toISOString()
      return send(res, 204)
    }

    // --- 需登录接口：模块 ----------------------------------------------------
    const found = findRoute(
      modules.map((m) => m.routes),
      method,
      path,
    )
    if (!found) return fail(res, 404, 'not_found', '资源不存在或无权访问')
    const ctx: MockContext = {
      ...base,
      params: found.params,
      user,
      // 一次登录是一个会话（同 Go：refresh 轮换不新建会话）：同一条 refresh 链的多枚 access 只算一条、取最新的，
      // 与当前请求同链的不算「其他」；否则每刷新一次页面「登录的设备」就多一台
      otherSessions: () => {
        const mine = sessions.get(auth.token)?.family
        const latest = new Map<unknown, { token: string; created: number; userAgent: string }>()
        for (const [token, s] of sessions) {
          if (s.userId !== user.userId || token === auth.token || (mine && s.family === mine)) continue
          const key = s.family ?? token
          const seen = latest.get(key)
          if (!seen || seen.created <= s.created) latest.set(key, { token, created: s.created, userAgent: s.userAgent })
        }
        return [...latest.values()]
      },
      // 吊销一个会话 = 吊销它整条 refresh 链与链上所有 access
      revokeSession: (token) => {
        const target = sessions.get(token)
        if (target?.userId !== user.userId) return false
        for (const [t, s] of sessions) if (t === token || (target.family && s.family === target.family)) sessions.delete(t)
        if (target.family) refreshFamilies.delete(target.family)
        return true
      },
      idempotent: async (scope, run) => {
        const key = req.headers['idempotency-key']
        if (typeof key !== 'string' || !/^[\x21-\x7e]{1,255}$/.test(key)) return fail(res, 400, 'bad_request', '缺少或非法的 Idempotency-Key')
        const slot = `${user.userId}\n${scope}\n${key}`
        const fingerprint = `${method} ${url.pathname}${url.search}\n${await text()}`
        const seen = replays.get(slot)
        if (seen) {
          if (seen.fingerprint !== fingerprint) return fail(res, 409, 'idempotency_key_reuse', '幂等键已用于另一个请求')
          if (seen.state === 'in_flight') return fail(res, 409, 'conflict', '同一请求正在处理')
          if (seen.state === 'succeeded' && seen.unreplayable) return fail(res, 409, 'conflict', '同一请求正在处理或需要人工核对，请稍后重试')
          if (seen.state === 'succeeded' && seen.result) return seen.result.raw ? sendRaw(res, seen.result.status, seen.result.raw, true) : send(res, seen.result.status, seen.result.body)
          // failed：接管这一格，重新执行
        }
        replays.set(slot, { fingerprint, state: 'in_flight', result: null })
        try {
          const result = await run()
          const ok = result.status >= 200 && result.status < 300
          replays.set(
            slot,
            ok
              ? result.unreplayable
                ? { fingerprint, state: 'succeeded', result: null, unreplayable: true }
                : { fingerprint, state: 'succeeded', result }
              : { fingerprint, state: 'failed', result: null },
          )
          if (result.raw) sendRaw(res, result.status, result.raw)
          else send(res, result.status, result.body)
        } catch (err) {
          replays.set(slot, { fingerprint, state: 'failed', result: null })
          throw err
        }
      },
    }
    return found.handler(ctx)
  }

  // 与后端同帧格式：首帧 retry，事件 id / event / data，25 秒注释心跳；这里每 15 秒随机推一条表变更（后台取种子里真有的行，见 mock/admin/events.ts），
  // 后台另在降级开关切换后立即推 switches.changed
  function stream(req: IncomingMessage, res: ServerResponse) {
    openStreams.add(res)
    res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-store', Connection: 'keep-alive' })
    res.write('retry: 5000\n\n')
    let seq = 0
    const unsubscribe = app === 'admin' ? onSwitchChanged((payload) => res.write(`id: ${++seq}\nevent: switches.changed\ndata: ${JSON.stringify(payload)}\n\n`)) : () => undefined
    const tick = setInterval(() => {
      const { topic, payload } = app === 'admin' ? pickAdminEvent() : pickCustomerEvent()
      res.write(`id: ${++seq}\nevent: ${topic}\ndata: ${JSON.stringify(payload)}\n\n`)
    }, 15_000)
    const ping = setInterval(() => res.write(': ping\n\n'), 25_000)
    req.on('close', () => {
      openStreams.delete(res)
      unsubscribe()
      clearInterval(tick)
      clearInterval(ping)
    })
  }

  return {
    name: 'pandora-mock-api',
    apply: 'serve',
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        const url = new URL(req.url ?? '/', 'http://mock.local')
        if (!url.pathname.startsWith('/v1/') && !url.pathname.startsWith('/__mock/')) return next()
        handle(req, res, url).catch((err: unknown) => {
          server.config.logger.error(`[mock-api] ${String(err)}`)
          if (!res.headersSent) fail(res, 500, 'internal_error', '服务暂时不可用，请稍后重试')
        })
      })
      const account = app === 'admin' ? MOCK_ACCOUNTS.admin : MOCK_ACCOUNTS.customer
      server.config.logger.info(`  mock api (${app}): ${account.email}，口令 ${account.password}`)
    },
  }
}

const CUSTOMER_TOPICS: ReadonlyArray<readonly [string, string]> = [
  ['orders.changed', 'orders'],
  ['announcements.changed', 'announcements'],
]

function pickCustomerEvent() {
  const [topic, table] = CUSTOMER_TOPICS[Math.floor(Math.random() * CUSTOMER_TOPICS.length)]!
  const op = ['INSERT', 'UPDATE', 'UPDATE', 'DELETE'][Math.floor(Math.random() * 4)]!
  return { topic, payload: { table, op, id: randomUUID() } }
}
