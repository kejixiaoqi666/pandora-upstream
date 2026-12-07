import { describe, expect, it } from 'vitest'
import { hostOf, nodeUrlProblem, simpleSubscription, subscriptionHosts, subscriptionSaveBody, type SubscriptionGroups } from './domains-model'

describe('域名分工', () => {
  it('取主机名：去协议、端口、路径，转小写', () => {
    expect(hostOf('https://Panel.Example.com:8443/x')).toBe('panel.example.com')
    expect(hostOf('node.example.com.')).toBe('node.example.com')
    expect(hostOf('')).toBe('')
  })

  it('订阅域名取各组去重后的主机', () => {
    const groups = [
      { domains: [{ base_url: 'https://sub-a.example.com' }, { base_url: 'https://sub-b.example.com' }] },
      { domains: [{ base_url: 'https://sub-a.example.com' }] },
    ]
    expect(subscriptionHosts(groups)).toEqual(['sub-a.example.com', 'sub-b.example.com'])
    expect(subscriptionHosts([])).toEqual([])
  })

  it('订阅域名：没有分组或只有一个域名能直接改，多分组多域名不能；保存时只换域名、其余字段原样带回', () => {
    const g1 = { id: 'g1', name: '默认', is_default: true, is_reseller: false, domains: [{ base_url: 'https://sub.example.com', weight: 70 }], user_group_ids: ['u1'] }
    const one: SubscriptionGroups = [g1]
    expect(simpleSubscription([])).toEqual({ editable: true, baseUrl: '' })
    expect(simpleSubscription(one)).toEqual({ editable: true, baseUrl: 'https://sub.example.com' })
    expect(simpleSubscription([{ ...g1, domains: [] }])).toEqual({ editable: true, baseUrl: '' })
    // 只剩一个分销专用组也不在这里改：整份保存会把它当成普通组
    expect(simpleSubscription([{ ...g1, is_default: false, is_reseller: true }]).editable).toBe(false)
    expect(simpleSubscription([{ ...g1, domains: [...g1.domains, { base_url: 'https://b.example.com', weight: 1 }] }]).editable).toBe(false)
    expect(simpleSubscription([...one, { ...g1, id: 'g2' }]).editable).toBe(false)
    expect(subscriptionSaveBody(one, 'https://new.example.com')).toEqual({ groups: [{ name: '默认', is_default: true, is_reseller: false, domains: [{ base_url: 'https://new.example.com', weight: 70 }], user_group_ids: ['u1'] }] })
    expect(subscriptionSaveBody(one, '')).toEqual({ groups: [{ name: '默认', is_default: true, is_reseller: false, domains: [], user_group_ids: ['u1'] }] })
    expect(subscriptionSaveBody([], 'https://new.example.com')).toEqual({ groups: [{ name: '默认', is_default: true, is_reseller: false, domains: [{ base_url: 'https://new.example.com', weight: 100 }], user_group_ids: [] }] })
    expect(subscriptionSaveBody([], '')).toEqual({ groups: [] })
  })

  it('通信域名本地校验：空合法，带路径、账号、非 http(s) 都不行', () => {
    expect(nodeUrlProblem('')).toBeUndefined()
    expect(nodeUrlProblem(' https://node.example.com ')).toBeUndefined()
    expect(nodeUrlProblem('https://node.example.com:8443')).toBeUndefined()
    expect(nodeUrlProblem('https://node.example.com/path')).toBeTruthy()
    expect(nodeUrlProblem('https://u:p@node.example.com')).toBeTruthy()
    expect(nodeUrlProblem('ftp://node.example.com')).toBeTruthy()
    expect(nodeUrlProblem('node.example.com')).toBeTruthy()
    expect(nodeUrlProblem('https://node.example.com?x=1')).toBeTruthy()
  })
})
