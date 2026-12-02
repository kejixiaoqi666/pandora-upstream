import { QueryClient } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { z } from 'zod'
import { installSnapshot, resetSnapshotMemory, seedFor } from './snapshot'
import { clearSnapshot, SNAPSHOT_KEY } from './snapshot-clear'

const schema = z.object({ n: z.number() })
const KEY = ['admin', 'dash', 'overview'] as const

function memoryStorage() {
  const data = new Map<string, string>()
  return {
    data,
    getItem: (k: string) => data.get(k) ?? null,
    setItem: (k: string, v: string) => void data.set(k, v),
    removeItem: (k: string) => void data.delete(k),
  }
}

let storage: ReturnType<typeof memoryStorage>

beforeEach(() => {
  vi.useFakeTimers()
  storage = memoryStorage()
  vi.stubGlobal('window', { localStorage: storage })
  resetSnapshotMemory()
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

function saved(items: unknown[]) {
  storage.data.set(SNAPSHOT_KEY, JSON.stringify({ v: 1, items }))
  resetSnapshotMemory()
}

describe('snapshot seed', () => {
  it('seeds a valid, fresh entry as stale data so the query refetches on mount', () => {
    const now = Date.now()
    saved([{ k: JSON.stringify(KEY), d: { n: 7 }, t: now - 1000 }])
    expect(seedFor(KEY, schema)).toEqual({ initialData: { n: 7 }, initialDataUpdatedAt: 0 })
  })

  it('drops entries that no longer match the schema', () => {
    saved([{ k: JSON.stringify(KEY), d: { n: 'x' }, t: Date.now() }])
    expect(seedFor(KEY, schema)).toEqual({})
  })

  it('drops entries older than a day, from the future, or from another version', () => {
    const now = Date.now()
    saved([{ k: JSON.stringify(KEY), d: { n: 1 }, t: now - 25 * 3600_000 }])
    expect(seedFor(KEY, schema)).toEqual({})
    saved([{ k: JSON.stringify(KEY), d: { n: 1 }, t: now + 60_000 }])
    expect(seedFor(KEY, schema)).toEqual({})
    storage.data.set(SNAPSHOT_KEY, JSON.stringify({ v: 2, items: [{ k: JSON.stringify(KEY), d: { n: 1 }, t: now }] }))
    resetSnapshotMemory()
    expect(seedFor(KEY, schema)).toEqual({})
  })

  it('treats broken storage as empty', () => {
    storage.data.set(SNAPSHOT_KEY, '{oops')
    expect(seedFor(KEY, schema)).toEqual({})
  })
})

describe('snapshot save', () => {
  it('writes only queries marked persist, debounced, and never the unmarked ones', async () => {
    const client = new QueryClient()
    const off = installSnapshot(client)
    await client.fetchQuery({ queryKey: KEY, queryFn: () => ({ n: 3 }), meta: { persist: true } })
    await client.fetchQuery({ queryKey: ['admin', 'users', 'list'], queryFn: () => ({ email: 'a@b.c' }) })
    expect(storage.data.has(SNAPSHOT_KEY)).toBe(false)
    vi.advanceTimersByTime(1100)
    const written = JSON.parse(storage.data.get(SNAPSHOT_KEY)!)
    expect(written.items).toHaveLength(1)
    expect(written.items[0].k).toBe(JSON.stringify(KEY))
    expect(written.items[0].d).toEqual({ n: 3 })
    expect(storage.data.get(SNAPSHOT_KEY)).not.toContain('a@b.c')
    off()
  })

  it('does not rewrite a snapshot-seeded entry that has not been refetched yet', async () => {
    saved([{ k: JSON.stringify(KEY), d: { n: 7 }, t: Date.now() - 5000 }])
    const client = new QueryClient()
    const off = installSnapshot(client)
    client.getQueryCache().build(client, { queryKey: KEY, meta: { persist: true } }).setData({ n: 7 }, { updatedAt: 0, manual: true })
    await client.fetchQuery({ queryKey: ['x'], queryFn: () => 1, meta: { persist: true } })
    vi.advanceTimersByTime(1100)
    const written = JSON.parse(storage.data.get(SNAPSHOT_KEY)!)
    const item = written.items.find((i: { k: string }) => i.k === JSON.stringify(KEY))
    expect(item.t).toBeGreaterThan(0)
    off()
  })

  it('clearSnapshot removes the snapshot and cancels a pending save', async () => {
    const client = new QueryClient()
    const off = installSnapshot(client)
    await client.fetchQuery({ queryKey: KEY, queryFn: () => ({ n: 3 }), meta: { persist: true } })
    clearSnapshot()
    vi.advanceTimersByTime(2000)
    expect(storage.data.has(SNAPSHOT_KEY)).toBe(false)
    expect(seedFor(KEY, schema)).toEqual({})
    off()
  })
})
