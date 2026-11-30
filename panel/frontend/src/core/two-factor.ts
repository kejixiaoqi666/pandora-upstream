import { z } from 'zod'

// ---------------------------------------------------------------------------
// 两步验证（TOTP）的开启与关闭：后台账户菜单与用户端「账号安全」共用的接口形状与纯函数，界面各写各的。
// 形状照 Go identity/handler/two_factor.go（「我的」四个接口）；登录第二步在 core/second-factor.ts。
// ---------------------------------------------------------------------------

/** GET v1/me/two-factor */
export const twoFactorStatusSchema = z.object({
  enabled: z.boolean(),
  enabled_at: z.string().nullable(),
  recovery_codes: z.number().int().nonnegative(),
})

/** POST v1/me/two-factor/setup：密钥只在这一次给出；qr 是二维码 PNG 的 data URL（入口页 CSP 放行 img-src data:） */
export const twoFactorSetupSchema = z.object({
  secret: z.string().min(1),
  otpauth_url: z.string().startsWith('otpauth://'),
  qr: z.string().startsWith('data:image/png;base64,'),
})
export type TwoFactorSetup = z.output<typeof twoFactorSetupSchema>

/** POST v1/me/two-factor/enable：恢复码只在这一次给出 */
export const twoFactorEnabledSchema = z.object({ recovery_codes: z.array(z.string().min(1)).min(1) })

export const twoFactorOkSchema = z.object({ ok: z.literal(true) })

/** 手动输入用：密钥每 4 位空一格，好抄 */
export function groupSecret(secret: string): string {
  return secret.replace(/(.{4})(?=.)/g, '$1 ')
}

/** 下载保存的恢复码文本 */
export function recoveryCodesText(site: string, email: string, codes: readonly string[], now: Date): string {
  return [
    `${site} 两步验证恢复码`,
    `账号：${email}`,
    `生成时间：${now.toISOString().slice(0, 10)}`,
    '',
    '手机验证器不在身边时，登录时可以用其中一个代替动态码。每个只能用一次。',
    '',
    ...codes,
    '',
  ].join('\n')
}

/** 恢复码文件名（不带站点名里的空格与斜杠） */
export function recoveryCodesFilename(site: string): string {
  const safe = site.replace(/[\s/\\:*?"<>|]+/g, '-').replace(/^-+|-+$/g, '') || 'pandora'
  return `${safe}-两步验证恢复码.txt`
}
