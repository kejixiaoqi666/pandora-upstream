import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { createAppRuntime, RuntimeProvider } from '../../../shell/runtime'
import { alternate, belowMethodMinimum, confirmedMethod, methodRows, paymentQuery, usableMethods, type PaymentMethod } from './catalog'
import { PayPanel } from './PayPanel'
import { PayMethodPicker, pickMethod } from './PayMethodPicker'
import { Bill } from '../checkout/Bill'

it('Bill 按钮显示含费实付', () => {
  const html = renderToStaticMarkup(createElement(Bill, {
    copy: { title: '', rows: [], notes: [], verb: '续费', callout: [] },
    pay: { balanceLine: null, sum: { text: '要付 ', strong: '¥20.00' }, needsMethod: true, button: '续费，付 ¥20.00', tooSmall: false },
    methods: { data: [method({ fee: 55, total: 2055 })], isError: false, isPending: false, refetch: () => {} },
    amount: 2000, coupon: null, methodChoice: null, refusal: null, updated: null, busy: false, blocked: null,
    onUseBalance: () => {}, onMethodChoice: () => {}, onRefusalCleared: () => {}, onSubmit: () => {},
  }))
  expect(html.replace(/<[^>]*>/g, '')).toContain('续费，付 ¥20.55')
  expect(html).not.toContain('手续费')
})

// 付不了这笔钱的方式不能被选成缺省（align-pay 审查必修）
function method(over: Partial<PaymentMethod> = {}): PaymentMethod {
  return { provider: 'epay', provider_name: '易支付', method: 'alipay', label: '支付宝', fee_fixed: 0, fee_percent: '0', min_amount: 100, ...over }
}

describe('belowMethodMinimum / usableMethods', () => {
  const m = method({ min_amount: 100 })

  it('应付等于最低额可用，低 1 分不可用', () => {
    expect(belowMethodMinimum(m, 100)).toBe(false)
    expect(belowMethodMinimum(m, 99)).toBe(true)
  })

  it('应付为 0 或未知时不算付不了', () => {
    expect(belowMethodMinimum(m, 0)).toBe(false)
    expect(belowMethodMinimum(m, undefined)).toBe(false)
  })

  it('筛掉付不了的，顺序不变', () => {
    const a = method({ method: 'a', min_amount: 500 })
    const b = method({ method: 'b', min_amount: 100 })
    const c = method({ method: 'c', min_amount: 0 })
    expect(usableMethods([a, b, c], 200).map((x) => x.method)).toEqual(['b', 'c'])
  })
})

describe('pickMethod 带应付', () => {
  const high = method({ method: 'wxpay', label: '微信', min_amount: 1000, total: 1000 })
  const low = method({ method: 'alipay', min_amount: 100, total: 500 })

  it('首次取能付的方式，已选方式失效不静默替换', () => {
    expect(pickMethod([high, low], '', 500)).toBe(low)
    expect(pickMethod([high, low], 'epay:wxpay', 500)).toBeNull()
  })

  it('key 指向付得了的方式时照选', () => {
    expect(pickMethod([high, low], 'epay:wxpay', 1000)).toBe(high)
  })

  it('全部付不了时为 null', () => {
    expect(pickMethod([high, low], '', 50)).toBeNull()
  })

  it('应付未知时不筛', () => {
    expect(pickMethod([high, low], '')).toBe(high)
  })
})

describe('聚合与已确认报价', () => {
  const first = method({ total: 510 })
  const backup = method({ provider: 'second', total: 500 })
  const tron = method({ method: 'usdt.tron', total: 500 })
  const bsc = method({ method: 'usdt.bsc', total: 500 })
  const render = (data: PaymentMethod[], selected: PaymentMethod) => renderToStaticMarkup(createElement(PayMethodPicker, {
    methods: { data, isPending: false, isError: false, refetch: () => {} }, selected, amount: 500, onSelect: () => {},
  }))

  it.each(['alipay', 'wxpay'])('%s 手选非首项后仍选中原报价，失效不回退', (code) => {
    const a = { ...first, method: code }
    const b = { ...backup, method: code, provider_name: '备用' }
    const key = `second:${code}`
    expect(pickMethod([a, b], key, 500)).toBe(b)
    expect(pickMethod([a], key, 500)).toBeNull()
    expect(pickMethod([a, { ...b, total: undefined }], key, 500)).toBeNull()
    const html = render([a, b], b)
    expect(html).toContain('更换通道')
    expect(html).toContain('备用')
    expect(html).toContain('aria-checked="true"')
    expect(html).not.toContain('¥5.10')
    const query = new URLSearchParams(paymentQuery(b))
    expect(confirmedMethod([a, b], query, 500)).toBe(b)
    expect(confirmedMethod([a, { ...b, total: 510 }], query, 500)).toBeUndefined()
  })
  it('缺报价、门槛不够、其他方式与链上网络都不算备用通道', () => {
    const list = [method({ provider: 'missing' }), { ...backup, min_amount: 501 }, first, tron, bsc]
    expect(pickMethod(list, '', 500)).toBe(first)
    expect(render(list, first)).not.toContain('更换通道')
    expect(render([first, backup, tron, { ...tron, provider: 'other' }], tron)).not.toContain('更换通道')
  })
  it('取第一个能付的，备用不跨方式、不合并空代号', () => {
    const a = method({ method: '' })
    const b = method({ method: '', provider: 'other' })
    const list = [method({ provider: 'high', min_amount: 501 }), first, backup, a, b]
    expect(methodRows(list, 500)).toEqual([first, a, b])
    expect(alternate(list, first, 500)).toBe(backup)
    expect(alternate(list, backup, 500)).toBe(first)
    expect(alternate(list, a, 500)).toBeUndefined()
  })
  it('单链也不能默认选，付款页重排不换价、换链或换渠道', () => {
    expect(pickMethod([tron], '', 500)).toBeNull()
    expect(pickMethod([tron, first], '', 500)).toBe(first)
    expect(alternate([tron, bsc], tron, 500)).toBeUndefined()
    const q = new URLSearchParams(paymentQuery(tron))
    expect(confirmedMethod([bsc, tron], q, 500)).toBe(tron)
    expect(confirmedMethod([bsc], q, 500)).toBeUndefined()
    expect(confirmedMethod([{ ...tron, total: 501 }], q, 500)).toBeUndefined()
    q.delete('expected_total')
    expect(confirmedMethod([tron], q, 500)).toBeUndefined()
  })
})

describe('PayPanel：链上 USDT 的转账手续费提醒', () => {
  // 静态渲染只出第一帧：effect 不跑，不发请求
  const panel = (m: PaymentMethod) =>
    renderToStaticMarkup(
      createElement(RuntimeProvider, {
        runtime: createAppRuntime('customer', { restoreSession: false }),
        children: createElement(PayPanel, { orderId: 'o1', amount: 2000, method: m, returnUrl: 'https://example.test/', onPaid: () => {} }),
      }),
    )

  it('选 USDT 付时，一打开付款面板就写明到账数量要填够、提现手续费另付', () => {
    const html = panel(method({ method: 'usdt.tron', label: 'USDT（TRC20）' }))
    expect(html).toContain('到账数量')
    expect(html).toContain('手续费另付')
  })

  it('支付宝等别的方式没有这条', () => {
    expect(panel(method())).not.toContain('到账数量')
  })
})
