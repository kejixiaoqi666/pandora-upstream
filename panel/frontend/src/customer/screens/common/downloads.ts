import { useQuery } from '@tanstack/react-query'
import { z } from 'zod'
import { useApi } from '../../../shell/runtime'
import { DEVICES, type Device } from './clients'

// ---------------------------------------------------------------------------
// GET v1/client-downloads（匿名，Go settings/handler 的 clientDownloads）：后台「客户端下载」填的各系统 App 官方下载页。
// 后端读出时已按写入规则过滤；这里再挡一道，因为地址会变成页面上的链接：只认识的系统、只要 https。
// 读不到（出错、没配）就当没有下载入口，不挡「添加到 App」。取数的钩子是下面的 useClientDownloads（放在这里而不是 customer/queries.ts：那里在首屏入口里，会把 clients.ts 一起拉进首屏）。
// ---------------------------------------------------------------------------
export const downloadsSchema = z.object({
  apps: z.array(z.object({ platform: z.string(), name: z.string(), url: z.string() })),
})

export interface AppDownload {
  platform: Device
  name: string
  url: string
}

/** 只在「添加到 App」里取，读不到就是没有下载入口，不挡「添加到 App」，所以不重试 */
export function useClientDownloads() {
  const api = useApi()
  return useQuery({
    queryKey: ['customer', 'client-downloads'],
    queryFn: ({ signal }) => api.get('v1/client-downloads', downloadsSchema, { auth: false, signal }),
    select: (d) => usableDownloads(d.apps),
    staleTime: 5 * 60_000,
    retry: false,
  })
}

const isDevice = (v: string): v is Device => (DEVICES as readonly string[]).includes(v)

/** 只留认得的系统与 https 网页地址 */
export function usableDownloads(apps: ReadonlyArray<{ platform: string; name: string; url: string }>): AppDownload[] {
  const out: AppDownload[] = []
  for (const a of apps) {
    if (!isDevice(a.platform) || !a.name.trim()) continue
    let u: URL
    try {
      u = new URL(a.url)
    } catch {
      continue
    }
    if (u.protocol !== 'https:' || u.hostname === '' || u.username !== '' || u.password !== '') continue
    out.push({ platform: a.platform, name: a.name.trim(), url: u.href })
  }
  return out
}

const sameName = (a: string, b: string) => a.trim().toLowerCase() === b.trim().toLowerCase()

/** 这台设备上某个 App 的下载地址；没配返回 null */
export function downloadFor(list: readonly AppDownload[], device: Device, app: string): string | null {
  return list.find((d) => d.platform === device && sameName(d.name, app))?.url ?? null
}

/** 后台填了、但不在推荐名单里的 App（别的客户端、自家打包版）：列在「其他 App」里，只给下载入口 */
export function extraDownloads(list: readonly AppDownload[], device: Device, known: readonly string[]): AppDownload[] {
  return list.filter((d) => d.platform === device && !known.some((k) => sameName(k, d.name)))
}
