import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { NavCount, navCount } from './shell-common'

describe('导航角标（三套外框共用）', () => {
  it('订单数待支付、消息数未读，其余页没有', () => {
    expect(navCount('orders', 3, 7)).toBe(3)
    expect(navCount('messages', 3, 7)).toBe(7)
    expect(navCount('orders', null, 7)).toBeNull()
    for (const key of ['subs', 'plans', 'wallet', 'help'] as const) expect(navCount(key, 3, 7)).toBeNull()
  })

  it('没有或为 0 不画，超过 99 写 99+，数字对读屏隐藏', () => {
    expect(renderToStaticMarkup(<NavCount count={null} className="c" />)).toBe('')
    expect(renderToStaticMarkup(<NavCount count={0} className="c" />)).toBe('')
    expect(renderToStaticMarkup(<NavCount count={5} className="c" />)).toBe('<span class="c" aria-hidden="true">5</span>')
    expect(renderToStaticMarkup(<NavCount count={99} className="c" />)).toContain('>99<')
    expect(renderToStaticMarkup(<NavCount count={120} className="c" />)).toContain('>99+<')
  })
})
