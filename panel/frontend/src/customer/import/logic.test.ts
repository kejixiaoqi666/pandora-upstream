import { describe, expect, it } from 'vitest'
import { appLink, CLIENTS, type Device } from '../screens/common/clients'
import { appKey, expiryText, linkHost, linkTail, missHint, readData, shadowrocketConfigScheme, usageRatio } from './logic'

const allApps = (d: Device) => [...CLIENTS[d].top, ...CLIENTS[d].rest]

it('小火箭配置与节点订阅分开，缺少 HTTPS 配置时只保留原入口', () => {
  const url = 'https://example.test/sub/demo.conf?target=shadowrocket-config'
  expect(shadowrocketConfigScheme(url)).toBe(`shadowrocket://config/add/${url}`)
  expect(appLink('Shadowrocket', 'https://example.test/sub/demo', 'Demo', 'ios')).toMatch(/^shadowrocket:\/\/add\/sub:\/\//)
  for (const bad of ['', 'bad', 'javascript:alert(1)', url.replace('https:', 'http:'), url.slice(0, url.indexOf('?')), url + '#fragment']) {
    expect(shadowrocketConfigScheme(bad)).toBeNull()
  }
})

describe('订阅导入页', () => {
  it('读服务端数据：页面上会变成链接的地址只收 http(s)', () => {
    const d = readData({ title: 'x', renew_url: 'javascript:alert(1)', telegram_url: 'https://t.me/g', shortlink_url: 'data:text/html,x', used: -1, total: 'big' })
    expect(d).toMatchObject({ title: 'x', renew_url: '', telegram_url: 'https://t.me/g', shortlink_url: '', shadowrocket_config_link: '', used: 0, total: 0, expired: false })
    expect(readData({ shadowrocket_config_link: 'javascript:alert(1)' }).shadowrocket_config_link).toBe('')
    expect(readData({ shadowrocket_config_link: 'https://sub.example.test/a/b?target=shadowrocket-config' }).shadowrocket_config_link).toContain('target=shadowrocket-config')
    expect(readData(null).link).toBe('')
  })

  it('用量与到期的说法', () => {
    expect(usageRatio({ used: 150, total: 100 })).toBe(1)
    expect(usageRatio({ used: 5, total: 0 })).toBeNull()
    expect(expiryText({ expire_text: '2027-01-02', pending: false })).toBe('2027-01-02 到期')
    expect(expiryText({ expire_text: '长期有效', pending: false })).toBe('长期有效')
    expect(expiryText({ expire_text: '第一次在 App 里更新后开始计时', pending: true })).toBe('第一次在 App 里更新后开始计时')
  })

  it('没拉起 App：只有 iOS 给 App Store 下载页、提「网址无效」，查不到 ID 的不给；都告诉已装的人怎么手动添加', () => {
    const say = (h: ReturnType<typeof missHint>) => h.lead + (h.store?.label ?? '') + h.tail
    const ios = missHint('Shadowrocket', 'ios')
    expect(ios.store).toEqual({ url: 'https://apps.apple.com/app/id932747118', label: '去 App Store 下载 Shadowrocket' })
    expect(say(ios)).toContain('网址无效')
    const android = missHint('Shadowrocket', 'android')
    expect(android.store).toBeNull()
    expect(say(android)).not.toContain('网址无效')
    expect(missHint('sing-box', 'ios').store).toBeNull()
    for (const h of [ios, android, missHint('sing-box', 'ios')]) {
      expect(say(h)).toContain('手动添加')
      expect(say(h)).not.toContain('多半')
    }
  })

  it('统计代号与 Go 的 ImportApps 对得上，各设备推荐的第一个都能直接添加', () => {
    const goApps = ['clash-verge', 'clash-meta-android', 'clash-mi', 'shadowrocket', 'stash', 'nextin', 'hiddify', 'sing-box']
    const keys = (['ios', 'android', 'mac', 'windows'] as const).flatMap((d) => allApps(d).map((a) => appKey(a.name)))
    expect([...new Set(keys.filter(Boolean))].sort()).toEqual([...goApps].sort())
    for (const d of ['ios', 'android', 'mac', 'windows'] as const) expect(appLink(allApps(d)[0]!.name, 'https://s.example.test/a/b', 'n', d)).not.toBeNull()
  })

  it('链接只露域名和最后 4 位，令牌不出现', () => {
    const link = 'https://sub.example.test:8443/0123456789ab/AbCdEfGhIjKlMnOpQrSt?flag=clash'
    expect(linkHost(link)).toBe('sub.example.test:8443')
    expect(linkHost(link)).not.toContain('0123456789ab')
    expect(linkTail('https://sub.example.test/0123456789ab/AbCdEfGhIjKlMnOpQrSt')).toBe('QrSt')
    expect(linkTail('https://sub.example.test/0123456789ab/AbCdEfGhIjKlMnOpWxYz?flag=clash')).toBe('WxYz')
  })
})
