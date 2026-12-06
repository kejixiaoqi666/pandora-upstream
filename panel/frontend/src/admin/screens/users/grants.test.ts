import { describe, expect, it } from 'vitest'
import { formatDateTime } from '../../../core/format'
import { expiryFromDate, grantableNodes, grantFormErrors, grantState, grantTrafficLines, sortGrants, type Grant } from './grants'

const NOW = new Date('2026-11-05T08:00:00Z')

function g(over: Partial<Grant>): Grant {
  return {
    id: 'g', node_id: 'n', node_name: '节点', user_id: 'u', user_email: 'a@example.test', subscription_id: 's', source: 'admin', status: 'active', effective: true,
    expires_at: null, note: '', created_at: '2026-11-01T00:00:00Z', revoked_at: null, traffic: null, ...over,
  }
}

describe('grantState', () => {
  it('长期有效', () => expect(grantState(g({}), NOW)).toEqual({ label: '有效', tone: 'neutral' }))
  it('3 天内到期提示即将到期', () => expect(grantState(g({ expires_at: '2026-11-07T00:00:00Z' }), NOW).label).toBe('即将到期'))
  it('远期到期仍是有效', () => expect(grantState(g({ expires_at: '2027-01-01T00:00:00Z' }), NOW).label).toBe('有效'))
  it('已收回', () => expect(grantState(g({ status: 'revoked', effective: false }), NOW).label).toBe('已收回'))
  it('已到期（含状态还没翻的）', () => {
    expect(grantState(g({ status: 'expired', effective: false }), NOW).label).toBe('已到期')
    expect(grantState(g({ effective: false, expires_at: '2026-11-01T00:00:00Z' }), NOW).label).toBe('已到期')
  })
})

describe('grantTrafficLines', () => {
  const at = '2027-03-03T10:00:00Z'
  it('不限额写流量记在套餐上', () => expect(grantTrafficLines(null)).toEqual(['流量记在套餐上']))
  it('本期用量、上限与清零时间（就是后端的 reset_at）', () =>
    expect(grantTrafficLines({ limit_bytes: 100 * 1024 ** 3, used_bytes: 12 * 1024 ** 3, reset_at: at })).toEqual(['12.0 GB / 100 GB', `${formatDateTime(at).slice(0, 10)} 清零`]))
  it('用完（含越过上限）写暂停', () => {
    expect(grantTrafficLines({ limit_bytes: 1000, used_bytes: 1000, reset_at: at })[1]).toBe(`已用完，${formatDateTime(at).slice(0, 10)} 清零前暂停`)
    expect(grantTrafficLines({ limit_bytes: 1000, used_bytes: 1050, reset_at: at })[1]).toContain('已用完')
    expect(grantTrafficLines({ limit_bytes: 1000, used_bytes: 999, reset_at: at })[1]).not.toContain('已用完')
  })
})

describe('sortGrants', () => {
  it('有效的在前，同类新的在前', () => {
    const list = [g({ id: 'old', created_at: '2026-10-01T00:00:00Z' }), g({ id: 'dead', effective: false, status: 'revoked', created_at: '2026-11-04T00:00:00Z' }), g({ id: 'new', created_at: '2026-11-03T00:00:00Z' })]
    expect(sortGrants(list).map((x) => x.id)).toEqual(['new', 'old', 'dead'])
  })
})

describe('expiryFromDate', () => {
  it('空串是长期有效', () => expect(expiryFromDate('')).toBeNull())
  it('日期取当天末尾', () => expect(expiryFromDate('2026-12-31')).toBe(new Date('2026-12-31T23:59:59').toISOString()))
  it('格式不对为 undefined', () => expect(expiryFromDate('2026/12/31')).toBeUndefined())
})

describe('grantFormErrors', () => {
  it('合法', () => expect(grantFormErrors({ nodeId: 'n', expiry: '', note: '' }, NOW)).toEqual({}))
  it('没选节点', () => expect(grantFormErrors({ nodeId: '', expiry: '', note: '' }, NOW).node_id).toBeTruthy())
  it('到期日在过去', () => expect(grantFormErrors({ nodeId: 'n', expiry: '2026-11-01', note: '' }, NOW).expires_at).toBeTruthy())
  it('备注超长', () => expect(grantFormErrors({ nodeId: 'n', expiry: '', note: '长'.repeat(201) }, NOW).note).toBeTruthy())
})

describe('grantableNodes', () => {
  it('已有有效授权的不再给选，收回的可以再选', () => {
    const nodes = [{ id: 'a' }, { id: 'b' }, { id: 'c' }]
    const grants = [g({ node_id: 'a' }), g({ node_id: 'b', effective: false, status: 'revoked' })]
    expect(grantableNodes(nodes, grants).map((n) => n.id)).toEqual(['b', 'c'])
  })
})
