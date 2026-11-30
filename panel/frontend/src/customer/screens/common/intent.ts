import { useState } from 'react'

// 幂等键本身收在 core/intent（两个入口共用一份），用户端各页照旧从这里取
export { endsIntent, useIntentKey } from '../../../core/intent'

const fingerprintOf = (request: unknown) => JSON.stringify(request)

// ---------------------------------------------------------------------------
// 刚下的待支付单：键已随成功丢弃，同样的请求再点时先看这里
// ---------------------------------------------------------------------------
interface PlacedOrder<T> {
  /** 同样的请求、且还在有效期内，返回当时记下的值 */
  recall(request: unknown): T | null
  remember(request: unknown, value: T): void
  forget(): void
}

/** 订单 30 分钟未支付即过期（契约用户端-03） */
const ORDER_TTL_MS = 30 * 60_000

export function createPlacedOrder<T>(now: () => number = Date.now, ttlMs = ORDER_TTL_MS): PlacedOrder<T> {
  let placed: { fingerprint: string; value: T; at: number } | null = null
  return {
    recall: (request) => (placed && placed.fingerprint === fingerprintOf(request) && now() - placed.at < ttlMs ? placed.value : null),
    remember: (request, value) => {
      placed = { fingerprint: fingerprintOf(request), value, at: now() }
    },
    forget: () => {
      placed = null
    },
  }
}

export function usePlacedOrder<T>(): PlacedOrder<T> {
  const [placed] = useState(() => createPlacedOrder<T>())
  return placed
}

/**
 * 同样的请求再点时先调它：记下的单还能付就返回它（调用方重开支付）；已不能付——在别处取消、
 * 服务端先一步超时、已在另一个标签页付掉——就 forget() 并返回 null，调用方按新请求下单。
 * payable 由调用方给（查订单详情），查询本身断网或 5xx 时应答「能」，交给支付弹窗报错与重试。
 */
export async function recallPayable<T>(placed: PlacedOrder<T>, request: unknown, payable: (value: T) => Promise<boolean>): Promise<T | null> {
  const value = placed.recall(request)
  if (value === null) return null
  if (await payable(value)) return value
  placed.forget()
  return null
}
