import { Checkbox } from '../../../ui'
import css from './PoolPicker.module.css'

export interface PoolOption {
  id: string
  name: string
  status: string
  /** 没绑任何在用套餐时的补充说明（可选） */
  note?: string
}

/** 权限组多选：节点可以同时属于多个权限组（与 Xboard 的节点「权限组」多选同一做法） */
export function PoolPicker({
  pools,
  value,
  onChange,
  label = '权限组',
  emptyText = '还没有权限组，先到「权限组」新建',
  hint,
  error,
  disabled,
}: {
  pools: readonly PoolOption[]
  value: readonly string[]
  onChange: (next: string[]) => void
  label?: string
  /** 一个选项都没有时的提示（路由组复用这个多选） */
  emptyText?: string
  hint?: string
  error?: string
  disabled?: boolean
}) {
  const toggle = (id: string) => onChange(value.includes(id) ? value.filter((v) => v !== id) : [...value, id])
  return (
    <div className={css.picker} role="group" aria-label={label} data-invalid={error ? '' : undefined}>
      <div className={css.label}>{label}</div>
      {pools.length === 0 ? (
        <p className={css.hint}>{emptyText}</p>
      ) : (
        <div className={css.list}>
          {pools.map((p) => (
            <Checkbox
              key={p.id}
              checked={value.includes(p.id)}
              // 已停用的组不能新选，但已经在里面的要能取消
              disabled={disabled || (p.status === 'disabled' && !value.includes(p.id))}
              label={p.note ? `${p.name} · ${p.note}` : p.name}
              onChange={() => toggle(p.id)}
            />
          ))}
        </div>
      )}
      {hint && !error && <p className={css.hint}>{hint}</p>}
      {error && (
        <p className={css.error} role="alert">
          {error}
        </p>
      )}
    </div>
  )
}
