import { describe, expect, it } from 'vitest'
import { createdToast } from './form'
import { autoCode, codeHint } from './plan-code'

// ---------------------------------------------------------------------------
// 套餐代码
// ---------------------------------------------------------------------------
describe('autoCode', () => {
  it('follows the Go code.go rules', () => {
    expect(autoCode('标准版', [])).toBe('standard')
    expect(autoCode('专业 年付', [])).toBe('pro-yearly')
    expect(autoCode('Pro Max!!', [])).toBe('pro-max')
    expect(autoCode('年', [])).toBe('yearly')
    expect(autoCode('!!', [])).toBe('plan')
    expect(autoCode('a', [])).toBe('plan-a')
  })

  it('skips taken codes', () => {
    expect(autoCode('标准', ['standard', 'standard-2'])).toBe('standard-3')
  })

  it('truncates to 32 and trims trailing dashes', () => {
    const long = autoCode('abcdefghijklmnopqrstuvwxyz0123456789--', [])
    expect(long.length).toBeLessThanOrEqual(32)
    expect(long.endsWith('-')).toBe(false)
    expect(autoCode('abcdefghij'.repeat(4) + '-k', [])).toBe('abcdefghijabcdefghijabcdefghijabcdefghij'.slice(0, 32))
  })

  it('previews via codeHint', () => {
    expect(codeHint('  ', [])).toBe('')
    expect(codeHint('标准', [])).toBe('套餐代码将自动生成为 standard')
  })

  it('tells created toasts', () => {
    expect(createdToast(true)).toBe('已创建并上架')
    expect(createdToast(false)).toBe('已保存，还没上架')
  })
})
