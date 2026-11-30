import { useEffect, useState } from 'react'
import { SearchField } from '../../../ui'

/** 搜索框：输入 300ms 后才回写；值被外部改了（地址前进后退、清除条件）跟着走。用户列表与批量运营的筛选共用 */
export function SearchBox({ value, onChange }: { value: string; onChange: (q: string) => void }) {
  const [text, setText] = useState(value)
  const [synced, setSynced] = useState(value)
  if (value !== synced) {
    setSynced(value)
    setText(value)
  }
  useEffect(() => {
    if (text === value) return
    const timer = setTimeout(() => onChange(text), 300)
    return () => clearTimeout(timer)
  }, [text, value, onChange])
  return (
    <SearchField
      aria-label="搜索用户"
      placeholder="邮箱、用户 ID 或订阅令牌"
      width={240}
      value={text}
      onChange={(e) => setText(e.target.value)}
    />
  )
}
