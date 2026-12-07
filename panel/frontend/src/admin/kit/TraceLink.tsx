import type { MouseEvent, ReactNode } from 'react'
import { href } from '../../core/router'
import { cx } from '../../ui/cx'
import css from './TraceLink.module.css'

// 后台里凡是出现 IP 或账号邮箱的地方都用这两个组件：点一下跳到「安全 › 溯源」。
// 溯源页认 ?ip= 与 ?account=（用户 id），没有用户 id 只有邮箱时退到 ?q=（邮箱片段搜索）。

const TRACE_PATH = '/security/todo/trace'

/** 只给真实的 IP 字面量做链接：掩码（含 *）、占位、回环、说明文字不链。 */
export function traceableIp(ip: string | null | undefined): string | null {
  const v = (ip ?? '').trim().replace(/^::ffff:/i, '')
  if (!v || v.includes('*') || v.includes(' ')) return null
  const v4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})(\/\d{1,2})?$/.exec(v)
  if (v4) {
    if (v4[1] === '127' || v4[1] === '0') return null
    return v
  }
  if (/^[0-9a-f:]+(\/\d{1,3})?$/i.test(v) && v.includes(':')) return v === '::1' ? null : v
  return null
}

// 链接在表格行 / 可点卡片里时，别把点击冒泡给行
function stop(e: MouseEvent) {
  e.stopPropagation()
}

export interface IpLinkProps {
  ip: string | null | undefined
  /** 显示内容；缺省显示 ip 本身 */
  children?: ReactNode
  className?: string
}

/** IP → 溯源。不是可溯源的 IP（空、掩码、回环）时原样显示文字。 */
export function IpLink({ ip, children, className }: IpLinkProps) {
  const target = traceableIp(ip)
  const text = children ?? (ip || '—')
  if (!target) return <span className={className}>{text}</span>
  return (
    <a className={cx(css.link, className)} href={href(TRACE_PATH, { ip: target.replace(/\/\d+$/, '') })} title={`溯源 ${target}`} onClick={stop}>
      {text}
    </a>
  )
}

export interface AccountLinkProps {
  /** 用户 id；有就按账号溯源 */
  id?: string | null
  email?: string | null
  /** 没有邮箱时的显示 */
  fallback?: string
  className?: string
  children?: ReactNode
}

/** 账号邮箱 → 溯源。有用户 id 走 ?account=，只有邮箱走 ?q=，都没有就纯文字。 */
export function AccountLink({ id, email, fallback = '—', className, children }: AccountLinkProps) {
  const text = children ?? (email || fallback)
  const query = id ? { account: id } : email && email.includes('@') && !email.includes('*') ? { q: email } : null
  if (!query) return <span className={className}>{text}</span>
  return (
    <a className={cx(css.link, className)} href={href(TRACE_PATH, query)} title={`溯源 ${email || id}`} onClick={stop}>
      {text}
    </a>
  )
}
