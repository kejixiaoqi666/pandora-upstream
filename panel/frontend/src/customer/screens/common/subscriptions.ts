import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { z } from 'zod'
import { noContent } from '../../../core/api'
import { useApi } from '../../../shell/runtime'
import type { Subscription } from '../../queries'
import { pickTrafficQuota, resetAtOf, trafficSummary, type TrafficSummary } from './traffic'

// ---------------------------------------------------------------------------
// GET v1/me/subscriptions 的 schema 与查询在外框 queries.ts（外框徽标与页面同键共用），
// 这里转出，页面照旧从 common 取
// ---------------------------------------------------------------------------
export { isLive, subscriptionSchema, useSubscriptions, type Subscription } from '../../queries'

// ---------------------------------------------------------------------------
// GET v1/me/subscription-links：active 凭据，含过期 30 天内订阅的（expired 为真、只读），按 subscription_id 配对
// ---------------------------------------------------------------------------
// 订阅导入限时：mode 为 off 不限；first 导入一次后失效；window 限时导入。open_until 是这一份的导入窗口关到什么时候
export const importWindowSchema = z.object({
  mode: z.enum(['off', 'first', 'window']),
  minutes: z.number().int(),
  open_until: z.string().nullable(),
})
export type ImportWindow = z.output<typeof importWindowSchema>

const subscriptionLinkSchema = z.object({
  subscription_id: z.string(),
  url: z.string(),
  fetch_count: z.number().int(),
  last_fetched_at: z.string().nullable(),
  distinct_sources_24h: z.number().int(),
  // 订阅已过期、链接暂停（只读展示；续费后原链接自动恢复，过期期间不能更换）
  expired: z.boolean(),
  // 订阅导入限时（防泄露）：老版本后端没有这一项，缺省当关
  import: importWindowSchema.default({ mode: 'off', minutes: 5, open_until: null }),
})
export type SubscriptionLink = z.output<typeof subscriptionLinkSchema>

export const linksSchema = z.object({ links: z.array(subscriptionLinkSchema) })
const LINKS_KEY = ['customer', 'subscription-links'] as const

export function useSubscriptionLinks() {
  const api = useApi()
  return useQuery({
    queryKey: LINKS_KEY,
    queryFn: ({ signal }) => api.get('v1/me/subscription-links', linksSchema, { signal }),
    select: (d) => d.links,
    // subscription_credentials 的变更走 subscriptions.changed
    meta: { topics: ['subscriptions.changed'] },
  })
}

// ---------------------------------------------------------------------------
// POST v1/me/subscriptions/{id}/link-copied：复制订阅链接成功后上报，面板记审计（谁复制了哪一份）；
// 只是记录，失败不打扰用户，也不重试
// ---------------------------------------------------------------------------
export function useReportLinkCopied() {
  const api = useApi()
  return (subscriptionId: string) => {
    void api.post(`v1/me/subscriptions/${encodeURIComponent(subscriptionId)}/link-copied`, noContent).catch(() => {})
  }
}

// ---------------------------------------------------------------------------
// POST v1/me/subscriptions/{id}/import-open：订阅导入限时开着时，点「添加到 App / 复制链接」开这一份的导入窗口。
// 只在链接列表说限时开着时才发（关着不发，免得多一条审计）；成功后把窗口写回链接缓存，界面显示「几点前可导入」。
// 失败不打扰用户：窗口没开，导入会失败，用户再点一次即可
// ---------------------------------------------------------------------------
export function useOpenImport() {
  const api = useApi()
  const client = useQueryClient()
  return (subscriptionId: string) => {
    const links = client.getQueryData<z.output<typeof linksSchema>>(LINKS_KEY)
    const link = links?.links.find((l) => l.subscription_id === subscriptionId)
    if (!link || link.import.mode === 'off') return
    void api
      .post(`v1/me/subscriptions/${encodeURIComponent(subscriptionId)}/import-open`, importWindowSchema)
      .then((w) => {
        client.setQueryData<z.output<typeof linksSchema>>(LINKS_KEY, (old) =>
          old ? { links: old.links.map((l) => (l.subscription_id === subscriptionId ? { ...l, import: w } : l)) } : old,
        )
      })
      .catch(() => {})
  }
}

/** 限时开着时给用户看的一句话；关着回 null */
export function importGuardNote(w: ImportWindow | undefined): string | null {
  if (!w || w.mode === 'off') return null
  const tail = '已经添加的线路照常能用；想再添加或更新订阅，回这里再点「添加到 App」或「复制链接」。用本站 App 不受限制。'
  return w.mode === 'first'
    ? `为防链接外泄，点「添加到 App」或「复制链接」后 ${w.minutes} 分钟内可以添加一次，添加成功后这条链接就不能再用来添加。${tail}`
    : `为防链接外泄，点「添加到 App」或「复制链接」后 ${w.minutes} 分钟内可以添加，过时就不能再添加。${tail}`
}

// ---------------------------------------------------------------------------
// POST v1/me/subscriptions/{id}/rotate：无 body、不幂等（每次调用都再换一次），
// 按钮在请求期间禁用防连点；成功后先用返回的 url 覆盖显示，再重拉链接统计
// ---------------------------------------------------------------------------
const rotateSchema = z.object({ url: z.string() })

export function useRotateLink() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: (subscriptionId: string) => api.post(`v1/me/subscriptions/${encodeURIComponent(subscriptionId)}/rotate`, rotateSchema),
    onSuccess: ({ url }, subscriptionId) => {
      client.setQueryData<z.output<typeof linksSchema>>(LINKS_KEY, (old) => {
        const fresh: SubscriptionLink = { subscription_id: subscriptionId, url, fetch_count: 0, last_fetched_at: null, distinct_sources_24h: 0, expired: false, import: old?.links.find((l) => l.subscription_id === subscriptionId)?.import ?? { mode: 'off', minutes: 5, open_until: null } }
        const rest = (old?.links ?? []).filter((l) => l.subscription_id !== subscriptionId)
        return { links: [...rest, fresh] }
      })
      void client.invalidateQueries({ queryKey: LINKS_KEY })
    },
  })
}

// ---------------------------------------------------------------------------
// GET v1/me/subscriptions/{id}/nodes：保留规则 3，只有名称 / 协议 / 倍率；
// 订阅不在生效中或无有效凭据时回 404
// ---------------------------------------------------------------------------
const nodePreviewSchema = z.object({ name: z.string(), protocol: z.string(), traffic_rate: z.number() })
export const nodesSchema = z.object({ count: z.number().int(), nodes: z.array(nodePreviewSchema) })

/**
 * 节点变更不再推到用户端（realtime.channelsFor 只推管理端）：原先每个节点每次心跳都给全站每条用户端连接
 * 推一条，订阅页因此每 2 秒重拉。节点的名称、协议、倍率很少变，改成 60 秒定时重拉（页面不可见时暂停）；
 * 订阅本身变了（续费、换套餐）仍随 subscriptions.changed 立刻刷新
 */
const SUBSCRIPTION_NODES_REFRESH_MS = 60_000

export function useSubscriptionNodes(subscriptionId: string | undefined) {
  const api = useApi()
  return useQuery({
    queryKey: ['customer', 'subscriptions', subscriptionId, 'nodes'],
    queryFn: ({ signal }) => api.get(`v1/me/subscriptions/${encodeURIComponent(subscriptionId!)}/nodes`, nodesSchema, { signal }),
    enabled: subscriptionId !== undefined,
    meta: { topics: ['subscriptions.changed'] },
    refetchInterval: SUBSCRIPTION_NODES_REFRESH_MS,
  })
}

// ---------------------------------------------------------------------------
// GET v1/me/subscriptions/{id}/usage（修订 R47 / R48 / R50）：没有推送，靠进页与聚焦时重拉
// ---------------------------------------------------------------------------
export const usageReportSchema = z.object({
  timezone: z.string(),
  period_start: z.string(),
  period_end: z.string().nullable(),
  days: z.array(z.object({ date: z.string(), bytes: z.number().int() })),
  today_bytes: z.number().int(),
  avg_daily_bytes: z.number().int(),
})

export function useSubscriptionUsage(subscriptionId: string | undefined) {
  const api = useApi()
  return useQuery({
    queryKey: ['customer', 'subscriptions', subscriptionId, 'usage'],
    queryFn: ({ signal }) => api.get(`v1/me/subscriptions/${encodeURIComponent(subscriptionId!)}/usage`, usageReportSchema, { signal }),
    enabled: subscriptionId !== undefined,
  })
}

// ---------------------------------------------------------------------------
// 一份的流量摘要与下次重置：卡片、用量图共用。用量查询与用量图同键，缓存共享、不多发请求。
// ---------------------------------------------------------------------------
interface PlanTraffic {
  summary: TrafficSummary | null
  resetAt: string | null
  /** 按日用量接口回的切日时区；日期显示统一按它，未拉到时为 undefined（退回本地时区） */
  timeZone: string | undefined
}

export function usePlanTraffic(sub: Subscription): PlanTraffic {
  const usage = useSubscriptionUsage(sub.id)
  const quota = pickTrafficQuota(sub.quotas)
  return {
    summary: trafficSummary(quota),
    resetAt: resetAtOf(sub, quota, usage.data),
    timeZone: usage.data?.timezone,
  }
}
