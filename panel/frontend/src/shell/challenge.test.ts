import { describe, expect, it, vi } from 'vitest'
import { createChallengeController } from './challenge'

describe('挑战控制器', () => {
  it('并发的请求共用同一次弹框，resolve 后都拿到结果', async () => {
    const c = createChallengeController()
    const notify = vi.fn()
    c.subscribe(notify)
    const a = c.request()
    const b = c.request()
    expect(a).toBe(b)
    expect(c.isPending()).toBe(true)
    c.resolve(true)
    await expect(a).resolves.toBe(true)
    expect(c.isPending()).toBe(false)
    expect(notify).toHaveBeenCalledTimes(2)
  })

  it('取消得到 false，之后能再发起新的一次', async () => {
    const c = createChallengeController()
    const first = c.request()
    c.resolve(false)
    await expect(first).resolves.toBe(false)
    const second = c.request()
    expect(second).not.toBe(first)
    c.resolve(true)
    await expect(second).resolves.toBe(true)
  })
})
