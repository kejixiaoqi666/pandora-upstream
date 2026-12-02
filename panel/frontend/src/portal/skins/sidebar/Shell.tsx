import { useEffect, useRef, useState } from 'react'
import { href } from '../../../core/router'
import { signOut, useRuntime } from '../../../shell/runtime'
import { Avatar, Icon, Num, cx } from '../../kit'
import { HOME_PAGE, PAGE_ICONS, PAGES, SIDE_GROUPS, WIDE_PAGES, pagePath, sideOwner, visibleGroup } from '../../pages'
import { useResellerEntry } from '../../reseller-entry'
import {
  NavCount,
  ScreenOutlet,
  ThemeToggle,
  navCount,
  useAccountMenu,
  useDesktop,
  useHeadSlot,
  useShellData,
} from '../../shell-common'
import { useShellRoute } from '../../shell-route'
import { SiteBrand } from '../../SiteBrand'
import css from './Shell.module.css'

// 左侧栏 + 顶栏外框：Vitayr 与 aurora 两套界面共用（照 Xboard 同名主题的布局），颜色与圆角由各自的 skin.css 决定，
// 这里只管结构：左侧固定导航（三组，aurora 显示组名）、顶栏（页名、明暗、账户菜单）、内容列。
// 手机：侧栏变成抽屉（汉堡打开、遮罩 / Esc / 换页关闭、收着时 inert），没有底部标签栏；
// 「我的」页只属于 classic 的手机标签栏，这里 #/me 落回我的套餐（useShellRoute(true)）。
// 页面组件与 classic 共用，页面外观差异靠 <html data-skin> 下的样式。

/** 侧栏分组标题（aurora 原版有「订阅 / 财务 / 用户」三组；第一组不写名，Vitayr 用 CSS 把组名都藏掉） */
const GROUP_LABELS: readonly (string | null)[] = [null, '订单与返利', '支持与账号']

function AccountMenu({ name, email, balance, path }: { name: string; email: string; balance: string | null; path: string }) {
  const runtime = useRuntime()
  const { open, close, wrapRef, triggerProps, menuProps } = useAccountMenu(path)

  return (
    <div ref={wrapRef} className={css.acct}>
      <button type="button" {...triggerProps} className={css.me}>
        <Avatar name={name || email} size="sm" solid />
        <span className={css.meName}>{name}</span>
        <Icon name="updown" size={16} className={css.meChev} />
      </button>
      {open && (
        <div {...menuProps} className={css.menu}>
          <div className={css.menuHead}>
            <b>{name}</b>
            <small>{email}</small>
          </div>
          <a role="menuitem" tabIndex={-1} href={href('/wallet')} className={css.menuItem} onClick={close}>
            <Icon name="wallet" size={17} />
            钱包
            {balance && <Num className={css.menuValue}>{balance}</Num>}
          </a>
          <a role="menuitem" tabIndex={-1} href={href('/account')} className={css.menuItem} onClick={close}>
            <Icon name="shield" size={17} />
            账号安全
          </a>
          <button type="button" role="menuitem" tabIndex={-1} className={cx(css.menuItem, css.menuOut)} onClick={() => void signOut(runtime)}>
            <Icon name="logout" size={17} />
            退出登录
          </button>
        </div>
      )}
    </div>
  )
}

export function Shell() {
  const desktop = useDesktop()
  const { location, page, rest, canonical, goBack } = useShellRoute(true)
  const { name, email, balance, pending, unread } = useShellData()
  const { head, setHead, aside, setAside } = useHeadSlot()
  const [drawerOn, setDrawer] = useState(false)
  const menuBtn = useRef<HTMLButtonElement>(null)

  // 换页收起抽屉（渲染期按地址推导，不在 effect 里 setState）；桌面上抽屉这个状态不起作用
  const [prevPath, setPrevPath] = useState(location.path)
  if (location.path !== prevPath) {
    setPrevPath(location.path)
    setDrawer(false)
  }
  const drawer = drawerOn && !desktop
  // Esc 收起并把焦点还给汉堡
  useEffect(() => {
    if (!drawer) return
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.key === 'Escape') {
        setDrawer(false)
        menuBtn.current?.focus()
      }
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [drawer])

  const side = sideOwner(page)
  const title = head?.title ?? PAGES[page]
  const offscreen = !desktop && !drawer
  const showReseller = useResellerEntry()

  return (
    <div className={css.app}>
      <div className={cx(css.scrim, drawer && css.scrimOn)} onClick={() => setDrawer(false)} aria-hidden="true" />
      <aside className={cx(css.side, drawer && css.sideOpen)} inert={offscreen || undefined}>
        <div className={css.sideTop}>
          <a href={href(pagePath(HOME_PAGE))} className={css.logo} aria-label="我的套餐">
            <SiteBrand size={22} />
          </a>
          <button type="button" className={cx(css.iconBtn, css.closeBtn)} aria-label="关闭导航" onClick={() => setDrawer(false)}>
            <Icon name="close" size={20} />
          </button>
        </div>
        <nav className={css.nav} aria-label="主导航">
          {SIDE_GROUPS.map((group, i) => (
            <div key={i} className={css.navGroup}>
              {GROUP_LABELS[i] && <div className={css.groupLabel}>{GROUP_LABELS[i]}</div>}
              {visibleGroup(group, showReseller).map((key) => {
                return (
                  <a
                    key={key}
                    href={href(pagePath(key))}
                    className={cx(css.navA, side === key && css.navOn)}
                    aria-current={side === key ? 'page' : undefined}
                  >
                    <Icon name={PAGE_ICONS[key]} size={19} />
                    {PAGES[key]}
                    <NavCount count={navCount(key, pending, unread)} className={css.count} />
                  </a>
                )
              })}
            </div>
          ))}
        </nav>
      </aside>

      <div className={css.body}>
        <header className={css.top}>
          <button ref={menuBtn} type="button" className={cx(css.iconBtn, css.menuBtn)} aria-label="打开导航" aria-expanded={drawer} onClick={() => setDrawer(true)}>
            <Icon name="menu" size={22} />
          </button>
          {head?.parent && (
            <button type="button" className={css.back} onClick={() => goBack(head.parent ?? pagePath(HOME_PAGE))}>
              ‹ 返回
            </button>
          )}
          <h1 className={css.title}>{title}</h1>
          <div className={css.tools}>
            <ThemeToggle className={css.iconBtn} />
            <AccountMenu name={name} email={email} balance={balance} path={location.path} />
          </div>
        </header>

        <main className={css.main}>
          <div key={page} className={cx(css.col, WIDE_PAGES.has(page) && css.wide)}>
            <div ref={setAside} className={css.headAside} />
            <ScreenOutlet page={page} rest={rest} canonical={canonical} setHead={setHead} aside={aside} />
          </div>
        </main>
      </div>
    </div>
  )
}
