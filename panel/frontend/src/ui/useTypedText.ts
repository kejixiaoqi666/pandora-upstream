import { useEffect, useState, type CompositionEvent } from 'react'

/**
 * 输入框里打字、停手再报的那一套（SearchField 与后台的筛选框共用）：
 * - 框里显示的字由这里持有，不等 value 回来：value 常常绕一圈地址（hashchange 是异步的），直接拿它当受控值，
 *   React 会在每次输入后把框改回旧值，中文输入法拼到一半的字就被打断了（12-07 套餐页）；
 * - value 被外部改了（前进后退、清除条件、从别的页面带筛选跳进来）框里跟着变；
 * - 输入法拼字期间不报，选完字才报；停手 delay 毫秒再报，0 立即报。
 * 返回值直接展开到 <input> 上。
 */
export function useTypedText(value: string, onChange: (text: string) => void, delay: number) {
  const [text, setText] = useState(value)
  const [synced, setSynced] = useState(value)
  const [composing, setComposing] = useState(false)
  if (value !== synced) {
    setSynced(value)
    setText(value)
  }
  useEffect(() => {
    if (composing || text === value) return
    if (delay <= 0) {
      onChange(text)
      return
    }
    const timer = setTimeout(() => onChange(text), delay)
    return () => clearTimeout(timer)
  }, [text, value, composing, delay, onChange])
  return {
    value: text,
    onChange: (e: { target: { value: string } }) => setText(e.target.value),
    onCompositionStart: () => setComposing(true),
    onCompositionEnd: (e: CompositionEvent<HTMLInputElement>) => {
      // 各浏览器 compositionend 与选字那次 input 的先后不一，按框里的最终值补一次
      setText(e.currentTarget.value)
      setComposing(false)
    },
  }
}
