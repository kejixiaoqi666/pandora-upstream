import { describe, expect, it } from 'vitest'
import { ApiError } from '../core/api-error'
import { batchSummary, createBatchKeys, runBatch, sumMinor } from './batch'

type Row = { id: string; email: string }
const rows: Row[] = [
  { id: 'a', email: 'a@x.test' },
  { id: 'b', email: 'b@x.test' },
  { id: 'c', email: 'c@x.test' },
]

describe('runBatch', () => {
  it('runs every row in order, serially, and reports per-row results', async () => {
    const seen: string[] = []
    let inFlight = 0
    let maxInFlight = 0
    const res = await runBatch(rows, {
      id: (r) => r.id,
      label: (r) => r.email,
      run: async (r) => {
        inFlight += 1
        maxInFlight = Math.max(maxInFlight, inFlight)
        await Promise.resolve()
        seen.push(r.id)
        inFlight -= 1
      },
    })
    // 串行：任一时刻只有一条在跑;顺序就是传入顺序
    expect(maxInFlight).toBe(1)
    expect(seen).toEqual(['a', 'b', 'c'])
    expect(res.ok).toEqual(['a', 'b', 'c'])
    expect(res.failed).toEqual([])
  })

  it('keeps going after one row fails and returns the failures with their ids and reasons', async () => {
    const res = await runBatch(rows, {
      id: (r) => r.id,
      label: (r) => r.email,
      run: async (r) => {
        if (r.id === 'b') throw new ApiError({ status: 409, code: 'conflict', message: '这笔提现已经处理过了', fields: {} })
      },
    })
    // 第 2 条失败不挡住第 3 条
    expect(res.ok).toEqual(['a', 'c'])
    expect(res.failed).toEqual([{ id: 'b', label: 'b@x.test', message: '这笔提现已经处理过了' }])
  })

  it('reports progress once per row, completed counting up to total', async () => {
    const steps: Array<[number, number]> = []
    await runBatch(rows, {
      id: (r) => r.id,
      label: (r) => r.email,
      run: async () => {},
      onProgress: (done, total) => steps.push([done, total]),
    })
    expect(steps).toEqual([
      [1, 3],
      [2, 3],
      [3, 3],
    ])
  })
})

describe('batchSummary', () => {
  it('says only the success count when nothing failed', () => {
    expect(batchSummary('通过', { ok: ['a', 'b'], failed: [] })).toEqual({ text: '通过成功 2 条', tone: 'ok' })
  })

  it('adds the failure count and turns danger when some failed', () => {
    expect(batchSummary('通过', { ok: ['a'], failed: [{ id: 'b', label: 'b', message: 'x' }] })).toEqual({
      text: '通过成功 1 条，失败 1 条',
      tone: 'danger',
    })
  })
})

describe('createBatchKeys', () => {
  it('gives the same id the same key across calls, so a retry reuses the idempotency key', () => {
    let n = 0
    const keys = createBatchKeys(() => `key-${++n}`)
    const first = keys.keyFor('x')
    expect(keys.keyFor('x')).toBe(first)
    // 另一个 id 拿到不同的键
    expect(keys.keyFor('y')).not.toBe(first)
  })

  it('clear() drops the key so the next run starts a new intent', () => {
    let n = 0
    const keys = createBatchKeys(() => `key-${++n}`)
    const first = keys.keyFor('x')
    keys.clear('x')
    expect(keys.keyFor('x')).not.toBe(first)
  })
})

describe('sumMinor', () => {
  it('sums integer minor units without floating point drift', () => {
    expect(sumMinor([1000, 2050, 999])).toBe(4049)
    expect(sumMinor([])).toBe(0)
  })
})
