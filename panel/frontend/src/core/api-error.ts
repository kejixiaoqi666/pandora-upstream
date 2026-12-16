// 请求错误：服务端错误码表（Go 的 errs 包按源码比对 SERVER_ERROR_CODES）、ApiError、按状态码兜底与读错误信封（12-07 从 api.ts 拆出，只搬不改；zod 的 jitless 仍在 api.ts，早于任何一次 parse）

import { z } from 'zod'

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
  'payment_unverified',
  'price_changed',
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

export async function readError(res: Response): Promise<ApiError> {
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
