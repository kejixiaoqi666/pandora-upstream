// 分销中心「分站」标签：开关、分站名、分站地址、售价（StorefrontPrices）、最近的分站订单

import { useState } from 'react'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { cn } from '@/lib/utils'
import { copyText } from '../../../core/clipboard'
import { isApiError } from '../../../core/api-error'
import { formatMoney } from '../../../core/format'
import { Empty, Input, Switch, Tag, useToast } from '../../../ui'
import { Btn, Icon } from '../../kit'
import { useSiteTimeZone, type ResellerMe } from '../../queries'
import { LoadError } from '../common/Blocks'
import { formatDate } from '../../../core/format'
import { useSaveStorefront, useStorefront, useStorefrontOrders } from './queries'
import type { Storefront, StorefrontOrder } from './schemas'
import { StorefrontPrices } from './StorefrontPrices'

const CARD = 'rounded-2xl border border-border bg-card'
const TITLE_MAX = 40

const ORDER_STATUS: Record<StorefrontOrder['status'], { text: string; tone: 'ok' | 'info' | 'warn' | 'neutral' }> = {
  pending: { text: '待付款', tone: 'warn' },
  paid: { text: '开通中', tone: 'info' },
  fulfilled: { text: '已开通', tone: 'ok' },
  cancelled: { text: '已取消', tone: 'neutral' },
  expired: { text: '已过期', tone: 'neutral' },
}

export function StorefrontTab({ me }: { me: ResellerMe }) {
  const front = useStorefront()
  if (front.isError) return <LoadError error={front.error} what="分站" onRetry={() => void front.refetch()} />
  if (front.isPending) return <StorefrontSkeleton />
  const active = me.status === 'active'
  return (
    <div data-slot="reseller-storefront" className="mt-4 flex flex-col gap-4">
      {!active && <p className="rounded-xl bg-warn-soft px-4 py-3 text-label text-foreground">分销资格暂停期间，分站对客户关闭，也不能修改。</p>}
      <ShopSettings me={me} front={front.data} active={active} />
      <StorefrontPrices items={front.data.items} active={active} />
      <p className="px-1 text-label text-muted-foreground">客户付款后自动开通；每单利润记进你的佣金，冻结期过后可以在邀请返利里提现或转入余额。</p>
      <RecentOrders />
    </div>
  )
}

/** 开关与分站名，自己的「保存」；草稿只记改过的那几项，保存成功就清掉 */
function ShopSettings({ me, front, active }: { me: ResellerMe; front: Storefront; active: boolean }) {
  const toast = useToast()
  const save = useSaveStorefront()
  const [draft, setDraft] = useState<{ enabled?: boolean; title?: string }>({})
  const [errors, setErrors] = useState<{ title?: string; form?: string }>({})
  const enabled = draft.enabled ?? front.enabled
  const title = draft.title ?? front.title
  const changed = enabled !== front.enabled || title.trim() !== front.title

  function submit() {
    if ([...title.trim()].length > TITLE_MAX) return setErrors({ title: `分站名最多 ${TITLE_MAX} 个字` })
    setErrors({})
    save.mutate(
      { enabled, title },
      {
        onSuccess: () => {
          setDraft({})
          toast('分站已保存')
        },
        onError: (e) => {
          const fields = isApiError(e) ? e.fields : {}
          setErrors(fields.title ? { title: fields.title } : { form: Object.values(fields)[0] ?? (e.message || '保存失败，请稍后重试') })
        },
      },
    )
  }

  return (
    <section className={cn(CARD, 'flex flex-col gap-4 p-4 sm:p-6')} aria-label="分站设置">
      <div className="flex items-start justify-between gap-4">
        <div>
          <h2 className="text-heading font-semibold">开启分站</h2>
          <p className="mt-0.5 text-label text-muted-foreground">客户在分站上自己买、续费、兑换，付款后自动开通</p>
        </div>
        <Switch aria-label="开启分站" checked={enabled} disabled={!active} onChange={(e) => setDraft({ ...draft, enabled: e.target.checked })} />
      </div>
      <Input
        label="分站名（选填）"
        placeholder={me.brand_name || '不填用品牌名'}
        value={title}
        maxLength={TITLE_MAX}
        disabled={!active}
        onChange={(e) => setDraft({ ...draft, title: e.target.value })}
        error={errors.title}
      />
      <ShopUrl url={front.url} />
      <div className="flex items-center justify-end gap-3">
        {errors.form && (
          <p role="alert" className="min-w-0 flex-1 text-label text-destructive">
            {errors.form}
          </p>
        )}
        <Btn tone="hot" busy={save.isPending} disabled={!active || !changed} onClick={submit}>
          保存
        </Btn>
      </div>
    </section>
  )
}

function ShopUrl({ url }: { url: string }) {
  const toast = useToast()
  if (!url) return <p className="rounded-xl bg-sunken px-4 py-3 text-label text-muted-foreground">保存后分配分站地址</p>
  return (
    <div className="flex flex-col gap-2 rounded-xl bg-sunken px-4 py-3 sm:flex-row sm:items-center">
      <div className="min-w-0 flex-1">
        <span className="block text-label text-muted-foreground">分站地址</span>
        <span className="block font-mono text-label break-all text-foreground">{url}</span>
      </div>
      <span className="flex gap-2">
        <Btn size="sm" tone="soft" onClick={() => void copyText(url).then((ok) => toast(ok ? '已复制分站地址' : '请手动选中复制', ok ? undefined : 'danger'))}>
          复制
        </Btn>
        <Btn size="sm" tone="soft" href={url} target="_blank" rel="noopener noreferrer">
          打开
        </Btn>
      </span>
    </div>
  )
}

function RecentOrders() {
  const orders = useStorefrontOrders()
  const tz = useSiteTimeZone()
  return (
    <section className={cn(CARD, 'mt-2')} aria-label="最近的分站订单">
      <h2 className="border-b border-border px-4 py-3 text-heading font-semibold sm:px-6">最近的分站订单</h2>
      {orders.isError ? (
        <div className="p-4">
          <LoadError error={orders.error} what="分站订单" onRetry={() => void orders.refetch()} />
        </div>
      ) : !orders.data ? (
        <p className="px-4 py-6 text-label text-muted-foreground sm:px-6">加载中…</p>
      ) : orders.data.items.length === 0 ? (
        <Empty className="py-8" icon={<Icon name="store" />} title="还没有分站订单" description="把分站地址发给客户，他们付款后这里就有记录。" />
      ) : (
        <ul className="divide-y divide-border">
          {orders.data.items.map((o) => (
            <li key={o.order_no} className="flex items-center gap-3 px-4 py-3 sm:px-6">
              <div className="min-w-0 flex-1">
                <span className="flex flex-wrap items-center gap-x-2">
                  <b className="font-semibold">
                    {o.kind === 'renewal' ? '续费 ' : ''}
                    {o.plan_name}
                  </b>
                  <Tag tone={ORDER_STATUS[o.status].tone}>{ORDER_STATUS[o.status].text}</Tag>
                </span>
                <span className="block text-label text-muted-foreground tabular-nums">
                  {formatDate(o.created_at, tz)} · <span className="font-mono">{o.order_no}</span>
                </span>
              </div>
              <span className="text-right tabular-nums">
                <b className="block font-semibold">{formatMoney(o.amount)}</b>
                <span className={cn('text-label', o.status === 'fulfilled' || o.status === 'paid' ? 'text-success' : 'text-muted-foreground')}>{profitText(o)}</span>
              </span>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

/** 订单行的利润：付了的是赚到的，待付款的是付了才有，没成交的没有 */
function profitText(o: StorefrontOrder): string {
  if (o.status === 'fulfilled' || o.status === 'paid') return `利润 ${formatMoney(o.profit)}`
  if (o.status === 'pending') return `付款后赚 ${formatMoney(o.profit)}`
  return '没有成交'
}

function StorefrontSkeleton() {
  return (
    <SkeletonOf label="分站加载中">
      <div className="mt-4 flex flex-col gap-4">
        <div className={cn(CARD, 'flex flex-col gap-4 p-6')}>
          <p className="text-heading">开启分站</p>
          <div className="h-11 rounded-xl" />
          <div className="h-16 rounded-xl" />
        </div>
        <div className={cn(CARD, 'flex flex-col gap-3 p-6')}>
          <p className="text-heading">售价</p>
          {['a', 'b', 'c'].map((k) => (
            <div key={k} className="grid grid-cols-2 gap-3 md:grid-cols-4">
              {['1', '2', '3', '4'].map((n) => (
                <div key={n} className="h-24 rounded-xl" />
              ))}
            </div>
          ))}
        </div>
      </div>
    </SkeletonOf>
  )
}
