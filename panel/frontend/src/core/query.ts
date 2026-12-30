import { QueryClient } from '@tanstack/react-query'
import type { ApiError } from './api-error'
import { isApiError } from './api-error'

// ---------------------------------------------------------------------------
// 实时 topic：与 Go panel/internal/pkg/realtime/realtime.go 的 Topic* 常量逐个对应，
// 守卫是 realtime 包的 TestRealtimeTopicsMatchFrontend。事件只是「哪块该刷新」
// 的信号，不带业务内容；查询在 meta.topics 里声明自己关心哪些 topic，
// 失效器按它精确失效，页面之间互不知道对方。
// ---------------------------------------------------------------------------
/** @public 本文件外无人引用也要导出：Go 侧 TestRealtimeTopicsMatchFrontend 按源码比对这张表 */
export const REALTIME_TOPICS = [
  'orders.changed',
  'subscriptions.changed',
  'tickets.changed',
  'plans.changed',
  'nodes.changed',
  'announcements.changed',
  'ticket.updated',
  'switches.changed',
  'alerts.changed',
  'notifications.changed',
] as const
type RealtimeTopic = (typeof REALTIME_TOPICS)[number]

declare module '@tanstack/react-query' {
  interface Register {
    defaultError: ApiError | Error
    // persist：结果存进浏览器快照（core/snapshot.ts），只给不含个人信息的汇总数据用
    queryMeta: { topics?: readonly RealtimeTopic[]; persist?: boolean }
  }
}

// ---------------------------------------------------------------------------
// 重试：网络失败 api.ts 已经按退避重发过，这里只对 5xx 再补一次；
// 4xx（含 404 不存在、401 会话失效）重试没有意义。写操作一律不在这一层重试：
// 重发要复用幂等键，由 api.ts 在同一次调用内完成。
// ---------------------------------------------------------------------------
export function shouldRetryQuery(failureCount: number, error: unknown): boolean {
  return failureCount < 1 && isApiError(error) && error.status >= 500
}

export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        retry: shouldRetryQuery,
        // 缓存放长：切页签、切模块再回来直接用缓存、不闪骨架。数据变了靠 SSE 事件按 topic 失效，
        // 不走 SSE 的页面自己设 refetchInterval 或更短的 staleTime；窗口重新聚焦时过期的才重取
        staleTime: 120_000,
        gcTime: 30 * 60_000,
      },
      mutations: { retry: false },
    },
  })
}

// ---------------------------------------------------------------------------
// 失效器：同一 topic 2 秒节流——批量写（批量启停节点、发布配置）会在一瞬间推来
// 成百上千条同 topic 事件，不节流就是一场刷新风暴。高频写的源头已在库里掐掉：
// 流量余额不挂通知（迁移 00076），节点心跳不发 nodes.changed（迁移 00110，
// 在线人数、负载这类实时指标由查询自己的 refetchInterval 定时刷新）。
// 首个事件立即失效，窗口内再来的合并成窗口结束时的一次。
// 重连时事件已丢失、id 不能续传，直接失效全部查询（react-query 只重拉活跃的）。
// ---------------------------------------------------------------------------
interface RealtimeInvalidator {
  onEvent(topic: string): void
  onReconnect(): void
  dispose(): void
}

export function createRealtimeInvalidator(
  client: QueryClient,
  options: { throttleMs?: number; setTimer?: typeof setTimeout; clearTimer?: typeof clearTimeout } = {},
): RealtimeInvalidator {
  const throttleMs = options.throttleMs ?? 2000
  const setTimer = options.setTimer ?? setTimeout
  const clearTimer = options.clearTimer ?? clearTimeout
  const windows = new Map<string, { timer: ReturnType<typeof setTimeout>; pending: boolean }>()

  const invalidate = (topic: string) =>
    void client.invalidateQueries({
      predicate: (query) => query.meta?.topics?.some((t) => t === topic) === true,
    })

  function open(topic: string) {
    const timer = setTimer(() => {
      const slot = windows.get(topic)
      windows.delete(topic)
      if (slot?.pending) {
        invalidate(topic)
        open(topic)
      }
    }, throttleMs)
    windows.set(topic, { timer, pending: false })
  }

  return {
    onEvent(topic) {
      const slot = windows.get(topic)
      if (slot) {
        slot.pending = true
        return
      }
      invalidate(topic)
      open(topic)
    },
    onReconnect() {
      void client.invalidateQueries()
    },
    dispose() {
      windows.forEach((w) => clearTimer(w.timer))
      windows.clear()
    },
  }
}
