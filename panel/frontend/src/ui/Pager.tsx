import { useState, type FormEvent } from 'react'
import { Button } from './Button'
import { cx } from './cx'
import { Input } from './Input'
import { offsetOfPage, pageCount, pageOf, parsePage } from './pager-logic'
import css from './Pager.module.css'
import { Select } from './Select'

export interface PagerProps {
  total: number
  limit: number
  offset: number
  onChange: (offset: number) => void
  className?: string
  /** 放进 Table 的 footer 里：去掉自身内边距，由表尾负责 */
  inline?: boolean
  /** 跳页：多出「首页」「末页」和页码输入框；页数很多的列表用，缺省不开 */
  jump?: boolean
  /** 每页条数的可选档位，要和 onLimitChange 一起给；当前条数不在档位里时补进去 */
  sizes?: readonly number[]
  /** 选了新条数：调用方自己把 offset 落到含原首行的那一页（pager-logic 的 offsetAfterLimitChange） */
  onLimitChange?: (limit: number) => void
}

export function Pager({ total, limit, offset, onChange, className, inline = false, jump = false, sizes, onLimitChange }: PagerProps) {
  const multi = total > limit
  const sizeOptions = sizes && onLimitChange ? sizeList(sizes, limit) : null
  // 只有一页时仍给条数选择（档位里最小的都装不下才有意义）
  const showSizes = sizeOptions !== null && total > sizeOptions[0]!
  if (!multi && !showSizes) return null
  const pages = pageCount(total, limit)
  const current = pageOf(offset, limit)
  const lastOffset = offsetOfPage(pages, limit)
  return (
    <nav className={cx(css.pager, inline && css.inline, (jump || showSizes) && css.wrap, className)} aria-label="分页">
      <span aria-live="polite">
        第 {current} / {pages} 页 · 共 {total} 条
      </span>
      {showSizes && (
        <Select
          size="sm"
          aria-label="每页条数"
          options={sizeOptions.map((n) => ({ value: String(n), label: `${n} 条/页` }))}
          value={String(limit)}
          fieldClassName={css.sizeField}
          onChange={(e) => onLimitChange!(Number.parseInt(e.target.value, 10))}
        />
      )}
      {multi && jump && (
        <Button size="xs" disabled={offset === 0} onClick={() => onChange(0)}>
          首页
        </Button>
      )}
      {multi && (
        <Button size="xs" disabled={offset === 0} onClick={() => onChange(Math.max(0, offset - limit))}>
          上一页
        </Button>
      )}
      {multi && (
        <Button size="xs" disabled={offset + limit >= total} onClick={() => onChange(offset + limit)}>
          下一页
        </Button>
      )}
      {multi && jump && (
        <Button size="xs" disabled={offset >= lastOffset} onClick={() => onChange(lastOffset)}>
          末页
        </Button>
      )}
      {multi && jump && <JumpBox key={current} pages={pages} onGo={(p) => onChange(offsetOfPage(p, limit))} />}
    </nav>
  )
}

/** 档位去重排序，当前条数不在里面就补进去 */
function sizeList(sizes: readonly number[], limit: number): number[] {
  return [...new Set([...sizes, limit])].sort((a, b) => a - b)
}

/** 页码输入框：回车或点「跳转」；输入不合法就标红、不跳。换页后整个重挂（key），草稿自然清空 */
function JumpBox({ pages, onGo }: { pages: number; onGo: (page: number) => void }) {
  const [draft, setDraft] = useState('')
  const [bad, setBad] = useState(false)
  const submit = (e: FormEvent) => {
    e.preventDefault()
    const p = parsePage(draft, pages)
    if (p === null) return setBad(true)
    onGo(p)
  }
  return (
    <form className={css.jump} onSubmit={submit}>
      <Input
        size="sm"
        mono
        inputMode="numeric"
        autoComplete="off"
        aria-label="跳转到第几页"
        placeholder="页码"
        value={draft}
        aria-invalid={bad || undefined}
        title={bad ? '请输入页码（数字）' : undefined}
        fieldClassName={css.jumpField}
        onChange={(e) => {
          setDraft(e.target.value)
          setBad(false)
        }}
      />
      <Button size="xs" type="submit">
        跳转
      </Button>
    </form>
  )
}
