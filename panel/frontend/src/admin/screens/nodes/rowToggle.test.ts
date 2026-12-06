import { describe, expect, it } from 'vitest'
import { rowToggle } from './logic'

describe('行内启用开关', () => {
  it('在役是开，草稿与已停用都算隐藏、是关；退役没有开关', () => {
    expect(rowToggle({ serving_status: 'active', server_id: 's1' })).toEqual({ on: true, reason: null })
    expect(rowToggle({ serving_status: 'disabled', server_id: 's1' })).toEqual({ on: false, reason: null })
    expect(rowToggle({ serving_status: 'draft', server_id: 's1' })).toEqual({ on: false, reason: null })
    expect(rowToggle({ serving_status: 'draft', server_id: null })?.reason).toContain('绑')
    expect(rowToggle({ serving_status: 'retired', server_id: 's1' })).toBeNull()
  })

  it('没绑服务器的停用节点不能启用，说原因；在役的随时能停用', () => {
    expect(rowToggle({ serving_status: 'disabled', server_id: null })?.reason).toContain('绑')
    expect(rowToggle({ serving_status: 'active', server_id: null })?.reason).toBeNull()
  })
})

describe('行末菜单', () => {
  it('五项：详情、复制、独立售卖、身份与绑定、删除；没配协议的草稿复制灰着并写原因，退役节点不能改售卖', async () => {
    const { nodeRowEntries } = await import('./logic')
    const base = { node_type: 'vless', serving_status: 'active', allow_standalone_sale: false } as const
    expect(nodeRowEntries(base).map((e) => [e.key, e.reason])).toEqual([
      ['detail', null],
      ['copy', null],
      ['sale', null],
      ['ops', null],
      ['delete', null],
    ])
    expect(nodeRowEntries({ ...base, node_type: '' }).find((e) => e.key === 'copy')?.reason).toContain('协议')
    expect(nodeRowEntries(base).find((e) => e.key === 'sale')?.label).toBe('允许独立售卖')
    expect(nodeRowEntries({ ...base, allow_standalone_sale: true }).find((e) => e.key === 'sale')?.label).toBe('关闭独立售卖')
    expect(nodeRowEntries({ ...base, serving_status: 'retired' }).find((e) => e.key === 'sale')?.reason).toContain('下线')
  })
})
