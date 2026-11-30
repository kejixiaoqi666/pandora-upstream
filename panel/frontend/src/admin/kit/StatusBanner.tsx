import css from './StatusBanner.module.css'

/** 详情页顶部的状态横幅：一句话说现在怎么样，右边给下一步（链接或按钮） */
export interface StatusBannerProps {
  tone: 'ok' | 'warn' | 'danger' | 'info' | 'neutral'
  title: string
  body?: string
  action?: { label: string; href?: string; onClick?: () => void; disabled?: boolean } | null
}

export function StatusBanner({ tone, title, body, action }: StatusBannerProps) {
  return (
    <div className={`${css.banner} ${css[tone]}`} role="status">
      <div className={css.text}>
        <strong>{title}</strong>
        {body ? <span>{body}</span> : null}
      </div>
      {action?.href ? (
        <a className={css.action} href={action.href}>
          {action.label} →
        </a>
      ) : action?.onClick ? (
        <button type="button" className={css.action} disabled={action.disabled} onClick={action.onClick}>
          {action.label} →
        </button>
      ) : null}
    </div>
  )
}
