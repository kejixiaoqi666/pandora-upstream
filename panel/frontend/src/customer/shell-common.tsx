import {
  useCallback,
  useEffect,
  useId,
  useRef,
  useState,
  useSyncExternalStore,
  type KeyboardEvent,
} from 'react'
import { formatMoney } from '../core/format'
import { setTheme, useTheme } from '../core/theme'
import { ScreenFrame } from '../shell/ScreenFrame'
import { useRealtime } from '../shell/realtime'
import { useRuntime } from '../shell/runtime'
import { reportDevice } from './device-probe'
import { PageHeadProvider, type PageHead } from './head'
import { Icon } from './kit'
import type { PageKey } from './pages'
import { displayName, useBalance, usePendingOrderCount, useCustomerMe, useUnreadCount } from './queries'
import { SCREENS } from './screens'

// 用户端各套外框（classic 的 Shell、顶栏 skins/topnav、Vitayr 与 aurora 共用的 skins/sidebar）共用的行为与数据（4.8）。
// 这里只放「做什么」：取数、账户菜单的开合与键盘、页面挂载；「长什么样」（标记、类名、样式）留在各自的外框里。

const DESKTOP_MQ = '(min-width: 960px)'

function subscribeDesktop(onStoreChange: () => void) {
  const mq = window.matchMedia(DESKTOP_MQ)
  mq.addEventListener('change', onStoreChange)
  return () => mq.removeEventListener('change', onStoreChange)
}

/** 桌面（≥ 960）：外框的显隐交给 CSS 断点，这里只给要按宽度换行为的地方用（#/me 落点、抽屉） */
export function useDesktop(): boolean {
  return useSyncExternalStore(subscribeDesktop, () => window.matchMedia(DESKTOP_MQ).matches, () => false)
}

/** 外框都要的：设备特征上报、账号、余额、待付笔数、未读数，以及本入口唯一的一条实时推送 */
export function useShellData() {
  const { api } = useRuntime()
  const deviceReported = useRef(false)
  // 外框只在登录后挂上：每次登录（含刷新页面恢复登录）静默报一次设备特征，开关关着或失败都不打扰用户
  useEffect(() => {
    if (deviceReported.current) return
    deviceReported.current = true
    reportDevice(api)
  }, [api])
  const me = useCustomerMe()
  const balance = useBalance()
  const pending = usePendingOrderCount()
  const unread = useUnreadCount()
  useRealtime(true)
  return {
    name: displayName(me.data),
    email: me.data?.email ?? '',
    balance: balance.data ? formatMoney(balance.data.balance) : null,
    pending,
    unread,
  }
}

/** 页面标题（usePageHead 交上来的）与标题行右侧插槽的挂点 */
export function useHeadSlot() {
  const [head, setHead] = useState<PageHead | null>(null)
  const [aside, setAside] = useState<HTMLElement | null>(null)
  return { head, setHead, aside, setAside }
}

/** 当前页：错误边界按规范地址重置，页面经 PageHeadProvider 交标题、往插槽里放控件 */
export function ScreenOutlet({
  page,
  rest,
  canonical,
  setHead,
  aside,
}: {
  page: PageKey
  rest: string[]
  canonical: string
  setHead: (head: PageHead | null) => void
  aside: HTMLElement | null
}) {
  const Screen = SCREENS[page]
  return (
    <ScreenFrame resetKey={canonical}>
      <PageHeadProvider set={setHead} aside={aside}>
        <Screen rest={rest} />
      </PageHeadProvider>
    </ScreenFrame>
  )
}

/** 侧栏导航上的数：订单 = 待支付笔数，消息 = 未读数；其余页没有 */
export function navCount(key: PageKey, pending: number | null, unread: number): number | null {
  return key === 'orders' ? pending : key === 'messages' ? unread : null
}

/** 导航角标：没有或为 0 不画，超过 99 写 99+；数字不进链接的无障碍名称 */
export function NavCount({ count, className }: { count: number | null; className?: string }) {
  if (count == null || count <= 0) return null
  return (
    <span className={className} aria-hidden="true">
      {count > 99 ? '99+' : count}
    </span>
  )
}

/** 顶栏的明暗切换按钮（顶栏、左侧栏外框） */
export function ThemeToggle({ className }: { className?: string }) {
  const theme = useTheme()
  return (
    <button
      type="button"
      className={className}
      aria-label={theme === 'dark' ? '切换到浅色' : '切换到深色'}
      onClick={() => setTheme(theme === 'dark' ? 'light' : 'dark')}
    >
      <Icon name="moon" size={19} />
    </button>
  )
}

const MENU_ITEM = '[role^="menuitem"]'

/**
 * 账户菜单的开合与键盘（三套外框同口径）：打开后首项聚焦；点外面、Esc（焦点回到按钮）、Tab、换页都收起；
 * 方向键在项之间循环，Home / End 到首末项；按钮上按上下键直接打开。
 * path 是当前地址：记下在哪一页打开的，换页后自然算收起，不用在 effect 里 setState。
 */
export function useAccountMenu(path: string) {
  const menuId = useId()
  const [openOn, setOpenOn] = useState<string | null>(null)
  const open = openOn === path
  const setOpen = useCallback((next: boolean) => setOpenOn(next ? path : null), [path])
  const close = useCallback(() => setOpen(false), [setOpen])
  const wrapRef = useRef<HTMLDivElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (open) menuRef.current?.querySelector<HTMLElement>(MENU_ITEM)?.focus()
  }, [open])

  useEffect(() => {
    if (!open) return
    const onPointerDown = (e: PointerEvent) => {
      if (!wrapRef.current?.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('pointerdown', onPointerDown)
    return () => document.removeEventListener('pointerdown', onPointerDown)
  }, [open, setOpen])

  const onMenuKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key === 'Escape') {
      e.preventDefault()
      setOpen(false)
      triggerRef.current?.focus()
      return
    }
    if (e.key === 'Tab') {
      setOpen(false)
      return
    }
    const items = Array.from(menuRef.current?.querySelectorAll<HTMLElement>(MENU_ITEM) ?? [])
    if (items.length === 0) return
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      const i = items.indexOf(document.activeElement as HTMLElement)
      const delta = e.key === 'ArrowDown' ? 1 : -1
      items[i < 0 ? 0 : (i + delta + items.length) % items.length]?.focus()
    } else if (e.key === 'Home' || e.key === 'End') {
      e.preventDefault()
      items[e.key === 'Home' ? 0 : items.length - 1]?.focus()
    }
  }

  const onTriggerKeyDown = (e: KeyboardEvent<HTMLButtonElement>) => {
    if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
      e.preventDefault()
      setOpen(true)
    }
  }

  return {
    open,
    close,
    wrapRef,
    /** 展开到触发按钮上（类名、内容由外框给） */
    triggerProps: {
      ref: triggerRef,
      'aria-haspopup': 'menu' as const,
      'aria-expanded': open,
      'aria-controls': open ? menuId : undefined,
      onClick: () => setOpen(!open),
      onKeyDown: onTriggerKeyDown,
    },
    /** 展开到菜单容器上（类名、菜单项由外框给） */
    menuProps: {
      ref: menuRef,
      id: menuId,
      role: 'menu',
      'aria-label': '账户',
      onKeyDown: onMenuKeyDown,
    },
  }
}
