import { isApiError } from './api-error'

// ---------------------------------------------------------------------------
// 排障编号：面板每个错误信封都带 request_id（UUIDv7，与日志里的 req_id 同值）；面板挂了时 nginx 的
// 413 / 429 / 502 / 504 信封也带，那是 nginx 的 $request_id（32 位十六进制，记在 pandora-access.log）。
// 界面上只露末尾 8 位：v7 的前 8 位是毫秒时间戳的高位，一分钟内的请求都一样，末尾才是随机段；
// 维护者拿它在日志里按结尾搜（grep '<8 位>'）就能找到那一次请求。
// 没有信封（断网、边缘拦截）就没有编号，不显示。
// ---------------------------------------------------------------------------

const REQUEST_ID = /^(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{32})$/i

/** 排障编号（request_id 末尾 8 位，小写）；格式不对返回 null。给拿得到 request_id、但不是 ApiError 的展示用（如人工开单落点预览） */
export function requestRef(requestId: string | undefined): string | null {
  return requestId && REQUEST_ID.test(requestId) ? requestId.slice(-8).toLowerCase() : null
}

/** 排障编号（request_id 末尾 8 位，小写）；拿不到返回 null */
export function errorRef(error: unknown): string | null {
  if (!isApiError(error) || error.intercepted) return null
  return requestRef(error.requestId)
}

/**
 * 写失败提示的文字：服务端的话（不是 ApiError 用 fallback），服务端出错（5xx）时再接「（排障编号 xxxxxxxx）」。
 * 4xx 是业务结论（余额不足、已被别人改过……），用户照提示就能处理，不加编号免得每句都拖个尾巴。
 */
export function failureText(error: unknown, fallback: string): string {
  const base = isApiError(error) ? error.message : fallback
  const ref = isApiError(error) && error.status >= 500 ? errorRef(error) : null
  return ref ? `${base}（排障编号 ${ref}）` : base
}
