import { describe, expect, it } from 'vitest'
import { ApiError } from './api-error'
import { errorRef, failureText } from './error-ref'

const err = (status: number, requestId?: string, extra: Partial<ConstructorParameters<typeof ApiError>[0]> = {}) =>
  new ApiError({ status, code: status >= 500 ? 'internal_error' : 'conflict', message: '服务端的话', requestId, ...extra })

describe('error ref', () => {
  it('取 request_id 末尾 8 位：v7 的前 8 位是时间戳、一分钟内都一样', () => {
    // 同一毫秒附近的两个 v7：前缀相同、末尾不同
    expect(errorRef(err(500, '019a7c3e-1f20-7abc-8def-0123456789ab'))).toBe('456789ab')
    expect(errorRef(err(500, '019a7c3e-1f20-7abc-8def-AABBCCDDEEFF'))).toBe('ccddeeff')
  })

  it('认 nginx 的 $request_id（32 位十六进制）', () => {
    expect(errorRef(err(502, '0f1e2d3c4b5a69788796a5b4c3d2e1f0'))).toBe('c3d2e1f0')
  })

  it('没有编号、格式不对、边缘拦截、不是 ApiError：都不给', () => {
    expect(errorRef(err(500))).toBeNull()
    expect(errorRef(err(500, 'edge-1'))).toBeNull()
    expect(errorRef(err(500, '<img src=x onerror=alert(1)>'))).toBeNull()
    expect(errorRef(err(403, '0f1e2d3c4b5a69788796a5b4c3d2e1f0', { intercepted: true }))).toBeNull()
    expect(errorRef(new Error('x'))).toBeNull()
  })

  it('写失败：5xx 带编号，4xx 是业务结论不带，非 ApiError 用兜底话', () => {
    expect(failureText(err(500, '019a7c3e-1f20-7abc-8def-0123456789ab'), '兜底')).toBe('服务端的话（排障编号 456789ab）')
    expect(failureText(err(409, '019a7c3e-1f20-7abc-8def-0123456789ab'), '兜底')).toBe('服务端的话')
    expect(failureText(err(503), '兜底')).toBe('服务端的话')
    expect(failureText(new TypeError('Failed to fetch'), '兜底')).toBe('兜底')
  })
})
