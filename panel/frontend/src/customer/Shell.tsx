import { LazyMotion, MotionConfig } from 'motion/react'
import motionFeatures from '@/lib/motion-features'
import {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
  type KeyboardEvent,
} from 'react'
import { formatMoney } from '../core/format'
import { href, navigate, parseHash, takeReplaced, useHashLocation } from '../core/router'
import { setTheme, useTheme } from '../core/theme'
import { ScreenFrame } from '../shell/ScreenFrame'
import { Skeleton } from '../ui'
import { useRealtime } from '../shell/realtime'
import { signOut, useRuntime } from '../shell/runtime'
import { reportDevice } from './device-probe'
import { Notices } from './Notices'
import { PageHeadProvider, type PageHead } from './head'
import { Avatar, Chip, Icon, Num, cx, type IconName } from './kit'
import {
  HIDDEN_TITLE_PAGES,
  HOME_PAGE,
  PAGES,
  SIDE_GROUPS,
  TAB_PAGES,
  pagePath,
  resolvePage,
  sideOwner,
  subPageHead,
  tabLabel,
  tabOwner,
  type PageKey,
} from './pages'
import {
  displayName,
  useActivePlanName,
  useBalance,
  usePendingOrderCount,
  useCustomerMe,
  useResellerEntry,
  useUnreadCount,
} from './queries'
import { SCREENS } from './screens'
import css from './Shell.module.css'
import { SiteBrand } from './SiteBrand'
import { TermsGate } from './TermsGate'

// 页面 → 样稿的图标语义名（侧栏与底部标签栏共用）
const PAGE_ICONS: Readonly<Record<PageKey, IconName>> = {
  subs: 'subs',
  plans: 'plans',
  wallet: 'wallet',
  orders: 'orders',
  referral: 'gift',
  reseller: 'store',
  messages: 'bell',
  tickets: 'chat',
  help: 'help',
  account: 'shield',
  me: 'user',
  checkout: 'plans',
}

const DESKTOP_MQ = '(min-width: 960px)'

function subscribeDesktop(onStoreChange: () => void) {
  const mq = window.matchMedia(DESKTOP_MQ)
  mq.addEventListener('change', onStoreChange)
  return () => mq.removeEventListener('change', onStoreChange)
}

function getDesktopSnapshot() {
  return window.matchMedia(DESKTOP_MQ).matches
}

/** 桌面（≥ 960）：只用来把 #/me 落回我的套餐；侧栏与标签栏的显隐由 CSS 断点管 */
function useDesktop(): boolean {
  return useSyncExternalStore(subscribeDesktop, getDesktopSnapshot, () => false)
}

function sideLinkAriaLabel(key: PageKey, pending: number | null, unread: number): string | undefined {
  if (key === 'orders' && pending != null && pending > 0) return `订单，${pending} 笔待支付`
  if (key === 'messages' && unread > 0) return `消息，${unread} 条未读`
  return undefined
}

// 侧栏底部的账户按钮与菜单（样稿 .me-wrap / .acct-menu）：点开在按钮上方弹出；
// 点外面、Esc、Tab、换页都收起，方向键在菜单项之间移动
function AccountMenu({
  name,
  email,
  plan,
  balance,
  balancePending,
  path,
}: {
  name: string
  email: string
  plan: string | null
  balance: string | null
  balancePending: boolean
  path: string
}) {
  const runtime = useRuntime()
  const theme = useTheme()
  const menuId = useId()
  // 记下在哪一页打开的：换页后自然算收起，不用在 effect 里 setState
  const [openOn, setOpenOn] = useState<string | null>(null)
  const open = openOn === path
  const setOpen = useCallback((next: boolean) => setOpenOn(next ? path : null), [path])
  const wrapRef = useRef<HTMLDivElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (!open) return
    menuRef.current?.querySelector<HTMLElement>('[role^="menuitem"]')?.focus()
  }, [open])

  useEffect(() => {
    if (!open) return
    const onPointerDown = (e: PointerEvent) => {
      if (!wrapRef.current?.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('pointerdown', onPointerDown)
    return () => document.removeEventListener('pointerdown', onPointerDown)
  }, [open, setOpen])

  const focusMenuItem = (delta: number) => {
    const items = Array.from(menuRef.current?.querySelectorAll<HTMLElement>('[role^="menuitem"]') ?? [])
    if (items.length === 0) return
    const i = items.indexOf(document.activeElement as HTMLElement)
    const next = items[(i < 0 ? 0 : i + delta + items.length) % items.length]
    next?.focus()
  }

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
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      focusMenuItem(1)
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      focusMenuItem(-1)
    } else if (e.key === 'Home') {
      e.preventDefault()
      menuRef.current?.querySelector<HTMLElement>('[role^="menuitem"]')?.focus()
    } else if (e.key === 'End') {
      e.preventDefault()
      const items = menuRef.current?.querySelectorAll<HTMLElement>('[role^="menuitem"]')
      items?.[items.length - 1]?.focus()
    }
  }

  const onTriggerKeyDown = (e: KeyboardEvent<HTMLButtonElement>) => {
    if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
      e.preventDefault()
      setOpen(true)
    }
  }

  return (
    <div ref={wrapRef} className={css.acctWrap}>
      {open && (
        <div ref={menuRef} id={menuId} role="menu" aria-label="账户" className={css.acctMenu} onKeyDown={onMenuKeyDown}>
          <div className={css.amHead}>
            <b>
              {name}
              {plan && <Chip>{plan}</Chip>}
            </b>
            <small>{email}</small>
          </div>
          <div role="group" aria-label="外观" className={cx(css.amItem, css.amTheme)}>
            <Icon name="moon" size={17} />
            外观
            <span className={css.amSeg}>
              <button
                type="button"
                role="menuitemradio"
                aria-checked={theme === 'light'}
                tabIndex={-1}
                className={cx(css.amSegOpt, theme === 'light' && css.amSegOn)}
                onClick={() => setTheme('light')}
              >
                浅色
              </button>
              <button
                type="button"
                role="menuitemradio"
                aria-checked={theme === 'dark'}
                tabIndex={-1}
                className={cx(css.amSegOpt, theme === 'dark' && css.amSegOn)}
                onClick={() => setTheme('dark')}
              >
                深色
              </button>
            </span>
          </div>
          <div role="separator" className={css.amSep} />
          <button type="button" role="menuitem" tabIndex={-1} className={cx(css.amItem, css.amOut)} onClick={() => void signOut(runtime)}>
            <Icon name="logout" size={17} />
            退出登录
          </button>
        </div>
      )}
      <button
        ref={triggerRef}
        type="button"
        className={css.me}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        onClick={() => setOpen(!open)}
        onKeyDown={onTriggerKeyDown}
      >
        <Avatar name={name || email} size="sm" />
        <span className={css.who}>
          {/* 名字与余额两行一直占着：数据没到时先画占位，到了按钮不变高、不往上挪 */}
          <b>{name || '\u00a0'}</b>
          <span>
            {balance ? (
              <>
                余额 <Num>{balance}</Num>
              </>
            ) : balancePending ? (
              <Skeleton width={72} height={10} className={css.balanceWait} />
            ) : (
              '\u00a0'
            )}
          </span>
        </span>
        <Icon name="updown" size={16} className={css.meChev} />
      </button>
    </div>
  )
}

export function Shell() {
  const me = useCustomerMe()
  // 还没同意《安全使用协议》：先显示协议页，同意了才挂外框；v1/me 还没回来时照常挂外框，已同意的人不多等
  if (me.data && me.data.terms_accepted_at === null) return <TermsGate userId={me.data.user_id} />
  return <Frame />
}

function Frame() {
  const location = useHashLocation()
  const desktop = useDesktop()
  const { page, rest, canonical } = resolvePage(location.path, { desktop })
  const me = useCustomerMe()
  const balance = useBalance()
  const plan = useActivePlanName()
  const pending = usePendingOrderCount()
  const unread = useUnreadCount()
  const resellerOn = useResellerEntry()
  const [head, setHead] = useState<PageHead | null>(null)
  const steps = useRef(-1)
  const navRef = useRef<HTMLElement>(null)
  const indRef = useRef<HTMLSpanElement>(null)
  const { api } = useRuntime()
  const deviceReported = useRef(false)
  useRealtime(true)

  // 外框只在登录后挂上：每次登录（含刷新页面恢复登录）静默报一次设备特征，开关关着或失败都不打扰用户
  useEffect(() => {
    if (deviceReported.current) return
    deviceReported.current = true
    reportDevice(api)
  }, [api])

  // 「‹ 返回」要知道上一条历史还在不在应用里：每条记录的 state 上记它离进应用那一条有几步。
  // 后退、前进、刷新读回原值；新开一条记录加一；替换跳转（付款页、完成页）沿用被替换那条的值
  useEffect(() => {
    const state = window.history.state as { pandoraSteps?: unknown } | null
    const known = typeof state?.pandoraSteps === 'number' ? state.pandoraSteps : null
    const replaced = takeReplaced()
    const next = known ?? (steps.current < 0 ? 0 : replaced ? steps.current : steps.current + 1)
    steps.current = next
    if (known === null) window.history.replaceState({ ...state, pandoraSteps: next }, '')
  }, [location.path, location.query])

  // 外框是懒加载的：挂上前地址可能已经又变了，这次渲染的地址已过时就不改写，交给下一次渲染（同后台外框）
  useEffect(() => {
    if (location.path === canonical) return
    if (parseHash(window.location.hash).path !== location.path) return
    navigate(canonical, {
      replace: true,
      query: location.path.split('/')[1] === page ? Object.fromEntries(location.query) : undefined,
    })
  }, [location, canonical, page])

  // 换页回到顶上。订单页的地址带着展开的是哪一张，在列表里点开、收起不算换页，不能把人甩回页首
  const scrollKey = page === 'orders' ? page : location.path
  useEffect(() => {
    window.scrollTo(0, 0)
  }, [scrollKey])

  const name = displayName(me.data)
  const balanceLabel = balance.data ? formatMoney(balance.data.balance) : null
  const Screen = SCREENS[page]
  const side = sideOwner(page)
  const tab = tabOwner(page)
  const meTabAlert = unread > 0 || (pending != null && pending > 0)
  // 角落提醒：订单页本身列着待支付，确认页正在付，这两处不叠一份
  const showNotices = page !== 'orders' && page !== 'checkout'
  // 页面设的页头优先；还没设（直接打开子页、分包没到）时按地址先画子页的页头，首帧标题与「‹ 返回」就对
  const shownHead = head ?? subPageHead(page, rest)

  // 侧栏选中块：量出当前项相对 nav 的位置，只写 transform；首次放置不带过渡，之后换页从上一项滑过来。
  // 没有当前项（确认页）时藏起来。手机上侧栏整块隐藏，量出来是 0，不影响底部标签栏。
  useLayoutEffect(() => {
    const nav = navRef.current
    const ind = indRef.current
    if (!nav || !ind) return
    const on = nav.querySelector<HTMLElement>('a[aria-current="page"]')
    if (!on) {
      ind.hidden = true
      delete ind.dataset.ready
      return
    }
    const top = on.getBoundingClientRect().top - nav.getBoundingClientRect().top
    ind.hidden = false
    ind.style.transform = `translateY(${top}px)`
    if (ind.dataset.ready !== 'true') {
      ind.getBoundingClientRect()
      ind.dataset.ready = 'true'
    }
  }, [side, resellerOn, desktop])

  const back = () => {
    if (steps.current > 0) window.history.back()
    else navigate(head?.parent ?? pagePath(HOME_PAGE))
  }

  return (
    <div className={css.app}>
      <aside className={css.side}>
        <a href={href(pagePath(HOME_PAGE))} className={css.logo} aria-label="我的套餐">
          <SiteBrand size={24} />
        </a>
        <nav ref={navRef} className={css.nav} aria-label="主导航">
          <span ref={indRef} className={css.navInd} aria-hidden="true" />
          {resellerOn !== undefined && SIDE_GROUPS.map((group, i) => (
            <div key={i} className={css.navGroup}>
              {group.filter((key) => key !== 'reseller' || resellerOn).map((key) => {
                const count = key === 'orders' ? pending : key === 'messages' ? unread : null
                const showCount = count != null && count > 0
                const aria = sideLinkAriaLabel(key, pending, unread)
                return (
                  <a
                    key={key}
                    href={href(pagePath(key))}
                    className={cx(css.navA, side === key && css.navOn)}
                    aria-current={side === key ? 'page' : undefined}
                    aria-label={aria}
                  >
                    <Icon name={PAGE_ICONS[key]} />
                    {PAGES[key]}
                    {showCount && (
                      <span className={css.count} aria-hidden="true">
                        {count! > 99 ? '99+' : count}
                      </span>
                    )}
                  </a>
                )
              })}
            </div>
          ))}
        </nav>
        {/* 提醒卡不和账号卡同在一格：这格吃掉剩余空间，提醒到了只在账号卡上面多出一块，账号卡不挪 */}
        <div className={css.sideNotes}>{desktop && showNotices && <Notices placement="side" />}</div>
        <AccountMenu
          name={name}
          email={me.data?.email ?? ''}
          plan={plan}
          balance={balanceLabel}
          balancePending={balance.isPending}
          path={location.path}
        />
      </aside>

      <main className={css.main}>
        <div key={page} className={css.col}>
          <div className={css.mTop}>
            <a href={href(pagePath(HOME_PAGE))} className={css.mLogo} aria-label="我的套餐">
              <SiteBrand size={22} />
            </a>
          </div>
          {shownHead?.parent && (
            <button type="button" className={css.back} onClick={back}>
              ‹ 返回
            </button>
          )}
          <div className={cx(css.hRow, HIDDEN_TITLE_PAGES.has(page) && css.hRowBare)}>
            <h1 className={cx(css.title, HIDDEN_TITLE_PAGES.has(page) && css.srOnly)}>{shownHead?.title ?? PAGES[page]}</h1>
          </div>
          <ScreenFrame resetKey={canonical}>
            <PageHeadProvider set={setHead}>
              {/* 页面里的 motion 动效（只给 CSS 做不了的：退出、拖拽、布局换位，见 design-spec.md 第 13 节）：
                  系统开了「减少动态效果」时只留淡入淡出，页面不各自判断。
                  页面用轻量的 m.*（motion/react-m），动画引擎在这里交给 LazyMotion；strict：误用 motion.* 直接报错 */}
              <MotionConfig reducedMotion="user">
                <LazyMotion features={motionFeatures} strict>
                  <Screen rest={rest} />
                </LazyMotion>
              </MotionConfig>
            </PageHeadProvider>
          </ScreenFrame>
        </div>
      </main>

      <nav className={css.tabbar} aria-label="底部导航">
        {TAB_PAGES.map((key) => {
          const on = tab === key
          const meAria = key === 'me' && meTabAlert ? '我的，有未读消息或待支付订单' : undefined
          return (
            <a
              key={key}
              href={href(pagePath(key))}
              className={cx(css.tab, on && css.tabOn)}
              aria-current={on ? 'page' : undefined}
              aria-label={meAria}
            >
              <Icon name={PAGE_ICONS[key]} />
              {tabLabel(key)}
              {key === 'me' && meTabAlert && <span className={css.tabDot} aria-hidden="true" />}
            </a>
          )
        })}
      </nav>
      {!desktop && showNotices && <Notices placement="float" />}
    </div>
  )
}
