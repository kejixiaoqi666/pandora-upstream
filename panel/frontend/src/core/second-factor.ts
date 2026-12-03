import { z } from 'zod'

// ---------------------------------------------------------------------------
// 两步验证登录的第二步：后台与用户端登录页共用的形状与纯函数（照 Go auth/handler/two_factor.go）。
// 登录前就会加载，只放最少的东西；第二步的界面各入口懒加载，账号安全里的开启与关闭在 core/two-factor.ts。
// ---------------------------------------------------------------------------

/** 第二步的路径：用户端与后台同一条（各自的网关） */
export const SECOND_FACTOR_PATH = 'v1/auth/login/second-factor'

/** 口令登录、邮件链接登录第一步通过、账号开了两步验证时的响应：没有令牌、不下发 cookie */
const secondFactorSchema = z.object({
  two_factor_required: z.literal(true),
  challenge: z.string().min(1),
  expires_in: z.number().int().positive(),
})
export type SecondFactorChallenge = z.output<typeof secondFactorSchema>

/** 登录类接口的响应：还差动态码，或直接发令牌（tokens 是各入口原来的令牌 schema） */
export function loginResultSchema<T extends z.ZodType>(tokens: T) {
  return z.union([secondFactorSchema, tokens])
}

export function isChallenge(out: unknown): out is SecondFactorChallenge {
  return typeof out === 'object' && out !== null && (out as { two_factor_required?: unknown }).two_factor_required === true
}

/** 整理输入：去掉空格与短横线、转小写（后端同样处理，这里只为本地预检） */
export function normalizeCode(raw: string): string {
  return raw.replace(/[\s-]/g, '').toLowerCase()
}

/** 本地预检：动态码 6 位数字，恢复码 10 位字母数字（Go 的 recoveryCodeLen）；不合格返回提示 */
export function codeProblem(raw: string, recovery: boolean): string | null {
  const code = normalizeCode(raw)
  if (!code) return recovery ? '请输入恢复码' : '请输入动态码'
  if (recovery) return /^[a-z0-9]{10}$/.test(code) ? null : '恢复码是 10 位字母和数字'
  return /^\d{6}$/.test(code) ? null : '动态码是 6 位数字'
}
