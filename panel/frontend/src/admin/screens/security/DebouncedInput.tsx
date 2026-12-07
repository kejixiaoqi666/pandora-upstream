import { Input, useTypedText } from '../../../ui'

/**
 * 筛选输入框：停手 300ms 后回写地址；地址被外部改了（前进后退、从别的页面带筛选跳进来）跟着地址走；
 * 输入法拼字期间不回写，选完字才算（与 SearchField 同一份 useTypedText）
 */
export function DebouncedInput({
  value,
  onChange,
  placeholder,
  'aria-label': ariaLabel,
  mono,
  fieldClassName,
}: {
  value: string
  onChange: (text: string) => void
  placeholder: string
  'aria-label': string
  mono?: boolean
  fieldClassName?: string
}) {
  const typed = useTypedText(value, onChange, 300)
  return <Input size="sm" mono={mono} aria-label={ariaLabel} fieldClassName={fieldClassName} placeholder={placeholder} {...typed} />
}
