import { z } from 'zod'
import { isApiError } from '../core/api-error'
import { failureText } from '../core/error-ref'

/** 后台登录成功的响应（口令登录与两步验证第二步同形）：后台不分权限，不带权限码 */
export const loginTokenSchema = z.object({
  access_token: z.string().min(1),
  token_type: z.literal('Bearer'),
  expires_in: z.number(),
  user_id: z.string(),
})

export interface LoginErrors {
  email?: string
  password?: string
  /** 人机验证没过或加载不了：显示在验证部件下面，不与口令错混在一起 */
  captcha?: string
  form?: string
}

const EMAIL_PATTERN = /^[^\s@]+@[^\s@]+\.[^\s@]+$/

/** 任一字段有值即视为有错误 */
export function hasLoginErrors(e: LoginErrors): boolean {
  return Boolean(e.email || e.password || e.captcha || e.form)
}

/** 登录前端校验：先 trim 邮箱 */
export function validateLogin(email: string, password: string): LoginErrors {
  const errors: LoginErrors = {}
  const trimmed = email.trim()

  if (!trimmed) {
    errors.email = '请输入邮箱'
  } else if (!EMAIL_PATTERN.test(trimmed)) {
    errors.email = '邮箱格式不对'
  }

  if (!password) {
    errors.password = '请输入密码'
  }

  return errors
}

/** 将登录异常转为表单错误 */
export function loginFailure(err: unknown): LoginErrors {
  if (!isApiError(err)) {
    return { form: '登录失败，请稍后重试' }
  }

  if (err.status === 422) {
    const fields = err.fields
    const errors: LoginErrors = {}
    if (fields.email) {
      errors.email = fields.email
    }
    if (fields.password) {
      errors.password = fields.password
    }
    if (fields.captcha) {
      errors.captcha = fields.captcha
    }
    if (errors.email || errors.password || errors.captcha) {
      return errors
    }
  }

  if (err.status === 401) {
    return { password: err.message }
  }

  // 429 / 5xx 等：服务端原话，5xx 带排障编号
  return { form: failureText(err, '登录失败，请稍后重试') }
}
