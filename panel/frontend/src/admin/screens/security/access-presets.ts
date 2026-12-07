import { useSyncExternalStore } from 'react'
import { ACCESS_VIEWS, type AccessFilter, type AccessView } from './access'

// 访问日志的筛选预设（2026-11-10 第 3 批，对照订阅网关的「常用筛选」）。
// 存 localStorage：只有分段、IP、账号片段这些筛选条件，不含令牌与口令；按浏览器各存各的，不同步到服务端。

export const PRESETS_STORAGE_KEY = 'pandora-admin-access-presets'
export const PRESETS_MAX = 10
const NAME_MAX = 20
const FIELD_MAX = 200

export interface AccessPreset {
  name: string
  filter: AccessFilter
}

const VIEWS = new Set<string>(ACCESS_VIEWS.map(([v]) => v))

function str(v: unknown, max: number): string | null {
  return typeof v === 'string' && v.length <= max ? v : null
}

/** 解析存储里的预设：形状不对的条目丢掉，最多 PRESETS_MAX 条 */
export function parsePresets(raw: string | null): AccessPreset[] {
  if (!raw) return []
  let data: unknown
  try {
    data = JSON.parse(raw)
  } catch {
    return []
  }
  if (!Array.isArray(data)) return []
  const out: AccessPreset[] = []
  for (const it of data as unknown[]) {
    if (typeof it !== 'object' || it === null) continue
    const o = it as Record<string, unknown>
    const name = str(o.name, NAME_MAX)?.trim()
    const view = str(o.view, 40)
    const ip = str(o.ip, FIELD_MAX)
    const user = str(o.user, FIELD_MAX)
    if (!name || view === null || !VIEWS.has(view) || ip === null || user === null) continue
    if (out.some((p) => p.name === name)) continue
    out.push({ name, filter: { view: view as AccessView, ip, user } })
    if (out.length >= PRESETS_MAX) break
  }
  return out
}

export function serializePresets(list: AccessPreset[]): string {
  return JSON.stringify(list.map((p) => ({ name: p.name, view: p.filter.view, ip: p.filter.ip, user: p.filter.user })))
}

/** 预设名的问题；没问题返回 null */
export function presetNameProblem(name: string): string | null {
  const n = name.trim()
  if (!n) return '给预设起个名字'
  if (n.length > NAME_MAX) return `名字最多 ${NAME_MAX} 个字`
  return null
}

/** 加一条：同名的覆盖并挪到最前，超过上限丢最旧的 */
export function addPreset(list: AccessPreset[], name: string, filter: AccessFilter): AccessPreset[] {
  const n = name.trim()
  return [{ name: n, filter: { view: filter.view, ip: filter.ip.trim(), user: filter.user.trim() } }, ...list.filter((p) => p.name !== n)].slice(0, PRESETS_MAX)
}

export function removePreset(list: AccessPreset[], name: string): AccessPreset[] {
  return list.filter((p) => p.name !== name)
}

/** 预设的摘要：分段 + IP + 账号 */
export function presetSummary(f: AccessFilter): string {
  const view = ACCESS_VIEWS.find(([v]) => v === f.view)?.[1] ?? f.view
  return [view, f.ip && `IP ${f.ip}`, f.user && `账号 ${f.user}`].filter(Boolean).join(' · ')
}

const listeners = new Set<() => void>()
let current: AccessPreset[] | null = null

function read(): AccessPreset[] {
  if (current !== null) return current
  try {
    current = parsePresets(window.localStorage.getItem(PRESETS_STORAGE_KEY))
  } catch {
    current = []
  }
  return current
}

export function savePresets(list: AccessPreset[]): void {
  current = list
  try {
    window.localStorage.setItem(PRESETS_STORAGE_KEY, serializePresets(list))
  } catch {
    // 存不进去本页照样能用，只是刷新后没了
  }
  listeners.forEach((notify) => notify())
}

function subscribe(notify: () => void): () => void {
  listeners.add(notify)
  return () => listeners.delete(notify)
}

const EMPTY: AccessPreset[] = []

export function useAccessPresets(): AccessPreset[] {
  return useSyncExternalStore(subscribe, read, () => EMPTY)
}
