import { describe, expect, it } from 'vitest'
import { drawerOf, ticketQuery } from './drawer'

describe('工单里的抽屉地址', () => {
  const q = (s: string) => new URLSearchParams(s)

  it('没有 u / o 就是没开', () => {
    expect(drawerOf(q('f=todo&q=abc'))).toBeNull()
    expect(drawerOf(q('o='))).toBeNull()
  })

  it('u 开用户抽屉，不认识的页签按资料', () => {
    expect(drawerOf(q('u=orders'))).toEqual({ kind: 'user', tab: 'orders' })
    expect(drawerOf(q('u='))).toEqual({ kind: 'user', tab: 'profile' })
    expect(drawerOf(q('u=nope'))).toEqual({ kind: 'user', tab: 'profile' })
  })

  it('o 开订单抽屉；u 与 o 同时在时 u 优先', () => {
    expect(drawerOf(q('o=ord-1'))).toEqual({ kind: 'order', id: 'ord-1' })
    expect(drawerOf(q('u=sub&o=ord-1'))).toEqual({ kind: 'user', tab: 'sub' })
  })

  it('写回地址保留筛选与搜索，关上时去掉 u / o', () => {
    expect(ticketQuery({ f: 'todo', q: 'x' }, { kind: 'user', tab: 'profile' })).toEqual({ f: 'todo', q: 'x', u: 'profile', o: undefined })
    expect(ticketQuery({ q: '' }, { kind: 'order', id: 'ord-1' })).toEqual({ f: undefined, q: undefined, u: undefined, o: 'ord-1' })
    expect(ticketQuery({ f: 'todo' }, null)).toEqual({ f: 'todo', q: undefined, u: undefined, o: undefined })
  })

  it('读写往返', () => {
    for (const d of [{ kind: 'user', tab: 'risk' } as const, { kind: 'order', id: 'o-9' } as const, null]) {
      const params = new URLSearchParams()
      for (const [k, v] of Object.entries(ticketQuery({}, d))) if (v !== undefined) params.set(k, v)
      expect(drawerOf(params)).toEqual(d)
    }
  })
})
