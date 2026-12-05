import { describe, expect, it } from 'vitest'
import { ApiError } from '../../../core/api'
import { preferenceSchema, quickLoginSchema, sessionSchema, telegramSchema } from './api'
import { BIND_CODE_TTL_MS, PREF_ROWS, bindDeadline, deviceKind, deviceName, formatCountdown, lastSeenLabel, loginAtLabel, passwordErrors, secondsLeft, groupDevices, shortUserId, telegramDeepLink, twoFactorLead, twoFactorSub, validateNewPassword } from './model'

const UA = {
  chromeMac: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/129.0.0.0 Safari/537.36',
  edgeWin: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/129.0.0.0 Safari/537.36 Edg/129.0.0.0',
  safariPhone: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1',
  firefoxLinux: 'Mozilla/5.0 (X11; Linux x86_64; rv:131.0) Gecko/20100101 Firefox/131.0',
  chromeAndroid: 'Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/129.0.0.0 Mobile Safari/537.36',
  chromeIpad: 'Mozilla/5.0 (iPad; CPU OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/129.0.0.0 Mobile/15E148 Safari/604.1',
}

const err = (status: number, message = '', fields?: Record<string, string>) =>
  new ApiError({ status, code: status === 401 ? 'unauthorized' : status === 400 ? 'bad_request' : status === 422 ? 'validation_failed' : 'internal_error', message, fields })

describe('账号安全', () => {
  it('会话 schema：country / expires_at 可缺席，last_seen_at 必填（R114）', () => {
    const s = sessionSchema.parse({ id: 'x', current: true, user_agent: '', created_at: '2026-09-24T00:00:00Z', last_seen_at: '2026-09-25T00:00:00Z' })
    expect(s.country).toBeUndefined()
    expect(() => sessionSchema.parse({ id: 'x', current: true, user_agent: '', created_at: '2026-09-24T00:00:00Z' })).toThrow()
  })

  it('Telegram schema：username 与 bot_username 是 omitempty，bound / enabled / discuss_link 必填', () => {
    expect(telegramSchema.parse({ bound: false, enabled: false, discuss_link: null })).toEqual({ bound: false, enabled: false, discuss_link: null })
    expect(telegramSchema.parse({ bound: true, enabled: true, discuss_link: 'https://t.me/example_discuss' })).toEqual({
      bound: true,
      enabled: true,
      discuss_link: 'https://t.me/example_discuss',
    })
    expect(() => telegramSchema.parse({ bound: false })).toThrow()
    expect(() => telegramSchema.parse({ bound: false, enabled: false })).toThrow()
  })

  it('偏好 schema 只收 3 类 × 2 渠道；快捷登录 expires_in 必须为正', () => {
    expect(() => preferenceSchema.parse({ category: 'security', channel: 'email', enabled: true, locked: false })).toThrow()
    expect(() => preferenceSchema.parse({ category: 'service', channel: 'sms', enabled: true, locked: false })).toThrow()
    expect(() => quickLoginSchema.parse({ token: 't', expires_at: 'x', expires_in: 0 })).toThrow()
  })

  it('设备名：浏览器 · 系统，认不出给「未知设备」', () => {
    expect(deviceName(UA.chromeMac)).toBe('Chrome · macOS')
    expect(deviceName(UA.edgeWin)).toBe('Edge · Windows')
    expect(deviceName(UA.safariPhone)).toBe('Safari · iPhone')
    expect(deviceName(UA.firefoxLinux)).toBe('Firefox · Linux')
    expect(deviceName(UA.chromeAndroid)).toBe('Chrome · Android')
    expect(deviceName(UA.chromeIpad)).toBe('Chrome · iPad')
    expect(deviceName('Shadowrocket/2070 CFNetwork/1498 Darwin/23.6.0 iPhone15,2')).toBe('Shadowrocket · iPhone')
    expect(deviceName('curl/8.7.1')).toBe('未知设备')
    expect(deviceName('')).toBe('未知设备')
  })

  it('其他设备按设备名合并：组按最近一次活跃排，组内按活跃倒序', () => {
    const at = (d: number) => `2026-09-${String(d).padStart(2, '0')}T00:00:00Z`
    const groups = groupDevices([
      { id: 'u1', user_agent: '', last_seen_at: at(10) },
      { id: 'p1', user_agent: UA.safariPhone, last_seen_at: at(20) },
      { id: 'u2', user_agent: 'okhttp/4.9', last_seen_at: at(23) },
      { id: 'e1', user_agent: UA.edgeWin, last_seen_at: at(15) },
      { id: 'p2', user_agent: UA.safariPhone, last_seen_at: at(22) },
      { id: 'u3', user_agent: '', last_seen_at: at(1) },
    ])
    expect(groups.map((g) => [g.name, g.kind, g.sessions.map((s) => s.id)])).toEqual([
      ['未知设备', 'desk', ['u2', 'u1', 'u3']],
      ['Safari · iPhone', 'phone', ['p2', 'p1']],
      ['Edge · Windows', 'desk', ['e1']],
    ])
  })

  it('最近活跃文案（R114）', () => {
    const now = new Date('2026-09-25T12:00:00Z')
    expect(lastSeenLabel('2026-09-25T11:59:30Z', now)).toBe('刚刚活跃')
    expect(lastSeenLabel('2026-09-25T11:40:00Z', now)).toBe('20 分钟前活跃')
    expect(lastSeenLabel('2026-09-25T09:00:00Z', now)).toBe('3 小时前活跃')
    expect(lastSeenLabel('2026-09-20T09:00:00Z', now)).toMatch(/^\d{2}-\d{2} 活跃$/)
  })

  it('新密码：长度、字节上限、字母与数字，与后端同序', () => {
    expect(validateNewPassword('abc123')).toBe('密码至少需要 8 个字符')
    expect(validateNewPassword('abcdefgh')).toBe('密码必须同时包含字母和数字')
    expect(validateNewPassword('12345678')).toBe('密码必须同时包含字母和数字')
    expect(validateNewPassword('密码安全很重要12')).toBeNull()
    expect(validateNewPassword(`${'密'.repeat(86)}1`)).toBe('密码过长')
    expect(validateNewPassword('pandora-2026')).toBeNull()
  })

  it('改密错误落位：401 落当前密码、400 与 fields.password 落新密码、其余落表单', () => {
    expect(passwordErrors(err(401, '当前密码不正确'))).toEqual({ old: '当前密码不正确' })
    expect(passwordErrors(err(400, '新密码不能与当前密码相同'))).toEqual({ next: '新密码不能与当前密码相同' })
    expect(passwordErrors(err(422, 'x', { password: '密码必须同时包含字母和数字' }))).toEqual({ next: '密码必须同时包含字母和数字' })
    expect(passwordErrors(err(422, 'x', { old_password: '必填', new_password: '必填' }))).toEqual({ old: '必填', next: '必填' })
    expect(passwordErrors(err(500, '服务暂时不可用'))).toEqual({ form: '服务暂时不可用' })
    expect(passwordErrors(new Error('x'))).toEqual({ form: '修改失败，请稍后重试' })
  })

  it('倒计时、用户 ID 与 t.me 深链', () => {
    expect(secondsLeft(10_500, 10_000)).toBe(1)
    expect(secondsLeft(10_000, 10_000)).toBe(0)
    expect(secondsLeft(9_000, 10_000)).toBe(0)
    expect(formatCountdown(600)).toBe('10:00')
    expect(formatCountdown(65)).toBe('1:05')
    expect(shortUserId('3b1f6c2e-5d7a-4c11-9e2b-7a0d4f8c6e21')).toBe('3b1f6c2e')
    expect(telegramDeepLink('pandora_notify_bot', 'ABCD2345')).toBe('https://t.me/pandora_notify_bot?start=ABCD2345')
  })

  it('设备图标：手机类系统用手机，其余用电脑', () => {
    expect(deviceKind(UA.safariPhone)).toBe('phone')
    expect(deviceKind(UA.chromeAndroid)).toBe('phone')
    expect(deviceKind(UA.chromeIpad)).toBe('phone')
    expect(deviceKind(UA.chromeMac)).toBe('desk')
    expect(deviceKind(UA.edgeWin)).toBe('desk')
    expect(deviceKind('')).toBe('desk')
  })

  it('登录时间写成 MM-DD HH:mm', () => {
    expect(loginAtLabel('2026-10-16T09:12:00')).toBe('10-16 09:12')
    expect(loginAtLabel('不是时间')).toBe('不是时间')
  })

  it('绑定码截止：按收到时刻起算，剩余时长夹在 10 分钟内，时钟偏差时按 10 分钟（C3）', () => {
    const at = Date.parse('2026-10-16T10:00:00Z')
    expect(bindDeadline('2026-10-16T10:09:30Z', at)).toBe(at + 570_000)
    // 本机慢了：服务器的截止比本地晚 25 分钟
    expect(bindDeadline('2026-10-16T10:25:00Z', at)).toBe(at + BIND_CODE_TTL_MS)
    // 本机快了：截止已在本地「过去」
    expect(bindDeadline('2026-10-16T09:50:00Z', at)).toBe(at + BIND_CODE_TTL_MS)
    expect(bindDeadline('坏值', at)).toBe(at + BIND_CODE_TTL_MS)
  })
})

describe('notification preference rows', () => {
  it('营销类只有邮件一格，其余两类邮件与 Telegram 都有（与后端 5 项目录一致）', () => {
    expect(PREF_ROWS.map((r) => [r.category, r.channels])).toEqual([
      ['transactional', ['email', 'telegram']],
      ['service', ['email', 'telegram']],
      ['marketing', ['email']],
    ])
  })

  it('两步验证：没开、够用、快用完（< 3）、用完各一句', () => {
    expect(twoFactorSub({ enabled: false, recovery_codes: 0 })).toMatch(/^没开启/)
    expect(twoFactorSub({ enabled: true, recovery_codes: 3 })).toBe('已开启 · 还剩 3 个恢复码')
    expect(twoFactorSub({ enabled: true, recovery_codes: 2 })).toBe('已开启 · 还剩 2 个恢复码，建议重新生成')
    expect(twoFactorSub({ enabled: true, recovery_codes: 0 })).toBe('已开启 · 恢复码已用完，建议重新生成')
    expect(twoFactorLead({ enabled_at: null, recovery_codes: 10 })).not.toMatch(/建议重新生成/)
    expect(twoFactorLead({ enabled_at: null, recovery_codes: 1 })).toMatch(/快用完了/)
  })
})
