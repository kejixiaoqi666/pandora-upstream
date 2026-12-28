import { trimDecimals } from '../../../core/format'
import type { AppName } from './apps'

// ---------------------------------------------------------------------------
// 添加到 App（原型第 6 节）：设备、各设备推荐哪几个 App（CLIENTS）、转发给别人的说明。链接本身按 UA 自动出格式（subscription/render.go）。
// 每个 App 的图标代号、下载、唤起链接在 apps.ts 的 APPS（一张表）。
// ---------------------------------------------------------------------------
export type Device = 'ios' | 'android' | 'mac' | 'windows'
export const DEVICES: readonly Device[] = ['ios', 'android', 'mac', 'windows']

/** 选设备的分段（添加到 App、订阅导入页）：短，四项一排在 320 宽的手机上也放得下 */
export const DEVICE_LABEL: Readonly<Record<Device, string>> = { ios: 'iPhone', android: '安卓', mac: 'Mac', windows: 'Windows' }
/** 「你的设备」一类说法（更新教程） */
export const DEVICE_SAY: Readonly<Record<Device, string>> = { ios: 'iPhone / iPad', android: '安卓手机', mac: 'Mac 电脑', windows: 'Windows 电脑' }
/** 转发说明里的设备：「在 iPhone 或 iPad 上装…」 */
const OTHER_SAY: Readonly<Record<Device, string>> = { ios: ' iPhone 或 iPad ', android: '安卓手机', mac: ' Mac ', windows: ' Windows 电脑' }
const STORE: Readonly<Record<Device, string>> = { ios: 'App Store 搜索', android: '官网下载', mac: '官网下载', windows: '官网下载' }

export interface ClientApp {
  /** 表里的 App 是 AppName；后台「客户端下载」另加的 App 不在表里 */
  name: string
  /** 名字下面的一句：只写不说就会装错的（设计规范第 8 节）。首推靠排第一、实心按钮，能不能一键添加看按钮，都不再写字 */
  note: string
}

const app = (name: AppName, note = ''): ClientApp => ({ name, note })

/** 按设备推荐：top[0] 是首推（实心按钮），页面上 top 与 rest 连着全部列出、不折叠 */
export const CLIENTS: Readonly<Record<Device, { top: readonly ClientApp[]; rest: readonly ClientApp[] }>> = {
  ios: {
    // 星拓和帮助中心的苹果教程是同一个首推（xiaobai 12-25 定）
    top: [app('星拓 Nextin'), app('Shadowrocket')],
    rest: [app('Stash'), app('Clash Mi'), app('Quantumult X'), app('Loon'), app('sing-box')],
  },
  android: {
    // FlClash 和帮助中心的安卓教程是同一个首推；它只有分架构的包，老手机装不上的用下面那个
    top: [app('FlClash'), app('Clash Meta for Android', '老手机也能装')],
    rest: [app('Hiddify'), app('Clash Mi'), app('v2rayNG'), app('sing-box')],
  },
  mac: {
    top: [app('Clash Verge')],
    // App Store 里是 iPad 版跑在 Mac 上：只有 M 系列芯片、macOS 12 起能装
    rest: [app('Clash Mi'), app('Hiddify'), app('Stash'), app('星拓 Nextin', '仅 M 系列芯片'), app('sing-box')],
  },
  windows: {
    top: [app('Clash Verge')],
    rest: [app('Clash Mi'), app('Hiddify'), app('v2rayN'), app('sing-box')],
  },
}

/** 按 UA 猜这台设备（iPadOS 的桌面 UA 靠触点数认出来） */
export function detectDevice(ua: string, touchPoints = 0): Device {
  if (/iPhone|iPad|iPod/.test(ua) || (/Macintosh/.test(ua) && touchPoints > 1)) return 'ios'
  if (/Android/.test(ua)) return 'android'
  if (/Windows/.test(ua)) return 'windows'
  return 'mac'
}

/** 给别人添加时按备注名猜对方的设备：「妈妈的 iPad」→ iPhone / iPad；猜不出按最常见的 iPhone */
export function guessDeviceFromName(label: string | null): Device {
  const name = label ?? ''
  if (/iPad|iPhone|苹果/i.test(name)) return 'ios'
  if (/安卓|华为|小米|OPPO|vivo|荣耀|三星/i.test(name)) return 'android'
  if (/Mac/i.test(name)) return 'mac'
  if (/电脑|Windows|PC/i.test(name)) return 'windows'
  return 'ios'
}

/** 发给对方的说明：按对方的设备给 App，最后是链接；download 是后台填的这个 App 的下载地址，有就写它，没有写到哪里找 */
export function shareMessage(device: Device, url: string, download: string | null = null): string {
  const app = CLIENTS[device].top[0]!.name
  const where = download ? `下载地址 ${download}` : STORE[device]
  return `在${OTHER_SAY[device]}上装 ${app}（${where}）→ 打开下面这条链接 → 点「添加」。\n${url}`
}

// 节点 type（module/node 的 protocol/schema.go 的 13 个稳定协议）→ 展示名；未知的原样显示
const PROTOCOLS: Readonly<Record<string, string>> = {
  anytls: 'AnyTLS',
  http: 'HTTP',
  hysteria2: 'Hysteria2',
  juicity: 'Juicity',
  mieru: 'Mieru',
  naive: 'NaïveProxy',
  shadowsocks: 'Shadowsocks',
  shadowtls: 'ShadowTLS',
  socks: 'SOCKS',
  trojan: 'Trojan',
  tuic: 'TUIC',
  vless: 'VLESS',
  vmess: 'VMess',
}

export const protocolLabel = (protocol: string) => PROTOCOLS[protocol.toLowerCase()] ?? protocol

/** 倍率标签：1 倍不显示，其余「×1.5」 */
export function rateLabel(rate: number): string | null {
  if (!Number.isFinite(rate) || rate === 1) return null
  return `×${trimDecimals(rate, 2)}`
}
