import { useEffect } from 'react'
import { navigate, type useHashLocation } from '../core/router'

// ---------------------------------------------------------------------------
// 深链定位（管理端规范第 8 节）：地址带 ?focus=<锚> 进页时，找页面里 data-focus="<锚>" 的那一块，
// 滚到视口中间、描边约 1.6 秒（Shell.module.css 的 [data-focus-hit]），并把焦点放到这一块里第一个控件上。
// 数据还在加载时这一块还没画出来，所以盯着 DOM 等它出现，最多 WAIT_MS；等不到就安静地停在页顶。
// 处理完把 focus 从地址里拿掉（replace），刷新、返回不会再跳一次；再从 ⌘K 选同一项时地址变了，会重新定位。
// ---------------------------------------------------------------------------
export const FOCUS_WAIT_MS = 3000
export const FOCUS_HIT_MS = 1600

const FOCUSABLE = 'input:not([disabled]), select:not([disabled]), textarea:not([disabled]), button:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])'

/** 在 root 里找锚对应的块；锚只认登记过的普通字串，不拼进选择器以外的地方 */
export function findFocusTarget(root: ParentNode, anchor: string): HTMLElement | null {
  return root.querySelector<HTMLElement>(`[data-focus="${CSS.escape(anchor)}"]`)
}

/** 落到后页面还在长（上面的块数据才回来）时，这段时间里跟着重新对准 */
export const FOCUS_SETTLE_MS = 1000

/** 滚到、描边、聚焦；描边到时自己撤（不随地址里的 focus 被拿掉而撤） */
export function revealFocusTarget(el: HTMLElement): void {
  const reduced = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
  // 比大半屏还高的块对齐顶部，免得居中后标题跑到视口上面
  const align = (): ScrollLogicalPosition => (el.getBoundingClientRect().height > window.innerHeight * 0.6 ? 'start' : 'center')
  el.scrollIntoView({ block: align(), behavior: reduced ? 'auto' : 'smooth' })
  el.setAttribute('data-focus-hit', '')
  // 先描边再聚焦：preventScroll 免得聚焦把刚居中的块又推到边上；块里还没有控件（数据在加载）就聚焦块本身
  const control = el.querySelector<HTMLElement>(FOCUSABLE)
  if (control) control.focus({ preventScroll: true })
  else {
    if (!el.hasAttribute('tabindex')) el.setAttribute('tabindex', '-1')
    el.focus({ preventScroll: true })
  }
  window.setTimeout(() => el.removeAttribute('data-focus-hit'), FOCUS_HIT_MS)
  // 上面的块晚到会把目标往下推：页面高度变了就再对准一次（不再平滑，免得来回晃），只跟 FOCUS_SETTLE_MS
  const main = el.closest('main') ?? document.body
  const resize = new ResizeObserver(() => el.scrollIntoView({ block: align(), behavior: 'auto' }))
  resize.observe(main)
  window.setTimeout(() => resize.disconnect(), FOCUS_SETTLE_MS)
}

export function useFocusParam(location: ReturnType<typeof useHashLocation>): void {
  const anchor = location.query.get('focus')
  const path = location.path
  useEffect(() => {
    if (!anchor) return
    const done = (el: HTMLElement | null) => {
      observer.disconnect()
      window.clearTimeout(giveUp)
      if (el) revealFocusTarget(el)
      const rest = Object.fromEntries([...location.query].filter(([k]) => k !== 'focus'))
      navigate(path, { replace: true, query: Object.keys(rest).length > 0 ? rest : undefined })
    }
    const observer = new MutationObserver(() => {
      const el = findFocusTarget(document, anchor)
      if (el) done(el)
    })
    const giveUp = window.setTimeout(() => done(null), FOCUS_WAIT_MS)
    const now = findFocusTarget(document, anchor)
    if (now) done(now)
    else observer.observe(document.body, { childList: true, subtree: true })
    return () => {
      observer.disconnect()
      window.clearTimeout(giveUp)
    }
    // location.query 每次都是新对象；只在锚或页面变了时重跑
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [anchor, path])
}
