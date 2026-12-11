import { lazy, Suspense, useEffect, useMemo, useRef, useState } from 'react'
import { navigate, parseHash, useHashLocation } from '../core/router'
import { useFocusParam } from './focus-param'
import { installSnapshot } from '../core/snapshot'
import { ScreenFrame } from '../shell/ScreenFrame'
import { useRealtime } from '../shell/realtime'
import { signOut, useRuntime } from '../shell/runtime'
import { HoldDangerConfirms, Tabs } from '../ui'
import { ChangePasswordDialog } from './ChangePasswordDialog'
import { MySubscriptionDialog } from './MySubscriptionDialog'
import { CommandPalette } from './CommandPalette'
import { ADMIN_IDLE_MS, startIdleWatch } from './idle'
import { cx, PageActionsProvider, TraceProvider, type TraceTarget } from './kit'
import {
  hasOwnHead,
  isDetailRoute,
  isFullBleed,
  MODULES,
  modulePath,
  resolveRoute,
  type ModuleKey,
} from './modules'
import { prefetchScreenData, preloadScreens, SCREENS } from './screens'
import css from './Shell.module.css'
import { applyScale, resolveScale, sidebarBoost, useScalePref } from './scale'
import { Sidebar } from './Sidebar'
import { useAdminSiteName } from './site'
import { guardBadges } from './screens/guard/behavior-logic'
import { useGuardAttention } from './screens/guard/behavior-queries'
import { useAlertCount } from './screens/security/alerts-queries'
import { tabBadges, useDashboardTasks } from './tasks'
import { TelegramBindDialog } from './TelegramBindDialog'
import { TwoFactorDialog } from './TwoFactorDialog'
import { Topbar } from './Topbar'
import { RealtimeNotice } from './RealtimeNotice'

// 各页面路径离开时的滚动位置，只给「详情退回列表」恢复用
const savedScroll = new Map<string, number>()

/** 媒体查询是否命中（SSR / 没有 matchMedia 时为 false） */
function useMedia(query: string): boolean {
  const [matches, setMatches] = useState(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
    return window.matchMedia(query).matches
  })
  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mq = window.matchMedia(query)
    const onChange = () => setMatches(mq.matches)
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }, [query])
  return matches
}

/** 后台的危险确认框一律长按（ui/Modal 的 HoldDangerConfirms，12-06 定）；用户端不包 */

/** 右侧内容面板：页面在它里面滚动（12-06 圆角面板），换页复位与「从详情返回」都滚它 */
const PANEL_ID = 'admin-panel'
const panelEl = () => document.getElementById(PANEL_ID)

/** 键盘焦点在可输入的地方（输入框、文本域、下拉、可编辑区）时，单键快捷键让路 */
function isTyping(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false
  return target.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(target.tagName)
}
// 溯源卡（IpLink / AccountLink 原地弹出）随安全模块的分包按需加载，第一次点开时才取
const ProfileDrawer = lazy(() => import('./screens/guard/ProfileDrawer').then((m) => ({ default: m.ProfileDrawer })))

export function Shell() {
  return (
    <HoldDangerConfirms value={true}>
      <ShellFrame />
    </HoldDangerConfirms>
  )
}

function ShellFrame() {
  // 后台的实时推送只用来让页面数据自己刷新（查询的 meta.topics 声明关心哪些事件）；没有单独的「动态」面板。
  // 断开时外框顶部出一条提示（RealtimeNotice），免得页面不再自己刷新却看上去像「没变化」
  const realtime = useRealtime(true)
  const location = useHashLocation()
  useFocusParam(location)
  const site = useAdminSiteName()
  const route = resolveRoute(location.path)
  const def = MODULES[route.module]
  const Screen = SCREENS[route.module]
  const narrow = useMedia('(max-width: 959px)')
  const phone = useMedia('(max-width: 639px)')

  const [drawer, setDrawer] = useState(false)
  const [palette, setPalette] = useState(false)
  const [password, setPassword] = useState(false)
  const [telegram, setTelegram] = useState(false)
  const [twoFactor, setTwoFactor] = useState(false)
  const [mySub, setMySub] = useState(false)
  const [trace, setTrace] = useState<TraceTarget | null>(null)

  // 页头插槽（见 kit/PageActions）：手机上操作格换成顶栏右侧那格，标题行整行隐藏
  const [headActions, setHeadActions] = useState<HTMLElement | null>(null)
  const [topActions, setTopActions] = useState<HTMLElement | null>(null)
  const [countSlot, setCountSlot] = useState<HTMLElement | null>(null)

  const slots = useMemo(
    () => ({ actions: phone ? topActions : headActions, count: countSlot }),
    [phone, topActions, headActions, countSlot],
  )

  const runtime = useRuntime()

  // 换页就关抽屉（渲染期比较上一次地址，不在 effect 里 setState）
  const [prevPath, setPrevPath] = useState(location.path)
  if (location.path !== prevPath) {
    // 此刻 DOM 还是旧页面，滚动位置就是离开前的；记下来给「从详情返回」用
    savedScroll.set(prevPath, panelEl()?.scrollTop ?? 0)
    setPrevPath(location.path)
    setDrawer(false)
    setTrace(null)
  }

  const navOpen = narrow && drawer

  // 换页回到顶部（同用户端外框）：切模块、切页签、进出详情都从页头看起；只改查询串（筛选）时不动。
  // 不复位的话，往下滚过再切页签，新页签先画的短骨架会把滚动位置压下来，页头和页签栏跟着跳
  // 例外：从详情（列表路径的下一级）退回列表，回到离开时的位置；列表先画出来才够高，最多等约 0.5 秒
  const fromPath = useRef(location.path)
  useEffect(() => {
    const from = fromPath.current
    fromPath.current = location.path
    const target = from.startsWith(`${location.path}/`) ? savedScroll.get(location.path) : undefined
    if (!target) {
      panelEl()?.scrollTo(0, 0)
      return
    }
    let frames = 0
    let raf = 0
    const restore = () => {
      const el = panelEl()
      el?.scrollTo(0, target)
      if (el && Math.abs(el.scrollTop - target) > 2 && ++frames < 30) raf = requestAnimationFrame(restore)
    }
    restore()
    return () => cancelAnimationFrame(raf)
  }, [location.path])

  // 2 小时无操作自动退出（后台轮询会让服务端的空闲计时一直续上，见 idle.ts）
  useEffect(() => startIdleWatch({ timeoutMs: ADMIN_IDLE_MS, onIdle: () => void signOut(runtime) }), [runtime])
  // 空闲时把各模块的分包都预取回来，之后切模块不再等下载
  useEffect(() => preloadScreens(), [])
  // 其余模块的首屏数据也在后台取进缓存（实时事件照常按主题失效它们）
  // 汇总类查询结果存成首屏快照，下次冷启动先画上次的数字
  useEffect(() => installSnapshot(runtime.queryClient), [runtime])
  useEffect(() => prefetchScreenData(runtime.queryClient, runtime.api), [runtime])

  // 未知模块、缺省标签一律改写成规范地址，刷新与分享都落在同一处；
  // 模块认得时查询串（页面的筛选条件）跟着走，落回仪表盘时丢掉
  // 外框是懒加载的：挂上前地址可能已经又变了（登录后紧接着跳页），这次渲染的地址已过时就不改写，
  // 交给下一次渲染，免得拿旧地址把新地址盖掉
  useEffect(() => {
    if (location.path === route.canonical) return
    if (parseHash(window.location.hash).path !== location.path) return
    const sameModule = location.path.split('/')[1] === route.module
    navigate(route.canonical, { replace: true, query: sameModule ? Object.fromEntries(location.query) : undefined })
  }, [location, route.canonical, route.module])

  useEffect(() => {
    const tab = def.tabs?.find(([k]) => k === route.tab)?.[1]
    document.title = `${tab ? `${tab} · ` : ''}${def.title} · ${site} 控制台`
  }, [def, route.tab, site])

  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && navOpen) {
        setDrawer(false)
        return
      }
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k') {
        event.preventDefault()
        setPalette((v) => !v)
        return
      }
      // 「/」：聚焦本页第一个看得见的搜索框；本页没有就打开 ⌘K。正在输入、开着弹窗时不抢
      if (event.key === '/' && !event.metaKey && !event.ctrlKey && !event.altKey && !isTyping(event.target) && !document.querySelector('dialog[open], [role="dialog"]')) {
        event.preventDefault()
        const box = [...document.querySelectorAll<HTMLInputElement>('main input[type="search"]')].find((el) => el.offsetParent !== null && !el.disabled)
        if (box) {
          box.focus()
          box.select()
        } else setPalette(true)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [navOpen])

  const go = (module: ModuleKey, tab?: string | null) => navigate(modulePath(module, tab))
  const tabs = def.tabs ?? []
  // 大屏整体放大：偏好或窗口变了重算，外框卸载（退出登录）时还原
  const scalePref = useScalePref()
  useEffect(() => {
    const apply = () => {
      const scale = resolveScale(scalePref, window.innerWidth, window.devicePixelRatio)
      applyScale(scale, sidebarBoost(window.innerWidth, window.innerHeight / scale, window.devicePixelRatio))
    }
    apply()
    window.addEventListener('resize', apply)
    return () => {
      window.removeEventListener('resize', apply)
      applyScale(1)
    }
  }, [scalePref])
  const tabCounts = { ...tabBadges(useDashboardTasks().data?.items), ...guardBadges(useGuardAttention().data, useAlertCount()).tabs }

  const detail = isDetailRoute(route.module, route.tab, route.rest)
  const bleed = isFullBleed(route.module)
  // 三种外框模式：详情（DetailPage 自己画头）、全幅（工单铺满）、自画页头（仪表盘）
  const showTitle = !detail && !bleed && !hasOwnHead(route.module)
  const showTabs = !detail && !bleed && tabs.length > 0

  return (
    <PageActionsProvider slots={slots}>
    <TraceProvider open={setTrace}>
      <div className={css.frame}>
        <Sidebar
          current={route.module}
          open={navOpen}
          offscreen={narrow && !drawer}
          onOpenPalette={() => setPalette(true)}
          onChangePassword={() => setPassword(true)}
          onTwoFactor={() => setTwoFactor(true)}
          onMySubscription={() => setMySub(true)}
          onBindTelegram={() => setTelegram(true)}
        />
        {navOpen && <div className={css.scrim} onClick={() => setDrawer(false)} aria-hidden="true" />}
        <div id={PANEL_ID} className={css.main}>
          <Topbar title={def.title} navOpen={navOpen} onOpenNav={() => setDrawer(true)} actionsRef={setTopActions} />
          <RealtimeNotice status={realtime} />
          <main className={cx(css.page, bleed && css.bleed)}>
            <div className={bleed ? css.bleedCol : css.col}>
              {showTitle && (
                <div className={css.head}>
                  <div className={css.titleBlock}>
                    <div className={css.titleRow}>
                      <h1 className={css.title}>{def.title}</h1>
                      <span ref={setCountSlot} className={css.count} />
                    </div>
                  </div>
                  <span className={css.spacer} />
                  <div ref={setHeadActions} className={css.actions} />
                </div>
              )}
              {showTabs && route.tab != null && (
                <Tabs
                  className={css.tabs}
                  label={def.title}
                  items={tabs.map(([value, label]) => {
                    // 当前页签不带数：侧栏徽标和页里的筛选（如「离线 N」）已经说了，每件事只说一次（设计规范第 6 节）
                    const b = value === route.tab ? undefined : tabCounts[`${route.module}:${value}`]
                    return { value, label, ...(b ? { badge: <span aria-hidden="true" title={b.label}>{b.count}</span> } : {}) }
                  })}
                  value={route.tab}
                  // 已在这个页签的列表上再点它不跳：跳到规范地址会丢掉搜索词与筛选；在详情页上点仍回列表
                  onChange={(tab) => {
                    if (tab !== route.tab || route.rest.length > 0) go(route.module, tab)
                  }}
                />
              )}
              {/* 换模块或页签时内容区淡入（对比实验第 1 条、P5）：播一次 140ms 淡入，不动标题与页签，不拖慢切换；
                  减少动态效果时由 base.css 归零。页签里的子页、详情等只换 rest 时不淡入：整块从透明开始会闪一下空白
                  （xiaobai 12-06 录屏：安全 › 待处理点「案件」），内容仍按 canonical 地址重挂 */}
              <div key={`${route.module}/${route.tab ?? ''}`} className={css.screen}>
                <ScreenFrame key={route.canonical} resetKey={route.canonical}>
                  <Screen tab={route.tab} rest={route.rest} />
                </ScreenFrame>
              </div>
            </div>
          </main>
        </div>
        <CommandPalette
          open={palette}
          onClose={() => setPalette(false)}
          onPick={(item) => navigate(`${modulePath(item.module, item.tab)}${item.rest ? `/${item.rest}` : ''}`, item.focus ? { query: { focus: item.focus } } : undefined)}
        />
        <ChangePasswordDialog open={password} onClose={() => setPassword(false)} />
        <TelegramBindDialog open={telegram} onClose={() => setTelegram(false)} />
        <TwoFactorDialog open={twoFactor} onClose={() => setTwoFactor(false)} />
        <MySubscriptionDialog open={mySub} onClose={() => setMySub(false)} />
        {trace && (
          <Suspense fallback={null}>
            <ProfileDrawer start={trace} onClose={() => setTrace(null)} />
          </Suspense>
        )}
      </div>
    </TraceProvider>
  </PageActionsProvider>
  )
}
