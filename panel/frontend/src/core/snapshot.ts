import type { QueryClient, QueryKey } from '@tanstack/react-query'
import type { ZodType } from 'zod'
import { onSnapshotClear, SNAPSHOT_KEY } from './snapshot-clear'

// ---------------------------------------------------------------------------
// 后台首屏数据快照：把声明了 meta.persist 的查询结果存一份到 localStorage，
// 下次冷启动（刷新、重开标签页）先用上次的数字画出来，再由查询静默重取覆盖。
// 只存仪表盘汇总类数据（计数、金额、趋势），不含令牌、口令、邮箱明文等；退出登录与会话失效时整份删除。
// 读出来的数据必须再过一遍该查询自己的 zod schema（seedFor），形状变了（发版后）就丢掉，不会喂给页面一份旧形状。
// ---------------------------------------------------------------------------
const VERSION = 1
// 超过一天的不用：数字太旧，反而误导
const MAX_AGE_MS = 24 * 3600_000
// 整份上限，防止哪天有人把大列表标成 persist 把存储撑满
const MAX_CHARS = 200_000
const SAVE_DELAY_MS = 1000

interface Item {
  /** 查询键的 JSON */
  k: string
  d: unknown
  /** 这份数据的取回时间 */
  t: number
}

let memory: Map<string, Item> | null = null
let timer: ReturnType<typeof setTimeout> | undefined

function store(): Storage | null {
  try {
    return window.localStorage
  } catch {
    return null
  }
}

function load(now: number): Map<string, Item> {
  if (memory) return memory
  memory = new Map()
  try {
    const parsed: unknown = JSON.parse(store()?.getItem(SNAPSHOT_KEY) ?? 'null')
    if (parsed && typeof parsed === 'object' && (parsed as { v?: unknown }).v === VERSION && Array.isArray((parsed as { items?: unknown }).items)) {
      for (const raw of (parsed as { items: unknown[] }).items) {
        const it = raw as Partial<Item> | null
        if (it && typeof it.k === 'string' && typeof it.t === 'number' && now - it.t < MAX_AGE_MS && it.t <= now) {
          memory.set(it.k, { k: it.k, d: it.d, t: it.t })
        }
      }
    }
  } catch {
    // 坏了的快照当没有
  }
  return memory
}

/**
 * 给 useQuery 的 initialData / initialDataUpdatedAt：有未过期且通过 schema 的快照就带上，否则什么都不带。
 */
export function seedFor<T>(queryKey: QueryKey, schema: ZodType<T>, now: number = Date.now()): { initialData?: T; initialDataUpdatedAt?: number } {
  const item = load(now).get(JSON.stringify(queryKey))
  if (!item) return {}
  const parsed = schema.safeParse(item.d)
  // updatedAt 记 0（算「很旧」）：先显示，查询挂载时立刻静默重取；重取成功后走正常的缓存时效
  return parsed.success ? { initialData: parsed.data, initialDataUpdatedAt: 0 } : {}
}

function flush(queryClient: QueryClient): void {
  const map = load(Date.now())
  for (const q of queryClient.getQueryCache().findAll()) {
    if (q.meta?.persist !== true || q.state.status !== 'success' || q.state.data === undefined || q.state.dataUpdatedAt === 0) continue
    const k = JSON.stringify(q.queryKey)
    map.set(k, { k, d: q.state.data, t: q.state.dataUpdatedAt })
  }
  const text = JSON.stringify({ v: VERSION, items: [...map.values()] })
  if (text.length > MAX_CHARS) return
  try {
    store()?.setItem(SNAPSHOT_KEY, text)
  } catch {
    // 配额满或存储被禁：不存就是了
  }
}

// 删除（snapshot-clear.ts 的 clearSnapshot，主包里有）时：取消还没落盘的保存、丢掉内存副本，免得删完又被写回去
onSnapshotClear(() => {
  clearTimeout(timer)
  timer = undefined
  memory = new Map()
})

/** 订阅查询缓存：声明了 persist 的查询成功后，隔 1 秒合并落盘一次。返回取消订阅 */
export function installSnapshot(queryClient: QueryClient): () => void {
  const off = queryClient.getQueryCache().subscribe((event) => {
    if (event.type !== 'updated' || event.action.type !== 'success' || event.query.meta?.persist !== true) return
    clearTimeout(timer)
    timer = setTimeout(() => flush(queryClient), SAVE_DELAY_MS)
  })
  return () => {
    off()
    clearTimeout(timer)
  }
}

/** 仅测试用：丢掉内存里的副本，让下一次读取重新读存储 */
export function resetSnapshotMemory(): void {
  memory = null
}
