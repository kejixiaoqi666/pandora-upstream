import { describe, expect, it } from 'vitest'
import { requestCorrelation } from './request-correlation'

describe('请求编号展示', () => {
  it('列表和悬停不露全号，展开详情保留完整编号', () => {
    const id = '018F1234-5678-7ABC-8DEF-0123456789AB'
    const view = requestCorrelation(id)
    expect(view.short).toBe('请求 …456789ab')
    expect(view.title).not.toContain(id)
    expect(view.title).toContain('不代表同一次请求')
    expect(view.detail).toBe(`请求编号 ${id}`)
  })

  it('两个不同请求可以有相同的末八位', () => {
    const a = requestCorrelation('018f1234-5678-7abc-8def-0123456789ab')
    const b = requestCorrelation('029f4321-8765-7abc-8def-fedc456789ab')
    expect(a.short).toBe(b.short)
    expect(a.detail).not.toBe(b.detail)
  })

  it('没有编号不表示历史记录或匹配结果', () => {
    const view = requestCorrelation(null)
    expect(view.short).toBe('无请求编号')
    expect(view.detail).toBe('未记录请求编号，不能按请求关联')
    expect(view.title).not.toContain('历史')
  })

  it.each(['', '   ', 'not-a-request-id', '018f123456787abc8def0123456789ab', '018f1234-5678-7abc-8def-0123456789a!'])('不把无效或边缘排障编号当业务编号：%j', (id) => {
    const view = requestCorrelation(id)
    expect(view.short).toBe('请求编号不可用')
    expect(view.detail).toContain('不能按请求关联')
  })
})
