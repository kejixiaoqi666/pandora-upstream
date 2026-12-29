import type { ReactNode } from 'react'
import { formatMoney } from '../../../core/format'
import { EmptyValue } from '../../../ui'
import { Num } from '../../kit'
import { discountText } from './logic'

// 分销中心顶上的总览：余额是这一页唯一的大数字，右边（手机在下面）是动作，底下一行写拿货条件。
// 各状态的份数不在这里，写在列表的状态筛选上（点了就能看是哪几份）。

export function Overview({ balance, discountBp, dailyLimit, left, actions }: {
  /** 整数分 */
  balance: number
  discountBp: number
  dailyLimit: number
  /** 今天还能开几份；统计还没回来为 null */
  left: number | null
  actions: ReactNode
}) {
  // 符号单独做小字；欠款时负号在「¥」前面，同 formatMoney
  const text = formatMoney(balance)
  const cut = text.indexOf('¥') + 1
  const sign = text.slice(0, cut)
  const amount = text.slice(cut)
  return (
    <section data-slot="reseller-overview" aria-label="分销总览" className="rounded-3xl border border-border bg-card p-4 sm:p-6">
      <div className="flex flex-wrap items-end justify-between gap-x-6 gap-y-4">
        <div className="min-w-0">
          <div className="flex items-center gap-3 text-label">
            <span className="text-muted-foreground">余额</span>
            <a href="#/wallet" className="font-semibold text-brand hover:underline">
              充值
            </a>
          </div>
          <div className="mt-2 flex items-baseline gap-1">
            <span className="text-title">{sign}</span>
            <span className="num text-figure-lg">{amount}</span>
          </div>
        </div>
        <div className="flex w-full gap-2 max-sm:*:flex-1 max-sm:*:px-2! sm:w-auto">{actions}</div>
      </div>
      <dl className="mt-4 flex flex-wrap gap-x-6 gap-y-1 border-t border-border pt-4 text-label sm:mt-5">
        <div className="flex gap-2">
          <dt className="text-muted-foreground">你的折扣</dt>
          <dd className="font-semibold">{discountText(discountBp)}</dd>
        </div>
        <div className="flex gap-2">
          <dt className="text-muted-foreground">今天还能开</dt>
          <dd className={left === 0 ? 'font-semibold text-warn' : 'font-semibold'}>
            <Num>{left ?? <EmptyValue />}</Num>
            <span className="font-normal text-muted-foreground"> / {dailyLimit} 份</span>
          </dd>
        </div>
      </dl>
    </section>
  )
}
