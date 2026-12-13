import { describe, expect, it } from 'vitest'
import { holdingText, NETWORK_LOST, normalize, passwordProblem, post, RedeemError, stateText } from './logic'

describe('redeem logic', () => {
  it('断网、5xx 都说再点一次；4xx 原样带服务端的话与字段', async () => {
    await expect(post('/x', {}, () => Promise.reject(new TypeError('net')))).rejects.toMatchObject({ status: 0, message: NETWORK_LOST })
    await expect(post('/x', {}, async () => new Response('bad gateway', { status: 502 }))).rejects.toMatchObject({ status: 502, message: NETWORK_LOST })
    const r = post('/x', {}, async () => new Response(JSON.stringify({ error: { message: '管理密码不对', fields: { password: '太短' } } }), { status: 401 }))
    await expect(r).rejects.toBeInstanceOf(RedeemError)
    await expect(r).rejects.toMatchObject({ status: 401, message: '管理密码不对', fields: { password: '太短' } })
  })

  it('规整、密码与状态文字', () => {
    expect(normalize(' pd-7k3m q9xa ')).toBe('PD7K3MQ9XA')
    expect(passwordProblem('1234567', '1234567')).toBe('管理密码至少 8 位')
    expect(passwordProblem('12345678', '12345679')).toBe('两次输入的密码不一样')
    expect(passwordProblem('12345678', '12345678')).toBeNull()
    expect(stateText({ state: 'pending', period_end: null, permanent: false })).toContain('还没开始计时')
    expect(stateText({ state: 'live', period_end: '2027-01-12T00:00:00Z', permanent: false })).toBe('可用到 2027-01-12')
  })

  it('保存的文本不含密码', () => {
    const t = holdingText({ link: 'https://r.example.test/a/b', holder_id: 'G7Q4-M2KX-9TPA', plan_name: '标准版' }, 'https://r.example.test/redeem')
    expect(t).toContain('G7Q4-M2KX-9TPA')
    expect(t).toContain('https://r.example.test/a/b')
    expect(t).not.toMatch(/密码[:：]/)
  })
})
