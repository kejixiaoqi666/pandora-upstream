import { describe, expect, it } from 'vitest'
import { deviceText, linkSummary, linkText } from './rings'

describe('关联团伙文案', () => {
  it('设备串读成人话，缺的段不写', () => {
    expect(deviceText('iPhone|390x844@3|6|Asia/Shanghai')).toBe('iPhone · 屏幕 390x844@3 · 6 核 · Asia/Shanghai')
    expect(deviceText('|1920x1080|0|')).toBe('屏幕 1920x1080')
  })

  it('连线说明与摘要', () => {
    const sig = { kind: 'signup_ip' as const, ip: '198.51.100.1', device: '', accounts: 2 }
    const dev = { kind: 'device_ip' as const, ip: '', device: 'Win32|1920x1080|8|Asia/Shanghai', accounts: 3 }
    expect(linkText(sig)).toBe('同注册 IP 198.51.100.1 · 2 个账号')
    expect(linkText(dev)).toBe('同设备同 IP （IP 解不开） · 3 个账号 · Win32 · 屏幕 1920x1080 · 8 核 · Asia/Shanghai')
    expect(linkSummary([sig, dev, dev])).toBe('同注册 IP ×1、同设备同 IP ×2')
    expect(linkSummary([dev])).toBe('同设备同 IP ×1')
  })
})
