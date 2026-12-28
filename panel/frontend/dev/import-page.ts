// 订阅导入页的开发期夹具（src/customer/import/main.tsx 在 vite serve 下用）：/import/import.html?s=<场景>。
// 键名照 Go subscription/handler/import_page.go 的 importPageData；域名用保留域，令牌是虚构的。
const base = {
  title: '示例云',
  plan: '标准版',
  profile: '示例云 · 标准版',
  link: 'https://sub.example.test/0123456789ab/AbCdEfGhIjKlMnOpQrSt',
  used: 32 * 2 ** 30,
  total: 100 * 2 ** 30,
  time_left: 0.8,
  expire_text: '2027-01-02',
  days_left: 30,
  expired: false,
  pending: false,
  renew_url: '',
  shortlink_url: 'https://short.example.test/',
  telegram_url: 'https://t.me/example_group',
  telegram_label: '',
  shop_renew_url: '',
  tagline: '稳定好用，售后 24 小时在线',
  intro: '使用遇到问题请联系店铺客服。\n换手机：在新手机的 App 里添加订阅链接即可。',
  /** 后台「客户端下载」：默认没填（页面用官方地址） */
  downloads: [] as { platform: string; name: string; url: string }[],
}

const SCENES: Record<string, Partial<typeof base>> = {
  default: {},
  expired: { expired: true, time_left: 0, days_left: 0, renew_url: 'https://example.test/#/checkout?renew=x', used: 96 * 2 ** 30 },
  unlimited: { total: 0, time_left: 0, title: '妈妈的 iPad', expire_text: '长期有效', days_left: 0, shortlink_url: '', telegram_url: '' },
  reseller: {
    title: '星河加速',
    profile: '星河加速',
    pending: true,
    time_left: 0,
    expire_text: '第一次在 App 里更新后开始计时',
    days_left: 0,
    shortlink_url: '',
    telegram_label: '进群领教程，售后找群主',
    // 店家在后台给 Shadowrocket 填了自己的下载地址，页面上「下载」指到这里
    downloads: [{ platform: 'ios', name: 'Shadowrocket', url: 'https://mirror.example.test/shadowrocket' }],
  },
  // 分销商填了自己店铺的续费页：快到期、还早、已到期
  shop: { title: '星河加速', profile: '星河加速', time_left: 0.1, days_left: 3, shortlink_url: '', shop_renew_url: 'https://shop.example.test/renew?gid=5' },
  // 店铺只有 http：打开前提醒没有加密
  shophttp: { title: '星河加速', profile: '星河加速', time_left: 0.1, days_left: 3, shortlink_url: '', shop_renew_url: 'http://shop.example.test/renew?gid=5' },
  shopfar: { title: '星河加速', profile: '星河加速', shortlink_url: '', shop_renew_url: 'https://shop.example.test/renew?gid=5' },
  shopexpired: { title: '星河加速', profile: '星河加速', time_left: 0, days_left: 0, expired: true, shortlink_url: '', shop_renew_url: 'https://shop.example.test/renew?gid=5' },
}

export function importFixture(scene: string | null) {
  return { ...base, ...(SCENES[scene ?? 'default'] ?? {}) }
}
