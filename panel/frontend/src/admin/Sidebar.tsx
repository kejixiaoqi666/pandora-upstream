import { HugeiconsIcon } from '@hugeicons/react'
import { useEffect, useRef, useState } from 'react'
import { href } from '../core/router'
import { setTheme, useTheme } from '../core/theme'
import { parseScalePref, resolveScale, SCALE_CHOICES, setScalePref, useScalePref } from './scale'
import { Logo } from '../shell/Logo'
import { signOut, useRuntime } from '../shell/runtime'
import { IconButton, Menu } from '../ui'
import { Avatar, cx } from './kit'
import { useAdminMe } from './me'
import { MODULES, NAV_FOOT, NAV_GROUPS, modulePath, type ModuleKey } from './modules'
import {
  LOGOUT_ICON,
  NAV_ICONS,
  PASSWORD_ICON,
  CUSTOMER_ICON,
  SEARCH_ICON,
  TELEGRAM_ICON,
  TWO_FACTOR_ICON,
  THEME_ICONS,
} from './nav-icons'
import { PALETTE_SHORTCUT } from './shortcut'
import { useAdminSiteName, useCustomerUrl } from './site'
import { guardBadges } from './screens/guard/behaviorLogic'
import { useGuardAttention } from './screens/guard/behaviorQueries'
import { useAlertCount } from './screens/security/alertsQueries'
import { navBadges, useDashboardTasks, type NavBadge } from './tasks'
import css from './Sidebar.module.css'

export interface SidebarProps {
  current: ModuleKey
  /** 窄屏抽屉是否打开（样式用） */
  open: boolean
  /** 窄屏抽屉收着：整块 inert，Tab 与读屏都跳过 */
  offscreen: boolean
  onOpenPalette: () => void
  onChangePassword: () => void
  onTwoFactor: () => void
  onBindTelegram: () => void
  onMySubscription: () => void
}

export function Sidebar(p: SidebarProps) {
  const { current, open, offscreen, onOpenPalette, onChangePassword, onTwoFactor, onBindTelegram, onMySubscription } = p
  const siteName = useAdminSiteName()
  const customer = useCustomerUrl()
  const theme = useTheme()
  const scalePref = useScalePref()
  const runtime = useRuntime()
  const me = useAdminMe().data
  const name = me?.display_name || '管理员'
  const email = me?.email ?? ''

  // 窗口矮时导航区要滚动：下面还有项时底部渐隐，让人看得出没到底（macOS 的滚动条不滚就不显示，靠它看不出来）
  const navRef = useRef<HTMLElement>(null)
  const [more, setMore] = useState(false)
  useEffect(() => {
    const nav = navRef.current
    if (!nav) return
    const check = () => setMore(nav.scrollTop + nav.clientHeight < nav.scrollHeight - 1)
    check()
    nav.addEventListener('scroll', check, { passive: true })
    const ro = new ResizeObserver(check)
    ro.observe(nav)
    return () => {
      nav.removeEventListener('scroll', check)
      ro.disconnect()
    }
  }, [])

  const { data } = useDashboardTasks()
  const guardNav = guardBadges(useGuardAttention().data, useAlertCount()).nav
  const badges: Partial<Record<ModuleKey, NavBadge>> = { ...navBadges(data?.items), ...(guardNav ? { security: guardNav } : {}) }

  const icon = (el: typeof PASSWORD_ICON) => (
    <HugeiconsIcon icon={el} size={16} strokeWidth={1.6} aria-hidden="true" />
  )

  const navItem = (key: ModuleKey) => {
    const on = key === current
    const badge = badges[key]
    return (
      <a key={key} href={href(modulePath(key))} className={css.na} aria-current={on ? 'page' : undefined}>
        <HugeiconsIcon icon={NAV_ICONS[key]} size={16} strokeWidth={1.6} aria-hidden="true" />
        <span>{MODULES[key].title}</span>
        {badge != null && (
          // 数字不进链接的无障碍名称：浏览器用例按「工单」等精确名找导航链接；数量在仪表盘待办里读得到。
          // 悬停提示写清数的是什么（如「超时未支付订单 2 个」），免得和页内别的「待处理」对错口径
          <span className={cx(css.ct, badge.hot && css.hot)} aria-hidden="true" title={badge.label}>
            {badge.count > 99 ? '99+' : badge.count}
          </span>
        )}
      </a>
    )
  }

  return (
    <aside
      id="admin-sidebar"
      className={cx(css.side, open && css.open)}
      inert={offscreen || undefined}
    >
      <div className={css.team}>
        <Logo size={22} wordmark={false} />
        <b title={siteName}>{siteName}</b>
      </div>

      <button type="button" className={css.find} onClick={onOpenPalette} aria-label={`搜索或跳转（${PALETTE_SHORTCUT}）`}>
        <HugeiconsIcon icon={SEARCH_ICON} size={16} strokeWidth={1.6} aria-hidden="true" />
        <span>搜索…</span>
        <kbd>{PALETTE_SHORTCUT}</kbd>
      </button>

      <nav aria-label="主导航" ref={navRef} className={cx(css.nav, more && css.more)}>
        {NAV_GROUPS.map(([title, keys]) => (
          <div key={title ?? '_'}>
            {title != null && <p className={css.grp}>{title}</p>}
            {keys.map(navItem)}
          </div>
        ))}
        {/* 底部单列：安全。日常不用看，所以不在分组里，只在有待处理时亮徽标 */}
        <div className={css.navFoot}>{NAV_FOOT.map(navItem)}</div>
      </nav>

      <div className={css.foot}>
        <Menu
          label="账户"
          placement="top"
          align="start"
          className={css.acctWrap}
          triggerClassName={css.acct}
          menuClassName={css.acctMenu}
          triggerLabel={`${name}，账户菜单`}
          trigger={
            <>
              <Avatar text={name} />
              <span className={css.acctName}>{name}</span>
            </>
          }
          header={
            <div className={css.mh}>
              <b>{name}</b>
              <small>{email}</small>
            </div>
          }
          entries={[
            {
              key: 'my-subscription',
              label: '我的订阅',
              icon: icon(CUSTOMER_ICON),
              onSelect: onMySubscription,
            },
            {
              key: 'password',
              label: '修改密码',
              icon: icon(PASSWORD_ICON),
              onSelect: onChangePassword,
            },
            {
              key: 'two-factor',
              label: '两步验证',
              icon: icon(TWO_FACTOR_ICON),
              onSelect: onTwoFactor,
            },
            {
              key: 'telegram',
              label: '绑定 Telegram',
              icon: icon(TELEGRAM_ICON),
              onSelect: onBindTelegram,
            },
            {
              kind: 'choice',
              key: 'theme',
              label: '外观',
              options: [
                { value: 'light', label: '浅色' },
                { value: 'dark', label: '深色' },
              ],
              value: theme,
              onChange: (v) => setTheme(v === 'dark' ? 'dark' : 'light'),
            },
            {
              kind: 'choice',
              key: 'scale',
              label: '界面大小',
              // 「自动」后面写出现在实际放大几倍，看不出变化时一眼就知道是没放大还是放大了不够
              options: SCALE_CHOICES.map((c) => ({
                value: c.value,
                label: c.value === 'auto' ? `自动 ${resolveScale('auto', window.innerWidth, window.devicePixelRatio)}×` : c.label,
              })),
              value: scalePref,
              onChange: (v) => setScalePref(parseScalePref(v)),
            },
            { kind: 'separator', key: 'sep' },
            {
              key: 'logout',
              label: '退出登录',
              icon: icon(LOGOUT_ICON),
              onSelect: () => void signOut(runtime),
            },
          ]}
        />
        <a className={css.ib} href={customer} target="_blank" rel="noopener" aria-label="打开用户端" title="打开用户端">
          <HugeiconsIcon icon={CUSTOMER_ICON} size={16} strokeWidth={1.6} aria-hidden="true" />
        </a>
        <IconButton
          label={theme === 'dark' ? '切换到浅色模式' : '切换到深色模式'}
          icon={THEME_ICONS[theme]}
          onClick={() => setTheme(theme === 'dark' ? 'light' : 'dark')}
          className={css.ib}
        />
      </div>
    </aside>
  )
}
