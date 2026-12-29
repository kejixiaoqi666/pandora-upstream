import { describe, expect, it } from 'vitest'
import { passwordProblem } from '../../../core/password'
import { createUserProblems, randomPassword, type CreateUserForm } from './create-user'

describe('新建用户', () => {
  const ok: CreateUserForm = { email: ' Someone@Example.com ', password: 'abc12345', group: '' }
  it('邮箱只查形状，密码按普通用户规则（8 位就够，不要管理员的 12 位）', () => {
    expect(createUserProblems(ok)).toEqual({})
    expect(createUserProblems({ ...ok, email: '' }).email).toBe('请填写邮箱')
    expect(createUserProblems({ ...ok, email: 'a@b@example.com' }).email).toBe('邮箱格式不正确')
    expect(createUserProblems({ ...ok, email: 'someone@localhost' }).email).toBe('邮箱格式不正确')
    expect(createUserProblems({ ...ok, email: 'some one@example.com' }).email).toBe('邮箱格式不正确')
    expect(createUserProblems({ ...ok, password: 'abcdefgh' }).password).toBe('密码必须同时包含字母和数字')
  })
  it('随机初始密码过得了密码规则，哪怕随机数全落在数字或全落在字母上', () => {
    const allSame = (v: number) => () => new Uint32Array(12).fill(v)
    // 0 落在字母表头，47 之后落在数字段：两头都要补出另一类
    for (const v of [0, 47, 48, 55]) expect(passwordProblem(randomPassword(allSame(v)))).toBeNull()
    expect(randomPassword()).toHaveLength(12)
    expect(randomPassword()).not.toMatch(/[01OIl]/)
  })
})
