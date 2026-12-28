import { formatBytes, formatDateTime, formatExpiry, formatFullTime, formatMoney, formatPercent, formatRelativeTime, EMPTY_VALUE } from '../core/format'
import { cx } from './cx'
import { Hint } from './Hint'
import css from './Values.module.css'

// ---------------------------------------------------------------------------
// 显示规范的基础值组件（docs/style/display.md）。文字一律出自 core/format.ts，
// 页面不自己拼「¥」「GB」「%」「—」。数字类只管字形（等宽数字、不折行），
// 右对齐由表格的数字列负责。
// ---------------------------------------------------------------------------

/** 空值：一律「—」，读屏读作「无」。不用「-」「无」「N/A」，也不拿 0 充当未知。 */
export function EmptyValue({ className }: { className?: string }) {
  return (
    <span className={cx(css.empty, className)}>
      <span aria-hidden="true">{EMPTY_VALUE}</span>
      <span className={css.srOnly}>无</span>
    </span>
  )
}

export interface MoneyProps {
  /** 金额，单位分（后端一律给分）；null 显示「—」 */
  minor: number | null | undefined
  className?: string
}

/** 金额：「¥」加两位小数，负数用负号，等宽数字。 */
export function Money({ minor, className }: MoneyProps) {
  if (minor == null || !Number.isFinite(minor)) return <EmptyValue className={className} />
  return <span className={cx(css.num, className)}>{formatMoney(Math.trunc(minor))}</span>
}

export interface BytesProps {
  /** 字节数；大数可以给十进制字符串或 bigint。null 或解析不了显示「—」 */
  value: number | string | bigint | null | undefined
  className?: string
}

function bytesText(value: number | string | bigint): string | null {
  try {
    return formatBytes(typeof value === 'number' ? Math.round(value) : value)
  } catch {
    return null
  }
}

/** 容量、流量：1024 进位，最多三位有效数字，数字和单位之间一个空格。 */
export function Bytes({ value, className }: BytesProps) {
  const text = value == null || value === '' ? null : bytesText(value)
  if (text == null) return <EmptyValue className={className} />
  return <span className={cx(css.num, className)}>{text}</span>
}

export interface PercentProps {
  /** 比例：0.42 显示 42%。null 显示「—」 */
  ratio: number | null | undefined
  className?: string
}

/** 百分比：取整；大于 0 小于 1% 写「<1%」。 */
export function Percent({ ratio, className }: PercentProps) {
  const text = formatPercent(ratio)
  if (text === EMPTY_VALUE) return <EmptyValue className={className} />
  return <span className={cx(css.num, className)}>{text}</span>
}

export interface TimeProps {
  /** ISO 时间串或 Date；null 或解析不了显示「—」 */
  at: string | Date | null | undefined
  /**
   * relative（默认）：7 天内相对时间，更早绝对时间；
   * expiry：到期说法「38 天后到期」；absolute：总是绝对时间
   */
  variant?: 'relative' | 'expiry' | 'absolute'
  /** 计算相对时间的「现在」，缺省取当前时间（story 与测试固定它） */
  now?: Date
  className?: string
}

/** 时间：输出 <time datetime>，悬停看带时区的完整时间。 */
export function Time({ at, variant = 'relative', now, className }: TimeProps) {
  const d = at == null || at === '' ? null : typeof at === 'string' ? new Date(at) : at
  if (!d || Number.isNaN(d.getTime())) return <EmptyValue className={className} />
  const text = variant === 'expiry' ? formatExpiry(d, now) : variant === 'absolute' ? formatDateTime(d) : formatRelativeTime(d, now)
  return (
    <Hint text={formatFullTime(d)} className={className}>
      <time dateTime={d.toISOString()} className={css.time}>
        {text}
      </time>
    </Hint>
  )
}
