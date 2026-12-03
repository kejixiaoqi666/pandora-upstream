import type { ComponentType } from 'react'
import { preloadable } from '../../shell/preloadable'
import type { PageKey } from '../pages'

/** 页面入参：页面之后剩下的路径段（已解码），如 #/orders/<订单 id> → rest = [订单 id]；查询串用 core/router 的 useHashLocation 读 */
export interface CustomerScreenProps {
  rest: string[]
}

type Loader = () => Promise<{ default: ComponentType<CustomerScreenProps> }>

// 每个页面一个分包。加载函数单独留着：开机时入口按地址先取当前页的分包，与恢复登录并行
const LOADERS: Readonly<Record<PageKey, Loader>> = {
  subs: () => import('./subs'),
  plans: () => import('./plans'),
  checkout: () => import('./checkout'),
  orders: () => import('./orders'),
  wallet: () => import('./wallet'),
  referral: () => import('./referral'),
  reseller: () => import('./reseller'),
  tickets: () => import('./tickets'),
  messages: () => import('./messages'),
  help: () => import('./help'),
  account: () => import('./account'),
  me: () => import('./me'),
}

const KEYS = Object.keys(LOADERS) as PageKey[]
// 同一个页面只真正取一次（失败后忘掉、下次重试，见 shell/preloadable.ts）
const ENTRIES = Object.fromEntries(KEYS.map((key) => [key, preloadable(() => LOADERS[key]().then((m) => m.default))])) as Record<
  PageKey,
  ReturnType<typeof preloadable<CustomerScreenProps>>
>

export const SCREENS = Object.fromEntries(KEYS.map((key) => [key, ENTRIES[key].Component])) as Readonly<
  Record<PageKey, ComponentType<CustomerScreenProps>>
>

/**
 * 按地址预取当前页的分包（未知地址按我的套餐；桌面上的 #/me 外框会落回我的套餐，这里照样取 me 的分包，只是多下一个包）。
 * 不引 pages.ts（它带全部页面标题）：登录前的主包已贴着首屏预算（panel/web 的 TestEmbeddedEntryFirstScreenBudget）。
 * 不预取的话，页面分包要等恢复登录回来、外框渲染到页面时才开始下，多走一轮网络；
 * 外框此时也被 Suspense 一起挂起，外框自己的查询跟着晚发。失败不管（真渲染时由页面边界处理）。
 */
export function preloadScreen(hash: string): Promise<unknown> {
  const [, head = ''] = hash.replace(/^#/, '').split('?')[0]!.split('/')
  return ENTRIES[Object.hasOwn(LOADERS, head) ? (head as PageKey) : 'subs'].preload()
}
