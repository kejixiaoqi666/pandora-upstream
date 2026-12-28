import type { z } from 'zod'

// 分站页的请求：不经用户端的 ApiClient（没有登录、不在用户端域名上下发），只连同源的 /v1/shop* 与兑换接口。
// 分站编号 s 从地址的查询串取，每个接口都带上；自有域名上地址里没有 s，就不带（服务端按域名认店）。

export class ShopError extends Error {
  constructor(
    /** 0 是没收到回答（断网、超时、回答不对） */
    readonly status: number,
    message: string,
    readonly code = '',
    readonly fields: Record<string, string> = {},
  ) {
    super(message)
  }
}

export const NETWORK_LOST = '网络不太好，没收到回答。再试一次就行。'
const BUSY = '店里有点忙，请稍后再试'

/** 地址里的分站编号；没有时为空串 */
export const shopCode = (search: string = location.search) => new URLSearchParams(search).get('s')?.trim() ?? ''

/** 带上分站编号的查询串 */
export function withShop(path: string, s: string, extra: Record<string, string> = {}): string {
  const q = new URLSearchParams({ ...(s ? { s } : {}), ...extra }).toString()
  return q ? `${path}?${q}` : path
}

interface Options {
  method?: 'GET' | 'POST'
  body?: unknown
  idempotencyKey?: string
  fetcher?: typeof fetch
}

export async function call<S extends z.ZodType>(path: string, schema: S, { method = 'GET', body, idempotencyKey, fetcher = fetch }: Options = {}): Promise<z.output<S>> {
  let res: Response
  try {
    res = await fetcher(path, {
      method,
      headers: { ...(body === undefined ? {} : { 'Content-Type': 'application/json' }), ...(idempotencyKey ? { 'Idempotency-Key': idempotencyKey } : {}) },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      credentials: 'same-origin',
      cache: 'no-store',
    })
  } catch {
    throw new ShopError(0, NETWORK_LOST)
  }
  const data = (await res.json().catch(() => null)) as { error?: { code?: string; message?: string; fields?: Record<string, string> } } | null
  if (!res.ok) {
    if (res.status === 429) throw new ShopError(429, '操作太频繁，请稍后再试', 'rate_limited')
    if (res.status >= 500 || !data?.error) throw new ShopError(res.status, res.status >= 500 ? BUSY : NETWORK_LOST)
    throw new ShopError(res.status, data.error.message || BUSY, data.error.code ?? '', data.error.fields ?? {})
  }
  const parsed = schema.safeParse(data)
  if (!parsed.success) throw new ShopError(0, NETWORK_LOST)
  return parsed.data
}

/** 一次下单意图一把幂等键：断网或 5xx 后重试用同一把，成功或被拒后换新的 */
export function newKey(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, '0')).join('')
}

/** 这次失败后幂等键还能不能留着重试（没收到回答、服务端出错） */
export const keepKey = (e: unknown) => e instanceof ShopError && (e.status === 0 || e.status >= 500)
