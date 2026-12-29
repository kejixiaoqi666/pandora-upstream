import { useQuery } from '@tanstack/react-query'
import { z } from 'zod'
import { formatDate } from '../../../core/format'
import { useToast } from '../../../ui'
import { useApi } from '../../../shell/runtime'
import { Btn, Eyebrow, Hero, Meta } from '../../kit'
import { useSiteTimeZone } from '../../queries'
import { gb } from '../common/catalog'
import { copyText } from '../../../core/clipboard'
import css from './Subs.module.css'

// 分销客户账号（分销商卖出的卡）看自己挂靠的那份订阅：订阅记在分销商名下，这里只读，续费找卖家（GET v1/me/linked-subscription，Go subscription linkedResponse）。

const linkedSchema = z.object({
  subscription: z
    .object({
      id: z.string(),
      plan_name: z.string(),
      state: z.enum(['pending', 'live', 'expired', 'ended']),
      period_end: z.string().nullable(),
      link: z.string(),
      last_fetched_at: z.string().nullable(),
      traffic_limit: z.number().int().nullable(),
      traffic_used: z.number().int(),
    })
    .nullable(),
})
type Linked = NonNullable<z.output<typeof linkedSchema>['subscription']>

export function useLinkedSubscription() {
  const api = useApi()
  return useQuery({
    queryKey: ['customer', 'linked-subscription'],
    queryFn: ({ signal }) => api.get('v1/me/linked-subscription', linkedSchema, { signal }).then((r) => r.subscription),
    meta: { topics: ['subscriptions.changed'] },
  })
}

const STATE: Record<Linked['state'], string> = { pending: '待激活', live: '使用中', expired: '已过期', ended: '已停用' }

export function LinkedCard({ sub }: { sub: Linked }) {
  const toast = useToast()
  const tz = useSiteTimeZone()
  const end = sub.state === 'pending' ? '第一次使用后开始计算' : sub.period_end ? `到 ${formatDate(sub.period_end, tz)}` : '永久有效'
  const traffic = sub.traffic_limit === null ? `已用 ${gb(sub.traffic_used)} · 不限流量` : `已用 ${gb(sub.traffic_used)} / ${gb(sub.traffic_limit)}`
  async function copy() {
    if (await copyText(sub.link)) toast('链接已复制')
    else toast('复制失败，请手动选中复制', 'danger')
  }
  return (
    <Hero tone={sub.state === 'live' || sub.state === 'pending' ? 'live' : 'off'}>
      <Eyebrow>
        {sub.plan_name} · {STATE[sub.state]}
      </Eyebrow>
      <Meta className={css.gap10}>
        {end} · {traffic}
      </Meta>
      {sub.link ? (
        <div className={css.heroFoot}>
          <Btn tone="hot" grow onClick={() => void copy()}>
            复制订阅链接
          </Btn>
        </div>
      ) : (
        <Meta>这份订阅已停用。</Meta>
      )}
      <Meta size="sm">这份订阅由卖给你的商家开通，续费、换链接请联系商家。</Meta>
    </Hero>
  )
}
