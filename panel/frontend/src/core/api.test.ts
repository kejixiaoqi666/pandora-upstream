import { describe, expect, it, vi } from 'vitest'
import { z } from 'zod'
import type { ApiClientOptions } from './api'
import { ApiError, isApiError } from './api-error'
import { createApiClient, newIdempotencyKey, noContent, resolveApiUrl } from './api'
import { createTokenStore } from './token'

// ---------------------------------------------------------------------------
// 伪造 fetch：按顺序消费应答脚本，并把每次请求的关键信息记下来
// ---------------------------------------------------------------------------
interface Call {
  url: string
  method: string
  authorization: string | null
  idempotencyKey: string | null
  accept: string | null
  credentials: RequestCredentials
  body: unknown
}

type Reply = Response | Error | ((call: Call) => Response | Error)

function json(status: number, value: unknown): Response {
  return new Response(JSON.stringify(value), { status, headers: { 'Content-Type': 'application/json' } })
}

function envelope(status: number, code: string, message = code, extra: Record<string, unknown> = {}): Response {
  return json(status, { error: { code, message, ...extra } })
}


function fakeFetch(replies: Reply[]) {
  const calls: Call[] = []
  const impl = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const headers = new Headers(init?.headers)
    const call: Call = {
      url: String(input),
      method: init?.method ?? 'GET',
      authorization: headers.get('Authorization'),
      idempotencyKey: headers.get('Idempotency-Key'),
      accept: headers.get('Accept'),
      credentials: init?.credentials ?? 'same-origin',
      body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined,
    }
    calls.push(call)
    const next = replies.shift()
    if (next === undefined) throw new Error(`unexpected request ${call.method} ${call.url}`)
    const reply = typeof next === 'function' ? next(call) : next
    if (reply instanceof Error) throw reply
    return reply
  })
  return { calls, fetch: impl as unknown as typeof fetch }
}

const ADMIN_BASE = 'https://panel.example/__x7Kq9mZ2__/'

function setup(replies: Reply[], extra: Partial<ApiClientOptions> = {}, token: string | null = 'tok-1') {
  const tokens = createTokenStore('admin', { storage: null, events: null })
  if (token) tokens.set(token)
  const fake = fakeFetch(replies)
  const client = createApiClient({
    tokens,
    fetch: fake.fetch,
    baseUrl: () => ADMIN_BASE,
    retryDelays: [0, 0],
    ...extra,
  })
  return { client, tokens, calls: fake.calls }
}

const ok = z.object({ ok: z.literal(true) })
const UUID_V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/

async function rejection(promise: Promise<unknown>): Promise<ApiError> {
  try {
    await promise
  } catch (error) {
    if (error instanceof ApiError) return error
    throw error
  }
  throw new Error('expected the request to fail')
}

describe('relative paths under the admin prefix', () => {
  it('resolves v1/ paths against the entry page, keeping the nginx prefix and ignoring the hash', () => {
    expect(resolveApiUrl('v1/me', ADMIN_BASE).href).toBe('https://panel.example/__x7Kq9mZ2__/v1/me')
    expect(resolveApiUrl('v1/users/abc', 'https://panel.example/__x7Kq9mZ2__/#/users/abc?tab=orders').href).toBe(
      'https://panel.example/__x7Kq9mZ2__/v1/users/abc',
    )
    expect(resolveApiUrl('v1/plans', 'https://customer.example/').href).toBe('https://customer.example/v1/plans')
  })

  it('appends query params and skips null / undefined', () => {
    const url = resolveApiUrl('v1/users', ADMIN_BASE, { q: 'a b', limit: 20, active: true, cursor: undefined, group: null })
    expect(url.pathname).toBe('/__x7Kq9mZ2__/v1/users')
    expect(url.search).toBe('?q=a+b&limit=20&active=true')
  })

  it('refuses absolute, root-relative and parent paths that would escape the prefix', () => {
    for (const bad of ['/v1/me', 'https://evil.example/v1/me', '../v1/me', 'me', '//evil.example/v1', 'v1/../../v1/me', 'v1/%2e%2e/%2e%2e/x']) {
      expect(() => resolveApiUrl(bad, ADMIN_BASE)).toThrow(/relative/)
    }
  })

  it('the client sends to the prefixed URL with the Bearer token', async () => {
    const { client, calls } = setup([json(200, { ok: true })])
    await client.get('v1/me', ok)
    expect(calls[0]).toMatchObject({
      url: 'https://panel.example/__x7Kq9mZ2__/v1/me',
      method: 'GET',
      authorization: 'Bearer tok-1',
      accept: 'application/json',
      idempotencyKey: null,
    })
  })

  it('anonymous requests (login) carry no Authorization header', async () => {
    const { client, calls } = setup([json(200, { ok: true })])
    await client.post('v1/auth/login', ok, { auth: false, body: { email: 'a@b.c', password: 'x' } })
    expect(calls[0]!.authorization).toBeNull()
    expect(calls[0]!.body).toEqual({ email: 'a@b.c', password: 'x' })
  })
})

describe('responses and error envelope', () => {
  it('turns off zod JIT so the strict CSP never sees a new Function probe', () => {
    expect(z.config().jitless).toBe(true)
  })

  it('validates the body with zod and returns the parsed value', async () => {
    const { client } = setup([json(200, { user_id: 'u1', display_name: null, extra: 1 })])
    const me = await client.get('v1/me', z.object({ user_id: z.string(), display_name: z.string().nullable() }))
    expect(me).toEqual({ user_id: 'u1', display_name: null })
  })

  it('a shape mismatch becomes invalid_response instead of leaking undefined into pages', async () => {
    const { client } = setup([json(200, { user_id: 42 })])
    const error = await rejection(client.get('v1/me', z.object({ user_id: z.string() })))
    expect(error.code).toBe('invalid_response')
    expect(error.cause).toBeDefined()
  })

  it('204 parses as undefined with noContent', async () => {
    const { client } = setup([new Response(null, { status: 204 })])
    await expect(client.post('v1/auth/logout', noContent)).resolves.toBeUndefined()
  })

  it('parses code, message, fields and request_id', async () => {
    const { client } = setup([
      envelope(422, 'validation_failed', '请求参数校验未通过', { fields: { password: '密码至少需要 8 个字符' }, request_id: 'req-9' }),
    ])
    const error = await rejection(client.post('v1/users/bulk/generate', ok, { body: {} }))
    expect(error).toMatchObject({ status: 422, code: 'validation_failed', message: '请求参数校验未通过', requestId: 'req-9' })
    expect(error.fields).toEqual({ password: '密码至少需要 8 个字符' })
  })

  it('a proxy error page without an envelope still maps by status', async () => {
    const { client } = setup([new Response('<html>502 Bad Gateway</html>', { status: 502 })])
    const error = await rejection(client.get('v1/overview', ok))
    expect(error).toMatchObject({ status: 502, code: 'service_unavailable' })
  })

  it.each([
    [405, 'method_not_allowed', '请求方法不被允许'],
    [413, 'payload_too_large', '请求内容过大'],
    [503, 'service_unavailable', '服务暂时不可用，请稍后重试'],
    [504, 'timeout', '请求超时，请稍后再试'],
  ] as const)('an HTML %i without an envelope maps to %s', async (status, code, message) => {
    const { client } = setup([new Response(`<html>${status}</html>`, { status })])
    const error = await rejection(client.get('v1/overview', ok))
    expect(error).toMatchObject({ status, code, message })
  })

  it('the edge JSON envelope for 504 keeps its code and request_id', async () => {
    const { client } = setup([envelope(504, 'timeout', '请求超时，请稍后再试', { request_id: 'edge-1' })])
    const error = await rejection(client.get('v1/overview', ok))
    expect(error).toMatchObject({ status: 504, code: 'timeout', requestId: 'edge-1' })
  })

  it('an unknown code keeps the server message and falls back to the status code', async () => {
    const { client } = setup([envelope(409, 'brand_new_code', '已被他人修改')])
    const error = await rejection(client.get('v1/overview', ok))
    expect(error).toMatchObject({ code: 'conflict', message: '已被他人修改' })
  })
})

describe('idempotency keys', () => {
  it('generates RFC 4122 v4 keys without crypto.randomUUID', () => {
    const key = newIdempotencyKey()
    expect(key).toMatch(UUID_V4)
    expect(newIdempotencyKey()).not.toBe(key)
    expect(newIdempotencyKey((b) => b.fill(0xff))).toBe('ffffffff-ffff-4fff-bfff-ffffffffffff')
  })

  it('reuses the same key across network retries of one call', async () => {
    const { client, calls } = setup([new TypeError('Failed to fetch'), new TypeError('Failed to fetch'), json(200, { ok: true })])
    await client.post('v1/users/u1/balance', ok, { idempotencyKey: true, body: { amount: 100 } })
    expect(calls).toHaveLength(3)
    const key = calls[0]!.idempotencyKey
    expect(key).toMatch(UUID_V4)
    expect(calls.map((c) => c.idempotencyKey)).toEqual([key, key, key])
    expect(calls.map((c) => c.body)).toEqual([{ amount: 100 }, { amount: 100 }, { amount: 100 }])
  })

  it('separate calls get separate keys; a caller-supplied key is sent as is', async () => {
    const { client, calls } = setup([json(200, { ok: true }), json(200, { ok: true }), json(200, { ok: true })])
    await client.post('v1/a', ok, { idempotencyKey: true })
    await client.post('v1/a', ok, { idempotencyKey: true })
    await client.post('v1/a', ok, { idempotencyKey: 'form-intent-1' })
    expect(calls[0]!.idempotencyKey).not.toBe(calls[1]!.idempotencyKey)
    expect(calls[2]!.idempotencyKey).toBe('form-intent-1')
  })

  it('never re-sends a write without a key after a network failure (it may already have been applied)', async () => {
    const { client, calls } = setup([new TypeError('Failed to fetch')])
    const error = await rejection(client.post('v1/auth/logout', noContent))
    expect(error).toMatchObject({ status: 0, code: 'network_error' })
    expect(calls).toHaveLength(1)
  })

  it('gives up after the configured retries', async () => {
    const { client, calls } = setup([new TypeError('x'), new TypeError('x'), new TypeError('x')])
    const error = await rejection(client.get('v1/overview', ok))
    expect(error.code).toBe('network_error')
    expect(calls).toHaveLength(3)
  })

  it('an abort is rethrown as is and never retried', async () => {
    const controller = new AbortController()
    const { client, calls } = setup([
      () => {
        controller.abort()
        return new DOMException('aborted', 'AbortError')
      },
    ])
    await expect(client.get('v1/overview', ok, { signal: controller.signal })).rejects.toMatchObject({ name: 'AbortError' })
    expect(calls).toHaveLength(1)
  })
})

function refreshOk(accessToken = 'tok-2'): Response {
  return json(200, { access_token: accessToken, token_type: 'Bearer', expires_in: 900 })
}

function isRefreshCall(call: Call): boolean {
  return call.method === 'POST' && call.url.includes('v1/auth/refresh')
}

describe('401 handling', () => {
  it('clears the token and reports once the session is gone', async () => {
    const onUnauthorized = vi.fn()
    const env = setup([envelope(401, 'unauthorized', '登录已失效'), envelope(401, 'unauthorized', 'refresh 失效')], { onUnauthorized })
    const error = await rejection(env.client.get('v1/me', ok))
    expect(isApiError(error, 'unauthorized')).toBe(true)
    expect(env.tokens.get()).toBeNull()
    expect(onUnauthorized).toHaveBeenCalledWith(error)
    expect(env.calls.filter(isRefreshCall)).toHaveLength(1)
  })

  it('password-check endpoints keep the session when the replay after refresh is still 401', async () => {
    const onUnauthorized = vi.fn()
    const env = setup(
      [envelope(401, 'unauthorized', '当前密码不正确'), refreshOk(), envelope(401, 'unauthorized', '当前密码不正确')],
      { onUnauthorized },
    )
    await rejection(env.client.post('v1/me/password', ok, { passwordCheck: true, body: { old_password: 'a', new_password: 'b' } }))
    expect(env.tokens.get()).toBe('tok-2')
    expect(onUnauthorized).not.toHaveBeenCalled()
  })

  it('password-check endpoints still log out when the refresh itself is rejected', async () => {
    const onUnauthorized = vi.fn()
    const env = setup(
      [envelope(401, 'unauthorized', '登录已失效'), envelope(401, 'unauthorized', 'refresh 失效')],
      { onUnauthorized },
    )
    await rejection(env.client.post('v1/me/password', ok, { passwordCheck: true, body: { old_password: 'a', new_password: 'b' } }))
    expect(env.tokens.get()).toBeNull()
    expect(onUnauthorized).toHaveBeenCalledTimes(1)
  })

  it('a late 401 for an old token does not wipe a newer login', async () => {
    const onUnauthorized = vi.fn()
    const env = setup(
      [
        () => {
          env.tokens.set('tok-new')
          return envelope(401, 'unauthorized')
        },
      ],
      { onUnauthorized },
    )
    await rejection(env.client.get('v1/me', ok))
    expect(env.tokens.get()).toBe('tok-new')
    expect(onUnauthorized).not.toHaveBeenCalled()
  })

  it('a 404 is not a logout', async () => {
    const env = setup([envelope(404, 'not_found', '资源不存在')])
    const error = await rejection(env.client.get('v1/tickets', ok))
    expect(error.code).toBe('not_found')
    expect(env.tokens.get()).toBe('tok-1')
  })
})

// 边缘防护（Cloudflare 质询 / WAF、nginx limit_req）回的 403 / 429 没有我们的错误信封。
// 这类响应要标成 intercepted，让页面提示「刷新页面完成人机验证」；有信封的业务 403 不能误标。
describe('edge interception', () => {
  const challengePage = '<!DOCTYPE html><html><head><title>Just a moment...</title></head><body>安全验证</body></html>'

  it('marks envelope-less 403 and 429 as intercepted and reports them', async () => {
    for (const status of [403, 429]) {
      const onIntercepted = vi.fn()
      const env = setup([new Response(challengePage, { status, headers: { 'Content-Type': 'text/html' } })], { onIntercepted })
      const error = await rejection(env.client.get('v1/me', ok))
      expect(error.intercepted).toBe(true)
      expect(error.status).toBe(status)
      expect(onIntercepted).toHaveBeenCalledTimes(1)
      // 仍按状态归类成 forbidden / rate_limited，别处继续按 code 分支时行为不变
      expect(error.code).toBe(status === 403 ? 'forbidden' : 'rate_limited')
    }
  })

  it('treats an empty-body 429 as intercepted too (some WAFs send no HTML)', async () => {
    const env = setup([new Response('', { status: 429 })])
    expect((await rejection(env.client.get('v1/me', ok))).intercepted).toBe(true)
  })

  it('does not mark a business 403 that carries our envelope', async () => {
    const onIntercepted = vi.fn()
    const env = setup([envelope(403, 'forbidden', '没有这个权限')], { onIntercepted })
    const error = await rejection(env.client.get('v1/me', ok))
    expect(error.intercepted).toBe(false)
    expect(onIntercepted).not.toHaveBeenCalled()
  })

  it('does not mark 5xx, or a JSON body that is not our envelope', async () => {
    const env = setup([new Response('upstream error', { status: 503 }), json(502, { message: 'bad gateway' })])
    expect((await rejection(env.client.get('v1/me', ok))).intercepted).toBe(false)
    expect((await rejection(env.client.get('v1/me', ok))).intercepted).toBe(false)
  })

  it('keeps the Cloudflare Ray ID from cf-ray; garbage or missing header gives none', async () => {
    const page = (headers: Record<string, string>) => new Response(challengePage, { status: 403, headers: { 'Content-Type': 'text/html', ...headers } })
    const env = setup([page({ 'cf-ray': '8A1B2C3D4E5F6A7B-HKG' }), page({ 'cf-ray': '<script>alert(1)</script>' }), page({})])
    expect((await rejection(env.client.get('v1/me', ok))).edgeRay).toBe('8a1b2c3d4e5f6a7b')
    expect((await rejection(env.client.get('v1/me', ok))).edgeRay).toBeUndefined()
    expect((await rejection(env.client.get('v1/me', ok))).edgeRay).toBeUndefined()
  })

  it('a Cloudflare 502 (origin down) is not a challenge: not intercepted, ray still recorded', async () => {
    const env = setup([new Response('<html>Bad gateway</html>', { status: 502, headers: { 'Content-Type': 'text/html', 'cf-ray': '8a1b2c3d4e5f6a7b-HKG', server: 'cloudflare' } })])
    const error = await rejection(env.client.get('v1/me', ok))
    expect(error.intercepted).toBe(false)
    expect(error.edgeRay).toBe('8a1b2c3d4e5f6a7b')
  })

  it('does not mark a 404 (ordinary missing resource) even when the body is HTML', async () => {
    const env = setup([new Response('<html>not found</html>', { status: 404 })])
    expect((await rejection(env.client.get('v1/me', ok))).intercepted).toBe(false)
  })
})

describe('access token refresh on 401', () => {
  it('concurrent 401s trigger a single refresh and all replay with the new token', async () => {
    const unauthorized = () => envelope(401, 'unauthorized')
    const env = setup([
      unauthorized(),
      unauthorized(),
      unauthorized(),
      refreshOk(),
      json(200, { ok: true }),
      json(200, { ok: true }),
      json(200, { ok: true }),
    ])
    await expect(Promise.all([env.client.get('v1/a', ok), env.client.get('v1/b', ok), env.client.get('v1/c', ok)])).resolves.toEqual([
      { ok: true },
      { ok: true },
      { ok: true },
    ])
    expect(env.calls.filter(isRefreshCall)).toHaveLength(1)
    const dataCalls = env.calls.filter((c) => !isRefreshCall(c))
    expect(dataCalls.slice(0, 3).every((c) => c.authorization === 'Bearer tok-1')).toBe(true)
    expect(dataCalls.slice(3).every((c) => c.authorization === 'Bearer tok-2')).toBe(true)
    expect(env.tokens.get()).toBe('tok-2')
  })

  it('after refresh replay still 401: clears token and onUnauthorized once', async () => {
    const onUnauthorized = vi.fn()
    const env = setup([envelope(401, 'unauthorized'), refreshOk(), envelope(401, 'unauthorized', '仍失效')], { onUnauthorized })
    const error = await rejection(env.client.get('v1/me', ok))
    expect(error.code).toBe('unauthorized')
    expect(env.calls.filter(isRefreshCall)).toHaveLength(1)
    expect(env.tokens.get()).toBeNull()
    expect(onUnauthorized).toHaveBeenCalledTimes(1)
  })

  it('refresh 401 clears the session and surfaces the original 401', async () => {
    const onUnauthorized = vi.fn()
    const env = setup([envelope(401, 'unauthorized', 'access 过期'), envelope(401, 'unauthorized', 'cookie 失效')], { onUnauthorized })
    const error = await rejection(env.client.get('v1/me', ok))
    expect(error.message).toBe('access 过期')
    expect(env.tokens.get()).toBeNull()
    expect(onUnauthorized).toHaveBeenCalledTimes(1)
  })

  it('a 4xx other than 401 from refresh (e.g. 404, 403) also ends the session', async () => {
    const onUnauthorized = vi.fn()
    const env = setup([envelope(401, 'unauthorized', '登录已失效'), envelope(404, 'not_found', '不存在')], { onUnauthorized })
    const error = await rejection(env.client.get('v1/me', ok))
    expect(error.status).toBe(401)
    expect(env.tokens.get()).toBeNull()
    expect(onUnauthorized).toHaveBeenCalledTimes(1)
  })

  it('refresh 503 keeps the token and throws service_unavailable', async () => {
    const onUnauthorized = vi.fn()
    const env = setup([envelope(401, 'unauthorized'), envelope(503, 'service_unavailable')], { onUnauthorized })
    const error = await rejection(env.client.get('v1/me', ok))
    expect(error.code).toBe('service_unavailable')
    expect(env.tokens.get()).toBe('tok-1')
    expect(onUnauthorized).not.toHaveBeenCalled()
  })

  it('refresh 429 keeps the token and throws rate_limited', async () => {
    const onUnauthorized = vi.fn()
    const env = setup([envelope(401, 'unauthorized'), envelope(429, 'rate_limited')], { onUnauthorized })
    const error = await rejection(env.client.get('v1/me', ok))
    expect(error.code).toBe('rate_limited')
    expect(env.tokens.get()).toBe('tok-1')
    expect(onUnauthorized).not.toHaveBeenCalled()
  })

  it('refresh 409 keeps the token and throws conflict', async () => {
    const onUnauthorized = vi.fn()
    const env = setup([envelope(401, 'unauthorized'), envelope(409, 'conflict')], { onUnauthorized })
    const error = await rejection(env.client.get('v1/me', ok))
    expect(error.code).toBe('conflict')
    expect(env.tokens.get()).toBe('tok-1')
    expect(onUnauthorized).not.toHaveBeenCalled()
  })

  it('skips refresh when this page already swapped the token while waiting for the lock', async () => {
    const tokens = createTokenStore('admin', { storage: null, events: null })
    tokens.set('tok-1')
    const fake = fakeFetch([
      (call) => {
        expect(call.authorization).toBe('Bearer tok-1')
        return envelope(401, 'unauthorized')
      },
      json(200, { ok: true }),
    ])
    const locks = {
      request: vi.fn(async (_name: string, _opts: LockOptions, fn: () => Promise<unknown>) => {
        tokens.set('tok-other')
        return fn()
      }),
    }
    vi.stubGlobal('navigator', { locks })
    const client = createApiClient({
      tokens,
      fetch: fake.fetch,
      baseUrl: () => ADMIN_BASE,
      retryDelays: [0, 0],
      refreshLockName: 'test-refresh-lock',
    })
    await client.get('v1/me', ok)
    expect(fake.calls.filter(isRefreshCall)).toHaveLength(0)
    expect(fake.calls[1]!.authorization).toBe('Bearer tok-other')
    vi.unstubAllGlobals()
  })

  it('passwordCheck: refresh then replay 401 does not clear the token', async () => {
    const onUnauthorized = vi.fn()
    const env = setup(
      [envelope(401, 'unauthorized', '口令错'), refreshOk(), envelope(401, 'unauthorized', '口令仍错')],
      { onUnauthorized },
    )
    const error = await rejection(
      env.client.post('v1/me/password', ok, { passwordCheck: true, body: { old_password: 'a', new_password: 'b' } }),
    )
    expect(error.message).toBe('口令仍错')
    expect(env.tokens.get()).toBe('tok-2')
    expect(onUnauthorized).not.toHaveBeenCalled()
  })

  it('refresh uses same-origin credentials without Authorization; normal calls use omit', async () => {
    const env = setup([envelope(401, 'unauthorized'), refreshOk(), json(200, { ok: true })])
    await env.client.get('v1/me', ok)
    expect(env.calls[0]!.credentials).toBe('omit')
    const refresh = env.calls.find(isRefreshCall)!
    expect(refresh.credentials).toBe('same-origin')
    expect(refresh.authorization).toBeNull()
  })

  it('withCookies requests use same-origin credentials', async () => {
    const env = setup([json(204, undefined)])
    await env.client.post('v1/auth/logout', noContent, { withCookies: true })
    expect(env.calls[0]!.credentials).toBe('same-origin')
  })

  // 开发构建经 Amp 预览打开：预览自己的登录 cookie 要随普通请求带上，否则被 302 到 Amp 登录、页面掉回登录
  it('sameOriginCookies sends same-origin credentials on normal calls too', async () => {
    const env = setup([json(200, { ok: true })], { sameOriginCookies: true })
    await env.client.get('v1/me', ok)
    expect(env.calls[0]!.credentials).toBe('same-origin')
  })

  it('auth: false does not trigger refresh on 401', async () => {
    const env = setup([envelope(401, 'unauthorized')])
    await rejection(env.client.post('v1/auth/login', ok, { auth: false, body: { email: 'a@b.c', password: 'x' } }))
    expect(env.calls).toHaveLength(1)
    expect(env.tokens.get()).toBe('tok-1')
  })
})

describe('refreshSession', () => {
  it('returns true and stores the new token', async () => {
    const { client, tokens, calls } = setup([refreshOk('tok-new')], {}, null)
    const success = await client.refreshSession()
    expect(success).toBe(true)
    expect(tokens.get()).toBe('tok-new')
    expect(calls[0]!.credentials).toBe('same-origin')
    expect(calls[0]!.authorization).toBeNull()
  })

  it('returns false on a rejected cookie and keeps no token', async () => {
    const { client, tokens } = setup([envelope(401, 'unauthorized')], {}, null)
    const success = await client.refreshSession()
    expect(success).toBe(false)
    expect(tokens.get()).toBeNull()
  })

  it('throws conflict on 409, rate_limited on 429 and service_unavailable on 503', async () => {
    const env409 = setup([envelope(409, 'conflict')], {}, null)
    const err409 = await rejection(env409.client.refreshSession())
    expect(err409.code).toBe('conflict')

    const env429 = setup([envelope(429, 'rate_limited')], {}, null)
    const err429 = await rejection(env429.client.refreshSession())
    expect(err429.code).toBe('rate_limited')

    const env503 = setup([envelope(503, 'service_unavailable')], {}, null)
    const err503 = await rejection(env503.client.refreshSession())
    expect(err503.code).toBe('service_unavailable')
  })

  it('turns a failed fetch into network_error', async () => {
    const { client } = setup([new TypeError('Failed to fetch')], {}, null)
    const err = await rejection(client.refreshSession())
    expect(err.code).toBe('network_error')
    expect(err.status).toBe(0)
  })

  it('a stalled refresh times out as network_error and keeps the token', async () => {
    const tokens = createTokenStore('admin', { storage: null, events: null })
    tokens.set('tok-1')
    // 请求一直不回，只在被中止时失败
    const stalled = vi.fn(
      (_input: RequestInfo | URL, init?: RequestInit) =>
        new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
        }),
    )
    const client = createApiClient({ tokens, fetch: stalled, baseUrl: () => ADMIN_BASE, refreshTimeoutMs: 20 })
    const err = await rejection(client.refreshSession())
    expect(err.code).toBe('network_error')
    expect(tokens.get()).toBe('tok-1')
    // 单飞已释放：再调一次会重新发请求
    await rejection(client.refreshSession())
    expect(stalled).toHaveBeenCalledTimes(2)
  })

  it('a refresh stalled after the lock is granted is aborted and released', async () => {
    const tokens = createTokenStore('admin', { storage: null, events: null })
    tokens.set('tok-1')
    let seen: AbortSignal | undefined
    const stalled = vi.fn(
      (_input: RequestInfo | URL, init?: RequestInit) =>
        new Promise<Response>((_resolve, reject) => {
          seen = init?.signal ?? undefined
          init?.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
        }),
    )
    // 锁立即授予
    const locks = { request: vi.fn((_name: string, _opts: LockOptions, fn: () => Promise<unknown>) => fn()) }
    vi.stubGlobal('navigator', { locks })
    const client = createApiClient({ tokens, fetch: stalled, baseUrl: () => ADMIN_BASE, refreshLockName: 'test-refresh-lock', refreshTimeoutMs: 20 })
    const err = await rejection(client.refreshSession())
    expect(err.code).toBe('network_error')
    expect(seen?.aborted).toBe(true)
    expect(tokens.get()).toBe('tok-1')
    vi.unstubAllGlobals()
  })

  it('waiting too long for another tab holding the refresh lock times out as network_error', async () => {
    const tokens = createTokenStore('admin', { storage: null, events: null })
    const fetchSpy = vi.fn()
    // 锁一直被别的标签页占着：只在 signal 中止时拒绝
    const locks = {
      request: vi.fn(
        (_name: string, opts: LockOptions) =>
          new Promise((_resolve, reject) => {
            opts.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
          }),
      ),
    }
    vi.stubGlobal('navigator', { locks })
    const client = createApiClient({ tokens, fetch: fetchSpy, baseUrl: () => ADMIN_BASE, refreshLockName: 'test-refresh-lock', refreshTimeoutMs: 20 })
    const err = await rejection(client.refreshSession())
    expect(err.code).toBe('network_error')
    expect(fetchSpy).not.toHaveBeenCalled()
    vi.unstubAllGlobals()
  })

  it('uses the refresh theme-boot.js already sent, once, then refreshes by itself', async () => {
    let boot: Promise<Response> | null = Promise.resolve(refreshOk('tok-boot'))
    const take = () => {
      const p = boot
      boot = null
      return p
    }
    const { client, tokens, calls } = setup([refreshOk('tok-own')], { bootRefresh: take }, null)
    expect(await client.refreshSession()).toBe(true)
    expect(tokens.get()).toBe('tok-boot')
    expect(calls).toHaveLength(0)
    expect(await client.refreshSession()).toBe(true)
    expect(tokens.get()).toBe('tok-own')
    expect(calls).toHaveLength(1)
  })

  it('hands the preloaded first-screen data over before the token is set, and only when the response carries it', async () => {
    const seen: { data: unknown; tokenAtCall: string | null }[] = []
    const withData = json(200, { access_token: 'tok-boot', token_type: 'Bearer', expires_in: 900, me_subscriptions: { subscriptions: [] } })
    let boot: Promise<Response> | null = Promise.resolve(withData)
    const env = setup([refreshOk('tok-own')], {
      bootRefresh: () => {
        const p = boot
        boot = null
        return p
      },
      onRefreshPreload: (p) => seen.push({ data: p.me_subscriptions, tokenAtCall: env.tokens.get() }),
    }, null)
    expect(await env.client.refreshSession()).toBe(true)
    // 先交数据、后写令牌：signed-in 的订阅者（预取、页面）一醒来缓存里就有
    expect(seen).toEqual([{ data: { subscriptions: [] }, tokenAtCall: null }])
    expect(env.tokens.get()).toBe('tok-boot')
    expect(await env.client.refreshSession()).toBe(true)
    expect(seen).toHaveLength(1)
  })

  it('hands the pending orders over on their own when the orders page asked for them', async () => {
    const seen: unknown[] = []
    const pending = { orders: [], total: 0, counts: { open: 0, paid: 0, closed: 0 } }
    const env = setup([json(200, { access_token: 'tok-own', token_type: 'Bearer', expires_in: 900, pending_orders: pending })], {
      onRefreshPreload: (p) => seen.push(p),
    }, null)
    expect(await env.client.refreshSession()).toBe(true)
    expect(seen).toEqual([{ me_subscriptions: undefined, pending_orders: pending }])
  })

  it('drops the early refresh, token and preloaded data alike, when another tab signed in or out after it was sent', async () => {
    const seen: unknown[] = []
    const stale = json(200, { access_token: 'tok-A', token_type: 'Bearer', expires_in: 900, me_subscriptions: { subscriptions: ['A'] } })
    const env = setup([refreshOk('tok-B')], {
      bootRefresh: () => Promise.resolve(stale),
      bootRefreshStale: () => true,
      onRefreshPreload: (p) => seen.push(p.me_subscriptions),
    }, null)
    expect(await env.client.refreshSession()).toBe(true)
    expect(seen).toEqual([])
    expect(env.tokens.get()).toBe('tok-B')
    expect(env.calls.filter(isRefreshCall)).toHaveLength(1)
  })

  // 响应头已到、正文还在路上时别的标签页换了人：读完正文再看一次，上一个人的令牌和待支付单都不能进本页
  it('drops the early refresh when another tab switched accounts while its body was still arriving', async () => {
    const seen: unknown[] = []
    let stale = false
    const old = json(200, { access_token: 'tok-A', token_type: 'Bearer', expires_in: 900, pending_orders: { owner: 'A' } })
    const slowBody = Object.assign(old, {
      text: async () => {
        const body = await Response.prototype.text.call(old)
        stale = true
        return body
      },
    })
    const env = setup([refreshOk('tok-B')], {
      bootRefresh: () => Promise.resolve(slowBody),
      bootRefreshStale: () => stale,
      onRefreshPreload: (p) => seen.push(p.pending_orders),
    }, null)
    expect(await env.client.refreshSession()).toBe(true)
    expect(seen).toEqual([])
    expect(env.tokens.get()).toBe('tok-B')
    expect(env.calls.filter(isRefreshCall)).toHaveLength(1)
  })

  it('reads the early refresh with the same rules: a rejected cookie signs out, a failed fetch is network_error', async () => {
    const rejected = setup([], { bootRefresh: () => Promise.resolve(envelope(401, 'unauthorized')) }, null)
    expect(await rejected.client.refreshSession()).toBe(false)
    expect(rejected.tokens.get()).toBeNull()

    const failed = setup([], { bootRefresh: () => Promise.reject(new TypeError('Failed to fetch')) }, null)
    expect((await rejection(failed.client.refreshSession())).code).toBe('network_error')
  })

  it('stops waiting for a stalled early refresh at the timeout', async () => {
    const tokens = createTokenStore('admin', { storage: null, events: null })
    const fetchSpy = vi.fn()
    const client = createApiClient({ tokens, fetch: fetchSpy, baseUrl: () => ADMIN_BASE, refreshTimeoutMs: 20, bootRefresh: () => new Promise<Response>(() => undefined) })
    expect((await rejection(client.refreshSession())).code).toBe('network_error')
    expect(fetchSpy).not.toHaveBeenCalled()
  })
})

describe('requestRaw', () => {
  it('returns the untouched 2xx response for non-JSON bodies such as CSV exports', async () => {
    const csv = new Response('\uFEFF卡密,状态\nGCABCD,unused\n', { status: 200, headers: { 'Content-Type': 'text/csv; charset=utf-8' } })
    const env = setup([csv])
    const res = await env.client.requestRaw('v1/gift-cards/batches/b1/export', { method: 'POST', body: {}, idempotencyKey: 'intent-1' })
    expect(await res.text()).toContain('GCABCD,unused')
    expect(env.calls[0]).toMatchObject({ method: 'POST', accept: 'text/csv', idempotencyKey: 'intent-1', body: {} })
  })

  it('turns error envelopes into ApiError instead of handing them back', async () => {
    const env = setup([envelope(409, 'conflict', '该批次已导出，完整卡码不可再次获取')])
    const error = await rejection(env.client.requestRaw('v1/gift-cards/batches/b1/export', { method: 'POST', body: {}, idempotencyKey: true }))
    expect(error.code).toBe('conflict')
    expect(error.message).toBe('该批次已导出，完整卡码不可再次获取')
  })
})

describe('captcha_required（防御中心要求先过人机验证）', () => {
  const captchaRequired = () => envelope(403, 'captcha_required', '请先完成人机验证')

  it('asks once, then replays the original request unchanged', async () => {
    const requestChallenge = vi.fn(async () => true)
    const env = setup([captchaRequired(), json(200, { ok: true })], { requestChallenge })
    await expect(env.client.post('v1/auth/login', ok, { auth: false, body: { email: 'a@example.test' } })).resolves.toEqual({ ok: true })
    expect(requestChallenge).toHaveBeenCalledTimes(1)
    expect(env.calls).toHaveLength(2)
    expect(env.calls[1]!.body).toEqual(env.calls[0]!.body)
  })

  it('a cancelled prompt surfaces the original error and sends nothing more', async () => {
    const env = setup([captchaRequired()], { requestChallenge: async () => false })
    const error = await rejection(env.client.post('v1/auth/login', ok, { auth: false, body: {} }))
    expect(error).toMatchObject({ status: 403, code: 'captcha_required' })
    expect(env.calls).toHaveLength(1)
  })

  it('replays only once: a second captcha_required is thrown', async () => {
    const requestChallenge = vi.fn(async () => true)
    const env = setup([captchaRequired(), captchaRequired()], { requestChallenge })
    const error = await rejection(env.client.post('v1/auth/login', ok, { auth: false, body: {} }))
    expect(error).toMatchObject({ code: 'captcha_required' })
    expect(requestChallenge).toHaveBeenCalledTimes(1)
    expect(env.calls).toHaveLength(2)
  })

  it('without a handler the error is thrown as is', async () => {
    const env = setup([captchaRequired()])
    const error = await rejection(env.client.get('v1/me', ok))
    expect(error).toMatchObject({ code: 'captcha_required' })
  })
})

describe('multipart upload', () => {
  it('sends FormData untouched: no JSON Content-Type (the browser adds the boundary), Bearer still attached', async () => {
    const seen: RequestInit[] = []
    const tokens = createTokenStore('customer', { storage: null, events: null })
    tokens.set('tok-up')
    const client = createApiClient({
      tokens,
      baseUrl: () => 'https://panel.example/',
      fetch: (async (_input: RequestInfo | URL, init?: RequestInit) => {
        seen.push(init ?? {})
        return json(201, { ok: true })
      }) as typeof fetch,
    })
    const form = new FormData()
    form.append('file', new Blob(['x'], { type: 'image/png' }), 'a.png')
    await client.post('v1/support/attachments', ok, { body: form })
    const headers = new Headers(seen[0]!.headers)
    expect(seen[0]!.body).toBe(form)
    expect(headers.get('Content-Type')).toBeNull()
    expect(headers.get('Authorization')).toBe('Bearer tok-up')
  })
})

describe('错误信封的重试提示', () => {
 it('保留 retryable 与 retry_after，不因可重试提示自动重发写请求', async () => {
  const { client, calls } = setup([envelope(429, 'rate_limited', '请稍后再试', { retryable: true, retry_after: 30 })])
  const error = await rejection(client.post('v1/users/bulk/generate', ok, { body: {} }))
  expect(error).toMatchObject({ retryable: true, retryAfterSeconds: 30 })
  expect(calls).toHaveLength(1)
 })
 it('保留不可重试的 false，旧信封未带时不伪造', async () => {
  const { client } = setup([envelope(409, 'conflict', '请刷新', { retryable: false }), envelope(422, 'validation_failed', '请修改')])
  expect(await rejection(client.post('v1/users/bulk/generate', ok))).toMatchObject({ retryable: false })
  expect((await rejection(client.post('v1/users/bulk/generate', ok))).retryable).toBeUndefined()
 })
})
