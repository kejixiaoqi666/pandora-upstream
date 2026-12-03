import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { SNAPSHOT_KEY } from '../core/snapshot-clear'
import { sessionHintKey } from '../core/token'
import { createAppRuntime } from './runtime'

// 后台首屏快照（仪表盘汇总数字）存在 localStorage：退出、别的标签页退出、会话被拒、换账号时都要删掉。
// 这里验的是运行时的接线（令牌清空 / 会话 signed-out → clearSnapshot），快照自身的读写在 core/snapshot.test.ts。

const SNAPSHOT = JSON.stringify({ v: 1, items: [{ k: '["admin","dash","overview"]', d: { n: 1 }, t: Date.now() }] })

function memoryStorage() {
  const data = new Map<string, string>()
  return {
    data,
    getItem: (k: string) => data.get(k) ?? null,
    setItem: (k: string, v: string) => void data.set(k, v),
    removeItem: (k: string) => void data.delete(k),
  }
}

/** 同名频道互相收得到、自己收不到（BroadcastChannel 的语义），同步投递 */
class FakeChannel {
  static open: FakeChannel[] = []
  private listeners: Array<(event: MessageEvent) => void> = []
  constructor(readonly name: string) {
    FakeChannel.open.push(this)
  }
  postMessage(data: unknown) {
    for (const peer of FakeChannel.open) {
      if (peer !== this && peer.name === this.name) peer.listeners.forEach((fn) => fn({ data } as MessageEvent))
    }
  }
  addEventListener(_type: 'message', fn: (event: MessageEvent) => void) {
    this.listeners.push(fn)
  }
}

let storage: ReturnType<typeof memoryStorage>

beforeEach(() => {
  storage = memoryStorage()
  FakeChannel.open = []
  vi.stubGlobal('window', { localStorage: storage, addEventListener: () => {}, removeEventListener: () => {} })
  vi.stubGlobal('BroadcastChannel', FakeChannel)
  // api 客户端按入口页地址解析相对路径
  vi.stubGlobal('document', { baseURI: 'https://panel.example.com/admin/' })
})

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('后台首屏快照随登录状态删除', () => {
  it('退出登录时删除；换一个账号登录后也不会再出现', () => {
    const runtime = createAppRuntime('admin')
    runtime.tokens.set('token-a')
    storage.setItem(SNAPSHOT_KEY, SNAPSHOT)
    runtime.tokens.clear()
    expect(storage.data.has(SNAPSHOT_KEY)).toBe(false)
    runtime.tokens.set('token-b')
    expect(storage.data.has(SNAPSHOT_KEY)).toBe(false)
  })

  it('别的标签页退出时，本页的令牌与快照一起清掉', () => {
    const here = createAppRuntime('admin')
    const other = createAppRuntime('admin')
    here.tokens.set('token-here')
    other.tokens.set('token-other')
    storage.setItem(SNAPSHOT_KEY, SNAPSHOT)
    // 另一页退出时先删了一次；本页此刻还登录着，假设它又把快照写了回去
    other.tokens.clear()
    expect(here.tokens.get()).toBeNull()
    expect(here.session.get()).toBe('signed-out')
    expect(storage.data.has(SNAPSHOT_KEY)).toBe(false)
  })

  it('开机恢复会话被服务端拒绝（会话已吊销或过期）时删除', async () => {
    storage.setItem(sessionHintKey('admin'), '1')
    storage.setItem(SNAPSHOT_KEY, SNAPSHOT)
    const rejected = () =>
      Promise.resolve(new Response(JSON.stringify({ error: { code: 'unauthorized', message: '登录已失效', retryable: false } }), { status: 401, headers: { 'Content-Type': 'application/json' } }))
    vi.stubGlobal('fetch', vi.fn(rejected))
    const runtime = createAppRuntime('admin')
    // 还在恢复时不删：恢复成功的话这份数字正是首屏要用的
    expect(runtime.session.get()).toBe('unknown')
    expect(storage.data.has(SNAPSHOT_KEY)).toBe(true)
    await vi.waitFor(() => expect(runtime.session.get()).toBe('signed-out'))
    expect(storage.data.has(SNAPSHOT_KEY)).toBe(false)
  })

  it('开机时本来就没登录（没有登录标志）也删掉上次留下的', () => {
    storage.setItem(SNAPSHOT_KEY, SNAPSHOT)
    createAppRuntime('admin')
    expect(storage.data.has(SNAPSHOT_KEY)).toBe(false)
  })

  it('用户端不存也不删这份快照', () => {
    const runtime = createAppRuntime('customer')
    runtime.tokens.set('token-user')
    storage.setItem(SNAPSHOT_KEY, SNAPSHOT)
    runtime.tokens.clear()
    expect(storage.data.has(SNAPSHOT_KEY)).toBe(true)
  })
})
