import { useState, type ReactNode } from 'react'
import { Chip, Num } from '../../kit'
import css from './Plans.module.css'

export interface PickItem {
  id: string
  title: string
  badge: { text: string; tone: 'soft' | 'solid' } | null
  /** 名字下的一行：「300G · 5 台」 */
  short: string
  /** 右侧价格（带 ¥） */
  amount: string
  /** 价格后的单位：「/ 月」 */
  unit: string
  current: boolean
  /** 展开后的内容：价格下小字、要点、按钮 */
  body: ReactNode
}

/**
 * 手机（959 以下）的单选展开列表（展示稿 .pick .pk）：按时间、一次性两个页签共用。
 * 缺省展开在用的那款，没有就展开第一款；桌面上整块隐藏、由卡片网格代替。
 */
export function PickList({ items, defaultOpen }: { items: readonly PickItem[]; defaultOpen: string | null }) {
  const [openId, setOpenId] = useState<string | null>(defaultOpen)

  return (
    <div className={css.pick}>
      {items.map((it) => {
        const open = openId === it.id
        return (
          <div key={it.id} className={css.pk} data-open={open ? 'true' : undefined} data-current={it.current ? 'true' : undefined}>
            <button type="button" className={css.pkHead} aria-expanded={open} aria-controls={`pk-${it.id}`} onClick={() => setOpenId(open ? null : it.id)}>
              <span className={css.pkN}>{it.title}</span>
              {/* 角标在第二行行首：固定位置，不跟着长短不一的套餐名走 */}
              <span className={css.pkS}>
                {it.badge && (
                  <Chip tone={it.badge.tone} className={css.chip}>
                    {it.badge.text}
                  </Chip>
                )}
                {it.short}
              </span>
              <span className={css.pkP}>
                <Num as="b">{it.amount}</Num> {it.unit}
              </span>
            </button>
            <div id={`pk-${it.id}`} className={css.pkB} hidden={!open}>
              {it.body}
            </div>
          </div>
        )
      })}
    </div>
  )
}
