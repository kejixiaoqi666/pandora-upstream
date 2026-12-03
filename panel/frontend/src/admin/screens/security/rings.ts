import { z } from 'zod'

// 关联团伙（2026-11-10 第 3 批 d，后端 identity/handler/rings.go，键逐个对上、全部必有）。

export const RING_LINK_KINDS = ['signup_ip', 'device_ip'] as const
export type RingLinkKind = (typeof RING_LINK_KINDS)[number]

const ringLink = z.object({ kind: z.enum(RING_LINK_KINDS), ip: z.string(), device: z.string(), accounts: z.number().int() })
const ringMember = z.object({ user_id: z.string(), email: z.string(), status: z.string(), registered_at: z.string() })

export const ringsResponse = z.object({
  since: z.string(),
  total: z.number().int(),
  accounts: z.number().int(),
  shared_skipped: z.number().int(),
  capped: z.boolean(),
  rings: z.array(z.object({ size: z.number().int(), last_seen: z.string(), members: z.array(ringMember), links: z.array(ringLink) })),
})
export type RingsReport = z.output<typeof ringsResponse>
export type Ring = RingsReport['rings'][number]
export type RingLink = z.output<typeof ringLink>

export const RING_LINK_LABEL: Record<RingLinkKind, string> = { signup_ip: '同注册 IP', device_ip: '同设备同 IP' }

/** 设备串「平台|屏幕|核数|时区」读成人话；缺的段不写 */
export function deviceText(device: string): string {
  const [platform = '', screen = '', cores = '0', tz = ''] = device.split('|')
  return [platform, screen && `屏幕 ${screen}`, cores !== '0' && `${cores} 核`, tz].filter(Boolean).join(' · ')
}

/** 一条连线的说明：「同注册 IP 198.51.100.1 · 3 个账号」，设备连线再接设备 */
export function linkText(l: RingLink): string {
  const head = `${RING_LINK_LABEL[l.kind]} ${l.ip || '（IP 解不开）'} · ${l.accounts} 个账号`
  return l.kind === 'device_ip' && l.device ? `${head} · ${deviceText(l.device)}` : head
}

/** 卡片标题里的依据摘要：按类型计数，如「同注册 IP ×1、同设备同 IP ×2」 */
export function linkSummary(links: readonly RingLink[]): string {
  return RING_LINK_KINDS.map((k) => [k, links.filter((l) => l.kind === k).length] as const)
    .filter(([, n]) => n > 0)
    .map(([k, n]) => `${RING_LINK_LABEL[k]} ×${n}`)
    .join('、')
}
