import { appStoreUrl, CLIENTS, type ClientApp, type Device } from '../screens/common/clients'
import { compactBytes as bytes } from '../screens/common/traffic'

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
  used: number
  /** 0 = 不限量 */
  total: number
  /** 到期日（站点时区，到日）；永久是「长期有效」；分销待激活是「第一次…开始计时」 */
  expire_text: string
  expired: boolean
  pending: boolean
  renew_url: string
  shortlink_url: string
  telegram_url: string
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
    expire_text: str(o.expire_text),
    expired: o.expired === true,
    pending: o.pending === true,
    renew_url: httpsOnly(o.renew_url),
    shortlink_url: httpsOnly(o.shortlink_url),
    telegram_url: httpsOnly(o.telegram_url),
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

/** 用量一行：「已用 32 GB，共 100 GB」/「已用 3 GB，不限量」 */
export const usageText = (d: Pick<ImportData, 'used' | 'total'>) => `已用 ${bytes(d.used)}，${d.total > 0 ? `共 ${bytes(d.total)}` : '不限量'}`

/** 进度条的值（0–1）；不限量没有进度条 */
export const usageRatio = (d: Pick<ImportData, 'used' | 'total'>): number | null => (d.total > 0 ? Math.min(1, d.used / d.total) : null)

/** 到期一行：日期写「… 到期」，长期有效、待激活的说法原样写 */
export const expiryText = (d: Pick<ImportData, 'expire_text' | 'pending'>) =>
  d.pending || !/^\d{4}-\d{2}-\d{2}$/.test(d.expire_text) ? d.expire_text : `${d.expire_text} 到期`

/** 这台设备上列的 App：推荐的在前，其余接在后面 */
export const appsFor = (device: Device): readonly ClientApp[] => [...CLIENTS[device].top, ...CLIENTS[device].rest]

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

/** 没拉起 App 时的提示；iOS 给 App Store 下载页（PR #173） */
export function missHint(app: string, here: Device): { text: string; store: string | null } {
  return { text: `没打开 ${app}？多半是还没装，装好回来再点一次。`, store: here === 'ios' ? appStoreUrl(app) : null }
}

/** 链接尾号（与用户端的「链接 ····a3f9」同样只露最后 4 位） */
export const linkTail = (link: string) => link.replace(/[?#].*$/, '').slice(-4)
