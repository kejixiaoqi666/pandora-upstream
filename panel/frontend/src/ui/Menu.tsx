import { createContext, useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState, type CSSProperties, type KeyboardEvent, type ReactNode } from 'react'
import { cx } from './cx'
import css from './Menu.module.css'
import { menuPlacement, visibleArea, type MenuPlacement } from './menu-placement'

/**
 * 菜单浮起来（position: fixed，按触发按钮在视口里的位置摆）：放在会裁切内容的容器里时用。
 * Table 默认的横向滚动容器、盒子（overflow 不是 visible）会把行里的「⋯」菜单切成半截；
 * 浮起来就不受容器裁切，表格照样能横向滚动。与 Select 的下拉同一做法：不挂到 body，
 * 在弹窗（<dialog>，顶层）里也照样在弹窗之上。页面滚动或窗口变化时位置会过期，直接收起。
 */
export const MenuFloatContext = createContext(false)

export type MenuEntry =
  | {
      kind?: 'item'
      key: string
      label: ReactNode
      /** 左侧图标（Hugeicons 16px），颜色随文字 */
      icon?: ReactNode
      onSelect: () => void
      /** 右侧辅助信息（余额等），--text-2 等宽数字 */
      hint?: ReactNode
      /** 当前页：--surface-3 底 */
      current?: boolean
      danger?: boolean
      disabled?: boolean
    }
  | {
      kind: 'toggle'
      key: string
      label: ReactNode
      /** 左侧图标（Hugeicons 16px），颜色随文字 */
      icon?: ReactNode
      checked: boolean
      onChange: (checked: boolean) => void
    }
  | {
      /** 一行里的小分段单选（如「外观 浅色 / 深色」）：选项是 menuitemradio，点了不收起菜单 */
      kind: 'choice'
      key: string
      label: ReactNode
      icon?: ReactNode
      options: readonly { value: string; label: ReactNode }[]
      value: string
      onChange: (value: string) => void
    }
  | { kind: 'separator'; key: string }

export interface MenuProps {
  /** 触发按钮的内容（头像、「更多」图标、文字） */
  trigger: ReactNode
  /** 触发按钮只有图标时必须给 */
  triggerLabel?: string
  triggerClassName?: string
  entries: readonly MenuEntry[]
  /** 菜单顶部的非交互内容，如用户名与邮箱 */
  header?: ReactNode
  align?: 'start' | 'end'
  label: string
  className?: string
  /** 菜单面板的 className，用于改宽度（后台账户菜单与侧栏同宽） */
  menuClassName?: string
  /** 优先弹出的方向：bottom（默认）在触发按钮下方，top 向上；这一边放不下而另一边放得下时自动翻过去，两边都放不下时在空间大的一边限高、菜单内滚动 */
  placement?: 'bottom' | 'top'
  /** 受控打开状态；不传则自管 */
  open?: boolean
  onOpenChange?: (open: boolean) => void
}

export function Menu({
  trigger,
  triggerLabel,
  triggerClassName,
  entries,
  header,
  align = 'end',
  label,
  className,
  menuClassName,
  placement = 'bottom',
  open: controlledOpen,
  onOpenChange,
}: MenuProps) {
  const [ownOpen, setOwnOpen] = useState(false)
  const open = controlledOpen ?? ownOpen
  const setOpen = useCallback(
    (next: boolean) => {
      if (controlledOpen === undefined) setOwnOpen(next)
      onOpenChange?.(next)
    },
    [controlledOpen, onOpenChange],
  )
  const menuId = useId()
  const root = useRef<HTMLDivElement>(null)
  const button = useRef<HTMLButtonElement>(null)
  const items = useRef<(HTMLButtonElement | null)[]>([])
  const pendingFocus = useRef<'first' | 'last' | null>(null)
  const menu = useRef<HTMLDivElement>(null)
  const [place, setPlace] = useState<MenuPlacement>({ side: placement })
  const floating = useContext(MenuFloatContext)
  const [fixedAt, setFixedAt] = useState<CSSProperties | null>(null)

  // 打开时与条目变了（如切到二级菜单）时量一次：先撤掉限高取自然高度，再决定朝哪边、要不要限高；在绘制前完成，不闪
  useLayoutEffect(() => {
    const el = menu.current
    const trigger = button.current
    if (!open || !el || !trigger) return
    el.style.maxHeight = ''
    const rect = trigger.getBoundingClientRect()
    // 浮起来时只受视口限制；否则还要与每个会裁切的祖先取交集
    const area = floating ? { top: 0, bottom: window.innerHeight } : visibleArea(root.current ?? trigger)
    const next = menuPlacement(rect, area, el.offsetHeight, placement)
    if (floating) {
      const gap = 6
      const vertical = next.side === 'top' ? { top: 'auto', bottom: window.innerHeight - rect.top + gap } : { top: rect.bottom + gap, bottom: 'auto' }
      const horizontal = align === 'end' ? { right: Math.max(0, window.innerWidth - rect.right), left: 'auto' } : { left: Math.max(0, rect.left), right: 'auto' }
      setFixedAt({ ...vertical, ...horizontal })
    }
    // 限高直接写 DOM：上面为了量自然高度清掉了它，state 没变时 React 不会再写回去
    el.style.maxHeight = next.maxHeight == null ? '' : `${next.maxHeight}px`
    setPlace((prev) => (prev.side === next.side && prev.maxHeight === next.maxHeight ? prev : next))
  }, [open, entries, header, placement, floating, align])

  // 浮起来的菜单：页面（或表格横向）滚动、窗口变化后位置就不对了，收起；菜单自己内部滚动不算
  useEffect(() => {
    if (!open || !floating) return
    const onScroll = (event: Event) => {
      if (menu.current?.contains(event.target as Node)) return
      setOpen(false)
    }
    const onResize = () => setOpen(false)
    window.addEventListener('scroll', onScroll, true)
    window.addEventListener('resize', onResize)
    return () => {
      window.removeEventListener('scroll', onScroll, true)
      window.removeEventListener('resize', onResize)
    }
  }, [open, floating, setOpen])

  const focusables = () => items.current.filter((el): el is HTMLButtonElement => el != null && !el.disabled)

  const close = useCallback(
    (restoreFocus: boolean) => {
      setOpen(false)
      if (restoreFocus) button.current?.focus()
    },
    [setOpen],
  )

  // 打开后把焦点放到第一项（或按上键打开时的最后一项）
  useEffect(() => {
    if (!open || !pendingFocus.current) return
    const list = focusables()
    ;(pendingFocus.current === 'first' ? list[0] : list[list.length - 1])?.focus()
    pendingFocus.current = null
  }, [open])

  // 点菜单外关闭；焦点离开菜单（Tab 走出去）也关闭
  useEffect(() => {
    if (!open) return
    const onPointer = (event: PointerEvent) => {
      const target = event.target as Element | null
      // 受控时外部开关（如底部标签栏「我的」）自己负责切换，这里不抢先关掉
      if (target?.closest?.('[data-menu-toggle]')) return
      if (!root.current?.contains(target)) close(false)
    }
    document.addEventListener('pointerdown', onPointer)
    return () => document.removeEventListener('pointerdown', onPointer)
  }, [open, close])

  const openWith = (focus: 'first' | 'last') => {
    pendingFocus.current = focus
    setOpen(true)
  }

  const onMenuKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    const list = focusables()
    const at = list.indexOf(document.activeElement as HTMLButtonElement)
    const move = (index: number) => {
      event.preventDefault()
      list[(index + list.length) % list.length]?.focus()
    }
    if (event.key === 'ArrowDown') move(at + 1)
    else if (event.key === 'ArrowUp') move(at - 1)
    else if (event.key === 'Home') move(0)
    else if (event.key === 'End') move(list.length - 1)
    else if (event.key === 'Escape') {
      event.preventDefault()
      close(true)
    } else if (event.key === 'Tab') close(false)
  }

  let index = 0
  return (
    <div ref={root} className={cx(css.root, className)}>
      <button
        ref={button}
        type="button"
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        aria-label={triggerLabel}
        className={cx(css.trigger, triggerClassName)}
        onClick={() => (open ? close(false) : openWith('first'))}
        onKeyDown={(event) => {
          if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
            event.preventDefault()
            openWith(event.key === 'ArrowDown' ? 'first' : 'last')
          }
        }}
      >
        {trigger}
      </button>
      {open && (
        <div
          id={menuId}
          ref={menu}
          role="menu"
          aria-label={label}
          className={cx(css.menu, align === 'end' ? css.end : css.start, place.side === 'top' && css.top, place.maxHeight != null && css.capped, floating && css.floating, menuClassName)}
          style={floating && fixedAt ? fixedAt : undefined}
          onKeyDown={onMenuKeyDown}
        >
          {header != null && (
            <>
              <div className={css.header}>{header}</div>
              <div role="separator" className={css.separator} />
            </>
          )}
          {entries.map((entry) => {
            if (entry.kind === 'separator') return <div key={entry.key} role="separator" className={css.separator} />
            if (entry.kind === 'choice') {
              // choice 是 group + 一排 menuitemradio，每个选项占一个 slot、进方向键顺序；点选项不收起菜单
              return (
                <div
                  key={entry.key}
                  role="group"
                  aria-label={typeof entry.label === 'string' ? entry.label : undefined}
                  className={css.choice}
                >
                  {entry.icon != null && (
                    <span className={css.icon} aria-hidden="true">
                      {entry.icon}
                    </span>
                  )}
                  <span className={css.label}>{entry.label}</span>
                  <span className={css.seg}>
                    {entry.options.map((option) => {
                      const slot = index++
                      return (
                        <button
                          key={option.value}
                          ref={(el) => {
                            items.current[slot] = el
                          }}
                          type="button"
                          role="menuitemradio"
                          aria-checked={option.value === entry.value}
                          tabIndex={-1}
                          className={cx(css.segOption, option.value === entry.value && css.segOn)}
                          onClick={() => entry.onChange(option.value)}
                        >
                          {option.label}
                        </button>
                      )
                    })}
                  </span>
                </div>
              )
            }
            const slot = index++
            const ref = (el: HTMLButtonElement | null) => {
              items.current[slot] = el
            }
            if (entry.kind === 'toggle') {
              return (
                <button
                  key={entry.key}
                  ref={ref}
                  type="button"
                  role="menuitemcheckbox"
                  aria-checked={entry.checked}
                  tabIndex={-1}
                  className={css.item}
                  onClick={() => entry.onChange(!entry.checked)}
                >
                  {entry.icon != null && (
                    <span className={css.icon} aria-hidden="true">
                      {entry.icon}
                    </span>
                  )}
                  <span className={css.label}>{entry.label}</span>
                  <span className={cx(css.switch, entry.checked && css.switchOn)} aria-hidden="true" />
                </button>
              )
            }
            return (
              <button
                key={entry.key}
                ref={ref}
                type="button"
                role="menuitem"
                tabIndex={-1}
                disabled={entry.disabled}
                aria-current={entry.current ? 'page' : undefined}
                className={cx(css.item, entry.current && css.current, entry.danger && css.danger)}
                onClick={() => {
                  close(true)
                  entry.onSelect()
                }}
              >
                {entry.icon != null && (
                  <span className={css.icon} aria-hidden="true">
                    {entry.icon}
                  </span>
                )}
                <span className={css.label}>{entry.label}</span>
                {entry.hint != null && <span className={css.hint}>{entry.hint}</span>}
              </button>
            )
          })}
        </div>
      )}
    </div>
  )
}
