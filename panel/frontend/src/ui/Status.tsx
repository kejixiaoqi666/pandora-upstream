import type { ReactNode } from 'react'
import { cx } from './cx'
import css from './Status.module.css'

// ---------------------------------------------------------------------------
// 状态：一律「圆点 + 文字」，不只靠颜色。颜色固定对应：
//   ok 正常、在线（绿）  warn 提醒（黄）  danger 故障、离线（红）
//   off 未接入、已下线（灰）  progress 进行中（蓝）
// 每种对象「哪个状态用哪个 tone」只写在该对象的一个文件里，页面不各配各的。
// ---------------------------------------------------------------------------
export type StatusTone = 'ok' | 'warn' | 'danger' | 'off' | 'progress'

export interface StatusProps {
  tone: StatusTone
  /** 状态文字，必填：颜色只是辅助 */
  children: ReactNode
  className?: string
}

export function Status({ tone, children, className }: StatusProps) {
  return (
    <span className={cx(css.status, className)}>
      <span className={cx(css.dot, css[tone])} aria-hidden="true" />
      <span>{children}</span>
    </span>
  )
}
