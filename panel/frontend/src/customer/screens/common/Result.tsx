import type { ReactNode } from 'react'
import { cn } from '@/lib/utils'
import { href } from '../../../core/router'
import { Btn, Icon } from '../../kit'

// ---------------------------------------------------------------------------
// 完成页：一个勾、一句标题；要用户接着做的（添加到 App、点一次更新）紧跟在下面；最后几行是结果，
// 第一行是用户最想知道的那句（用到哪天、换成了什么），其余小字。确认页付完、兑换卡、换新链接都用它。
// ---------------------------------------------------------------------------
export interface ResultInfo {
  title: string
  /** 要用户接着做的那件事；没有就只剩「回到我的套餐」 */
  next?: ReactNode
  /** 第一行写最重要的结果 */
  happened: ReactNode[]
  kept: ReactNode[]
  /** 退路一句（「想换回来随时可以…」） */
  changeable?: string
  /** 这次办的是哪一份：「回到我的套餐」选中它；没有就照常落到第一份 */
  subId?: string
}

/** 我的套餐的地址，带上要选中的那一份（`#/subs?c=<一份>`）；页头「‹ 返回」的落点也用它 */
export function subsPath(subId?: string): string {
  return subId ? `/subs?c=${encodeURIComponent(subId)}` : '/subs'
}

const CARD = 'rounded-2xl border border-border bg-card p-5'

export function ResultView({ info }: { info: ResultInfo }) {
  return (
    <div data-slot="result" className="mx-auto max-w-[560px] space-y-5 text-foreground stagger-enter">
      <header className="flex flex-col items-center gap-4 py-2 text-center">
        <span className="grid size-14 place-items-center rounded-full bg-success-soft text-success">
          <Icon name="check" size={28} />
        </span>
        <h2 className="m-0 text-title">{info.title}</h2>
      </header>
      {info.next && <section className={cn(CARD, 'space-y-3')}>{info.next}</section>}
      <ul aria-label="这次的结果" className={cn(CARD, 'space-y-2 text-label text-muted-foreground')}>
        {[...info.happened, ...info.kept].map((x, i) => (
          <li key={i} className={cn('wrap-anywhere', i === 0 && 'text-body font-semibold text-foreground')}>
            {x}
          </li>
        ))}
      </ul>
      {info.changeable && <p className="text-center text-label text-muted-foreground">{info.changeable}</p>}
      <Btn href={href(subsPath(info.subId))} tone={info.next ? 'soft' : 'primary'} full id="btn-done">
        回到我的套餐
      </Btn>
    </div>
  )
}
