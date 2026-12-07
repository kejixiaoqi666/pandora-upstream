import { describe, expect, it } from 'vitest'
import { capacityMinimum, createServerBody, emptyServerForm, patchServerBody, serverFormFrom, validateServerForm } from './server-form'
import { server } from './testing'

describe('server form', () => {
  it('validates like the Go handler', () => {
    expect(validateServerForm({ ...emptyServerForm(), name: 'edge' })).toEqual({})
    const errors = validateServerForm({ ...emptyServerForm(), name: ' ', publicIpv4: '192.0.2.256', privateIpv4: '10.0.0.1', publicIpv6: '192.0.2.4', capacity: '0', architecture: 'x'.repeat(33) })
    expect(errors).toEqual({ name: '名称必须为 1 到 120 个字符', public_ipv4: 'IP 地址格式不正确', public_ipv6: 'IP 地址格式不正确', capacity_nodes: '必须大于 0', architecture: '内容过长，最多允许 32 个字符' })
    expect(validateServerForm({ ...emptyServerForm(), name: 'edge', publicIpv6: '2001:db8::1' })).toEqual({})
  })

  it('creates with only filled fields', () => {
    expect(createServerBody({ ...emptyServerForm(), name: ' new-edge ', notes: '东京机房', capacity: '16' })).toEqual({ name: 'new-edge', capacity_nodes: 16, notes: '东京机房' })
  })

  it('patches only changed fields, clears with empty strings, never clears the name', () => {
    const s = server({ notes: '旧备注' })
    expect(patchServerBody(s, serverFormFrom(s))).toBeNull()
    expect(patchServerBody(s, { ...serverFormFrom(s), notes: '', region: 'JP 东京', capacity: '10' })).toEqual({ row_version: 4, notes: '', region: 'JP 东京', capacity_nodes: 10 })
    // 编辑时地区框预填「代码 城市」，没改就不发
    const my = server({ region_code: 'MY', city: '吉隆坡' })
    expect(serverFormFrom(my).region).toBe('MY 吉隆坡')
    expect(patchServerBody(my, serverFormFrom(my))).toBeNull()
    expect(patchServerBody(s, { ...serverFormFrom(s), name: 'renamed' })).toEqual({ row_version: 4, name: 'renamed' })
  })

  it('reads the capacity conflict minimum', () => {
    expect(capacityMinimum({ capacity_nodes: 'minimum=5' })).toBe(5)
    expect(capacityMinimum({ row_version: 'current=3' })).toBeNull()
  })
})
