import { createHmac, randomBytes, randomUUID } from 'node:crypto'
import { encodeQr } from '../../src/customer/screens/common/qr.ts'
import type { AnonContext, MockApp, MockUser } from './types.ts'
import { rgbPng } from './ticket-images.ts'
import { mockNow, mockDate } from './clock.ts'

// ---------------------------------------------------------------------------
// 两步验证（TOTP）的假后端，口径照 Go identity/service/two_factor.go 与 auth/service/two_factor.go：
// RFC 6238、SHA1、30 秒、6 位、容前后各一个时间片；同一时间片的码只能用一次（last_step）；
// 10 个恢复码、每个只能用一次；登录第一步给一张 5 分钟、最多试 5 次的凭证，不跨入口。
// 用户端与后台是两个 vite 进程，各一份内存；状态按用户 id 记。
// ---------------------------------------------------------------------------

const PERIOD = 30
const SKEW = 1
const RECOVERY_COUNT = 10
const RECOVERY_ALPHABET = 'abcdefghjkmnpqrstuvwxyz23456789'
const CHALLENGE_TTL_MS = 5 * 60 * 1000
const CHALLENGE_TRIES = 5
const BASE32 = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'

interface TwoFactor {
  secret: string
  enabledAt: string | null
  lastStep: number
  /** 恢复码（小写、不带分隔符）→ 是否已用 */
  recovery: Map<string, boolean>
}

const states = new Map<string, TwoFactor>()

interface Challenge {
  userId: string
  app: MockApp
  amr: 'pwd' | 'mail_link'
  expires: number
  tries: number
}
const challenges = new Map<string, Challenge>()

function base32(bytes: Buffer): string {
  let bits = 0
  let value = 0
  let out = ''
  for (const b of bytes) {
    value = (value << 8) | b
    bits += 8
    while (bits >= 5) {
      out += BASE32[(value >>> (bits - 5)) & 31]
      bits -= 5
    }
  }
  if (bits > 0) out += BASE32[(value << (5 - bits)) & 31]
  return out
}

function unbase32(s: string): Buffer {
  let bits = 0
  let value = 0
  const out: number[] = []
  for (const ch of s.toUpperCase()) {
    const i = BASE32.indexOf(ch)
    if (i < 0) continue
    value = (value << 5) | i
    bits += 5
    if (bits >= 8) {
      out.push((value >>> (bits - 8)) & 0xff)
      bits -= 8
    }
  }
  return Buffer.from(out)
}

/** 某个时间片的动态码（与验证器 App 同一算法）；测试也用它算码 */
export function totpAt(secret: string, step: number): string {
  const counter = Buffer.alloc(8)
  counter.writeBigUInt64BE(BigInt(step))
  const mac = createHmac('sha1', unbase32(secret)).update(counter).digest()
  const off = mac[mac.length - 1]! & 0x0f
  const n = (mac.readUInt32BE(off) & 0x7fffffff) % 1_000_000
  return String(n).padStart(6, '0')
}

export const currentStep = (now = mockNow()) => Math.floor(now / 1000 / PERIOD)

function qrDataUrl(text: string): string {
  const m = encodeQr(text)
  if (!m) throw new Error('二维码内容过长')
  const scale = 6
  const quiet = 4
  const side = (m.size + quiet * 2) * scale
  const raw = Buffer.alloc((side * 3 + 1) * side, 255)
  for (let y = 0; y < side; y++) {
    const row = y * (side * 3 + 1)
    raw[row] = 0
    for (let x = 0; x < side; x++) {
      const mx = Math.floor(x / scale) - quiet
      const my = Math.floor(y / scale) - quiet
      if (m.modules[my]?.[mx]) raw.fill(0, row + 1 + x * 3, row + 4 + x * 3)
    }
  }
  return `data:image/png;base64,${rgbPng(side, side, raw).toString('base64')}`
}

function newRecoveryCodes(): string[] {
  const codes: string[] = []
  while (codes.length < RECOVERY_COUNT) {
    const bytes = randomBytes(10)
    const code = [...bytes].map((b) => RECOVERY_ALPHABET[b % RECOVERY_ALPHABET.length]).join('')
    if (!codes.includes(code)) codes.push(code)
  }
  return codes
}

const dropSeparators = (raw: string) => raw.replace(/[\s-]/g, '')

export function twoFactorEnabled(userId: string): boolean {
  return Boolean(states.get(userId)?.enabledAt)
}

/** 演示账号用：直接开好两步验证（密钥给定，恢复码随机） */
export function seedTwoFactor(userId: string, secret: string): void {
  states.set(userId, {
    secret,
    enabledAt: '2026-11-01T08:00:00Z',
    lastStep: 0,
    recovery: new Map(newRecoveryCodes().map((c) => [c, false])),
  })
}

export function twoFactorStatus(userId: string) {
  const st = states.get(userId)
  const on = Boolean(st?.enabledAt)
  return {
    enabled: on,
    enabled_at: on ? st!.enabledAt : null,
    recovery_codes: on ? [...st!.recovery.values()].filter((used) => !used).length : 0,
  }
}

/** POST me/two-factor/setup：已开启回 null（409） */
export function beginTwoFactor(userId: string, email: string, issuer: string) {
  if (twoFactorEnabled(userId)) return null
  const secret = base32(randomBytes(20))
  states.set(userId, { secret, enabledAt: null, lastStep: 0, recovery: new Map() })
  const label = encodeURIComponent(`${issuer}:${email}`)
  const url = `otpauth://totp/${label}?algorithm=SHA1&digits=6&issuer=${encodeURIComponent(issuer)}&period=30&secret=${secret}`
  return { secret, otpauth_url: url, qr: qrDataUrl(url) }
}

/** 在前后 SKEW 个时间片里找与 code 一致的那一片 */
function matchStep(secret: string, code: string, now = mockNow()): number | null {
  const cur = currentStep(now)
  for (let d = -SKEW; d <= SKEW; d++) if (totpAt(secret, cur + d) === code) return cur + d
  return null
}

/** POST me/two-factor/enable：'none' = 没生成过密钥或已开启（409），'bad' = 码不对（422），否则回恢复码 */
export function enableTwoFactor(userId: string, rawCode: string): string[] | 'none' | 'bad' {
  const st = states.get(userId)
  if (!st || st.enabledAt) return 'none'
  const step = matchStep(st.secret, dropSeparators(rawCode))
  if (step === null) return 'bad'
  const codes = newRecoveryCodes()
  st.enabledAt = mockDate().toISOString()
  st.lastStep = step
  st.recovery = new Map(codes.map((c) => [c, false]))
  return codes.map((c) => `${c.slice(0, 5)}-${c.slice(5)}`)
}

/** 验第二步：动态码或恢复码；'off' = 没开（Go 的 ErrTwoFactorNotEnabled），null = 码不对或用过 */
export function verifySecondFactor(userId: string, rawCode: string): 'otp' | 'recovery_code' | 'off' | null {
  const st = states.get(userId)
  if (!st?.enabledAt) return 'off'
  const code = dropSeparators(rawCode)
  if (/^\d{6}$/.test(code)) {
    const step = matchStep(st.secret, code)
    if (step === null || step <= st.lastStep) return null
    st.lastStep = step
    return 'otp'
  }
  const rc = code.toLowerCase()
  if (st.recovery.get(rc) !== false) return null
  st.recovery.set(rc, true)
  return 'recovery_code'
}

export function dropTwoFactor(userId: string): boolean {
  const on = twoFactorEnabled(userId)
  states.delete(userId)
  return on
}

export function issueChallenge(userId: string, app: MockApp, amr: Challenge['amr']) {
  const token = randomUUID().replaceAll('-', '')
  challenges.set(token, { userId, app, amr, expires: mockNow() + CHALLENGE_TTL_MS, tries: 0 })
  return { two_factor_required: true as const, challenge: token, expires_in: CHALLENGE_TTL_MS / 1000 }
}

/** 取一张凭证并记一次尝试；过期、别的入口、试满 5 次都当作没有 */
export function tryChallenge(token: string, app: MockApp): Challenge | null {
  const c = challenges.get(token)
  if (!c || c.app !== app || c.expires < mockNow()) return null
  c.tries++
  if (c.tries > CHALLENGE_TRIES) {
    challenges.delete(token)
    return null
  }
  return c
}

export function consumeChallenge(token: string): void {
  challenges.delete(token)
}

const str = (v: unknown) => (typeof v === 'string' ? v : '')

/** 请求体只收给定的键（照 Go 的 DisallowUnknownFields）；多余键回 false */
function onlyKeys(body: Record<string, unknown>, keys: readonly string[]): boolean {
  return Object.keys(body).every((k) => keys.includes(k))
}

/**
 * 「我的」五个接口（GET me/two-factor、POST setup / enable / disable / recovery-codes），文案照 Go identity/service/two_factor.go；
 * 不是这五条回 false 交给后面的路由
 */
export async function meTwoFactor(route: string, user: MockUser, ctx: Pick<AnonContext, 'body' | 'send' | 'fail'>, onEnabled: () => void): Promise<boolean> {
  const invalid = (fields: Record<string, string>) => ctx.fail(422, 'validation_failed', '请求参数校验未通过', fields)
  switch (route) {
    case 'GET /v1/me/two-factor':
      ctx.send(200, twoFactorStatus(user.userId))
      return true
    case 'POST /v1/me/two-factor/setup': {
      const out = beginTwoFactor(user.userId, user.email, 'Pandora')
      if (!out) ctx.fail(409, 'conflict', '两步验证已经开启')
      else ctx.send(200, out)
      return true
    }
    case 'POST /v1/me/two-factor/enable': {
      const body = await ctx.body()
      if (!body || !onlyKeys(body, ['code'])) ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      else if (!str(body.code)) invalid({ code: '必填' })
      else enableAnswer(ctx, user, invalid, enableTwoFactor(user.userId, str(body.code)), onEnabled)
      return true
    }
    case 'POST /v1/me/two-factor/disable':
    case 'POST /v1/me/two-factor/recovery-codes': {
      const body = await ctx.body()
      if (!body || !onlyKeys(body, ['password', 'code'])) ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      else disableAnswer(ctx, user, invalid, body, route === 'POST /v1/me/two-factor/recovery-codes')
      return true
    }
    default:
      return false
  }
}

type Invalid = (fields: Record<string, string>) => void

function enableAnswer(ctx: Pick<AnonContext, 'send' | 'fail'>, user: MockUser, invalid: Invalid, out: string[] | 'none' | 'bad', onEnabled: () => void) {
  if (out === 'none') ctx.fail(409, 'conflict', twoFactorEnabled(user.userId) ? '两步验证已经开启' : '请先生成二维码并用验证器扫码')
  else if (out === 'bad') invalid({ code: '动态码不正确或已用过' })
  else {
    // 同 Go EnableTwoFactor（P3.2）：开启成功时吊销本人其余会话、保留当前这条；错码不吊销
    onEnabled()
    ctx.send(200, { recovery_codes: out })
  }
}

/** 关闭与重新生成恢复码同样要口令加一个码；regenerate 时旧恢复码全部作废、回新的 10 个（同 Go RegenerateRecoveryCodes） */
function disableAnswer(ctx: Pick<AnonContext, 'send' | 'fail'>, user: MockUser, invalid: Invalid, body: Record<string, unknown>, regenerate: boolean) {
  const missing: Record<string, string> = {}
  if (!str(body.password)) missing.password = '必填'
  if (!str(body.code)) missing.code = '必填'
  if (Object.keys(missing).length) return invalid(missing)
  if (str(body.password) !== user.password) return invalid({ password: '当前密码不正确' })
  const method = verifySecondFactor(user.userId, str(body.code))
  if (method === 'off') return ctx.fail(409, 'conflict', '这个账号没有开启两步验证')
  if (method === null) return invalid({ code: '动态码不正确或已用过' })
  if (regenerate) {
    const codes = newRecoveryCodes()
    states.get(user.userId)!.recovery = new Map(codes.map((c) => [c, false]))
    return ctx.send(200, { recovery_codes: codes.map((c) => `${c.slice(0, 5)}-${c.slice(5)}`) })
  }
  dropTwoFactor(user.userId)
  ctx.send(200, { ok: true })
}
