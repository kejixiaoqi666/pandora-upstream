import type { DownloadsSettings } from './schemas'

/** 与后端 settings/service/downloads.go 的上限一致 */
export const DOWNLOADS_MAX = 24
export const DOWNLOAD_NAME_MAX = 40
export const DOWNLOAD_URL_MAX = 500

/** 系统：值与用户端 `Device`（customer/screens/common/clients.ts）同值，也是后端 downloadPlatforms */
export const DOWNLOAD_PLATFORMS = [
  { value: 'ios', label: 'iPhone / iPad' },
  { value: 'android', label: '安卓' },
  { value: 'mac', label: 'Mac' },
  { value: 'windows', label: 'Windows' },
] as const

export const PLATFORM_MSG = '系统要选 iPhone / iPad、安卓、Mac、Windows 之一'

export type DownloadApp = DownloadsSettings['apps'][number]

/** 编辑中的一条；key 只给 React 列表用，不提交 */
export interface DownloadDraft extends DownloadApp {
  key: string
}

/** 提交形状：三个字段都去首尾空白，与后端 normalizeDownloadApp 一致 */
export function normalizeDownloads(list: readonly DownloadApp[]): DownloadApp[] {
  return list.map((a) => ({ platform: a.platform.trim(), name: a.name.trim(), url: a.url.trim() }))
}

function sameList(a: readonly DownloadApp[], b: readonly DownloadApp[]): boolean {
  return a.length === b.length && a.every((x, i) => x.platform === b[i]?.platform && x.name === b[i]?.name && x.url === b[i]?.url)
}

/** 整份替换的接口：没动过（draft 为 null）或规整后与已保存的相同时返回 null，不发请求 */
export function downloadsChange(current: DownloadsSettings, draft: readonly DownloadApp[] | null): DownloadsSettings | null {
  if (draft === null) return null
  const apps = normalizeDownloads(draft)
  return sameList(apps, current.apps) ? null : { apps }
}

// eslint-disable-next-line no-control-regex
const CONTROL = /[\u0000-\u001f\u007f-\u009f]/
// eslint-disable-next-line no-control-regex
const SPACE_OR_CONTROL = /[\s\u0000-\u001f\u007f-\u009f]/

/** 地址只放行 https 的网页地址：不带用户名密码、不含空白；文案与后端 downloadURLProblem 一字不差，返回空串表示通过 */
export function downloadUrlProblem(raw: string): string {
  if (raw === '') return '下载地址必填'
  if ([...raw].length > DOWNLOAD_URL_MAX) return '下载地址最多 500 个字符'
  if (SPACE_OR_CONTROL.test(raw)) return '下载地址不能含空格、换行或控制字符'
  let u: URL
  try {
    u = new URL(raw)
  } catch {
    return '下载地址格式不对，要写成 https://… 的完整网址'
  }
  if (u.hostname === '') return '下载地址格式不对，要写成 https://… 的完整网址'
  if (u.protocol !== 'https:') return '下载地址要以 https:// 开头'
  if (u.username !== '' || u.password !== '') return '下载地址不能带用户名或密码'
  return ''
}

/** 前端先校验，键是 apps.<i>.<platform|name|url> 与 apps，与后端 422 的 fields 同键同字；返回 {} 表示通过 */
export function validateDownloads(apps: readonly DownloadApp[]): Record<string, string> {
  const errs: Record<string, string> = {}
  if (apps.length > DOWNLOADS_MAX) errs.apps = '下载地址最多 24 条'
  const seen = new Set<string>()
  for (const [i, a] of apps.entries()) {
    const key = (field: string) => `apps.${i}.${field}`
    if (!DOWNLOAD_PLATFORMS.some((p) => p.value === a.platform)) errs[key('platform')] = PLATFORM_MSG
    if (a.name === '') {
      errs[key('name')] = 'App 名称必填'
    } else if ([...a.name].length > DOWNLOAD_NAME_MAX) {
      errs[key('name')] = 'App 名称最多 40 个字'
    } else if (CONTROL.test(a.name)) {
      errs[key('name')] = 'App 名称不能包含换行或控制字符'
    }
    const urlMsg = downloadUrlProblem(a.url)
    if (urlMsg) errs[key('url')] = urlMsg
    const dup = `${a.platform}\u0000${a.name.toLowerCase()}`
    if (a.name !== '' && seen.has(dup) && !errs[key('name')]) errs[key('name')] = '同一个系统下这个 App 已经有一条了'
    seen.add(dup)
  }
  return errs
}

/** 名字常填 App 的叫法，给用户端按名字对上推荐的 App 用（clients.ts 的 CLIENTS）；这里只给输入框的提示 */
export const DOWNLOAD_NAME_HINT = '填 App 的名字，如 Shadowrocket、Clash Verge；和用户端推荐列表里的名字一致时，下载按钮会出现在那一行'
