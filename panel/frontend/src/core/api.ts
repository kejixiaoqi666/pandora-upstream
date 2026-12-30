import type { ZodType } from 'zod'
import { z } from 'zod'
import type { TokenStore } from './token'
import { ApiError, readError } from './api-error'

// CSP 没有 unsafe-eval：zod 默认会用 new Function 探测能否 JIT，异常虽被吞掉，
// 浏览器仍会报一条 securitypolicyviolation。关掉 JIT 连探测一起省去。
// 这是全局配置，api.ts 随入口首屏加载，早于任何一次 parse。
z.config({ jitless: true })

// ---------------------------------------------------------------------------
// 路径：一律相对 v1/…，相对入口页解析。后台在 nginx 高熵前缀后面、前缀被剥掉
// 再转发，写死 /v1 会打到用户端网关；所以这里拒绝任何不以 v1/ 开头的路径。
// hash 不参与相对解析，#/users/… 下发请求照样落在前缀之下。
// ---------------------------------------------------------------------------
export type QueryParams = Record<string, string | number | boolean | null | undefined>

export function resolveApiUrl(path: string, base: string, query?: QueryParams): URL {
  if (!path.startsWith('v1/')) {
    throw new Error(`API path must be relative and start with "v1/": ${path}`)
  }
  const url = new URL(path, base)
  // 插值进路径的片段带了 ../ 也不许逃出入口目录（例如从后台前缀跳到用户端网关）
  const root = new URL('.', base)
  if (url.origin !== root.origin || !url.pathname.startsWith(`${root.pathname}v1/`)) {
    throw new Error(`API path must be relative and stay under the entry directory: ${path}`)
  }
  for (const [name, value] of Object.entries(query ?? {})) {
    if (value !== undefined && value !== null) url.searchParams.set(name, String(value))
  }
  return url
}

// ---------------------------------------------------------------------------
// 幂等键：UUID v4。不用 crypto.randomUUID，它只在安全上下文（HTTPS / localhost）
// 存在，面板在明文 HTTP 下调试时会直接抛错；getRandomValues 没有这个限制。
// ---------------------------------------------------------------------------
export function newIdempotencyKey(
  random: (bytes: Uint8Array<ArrayBuffer>) => Uint8Array = (b) => crypto.getRandomValues(b),
): string {
  const b = random(new Uint8Array(16))
  b[6] = (b[6]! & 0x0f) | 0x40
  b[8] = (b[8]! & 0x3f) | 0x80
  const hex = Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('')
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}

// ---------------------------------------------------------------------------
// 客户端
// ---------------------------------------------------------------------------
type Method = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'

interface RequestOptions {
  method?: Method
  query?: QueryParams
  /**
   * JSON 请求体；后端 DisallowUnknownFields，字段须与契约逐字一致。部分 DELETE 必须传 {}。
   * 传 FormData 时原样发出（multipart，Content-Type 与 boundary 由浏览器填），只给上传接口用。
   */
  body?: unknown
  /**
   * 挂了 Idempotency 中间件的路由必须带。true = 本次调用生成一个；传字符串 = 调用方
   * 跨多次调用复用同一意图的键（例如表单失败后「重试」）。本次调用内的网络重试与
   * 人机验证重放一律复用同一个键。
   */
  idempotencyKey?: true | string
  /** 默认 true。登录等匿名接口传 false：不带 Bearer，401 也不清令牌。 */
  auth?: boolean
  /**
   * 口令校验接口（admin 改密码，用户端改密码）：口令错也回 401，
   * 这里的 401 交给表单内联显示，不触发全局登出。
   */
  passwordCheck?: boolean
  /** 为 true 时本次 fetch 带 same-origin cookie；默认 omit。凡是会 Set-Cookie 或凭 cookie 的接口（登录、快捷登录、邮件链接登录、refresh、logout）都要传：omit 模式下浏览器连响应里的 Set-Cookie 也丢掉。 */
  withCookies?: boolean
  signal?: AbortSignal
}

type MethodOptions = Omit<RequestOptions, 'method'>

export interface ApiClientOptions {
  tokens: TokenStore
  /**
   * 防御中心把这个来源判为异常、回 403 captcha_required 时调用：界面弹人机验证，通过 resolve true（原请求重放一次），取消 resolve false。
   * 并发的多个请求共用同一次弹框。两个入口都传。
   */
  requestChallenge?: () => Promise<boolean>
  /** 边缘防护拦截（无错误信封的 403 / 429）时调用：入口据此弹「刷新页面完成人机验证」。 */
  onIntercepted?: (error: ApiError) => void
  /** 会话失效（非口令接口的 401）时，在令牌已清空之后调用。 */
  onUnauthorized?: (error: ApiError) => void
  /** 相对路径的解析基准，默认 document.baseURI（即入口页地址，含后台前缀）。 */
  baseUrl?: () => string
  fetch?: typeof fetch
  /** 网络失败的重试间隔（毫秒），条数即最大重试次数；只对 GET 与带幂等键的请求生效。 */
  retryDelays?: readonly number[]
  /** 跨标签页 refresh 互斥锁名；用户端/后台各传一个。 */
  refreshLockName?: string
  /** 一次 refresh（含排队等锁）的时限（毫秒），超时按 network_error 抛出；默认 15 秒。 */
  refreshTimeoutMs?: number
  /**
   * 首帧前已经发出的 refresh（`core/boot-refresh.ts` 的 `takeBootRefresh`）：有就用它的响应、不再发一次。
   * 只在拿到锁之后取，取到一次以后返回 null；它的响应照原样解析、写内存令牌。
   */
  bootRefresh?: () => Promise<Response> | null
  /** 首帧前那次 refresh 发出以后别的标签页登录或退出过（`core/boot-refresh.ts` 的 `bootRefreshStale`）：为真时丢掉它的响应、重新 refresh。 */
  bootRefreshStale?: () => boolean
  /**
   * refresh 的响应顺带回了首屏数据（首帧前那次带 `?preload=subscriptions` 或 `pending_orders`，见 theme-boot.js）：
   * 写内存令牌之前交给它，登录状态一变成 signed-in，页面与预取就能直接用缓存。正文未经校验，由接收方按自己的 schema 解析。
   */
  onRefreshPreload?: (preload: RefreshPreload) => void
  /**
   * 每个请求都带同源 cookie（缺省只有 withCookies 的接口带）。只给开发构建：经 Amp 预览打开时，
   * 预览靠它自己的登录 cookie 放行每个请求，不带就被 302 到 Amp 登录页、页面掉回登录。正式构建不开。
   */
  sameOriginCookies?: boolean
}

export interface ApiClient {
  request<S extends ZodType>(path: string, schema: S, options?: RequestOptions): Promise<z.output<S>>
  get<S extends ZodType>(path: string, schema: S, options?: MethodOptions): Promise<z.output<S>>
  post<S extends ZodType>(path: string, schema: S, options?: MethodOptions): Promise<z.output<S>>
  put<S extends ZodType>(path: string, schema: S, options?: MethodOptions): Promise<z.output<S>>
  delete<S extends ZodType>(path: string, schema: S, options?: MethodOptions): Promise<z.output<S>>
  /**
   * 非 JSON 响应（CSV 导出等）：与 request 走同一条链路——Bearer、幂等键、人机验证重放、
   * 网络重试、401 清令牌、错误信封转 ApiError——只是 2xx 时不解析，把 Response 原样交给调用方读 blob / text。
   * accept 默认 text/csv。
   */
  requestRaw(path: string, options?: RequestOptions & { accept?: string }): Promise<Response>
  /** 以 Bearer 打开一个 text/event-stream 响应，非 2xx 抛 ApiError（401 照常清令牌）。 */
  openStream(path: string, signal?: AbortSignal): Promise<Response>
  /**
   * 凭 refresh cookie 换一枚新的 access（开机恢复登录、其它标签页登录后本页跟上时由 runtime 调）：
   * 成功写进 TokenStore 并返回 true；被拒（409 与 429 以外的 4xx：cookie 无效、过期或被吊销）返回 false、不动令牌；
   * 409、429、5xx 与断网抛 ApiError（断网是 network_error），调用方按「暂时连不上」处理。与 401 后的刷新共用同一次单飞与跨标签页锁。
   */
  refreshSession(): Promise<boolean>
}

/** 无响应体（204）的接口用它作 schema。 */
export const noContent = z.undefined()

const tokenResponseSchema = z.object({
  access_token: z.string().min(1),
  token_type: z.literal('Bearer'),
  expires_in: z.number(),
  me_subscriptions: z.unknown().optional(),
  pending_orders: z.unknown().optional(),
})

/** refresh 顺带回的首屏数据：每次至多一项，缺席的不带 */
export interface RefreshPreload {
  me_subscriptions?: unknown
  pending_orders?: unknown
}

function isAbort(error: unknown, signal?: AbortSignal): boolean {
  return signal?.aborted === true || (error instanceof DOMException && error.name === 'AbortError')
}

/** 首帧前发出的 refresh 不受本页 AbortSignal 控制：超时时不再等它，按断网抛出。 */
function untilAborted<T>(pending: Promise<T>, signal: AbortSignal): Promise<T> {
  return new Promise((resolve, reject) => {
    if (signal.aborted) return reject(signal.reason)
    const abort = () => reject(signal.reason)
    signal.addEventListener('abort', abort, { once: true })
    pending.then(resolve, reject).finally(() => signal.removeEventListener('abort', abort))
  })
}

function sleep(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) return reject(signal.reason)
    const timer = setTimeout(done, ms)
    function done() {
      signal?.removeEventListener('abort', abort)
      resolve()
    }
    function abort() {
      clearTimeout(timer)
      reject(signal!.reason)
    }
    signal?.addEventListener('abort', abort, { once: true })
  })
}

export function createApiClient(options: ApiClientOptions): ApiClient {
  const { tokens } = options
  const doFetch = options.fetch ?? ((input, init) => fetch(input, init))
  const baseUrl = options.baseUrl ?? (() => document.baseURI)
  const retryDelays = options.retryDelays ?? [400, 1200]

  // 同一时刻只弹一次人机验证
  let pendingChallenge: Promise<boolean> | null = null
  function awaitChallenge(): Promise<boolean> {
    const ask = options.requestChallenge
    if (!ask) return Promise.resolve(false)
    pendingChallenge ??= Promise.resolve()
      .then(ask)
      .catch(() => false)
      .finally(() => {
        pendingChallenge = null
      })
    return pendingChallenge
  }

  const refreshLockName = options.refreshLockName
  const refreshTimeoutMs = options.refreshTimeoutMs ?? 15_000
  let pendingRefresh: Promise<boolean> | null = null

  async function refreshSessionCore(usedToken: string | null, signal: AbortSignal): Promise<boolean> {
    // 令牌只在内存，这里只看得到本页：拿到锁时本页令牌已被本页别的请求换过（另一个请求刚刷新完或刚重新验证），就不再刷新。
    // 跨标签页的串行靠 navigator.locks；两页先后用同一枚 cookie、或轮换的响应没送到，由服务端 30 秒宽限兜住
    // （上一代 cookie 30 秒内还能换 access，并拿回当前那一枚 cookie）。
    const current = tokens.get()
    if (usedToken !== null && current !== null && current !== usedToken) {
      return true
    }
    const call = async (boot: Promise<Response> | null): Promise<Response> => {
      try {
        return await (boot
          ? untilAborted(boot, signal)
          : doFetch(resolveApiUrl('v1/auth/refresh', baseUrl()), {
              method: 'POST',
              headers: new Headers({ Accept: 'application/json' }),
              credentials: 'same-origin',
              cache: 'no-store',
              signal,
            }))
      } catch (cause) {
        throw new ApiError({ status: 0, code: 'network_error', message: '网络连接失败，请检查网络后重试', cause })
      }
    }
    // 首帧前那次发出以后别的标签页换过人：它的令牌与顺带的首屏数据可能是上一个人的，整份丢掉，用当前的 cookie 再换一次。
    // 响应头到了、正文还没读完时也会换人，所以读完正文再看一次。丢掉以后只换一次，最多两轮
    let boot = options.bootRefresh?.() ?? null
    const staleBoot = () => boot !== null && options.bootRefreshStale?.() === true
    for (;;) {
      const res = await call(boot)
      if (staleBoot()) {
        boot = null
        continue
      }
      if (!res.ok) {
        // 4xx（cookie 无效或被吊销、来源检查不过、没有这个接口）都是刷新被拒；
        // 409（并发刷新 CAS 竞争）、429（面板或 nginx 限速）与 5xx 是暂时故障，抛给调用方、不清令牌
        const error = await readError(res)
        if (error.status === 409 || error.status === 429) throw error
        if (error.status >= 400 && error.status < 500) return false
        throw error
      }
      const data = await parse(res, tokenResponseSchema)
      if (staleBoot()) {
        boot = null
        continue
      }
      const { me_subscriptions, pending_orders } = data
      if (me_subscriptions !== undefined || pending_orders !== undefined) options.onRefreshPreload?.({ me_subscriptions, pending_orders })
      tokens.set(data.access_token)
      return true
    }
  }

  async function refreshSession(usedToken: string | null): Promise<boolean> {
    // 时限包住排队等锁与请求本身：别的标签页拿着锁卡住、或请求停滞时，本页按断网处理（开机进「暂时连不上 + 重试」），不一直空白
    const run = async (): Promise<boolean> => {
      const timeout = new AbortController()
      const timer = setTimeout(() => timeout.abort(), refreshTimeoutMs)
      try {
        const locks = typeof navigator !== 'undefined' ? navigator.locks : undefined
        if (refreshLockName && locks?.request) {
          return await locks.request(refreshLockName, { signal: timeout.signal }, () => refreshSessionCore(usedToken, timeout.signal))
        }
        return await refreshSessionCore(usedToken, timeout.signal)
      } catch (cause) {
        if (timeout.signal.aborted && !(cause instanceof ApiError && cause.code === 'network_error')) {
          throw new ApiError({ status: 0, code: 'network_error', message: '网络连接失败，请检查网络后重试', cause })
        }
        throw cause
      } finally {
        clearTimeout(timer)
      }
    }
    pendingRefresh ??= run().finally(() => {
      pendingRefresh = null
    })
    return pendingRefresh
  }

  function sessionLost(error: ApiError, usedToken: string | null) {
    // 只清发请求时用的那枚：期间用户已重新登录的话，新令牌不能被旧请求的 401 清掉
    if (usedToken !== null && tokens.get() === usedToken) {
      tokens.clear()
      options.onUnauthorized?.(error)
    }
  }

  async function send(url: URL, method: Method, opts: RequestOptions, key: string | undefined, accept: string) {
    const headers = new Headers({ Accept: accept })
    const token = opts.auth === false ? null : tokens.get()
    if (token) headers.set('Authorization', `Bearer ${token}`)
    if (key !== undefined) headers.set('Idempotency-Key', key)
    let body: string | FormData | undefined
    if (opts.body instanceof FormData) {
      body = opts.body
    } else if (opts.body !== undefined) {
      headers.set('Content-Type', 'application/json')
      body = JSON.stringify(opts.body)
    }
    const credentials = opts.withCookies || options.sameOriginCookies ? 'same-origin' : 'omit'
    const res = await doFetch(url, { method, headers, body, signal: opts.signal, credentials, cache: 'no-store' })
    return { res, token }
  }

  async function parse<S extends ZodType>(res: Response, schema: S): Promise<z.output<S>> {
    let value: unknown
    try {
      const text = await res.text()
      value = text === '' ? undefined : JSON.parse(text)
    } catch (cause) {
      throw new ApiError({ status: res.status, code: 'invalid_response', message: '服务器返回的数据无法解析', cause })
    }
    const result = schema.safeParse(value)
    if (!result.success) {
      throw new ApiError({
        status: res.status,
        code: 'invalid_response',
        message: '服务器返回的数据与约定不符',
        cause: result.error,
      })
    }
    return result.data
  }

  async function exchange(path: string, opts: RequestOptions, accept: string): Promise<Response> {
    const method = opts.method ?? 'GET'
    const url = resolveApiUrl(path, baseUrl(), opts.query)
    const key = opts.idempotencyKey === true ? newIdempotencyKey() : opts.idempotencyKey
    // 网络失败时服务器可能已经处理过：只有 GET 与带幂等键的写请求可以安全重发
    const replayable = method === 'GET' || key !== undefined
    let networkRetries = 0
    let replayedAfterChallenge = false
    let replayedAfterRefresh = false

    for (;;) {
      let sent: Awaited<ReturnType<typeof send>>
      try {
        sent = await send(url, method, opts, key, accept)
      } catch (cause) {
        if (isAbort(cause, opts.signal)) throw cause
        const delay = retryDelays[networkRetries]
        if (replayable && delay !== undefined) {
          networkRetries++
          await sleep(delay, opts.signal)
          continue
        }
        throw new ApiError({ status: 0, code: 'network_error', message: '网络连接失败，请检查网络后重试', cause })
      }

      const { res, token } = sent
      if (res.ok) return res

      const error = await readError(res)
      if (error.intercepted) options.onIntercepted?.(error)

      // 401：先刷新一次（refresh 的 503 / 网络错误原样抛出、不清令牌），成功就用新令牌重放一次。
      // 刷新被拒说明会话已失效，一律掉线；刷新成功、重放仍 401 时，口令校验接口的 401 是口令错，
      // 交给表单、不登出，其余请求掉线。
      if (error.status === 401 && opts.auth !== false) {
        if (!replayedAfterRefresh) {
          replayedAfterRefresh = true
          if (await refreshSession(token)) continue
          sessionLost(error, token)
          throw error
        }
        if (!opts.passwordCheck) sessionLost(error, token)
        throw error
      }

      // captcha_required 是防御中心在处理器之前拦下的：没执行、幂等键没消耗，可以重放；只重放一次
      if (error.code === 'captcha_required' && !replayedAfterChallenge) {
        replayedAfterChallenge = true
        if (await awaitChallenge()) continue
      }
      throw error
    }
  }

  const client: ApiClient = {
    async request(path, schema, opts = {}) {
      return parse(await exchange(path, opts, 'application/json'), schema)
    },
    get: (path, schema, opts) => client.request(path, schema, { ...opts, method: 'GET' }),
    post: (path, schema, opts) => client.request(path, schema, { ...opts, method: 'POST' }),
    put: (path, schema, opts) => client.request(path, schema, { ...opts, method: 'PUT' }),
    delete: (path, schema, opts) => client.request(path, schema, { ...opts, method: 'DELETE' }),
    requestRaw: (path, { accept = 'text/csv', ...opts } = {}) => exchange(path, opts, accept),
    openStream: (path, signal) => exchange(path, { method: 'GET', signal }, 'text/event-stream'),
    refreshSession: () => refreshSession(null),
  }
  return client
}
