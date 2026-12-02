import { describe, expect, it } from 'vitest'
import { groupSecret, recoveryCodesFilename, recoveryCodesText, twoFactorSetupSchema } from './two-factor'

describe('two factor', () => {
  it('密钥每 4 位空一格，末尾不留空格', () => {
    expect(groupSecret('ABCDEFGHIJKLMNOP')).toBe('ABCD EFGH IJKL MNOP')
    expect(groupSecret('ABCDEF')).toBe('ABCD EF')
  })

  it('二维码只认 PNG data URL、链接只认 otpauth', () => {
    const ok = { secret: 'S', otpauth_url: 'otpauth://totp/x', qr: 'data:image/png;base64,AAAA' }
    expect(twoFactorSetupSchema.safeParse(ok).success).toBe(true)
    expect(twoFactorSetupSchema.safeParse({ ...ok, qr: 'data:image/svg+xml;base64,AAAA' }).success).toBe(false)
    expect(twoFactorSetupSchema.safeParse({ ...ok, otpauth_url: 'https://evil.test' }).success).toBe(false)
  })

  it('恢复码文件：站点、账号、日期、每码一行；文件名去掉不能进文件名的字符', () => {
    const text = recoveryCodesText('星河', 'a@example.test', ['aaaaa-bbbbb', 'ccccc-ddddd'], new Date('2026-11-13T02:00:00Z'))
    expect(text.split('\n')).toEqual(expect.arrayContaining(['星河 两步验证恢复码', '账号：a@example.test', '生成时间：2026-11-13', 'aaaaa-bbbbb', 'ccccc-ddddd']))
    expect(recoveryCodesFilename('My Site/x')).toBe('My-Site-x-两步验证恢复码.txt')
    expect(recoveryCodesFilename(' / ')).toBe('pandora-两步验证恢复码.txt')
  })
})
