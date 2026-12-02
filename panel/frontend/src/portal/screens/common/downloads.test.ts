import { describe, expect, it } from 'vitest'
import { shareMessage } from './clients'
import { downloadFor, extraDownloads, usableDownloads } from './downloads'

const list = usableDownloads([
  { platform: 'ios', name: 'Shadowrocket', url: 'https://apps.example.test/id1' },
  { platform: 'windows', name: 'Clash Verge', url: 'https://example.test/cv.exe' },
  { platform: 'windows', name: 'FlClash', url: 'https://example.test/flclash.exe' },
  { platform: 'mac', name: 'Clash Verge', url: 'https://example.test/cv.dmg' },
])

describe('客户端下载地址', () => {
  it('只留认得的系统和 https 地址，坏的一律丢掉', () => {
    const kept = usableDownloads([
      { platform: 'ios', name: 'A', url: 'https://example.test/a' },
      { platform: 'ios', name: 'B', url: 'http://example.test/b' },
      { platform: 'ios', name: 'C', url: 'javascript:alert(1)' },
      { platform: 'ios', name: 'D', url: 'data:text/html,hi' },
      { platform: 'ios', name: 'E', url: 'https://user:pass@example.test/e' },
      { platform: 'ios', name: ' ', url: 'https://example.test/f' },
      { platform: 'linux', name: 'G', url: 'https://example.test/g' },
      { platform: 'android', name: 'H', url: 'not a url' },
    ])
    expect(kept.map((d) => d.name)).toEqual(['A'])
  })

  it('按系统和名字（不分大小写）找下载地址', () => {
    expect(downloadFor(list, 'ios', 'Shadowrocket')).toBe('https://apps.example.test/id1')
    expect(downloadFor(list, 'ios', 'shadowrocket')).toBe('https://apps.example.test/id1')
    expect(downloadFor(list, 'windows', 'Clash Verge')).toBe('https://example.test/cv.exe')
    expect(downloadFor(list, 'mac', 'Clash Verge')).toBe('https://example.test/cv.dmg')
    expect(downloadFor(list, 'android', 'Clash Verge')).toBeNull()
    expect(downloadFor([], 'ios', 'Shadowrocket')).toBeNull()
  })

  it('不在推荐名单里的 App 单独列出，推荐的不重复列', () => {
    const known = ['Clash Verge', 'Hiddify', 'v2rayN', 'sing-box']
    expect(extraDownloads(list, 'windows', known).map((d) => d.name)).toEqual(['FlClash'])
    expect(extraDownloads(list, 'mac', known)).toEqual([])
    expect(extraDownloads(list, 'android', known)).toEqual([])
  })

  it('发给别人的说明：配了下载地址就写它，没配写到哪里找', () => {
    expect(shareMessage('ios', 'https://p.example.test/s/abc')).toBe(
      '在 iPhone 或 iPad 上装 Shadowrocket（App Store 搜索）→ 打开下面这条链接 → 点「添加」。\nhttps://p.example.test/s/abc',
    )
    expect(shareMessage('ios', 'https://p.example.test/s/abc', downloadFor(list, 'ios', 'Shadowrocket'))).toBe(
      '在 iPhone 或 iPad 上装 Shadowrocket（下载地址 https://apps.example.test/id1）→ 打开下面这条链接 → 点「添加」。\nhttps://p.example.test/s/abc',
    )
  })
})
