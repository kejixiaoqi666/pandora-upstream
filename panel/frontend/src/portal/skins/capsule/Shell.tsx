import { href } from '../../../core/router'
import { signOut, useRuntime } from '../../../shell/runtime'
import { Avatar, Icon, Num, cx, type IconName } from '../../kit'
import { HOME_PAGE, PAGES, pagePath, type PageKey } from '../../pages'
import { ScreenOutlet, ThemeToggle, useAccountMenu, useHeadSlot, useShellData } from '../../shell-common'
import { useShellRoute } from '../../shell-route'
import { SiteBrand } from '../../SiteBrand'
import css from './Shell.module.css'
import './skin.css'

// 胶囊外框：顶部胶囊导航（手机在底部）+ 居中的内容列。页面与 classic 共用同一批页面组件，
// 这套外框只决定「在哪导航、内容列多宽」，页面外观由 <html data-skin="capsule"> 下的样式决定。
interface NavItem {
  page: PageKey
  label: string
  icon: IconName
}

// 导航五项：仪表盘 = 我的套餐、商店 = 选购、邀请 = 邀请返利、文档 = 帮助中心、更多 = 「我的」页（订单、钱包、消息、工单、账号安全都从那里进）
// 标题卡里的页面说明（ez-theme 每页标题下都有一行）；子页经 usePageHead 换了标题就不显示
const SUBTITLES: Readonly<Partial<Record<PageKey, string>>> = {
  subs: '查看你的服务和使用情况',
  plans: '选择适合你的套餐',
  orders: '查看和管理你的订单',
  wallet: '余额、充值与礼品卡',
  referral: '邀请好友注册使用，获取佣金收入',
  reseller: '批量开套餐，管理卖出去的每一份',
  tickets: '遇到问题？提交工单联系我们',
  messages: '站内公告与通知',
  help: '使用教程与常见问题',
  account: '管理登录、设备与安全设置',
  me: '探索更多功能和服务',
}

// 标题卡里的标题：ez-theme 的仪表盘叫「欢迎回来」、更多页叫「更多功能」，其余页面照 pages.ts 的页名
const TITLES: Readonly<Partial<Record<PageKey, string>>> = {
  subs: '欢迎回来',
  me: '更多功能',
}

const NAV: readonly NavItem[] = [
  { page: 'subs', label: '仪表盘', icon: 'desk' },
  { page: 'plans', label: '商店', icon: 'plans' },
  { page: 'referral', label: '邀请', icon: 'user' },
  { page: 'help', label: '文档', icon: 'help' },
  { page: 'me', label: '更多', icon: 'plus' },
]

/** 导航高亮：确认页算商店；订单、钱包、消息、工单、账号安全都收在「更多」里 */
export function navOwner(page: PageKey): PageKey {
  if (page === 'checkout') return 'plans'
  if (page === 'orders' || page === 'wallet' || page === 'reseller' || page === 'messages' || page === 'tickets' || page === 'account') return 'me'
  return page
}

function AccountButton({ name, email, balance, path }: { name: string; email: string; balance: string | null; path: string }) {
  const runtime = useRuntime()
  const { open, close, wrapRef, triggerProps, menuProps } = useAccountMenu(path)

  return (
    <div ref={wrapRef} className={css.acct}>
      <button type="button" {...triggerProps} className={cx(css.round, css.roundBrand)} aria-label="账户">
        <Icon name="user" size={19} />
      </button>
      {open && (
        <div {...menuProps} className={css.menu}>
          <div className={css.menuHead}>
            <Avatar name={name || email} size="sm" />
            <span>
              <b>{name}</b>
              <small>{email}</small>
            </span>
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
  const { location, page, rest, canonical, goBack } = useShellRoute(false)
  const { name, email, balance, pending, unread } = useShellData()
  const { head, setHead, aside, setAside } = useHeadSlot()
  const owner = navOwner(page)
  const moreAlert = unread > 0 || (pending != null && pending > 0)
  const title = head?.title ?? TITLES[page] ?? PAGES[page]

  return (
    <div className={css.app}>
      <header className={css.top}>
        <a href={href(pagePath(HOME_PAGE))} className={css.brand} aria-label="仪表盘">
          <SiteBrand size={22} />
        </a>
        <nav className={css.pills} aria-label="主导航">
          {NAV.map((item) => (
            <a
              key={item.page}
              href={href(pagePath(item.page))}
              className={cx(css.pill, owner === item.page && css.pillOn)}
              aria-current={owner === item.page ? 'page' : undefined}
            >
              <Icon name={item.icon} size={17} />
              {item.label}
              {item.page === 'me' && moreAlert && <span className={css.dot} aria-hidden="true" />}
            </a>
          ))}
        </nav>
        <div className={css.tools}>
          <ThemeToggle className={css.round} />
          <a href={href('/wallet')} className={cx(css.round, css.roundBrand, css.hideM)} aria-label="钱包与礼品卡">
            <Icon name="gift" size={19} />
          </a>
          <AccountButton name={name} email={email} balance={balance} path={location.path} />
        </div>
      </header>

      <main className={css.main}>
        <div key={page} className={css.col}>
          {head?.parent && (
            <button type="button" className={css.back} onClick={() => goBack(head.parent ?? pagePath(HOME_PAGE))}>
              ‹ 返回
            </button>
          )}
          <div className={css.titleCard}>
            <div className={css.titleText}>
              <h1 className={css.title}>{title}</h1>
              {!head && SUBTITLES[page] && <p className={css.subtitle}>{SUBTITLES[page]}</p>}
            </div>
            <div ref={setAside} className={css.headAside} />
          </div>
          <ScreenOutlet page={page} rest={rest} canonical={canonical} setHead={setHead} aside={aside} />
        </div>
      </main>

      <nav className={css.tabbar} aria-label="底部导航">
        {NAV.map((item) => (
          <a
            key={item.page}
            href={href(pagePath(item.page))}
            className={cx(css.tab, owner === item.page && css.tabOn)}
            aria-current={owner === item.page ? 'page' : undefined}
          >
            <Icon name={item.icon} size={20} />
            {item.label}
            {item.page === 'me' && moreAlert && <span className={css.dot} aria-hidden="true" />}
          </a>
        ))}
      </nav>
    </div>
  )
}
