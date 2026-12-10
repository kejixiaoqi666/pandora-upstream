// 用户端按钮（样稿 .btn）：primary 实心、hot 外观同实心（语义：每屏最主要的动作）、soft 白底、danger 红色实心、text 行内文字按钮；给 href 渲染成链接，busy 时禁用并转圈
import {
  type AnchorHTMLAttributes,
  type ButtonHTMLAttributes,
  type ReactNode,
} from 'react'
import { cx } from '../../ui/cx'
import css from './Btn.module.css'

export type BtnTone = 'primary' | 'hot' | 'soft' | 'danger' | 'text'

interface BtnBase {
  tone?: BtnTone
  size?: 'md' | 'sm'
  grow?: boolean
  full?: boolean
  className?: string
  children: ReactNode
}

export type BtnLinkProps = BtnBase &
  { href: string } &
  Omit<AnchorHTMLAttributes<HTMLAnchorElement>, 'href' | 'className' | 'children'>

export type BtnButtonProps = BtnBase &
  { href?: undefined; busy?: boolean } &
  Omit<ButtonHTMLAttributes<HTMLButtonElement>, 'className' | 'children'>

export type BtnProps = BtnLinkProps | BtnButtonProps

function btnClass(
  tone: BtnTone,
  size: 'md' | 'sm',
  grow: boolean,
  full: boolean,
  busy: boolean,
  className?: string,
): string {
  return cx(
    css.btn,
    tone !== 'primary' && css[tone],
    size === 'sm' && css.sm,
    grow && css.grow,
    full && css.full,
    busy && css.busy,
    className,
  )
}

export function Btn(props: BtnProps) {
  const {
    tone = 'primary',
    size = 'md',
    grow = false,
    full = false,
    className,
    children,
    ...rest
  } = props

  if ('href' in rest && rest.href !== undefined) {
    const { href, ...anchorRest } = rest as Omit<BtnLinkProps, keyof BtnBase>
    return (
      <a href={href} className={btnClass(tone, size, grow, full, false, className)} {...anchorRest}>
        {children}
      </a>
    )
  }

  const { busy = false, disabled, type = 'button', ...buttonRest } = rest as Omit<BtnButtonProps, keyof BtnBase>
  return (
    <button
      type={type}
      disabled={disabled || busy}
      aria-busy={busy || undefined}
      className={btnClass(tone, size, grow, full, busy, className)}
      {...buttonRest}
    >
      {/* 转圈常驻、不忙时 hidden：按需插入会插在文字节点前面，整页翻译把那个文本节点换掉后 insertBefore 抛错、整页崩 */}
      <span className={css.spinner} aria-hidden="true" hidden={!busy} />
      {children}
    </button>
  )
}
