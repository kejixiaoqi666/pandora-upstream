import { newIdempotencyKey } from '../core/api'
import { failureText } from '../core/error-ref'

// ---------------------------------------------------------------------------
// 批量处理动钱、动机器的操作（审核提现、标记打款、处理待处理到账）。
// 和 screens/users/row-actions.ts 的 runBulk 分工不同：runBulk 是并发、按条数汇总、给轻量操作用；
// 这里必须串行（逐条调现成的单条接口，一次动一笔钱,进度看得见),并且带两样东西:
//   1. 结果带每条的 id,好把失败的留在勾选里一键重试;
//   2. 有幂等 scope 的接口(标记打款、待处理到账)用可持久化的幂等键:同一条重发(断网重试、
//      关掉页面后再处理)用同一把键,后端回放 2xx,不会重复入账。审核(review)后端没有幂等 scope,
//      靠状态机防重(已通过的再通过会报错),这里就不发键。
// ---------------------------------------------------------------------------

/** 一批的结果:成功的 id 列表、失败的每条带原因 */
export interface BatchResult {
  ok: string[]
  failed: Array<{ id: string; label: string; message: string }>
}

export interface RunBatchOptions<T> {
  /** 取这条的稳定 id(= 资源 id):幂等键按它存,失败重选也按它 */
  id: (row: T) => string
  /** 失败时显示给管理员的名字(邮箱、单号) */
  label: (row: T) => string
  /** 调现成的单条接口;抛错即算这条失败 */
  run: (row: T) => Promise<void>
  /** 把错误转成一句中文;默认走 failureText */
  describe?: (error: unknown) => string
  /** 每处理完一条(不论成败)回调一次,completed 从 1 到 total */
  onProgress?: (completed: number, total: number) => void
}

/** 串行逐条处理:一条失败不影响后面的,全部跑完再返回汇总 */
export async function runBatch<T>(rows: readonly T[], opts: RunBatchOptions<T>): Promise<BatchResult> {
  const describe = opts.describe ?? ((e: unknown) => failureText(e, '处理失败'))
  const res: BatchResult = { ok: [], failed: [] }
  let completed = 0
  for (const row of rows) {
    try {
      await opts.run(row)
      res.ok.push(opts.id(row))
    } catch (error) {
      res.failed.push({ id: opts.id(row), label: opts.label(row), message: describe(error) })
    }
    opts.onProgress?.(++completed, rows.length)
  }
  return res
}

/** 结果汇总文案:成功 N 条[,失败 M 条] */
export function batchSummary(verb: string, res: BatchResult): { text: string; tone: 'ok' | 'danger' } {
  const parts = [`${verb}成功 ${res.ok.length} 条`]
  if (res.failed.length > 0) parts.push(`失败 ${res.failed.length} 条`)
  return { text: parts.join('，'), tone: res.failed.length > 0 ? 'danger' : 'ok' }
}

// ---------------------------------------------------------------------------
// 按资源 id 记的幂等键(内存里,和单条流程的 useIntentKey 同一套做法)。
// 同一条在本次会话里重发(批量里连发、断网重试、「重试失败的」)拿到同一把键:
// 后端对带幂等 scope 的接口(提现打款、待处理到账)回放 2xx,不重复出账 / 入账;成功后 clear。
// 键只在内存里,不落盘(也就不进浏览器存储、不受 XSS 外带影响)。关掉页面再重开不保留键,
// 但那时「不重复处理」由后端保证:提现、待处理到账都有状态机,已处理的再处理会被拒(409「已经处理过了」),不靠前端的键。
// ---------------------------------------------------------------------------

export interface BatchKeys {
  keyFor: (id: string) => string
  clear: (id: string) => void
}

export function createBatchKeys(generate: () => string = newIdempotencyKey): BatchKeys {
  const map = new Map<string, string>()
  return {
    keyFor(id) {
      let key = map.get(id)
      if (key === undefined) {
        key = generate()
        map.set(id, key)
      }
      return key
    },
    clear(id) {
      map.delete(id)
    },
  }
}

/** 整数分求和(金额用分存,不走浮点) */
export function sumMinor(amounts: readonly number[]): number {
  return amounts.reduce((a, b) => a + b, 0)
}
