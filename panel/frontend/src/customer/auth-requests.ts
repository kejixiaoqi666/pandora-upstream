// 用户端登录与注册共用的请求、响应 schema 与错误文案（从 AuthPage.tsx 拆出）

import { z } from 'zod'
import { isApiError } from '../core/api-error'
import type { ApiClient } from '../core/api'
import { isChallenge, loginResultSchema, type SecondFactorChallenge } from '../core/second-factor'
import type { TokenStore } from '../core/token'

export const MAIL_FACTOR_EXPIRED = '验证已超时。邮件里的登录链接只能用一次，请重新获取'

export const tokenSchema = z.object({ access_token: z.string().min(1) })

const loginSchema = loginResultSchema(tokenSchema)

export const registerStartSchema = z.object({
  registration_token: z.string(),
  verification_required: z.boolean(),
  dev_code: z.string().optional(),
})

export const registerCompleteSchema = z.object({ user_id: z.string(), email: z.string() })

export const message = (err: unknown, fallback: string) => (isApiError(err) ? err.message : fallback)

/**
 * 邮箱密码登录并写令牌；注册完成后也走它（complete 不签发令牌）。开了人机验证时带上 action 为 login 的令牌。
 * 账号开了两步验证时不发令牌，返回第二步的凭证。
 */
export async function loginWithPassword(api: ApiClient, tokens: TokenStore, email: string, password: string, captchaToken = ''): Promise<SecondFactorChallenge | null> {
  const body: { email: string; password: string; captcha_token?: string } = { email, password }
  if (captchaToken) body.captcha_token = captchaToken
  const out = await api.post('v1/auth/login', loginSchema, { auth: false, withCookies: true, body })
  if (isChallenge(out)) return out
  tokens.set(out.access_token)
  return null
}
