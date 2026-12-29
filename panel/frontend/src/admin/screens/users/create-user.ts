// 后台新建单个用户（POST v1/users）的表单校验与随机初始密码；后端 identity AdminCreateUser 是最终裁判

import { passwordProblem } from '../../../core/password'

export interface CreateUserForm {
  email: string
  password: string
  group: string
}

/** 本地预检，返回按字段的问题：邮箱只查形状（有且只有一个 @、域名带点），密码与后端 validatePassword 同一份规则（普通用户） */
export function createUserProblems(f: CreateUserForm): Record<string, string> {
  const out: Record<string, string> = {}
  const email = f.email.trim()
  if (!email) out.email = '请填写邮箱'
  else if (!/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(email)) out.email = '邮箱格式不正确'
  const pw = passwordProblem(f.password)
  if (pw) out.password = pw
  return out
}

// 去掉 0/O、1/l/I 这类容易抄错的字符：初始密码常要念给或抄给用户
const LETTERS = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz'
const DIGITS = '23456789'

/** 12 位随机初始密码，至少一个字母、一个数字；rand 只给测试换掉 */
export function randomPassword(rand: (n: number) => Uint32Array = (n) => crypto.getRandomValues(new Uint32Array(n))): string {
  const all = LETTERS + DIGITS
  const r = rand(12)
  const chars = Array.from(r, (v) => all.charAt(v % all.length))
  chars[0] = LETTERS.charAt((r[0] ?? 0) % LETTERS.length)
  chars[1] = DIGITS.charAt((r[1] ?? 0) % DIGITS.length)
  return chars.join('')
}
