// 订阅导入页的开发期夹具（src/customer/import/main.tsx 在 vite serve 下用）：/import/import.html?s=<场景>。
// 键名照 Go subscription/handler/import_page.go 的 importPageData；域名用保留域，令牌是虚构的。
const base = {
  title: '示例云',
  plan: '标准版',
  profile: '示例云 · 标准版',
  link: 'https://sub.example.test/0123456789ab/AbCdEfGhIjKlMnOpQrSt',
  used: 32 * 2 ** 30,
  total: 100 * 2 ** 30,
  expire_text: '2027-01-02',
  expired: false,
  pending: false,
  renew_url: '',
  shortlink_url: 'https://short.example.test/',
  telegram_url: 'https://t.me/example_group',
  intro: '',
  about: '',
}

const SCENES: Record<string, Partial<typeof base>> = {
  default: {},
  expired: { expired: true, renew_url: 'https://example.test/#/checkout?renew=x', used: 96 * 2 ** 30 },
  unlimited: { total: 0, title: '妈妈的 iPad', expire_text: '长期有效', shortlink_url: '', telegram_url: '' },
  reseller: { title: '星河加速', profile: '星河加速', pending: true, expire_text: '第一次在 App 里更新后开始计时', shortlink_url: '',
    intro: '稳定好用，晚高峰不掉线', about: '售后找群里客服，工作日 10 点到 22 点在线。\n换设备记得先在旧设备退出。' },
}

export function importFixture(scene: string | null) {
  return { ...base, ...(SCENES[scene ?? 'default'] ?? {}) }
}
