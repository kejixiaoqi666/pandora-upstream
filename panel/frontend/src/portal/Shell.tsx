import { href } from '../core/router'
import { setTheme, useTheme } from '../core/theme'
import { signOut, useRuntime } from '../shell/runtime'
import { Avatar, Chip, Icon, Num, cx } from './kit'
import {
  HIDDEN_TITLE_PAGES,
  HOME_PAGE,
  PAGE_ICONS,
  PAGES,
  SIDE_GROUPS,
  SPLIT_PAGES,
  TAB_PAGES,
  WIDE_PAGES,
  pagePath,
  sideOwner,
  tabLabel,
  tabOwner,
  visibleGroup,
  type PageKey,
} from './pages'
import { useActivePlanName } from './queries'
import { useResellerEntry } from './reseller-entry'
import { NavCount, ScreenOutlet, navCount, useAccountMenu, useDesktop, useHeadSlot, useShellData } from './shell-common'
import { useShellRoute } from './shell-route'
import css from './Shell.module.css'
import { SiteBrand } from './SiteBrand'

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
  path,
}: {
  name: string
  email: string
  plan: string | null
  balance: string | null
  path: string
}) {
  const runtime = useRuntime()
  const theme = useTheme()
  const { open, close, wrapRef, triggerProps, menuProps } = useAccountMenu(path)

  return (
    <div ref={wrapRef} className={css.acctWrap}>
      {open && (
        <div {...menuProps} className={css.acctMenu}>
          <div className={css.amHead}>
            <b>
              {name}
              {plan && <Chip>{plan}</Chip>}
            </b>
            <small>{email}</small>
          </div>
          <a role="menuitem" tabIndex={-1} href={href('/wallet')} className={css.amItem} onClick={close}>
            <Icon name="wallet" size={17} />
            钱包
            {balance && <Num className={css.amValue}>{balance}</Num>}
          </a>
          <a role="menuitem" tabIndex={-1} href={href('/account')} className={css.amItem} onClick={close}>
            <Icon name="shield" size={17} />
            账号安全
          </a>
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
      <button type="button" {...triggerProps} className={css.me}>
        <Avatar name={name || email} size="sm" />
        <span className={css.who}>
          <b>{name}</b>
          {balance && (
            <span>
              余额 <Num>{balance}</Num>
            </span>
          )}
        </span>
        <Icon name="updown" size={16} className={css.meChev} />
      </button>
    </div>
  )
}

export function Shell() {
  const desktop = useDesktop()
  const { location, page, rest, canonical, goBack } = useShellRoute(desktop)
  const { name, email, balance, pending, unread } = useShellData()
  const plan = useActivePlanName()
  const { head, setHead, aside, setAside } = useHeadSlot()
  const side = sideOwner(page)
  const tab = tabOwner(page)
  const meTabAlert = unread > 0 || (pending != null && pending > 0)
  const showReseller = useResellerEntry()

  const back = () => goBack(head?.parent ?? pagePath(HOME_PAGE))

  return (
    <div className={css.app}>
      <aside className={css.side}>
        <a href={href(pagePath(HOME_PAGE))} className={css.logo} aria-label="我的套餐">
          <SiteBrand size={24} />
        </a>
        <nav className={css.nav} aria-label="主导航">
          {SIDE_GROUPS.map((group, i) => (
            <div key={i} className={css.navGroup}>
              {visibleGroup(group, showReseller).map((key) => {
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
                    <NavCount count={navCount(key, pending, unread)} className={css.count} />
                  </a>
                )
              })}
            </div>
          ))}
        </nav>
        <AccountMenu
          name={name}
          email={email}
          plan={plan}
          balance={balance}
          path={location.path}
        />
      </aside>

      <main className={css.main}>
        <div key={page} className={cx(css.col, WIDE_PAGES.has(page) && css.wide, SPLIT_PAGES.has(page) && css.split)}>
          <div className={css.mTop}>
            <a href={href(pagePath(HOME_PAGE))} className={css.mLogo} aria-label="我的套餐">
              <SiteBrand size={22} />
            </a>
          </div>
          {head?.parent && (
            <button type="button" className={css.back} onClick={back}>
              ‹ 返回
            </button>
          )}
          <div className={cx(css.hRow, HIDDEN_TITLE_PAGES.has(page) && css.hRowBare)}>
            <h1 className={cx(css.title, HIDDEN_TITLE_PAGES.has(page) && css.srOnly)}>{head?.title ?? PAGES[page]}</h1>
            <div ref={setAside} className={css.headAside} />
          </div>
          <ScreenOutlet page={page} rest={rest} canonical={canonical} setHead={setHead} aside={aside} />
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
    </div>
  )
}
