import { Popover } from '@base-ui/react/popover'
import { Bar } from './Hero'
import css from './PaceBar.module.css'

/** 剩余占比的说法，接在汉字后面：还有但不足 1% 时不写成 0% */
const percent = (ratio: number) => (ratio > 0 && ratio < 0.01 ? '不到 1%' : ` ${Math.round(ratio * 100)}%`)

/** 均速线的说明（xiaobai 12-28 定的句式） */
export const paceText = (left: number, pace: number) => `你还剩下${percent(left)} 的流量，而本期还剩${percent(pace)}`

/**
 * 剩余流量的进度条，可带均速线。left、pace 都是剩余占比 0–1：流量还剩多少、本期时间还剩多少；pace 为 null 不画线。
 * 我的套餐与订阅导入页共用。导入页没有 Tailwind，所以浮层样式写在自己的 CSS 里，不用 components/ui 的 Popover。
 */
export function PaceBar({ left, pace, low, className }: { left: number; pace: number | null; low: boolean; className?: string }) {
  return (
    <div className={css.meter}>
      <Bar value={left} low={low} label="剩余流量" className={className} />
      {pace !== null && (
        <Popover.Root>
          <Popover.Trigger openOnHover delay={100} className={css.pace} style={{ left: `${pace * 100}%` }} aria-label="均速线" />
          <Popover.Portal>
            {/* 向下弹：向上会盖住剩余流量的大数字 */}
            <Popover.Positioner side="bottom" sideOffset={6} collisionPadding={12} className={css.layer}>
              <Popover.Popup className={css.tip} aria-label="均速线">
                {paceText(left, pace)}
              </Popover.Popup>
            </Popover.Positioner>
          </Popover.Portal>
        </Popover.Root>
      )}
    </div>
  )
}
