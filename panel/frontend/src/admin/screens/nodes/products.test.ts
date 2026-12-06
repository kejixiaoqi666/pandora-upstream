import { describe, expect, it } from 'vitest'
import { createProductBody, emptyProductForm, filterProducts, patchProductBody, productFormErrors, productFormFrom, productPriceChips, productState, sellableNodes, trafficText, type Product } from './products'

function product(over: Partial<Product> = {}): Product {
  return {
    id: 'p1', plan_id: 'plan1', node_id: 'n1', node_name: '日本专线', node_live: true, name: '日本专线', description: '独享', status: 'active',
    allow_new_purchase: true, allow_renewal: true, sort_order: 0, row_version: 3, created_at: '2026-11-05T00:00:00Z', traffic_bytes: 300 * 1024 ** 3,
    prices: [
      { id: 'a', interval: 'month', interval_count: 1, amount: 1000, status: 'active' },
      { id: 'b', interval: 'month', interval_count: 3, amount: 2700, status: 'active' },
      { id: 'c', interval: 'month', interval_count: 3, amount: 3000, status: 'archived' },
    ],
    ...over,
  }
}

describe('productFormErrors', () => {
  const ok = () => ({ ...emptyProductForm(), nodeId: 'n1', name: '专线', tiers: { 'month:1': '10', 'month:3': '', 'month:6': '', 'year:1': '', 'year:2': '', 'year:3': '' } })
  it('合法', () => expect(productFormErrors(ok(), true)).toEqual({}))
  it('创建要选节点，编辑不用', () => {
    const f = { ...ok(), nodeId: '' }
    expect(productFormErrors(f, true).node_id).toBeTruthy()
    expect(productFormErrors(f, false).node_id).toBeUndefined()
  })
  it('名称不能空', () => expect(productFormErrors({ ...ok(), name: '  ' }, true).name).toBeTruthy())
  it('至少开一档价格', () => expect(productFormErrors({ ...ok(), tiers: emptyProductForm().tiers }, true).prices).toBeTruthy())
  it('价格要大于 0 且最多两位小数', () => {
    expect(productFormErrors({ ...ok(), tiers: { ...ok().tiers, 'month:1': '0' } }, true)['price_month:1']).toBeTruthy()
    expect(productFormErrors({ ...ok(), tiers: { ...ok().tiers, 'month:1': '1.234' } }, true)['price_month:1']).toBeTruthy()
    expect(productFormErrors({ ...ok(), tiers: { ...ok().tiers, 'month:1': 'abc' } }, true)['price_month:1']).toBeTruthy()
  })
  it('排序要是整数', () => expect(productFormErrors({ ...ok(), sortOrder: '1.5' }, true).sort_order).toBeTruthy())
  it('每月流量：0 是不限，1 到 102400 GB 的整数，超出、小数、负数都不行', () => {
    for (const ok2 of ['0', '1', '100', '102400']) expect(productFormErrors({ ...ok(), trafficGb: ok2 }, true).traffic_bytes).toBeUndefined()
    for (const bad of ['102401', '1.5', '-1', '', 'abc']) expect(productFormErrors({ ...ok(), trafficGb: bad }, true).traffic_bytes).toBeTruthy()
  })
})

describe('productFormFrom / body', () => {
  it('新建缺省每月 100 GB', () => expect(emptyProductForm().trafficGb).toBe('100'))
  it('流量回填：字节换成 GB，不限回填 0', () => {
    expect(productFormFrom(product()).trafficGb).toBe('300')
    expect(productFormFrom(product({ traffic_bytes: null })).trafficGb).toBe('0')
  })
  it('流量的请求体是字节，0 照发（后端按不限处理）', () => {
    expect(createProductBody({ ...productFormFrom(product()), trafficGb: '250' }).traffic_bytes).toBe(250 * 1024 ** 3)
    expect(patchProductBody({ ...productFormFrom(product()), trafficGb: '0' }, 3).traffic_bytes).toBe(0)
  })
  it('只取在售档，归档的不带', () => {
    const f = productFormFrom(product())
    expect(f.tiers['month:1']).toBe('10')
    expect(f.tiers['month:3']).toBe('27')
    expect(f.tiers['year:1']).toBe('')
  })
  it('创建与修改的请求体：价格是分，空档不发', () => {
    const f = productFormFrom(product())
    expect(createProductBody(f, 'plan1').prices).toEqual([
      { interval: 'month', interval_count: 1, amount: 1000 },
      { interval: 'month', interval_count: 3, amount: 2700 },
    ])
    const patch = patchProductBody(f, 3)
    expect(patch.row_version).toBe(3)
    expect(patch.prices).toHaveLength(2)
  })
})

describe('trafficText', () => {
  it('按显示规范写字节，不限另说', () => {
    expect(trafficText(100 * 1024 ** 3)).toBe('每月 100 GB')
    expect(trafficText(2 * 1024 ** 4)).toBe('每月 2.00 TB')
    expect(trafficText(null)).toBe('流量不限')
  })
})

describe('productPriceChips / productState', () => {
  it('在售档按月季半年年的顺序', () => expect(productPriceChips(product())).toEqual(['月付 ¥10.00', '季付 ¥27.00']))
  it('没有在售档写未定价', () => expect(productPriceChips({ prices: [] })).toEqual(['未定价']))
  it('状态', () => {
    // 正常在售不写标签，只标例外
    expect(productState(product())).toBeNull()
    expect(productState(product({ status: 'archived' }))?.label).toBe('已下架')
    expect(productState(product({ node_live: false }))?.label).toBe('节点不可售')
    expect(productState(product({ allow_new_purchase: false }))?.label).toBe('暂停新购')
    expect(productState(product({ allow_renewal: false }))?.label).toBe('暂停续费')
    expect(productState(product({ allow_new_purchase: false, allow_renewal: false }))?.label).toBe('停售')
  })
})

describe('filterProducts', () => {
  const list = [product({ id: 'a', name: '日本专线', node_name: '东京 01' }), product({ id: 'b', name: 'HK IPLC', node_name: '香港 02', status: 'archived' })]
  const ids = (f: { q: string; status: string }) => filterProducts(list, f).map((p) => p.id)
  it('「在用」藏掉已下架的，「全部」都留', () => {
    expect(ids({ q: '', status: 'inuse' })).toEqual(['a'])
    // 从套餐筛选带过来的 draft / active 也按「在用」算，不会筛成空表
    expect(ids({ q: '', status: 'draft' })).toEqual(['a'])
    expect(ids({ q: '', status: 'all' })).toEqual(['a', 'b'])
  })
  it('搜商品名与节点名，不分大小写', () => {
    expect(ids({ q: '东京', status: 'all' })).toEqual(['a'])
    expect(ids({ q: 'iplc', status: 'all' })).toEqual(['b'])
    expect(ids({ q: '  ', status: 'all' })).toEqual(['a', 'b'])
  })
})

describe('sellableNodes', () => {
  it('在售商品占着的节点和退役节点不给选，下架的商品不占', () => {
    const nodes = [
      { id: 'n1', serving_status: 'active', allow_standalone_sale: true },
      { id: 'n2', serving_status: 'active', allow_standalone_sale: true },
      { id: 'n3', serving_status: 'retired', allow_standalone_sale: true },
      { id: 'n4', serving_status: 'active', allow_standalone_sale: true },
    ]
    const products = [product({ node_id: 'n1' }), product({ id: 'p2', node_id: 'n4', status: 'archived' })]
    expect(sellableNodes(nodes, products, 'plan1').map((n) => n.id)).toEqual(['n2', 'n4'])
  })
  it('只按同一范围算占用：套餐里在售不挡不挂套餐的上架，反过来也一样', () => {
    const nodes = [
      { id: 'n1', serving_status: 'active', allow_standalone_sale: true },
      { id: 'n2', serving_status: 'active', allow_standalone_sale: true },
    ]
    const products = [product({ node_id: 'n1' }), product({ id: 'p2', node_id: 'n2', plan_id: null })]
    expect(sellableNodes(nodes, products).map((n) => n.id)).toEqual(['n1'])
    expect(sellableNodes(nodes, products, 'plan1').map((n) => n.id)).toEqual(['n2'])
    expect(sellableNodes(nodes, products, 'plan2').map((n) => n.id)).toEqual(['n1', 'n2'])
  })
})

describe('createProductBody 范围', () => {
  it('不给套餐就不带 plan_id（不挂套餐的商品）', () => {
    const f = productFormFrom(product())
    expect(createProductBody(f)).not.toHaveProperty('plan_id')
    expect(createProductBody(f, 'plan1').plan_id).toBe('plan1')
  })
})
