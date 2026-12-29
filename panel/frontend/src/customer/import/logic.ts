import { type AppDownload, usableDownloads } from '../screens/common/apps'
import type { Device } from '../screens/common/clients'

// ---------------------------------------------------------------------------
// 订阅导入页（浏览器打开订阅链接时，Go 的 subscription/handler/import_page.go 下发）：页面数据由服务端写进
// <script type="application/json" id="import-data">，键名照 Go 的 importPageData。这里只放纯函数，组件在 ImportPage.tsx。
// App 的图标代号、下载、深链在用户端的 screens/common/apps.ts，各设备推荐哪几个在 clients.ts，两边只有一份。
// ---------------------------------------------------------------------------
export interface ImportData {
  /** 页面标题：订阅备注，没有用站点名（分销订阅是品牌名） */
  title: string
  plan: string
  /** App 里显示的配置名 */
  profile: string
  link: string
  used: number
  /** 0 = 不限量 */
  total: number
  /** 本期时间还剩的占比 0–1（均速线）；0 = 不画：一次性套餐、不限量、待激活、已到期 */
  time_left: number
  /** 到期日（站点时区，到日）；永久是「长期有效」；分销待激活是「第一次…开始计时」 */
  expire_text: string
  /** 离到期还有几天（不满一天算一天）；永久、待激活、已到期是 0 */
  days_left: number
  expired: boolean
  pending: boolean
  /** 订阅链接暂停中（12-08）：App 更新不到节点，到期日不变 */
  paused: boolean
  renew_url: string
  shortlink_url: string
  telegram_url: string
  /** 加群按钮文字（分销商可改）；空用缺省的「加入 Telegram 群」 */
  telegram_label: string
  /** 分销商自己店铺的续费页（只有分销导入页有，这份能续才给）；付完款要把订阅链接发给店家 */
  shop_renew_url: string
  /** 分销商的品牌简介与介绍（只有分销导入页有；纯文字，网址不变成链接） */
  tagline: string
  intro: string
  /** 后台「客户端下载」填的地址（服务端只下发 https）；没填的 App 用官方地址 */
  downloads: AppDownload[]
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
    used: num(o.used),
    total: num(o.total),
    time_left: Math.min(1, num(o.time_left)),
    expire_text: str(o.expire_text),
    days_left: num(o.days_left),
    expired: o.expired === true,
    pending: o.pending === true,
    paused: o.paused === true,
    renew_url: httpsOnly(o.renew_url),
    shortlink_url: httpsOnly(o.shortlink_url),
    telegram_url: httpsOnly(o.telegram_url),
    telegram_label: str(o.telegram_label).trim(),
    shop_renew_url: httpsOnly(o.shop_renew_url),
    tagline: str(o.tagline),
    intro: str(o.intro),
    downloads: usableDownloads(
      (Array.isArray(o.downloads) ? o.downloads : []).map((d) => {
        const r = (d && typeof d === 'object' ? d : {}) as Record<string, unknown>
        return { platform: str(r.platform), name: str(r.name), url: str(r.url) }
      }),
    ),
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

/** 剩余流量（字节）与占总量的比例（0–1，进度条画它，和我的套餐同一方向）；不限量为 null */
export function trafficLeft(d: Pick<ImportData, 'used' | 'total'>): { bytes: number; ratio: number } | null {
  if (d.total <= 0) return null
  const bytes = Math.max(0, d.total - d.used)
  return { bytes, ratio: bytes / d.total }
}

/** 快到期：7 天内。这时「去续费」变成这一屏的主按钮 */
const SOON_DAYS = 7
export const expiringSoon = (d: Pick<ImportData, 'days_left'>) => d.days_left > 0 && d.days_left <= SOON_DAYS

/** 到期一行：快到期写还剩几天，日期写「… 到期」，长期有效、待激活的说法原样写 */
export const expiryText = (d: Pick<ImportData, 'expire_text' | 'pending' | 'days_left'>) => {
  if (expiringSoon(d)) return `还剩 ${d.days_left} 天`
  return d.pending || !/^\d{4}-\d{2}-\d{2}$/.test(d.expire_text) ? d.expire_text : `${d.expire_text} 到期`
}

/** 手机上点了「添加」、App 没被拉起来：iOS Safari 会弹「网址无效」，安卓什么都不发生 */
export const isPhone = (d: Device) => d === 'ios' || d === 'android'

// 聊天软件的内置浏览器：拦着跳到 App 的链接，「导入」点了没反应，要先换到系统浏览器（右上角菜单里有）。
// QQ 只认「QQ/」：QQ 浏览器（MQQBrowser、QQBrowser）是独立浏览器，安卓微信的 UA 里也带 MQQBrowser，但有 MicroMessenger。
const IN_APP = /micromessenger|wxwork|\bqq\/|dingtalk|lark\/|feishu|weibo|alipayclient/i

export const inAppBrowser = (ua: string) => IN_APP.test(ua)

/**
 * 没拉起 App 时的提示（PR #173）：页面判断不了「没装」还是「装了但取消了打开」，所以两种都说，不断言没装。
 * iOS Safari 会弹「网址无效」，iOS 才提这一句。
 */
export const missHint = (app: string, here: Device) =>
  `没打开 ${app}${here === 'ios' ? '，或提示网址无效' : ''}？还没装的话，先点它旁边的「下载」，装好再点一次「导入」；已经装了，复制上面的链接到 App 里手动添加。`

/** 链接里的域名（不带协议、路径与端口以外的部分），和尾号一起显示：认得出是哪家，又不露令牌 */
export const linkHost = (link: string) => link.replace(/^https?:\/\//, '').replace(/[/?#].*$/, '')

/** 链接尾号（与用户端的「链接 ····a3f9」同样只露最后 4 位） */
export const linkTail = (link: string) => link.replace(/[?#].*$/, '').slice(-4)
