import { describe, expect, it } from 'vitest'
import { offsetAfterLimitChange, offsetOfPage, pageCount, pageOf, parsePage } from './pager-logic'

describe('pager-logic', () => {
  it('页数至少 1，向上取整', () => {
    expect(pageCount(0, 25)).toBe(1)
    expect(pageCount(25, 25)).toBe(1)
    expect(pageCount(26, 25)).toBe(2)
    expect(pageCount(4410, 25)).toBe(177)
  })

  it('页码与偏移互转', () => {
    expect(pageOf(0, 25)).toBe(1)
    expect(pageOf(24, 25)).toBe(1)
    expect(pageOf(25, 25)).toBe(2)
    expect(offsetOfPage(1, 25)).toBe(0)
    expect(offsetOfPage(177, 25)).toBe(4400)
    // 页码小于 1 按第 1 页
    expect(offsetOfPage(0, 25)).toBe(0)
    expect(offsetOfPage(-3, 25)).toBe(0)
  })

  it('页码输入：正整数照收，越界收到两端，其余不收', () => {
    expect(parsePage('7', 177)).toBe(7)
    expect(parsePage(' 12 ', 177)).toBe(12)
    expect(parsePage('999', 177)).toBe(177)
    expect(parsePage('0', 177)).toBe(1)
    expect(parsePage('007', 177)).toBe(7)
    for (const bad of ['', '  ', '-1', '+3', '1.5', '1e3', 'abc', '١٢', '1234567890']) expect(parsePage(bad, 177)).toBeNull()
  })

  it('改每页条数后仍落在含原首行的那一页', () => {
    // 原来每页 25，在第 3 页（偏移 50）；改成 100 → 第 1 页
    expect(offsetAfterLimitChange(50, 100)).toBe(0)
    // 原来每页 25，在第 9 页（偏移 200）；改成 50 → 第 5 页（偏移 200）
    expect(offsetAfterLimitChange(200, 50)).toBe(200)
    // 原来每页 100，在第 2 页（偏移 100）；改成 25 → 第 5 页（偏移 100）
    expect(offsetAfterLimitChange(100, 25)).toBe(100)
    // 偏移不是新条数的整数倍时向下取整
    expect(offsetAfterLimitChange(75, 50)).toBe(50)
  })
})
