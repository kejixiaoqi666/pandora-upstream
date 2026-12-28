import { useEffect, useState, type InputHTMLAttributes, type KeyboardEvent, type ReactNode } from 'react'
import { cx } from '../../ui/cx'
import { call, ShopError, withShop } from './api'
import { belowMinimum, methodKey, methodRows, money } from './logic'
import { payMethodsSchema, type PayMethod } from './schemas'
import css from './Shop.module.css'

// 分站页的小部件：单选列表、输入框、报错、付款方式。直接引组件文件（单页内联构建，经 ui/index.ts 会连带出 worker）。

/** 一组单选（买多久、付款方式）：方向键在可选项之间移动 */
export function Options({ label, compact, children }: { label: string; compact?: boolean; children: ReactNode }) {
  function move(e: KeyboardEvent<HTMLDivElement>) {
    if (!['ArrowDown', 'ArrowUp', 'ArrowRight', 'ArrowLeft'].includes(e.key)) return
    const all = Array.from(e.currentTarget.querySelectorAll<HTMLButtonElement>('[role="radio"]:not([disabled])'))
    const at = all.findIndex((b) => b === e.target)
    if (at < 0) return
    e.preventDefault()
    const next = all[(at + (e.key === 'ArrowDown' || e.key === 'ArrowRight' ? 1 : all.length - 1)) % all.length]
    next?.focus()
    next?.click()
  }
  return (
    <div role="radiogroup" aria-label={label} className={cx(css.options, compact && css.compact)} onKeyDown={move}>
      {children}
    </div>
  )
}

export function Option({ checked, disabled, title, sub, value, onPick }: { checked: boolean; disabled?: boolean; title: ReactNode; sub?: ReactNode; value?: ReactNode; onPick: () => void }) {
  return (
    <button type="button" role="radio" aria-checked={checked} tabIndex={checked ? 0 : -1} disabled={disabled} className={css.option} onClick={onPick}>
      <span className={css.dot} aria-hidden="true" />
      <span className={css.optMain}>
        <span className={css.optTitle}>{title}</span>
        {sub && <span className={css.optSub}>{sub}</span>}
      </span>
      {value !== undefined && <span className={css.optValue}>{value}</span>}
    </button>
  )
}

export function Field({ label, hint, mono, ...rest }: { label: string; hint?: string; mono?: boolean } & InputHTMLAttributes<HTMLInputElement>) {
  return (
    <label className={css.field}>
      <span>{label}</span>
      <input {...rest} className={cx(mono && css.mono)} />
      {hint && <small>{hint}</small>}
    </label>
  )
}

export function Err({ text }: { text: string | null | undefined }) {
  return text ? (
    <p className={css.err} role="alert">
      {text}
    </p>
  ) : null
}

/** GET v1/shop/pay-methods?amount=：金额变了重取 */
export function usePayMethods(s: string, amount: number) {
  const [state, setState] = useState<{ amount: number; rows: PayMethod[] | null; error: string | null }>({ amount, rows: null, error: null })
  const [tries, setTries] = useState(0)
  useEffect(() => {
    let live = true
    call(withShop('/v1/shop/pay-methods', s, { amount: String(amount) }), payMethodsSchema)
      .then((d) => live && setState({ amount, rows: methodRows(d.methods, amount), error: null }))
      .catch((e: unknown) => live && setState({ amount, rows: null, error: e instanceof ShopError ? e.message : '付款方式没加载出来' }))
    return () => {
      live = false
    }
  }, [s, amount, tries])
  const fresh = state.amount === amount
  return { rows: fresh ? state.rows : null, error: fresh ? state.error : null, retry: () => setTries((n) => n + 1) }
}

/** 付款方式单选：付不了这笔钱的置灰并写最低额；加收手续费的写出来 */
export function MethodPicker({ rows, error, retry, amount, value, onChange }: ReturnType<typeof usePayMethods> & { amount: number; value: PayMethod | null; onChange: (m: PayMethod) => void }) {
  if (error)
    return (
      <div className={css.note}>
        {error}{' '}
        <button type="button" className={css.back} onClick={retry}>
          重新加载
        </button>
      </div>
    )
  if (!rows)
    return (
      <Options label="付款方式">
        <Option checked={false} disabled title="加载中…" onPick={() => undefined} />
      </Options>
    )
  if (rows.length === 0) return <p className={css.note}>店里暂时收不了款，请稍后再来或联系店主。</p>
  return (
    <Options label="付款方式" compact>
      {rows.map((m) => {
        const low = belowMinimum(m, amount)
        const fee = m.fee ?? 0
        return (
          <Option
            key={methodKey(m)}
            checked={value !== null && methodKey(value) === methodKey(m)}
            disabled={low}
            title={m.label}
            sub={low ? `最低付 ${money(m.min_amount)}` : fee > 0 ? `手续费 ${money(fee)}` : undefined}
            onPick={() => onChange(m)}
          />
        )
      })}
    </Options>
  )
}
