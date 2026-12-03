import { describe, expect, it } from 'vitest'
import { z } from 'zod'
import { codeProblem, isChallenge, loginResultSchema, normalizeCode } from './second-factor'

describe('second factor', () => {
  const schema = loginResultSchema(z.object({ access_token: z.string().min(1) }))

  it('登录响应二选一：凭证或令牌，其余都不认', () => {
    const challenge = schema.parse({ two_factor_required: true, challenge: 'abc', expires_in: 300 })
    expect(isChallenge(challenge)).toBe(true)
    const tokens = schema.parse({ access_token: 't' })
    expect(isChallenge(tokens)).toBe(false)
    expect(schema.safeParse({ two_factor_required: false, challenge: 'abc', expires_in: 300 }).success).toBe(false)
    expect(schema.safeParse({ two_factor_required: true, challenge: '', expires_in: 300 }).success).toBe(false)
    expect(schema.safeParse({}).success).toBe(false)
  })

  it('规整：去空格与短横线、转小写', () => {
    expect(normalizeCode(' 123 456 ')).toBe('123456')
    expect(normalizeCode('AbCdE-fGhIj')).toBe('abcdefghij')
  })

  it('本地预检：空、动态码不是 6 位数字、恢复码不是 10 位字母数字', () => {
    expect(codeProblem('', false)).toBe('请输入动态码')
    expect(codeProblem('  ', true)).toBe('请输入恢复码')
    expect(codeProblem('12345', false)).toBe('动态码是 6 位数字')
    expect(codeProblem('12a456', false)).toBe('动态码是 6 位数字')
    expect(codeProblem('123 456', false)).toBeNull()
    expect(codeProblem('abcde-fghi', true)).toBe('恢复码是 10 位字母和数字')
    expect(codeProblem('ABCDE-FGHIJ', true)).toBeNull()
  })
})
