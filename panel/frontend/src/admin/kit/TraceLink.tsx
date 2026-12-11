import { createContext, useContext, useMemo, type MouseEvent, type ReactNode } from 'react'
import { href } from '../../core/router'
import { cx } from '../../ui/cx'
import css from './TraceLink.module.css'

// 后台里凡是出现 IP 或账号邮箱的地方都用这两个组件：点一下在原地弹出溯源卡（IP 画像 / 账号画像，外框挂的抽屉），
// 不离开当前页面（xiaobai 12-11）。链接仍是「安全 › 溯源」的真地址：新标签页打开、复制链接照常，
// 没有外框（测试、单独渲染）或身处别的弹层里时也照旧跳页（弹窗上不再开弹窗）。
// 溯源页认 ?ip= 与 ?account=（用户 id），没有用户 id 只有邮箱时退到 ?q=（邮箱片段搜索，只能跳页）。

const TRACE_PATH = '/security/todo/trace'

export type TraceTarget = { kind: 'ip' | 'account'; key: string }

interface TraceOpener {
  open: (t: TraceTarget) => void
  /** 溯源卡自己里面：链接在卡内前进一层，不算「弹窗上开弹窗」 */
  inDrawer: boolean
}

const TraceContext = createContext<TraceOpener | null>(null)

/** 外框给整个后台挂一个（打开抽屉）；溯源卡里再挂一个（卡内前进） */
export function TraceProvider({ open, inDrawer = false, children }: { open: (t: TraceTarget) => void; inDrawer?: boolean; children: ReactNode }) {
  const value = useMemo(() => ({ open, inDrawer }), [open, inDrawer])
  return <TraceContext.Provider value={value}>{children}</TraceContext.Provider>
}

/** 非链接的入口（排行条、整行可点）要原地弹出溯源卡时用；没有外框时是 null，调用方照旧跳页 */
export function useOpenTrace(): ((t: TraceTarget) => void) | null {
  return useContext(TraceContext)?.open ?? null
}

function useTraceClick(target: TraceTarget | null) {
  const ctx = useContext(TraceContext)
  return (e: MouseEvent<HTMLAnchorElement>) => {
    // 链接在表格行 / 可点卡片里时，别把点击冒泡给行
    e.stopPropagation()
    if (!ctx || !target || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
    if (!ctx.inDrawer && e.currentTarget.closest('dialog')) return
    e.preventDefault()
    ctx.open(target)
  }
}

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

export interface IpLinkProps {
  ip: string | null | undefined
  /** 显示内容；缺省显示 ip 本身 */
  children?: ReactNode
  className?: string
}

/** IP → 溯源。不是可溯源的 IP（空、掩码、回环）时原样显示文字。 */
export function IpLink({ ip, children, className }: IpLinkProps) {
  const target = traceableIp(ip)
  const key = target?.replace(/\/\d+$/, '') ?? ''
  const onClick = useTraceClick(target ? { kind: 'ip', key } : null)
  const text = children ?? (ip || '—')
  if (!target) return <span className={className}>{text}</span>
  return (
    <a className={cx(css.link, className)} href={href(TRACE_PATH, { ip: key })} title={`溯源 ${target}`} onClick={onClick}>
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
  const onClick = useTraceClick(id ? { kind: 'account', key: id } : null)
  if (!query) return <span className={className}>{text}</span>
  return (
    <a className={cx(css.link, className)} href={href(TRACE_PATH, query)} title={`溯源 ${email || id}`} onClick={onClick}>
      {text}
    </a>
  )
}
