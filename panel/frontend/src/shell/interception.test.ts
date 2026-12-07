import { describe, expect, it } from 'vitest'
import { ApiError } from '../core/api-error'
import { createInterceptionController } from './interception'

const intercepted = () =>
  new ApiError({ status: 403, code: 'forbidden', message: '请求失败（HTTP 403）', intercepted: true })
const business = () => new ApiError({ status: 403, code: 'forbidden', message: '没有这个权限' })

describe('interception controller', () => {
  it('starts clear and flips on an intercepted error', () => {
    const c = createInterceptionController()
    expect(c.isBlocked()).toBe(false)
    c.report(intercepted())
    expect(c.isBlocked()).toBe(true)
  })

  it('keeps the Ray ID of the first interception and drops it on clear', () => {
    const c = createInterceptionController()
    expect(c.ray()).toBeUndefined()
    c.report(new ApiError({ status: 403, code: 'forbidden', message: 'x', intercepted: true, edgeRay: '8a1b2c3d4e5f6a7b' }))
    c.report(new ApiError({ status: 403, code: 'forbidden', message: 'x', intercepted: true, edgeRay: 'ffffffffffffffff' }))
    expect(c.ray()).toBe('8a1b2c3d4e5f6a7b')
    c.clear()
    expect(c.ray()).toBeUndefined()
  })

  it('ignores ordinary business errors', () => {
    const c = createInterceptionController()
    c.report(business())
    c.report(new ApiError({ status: 422, code: 'validation_failed', message: '字段不合法' }))
    expect(c.isBlocked()).toBe(false)
  })

  it('notifies subscribers once per transition, not once per request', () => {
    const c = createInterceptionController()
    let calls = 0
    const off = c.subscribe(() => {
      calls++
    })
    c.report(intercepted())
    c.report(intercepted())
    c.report(intercepted())
    expect(calls).toBe(1)
    c.clear()
    expect(calls).toBe(2)
    c.clear()
    expect(calls).toBe(2)
    off()
    c.report(intercepted())
    expect(calls).toBe(2)
  })

  it('can be cleared and then re-armed (user came back from a refresh that was still blocked)', () => {
    const c = createInterceptionController()
    c.report(intercepted())
    c.clear()
    expect(c.isBlocked()).toBe(false)
    c.report(intercepted())
    expect(c.isBlocked()).toBe(true)
  })
})
