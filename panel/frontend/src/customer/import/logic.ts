import { appStoreUrl, type Device } from '../screens/common/clients'

// ---------------------------------------------------------------------------
// 订阅导入页（浏览器打开订阅链接时，Go 的 subscription/handler/import_page.go 下发）：页面数据由服务端写进
// <script type="application/json" id="import-data">，键名照 Go 的 importPageData。这里只放纯函数，组件在 ImportPage.tsx。
// 深链与各设备的 App 名单直接用用户端「添加到 App」的 clients.ts，两边只有一份。
// ---------------------------------------------------------------------------
export interface ImportData {
  /** 页面标题：订阅备注，没有用站点名（分销订阅是品牌名） */
  title: string
  plan: string
  /** App 里显示的配置名 */
  profile: string
  link: string
  /** Shadowrocket 完整 .conf 链接；普通订阅仍使用 link */
  shadowrocket_config_link: string
  used: number
  /** 0 = 不限量 */
  total: number
  /** 到期日（站点时区，到日）；永久是「长期有效」；分销待激活是「第一次…开始计时」 */
  expire_text: string
  expired: boolean
  pending: boolean
  /** 订阅链接暂停中（12-08）：App 更新不到节点，到期日不变 */
  paused: boolean
  renew_url: string
  shortlink_url: string
  telegram_url: string
  /** 分销商的品牌简介与介绍（只有分销导入页有；纯文字，网址不变成链接） */
  tagline: string
  intro: string
}

// 配置是远程 .conf，不使用节点订阅的 sub:// 与 base64 包装。
export function shadowrocketConfigScheme(raw: string): string | null {
  if (!raw) return null
  try {
    const url = new URL(raw)
    if (url.protocol !== 'https:' || url.username || url.password || url.hash || url.searchParams.get('target') !== 'shadowrocket-config') return null
    return `shadowrocket://config/add/${url.href}`
  } catch {
    return null
  }
}

const str = (v: unknown) => (typeof v === 'string' ? v : '')
const num = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) && v > 0 ? v : 0)

/** 读服务端写进页面的数据；形状不对的字段按空值处理，不让整页白屏 */
export function readData(raw: unknown): ImportData {
  const o = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
  return {
    title: str(o.title),
    plan: str(o.plan),
    profile: str(o.profile),
    link: str(o.link),
    shadowrocket_config_link: httpsOnly(o.shadowrocket_config_link),
    used: num(o.used),
    total: num(o.total),
    expire_text: str(o.expire_text),
    expired: o.expired === true,
    pending: o.pending === true,
    paused: o.paused === true,
    renew_url: httpsOnly(o.renew_url),
    shortlink_url: httpsOnly(o.shortlink_url),
    telegram_url: httpsOnly(o.telegram_url),
    tagline: str(o.tagline),
    intro: str(o.intro),
  }
}

/** 页面上要变成链接的地址只收 http(s)：服务端已校验，这里再挡一道 javascript: 之类 */
function httpsOnly(v: unknown): string {
  const s = str(v)
  try {
    const u = new URL(s)
    return u.protocol === 'https:' || u.protocol === 'http:' ? u.href : ''
  } catch {
    return ''
  }
}

/** 进度条的值（0–1）；不限量没有进度条 */
export const usageRatio = (d: Pick<ImportData, 'used' | 'total'>): number | null => (d.total > 0 ? Math.min(1, d.used / d.total) : null)

/** 到期一行：日期写「… 到期」，长期有效、待激活的说法原样写 */
export const expiryText = (d: Pick<ImportData, 'expire_text' | 'pending'>) =>
  d.pending || !/^\d{4}-\d{2}-\d{2}$/.test(d.expire_text) ? d.expire_text : `${d.expire_text} 到期`

// 统计里认的 App 代号（Go service.ImportApps）与有官方图标的 App（icons/<代号>.webp）
const APP_KEYS: Readonly<Record<string, string>> = {
  'Clash Verge': 'clash-verge',
  'Clash Meta for Android': 'clash-meta-android',
  'Clash Mi': 'clash-mi',
  Shadowrocket: 'shadowrocket',
  Stash: 'stash',
  '星拓 Nextin': 'nextin',
  Hiddify: 'hiddify',
  'sing-box': 'sing-box',
}

export const appKey = (app: string): string | null => APP_KEYS[app] ?? null

/** 手机上点了「添加」、App 没被拉起来：iOS Safari 会弹「网址无效」，安卓什么都不发生 */
export const isPhone = (d: Device) => d === 'ios' || d === 'android'

/**
 * 没拉起 App 时的提示（PR #173）：页面判断不了「没装」还是「装了但取消了打开」，所以两种都说，不断言没装。
 * iOS Safari 会弹「网址无效」，iOS 才提这一句并给 App Store 下载页；中间的链接由页面插在 lead 与 tail 之间。
 */
export function missHint(app: string, here: Device): { lead: string; store: { url: string; label: string } | null; tail: string } {
  const ios = here === 'ios'
  const url = ios ? appStoreUrl(app) : null
  return {
    lead: `没打开 ${app}${ios ? '，或提示网址无效' : ''}？还没装的话`,
    store: url ? { url, label: `去 App Store 下载 ${app}` } : null,
    tail: `${url ? '' : '先装好再点一次'}；已经装了，复制上面的链接到 App 里手动添加。`,
  }
}

/** 链接里的域名（不带协议、路径与端口以外的部分），和尾号一起显示：认得出是哪家，又不露令牌 */
export const linkHost = (link: string) => link.replace(/^https?:\/\//, '').replace(/[/?#].*$/, '')

/** 链接尾号（与用户端的「链接 ····a3f9」同样只露最后 4 位） */
export const linkTail = (link: string) => link.replace(/[?#].*$/, '').slice(-4)
