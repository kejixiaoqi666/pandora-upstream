import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS, MOCK_TWO_FACTOR_ACCOUNT } from '../dev/mock-api'
import { currentStep, totpAt } from '../dev/mock/two-factor'
import { createApiClient } from '../src/core/api'
import { loginResultSchema } from '../src/core/second-factor'
import { createTokenStore } from '../src/core/token'
import { consumeMailLogin } from '../src/customer/MailLinkLogin'
import { twoFactorEnabledSchema, twoFactorSetupSchema, twoFactorStatusSchema } from '../src/core/two-factor'
import { z } from 'zod'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 形状与流程照 Go auth/handler/two_factor.go、identity/handler/two_factor.go；schema 取前端真实在用的那份

const tokens = z.object({ access_token: z.string().min(1) })
const loginSchema = loginResultSchema(tokens)
const challengeSchema = z.object({ two_factor_required: z.literal(true), challenge: z.string().min(1), expires_in: z.number().int().positive() })

const post = (base: string, path: string, body: unknown) => fetch(`${base}${path}`, { method: 'POST', body: JSON.stringify(body) })

async function firstStep(base: string, account: { email: string; password: string }) {
  const res = await post(base, '/v1/auth/login', account)
  expect(res.status).toBe(200)
  // 开了两步验证：只给凭证，不种 refresh cookie
  expect(res.headers.get('set-cookie')).toBeNull()
  const out = loginSchema.parse(await res.json())
  return challengeSchema.parse(out).challenge
}

const secondStep = (base: string, challenge: string, code: string) => post(base, '/v1/auth/login/second-factor', { challenge, code })

describe('mock api · two-factor (customer)', () => {
  let server: Server
  let base: string
  let adminServer: Server
  let adminBase: string
  beforeAll(async () => {
    ;({ server, base } = await serve('customer'))
    ;({ server: adminServer, base: adminBase } = await serve('admin'))
  })
  afterAll(async () => {
    await close(server)
    await close(adminServer)
  })

  it('演示账号：口令对只回凭证；动态码对才发令牌并种 cookie', async () => {
    const challenge = await firstStep(base, MOCK_TWO_FACTOR_ACCOUNT)
    const res = await secondStep(base, challenge, totpAt(MOCK_TWO_FACTOR_ACCOUNT.secret, currentStep()))
    expect(res.status).toBe(200)
    expect(res.headers.get('set-cookie')).toContain('pandora_rt=')
    tokens.parse(await res.json())
    // 凭证一次性：用过就作废
    expect((await secondStep(base, challenge, totpAt(MOCK_TWO_FACTOR_ACCOUNT.secret, currentStep() + 1))).status).toBe(401)
  })

  it('缺字段 422、多余字段 400；错码 422 落在 code；试满 5 次凭证作废', async () => {
    const challenge = await firstStep(base, MOCK_TWO_FACTOR_ACCOUNT)
    const missing = await post(base, '/v1/auth/login/second-factor', { challenge })
    expect(missing.status).toBe(422)
    expect(await missing.json()).toMatchObject({ error: { fields: { code: '必填' } } })
    expect((await post(base, '/v1/auth/login/second-factor', { challenge, code: '000000', extra: 1 })).status).toBe(400)
    // missing 那次没进到计数（校验在取凭证之前）；接下来 5 次错码都是 422
    for (let i = 0; i < 5; i++) {
      const bad = await secondStep(base, challenge, '000000')
      expect(bad.status).toBe(422)
      expect(await bad.json()).toMatchObject({ error: { fields: { code: '动态码不正确或已用过' } } })
    }
    // 第 6 次就算码对也是 401：凭证已作废
    const late = await secondStep(base, challenge, totpAt(MOCK_TWO_FACTOR_ACCOUNT.secret, currentStep() + 1))
    expect(late.status).toBe(401)
    expect(await late.json()).toMatchObject({ error: { message: '验证已超时，请重新登录' } })
  })

  it('邮件链接：token 换到的是凭证（不发令牌），用掉就作废；页面上输对动态码才登录', async () => {
    // 用户端真实在用的 consumeMailLogin，经前端的 api 客户端打假后端
    const store = createTokenStore('customer', { storage: null, events: null })
    const api = createApiClient({ tokens: store, baseUrl: () => `${base}/` })
    expect((await post(base, '/v1/auth/mail-link/start', { email: MOCK_TWO_FACTOR_ACCOUNT.email })).status).toBe(200)
    const { token } = (await (await fetch(`${base}/__mock/mail-link`)).json()) as { token: string }

    const challenge = await consumeMailLogin(api, store, token)
    expect(challenge).toMatchObject({ two_factor_required: true, expires_in: expect.any(Number) })
    expect(store.get()).toBeNull()
    // 链接已经用掉：刷新页面丢了凭证就只能重新要链接
    expect((await post(base, '/v1/auth/mail-link/login', { token })).status).toBe(401)

    const wrong = await secondStep(base, challenge!.challenge, '000000')
    expect(wrong.status).toBe(422)
    // 上一条用例已用过当前时间片的码（同一时间片只能用一次），这里用下一片（容前后各一片）
    const ok = await secondStep(base, challenge!.challenge, totpAt(MOCK_TWO_FACTOR_ACCOUNT.secret, currentStep() + 1))
    expect(ok.status).toBe(200)
    tokens.parse(await ok.json())
  })

  it('凭证不跨入口：用户端的凭证拿到后台交回 401', async () => {
    const challenge = await firstStep(base, MOCK_TWO_FACTOR_ACCOUNT)
    expect((await secondStep(adminBase, challenge, totpAt(MOCK_TWO_FACTOR_ACCOUNT.secret, currentStep()))).status).toBe(401)
  })

  it('开启 → 两步登录（码不可重放、恢复码只能用一次）→ 关闭', async () => {
    const auth = bearer((await loginAs(base, MOCK_ACCOUNTS.customer)).access_token)
    const status = async () => twoFactorStatusSchema.parse(await (await mockFetch(base, auth, 'GET', '/v1/me/two-factor')).json())
    expect(await status()).toEqual({ enabled: false, enabled_at: null, recovery_codes: 0 })

    // 没生成密钥就开启：409
    expect((await mockFetch(base, auth, 'POST', '/v1/me/two-factor/enable', { code: '123456' })).status).toBe(409)
    const setup = twoFactorSetupSchema.parse(await (await mockFetch(base, auth, 'POST', '/v1/me/two-factor/setup')).json())
    expect(setup.otpauth_url).toContain(`secret=${setup.secret}`)
    const wrong = await mockFetch(base, auth, 'POST', '/v1/me/two-factor/enable', { code: '000000' })
    expect(wrong.status).toBe(422)

    const step = currentStep()
    const enabled = await mockFetch(base, auth, 'POST', '/v1/me/two-factor/enable', { code: totpAt(setup.secret, step) })
    expect(enabled.status).toBe(200)
    const { recovery_codes: codes } = twoFactorEnabledSchema.parse(await enabled.json())
    expect(codes.length).toBeGreaterThanOrEqual(8)
    expect(codes[0]).toMatch(/^[a-z0-9]{5}-[a-z0-9]{5}$/)
    expect(await status()).toMatchObject({ enabled: true, recovery_codes: codes.length })
    // 已开启再生成密钥：409
    expect((await mockFetch(base, auth, 'POST', '/v1/me/two-factor/setup')).status).toBe(409)

    // 开启时用掉的那个码不能再拿来登录
    const c1 = await firstStep(base, MOCK_ACCOUNTS.customer)
    expect((await secondStep(base, c1, totpAt(setup.secret, step))).status).toBe(422)
    expect((await secondStep(base, c1, totpAt(setup.secret, step + 1))).status).toBe(200)

    // 恢复码：大小写、短横线不论；用过一次就不行
    const c2 = await firstStep(base, MOCK_ACCOUNTS.customer)
    expect((await secondStep(base, c2, codes[0]!.toUpperCase().replace('-', ''))).status).toBe(200)
    const c3 = await firstStep(base, MOCK_ACCOUNTS.customer)
    expect((await secondStep(base, c3, codes[0]!)).status).toBe(422)
    expect(await status()).toMatchObject({ recovery_codes: codes.length - 1 })

    // 重新生成恢复码：口令加一个码；旧的全部作废，剩余回到满数
    const regen = await mockFetch(base, auth, 'POST', '/v1/me/two-factor/recovery-codes', { password: MOCK_ACCOUNTS.customer.password, code: codes[2] })
    expect(regen.status).toBe(200)
    const { recovery_codes: fresh } = twoFactorEnabledSchema.parse(await regen.json())
    expect(await status()).toMatchObject({ recovery_codes: fresh.length })
    const c4 = await firstStep(base, MOCK_ACCOUNTS.customer)
    expect((await secondStep(base, c4, codes[1]!)).status).toBe(422)
    codes.splice(0, codes.length, ...fresh)

    // 关闭：口令错落在 password（422，不是 401），码错落在 code
    const pw = await mockFetch(base, auth, 'POST', '/v1/me/two-factor/disable', { password: 'nope', code: codes[1] })
    expect(pw.status).toBe(422)
    expect(await pw.json()).toMatchObject({ error: { fields: { password: '当前密码不正确' } } })
    const off = await mockFetch(base, auth, 'POST', '/v1/me/two-factor/disable', { password: MOCK_ACCOUNTS.customer.password, code: codes[1] })
    expect(off.status).toBe(200)
    expect(await status()).toEqual({ enabled: false, enabled_at: null, recovery_codes: 0 })
    // 关了以后一步登录
    expect(loginSchema.parse(await (await post(base, '/v1/auth/login', MOCK_ACCOUNTS.customer)).json())).toHaveProperty('access_token')
  })
})

describe('mock api · two-factor enable revokes other sessions (customer)', () => {
  let server: Server
  let base: string
  beforeAll(async () => {
    ;({ server, base } = await serve('customer'))
  })
  afterAll(() => close(server))

  // 同 Go EnableTwoFactor（P3.2）：开启成功时吊销本人其余会话（access 与 refresh 都作废），保留发请求的这条
  it('错码不吊销；开启成功后别的设备掉线、这台照常，设备列表只剩这台', async () => {
    const signIn = async () => {
      const res = await post(base, '/v1/auth/login', MOCK_ACCOUNTS.customer)
      const rt = /pandora_rt=([^;]*)/.exec(res.headers.get('set-cookie') ?? '')?.[1] ?? ''
      return { auth: bearer(tokens.parse(await res.json()).access_token), rt }
    }
    const refresh = (rt: string) => fetch(`${base}/v1/auth/refresh`, { method: 'POST', headers: { Cookie: `pandora_rt=${rt}` } })
    const me = (auth: Record<string, string>) => mockFetch(base, auth, 'GET', '/v1/me')
    const here = await signIn()
    const there = await signIn()

    const setup = twoFactorSetupSchema.parse(await (await mockFetch(base, here.auth, 'POST', '/v1/me/two-factor/setup')).json())
    expect((await mockFetch(base, here.auth, 'POST', '/v1/me/two-factor/enable', { code: '000000' })).status).toBe(422)
    expect((await me(there.auth)).status).toBe(200)

    const on = await mockFetch(base, here.auth, 'POST', '/v1/me/two-factor/enable', { code: totpAt(setup.secret, currentStep()) })
    expect(on.status).toBe(200)
    const { recovery_codes: codes } = twoFactorEnabledSchema.parse(await on.json())
    expect((await me(there.auth)).status).toBe(401)
    expect((await refresh(there.rt)).status).toBe(401)
    expect((await me(here.auth)).status).toBe(200)
    // 先看设备列表：假后端每次 refresh 新发的 access 也会列成一行
    const list = (await (await mockFetch(base, here.auth, 'GET', '/v1/me/sessions')).json()) as { sessions: Array<{ current: boolean }> }
    expect(list.sessions.map((s) => s.current)).toEqual([true])
    expect((await refresh(here.rt)).status).toBe(200)

    // 复原：别的用例还要拿这个账号一步登录
    expect((await mockFetch(base, here.auth, 'POST', '/v1/me/two-factor/disable', { password: MOCK_ACCOUNTS.customer.password, code: codes[0] })).status).toBe(200)
  })
})

describe('mock api · two-factor (admin reset)', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  // dev/mock/admin/users.ts 的第 1 个种子用户，种子里开着两步验证
  const SEED_USER = '1a2b3c41-0000-4000-8000-000000000001'
  const detail = async () => ((await (await mockFetch(base, auth, 'GET', `/v1/users/${SEED_USER}`)).json()) as { two_factor: boolean }).two_factor

  it('后台替用户关闭：原因超长 422，成功后详情变 false，再关一次 409', async () => {
    expect(await detail()).toBe(true)
    expect((await mockFetch(base, auth, 'POST', `/v1/users/${SEED_USER}/two-factor/reset`, { reason: 'x'.repeat(501) })).status).toBe(422)
    expect((await mockFetch(base, auth, 'POST', `/v1/users/${SEED_USER}/two-factor/reset`, {})).status).toBe(200)
    expect(await detail()).toBe(false)
    const again = await mockFetch(base, auth, 'POST', `/v1/users/${SEED_USER}/two-factor/reset`, {})
    expect(again.status).toBe(409)
    expect(await again.json()).toMatchObject({ error: { message: '这个账号没有开启两步验证' } })
    expect((await mockFetch(base, auth, 'POST', '/v1/users/00000000-0000-4000-8000-00000000dead/two-factor/reset', {})).status).toBe(404)
  })
})
