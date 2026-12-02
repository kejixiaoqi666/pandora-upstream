import type { QueryClient } from '@tanstack/react-query'
import type { ComponentType } from 'react'
import type { ApiClient } from '../../core/api'
import { preloadable } from '../../shell/preloadable'
import type { ModuleKey } from '../modules'

/** 页面入参：当前标签（无标签模块为 null）与标签之后剩下的路径段（已解码），如 #/users/list/<id> → rest = [id] */
export interface AdminScreenProps {
  tab: string | null
  rest: string[]
}

type Loader = () => Promise<{ default: ComponentType<AdminScreenProps> }>

// 每个模块一个分包。加载函数单独留着：开机按地址先取当前模块，外框稳定后空闲时预取其余模块，切模块时分包已经在本地，不再出现「骨架 → 内容」的闪一下。
const LOADERS: Readonly<Record<ModuleKey, Loader>> = {
  dash: () => import('./dash'),
  users: () => import('./users'),
  billing: () => import('./billing'),
  plans: () => import('./plans'),
  marketing: () => import('./marketing'),
  reseller: () => import('./reseller'),
  tickets: () => import('./tickets'),
  content: () => import('./content'),
  nodes: () => import('./nodes'),
  servers: () => import('./servers'),
  subscription: () => import('./subscription'),
  payment: () => import('./payment'),
  system: () => import('./system'),
  security: () => import('./security'),
}

const KEYS = Object.keys(LOADERS) as ModuleKey[]
// 同一个模块只真正取一次（失败后忘掉、下次重试，见 shell/preloadable.ts）
const ENTRIES = Object.fromEntries(KEYS.map((key) => [key, preloadable(() => LOADERS[key]().then((m) => m.default))])) as Record<
  ModuleKey,
  ReturnType<typeof preloadable<AdminScreenProps>>
>
const started = new Set<ModuleKey>()
function load(key: ModuleKey): Promise<unknown> {
  started.add(key)
  return ENTRIES[key].preload()
}

export const SCREENS = Object.fromEntries(KEYS.map((key) => [key, ENTRIES[key].Component])) as Record<ModuleKey, ComponentType<AdminScreenProps>>

/**
 * 按地址预取当前模块的分包（认不出的模块按仪表盘，与 modules.ts 的 resolveRoute 同口径；旧地址改写到别的模块的少数情况多取一个包，不影响对错）。
 * 不预取的话，页面分包要等恢复登录回来、外框渲染到页面时才开始下，多走一轮网络。失败不管（真渲染时由页面边界处理）。
 */
export function preloadScreen(hash: string): Promise<unknown> {
  // 只取地址的第一段（#/users/list?x → users）；不引 core/router，登录前的主包里没有它
  const [, head = ''] = hash.replace(/^#/, '').split('?')[0]!.split('/')
  return load(Object.hasOwn(LOADERS, head) ? (head as ModuleKey) : 'dash')
}

/**
 * 首屏稳定后在后台把其余模块的首屏数据取进缓存（目前是节点列表）：之后点进去直接有数据。
 * 只有动态 import，数据预取的代码随各模块分包走；失败不管（真进页面时照常取）。返回取消函数。
 */
export function prefetchScreenData(queryClient: QueryClient, api: ApiClient): () => void {
  let cancelled = false
  const timer = window.setTimeout(() => {
    if (cancelled) return
    void import('./nodes/prefetch').then((m) => (cancelled ? undefined : m.prefetchNodes(queryClient, api))).catch(() => undefined)
  }, PRELOAD_AFTER_MS + 1000)
  return () => {
    cancelled = true
    window.clearTimeout(timer)
  }
}

// 外框挂上后等这么久再开始逐个预取别的模块：首屏的页面分包、字体和接口先走，不和它们抢带宽
const PRELOAD_AFTER_MS = 3000

/** 首屏稳定后，空闲时把还没加载的模块分包都取回来；失败不管（真点进去时由页面边界处理） */
export function preloadScreens(): () => void {
  let i = 0
  let handle = 0
  let keys: ModuleKey[] = []
  const idle = typeof requestIdleCallback === 'function' ? requestIdleCallback : (cb: () => void) => window.setTimeout(cb, 300)
  const cancel = typeof cancelIdleCallback === 'function' ? cancelIdleCallback : window.clearTimeout
  const step = () => {
    const key = keys[i++]
    if (key === undefined) return
    load(key).catch(() => undefined)
    handle = idle(step) as unknown as number
  }
  const start = window.setTimeout(() => {
    keys = KEYS.filter((k) => !started.has(k))
    handle = idle(step) as unknown as number
  }, PRELOAD_AFTER_MS)
  return () => {
    window.clearTimeout(start)
    cancel(handle)
  }
}
