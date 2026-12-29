import { describe, expect, it } from 'vitest'
import { appDownload } from '../screens/common/apps'
import { expiringSoon, expiryText, inAppBrowser, linkHost, linkTail, missHint, readData, trafficLeft } from './logic'

describe('订阅导入页', () => {
  it('聊天软件的内置浏览器要提示换浏览器，独立浏览器不提示', () => {
    const inApp = [
      'Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 MicroMessenger/8.0.50 NetType/WIFI',
      'Mozilla/5.0 (Linux; Android 12; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/101 Mobile Safari/537.36 MQQBrowser/6.2 TBS/046613 MicroMessenger/8.0.47',
      'Mozilla/5.0 (Linux; Android 13; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/109 Mobile Safari/537.36 MQQBrowser/6.2 TBS/046805 V1_AND_SQ_8.9.80 QQ/8.9.80.12440',
      'Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 DingTalk/7.5.0',
    ]
    const browsers = [
      'Mozilla/5.0 (iPad; CPU iPhone OS 27_2_1 like Mac OS X; zh-cn) AppleWebKit/601.1.46 (KHTML, like Gecko) Mobile/24B156 Quark/10.21.3.688 Mobile',
      'Mozilla/5.0 (Linux; U; Android 13; zh-cn) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/109 MQQBrowser/14.5 Mobile Safari/537.36',
      'Mozilla/5.0 (iPad; CPU OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1',
    ]
    for (const ua of inApp) expect(inAppBrowser(ua), ua).toBe(true)
    for (const ua of browsers) expect(inAppBrowser(ua), ua).toBe(false)
  })

  it('读服务端数据：页面上会变成链接的地址只收 http(s)', () => {
    const d = readData({ title: 'x', renew_url: 'javascript:alert(1)', telegram_url: 'https://t.me/g', telegram_label: 7, shop_renew_url: 'javascript:alert(1)', days_left: '3', shortlink_url: 'data:text/html,x', used: -1, total: 'big' })
    expect(d).toMatchObject({ title: 'x', renew_url: '', telegram_url: 'https://t.me/g', telegram_label: '', shop_renew_url: '', days_left: 0, shortlink_url: '', used: 0, total: 0, expired: false })
    expect(readData(null).link).toBe('')
    // 分销商的店铺可以只有 http（00255）
    expect(readData({ shop_renew_url: 'http://shop.example.test/renew?gid=5' }).shop_renew_url).toBe('http://shop.example.test/renew?gid=5')
  })

  it('后台「客户端下载」：只收 https，填了用后台的，没填用官方地址', () => {
    const d = readData({
      downloads: [
        { platform: 'ios', name: 'Shadowrocket', url: 'https://mirror.example.test/sr' },
        { platform: 'android', name: 'Hiddify', url: 'http://mirror.example.test/h' },
        { platform: 'android', name: 'Clash Meta', url: 'javascript:alert(1)' },
        { platform: 'tv', name: 'x', url: 'https://mirror.example.test/x' },
        'junk',
      ],
    })
    expect(d.downloads).toEqual([{ platform: 'ios', name: 'Shadowrocket', url: 'https://mirror.example.test/sr' }])
    expect(readData({ downloads: 'x' }).downloads).toEqual([])
    expect(appDownload(d.downloads, 'ios', 'Shadowrocket')).toBe('https://mirror.example.test/sr')
    expect(appDownload(d.downloads, 'android', 'Hiddify')).toMatch(/^https:\/\/github\.com\//)
  })

  it('用量与到期的说法', () => {
    expect(trafficLeft({ used: 30, total: 100 })).toEqual({ bytes: 70, ratio: 0.7 })
    expect(trafficLeft({ used: 150, total: 100 })).toEqual({ bytes: 0, ratio: 0 })
    expect(trafficLeft({ used: 5, total: 0 })).toBeNull()
    expect(expiryText({ expire_text: '2027-01-02', pending: false, days_left: 8 })).toBe('2027-01-02 到期')
    expect(expiryText({ expire_text: '2027-01-02', pending: false, days_left: 7 })).toBe('还剩 7 天')
    expect(expiryText({ expire_text: '长期有效', pending: false, days_left: 0 })).toBe('长期有效')
    expect(expiryText({ expire_text: '第一次在 App 里更新后开始计时', pending: true, days_left: 0 })).toBe('第一次在 App 里更新后开始计时')
    expect([0, 1, 7, 8].map((days_left) => expiringSoon({ days_left }))).toEqual([false, true, true, false])
  })

  it('没拉起 App：先指到「下载」，也告诉已装的人怎么手动添加；只有 iOS 提「网址无效」', () => {
    expect(missHint('Shadowrocket', 'ios')).toContain('网址无效')
    expect(missHint('Hiddify', 'android')).not.toContain('网址无效')
    for (const hint of [missHint('Shadowrocket', 'ios'), missHint('Hiddify', 'android')]) {
      expect(hint).toContain('「下载」')
      expect(hint).toContain('手动添加')
    }
  })

  it('链接只露域名和最后 4 位，令牌不出现', () => {
    const link = 'https://sub.example.test:8443/0123456789ab/AbCdEfGhIjKlMnOpQrSt?flag=clash'
    expect(linkHost(link)).toBe('sub.example.test:8443')
    expect(linkHost(link)).not.toContain('0123456789ab')
    expect(linkTail('https://sub.example.test/0123456789ab/AbCdEfGhIjKlMnOpQrSt')).toBe('QrSt')
    expect(linkTail('https://sub.example.test/0123456789ab/AbCdEfGhIjKlMnOpWxYz?flag=clash')).toBe('WxYz')
  })
})
