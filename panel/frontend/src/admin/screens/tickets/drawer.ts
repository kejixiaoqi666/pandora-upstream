import { isDetailTab, type DetailTab } from '../users/detail'

// 工单里的用户抽屉与订单抽屉：状态全在地址上（#/tickets/<工单 id>?f=&q=&u=<页签> 或 &o=<订单 id>），
// 刷新、前进后退落在同一处；两个抽屉同时只开一个，u 优先。

export type TicketDrawer = { kind: 'user'; tab: DetailTab } | { kind: 'order'; id: string }

/** 地址里读出当前开着的抽屉：u 不认识的页签按「资料」开，o 为空当没开 */
export function drawerOf(query: URLSearchParams): TicketDrawer | null {
  const u = query.get('u')
  if (u !== null) return { kind: 'user', tab: isDetailTab(u) ? u : 'profile' }
  const o = query.get('o')?.trim()
  if (o) return { kind: 'order', id: o }
  return null
}

/** 工单地址的查询串：保留筛选与搜索，按 drawer 写 u / o（null = 关上）；资料页签也写出来，u 在就是「开着」 */
export function ticketQuery(base: { f?: string; q?: string }, drawer: TicketDrawer | null): Record<string, string | undefined> {
  return {
    f: base.f,
    q: base.q || undefined,
    u: drawer?.kind === 'user' ? drawer.tab : undefined,
    o: drawer?.kind === 'order' ? drawer.id : undefined,
  }
}
