import { forwardRef, type InputHTMLAttributes, type ReactNode } from 'react'
import { HugeiconsIcon } from '@hugeicons/react'
import { Search01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { cx } from './cx'
import css from './Toolbar.module.css'
import { useTypedText } from './useTypedText'

export interface ToolbarProps {
  children: ReactNode
  /** 靠右的一组（操作按钮、计数说明） */
  end?: ReactNode
  className?: string
}

export function Toolbar({ children, end, className }: ToolbarProps) {
  return (
    <div className={cx(css.toolbar, className)}>
      {children}
      {end != null && <div className={css.end}>{end}</div>}
    </div>
  )
}

export interface SearchFieldProps
  extends Omit<InputHTMLAttributes<HTMLInputElement>, 'type' | 'size' | 'value' | 'defaultValue' | 'onChange'> {
  /** 无障碍名称（必填，搜索框没有可见标签） */
  'aria-label': string
  /** 生效的搜索词（地址里的 q 或页面状态）；被外部改了（前进后退、清除条件）框里跟着变 */
  value: string
  /** 搜索词变了。输入法拼字期间不报，选完字才报 */
  onChange: (q: string) => void
  /** 停手多少毫秒再报，默认 0 立即报；每次都查后端的列表给 300 */
  delay?: number
  /** 宽度，默认 320px */
  width?: number | string
}

/** 打字、停手再报、输入法拼字的处理都在 useTypedText */
export const SearchField = forwardRef<HTMLInputElement, SearchFieldProps>(function SearchField(
  { 'aria-label': ariaLabel, value, onChange, delay = 0, width = 320, className, ...rest },
  ref,
) {
  const typed = useTypedText(value, onChange, delay)
  return (
    <label className={css.search} style={{ width }}>
      <span className={css.icon}>
        <HugeiconsIcon icon={Search01Icon} size={14} strokeWidth={1.75} aria-hidden="true" />
      </span>
      <input
        ref={ref}
        type="search"
        aria-label={ariaLabel}
        className={cx(css.input, className)}
        {...rest}
        {...typed}
      />
    </label>
  )
})
