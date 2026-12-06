import type { ZodType } from 'zod'
import { z } from 'zod'
import type { TokenStore } from './token'

// CSP 没有 unsafe-eval：zod 默认会用 new Function 探测能否 JIT，异常虽被吞掉，
// 浏览器仍会报一条 securitypolicyviolation。关掉 JIT 连探测一起省去。
// 这是全局配置，api.ts 随入口首屏加载，早于任何一次 parse。
z.config({ jitless: true })

// ---------------------------------------------------------------------------
// 错误：服务端信封 {"error":{code,message,fields?,request_id?,retryable,retry_after?}} 解析成 ApiError。
// 码是 internal/pkg/errs 的封闭列表；另有两个
// 只在前端产生的码：network_error（请求没到服务器）与 invalid_response（回来的
// 不是约定的形状，含 nginx 错误页与 zod 校验失败）。页面按 code 分支、按 fields 标红。
// ---------------------------------------------------------------------------
/** @public 本文件外无人引用也要导出：Go 侧契约测试按源码比对这张表 */
export const SERVER_ERROR_CODES = [
  'bad_request',
  'unauthorized',
  'forbidden',
  'not_found',
  'conflict',
  'validation_failed',
  'rate_limited',
  'idempotency_key_reuse',
  'service_unavailable',
  'internal_error',
  // 403：防御中心要求这个来源先过人机验证（通过后重放原请求）
  'captcha_required',
  // 购买模型（设计稿 2.2 / 2.4）：都是 409。确认下单时金额与报价不符 / 同一套餐已有一张未付款的新购单 /
  // 发起支付时这张单已超过付款期限 / 发起支付时同一张单上一次还在去渠道建单
  'quote_changed',
  'order_pending',
  'order_lapsed',
  'payment_in_progress',
  // 409：发起支付时应付低于所选付款方式的最低额（换一种付款方式）/ 用户端新开一份时已到每人份数上限
  'below_method_minimum',
  'subscription_limit_reached',
  // 405 路由存在但方法不对 / 413 请求体超过上限（面板或 nginx 的 client_max_body_size）/
  // 504 请求超时（面板的请求期限或 nginx 等上游超时）
  'method_not_allowed',
  'payload_too_large',
  'timeout',
] as const
type ServerErrorCode = (typeof SERVER_ERROR_CODES)[number]
type ApiErrorCode = ServerErrorCode | 'network_error' | 'invalid_response'

export class ApiError extends Error {
  /** HTTP 状态；请求没到服务器时为 0。 */
  readonly status: number
  readonly code: ApiErrorCode
  /** 表单校验错误，键不一定等于请求字段名（以契约条目为准）。 */
  readonly fields: Readonly<Record<string, string>>
  readonly requestId?: string
  /** 服务端说原样重发可能成功（限流、暂时不可用、超时）；没有信封时为 undefined。只是提示，重试仍只在本文件做。 */
  readonly retryable?: boolean
  /** 服务端建议等待的秒数（与 Retry-After 头同值）。 */
  readonly retryAfterSeconds?: number
  /**
   * 响应来自面板前面的边缘防护（Cloudflare 质询 / WAF 拦截页、nginx 限速页），不是我们的接口。
   * 我们的接口一定带错误信封；没有信封的 4xx / 5xx 只能是这一层回的。页面据此提示
   * 「刷新页面完成人机验证」，而不是让用户反复点同一个失败的按钮。
   */
  readonly intercepted: boolean
  /**
   * Cloudflare 的 Ray ID（`cf-ray` 响应头，取 `-` 前那一段）：只在没有错误信封、响应确实经过 Cloudflare 时有。
   * 给「请求被安全验证拦截」弹窗排障用：把它报给站点管理员，能在 Cloudflare 的安全事件里查到是哪条规则拦的。
   */
  readonly edgeRay: string | undefined

  constructor(init: {
    status: number
    code: ApiErrorCode
    message: string
    fields?: Record<string, string>
    requestId?: string
    retryable?: boolean
    retryAfterSeconds?: number
    intercepted?: boolean
    edgeRay?: string
    cause?: unknown
  }) {
    super(init.message, init.cause === undefined ? undefined : { cause: init.cause })
    this.name = 'ApiError'
    this.status = init.status
    this.code = init.code
    this.fields = init.fields ?? {}
    this.requestId = init.requestId
    this.retryable = init.retryable
    this.retryAfterSeconds = init.retryAfterSeconds
    this.intercepted = init.intercepted ?? false
    this.edgeRay = init.edgeRay
  }
}

export function isApiError(error: unknown, code?: ApiErrorCode): error is ApiError {
  return error instanceof ApiError && (code === undefined || error.code === code)
}

const envelopeSchema = z.object({
  error: z.object({
    code: z.string(),
    message: z.string(),
    fields: z.record(z.string(), z.string()).optional(),
    request_id: z.string().optional(),
    retryable: z.boolean().optional(),
    retry_after: z.number().int().positive().optional(),
  }),
})

const knownCodes: ReadonlySet<string> = new Set(SERVER_ERROR_CODES)

// 没有信封（nginx 错误页、网关前的代理）时按状态推一个码，保证 401/404 照常生效
function codeForStatus(status: number): ApiErrorCode {
  switch (status) {
    case 400:
      return 'bad_request'
    case 401:
      return 'unauthorized'
    case 403:
      return 'forbidden'
    case 404:
      return 'not_found'
    case 405:
      return 'method_not_allowed'
    case 409:
      return 'conflict'
    case 413:
      return 'payload_too_large'
    case 422:
      return 'validation_failed'
    case 429:
      return 'rate_limited'
    case 502:
    case 503:
      return 'service_unavailable'
    case 504:
      return 'timeout'
    default:
      return status >= 500 ? 'internal_error' : 'invalid_response'
  }
}

const FALLBACK_MESSAGE: Partial<Record<ApiErrorCode, string>> = {
  unauthorized: '登录已失效，请重新登录',
  not_found: '资源不存在或无权访问',
  method_not_allowed: '请求方法不被允许',
  payload_too_large: '请求内容过大',
  timeout: '请求超时，请稍后再试',
  rate_limited: '操作太频繁，请稍后再试',
  service_unavailable: '服务暂时不可用，请稍后重试',
  internal_error: '服务暂时不可用，请稍后重试',
}

/**
 * 没有错误信封的 403 / 429 是否来自边缘防护。我们的接口（含 nginx 反向代理后面的面板）一定会回
 * {"error":{...}}；纯 HTML 或空正文的 403 / 429 只可能来自 Cloudflare 的托管质询与 WAF 拦截页、
 * 或 nginx 自己的 limit_req 页。这两种对用户是「完成一次人机验证再来」，不是业务失败。
 * 5xx 不归进来：那更可能是面板或后端真挂了，提示「刷新完成验证」会误导。
 */
function isEdgeInterception(status: number, body: string): boolean {
  if (status !== 403 && status !== 429) return false
  const head = body.slice(0, 512).toLowerCase()
  return head.trim() === '' || head.includes('<html') || head.includes('<!doctype') || head.includes('cloudflare')
}

/** `cf-ray: 8a1b2c3d4e5f6a7b-HKG` → `8a1b2c3d4e5f6a7b`；格式不对（被人伪造成别的东西）一律当没有，免得往界面里塞任意文字 */
function edgeRayOf(res: Response): string | undefined {
  const head = (res.headers.get('cf-ray') ?? '').split('-')[0] ?? ''
  return /^[0-9a-f]{8,32}$/i.test(head) ? head.toLowerCase() : undefined
}

async function readError(res: Response): Promise<ApiError> {
  let text = ''
  try {
    text = await res.text()
  } catch {
    // 读不到正文就只凭状态
  }
  let parsed: z.infer<typeof envelopeSchema> | null = null
  try {
    const result = envelopeSchema.safeParse(JSON.parse(text))
    if (result.success) parsed = result.data
  } catch {
    // 不是 JSON
  }
  const fallback = codeForStatus(res.status)
  if (!parsed) {
    return new ApiError({
      status: res.status,
      code: fallback,
      message: FALLBACK_MESSAGE[fallback] ?? `请求失败（HTTP ${res.status}）`,
      // 我们的接口一定会带错误信封。没有信封的 403 / 429 / 5xx 只可能来自前面的边缘防护
      // （Cloudflare 质询与 WAF、nginx 的 limit_req）：这不是业务错误，页面要给「刷新页面完成验证」，
      // 而不是让用户反复点同一个按钮。用 html 标记，调用方不必猜正文。
      intercepted: isEdgeInterception(res.status, text),
      edgeRay: edgeRayOf(res),
    })
  }
  const { code, message, fields, request_id, retryable, retry_after } = parsed.error
  return new ApiError({
    status: res.status,
    // 封闭列表之外的码不该出现；出现了保留服务端文案，码按状态归类
    code: knownCodes.has(code) ? (code as ServerErrorCode) : fallback,
    message,
    fields,
    requestId: request_id,
    retryable,
    retryAfterSeconds: retry_after,
  })
}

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
  /**
   * 每个请求都带同源 cookie（缺省只有 withCookies 的接口带）。只给开发构建：经 Amp 预览（portal）打开时，
   * portal 靠它自己的登录 cookie 放行每个请求，不带就被 302 到 Amp 登录页、页面掉回登录。正式构建不开。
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
   * 成功写进 TokenStore 并返回 true；被拒（429 以外的 4xx：cookie 无效、过期或被吊销）返回 false、不动令牌；
   * 429、5xx 与断网抛 ApiError（断网是 network_error），调用方按「暂时连不上」处理。与 401 后的刷新共用同一次单飞与跨标签页锁。
   */
  refreshSession(): Promise<boolean>
}

/** 无响应体（204）的接口用它作 schema。 */
export const noContent = z.undefined()

const tokenResponseSchema = z.object({
  access_token: z.string().min(1),
  token_type: z.literal('Bearer'),
  expires_in: z.number(),
})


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
    let res: Response
    try {
      const boot = options.bootRefresh?.() ?? null
      res = await (boot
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
    if (res.ok) {
      const data = await parse(res, tokenResponseSchema)
      tokens.set(data.access_token)
      return true
    }
    // 4xx（cookie 无效或被吊销、来源检查不过、没有这个接口）都是刷新被拒；
    // 429（面板或 nginx 限速，同一出口 IP 后面人多时会碰到）与 5xx 是暂时故障，抛给调用方、不清令牌
    const error = await readError(res)
    if (error.status === 429) throw error
    if (error.status >= 400 && error.status < 500) return false
    throw error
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
